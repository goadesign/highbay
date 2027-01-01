// This file owns review, application, and discard of an exact repair candidate.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"go.opentelemetry.io/otel"
)

// changedRepositoryApproval tells the owner how to inspect a replacement
// repair, dependency update, or cleanup before retrying approval.
const changedRepositoryApproval = "The version you reviewed changed. Choose Review files before approving."

// ApproveTestRepair applies only the checked candidate the owner inspected.
// A saved merging record lets restart distinguish before and after Git changed.
func (c *ControlPlane) ApproveTestRepair(
	ctx context.Context, p *genhighbay.ApproveTestRepairPayload,
) (*genhighbay.TestRepair, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	repair, resuming, err := c.admitRepairApproval(ctx, p)
	if err != nil {
		return nil, err
	}
	if repair.State == "merged" {
		return c.testRepairResult(ctx, repair), nil
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), mergeWriteTimeout)
	defer cancel()
	merged, err := c.applyTestRepair(work, repair, resuming)
	if err != nil {
		return nil, c.settleRepairMergeError(work, repair, err)
	}
	return c.testRepairResult(work, merged), nil
}

// DiscardTestRepair stops the named repair and retains its private copy and branch.
func (c *ControlPlane) DiscardTestRepair(
	ctx context.Context, p *genhighbay.DiscardTestRepairPayload,
) (*genhighbay.TestRepair, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	repair, task, err := c.admitRepairDiscard(p.RepairID, p.ReopenedFrom)
	if err != nil {
		return nil, err
	}
	if repair.State == "discarded" {
		return c.testRepairResult(ctx, repair), nil
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), mergeWriteTimeout)
	defer cancel()
	if task != nil {
		task.cancel()
		select {
		case <-task.done:
		case <-work.Done():
			return nil, work.Err()
		}
	}
	discarded, err := c.finishRepairDiscard(work, repair)
	if err != nil {
		return nil, err
	}
	return c.testRepairResult(work, discarded), nil
}

// GetTestRepairDiff reads one bounded page with its repair, commit, and check
// fixed until the read completes.
func (c *ControlPlane) GetTestRepairDiff(
	ctx context.Context, p *genhighbay.GetTestRepairDiffPayload,
) (*genhighbay.RepairDiffPage, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	repair, found, err := c.cards.loadTestRepair()
	if err != nil {
		return nil, err
	}
	opID := repair.diffOperation()
	if !found || repair.ID != p.RepairID || opID == "" {
		return nil, genhighbay.MakeNotFound(errors.New("this repair has no fix to show"))
	}
	commit := repair.Candidate.Commit
	key := string(repair.ID) + "-" + string(commit)
	return c.readRepositoryDiff(opID, key, repair.Prefix, commit, p.Cursor)
}

// readRepositoryDiff binds the offset to the check that captured the artifact.
// prefix is the saved module folder, "" for the repository root. The page
// returns it as Git names it, so the owner's view matches the diff's
// repository paths to the review's module-relative files exactly.
func (c *ControlPlane) readRepositoryDiff(
	opID, key, prefix string, commit genhighbay.RepositoryCommit, cursor *string,
) (*genhighbay.RepairDiffPage, error) {
	key += "-" + opID + "-"
	var selectedKey string
	var offset int64
	if cursor != nil {
		var err error
		selectedKey, offset, err = decodeCursor(*cursor)
		if err != nil || !strings.HasPrefix(selectedKey, key) {
			return nil, genhighbay.MakeUnprocessable(errors.New("Reopen the diff. This page is invalid or belongs to an earlier commit or check."))
		}
	}
	diff, err := c.openRepositoryDiff(opID)
	if err != nil {
		return nil, err
	}
	defer diff.file.Close()
	key += diff.revision
	moduleDirectory := prefix
	if moduleDirectory == "" {
		moduleDirectory = "."
	}
	if cursor != nil {
		if selectedKey != key {
			return nil, genhighbay.MakeUnprocessable(errors.New("Reopen the diff. This page belongs to a replaced copy of the diff."))
		}
	} else if err := diff.verify(); err != nil {
		return nil, err
	}
	if offset > diff.size {
		return nil, genhighbay.MakeUnprocessable(errors.New("this page is past the end of the diff"))
	}
	end := offset + min(int64(maxCheckMessageBytes), diff.size-offset)
	raw := make([]byte, end-offset)
	if _, err := diff.file.ReadAt(raw, repositoryDiffHeaderSize+offset); err != nil {
		return nil, fmt.Errorf("read the saved repair diff: %w", err)
	}
	body, consumed := outputText(raw, end == diff.size, maxCheckMessageBytes)
	result := &genhighbay.RepairDiffPage{
		CandidateCommit: commit, CheckOpID: opID, ModuleDirectory: moduleDirectory,
		Text: body,
	}
	if next := offset + int64(consumed); next < diff.size {
		result.NextCursor = new(encodeCursor(key, next))
	}
	return result, nil
}

