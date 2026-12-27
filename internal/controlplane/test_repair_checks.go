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
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/mod/modfile"
)

const (
	// repairCandidateModule names the candidate as committed.
	repairCandidateModule = "candidate"
	// repairHybridModule names the candidate with the original tests restored.
	repairHybridModule = "hybrid"
	// repairCleanupWarning tells the worker and owner how to replace a check
	// whose outcome is readable but cannot be used for approval.
	repairCleanupWarning = unverifiedCheckCleanup + " Run a fresh check before continuing."
	// repairOwnerCleanupWarning names who can check the repair again.
	repairOwnerCleanupWarning = unverifiedCheckCleanup + " The repair worker needs to run a fresh check before you can approve."
)

// goaValidationLocation matches the declaration prefix Goa prints for
// validation errors. The example values and field names stay in its output.
var goaValidationLocation = regexp.MustCompile(`^\[(.+\.go):([0-9]+)\] (.+?): (.*)$`)

// verifyTestRepair checks the saved candidate and records how the original
// tests fared. Only a distinct test execution receives a second output ID.
func (c *ControlPlane) verifyTestRepair(ctx context.Context, repair testRepairRecord, running *runningRepairCheck) {
	candidate := *repair.Candidate
	var designOutput *string
	checkID := candidate.CandidateCheck.OpID
	// Preserve the accepted Git objects for the separate original check, if
	// one is required. No mutable source is shared by two executions.
	var originalFiles, candidateFiles, originalTests []baselineFile
	var shared bool
	var unparsable error
	checked, candidateNeedsFreshCheck := c.runRepairVerdict(ctx, checkID, func(work context.Context) (checkHelperResult, error) {
		return c.runExportedModuleCheck(work, checkID, checkToolRepair, running.observe, func(root string, evidence *os.Root) (string, error) {
			if err := captureRepositoryDiff(work, repair.Repo, string(repair.Target.Commit),
				string(repair.Candidate.Commit), evidence); err != nil {
				return "", err
			}
			var err error
			originalFiles, err = listBaselineFiles(work, repair.Repo, repair.Prefix, string(repair.Target.Commit))
			if err != nil {
				return "", err
			}
			if err := stageDeclaredTestModules(work, repair.Repo, root, originalFiles); err != nil {
				return "", err
			}
			candidateFiles, err = listBaselineFiles(work, repair.Repo, repair.Prefix, string(repair.Candidate.Commit))
			if err != nil {
				return "", err
			}
			originalTests = repairTestFiles(originalFiles)
			shared = slices.Equal(originalTests, repairTestFiles(candidateFiles))
			module := filepath.Join(root, repairCandidateModule)
			if err := exportRepairTree(work, repair.Repo, candidateFiles, module); err != nil {
				return "", err
			}
			if unparsable, err = captureServiceImports(work, module, evidence); err != nil {
				return "", err
			}
			if repair.DependencyFloor != nil {
				running.observe(checkHelperProgress{Step: checkStepRepairDesign})
				var stopped error
				candidate.DesignCheck, designOutput, stopped = c.checkRepairDesign(work, repair, module)
				if stopped != nil {
					return "", stopped
				}
				if candidate.DesignCheck.State == "failed" {
					return "", errors.New(candidate.DesignCheck.Message)
				}
			}
			originalModule := repairHybridModule
			if shared {
				if err := exportRepairTree(work, repair.Repo, originalFiles, filepath.Join(root, "base")); err != nil {
					return "", err
				}
				originalModule = repairCandidateModule
			}
			return originalModule, nil
		})
	})
	check := checked.Repair
	if !candidateNeedsFreshCheck && unparsable != nil && check.State == "passed" {
		check = repairSetupFailure(checkID, validText([]byte(clipText(incompleteImportReview(unparsable).Error(), 1500))))
	}
	candidate.CandidateCheck = check
	if candidateNeedsFreshCheck || check.State != "passed" {
		c.publishRepairCheck(ctx, repair.ID, running, nil, func(current *testRepairRecord) {
			current.State = "working"
			if candidateNeedsFreshCheck {
				candidate.OriginalTestProof = checked.OriginalTestProof
				current.Message = repairOwnerCleanupWarning
			} else if check.State == "interrupted" && (ctx.Err() != nil || c.serverCtx.Err() != nil) {
				current.State = "interrupted"
			}
			current.Candidate = &candidate
			current.DesignOutput = designOutput
		})
		return
	}
	proof := checked.OriginalTestProof
	var originalNeedsFreshCheck bool
	if !shared {
		originalID := newOperationID()
		originalRunning := newRunningRepairCheck(originalID)
		candidate.OriginalTestProof = repairSetupFailure(originalID, "Checking the starting commit's original tests and fixtures.")
		candidate.OriginalTestProof.State = "running"
		if !c.publishRepairCheck(ctx, repair.ID, running, originalRunning, func(current *testRepairRecord) {
			current.Candidate = &candidate
		}) {
			return
		}
		running = originalRunning
		original, needsFreshCheck := c.runRepairVerdict(ctx, originalID, func(work context.Context) (checkHelperResult, error) {
			if err := work.Err(); err != nil {
				return checkHelperResult{}, err
			}
			return c.runExportedModuleCheck(work, originalID, checkToolOriginalTests, originalRunning.observe, func(root string, _ *os.Root) (string, error) {
				if err := stageDeclaredTestModules(work, repair.Repo, root, originalFiles); err != nil {
					return "", err
				}
				if err := exportRepairTree(work, repair.Repo, originalFiles, filepath.Join(root, "base")); err != nil {
					return "", err
				}
				hybrid := make([]baselineFile, 0, len(candidateFiles))
				for _, file := range candidateFiles {
					if repairFileCategory(file.name) != "test" {
						hybrid = append(hybrid, file)
					}
				}
				hybrid = append(hybrid, originalTests...)
				if err := exportRepairTree(work, repair.Repo, hybrid, filepath.Join(root, repairHybridModule)); err != nil {
					return "", err
				}
				return "", nil
			})
		})
		proof = original.Repair
		originalNeedsFreshCheck = needsFreshCheck
	}
	candidate.OriginalTestProof = proof
	c.publishRepairCheck(ctx, repair.ID, running, nil, func(current *testRepairRecord) {
		current.State = "working"
		if originalNeedsFreshCheck {
			current.Message = repairOwnerCleanupWarning
		} else if originalRepairProofComplete(proof) {
			current.State = "ready_for_approval"
		} else if proof != nil && proof.State == "interrupted" && (ctx.Err() != nil || c.serverCtx.Err() != nil) {
			current.State = "interrupted"
		}
		current.Candidate = &candidate
	})
}

