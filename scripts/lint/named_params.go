package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func checkNamedParams(root string, localDirs []string) error {
	var diagnostics []string
	err := fs.WalkDir(os.DirFS(root), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && (path == ".git" || slices.Contains(localDirs, path)) {
			return fs.SkipDir
		}
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".go" {
			return nil
		}
		source, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return err
		}
		found, err := namedParamDiagnostics(path, source)
		diagnostics = append(diagnostics, found...)
		return err
	})
	if err != nil {
		return err
	}
	if len(diagnostics) > 0 {
		return fmt.Errorf("Go parameter naming violations (%d):\n%s", len(diagnostics), strings.Join(diagnostics, "\n"))
	}
	return nil
}

func namedParamDiagnostics(path string, source []byte) ([]string, error) {
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, path, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var diagnostics []string
	ast.PreorderStack(file, nil, func(node ast.Node, stack []ast.Node) bool {
		signature, ok := node.(*ast.FuncType)
		if !ok {
			return true
		}
		report := func(pos token.Pos, index int, reason string) {
			diagnostics = append(diagnostics, fmt.Sprintf("%s: %s: parameter %d %s",
				positions.PositionFor(pos, false), signatureName(signature, stack), index, reason))
		}
		index := 0
		for _, field := range signature.Params.List {
			if len(field.Names) == 0 {
				index++
				report(field.Pos(), index, "is anonymous")
			}
			for _, name := range field.Names {
				index++
				if name.Name == "_" {
					report(name.Pos(), index, "uses the blank identifier _")
				}
			}
		}
		return true
	})
	return diagnostics, nil
}

func signatureName(signature *ast.FuncType, stack []ast.Node) string {
	for i := len(stack) - 1; i >= 0; i-- {
		switch parent := stack[i].(type) {
		case *ast.FuncDecl:
			return parent.Name.Name
		case *ast.TypeSpec:
			return parent.Name.Name
		case *ast.Field:
			if parent.Type == signature && len(parent.Names) > 0 {
				return parent.Names[0].Name
			}
		case *ast.FuncLit:
			if parent.Type == signature {
				return "function literal"
			}
		}
	}
	return "function type"
}