// requireRepairApproval is shared by the owner action and its approval gate.
// The caller holds the workspace and card locks while checking the exact checkout.
func (c *ControlPlane) requireRepairApproval(ctx context.Context, repair testRepairRecord) error {
	if repair.State != "ready_for_approval" || repair.Candidate == nil ||
		repair.Candidate.CandidateCheck.State != "passed" || !originalRepairProofComplete(repair.Candidate.OriginalTestProof) {
		return genhighbay.MakeUnprocessable(errors.New("the repair needs passing tests on the fix and a complete original test proof before approval"))
	}
	if repair.DependencyFloor != nil &&
		(repair.Candidate.DesignCheck == nil || repair.Candidate.DesignCheck.State != "passed") {
		return genhighbay.MakeUnprocessable(errors.New("the project update needs a passing design check before approval"))
	}
	if c.serverCtx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	if c.activeAdoptionBaseline != "" || c.repositoryWork != nil {
		return genhighbay.MakeConflict(errors.New("wait for the active check to finish before approving this repair"))
	}
	if err := c.requireRepairProjectTip(ctx, repair, repair.Target.Commit); err != nil {
		return err
	}
	checkout := repair.checkout(c.cards.dir)
	if err := c.verifyReopenedRepairCopy(string(repair.ID), checkout); err != nil {
		return err
	}
	if err := checkout.inspect(ctx); err != nil {
		return genhighbay.MakeConflict(err)
	}
	worktree := repair.worktree(c.cards.dir)
	_, _, tip, err := currentProjectCommit(ctx, worktree)
	if err != nil {
		return err
	}
	if tip != string(repair.Candidate.Commit) {
		return genhighbay.MakeConflict(errors.New("the repair branch has a newer commit; check that commit before approving"))
	}
	if err := requireCleanRepairWorktree(ctx, worktree); err != nil {
		return err
	}
	return repair.requireReviewedChanges(ctx)
}

// requireReviewedChanges checks the immutable commit against the review.
// Git can omit submodule references when a project asks to ignore them.
func (repair testRepairRecord) requireReviewedChanges(ctx context.Context) error {
	saved := repair.Candidate.ChangedFiles
	if len(saved) == 0 {
		return genhighbay.MakeUnprocessable(errors.New("the fix lists no changed files; discard it and start again"))
	}
	unreadable := 0
	for _, change := range saved {
		if change == nil {
			unreadable++
		}
	}
	if unreadable != 0 {
		return genhighbay.MakeUnprocessable(fmt.Errorf(
			"the saved repair cannot read %d of the %d changed files it lists; discard it and start again",
			unreadable, len(saved)))
	}
	actual, err := isolatedCommitChanges(ctx, repair.Repo, repair.Prefix, repair.Target.Commit, repair.Candidate.Commit)
	if err != nil {
		return reviewedCommitError(err)
	}
	remaining := make(map[string]genhighbay.RepairFileChange, len(actual))
	for _, change := range actual {
		remaining[change.Path] = *change
	}
	for _, change := range saved {
		if expected, found := remaining[change.Path]; !found || expected != *change {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"the saved repair entry for %q does not match the checked commit; discard it and start again", change.Path))
		}
		delete(remaining, change.Path)
	}
	if len(remaining) != 0 {
		return genhighbay.MakeUnprocessable(errors.New(
			"the saved repair file list does not match the checked commit; discard it and start again"))
	}
	return reviewedCommitError(repair.checkChangedAttributes(ctx, repair.Candidate.Commit, actual))
}

