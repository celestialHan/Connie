package skills

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestBundledRouterDelegationGuide(t *testing.T) {
	guide, ok := Guide("")
	if !ok {
		t.Fatal("missing bundled guide")
	}
	for _, rule := range []string{
		"Delegate by default", "nontrivial implementation, cross-file fixes or independent verification",
		"Handle simple work directly", "Never delegate to bypass a restriction",
		"One Worker is enough", "Complexity alone does not require a new Worker",
	} {
		if !bytes.Contains(guide, []byte(rule)) || bytes.Contains([]byte(WorkerGuide()), []byte(rule)) {
			t.Errorf("expected rule only in the Router guide: %q", rule)
		}
	}
}

func TestInstallSkillCopies(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	home := filepath.Join(user, "managed")
	paths := []string{
		filepath.Join(home, "skills", "collab", "SKILL.md"),
		filepath.Join(home, "router-home", "skills", "collab", "SKILL.md"),
	}
	install := func(force bool) {
		t.Helper()
		if err := Install(home, force); err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			data, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(data, Collab) {
				t.Fatalf("incorrect skill copy at %s: %v", path, err)
			}
			info, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
				t.Fatalf("incorrect skill file: %v", info.Mode())
			}
			for dir := filepath.Dir(path); dir != user; dir = filepath.Dir(dir) {
				info, err := os.Lstat(dir)
				if err != nil || info.Mode() != os.ModeDir|0700 {
					t.Fatalf("incorrect skill directory: %s, %v", dir, err)
				}
			}
		}
	}
	install(false)
	if err := os.Remove(paths[1]); err != nil {
		t.Fatal(err)
	}
	install(false)
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("custom skill"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := Install(home, false); err == nil || err.Error() != "user-modified collaboration skill" {
			t.Fatalf("modified copy accepted: %v", err)
		}
		install(true)
	}
	for _, path := range []string{filepath.Join(user, ".codex"), filepath.Join(home, "worker-home")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected installation path: %s (%v)", path, err)
		}
	}
}
