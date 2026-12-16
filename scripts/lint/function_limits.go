package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
)

type functionLimit struct {
	path, name string
	lines      int
}

// funlen reports only the statement count when both thresholds are exceeded.
// Pin the full declaration span independently, including comments and blank lines.
var functionLimits = []functionLimit{
	{"internal/cli/collaboration.go", "collaboration", 310},
	{"internal/cli/native.go", "native", 230},
	{"internal/cli/session.go", "localSession", 400},
	{"internal/local/daemon/daemon.go", "recover", 196},
	{"internal/local/daemon/daemon.go", "deliver", 130},
	{"internal/local/daemon/run.go", "Run", 210},
	{"internal/local/daemon/session.go", "coop", 160},
	{"internal/local/host/exec.go", "execTurn", 153},
	{"internal/server/handler/collab_http.go", "serveCollab", 208},
	{"internal/server/service/collab.go", "Execute", 162},
	{"internal/server/service/member/collab.go", "Issue", 169},
	{"internal/server/service/member/collab.go", "Claim", 149},
	{"internal/server/service/space/collab.go", "SpaceOperation", 155},
}

func checkFunctionLimits(root string, limits []functionLimit) error {
	var diagnostics []string
	for _, limit := range limits {
		positions := token.NewFileSet()
		file, err := parser.ParseFile(positions, filepath.Join(root, limit.path), nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		var match *ast.FuncDecl
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != limit.name {
				continue
			}
			if match != nil {
				return fmt.Errorf("%s: ambiguous function ratchet for %s", limit.path, limit.name)
			}
			match = fn
		}
		if match == nil || match.Body == nil || ast.IsGenerated(file) {
			diagnostics = append(diagnostics, fmt.Sprintf("%s: remove stale function ratchet for %s", limit.path, limit.name))
			continue
		}
		start := positions.PositionFor(match.Pos(), false).Line
		lines := positions.PositionFor(match.End(), false).Line - start + 1
		switch {
		case lines > limit.lines:
			diagnostics = append(diagnostics, fmt.Sprintf("%s:%d: %s has %d lines, exceeds ratchet limit %d", limit.path, start, limit.name, lines, limit.lines))
		case lines < limit.lines:
			diagnostics = append(diagnostics, fmt.Sprintf("%s:%d: lower %s ratchet from %d to %d lines or remove it if funlen passes", limit.path, start, limit.name, limit.lines, lines))
		}
	}
	if len(diagnostics) > 0 {
		return fmt.Errorf("Go function length violations:\n%s", strings.Join(diagnostics, "\n"))
	}
	return nil
}