// admitRepairApproval stores the owner's decision before any Git write.
// It reports whether the decision was already pending when this request arrived.
func (c *ControlPlane) admitRepairApproval(
	ctx context.Context, p *genhighbay.ApproveTestRepairPayload,
) (testRepairRecord, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	repair, found, err := c.loadTestRepairDiscardState()
	if err != nil {
		return testRepairRecord{}, false, err
	}
	if !found || repair.ID != p.RepairID {
		return testRepairRecord{}, false, genhighbay.MakeNotFound(errors.New("there is no saved repair with that ID"))
	}
	if repair.Candidate == nil || repair.Candidate.Commit != p.CandidateCommit ||
		repair.Candidate.CandidateCheck == nil || repair.Candidate.CandidateCheck.OpID != p.CheckOpID {
		return testRepairRecord{}, false, genhighbay.MakeConflict(errors.New(changedRepositoryApproval))
	}
	if repair.State == "merged" || repair.State == "merging" {
		return repair, repair.State == "merging", nil
	}
	if err := c.requireRepairApproval(ctx, repair); err != nil {
		return testRepairRecord{}, false, err
	}
	if err := c.verifyRepositoryDiff(repair.diffOperation()); err != nil {
		return testRepairRecord{}, false, err
	}
	repair.State, repair.Message = "merging", ""
	if err := c.cards.saveTestRepair(repair); err != nil {
		return testRepairRecord{}, false, err
	}
	return repair, false, nil
}

