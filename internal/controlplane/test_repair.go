// This file starts an isolated repository repair and admits work from its own credential.
package controlplane

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
)

// repositoryWorkTask is the running preparation or verification for one saved attempt.
type repositoryWorkTask struct {
	id     string
	cancel context.CancelFunc
	done   chan struct{}
}

// StartTestRepair binds the current dependency block or failed baseline and branch before starting
// an isolated worker. Repeating Start on the same commit can resume preparation.
func (c *ControlPlane) StartTestRepair(
	ctx context.Context, p *genhighbay.StartTestRepairPayload,
) (*genhighbay.TestRepair, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	if c.serverCtx.Err() != nil {
		return nil, genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	if c.checker == nil || c.checkWorkDir == "" {
		return nil, genhighbay.MakeNotImplemented(errors.New("the project server has no configured check runner"))
	}
	repair, err := c.admitTestRepair(ctx, p.Commit)
	if err != nil {
		return nil, err
	}
	return c.testRepairResult(ctx, repair), nil
}

// GetTestRepairAssignment exposes only the repair bound to this credential.
func (c *ControlPlane) GetTestRepairAssignment(ctx context.Context) (*genhighbay.TestRepairAssignment, error) {
	for {
		c.mu.RLock()
		repair, err := c.ownedTestRepair(ctx)
		task := c.repositoryTask(string(repair.ID))
		c.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		if task == nil || (repair.State != "checking" && repair.State != "preparing") {
			return &genhighbay.TestRepairAssignment{
				Folder: filepath.Join(repair.worktree(c.cards.dir), filepath.FromSlash(repair.Prefix)),
				Branch: repair.branch(), Reason: repair.reason(), Progress: repair.progress(),
				DesignOutput: repair.DesignOutput,
			}, nil
		}
		select {
		case <-task.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.serverCtx.Done():
			return nil, c.serverCtx.Err()
		}
	}
}

// CheckTestRepair freezes the worker's clean commit and starts a durable check
// in copies of its Git trees, independent of the worker's request lifetime.
func (c *ControlPlane) CheckTestRepair(ctx context.Context) (*genhighbay.TestRepairProgress, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	repair, err := c.ownedTestRepair(ctx)
	if err != nil {
		return nil, err
	}
	if repair.State == "checking" {
		return repair.progress(), nil
	}
	if c.serverCtx.Err() != nil || c.repositoryWork != nil ||
		(repair.State != "working" && repair.State != "ready_for_approval" && repair.State != "interrupted") {
		return nil, genhighbay.MakeConflict(errors.New("the repair cannot start a check now"))
	}
	commit, changes, err := c.checkedRepairCandidate(ctx, repair)
	if err != nil {
		return nil, err
	}
	if repair.State == "ready_for_approval" && repair.Candidate.Commit == commit {
		diff, _, err := c.openTestRepairDiff(repair)
		if err == nil {
			return repair.progress(), diff.Close()
		}
	}
	repair = repair.withCandidateCheck(commit, changes)
	if err := c.cards.saveTestRepair(repair); err != nil {
		return nil, err
	}
	c.startRepositoryWork(ctx, string(repair.ID), func(work context.Context) { c.verifyTestRepair(work, repair) })
	return repair.progress(), nil
}

// admitTestRepair derives the repair reason on the exact selected commit.
// The caller holds the exclusive workspace lock through task admission.
func (c *ControlPlane) admitTestRepair(
	ctx context.Context, commit genhighbay.RepositoryCommit,
) (testRepairRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, found, err := c.cards.loadTestRepair()
	if err != nil {
		return testRepairRecord{}, err
	}
	if found && current.State != "discarded" && current.State != "merged" {
		if current.Target.Commit != commit {
			return testRepairRecord{}, genhighbay.MakeConflict(errors.New("another repair is active; finish or discard it before starting a new repair"))
		}
		action, err := c.repairWorkerAction(ctx, current)
		if err != nil {
			return testRepairRecord{}, err
		}
		if action == "none" {
			return current, nil
		}
		if current.GenerationUpdate != nil {
			if err := requireProjectGenerationVersion(c.highbayVersion, "prepare the project update again"); err != nil {
				return testRepairRecord{}, err
			}
		}
		// A repeat Start when the worker stopped resumes the same credential,
		// branch and working copy, preserving any candidate already checked.
		current.State, current.Message = "preparing", ""
		if err := c.cards.saveTestRepair(current); err != nil {
			return testRepairRecord{}, err
		}
		c.startRepositoryWork(ctx, string(current.ID), func(work context.Context) { c.prepareTestRepair(work, current) })
		return current, nil
	}
	if c.repositoryWork != nil {
		return testRepairRecord{}, genhighbay.MakeConflict(errors.New("wait for the active isolated repository operation"))
	}
	// Resolve the committed graph without holding the card lock. The workspace
	// lock prevents another admission or approval while these inputs are read.
	c.mu.Unlock()
	insp, target, err := c.inspectAdoption(ctx)
	var floor *genhighbay.DependencyFloorBlock
	var generation *genhighbay.GenerationUpdateCause
	var floorErr error
	if err == nil && insp.Class.IsGoa() && insp.ScanComplete && target.Commit == commit && commit != "" {
		floor, floorErr = c.committedModuleFloors(ctx, insp.GitRoot, insp.ModulePrefix, string(commit))
		if floorErr == nil {
			generation, floorErr = committedGenerationUpdate(ctx, insp.GitRoot, insp.ModulePrefix, string(commit))
		}
	}
	c.mu.Lock()
	if err != nil {
		return testRepairRecord{}, err
	}
	if err := validateAdoptionCommit(insp, target, commit); err != nil {
		return testRepairRecord{}, err
	}
	if floor != nil && floorErr != nil {
		return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New("Highbay could not read the committed generation records"))
	}
	var baseline *genhighbay.BaselineCheck
	if generation != nil {
		if err := requireProjectGenerationVersion(c.highbayVersion, "prepare the project update again"); err != nil {
			return testRepairRecord{}, err
		}
	} else if floor == nil {
		if err := c.requirePendingAdoption(); err != nil {
			return testRepairRecord{}, err
		}
		saved, err := c.cards.loadAdoption()
		if err != nil {
			return testRepairRecord{}, err
		}
		if saved.Baseline == nil || saved.Baseline.State != "tests_failed" || saved.BaselineTarget != target {
			if floorErr != nil {
				return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New("Highbay could not resolve the committed design dependencies"))
			}
			return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New("run the current commit's baseline tests before starting a test repair"))
		}
		baseline = saved.Baseline
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return testRepairRecord{}, err
	}
	ref, err := existingStarterBranch(ctx, insp.GitRoot)
	if err != nil {
		return testRepairRecord{}, genhighbay.MakeUnprocessable(err)
	}
	repair := testRepairRecord{
		ID: genhighbay.TestRepairID(newOperationID()), Repo: insp.GitRoot, Prefix: insp.ModulePrefix,
		Target: target, TargetRef: ref, Baseline: baseline, DependencyFloor: floor,
		GenerationUpdate: generation, State: "preparing",
	}
	if err := c.cards.saveTestRepair(repair); err != nil {
		return testRepairRecord{}, err
	}
	c.startRepositoryWork(ctx, string(repair.ID), func(work context.Context) { c.prepareTestRepair(work, repair) })
	return repair, nil
}

