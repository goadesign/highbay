// This file runs owner-authorized baseline tests on an immutable commit copy.
// It uses the same supervised check process and output store as Builder checks.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// baselineOutcome is the check helper's final verdict and bounded details.
type baselineOutcome struct {
	State   string `json:"state"`
	Message string `json:"message"`
}

// exportedModuleSnapshot is the immutable grant tested by one helper. A
// paired repair borrows the proof's grant and shares its image if the
// original tests need a separate execution.
type exportedModuleSnapshot struct {
	root               string
	originalTestModule string
	toolsImage         string
	toolSetup          map[string]checkToolSource
}

// RunBaselineCheck accepts testing of the currently selected Go module and
// commit. The server owns completion, including saving the final outcome.
func (c *ControlPlane) RunBaselineCheck(
	ctx context.Context, p *genhighbay.RunBaselineCheckPayload,
) (*genhighbay.BaselineCheck, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	return c.runBaselineCheck(ctx, p.Commit)
}

// runBaselineCheck starts or reuses a check for an authorized repository commit.
func (c *ControlPlane) runBaselineCheck(
	ctx context.Context, commit genhighbay.RepositoryCommit,
) (*genhighbay.BaselineCheck, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	if c.checker == nil || c.checkWorkDir == "" {
		return nil, genhighbay.MakeNotImplemented(errors.New("the project server has no configured check runner"))
	}
	if c.serverCtx.Err() != nil {
		return nil, genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return nil, err
	}
	if err := validateAdoptionCommit(insp, target, commit); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.requirePendingAdoption(); err != nil {
		return nil, err
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return nil, err
	}
	state := workspaceAdoption(insp, target, saved, c.activeAdoptionBaseline)
	if saved.BaselineTarget == target && state.Baseline != nil {
		if saved.needsImportScan() {
			if saved, err = c.saveCheckedAdoption(saved); err != nil {
				return nil, err
			}
			// Completing the earlier pass can record a setup failure instead.
			if saved.Baseline.State != "passed" {
				return saved.Baseline, nil
			}
			c.work.start(checkWork, func() { c.notifyQueuedBriefs(c.serverCtx, commit) })
		}
		switch state.Baseline.State {
		case "running", "passed", "tests_failed":
			return state.Baseline, nil
		}
	}
	if state.NextAction != "run_baseline" {
		return nil, genhighbay.MakeUnprocessable(errors.New("resolve the repository setup shown in Discover before running the baseline check"))
	}
	if c.activeAdoptionBaseline != "" {
		return nil, genhighbay.MakeConflict(errors.New("another repository check is still running; wait for it to finish"))
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return nil, err
	}
	result := genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "running",
	}
	next := savedAdoption{Baseline: &result, BaselineTarget: target, Dependencies: c.adoptionDependencyResult(saved, target)}
	if err := c.cards.saveAdoption(next); err != nil {
		return nil, err
	}
	c.activeAdoptionBaseline = result.OpID
	c.work.begin(checkWork)
	go c.finishBaselineCheck(context.WithoutCancel(ctx), result, insp.GitRoot, insp.ModulePrefix)
	return &result, nil
}

// finishBaselineCheck owns the running check and records its result under the
// accepted operation ID, even when the browser or current branch changes.
func (c *ControlPlane) finishBaselineCheck(
	ctx context.Context, accepted genhighbay.BaselineCheck, repo, prefix string,
) {
	defer c.work.finish(checkWork)
	defer c.advanceBriefsAfterCheckoutChange(accepted.Commit)
	deliveryCtx := ctx
	ctx, cancel := c.checkDeadline(ctx)
	defer cancel()
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.run_baseline_check",
		trace.WithAttributes(attribute.String("highbay.check.op_id", accepted.OpID)))
	outcome, err := c.runBaselineHelper(ctx, accepted, repo, prefix)
	endCheckSpan(span, err)
	if err != nil {
		outcome = &baselineOutcome{State: "setup_failed", Message: err.Error()}
		if c.serverCtx.Err() != nil {
			outcome.State = "interrupted"
		}
	}
	if outcome.State == "tests_failed" {
		dir := filepath.Join(c.checkWorkDir, accepted.OpID)
		if err := saveBaselineSource(dir, repo, prefix); err != nil {
			otel.Handle(fmt.Errorf("save baseline source for %s: %w", accepted.OpID, err))
		}
	}
	if err := c.saveBaselineOutcome(accepted, outcome); err != nil {
		otel.Handle(err)
		return
	}
	if outcome.State == "passed" || outcome.State == "tests_failed" {
		c.notifyQueuedBriefs(deliveryCtx, accepted.Commit)
	}
}