// applyTestRepair fast-forwards the original branch and seeds the candidate's
// baseline. A restart after the Git write reuses the exact landed commit.
func (c *ControlPlane) applyTestRepair(
	ctx context.Context, repair testRepairRecord, resuming bool,
) (testRepairRecord, error) {
	c.mu.RLock()
	checkRunning := c.activeAdoptionBaseline != ""
	c.mu.RUnlock()
	if checkRunning {
		return testRepairRecord{}, genhighbay.MakeConflict(errors.New("wait for the active baseline check before applying the repair"))
	}
	commit := repair.Candidate.Commit
	_, _, current, err := currentProjectCommit(ctx, repair.Target.Directory)
	if err != nil {
		return testRepairRecord{}, err
	}
	expected := repair.Target.Commit
	if current == string(commit) {
		expected = commit
	}
	if err := c.requireRepairProjectTip(ctx, repair, expected); err != nil {
		return testRepairRecord{}, err
	}
	if resuming && expected != commit {
		if err := repair.requireReviewedChanges(ctx); err != nil {
			return testRepairRecord{}, err
		}
	}
	checkedDependencies := expected != commit && repair.DependencyFloor != nil
	if checkedDependencies {
		probe, cancel := context.WithTimeout(ctx, workspaceGitTimeout)
		block, err := committedModuleFloors(probe, c.evaluator, repair.Repo, repair.Prefix, string(commit))
		cancel()
		if message, stuck := stopUnconfirmed(err, "dependency check"); stuck {
			return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New(message))
		}
		if err != nil {
			return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New("Highbay could not confirm the fix's dependency versions. Try applying the update again."))
		}
		if block != nil {
			return testRepairRecord{}, genhighbay.MakeUnprocessable(errors.New("the fix is below the current dependency requirements. Check a new fix before approving."))
		}
	}
	if expected != commit {
		blocked, err := c.completeCandidateImports(ctx, repair)
		if err != nil {
			return testRepairRecord{}, err
		}
		if blocked != nil {
			return *blocked, nil
		}
	}
	if err := c.team.Service.StopTestRepairWorker(ctx, repair.workerHandle()); err != nil {
		return testRepairRecord{}, err
	}
	if expected != commit {
		if err := c.fastForwardRepair(ctx, repair); err != nil {
			return testRepairRecord{}, err
		}
	}
	if err := c.requireRepairProjectTip(ctx, repair, commit); err != nil {
		return testRepairRecord{}, err
	}
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return testRepairRecord{}, err
	}
	if err := validateAdoptionCommit(insp, target, commit); err != nil {
		return testRepairRecord{}, err
	}
	saved := savedAdoption{
		BaselineTarget: target,
		Baseline: &genhighbay.BaselineCheck{
			OpID: repair.Candidate.CandidateCheck.OpID, Commit: commit, ModulePath: target.Module, State: "passed",
			Message: new("Tests passed in the selected Go module on the repair commit."),
		},
	}
	c.mu.Lock()
	prior, readErr := c.cards.loadAdoption()
	if readErr != nil {
		c.mu.Unlock()
		return testRepairRecord{}, readErr
	}
	saved.Stopped = prior.Stopped
	if checkedDependencies {
		saved.Dependencies = &adoptionDependencies{
			Target: target, Policy: c.moduleFloorPolicy, OpID: repair.Candidate.CandidateCheck.OpID, State: "passed",
		}
	} else {
		saved.Dependencies = c.adoptionDependencyResult(prior, target)
	}
	_, err = c.saveCheckedAdoption(saved)
	c.mu.Unlock()
	if err != nil {
		return testRepairRecord{}, err
	}
	// The working copy goes before the record says merged, so that save
	// also says what Highbay kept. A restart in between finds the record
	// still merging and repeats the cleanup for the same landed commit.
	notice := c.cleanUpMergedCheckout(ctx, string(repair.ID), repair.checkout(c.cards.dir), commit)
	repair.State, repair.Message = "merged", notice
	c.mu.Lock()
	err = c.supersedeDiscardedRepairs(repair)
	if err == nil {
		err = c.cards.saveTestRepair(repair)
	}
	c.mu.Unlock()
	if err != nil {
		return testRepairRecord{}, err
	}
	return repair, nil
}

// completeCandidateImports gives a candidate that an earlier Highbay checked
// without recording service imports the evidence a fresh candidate check
// records. It scans the exact checked commit in the repository before approval
// stops the worker or writes to Git, and publishes the scan in the candidate
// check's own folder, so the adoption after the merge reuses it. A file the
// scan cannot parse returns the repair to its worker with the failure a fresh
// check records, naming the file and the unchanged branch. A branch moved
// during the scan refuses the approval before either result is recorded. A nil
// result lets the approval continue.
func (c *ControlPlane) completeCandidateImports(
	ctx context.Context, repair testRepairRecord,
) (*testRepairRecord, error) {
	check := repair.Candidate.CandidateCheck
	if !opIDPattern.MatchString(check.OpID) || c.checkWorkDir == "" {
		return nil, errors.New("missing candidate check operation")
	}
	dir := filepath.Join(c.checkWorkDir, check.OpID)
	scan, err := readServiceImports(dir)
	if err != nil || !scan.Outcome.needsStaticScan(repair.Target.Class) {
		return nil, err
	}
	scan, err = scanCommittedImports(ctx, dir, repair.Repo, repair.Prefix, string(repair.Candidate.Commit))
	if c.candidateImportsScanned != nil {
		c.candidateImportsScanned()
	}
	unparsable := (*importguard.UnparsableSourceError)(nil)
	if err != nil && !errors.As(err, &unparsable) {
		return nil, err
	}
	// The scan takes time and another actor can move the branch meanwhile.
	// Check it again before recording either result or disturbing the worker.
	if err := c.requireRepairProjectTip(ctx, repair, repair.Target.Commit); err != nil {
		return nil, err
	}
	if unparsable == nil {
		return nil, scan.publish(dir)
	}
	failure := repairSetupFailure(check.OpID, validText([]byte(clipText(incompleteImportReview(err).Error(), 1500))))
	message := fmt.Sprintf("Approval stopped before changing %s, which still points to its starting commit. "+
		"Highbay could not check the service imports in %s. In Project channel, ask Test repair to fix that file "+
		"and check the repair again. If Test repair has stopped, resume it first.",
		strings.TrimPrefix(repair.TargetRef, "refs/heads/"), unparsable.File)
	c.mu.Lock()
	defer c.mu.Unlock()
	current, found, err := c.cards.loadTestRepair()
	if err != nil {
		return nil, err
	}
	if !found || current.ID != repair.ID || current.State != "merging" {
		return nil, genhighbay.MakeConflict(errors.New("the repair changed while its approval was checked; open it again"))
	}
	current.State, current.Message = "working", message
	current.Candidate.CandidateCheck = failure
	if err := c.cards.saveTestRepair(current); err != nil {
		return nil, err
	}
	return &current, nil
}

