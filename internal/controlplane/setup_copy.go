// This file owns build-setup missing-copy offers, the refusal when Highbay
// cannot inspect a missing copy to offer one, accepted setup holds, and the
// single active-build dependency predicate shared across review, release,
// and restoration.
package controlplane

import (
	"context"
	"errors"
	"fmt"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// setupCopyFailure carries the role and registration of a missing copy
	// through a worker preparation error to the owning target's setup stop.
	setupCopyFailure struct {
		cause error
		slot  int
		copy  setupCopyRecovery
	}

	// setupCopyHeld identifies the existing project hold blocking preparation.
	setupCopyHeld struct {
		id string
	}

	// setupCopyUninspected reports a missing copy whose surviving Git
	// registration Highbay could not inspect, so build setup has no review to
	// offer. The inspection's span keeps the error; Error is the owner's step.
	setupCopyUninspected struct {
		// refusal is MakeCopy's ErrFolderInUse refusal for the empty path.
		refusal error
		// worker names the role the copy belongs to, and folder is the copy's
		// path relative to the project.
		worker, folder string
	}

	// setupCopyOffer identifies a setup failure the project owner can review.
	// It lives with the stopped build and does not reserve the worker's slot.
	setupCopyOffer struct {
		ID       string            `json:"id"`
		TargetID string            `json:"target_id"`
		Slot     int               `json:"slot"`
		Copy     setupCopyRecovery `json:"copy"`
	}

	// setupCopyRecovery identifies the Git registration observed when setup
	// stopped. RegistrationID is present only when that registration already
	// held an ID file; device and inode alone never authorize clearing a review.
	setupCopyRecovery struct {
		Registration   testwriter.WorkingCopyFolder `json:"registration"`
		RegistrationID string                       `json:"registration_id,omitempty"`
		ServiceKey     string                       `json:"service_key,omitempty"`
	}

	// copyUpdateReview is either an existing project-owned hold or an unaccepted
	// setup offer on the current stopped build.
	copyUpdateReview struct {
		workingCopyUpdate
		offered bool
	}

	// slotBuildDependency describes how the project's active build (including
	// any successor target or server-owned Tester check) depends on one slot.
	slotBuildDependency struct {
		// active is true when an open, non-dropped, non-merged build exists.
		active bool
		// buildNumber, attemptID, and targetID identify the active build.
		buildNumber int
		attemptID   string
		targetID    string
		// assigned is true when the active build assigns work to this slot.
		assigned bool
		// expectedBranch is the local branch the active build expects on this slot.
		expectedBranch string
		// retryingSetup is true when a published build stopped in prepare_workers
		// with no pending base generation or successor targets.
		retryingSetup bool
		// stoppedForReview is true when the active build stopped in
		// prepare_workers specifically for the reviewed CopyOffer or CopyHoldID.
		stoppedForReview bool
		// reportNumber and testsState record the open build's Tester report state.
		reportNumber int
		testsState   string
		// testerCheckActive is true when a server-owned Tester check still holds
		// or awaits confirmation on the Tester copy.
		testerCheckActive bool
	}
)

// Error reports the same safety guidance as working copy preparation.
func (failure *setupCopyFailure) Error() string { return failure.cause.Error() }

// Unwrap keeps the Git refusal available to the setup caller.
func (failure *setupCopyFailure) Unwrap() error { return failure.cause }

// Error directs the owner to the same held working copy from a later setup.
func (held *setupCopyHeld) Error() string {
	return "Release the working copy from review before retrying build setup."
}

// Error says why build setup offers no review and how the owner continues.
func (uninspected *setupCopyUninspected) Error() string {
	return fmt.Sprintf("Highbay can't find the %s's working copy at %s, and it couldn't read the registration "+
		"Git still keeps for it, so it can't offer Review working copy. Put the original folder back at %s, "+
		"or fix what this build setup's server trace says Highbay couldn't read, then choose Retry build setup.",
		uninspected.worker, uninspected.folder, uninspected.folder)
}

// Unwrap keeps MakeCopy's refusal available to the setup caller.
func (uninspected *setupCopyUninspected) Unwrap() error { return uninspected.refusal }

// stoppedBuildReason scrubs absolute paths from a build-setup refusal and
// adds the Reference section name when an external working copy holds a
// reserved branch (where the stopped banner has no typed link).
func stoppedBuildReason(failure error) string {
	reason := testwriter.WithoutAbsolutePaths(failure.Error())
	if errors.Is(failure, testwriter.ErrBranchInUse) {
		reason += " See “Freeing a reserved branch held by an external working copy” in Reference."
	}
	return boundedBuildReason(reason)
}

