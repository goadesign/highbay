// This file checks the generated Build candidate before it can publish a
// base branch for a separate drawing review.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/format"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strings"

	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
)

const (
	// modelViewerOutput is the native Model consumed by Architecture.
	modelViewerOutput = "diagram/design.json"
	// structurizrModelOutput is the exported Model under gen.
	structurizrModelOutput = "gen/structurizr/model.json"
)

// checkArchitectureRepairDesign proves that the exact design draws the
// missing connections and leaves Story, Decisions, and service behavior intact.
func checkArchitectureRepairDesign(before, after *designeval.SystemEvaluation, affected int) error {
	if before == nil || after == nil {
		return genhighbay.MakeUnprocessable(errors.New("Check both the starting and repaired Model before building the separate repair."))
	}
	repaired, unexpected, err := designeval.RepairsAuthoredDrawings(before, after, evaluatedServiceKeys(before))
	if err != nil {
		return err
	}
	if unexpected != nil {
		return genhighbay.MakeUnprocessable(fmt.Errorf(
			"The drawing review adds a connection from %q to %q that can change an interaction or generated client. Remove that connection and add only the missing system-level Uses relationship. Then call refresh_drawing_review again.",
			unexpected.From, unexpected.To,
		))
	}
	if !repaired {
		return genhighbay.MakeUnprocessable(errors.New("Show the missing views or connections from the starting Model and preserve the existing interactions before building this repair."))
	}
	if affected != 0 || !reflect.DeepEqual(before.Areas, after.Areas) ||
		!reflect.DeepEqual(before.Flows, after.Flows) || !reflect.DeepEqual(before.Decisions, after.Decisions) ||
		!reflect.DeepEqual(before.PulseStreams, after.PulseStreams) || !reflect.DeepEqual(before.PulsePools, after.PulsePools) {
		return genhighbay.MakeUnprocessable(errors.New("The separate repair changes service behavior or the Story. Ask the Architect to keep only the drawing review in this proposal."))
	}
	return nil
}

// assessArchitectureRepair ties a proposal's evaluated drawing changes to
// the original feature's accepted starting evidence. This determines whether
// Agreement can reuse the finished Flow. Build separately checks exact bytes.
func (c *ControlPlane) assessArchitectureRepair(
	ctx context.Context, revision storedRevision,
) (bool, *genhighbay.StudioAgreementBlocker, error) {
	brief, _, err := c.cards.loadBrief(revision.card.ChangeID)
	if err != nil || brief.ArchitectureRepairFor == "" {
		return false, nil, err
	}
	feature, repair, err := c.cards.openArchitectureRepairForBrief(brief)
	if err != nil {
		return false, nil, err
	}
	block := func(message string) (bool, *genhighbay.StudioAgreementBlocker, error) {
		return false, &genhighbay.StudioAgreementBlocker{
			Kind: "architecture_repair", TargetKey: &brief.ArchitectureRepairFor, Message: message,
		}, nil
	}
	if repair == nil {
		return block("This separate drawing review is closed. Reopen the original feature to see its current step.")
	}
	offer, err := feature.separateRepairOffer(feature.latest())
	if err != nil {
		return false, nil, err
	}
	if offer != architectureRepairAvailable || revision.baselineCommit != string(repair.StartingCommit) {
		return block("Check the drawing review on the starting commit named by the original proposal before agreeing.")
	}
	repo, prefix, branch, checkout, err := readDrawingReviewCheckout(ctx, feature.latest().architectureReview.Target)
	if err != nil {
		return false, nil, err
	}
	if branch != repair.Branch || checkout.Commit != repair.StartingCommit {
		return block("Open the original feature to see the branch and commit this drawing review needs.")
	}
	_, prerequisite, err := c.drawingReviewRequirements(ctx, repo, prefix, string(repair.StartingCommit), feature.latest().architectureReview)
	if err != nil {
		return false, nil, err
	}
	if prerequisite != "" {
		return block(refuseDrawingReviewPrerequisite(prerequisite).Message)
	}
	if err := c.cards.readRevisionEvaluations(&revision); err != nil {
		return false, nil, err
	}
	paths, err := c.cards.changedDesignPaths(ctx, revision.baselineDesignCommit, revision.designCommit)
	if err != nil {
		return false, nil, err
	}
	before, after := workflowOf(revision.baselineEval), workflowOf(revision.systemEval)
	if before == nil || after == nil {
		return block("Check both the starting and repaired Model before agreeing to the separate repair.")
	}
	changes := designeval.CompareServiceInputs(before.Services, after.Services, paths)
	if err := checkArchitectureRepairDesign(revision.baselineEval, revision.systemEval, len(changes)); err != nil {
		if refusal, ok := requestErrorOwner(err).(*goa.ServiceError); ok && !refusal.Fault {
			return block(refusal.Message)
		}
		return false, nil, err
	}
	return true, nil, nil
}

