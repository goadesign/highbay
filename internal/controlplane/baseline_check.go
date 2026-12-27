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
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// baselineOutcome is the check helper's final verdict and bounded details.
type baselineOutcome struct {
	State   string `json:"state"`
	Message string `json:"message"`
	// FailureReason carries a confirmed interruption from the helper. The
	// parent also uses it for failures it discovers outside the helper.
	FailureReason *genhighbay.BaselineFailureReason `json:"failure_reason,omitempty"`
}

// baselineCheckBusy explains why a baseline cannot take the repository check slot.
const baselineCheckBusy = "wait for the repository check shown in Discover before running baseline tests"

// errBaselineReplaced reports that the saved baseline is no longer the
// operation whose outcome a save carries: a later check replaced it.
var errBaselineReplaced = errors.New("baseline operation lost its saved identity")

// RunBaselineCheck accepts testing of the currently selected Go module and
// commit. The server owns completion, including saving the final outcome.
func (c *ControlPlane) RunBaselineCheck(
	ctx context.Context, p *genhighbay.RunBaselineCheckPayload,
) (*genhighbay.BaselineCheck, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	insp, target, err := c.inspectBaselineCheck(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.admitBaselineCheck(ctx, insp, target, p.Commit, true, "")
}

// RerunBaselineCheck replaces exactly the current failed check, or the
// current hold on a verdict (cleanup_pending or cleanup_unverified), shown to
// the owner with a new server-owned operation on the same committed module.
// A rerun of a failure keeps it as the previous baseline. A hold's own files
// stay with the receipt that keeps their cleanup, and its replacement keeps
// the previous baseline the hold had.
func (c *ControlPlane) RerunBaselineCheck(
	ctx context.Context, p *genhighbay.RerunBaselineCheckPayload,
) (*genhighbay.BaselineCheck, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	insp, target, err := c.inspectBaselineCheck(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.requireFirstUseCheck(ctx, insp, target); err != nil {
		return nil, err
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return nil, err
	}
	if saved.Baseline == nil || saved.Baseline.OpID != p.OpID ||
		!c.sameAdoptionTarget(saved.BaselineTarget, target) {
		return nil, genhighbay.MakeConflict(errors.New("The baseline check or selected commit changed. Review the current baseline status in Discover."))
	}
	if c.repositoryWork != nil || c.activeAdoptionBaseline != "" {
		return nil, genhighbay.MakeConflict(errors.New("wait for the current repository operation before rerunning the baseline tests"))
	}
	next := savedAdoption{
		BaselineTarget: target, PreviousBaseline: saved.Baseline, Rerun: true,
		Dependencies: c.adoptionDependencyResult(saved, target), Stopped: saved.Stopped,
	}
	switch c.adoptionForDesign(insp, target, saved, "").NextAction {
	case "fix_tests":
	case "retry_check_cleanup", "rerun_baseline":
		next.PreviousBaseline, next.Rerun = saved.PreviousBaseline, saved.Rerun
	default:
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"rerun requires the current baseline to report failed tests or a result waiting for cleanup; follow the next step shown in Discover"))
	}
	return c.startBaselineCheck(ctx, insp, next)
}

