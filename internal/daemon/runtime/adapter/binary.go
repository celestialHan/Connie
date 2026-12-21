package adapter

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const CodexBinaryEnv = "CONNIE_CODEX_BIN"

// ResolveCodex is shared by managed processes and queue delivery. An explicit
// pathname is authoritative, including when it no longer exists.
func ResolveCodex(ctx context.Context) string {
	name := os.Getenv(CodexBinaryEnv)
	if name == "" {
		name = "codex"
	}
	user, _ := os.UserHomeDir()
	return resolveBinary(name, runtime.GOOS, user, func() string { return loginPath(ctx, user) })
}

func executable(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	if _, err := exec.LookPath(resolved); err != nil {
		return ""
	}
	return resolved
}

func resolveBinary(name, platform, user string, shellPath func() string) string {
	if strings.ContainsRune(name, filepath.Separator) {
		return executable(name)
	}
	if name == "" || strings.HasPrefix(name, "-") {
		return ""
	}
	for _, source := range []func() string{func() string { return os.Getenv("PATH") }, shellPath} {
		for _, dir := range filepath.SplitList(source()) {
			if filepath.IsAbs(dir) {
				if path := executable(filepath.Join(dir, name)); path != "" {
					return path
				}
			}
		}
	}
	if platform == "darwin" && name == "codex" {
		for _, root := range []string{"/Applications", filepath.Join(user, "Applications")} {
			if path := bundledBinary(root); path != "" {
				return path
			}
		}
	}
	return ""
}

func bundledBinary(root string) string {
	for _, app := range []string{"ChatGPT.app", "Codex.app"} {
		for _, relative := range []string{"codex-cli/bin/codex", "codex", "codex-cli/CodexCLI.app/Contents/MacOS/codex"} {
			if path := executable(filepath.Join(root, app, "Contents", "Resources", relative)); path != "" {
				return path
			}
		}
	}
	return ""
}

var shellCache struct {
	sync.Mutex
	user, shell, path string
	until             time.Time
}

// Cache directories, never the resolved executable. New installations in
// existing directories remain visible on the very next probe.
func loginPath(ctx context.Context, user string) string {
	shell := os.Getenv("SHELL")
	if !filepath.IsAbs(shell) || !filepath.IsAbs(user) {
		return ""
	}
	switch filepath.Base(shell) {
	case "bash", "zsh", "sh", "ksh", "fish":
	default:
		return ""
	}
	shellCache.Lock()
	defer shellCache.Unlock()
	if user == shellCache.user && shell == shellCache.shell && time.Now().Before(shellCache.until) {
		return shellCache.path
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-lc", "/usr/bin/printenv PATH")
	cmd.Dir = user
	cmd.Env = []string{"HOME=" + user, "SHELL=" + shell, "PATH=" + os.Getenv("PATH")}
	cmd.WaitDelay = 200 * time.Millisecond
	var out shellOutput
	cmd.Stdout = &out
	if cmd.Run() != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	shellCache.user, shellCache.shell, shellCache.path = user, shell, lines[len(lines)-1]
	shellCache.until = time.Now().Add(30 * time.Minute)
	return shellCache.path
}

type shellOutput struct{ bytes.Buffer }

func (w *shellOutput) Write(data []byte) (int, error) {
	if w.Len()+len(data) > 65536 {
		return 0, io.ErrShortBuffer
	}
	return w.Buffer.Write(data)
}
