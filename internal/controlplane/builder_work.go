// This file derives the authenticated Builder's work from the saved project build.
package controlplane

import (
	"context"
	"errors"
	"slices"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verifyrun"
	goa "goa.design/goa/v3/pkg"
)

type (
	// builderWorkSnapshot holds the saved target and the outcome for one handle.
	builderWorkSnapshot struct {
		// kind is the work or waiting outcome for the authenticated handle.
		kind genhighbay.BuilderWorkKind
		// held identifies the open target behind an assignment or wait.
		held heldBuild
		// reason names who or what the waiting build needs.
		reason string
		// closure identifies the earlier assignment in a dropped or replaced outcome.
		closure builderClosure
		// copyHeldForReview reports whether a saved hold in this reading
		// would block joining the assignment's working copy.
		copyHeldForReview bool
		// answersPending reports that a person answer awaits delivery to
		// this handle. Only the wait derivation sets it; it decides when
		// the wait ends, never what is served.
		answersPending bool
	}

	// builderClosure identifies one earlier assignment and its delivered outcome.
	builderClosure struct {
		// changeID and revision name the exact agreement the Builder was implementing.
		changeID, revision string
		// startedAt distinguishes a later numbered build of that same agreement.
		startedAt time.Time
		// read means this handle already received the terminal outcome.
		read bool
	}

	// builderAssignmentRead pairs a successful checkout read with its repair state.
	builderAssignmentRead struct {
		// assignment is the material for the checkout this read successfully joined.
		assignment *genhighbay.BuilderAssignment
		// repair means the joined slice has repair or check findings to resolve.
		repair bool
	}
)

// GetBuilderAssignment finds the current assignment for this authenticated
// handle. Only actionable outcomes join a working copy. Waiting reads remain
// available for recovery and stop at the shared wait deadline.
func (c *ControlPlane) GetBuilderAssignment(ctx context.Context) (*genhighbay.BuilderAssignmentOutcome, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_builder_work")
	defer span.End()
	work, _, err := waitForOutcome(ctx, c,
		func(readCtx context.Context) (builderWorkSnapshot, error) {
			work, err := c.deriveBuilderWork(readCtx, principal)
			if err != nil {
				return work, err
			}
			pending, err := c.pendingPersonAnswers(readCtx, principal)
			work.answersPending = pending
			return work, err
		},
		func(work builderWorkSnapshot) bool { return !work.waiting() || work.answersPending },
	)
	if err != nil {
		if cancelErr := ctx.Err(); cancelErr != nil {
			return nil, cancelErr
		}
		return nil, recordBuildError(span, err, "read Builder work")
	}
	outcome, err := c.serveBuilderWork(ctx, principal, work)
	if err != nil {
		return nil, err
	}
	outcome.Answers = c.drainPersonAnswers(ctx, span, principal)
	return outcome, nil
}

// deriveBuilderWork captures a target under the card lock before reading its
// verification history. A later read rechecks the captured target before
// recording delivery or moving the checkout.
func (c *ControlPlane) deriveBuilderWork(ctx context.Context, principal Principal) (builderWorkSnapshot, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	work, state, err := c.builderWorkOnDisk(principal)
	if err != nil || work.kind != genhighbay.BuilderWorkKindAssigned {
		return work, err
	}
	work, err = c.builderVerificationWork(ctx, principal, work)
	if err == nil && work.needsWorkingCopy() {
		slot, _ := resolveBuilderSlot(work.held.file, principal.CallerID)
		work.copyHeldForReview = state.requireBuilderCopyAvailable(slot) != nil
	}
	return work, err
}

// builderWorkOnDisk resolves work from the project record and caller's handle.
// It never treats another build's slot number as assignment to this caller.
func (c *ControlPlane) builderWorkOnDisk(
	principal Principal,
) (builderWorkSnapshot, projectBuilds, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return builderWorkSnapshot{}, projectBuilds{}, err
	}
	work, err := c.builderWorkForOwner(state, principal)
	return work, state, err
}