// admitBaselineCheck starts or reuses the baseline for the inspected checkout.
// The owner's Test this commit and a request saved for this exact checkout,
// module and commit are its callers; each passes the inspection it already
// made. Only a direct owner action can retry an explicit rerun that stopped
// before a test verdict, or a baseline whose Go commands the owner confirmed
// ended (cleanup_confirmed): a saved request's admission returns that
// baseline and starts nothing. Both last while that baseline is the saved
// one; a baseline of another checkout replaces it. On a checkout the owner
// stopped a check of, a saved
// request's admission returns the stopped baseline and the owner's Test this
// commit is refused: only the owner's retry, with that stop's operation ID as
// resume, starts it again, and the save that records the new check removes
// the stop. The caller holds the workspace lock across the inspection and
// this admission, and the card lock.
func (c *ControlPlane) admitBaselineCheck(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget,
	commit genhighbay.RepositoryCommit, ownerAction bool, resume string,
) (*genhighbay.BaselineCheck, error) {
	if err := validateAdoptionCommit(insp, target, commit); err != nil {
		return nil, err
	}
	if err := c.requireFirstUseCheck(ctx, insp, target); err != nil {
		return nil, err
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return nil, err
	}
	state := c.workspaceAdoption(insp, target, saved, c.activeAdoptionBaseline)
	c.presentRepositoryCheck(state, target, saved, c.activeAdoptionBaseline)
	if entry, stopped := c.stoppedCheckOf(saved, target); stopped && entry.OpID != resume {
		if ownerAction {
			return nil, genhighbay.MakeConflict(errors.New("You stopped this commit's check. Restart it from Discover."))
		}
		return state.Baseline, nil
	}
	if c.sameAdoptionTarget(saved.BaselineTarget, target) && state.Baseline != nil {
		confirmed := saved.Baseline != nil && saved.Baseline.FailureReason != nil &&
			*saved.Baseline.FailureReason == "cleanup_confirmed"
		if !ownerAction && (saved.Rerun || confirmed) {
			return state.Baseline, nil
		}
		if saved.needsImportScan() {
			saved, err = c.saveCheckedAdoption(saved)
			if !savePublished(err) {
				return nil, err
			}
			// The summary is visible even if its flush failed. A scan that
			// instead recorded a setup failure has no readiness to hand off.
			if saved.Baseline.State == "passed" {
				c.work.start(checkWork, func() { c.notifyQueuedBriefs(c.serverCtx, commit) })
			}
			if err != nil {
				return nil, unflushedAdoptionFault(ctx, err,
					"Highbay saved the service boundary check result for this commit. Follow the next step in Discover. "+
						"A disk error means Highbay may need to read the result again after this computer restarts.")
			}
			return saved.Baseline, nil
		}
		// A hold changes only through retry_check_cleanup or the owner's
		// rerun_baseline_check naming it, so a repeated Test this commit or
		// a saved request starts nothing beside it.
		switch state.Baseline.State {
		case "running", "passed", "tests_failed", "cleanup_pending", "cleanup_unverified":
			return state.Baseline, nil
		}
	}
	ready := "run_baseline"
	if resume != "" {
		ready = "restart_check"
	}
	if state.NextAction == "wait_for_repository_check" {
		return nil, genhighbay.MakeConflict(errors.New(baselineCheckBusy))
	}
	if state.NextAction != genhighbay.WorkspaceNextAction(ready) {
		return nil, genhighbay.MakeUnprocessable(errors.New("resolve the repository setup shown in Discover before running the baseline check"))
	}
	next := savedAdoption{
		BaselineTarget: target, Dependencies: c.adoptionDependencyResult(saved, target),
		Stopped: c.withoutStoppedCheck(saved.Stopped, target),
	}
	if c.sameAdoptionTarget(saved.BaselineTarget, target) {
		next.PreviousBaseline, next.Rerun = saved.PreviousBaseline, saved.Rerun
	} else if ownerAction && saved.Baseline != nil && saved.Baseline.State == "tests_failed" &&
		saved.BaselineTarget.Directory == target.Directory &&
		saved.Baseline.Commit == target.Commit && saved.Baseline.ModulePath == target.Module {
		// The new target authorizes this check. The old result is visible
		// history and supplies no readiness or dependency approval.
		next.PreviousBaseline = saved.Baseline
	}
	return c.startBaselineCheck(ctx, insp, next)
}

// inspectBaselineCheck refuses before reading the checkout when no baseline
// can start. The caller holds the workspace lock across acceptance.
func (c *ControlPlane) inspectBaselineCheck(
	ctx context.Context,
) (repoclass.Inspection, adoptionTarget, error) {
	if err := c.requireBaselineRunner(); err != nil {
		return repoclass.Inspection{}, adoptionTarget{}, err
	}
	return c.inspectAdoption(ctx)
}

// requireBaselineRunner requires a configured runner on a project still
// accepting work.
func (c *ControlPlane) requireBaselineRunner() error {
	if c.checkHelper == nil || c.checkWorkDir == "" {
		return genhighbay.MakeNotImplemented(errors.New("the project server has no configured check runner"))
	}
	if c.serverCtx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	return nil
}

