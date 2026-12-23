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
		// State is checking while the operation folder OpID may hold its
		// running check; passed, update, missing_manifest or failed once it
		// finished; cleanup_failed when its Go commands were never confirmed
		// stopped, which only the person's retry replaces.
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

// adoptionDependencyResult returns the recorded check only for its inputs.
func (c *ControlPlane) adoptionDependencyResult(saved savedAdoption, target adoptionTarget) *adoptionDependencies {
	result := saved.Dependencies
	if result != nil && c.sameAdoptionTarget(result.Target, target) && result.Policy == c.moduleFloorPolicy {
		return result
	}
	return nil
}

// retriedByPerson reports whether only the person's retry starts this
// commit's check again: it failed, or its Go commands were never confirmed
// stopped. Discover offers that retry, and accepting it clears the record.
func (d *adoptionDependencies) retriedByPerson() bool {
	return d.State == "failed" || d.State == "cleanup_failed"
}

// dependencyRetryTarget identifies the unchanged repository authorized by
// Start when its dependency check is missing, failed, interrupted, or never
// confirmed its Go commands stopped. The caller holds the card lock and has
// confirmed that no check is live.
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
	result := c.adoptionDependencyResult(saved, target)
	if result != nil && result.State != "checking" {
		return nil
	}
	if err := c.requireBaselineRunner(); err != nil {
		return err
	}
	if result != nil {
		// No check of this server holds the slot for a check saved as
		// checking: an earlier run of the server left it, or its save was
		// refused after the checkout moved. Its folder says whether its Go
		// commands can still be running.
		state, err := readCheckOperation(filepath.Join(c.checkWorkDir, result.OpID))
		switch state {
		case checkOperationHeld:
			c.awaitHeldDependencyCheck(*result)
			return err
		case checkOperationUnconfirmed:
			stuck := *result
			stuck.State, stuck.Message = "cleanup_failed", unconfirmedStopMessage("dependency check")
			saved.Dependencies = &stuck
			return c.cards.saveAdoption(saved)
		}
		if err != nil {
			return err
		}
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return err
	}
	check := adoptionDependencies{Target: target, Policy: c.moduleFloorPolicy, OpID: newOperationID(), State: "checking"}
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
		check.State, check.Message = "cleanup_failed", unconfirmedStopMessage("dependency check")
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
// keeps the slot for its follow-up step; any other outcome releases it. A
// cleanup_failed outcome is saved even after the checkout moved: it is what
// keeps a later run of the server from starting the check again on its own.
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
	c.activeAdoptionBaseline = ""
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

// awaitHeldDependencyCheck keeps the check slot for check, whose folder a
// check helper from an earlier run of this server still holds, until that
// helper exits. Then the request's next step reads the folder again: an idle
// folder starts the check afresh and a folder whose Go commands were never
// confirmed stopped saves cleanup_failed. The wait only observes the lock;
// it ends with the server and never signals the helper. The caller holds
// the card lock.
func (c *ControlPlane) awaitHeldDependencyCheck(check adoptionDependencies) {
	c.activeAdoptionBaseline = check.OpID
	dir := filepath.Join(c.checkWorkDir, check.OpID)
	c.work.start(checkWork, func() {
		ticker := time.NewTicker(heldCheckPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-c.serverCtx.Done():
				return
			case <-ticker.C:
			}
			if state, err := readCheckOperation(dir); state == checkOperationHeld {
				if err != nil {
					otel.Handle(err)
				}
				continue
			}
			c.advanceRepositoryBriefs(c.serverCtx, check.Target.Commit, check.OpID)
			return
		}
	})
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
