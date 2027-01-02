// Command archcheck enforces Highbay's structural Go and Goa design invariants
// across handwritten sources: domain-noun Goa type and OneOf union names,
// gen-prefixed aliases for generated packages, generated clients instead of
// handwritten HTTP requests in domain packages, single-owner role attention,
// assignment delivery and landed-change reads in internal/controlplane,
// person-answer delivery, saved-record dependency direction, one owner for the
// files of saved cards and evaluations, the write lock around each card save,
// browser-only tests that a CI job runs, the 1,000-line limit on handwritten Go
// files, and the line limit on the control-plane package.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	maxHandwrittenGoLines = 1000
	// controlPlanePackage is the directory controlPlaneLineCeiling limits.
	controlPlanePackage = "internal/controlplane"
	// controlPlaneLineCeiling caps the handwritten lines directly in
	// controlPlanePackage, without its tests and the packages below it. Nobody
	// can read that package as a whole, so it may only shrink. Lower the number
	// when code moves out.
	controlPlaneLineCeiling = 106487
)

// legacyLineCeilings caps the 5 pre-existing handwritten files above 1,000 lines
// so they can only shrink as responsibilities are extracted, never grow.
var legacyLineCeilings = map[string]int{
	"cmd/highbay/setup.go":                  1025,
	"design/design.go":                      1150,
	"internal/controlplane/controlplane.go": 1510,
	"internal/controlplane/init_project.go": 1200,
	"internal/controlplane/merge.go":        1080,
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
	// browserTestsOutsideConvention names, by package, the browser-only tests
	// that run without the InARealBrowser naming docs/REFERENCE.md documents.
	browserTestsOutsideConvention = map[string]bool{
		// Full / browser selects it by name: it starts its own child helper.
		"internal/testbrowser.TestRealBrowserEndsWithItsTest": true,
		// TestRealBrowserEndsWithItsTest runs it as that child; alone it skips.
		"internal/testbrowser.TestRealBrowserHelper": true,
		// The Full / ux-scenarios jobs run it by group through
		// .github/scripts/ux-scenarios.sh.
		"internal/project.TestUXScenariosInBrowser": true,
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
	var controlPlaneLines int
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
		if strings.HasPrefix(rel, ".github/scripts/") {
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
		if isTest {
			checkBrowserTestSelection(rel, fset, file, &findings)
		}
		if !isTest {
			lines := countLines(raw)
			checkLineBudget(rel, lines, &findings)
			if filepath.ToSlash(filepath.Dir(rel)) == controlPlanePackage {
				controlPlaneLines += lines
			}
			checkNoUXPlayerImports(rel, fset, file, &findings)
			if strings.HasPrefix(rel, "internal/controlplane/internal/records/") {
				checkRecordImports(fset, file, &findings)
			} else if strings.HasPrefix(rel, "internal/controlplane/") {
				checkRecordFileOwner(fset, file, &findings)
				checkCardSaveLock(fset, file, &findings)
			}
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
					checkAssignmentDeliveryOwner(rel, fset, file, &findings)
				}
				checkLandedChangeReaders(fset, file, &findings)
			}
			if strings.HasPrefix(rel, "internal/project/") {
				checkRoleAvailabilityOwner(rel, fset, file, &findings)
				checkPersonQuestionDeliveryOwner(rel, fset, file, &findings)
			}
			checkManagedSessionWriters(rel, fset, file, &findings)
		}
		return nil
	})
	for _, unit := range designFiles {
		checkGoaDesign(unit.fset, unit.file, methodPrefixes, &findings)
	}
	if controlPlaneLines > controlPlaneLineCeiling {
		findings = append(findings, fmt.Errorf(
			"%s: %d handwritten lines exceed the package's %d-line ceiling; put the new code in its own package under internal/",
			controlPlanePackage, controlPlaneLines, controlPlaneLineCeiling,
		))
	}
	return errors.Join(err, errors.Join(findings...))
}

