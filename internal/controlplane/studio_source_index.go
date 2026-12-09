// This file indexes Go declarations and references using only the saved source bytes.
package controlplane

import (
	"cmp"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// studioGoPackage checks one directory and package clause together.
	studioGoPackage struct {
		// path is the package import path used for this check.
		path string
		// files contains the authored Go ASTs for this package.
		files []*ast.File
		// info holds declarations and resolved uses from the same check.
		info types.Info
		// checked preserves the objects shared by an importer and its callers.
		checked *types.Package
		// checking detects import cycles within this source read.
		checking bool
		// ambiguous marks package-level names declared in multiple saved files.
		ambiguous map[string]bool
	}

	// studioGoIndex resolves imports only within the design being indexed.
	studioGoIndex struct {
		// positions records physical Go file positions for the whole design.
		positions *token.FileSet
		// imports maps unambiguous in-project import paths to their packages.
		imports map[string]*studioGoPackage
		// packages walks source packages deterministically.
		packages []*studioGoPackage
	}
)

// Import resolves an authored package, without loading dependencies from disk
// or executing a Go command. External references remain unlinked in the view.
func (index *studioGoIndex) Import(path string) (*types.Package, error) {
	pkg := index.imports[path]
	if pkg == nil {
		return nil, fmt.Errorf("package %q is outside the authored design", path)
	}
	if pkg.checking {
		return nil, fmt.Errorf("package %q has an import cycle", path)
	}
	index.check(pkg)
	return pkg.checked, nil
}

// buildStudioSourceIndex makes links only when the checker has resolved a
// declaration in this design. A draft with syntax issues can still be read.
func buildStudioSourceIndex(
	ctx context.Context, target genhighbay.StudioSourceTarget, files map[string]string, modulePath string,
) (*genhighbay.StudioSourceIndex, error) {
	index := &studioGoIndex{positions: token.NewFileSet(), imports: make(map[string]*studioGoPackage)}
	if err := index.parse(ctx, files, modulePath); err != nil {
		return nil, err
	}
	result := &genhighbay.StudioSourceIndex{
		Target:     target,
		Symbols:    []*genhighbay.GoSourceSymbol{},
		References: []*genhighbay.GoSourceReference{},
		Services:   []*genhighbay.GoaServiceSource{},
		Types:      []*genhighbay.GoaTypeSource{},
	}

	// Resolve the actual objects before mapping names and references to links.
	definitions := make(map[types.Object]*genhighbay.GoSourceLocation)
	for _, pkg := range index.packages {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		index.check(pkg)
		for ident, object := range pkg.info.Defs {
			kind := goSymbolKind(object)
			if kind == "" || ident.Name == "_" || (object.Parent() == pkg.checked.Scope() && pkg.ambiguous[ident.Name]) {
				continue
			}
			location := index.location(ident.Pos())
			definitions[object] = location
			if object.Parent() == pkg.checked.Scope() || kind == "method" {
				result.Symbols = append(result.Symbols, &genhighbay.GoSourceSymbol{
					Name: ident.Name, Kind: kind, Definition: location,
				})
			}
		}
		for _, file := range pkg.files {
			index.addGoaDeclarations(result, pkg, file)
		}
	}

	// A use and its declaration share a checked object even across local imports.
	for _, pkg := range index.packages {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for ident, object := range pkg.info.Uses {
			if definition, known := definitions[object]; known {
				result.References = append(result.References, &genhighbay.GoSourceReference{
					Use: index.location(ident.Pos()), Definition: definition,
				})
			}
		}
	}
	slices.SortFunc(result.Symbols, func(a, b *genhighbay.GoSourceSymbol) int {
		return compareGoSourceLocation(a.Definition, b.Definition)
	})
	slices.SortFunc(result.References, func(a, b *genhighbay.GoSourceReference) int {
		return compareGoSourceLocation(a.Use, b.Use)
	})
	slices.SortFunc(result.Services, func(a, b *genhighbay.GoaServiceSource) int {
		return compareGoSourceLocation(a.Definition, b.Definition)
	})
	slices.SortFunc(result.Types, func(a, b *genhighbay.GoaTypeSource) int {
		return compareGoSourceLocation(a.Definition, b.Definition)
	})
	return result, nil
}