// startRepositoryWork transfers preparation or checking to the project
// lifetime. The caller holds the card lock and admits work before Close waits.
func (c *ControlPlane) startRepositoryWork(ctx context.Context, id string, run func(context.Context)) {
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(c.serverCtx, cancel)
	task := &repositoryWorkTask{id: id, cancel: cancel, done: make(chan struct{})}
	c.repositoryWork = task
	c.work.start(checkWork, func() {
		defer func() {
			stop()
			cancel()
			c.mu.Lock()
			c.repositoryWork = nil
			c.mu.Unlock()
			close(task.done)
		}()
		run(work)
	})
}

// repositoryTask returns only the work an operation may wait for or cancel.
// The caller holds the card lock.
func (c *ControlPlane) repositoryTask(id string) *repositoryWorkTask {
	if c.repositoryWork == nil || c.repositoryWork.id != id {
		return nil
	}
	return c.repositoryWork
}

// repositoryWorkerAction allows an idle server to resume a stopped worker,
// retry a failed setup, or finish accepting work interrupted by shutdown.
// The caller holds the card lock and separately checks the intended checkout.
func (c *ControlPlane) repositoryWorkerAction(
	kind CallerKind, handle, state string,
) genhighbay.RepairWorkerAction {
	if c.repositoryWork != nil || c.serverCtx.Err() != nil {
		return "none"
	}
	switch state {
	case "setup_failed":
		return "retry"
	case "preparing", "interrupted":
		return "resume"
	case "working":
		if c.team.Service.RepositoryWorkerNeedsResume(kind, handle) {
			return "resume"
		}
	}
	return "none"
}

