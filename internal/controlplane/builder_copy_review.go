// This file records the owner's request to inspect a Builder's copy and
// rechecks the exact obstruction before making that assignment unread.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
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
		Check    builderCopyReviewCheck       `json:"check"`
		Evidence genhighbay.WorkingCopyReview `json:"evidence"`
		Resumed  bool                         `json:"resumed,omitempty"`
	}

	// builderCopyReviewCheck names the Git invariant that must pass before
	// the owner request can clear.
	builderCopyReviewCheck string

	// builderCopyDestination identifies the slot's current branch and base.
	builderCopyDestination struct {
		service string
		branch  string
		base    string
	}
)

const (
	// reviewCheckout protects uncommitted work in a different checkout.
	reviewCheckout builderCopyReviewCheck = "checkout"
	// reviewBaseConflict protects the copy when replay onto its base conflicts.
	reviewBaseConflict builderCopyReviewCheck = "base_conflict"
	// reviewSlicePaths refuses changes outside the assigned slice.
	reviewSlicePaths builderCopyReviewCheck = "slice_paths"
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
	evidence, blocked, err := c.observeBuilderCopyReview(ctx, workspace, build, review)
	if err != nil {
		return genhighbay.MakeUnavailable(err)
	}
	return c.finishBuilderCopyReview(ctx, workspace, review, evidence, blocked)
}

// builderCopyDestination derives the expected branch from the current active
// slot. A finished or replaced slice has no destination for a review.
func (build buildFile) builderCopyDestination(slot int) (builderCopyDestination, bool) {
	if !build.StudioBuild {
		return builderCopyDestination{
			branch: testwriter.BuilderRole.Branch(build.Number), base: build.Base,
		}, slot == 0
	}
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
	message, err := c.recordBuilderCheckoutReview(ctx, build, slot, copy, facts, reviewCheckout)
	if err != nil {
		return err
	}
	if message != "" {
		refusal.Message = message
	}
	return refusal
}

// recordBuilderCheckoutReview preserves an off-branch or conflicted copy.
// A running Git operation or lock first needs that operation to stop.
func (c *ControlPlane) recordBuilderCheckoutReview(
	ctx context.Context, build buildFile, slot int, copy testwriter.WorkingCopy, facts testwriter.CopyFacts,
	check builderCopyReviewCheck,
) (string, error) {
	destination, assigned := build.builderCopyDestination(slot)
	if !assigned || build.newestAcceptedTarget() == nil || facts.Operation != "none" || facts.IndexLock != "" {
		return "", nil
	}
	if check == reviewCheckout && facts.UncommittedCount == 0 {
		return "", nil
	}
	evidence, err := readBuilderCopyEvidence(ctx, copy, testwriter.BuilderSlotRole(slot), destination, facts)
	if err != nil {
		return "", err
	}
	if check == reviewBaseConflict && len(facts.ConflictPaths) > 0 {
		setBuilderReviewPaths(&evidence, facts.ConflictPaths)
	}
	saved, err := c.startBuilderCopyReview(ctx, build, slot, evidence, check)
	if err != nil || !saved {
		return "", err
	}
	return builderCopyReviewMessage(evidence), nil
}

