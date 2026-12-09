// This file locates literal Goa declarations in the saved Go syntax.
package controlplane

import (
	"go/ast"
	"go/token"
	"go/types"
	"strconv"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// studioGoaDSL is the import that owns Service, Method, Type, and ResultType.
const studioGoaDSL = "goa.design/goa/v3/dsl"

// goaSourceImports names the aliases under which one file reads the Goa DSL.
type goaSourceImports struct {
	// aliases holds explicit or default package names.
	aliases map[string]bool
	// dot permits known unqualified DSL calls when a local name does not shadow them.
	dot bool
}

// addGoaDeclarations also indexes DSL calls when the Go declaration has no
// name, as in var _ = Service("Orders", ...).
func (index *studioGoIndex) addGoaDeclarations(
	result *genhighbay.StudioSourceIndex, pkg *studioGoPackage, file *ast.File,
) {
	imports := readGoaSourceImports(file)
	if !imports.dot && len(imports.aliases) == 0 {
		return
	}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		kind := imports.callName(pkg, call)
		switch kind {
		case "Service":
			name := goaSourceName(call)
			if name == "" {
				return true
			}
			result.Services = append(result.Services, &genhighbay.GoaServiceSource{
				Name: name, Definition: index.location(call.Pos()),
				Methods: index.goaMethods(pkg, imports, call),
			})
		case "Type", "ResultType":
			name := goaSourceName(call)
			if name == "" {
				return true
			}
			typeKind := "type"
			if kind == "ResultType" {
				typeKind = "result_type"
			}
			result.Types = append(result.Types, &genhighbay.GoaTypeSource{
				Name: name, Kind: typeKind, Definition: index.location(call.Pos()),
			})
		}
		return true
	})
}

// goaMethods records methods inside the service's own declaration. A method
// supplied through an unrelated function is left to source search.
func (index *studioGoIndex) goaMethods(
	pkg *studioGoPackage, imports goaSourceImports, service *ast.CallExpr,
) []*genhighbay.GoaMethodSource {
	methods := []*genhighbay.GoaMethodSource{}
	if len(service.Args) < 2 {
		return methods
	}
	declare, ok := service.Args[1].(*ast.FuncLit)
	if !ok {
		return methods
	}
	for _, statement := range declare.Body.List {
		expression, ok := statement.(*ast.ExprStmt)
		if !ok {
			continue
		}
		call, ok := expression.X.(*ast.CallExpr)
		if !ok || imports.callName(pkg, call) != "Method" {
			continue
		}
		if name := goaSourceName(call); name != "" {
			methods = append(methods, &genhighbay.GoaMethodSource{
				Name: name, Definition: index.location(call.Pos()),
			})
		}
	}
	return methods
}

// goaSourceName reads a literal declaration name. Computed names are searchable
// source but do not get an inferred declaration link.
func goaSourceName(call *ast.CallExpr) string {
	if len(call.Args) == 0 {
		return ""
	}
	literal, ok := call.Args[0].(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return ""
	}
	name, err := strconv.Unquote(literal.Value)
	if err != nil {
		return ""
	}
	return name
}

// readGoaSourceImports identifies the DSL in the file's own import declarations.
func readGoaSourceImports(file *ast.File) goaSourceImports {
	imports := goaSourceImports{aliases: make(map[string]bool)}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath != studioGoaDSL {
			continue
		}
		switch {
		case spec.Name == nil:
			imports.aliases["dsl"] = true
		case spec.Name.Name == ".":
			imports.dot = true
		case spec.Name.Name != "_":
			imports.aliases[spec.Name.Name] = true
		}
	}
	return imports
}

// callName follows a file's Goa import and refuses local names that shadow it.
func (imports goaSourceImports) callName(pkg *studioGoPackage, call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		if imports.dot && pkg.info.Uses[fn] == nil && pkg.checked.Scope().Lookup(fn.Name) == nil {
			return fn.Name
		}
	case *ast.SelectorExpr:
		alias, ok := fn.X.(*ast.Ident)
		if !ok || !imports.aliases[alias.Name] {
			return ""
		}
		if name, ok := pkg.info.Uses[alias].(*types.PkgName); ok && name.Imported().Path() == studioGoaDSL {
			return fn.Sel.Name
		}
	}
	return ""
}
