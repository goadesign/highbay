// This file records the owner's request to inspect a Builder's copy and
// rechecks the exact obstruction before making that assignment unread.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// builderCopyReview holds one owner request, from refusal through the
	// Builder's first read after clearance. The evidence is historical.
	builderCopyReview struct {
		TargetID string                       `json:"target_id"`
		Slot     int                          `json:"slot"`
		Service  string                       `json:"service,omitempty"`
		Handle   string                       `json:"handle"`
		Evidence genhighbay.WorkingCopyReview `json:"evidence"`
		Resumed  bool                         `json:"resumed,omitempty"`
	}

	// builderCopyObservation is the result of reading the current checkout.
	// A busy copy leaves the previous completed evidence in place.
	builderCopyObservation struct {
		evidence genhighbay.WorkingCopyReview
		blocked  bool
		busy     error
	}

	// builderCopyDestination identifies the slot's current branch and base.
	builderCopyDestination struct {
		service  string
		branch   string
		base     string
		joinBase string
	}
)

// CheckBuildWorkingCopy rechecks the Git condition without moving the copy.
// A pass retires the owner request and makes the same assignment unread.
func (c *ControlPlane) CheckBuildWorkingCopy(
	ctx context.Context, p *genhighbay.CheckBuildWorkingCopyPayload,
) (*genhighbay.BuildTargetProgress, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	targetID := string(p.TargetID)
	if err := c.recheckBuilderCopyReview(work, targetID, string(p.ReviewID)); err != nil {
		return nil, err
	}
	return c.readBuildTarget(work, team, targetID)
}

// recheckBuilderCopyReview saves the current observation and makes the
// assignment unread when neither obstruction remains.
func (c *ControlPlane) recheckBuilderCopyReview(ctx context.Context, targetID, reviewID string) error {
	_, err := c.withBuilderCopyReview(ctx, targetID, reviewID,
		func(workspace string, build buildFile, review builderCopyReview) error {
			if build.Paused {
				return genhighbay.MakeConflict(errors.New("Resume the build before checking the Builder's copy."))
			}
			observation, err := c.observeBuilderCopyReview(ctx, workspace, build, review)
			if err != nil {
				return genhighbay.MakeUnavailable(err)
			}
			return c.finishBuilderCopyReview(ctx, workspace, review, observation)
		})
	return err
}

// withBuilderCopyReview binds the target, workspace and slot while an owner
// reads the review's checkout. A missing or resumed review runs no callback.
func (c *ControlPlane) withBuilderCopyReview(
	ctx context.Context, targetID, reviewID string,
	read func(workspace string, build buildFile, review builderCopyReview) error,
) (bool, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	workspace := c.activeWorkspaceDir
	c.mu.RLock()
	build, _, err := c.buildAtTarget(ctx, workspace, targetID)
	if err != nil {
		c.mu.RUnlock()
		return false, err
	}
	review, ok := build.copyReviewByID(reviewID)
	if !ok || review.Resumed {
		c.mu.RUnlock()
		return false, nil
	}
	if !build.targetSetupAcceptsWork() {
		c.mu.RUnlock()
		return true, genhighbay.MakeConflict(errors.New("The build target is not ready. Reopen the working copy review when setup finishes."))
	}
	turn := c.builderSlotTurns[review.Slot]
	select {
	case turn <- struct{}{}:
		c.mu.RUnlock()
		defer func() { <-turn }()
	default:
		c.mu.RUnlock()
		return true, genhighbay.MakeConflict(errors.New("The Builder's copy is in use. Check it again when the current operation ends."))
	}
	return true, read(workspace, build, review)
}

// builderCopyDestination derives the expected branch from the current active
// slot. A finished or replaced slice has no destination for a review.
func (build buildFile) builderCopyDestination(slot int) (builderCopyDestination, bool) {
	idx := activeSliceIndexForSlot(build, slot)
	if idx < 0 {
		return builderCopyDestination{}, false
	}
	slice := build.Slices[idx]
	joinBase := build.BaseCommits[slice.BaseGeneration]
	if joinBase == "" {
		joinBase = build.BaseCommits[build.BaseGeneration]
	}
	return builderCopyDestination{
		service: slice.ServiceKey, branch: testwriter.SliceBranch(build.Number, slice.ServiceKey),
		base: build.CurrentBaseCommit(), joinBase: joinBase,
	}, true
}