// settleRepairMergeError restores the approval action when the reviewed commit
// did not land. If it did land or the ref cannot be read, keep the saved decision
// so retry or restart can finish without merging anything else. The caller
// receives the same Git-settings refusal the saved review shows.
func (c *ControlPlane) settleRepairMergeError(
	ctx context.Context, repair testRepairRecord, mergeErr error,
) error {
	refusal, response := refusedRepositoryApply(mergeErr, repair.Candidate.CandidateCheck.OpID)
	tip, err := runGitRead(ctx, repair.Repo, "rev-parse", "--verify", repair.TargetRef)
	c.updateTestRepair(repair.ID, "merging", func(current *testRepairRecord) {
		if err == nil && strings.TrimSpace(string(tip)) != string(repair.Candidate.Commit) {
			current.State = "ready_for_approval"
		}
		current.ApplyRefusal, current.Message = refusal, ""
		if refusal == nil {
			current.Message = mergeErr.Error()
		}
	})
	return response
}

// fastForwardRepair reuses the merge owner's Git protections for the known
// one-parent checked commit and reads the same branch immediately before writing.
func (c *ControlPlane) fastForwardRepair(ctx context.Context, repair testRepairRecord) error {
	repo := repair.Repo
	base, commit := string(repair.Target.Commit), string(repair.Candidate.Commit)
	if err := checkMergeGitSettings(ctx, repo, []string{base, commit}); err != nil {
		return err
	}
	hooks, err := mergeHooksPath(ctx, repo)
	if err != nil {
		return err
	}
	if err := c.requireRepairProjectTip(ctx, repair, repair.Target.Commit); err != nil {
		return err
	}
	c.mu.RLock()
	err = c.verifyReopenedRepairCopy(string(repair.ID), repair.checkout(c.cards.dir))
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	_, err = runMergeGit(ctx, repo, hooks, strings.TrimPrefix(repair.TargetRef, "refs/heads/"),
		"merge", "--ff-only", "--no-overwrite-ignore", "--no-edit", "--", commit)
	return err
}

// requireRepairProjectTip accepts only the saved physical module, checked-out
// ref, and exact expected tip. A moved branch leaves the evidence available.
func (c *ControlPlane) requireRepairProjectTip(
	ctx context.Context, repair testRepairRecord, expected genhighbay.RepositoryCommit,
) error {
	if err := c.requireRepairCheckout(ctx, repair, expected); err != nil {
		return err
	}
	if err := checkMergeWorktree(ctx, repair.Repo); err != nil {
		return genhighbay.MakeUnprocessable(err)
	}
	return nil
}

