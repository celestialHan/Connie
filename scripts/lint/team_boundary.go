package main

import (
	"fmt"
	"go/ast"
	"go/token"
)

const (
	teamDirectory = "internal/daemon/team"
	routerPackage = "connie/" + teamDirectory + "/router"
	workerPackage = "connie/" + teamDirectory + "/worker"
)

func isRoleImport(target string) bool {
	return within(target, routerPackage) || within(target, workerPackage)
}

// The only permitted reference to the concrete implementation is a constructor
// returned directly as its role interface. A local variable would infer the concrete type.
func checkTeamFactory(target string, positions *token.FileSet, file *ast.File, spec *ast.ImportSpec, pos token.Position) []string {
	name, contract := "router", "role"
	if target == workerPackage {
		name, contract = "worker", "workerRole"
	}
	if spec.Name != nil {
		name = spec.Name.Name
	}
	if name == "." || name == "_" {
		return []string{fmt.Sprintf("%s: the Team factory requires a named import", pos)}
	}
	var diagnostics []string
	ast.PreorderStack(file, nil, func(node ast.Node, stack []ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := selector.X.(*ast.Ident)
		if !ok || pkg.Name != name || pkg.Obj != nil {
			return true
		}
		if selector.Sel.Name != "New" || !returnsRole(selector, stack, contract) {
			diagnostics = append(diagnostics, fmt.Sprintf("%s: return %s.New(...) directly as %s and call the role through its interface", positions.PositionFor(selector.Pos(), false), name, contract))
		}
		return true
	})
	return diagnostics
}

func returnsRole(selector *ast.SelectorExpr, stack []ast.Node, contract string) bool {
	if len(stack) < 4 {
		return false
	}
	call, ok := stack[len(stack)-1].(*ast.CallExpr)
	if !ok || call.Fun != selector {
		return false
	}
	ret, ok := stack[len(stack)-2].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 || ret.Results[0] != call {
		return false
	}
	fn, ok := stack[len(stack)-4].(*ast.FuncDecl)
	return ok && returnsContract(fn, contract)
}

func returnsContract(fn *ast.FuncDecl, contract string) bool {
	if fn.Type.Results.NumFields() != 1 {
		return false
	}
	name, ok := fn.Type.Results.List[0].Type.(*ast.Ident)
	return ok && name.Name == contract
}

// Returning the concrete type would expose methods outside team.Service
// even when the implementation itself is unexported.
func checkTeamService(path string, positions *token.FileSet, file *ast.File) []string {
	var diagnostics []string
	report := func(id *ast.Ident, message string) {
		diagnostics = append(diagnostics, fmt.Sprintf("%s: %s", positions.PositionFor(id.Pos(), false), message))
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				t, ok := spec.(*ast.TypeSpec)
				if !ok || !t.Name.IsExported() {
					continue
				}
				_, iface := t.Type.(*ast.InterfaceType)
				if t.Name.Name == "Service" && !iface {
					report(t.Name, "team.Service must be an interface")
				} else if iface && path != teamDirectory+"/service.go" {
					report(t.Name, "declare Team service interfaces in service.go")
				}
				if isServiceImpl(t.Type) {
					report(t.Name, "do not export the Team service implementation")
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name == "New" {
				if path != teamDirectory+"/service.go" || !returnsService(d) {
					report(d.Name, "team.New must return the Service interface in service.go")
				}
			} else if d.Name.IsExported() && d.Type.Results != nil {
				for _, result := range d.Type.Results.List {
					if isServiceImpl(result.Type) {
						report(d.Name, "return a Team interface instead of the service implementation")
					}
				}
			}
		}
	}
	return diagnostics
}

// An optional cleanup function belongs to the caller that owns the service.
func returnsService(fn *ast.FuncDecl) bool {
	if returnsContract(fn, "Service") {
		return true
	}
	results := fn.Type.Results
	if results.NumFields() != 2 || len(results.List) != 2 {
		return false
	}
	name, ok := results.List[0].Type.(*ast.Ident)
	cleanup, fnOK := results.List[1].Type.(*ast.FuncType)
	return ok && name.Name == "Service" && fnOK && cleanup.Params.NumFields() == 0 && cleanup.Results.NumFields() == 0
}

func isServiceImpl(expr ast.Expr) bool {
	expr = ast.Unparen(expr)
	if ptr, ok := expr.(*ast.StarExpr); ok {
		expr = ast.Unparen(ptr.X)
	}
	name, ok := expr.(*ast.Ident)
	return ok && name.Name == "service"
}