// copyReview returns a request or resumed notice for an active assignment.
func (build buildFile) copyReview(slot int) (builderCopyReview, bool) {
	target := build.newestAcceptedTarget()
	destination, assigned := build.builderCopyDestination(slot)
	if target != nil && assigned {
		for _, review := range build.CopyReviews {
			if review.TargetID == target.ID && review.Slot == slot && review.Service == destination.service &&
				string(review.Evidence.ExpectedBase) == destination.base {
				return review, true
			}
		}
	}
	return builderCopyReview{}, false
}

// copyReviewByID selects only a review still attached to its current target.
func (build buildFile) copyReviewByID(id string) (builderCopyReview, bool) {
	for _, item := range build.CopyReviews {
		if string(item.Evidence.ID) == id {
			review, current := build.copyReview(item.Slot)
			if current && review.Evidence.ID == item.Evidence.ID {
				return review, true
			}
		}
	}
	return builderCopyReview{}, false
}

// builderCopyReviewRefusal shows a saved owner request on the worker's calls
// until it clears. The request retains the evidence of the last observation.
func (build buildFile) builderCopyReviewRefusal(slot int) error {
	review, exists := build.copyReview(slot)
	if !exists || review.Resumed {
		return nil
	}
	return genhighbay.MakeWorkingCopyBusy(errors.New(builderCopyReviewMessage(review.Evidence)))
}

// consumeBuilderCopyResume retires the notice when its Builder reads the
// cleared assignment, without dropping a request that still needs the owner.
func (build *buildFile) consumeBuilderCopyResume(before buildFile, slot int) bool {
	seen, existed := before.copyReview(slot)
	review, current := build.copyReview(slot)
	if !existed || !current || !seen.Resumed || !review.Resumed || seen.Evidence.ID != review.Evidence.ID {
		return false
	}
	build.CopyReviews = slices.DeleteFunc(build.CopyReviews, func(item builderCopyReview) bool {
		return item.Evidence.ID == review.Evidence.ID
	})
	return true
}

// refuseBuilderCheckout returns the existing Git facts, adding the owner
// request only when the copy holds work the current assignment cannot take.
func (c *ControlPlane) refuseBuilderCheckout(
	ctx context.Context, build buildFile, slot int, copy testwriter.WorkingCopy, joined bool,
	facts testwriter.CopyFacts, operation string,
) error {
	destination, assigned := build.builderCopyDestination(slot)
	if !assigned {
		return genhighbay.MakeWorkingCopyBusy(errors.New("The Builder assignment changed. Read it again."))
	}
	// Assignment joins already inspect ignored paths. A report can find an
	// off-branch checkout without attempting a join, so inspect it here.
	role := testwriter.BuilderSlotRole(slot)
	offBranch := facts.Detached || facts.Branch != destination.branch
	canReview := offBranch && build.newestAcceptedTarget() != nil && facts.Operation == "none" && facts.IndexLock == ""
	if canReview && operation != "get_builder_assignment" {
		collisions, err := copy.InspectSliceJoin(ctx, build.Number, destination.branch, destination.joinBase, facts)
		if err != nil {
			return err
		}
		facts.ConflictPaths = collisions.Paths
		facts.IncompleteSwitch, facts.StagedOnly = collisions.IncompleteSwitch, collisions.StagedOnly
	}
	// Preserve the existing ordinary-only report review and staged-only
	// refusal. A handoff from an earlier branch can carry ordinary leftovers
	// after the owner moves an ignored obstruction.
	ordinary := facts.UncommittedCount > 0 && (facts.UncommittedBlocksSliceJoin(build.Number) ||
		facts.IncompleteSwitch || len(facts.StagedOnly) > 0 ||
		(operation != "get_builder_assignment" && len(facts.ConflictPaths) == 0))
	requestReview := canReview && (ordinary || len(facts.ConflictPaths) > 0)
	if !offBranch || (!requestReview && facts.UncommittedCount == 0) {
		return copyOffBranchRefusal(role, build.ChangeID, destination.branch, joined, facts, operation)
	}
	// Even when an index lock prevents opening an owner review, an incoming
	// path already staged by an interrupted switch is private to the owner.
	head, err := copy.Head(ctx)
	if err != nil {
		return err
	}
	visible, err := copy.SliceReviewFacts(ctx, head, destination.branch, destination.joinBase, facts)
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	refusal := copyOffBranchRefusal(role, build.ChangeID, destination.branch, joined, visible, operation)
	if !requestReview {
		return refusal
	}
	evidence := builderCopyEvidence(role, destination, head, visible, ordinary)
	saved, err := c.startBuilderCopyReview(ctx, build, slot, evidence)
	if err != nil {
		return err
	}
	if saved {
		refusal.Message = builderCopyReviewMessage(evidence)
	}
	return refusal
}

