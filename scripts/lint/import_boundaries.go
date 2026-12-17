package main

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const importRatchet = ".github/lint/import-boundaries.json"

func within(name, prefix string) bool {
	return name == prefix || strings.HasPrefix(name, prefix+"/")
}

var forbiddenImports = map[string][]string{
	"internal/pkg":            {"connie/internal/cli", "connie/internal/local", "connie/internal/server"},
	"internal/local":          {"connie/internal/cli", "connie/internal/server"},
	"internal/server":         {"connie/internal/local"},
	"internal/server/dal":     {"connie/internal/server/service", "connie/internal/server/handler"},
	"internal/server/service": {"connie/internal/server/handler"},
}

func forbiddenImport(path, target string) bool {
	for dir, packages := range forbiddenImports {
		if within(path, dir) {
			for _, pkg := range packages {
				if within(target, pkg) {
					return true
				}
			}
		}
	}
	return false
}

func storageImport(path, target string) bool {
	return (within(path, "internal/server/handler") || within(path, "internal/server/service")) &&
		(within(target, "connie/internal/server/dal") || within(target, "database/sql") || within(target, "modernc.org/sqlite"))
}

func importDiagnostics(path string, source []byte, listed bool) ([]string, bool, error) {
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, path, source, parser.ImportsOnly)
	if err != nil {
		return nil, false, err
	}
	var diagnostics []string
	hasStorage := false
	for _, spec := range file.Imports {
		target, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", path, err)
		}
		pos := positions.PositionFor(spec.Path.Pos(), false)
		switch {
		case forbiddenImport(path, target):
			diagnostics = append(diagnostics, fmt.Sprintf("%s: forbidden import %q across package boundaries", pos, target))
		case storageImport(path, target):
			hasStorage = true
			if !listed {
				diagnostics = append(diagnostics, fmt.Sprintf("%s: inject a storage interface instead of importing %q", pos, target))
			}
		}
	}
	return diagnostics, hasStorage, nil
}

func checkImportBoundaries(root string) error {
	data, err := os.ReadFile(filepath.Join(root, importRatchet))
	if err != nil {
		return err
	}
	var paths []string
	if err := json.Unmarshal(data, &paths); err != nil {
		return fmt.Errorf("%s: %w", importRatchet, err)
	}
	listed := make(map[string]bool, len(paths))
	for _, path := range paths {
		if listed[path] {
			return fmt.Errorf("%s: duplicate entry %s", importRatchet, path)
		}
		listed[path] = true
	}
	var diagnostics []string
	tree := os.DirFS(root)
	err = fs.WalkDir(tree, "internal", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: Go source symlinks are forbidden", path)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		source, err := fs.ReadFile(tree, path)
		if err != nil {
			return err
		}
		found, storage, err := importDiagnostics(path, source, listed[path])
		diagnostics = append(diagnostics, found...)
		if storage {
			delete(listed, path)
		}
		return err
	})
	if err != nil {
		return err
	}
	for _, path := range paths {
		if listed[path] {
			diagnostics = append(diagnostics, fmt.Sprintf("%s: remove stale entry %s", importRatchet, path))
		}
	}
	if len(diagnostics) > 0 {
		return fmt.Errorf("Go import boundary violations (%d):\n%s", len(diagnostics), strings.Join(diagnostics, "\n"))
	}
	return checkRatchetGrowth(root, paths)
}

// Compare paths, not counts: retiring one file cannot fund a new exception.
func checkRatchetGrowth(root string, paths []string) error {
	base := os.Getenv("CONNIE_LINT_BASE")
	if base == "" {
		base = "HEAD"
	}
	tree, err := exec.Command("git", "-C", root, "ls-tree", base, "--", importRatchet).Output()
	if err != nil {
		return fmt.Errorf("read import baseline %s: %w", base, err)
	}
	var previous []string
	if len(tree) > 0 {
		data, err := exec.Command("git", "-C", root, "show", base+":"+importRatchet).Output()
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &previous); err != nil {
			return err
		}
	}
	for _, path := range paths {
		if len(tree) == 0 {
			// First adoption: verify each exception against the original source.
			source, err := exec.Command("git", "-C", root, "show", base+":"+path).Output()
			if err == nil {
				_, storage, err := importDiagnostics(path, source, true)
				if err == nil && storage {
					continue
				}
			}
		} else if slices.Contains(previous, path) {
			continue
		}
		return fmt.Errorf("%s: new exception %s is not allowed relative to %s", importRatchet, path, base)
	}
	return nil
}
