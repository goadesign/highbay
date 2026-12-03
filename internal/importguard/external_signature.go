// This file derives an external client interface from its Go declarations.
// Candidate implementation code can be temporarily invalid during generation.
package importguard

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"

	"golang.org/x/tools/go/packages"
)

// signatureImports resolves names from Go's actual package identities, even
// if their package clause and the last path segment differ.
type signatureImports map[string]*packages.Package

// Import provides the declarations of an imported package to Go's checker.
func (imports signatureImports) Import(path string) (*types.Package, error) {
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	pkg := imports[path]
	if pkg == nil {
		return nil, fmt.Errorf("could not resolve package %q", path)
	}
	if len(pkg.Errors) != 0 {
		return nil, pkg.Errors[0]
	}
	return pkg.Types, nil
}

// externalSignaturePackage checks Go declarations without compiling the
// external package. It accepts an expired implementation reference, such as
// an adapter that still names yesterday's generated payload, but refuses an
// unresolved reference in Client or any declaration reached by Client.
func externalSignaturePackage(
	ctx context.Context, dir string, env []string, pkg *packages.Package,
) (*types.Package, error) {
	if len(pkg.GoFiles) == 0 {
		return nil, errors.New("no Go source files are selected for the external client package")
	}
	position := token.NewFileSet()
	files := make([]*ast.File, 0, len(pkg.GoFiles))
	paths := make(map[string]bool)
	for _, name := range pkg.GoFiles {
		file, err := parser.ParseFile(position, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, spec := range file.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return nil, err
			}
			if path != "unsafe" && path != "C" && (spec.Name == nil || spec.Name.Name != "_") {
				paths[path] = true
			}
		}
		files = append(files, file)
	}
	imports := make(signatureImports, len(paths))
	if len(paths) != 0 {
		loaded, err := loadGoPackages(ctx, dir, env, slices.Sorted(maps.Keys(paths))...)
		if err != nil {
			return nil, err
		}
		for _, dependency := range loaded {
			imports[dependency.PkgPath] = dependency
		}
	}
	info := &types.Info{Defs: make(map[*ast.Ident]types.Object), Uses: make(map[*ast.Ident]types.Object)}
	var diagnostics []types.Error
	config := &types.Config{
		Importer: imports, Sizes: pkg.TypesSizes, IgnoreFuncBodies: true, DisableUnusedImportCheck: true,
		Error: func(err error) {
			var diagnostic types.Error
			if errors.As(err, &diagnostic) {
				diagnostics = append(diagnostics, diagnostic)
			}
		},
	}
	if pkg.Module.GoVersion != "" {
		config.GoVersion = "go" + pkg.Module.GoVersion
	}
	checked, err := config.Check(pkg.PkgPath, position, files, info)
	if err == nil {
		return checked, nil
	}
	if checked == nil || checked.Scope().Lookup("Client") == nil {
		return nil, err
	}
	closure := clientSignatureDeclarations(checked.Scope().Lookup("Client"), info, files)
	for _, diagnostic := range diagnostics {
		for _, decl := range closure {
			if decl.Pos() <= diagnostic.Pos && diagnostic.Pos <= decl.End() {
				return nil, diagnostic
			}
		}
	}
	return checked, nil
}

// clientSignatureDeclarations follows checked symbol references from Client
// into other declarations of the same package. A field or method name is a
// declaration, so it cannot accidentally select an unrelated package symbol.
func clientSignatureDeclarations(client types.Object, info *types.Info, files []*ast.File) []ast.Node {
	declared := make(map[types.Object]ast.Node)
	for _, file := range files {
		for _, declaration := range file.Decls {
			switch d := declaration.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						declared[info.Defs[s.Name]] = s
					case *ast.ValueSpec:
						for _, name := range s.Names {
							declared[info.Defs[name]] = d
						}
					}
				}
			case *ast.FuncDecl:
				declared[info.Defs[d.Name]] = d.Type
			}
		}
	}
	var scope []ast.Node
	visited := make(map[ast.Node]bool)
	var visit func(types.Object)
	visit = func(symbol types.Object) {
		if symbol == nil {
			return
		}
		node := declared[symbol]
		if node == nil || visited[node] {
			return
		}
		visited[node] = true
		scope = append(scope, node)
		ast.Inspect(node, func(child ast.Node) bool {
			if ident, ok := child.(*ast.Ident); ok {
				visit(info.Uses[ident])
			}
			return true
		})
	}
	visit(client)
	return scope
}