// builderWorkForOwner selects the authorized work from the same project
// record a serving read can commit. The caller holds the card lock.
func (c *ControlPlane) builderWorkForOwner(
	state projectBuilds, principal Principal,
) (builderWorkSnapshot, error) {
	closed, err := c.lastBuilderClosure(state, principal)
	if err != nil {
		return builderWorkSnapshot{}, err
	}
	saved := state.Current
	if saved == nil {
		return c.builderWorkFromSaved(principal.CallerID, nil, false, closed), nil
	}
	record, found, err := c.cards.load(saved.ChangeID)
	if err != nil {
		return builderWorkSnapshot{}, err
	}
	if !found {
		return builderWorkSnapshot{}, errors.New("the open build's Change Card could not be read")
	}
	if record.owner != principal.ID {
		return builderWorkSnapshot{kind: genhighbay.BuilderWorkKindNoWork}, nil
	}
	provenance, hasProvenance, err := c.cards.loadMadeFrom()
	if err != nil {
		return builderWorkSnapshot{}, err
	}
	held := heldBuild{
		file: *saved, record: record, inForce: buildInForce(*saved, record), storedEvaluator: c.storedEvaluator(),
	}
	dropped := hasProvenance && buildDropped(provenance, *saved)
	return c.builderWorkFromSaved(principal.CallerID, &held, dropped, closed), nil
}

// builderWorkFromSaved selects the same outcome for the work read and notice
// projection. A closed or replaced checkout needs no new material to be ready.
func (c *ControlPlane) builderWorkFromSaved(
	handle string, open *heldBuild, dropped bool, closed builderClosure,
) builderWorkSnapshot {
	noWork := builderWorkSnapshot{kind: genhighbay.BuilderWorkKindNoWork}
	if open == nil {
		if closed.changeID != "" {
			return builderWorkSnapshot{kind: genhighbay.BuilderWorkKindDropped, closure: closed}
		}
		return noWork
	}
	saved := open.file
	if dropped {
		if slices.Contains(builderHandles(saved), handle) {
			closed = builderClosure{changeID: saved.ChangeID, revision: saved.RequestRevision,
				startedAt: saved.StartedAt, read: slices.Contains(saved.Builder.TerminalRead, handle)}
			return builderWorkSnapshot{kind: genhighbay.BuilderWorkKindDropped, closure: closed}
		}
		return noWork
	}
	if saved.TestWriterOnly || !c.usableBuild(saved) {
		return noWork
	}
	if _, assigned := resolveBuilderSlot(saved, handle); !assigned {
		return noWork
	}
	work := builderWorkSnapshot{kind: genhighbay.BuilderWorkKindAssigned, held: *open}
	if closed.changeID != "" && !closed.read {
		work.kind, work.closure = genhighbay.BuilderWorkKindReplaced, closed
		return work
	}
	if reason := saved.workerWaitReason(); reason != "" {
		return work.wait(reason)
	}
	return work
}

// builderVerificationWork reads the verification owner only after an assigned
// Studio slot has checked its slice. An active slice already needs the Builder.
func (c *ControlPlane) builderVerificationWork(
	ctx context.Context, principal Principal, work builderWorkSnapshot,
) (builderWorkSnapshot, error) {
	held := work.held
	saved := held.file
	slot, _ := resolveBuilderSlot(saved, principal.CallerID)
	if activeSliceIndexForSlot(saved, slot) >= 0 {
		return work, nil
	}
	if !allSlicesCheckedAt(saved) || saved.AssembledCommit == "" {
		return work.wait("sibling_slices"), nil
	}
	runs, damaged, err := c.readStudioVerificationRuns(ctx, principal.ID, saved.ChangeID)
	if err != nil {
		return builderWorkSnapshot{}, err
	}
	if targetLatestUnknown(runs, damaged, saved) {
		return work.wait("verification"), nil
	}
	c.mu.RLock()
	failed := c.builderRepairRun(held, runs)
	c.mu.RUnlock()
	if failed != nil {
		needsRepair, err := c.studioSlotNeedsRepair(saved, held.record, *failed, slot)
		if err != nil {
			return builderWorkSnapshot{}, err
		}
		if needsRepair {
			work.kind = genhighbay.BuilderWorkKindRepair
			return work, nil
		}
	}
	return c.builderAfterCheck(work, runs, damaged), nil
}