// startBaselineCheck saves the operation before handing it to the runner.
// Both locks are held through the target recheck and the active-slot claim,
// which also lets the owner stop the check until its outcome is decided. It
// starts the runner only once that save is flushed: recovery after a crash
// reads the saved operation, and a crash of the machine can bring back the
// record before an unflushed one. A save whose rename published the new
// record but whose flush failed therefore starts nothing; Discover shows that
// record, which no runner holds, as interrupted, and the fault says so.
func (c *ControlPlane) startBaselineCheck(
	ctx context.Context, insp repoclass.Inspection, next savedAdoption,
) (*genhighbay.BaselineCheck, error) {
	target := next.BaselineTarget
	if c.activeAdoptionBaseline != "" {
		return nil, genhighbay.MakeConflict(errors.New(baselineCheckBusy))
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return nil, err
	}
	if next.PreviousBaseline != nil {
		if err := c.retainBaselineEvidence(next.PreviousBaseline); err != nil {
			return nil, err
		}
	}
	result := genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "running",
	}
	next.Baseline, next.BaselineStartedAt = &result, time.Now().UTC()
	if err := c.cards.saveAdoption(next); err != nil {
		if savePublished(err) {
			return nil, unflushedAdoptionFault(ctx, err, "Highbay did not start the baseline tests because of a "+
				"disk error. Retry the check to run them.")
		}
		return nil, err
	}
	operation, stop := context.WithCancelCause(context.WithoutCancel(ctx))
	c.activeAdoptionBaseline, c.stopActiveCheck = result.OpID, stop
	c.beginRunningCheck(result.OpID, checkStepSource)
	c.work.begin(checkWork)
	go func() {
		defer stop(nil)
		c.finishBaselineCheck(operation, result, insp.GitRoot, insp.ModulePrefix)
	}()
	return &result, nil
}

// finishBaselineCheck owns the running check and records its result under the
// accepted operation ID, even when the browser or current branch changes. ctx
// is the operation the owner can stop (StopRepositoryCheck).
func (c *ControlPlane) finishBaselineCheck(
	ctx context.Context, accepted genhighbay.BaselineCheck, repo, prefix string,
) {
	defer c.work.finish(checkWork)
	defer c.advanceBriefsAfterCheckoutChange(accepted.Commit)
	deliveryCtx := ctx
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.serverCtx, cancel)
	defer func() {
		stop()
		cancel()
	}()
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.run_baseline_check",
		trace.WithAttributes(attribute.String("highbay.check.op_id", accepted.OpID)))
	outcome, err := c.runBaselineHelper(ctx, accepted, repo, prefix)
	// A verdict whose files Highbay has not verified are removed is saved
	// as a hold on that verdict; see saveBaselineOutcome.
	cleanup := checkFilesRemoved
	if kept := (*checkFilesKept)(nil); errors.As(err, &kept) {
		cleanup, err = kept.cleanup, kept.cause
		if err == nil {
			outcome = kept.result.Baseline
		}
	}
	traceErr := err
	if err == nil && outcome.FailureReason != nil {
		traceErr = errors.New(outcome.Message)
	}
	endCheckSpan(span, traceErr)
	outcome = settleBaselineOutcome(ctx, outcome, err)
	if err := c.saveBaselineFailureSource(accepted.OpID, repo, prefix, outcome.State); err != nil {
		otel.Handle(fmt.Errorf("save baseline source for %s: %w", accepted.OpID, err))
	}
	err = c.saveBaselineResult(accepted, outcome, cleanup)
	if reason := outcome.FailureReason; reason != nil && *reason == "cleanup_failed" &&
		!savePublished(err) && !errors.Is(err, errBaselineReplaced) {
		// The check keeps the slot; saving it is retried until the owner can
		// be asked to confirm. A published save, flushed or not, already
		// asks, and the owner's confirmation alone frees the slot.
		c.work.start(checkWork, func() { c.awaitSavedDependencyCheck(true) })
	}
	if !savePublished(err) {
		return
	}
	// A verdict whose save was published but not flushed is the one every
	// later read returns, so the requests waiting for it move on too. A
	// hold's requests wait until settleHeldBaseline saves its verdict.
	if cleanup == checkFilesRemoved && (outcome.State == "passed" || outcome.State == "tests_failed") {
		c.notifyQueuedBriefs(deliveryCtx, accepted.Commit)
	}
}

