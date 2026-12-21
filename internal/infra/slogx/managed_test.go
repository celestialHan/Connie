package slogx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedLogRotationAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.log")
	logger := &ManagedLog{Path: path}
	before := strings.Repeat("a", MaxLogBytes)
	if _, err := logger.Write([]byte(before)); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Write([]byte("next")); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{path: "next", path + ".1": before} {
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("invalid managed log permissions: %v", err)
		}
		content, err := os.ReadFile(file)
		if err != nil || string(content) != want {
			t.Fatalf("invalid managed log contents: %v", err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".1", path); err != nil {
		t.Fatal(err)
	}
	if _, err := logger.Write([]byte("do not follow")); err == nil {
		t.Fatal("managed log followed a symlink")
	}
}
