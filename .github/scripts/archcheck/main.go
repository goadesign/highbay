// Command archcheck enforces Highbay's structural Go and Goa design invariants
// across handwritten sources: domain-noun Goa type and OneOf union names,
// gen-prefixed aliases for generated packages, generated clients instead of
// handwritten HTTP requests in domain packages, single-owner role attention,
// assignment delivery and landed-change reads in internal/controlplane, and the
// 1,000-line ceiling on handwritten Go files.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const maxHandwrittenGoLines = 1000

// legacyLineCeilings caps the 9 pre-existing handwritten files above 1,000 lines
// so they can only shrink as responsibilities are extracted, never grow.
var legacyLineCeilings = map[string]int{
	"cmd/highbay/project_server.go":          1225,
	"cmd/highbay/setup.go":                   1025,
	"design/design.go":                       1255,
	"internal/controlplane/check_project.go": 1100,
	"internal/controlplane/controlplane.go":  1510,
	"internal/controlplane/init_project.go":  1200,
	"internal/controlplane/merge.go":         1080,
	"internal/controlplane/studio_layout.go": 1090,
	"internal/testwriter/check.go":           1180,
}

var (
	forbiddenExactTypeNames = map[string]bool{
		"Args": true, "Base": true, "Context": true, "Data": true,
		"From": true, "Input": true, "Item": true, "Items": true,
		"Output": true, "Params": true, "To": true,
	}
	forbiddenTypeSuffixes = []string{
		"Args", "DocsItem", "From", "Input", "Items", "ListItem",
		"MapItem", "Params", "SetItem", "SliceItem", "UpdateItem",
	}
	allowedDomainTypeNames = map[string]bool{}
	forbiddenHTTPFuncs     = map[string]bool{
		"Get": true, "Head": true, "NewRequest": true,
		"NewRequestWithContext": true, "Post": true, "PostForm": true,
	}
)

// main checks the repository rooted at the working directory.
func main() {
	if err := checkDir("."); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// checkDir walks handwritten Go files under root and reports architecture violations.
func checkDir(root string) error {
	var findings []error
	type designUnit struct {
		fset *token.FileSet
		file *ast.File
	}
	var designFiles []designUnit
	methodPrefixes := make(map[string]bool)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "node_modules", "testdata", "gen":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, ".github/scripts/") || strings.HasSuffix(rel, "_gen.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, rel, raw, parser.ParseComments)
		if err != nil {
			return err
		}
		if ast.IsGenerated(file) {
			return nil
		}
		isTest := strings.HasSuffix(rel, "_test.go")
		checkGeneratedImports(fset, file, &findings)
		if !isTest {
			checkLineBudget(rel, raw, &findings)
			checkNoUXPlayerImports(rel, fset, file, &findings)
			if strings.HasPrefix(rel, "design/") {
				collectGoaMethodPrefixes(file, methodPrefixes)
				designFiles = append(designFiles, designUnit{fset: fset, file: file})
			}
			if strings.HasPrefix(rel, "internal/") && !strings.HasPrefix(rel, "internal/depinstall/") {
				checkNoRawHTTPRequests(fset, file, &findings)
			}
			if strings.HasPrefix(rel, "internal/controlplane/") {
				if rel != "internal/controlplane/role_attention.go" {
					checkSingleOwnerRoleAttention(fset, file, &findings)
				}
				if rel != "internal/controlplane/assignment_delivery.go" {
					checkAssignmentDeliveryOwner(fset, file, &findings)
				}
				checkLandedChangeReaders(fset, file, &findings)
			}
			if strings.HasPrefix(rel, "internal/project/") {
				checkRoleAvailabilityOwner(rel, fset, file, &findings)
			}
			checkManagedSessionWriters(rel, fset, file, &findings)
		}
		return nil
	})
	for _, unit := range designFiles {
		checkGoaDesign(unit.fset, unit.file, methodPrefixes, &findings)
	}
	return errors.Join(err, errors.Join(findings...))
}

// checkAssignmentDeliveryOwner prevents preparation and action handlers
// from acknowledging work. They may reset or copy an existing marker.
func checkAssignmentDeliveryOwner(fset *token.FileSet, file *ast.File, findings *[]error) {
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			if len(node.Lhs) != len(node.Rhs) {
				break
			}
			for i, lhs := range node.Lhs {
				if field, ok := lhs.(*ast.SelectorExpr); ok {
					checkAssignmentMarker(fset, field.Sel, node.Rhs[i], findings)
				}
			}
		case *ast.KeyValueExpr:
			if field, ok := node.Key.(*ast.Ident); ok {
				checkAssignmentMarker(fset, field, node.Value, findings)
			}
		}
		return true
	})
}

