// This file reads command requirements from Go test files selected by the
// check runner. It never runs a test or a project recipe to discover tools.
package controlplane

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// checkToolRequirement identifies a command a test rejects as missing and
// the relative source position the developer can inspect.
type checkToolRequirement struct {
	command string
	file    string
	line    int
}

// checkToolHint screens copied files for relevant tool or setup spellings.
// It keeps only enough bytes to match a word split across two writes.
type checkToolHint struct {
	found   bool
	command bool
	setup   bool
	tail    [len(checkToolLookupName) - 1]byte
	size    int
}

// checkToolLookupName is the os/exec selector the syntax check recognizes.
const checkToolLookupName = "LookPath"

// checkToolRequirements finds explicit requirements in one Go-selected test
// file. A syntactically invalid file still goes to Go for its normal failure.
func checkToolRequirements(filename string, source []byte) []checkToolRequirement {
	if !bytes.Contains(source, []byte(checkToolLookupName)) {
		return nil
	}
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, filename, source, 0)
	if err != nil {
		return nil
	}
	packages := checkToolImports(file)
	if packages["os/exec"] == "" || packages["testing"] == "" {
		return nil
	}

	var requirements []checkToolRequirement
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil {
			continue
		}
		if !checkToolTestName(fn.Name.Name) {
			continue
		}
		if test := checkTestingParameter(fn.Type, packages["testing"]); test != nil {
			requirements = appendTestToolRequirements(requirements, positions, fn.Body, test, packages)
		}
	}
	return requirements
}

// checkToolImports identifies the lexical package names in a Go source file.
func checkToolImports(file *ast.File) map[string]string {
	packages := make(map[string]string, len(file.Imports))
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(importPath)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		packages[importPath] = name
	}
	return packages
}

// checkToolTestName follows Go's test function naming rule.
func checkToolTestName(name string) bool {
	suffix, found := strings.CutPrefix(name, "Test")
	first, _ := utf8.DecodeRuneInString(suffix)
	return found && !unicode.IsLower(first)
}

// Write observes one chunk of copied source without keeping its contents.
func (hint *checkToolHint) Write(chunk []byte) (int, error) {
	if hint.found && hint.command && hint.setup || len(chunk) == 0 {
		return len(chunk), nil
	}
	var boundary [2 * len(hint.tail)]byte
	n := copy(boundary[:], hint.tail[:hint.size])
	n += copy(boundary[n:], chunk[:min(len(chunk), len(hint.tail))])
	hint.found = hint.found || bytes.Contains(chunk, []byte(checkToolLookupName)) ||
		bytes.Contains(boundary[:n], []byte(checkToolLookupName))
	hint.command = hint.command || bytes.Contains(chunk, []byte("Command")) ||
		bytes.Contains(boundary[:n], []byte("Command"))
	hint.setup = hint.setup || bytes.Contains(chunk, []byte("apt")) || bytes.Contains(boundary[:n], []byte("apt"))
	if len(chunk) >= len(hint.tail) {
		hint.size = copy(hint.tail[:], chunk[len(chunk)-len(hint.tail):])
	} else {
		hint.size = copy(hint.tail[:], boundary[max(0, n-len(hint.tail)):n])
	}
	return len(chunk), nil
}

// appendTestToolRequirements pairs immediate lookup and failure statements
// in a test body or a table-driven subtest. Calls inside arbitrary functions
// and opt-in branches do not establish a requirement for the selected check.
func appendTestToolRequirements(
	requirements []checkToolRequirement,
	positions *token.FileSet,
	body *ast.BlockStmt,
	test *ast.Object,
	packages map[string]string,
) []checkToolRequirement {
	for index, stmt := range body.List {
		switch current := stmt.(type) {
		case *ast.RangeStmt:
			requirements = appendTestToolRequirements(requirements, positions, current.Body, test, packages)
		case *ast.ExprStmt:
			call, ok := current.X.(*ast.CallExpr)
			if !ok {
				continue
			}
			if checkSelector(call.Fun, test.Name, test, "Skip") || checkSelector(call.Fun, test.Name, test, "Skipf") ||
				checkSelector(call.Fun, test.Name, test, "SkipNow") {
				return requirements
			}
			if len(call.Args) != 2 || !checkSelector(call.Fun, test.Name, test, "Run") {
				continue
			}
			if callback, ok := call.Args[1].(*ast.FuncLit); ok {
				if subtest := checkTestingParameter(callback.Type, packages["testing"]); subtest != nil {
					requirements = appendTestToolRequirements(requirements, positions, callback.Body, subtest, packages)
				}
			}
		case *ast.AssignStmt:
			if index+1 == len(body.List) {
				continue
			}
			command, lookupError := checkToolLookup(current, packages["os/exec"])
			if command != "" && missingCheckToolFails(body.List[index+1], test, lookupError, packages["github.com/stretchr/testify/require"]) {
				pos := positions.PositionFor(current.Pos(), false)
				requirements = append(requirements, checkToolRequirement{command: command, file: pos.Filename, line: pos.Line})
			}
		case *ast.ReturnStmt:
			return requirements
		}
	}
	return requirements
}