// settleBaselineOutcome keeps a completed verdict or explicit refusal even
// if the owner context ends afterward. The helper sees its input close when
// the check ends, so only the owner context can name its own time limit.
// Go commands that may still run outrank every other cause: the check is
// interrupted with cleanup_failed, which keeps the slot until the owner
// confirms they ended (confirm_check_stopped).
func settleBaselineOutcome(ctx context.Context, outcome *baselineOutcome, err error) *baselineOutcome {
	if err == nil {
		// A fresh helper's only setup_failed result is dependency preparation.
		// Saved setup_failed records can come from other failures and bypass this.
		if outcome.State == "setup_failed" {
			outcome.FailureReason = new(genhighbay.BaselineFailureReason("dependency_preparation"))
		}
		return outcome
	}
	if message, mayRun := stopUnconfirmed(err, "baseline check"); mayRun {
		return interruptedBaseline("cleanup_failed", message)
	}
	failure := &baselineOutcome{State: "setup_failed", Message: err.Error()}
	var source *importguard.UnparsableSourceError
	cause := context.Cause(ctx)
	switch {
	case errors.As(err, &source):
		failure.FailureReason = new(genhighbay.BaselineFailureReason("service_imports_unreadable"))
	case expectedRequestRefusal(err):
	case errors.Is(cause, errCheckTimeLimit):
		failure.State = "interrupted"
		failure.FailureReason = new(genhighbay.BaselineFailureReason("time_limit"))
	case cause != nil:
		failure.State = "interrupted"
	case errors.Is(err, errTestModuleDeclaration):
		failure.FailureReason = new(genhighbay.BaselineFailureReason("dependency_preparation"))
	}
	return failure
}

// validBaselineFailureReason checks the combinations this server can write.
// Old and unclassified outcomes carry no reason.
func validBaselineFailureReason(state string, reason *genhighbay.BaselineFailureReason) bool {
	if reason == nil {
		return true
	}
	switch *reason {
	case "time_limit", "stopped", "cleanup_failed", "cleanup_confirmed":
		return state == "interrupted"
	case "dependency_preparation", "service_imports_unreadable":
		return state == "setup_failed"
	default:
		return false
	}
}

// saveBaselineOutcome settles the check before any Architect can be notified.
// Deciding it ends the owner's chance to stop the check, under the card lock
// the stop takes: a stop accepted before then saves stopped in place of any
// verdict the check reached since, so the import review and the migration,
// which read the saved baseline rather than Discover, never act on a stopped
// pass. It never replaces the helper's report that it could not confirm its
// Go commands exited, which may still run whoever ended the check. That
// outcome keeps the slot, even when its save fails, until the owner confirms
// the commands ended. A verdict whose files cleanup did not verify are
// removed is saved as a hold on it (holdBaselineVerdict), which keeps the
// slot only until its save is published. Any other outcome keeps it only
// while its save failed in storage (storageFailed), for saveBaselineResult to
// try again, and frees it otherwise. While a failed save keeps the slot, the
// workspace reports the unsaved result (recordCheckResultSave). A baseline a
// later check replaced is refused with errBaselineReplaced.
func (c *ControlPlane) saveBaselineOutcome(
	accepted genhighbay.BaselineCheck, outcome *baselineOutcome, cleanup checkCleanup,
) (err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopActiveCheck = nil
	unconfirmed := outcome.FailureReason != nil && *outcome.FailureReason == "cleanup_failed"
	// A check whose Go commands may run keeps the slot until the owner
	// confirms they ended, a hold keeps it until its save is published, and
	// any other result keeps it while its save failed in storage. While the
	// check keeps the slot for its result, the workspace shows whether that
	// result is saved; a replaced or freed check is no longer observed.
	defer func() {
		replaced := errors.Is(err, errBaselineReplaced)
		unsaved := !savePublished(err) && !replaced && (cleanup != checkFilesRemoved || storageFailed(err))
		if !unconfirmed && !unsaved && c.activeAdoptionBaseline == accepted.OpID {
			c.activeAdoptionBaseline = ""
		}
		if replaced || c.activeAdoptionBaseline != accepted.OpID {
			c.endRunningCheck(accepted.OpID)
		} else {
			c.recordCheckResultSave(accepted.OpID, err)
		}
	}()
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	if saved.Baseline == nil || saved.Baseline.OpID != accepted.OpID {
		return errBaselineReplaced
	}
	if entry, stopped := c.stoppedCheckOf(saved, saved.BaselineTarget); stopped && entry.OpID == accepted.OpID && !unconfirmed {
		outcome = interruptedBaseline("stopped", baselineStoppedMessage)
	}
	accepted.State, accepted.Message = outcome.State, &outcome.Message
	accepted.FailureReason = outcome.FailureReason
	holdBaselineVerdict(&accepted, cleanup)
	saved.Baseline = &accepted
	_, err = c.saveCheckedAdoption(saved)
	return err
}