// checkPersonQuestionDeliveryOwner keeps writes to the saved question list
// in its owner. Only commitPersonAnswerDelivery may remove an answer.
func checkPersonQuestionDeliveryOwner(rel string, fset *token.FileSet, file *ast.File, findings *[]error) {
	report := func(node ast.Node) {
		*findings = append(*findings, fmt.Errorf("%s: write saved person questions through their delivery owner",
			fset.Position(node.Pos())))
	}
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		name := function.Name.Name
		ownsQuestions := rel == "internal/project/person_questions.go"
		maySave := ownsQuestions && (name == "commitPersonAnswerDelivery" ||
			name == "saveAskedPersonQuestion" || name == "savePersonAnswer" || name == "DismissPersonQuestion")
		mayAssign := ownsQuestions && name == "savePersonQuestions" ||
			rel == "internal/project/team_actions.go" && name == "ReadWorkspaceTeam"
		ast.Inspect(function.Body, func(node ast.Node) bool {
			switch expr := node.(type) {
			case *ast.SelectorExpr:
				if expr.Sel.Name == "savePersonQuestions" && !maySave {
					report(expr)
				}
			case *ast.AssignStmt:
				for _, lhs := range expr.Lhs {
					if target, ok := ast.Unparen(lhs).(*ast.SelectorExpr); ok &&
						target.Sel.Name == "PersonQuestions" && !mayAssign {
						report(lhs)
					}
				}
			}
			return true
		})
	}
}

// checkAssignmentDeliveryOwner prevents preparation and action handlers
// from acknowledging work or taking a writable address of a read marker.
// Resets, history copies, and result projections do not acknowledge work.
func checkAssignmentDeliveryOwner(
	rel string, fset *token.FileSet, file *ast.File, findings *[]error,
) {
	report := func(field *ast.Ident) {
		*findings = append(*findings, fmt.Errorf(
			"%s: assignment delivery is recorded only by assignment_delivery.go",
			fset.Position(field.Pos()),
		))
	}
	for _, decl := range file.Decls {
		name := ""
		if fn, ok := decl.(*ast.FuncDecl); ok {
			name = fn.Name.Name
		}
		var passingCheck *ast.FuncLit
		ast.Inspect(decl, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				switch node.Sel.Name {
				case "consumeBuilderCopyResume", "markDelivered":
					report(node.Sel)
				}
			case *ast.UnaryExpr:
				if field, ok := ast.Unparen(node.X).(*ast.SelectorExpr); ok &&
					node.Op == token.AND &&
					(assignmentDeliveryField(field.Sel.Name) || field.Sel.Name == "RepairNoticeKind") {
					report(field.Sel)
				}
			case *ast.AssignStmt:
				if rel == "internal/controlplane/studio_slice_check.go" && len(node.Lhs) == 1 && len(node.Rhs) == 1 {
					if id, ok := node.Lhs[0].(*ast.Ident); ok && id.Name == "applyCheckedSlice" {
						passingCheck, _ = node.Rhs[0].(*ast.FuncLit)
					}
				}
				for i, lhs := range node.Lhs {
					if index, ok := ast.Unparen(lhs).(*ast.IndexExpr); ok {
						lhs = index.X
					}
					field, ok := ast.Unparen(lhs).(*ast.SelectorExpr)
					if !ok {
						continue
					}
					var rhs ast.Expr
					if len(node.Lhs) == len(node.Rhs) {
						rhs = node.Rhs[i]
					}
					if field.Sel.Name == "RepairNoticeKind" {
						if allowRepairNoticeWrite(rel, name, passingCheck, field, rhs) {
							continue
						}
						report(field.Sel)
					} else if assignmentDeliveryField(field.Sel.Name) {
						if id, ok := rhs.(*ast.Ident); ok && id.Name == "false" {
							continue
						}
						if field.Sel.Name == "Read" && isAssignmentReadProjection(rel, name, field.X) {
							continue
						}
						report(field.Sel)
					}
				}
			case *ast.CompositeLit:
				typ, ok := node.Type.(*ast.Ident)
				if !ok {
					break
				}
				switch typ.Name {
				case "builderAssignment", "closedBuilderWork", "testWriterAssignment", "sliceAssignment", "finishedBuild":
					for _, el := range node.Elts {
						item, ok := el.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						if field, ok := item.Key.(*ast.Ident); ok && assignmentDeliveryField(field.Name) &&
							!allowAssignmentMarkerCopy(rel, name, field.Name, item.Value) {
							report(field)
						}
					}
				}
			}
			return true
		})
	}
}

// assignmentDeliveryField names persisted markers on build records.
func assignmentDeliveryField(name string) bool {
	switch name {
	case "Read", "OutcomeRead", "TestWriterRead", "TestWriterOutcomeRead", "TerminalRead", "LegacyHandle":
		return true
	default:
		return false
	}
}

