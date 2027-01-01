// This file starts an isolated repository repair and admits work from its own credential.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
)

// repositoryWorkTask is the running preparation or verification for one saved attempt.
type repositoryWorkTask struct {
	id     string
	cancel context.CancelFunc
	done   chan struct{}
	// repairCheck reports a running Test Repair operation. The card lock
	// protects which operation this task shows.
	repairCheck *runningRepairCheck
}

// repositoryWorkerLaunchFailure tells the owner which setup step failed without
// exposing coding-agent or terminal diagnostics.
const repositoryWorkerLaunchFailure = "Highbay prepared the isolated checkout but could not start the coding agent. Check the agent setup before retrying."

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
	if c.checkHelper == nil || c.checkWorkDir == "" {
		return nil, genhighbay.MakeNotImplemented(errors.New("the project server has no configured check runner"))
	}
	repair, err := c.admitTestRepair(ctx, p.Commit)
	if err != nil {
		return nil, err
	}
	return c.testRepairResult(ctx, repair), nil
}

// GetTestRepairAssignment reads the repair bound to this credential. While the
// repair is preparing or checking, it waits for that task or the assignment
// wait budget, then reads the latest saved progress. The read never cancels
// the task.
func (c *ControlPlane) GetTestRepairAssignment(ctx context.Context) (*genhighbay.TestRepairAssignment, error) {
	wait, stopWaiting := context.WithTimeout(ctx, cmp.Or(c.assignmentWait, defaultAssignmentWait))
	defer stopWaiting()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.mu.RLock()
		repair, err := c.ownedTestRepair(ctx)
		task := c.repositoryTask(string(repair.ID))
		c.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := c.serverCtx.Err(); err != nil {
			return nil, err
		}
		if wait.Err() != nil || task == nil || (repair.State != "checking" && repair.State != "preparing") {
			return &genhighbay.TestRepairAssignment{
				Folder: filepath.Join(repair.worktree(c.cards.dir), filepath.FromSlash(repair.Prefix)),
				Branch: repair.branch(), Reason: repair.reason(), Progress: repair.progress(),
				DesignOutput: repair.DesignOutput,
			}, nil
		}
		select {
		case <-task.done:
		case <-wait.Done():
		case <-c.stopping:
			stopWaiting()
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
	if err := c.requireRepositoryWorkWorkspace(repair.Target, "repair"); err != nil {
		return nil, err
	}
	commit, changes, err := c.checkedRepairCandidate(ctx, repair)
	if err != nil {
		return nil, err
	}
	if repair.State == "ready_for_approval" && repair.Candidate.Commit == commit &&
		c.repositoryDiffAvailable(repair.diffOperation()) {
		return repair.progress(), nil
	}
	// A new check waits for every repository check, as a new repair does,
	// including one whose Go commands may still run until the owner confirms.
	if c.activeAdoptionBaseline != "" {
		return nil, genhighbay.MakeConflict(errors.New(
			"another repository check is running or waits for the project owner; check this repair again after it finishes"))
	}
	repair = repair.withCandidateCheck(commit, changes)
	err = c.cards.saveTestRepair(repair)
	if !savePublished(err) {
		return nil, err
	}
	if err != nil {
		otel.Handle(err)
	}
	check := newRunningRepairCheck(repair.Candidate.CandidateCheck.OpID)
	task := c.startRepositoryWork(ctx, string(repair.ID), func(work context.Context) {
		c.verifyTestRepair(work, repair, check)
	})
	task.repairCheck = check
	return repair.progress(), nil
}

// admitTestRepair derives the repair reason on the exact selected commit.
// The caller holds the exclusive workspace lock through task admission.
func (c *ControlPlane) admitTestRepair(
	ctx context.Context, commit genhighbay.RepositoryCommit,
) (testRepairRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, found, err := c.loadTestRepairState()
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
		// A repeat Start when the worker stopped resumes the same credential,
		// branch and working copy, preserving any candidate already checked.
		if current.State != "working" && current.State != "preparing" {
			current.Message = ""
		}
		current.State = "preparing"
		if err := c.cards.saveTestRepair(current); err != nil {
			return testRepairRecord{}, err
		}
		c.startRepositoryWork(ctx, string(current.ID), func(work context.Context) { c.prepareTestRepair(work, current) })
		return current, nil
	}
	if c.repositoryWork != nil {
		return testRepairRecord{}, genhighbay.MakeConflict(errors.New("wait for the active isolated repository operation"))
	}
	// A repair may resolve the committed graph, so it waits for every
	// repository check, including one whose Go commands may still run. The
	// exclusive workspace lock keeps a new check from taking the slot until the
	// repair is saved.
	if c.activeAdoptionBaseline != "" {
		return testRepairRecord{}, genhighbay.MakeConflict(errors.New("wait for the repository check shown in Discover before starting a repair"))
	}
	established, err := c.firstUseEnded(ctx)
	if err != nil {
		return testRepairRecord{}, err
	}
	// Read the checkout and its reason without holding the card lock. The
	// workspace lock prevents another admission or approval meanwhile.
	c.mu.Unlock()
	repair, err := c.testRepairReason(ctx, commit, established)
	c.mu.Lock()
	if err != nil {
		return testRepairRecord{}, err
	}
	if err := c.requireCurrentAdoption(ctx, repair.Target); err != nil {
		return testRepairRecord{}, err
	}
	ref, err := existingStarterBranch(ctx, repair.Repo)
	if err != nil {
		return testRepairRecord{}, genhighbay.MakeUnprocessable(err)
	}
	repair.ID, repair.TargetRef, repair.State = genhighbay.TestRepairID(newOperationID()), ref, "preparing"
	if found && current.State == "merged" {
		if err := c.supersedeDiscardedRepairs(current); err != nil {
			return testRepairRecord{}, err
		}
	}
	if err := c.cards.saveTestRepair(repair); err != nil {
		return testRepairRecord{}, err
	}
	c.startRepositoryWork(ctx, string(repair.ID), func(work context.Context) { c.prepareTestRepair(work, repair) })
	return repair, nil
}

