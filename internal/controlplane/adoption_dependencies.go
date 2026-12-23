// This file selects dependencies after the owner saves a repository request.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/repoclass"
)

type (
	// adoptionDependencies records the current dependency check for one
	// committed module. A different module, commit, or compatibility policy
	// needs its own check.
	adoptionDependencies struct {
		Target adoptionTarget `json:"target"`
		Policy string         `json:"policy"`
		// OpID names the operation folder of the check that saved this record.
		OpID string `json:"op_id"`
		// StartedAt is when the claim started the check. Discover shows it
		// to the owner who confirms that a check's commands ended.
		StartedAt time.Time `json:"started_at"`
		// State is checking while the operation folder OpID may hold its
		// running check; passed, update, missing_manifest or failed once it
		// finished; cleanup_failed when its Go commands were never confirmed
		// stopped. A cleanup_failed check holds the check slot until the
		// owner confirms its commands ended (confirm_check_stopped).
		State   string                           `json:"state"`
		Block   *genhighbay.DependencyFloorBlock `json:"block,omitempty"`
		Message string                           `json:"message,omitempty"`
	}

	// moduleFloorsOutcome is what the check helper's dependency check found
	// in the committed module: State passed, update with Block naming the
	// requirements below Highbay's minimums, missing_manifest, go_missing
	// or unresolved.
	moduleFloorsOutcome struct {
		State string                           `json:"state"`
		Block *genhighbay.DependencyFloorBlock `json:"block,omitempty"`
	}
)

// heldCheckPollInterval is how often a server that found a check folder held
// by a check helper from its previous run looks again.
const heldCheckPollInterval = 250 * time.Millisecond

// ConfirmCheckStopped records the project owner's confirmation that the
// commands of the unconfirmed dependency check named by op_id ended. It holds
// the workspace read lock and the card lock throughout. Before removing
// anything it refuses a check that is not the saved cleanup_failed one holding
// the slot, as from a stale page, one from another workspace, and one whose
// folder a check helper holds. It then removes that check's active marker and
// scratch, saves the check as failed so its commit offers the owner's retry,
// and frees the slot. A crash between those two steps leaves the check
// unconfirmed, and confirming again finishes. Requests saved on the current
// checkout then take their next step. Nothing is stopped or signaled.
func (c *ControlPlane) ConfirmCheckStopped(ctx context.Context, p *genhighbay.ConfirmCheckStoppedPayload) error {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	_, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.serverCtx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	check := saved.Dependencies
	if check == nil || check.OpID != p.OpID || check.State != "cleanup_failed" ||
		c.activeAdoptionBaseline != p.OpID || !c.sameAdoptionWorkspace(check.Target, target) {
		return genhighbay.MakeConflict(errors.New(
			"no check with this operation ID waits for confirmation; reload Discover for the current step"))
	}
	if err := clearConfirmedCheck(filepath.Join(c.checkWorkDir, check.OpID)); err != nil {
		return err
	}
	confirmed := *check
	confirmed.State, confirmed.Message = "failed", "The dependency check did not finish. Retry it on this commit."
	saved.Dependencies = &confirmed
	if err := c.cards.saveAdoption(saved); err != nil {
		return err
	}
	c.activeAdoptionBaseline = ""
	c.work.start(checkWork, func() { c.advanceBriefsAfterCheckoutChange("") })
	return nil
}

// adoptionDependencyResult returns the recorded check only for its inputs.
func (c *ControlPlane) adoptionDependencyResult(saved savedAdoption, target adoptionTarget) *adoptionDependencies {
	result := saved.Dependencies
	if result != nil && c.sameAdoptionTarget(result.Target, target) && result.Policy == c.moduleFloorPolicy {
		return result
	}
	return nil
}

// retriedByPerson reports whether only the person's retry starts this
// commit's check again because it failed. Discover offers that retry, and
// accepting it clears the record.
func (d *adoptionDependencies) retriedByPerson() bool {
	return d.State == "failed"
}