// builderRepairRun selects the exact run used both by the assignment read and
// by the notice that wakes the affected Builders. Caller holds the card lock
// or has captured the same saved build and owner record under that lock.
func (c *ControlPlane) builderRepairRun(held heldBuild, runs []verifyrun.Run) *verifyrun.Run {
	saved := held.file
	if saved.TestWriterOnly || saved.AssembledCommit == "" ||
		!allSlicesCheckedAt(saved) || saved.AutoVerifyFailure != nil && saved.AutoVerifyFailure.AssembledCommit == saved.AssembledCommit {
		return nil
	}
	return c.selectUnrepairedStudioFailedRun(runs, saved, held.record)
}

// builderRepairAssignments names the Builders whose exact saved verification
// failure still gives them work. Assignment reads and the Build view use the
// same routing, and a pending copy update keeps its slot out of both results.
func (c *ControlPlane) builderRepairAssignments(
	state projectBuilds, held heldBuild, runs []verifyrun.Run,
) ([]AssignmentGeneration, error) {
	if len(runs) == 0 || held.file.workerWaitReason() != "" {
		return nil, nil
	}
	failed := c.builderRepairRun(held, runs)
	if failed == nil {
		return nil, nil
	}
	saved := held.file
	design, err := c.buildDesign(saved, held.record)
	if err != nil {
		return nil, err
	}
	repairs, err := studioVerificationRepairUnread(saved, design, *failed)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(repairs, func(repair AssignmentGeneration) bool {
		slot, assigned := resolveBuilderSlot(saved, repair.Handle)
		return assigned && state.copyUpdate(slot) != nil
	}), nil
}

// builderSlotHasWork checks whether the saved slice still needs its worker
// and no pending working-copy update holds the assignment.
func (state projectBuilds) builderSlotHasWork(slot int) bool {
	return activeSliceIndexForSlot(*state.Current, slot) >= 0 && state.copyUpdate(slot) == nil
}

// builderAfterCheck reports who can advance a checked build. The open saved
// inputs identify both a running verification and a pass waiting for review.
// While the newest target's latest result is unknown (a damaged run naming
// it is newer than its newest readable run), the Builder waits for
// verification to run again and never receives work derived from an older
// result.
func (c *ControlPlane) builderAfterCheck(
	work builderWorkSnapshot, runs []verifyrun.Run, damaged []verifyrun.DamagedRun,
) builderWorkSnapshot {
	saved := work.held.file
	if targetLatestUnknown(runs, damaged, saved) {
		return work.wait("verification")
	}
	running, startupBlocked := false, false
	for _, run := range runs {
		if run.Request.AcceptedAt.Before(saved.StartedAt) || !c.verificationInputsCurrent(work.held.record, saved, true, run.Request) {
			continue
		}
		if run.Passed() {
			return work.wait("review")
		}
		if run.State.Kind == verifyrun.StateRunning {
			running = true
		}
		if run.State.Kind == verifyrun.StateNotCompleted && run.State.Result.Startup != nil {
			startupBlocked = true
		}
	}
	if running {
		return work.wait("verification")
	}
	if startupBlocked || (saved.AutoVerifyFailure != nil && saved.AutoVerifyFailure.AssembledCommit == saved.AssembledCommit) {
		return work.wait(workerWaitOwner)
	}
	if _, waitingForTests := writtenTests(work.held).AsNotYetAccepted(); waitingForTests {
		return work.wait("accepted_tests")
	}
	return work.wait("verification")
}

// serveBuilderWork records delivery of the captured outcome. If the checkout
// target moved, this call ends before it can mark a replacement assignment read.
func (c *ControlPlane) serveBuilderWork(
	ctx context.Context, principal Principal, work builderWorkSnapshot,
) (*genhighbay.BuilderAssignmentOutcome, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if work.needsWorkingCopy() {
		read, err := c.readBuilderAssignment(ctx, work.held.file)
		if err != nil {
			// An interrupted Git replay returns its recovery instructions
			// even when the replay reached the caller's deadline.
			if errors.Is(err, testwriter.ErrSliceReplayInterrupted) {
				message := "Git stopped while Highbay prepared your working folder."
				if errors.Is(err, context.DeadlineExceeded) {
					message = "Highbay ran out of time preparing your working folder."
				}
				return nil, genhighbay.MakeWorkingCopyBusy(errors.New(message +
					" Call get_builder_assignment once more. If Git still cannot prepare your copy," +
					" use ask_person so the person can check Git and system load on the Highbay machine." +
					" Read your assignment after they reply."))
			}
			if cancelErr := ctx.Err(); cancelErr != nil {
				return nil, cancelErr
			}
			var refused *goa.ServiceError
			if errors.As(err, &refused) && (refused.Name == "no_build" || refused.Name == "not_found") {
				return nil, builderAssignmentChanged()
			}
			return nil, err
		}
		if read.repair {
			work.kind = genhighbay.BuilderWorkKindRepair
		}
		return builderOutcome(work, read.assignment), nil
	}
	if work.kind == genhighbay.BuilderWorkKindDropped || work.kind == genhighbay.BuilderWorkKindReplaced {
		if err := c.markBuilderClosureRead(ctx, principal, work); err != nil {
			return nil, err
		}
	}
	return builderOutcome(work, nil), nil
}

