package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"connie/internal/local/agentadapter"
	"connie/internal/pkg/privatefs"
)

func New(ctx context.Context, home, cwd, backend string, mock bool) *Runtime {
	return newRuntime(ctx, home, cwd, backend, "router", mock)
}

func newRuntime(ctx context.Context, home, cwd, backend, role string, mock bool) *Runtime {
	r := &Runtime{role: role, ctx: ctx, mode: "real", home: home, cwd: cwd, binding: make(map[string]*binding)}
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			r.exeDir = filepath.Dir(resolved)
		}
	}
	if mock {
		r.mode = "mock"
		r.caps = Capabilities{State: "ready", Backend: "mock", Resume: true}
		return r
	}
	r.caps = Capabilities{State: "degraded", Backend: backend, Reason: "codex_missing"}
	name := os.Getenv("CONNIE_CODEX_BIN")
	if name == "" {
		name = "codex"
	}
	if name != "codex" && !filepath.IsAbs(name) {
		return r
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return r
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return r
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return r
	}
	r.binary, r.binaryInfo = path, info
	if !safeHome(home) {
		r.caps.Reason = "unsafe_codex_home"
		return r
	}
	output, err := r.probeCommand("--version")
	version := versionPattern.FindStringSubmatch(strings.TrimSpace(output))
	if err != nil || len(version) == 0 {
		r.caps.Reason = "version_unknown"
		return r
	}
	r.caps.Version = version[1]
	minor, _ := strconv.ParseUint(version[3], 10, 53)
	if version[2] == "0" && (minor < 165 || minor == 165 && version[4] == "0" && version[5] != "") {
		r.caps.Reason = "version_below_minimum"
		return r
	}
	output, err = r.probeCommand("login", "status")
	if err != nil || !strings.Contains(strings.ToLower(output), "logged in") || strings.Contains(strings.ToLower(output), "not logged in") {
		r.caps.Reason = "isolated_home_not_logged_in"
		return r
	}
	if backend == "exec" {
		if !r.execCapable() {
			r.caps.Reason = "exec_policy_unverified"
			return r
		}
		r.caps.State, r.caps.Reason, r.caps.Resume = "detected", "", true
		return r
	}
	if backend != "app-server" {
		r.caps.Reason = "backend_unavailable"
		return r
	}
	output, err = r.probeCommand("app-server", "--help")
	if err != nil || !strings.Contains(output, "--listen") {
		r.caps.Reason = "app_server_unavailable"
		return r
	}
	handshake, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	workspaceWrite := r.role == "router"
	rpc, err := r.open(handshake, cwd, workspaceWrite, nil, nil, agentadapter.Notifications{})
	if err != nil {
		r.caps.Reason = "native_policy_unverified"
		return r
	}
	_, err = r.newNativeThread(handshake, rpc, cwd, workspaceWrite, map[string]any{"ephemeral": true, "dynamicTools": []any{}})
	rpc.Close()
	if err != nil {
		r.caps.Reason = "native_thread_unverified"
		return r
	}
	r.caps.State, r.caps.Reason, r.caps.Resume = "detected", "", true
	return r
}

var versionPattern = regexp.MustCompile(`(?i)^(?:codex(?:-cli)?[ /])?v?((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[a-z0-9-]+(?:\.[a-z0-9-]+)*)?(?:\+[a-z0-9-]+(?:\.[a-z0-9-]+)*)?)$`)