// keepUnchangedDrawingSources uses the approved starting tree's exact bytes
// for files whose saved design did not change. The changed paths keep the
// Architect's agreed edits, including deletions, for the candidate tree check.
func (s *cardStore) keepUnchangedDrawingSources(
	ctx context.Context, baseline, agreed, entryDir string, previous, authored map[string]string,
) error {
	changed, err := s.changedDesignPaths(ctx, baseline, agreed)
	if err != nil {
		return err
	}
	for name, text := range previous {
		if _, edited := slices.BinarySearch(changed, name); !edited && validScopedProvenancePath(name, entryDir) {
			authored[name] = text
		}
	}
	return nil
}

// checkArchitectureRepairTree compares every changed entry in the candidate
// with its starting commit. Git reports a rename as a removal and an addition.
// Only existing Model declarations, owned pictures, and the exact announced
// verification prerequisites may change.
func checkArchitectureRepairTree(
	ctx context.Context, repo, prefix, base, candidate string, additions map[string][]byte,
) (retErr error) {
	diff, err := runGitRead(ctx, repo, "diff-tree", "-r", "-z", "--raw", "--no-renames", "--ignore-submodules=none", base, candidate, "--")
	if err != nil {
		return err
	}
	delta := strings.Split(strings.TrimSuffix(string(diff), "\x00"), "\x00")
	if len(diff) == 0 || len(delta)%2 != 0 {
		return errors.New("the drawing review has no readable changes in its generated tree")
	}
	start := gitread.NewModuleSource(ctx, repo, prefix, base)
	next := gitread.NewModuleSource(ctx, repo, prefix, candidate)
	defer func() { retErr = errors.Join(retErr, start.Close(), next.Close()) }()
	var sourceChanged, modelGenerated bool
	var added int
	for i := 0; i < len(delta); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(delta[i], ":"))
		file := delta[i+1]
		name, local := strings.CutPrefix(file, prefix)
		if len(meta) != 5 || !local || meta[1] != "100644" {
			return architectureRepairFileChanged(file)
		}
		if want, allowed := additions[name]; allowed && meta[0] == "000000" {
			actual, _, err := readGitBlob(ctx, repo, candidate, file)
			if err != nil {
				return err
			}
			if !bytes.Equal(want, actual) {
				return architectureRepairFileChanged(file)
			}
			added++
			continue
		}
		if meta[0] != "100644" {
			return architectureRepairFileChanged(file)
		}
		switch name {
		case modelViewerOutput, genpublish.OutputsPath:
			continue
		case structurizrModelOutput:
			modelGenerated = true
			continue
		}
		if !designeval.IsAuthoredDesignPath(name) || !strings.HasSuffix(name, ".go") {
			return architectureRepairFileChanged(file)
		}
		before, _, err := readGitBlob(ctx, repo, base, file)
		if err != nil {
			return err
		}
		after, _, err := readGitBlob(ctx, repo, candidate, file)
		if err != nil {
			return err
		}
		if !onlyModelDeclarationsChanged(before, after) {
			return architectureRepairFileChanged(file)
		}
		sourceChanged = true
	}
	if !sourceChanged {
		return genhighbay.MakeUnprocessable(errors.New("The repair does not change an authored Model declaration. Open the proposal and check its starting and proposed drawings."))
	}
	if added != len(additions) {
		return errors.New("the drawing review candidate is missing an announced verification prerequisite")
	}
	before, err := genpublish.ReadOutputs(start)
	if err != nil {
		return err
	}
	after, err := genpublish.ReadOutputs(next)
	if err != nil {
		return err
	}
	for _, name := range after.ChangedPaths(before) {
		if name != structurizrModelOutput {
			return architectureRepairFileChanged(name)
		}
	}
	if modelGenerated {
		owned, err := after.Owns(structurizrModelOutput)
		if err != nil {
			return err
		}
		if !owned {
			return architectureRepairFileChanged(structurizrModelOutput)
		}
	}
	return nil
}

