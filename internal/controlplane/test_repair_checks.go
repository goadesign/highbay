// This file verifies a candidate and then tests it with the original test tree.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"go.opentelemetry.io/otel"
	"golang.org/x/mod/modfile"
)

// repairCandidateModule names the candidate inside the paired repair export.
const repairCandidateModule = "candidate"

// goaValidationLocation matches the declaration prefix Goa prints for
// validation errors. The example values and field names stay in its output.
var goaValidationLocation = regexp.MustCompile(`^\[(.+\.go):([0-9]+)\] (.+?): (.*)$`)

// verifyTestRepair runs both proofs against the saved candidate, recording a
// second output ID only after the candidate's own tests pass.
func (c *ControlPlane) verifyTestRepair(ctx context.Context, repair testRepairRecord) {
	candidate := *repair.Candidate
	var verifyDesign func(context.Context, string) error
	var designOutput *string
	if repair.DependencyFloor != nil {
		verifyDesign = func(ctx context.Context, root string) error {
			candidate.DesignCheck, designOutput = c.checkRepairDesign(ctx, repair, root)
			if candidate.DesignCheck.State == "failed" {
				return errors.New(candidate.DesignCheck.Message)
			}
			return nil
		}
	}
	// Both operations borrow the same committed export. The original proof
	// owns it, but its output ID is only reported after the candidate passes.
	checkID, originalID := candidate.CandidateCheck.OpID, newOperationID()
	proofOp := &checkOperation{id: originalID, dir: filepath.Join(c.checkWorkDir, originalID), grantFD: -1, workspaceFD: -1}
	root := proofOp.path("committed-module")
	var proofLock *os.File
	defer func() {
		if proofLock != nil {
			if err := errors.Join(removeOperationScratch(proofOp.dir), proofLock.Close()); err != nil {
				otel.Handle(err)
			}
		}
	}()
	// The candidate's import evidence belongs to its own operation. As for a
	// baseline, a file the scan cannot parse fails only a passing verdict.
	var unparsable error
	check, image := c.runRepairVerdict(ctx, checkID, func(work context.Context) (checkHelperResult, error) {
		var err error
		proofLock, err = lockNewOperationDir(proofOp.dir)
		if err != nil {
			return checkHelperResult{}, err
		}
		if err := os.Mkdir(root, 0o700); err != nil {
			return checkHelperResult{}, err
		}
		if err := exportRepairProofTrees(work, repair, root); err != nil {
			return checkHelperResult{}, err
		}
		op := &checkOperation{id: checkID, dir: filepath.Join(c.checkWorkDir, checkID), grantFD: -1, workspaceFD: -1}
		lock, err := lockNewOperationDir(op.dir)
		if err != nil {
			return checkHelperResult{}, err
		}
		if err := captureRepositoryDiff(work, repair.Repo, string(repair.Target.Commit), string(repair.Candidate.Commit), op.dir); err != nil {
			return checkHelperResult{}, errors.Join(err, lock.Close(), removeOperationScratch(op.dir))
		}
		if unparsable, err = captureServiceImports(work, filepath.Join(root, repairCandidateModule), op.dir); err != nil {
			return checkHelperResult{}, errors.Join(err, lock.Close(), removeOperationScratch(op.dir))
		}
		if verifyDesign != nil {
			if err := verifyDesign(work, filepath.Join(root, repairCandidateModule)); err != nil {
				return checkHelperResult{}, errors.Join(err, lock.Close(), removeOperationScratch(op.dir))
			}
		}
		toolSetup, err := committedCheckToolSetup(work, repair.Repo, repair.Prefix,
			string(repair.Target.Commit), string(repair.Candidate.Commit))
		if err != nil {
			return checkHelperResult{}, errors.Join(err, lock.Close(), removeOperationScratch(op.dir))
		}
		return c.runBoundModuleCheck(work, op, checkToolRepair, lock,
			exportedModuleSnapshot{root: root, repairModule: repairCandidateModule, toolSetup: toolSetup})
	})
	if unparsable != nil && check.State == "passed" {
		check = repairSetupFailure(checkID, validText([]byte(clipText(incompleteImportReview(unparsable).Error(), 1500))))
	}
	candidate.CandidateCheck = check
	if check.State != "passed" {
		c.updateTestRepair(repair.ID, "checking", func(current *testRepairRecord) {
			current.State = "working"
			if check.State == "interrupted" && (ctx.Err() != nil || c.serverCtx.Err() != nil) {
				current.State = "interrupted"
			}
			current.Candidate = &candidate
			current.DesignOutput = designOutput
		})
		return
	}
	candidate.OriginalTestProof = repairSetupFailure(originalID, "Checking the starting commit's original tests and fixtures.")
	candidate.OriginalTestProof.State = "running"
	c.updateTestRepair(repair.ID, "checking", func(current *testRepairRecord) { current.Candidate = &candidate })
	proof, _ := c.runRepairVerdict(ctx, originalID, func(work context.Context) (checkHelperResult, error) {
		lock := proofLock
		proofLock = nil
		return c.runBoundModuleCheck(work, proofOp, checkToolOriginalTests, lock,
			exportedModuleSnapshot{root: root, toolsImage: image})
	})
	candidate.OriginalTestProof = proof
	c.updateTestRepair(repair.ID, "checking", func(current *testRepairRecord) {
		current.State = "working"
		if originalRepairProofComplete(proof) {
			current.State = "ready_for_approval"
		} else if proof.State == "interrupted" && (ctx.Err() != nil || c.serverCtx.Err() != nil) {
			current.State = "interrupted"
		}
		current.Candidate = &candidate
	})
}