// publishRepairCheck keeps the completed execution in its running task until
// its result is visible on disk. Only the save is retried. A pending save for
// the candidate prevents the original tests from starting.
func (c *ControlPlane) publishRepairCheck(
	ctx context.Context, id genhighbay.TestRepairID, running, next *runningRepairCheck,
	apply func(*testRepairRecord),
) bool {
	for {
		published, err := c.tryPublishRepairCheck(id, running, next, apply)
		if err != nil {
			otel.Handle(err)
		}
		if published || !storageFailed(err) {
			return published
		}
		if !c.waitCheckRecovery(ctx) || ctx.Err() != nil {
			return false
		}
	}
}

// tryPublishRepairCheck updates only the saved execution this task owns. A
// distinct original check takes over live progress only after its ID is saved.
func (c *ControlPlane) tryPublishRepairCheck(
	id genhighbay.TestRepairID, running, next *runningRepairCheck, apply func(*testRepairRecord),
) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	task := c.repositoryTask(string(id))
	if task == nil || task.repairCheck != running {
		return false, nil
	}
	repair, found, err := c.cards.loadTestRepair()
	if err != nil {
		if storageFailed(err) {
			running.reportUnsaved(err)
		}
		return false, err
	}
	if !found || repair.ID != id {
		return false, nil
	}
	recorded := repair.recordedRunningCheck()
	if recorded == nil || recorded.OpID != running.opID {
		return false, nil
	}
	apply(&repair)
	err = c.cards.saveTestRepair(repair)
	if savePublished(err) {
		if next != nil {
			task.repairCheck = next
		}
		return true, err
	}
	if storageFailed(err) {
		running.reportUnsaved(err)
	}
	return false, err
}

// runRepairModuleCheck runs the committed Go module for Legacy cleanup.
func (c *ControlPlane) runRepairModuleCheck(
	ctx context.Context, opID, tool string,
	export func(ctx context.Context, source string, evidence *os.Root) (string, error),
) (*genhighbay.RepairCheck, bool) {
	checked, needsFreshCheck := c.runRepairVerdict(ctx, opID, func(work context.Context) (checkHelperResult, error) {
		return c.runExportedModuleCheck(work, opID, tool, nil, func(source string, evidence *os.Root) (string, error) {
			return export(work, source, evidence)
		})
	})
	return checked.Repair, needsFreshCheck
}

