// This file finds required subprocesses in the tests Go selected. It follows
// literal same-package test helpers and reads local shell scripts as source.
package controlplane

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// checkToolFunction pairs a selected test function with its file's imports.
type checkToolFunction struct {
	decl    *ast.FuncDecl
	imports map[string]string
}

// checkRequiredInvocations matches actual test requirements to packages that
// repository setup declares. Go has already filtered files for this package.
func checkRequiredInvocations(
	root fs.FS, dir string, files []string, setup map[string]checkToolSource,
) ([]checkToolRequirement, error) {
	positions := token.NewFileSet()
	packages := make(map[string]map[string]checkToolFunction)
	for _, name := range files {
		filename := path.Join(dir, name)
		source, err := fs.ReadFile(root, filename)
		if err != nil {
			return nil, err
		}
		file, err := parser.ParseFile(positions, filename, source, 0)
		if err != nil {
			continue // Go reports its own diagnosis for malformed source.
		}
		functions := packages[file.Name.Name]
		if functions == nil {
			functions = make(map[string]checkToolFunction)
			packages[file.Name.Name] = functions
		}
		imports := checkToolImports(file)
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil {
				functions[fn.Name.Name] = checkToolFunction{decl: fn, imports: imports}
			}
		}
	}
	var requirements []checkToolRequirement
	for _, functions := range packages {
		maySkip := make(map[*ast.FuncDecl]bool)
		for name, fn := range functions {
			if checkToolTestName(name) {
				requirements, _ = appendCheckInvocations(requirements, root, positions, fn, functions, maySkip, setup)
			}
		}
	}
	slices.SortFunc(requirements, func(a, b checkToolRequirement) int {
		if a.file == b.file {
			return a.line - b.line
		}
		return strings.Compare(a.file, b.file)
	})
	return requirements, nil
}

// appendCheckInvocations follows an unqualified helper called with the
// current testing.T. Its result also reports whether the helper can skip
// before its caller reaches a subsequent invocation.
func appendCheckInvocations(
	needs []checkToolRequirement,
	root fs.FS,
	positions *token.FileSet,
	fn checkToolFunction,
	functions map[string]checkToolFunction,
	maySkip map[*ast.FuncDecl]bool,
	setup map[string]checkToolSource,
) ([]checkToolRequirement, bool) {
	if skips, visited := maySkip[fn.decl]; visited {
		return needs, skips
	}
	maySkip[fn.decl] = true
	test := checkTestingParameter(fn.decl.Type, fn.imports["testing"])
	if test == nil {
		return needs, true
	}
	for i, stmt := range fn.decl.Body.List {
		if checkOptionalToolPath(stmt, test) {
			return needs, true
		}
		var command *ast.CallExpr
		switch stmt := stmt.(type) {
		case *ast.ReturnStmt:
			maySkip[fn.decl] = false
			return needs, false
		case *ast.ExprStmt:
			call, ok := stmt.X.(*ast.CallExpr)
			if !ok {
				continue
			}
			target, ok := call.Fun.(*ast.Ident)
			if !ok || len(call.Args) != 1 || !checkIdentifier(call.Args[0], test.Name, test) {
				continue
			}
			helper, ok := functions[target.Name]
			if ok && (target.Obj == nil || target.Obj.Decl == helper.decl) {
				var skips bool
				needs, skips = appendCheckInvocations(needs, root, positions, helper, functions, maySkip, setup)
				if skips {
					return needs, true
				}
			}
		case *ast.AssignStmt:
			if i+1 < len(fn.decl.Body.List) {
				call, checked := checkExecutedCommand(stmt, fn.imports["os/exec"])
				if call != nil && missingCheckToolFails(fn.decl.Body.List[i+1], test, checked, fn.imports["github.com/stretchr/testify/require"]) {
					command = call
				}
			}
		case *ast.IfStmt:
			if assign, ok := stmt.Init.(*ast.AssignStmt); ok {
				call, checked := checkExecutedCommand(assign, fn.imports["os/exec"])
				if call != nil && checkFatalOnError(stmt, test, checked) {
					command = call
				}
			}
		}
		if command != nil {
			location := positions.PositionFor(command.Pos(), false)
			if need, found := checkInvocationRequirement(root, command, location, setup); found {
				needs = append(needs, need)
			}
		}
	}
	maySkip[fn.decl] = false
	return needs, false
}