// prepareTestRepair sets up this job's exact copy and registers its dedicated
// worker. A partially started or failed launch is recoverable on Repeat Start.
func (c *ControlPlane) prepareTestRepair(ctx context.Context, repair testRepairRecord) {
	if repair.automatedGeneration() {
		c.prepareGenerationRepair(ctx, repair)
		return
	}
	work, cancel := context.WithTimeout(ctx, mergeWriteTimeout)
	defer cancel()
	var err error
	if repair.GenerationUpdate != nil {
		err = requireProjectGenerationVersion(c.highbayVersion, "prepare the project update again")
	}
	if err == nil {
		err = repair.checkout(c.cards.dir).create(work, string(repair.Target.Commit))
	}
	if err == nil {
		folder := filepath.Join(repair.worktree(c.cards.dir), filepath.FromSlash(repair.Prefix))
		err = c.team.Service.StartTestRepairWorker(work, repair.workerHandle(), folder, repair.reason().Kind())
	}
	if ctx.Err() != nil {
		// Shutdown keeps the accepted preparation for the next server.
		// Discard owns its own saved state after canceling this task.
		return
	}
	c.updateTestRepair(repair.ID, "preparing", func(current *testRepairRecord) {
		current.State = "working"
		if err != nil {
			current.State, current.Message = "setup_failed", "Highbay could not prepare the repair worker. Start the same repair again to retry."
		}
	})
	if err != nil {
		otel.Handle(err)
	}
}

// updateTestRepair records an asynchronous result only while its exact attempt
// is still at the operation that started it.
func (c *ControlPlane) updateTestRepair(
	id genhighbay.TestRepairID, state genhighbay.TestRepairState, apply func(*testRepairRecord),
) {
	c.mu.Lock()
	defer c.mu.Unlock()
	repair, found, err := c.cards.loadTestRepair()
	if err != nil {
		otel.Handle(err)
		return
	}
	if !found || repair.ID != id || repair.State != state {
		return
	}
	apply(&repair)
	if err := c.cards.saveTestRepair(repair); err != nil {
		otel.Handle(err)
	}
}

// ownedTestRepair authorizes the single job bound to this repair credential.
// The caller holds the card lock through the accompanying operation.
func (c *ControlPlane) ownedTestRepair(ctx context.Context) (testRepairRecord, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerTestRepair || principal.ID != c.team.Owner {
		return testRepairRecord{}, missingRepairAssignment()
	}
	repair, found, err := c.cards.loadTestRepair()
	if err != nil {
		return testRepairRecord{}, err
	}
	if !found || repair.workerHandle() != principal.CallerID || repair.State == "discarding" ||
		repair.State == "discarded" || repair.State == "merging" || repair.State == "merged" {
		return testRepairRecord{}, missingRepairAssignment()
	}
	return repair, nil
}

// missingRepairAssignment conceals other repairs from a stale credential.
func missingRepairAssignment() error {
	return genhighbay.MakeNotFound(errors.New("this worker has no active test repair"))
}

