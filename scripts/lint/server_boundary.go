package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"strings"
)

const serviceDirectory = "internal/server/service"

// A public operation can only be obtained through an interface. Data types
// remain shareable, but cannot provide a second set of service methods.
func checkServerService(filename string, positions *token.FileSet, file *ast.File) []string {
	var diagnostics []string
	report := func(node ast.Node, message string) {
		diagnostics = append(diagnostics, fmt.Sprintf("%s: %s", positions.Position(node.Pos()), message))
	}
	contract := path.Base(filename) == "service.go"
	interfaces := map[string]bool{}
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.TYPE {
			continue
		}
		for _, spec := range group.Specs {
			typ := spec.(*ast.TypeSpec)
			if !typ.Name.IsExported() {
				continue
			}
			if _, ok := typ.Type.(*ast.InterfaceType); ok {
				if !contract {
					report(typ, "declare public service interfaces in service.go")
				}
				interfaces[typ.Name.Name] = true
			} else if typ.Assign.IsValid() {
				report(typ, "do not export service implementation aliases")
			}
		}
	}
	if contract && !interfaces["Service"] {
		report(file.Name, "service.go must define a Service interface")
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || !fn.Name.IsExported() {
			continue
		}
		if fn.Recv != nil {
			recv := fn.Recv.List[0].Type
			if ptr, ok := recv.(*ast.StarExpr); ok {
				recv = ptr.X
			}
			if name, ok := recv.(*ast.Ident); !ok || name.IsExported() {
				report(fn, "service implementations must be private")
			}
			continue
		}
		if !contract || !serviceConstructor(fn, interfaces) {
			report(fn, "only constructors returning service interfaces may be exported in service.go")
		}
	}
	return diagnostics
}

func serviceConstructor(fn *ast.FuncDecl, interfaces map[string]bool) bool {
	name := fn.Name.Name
	if !strings.HasPrefix(name, "New") && !strings.HasPrefix(name, "Open") {
		return false
	}
	if fn.Type.Results == nil {
		return false
	}
	for index, field := range fn.Type.Results.List {
		result, ok := field.Type.(*ast.Ident)
		if !ok {
			return false
		}
		if index == 0 {
			if !interfaces[result.Name] {
				return false
			}
		} else if result.Name != "error" && result.Name != "string" {
			return false
		}
	}
	return true
}
