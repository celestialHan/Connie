package agentadapter

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCodexSearchOrder(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	makeBin := func(name string) string {
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
		return file
	}
	t.Setenv("PATH", filepath.Join(root, "bin"))
	shell := func() string { return filepath.Join(root, "shell") }
	legacy := makeBin("Applications/Codex.app/Contents/Resources/codex")
	if bundledBinary(filepath.Join(root, "Applications")) != legacy {
		t.Fatal("legacy app missing")
	}
	app := makeBin("Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex")
	if bundledBinary(filepath.Join(root, "Applications")) != app {
		t.Fatal("nested app missing")
	}
	if resolveBinary("codex", "linux", root, shell) != "" {
		t.Fatal("desktop path used on Linux")
	}
	fallback := makeBin("shell/codex")
	if resolveBinary("codex", "darwin", root, shell) != fallback {
		t.Fatal("shell fallback missing")
	}
	first := makeBin("bin/codex")
	if resolveBinary("codex", "linux", root, shell) != first {
		t.Fatal("PATH lost precedence")
	}
	if resolveBinary(filepath.Join(root, "missing"), "darwin", root, shell) != "" || resolveBinary("./codex", "linux", root, shell) != "" {
		t.Fatal("explicit path silently replaced")
	}
	if err := os.Chmod(first, 0600); err != nil {
		t.Fatal(err)
	}
	if resolveBinary(first, "linux", root, shell) != "" {
		t.Fatal("non-executable accepted")
	}
	fakeShell := filepath.Join(root, "zsh")
	if err := os.WriteFile(fakeShell, []byte("#!/bin/sh\necho noise\necho "+shell()+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", fakeShell)
	if loginPath(t.Context(), root) != shell() {
		t.Fatal("shell PATH missing")
	}
	if err := os.Remove(fakeShell); err != nil {
		t.Fatal(err)
	}
	if loginPath(t.Context(), root) != shell() {
		t.Fatal("shell PATH not cached")
	}
}