// checkAssignmentMarker identifies delivery writes, including a handle being
// added to a closed Builder's recipient list.
func checkAssignmentMarker(fset *token.FileSet, field *ast.Ident, rhs ast.Expr, findings *[]error) {
	switch field.Name {
	case "Read", "OutcomeRead", "TestWriterRead", "TestWriterOutcomeRead", "TerminalRead":
		if value, ok := rhs.(*ast.Ident); ok && value.Name == "true" {
			break
		}
		if call, ok := rhs.(*ast.CallExpr); ok {
			if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "append" {
				break
			}
		}
		return
	default:
		return
	}
	*findings = append(*findings, fmt.Errorf("%s: assignment delivery is recorded only by assignment_delivery.go", fset.Position(field.Pos())))
}

// checkManagedSessionWriters restricts the CLI lifecycle writes to commands
// that own the project start lock and wait for the card store to be idle.
func checkManagedSessionWriters(rel string, fset *token.FileSet, file *ast.File, findings *[]error) {
	for _, declaration := range file.Decls {
		var name string
		if decl, ok := declaration.(*ast.FuncDecl); ok {
			name = decl.Name.Name
		}
		projectStop := rel == "cmd/highbay/project_stop.go" && name == "stopProjectAgents"
		downCleanup := rel == "cmd/highbay/down.go" && name == "cleanStoppedProjectTerminals"
		ast.Inspect(declaration, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch selector.Sel.Name {
			case "RecordStoppedManagedTerminals":
				if projectStop || downCleanup {
					return true
				}
			case "ReleaseUnavailableManagedBindings":
				if projectStop {
					return true
				}
			default:
				return true
			}
			*findings = append(*findings, fmt.Errorf("%s: only project stop and down may record CLI-managed terminal ends",
				fset.Position(selector.Pos())))
			return true
		})
	}
}

// checkRoleAvailabilityOwner keeps Chorus presence behind the role classifier.
func checkRoleAvailabilityOwner(rel string, fset *token.FileSet, file *ast.File, findings *[]error) {
	ast.Inspect(file, func(node ast.Node) bool {
		if decl, ok := node.(*ast.FuncDecl); ok && rel == "internal/project/team_availability.go" &&
			decl.Name.Name == "roleAvailability" {
			return false
		}
		selector, ok := node.(*ast.SelectorExpr)
		if ok && (selector.Sel.Name == "present" || selector.Sel.Name == "guidePresent") {
			*findings = append(*findings, fmt.Errorf("%s: use role availability to decide whether an agent can act",
				fset.Position(selector.Pos())))
		}
		return true
	})
}

// checkLandedChangeReaders keeps browser, CLI, and agent reads on the same
// landed-target selection while allowing other features to inspect build history.
func checkLandedChangeReaders(fset *token.FileSet, file *ast.File, findings *[]error) {
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		switch function.Name.Name {
		case "GetWorkspace", "GetBuild", "GetChange", "ListChanges", "ProjectStatus",
			"workspaceOverview", "readProjectChanges", "projectStatusCard":
			ast.Inspect(function.Body, func(node ast.Node) bool {
				if selector, ok := node.(*ast.SelectorExpr); ok &&
					(selector.Sel.Name == "Finished" || selector.Sel.Name == "mergedTarget") {
					location := fset.Position(selector.Pos())
					*findings = append(*findings, fmt.Errorf(
						"%s:%d: read landed changes through projectBuilds.mergedAgreements",
						location.Filename, location.Line,
					))
				}
				return true
			})
		}
	}
}

// checkLineBudget enforces the 1,000-line limit on handwritten production Go files.
func checkLineBudget(rel string, raw []byte, findings *[]error) {
	lines := bytes.Count(raw, []byte{'\n'})
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		lines++
	}
	limit := maxHandwrittenGoLines
	if ceiling, ok := legacyLineCeilings[rel]; ok {
		limit = ceiling
	}
	if lines > limit {
		*findings = append(*findings, fmt.Errorf(
			"%s: %d lines exceeds %d-line handwritten Go ceiling; extract a cohesive owner file",
			rel, lines, limit,
		))
	}
}