// dependencyRetryTarget identifies the unchanged repository authorized by
// Start when its dependency check is missing, failed or interrupted. The
// caller holds the card lock and has confirmed that no check is live.
func (c *ControlPlane) dependencyRetryTarget(
	ctx context.Context, brief briefRecord, saved savedAdoption,
) (*adoptionTarget, error) {
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return nil, err
	}
	if !insp.Class.IsGoa() || !insp.ScanComplete || target.Commit != brief.Delivery.Commit {
		return nil, nil
	}
	if result := c.adoptionDependencyResult(saved, target); result != nil &&
		!result.retriedByPerson() && result.State != "checking" {
		return nil, nil
	}
	if err := c.requirePendingAdoption(); err != nil {
		return nil, err
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return nil, err
	}
	return &target, nil
}

// claimAdoptionDependencyCheck saves and starts the check while the caller
// holds the workspace read lock and the card lock, so a request saved in the
// same hold reads as checking from its first response. The commit is rechecked
// immediately before the claim, and again before the result is saved.
func (c *ControlPlane) claimAdoptionDependencyCheck(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget,
) error {
	saved, err := c.cards.loadAdoption()
	if err != nil || c.activeAdoptionBaseline != "" {
		return err
	}
	// A check saved as checking with a free slot stopped with its folder
	// idle: its save was refused after the checkout moved, or startup found
	// its folder idle (resumeDependencyCheck). Its saved request starts it
	// afresh.
	if result := c.adoptionDependencyResult(saved, target); result != nil && result.State != "checking" {
		return nil
	}
	if err := c.requireBaselineRunner(); err != nil {
		return err
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return err
	}
	check := adoptionDependencies{
		Target: target, Policy: c.moduleFloorPolicy, OpID: newOperationID(), StartedAt: time.Now().UTC(), State: "checking",
	}
	saved.Dependencies = &check
	if saved.BaselineTarget.VolumeID == "" && c.sameAdoptionTarget(saved.BaselineTarget, target) {
		// Retain proof on this authorized write only if the existing check
		// still matches its original device, directory and committed module.
		saved.BaselineTarget.VolumeID = target.VolumeID
	}
	if err := c.cards.saveAdoption(saved); err != nil {
		return err
	}
	c.activeAdoptionBaseline = check.OpID
	c.work.start(checkWork, func() {
		if err := c.finishAdoptionDependencyCheck(context.WithoutCancel(ctx), insp, check); err != nil &&
			!expectedRequestRefusal(err) && !errors.Is(err, context.Canceled) {
			otel.Handle(err)
		}
	})
	return nil
}

// finishAdoptionDependencyCheck resolves the graph without holding storage or
// workspace locks. Only a saved result for the accepted commit can release it.
func (c *ControlPlane) finishAdoptionDependencyCheck(
	ctx context.Context, insp repoclass.Inspection, check adoptionDependencies,
) error {
	defer c.advanceBriefsAfterCheckoutChange(check.Target.Commit)
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.check_design_dependencies")
	operation, cancel := context.WithTimeout(ctx, defaultStoryRefreshTimeout)
	stop := context.AfterFunc(c.serverCtx, cancel)
	found, unconfirmed, err := c.runModuleFloorsHelper(operation, insp, check)
	timedOut := errors.Is(operation.Err(), context.DeadlineExceeded)
	stop()
	cancel()
	endCheckRequestSpan(span, err)
	switch {
	case unconfirmed:
		// Neither a time limit nor shutdown stops Go commands nobody could
		// confirm stopped, so this outranks both.
		check.State = "cleanup_failed"
	case timedOut:
		check.State = "failed"
		check.Message = "The dependency check timed out. Check that Go can download the required modules, then retry."
	case err != nil:
		check.State = "failed"
		check.Message = "Highbay could not run the dependency check. Retry it on this commit."
	case found.State == "missing_manifest":
		check.State = "missing_manifest"
		check.Message = "Commit go.mod and go.sum for the selected module, then reopen the saved request in Discover."
	case found.State == "go_missing":
		check.State = "failed"
		check.Message = "Highbay could not find Go. Make the project’s Go toolchain available, then retry the dependency check."
	case found.State == "unresolved":
		check.State = "failed"
		check.Message = "Highbay could not resolve the committed design dependencies. Check go.mod and go.sum, then retry."
	case found.State == "update":
		check.State, check.Block = "update", found.Block
	default:
		check.State = "passed"
	}
	if c.serverCtx.Err() != nil && check.State != "cleanup_failed" {
		// Startup resumes the saved authorization if the server stopped
		// mid-check, once the check's folder says its Go commands stopped.
		return c.serverCtx.Err()
	}
	if err := c.saveAdoptionDependencyResult(ctx, check); err != nil {
		return err
	}
	if check.State == "passed" {
		// The passed check still holds the slot, so Discover keeps showing it
		// until its follow-up starts the baseline or releases it.
		c.advanceRepositoryBriefs(c.serverCtx, check.Target.Commit, check.OpID)
	}
	return nil
}

