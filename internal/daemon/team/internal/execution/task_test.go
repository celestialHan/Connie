package execution

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"connie/internal/daemon/model"
)

func TestTaskDirectoryScope(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "project")
	child := filepath.Join(root, "pkg")
	sibling := filepath.Join(base, "project-other")
	for _, dir := range []string{child, sibling} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	scope := func(dir string, actions ...string) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(model.Scope{Directories: []string{dir}, Actions: actions})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	grant := scope(root, "edit")
	file := filepath.Join(root, "notes")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cwd   string
		scope json.RawMessage
		want  bool
	}{
		{root, grant, true},
		{child, grant, true},
		{sibling, grant, false},
		{base, grant, false},
		{file, grant, false},
		{root, scope(root), false},
		{root, nil, false},
		{".", scope(".", "edit"), false},
	} {
		if got := allowsTaskDirectory(tc.cwd, tc.scope); got != tc.want {
			t.Errorf("cwd %q, scope %s: got %t, want %t", tc.cwd, tc.scope, got, tc.want)
		}
	}
	t.Run("symlink", func(t *testing.T) {
		link := filepath.Join(root, "link")
		if err := os.Symlink(sibling, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if allowsTaskDirectory(link, grant) || allowsTaskDirectory(sibling, scope(link, "edit")) {
			t.Fatal("accepted a symlink as the working directory or grant root")
		}
	})
}
