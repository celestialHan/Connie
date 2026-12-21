package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func makeDir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRepository(t *testing.T) {
	rules := repositoryRules{
		Root:              entries{Files: []string{"README.md"}, Dirs: []string{".github", "docs", "scripts", "cmd", "internal", "skills", "web"}},
		LocalIgnoredDirs:  []string{"node_modules"},
		LocalIgnoredFiles: []string{"*.tmp"},
		Managed: map[string]entries{
			"docs":         {Files: []string{"architecture.md"}},
			"internal":     {Dirs: []string{"cli"}},
			"internal/cli": {Files: []string{"AGENTS.md"}},
		},
	}
	cases := []struct {
		name string
		edit func(t *testing.T, root string)
		want string
	}{
		{name: "main checkout"},
		{name: "allowed agent context", edit: func(t *testing.T, root string) {
			writeFile(t, filepath.Join(root, "internal", "cli", "AGENTS.md"))
		}},
		{name: "mixed-case agent context", edit: func(t *testing.T, root string) {
			writeFile(t, filepath.Join(root, "internal", "cli", "Agents.md"))
		}, want: "use AGENTS.md"},
		{name: "lowercase agent context", edit: func(t *testing.T, root string) {
			writeFile(t, filepath.Join(root, "internal", "cli", "agents.md"))
		}, want: "use AGENTS.md"},
		{name: "local files", edit: func(t *testing.T, root string) {
			makeDir(t, filepath.Join(root, "node_modules"))
			writeFile(t, filepath.Join(root, "scratch.tmp"))
		}},
		{name: "worktree git file", edit: func(t *testing.T, root string) {
			metadata := filepath.Join(t.TempDir(), "git")
			if err := os.Rename(filepath.Join(root, ".git"), metadata); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: "+metadata+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "root note", edit: func(t *testing.T, root string) {
			writeFile(t, filepath.Join(root, "notes.md"))
		}, want: `"notes.md"`},
		{name: "removed local directory", edit: func(t *testing.T, root string) {
			makeDir(t, filepath.Join(root, "local"))
		}, want: `"local"`},
		{name: "tracked ignored directory", edit: func(t *testing.T, root string) {
			makeDir(t, filepath.Join(root, "node_modules"))
			writeFile(t, filepath.Join(root, "node_modules", "index.js"))
			git(t, root, "add", "-f", "node_modules/index.js")
		}, want: `"node_modules/index.js" is tracked`},
		{name: "tracked ignored file", edit: func(t *testing.T, root string) {
			writeFile(t, filepath.Join(root, "scratch.tmp"))
			git(t, root, "add", "-f", "scratch.tmp")
		}, want: `"scratch.tmp" is tracked`},
		{name: "symlink in place of allowed file", edit: func(t *testing.T, root string) {
			path := filepath.Join(root, "docs", "architecture.md")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			symlink(t, "../README.md", path)
		}, want: `"docs/architecture.md" (L`},
		{name: "symlink in place of local directory", edit: func(t *testing.T, root string) {
			symlink(t, "docs", filepath.Join(root, "node_modules"))
		}, want: `"node_modules" (L`},
		{name: "unlisted docs file", edit: func(t *testing.T, root string) {
			writeFile(t, filepath.Join(root, "docs", "scratch.md"))
		}, want: `"docs/scratch.md"`},
		{name: "unlisted docs directory", edit: func(t *testing.T, root string) {
			makeDir(t, filepath.Join(root, "docs", "nested"))
		}, want: `"docs/nested"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			git(t, root, "init", "-q", "--template=")
			for _, dir := range rules.Root.Dirs {
				makeDir(t, filepath.Join(root, dir))
			}
			makeDir(t, filepath.Join(root, "internal", "cli"))
			writeFile(t, filepath.Join(root, "README.md"))
			writeFile(t, filepath.Join(root, "docs", "architecture.md"))
			if tc.edit != nil {
				tc.edit(t, root)
			}
			err := checkRepository(root, rules)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), rulesPath) {
				t.Fatalf("expected violation containing %q and %s, got %v", tc.want, rulesPath, err)
			}
		})
	}
}

func TestCheckRepositoryRejectsIncorrectAgentContextAllowlist(t *testing.T) {
	cases := map[string]repositoryRules{
		"root": {Root: entries{Files: []string{"Agents.md"}}},
		"managed": {Managed: map[string]entries{
			"internal/cli": {Files: []string{"agents.md"}},
		}},
	}
	for name, rules := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			git(t, root, "init", "-q", "--template=")
			err := checkRepository(root, rules)
			if err == nil || !strings.Contains(err.Error(), "use AGENTS.md") || !strings.Contains(err.Error(), rulesPath) {
				t.Fatalf("expected violation containing AGENTS.md and %s, got %v", rulesPath, err)
			}
		})
	}
}
