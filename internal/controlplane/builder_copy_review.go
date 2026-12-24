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
		service string
		branch  string
		base    string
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

// recheckBuilderCopyReview keeps the workspace and copy binding stable until
// the current review records its observation or clearance.
func (c *ControlPlane) recheckBuilderCopyReview(ctx context.Context, targetID, reviewID string) error {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	workspace := c.activeWorkspaceDir
	c.mu.RLock()
	build, _, err := c.buildAtTarget(ctx, workspace, targetID)
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	review, ok := build.copyReviewByID(reviewID)
	if !ok || review.Resumed {
		return nil
	}
	if build.Paused || !build.targetSetupAcceptsWork() {
		return genhighbay.MakeConflict(errors.New("Resume the build before checking the Builder's copy."))
	}
	turn := c.builderSlotTurns[review.Slot]
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
	default:
		return genhighbay.MakeConflict(errors.New("The Builder's copy is in use. Check it again when the current operation ends."))
	}
	observation, err := c.observeBuilderCopyReview(ctx, workspace, build, review)
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	return c.finishBuilderCopyReview(ctx, workspace, review, observation)
}

// builderCopyDestination derives the expected branch from the current active
// slot. A finished or replaced slice has no destination for a review.
func (build buildFile) builderCopyDestination(slot int) (builderCopyDestination, bool) {
	idx := activeSliceIndexForSlot(build, slot)
	if idx < 0 {
		return builderCopyDestination{}, false
	}
	service := build.Slices[idx].ServiceKey
	return builderCopyDestination{
		service: service, branch: testwriter.SliceBranch(build.Number, service), base: build.CurrentBaseCommit(),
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
	refusal := copyOffBranchRefusal(
		testwriter.BuilderSlotRole(slot), build.ChangeID, destination.branch, joined, facts, operation,
	)
	// A review protects uncommitted work outside the assigned checkout.
	// Ordinary edits on the assigned branch and running Git commands have
	// their own retry paths and do not create an owner request.
	if build.newestAcceptedTarget() == nil || facts.Operation != "none" || facts.IndexLock != "" ||
		facts.UncommittedCount == 0 || (!facts.Detached && facts.Branch == destination.branch) {
		return refusal
	}
	evidence, err := readBuilderCopyEvidence(ctx, copy, testwriter.BuilderSlotRole(slot), destination, facts)
	if err != nil {
		return err
	}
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
// without moving uncommitted work from a different checkout.
func (c *ControlPlane) observeBuilderCopyReview(
	ctx context.Context, workspace string, build buildFile, review builderCopyReview,
) (builderCopyObservation, error) {
	role := testwriter.BuilderSlotRole(review.Slot)
	copy, found, err := testwriter.OpenCopy(ctx, workspace, role)
	if err != nil {
		return builderCopyObservation{}, err
	}
	if !found {
		return builderCopyObservation{}, errors.New("The Builder's working copy is missing. Restore the copy, then check it again.")
	}
	facts, err := copy.Facts(ctx)
	if err != nil {
		return builderCopyObservation{}, err
	}
	if facts.Operation != "none" {
		operation := strings.ReplaceAll(facts.Operation, "_", "-")
		return builderCopyObservation{busy: genhighbay.MakeConflict(fmt.Errorf(
			"The Builder’s copy has an unfinished Git %s. Resolve it in Git, then check the copy again.", operation,
		))}, nil
	}
	if facts.IndexLock != "" {
		return builderCopyObservation{busy: genhighbay.MakeConflict(errors.New(
			"Git holds the index lock in the Builder’s copy. Check the copy again after the lock clears.",
		))}, nil
	}
	destination, _ := build.builderCopyDestination(review.Slot)
	evidence, err := readBuilderCopyEvidence(ctx, copy, role, destination, facts)
	if err != nil {
		return builderCopyObservation{}, err
	}
	return builderCopyObservation{
		evidence: evidence,
		blocked:  facts.UncommittedCount > 0 && (facts.Detached || facts.Branch != destination.branch),
	}, nil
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

// readBuilderCopyEvidence binds the observed Git head to the blocked
// checkout and the saved assignment. The role owns the project-relative path.
func readBuilderCopyEvidence(
	ctx context.Context, copy testwriter.WorkingCopy, role testwriter.Role,
	destination builderCopyDestination, facts testwriter.CopyFacts,
) (genhighbay.WorkingCopyReview, error) {
	head, err := copy.Head(ctx)
	if err != nil {
		return genhighbay.WorkingCopyReview{}, err
	}
	evidence := genhighbay.WorkingCopyReview{
		Folder: role.Folder, Commit: genhighbay.RepositoryCommit(head),
		ExpectedBranch: destination.branch, ExpectedBase: genhighbay.RepositoryCommit(destination.base),
		Paths: append([]string{}, facts.Uncommitted...), PathCount: facts.UncommittedCount,
	}
	if facts.Detached {
		evidence.Checkout = genhighbay.NewWorkingCopyCheckoutDetached(&genhighbay.DetachedWorkingCopy{})
	} else {
		evidence.Checkout = genhighbay.NewWorkingCopyCheckoutOnBranch(&genhighbay.WorkingCopyBranch{Name: facts.Branch})
	}
	return evidence, nil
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
	paths := make([]string, 0, len(evidence.Paths))
	for _, path := range evidence.Paths {
		paths = append(paths, formatRefusalBranch(path))
	}
	return fmt.Sprintf("The Builder's copy in %s is %s. The assignment expects %s from %s. Affected paths (%d): %s. Highbay kept the copy and asked the person to review the changes. Wait for the assignment notice before changing this copy.",
		evidence.Folder, head, evidence.ExpectedBranch, evidence.ExpectedBase, evidence.PathCount, strings.Join(paths, ", "))
}