// runRepairModuleCheck runs the committed Go module for Legacy cleanup.
func (c *ControlPlane) runRepairModuleCheck(
	ctx context.Context, opID, tool string, export func(context.Context, string) (map[string]checkToolSource, error),
) *genhighbay.RepairCheck {
	check, _ := c.runRepairVerdict(ctx, opID, func(work context.Context) (checkHelperResult, error) {
		return c.runExportedModuleCheck(work, opID, tool, func(dir string) (map[string]checkToolSource, error) {
			return export(work, dir)
		})
	})
	return check
}

// runRepairVerdict turns one supervised check result into a public verdict.
// Only the server can distinguish the deadline from a shutdown.
func (c *ControlPlane) runRepairVerdict(
	ctx context.Context, opID string, run func(context.Context) (checkHelperResult, error),
) (*genhighbay.RepairCheck, string) {
	work, cancel := c.checkDeadline(ctx)
	defer cancel()
	result, err := run(work)
	check := result.Repair
	cause := context.Cause(work)
	if cause == nil {
		if err != nil {
			return repairSetupFailure(opID, validText([]byte(clipText(err.Error(), 1500)))), ""
		}
		return check, result.ToolsImage
	}
	if err == nil && check.State != "interrupted" {
		return check, result.ToolsImage
	}
	var message string
	switch {
	case errors.Is(cause, errCheckTimeLimit):
		message = fmt.Sprintf("Highbay stopped the check at its time limit of %s.", c.checkTimeout)
	case c.serverCtx.Err() != nil:
		message = "The project server stopped before the check finished."
	default:
		message = "The check was canceled before it finished."
	}
	if err != nil {
		check = repairSetupFailure(opID, message)
	}
	check.State, check.Message = "interrupted", &message
	return check, ""
}