// stoppedBuildSetup records the failed preparation step. Only a missing copy
// with a surviving Git registration saves a reviewable setup offer.
func stoppedBuildSetup(targetID, step string, failure error) buildTargetSetup {
	setup := buildTargetSetup{
		State: "stopped", Step: step,
		Reason: stoppedBuildReason(failure),
	}
	var copyFailure *setupCopyFailure
	if errors.As(failure, &copyFailure) {
		setup.CopyOffer = setupCopyOffer{
			ID: newOperationID(), TargetID: targetID, Slot: copyFailure.slot, Copy: copyFailure.copy,
		}
		setup.Reason = "The working copy is missing, but Git still has its registration. Open Review working copy to inspect staged files or clear the review after returning the original."
	}
	var uninspected *setupCopyUninspected
	if errors.As(failure, &uninspected) {
		setup.Reason = uninspected.Error()
	}
	var held *setupCopyHeld
	if errors.As(failure, &held) {
		setup.CopyHoldID = held.id
	}
	return setup
}

// validateCopyReview permits at most one review reference on stopped worker setup.
func (setup buildTargetSetup) validateCopyReview() error {
	offer := setup.CopyOffer
	if offer == (setupCopyOffer{}) && setup.CopyHoldID == "" {
		return nil
	}
	if setup.State != "stopped" || setup.Step != "prepare_workers" {
		return errors.New("a working copy review requires stopped worker setup")
	}
	if setup.CopyHoldID != "" && !opIDPattern.MatchString(setup.CopyHoldID) {
		return errors.New("build setup has an invalid working copy hold identity")
	}
	if offer != (setupCopyOffer{}) &&
		(setup.CopyHoldID != "" || !opIDPattern.MatchString(offer.ID) ||
			!opIDPattern.MatchString(offer.TargetID) || !offer.Copy.valid(offer.Slot)) {
		return errors.New("build setup has an invalid working copy review")
	}
	return nil
}

// valid verifies the saved registration and the assignment using its slot.
func (recovery setupCopyRecovery) valid(slot int) bool {
	if recovery.Registration.Inode == 0 {
		return false
	}
	if recovery.RegistrationID != "" && !workspaceTokenPattern.MatchString(recovery.RegistrationID) {
		return false
	}
	if slot == testerCopySlot {
		return recovery.ServiceKey == ""
	}
	return slot >= 0 && slot <= testwriter.MaxParallelBuilders && recovery.ServiceKey != ""
}

// forBuild ties the offer to the build that produced it and gives the eventual
// accepted hold the same review identity.
func (offer setupCopyOffer) forBuild(build *buildFile) workingCopyUpdate {
	return workingCopyUpdate{
		ID: offer.ID, Slot: offer.Slot, TargetID: offer.TargetID, Setup: offer.Copy,
		BuildNumber: build.Number, AttemptID: build.AttemptID,
	}
}

// canReleaseDeleted reports whether a missing copy whose folder and Git
// registration are both gone can be released without stranding an active build.
func (dep slotBuildDependency) canReleaseDeleted(slot int) bool {
	if dep.testerCheckActive {
		return false
	}
	if !dep.active || !dep.assigned {
		return true
	}
	if dep.stoppedForReview && (slot != testerCopySlot || dep.reportNumber == 0) {
		return true
	}
	return dep.retryingSetup && (slot != testerCopySlot || dep.reportNumber == 0)
}

// emptySlotBranch selects the reserved branch checked for an empty slot: the
// active build's expected branch when assigned, otherwise the update's recorded branch.
func emptySlotBranch(dep slotBuildDependency, update workingCopyUpdate) string {
	if dep.expectedBranch != "" {
		return dep.expectedBranch
	}
	return update.Advance.Branch
}

