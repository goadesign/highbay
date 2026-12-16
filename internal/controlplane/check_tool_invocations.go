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

// checkToolBindings holds the test handle and unchanged literal arguments
// known at a selected call site.
type checkToolBindings struct {
	test     *ast.Object
	literals map[*ast.Object]string
	key      string
}

// checkToolVisit identifies a helper invocation by its test parameter and
// literal argument values. Distinct calls can require different tools.
type checkToolVisit struct {
	test *ast.Object
	key  string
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
		maySkip := make(map[checkToolVisit]bool)
		for name, fn := range functions {
			if checkToolTestName(name) {
				if test := checkTestingParameter(fn.decl.Type, fn.imports["testing"]); test != nil {
					args := checkToolBindings{test: test}
					requirements, _ = appendCheckInvocations(requirements, root, positions, fn, args, functions, maySkip, setup)
				}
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
	args checkToolBindings,
	functions map[string]checkToolFunction,
	maySkip map[checkToolVisit]bool,
	setup map[string]checkToolSource,
) ([]checkToolRequirement, bool) {
	visit := checkToolVisit{test: args.test, key: args.key}
	if skips, visited := maySkip[visit]; visited {
		return needs, skips
	}
	maySkip[visit] = true
	test := args.test
	for i, stmt := range fn.decl.Body.List {
		if checkOptionalToolPath(stmt, test) {
			return needs, true
		}
		var command *ast.CallExpr
		switch stmt := stmt.(type) {
		case *ast.ReturnStmt:
			maySkip[visit] = false
			return needs, false
		case *ast.ExprStmt:
			call, ok := stmt.X.(*ast.CallExpr)
			if !ok {
				continue
			}
			target, ok := call.Fun.(*ast.Ident)
			if !ok || !slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
				return checkIdentifier(arg, test.Name, test)
			}) {
				continue
			}
			helper, ok := functions[target.Name]
			if !ok || target.Obj != nil && target.Obj.Decl != helper.decl {
				return needs, true
			}
			bound := bindCheckToolHelper(helper.decl, call.Args, args)
			if bound.test == nil {
				return needs, true
			}
			var skips bool
			needs, skips = appendCheckInvocations(needs, root, positions, helper, bound, functions, maySkip, setup)
			if skips {
				return needs, true
			}
		case *ast.AssignStmt:
			if i+1 < len(fn.decl.Body.List) {
				call, checked := checkExecutedCommand(stmt, fn.imports["os/exec"])
				requirePkg := fn.imports["github.com/stretchr/testify/require"]
				if call != nil && missingCheckToolFails(fn.decl.Body.List[i+1], test, checked, requirePkg) {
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
			if need, found := checkInvocationRequirement(root, command, location, setup, args.literals); found {
				needs = append(needs, need)
			}
		}
	}
	maySkip[visit] = false
	return needs, false
}

// bindCheckToolHelper resolves the actual test argument's position. It
// carries string literals through unchanged parameters without evaluating
// expressions, following aliases, or resolving indirect calls.
func bindCheckToolHelper(fn *ast.FuncDecl, actual []ast.Expr, caller checkToolBindings) checkToolBindings {
	var bound checkToolBindings
	var names []*ast.Ident
	for _, field := range fn.Type.Params.List {
		if _, variadic := field.Type.(*ast.Ellipsis); variadic {
			break
		}
		names = append(names, field.Names...)
	}
	for i, name := range names[:min(len(names), len(actual))] {
		if name.Obj == nil || name.Name == "_" {
			continue
		}
		if checkIdentifier(actual[i], caller.test.Name, caller.test) {
			if bound.test != nil {
				return checkToolBindings{}
			}
			bound.test = name.Obj
		} else if value := checkInvocationLiteral(actual[i], caller.literals); value != "" {
			if bound.literals == nil {
				bound.literals = make(map[*ast.Object]string)
			}
			bound.literals[name.Obj] = value
		}
	}
	if bound.test == nil {
		return bound
	}
	checkChangedToolParameters(fn.Body, &bound)
	var key strings.Builder
	for _, name := range names {
		if value, known := bound.literals[name.Obj]; known {
			key.WriteString(name.Name)
			key.WriteByte('=')
			key.WriteString(strconv.Quote(value))
			key.WriteByte('\n')
		}
	}
	bound.key = key.String()
	return bound
}

// checkChangedToolParameters discards facts about parameters whose value can
// change through an assignment, a range loop or an escaped address.
func checkChangedToolParameters(body *ast.BlockStmt, bound *checkToolBindings) {
	forget := func(expr ast.Expr) {
		if name, ok := ast.Unparen(expr).(*ast.Ident); ok {
			delete(bound.literals, name.Obj)
			if name.Obj == bound.test {
				bound.test = nil
			}
		}
	}
	ast.Inspect(body, func(node ast.Node) bool {
		switch stmt := node.(type) {
		case *ast.AssignStmt:
			for _, left := range stmt.Lhs {
				forget(left)
			}
		case *ast.RangeStmt:
			forget(stmt.Key)
			forget(stmt.Value)
		case *ast.UnaryExpr:
			if stmt.Op == token.AND {
				forget(stmt.X)
			}
		}
		return bound.test != nil
	})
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
	literals map[*ast.Object]string,
) (checkToolRequirement, bool) {
	args := call.Args
	if call.Fun.(*ast.SelectorExpr).Sel.Name == "CommandContext" {
		args = args[1:]
	}
	command := checkInvocationLiteral(args[0], literals)
	file, line := location.Filename, location.Line
	switch command {
	case "sh", "bash", "/bin/sh", "/bin/bash":
		if len(args) < 2 {
			return checkToolRequirement{}, false
		}
		script := checkInvocationLiteral(args[1], literals)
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

// checkInvocationLiteral reads a literal operand or its bound parameter.
func checkInvocationLiteral(expr ast.Expr, literals map[*ast.Object]string) string {
	switch value := expr.(type) {
	case *ast.Ident:
		if value.Obj != nil {
			return literals[value.Obj]
		}
	case *ast.BasicLit:
		if value.Kind == token.STRING {
			text, err := strconv.Unquote(value.Value)
			if err == nil {
				return text
			}
		}
	}
	return ""
}
