// This file applies or discards an exact verified cleanup.
package controlplane

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// ApproveLegacyCleanup records the owner's exact candidate before changing Git.
func (c *ControlPlane) ApproveLegacyCleanup(
	ctx context.Context, p *genhighbay.ApproveLegacyCleanupPayload,
) (*genhighbay.LegacyCleanup, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.Lock()
	start, resuming, err := c.admitLegacyCleanupApproval(ctx, p)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if start.binding.Cleanup.State != "merged" {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), mergeWriteTimeout)
		defer cancel()
		if err := c.applyLegacyCleanup(work, &start, resuming); err != nil {
			return nil, c.settleLegacyMergeError(work, start, err)
		}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.legacyCleanupResult(ctx, start), nil
}

// DiscardLegacyCleanup stops the exact attempt and keeps its private checkout.
// A running accepted Story still owns its checkout inputs.
func (c *ControlPlane) DiscardLegacyCleanup(
	ctx context.Context, p *genhighbay.DiscardLegacyCleanupPayload,
) (*genhighbay.LegacyCleanup, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.Lock()
	start, task, err := c.admitLegacyCleanupDiscard(p.CleanupID, p.ReopenedFrom)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if start.binding.Cleanup.State != "discarded" {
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
		if err := c.finishLegacyCleanupDiscard(work, &start); err != nil {
			return nil, err
		}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.legacyCleanupResult(ctx, start), nil
}

// GetLegacyCleanupDiff reads one bounded page with its cleanup, commit, and
// check fixed until the read completes.
func (c *ControlPlane) GetLegacyCleanupDiff(
	ctx context.Context, p *genhighbay.GetLegacyCleanupDiffPayload,
) (*genhighbay.RepairDiffPage, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	start, err := c.legacyCleanupByID(p.CleanupID)
	if err != nil {
		return nil, err
	}
	cleanup := start.binding.Cleanup
	opID := cleanup.diffOperation()
	if opID == "" {
		return nil, genhighbay.MakeNotFound(errors.New("this cleanup has no commit to show"))
	}
	candidate := cleanup.Candidate
	key := string(cleanup.ID) + "-" + string(candidate.Commit)
	return c.readRepositoryDiff(opID, key, start.binding.Prefix, candidate.Commit, p.Cursor)
}

// legacyCleanupByID selects the owner's exact saved attempt under the card lock.
func (c *ControlPlane) legacyCleanupByID(id genhighbay.LegacyCleanupID) (migrationAuthorization, error) {
	return c.findLegacyCleanup(func(cleanup legacyCleanupRecord) bool { return cleanup.ID == id })
}

// legacyCleanupResult joins observed proof with the same approval predicate
// the owner action uses. The caller holds the workspace and card locks.
func (c *ControlPlane) legacyCleanupResult(ctx context.Context, start migrationAuthorization) *genhighbay.LegacyCleanup {
	cleanup := start.binding.Cleanup
	state, candidate := c.legacyCleanupProof(start)
	result := &genhighbay.LegacyCleanup{
		CleanupID: cleanup.ID, BaseCommit: cleanup.Base, State: genhighbay.LegacyCleanupState(state), Candidate: candidate,
		WorkerAction: "none", DiffAvailable: c.repositoryDiffAvailable(cleanup.diffOperation()),
		ReopenedFrom: c.reopenedFrom(string(cleanup.ID)),
	}
	if action := c.repositoryWorkerAction(CallerLegacyCleanup, cleanup.workerHandle(), state); action != "none" &&
		c.requireMigrationCheckout(ctx, *start.binding, cleanup.Base) == nil {
		result.WorkerAction = action
	}
	// A merged cleanup has no failure left to explain, so its message is
	// only what the cleanup after the merge kept.
	message := cleanup.Message
	switch state {
	case "ready_for_approval":
		message = ""
		if candidate != nil {
			message = cleanup.ApplyRefusal.forCheck(candidate.ModuleCheck.OpID)
		}
	case "merged":
		message = cleanup.KeptNotice
	}
	if message != "" {
		result.Message = &message
	}
	approvalErr := c.requireLegacyCleanupApproval(ctx, start, state, candidate)
	if approvalErr == nil && !result.DiffAvailable {
		approvalErr = errRepositoryDiffMissing
	}
	if approvalErr != nil {
		result.Approval.SetUnavailable(&genhighbay.RepairApprovalUnavailable{Reason: approvalErr.Error()})
	} else {
		result.Approval.SetAvailable(&genhighbay.RepairApprovalAvailable{})
	}
	return result
}

// requireLegacyCleanupApproval rechecks the branch and both passes against the
// currently reviewable commit. The Story must be the same one that verified
// the migration, with only the candidate and scratch directory replaced.
func (c *ControlPlane) requireLegacyCleanupApproval(
	ctx context.Context, start migrationAuthorization, state string, candidate *genhighbay.LegacyCleanupCandidate,
) error {
	if c.repositoryWork != nil || state != "ready_for_approval" || candidate == nil ||
		candidate.ModuleCheck.State != "passed" || candidate.StoryState != "passed" {
		return genhighbay.MakeUnprocessable(errors.New("the cleanup needs passing Go module tests and migration Story verification"))
	}
	migration := *start.binding
	cleanup := *migration.Cleanup
	if pending, err := c.discardPending(string(cleanup.ID)); err != nil {
		return err
	} else if pending {
		return genhighbay.MakeConflict(errors.New("The cleanup is being discarded."))
	}
	if c.serverCtx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	if err := c.requireCleanCleanupBase(ctx, migration); err != nil {
		return err
	}
	checkout := cleanup.checkout(c.cards.dir, migration)
	if err := c.verifyReopenedRepairCopy(string(cleanup.ID), checkout); err != nil {
		return err
	}
	tip, err := checkout.checkedCommit(ctx, string(cleanup.Base))
	if err != nil {
		return err
	}
	if tip != candidate.Commit {
		return genhighbay.MakeConflict(errors.New("the cleanup changed; check its new commit before approving"))
	}
	_, original, err := c.migrationLanding(start)
	if err != nil {
		return err
	}
	replay, _, err := verifyrun.Read(c.runsDir, *candidate.StoryRunID)
	if err != nil {
		return err
	}
	expected := original.Plan
	expected.CandidateCommit = string(candidate.Commit)
	expected.WorkDir = filepath.Join(c.runsDir, replay.RunID, "work")
	if original.RunID != replay.ReplaysRunID || original.ChangeID != replay.ChangeID || !reflect.DeepEqual(expected, replay.Plan) ||
		!reflect.DeepEqual(original.StoryContext, replay.StoryContext) {
		return genhighbay.MakeConflict(errors.New("the cleanup did not run the accepted migration Story and test suite"))
	}
	return migration.requireReviewedDeletions(ctx)
}

// requireReviewedDeletions refuses a saved cleanup that omitted or changed
// any deletion. A different Git display order does not change the review.
func (migration repositoryMigration) requireReviewedDeletions(ctx context.Context) error {
	cleanup := migration.Cleanup
	candidate := cleanup.Candidate
	if len(candidate.RetiredFiles) == 0 {
		return genhighbay.MakeUnprocessable(errors.New("the cleanup commit lists no changed files; discard it and start again"))
	}
	retired, err := migration.retiredFiles(ctx, cleanup.Base, candidate.Commit)
	if err != nil {
		return reviewedCommitError(err)
	}
	slices.Sort(retired)
	if !slices.Equal(retired, slices.Sorted(slices.Values(candidate.RetiredFiles))) {
		return genhighbay.MakeUnprocessable(errors.New(
			"the saved cleanup file list does not match the checked commit; discard it and start again"))
	}
	return nil
}

// admitLegacyCleanupApproval stores the owner's decision under the card lock.
// It reports whether the decision was already pending when this request arrived.
func (c *ControlPlane) admitLegacyCleanupApproval(
	ctx context.Context, p *genhighbay.ApproveLegacyCleanupPayload,
) (migrationAuthorization, bool, error) {
	start, err := c.legacyCleanupByID(p.CleanupID)
	if err != nil {
		return migrationAuthorization{}, false, err
	}
	cleanup := start.binding.Cleanup
	if cleanup.Candidate == nil || cleanup.Candidate.Commit != p.CandidateCommit ||
		cleanup.Candidate.ModuleCheck == nil || cleanup.Candidate.ModuleCheck.OpID != p.CheckOpID {
		return migrationAuthorization{}, false, genhighbay.MakeConflict(errors.New(changedRepositoryApproval))
	}
	if cleanup.State == "merged" || cleanup.State == "merging" {
		return start, cleanup.State == "merging", nil
	}
	state, candidate := c.legacyCleanupProof(start)
	if err := c.requireLegacyCleanupApproval(ctx, start, state, candidate); err != nil {
		return migrationAuthorization{}, false, err
	}
	if err := c.verifyRepositoryDiff(cleanup.diffOperation()); err != nil {
		return migrationAuthorization{}, false, err
	}
	cleanup.State, cleanup.Message = "merging", ""
	if err := start.save(c.cards); err != nil {
		return migrationAuthorization{}, false, err
	}
	return start, false, nil
}

// applyLegacyCleanup completes the recorded merge or resumes after Git has
// already advanced. It never rewrites another branch or rolls back its work.
func (c *ControlPlane) applyLegacyCleanup(
	ctx context.Context, start *migrationAuthorization, resuming bool,
) error {
	migration := *start.binding
	cleanup := migration.Cleanup
	commit := cleanup.Candidate.Commit
	_, _, head, err := currentProjectCommit(ctx, migration.Target.Directory)
	if err != nil {
		return err
	}
	expected := cleanup.Base
	if head == string(commit) {
		expected = commit
	}
	if err := c.requireMigrationCheckout(ctx, migration, expected); err != nil {
		return err
	}
	if resuming && expected != commit {
		if err := migration.requireReviewedDeletions(ctx); err != nil {
			return err
		}
	}
	if err := c.team.Service.StopLegacyCleanupWorker(ctx, cleanup.workerHandle()); err != nil {
		return err
	}
	if expected != commit {
		if err := c.fastForwardLegacyCleanup(ctx, migration); err != nil {
			return err
		}
	}
	if err := c.requireMigrationCheckout(ctx, migration, commit); err != nil {
		return err
	}
	// The working copy goes before the record says merged, so that save
	// also says what Highbay kept. A restart in between finds the record
	// still merging and repeats the cleanup for the same landed commit.
	notice := c.cleanUpMergedCheckout(ctx, string(cleanup.ID), cleanup.checkout(c.cards.dir, migration), commit)
	cleanup.State, cleanup.Commit, cleanup.Message, cleanup.KeptNotice = "merged", commit, "", notice
	c.mu.Lock()
	err = start.save(c.cards)
	c.mu.Unlock()
	return err
}

// fastForwardLegacyCleanup checks configured Git write behavior before the
// last exact branch comparison and then applies only the verified commit.
func (c *ControlPlane) fastForwardLegacyCleanup(ctx context.Context, migration repositoryMigration) error {
	cleanup := migration.Cleanup
	commit := cleanup.Candidate.Commit
	if err := checkMergeGitSettings(ctx, migration.Repo, []string{string(cleanup.Base), string(commit)}); err != nil {
		return err
	}
	hooks, err := mergeHooksPath(ctx, migration.Repo)
	if err != nil {
		return err
	}
	if err := c.requireCleanCleanupBase(ctx, migration); err != nil {
		return err
	}
	c.mu.RLock()
	err = c.verifyReopenedRepairCopy(string(cleanup.ID), cleanup.checkout(c.cards.dir, migration))
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	_, err = runMergeGit(ctx, migration.Repo, hooks, strings.TrimPrefix(migration.Ref, "refs/heads/"),
		"merge", "--ff-only", "--no-overwrite-ignore", "--no-edit", "--", string(commit))
	return err
}

// requireCleanCleanupBase checks the target at approval and again just before
// a fast-forward. Recovery after Git has advanced only needs the landed tip.
func (c *ControlPlane) requireCleanCleanupBase(
	ctx context.Context, migration repositoryMigration,
) error {
	if err := c.requireMigrationCheckout(ctx, migration, migration.Cleanup.Base); err != nil {
		return err
	}
	if err := checkMergeWorktree(ctx, migration.Repo); err != nil {
		return genhighbay.MakeUnprocessable(err)
	}
	return nil
}

// settleLegacyMergeError restores review when Git confirms the candidate did
// not land, or retains the decision for recovery if the write may have landed.
// The caller receives the same Git-settings refusal the saved review shows.
func (c *ControlPlane) settleLegacyMergeError(
	ctx context.Context, start migrationAuthorization, mergeErr error,
) error {
	migration := start.binding
	refusal, response := refusedRepositoryApply(mergeErr, migration.Cleanup.Candidate.ModuleCheck.OpID)
	tip, err := runGitRead(ctx, migration.Repo, "rev-parse", "--verify", migration.Ref)
	c.updateLegacyCleanup(start, "merging", func(cleanup *legacyCleanupRecord) {
		if err == nil && strings.TrimSpace(string(tip)) != string(cleanup.Candidate.Commit) {
			cleanup.State = "verifying_story"
		}
		cleanup.ApplyRefusal, cleanup.Message = refusal, ""
		if refusal == nil {
			cleanup.Message = mergeErr.Error()
		}
	})
	return response
}

// admitLegacyCleanupDiscard persists the owner's discard before stopping the worker.
func (c *ControlPlane) admitLegacyCleanupDiscard(id genhighbay.LegacyCleanupID, reopenedFrom *string) (migrationAuthorization, *repositoryWorkTask, error) {
	start, err := c.legacyCleanupByID(id)
	if err != nil {
		return migrationAuthorization{}, nil, err
	}
	cleanup := start.binding.Cleanup
	_, candidate := c.legacyCleanupProof(start)
	if cleanup.State == "merging" || cleanup.State == "merged" {
		return migrationAuthorization{}, nil, genhighbay.MakeConflict(errors.New("the cleanup is being applied or has already landed"))
	}
	if candidate != nil && candidate.StoryState == "running" {
		return migrationAuthorization{}, nil, genhighbay.MakeConflict(errors.New("wait for the migration Story check to finish before discarding its checkout"))
	}
	if cleanup.State != "discarded" && cleanup.State != "discarding" {
		pending, err := c.discardPending(string(id))
		if err != nil {
			return migrationAuthorization{}, nil, err
		}
		if !pending {
			if err := c.checkDiscardVersion(string(id), reopenedFrom); err != nil {
				return migrationAuthorization{}, nil, err
			}
			if err := c.beginDiscardedRepair(discardedRepair{
				Cleanup: cleanup, CleanupTarget: start.binding.Target, MigrationID: start.changeID,
				Checkout: cleanup.checkout(c.cards.dir, *start.binding),
			}); err != nil {
				return migrationAuthorization{}, nil, err
			}
		}
		cleanup.State, cleanup.Message = "discarding", ""
		if err := start.save(c.cards); err != nil {
			return migrationAuthorization{}, nil, err
		}
	}
	return start, c.repositoryTask(string(cleanup.ID)), nil
}

// finishLegacyCleanupDiscard stops the worker and publishes its retained copy.
func (c *ControlPlane) finishLegacyCleanupDiscard(ctx context.Context, start *migrationAuthorization) error {
	migration := *start.binding
	cleanup := migration.Cleanup
	if err := c.team.Service.StopLegacyCleanupWorker(ctx, cleanup.workerHandle()); err != nil {
		return err
	}
	message, err := c.keepDiscardedRepair(ctx, discardedRepair{
		Cleanup: cleanup, CleanupTarget: migration.Target, MigrationID: start.changeID,
		Checkout: cleanup.checkout(c.cards.dir, migration),
	}, migration.Target)
	if err != nil {
		return err
	}
	cleanup.State, cleanup.Message = "discarded", message
	c.mu.Lock()
	defer c.mu.Unlock()
	return start.save(c.cards)
}