// slotBuildDependency computes the single active-build and Tester-check
// dependency predicate for slot and optional reviewID. The caller holds c.mu.
func (c *ControlPlane) slotBuildDependency(
	ctx context.Context, workspace string, state projectBuilds, slot int, reviewID string,
) (slotBuildDependency, error) {
	var dep slotBuildDependency
	if slot == testerCopySlot {
		err := c.checkTesterCopyAvailable(state.TesterCheck)
		if err != nil && !errors.Is(err, errTesterCheckHeld) {
			return slotBuildDependency{}, err
		}
		dep.testerCheckActive = err != nil
	}
	build := state.Current
	if build == nil {
		return dep, nil
	}
	open, _, _, err := c.observeTargetsInProject(ctx, workspace, *build)
	if err != nil {
		return slotBuildDependency{}, err
	}
	if open == nil {
		return dep, nil
	}
	dep.active = true
	dep.buildNumber = build.Number
	dep.attemptID = build.AttemptID
	dep.targetID = open.ID
	dep.retryingSetup = build.TargetSetup.State == "stopped" && build.TargetSetup.Step == "prepare_workers" &&
		build.PendingBaseGen == nil && len(build.PendingTargets) == 0
	if build.TargetSetup.State == "stopped" && build.TargetSetup.Step == "prepare_workers" && reviewID != "" {
		dep.stoppedForReview = build.TargetSetup.CopyOffer.ID == reviewID || build.TargetSetup.CopyHoldID == reviewID
	}
	if slot == testerCopySlot {
		dep.reportNumber = build.ReportNumber
		dep.testsState = build.TestWriter.State
		if build.Roles != buildRolesBuilderOnly && build.TestWriter.State != testsAccepted {
			dep.assigned = true
			dep.expectedBranch = testwriter.TestsRole.Branch(build.Number)
		}
		if build.TargetSetup.CopyOffer.ID != "" && build.TargetSetup.CopyOffer.Slot == slot {
			dep.assigned = true
			dep.expectedBranch = testwriter.TestsRole.Branch(build.Number)
		}
		if id := build.TargetSetup.CopyHoldID; id != "" {
			if hold := state.copyUpdateByID(id); hold != nil && hold.Slot == slot {
				dep.assigned = true
				dep.expectedBranch = testwriter.TestsRole.Branch(build.Number)
			}
		}
		return dep, nil
	}
	// When setup stopped while preparing a new or successor slice on this slot,
	// its saved service key names the exact branch that retry will prepare.
	if build.TargetSetup.State == "stopped" {
		if offer := build.TargetSetup.CopyOffer; offer.ID != "" && offer.Slot == slot && offer.Copy.ServiceKey != "" {
			dep.assigned = true
			dep.expectedBranch = testwriter.SliceBranch(build.Number, offer.Copy.ServiceKey)
			return dep, nil
		}
		if id := build.TargetSetup.CopyHoldID; id != "" {
			if hold := state.copyUpdateByID(id); hold != nil && hold.Slot == slot && hold.Setup.ServiceKey != "" {
				dep.assigned = true
				dep.expectedBranch = testwriter.SliceBranch(build.Number, hold.Setup.ServiceKey)
				return dep, nil
			}
		}
	}
	if dest, assigned := build.builderCopyDestination(slot); assigned {
		dep.assigned = true
		dep.expectedBranch = dest.branch
	}
	return dep, nil
}

// findWorkingCopyReview selects either the exact existing hold or a current
// stopped setup offer. A closed, merged, or dropped build can no longer issue
// offers. The caller holds c.mu.
func (c *ControlPlane) findWorkingCopyReview(
	ctx context.Context, workspace string, state projectBuilds, id string,
) (copyUpdateReview, error) {
	if update := state.copyUpdateByID(id); update != nil {
		return copyUpdateReview{workingCopyUpdate: *update}, nil
	}
	if build := state.Current; build != nil && id != "" && build.TargetSetup.CopyOffer.ID == id {
		open, _, _, err := c.observeTargetsInProject(ctx, workspace, *build)
		if err != nil {
			return copyUpdateReview{}, err
		}
		if open != nil {
			return copyUpdateReview{
				workingCopyUpdate: build.TargetSetup.CopyOffer.forBuild(build), offered: true,
			}, nil
		}
	}
	return copyUpdateReview{}, genhighbay.MakeNotFound(errors.New("This working copy review is no longer open."))
}

// acceptSetupCopyReview turns an unaccepted setup offer into a project-owned
// slot hold before any restoration folder is claimed. If the review is already
// a saved hold, it verifies the hold and dependency are unchanged and returns it.
func (c *ControlPlane) acceptSetupCopyReview(
	ctx context.Context, review copyUpdateReview, dep slotBuildDependency,
) (workingCopyUpdate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return workingCopyUpdate{}, err
	}
	current, err := c.findWorkingCopyReview(ctx, c.activeWorkspaceDir, state, review.ID)
	if err != nil {
		return workingCopyUpdate{}, err
	}
	if current != review {
		return workingCopyUpdate{}, copyReviewChanged()
	}
	currentDep, err := c.slotBuildDependency(ctx, c.activeWorkspaceDir, state, review.Slot, review.ID)
	if err != nil {
		return workingCopyUpdate{}, err
	}
	if currentDep != dep || currentDep.testerCheckActive {
		return workingCopyUpdate{}, copyReviewChanged()
	}
	update := review.workingCopyUpdate
	if !review.offered {
		return update, nil
	}
	if state.copyUpdate(update.Slot) != nil {
		return workingCopyUpdate{}, copyReviewChanged()
	}
	state.CopyUpdates = append(state.CopyUpdates, update)
	state.Current.TargetSetup.CopyOffer = setupCopyOffer{}
	state.Current.TargetSetup.CopyHoldID = update.ID
	state.Current.TargetSetup.Reason = "Review this working copy before retrying build setup."
	if err := c.cards.commitProjectBuilds(ctx, state); err != nil {
		return workingCopyUpdate{}, err
	}
	return update, nil
}