// testRepairReason returns the repair that starts on the checkout at commit,
// with its repository, module, target and reason. A checkout Highbay has not
// adopted gets the repair Discover offers, from its saved checks: the
// dependency update the saved dependency check found, which Discover shows
// before any failed baseline, or the tests the saved baseline failed. A
// checkout whose check the owner stopped or needs to retry gets no repair
// or Go command until the owner takes the Discover action. Where Discover
// offers neither, Highbay resolves the committed graph, including when a
// Design stage evaluation found an update. A probe whose Go commands may
// still run refuses the repair. The caller holds the exclusive workspace
// lock, not the card lock.
func (c *ControlPlane) testRepairReason(
	ctx context.Context, commit genhighbay.RepositoryCommit, established bool,
) (testRepairRecord, error) {
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return testRepairRecord{}, err
	}
	if err := validateAdoptionCommit(insp, target, commit); err != nil {
		return testRepairRecord{}, err
	}
	repair := testRepairRecord{Repo: insp.GitRoot, Prefix: insp.ModulePrefix, Target: target}
	refusal := establishedWorkspaceRefusal
	if !established {
		refusal = "run the current commit's baseline tests before starting a test repair"
		reading, err := c.inspectedWorkspaceAdoption(insp, target)
		if err != nil {
			return testRepairRecord{}, err
		}
		if reading.stop != nil {
			return testRepairRecord{}, reading.stop.repairRefusal(reading.adoption.NextAction)
		}
		switch reading.adoption.NextAction {
		case "prepare_dependency_update":
			repair.DependencyFloor = reading.adoption.Repository.DependencyFloorBlock
			return repair, nil
		case "retry_design_dependencies":
			return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New("retry the dependency check in Discover before starting a repair"))
		case "retry_check_cleanup":
			return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New(
				"retry cleanup or run a fresh check in Discover before starting a repair"))
		case "rerun_baseline":
			return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New(
				"run a fresh check in Discover before starting a repair"))
		case "fix_tests":
			repair.Baseline = reading.adoption.Baseline
			return repair, nil
		}
	}
	if !insp.Class.IsGoa() {
		return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New(refusal))
	}
	probe, cancel := context.WithTimeout(ctx, workspaceGitTimeout)
	floor, err := committedModuleFloors(probe, c.evaluator, insp.GitRoot, insp.ModulePrefix, string(commit))
	cancel()
	if message, stuck := stopUnconfirmed(err, "dependency check"); stuck {
		return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New(message))
	}
	if err != nil {
		return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New("Highbay could not resolve the committed design dependencies"))
	}
	if floor == nil {
		return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New(refusal))
	}
	repair.DependencyFloor = floor
	return repair, nil
}