// allowRepairNoticeWrite permits repair producers to create notices and a
// passing check to resolve its own notice without an assignment read.
func allowRepairNoticeWrite(
	rel, fn string, passingCheck *ast.FuncLit, field *ast.SelectorExpr, rhs ast.Expr,
) bool {
	if value, ok := rhs.(*ast.BasicLit); ok && value.Value == "\"\"" {
		return passingCheck != nil && passingCheck.Pos() < field.Pos() && field.End() < passingCheck.End()
	}
	id, ok := rhs.(*ast.Ident)
	return ok &&
		((rel == "internal/controlplane/studio_slices.go" && fn == "claimQueuedSliceForSlot" && id.Name == "repairNotice") ||
			(rel == "internal/controlplane/studio_repair_routing.go" && fn == "reopenStudioSlicesForRepair" && id.Name == "repairKind"))
}

// isAssignmentReadProjection permits the two generated reply types to
// expose the committed read status without changing the saved record.
func isAssignmentReadProjection(rel, fn string, receiver ast.Expr) bool {
	id, ok := receiver.(*ast.Ident)
	return ok &&
		((rel == "internal/controlplane/workers.go" && fn == "readTestWriterAssignment" && id.Name == "progress") ||
			(rel == "internal/controlplane/studio_slices.go" && fn == "getStudioBuilderAssignment" && id.Name == "assignment"))
}

// allowAssignmentMarkerCopy preserves the existing marker on report and
// when the current build moves to history.
func allowAssignmentMarkerCopy(rel, fn, field string, rhs ast.Expr) bool {
	if id, ok := rhs.(*ast.Ident); ok && id.Name == "false" {
		return true
	}
	from, ok := rhs.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch {
	case rel == "internal/controlplane/open_build_record.go" && fn == "finishCurrentBuild":
		return (field == "Read" && from.Sel.Name == "TerminalRead") ||
			(field == "TestWriterRead" && from.Sel.Name == "Read") ||
			(field == "TestWriterOutcomeRead" && from.Sel.Name == "OutcomeRead")
	case rel == "internal/controlplane/workers.go" && fn == "ReportTestsFinished":
		return field == "Read" && from.Sel.Name == "Read"
	default:
		return false
	}
}

// checkManagedSessionWriters restricts the CLI lifecycle writes to commands
// that own the project start lock and wait for the card store to be idle:
// project stop and down.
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

// checkLandedChangeReaders keeps change summaries and drawing repair verification
// on the shared selection of recorded Build targets.
func checkLandedChangeReaders(fset *token.FileSet, file *ast.File, findings *[]error) {
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		var owner string
		switch function.Name.Name {
		case "GetWorkspace", "GetBuild", "GetChange", "ListChanges", "ProjectStatus",
			"workspaceOverview", "readProjectChanges", "projectStatusCard":
			owner = "projectBuilds.mergedAgreements"
		case "architectureRepairLanding":
			owner = "projectBuilds.landedTargets"
		default:
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok &&
				(selector.Sel.Name == "Finished" || selector.Sel.Name == "mergedTarget") {
				location := fset.Position(selector.Pos())
				*findings = append(*findings, fmt.Errorf(
					"%s:%d: read landed changes through %s",
					location.Filename, location.Line, owner,
				))
			}
			return true
		})
	}
}

// countLines counts the lines of a source file, including a last line that has
// no line break.
func countLines(raw []byte) int {
	lines := bytes.Count(raw, []byte{'\n'})
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		lines++
	}
	return lines
}

// checkLineBudget enforces the 1,000-line limit on handwritten production Go files.
func checkLineBudget(rel string, lines int, findings *[]error) {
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

// checkRecordImports keeps filesystem operations independent of the
// control-plane operations that decide what to save.
func checkRecordImports(fset *token.FileSet, file *ast.File, findings *[]error) {
	const parent = "github.com/goadesign/highbay/internal/controlplane"
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if path == parent || strings.HasPrefix(path, parent+"/") {
			pos := fset.Position(spec.Pos())
			*findings = append(*findings, fmt.Errorf(
				"%s:%d: saved records must not depend on control-plane operations in %q",
				pos.Filename, pos.Line, path,
			))
		}
	}
}