// startBuilderCopyReview saves the observation from a blocked worker call
// before returning the same evidence to that worker.
func (c *ControlPlane) startBuilderCopyReview(
	ctx context.Context, build buildFile, slot int, evidence genhighbay.WorkingCopyReview,
) (bool, error) {
	principal, ok := PrincipalFromContext(ctx)
	target := build.newestAcceptedTarget()
	destination, assigned := build.builderCopyDestination(slot)
	if !ok || principal.Kind != CallerBuilder || principal.CallerID == "" || target == nil || !assigned {
		return false, nil
	}
	review := builderCopyReview{
		TargetID: target.ID, Slot: slot, Service: destination.service,
		Handle: principal.CallerID, Evidence: evidence,
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current, available, err := c.cards.loadOpenBuild()
	if err != nil || !available {
		return false, err
	}
	active, err := c.activeBuildFound(current, available)
	if err != nil || !active {
		return false, err
	}
	currentTarget := current.newestAcceptedTarget()
	currentDestination, assigned := current.builderCopyDestination(slot)
	if currentTarget == nil || currentTarget.ID != target.ID || !assigned ||
		currentDestination != destination || current.Paused || !current.targetSetupAcceptsWork() {
		return false, nil
	}
	if !slices.ContainsFunc(current.WorkerSlots, func(worker savedBuilderWorkerSlot) bool {
		return worker.Slot == slot && worker.Handle == principal.CallerID
	}) {
		return false, nil
	}
	if prior, found := current.copyReview(slot); found && !prior.Resumed {
		review.Evidence.ID = prior.Evidence.ID
		review.Evidence.ObservedAt = prior.Evidence.ObservedAt
		if reflect.DeepEqual(prior, review) {
			return true, nil
		}
	} else {
		review.Evidence.ID = genhighbay.WorkingCopyReviewID(newOperationID())
	}
	review.Evidence.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
	current.replaceCopyReview(review)
	return true, c.cards.saveOpenBuild(current)
}

// replaceCopyReview retains at most one current request or notice per slot.
func (build *buildFile) replaceCopyReview(review builderCopyReview) {
	build.CopyReviews = slices.DeleteFunc(build.CopyReviews, func(item builderCopyReview) bool {
		return item.TargetID != review.TargetID || item.Slot == review.Slot
	})
	build.CopyReviews = append(build.CopyReviews, review)
}

// assignmentNotice uses the review identity to distinguish this wake from
// the original notice for the same worker and service.
func (review builderCopyReview) assignmentNotice(changeID string) AssignmentGeneration {
	return AssignmentGeneration{
		Role: "builder", Handle: review.Handle, ChangeID: changeID,
		Generation: "copy-review-" + string(review.Evidence.ID), NoticeKind: NoticeBuilderCopyReady,
		Delivery: AssignmentUnreadWork,
	}
}

// observeBuilderCopyReview checks whether the assigned checkout can be used
// without moving uncommitted work or replacing ignored evaluator files.
func (c *ControlPlane) observeBuilderCopyReview(
	ctx context.Context, workspace string, build buildFile, review builderCopyReview,
) (builderCopyObservation, error) {
	role := testwriter.BuilderSlotRole(review.Slot)
	copy, facts, err := openBuilderReviewCopy(ctx, workspace, role)
	if err != nil {
		if expectedRequestRefusal(err) {
			return builderCopyObservation{busy: err}, nil
		}
		return builderCopyObservation{}, err
	}
	destination, _ := build.builderCopyDestination(review.Slot)
	var collisions testwriter.SliceJoinCollisions
	offBranch := facts.Detached || facts.Branch != destination.branch
	if offBranch {
		collisions, err = copy.InspectSliceJoin(ctx, build.Number, destination.branch, destination.joinBase, facts)
	} else {
		collisions.Head, err = copy.Head(ctx)
	}
	if err != nil {
		return builderCopyObservation{}, err
	}
	facts.ConflictPaths = collisions.Paths
	facts.IncompleteSwitch, facts.StagedOnly = collisions.IncompleteSwitch, collisions.StagedOnly
	// An earlier checkout may carry ordinary leftovers on a fresh join. An
	// existing ordinary review for a report or staged-only refusal still
	// waits for the owner to finish preserving those paths.
	recovery := facts.IncompleteSwitch || len(facts.StagedOnly) > 0
	previousOrdinary := review.Evidence.PathCount > 0 && review.Evidence.Recovery == nil
	ordinary := offBranch && facts.UncommittedCount > 0 &&
		(recovery || facts.UncommittedBlocksSliceJoin(build.Number) || previousOrdinary)
	if offBranch && ordinary {
		facts, err = copy.SliceReviewFacts(ctx, collisions.Head, destination.branch, destination.joinBase, facts)
		if err != nil {
			return builderCopyObservation{}, err
		}
	}
	return builderCopyObservation{
		evidence: builderCopyEvidence(role, destination, collisions.Head, facts, ordinary),
		blocked:  recovery || ordinary || len(collisions.Paths) > 0,
	}, nil
}

// openBuilderReviewCopy observes checkout identity and unfinished Git work
// shared by the saved review and the read-only names listing.
func openBuilderReviewCopy(
	ctx context.Context, workspace string, role testwriter.Role,
) (testwriter.WorkingCopy, testwriter.CopyFacts, error) {
	copy, found, err := testwriter.OpenCopy(ctx, workspace, role)
	if err != nil {
		return testwriter.WorkingCopy{}, testwriter.CopyFacts{}, err
	}
	if !found {
		return testwriter.WorkingCopy{}, testwriter.CopyFacts{}, errors.New(
			"The Builder's working copy is missing. Restore the copy, then check it again.",
		)
	}
	facts, err := copy.Facts(ctx)
	if err != nil {
		return copy, facts, err
	}
	if facts.Operation != "none" {
		operation := strings.ReplaceAll(facts.Operation, "_", "-")
		return copy, facts, genhighbay.MakeConflict(fmt.Errorf(
			"The Builder’s copy has an unfinished Git %s. Resolve it in Git, then check the copy again.", operation,
		))
	}
	if facts.IndexLock != "" {
		return copy, facts, genhighbay.MakeConflict(errors.New(
			"Git holds the index lock in the Builder’s copy. Check the copy again after the lock clears.",
		))
	}
	return copy, facts, nil
}

// finishBuilderCopyReview updates the same request, or records one unread
// assignment notice after the exact obstruction clears.
func (c *ControlPlane) finishBuilderCopyReview(
	ctx context.Context, workspace string, previous builderCopyReview,
	observation builderCopyObservation,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	build, _, err := c.buildAtTarget(ctx, workspace, previous.TargetID)
	if err != nil {
		return err
	}
	review, current := build.copyReviewByID(string(previous.Evidence.ID))
	if !current || review.Resumed {
		return nil
	}
	if build.Paused || !build.targetSetupAcceptsWork() {
		return genhighbay.MakeConflict(errors.New("Resume the build before checking the Builder's copy."))
	}
	if observation.busy != nil {
		return observation.busy
	}
	if observation.blocked {
		evidence := observation.evidence
		evidence.ID, evidence.ObservedAt = review.Evidence.ID, review.Evidence.ObservedAt
		if reflect.DeepEqual(review.Evidence, evidence) {
			return nil
		}
		evidence.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
		review.Evidence = evidence
	} else {
		review.Resumed = true
		idx := activeSliceIndexForSlot(build, review.Slot)
		build.Slices[idx].Read = false
		build.Builder.Read = false
	}
	build.replaceCopyReview(review)
	if err := c.cards.saveOpenBuild(build); err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	return nil
}

// builderCopyEvidence reports the observed ordinary paths and the ignored
// obstruction count. The project owner obtains ignored names on demand.
func builderCopyEvidence(
	role testwriter.Role, destination builderCopyDestination, head string,
	facts testwriter.CopyFacts, ordinary bool,
) genhighbay.WorkingCopyReview {
	evidence := genhighbay.WorkingCopyReview{
		Folder: role.Folder, Commit: genhighbay.RepositoryCommit(head),
		ExpectedBranch: destination.branch, ExpectedBase: genhighbay.RepositoryCommit(destination.base),
		Paths: []string{},
	}
	switch {
	case len(facts.StagedOnly) > 0:
		evidence.Recovery = new(genhighbay.WorkingCopyRecovery("staged_versions"))
		evidence.PathCount = len(facts.StagedOnly)
		for _, path := range facts.StagedOnly[:min(evidence.PathCount, 5)] {
			evidence.Paths = append(evidence.Paths, testwriter.CleanName(path))
		}
	case facts.IncompleteSwitch:
		evidence.Recovery = new(genhighbay.WorkingCopyRecovery("incomplete_checkout"))
		fallthrough
	case ordinary:
		evidence.Paths = append(evidence.Paths, facts.Uncommitted...)
		evidence.PathCount = facts.UncommittedCount
	}
	if count := len(facts.ConflictPaths); count > 0 {
		evidence.IgnoredPathCount = &count
	}
	if facts.Detached {
		evidence.Checkout = genhighbay.NewWorkingCopyCheckoutDetached(&genhighbay.DetachedWorkingCopy{})
	} else {
		evidence.Checkout = genhighbay.NewWorkingCopyCheckoutOnBranch(&genhighbay.WorkingCopyBranch{Name: facts.Branch})
	}
	return evidence
}

// validateBuilderCopyReviews protects the stored assignment identity and the
// copy-turn selection from malformed records before any Git check.
func (build buildFile) validateBuilderCopyReviews() error {
	seen := make(map[int]bool, len(build.CopyReviews))
	for _, review := range build.CopyReviews {
		if review.Slot < 0 || review.Slot > testwriter.MaxParallelBuilders || seen[review.Slot] ||
			review.Handle == "" || !opIDPattern.MatchString(review.TargetID) ||
			review.Evidence.PathCount < len(review.Evidence.Paths) {
			return errors.New("an invalid Builder working copy review is saved")
		}
		if err := genhighbay.ValidateWorkingCopyReviewValue(&review.Evidence); err != nil {
			return fmt.Errorf("invalid saved Builder working copy evidence: %w", err)
		}
		seen[review.Slot] = true
	}
	return nil
}

// builderCopyReviewMessage gives the worker the same evidence as the owner.
func builderCopyReviewMessage(evidence genhighbay.WorkingCopyReview) string {
	head := "detached at " + string(evidence.Commit)
	if branch, ok := evidence.Checkout.AsOnBranch(); ok {
		head = fmt.Sprintf("on %s at %s", formatRefusalBranch(branch.Name), evidence.Commit)
	}
	details := fmt.Sprintf("The Builder's copy in %s is %s. The assignment expects %s from %s.",
		evidence.Folder, head, evidence.ExpectedBranch, evidence.ExpectedBase)
	if recovery := evidence.Recovery; recovery != nil {
		switch *recovery {
		case "incomplete_checkout":
			details += " The copy contains only part of the assigned checkout."
		case "staged_versions":
			details += " Switching would discard separately staged versions."
		}
	}
	if evidence.PathCount > 0 {
		paths := make([]string, 0, len(evidence.Paths))
		for _, path := range evidence.Paths {
			paths = append(paths, formatRefusalBranch(path))
		}
		details += fmt.Sprintf(" Affected paths (%d): %s.", evidence.PathCount, strings.Join(paths, ", "))
	}
	if count := evidence.IgnoredPathCount; count != nil {
		details += fmt.Sprintf(" Ignored files blocking the switch (%d).", *count)
	}
	return details + " Highbay kept the copy and asked the person to review the changes. Wait for the assignment notice before changing this copy."
}