// checkGeneratedImports requires every generated-package import to carry a gen* alias.
func checkGeneratedImports(fset *token.FileSet, file *ast.File, findings *[]error) {
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if !strings.Contains(importPath, "/gen/") && !strings.HasSuffix(importPath, "/gen") {
			continue
		}
		alias := ""
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		if !strings.HasPrefix(alias, "gen") {
			pos := fset.Position(spec.Pos())
			*findings = append(*findings, fmt.Errorf(
				"%s:%d: alias generated package %q with a gen* prefix",
				pos.Filename, pos.Line, importPath,
			))
		}
	}
}

// checkNoUXPlayerImports forbids non-test production code outside
// internal/uxplayer from importing the development UX scenario player.
func checkNoUXPlayerImports(rel string, fset *token.FileSet, file *ast.File, findings *[]error) {
	if strings.HasPrefix(rel, "internal/uxplayer/") {
		return
	}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if importPath == "github.com/goadesign/highbay/internal/uxplayer" ||
			strings.HasPrefix(importPath, "github.com/goadesign/highbay/internal/uxplayer/") {
			pos := fset.Position(spec.Pos())
			*findings = append(*findings, fmt.Errorf(
				"%s:%d: production code must not import development harness %q",
				pos.Filename, pos.Line, importPath,
			))
		}
	}
}

// checkNoRawHTTPRequests forbids handwritten http.NewRequest/Get/Post calls in domain packages.
func checkNoRawHTTPRequests(fset *token.FileSet, file *ast.File, findings *[]error) {
	httpAliases := make(map[string]bool)
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath != "net/http" {
			continue
		}
		name := "http"
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name != "_" && name != "." {
			httpAliases[name] = true
		}
	}
	if len(httpAliases) == 0 {
		return
	}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkgIdent, ok := sel.X.(*ast.Ident)
		if !ok || !httpAliases[pkgIdent.Name] || !forbiddenHTTPFuncs[sel.Sel.Name] {
			return true
		}
		pos := fset.Position(call.Pos())
		*findings = append(*findings, fmt.Errorf(
			"%s:%d: call downstream services through generated clients instead of %s.%s",
			pos.Filename, pos.Line, pkgIdent.Name, sel.Sel.Name,
		))
		return true
	})
}

// collectGoaMethodPrefixes records PascalCase prefixes for multi-word Goa Method
// declarations (for example "add_to_build" -> "AddToBuild") so non-envelope
// types named after calling RPC methods ("AddToBuildBase") are rejected.
func collectGoaMethodPrefixes(file *ast.File, prefixes map[string]bool) {
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || dslFuncName(call.Fun) != "Method" {
			return true
		}
		if raw, ok := stringArg(call, 0); ok && strings.Contains(raw, "_") {
			if prefix := snakeToPascal(raw); prefix != "" {
				prefixes[prefix] = true
			}
		}
		return true
	})
}

// snakeToPascal converts a snake_case Goa method name to its PascalCase prefix.
func snakeToPascal(raw string) string {
	var b strings.Builder
	for part := range strings.SplitSeq(raw, "_") {
		if part == "" {
			continue
		}
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}

// checkGoaDesign enforces domain-noun type names and explicit TypeName on OneOf unions.
func checkGoaDesign(fset *token.FileSet, file *ast.File, methodPrefixes map[string]bool, findings *[]error) {
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := dslFuncName(call.Fun)
		switch name {
		case "Type", "TypeName":
			if typeName, ok := stringArg(call, 0); ok {
				validateDesignTypeName(fset, call.Pos(), typeName, methodPrefixes, findings)
			}
		case "ResultType":
			if typeName, ok := stringArg(call, 1); ok && !strings.Contains(typeName, "/") {
				validateDesignTypeName(fset, call.Pos(), typeName, methodPrefixes, findings)
			}
		case "OneOf":
			if !oneOfDeclaresTypeName(call) {
				pos := fset.Position(call.Pos())
				*findings = append(*findings, fmt.Errorf(
					"%s:%d: OneOf must declare an explicit domain TypeName(...)",
					pos.Filename, pos.Line,
				))
			}
		}
		return true
	})
}