// checkRecordFileOwner leaves the files of saved cards and evaluations to the
// records package, which makes each save safe. The control plane keeps other
// files in the same directory, so it could open or replace one of these by
// name. It may not name the evaluations folder, join a path to the staging
// file, or build a card's file name, which is one value followed by .json.
// A name that starts with a prefix belongs to another record.
func checkRecordFileOwner(fset *token.FileSet, file *ast.File, findings *[]error) {
	text := func(node ast.Expr) string {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return ""
		}
		value, err := strconv.Unquote(literal.Value)
		if err != nil {
			return ""
		}
		return value
	}
	ast.Inspect(file, func(node ast.Node) bool {
		var named bool
		switch node := node.(type) {
		case *ast.BasicLit:
			value := text(node)
			folder, _, _ := strings.Cut(value, "/")
			named = folder == "evaluations" || value == "%x.json" || value == "%s.json"
		case *ast.BinaryExpr:
			_, prefixed := node.X.(*ast.BinaryExpr)
			named = node.Op == token.ADD && text(node.Y) == ".json" && !prefixed
		case *ast.CallExpr:
			selector, ok := node.Fun.(*ast.SelectorExpr)
			named = ok && selector.Sel.Name == "Join" && slices.ContainsFunc(node.Args, func(arg ast.Expr) bool {
				return text(arg) == "pending"
			})
		}
		if named {
			pos := fset.Position(node.Pos())
			*findings = append(*findings, fmt.Errorf(
				"%s:%d: only the records package may name the file of a saved card or evaluation; use records.Store",
				pos.Filename, pos.Line,
			))
		}
		return true
	})
}

// checkCardSaveLock requires the control plane's write lock around every save
// of a change card. Without it, a save can replace an answer or agreement that
// another request stored since this one read the card. A function takes the
// lock before its first save, or its name ends in Locked and its caller holds
// it. The check reads the order of the calls in one function, so a card read
// before the lock remains for the reviewer to find.
func checkCardSaveLock(fset *token.FileSet, file *ast.File, findings *[]error) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || strings.HasSuffix(fn.Name.Name, "Locked") {
			continue
		}
		// locked holds each value whose own mu this function has locked so far.
		locked := make(map[string]bool)
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			method, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			field, ok := method.X.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			holder := types.ExprString(field.X)
			switch field.Sel.Name + "." + method.Sel.Name {
			case "mu.Lock":
				locked[holder] = true
			case "cards.save", "cards.saveAt":
				if !locked[holder] {
					pos := fset.Position(call.Pos())
					*findings = append(*findings, fmt.Errorf(
						"%s:%d: %s saves a card without the write lock; call %s.mu.Lock first, or end its name in Locked when its caller holds the lock",
						pos.Filename, pos.Line, fn.Name.Name, holder,
					))
				}
			}
			return true
		})
	}
}

// checkBrowserTestSelection enforces the browser test naming convention. A
// test file whose //go:build line needs the browser tag compiles in no other
// build, and Full / browser runs only the top-level tests of internal/project
// and internal/controlplane whose names end with InARealBrowser. Every other
// top-level function named Test..., except TestMain, would never run, unless
// browserTestsOutsideConvention names it.
func checkBrowserTestSelection(rel string, fset *token.FileSet, file *ast.File, findings *[]error) {
	browserOnly, err := needsBrowserTag(file)
	if err != nil {
		*findings = append(*findings, fmt.Errorf("%s: %w", rel, err))
	}
	if !browserOnly {
		return
	}
	pkg := filepath.ToSlash(filepath.Dir(rel))
	jobPackage := pkg == "internal/project" || pkg == "internal/controlplane"
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name == "TestMain" ||
			!strings.HasPrefix(fn.Name.Name, "Test") {
			continue
		}
		name := fn.Name.Name
		if browserTestsOutsideConvention[pkg+"."+name] ||
			(jobPackage && strings.HasSuffix(name, "InARealBrowser")) {
			continue
		}
		pos := fset.Position(fn.Pos())
		*findings = append(*findings, fmt.Errorf(
			"%s:%d: %s compiles only with the browser tag, but Full / browser runs only "+
				"internal/project and internal/controlplane tests ending in InARealBrowser",
			pos.Filename, pos.Line, name,
		))
	}
}

// needsBrowserTag reports whether the file's //go:build expression names the
// browser tag and is false with browser unset and every other tag set, as
// "browser && (darwin || linux)" is. A line without browser, such as
// "!windows", never counts.
func needsBrowserTag(file *ast.File) (bool, error) {
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, c := range group.List {
			if !constraint.IsGoBuild(c.Text) {
				continue
			}
			expr, err := constraint.Parse(c.Text)
			if err != nil {
				return false, err
			}
			// Eval asks about every tag the expression names.
			named := false
			needed := !expr.Eval(func(tag string) bool {
				named = named || tag == "browser"
				return tag != "browser"
			})
			return named && needed, nil
		}
	}
	return false, nil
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
