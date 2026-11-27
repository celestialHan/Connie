package privatefs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLockExcludesConcurrentClients(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	held, err := Lock(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	result := make(chan error, 1)
	go func() {
		lock, err := Lock(path, false)
		if lock != nil {
			_ = lock.Close()
		}
		result <- err
	}()
	if err := <-result; !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock returned %v", err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	lock, err := Lock(path, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = lock.Close()
}

func TestPrivateFileRejectsUnsafeFiles(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "private")
	if err := os.WriteFile(target, nil, 0644); err != nil {
		t.Fatal(err)
	}
	reject := func(path string, tighten bool) {
		t.Helper()
		file, err := Open(path, os.O_RDONLY, tighten)
		if err == nil {
			_ = file.Close()
			t.Fatalf("opened unsafe file %s", path)
		}
	}
	reject(target, false)
	symlink := filepath.Join(dir, "symlink")
	if err := os.Symlink(target, symlink); err != nil {
		t.Fatal(err)
	}
	reject(symlink, true)
	hardlink := filepath.Join(dir, "hardlink")
	if err := os.Link(target, hardlink); err != nil {
		t.Fatal(err)
	}
	reject(hardlink, true)
	reject(target, true)
}