// builderOutcomeAssignment returns the checkout material carried by an
// actionable outcome. Other outcomes never give the Builder a working folder.
func builderOutcomeAssignment(out *genhighbay.BuilderAssignmentOutcome) *genhighbay.BuilderAssignment {
	if assigned, ok := out.Work.AsAssigned(); ok {
		return assigned.Assignment
	}
	if repair, ok := out.Work.AsRepair(); ok {
		return repair.Assignment
	}
	return nil
}

// builderOutcome renders the work and next calls. Waiting responses have no
// next action, so a Builder follows Chorus while it waits.
func builderOutcome(work builderWorkSnapshot, material *genhighbay.BuilderAssignment) *genhighbay.BuilderAssignmentOutcome {
	out := &genhighbay.BuilderAssignmentOutcome{NextActions: []genhighbay.BuilderNextAction{}}
	switch work.kind {
	case genhighbay.BuilderWorkKindAssigned:
		out.Work = genhighbay.NewBuilderWorkAssigned(&genhighbay.BuilderAssigned{Assignment: material})
		out.NextActions = []genhighbay.BuilderNextAction{"report_progress", "check_project", "generate_code"}
	case genhighbay.BuilderWorkKindRepair:
		out.Work = genhighbay.NewBuilderWorkRepair(&genhighbay.BuilderRepair{Assignment: material})
		out.NextActions = []genhighbay.BuilderNextAction{"report_progress", "check_project"}
	case genhighbay.BuilderWorkKindWaiting:
		out.Work = genhighbay.NewBuilderWorkWaiting(&genhighbay.BuilderWaiting{
			ChangeID: work.held.file.ChangeID, RequestRevision: work.held.file.RequestRevision, Reason: work.reason,
		})
	case genhighbay.BuilderWorkKindDropped:
		out.Work = genhighbay.NewBuilderWorkDropped(&genhighbay.BuilderDropped{
			ChangeID: work.closure.changeID, RequestRevision: work.closure.revision,
		})
	case genhighbay.BuilderWorkKindReplaced:
		out.Work = genhighbay.NewBuilderWorkReplaced(&genhighbay.BuilderReplaced{
			ChangeID: work.closure.changeID, RequestRevision: work.closure.revision,
			ReplacementChangeID: work.held.file.ChangeID, ReplacementRequestRevision: work.held.file.RequestRevision,
		})
		out.NextActions = []genhighbay.BuilderNextAction{"get_builder_assignment"}
	default:
		out.Work = genhighbay.NewBuilderWorkNoWork(&genhighbay.BuilderNoWork{})
	}
	return out
}

// builderHandles returns the identities actually recorded by this build.
func builderHandles(saved buildFile) []string {
	handles := make([]string, 0, len(saved.WorkerSlots))
	for _, slot := range saved.WorkerSlots {
		if slot.Handle != "" {
			handles = append(handles, slot.Handle)
		}
	}
	return handles
}

// lastBuilderClosure selects the latest historical assignment for this exact
// handle.
func (c *ControlPlane) lastBuilderClosure(state projectBuilds, principal Principal) (builderClosure, error) {
	build := lastClosedBuilderBuild(state)
	if build == nil || !slices.Contains(build.Builders.Handles, principal.CallerID) {
		return builderClosure{}, nil
	}
	owned, err := c.ownsClosedBuilderBuild(build, principal.ID)
	if !owned || err != nil {
		return builderClosure{}, err
	}
	return build.builderClosureFor(principal.CallerID), nil
}