// saveBaselineOutcome settles the check before any Architect can be notified.
func (c *ControlPlane) saveBaselineOutcome(accepted genhighbay.BaselineCheck, outcome *baselineOutcome) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() { c.activeAdoptionBaseline = "" }()
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	if saved.Baseline == nil || saved.Baseline.OpID != accepted.OpID {
		return errors.New("baseline operation lost its saved identity")
	}
	accepted.State, accepted.Message = outcome.State, &outcome.Message
	saved.Baseline = &accepted
	_, err = c.saveCheckedAdoption(saved)
	return err
}

// runBaselineHelper opens a detached snapshot rooted at the selected module.
// The helper owns all container and operation cleanup after it starts. The
// service import scan reads the sealed snapshot first, so its findings precede
// the Go logs. A file it cannot parse leaves Go's verdict in place, and a
// passing verdict without complete import evidence is not a pass.
func (c *ControlPlane) runBaselineHelper(
	ctx context.Context, accepted genhighbay.BaselineCheck, repo, prefix string,
) (*baselineOutcome, error) {
	var unparsable error
	result, err := c.runExportedModuleCheck(ctx, accepted.OpID, checkToolBaseline, func(snapshot string) (map[string]checkToolSource, error) {
		commit := string(accepted.Commit)
		if err := exportBaselineModule(ctx, repo, prefix, commit, snapshot); err != nil {
			return nil, err
		}
		var err error
		if unparsable, err = captureServiceImports(ctx, snapshot, filepath.Dir(snapshot)); err != nil {
			return nil, err
		}
		return committedCheckToolSetup(ctx, repo, prefix, commit)
	})
	if err == nil && unparsable != nil && result.Baseline != nil && result.Baseline.State == "passed" {
		return nil, incompleteImportReview(unparsable)
	}
	return result.Baseline, err
}

// incompleteImportReview refuses to count tests that passed while a Go file
// the service import scan could not parse kept its imports unchecked.
func incompleteImportReview(unparsable error) error {
	return fmt.Errorf("the tests passed, but Highbay could not check this commit's service imports: %w", unparsable)
}

// runExportedModuleCheck lends one private immutable check snapshot to the
// supervised helper without exposing the live or worker checkout.
func (c *ControlPlane) runExportedModuleCheck(
	ctx context.Context, operationID, tool string, export func(string) (map[string]checkToolSource, error),
) (_ checkHelperResult, retErr error) {
	op := &checkOperation{id: operationID, grantFD: -1, workspaceFD: -1}
	op.dir = filepath.Join(c.checkWorkDir, op.id)
	lock, err := lockNewOperationDir(op.dir)
	if err != nil {
		return checkHelperResult{}, err
	}
	snapshot := op.path("committed-module")
	if err := os.Mkdir(snapshot, 0o700); err != nil {
		return checkHelperResult{}, errors.Join(err, lock.Close(), removeOperationScratch(op.dir))
	}
	toolSetup, err := export(snapshot)
	if err != nil {
		return checkHelperResult{}, errors.Join(err, lock.Close(), removeOperationScratch(op.dir))
	}
	return c.runBoundModuleCheck(ctx, op, tool, lock, exportedModuleSnapshot{root: snapshot, toolSetup: toolSetup})
}

