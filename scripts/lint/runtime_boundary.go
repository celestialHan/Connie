package main

import (
	"fmt"
	"go/ast"
	"go/token"
)

const runtimeDirectory = "internal/daemon/runtime"

// Keep the connection and reminder handles opaque. Unexported receivers
// can still implement the service or a provider's private protocol.
func checkRuntimeService(path string, positions *token.FileSet, file *ast.File) []string {
	var diagnostics []string
	report := func(name *ast.Ident) {
		diagnostics = append(diagnostics, fmt.Sprintf("%s: expose runtime operations only through Service and Local in service.go, found %s", positions.PositionFor(name.Pos(), false), name.Name))
	}
	entry := path == runtimeDirectory+"/service.go"
	for _, decl := range file.Decls {
		switch item := decl.(type) {
		case *ast.FuncDecl:
			if !item.Name.IsExported() {
				continue
			}
			if item.Recv == nil {
				if !entry || item.Name.Name != "Local" || !returnsContract(item, "Service") {
					report(item.Name)
				}
				continue
			}
			receiver := ast.Unparen(item.Recv.List[0].Type)
			// Selection.Allows only evaluates configuration, without a runtime handle.
			if value, ok := receiver.(*ast.Ident); ok && value.Name == "Selection" && item.Name.Name == "Allows" {
				continue
			}
			if ptr, ok := receiver.(*ast.StarExpr); ok {
				receiver = ast.Unparen(ptr.X)
			}
			if name, ok := receiver.(*ast.Ident); ok && name.IsExported() {
				report(item.Name)
			}
		case *ast.GenDecl:
			for _, spec := range item.Specs {
				typ, ok := spec.(*ast.TypeSpec)
				if !ok || !typ.Name.IsExported() {
					continue
				}
				_, iface := ast.Unparen(typ.Type).(*ast.InterfaceType)
				if typ.Name.Name == "Service" {
					if !entry || !iface {
						report(typ.Name)
					}
				} else if iface || isServiceImpl(typ.Type) {
					report(typ.Name)
				}
			}
		}
	}
	return diagnostics
}