// checkOptionalToolPath recognizes a skip in a statement before a later
// subprocess, such as a test that skips when its shell tool is unavailable.
func checkOptionalToolPath(stmt ast.Stmt, test *ast.Object) bool {
	skips := false
	ast.Inspect(stmt, func(node ast.Node) bool {
		if skips {
			return false
		}
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			skips = checkSelector(node.Fun, test.Name, test, "Skip") || checkSelector(node.Fun, test.Name, test, "Skipf") ||
				checkSelector(node.Fun, test.Name, test, "SkipNow")
		}
		return !skips
	})
	return skips
}

// checkExecutedCommand recognizes an immediate Run or Output called on a
// literal exec.Command, with a local error that the test can check.
func checkExecutedCommand(stmt *ast.AssignStmt, execPkg string) (*ast.CallExpr, *ast.Object) {
	if stmt.Tok != token.DEFINE || len(stmt.Rhs) != 1 || len(stmt.Lhs) == 0 {
		return nil, nil
	}
	checked, ok := stmt.Lhs[len(stmt.Lhs)-1].(*ast.Ident)
	if !ok || checked.Name == "_" || checked.Obj == nil {
		return nil, nil
	}
	call, ok := stmt.Rhs[0].(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return nil, nil
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !slices.Contains([]string{"Run", "Output", "CombinedOutput"}, method.Sel.Name) {
		return nil, nil
	}
	constructor, ok := method.X.(*ast.CallExpr)
	if !ok {
		return nil, nil
	}
	if len(constructor.Args) >= 2 && checkSelector(constructor.Fun, execPkg, nil, "CommandContext") {
		return constructor, checked.Obj
	}
	if len(constructor.Args) > 0 && checkSelector(constructor.Fun, execPkg, nil, "Command") {
		return constructor, checked.Obj
	}
	return nil, nil
}

// checkInvocationRequirement accepts a literal executable named by setup or
// reads the local script that the test directly starts with sh or bash.
func checkInvocationRequirement(
	root fs.FS, call *ast.CallExpr, location token.Position, setup map[string]checkToolSource,
) (checkToolRequirement, bool) {
	args := call.Args
	if call.Fun.(*ast.SelectorExpr).Sel.Name == "CommandContext" {
		args = args[1:]
	}
	command := checkStringLiteral(args[0])
	file, line := location.Filename, location.Line
	switch command {
	case "sh", "bash", "/bin/sh", "/bin/bash":
		if len(args) < 2 {
			return checkToolRequirement{}, false
		}
		script := checkStringLiteral(args[1])
		if path.IsAbs(script) || strings.HasPrefix(script, "-") || !strings.HasSuffix(script, ".sh") {
			return checkToolRequirement{}, false
		}
		file = path.Join(path.Dir(file), script)
		command, line = checkShellExecutable(root, file)
	}
	_, declared := setup[command]
	return checkToolRequirement{command: command, file: file, line: line}, declared
}

// checkShellExecutable recognizes a shell script that directly returns the
// status of a final literal command. It neither evaluates nor executes shell.
func checkShellExecutable(root fs.FS, file string) (string, int) {
	source, err := fs.ReadFile(root, file)
	if err != nil {
		return "", 0
	}
	parsed, err := syntax.NewParser().Parse(strings.NewReader(string(source)), file)
	if err != nil {
		return "", 0
	}
	for i, stmt := range parsed.Stmts {
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 || stmt.Negated || stmt.Background {
			return "", 0
		}
		args := call.Args
		if i+1 < len(parsed.Stmts) {
			if len(args) == 2 && args[0].Lit() == "set" && slices.Contains([]string{"-e", "-eu", "-ue"}, args[1].Lit()) {
				continue
			}
			return "", 0
		}
		if len(args) > 1 && args[0].Lit() == "exec" {
			args = args[1:]
		}
		return args[0].Lit(), int(args[0].Pos().Line())
	}
	return "", 0
}

// checkStringLiteral returns the spelling of a Go string literal, if any.
func checkStringLiteral(expr ast.Expr) string {
	value, ok := expr.(*ast.BasicLit)
	if !ok || value.Kind != token.STRING {
		return ""
	}
	text, _ := strconv.Unquote(value.Value)
	return text
}
