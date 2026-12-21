package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	pathpkg "path"
	"strconv"
	"strings"
)

func within(name, prefix string) bool {
	return name == prefix || strings.HasPrefix(name, prefix+"/")
}

var forbiddenImports = importBoundaries()

func importBoundaries() map[string][]string {
	rules := map[string][]string{
		"internal/daemon/outbox": {"connie/" + teamDirectory},
		"internal/cli":           {"connie/internal/daemon/store", "connie/" + teamDirectory},
		runtimeDirectory: {
			"connie/" + teamDirectory, "connie/internal/daemon/model", "connie/internal/ipc", "connie/internal/daemon/prompt",
		},
		"internal/infra":                 {"connie/internal/cli", "connie/internal/runtime", "connie/internal/server"},
		"internal/runtime":               {"connie/internal/cli", "connie/internal/server"},
		"internal/server":                {"connie/internal/cli", "connie/internal/runtime"},
		"internal/server/dal":            {"connie/internal/server/service", "connie/internal/server/handler"},
		"internal/server/handler/api.go": {"connie/internal/server/service"},
		"internal/server/handler":        {"connie/internal/server/dal", "database/sql", "modernc.org/sqlite"},
		"internal/server/service":        {"connie/internal/server/handler", "database/sql", "modernc.org/sqlite"},
	}
	for _, dir := range []string{"internal/daemon", "internal/identity", "internal/ipc", "internal/serverapi"} {
		rules[dir] = []string{"connie/internal/cli", "connie/internal/runtime", "connie/internal/server"}
		rules["internal/server"] = append(rules["internal/server"], "connie/"+dir)
		rules["internal/infra"] = append(rules["internal/infra"], "connie/"+dir)
	}
	for _, dir := range []string{"internal/ipc", "internal/serverapi"} {
		rules[dir] = append(rules[dir], "connie/internal/daemon")
	}
	// Shared protocol rules may use basic packages, never endpoint implementations.
	rules["internal/protocol"] = append([]string{}, rules["internal/infra"]...)
	rules["internal/infra"] = append(rules["internal/infra"], "connie/internal/protocol")
	return rules
}

func forbiddenImport(path, target string) bool {
	// The integration fixture starts the real server in-process.
	if pathpkg.Dir(path) == "internal/daemon/daemontest" && strings.HasSuffix(path, "_test.go") && target == "connie/internal/server" {
		return false
	}
	if within(path, teamDirectory) && pathpkg.Dir(path) != teamDirectory && target == "connie/"+teamDirectory {
		return true
	}
	if !within(path, teamDirectory) && strings.HasPrefix(target, "connie/"+teamDirectory+"/") {
		return true
	}
	if strings.HasPrefix(target, "connie/"+runtimeDirectory+"/") && !within(path, runtimeDirectory) {
		return true
	}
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

func importDiagnostics(path string, source []byte) ([]string, error) {
	positions := token.NewFileSet()
	mode := parser.ImportsOnly
	teamRoot := pathpkg.Dir(path) == teamDirectory
	runtimeRoot := pathpkg.Dir(path) == runtimeDirectory && !strings.HasSuffix(path, "_test.go")
	serverModule := within(path, serviceDirectory) && !strings.HasSuffix(path, "_test.go")
	if teamRoot || runtimeRoot || serverModule {
		mode = 0
	}
	file, err := parser.ParseFile(positions, path, source, mode)
	if err != nil {
		return nil, err
	}
	var diagnostics []string
	if serverModule {
		diagnostics = checkServerService(path, positions, file)
	} else if teamRoot {
		diagnostics = checkTeamService(path, positions, file)
	} else if runtimeRoot {
		diagnostics = checkRuntimeService(path, positions, file)
	}

	for _, spec := range file.Imports {
		target, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		pos := positions.PositionFor(spec.Path.Pos(), false)
		switch {
		case teamRoot && isRoleImport(target):
			if path != teamDirectory+"/service.go" || target != routerPackage && target != workerPackage {
				diagnostics = append(diagnostics, fmt.Sprintf("%s: role import %q forbidden outside service.go constructors", pos, target))
				continue
			}
			diagnostics = append(diagnostics, checkTeamFactory(target, positions, file, spec, pos)...)
		case forbiddenImport(path, target):
			diagnostics = append(diagnostics, fmt.Sprintf("%s: forbidden import %q across package boundaries", pos, target))
		}
	}
	return diagnostics, nil
}

func checkImportBoundaries(root string) error {
	var diagnostics []string
	tree := os.DirFS(root)
	err := fs.WalkDir(tree, "internal", func(path string, entry fs.DirEntry, err error) error {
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
		if within(path, serviceDirectory) && !strings.HasSuffix(path, "_test.go") {
			dir := pathpkg.Dir(path)
			if dir == serviceDirectory {
				return fmt.Errorf("%s: put source in a service module", path)
			}
			if _, err := fs.Stat(tree, dir+"/service.go"); err != nil {
				return fmt.Errorf("%s: missing service.go", dir)
			}
		}
		source, err := fs.ReadFile(tree, path)
		if err != nil {
			return err
		}
		found, err := importDiagnostics(path, source)
		diagnostics = append(diagnostics, found...)
		return err
	})
	if err != nil {
		return err
	}
	if len(diagnostics) > 0 {
		return fmt.Errorf("Go import boundary violations (%d):\n%s", len(diagnostics), strings.Join(diagnostics, "\n"))
	}
	return nil
}