// onlyModelDeclarationsChanged compares the complete Go files with the direct
// Model DSL declarations removed. Changes to imports, helpers, declarations
// outside the Model, and package or build constraints cannot pass as drawings.
func onlyModelDeclarationsChanged(before, after []byte) bool {
	if !slices.EqualFunc(goGenerateLines(before), goGenerateLines(after), bytes.Equal) {
		return false
	}
	original, oldModel, err := withoutModelDeclarations(before)
	if err != nil || !oldModel {
		return false
	}
	next, newModel, err := withoutModelDeclarations(after)
	return err == nil && newModel && bytes.Equal(original, next)
}

// goGenerateLines reads the exact commands in file order. Go generate scans
// raw lines, including lines inside block comments and string literals.
func goGenerateLines(source []byte) [][]byte {
	var directives [][]byte
	for line := range bytes.Lines(source) {
		if bytes.HasPrefix(line, []byte("//go:generate ")) || bytes.HasPrefix(line, []byte("//go:generate\t")) {
			directives = append(directives, line)
		}
	}
	return directives
}

// withoutModelDeclarations removes the Model DSL's standalone Design
// declarations and their ordinary comments from a temporary syntax tree.
// Other declarations, comments and directives remain for comparison.
func withoutModelDeclarations(source []byte) ([]byte, bool, error) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "", source, parser.ParseComments)
	if err != nil {
		return nil, false, err
	}
	for _, spec := range file.Imports {
		if spec.Path.Value != `"goa.design/model/dsl"` {
			continue
		}
		alias := "dsl"
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		declarations := file.Decls[:0]
		found := false
		for _, declaration := range file.Decls {
			if group, ok := declaration.(*ast.GenDecl); ok && isModelDeclaration(group, alias) {
				found = true
				file.Comments = slices.DeleteFunc(file.Comments, func(comments *ast.CommentGroup) bool {
					return ordinaryModelComments(group, comments)
				})
				continue
			}
			declarations = append(declarations, declaration)
		}
		file.Decls = declarations
		var result bytes.Buffer
		err := format.Node(&result, files, file)
		return result.Bytes(), found, err
	}
	return nil, false, nil
}

// ordinaryModelComments reports whether the whole comment group belongs to a
// Model declaration and contains only explanatory text. Keep mixed groups
// intact so directives and adjacent comments remain in the comparison.
func ordinaryModelComments(model *ast.GenDecl, comments *ast.CommentGroup) bool {
	spec := model.Specs[0].(*ast.ValueSpec)
	if comments != model.Doc && comments != spec.Comment &&
		(comments.Pos() < model.Pos() || comments.End() > model.End()) {
		return false
	}
	return !slices.ContainsFunc(comments.List, func(comment *ast.Comment) bool {
		return strings.HasPrefix(comment.Text, "//go:") ||
			strings.HasPrefix(comment.Text, "//line ") || strings.HasPrefix(comment.Text, "/*line ") ||
			strings.HasPrefix(comment.Text, "//export ") || strings.HasPrefix(comment.Text, "//extern ") ||
			constraint.IsPlusBuild(comment.Text)
	})
}

// isModelDeclaration recognizes one blank-identifier Model registration
// through the file's declared DSL import.
func isModelDeclaration(group *ast.GenDecl, alias string) bool {
	if group.Tok != token.VAR || len(group.Specs) != 1 {
		return false
	}
	spec := group.Specs[0].(*ast.ValueSpec)
	if len(spec.Names) != 1 || spec.Names[0].Name != "_" || len(spec.Values) != 1 {
		return false
	}
	call, ok := spec.Values[0].(*ast.CallExpr)
	if !ok {
		return false
	}
	if alias == "." {
		name, ok := call.Fun.(*ast.Ident)
		return ok && name.Name == "Design"
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Design" {
		return false
	}
	name, ok := selector.X.(*ast.Ident)
	return ok && name.Name == alias
}

// architectureRepairFileChanged reports the first unrelated path in the
// generated base so the owner can ask the Architect for a narrower repair.
func architectureRepairFileChanged(name string) error {
	return genhighbay.MakeUnprocessable(fmt.Errorf(
		"The drawing review changes %q outside its Model drawings. Ask the Architect to revise the repair before building it.",
		name,
	))
}