func safeHome(home string) bool {
	if privatefs.CheckDirectory(home) != nil {
		return false
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	defaultHome := filepath.Join(user, ".codex")
	canonical, err := filepath.EvalSymlinks(defaultHome)
	if err != nil && !os.IsNotExist(err) {
		return false
	}
	for _, root := range []string{defaultHome, canonical} {
		if root != "" && (home == root || strings.HasPrefix(home, root+string(os.PathSeparator))) {
			return false
		}
	}
	for _, name := range []string{"auth.json", "config.toml", ".codex"} {
		info, err := os.Lstat(filepath.Join(home, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || name == ".codex" || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return false
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 || stat.Uid != uint32(os.Getuid()) {
			return false
		}
	}
	return true
}

func (r *Runtime) command(ctx context.Context, cwd string, args ...string) (*exec.Cmd, error) {
	if !safeHome(r.home) {
		return nil, ErrUnavailable
	}
	info, err := os.Stat(r.binary)
	if err != nil || !os.SameFile(info, r.binaryInfo) || info.Size() != r.binaryInfo.Size() || info.ModTime() != r.binaryInfo.ModTime() {
		return nil, ErrUnavailable
	}
	cmd := exec.CommandContext(ctx, r.binary, args...)
	cmd.Dir = cwd
	cmd.WaitDelay = time.Second
	for _, key := range []string{"HOME", "CODEX_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		cmd.Env = append(cmd.Env, key+"="+r.home)
	}
	for _, key := range []string{"LANG", "LC_ALL", "LC_CTYPE", "TERM"} {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	path, hasPath := os.LookupEnv("PATH")
	if r.role == "router" && r.caps.Backend == "app-server" {
		first, _, _ := strings.Cut(path, string(os.PathListSeparator))
		if r.exeDir != "" && first != r.exeDir {
			if path != "" {
				path = string(os.PathListSeparator) + path
			}
			path, hasPath = r.exeDir+path, true
		}
		if r.serverOrigin != "" {
			cmd.Env = append(cmd.Env, "CONNIE_SERVER="+r.serverOrigin)
		}
	}
	if hasPath {
		cmd.Env = append(cmd.Env, "PATH="+path)
	}
	return cmd, nil
}

type cappedOutput struct{ bytes.Buffer }

func (w *cappedOutput) Write(p []byte) (int, error) {
	if len(p) > 128*1024-w.Len() {
		return 0, errors.New("Codex probe output too large")
	}
	return w.Buffer.Write(p)
}

func (r *Runtime) probeCommand(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(r.ctx, 2*time.Second)
	defer cancel()
	cmd, err := r.command(ctx, r.home, args...)
	if err != nil {
		return "", err
	}
	var out cappedOutput
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	return out.String(), err
}

var readOnlyPolicy = []string{
	"-c", `approval_policy="never"`, "-c", `sandbox_mode="read-only"`,
	"-c", "features.shell_tool=false", "-c", "features.unified_exec=false", "-c", "features.hooks=false",
	"-c", "features.skills=false", "-c", `web_search="disabled"`, "-c", "mcp_servers={}",
	"-c", "features.apps=false", "-c", "features.remote_plugin=false", "-c", "features.tool_suggest=false",
}

var workspaceWritePolicy = []string{
	"-c", `sandbox_mode="workspace-write"`,
	"-c", "sandbox_workspace_write.writable_roots=[]", "-c", "sandbox_workspace_write.network_access=true",
	"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true",
	"-c", "features.shell_tool=true", "-c", "features.unified_exec=false", "-c", "features.hooks=false",
	"-c", `web_search="disabled"`, "-c", "mcp_servers={}",
	"-c", "features.apps=false", "-c", "features.remote_plugin=false", "-c", "features.tool_suggest=false",
}

func sandboxMode(workspaceWrite bool) string {
	if workspaceWrite {
		return "workspace-write"
	}
	return "read-only"
}

func (r *Runtime) ConfigureServerOrigin(origin string) { r.serverOrigin = origin }

func (r *Runtime) approvalPolicy(workspaceWrite bool) string {
	if workspaceWrite && r.caps.Backend == "app-server" && (r.role == "router" || r.workerApprovalAvailable()) {
		return "on-request"
	}
	return "never"
}

func (r *Runtime) open(ctx context.Context, cwd string, workspaceWrite bool, extraEnv []string, request agentadapter.Handler, events agentadapter.Notifications) (agentadapter.Session, error) {
	args := []string{"app-server", "--listen", "stdio://"}
	var shellHome string
	if workspaceWrite {
		var err error
		shellHome, err = os.UserHomeDir()
		if err != nil || !filepath.IsAbs(shellHome) {
			return nil, ErrUnavailable
		}
		quotedHome, _ := json.Marshal(shellHome)
		args = append(args, "-c", "approval_policy="+strconv.Quote(r.approvalPolicy(workspaceWrite)), "-c", `approvals_reviewer="user"`)
		args = append(args, workspaceWritePolicy...)
		args = append(args, "-c", "shell_environment_policy.set.HOME="+string(quotedHome))
		if r.role == "worker" {
			args = append(args, "-c", "features.skills=false")
		}
	} else {
		args = append(args, readOnlyPolicy...)
	}
	cmd, err := r.command(r.ctx, cwd, args...)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	rpc, err := agentadapter.StartCodex(r.ctx, cmd, request, events)
	if err != nil {
		return nil, err
	}
	verified := false
	defer func() {
		if !verified {
			rpc.Close()
		}
	}()
	init, err := rpc.Initialize(ctx)
	if err != nil {
		return nil, err
	}
	agent := strings.Fields(init.UserAgent)
	if len(agent) == 0 || init.CodexHome != r.home || agent[0] != "connie/"+r.caps.Version {
		return nil, ErrBinding
	}
	if err := rpc.Initialized(ctx); err != nil {
		return nil, err
	}
	applied, err := rpc.ReadConfig(ctx, cwd)
	if err != nil {
		return nil, err
	}
	if applied.Approval != r.approvalPolicy(workspaceWrite) || applied.Sandbox != sandboxMode(workspaceWrite) || applied.Search != "disabled" || len(applied.MCP) != 0 {
		return nil, ErrBinding
	}
	if applied.Approval == "on-request" && applied.Reviewer != "user" {
		return nil, ErrBinding
	}
	for _, name := range []string{"unified_exec", "hooks", "apps"} {
		if flag := applied.Features[name]; flag == nil || *flag {
			return nil, ErrBinding
		}
	}
	if flag := applied.Features["shell_tool"]; flag == nil || *flag != workspaceWrite {
		return nil, ErrBinding
	}
	if workspaceWrite && applied.ShellEnvironment.Set["HOME"] != shellHome {
		return nil, ErrBinding
	}
	verified = true
	return rpc, nil
}
