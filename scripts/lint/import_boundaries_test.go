package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		dir, declaration, want string
	}{
		{"pkg/x", `"connie/internal/cli"`, "forbidden"},
		{"pkg", `"connie/internal/local/host"`, "forbidden"},
		{"pkg", `"connie/internal/server"`, "forbidden"},
		{"local", `"connie/internal/cli/home"`, "forbidden"},
		{"local/daemon", `"connie/internal/server/service"`, "forbidden"},
		{"server/dal", `"connie/internal/local"`, "forbidden"},
		{"server/dal/mock", `"connie/internal/server/handler"`, "forbidden"},
		{"server/dal", `"connie/internal/server/service/im"`, "forbidden"},
		{"server/service", `"connie/internal/server/handler/mock"`, "forbidden"},
		{"server/handler", `"connie/internal/server/dal"`, "inject"},
		{"server/handler/mock", `alias "connie/internal/server/dal/mock"`, "inject"},
		{"server/handler/im/feishuim", `_ "modernc.org/sqlite"`, "inject"},
		{"server/service/space", `. "database/\x73ql"`, "inject"},
		{"server/service", "`connie/internal/server/dal`", "inject"},
		{"server/handler", `"connie/internal/server/dallas"`, ""},
		{"server/handler", `"connie/internal/server/service"`, ""},
		{"server/dal", `"database/sql"`, ""},
		{"cli", `"connie/internal/server"`, ""},
	} {
		path := "internal/" + tc.dir + "/example_test.go"
		source := []byte("package example\nimport " + tc.declaration)
		found, storage, err := importDiagnostics(path, source, false)
		if err != nil || storage != (tc.want == "inject") ||
			(tc.want == "" && len(found) != 0) ||
			(tc.want != "" && (len(found) != 1 || !strings.Contains(found[0], path+":2:") || !strings.Contains(found[0], tc.want))) {
			t.Errorf("%s %s: got %v, storage=%v, err=%v, want %q", path, tc.declaration, found, storage, err, tc.want)
		}
	}
}

func TestImportRatchet(t *testing.T) {
	t.Setenv("CONNIE_LINT_BASE", "")
	root := t.TempDir()
	git(t, root, "init", "-q", "--template=")
	write := func(path, content string) {
		file := filepath.Join(root, path)
		makeDir(t, filepath.Dir(file))
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() {
		git(t, root, "add", ".")
		git(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "baseline")
	}
	check := func(want string) {
		t.Helper()
		err := checkImportBoundaries(root)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("got %v, want %q", err, want)
		}
	}
	const old = "internal/server/service/old.go"
	const fresh = "internal/server/service/new_windows_test.go"
	const storage = "//go:build windows\n\npackage service\nimport \"database/sql\"\n"
	write(old, storage)
	commit()
	write(importRatchet, `["`+old+`"]`)
	check("")
	commit()
	check("")
	write(old, storage+"import \"connie/internal/local/host\"\n")
	check("forbidden import")
	write(importRatchet, `["`+old+`","`+old+`"]`)
	check("duplicate entry")
	write(importRatchet, `["`+old+`"]`)
	write(old, "package service")
	check("remove stale entry")
	if err := os.Remove(filepath.Join(root, old)); err != nil {
		t.Fatal(err)
	}
	check("remove stale entry")
	write(importRatchet, "[]")
	check("")
	write(fresh, storage)
	check(fresh + ":4:")
	write(importRatchet, `["`+fresh+`"]`)
	check("new exception")
	commit()
	t.Setenv("CONNIE_LINT_BASE", "HEAD^")
	check("new exception")
	t.Setenv("CONNIE_LINT_BASE", "HEAD^^")
	check("new exception")
}

func TestImportBoundariesRejectGoSymlink(t *testing.T) {
	root := t.TempDir()
	makeDir(t, filepath.Join(root, filepath.Dir(importRatchet)))
	if err := os.WriteFile(filepath.Join(root, importRatchet), []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	const link = "internal/server/service/space/probe.go"
	makeDir(t, filepath.Join(root, filepath.Dir(link)))
	target := filepath.Join(root, "source.txt")
	if err := os.WriteFile(target, []byte("package space\nimport _ \"database/sql\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	symlink(t, target, filepath.Join(root, link))
	if err := checkImportBoundaries(root); err == nil || !strings.Contains(err.Error(), link+": Go source symlinks are forbidden") {
		t.Fatalf("expected symlink rejection for %s, got %v", link, err)
	}
}