// checkRepairDesign evaluates the candidate and regenerates only
// inside its exported copy. A mismatch means the diff has stale generated code.
func (c *ControlPlane) checkRepairDesign(
	ctx context.Context, repair testRepairRecord, dir string,
) (*genhighbay.RepairDesignCheck, *string) {
	result := &genhighbay.RepairDesignCheck{State: "failed", ExampleLocations: []*genhighbay.RepairExampleLocation{}}
	commit := string(repair.Candidate.Commit)
	prefix := repair.Prefix
	if prefix != "" {
		prefix = strings.TrimSuffix(prefix, "/") + "/"
	}
	result.Message = "Highbay could not read the candidate's design files."
	root, err := os.OpenRoot(dir)
	if err != nil {
		return result, new(err.Error())
	}
	defer root.Close()
	files, err := designeval.ReadModuleSnapshotFromRoot(ctx, dir, root)
	if err != nil {
		return result, new(err.Error())
	}
	if err := preserveRepairReplacements(ctx, repair, files["go.mod"]); err != nil {
		result.Message = "The dependency update must keep the project's existing replacement modules."
		return result, new(err.Error())
	}
	authored, err := committedDesignFiles(ctx, repair.Repo, prefix, commit)
	if err != nil {
		return result, new(err.Error())
	}
	manifests := map[string]string{"go.mod": files["go.mod"], "go.sum": files["go.sum"]}
	if _, err := c.evaluateSystemAt(ctx, repair.Repo, prefix, commit, "", authored, manifests); err != nil {
		result.Message = "Highbay could not evaluate the updated design."
		output := designeval.GenerationDiagnostic(err)
		result.ExampleLocations = repairExampleLocations(output, repair.Target.Module, authored)
		if repair.DependencyFloor != nil && len(result.ExampleLocations) > 0 {
			result.Message = "Goa rejected examples in the candidate's design. The Architect can correct them in this update."
		}
		return result, &output
	}
	generated, err := c.evaluator.GenerateRepository(ctx, root, designeval.ModuleSnapshot{
		Files: files, Source: designeval.SourceFromRoot(root),
	})
	if err != nil {
		result.Message = "Highbay could not regenerate the candidate's design."
		return result, new(designeval.GenerationDiagnostic(err))
	}
	published, err := genpublish.Publish(ctx, root, generated)
	if err != nil {
		result.Message = "Highbay could not verify the candidate's generated files."
		return result, new(err.Error())
	}
	if len(published.Warnings) > 0 {
		result.Message = "Highbay could not complete the comparison of generated files."
		return result, new(strings.Join(published.Warnings, "\n"))
	}
	changed := slices.Concat(published.Added, published.Changed, published.Removed)
	for _, name := range published.WrittenFiles {
		if strings.HasPrefix(name, "gen/") {
			continue
		}
		before, found, err := readGitBlob(ctx, repair.Repo, commit, prefix+name)
		if err != nil {
			result.Message = "Highbay could not compare a generated file with the candidate."
			return result, new(err.Error())
		}
		after, err := root.ReadFile(filepath.FromSlash(name))
		if err != nil {
			result.Message = "Highbay could not read a regenerated file."
			return result, new(err.Error())
		}
		if !found || !bytes.Equal(before, after) {
			changed = append(changed, name)
		}
	}
	if len(changed) > 0 {
		result.Message = "The candidate's generated files need to be updated."
		return result, new("Regeneration changed these paths:\n" + strings.Join(changed, "\n"))
	}
	result.State = "passed"
	result.Message = "The design evaluated and regenerated without changes to its generated contracts."
	return result, nil
}

// preserveRepairReplacements requires the same replacement targets. A
// versioned replacement may move to a compatible version of its own module.
func preserveRepairReplacements(ctx context.Context, repair testRepairRecord, manifest string) error {
	base, found, err := readGitBlob(ctx, repair.Repo, string(repair.Target.Commit), path.Join(repair.Prefix, "go.mod"))
	if err != nil {
		return err
	}
	if !found {
		return errors.New("the starting commit's go.mod is missing")
	}
	start, err := modfile.Parse("starting go.mod", base, nil)
	if err != nil {
		return err
	}
	next, err := modfile.Parse("candidate go.mod", []byte(manifest), nil)
	if err != nil {
		return err
	}
	for _, before := range start.Replace {
		if !slices.ContainsFunc(next.Replace, func(after *modfile.Replace) bool {
			return after.Old == before.Old && after.New.Path == before.New.Path &&
				(after.New.Version == "") == (before.New.Version == "")
		}) {
			return fmt.Errorf("keep the replacement for %s with %s", before.Old, before.New.Path)
		}
	}
	return nil
}

// repairExampleLocations groups Goa's displayed example errors at known
// declarations. Multiple errors may come from one example.
func repairExampleLocations(output, module string, authored map[string]string) []*genhighbay.RepairExampleLocation {
	locations := []*genhighbay.RepairExampleLocation{}
	type location struct {
		file, declaration string
		line              int
	}
	group := map[location]*genhighbay.RepairExampleLocation{}
	for text := range strings.SplitSeq(output, "\n") {
		fields := goaValidationLocation.FindStringSubmatch(text)
		if len(fields) == 0 || !strings.Contains(fields[4], "example value") {
			continue
		}
		file := path.Clean(filepath.ToSlash(fields[1]))
		if trimmed, ok := strings.CutPrefix(file, module+"/"); ok {
			file = trimmed
		} else if versioned, ok := strings.CutPrefix(file, module+"@"); ok {
			_, file, _ = strings.Cut(versioned, "/")
		}
		line, err := strconv.Atoi(fields[2])
		if _, found := authored[file]; !found || err != nil || line < 1 {
			continue
		}
		key := location{file: file, declaration: fields[3], line: line}
		if row := group[key]; row != nil {
			row.ErrorCount++
			continue
		}
		row := &genhighbay.RepairExampleLocation{File: file, Line: line, Declaration: key.declaration, ErrorCount: 1}
		group[key] = row
		locations = append(locations, row)
	}
	return locations
}