// startBuilderCopyReview saves the observation from a blocked worker call
// before returning the same evidence to that worker.
func (c *ControlPlane) startBuilderCopyReview(
	ctx context.Context, build buildFile, slot int, evidence genhighbay.WorkingCopyReview,
	check builderCopyReviewCheck,
) (bool, error) {
	principal, ok := PrincipalFromContext(ctx)
	target := build.newestAcceptedTarget()
	destination, assigned := build.builderCopyDestination(slot)
	if !ok || principal.Kind != CallerBuilder || principal.CallerID == "" || target == nil || !assigned {
		return false, nil
	}
	review := builderCopyReview{
		TargetID: target.ID, Slot: slot, Service: destination.service,
		Handle: principal.CallerID, Check: check, Evidence: evidence,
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
	if current.StudioBuild && !slices.ContainsFunc(current.WorkerSlots, func(worker savedBuilderWorkerSlot) bool {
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
	}
}

// observeBuilderCopyReview reads the same scope, checkout or base condition
// the worker hit. Owned tools perform Git writes only after the next read.
func (c *ControlPlane) observeBuilderCopyReview(
	ctx context.Context, workspace string, build buildFile, review builderCopyReview,
) (genhighbay.WorkingCopyReview, bool, error) {
	role := testwriter.BuilderSlotRole(review.Slot)
	repo, _, copyRoot, err := builderSlotCopyFolder(ctx, workspace, review.Slot)
	if err != nil {
		return genhighbay.WorkingCopyReview{}, false, err
	}
	copy, found, err := testwriter.OpenCopy(ctx, workspace, role)
	if err != nil {
		return genhighbay.WorkingCopyReview{}, false, err
	}
	if !found {
		return genhighbay.WorkingCopyReview{}, false, errors.New("The Builder's working copy is missing. Restore the copy, then check it again.")
	}
	facts, err := copy.Facts(ctx)
	if err != nil {
		return genhighbay.WorkingCopyReview{}, false, err
	}
	destination, _ := build.builderCopyDestination(review.Slot)
	evidence, err := readBuilderCopyEvidence(ctx, copy, role, destination, facts)
	if err != nil {
		return genhighbay.WorkingCopyReview{}, false, err
	}
	if facts.Operation != "none" || facts.IndexLock != "" {
		return evidence, true, nil
	}
	if facts.Detached {
		return evidence, true, nil
	}
	onBranch := facts.Branch == destination.branch
	if review.Check == reviewCheckout {
		if facts.UncommittedCount > 0 {
			return evidence, true, nil
		}
		if onBranch || build.StudioBuild {
			return evidence, false, nil
		}
		// A legacy Builder only joins from another branch before the
		// assignment's branch exists.
		_, err := runGitRead(ctx, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+destination.branch)
		var missing *exec.ExitError
		if errors.As(err, &missing) && missing.ExitCode() == 1 {
			return evidence, false, nil
		}
		return evidence, true, err
	}
	if !onBranch {
		return evidence, true, nil
	}
	if review.Check == reviewBaseConflict {
		if facts.UncommittedCount > 0 {
			return evidence, true, nil
		}
		onBase, err := buildCommitInHistory(ctx, repo, destination.base, string(evidence.Commit))
		if err != nil || onBase {
			return evidence, !onBase, err
		}
	}
	_, prefix, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		return genhighbay.WorkingCopyReview{}, false, err
	}
	var paths []string
	if review.Check == reviewBaseConflict {
		idx := activeSliceIndexForSlot(build, review.Slot)
		oldBase := build.BaseCommits[build.Slices[idx].BaseGeneration]
		_, paths, err = testwriter.TransplantServiceOntoBase(
			ctx, repo, prefix, destination.service, oldBase, destination.base, string(evidence.Commit),
		)
	} else {
		paths, err = builderSliceReviewPaths(ctx, repo, copyRoot, prefix, destination, evidence)
	}
	if err != nil {
		return genhighbay.WorkingCopyReview{}, false, err
	}
	setBuilderReviewPaths(&evidence, paths)
	return evidence, len(paths) > 0, nil
}

// finishBuilderCopyReview updates the same request, or records one unread
// assignment notice after the exact obstruction clears.
func (c *ControlPlane) finishBuilderCopyReview(
	ctx context.Context, workspace string, previous builderCopyReview,
	evidence genhighbay.WorkingCopyReview, blocked bool,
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
	if blocked {
		evidence.ID, evidence.ObservedAt = review.Evidence.ID, review.Evidence.ObservedAt
		if reflect.DeepEqual(review.Evidence, evidence) {
			return nil
		}
		evidence.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
		review.Evidence = evidence
	} else {
		review.Resumed = true
		if build.StudioBuild {
			idx := activeSliceIndexForSlot(build, review.Slot)
			slice := &build.Slices[idx]
			slice.Read = false
			if review.Check == reviewSlicePaths {
				slice.State = "active"
				slice.Findings = nil
				slice.FindingCount = 0
			}
			if review.Check == reviewBaseConflict {
				slice.ConflictPaths = nil
			}
		}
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
	return builderCopyEvidence(role, destination, facts, head), nil
}

// builderCopyEvidence presents current Git facts beside the expected
// destination, without using those facts to infer who authored work.
func builderCopyEvidence(
	role testwriter.Role, destination builderCopyDestination, facts testwriter.CopyFacts, head string,
) genhighbay.WorkingCopyReview {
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
	return evidence
}

// builderSliceReviewPaths applies the slice's committed and working-tree
// path checks without generating, building or running a candidate.
func builderSliceReviewPaths(
	ctx context.Context, repo, copyRoot, prefix string,
	destination builderCopyDestination, evidence genhighbay.WorkingCopyReview,
) ([]string, error) {
	_, committed, _, err := testwriter.CheckSliceOwnedPaths(
		ctx, repo, prefix, destination.base, string(evidence.Commit), destination.service,
	)
	if err != nil {
		return nil, err
	}
	dirty, err := testwriter.CheckSliceWorkingTreePaths(ctx, repo, copyRoot, prefix, destination.base, destination.service)
	if err != nil {
		return nil, err
	}
	paths := append(committed, dirty...)
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

// setBuilderReviewPaths applies the existing five-path disclosure boundary
// and retains the count from the full check.
func setBuilderReviewPaths(evidence *genhighbay.WorkingCopyReview, paths []string) {
	evidence.PathCount = len(paths)
	evidence.Paths = make([]string, 0, min(5, len(paths)))
	for _, path := range paths[:min(5, len(paths))] {
		evidence.Paths = append(evidence.Paths, testwriter.CleanName(path))
	}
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
		switch review.Check {
		case reviewCheckout, reviewBaseConflict, reviewSlicePaths:
		default:
			return fmt.Errorf("unknown Builder working copy check %q", review.Check)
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