// saveBaselineResult saves outcome (saveBaselineOutcome) and reports every
// failed save. While the check keeps the slot for a result whose save left the
// earlier record, it waits checkRecoveryRetry without a lock and saves again:
// a hold after any such failure, and any other verdict after a failure in
// storage. It returns the last save's result once a save is published, the
// saved baseline names another check, the failure is final, the outcome is
// cleanup_failed (awaitSavedDependencyCheck retries that one) or the server
// stops. The result is the one value the check's goroutine already holds;
// a retry never runs the check again.
func (c *ControlPlane) saveBaselineResult(
	accepted genhighbay.BaselineCheck, outcome *baselineOutcome, cleanup checkCleanup,
) error {
	unconfirmed := outcome.FailureReason != nil && *outcome.FailureReason == "cleanup_failed"
	for {
		err := c.saveBaselineOutcome(accepted, outcome, cleanup)
		if err != nil {
			otel.Handle(err)
		}
		if savePublished(err) || errors.Is(err, errBaselineReplaced) || unconfirmed ||
			cleanup == checkFilesRemoved && !storageFailed(err) || !c.waitCheckRecovery(c.serverCtx) {
			return err
		}
	}
}

// holdBaselineVerdict turns baseline, which reached a verdict, into a hold on
// that verdict when its files are not verified removed: cleanup_pending while
// a retry can still verify them, cleanup_unverified once nothing can. The
// verdict's message and failure reason stay. An interrupted check has no
// verdict to hold, and its receipt alone keeps its cleanup.
func holdBaselineVerdict(baseline *genhighbay.BaselineCheck, cleanup checkCleanup) {
	switch baseline.State {
	case "passed", "tests_failed", "setup_failed":
	default:
		return
	}
	switch cleanup {
	case checkFilesPending:
		baseline.Verdict = new(genhighbay.BaselineVerdict(baseline.State))
		baseline.State = "cleanup_pending"
	case checkFilesUnverified:
		baseline.Verdict = new(genhighbay.BaselineVerdict(baseline.State))
		baseline.State = "cleanup_unverified"
	}
}

