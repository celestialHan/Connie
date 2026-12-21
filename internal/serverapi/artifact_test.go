package serverapi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArtifactRejectsManagedCredentialPathsAndAliases(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "managed[fixture]")
	for _, name := range []string{
		"data/daemon.db", "data/daemon.db-wal", "config/identity.json", "runtime/auth/profile", "run/credential/private",
		"run/daemon-token", "worker-home/auth.json", "sessions/daemon/cs_test/binding.json", "sessions/cs_legacy/binding.json", "data/workspace/config/result.txt",
	} {
		filename := filepath.Join(home, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	dbAlias := filepath.Join(root, "database-hardlink")
	if err := os.Link(filepath.Join(home, "data", "daemon.db"), dbAlias); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "hardlink")
	if err := os.Link(filepath.Join(home, "run", "daemon-token"), link); err != nil {
		t.Fatal(err)
	}
	bindingAlias := filepath.Join(root, "binding-hardlink")
	legacyAlias := filepath.Join(root, "legacy-hardlink")
	if err := os.Link(filepath.Join(home, "sessions", "daemon", "cs_test", "binding.json"), bindingAlias); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(home, "sessions", "cs_legacy", "binding.json"), legacyAlias); err != nil {
		t.Fatal(err)
	}

	alias := filepath.Join(root, "alias")
	if err := os.Symlink(filepath.Join(home, "runtime", "auth"), alias); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(home, "config", "identity.json"),
		filepath.Join(home, "runtime", "auth", "profile"),
		filepath.Join(home, "run", "credential", "private"),
		filepath.Join(home, "worker-home", "auth.json"),
		filepath.Join(alias, "profile"),
		link, bindingAlias, legacyAlias, dbAlias, filepath.Join(home, "data", "daemon.db-wal"),
	} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkArtifactPath(home, path, info); err == nil {
			t.Errorf("private fixture accepted: %s", filepath.Base(path))
		}
	}
	workspaceArtifact := filepath.Join(home, "data", "workspace", "config", "result.txt")
	info, err := os.Lstat(workspaceArtifact)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkArtifactPath(home, workspaceArtifact, info); err != nil {
		t.Fatalf("workspace artifact rejected: %v", err)
	}
}
