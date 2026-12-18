// This file checks a repair candidate and records coverage of the original tests.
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
	"go.opentelemetry.io/otel"
	"golang.org/x/mod/modfile"
)

const (
	// repairCandidateModule names the candidate as committed.
	repairCandidateModule = "candidate"
	// repairHybridModule names the candidate with the original tests restored.
	repairHybridModule = "hybrid"
)

// goaValidationLocation matches the declaration prefix Goa prints for
// validation errors. The example values and field names stay in its output.
var goaValidationLocation = regexp.MustCompile(`^\[(.+\.go):([0-9]+)\] (.+?): (.*)$`)

// verifyTestRepair checks the saved candidate and records how the original
// tests fared. Only a distinct test execution receives a second output ID.
func (c *ControlPlane) verifyTestRepair(ctx context.Context, repair testRepairRecord) {
	candidate := *repair.Candidate
	var designOutput *string
	// The export can outlive the candidate check when the original tests need
	// their own operation. The borrowing helper cannot modify the export.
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
	var originalModule string
	checked := c.runRepairVerdict(ctx, checkID, func(work context.Context) (checkHelperResult, error) {
		var err error
		proofLock, err = lockNewOperationDir(proofOp.dir)
		if err != nil {
			return checkHelperResult{}, err
		}
		if err := os.Mkdir(root, 0o700); err != nil {
			return checkHelperResult{}, err
		}
		originalModule, err = exportRepairProofTrees(work, repair, root)
		if err != nil {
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
		if repair.DependencyFloor != nil {
			candidate.DesignCheck, designOutput = c.checkRepairDesign(work, repair, filepath.Join(root, repairCandidateModule))
			if candidate.DesignCheck.State == "failed" {
				return checkHelperResult{}, errors.Join(errors.New(candidate.DesignCheck.Message),
					lock.Close(), removeOperationScratch(op.dir))
			}
		}
		toolSetup, err := committedCheckToolSetup(work, repair.Repo, repair.Prefix,
			string(repair.Target.Commit), string(repair.Candidate.Commit))
		if err != nil {
			return checkHelperResult{}, errors.Join(err, lock.Close(), removeOperationScratch(op.dir))
		}
		return c.runBoundModuleCheck(work, op, checkToolRepair, lock,
			exportedModuleSnapshot{root: root, originalTestModule: originalModule, toolSetup: toolSetup})
	})
	check := checked.Repair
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
	proof := checked.OriginalTestProof
	if originalModule == repairHybridModule {
		candidate.OriginalTestProof = repairSetupFailure(originalID, "Checking the starting commit's original tests and fixtures.")
		candidate.OriginalTestProof.State = "running"
		c.updateTestRepair(repair.ID, "checking", func(current *testRepairRecord) { current.Candidate = &candidate })
		original := c.runRepairVerdict(ctx, originalID, func(work context.Context) (checkHelperResult, error) {
			lock := proofLock
			proofLock = nil
			return c.runBoundModuleCheck(work, proofOp, checkToolOriginalTests, lock,
				exportedModuleSnapshot{root: root, toolsImage: checked.ToolsImage})
		})
		proof = original.Repair
	}
	candidate.OriginalTestProof = proof
	c.updateTestRepair(repair.ID, "checking", func(current *testRepairRecord) {
		current.State = "working"
		if originalRepairProofComplete(proof) {
			current.State = "ready_for_approval"
		} else if proof != nil && proof.State == "interrupted" && (ctx.Err() != nil || c.serverCtx.Err() != nil) {
			current.State = "interrupted"
		}
		current.Candidate = &candidate
	})
}

// runRepairModuleCheck runs the committed Go module for Legacy cleanup.
func (c *ControlPlane) runRepairModuleCheck(
	ctx context.Context, opID, tool string, export func(context.Context, string) (map[string]checkToolSource, error),
) *genhighbay.RepairCheck {
	checked := c.runRepairVerdict(ctx, opID, func(work context.Context) (checkHelperResult, error) {
		return c.runExportedModuleCheck(work, opID, tool, func(dir string) (map[string]checkToolSource, error) {
			return export(work, dir)
		})
	})
	return checked.Repair
}

// runRepairVerdict turns one supervised check result into a public verdict.
// Only the server can distinguish the deadline from a shutdown.
func (c *ControlPlane) runRepairVerdict(
	ctx context.Context, opID string, run func(context.Context) (checkHelperResult, error),
) checkHelperResult {
	work, cancel := c.checkDeadline(ctx)
	defer cancel()
	result, err := run(work)
	check := result.Repair
	cause := context.Cause(work)
	if cause == nil {
		if err != nil {
			return checkHelperResult{Repair: repairSetupFailure(opID, validText([]byte(clipText(err.Error(), 1500))))}
		}
		return result
	}
	if err == nil && check.State != "interrupted" {
		return result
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
	return checkHelperResult{Repair: check}
}

// checkRepairDesign evaluates the committed design and its replacement modules
// without modifying the test input. The worker generates before committing.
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
	// Keep the module snapshot's source checks, including symlink validation.
	// Its manifest bytes come from the committed export before any test runs.
	files, err := designeval.ReadModuleSnapshotFromRoot(ctx, dir, root)
	if err := errors.Join(err, root.Close()); err != nil {
		return result, new(err.Error())
	}
	manifests := map[string]string{"go.mod": files["go.mod"], "go.sum": files["go.sum"]}
	if err := preserveRepairReplacements(ctx, repair, manifests["go.mod"]); err != nil {
		result.Message = "The dependency update must keep the project's existing replacement modules."
		return result, new(err.Error())
	}
	authored, err := committedDesignFiles(ctx, repair.Repo, prefix, commit)
	if err != nil {
		return result, new(err.Error())
	}
	if _, err := c.evaluateSystemAt(ctx, repair.Repo, prefix, commit, "", authored, manifests); err != nil {
		result.Message = "Highbay could not evaluate the updated design."
		output := designeval.GenerationDiagnostic(err)
		result.ExampleLocations = repairExampleLocations(output, repair.Target.Module, authored)
		if repair.DependencyFloor != nil && len(result.ExampleLocations) > 0 {
			result.Message = "Goa rejected examples in the candidate's design. The Architect can correct them in this update."
		}
		return result, &output
	}
	result.State = "passed"
	result.Message = "The committed design evaluated with the updated dependencies."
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

// exportRepairProofTrees returns the module in which the original suite runs.
// Identical test paths, modes and blobs make the candidate itself that module.
func exportRepairProofTrees(
	ctx context.Context, repair testRepairRecord, destination string,
) (string, error) {
	original, err := listBaselineFiles(ctx, repair.Repo, repair.Prefix, string(repair.Target.Commit))
	if err != nil {
		return "", err
	}
	candidate, err := listBaselineFiles(ctx, repair.Repo, repair.Prefix, string(repair.Candidate.Commit))
	if err != nil {
		return "", err
	}
	if err := exportRepairTree(ctx, repair.Repo, original, filepath.Join(destination, "base")); err != nil {
		return "", err
	}
	if err := exportRepairTree(ctx, repair.Repo, candidate, filepath.Join(destination, repairCandidateModule)); err != nil {
		return "", err
	}
	tests := func(files []baselineFile) []baselineFile {
		var entries []baselineFile
		for _, file := range files {
			if repairFileCategory(file.name) == "test" {
				entries = append(entries, file)
			}
		}
		return entries
	}
	originalTests := tests(original)
	if slices.Equal(originalTests, tests(candidate)) {
		return repairCandidateModule, nil
	}
	hybrid := make([]baselineFile, 0, len(candidate))
	for _, file := range candidate {
		if repairFileCategory(file.name) != "test" {
			hybrid = append(hybrid, file)
		}
	}
	hybrid = append(hybrid, originalTests...)
	return repairHybridModule, exportRepairTree(ctx, repair.Repo, hybrid, filepath.Join(destination, repairHybridModule))
}

// exportRepairTree creates a private root before writing its committed entries.
func exportRepairTree(ctx context.Context, repo string, files []baselineFile, dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	return exportBaselineFiles(ctx, repo, files, dir)
}

// checkRepair runs inside the same check helper used for selected baselines.
// A test run covering the original suite checks package discovery on both
// trees before executing the tests, even when the candidate already has them.
func (op *checkOperation) checkRepair(
	ctx context.Context, original bool, originalTestModule, preparedImage string,
) (checkHelperResult, error) {
	if err := op.start(ctx); err != nil {
		return checkHelperResult{}, err
	}
	module := "."
	if originalTestModule != "" {
		module = repairCandidateModule
	}
	if original {
		module = repairHybridModule
	} else if err := op.reportServiceImports(); err != nil {
		return checkHelperResult{}, op.finish(err)
	}
	shared := originalTestModule == repairCandidateModule
	var coverageFailure *genhighbay.RepairCheck
	var originalPackages map[string]string
	if original || shared {
		var err error
		originalPackages, coverageFailure, err = op.startingRepairPackages(ctx)
		if err != nil || (original && coverageFailure != nil) {
			return checkHelperResult{Repair: coverageFailure}, op.finish(err)
		}
	}

	// Prepare the graph and tools for the actual test tree. When both checks
	// use it, the candidate inventory already accounts for all original tools.
	if !slices.Contains(op.copy.modules, module) {
		return checkHelperResult{}, op.finish(errors.New("the repair snapshot has no selected Go module"))
	}
	if outcome, err := op.downloadRepairModules(ctx, module); err != nil || outcome != nil {
		return checkHelperResult{Repair: outcome}, op.finish(err)
	}
	if original {
		op.toolsImage = preparedImage
		if preparedImage != "" {
			fmt.Fprintf(op.out, "using the candidate's prepared test tools image %s\n", preparedImage)
		}
	} else {
		needs, err := op.checkModuleToolRequirements(ctx, module)
		if err != nil {
			return checkHelperResult{}, op.finish(err)
		}
		if originalTestModule == repairHybridModule {
			originalNeeds, outcome, err := op.checkRepairOriginalToolRequirements(ctx)
			if err != nil {
				return checkHelperResult{}, op.finish(err)
			}
			if outcome != nil {
				return checkHelperResult{Repair: outcome}, op.finish(nil)
			}
			needs = append(needs, originalNeeds...)
		}
		op.toolsImage, err = op.prepareCheckTools(ctx, needs)
		if err != nil {
			return checkHelperResult{}, op.finish(err)
		}
	}
	var expected []string
	if (original || shared) && coverageFailure == nil {
		var err error
		expected, coverageFailure, err = op.matchOriginalRepairPackages(ctx, module, originalPackages)
		if err != nil {
			return checkHelperResult{}, op.finish(err)
		}
		if original && coverageFailure != nil {
			return checkHelperResult{Repair: coverageFailure}, op.finish(nil)
		}
	}

	events := &repairTestEvents{}
	op.commandOutput = io.MultiWriter(op.out, events)
	_, passed, err := op.runGo(ctx, module, "test", "none", false, []string{"GOPROXY=off"},
		"test", "-count=1", "-json", "./...")
	op.commandOutput = nil
	if err != nil && ctx.Err() == nil {
		return checkHelperResult{}, op.finish(err)
	}
	observed := events.outcome(op.id, passed, err)
	result := checkHelperResult{Repair: &observed.Check}
	if err != nil {
		return result, op.finish(err)
	}
	for _, name := range expected {
		if !slices.Contains(observed.Packages, name) {
			coverageFailure = repairSetupFailure(op.id, "Go did not report a result for every original test package.")
			break
		}
	}
	if original && coverageFailure != nil {
		result.Repair = coverageFailure
	}
	if shared && result.Repair.State == "passed" {
		result.OriginalTestProof = result.Repair
		if coverageFailure != nil {
			result.OriginalTestProof = coverageFailure
		}
	}
	if originalTestModule == repairHybridModule && result.Repair.State == "passed" {
		result.ToolsImage = op.toolsImage
	}
	return result, op.finish(nil)
}

// startingRepairPackages selects the original test packages using the actual
// starting commit, including its dependency graph and toolchain.
func (op *checkOperation) startingRepairPackages(
	ctx context.Context,
) (map[string]string, *genhighbay.RepairCheck, error) {
	if !slices.Contains(op.copy.modules, "base") {
		return nil, nil, errors.New("the original test snapshot has no starting Go module")
	}
	if outcome, err := op.downloadRepairModules(ctx, "base"); err != nil || outcome != nil {
		return nil, outcome, err
	}
	packages, err := op.repairTestPackages(ctx, "base")
	if err != nil {
		return nil, repairSetupFailure(op.id, "Highbay could not identify the starting commit's original test packages."), err
	}
	return packages, nil, nil
}

// matchOriginalRepairPackages resolves each starting package in the tree
// being tested. A changed module path may give the package a new import path.
func (op *checkOperation) matchOriginalRepairPackages(
	ctx context.Context, module string, originalPackages map[string]string,
) ([]string, *genhighbay.RepairCheck, error) {
	packages, err := op.repairTestPackages(ctx, module)
	if err != nil {
		return nil, nil, err
	}
	expected := make([]string, 0, len(originalPackages))
	for rel := range originalPackages {
		name, found := packages[rel]
		if !found {
			return nil, repairSetupFailure(op.id, "The candidate no longer discovers an original test package. Read the package discovery output."), nil
		}
		expected = append(expected, name)
	}
	return expected, nil, nil
}

// checkRepairOriginalToolRequirements inventories the hybrid only when
// the original tests may require a command in the paired image.
func (op *checkOperation) checkRepairOriginalToolRequirements(
	ctx context.Context,
) ([]checkToolRequirement, *genhighbay.RepairCheck, error) {
	needed, err := op.moduleNeedsToolInventory(repairHybridModule)
	if err != nil || !needed {
		return nil, nil, err
	}
	if outcome, err := op.downloadRepairModules(ctx, repairHybridModule); err != nil || outcome != nil {
		return nil, outcome, err
	}
	needs, err := op.inventoryModuleCheckTools(ctx, repairHybridModule)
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