// parse keeps each parsed file with its actual package and import path. Two
// package clauses in one directory leave that import unresolved.
func (index *studioGoIndex) parse(ctx context.Context, files map[string]string, modulePath string) error {
	groups := make(map[string]*studioGoPackage)
	candidates := make(map[string][]*studioGoPackage)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		file, err := parser.ParseFile(index.positions, name, files[name], parser.SkipObjectResolution)
		if err != nil {
			// The browser can still read and search a file that does not parse.
			continue
		}
		dir := path.Dir(name)
		key := dir + "\x00" + file.Name.Name
		pkg := groups[key]
		if pkg == nil {
			importPath := path.Join(modulePath, dir)
			if modulePath == "" {
				importPath = path.Join("local", file.Name.Name, dir)
			}
			pkg = &studioGoPackage{path: importPath}
			groups[key] = pkg
			index.packages = append(index.packages, pkg)
			if modulePath != "" {
				candidates[importPath] = append(candidates[importPath], pkg)
			}
		}
		pkg.files = append(pkg.files, file)
	}
	for importPath, groups := range candidates {
		if len(groups) == 1 {
			index.imports[importPath] = groups[0]
		}
	}
	return nil
}

// check continues through missing external types to keep proven local links.
// Full compile diagnostics belong to the evaluator, not the source index.
func (index *studioGoIndex) check(pkg *studioGoPackage) {
	if pkg.checked != nil {
		return
	}
	pkg.checking = true
	defer func() { pkg.checking = false }()
	pkg.ambiguous = ambiguousPackageNames(pkg.files)
	pkg.info = types.Info{
		Defs: make(map[*ast.Ident]types.Object),
		Uses: make(map[*ast.Ident]types.Object),
	}
	config := &types.Config{
		Importer:                 index,
		Error:                    func(error) {},
		DisableUnusedImportCheck: true,
	}
	pkg.checked = types.NewPackage(pkg.path, pkg.files[0].Name.Name)
	checker := types.NewChecker(config, index.positions, pkg.checked, &pkg.info)
	if err := checker.Files(pkg.files); err != nil {
		// Imported packages expose only the declarations the checker could
		// establish. Any unresolved use stays as ordinary source text.
		pkg.checked.MarkComplete()
	}
}

// ambiguousPackageNames excludes duplicate package declarations from navigation.
// The authored files may contain alternate build configurations for one name.
func ambiguousPackageNames(files []*ast.File) map[string]bool {
	seen := make(map[string]bool)
	duplicates := make(map[string]bool)
	add := func(name string) {
		if seen[name] {
			duplicates[name] = true
		}
		seen[name] = true
	}
	for _, file := range files {
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if declaration.Recv == nil {
					add(declaration.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						add(spec.Name.Name)
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							add(name.Name)
						}
					}
				}
			}
		}
	}
	return duplicates
}

// goSymbolKind names Go declarations that can open a source location.
func goSymbolKind(object types.Object) string {
	switch object := object.(type) {
	case *types.Var:
		return "variable"
	case *types.Const:
		return "constant"
	case *types.TypeName:
		return "type"
	case *types.Func:
		if signature, ok := object.Type().(*types.Signature); ok && signature.Recv() != nil {
			return "method"
		}
		return "function"
	default:
		return ""
	}
}

// location uses physical file coordinates so a //line directive cannot make
// the browser jump to a different file.
func (index *studioGoIndex) location(pos token.Pos) *genhighbay.GoSourceLocation {
	position := index.positions.PositionFor(pos, false)
	return &genhighbay.GoSourceLocation{File: position.Filename, Line: position.Line, Column: position.Column}
}

// compareGoSourceLocation orders links in file and reading order.
func compareGoSourceLocation(a, b *genhighbay.GoSourceLocation) int {
	return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
}