// saveAdoptionDependencyResult rechecks the check's saved identity before
// replacing the outcome that Discover and brief delivery read. A passed check
// keeps the slot for its follow-up step, and a cleanup_failed one keeps it,
// even when its save fails, until the owner confirms its commands ended. Any
// other outcome releases it. A cleanup_failed outcome is saved even after
// the checkout moved: it is what keeps a later run of the server from
// starting any check on its own.
func (c *ControlPlane) saveAdoptionDependencyResult(ctx context.Context, check adoptionDependencies) error {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	var currentErr error
	if check.State != "cleanup_failed" {
		probe, cancel := context.WithTimeout(ctx, workspaceGitTimeout)
		currentErr = c.requireCurrentAdoption(probe, check.Target)
		cancel()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.activeAdoptionBaseline != check.OpID {
		return errors.New("the design dependency check lost its active operation")
	}
	if check.State != "cleanup_failed" {
		c.activeAdoptionBaseline = ""
	}
	if currentErr != nil {
		return currentErr
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	current := c.adoptionDependencyResult(saved, check.Target)
	if current == nil || current.OpID != check.OpID {
		return errors.New("the design dependency check lost its saved operation")
	}
	saved.Dependencies = &check
	if err := c.cards.saveAdoption(saved); err != nil {
		return err
	}
	if check.State == "passed" {
		c.activeAdoptionBaseline = check.OpID
	}
	return nil
}

// resumeDependencyCheck reads the dependency check an earlier run of the
// server saved, before this run admits any repository check, so a check whose
// Go commands may still run keeps every other check waiting. A cleanup_failed
// check holds the slot until the owner confirms its commands ended. A check
// saved as checking holds it while a helper from the earlier run still holds
// its folder, and becomes cleanup_failed when that folder keeps its active
// marker. An idle folder leaves the check to its saved requests. Every saved
// record is read, whatever commit it checked.
func (c *ControlPlane) resumeDependencyCheck() {
	if c.checkWorkDir == "" {
		return
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.cards.loadAdoption()
	if err != nil {
		otel.Handle(err)
		return
	}
	check := saved.Dependencies
	switch {
	case check == nil:
	case check.State == "cleanup_failed":
		c.activeAdoptionBaseline = check.OpID
	case check.State == "checking":
		state, err := readCheckOperation(filepath.Join(c.checkWorkDir, check.OpID))
		switch state {
		case checkOperationHeld:
			c.activeAdoptionBaseline = check.OpID
			pending := *check
			c.work.start(checkWork, func() { c.awaitHeldDependencyCheck(pending) })
		case checkOperationUnconfirmed:
			// The error names the marker, which the saved state now reports.
			err = c.saveUnconfirmedDependencyCheck(saved)
		}
		if err != nil {
			otel.Handle(err)
		}
	}
}

// awaitHeldDependencyCheck keeps the check slot for check, whose folder a
// check helper from an earlier run of the server still holds, until that
// helper exits. The wait only observes the lock; it ends with the server and
// never signals the helper. No lock is held between observations.
func (c *ControlPlane) awaitHeldDependencyCheck(check adoptionDependencies) {
	ticker := time.NewTicker(heldCheckPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.serverCtx.Done():
			return
		case <-ticker.C:
		}
		if c.settleHeldDependencyCheck(check) {
			return
		}
	}
}

// settleHeldDependencyCheck reads check's folder again under the workspace
// read lock and the card lock, and reports false while its helper still holds
// it. A folder that keeps its active marker saves cleanup_failed and keeps the
// slot. An idle folder gives the slot to the next step on the check's commit,
// which starts the check afresh for its saved request, and then to the
// requests saved on the current checkout if that is another commit.
func (c *ControlPlane) settleHeldDependencyCheck(check adoptionDependencies) bool {
	c.workspaceMu.RLock()
	c.mu.Lock()
	state, err := readCheckOperation(filepath.Join(c.checkWorkDir, check.OpID))
	if state == checkOperationUnconfirmed {
		saved, loadErr := c.cards.loadAdoption()
		if loadErr == nil {
			// The held slot kept the record from being replaced.
			loadErr = c.saveUnconfirmedDependencyCheck(saved)
		}
		err = loadErr
	}
	c.mu.Unlock()
	c.workspaceMu.RUnlock()
	if err != nil {
		otel.Handle(err)
	}
	switch state {
	case checkOperationHeld:
		return false
	case checkOperationUnconfirmed:
		return true
	}
	c.advanceRepositoryBriefs(c.serverCtx, check.Target.Commit, check.OpID)
	c.advanceBriefsAfterCheckoutChange(check.Target.Commit)
	return true
}

// saveUnconfirmedDependencyCheck saves the check saved as checking in saved
// as cleanup_failed, and keeps the slot for it even when the save fails. The
// caller holds the card lock and found the check's folder keeping its active
// marker with no helper holding it.
func (c *ControlPlane) saveUnconfirmedDependencyCheck(saved savedAdoption) error {
	stuck := *saved.Dependencies
	stuck.State = "cleanup_failed"
	saved.Dependencies = &stuck
	c.activeAdoptionBaseline = stuck.OpID
	return c.cards.saveAdoption(saved)
}

// runModuleFloorsHelper runs check in a check helper, in the operation folder
// named by check.OpID, so its Go commands stop with the operation even when
// this server dies. The helper reads the commit the check saved, in the Git
// repository that contains the checkout's verified folder. unconfirmed
// reports that, once the helper exited, the folder still says the check's Go
// commands may be running: the helper could not confirm they stopped, or it
// ended without saying.
func (c *ControlPlane) runModuleFloorsHelper(
	ctx context.Context, insp repoclass.Inspection, check adoptionDependencies,
) (_ *moduleFloorsOutcome, unconfirmed bool, retErr error) {
	op := &checkOperation{id: check.OpID, dir: filepath.Join(c.checkWorkDir, check.OpID), grantFD: -1, workspaceFD: -1}
	lock, err := lockNewOperationDir(op.dir)
	if err != nil {
		return nil, false, err
	}
	if err := op.prepareScratch(lock, ""); err != nil {
		return nil, false, errors.Join(err, discardUnstartedCheck(lock))
	}
	if err := c.openCheckedRepository(op, insp, check.Target); err != nil {
		return nil, false, errors.Join(err, op.closeLive(), discardUnstartedCheck(lock))
	}
	defer func() { retErr = errors.Join(retErr, op.closeLive()) }()
	spec := checkHelperSpec{
		Tool: checkToolModuleFloors, OpID: op.id, Dir: op.dir,
		GrantRoot: op.grantRoot, WorkspaceRel: op.workspaceRel,
		WorkspaceDev: op.workspaceID.dev, WorkspaceIno: op.workspaceID.ino,
		Commit: string(check.Target.Commit), TraceContext: map[string]string{},
	}
	propagation.TraceContext{}.Inject(ctx, propagation.MapCarrier(spec.TraceContext))
	result, err := c.startCheckHelper(ctx, spec, lock, op)
	if op.keepScratch {
		return nil, true, err
	}
	return result.ModuleFloors, false, err
}

// openCheckedRepository holds insp's Git repository as op's grant and the
// checkout's folder, at insp.ModulePrefix inside it, as op's workspace. The
// folder must be the one target saved, so the repository is the one that
// contains it even if a path was replaced since the checkout was inspected.
func (c *ControlPlane) openCheckedRepository(
	op *checkOperation, insp repoclass.Inspection, target adoptionTarget,
) error {
	root, err := c.openBoundAdoptionRoot(target)
	if err != nil {
		return err
	}
	dev, ino, _, err := statWorkspaceRoot(root)
	if err := errors.Join(err, root.Close()); err != nil {
		return err
	}
	if err := op.openExportedSliceTree(insp.GitRoot, insp.ModulePrefix); err != nil {
		return err
	}
	if op.workspaceID != (fileID{dev: dev, ino: ino}) {
		return genhighbay.MakeUnprocessable(fmt.Errorf("the selected workspace changed: %w", ErrWorkspaceReplaced))
	}
	return nil
}

// checkModuleFloors is the check helper's dependency check. It reads the
// module at op.workspaceRel in commit of the Git repository held as the grant
// and checks its committed dependency graph against Highbay's minimums with
// an evaluator of its own under the operation's scratch. The active marker is
// saved before Go starts and removed only once every Go command the check
// started is confirmed stopped; otherwise the check's files and the marker
// stay, and the server reads that from the folder.
func (op *checkOperation) checkModuleFloors(ctx context.Context, commit string) (*moduleFloorsOutcome, error) {
	// Git reads the repository through the directory the server verified,
	// never through a path that could since name another repository.
	if err := unix.Fchdir(op.grantFD); err != nil {
		return nil, op.finish(fmt.Errorf("enter the checked repository: %w", err))
	}
	if err := op.evidenceFiles.WriteFile(activeCheckFile, nil, 0o600); err != nil {
		return nil, op.finish(err)
	}
	if err := op.evidenceLock.Sync(); err != nil {
		return nil, op.finish(err)
	}
	prefix := op.workspaceRel
	if prefix == "." {
		prefix = ""
	}
	ev := designeval.NewEvaluatorInDir(op.workPath("eval"))
	block, err := committedModuleFloors(ctx, ev, ".", prefix, commit)
	closeErr := ev.Close()
	if stuck := (*procgroup.StopError)(nil); errors.As(err, &stuck) {
		op.keepScratch = true
		return nil, op.finish(err)
	}
	if cause := context.Cause(ctx); cause != nil {
		return nil, op.finish(errors.Join(fmt.Errorf("the dependency check stopped before it finished: %w", cause), closeErr))
	}
	if err := op.finish(closeErr); err != nil {
		return nil, err
	}
	switch {
	case errors.Is(err, errCommittedModuleManifestMissing):
		return &moduleFloorsOutcome{State: "missing_manifest"}, nil
	case errors.Is(err, exec.ErrNotFound):
		return &moduleFloorsOutcome{State: "go_missing"}, nil
	case err != nil:
		return &moduleFloorsOutcome{State: "unresolved"}, nil
	case block != nil:
		return &moduleFloorsOutcome{State: "update", Block: block}, nil
	}
	return &moduleFloorsOutcome{State: "passed"}, nil
}

// validate accepts one outcome the dependency check defines: a Block exactly
// when the state is update, and one the generated contract accepts.
func (o *moduleFloorsOutcome) validate() error {
	switch o.State {
	case "update":
		if o.Block == nil {
			return errors.New("the dependency check reported an update without the requirements to change")
		}
		return genhighbay.ValidateDependencyFloorBlockValue(o.Block)
	case "passed", "missing_manifest", "go_missing", "unresolved":
		if o.Block == nil {
			return nil
		}
	}
	return fmt.Errorf("the check helper did not return a valid dependency check outcome %q", o.State)
}