// startRepositoryWork transfers preparation or checking to the project
// lifetime. The caller holds the card lock and admits work before Close waits.
func (c *ControlPlane) startRepositoryWork(ctx context.Context, id string, run func(context.Context)) *repositoryWorkTask {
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
	return task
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
	work, cancel := context.WithTimeout(ctx, mergeWriteTimeout)
	defer cancel()
	message, err := c.prepareRepositoryCheckout(work, string(repair.ID), repair.checkout(c.cards.dir), string(repair.Target.Commit))
	if err == nil {
		message = repositoryWorkerLaunchFailure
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
			current.State, current.Message = "setup_failed", message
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
	repair, found, err := c.loadTestRepairState()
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
		Reason: repair.reason(), DiffAvailable: c.repositoryDiffAvailable(repair.diffOperation()),
	}
	message := repair.Message
	if repair.State == "ready_for_approval" {
		message = repair.ApplyRefusal.forCheck(repair.Candidate.CandidateCheck.OpID)
	}
	if message != "" {
		result.Message = &message
	}
	if candidate := repair.Candidate; candidate != nil && slices.Contains(candidate.ChangedFiles, nil) {
		// An unreadable saved entry has no path to show, and the browser's
		// typed client cannot read one. The approval reason counts them.
		readable := *candidate
		readable.ChangedFiles = slices.DeleteFunc(slices.Clone(candidate.ChangedFiles),
			func(change *genhighbay.RepairFileChange) bool { return change == nil })
		result.Candidate = &readable
	}
	c.mu.RLock()
	approvalErr := c.requireRepairApproval(ctx, repair)
	workerAction, workerErr := c.repairWorkerAction(ctx, repair)
	result.RunningCheck = c.runningRepairProgress(repair)
	result.ReopenedFrom = c.reopenedFrom(string(repair.ID))
	c.mu.RUnlock()
	if approvalErr == nil && !result.DiffAvailable {
		approvalErr = errRepositoryDiffMissing
	}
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
	repair, found, err := c.loadTestRepairState()
	c.mu.RUnlock()
	if err != nil || !found {
		return nil, err
	}
	return c.testRepairResult(ctx, repair), nil
}

// loadTestRepairState gives the owner and worker the same recovery action
// when the saved check has no task, even if startup could not save that state.
// The caller holds the card lock.
func (c *ControlPlane) loadTestRepairState() (testRepairRecord, bool, error) {
	repair, found, err := c.loadTestRepairDiscardState()
	if err == nil && found && repair.State == "checking" && c.repositoryTask(string(repair.ID)) == nil {
		repair.interruptCheck()
	}
	return repair, found, err
}

// loadTestRepairDiscardState projects a pending discard saved before the active
// slot switched phases. It gives recovery and in-flight requests the same state.
func (c *ControlPlane) loadTestRepairDiscardState() (testRepairRecord, bool, error) {
	repair, found, err := c.cards.loadTestRepair()
	if err != nil || !found {
		return repair, found, err
	}
	if repair.State != "discarded" && repair.State != "merged" {
		pending, err := c.discardPending(string(repair.ID))
		if err != nil {
			return testRepairRecord{}, false, err
		}
		if pending {
			repair.State = "discarding"
		}
	}
	return repair, true, nil
}

// repairWorkerAction is shared by Discover and repeat Start. The caller holds
// the workspace and card locks through the read or admission.
func (c *ControlPlane) repairWorkerAction(
	ctx context.Context, repair testRepairRecord,
) (genhighbay.RepairWorkerAction, error) {
	action := c.repositoryWorkerAction(CallerTestRepair, repair.workerHandle(), string(repair.State))
	if action == "none" {
		return "none", nil
	}
	if err := c.requireRepairCheckout(ctx, repair, repair.Target.Commit); err != nil {
		return "none", err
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