// exportRepairProofTrees prepares the candidate, original inventory and
// hybrid test tree once. Selecting entries before writing excludes new
// candidate tests from the hybrid without changing either checkout.
func exportRepairProofTrees(ctx context.Context, repair testRepairRecord, destination string) error {
	original, err := listBaselineFiles(ctx, repair.Repo, repair.Prefix, string(repair.Target.Commit))
	if err != nil {
		return err
	}
	candidate, err := listBaselineFiles(ctx, repair.Repo, repair.Prefix, string(repair.Candidate.Commit))
	if err != nil {
		return err
	}
	baseDir, hybridDir := filepath.Join(destination, "base"), filepath.Join(destination, "hybrid")
	candidateDir := filepath.Join(destination, repairCandidateModule)
	for _, dir := range []string{baseDir, hybridDir, candidateDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	if err := exportBaselineFiles(ctx, repair.Repo, original, baseDir); err != nil {
		return err
	}
	if err := exportBaselineFiles(ctx, repair.Repo, candidate, candidateDir); err != nil {
		return err
	}
	hybrid := make([]baselineFile, 0, len(candidate))
	for _, file := range candidate {
		if repairFileCategory(file.name) != "test" {
			hybrid = append(hybrid, file)
		}
	}
	for _, file := range original {
		if repairFileCategory(file.name) == "test" {
			hybrid = append(hybrid, file)
		}
	}
	return exportBaselineFiles(ctx, repair.Repo, hybrid, hybridDir)
}

// checkRepair runs inside the same check helper used for selected baselines.
// The original proof verifies package discovery on both trees before testing.
func (op *checkOperation) checkRepair(
	ctx context.Context, original bool, candidateModule, preparedImage string,
) (*genhighbay.RepairCheck, error) {
	if err := op.start(ctx); err != nil {
		return nil, err
	}
	module := "."
	if candidateModule != "" {
		module = candidateModule
	}
	var originalPackages map[string]string
	if original {
		module = "hybrid"
		if !slices.Contains(op.copy.modules, "base") {
			return nil, op.finish(errors.New("the original test snapshot has no starting Go module"))
		}
		if outcome, err := op.downloadRepairModules(ctx, "base"); err != nil || outcome != nil {
			return outcome, op.finish(err)
		}
		var err error
		originalPackages, err = op.repairTestPackages(ctx, "base")
		if err != nil {
			return repairSetupFailure(op.id, "Highbay could not identify the starting commit's original test packages."), op.finish(err)
		}
	} else if err := op.reportServiceImports(); err != nil {
		return nil, op.finish(err)
	}
	if !slices.Contains(op.copy.modules, module) {
		return nil, op.finish(errors.New("the repair snapshot has no selected Go module"))
	}
	if outcome, err := op.downloadRepairModules(ctx, module); err != nil || outcome != nil {
		return outcome, op.finish(err)
	}
	if original {
		op.toolsImage = preparedImage
		if preparedImage != "" {
			fmt.Fprintf(op.out, "using the candidate's prepared test tools image %s\n", preparedImage)
		}
	} else {
		needs, err := op.checkModuleToolRequirements(ctx, module)
		if err != nil {
			return nil, op.finish(err)
		}
		if candidateModule != "" {
			originalNeeds, outcome, err := op.checkRepairOriginalToolRequirements(ctx)
			if err != nil {
				return nil, op.finish(err)
			}
			if outcome != nil {
				return outcome, op.finish(nil)
			}
			needs = append(needs, originalNeeds...)
		}
		op.toolsImage, err = op.prepareCheckTools(ctx, needs)
		if err != nil {
			return nil, op.finish(err)
		}
	}
	var expected []string
	if original {
		hybridPackages, err := op.repairTestPackages(ctx, module)
		if err != nil {
			return nil, op.finish(err)
		}
		for rel := range originalPackages {
			name, found := hybridPackages[rel]
			if !found {
				return repairSetupFailure(op.id, "The candidate no longer discovers an original test package. Read the package discovery output."), op.finish(nil)
			}
			expected = append(expected, name)
		}
	}
	events := &repairTestEvents{}
	op.commandOutput = io.MultiWriter(op.out, events)
	_, passed, err := op.runGo(ctx, module, "test", "none", false, []string{"GOPROXY=off"},
		"test", "-count=1", "-json", "./...")
	op.commandOutput = nil
	if err != nil && ctx.Err() == nil {
		return nil, op.finish(err)
	}
	result := events.outcome(op.id, passed, err)
	if err != nil {
		return &result.Check, op.finish(err)
	}
	for _, name := range expected {
		if !slices.Contains(result.Packages, name) {
			return repairSetupFailure(op.id, "Go did not report a result for every original test package."), op.finish(nil)
		}
	}
	return &result.Check, op.finish(nil)
}

// checkRepairOriginalToolRequirements inventories the hybrid only when
// the original tests may require a command in the paired image.
func (op *checkOperation) checkRepairOriginalToolRequirements(
	ctx context.Context,
) ([]checkToolRequirement, *genhighbay.RepairCheck, error) {
	needed, err := op.moduleNeedsToolInventory("hybrid")
	if err != nil || !needed {
		return nil, nil, err
	}
	if outcome, err := op.downloadRepairModules(ctx, "hybrid"); err != nil || outcome != nil {
		return nil, outcome, err
	}
	needs, err := op.inventoryModuleCheckTools(ctx, "hybrid")
	return needs, nil, err
}

// downloadRepairModules separates dependency preparation from test outcomes.
func (op *checkOperation) downloadRepairModules(ctx context.Context, module string) (*genhighbay.RepairCheck, error) {
	_, ok, err := op.downloadModuleManifest(ctx, module)
	if err != nil {
		return nil, err
	}
	if !ok {
		return repairSetupFailure(op.id, "Highbay could not prepare this snapshot's Go dependencies. Read the check output."), nil
	}
	return nil, nil
}

// repairTestPackages discovers Go test directories within this module under
// the same toolchain and environment the proof uses. It compares relative
// paths so changed module imports still receive an actual build verdict.
func (op *checkOperation) repairTestPackages(ctx context.Context, module string) (map[string]string, error) {
	capture := &cappedBuffer{limit: gitReadMaxOutput}
	op.commandOutput = io.MultiWriter(op.out, capture)
	_, passed, err := op.runGo(ctx, module, "inventory", "none", true, []string{"GOPROXY=off"},
		"list", "-e", "-json=Dir,ImportPath,TestGoFiles,XTestGoFiles,InvalidGoFiles", "./...")
	op.commandOutput = nil
	if err != nil {
		return nil, err
	}
	if !passed || capture.overflow {
		return nil, errors.New("Go did not produce a complete test package inventory")
	}
	decoder := json.NewDecoder(bytes.NewReader(capture.buf.Bytes()))
	root := op.containerModuleDir(module)
	packages := make(map[string]string)
	for {
		var pkg struct {
			Dir, ImportPath                           string
			TestGoFiles, XTestGoFiles, InvalidGoFiles []string
		}
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode Go test discovery: %w", err)
		}
		if len(pkg.TestGoFiles)+len(pkg.XTestGoFiles) == 0 &&
			!slices.ContainsFunc(pkg.InvalidGoFiles, func(name string) bool { return strings.HasSuffix(name, "_test.go") }) {
			continue
		}
		rel, err := filepath.Rel(root, pkg.Dir)
		if err != nil || !filepath.IsLocal(rel) || pkg.ImportPath == "" {
			return nil, errors.New("Go did not resolve a test package inside the selected module")
		}
		packages[path.Clean(filepath.ToSlash(rel))] = pkg.ImportPath
	}
	return packages, nil
}

// repairSetupFailure means there is no completed verdict to approve.
func repairSetupFailure(id, detail string) *genhighbay.RepairCheck {
	return &genhighbay.RepairCheck{
		OpID: id, State: "setup_failed", Message: &detail,
		FailedPackages: []*genhighbay.TestPackageFailure{}, BuildFailedPackages: []string{},
	}
}
