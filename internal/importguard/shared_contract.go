// Shared scalar contracts let design and runtime use the same constants
// without importing another service's implementation or initialization code.
package importguard

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
)

// sharedContract classifies each referenced package once per source check.
func (m moduleImports) sharedContract(root *os.Root, rel string) (bool, error) {
	if shared, known := m.shared[rel]; known {
		return shared, nil
	}
	shared, err := m.inspectContract(root, rel)
	if err == nil {
		m.shared[rel] = shared
	}
	return shared, err
}

// inspectContract inspects only the imported package. All production variants
// must qualify, including files Go would skip on this platform. Go still checks
// types and constant expressions when it builds the selected variant.
func (m moduleImports) inspectContract(root *os.Root, rel string) (bool, error) {
	dir := "."
	if rel != "" {
		if !fs.ValidPath(rel) || strings.Contains(rel, "\\") {
			return false, nil
		}
		for part := range strings.SplitSeq(rel, "/") {
			dir = path.Join(dir, part)
			if isSkippedPackageName(strings.ToLower(part)) || isReservedGoDirPath(dir) || m.reserved[strings.ToLower(dir)] {
				return false, nil
			}
			info, err := root.Lstat(dir)
			if errors.Is(err, fs.ErrNotExist) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				return false, fmt.Errorf("%s is a symbolic link", dir)
			}
			if !info.IsDir() {
				return false, nil
			}
			if info, err := root.Lstat(path.Join(dir, "go.mod")); err == nil {
				if !info.Mode().IsRegular() {
					return false, fmt.Errorf("%s/go.mod must be a regular file", dir)
				}
				return false, nil
			} else if !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
		}
	}
	entries, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return false, err
	}
	var files []*ast.File
	var pkg string
	eligible := true
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || isSkippedPackageName(name) || !isGoBuildFileName(name) || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source := path.Join(dir, name)
		if !entry.Type().IsRegular() {
			return false, fmt.Errorf("%s must be a regular file", source)
		}
		if !strings.HasSuffix(name, ".go") {
			eligible = false
			continue
		}
		data, err := root.ReadFile(source)
		if err != nil {
			return false, err
		}
		file, err := parser.ParseFile(token.NewFileSet(), source, data, parser.SkipObjectResolution)
		if err != nil {
			return false, fmt.Errorf("%s contains invalid Go syntax", source)
		}
		if file.Name.Name == "main" || pkg != "" && pkg != file.Name.Name {
			eligible = false
		}
		pkg = file.Name.Name
		files = append(files, file)
	}
	return eligible && scalarDeclarations(files), nil
}

// scalarDeclarations resolves package-local scalar names across files, including
// forward references. A predicate alone never makes a package shareable.
func scalarDeclarations(files []*ast.File) bool {
	types := make(map[string]bool)
	for _, file := range files {
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.TYPE {
				for _, spec := range gen.Specs {
					types[spec.(*ast.TypeSpec).Name.Name] = true
				}
			}
		}
	}
	hasConstant := false
	for _, file := range files {
		var text string
		for node := range ast.Preorder(file) {
			switch n := node.(type) {
			case *ast.ImportSpec:
				name, err := strconv.Unquote(n.Path.Value)
				if err != nil || name != "strings" || text != "" {
					return false
				}
				text = "strings"
				if n.Name != nil {
					text = n.Name.Name
					if text == "." || text == "_" {
						return false
					}
				}
			case *ast.GenDecl:
				if n.Tok == token.VAR {
					return false
				}
			case *ast.TypeSpec:
				if n.TypeParams != nil || !scalarType(n.Type, types) {
					return false
				}
			case *ast.ValueSpec:
				if n.Type != nil && !scalarType(n.Type, types) {
					return false
				}
				for _, name := range n.Names {
					hasConstant = hasConstant || name.Name != "_"
				}
			case *ast.FuncLit:
				// A constant len or cap can hide function bodies in an
				// array literal that Go never evaluates.
				return false
			case *ast.FuncDecl:
				if types["bool"] || !scalarPredicate(n, types, text) {
					return false
				}
			}
		}
	}
	return hasConstant
}

// scalarType accepts predeclared scalar types and local names whose underlying
// declarations are checked by scalarDeclarations.
func scalarType(expr ast.Expr, types map[string]bool) bool {
	id, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok {
		return false
	}
	switch id.Name {
	case "bool", "string", "byte", "rune", "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "float32", "float64",
		"complex64", "complex128":
		return true
	}
	return types[id.Name]
}

// scalarPredicate accepts one scalar argument (or receiver) and a bool result.
// Only branches and returns over scalar values are allowed. Calls are limited
// to scalar conversions and the standard strings package's direct tests.
func scalarPredicate(fn *ast.FuncDecl, types map[string]bool, text string) bool {
	sig := fn.Type
	if fn.Body == nil || sig.TypeParams != nil || sig.Results.NumFields() != 1 ||
		fn.Recv.NumFields()+sig.Params.NumFields() != 1 || fn.Recv == nil && scalarType(fn.Name, types) {
		return false
	}
	input := sig.Params
	if fn.Recv != nil {
		input = fn.Recv
	}
	result, ok := ast.Unparen(sig.Results.List[0].Type).(*ast.Ident)
	if !ok || result.Name != "bool" || !scalarType(input.List[0].Type, types) {
		return false
	}
	for node := range ast.Preorder(fn.Body) {
		switch n := node.(type) {
		case *ast.BlockStmt, *ast.ReturnStmt, *ast.IfStmt, *ast.SwitchStmt, *ast.CaseClause,
			*ast.Ident, *ast.BasicLit, *ast.ParenExpr:
		case *ast.UnaryExpr:
			if n.Op != token.NOT && n.Op != token.ADD && n.Op != token.SUB {
				return false
			}
		case *ast.BinaryExpr:
			switch n.Op {
			case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ, token.LAND, token.LOR:
			default:
				return false
			}
		case *ast.CallExpr:
			if scalarType(n.Fun, types) && len(n.Args) == 1 {
				continue
			}
			if _, ok := n.Fun.(*ast.SelectorExpr); !ok || len(n.Args) != 2 {
				return false
			}
		case *ast.SelectorExpr:
			pkg, ok := n.X.(*ast.Ident)
			if !ok || pkg.Name != text {
				return false
			}
			switch n.Sel.Name {
			case "HasPrefix", "HasSuffix", "Contains", "ContainsAny", "ContainsRune", "EqualFold":
			default:
				return false
			}
		default:
			return false
		}
	}
	return true
}