// runBaselineHelper opens a detached snapshot rooted at the selected module.
// The helper owns the subprocesses and operation cleanup after it starts. The
// service import scan reads the sealed snapshot first, so its findings precede
// the Go logs. A file it cannot parse leaves Go's verdict in place, and a
// passing verdict without complete import evidence is not a pass.
func (c *ControlPlane) runBaselineHelper(
	ctx context.Context, accepted genhighbay.BaselineCheck, repo, prefix string,
) (*baselineOutcome, error) {
	prepare, cancelPreparation := context.WithTimeoutCause(ctx, c.checkTimeout, errCheckTimeLimit)
	defer cancelPreparation()
	var unparsable error
	op, lock, _, err := c.stageExportedModuleCheck(accepted.OpID, func(snapshot string, evidence *os.Root) (string, error) {
		commit := string(accepted.Commit)
		files, err := listBaselineFiles(prepare, repo, prefix, commit)
		if err != nil {
			return "", err
		}
		if err := stageDeclaredTestModules(prepare, repo, snapshot, files); err != nil {
			return "", err
		}
		if err := exportBaselineFiles(prepare, repo, files, snapshot); err != nil {
			return "", err
		}
		if unparsable, err = captureServiceImports(prepare, snapshot, evidence); err != nil {
			return "", err
		}
		return "", nil
	})
	if err != nil {
		if errors.Is(context.Cause(prepare), errCheckTimeLimit) && errors.Is(err, context.DeadlineExceeded) {
			return interruptedBaseline("time_limit", err.Error()), nil
		}
		return nil, err
	}
	deadline, _ := prepare.Deadline()
	remaining := time.Until(deadline)
	if canceled := ctx.Err(); canceled != nil || remaining <= 0 {
		if err := errors.Join(canceled, op.closeLive(), discardUnstartedCheck(lock)); err != nil {
			return nil, err
		}
		return interruptedBaseline("time_limit", "The baseline reached its time limit while preparing the committed source."), nil
	}
	cancelPreparation()
	op.progress = func(progress checkHelperProgress) { c.observeCheckProgress(accepted.OpID, progress) }
	result, err := c.runBoundModuleCheck(ctx, op, checkToolBaseline, lock, "", remaining)
	if kept := (*checkFilesKept)(nil); errors.As(err, &kept) && kept.cause == nil &&
		unparsable != nil && kept.result.Baseline.State == "passed" {
		kept.result, kept.cause = checkHelperResult{}, incompleteImportReview(unparsable)
		return nil, kept
	}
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

// runExportedModuleCheck prepares the committed source and starts the check
// supervisor under the caller's operation context.
func (c *ControlPlane) runExportedModuleCheck(
	ctx context.Context, operationID, tool string, observe func(checkHelperProgress),
	export func(source string, evidence *os.Root) (string, error),
) (checkHelperResult, error) {
	op, lock, originalModule, err := c.stageExportedModuleCheck(operationID, export)
	if err != nil {
		return checkHelperResult{}, err
	}
	op.progress = observe
	return c.runBoundModuleCheck(ctx, op, tool, lock, originalModule, c.checkTimeout)
}

// stageExportedModuleCheck writes the committed input directly into private
// source, saves evidence, and opens the descriptors the supervisor will use.
func (c *ControlPlane) stageExportedModuleCheck(
	operationID string, export func(source string, evidence *os.Root) (string, error),
) (*checkOperation, *os.File, string, error) {
	op := &checkOperation{id: operationID, grantFD: -1, workspaceFD: -1}
	op.dir = filepath.Join(c.checkWorkDir, op.id)
	lock, err := lockNewOperationDir(op.dir)
	if err != nil {
		return nil, nil, "", err
	}
	if err := op.prepareScratch(lock, ""); err != nil {
		return nil, nil, "", errors.Join(err, discardUnstartedCheck(lock))
	}
	source := op.workPath("src")
	if err := os.Mkdir(source, 0o700); err != nil {
		return nil, nil, "", errors.Join(err, discardUnstartedCheck(lock))
	}
	evidence, err := openCheckEvidence(lock)
	if err != nil {
		return nil, nil, "", errors.Join(err, discardUnstartedCheck(lock))
	}
	originalModule, err := export(source, evidence)
	if err := errors.Join(err, evidence.Close()); err != nil {
		return nil, nil, "", errors.Join(err, discardUnstartedCheck(lock))
	}
	if err := op.openExportedSliceTree(source, ""); err != nil {
		return nil, nil, "", errors.Join(err, op.closeLive(), discardUnstartedCheck(lock))
	}
	return op, lock, originalModule, nil
}

// runBoundModuleCheck hands the helper the source written for this operation.
func (c *ControlPlane) runBoundModuleCheck(
	ctx context.Context, op *checkOperation, tool string, lock *os.File, originalModule string,
	checkTimeout time.Duration,
) (_ checkHelperResult, retErr error) {
	defer func() { retErr = errors.Join(retErr, op.closeLive()) }()
	spec := checkHelperSpec{
		Tool: tool, OpID: op.id, Dir: op.dir,
		GrantRoot: op.grantRoot, WorkspaceRel: op.workspaceRel,
		WorkspaceDev: op.workspaceID.dev, WorkspaceIno: op.workspaceID.ino,
		CheckTimeout: checkTimeout, TraceContext: map[string]string{},
		OriginalTestModule: originalModule,
	}
	propagation.TraceContext{}.Inject(ctx, propagation.MapCarrier(spec.TraceContext))
	return c.startCheckHelper(ctx, spec, lock, op)
}

// checkBaseline spends the local budget on preparation and offline tests. The
// dependency download uses only the operation's cancellation context.
func (op *checkOperation) checkBaseline(
	ctx, prepare context.Context, cancelPreparation context.CancelFunc,
) (_ *baselineOutcome, retErr error) {
	local := prepare
	defer func() {
		if errors.Is(context.Cause(local), errCheckTimeLimit) && errors.Is(retErr, context.DeadlineExceeded) {
			retErr = errors.Join(errCheckTimeLimit, retErr)
		}
	}()
	if err := op.start(prepare); err != nil {
		return nil, err
	}
	if !slices.Contains(op.copy.modules, ".") {
		return nil, op.finish(errors.New("the selected committed snapshot has no root Go module"))
	}
	if err := op.reportServiceImports(); err != nil {
		return nil, op.finish(err)
	}
	manifest, err := op.stageCheckModuleManifest(prepare, ".")
	if err != nil {
		return nil, op.finish(err)
	}
	if err := op.prepareCheckGoHome(prepare); err != nil {
		return nil, op.finish(err)
	}
	deadline, _ := prepare.Deadline()
	remaining := time.Until(deadline)
	if remaining <= 0 {
		if cause := context.Cause(ctx); cause != nil {
			return nil, op.finish(cause)
		}
		return nil, op.finish(errCheckTimeLimit)
	}
	cancelPreparation()
	local = ctx
	op.report.step(checkStepModules)
	fixtureSetup, ok, err := op.prepareDeclaredTestModules(ctx)
	if err != nil {
		return nil, op.finish(err)
	}
	if !ok {
		return op.baselineResult("setup_failed", &fixtureSetup)
	}
	setup, ok, err := op.runGoCommand(ctx, ".", "download", manifest, "mod", "download")
	if err != nil {
		return nil, op.finish(err)
	}
	if !ok {
		return op.baselineResult("setup_failed", &setup)
	}
	local, cancelTests := context.WithTimeoutCause(ctx, remaining, errCheckTimeLimit)
	defer cancelTests()
	needs, err := op.checkModuleToolRequirements(local, ".")
	if err != nil {
		return nil, op.finish(err)
	}
	if err := op.requireCheckTools(needs); err != nil {
		return nil, op.finish(err)
	}
	capture := baselineTestCapture{output: op.out, source: op.workPath("src"), report: op.report}
	op.report.step(checkStepTests)
	op.commandOutput = &capture
	failure, ok, err := op.runGo(local, ".", "test",
		"test", "-count=1", "-json", "-fullpath", "./...")
	op.commandOutput = nil
	// Evidence capture does not decide whether the tests passed. A lost
	// report leaves the original verdict and captured output available.
	if !ok {
		if saveErr := capture.save(err == nil); saveErr != nil {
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

// interruptedBaseline records an incomplete operation and its confirmed cause.
func interruptedBaseline(reason genhighbay.BaselineFailureReason, message string) *baselineOutcome {
	return &baselineOutcome{State: "interrupted", FailureReason: &reason, Message: message}
}

// baselineResult completes the check and describes only the selected module.
func (op *checkOperation) baselineResult(state string, failure *moduleOutcome) (*baselineOutcome, error) {
	if err := op.complete(); err != nil {
		return nil, err
	}
	if failure == nil {
		return &baselineOutcome{State: state, Message: "The selected Go module passed go test ./... with GOWORK=off."}, nil
	}
	head := "Go tests failed in the selected module."
	if state == "setup_failed" {
		head = "Highbay could not prepare the selected Go module's dependencies."
	}
	body := ""
	if failure.end > failure.start {
		body = "\nEnd of captured output:\n"
	}
	return &baselineOutcome{State: state, Message: op.boundedMessage(head, "", body, failure)}, nil
}