// runBoundModuleCheck lends the helper a sealed grant while the running
// operation owns only its own output, container names and scratch.
func (c *ControlPlane) runBoundModuleCheck(
	ctx context.Context, op *checkOperation, tool string, lock *os.File, snapshot exportedModuleSnapshot,
) (_ checkHelperResult, retErr error) {
	if err := op.openExportedSliceTree(snapshot.root, ""); err != nil {
		return checkHelperResult{}, errors.Join(err, op.closeLive(), lock.Close(), removeOperationScratch(op.dir))
	}
	defer func() { retErr = errors.Join(retErr, op.closeLive()) }()
	spec := checkHelperSpec{
		Tool: tool, OpID: op.id, Dir: op.dir,
		GrantRoot: op.grantRoot, WorkspaceRel: op.workspaceRel,
		WorkspaceDev: op.workspaceID.dev, WorkspaceIno: op.workspaceID.ino,
		GoProxyEnv: c.goProxyEnv, ModuleCacheDir: c.checkModuleCacheDir, BuildCacheDir: c.checkBuildCacheDir,
		CheckTimeout: c.checkTimeout, TraceContext: map[string]string{},
		OriginalTestModule: snapshot.originalTestModule, ToolsImage: snapshot.toolsImage, ToolSetup: snapshot.toolSetup,
	}
	propagation.TraceContext{}.Inject(ctx, propagation.MapCarrier(spec.TraceContext))
	return c.startCheckHelper(ctx, spec, lock, op)
}

// checkBaseline prepares dependencies with a network connection, then runs the
// selected module's packages offline. GOWORK=off is set by the shared runner.
func (op *checkOperation) checkBaseline(ctx context.Context) (*baselineOutcome, error) {
	if err := op.start(ctx); err != nil {
		return nil, err
	}
	if !slices.Contains(op.copy.modules, ".") {
		return nil, op.finish(errors.New("the selected committed snapshot has no root Go module"))
	}
	if err := op.reportServiceImports(); err != nil {
		return nil, op.finish(err)
	}
	setup, ok, err := op.downloadModuleManifest(ctx, ".")
	if err != nil {
		return nil, op.finish(err)
	}
	if !ok {
		return op.baselineResult("setup_failed", &setup)
	}
	needs, err := op.checkModuleToolRequirements(ctx, ".")
	if err != nil {
		return nil, op.finish(err)
	}
	op.toolsImage, err = op.prepareCheckTools(ctx, needs)
	if err != nil {
		return nil, op.finish(err)
	}
	capture := baselineTestCapture{output: op.out}
	op.commandOutput = &capture
	failure, ok, err := op.runGo(ctx, ".", "test", "none", false, []string{"GOPROXY=off"},
		"test", "-count=1", "-json", "-fullpath", "./...")
	op.commandOutput = nil
	// Evidence capture does not decide whether the tests passed. A lost
	// report leaves the original verdict and captured output available.
	if !ok {
		if saveErr := capture.save(op.path(baselineTestFailuresFile), err == nil); saveErr != nil {
			otel.Handle(fmt.Errorf("save baseline test failures for %s: %w", op.id, saveErr))
		}
	}
	if err != nil {
		return nil, op.finish(err)
	}
	if !ok {
		return op.baselineResult("tests_failed", &failure)
	}
	return op.baselineResult("passed", nil)
}

// baselineResult finishes the check and describes only the selected module.
func (op *checkOperation) baselineResult(state string, failure *moduleOutcome) (*baselineOutcome, error) {
	if err := op.finish(nil); err != nil {
		return nil, err
	}
	if failure == nil {
		return &baselineOutcome{State: state, Message: "The selected Go module passed go test ./... with GOWORK=off."}, nil
	}
	head := "Go tests failed in the selected module."
	if state == "setup_failed" {
		head = "Highbay could not prepare the selected Go module's dependencies."
	}
	return &baselineOutcome{State: state, Message: op.boundedMessage(head, "", "", failure)}, nil
}