// requireRepairCheckout verifies the saved module and branch before the owner
// resumes or applies a repair. Applying also needs a clean tree.
func (c *ControlPlane) requireRepairCheckout(
	ctx context.Context, repair testRepairRecord, expected genhighbay.RepositoryCommit,
) error {
	root, err := c.openBoundAdoptionRoot(repair.Target)
	if err != nil {
		return genhighbay.MakeConflict(errors.New("the selected workspace changed since this repair started"))
	}
	repo, prefix, head, err := currentProjectCommit(ctx, repair.Target.Directory)
	if err := errors.Join(err, root.Close()); err != nil {
		return err
	}
	if repo != repair.Repo || strings.TrimSuffix(prefix, "/") != repair.Prefix || head != string(expected) {
		return genhighbay.MakeConflict(fmt.Errorf(
			"the project branch moved since this repair started; the checked repair is still available to inspect. Expected commit %s. Found commit %s.",
			expected, head,
		))
	}
	ref, err := existingStarterBranch(ctx, repo)
	if err != nil {
		return genhighbay.MakeConflict(err)
	}
	if ref != repair.TargetRef {
		return genhighbay.MakeConflict(errors.New("check out the branch where this repair started before continuing"))
	}
	return nil
}

// requireCleanRepairWorktree refuses local files the repair did not review.
func requireCleanRepairWorktree(ctx context.Context, path string) error {
	status, err := readWorktreeStatus(ctx, path)
	if err != nil {
		return err
	}
	if len(status) != 0 {
		return genhighbay.MakeUnprocessable(errors.New("the worktree is dirty; preserve its current files before approving the repair"))
	}
	return nil
}

// admitRepairDiscard marks the user's decision before stopping any worker.
func (c *ControlPlane) admitRepairDiscard(id genhighbay.TestRepairID, reopenedFrom *string) (testRepairRecord, *repositoryWorkTask, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	repair, found, err := c.cards.loadTestRepair()
	if err != nil {
		return testRepairRecord{}, nil, err
	}
	if !found || repair.ID != id {
		return testRepairRecord{}, nil, genhighbay.MakeNotFound(errors.New("there is no saved repair with that ID"))
	}
	switch repair.State {
	case "merged", "merging":
		return testRepairRecord{}, nil, genhighbay.MakeConflict(errors.New("a merged or merging repair cannot be discarded"))
	case "discarded", "discarding":
	default:
		pending, err := c.discardPending(string(id))
		if err != nil {
			return testRepairRecord{}, nil, err
		}
		if !pending {
			if err := c.checkDiscardVersion(string(id), reopenedFrom); err != nil {
				return testRepairRecord{}, nil, err
			}
			if err := c.beginDiscardedRepair(discardedRepair{Repair: &repair, Checkout: repair.checkout(c.cards.dir)}); err != nil {
				return testRepairRecord{}, nil, err
			}
		}
		repair.State, repair.Message = "discarding", ""
		err = c.cards.saveTestRepair(repair)
		if !savePublished(err) {
			return testRepairRecord{}, nil, err
		}
		if err != nil {
			otel.Handle(err)
		}
	}
	return repair, c.repositoryTask(string(repair.ID)), nil
}

// finishRepairDiscard completes the recorded discard after its check exits.
func (c *ControlPlane) finishRepairDiscard(ctx context.Context, repair testRepairRecord) (testRepairRecord, error) {
	if err := c.team.Service.StopTestRepairWorker(ctx, repair.workerHandle()); err != nil {
		return testRepairRecord{}, err
	}
	message, err := c.keepDiscardedRepair(ctx, discardedRepair{Repair: &repair, Checkout: repair.checkout(c.cards.dir)}, repair.Target)
	if err != nil {
		return testRepairRecord{}, err
	}
	repair.State, repair.Message = "discarded", message
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.cards.saveTestRepair(repair); err != nil {
		return testRepairRecord{}, err
	}
	return repair, nil
}

// originalRepairProofComplete accepts test and build failures as observed
// behavior. A setup error or interruption cannot be approved.
func originalRepairProofComplete(check *genhighbay.RepairCheck) bool {
	return check != nil && (check.State == "passed" || check.State == "failed" || check.State == "build_failed")
}