// checkTestingParameter identifies the lexical binding of a test handle.
func checkTestingParameter(fn *ast.FuncType, testingPkg string) *ast.Object {
	if fn.Params == nil || len(fn.Params.List) != 1 || fn.Results != nil {
		return nil
	}
	param := fn.Params.List[0]
	pointer, ok := param.Type.(*ast.StarExpr)
	if !ok || len(param.Names) != 1 || !checkSelector(pointer.X, testingPkg, nil, "T") {
		return nil
	}
	return param.Names[0].Obj
}

// checkToolLookup recognizes a bound error from a literal executable lookup.
// Path lookups and computed names remain ordinary test behavior.
func checkToolLookup(stmt *ast.AssignStmt, execPkg string) (string, *ast.Object) {
	if stmt.Tok != token.DEFINE || len(stmt.Lhs) != 2 || len(stmt.Rhs) != 1 {
		return "", nil
	}
	lookupError, ok := stmt.Lhs[1].(*ast.Ident)
	if !ok || lookupError.Name == "_" || lookupError.Obj == nil {
		return "", nil
	}
	call, ok := stmt.Rhs[0].(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || !checkSelector(call.Fun, execPkg, nil, checkToolLookupName) {
		return "", nil
	}
	literal, ok := call.Args[0].(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", nil
	}
	command, err := strconv.Unquote(literal.Value)
	if err != nil || !checkCommandName(command) {
		return "", nil
	}
	return command, lookupError.Obj
}

// checkCommandName accepts executable names for an archive lookup. Paths and
// leading punctuation cannot name tools to add to the check environment.
func checkCommandName(name string) bool {
	return len(name) > 0 && !strings.ContainsRune("-.+_", rune(name[0])) &&
		strings.IndexFunc(name, checkCommandDelimiter) < 0
}

// checkCommandDelimiter identifies characters outside portable tool names.
func checkCommandDelimiter(r rune) bool {
	return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') &&
		!strings.ContainsRune("-.+_", r)
}

// missingCheckToolFails recognizes immediate failure on the lookup's result
// through testing.T or require.NoError. A skip or expected error cannot
// turn a lookup into an installation request.
func missingCheckToolFails(stmt ast.Stmt, test, lookupError *ast.Object, requirePkg string) bool {
	switch next := stmt.(type) {
	case *ast.ExprStmt:
		call, ok := next.X.(*ast.CallExpr)
		return ok && len(call.Args) >= 2 && checkSelector(call.Fun, requirePkg, nil, "NoError") &&
			checkIdentifier(call.Args[0], test.Name, test) && checkIdentifier(call.Args[1], lookupError.Name, lookupError)
	case *ast.IfStmt:
		return next.Init == nil && checkFatalOnError(next, test, lookupError)
	}
	return false
}

// checkFatalOnError accepts a direct fatal failure on the same local error.
func checkFatalOnError(guard *ast.IfStmt, test, checkedError *ast.Object) bool {
	condition, ok := guard.Cond.(*ast.BinaryExpr)
	if !ok || condition.Op != token.NEQ || len(guard.Body.List) != 1 ||
		!checkIdentifier(condition.X, checkedError.Name, checkedError) || !checkIdentifier(condition.Y, "nil", nil) {
		return false
	}
	failure, ok := guard.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := failure.X.(*ast.CallExpr)
	return ok && (checkSelector(call.Fun, test.Name, test, "Fatal") || checkSelector(call.Fun, test.Name, test, "Fatalf"))
}

// checkSelector matches the member of an imported package or the exact local
// binding, excluding a variable with the same spelling as the package alias.
func checkSelector(expr ast.Expr, receiver string, binding *ast.Object, member string) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == member && checkIdentifier(selector.X, receiver, binding)
}

// checkIdentifier compares spelling and lexical binding, including new names
// in nested subtests and import names with no local object.
func checkIdentifier(expr ast.Expr, name string, binding *ast.Object) bool {
	identifier, ok := expr.(*ast.Ident)
	return ok && identifier.Name == name && identifier.Obj == binding
}