// validateDesignTypeName rejects type names formed from calling methods, prepositions, field roles, or containers.
func validateDesignTypeName(
	fset *token.FileSet, pos token.Pos, name string, methodPrefixes map[string]bool, findings *[]error,
) {
	if allowedDomainTypeNames[name] {
		return
	}
	bad := forbiddenExactTypeNames[name]
	if !bad {
		for _, suffix := range forbiddenTypeSuffixes {
			if strings.HasSuffix(name, suffix) && len(name) > len(suffix) {
				bad = true
				break
			}
		}
	}
	if !bad {
		for prefix := range methodPrefixes {
			if strings.HasPrefix(name, prefix) && len(name) > len(prefix) {
				rest := name[len(prefix):]
				if rest != "Payload" && rest != "Result" {
					bad = true
					break
				}
			}
		}
	}
	if bad {
		loc := fset.Position(pos)
		*findings = append(*findings, fmt.Errorf(
			"%s:%d: Goa type %q must be a domain noun, not a method/field/container role",
			loc.Filename, loc.Line, name,
		))
	}
}

// oneOfDeclaresTypeName checks that a Goa OneOf closure calls TypeName("...").
func oneOfDeclaresTypeName(call *ast.CallExpr) bool {
	if len(call.Args) == 0 {
		return false
	}
	fn, ok := call.Args[len(call.Args)-1].(*ast.FuncLit)
	if !ok || fn.Body == nil {
		return false
	}
	for _, stmt := range fn.Body.List {
		exprStmt, ok := stmt.(*ast.ExprStmt)
		if !ok {
			continue
		}
		inner, ok := exprStmt.X.(*ast.CallExpr)
		if !ok {
			continue
		}
		if dslFuncName(inner.Fun) == "TypeName" {
			if value, ok := stringArg(inner, 0); ok && strings.TrimSpace(value) != "" {
				return true
			}
		}
	}
	return false
}

// dslFuncName extracts the unqualified function name from a Goa DSL call.
func dslFuncName(expr ast.Expr) string {
	switch fn := expr.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		return fn.Sel.Name
	default:
		return ""
	}
}

// stringArg returns the string literal at index idx of call.Args when static.
func stringArg(call *ast.CallExpr, idx int) (string, bool) {
	if idx >= len(call.Args) {
		return "", false
	}
	lit, ok := call.Args[idx].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

var (
	forbiddenRoleStates = map[string]bool{
		"needs_you": true,
		"error":     true,
	}
	forbiddenRoleAttentions = map[string]bool{
		"none":       true,
		"auth":       true,
		"permission": true,
		"question":   true,
		"silent":     true,
		"unknown":    true,
	}
)

// checkSingleOwnerRoleAttention rejects raw role.State == "needs_you"/"error"
// and role.Attention string checks outside internal/controlplane/role_attention.go
// so GetWorkspace, BuildTargetProgress, and ProjectStatus never drift apart.
func checkSingleOwnerRoleAttention(fset *token.FileSet, file *ast.File, findings *[]error) {
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.BinaryExpr:
			if n.Op != token.EQL && n.Op != token.NEQ {
				return true
			}
			checkRoleSelectorLiteral(fset, n.Pos(), n.X, n.Y, findings)
			checkRoleSelectorLiteral(fset, n.Pos(), n.Y, n.X, findings)
		case *ast.SwitchStmt:
			sel, ok := n.Tag.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "State" && sel.Sel.Name != "Attention") || n.Body == nil {
				return true
			}
			for _, stmt := range n.Body.List {
				cc, ok := stmt.(*ast.CaseClause)
				if !ok {
					continue
				}
				for _, expr := range cc.List {
					checkRoleSelectorLiteral(fset, expr.Pos(), sel, expr, findings)
				}
			}
		}
		return true
	})
}

// checkRoleSelectorLiteral flags comparisons of a .State or .Attention selector
// against TeamRoleState attention/error literals outside the canonical owner.
func checkRoleSelectorLiteral(fset *token.FileSet, pos token.Pos, lhs, rhs ast.Expr, findings *[]error) {
	sel, ok := lhs.(*ast.SelectorExpr)
	if !ok {
		return
	}
	lit, ok := rhs.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return
	}
	value, err := strconv.Unquote(lit.Value)
	if err != nil {
		return
	}
	switch sel.Sel.Name {
	case "State":
		if forbiddenRoleStates[value] {
			loc := fset.Position(pos)
			*findings = append(*findings, fmt.Errorf(
				"%s:%d: check role state %q through internal/controlplane/role_attention.go instead of comparing .State directly",
				loc.Filename, loc.Line, value,
			))
		}
	case "Attention":
		if forbiddenRoleAttentions[value] {
			loc := fset.Position(pos)
			*findings = append(*findings, fmt.Errorf(
				"%s:%d: check role attention %q through internal/controlplane/role_attention.go instead of comparing .Attention directly",
				loc.Filename, loc.Line, value,
			))
		}
	}
}