// lastClosedBuilderBuild selects the historical build that can owe a Builder
// closure. Earlier builds have been superseded.
func lastClosedBuilderBuild(state projectBuilds) *finishedBuild {
	if len(state.Finished) == 0 {
		return nil
	}
	build := &state.Finished[len(state.Finished)-1]
	if build.Merge != nil || build.Builders == nil {
		return nil
	}
	return build
}

// ownsClosedBuilderBuild resolves the closure's Change Card owner under the
// existing card lock before any outcome is disclosed.
func (c *ControlPlane) ownsClosedBuilderBuild(build *finishedBuild, owner string) (bool, error) {
	record, found, err := c.cards.loadWorkflow(build.ChangeID)
	return found && record.owner == owner, err
}

// builderClosureFor selects the exact handle's delivery record from a closure
// whose ownership has already been established.
func (build *finishedBuild) builderClosureFor(handle string) builderClosure {
	workers := build.Builders
	if !slices.Contains(workers.Handles, handle) {
		return builderClosure{}
	}
	return builderClosure{changeID: build.ChangeID, revision: workers.Revision,
		startedAt: build.StartedAt, read: slices.Contains(workers.Read, handle)}
}

// markBuilderClosureRead records the closure still owed to this Builder.
// A superseding build can change the closure or the replacement named in the
// reply, so the serving read validates both before recording delivery.
func (c *ControlPlane) markBuilderClosureRead(
	ctx context.Context, principal Principal, served builderWorkSnapshot,
) error {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	latest, err := c.builderWorkForOwner(state, principal)
	if err != nil {
		return err
	}
	closed := latest.closure
	if latest.kind != served.kind || closed.changeID != served.closure.changeID ||
		closed.revision != served.closure.revision || !closed.startedAt.Equal(served.closure.startedAt) ||
		(latest.kind == genhighbay.BuilderWorkKindReplaced && !sameBuilderTarget(latest.held.file, served.held.file)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		return builderAssignmentChanged()
	}
	if current := state.Current; current != nil && current.StartedAt.Equal(closed.startedAt) &&
		current.ChangeID == closed.changeID {
		_, err = c.commitAssignmentDelivery(ctx, state, currentBuilderClosureDelivery{
			builder: &current.Builder, handle: principal.CallerID,
		})
		return err
	}
	build := lastClosedBuilderBuild(state)
	_, err = c.commitAssignmentDelivery(ctx, state, finishedBuilderClosureDelivery{
		builder: build.Builders, handle: principal.CallerID,
	})
	return err
}

// builderAssignmentChanged tells the Builder to obtain its current assignment
// after the saved target changes during a checkout read.
func builderAssignmentChanged() error {
	return genhighbay.MakeWorkingCopyBusy(errors.New(
		"Highbay changed your Builder assignment; call get_builder_assignment again.",
	))
}

// sameBuilderTarget rejects a work snapshot after Highbay changes its build or
// accepted target, including a dependency update underway.
func sameBuilderTarget(left, right buildFile) bool {
	if left.ChangeID != right.ChangeID || left.AttemptID != right.AttemptID ||
		!left.StartedAt.Equal(right.StartedAt) {
		return false
	}
	a, b := left.newestAcceptedTarget(), right.newestAcceptedTarget()
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID
}

// needsWorkingCopy reports whether serving this outcome must join a checkout.
// Waiting and terminal outcomes can be read while a copy is held for review.
func (work builderWorkSnapshot) needsWorkingCopy() bool {
	return work.kind == genhighbay.BuilderWorkKindAssigned || work.kind == genhighbay.BuilderWorkKindRepair
}

// waiting reports whether the next read waits for news about this outcome.
func (work builderWorkSnapshot) waiting() bool {
	return work.kind == genhighbay.BuilderWorkKindNoWork || work.kind == genhighbay.BuilderWorkKindWaiting ||
		(work.kind == genhighbay.BuilderWorkKindDropped && work.closure.read)
}

// wait describes why the captured build currently has no action for its Builder.
func (work builderWorkSnapshot) wait(reason string) builderWorkSnapshot {
	work.kind, work.reason = genhighbay.BuilderWorkKindWaiting, reason
	return work
}