// runRepairVerdict turns one supervised check result into a public verdict.
// A true second result means the verdict is evidence only and a fresh check
// is required before starting another check or accepting this candidate.
// Only the server can distinguish the deadline from a shutdown.
func (c *ControlPlane) runRepairVerdict(
	ctx context.Context, opID string, run func(context.Context) (checkHelperResult, error),
) (checkHelperResult, bool) {
	work, cancel := c.checkDeadline(ctx)
	defer cancel()
	result, err := run(work)
	check := result.Repair
	cause := context.Cause(work)
	// Go commands that may still run outrank a refusal, the time limit and a
	// shutdown: the worker and the person read that Highbay kept their files,
	// and only the span gets the raw cause, which can name a kept folder.
	if message, stuck := stopUnconfirmed(err, "repair check"); stuck {
		span := trace.SpanFromContext(ctx)
		span.RecordError(err)
		span.SetStatus(codes.Error, message)
		return checkHelperResult{Repair: repairSetupFailure(opID, message)}, false
	}
	var kept *checkFilesKept
	if errors.As(err, &kept) && kept.cause == nil {
		result = kept.result
		check := result.Repair
		// When one run covered both sets of tests, the reader shows the
		// original proof in their shared row.
		if result.OriginalTestProof != nil {
			check = result.OriginalTestProof
		}
		message := repairCleanupWarning
		if check.Message != nil {
			message = clipText(*check.Message, 2000-len(message)-1) + " " + message
		}
		check.Message = &message
		return result, true
	}
	// A returned request refusal is already the check's outcome, even if the
	// server stops or the deadline expires before it can publish that result.
	if err != nil && (cause == nil || expectedRequestRefusal(err)) {
		return checkHelperResult{Repair: repairSetupFailure(opID, validText([]byte(clipText(err.Error(), 1500))))}, false
	}
	if cause == nil || (err == nil && check.State != "interrupted") {
		return result, false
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
	return checkHelperResult{Repair: check}, false
}

// checkRepairDesign evaluates the committed design and its replacement modules
// without modifying the test input. The worker generates before committing.
// stopped is the evaluation's error when Go commands it ran may still be
// running; the candidate check ends with it, so its verdict says so.
func (c *ControlPlane) checkRepairDesign(
	ctx context.Context, repair testRepairRecord, dir string,
) (_ *genhighbay.RepairDesignCheck, _ *string, stopped error) {
	result := &genhighbay.RepairDesignCheck{State: "failed", ExampleLocations: []*genhighbay.RepairExampleLocation{}}
	commit := string(repair.Candidate.Commit)
	prefix := repair.Prefix
	if prefix != "" {
		prefix = strings.TrimSuffix(prefix, "/") + "/"
	}
	result.Message = "Highbay could not read the candidate's design files."
	root, err := os.OpenRoot(dir)
	if err != nil {
		return result, new(err.Error()), nil
	}
	// Keep the module snapshot's source checks, including symlink validation.
	// Its manifest bytes come from the committed export before any test runs.
	files, err := designeval.ReadModuleSnapshotFromRoot(ctx, dir, root)
	if err := errors.Join(err, root.Close()); err != nil {
		return result, new(err.Error()), nil
	}
	manifests := map[string]string{"go.mod": files["go.mod"], "go.sum": files["go.sum"]}
	if err := preserveRepairReplacements(ctx, repair, manifests["go.mod"]); err != nil {
		result.Message = "The dependency update must keep the project's existing replacement modules."
		return result, new(err.Error()), nil
	}
	authored, entryDir, err := committedDesignInputs(ctx, repair.Repo, prefix, commit)
	if err != nil {
		return result, new(err.Error()), nil
	}
	snapshot := designeval.SystemSnapshot{Authored: authored, Manifests: manifests, EntryDir: entryDir}
	if _, err := c.evaluateSystemAt(ctx, repair.Repo, prefix, commit, "", snapshot); err != nil {
		return repairDesignEvaluationFailure(result, repair, authored, err)
	}
	result.State = "passed"
	result.Message = "The committed design evaluated with the updated dependencies."
	return result, nil, nil
}

// repairDesignEvaluationFailure saves what the failed evaluation err of the
// repair candidate's design means. Go commands that may still run are the
// check's own failure, said in place of a design problem and with no design
// output, and err ends the candidate check. Otherwise the design did not
// evaluate, and Goa's rejected examples, when the output names them, are the
// Architect's to correct.
func repairDesignEvaluationFailure(
	result *genhighbay.RepairDesignCheck, repair testRepairRecord, authored map[string]string, err error,
) (_ *genhighbay.RepairDesignCheck, _ *string, stopped error) {
	if stuck, unconfirmed := stopUnconfirmed(err, "repair check"); unconfirmed {
		result.Message = stuck
		return result, nil, err
	}
	result.Message = "Highbay could not evaluate the updated design."
	output := designeval.GenerationDiagnostic(err)
	result.ExampleLocations = repairExampleLocations(output, repair.Target.Module, authored)
	if repair.DependencyFloor != nil && len(result.ExampleLocations) > 0 {
		result.Message = "Goa rejected examples in the candidate's design. The Architect can correct them in this update."
	}
	return result, &output, nil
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

// repairTestFiles selects the committed fixtures and tests whose exact path,
// mode and blob determine whether the two proofs can use one execution.
func repairTestFiles(files []baselineFile) []baselineFile {
	var tests []baselineFile
	for _, file := range files {
		if repairFileCategory(file.name) == "test" {
			tests = append(tests, file)
		}
	}
	return tests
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
	ctx context.Context, original bool, originalTestModule string,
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
	op.report.step(checkStepModules)
	if _, ok, err := op.prepareDeclaredTestModules(ctx); err != nil || !ok {
		if err != nil {
			return checkHelperResult{}, op.finish(err)
		}
		outcome := repairSetupFailure(op.id, "Highbay could not prepare the declared Go test modules. Read the check output.")
		return checkHelperResult{Repair: outcome}, op.complete()
	}
	shared := originalTestModule == repairCandidateModule
	var coverageFailure *genhighbay.RepairCheck
	var originalPackages map[string]string
	if original || shared {
		var err error
		originalPackages, coverageFailure, err = op.startingRepairPackages(ctx)
		if err != nil {
			return checkHelperResult{Repair: coverageFailure}, op.finish(err)
		}
		if original && coverageFailure != nil {
			return checkHelperResult{Repair: coverageFailure}, op.complete()
		}
	}

	// Prepare the graph and tools for the actual test tree. When both checks
	// use it, the candidate inventory already accounts for all original tools.
	if !slices.Contains(op.copy.modules, module) {
		return checkHelperResult{}, op.finish(errors.New("the repair snapshot has no selected Go module"))
	}
	outcome, err := op.downloadRepairModules(ctx, module)
	if err != nil {
		return checkHelperResult{}, op.finish(err)
	}
	if outcome != nil {
		return checkHelperResult{Repair: outcome}, op.complete()
	}
	needs, err := op.checkModuleToolRequirements(ctx, module)
	if err != nil {
		return checkHelperResult{}, op.finish(err)
	}
	if err := op.requireCheckTools(needs); err != nil {
		return checkHelperResult{}, op.finish(err)
	}
	var expected []string
	if (original || shared) && coverageFailure == nil {
		var err error
		expected, coverageFailure, err = op.matchOriginalRepairPackages(ctx, module, originalPackages)
		if err != nil {
			return checkHelperResult{}, op.finish(err)
		}
		if original && coverageFailure != nil {
			return checkHelperResult{Repair: coverageFailure}, op.complete()
		}
	}

	op.report.step(checkStepTests)
	events := &repairTestEvents{report: op.report.packages}
	op.commandOutput = io.MultiWriter(op.out, events)
	_, passed, err := op.runGo(ctx, module, "test",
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
	return result, op.complete()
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
	_, passed, err := op.runGo(ctx, module, "inventory",
		"list", "-e", "-json=Dir,ImportPath,TestGoFiles,XTestGoFiles,InvalidGoFiles", "./...")
	op.commandOutput = nil
	if err != nil {
		return nil, err
	}
	if !passed || capture.overflow {
		return nil, errors.New("Go did not produce a complete test package inventory")
	}
	decoder := json.NewDecoder(bytes.NewReader(capture.buf.Bytes()))
	root := filepath.Join(op.workPath("src"), filepath.FromSlash(op.moduleGrantRel(module)))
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
