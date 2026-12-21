package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"connie/internal/infra/privatefs"
)

func TestBindingImportsLegacyStateOnlyOnce(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(home, "daemon.db")
	db, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir := filepath.Join(home, "sessions", "daemon", "cs_old")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	old := Binding{Session: "cs_old", Origin: "http://127.0.0.1:8788", Space: "project", Worker: "worker",
		Mode: "cooperative", State: "attached", Registration: "secret", Epoch: 4, Task: "task", Claim: "claim", Seq: 3,
		Pending: json.RawMessage(`{"request_id":"stable","kind":"result","seq":4}`)}
	if err := privatefs.WriteJSON(filepath.Join(dir, "binding.json"), old); err != nil {
		t.Fatal(err)
	}
	b, err := db.ReadBinding(home, "daemon", old.Session)
	if err != nil || !reflect.DeepEqual(b, old) {
		t.Fatalf("migration: %+v %v", b, err)
	}
	b.State = "detached"
	b.Pending = nil
	if err := db.SaveBinding("daemon", b); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.ReadBinding(home, "daemon", old.Session)
	if err != nil || !reflect.DeepEqual(got, b) {
		t.Fatalf("legacy file replaced current state: %+v %v", got, err)
	}
	if other, err := reopened.ReadBinding(home, "other", old.Session); err != nil || other.Session != "" {
		t.Fatal("binding crossed daemon identity")
	}
}