// authorizeRepairOutput admits only the stored baseline or this job's check outputs.
func (c *ControlPlane) authorizeRepairOutput(ctx context.Context, opID string) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	repair, err := c.ownedTestRepair(ctx)
	if err != nil {
		return err
	}
	if repair.Baseline != nil && opID == repair.Baseline.OpID ||
		repair.Candidate != nil && (opID == repair.Candidate.CandidateCheck.OpID ||
			repair.Candidate.OriginalTestProof != nil && opID == repair.Candidate.OriginalTestProof.OpID) {
		return nil
	}
	return genhighbay.MakeNotFound(errors.New("this repair has no check with the requested operation ID"))
}

// testRepairResult projects durable evidence and rechecks the branch that an
// owner could approve onto. The caller holds the workspace lock.
func (c *ControlPlane) testRepairResult(ctx context.Context, repair testRepairRecord) *genhighbay.TestRepair {
	result := &genhighbay.TestRepair{
		RepairID: repair.ID, BaseCommit: repair.Target.Commit,
		TargetBranch: strings.TrimPrefix(repair.TargetRef, "refs/heads/"),
		State:        repair.State, Candidate: repair.Candidate,
		Reason: repair.reason(),
	}
	if repair.Message != "" {
		result.Message = &repair.Message
	}
	c.mu.RLock()
	approvalErr := c.requireRepairApproval(ctx, repair)
	workerAction, workerErr := c.repairWorkerAction(ctx, repair)
	c.mu.RUnlock()
	result.WorkerAction = workerAction
	if workerErr != nil && result.Message == nil {
		result.Message = new(workerErr.Error())
	}
	if approvalErr != nil {
		result.Approval.SetUnavailable(&genhighbay.RepairApprovalUnavailable{Reason: approvalErr.Error()})
	} else {
		result.Approval.SetAvailable(&genhighbay.RepairApprovalAvailable{})
	}
	return result
}

// readTestRepairOverview makes the saved repair and current approval gate part
// of the same workspace version that the browser waits on.
func (c *ControlPlane) readTestRepairOverview(ctx context.Context) (*genhighbay.TestRepair, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.RLock()
	repair, found, err := c.cards.loadTestRepair()
	c.mu.RUnlock()
	if err != nil || !found {
		return nil, err
	}
	return c.testRepairResult(ctx, repair), nil
}

// repairWorkerAction is shared by Discover and repeat Start. The caller holds
// the workspace and card locks through the read or admission.
func (c *ControlPlane) repairWorkerAction(
	ctx context.Context, repair testRepairRecord,
) (genhighbay.RepairWorkerAction, error) {
	action := c.repositoryWorkerAction(CallerTestRepair, repair.workerHandle(), string(repair.State))
	if repair.automatedGeneration() && repair.State == "working" && c.repositoryWork == nil && c.serverCtx.Err() == nil {
		action = "retry"
	}
	if action == "none" {
		return "none", nil
	}
	if c.activeWorkspaceDir != repair.Target.Directory ||
		c.boundWorkspaceDev != repair.Target.Device || c.boundWorkspaceIno != repair.Target.Inode {
		return "none", genhighbay.MakeConflict(errors.New("the selected workspace changed since this repair started"))
	}
	if err := c.requireCurrentAdoption(ctx, repair.Target); err != nil {
		return "none", err
	}
	ref, err := existingStarterBranch(ctx, repair.Repo)
	if err != nil || ref != repair.TargetRef {
		return "none", genhighbay.MakeConflict(errors.New("check out the branch where this repair started before resuming"))
	}
	return action, nil
}

// progress gives the worker status and check IDs without the owner's full diff.
func (repair testRepairRecord) progress() *genhighbay.TestRepairProgress {
	progress := &genhighbay.TestRepairProgress{State: repair.State}
	if repair.Candidate != nil {
		progress.CandidateCommit = &repair.Candidate.Commit
		progress.CandidateCheck = repairCheckStatus(repair.Candidate.CandidateCheck)
		progress.OriginalTestProof = repairCheckStatus(repair.Candidate.OriginalTestProof)
	}
	return progress
}

// repairCheckStatus retains the status and output identity the worker can read.
func repairCheckStatus(check *genhighbay.RepairCheck) *genhighbay.RepairCheckStatus {
	if check == nil {
		return nil
	}
	return &genhighbay.RepairCheckStatus{OpID: check.OpID, State: check.State, Message: check.Message}
}
