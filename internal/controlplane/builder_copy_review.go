// This file records the owner's request to inspect a Builder or Tester copy.
// It rechecks an obstruction before releasing the assignment or report.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// workingCopyReview holds an owner request until the worker can read its
	// assignment again. Its evidence records the last completed observation.
	workingCopyReview struct {
		TargetID string                       `json:"target_id"`
		Evidence genhighbay.WorkingCopyReview `json:"evidence"`
		Resumed  bool                         `json:"resumed,omitempty"`
		Advance  *workingCopyAdvance          `json:"advance,omitempty"`
	}

	// workingCopyAdvance keeps the replayed commit and checkout identity for a
	// same-branch update. The evidence already names its original commit.
	workingCopyAdvance struct {
		Result string                       `json:"result"`
		Folder testwriter.WorkingCopyFolder `json:"folder"`
	}

	// builderCopyReview binds a review to the assigned Builder and service.
	builderCopyReview struct {
		workingCopyReview
		Slot    int    `json:"slot"`
		Service string `json:"service,omitempty"`
		Handle  string `json:"handle"`
	}

	// selectedCopyReview identifies a current review. A Tester has one review
	// on the build and does not use a Builder slot.
	selectedCopyReview struct {
		*workingCopyReview
		builder *builderCopyReview
	}

	// workingCopyObservation is the result of reading the current checkout.
	// A busy copy leaves the previous completed evidence in place.
	workingCopyObservation struct {
		evidence genhighbay.WorkingCopyReview
		blocked  bool
		stale    bool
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

// testerCopyReviewWait tells the Tester where the owner can clear the hold.
const testerCopyReviewWait = "The project owner needs to review ignored files in your working copy in Needs you on Build."

// CheckBuildWorkingCopy rechecks the Git condition without moving the copy.
// A pass retires the owner request and makes the same assignment unread.
// Once the check's result is saved, a failure is a fault that says what was
// saved, so the page reads the build again.
func (c *ControlPlane) CheckBuildWorkingCopy(
	ctx context.Context, p *genhighbay.CheckBuildWorkingCopyPayload,
) (*genhighbay.BuildTargetProgress, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	work, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.working_copy_review.check")
	defer span.End()
	work, cancel := context.WithTimeout(work, layoutReadTimeout)
	defer cancel()
	targetID := string(p.TargetID)
	if err := c.recheckWorkingCopyReview(work, span, targetID, string(p.ReviewID)); err != nil {
		return nil, err
	}
	return c.readBuildTarget(work, team, targetID)
}

// recheckWorkingCopyReview saves the current observation and makes the
// assignment unread when neither obstruction remains. span is the check's
// span, which records why Highbay could not read the copy.
func (c *ControlPlane) recheckWorkingCopyReview(
	ctx context.Context, span trace.Span, targetID, reviewID string,
) error {
	// The review's own control repeats the check after a refusal.
	const retry = "Check again"
	_, err := c.withWorkingCopyReview(ctx, targetID, reviewID,
		func(workspace string, build buildFile, review selectedCopyReview) error {
			if build.Paused {
				return genhighbay.MakeConflict(fmt.Errorf("Resume the build before checking the %s's copy.", review.workerName()))
			}
			if review.builder == nil && build.TestWriter.State == testsReported {
				return c.recheckReportedTesterCopy(ctx, span, workspace, build, review, retry)
			}
			observation, err := c.observeWorkingCopyReview(ctx, workspace, build, review, retry)
			if err != nil {
				return workingCopyReadFailure(span, review.workerName(), review.role().Folder, retry, err)
			}
			return c.finishWorkingCopyReview(ctx, workspace, review, observation)
		})
	return err
}

// withWorkingCopyReview binds the target, workspace and copy turn while an owner
// reads the review's checkout. A missing or resumed review runs no callback.
func (c *ControlPlane) withWorkingCopyReview(
	ctx context.Context, targetID, reviewID string,
	read func(workspace string, build buildFile, review selectedCopyReview) error,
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
	turn := c.workingCopyTurn
	if review.builder != nil {
		turn = c.builderSlotTurns[review.builder.Slot]
	}
	select {
	case turn <- struct{}{}:
		c.mu.RUnlock()
		defer func() { <-turn }()
	default:
		c.mu.RUnlock()
		return true, genhighbay.MakeConflict(fmt.Errorf(
			"The %s's copy is in use. Wait for the current operation to finish.", review.workerName(),
		))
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
func (build buildFile) copyReviewByID(id string) (selectedCopyReview, bool) {
	for _, item := range build.CopyReviews {
		if string(item.Evidence.ID) == id {
			review, current := build.copyReview(item.Slot)
			if current && review.Evidence.ID == item.Evidence.ID {
				return selectedCopyReview{workingCopyReview: &review.workingCopyReview, builder: &review}, true
			}
		}
	}
	if review := build.testerCopyReview(); review != nil && string(review.Evidence.ID) == id {
		return selectedCopyReview{workingCopyReview: review}, true
	}
	return selectedCopyReview{}, false
}

// testerCopyReview reads the request for this target's single Tester copy.
func (build buildFile) testerCopyReview() *workingCopyReview {
	review := build.TesterCopyReview
	target := build.newestAcceptedTarget()
	if review != nil && target != nil && review.TargetID == target.ID &&
		(build.Roles == buildRolesBuilderAndTestWriter || build.Roles == buildRolesTestWriterOnly) &&
		string(review.Evidence.ExpectedBase) == build.testsBaseCommit() &&
		review.Evidence.ExpectedBranch == testwriter.TestsRole.Branch(build.Number) {
		return review
	}
	return nil
}

// testerCopyReviewBlocks holds Tester work until the owner checks the current
// obstruction. It also keeps a submitted report out of the judging queue.
func (build buildFile) testerCopyReviewBlocks() bool {
	review := build.testerCopyReview()
	return review != nil && !review.Resumed
}

// startTesterAdvanceReview saves the exact obstruction if the same Tester
// assignment or submitted report still owns the copy.
func (c *ControlPlane) startTesterAdvanceReview(
	ctx context.Context, before buildFile, collision *testwriter.IgnoredAdvanceCollision,
) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	current, found, err := c.cards.loadOpenBuild()
	if err != nil || !found {
		return false, err
	}
	active, err := c.activeBuildFound(current, found)
	if err != nil || !active {
		return false, err
	}
	target := current.newestAcceptedTarget()
	if target == nil || !sameBuilderTarget(current, before) || !current.targetSetupAcceptsWork() ||
		current.ReportNumber != before.ReportNumber || current.TestWriter.State != before.TestWriter.State {
		return false, nil
	}
	role := testwriter.TestsRole
	review := ignoredAdvanceReview(role, role.Branch(current.Number), current.testsBaseCommit(), collision)
	review.TargetID = target.ID
	if !review.recordObservation(current.testerCopyReview()) {
		return true, nil
	}
	current.TesterCopyReview = &review
	return true, c.cards.saveOpenBuild(current)
}

// role selects the registered working copy to read for this review.
func (review selectedCopyReview) role() testwriter.Role {
	if review.builder != nil {
		return testwriter.BuilderSlotRole(review.builder.Slot)
	}
	return testwriter.TestsRole
}

// workerName names the role that holds this review's checkout.
func (review selectedCopyReview) workerName() string {
	if review.builder != nil {
		return "Builder"
	}
	return "Tester"
}

// requireBuilderCopyAvailable checks project-owned copy holds before checking
// the open build's review for this Builder slot. Both refuse use of the copy.
// The caller has already resolved the slot on state.Current.
func (state projectBuilds) requireBuilderCopyAvailable(slot int) error {
	if err := state.requireCopyAvailable(slot); err != nil {
		return err
	}
	review, exists := state.Current.copyReview(slot)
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
	saved, err := c.startBuilderCopyReview(ctx, build, slot, workingCopyReview{Evidence: evidence})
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
	ctx context.Context, build buildFile, slot int, review workingCopyReview,
) (bool, error) {
	principal, ok := PrincipalFromContext(ctx)
	target := build.newestAcceptedTarget()
	destination, assigned := build.builderCopyDestination(slot)
	if !ok || principal.Kind != CallerBuilder || principal.CallerID == "" || target == nil || !assigned {
		return false, nil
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
	review.TargetID = target.ID
	if !current.recordBuilderCopyReview(builderCopyReview{
		workingCopyReview: review, Slot: slot, Service: destination.service, Handle: principal.CallerID,
	}) {
		return true, nil
	}
	return true, c.cards.saveOpenBuild(current)
}

// recordBuilderCopyReview keeps an unchanged current observation and its ID.
func (build *buildFile) recordBuilderCopyReview(review builderCopyReview) bool {
	prior, found := build.copyReview(review.Slot)
	var previous *workingCopyReview
	if found && prior.Handle == review.Handle {
		previous = &prior.workingCopyReview
	}
	if !review.recordObservation(previous) {
		return false
	}
	build.replaceCopyReview(review)
	return true
}

// recordObservation retains the request identity until it is cleared.
func (review *workingCopyReview) recordObservation(previous *workingCopyReview) bool {
	if previous != nil && !previous.Resumed {
		review.Evidence.ID = previous.Evidence.ID
		review.Evidence.ObservedAt = previous.Evidence.ObservedAt
		if reflect.DeepEqual(previous, review) {
			return false
		}
	} else {
		review.Evidence.ID = genhighbay.WorkingCopyReviewID(newOperationID())
	}
	review.Evidence.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return true
}

// ignoredAdvanceReview records the checkout and result without keeping any
// ignored names. The owner reads an exact list when opening the review.
func ignoredAdvanceReview(
	role testwriter.Role, branch, base string, collision *testwriter.IgnoredAdvanceCollision,
) workingCopyReview {
	return workingCopyReview{
		Evidence: genhighbay.WorkingCopyReview{
			Folder: role.Folder, Commit: genhighbay.RepositoryCommit(collision.Head),
			ExpectedBranch: branch, ExpectedBase: genhighbay.RepositoryCommit(base),
			Checkout: genhighbay.NewWorkingCopyCheckoutOnBranch(&genhighbay.WorkingCopyBranch{Name: branch}),
			Paths:    []string{}, IgnoredPathCount: &collision.PathCount,
		},
		Advance: &workingCopyAdvance{Result: collision.Result, Folder: collision.Folder},
	}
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

// observeWorkingCopyReview checks whether the assigned checkout can be used
// without moving uncommitted work or replacing ignored evaluator files. retry
// names the control that repeats the check, for the missing-copy refusal.
func (c *ControlPlane) observeWorkingCopyReview(
	ctx context.Context, workspace string, build buildFile, review selectedCopyReview, retry string,
) (workingCopyObservation, error) {
	copy, facts, err := openWorkingCopyForReview(ctx, workspace, review, retry)
	if err != nil {
		if expectedRequestRefusal(err) {
			return workingCopyObservation{busy: err}, nil
		}
		return workingCopyObservation{}, err
	}
	return observeOpenedCopyReview(ctx, copy, facts, build, review)
}

// observeOpenedCopyReview is observeWorkingCopyReview of copy, already
// opened, with the facts reviewCopyFacts read from it.
func observeOpenedCopyReview(
	ctx context.Context, copy testwriter.WorkingCopy, facts testwriter.CopyFacts, build buildFile,
	review selectedCopyReview,
) (workingCopyObservation, error) {
	role := review.role()
	if review.Advance != nil {
		paths, current, err := review.ignoredAdvancePaths(ctx, copy, facts)
		if err != nil || !current || len(paths) == 0 {
			return workingCopyObservation{stale: !current && err == nil}, err
		}
		evidence := review.Evidence
		evidence.IgnoredPathCount = new(len(paths))
		return workingCopyObservation{evidence: evidence, blocked: true}, nil
	}
	destination, _ := build.builderCopyDestination(review.builder.Slot)
	var collisions testwriter.SliceJoinCollisions
	var err error
	offBranch := facts.Detached || facts.Branch != destination.branch
	if offBranch {
		collisions, err = copy.InspectSliceJoin(ctx, build.Number, destination.branch, destination.joinBase, facts)
	} else {
		collisions.Head, err = copy.Head(ctx)
	}
	if err != nil {
		return workingCopyObservation{}, err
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
			return workingCopyObservation{}, err
		}
	}
	return workingCopyObservation{
		evidence: builderCopyEvidence(role, destination, collisions.Head, facts, ordinary),
		blocked:  recovery || ordinary || len(collisions.Paths) > 0,
	}, nil
}

// openWorkingCopyForReview observes checkout identity and unfinished Git work
// shared by the saved review and the read-only names listing. A missing copy
// and unfinished Git work are refusals the owner can act on; retry names the
// caller's control in the missing-copy refusal. Any other error is a failure to
// read the copy.
func openWorkingCopyForReview(
	ctx context.Context, workspace string, review selectedCopyReview, retry string,
) (testwriter.WorkingCopy, testwriter.CopyFacts, error) {
	copy, found, err := testwriter.OpenCopy(ctx, workspace, review.role())
	if err != nil {
		return testwriter.WorkingCopy{}, testwriter.CopyFacts{}, err
	}
	if !found {
		return testwriter.WorkingCopy{}, testwriter.CopyFacts{}, genhighbay.MakeUnavailable(
			missingWorkingCopy(review.workerName(), review.role().Folder, "select "+retry),
		)
	}
	facts, err := reviewCopyFacts(ctx, copy, review)
	return copy, facts, err
}

// reviewCopyFacts reads copy's facts for its review, refusing unfinished Git
// work and a held index lock, which the owner can act on.
func reviewCopyFacts(
	ctx context.Context, copy testwriter.WorkingCopy, review selectedCopyReview,
) (testwriter.CopyFacts, error) {
	facts, err := copy.Facts(ctx)
	if err != nil {
		return facts, err
	}
	if facts.Operation != "none" {
		operation := strings.ReplaceAll(facts.Operation, "_", "-")
		return facts, genhighbay.MakeConflict(fmt.Errorf(
			"The %s's copy has an unfinished Git %s. Resolve it in Git before retrying.", review.workerName(), operation,
		))
	}
	if facts.IndexLock != "" {
		return facts, genhighbay.MakeConflict(fmt.Errorf(
			"Git holds the index lock in the %s's copy. Wait for the lock to clear.", review.workerName(),
		))
	}
	return facts, nil
}

// missingWorkingCopy tells the project owner that the worker's working copy is
// not at folder, relative to the project. Highbay cannot tell a moved folder
// from a deleted one, so the one step it names is returning a moved folder,
// followed by next: how the owner reads the copy again from what the page
// still shows after this refusal.
func missingWorkingCopy(worker, folder, next string) error {
	return fmt.Errorf("Highbay can't find the %s's working copy at %s in the project. "+
		"If you moved that folder, return it there, then %s.", worker, folder, next)
}

// workingCopyReadFailure is the project owner's answer when Highbay could not
// read the worker's working copy in folder, relative to the project, for Check
// again, the ignored-path list or the Builder's file list. retry names the
// control that repeats the read. A declared refusal returns unchanged. When
// folder holds something Highbay cannot verify as the copy
// (testwriter.ErrFolderInUse), the owner's step is the same whatever is
// there: keep its contents and return any original folder. span keeps what
// testwriter found there as an event, without marking the read failed. Any
// other error is Git's or the file system's own text, with absolute paths and
// Git arguments: span records it as the failure, and the owner reads that
// Highbay could not read the copy.
func workingCopyReadFailure(span trace.Span, worker, folder, retry string, err error) error {
	if expectedRequestRefusal(err) {
		return err
	}
	if errors.Is(err, testwriter.ErrFolderInUse) {
		span.AddEvent("working_copy_unverified", trace.WithAttributes(
			attribute.String("highbay.working_copy.reason", err.Error()),
		))
		return genhighbay.MakeUnavailable(fmt.Errorf(
			"Highbay can't verify that %s in the project is the %s's working copy. "+
				"Check what it holds and keep anything you need. "+
				"If you have the original folder, return it there, then select %s.",
			folder, worker, retry,
		))
	}
	recordBuildError(span, err, "read the working copy")
	return genhighbay.MakeUnavailable(fmt.Errorf(
		"Highbay couldn't read the %s's working copy in %s. Check that the folder is accessible, then select %s.",
		worker, folder, retry,
	))
}

// ignoredAdvancePaths binds the list to the exact saved branch and replay.
func (review selectedCopyReview) ignoredAdvancePaths(
	ctx context.Context, copy testwriter.WorkingCopy, facts testwriter.CopyFacts,
) ([]string, bool, error) {
	if facts.Detached || facts.Branch != review.Evidence.ExpectedBranch {
		return nil, false, nil
	}
	return copy.IgnoredAdvancePaths(ctx, string(review.Evidence.Commit), review.Advance.Result, review.Advance.Folder)
}

// finishWorkingCopyReview updates the same request, or records one unread
// assignment notice after the exact obstruction clears.
func (c *ControlPlane) finishWorkingCopyReview(
	ctx context.Context, workspace string, previous selectedCopyReview,
	observation workingCopyObservation,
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
		return genhighbay.MakeConflict(fmt.Errorf("Resume the build before checking the %s's copy.", review.workerName()))
	}
	if observation.busy != nil {
		return observation.busy
	}
	wakeReport := false
	if observation.blocked {
		evidence := observation.evidence
		evidence.ID, evidence.ObservedAt = review.Evidence.ID, review.Evidence.ObservedAt
		if reflect.DeepEqual(review.Evidence, evidence) {
			return nil
		}
		evidence.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
		review.Evidence = evidence
	} else if review.builder != nil {
		review.Resumed = true
		idx := activeSliceIndexForSlot(build, review.builder.Slot)
		build.Slices[idx].Read = false
		build.Builder.Read = false
	} else if build.TestWriter.State == testsReported {
		// The cleared review hands the report to its check, so the copy at
		// the path must still be the one the report was made in.
		if err := c.reports.checkWaitingReportCopy(reportIdentityOf(build)); err != nil {
			return err
		}
		review.workingCopyReview = nil
		wakeReport = true
	} else {
		review.Resumed = true
		build.TestWriter.Read = false
	}
	if review.builder != nil {
		build.replaceCopyReview(*review.builder)
	} else {
		build.TesterCopyReview = review.workingCopyReview
	}
	err = c.cards.saveOpenBuild(build)
	if err != nil && !savePublished(err) {
		return genhighbay.MakeUnavailable(err)
	}
	if wakeReport {
		select {
		case c.reportWake <- struct{}{}:
		default: // The report checker already has a wake waiting.
		}
	}
	if err != nil {
		return buildEffectFault(ctx, err, fmt.Sprintf("Highbay checked the %s's working copy and saved the result, but %s.",
			review.workerName(), publishedSaveCaveat(err)))
	}
	if observation.stale {
		return genhighbay.MakeConflict(errors.New(
			"The working copy or its proposed update changed. Highbay will check the next update before writing.",
		))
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

// validateCopyReviews protects the stored assignment identity and the
// copy-turn selection from malformed records before any Git check.
func (build buildFile) validateCopyReviews() error {
	seen := make(map[int]bool, len(build.CopyReviews))
	for _, review := range build.CopyReviews {
		if review.Slot < 0 || review.Slot > testwriter.MaxParallelBuilders || seen[review.Slot] ||
			review.Handle == "" || !opIDPattern.MatchString(review.TargetID) ||
			review.Evidence.PathCount < len(review.Evidence.Paths) {
			return errors.New("an invalid Builder working copy review is saved")
		}
		if err := review.validate(); err != nil {
			return fmt.Errorf("invalid saved Builder working copy evidence: %w", err)
		}
		seen[review.Slot] = true
	}
	if review := build.TesterCopyReview; review != nil {
		if review.Advance == nil || !opIDPattern.MatchString(review.TargetID) ||
			review.Evidence.Folder != testwriter.TestsRole.Folder {
			return errors.New("an invalid Tester working copy review is saved")
		}
		if err := review.validate(); err != nil {
			return fmt.Errorf("invalid saved Tester working copy evidence: %w", err)
		}
	}
	return nil
}

// validate requires a saved checkout and replayed commit for an advance review.
func (review workingCopyReview) validate() error {
	if err := genhighbay.ValidateWorkingCopyReviewValue(&review.Evidence); err != nil {
		return err
	}
	if advance := review.Advance; advance != nil {
		branch, onBranch := review.Evidence.Checkout.AsOnBranch()
		if !onBranch || branch.Name != review.Evidence.ExpectedBranch ||
			!commitIDPattern.MatchString(advance.Result) ||
			advance.Folder.Inode == 0 || review.Evidence.IgnoredPathCount == nil {
			return errors.New("invalid saved working copy advance")
		}
	}
	return nil
}

// builderCopyReviewMessage gives the worker enough evidence to wait for the
// owner, who can read the ignored path labels separately.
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
		operation := "switch"
		if branch, ok := evidence.Checkout.AsOnBranch(); ok && branch.Name == evidence.ExpectedBranch {
			operation = "update"
		}
		details += fmt.Sprintf(" Ignored files blocking the %s (%d).", operation, *count)
	}
	return details + " Highbay kept the copy and asked the person to review the changes. Wait for the assignment notice before changing this copy."
}
