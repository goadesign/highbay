// This file keeps a checkout held while builds, assignments, and reports
// change. A hold protects either an interrupted branch update or an accepted
// build-setup missing-copy recovery.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// workingCopyUpdate keeps an admitted checkout update or accepted setup
	// recovery after its build or report is dropped, replaced, or closed. It
	// holds at most one copy per worker slot.
	workingCopyUpdate struct {
		ID           string                 `json:"id"`
		BuildNumber  int                    `json:"build_number"`
		AttemptID    string                 `json:"attempt_id"`
		TargetID     string                 `json:"target_id"`
		Base         string                 `json:"base,omitempty"`
		Slot         int                    `json:"slot"`
		ReportNumber int                    `json:"report_number,omitempty"`
		TestsState   string                 `json:"tests_state,omitempty"`
		Advance      testwriter.CopyAdvance `json:"advance,omitzero"`
		Setup        setupCopyRecovery      `json:"setup_recovery,omitzero"`
		// Preparation identifies the private folder claimed under the common
		// Git directory for a missing-copy restoration attempt.
		Preparation testwriter.CopyPreparation `json:"preparation,omitzero"`
		// Recreation retains an older pre-unification private folder name so
		// existing saved holds remain readable and their folder stays locatable.
		Recreation testwriter.CopyRecreation `json:"recreation,omitzero"`
		// PreparationToPreserve identifies a stopped attempt whose contents
		// Highbay never alters or deletes. Its visibility is bound into
		// review_version before any retry or release.
		PreparationToPreserve string `json:"preparation_to_preserve,omitempty"`
	}

	// workingCopyJournal admits and clears a Git move on behalf of one
	// Builder slot or the Tester. The caller owns that copy's turn.
	workingCopyJournal struct {
		control *ControlPlane
		update  workingCopyUpdate
	}
)

// testerCopySlot denotes the copy that has no Builder slot.
const testerCopySlot = -1

// copyJournal captures the assignment allowed to make one copy update.
func (c *ControlPlane) copyJournal(build buildFile, slot int) *workingCopyJournal {
	update := workingCopyUpdate{
		ID: newOperationID(), Slot: slot, BuildNumber: build.Number, AttemptID: build.AttemptID,
		Base: build.CurrentBaseCommit(),
	}
	if target := build.newestAcceptedTarget(); target != nil {
		update.TargetID = target.ID
	}
	if slot == testerCopySlot {
		update.Base = build.testsBaseCommit()
		update.ReportNumber, update.TestsState = build.ReportNumber, build.TestWriter.State
	}
	return &workingCopyJournal{control: c, update: update}
}

// Save publishes the checkout identity before Git can update its files.
func (j *workingCopyJournal) Save(ctx context.Context, advance testwriter.CopyAdvance) error {
	c := j.control
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	if err := state.requireCopyAvailable(j.update.Slot); err != nil {
		return err
	}
	j.update.Advance = advance
	current, err := c.copyUpdateCurrent(state, j.update)
	if err != nil {
		return err
	}
	if !current || state.Current.Paused || !state.Current.targetSetupAcceptsWork() {
		return testwriter.ErrCopyAdvanceObsolete
	}
	state.CopyUpdates = append(state.CopyUpdates, j.update)
	if err := c.cards.commitProjectBuilds(ctx, state); err != nil {
		if savePublished(err) {
			return errors.Join(testwriter.ErrCopyAdvanceInterrupted, err)
		}
		return err
	}
	return nil
}

// SetBranch serializes the conditional ref write with Drop and replacement.
// File inspection and the two-tree merge run outside the card lock.
func (j *workingCopyJournal) SetBranch(ctx context.Context, set func() error) error {
	c := j.control
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		recordBuildError(trace.SpanFromContext(ctx), err, "read the saved working copy update")
		return errors.Join(testwriter.ErrCopyAdvanceInterrupted, err)
	}
	saved := state.copyUpdate(j.update.Slot)
	if saved == nil || *saved != j.update {
		err := fmt.Errorf("working copy update %s changed", j.update.ID)
		recordBuildError(trace.SpanFromContext(ctx), err, "verify ownership of the working copy update")
		return errors.Join(testwriter.ErrCopyAdvanceInterrupted, err)
	}
	current, err := c.copyUpdateCurrent(state, j.update)
	if err != nil {
		return err
	}
	if !current || state.Current.Paused || !state.Current.targetSetupAcceptsWork() {
		return testwriter.ErrCopyAdvanceObsolete
	}
	return set()
}

// Clear releases the copy after the admitted Git command finishes or refuses.
func (j *workingCopyJournal) Clear(ctx context.Context) error {
	c := j.control
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	return c.clearCopyUpdate(ctx, state, j.update)
}

// role names the registered folder protected by the saved update.
func (update workingCopyUpdate) role() testwriter.Role {
	if update.Slot == testerCopySlot {
		return testwriter.TestsRole
	}
	return testwriter.BuilderSlotRole(update.Slot)
}

// copyUpdateTurn excludes assignment work while the owner inspects a copy.
func (c *ControlPlane) copyUpdateTurn(slot int) chan struct{} {
	if slot == testerCopySlot {
		return c.workingCopyTurn
	}
	return c.builderSlotTurns[slot]
}

// workingCopyUpdates projects held copies and any unaccepted setup offer from
// the open build without opening any checkout on disk.
func (c *ControlPlane) workingCopyUpdates(
	build *buildFile, held []workingCopyUpdate,
) []*genhighbay.WorkingCopyUpdate {
	updates := make([]*genhighbay.WorkingCopyUpdate, 0, len(held)+1)
	var stoppedOn string
	if build != nil {
		stoppedOn = build.TargetSetup.CopyHoldID
	}
	for _, update := range held {
		updates = append(updates, c.workingCopyUpdateResult(copyUpdateReview{workingCopyUpdate: update}, stoppedOn))
	}
	if build != nil && build.TargetSetup.CopyOffer.ID != "" {
		review := copyUpdateReview{workingCopyUpdate: build.TargetSetup.CopyOffer.forBuild(build), offered: true}
		updates = append(updates, c.workingCopyUpdateResult(review, stoppedOn))
	}
	return updates
}

// workingCopyUpdateResult describes why one copy is reviewable, using only
// facts saved when the review was recorded.
func (c *ControlPlane) workingCopyUpdateResult(
	review copyUpdateReview, stoppedOn string,
) *genhighbay.WorkingCopyUpdate {
	update := review.workingCopyUpdate
	var subject genhighbay.WorkingCopyReviewSubject
	var service string
	if update.Setup != (setupCopyRecovery{}) {
		state := "held"
		switch {
		case review.offered:
			state = "offered"
		case update.ID == stoppedOn:
			state = "held_for_setup"
		}
		subject = genhighbay.NewWorkingCopyReviewSubjectMissingSetupCopy(&genhighbay.MissingSetupWorkingCopy{
			TargetID: genhighbay.BuildTargetID(update.TargetID), State: state,
		})
		service = update.Setup.ServiceKey
	} else {
		subject = genhighbay.NewWorkingCopyReviewSubjectBranchUpdate(&genhighbay.WorkingCopyBranchUpdate{
			Branch: update.Advance.Branch,
		})
		_, service, _ = testwriter.ParseSliceBranch(update.Advance.Branch)
	}
	var role genhighbay.WorkingCopyAssignment
	if update.Slot == testerCopySlot {
		role = genhighbay.NewWorkingCopyAssignmentTestWriter(&genhighbay.TesterCopyAssignment{})
	} else {
		role = genhighbay.NewWorkingCopyAssignmentBuilder(&genhighbay.BuilderCopyAssignment{ServiceKey: service})
	}
	return &genhighbay.WorkingCopyUpdate{
		ID: genhighbay.WorkingCopyUpdateID(update.ID), Role: role, Folder: update.role().Folder,
		Subject: subject, Busy: len(c.copyUpdateTurn(update.Slot)) != 0,
	}
}

// copyUpdate returns the hold for a copy independently of any open build.
func (state projectBuilds) copyUpdate(slot int) *workingCopyUpdate {
	for i := range state.CopyUpdates {
		if state.CopyUpdates[i].Slot == slot {
			return &state.CopyUpdates[i]
		}
	}
	return nil
}

// copyUpdateByID returns the hold named by the owner independently of any build.
func (state projectBuilds) copyUpdateByID(id string) *workingCopyUpdate {
	for i := range state.CopyUpdates {
		if state.CopyUpdates[i].ID == id {
			return &state.CopyUpdates[i]
		}
	}
	return nil
}

// requireCopyAvailable refuses a worker operation before it reads an
// assignment from or changes a held checkout.
func (state projectBuilds) requireCopyAvailable(slot int) error {
	update := state.copyUpdate(slot)
	if update == nil {
		return nil
	}
	if update.Setup != (setupCopyRecovery{}) {
		return genhighbay.MakeWorkingCopyBusy(errors.New("The project owner is reviewing this working copy before workers can use it."))
	}
	return genhighbay.MakeWorkingCopyBusy(testwriter.ErrCopyAdvanceInterrupted)
}

// setupBlock refuses preparation of a slot held for missing-copy recovery.
// Setup can still register an existing copy held for a branch update.
func (update *workingCopyUpdate) setupBlock() error {
	if update != nil && update.Setup != (setupCopyRecovery{}) {
		return &setupCopyHeld{id: update.ID}
	}
	return nil
}

// requireWorkingCopyAvailable reads the hold while the caller owns the turn.
func (c *ControlPlane) requireWorkingCopyAvailable(slot int) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	return state.requireCopyAvailable(slot)
}

// prepareWorkingCopy prepares a worker checkout. When the slot has no hold and
// MakeCopy refuses because the folder is missing while a Git registration
// survives, it wraps the registration in setupCopyFailure so build setup saves
// a reviewable offer instead of trapping the owner. When Highbay cannot
// inspect that registration, the inspection's span keeps the error and
// setupCopyUninspected tells the owner why setup offers no review.
func (c *ControlPlane) prepareWorkingCopy(
	ctx context.Context, workspace, branch, base string, role testwriter.Role, slot int, serviceKey string,
) (testwriter.WorkingCopy, error) {
	c.mu.RLock()
	state, err := c.cards.loadProjectBuilds()
	c.mu.RUnlock()
	if err != nil {
		return testwriter.WorkingCopy{}, err
	}
	update := state.copyUpdate(slot)
	if update == nil {
		copy, err := testwriter.MakeCopy(ctx, workspace, role, branch, base)
		if errors.Is(err, testwriter.ErrFolderInUse) {
			inspect, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.missing_working_copy.inspect")
			defer span.End()
			missing, inspectErr := testwriter.InspectMissingCopy(inspect, workspace, role)
			if inspectErr != nil {
				span.RecordError(inspectErr)
				span.SetStatus(codes.Error, "inspect the missing working copy")
				worker := "Builder"
				if slot == testerCopySlot {
					worker = "Tester"
				}
				return testwriter.WorkingCopy{}, &setupCopyUninspected{refusal: err, worker: worker, folder: role.Folder}
			}
			if missing.Registration.Inode != 0 &&
				missing.State != testwriter.MissingCopyPresent &&
				missing.State != testwriter.MissingCopyRegistrationGone {
				key := serviceKey
				if key == "" && slot != testerCopySlot {
					_, key, _ = testwriter.ParseSliceBranch(branch)
				}
				return testwriter.WorkingCopy{}, &setupCopyFailure{
					cause: err,
					slot:  slot,
					copy: setupCopyRecovery{
						Registration:   missing.Registration,
						RegistrationID: missing.RegistrationID,
						ServiceKey:     key,
					},
				}
			}
		}
		return copy, err
	}
	if err := update.setupBlock(); err != nil {
		return testwriter.WorkingCopy{}, err
	}
	copy, found, err := testwriter.InspectCopy(ctx, workspace, role, branch)
	if err != nil {
		return testwriter.WorkingCopy{}, err
	}
	if !found {
		return testwriter.WorkingCopy{}, state.requireCopyAvailable(slot)
	}
	return copy, nil
}

// validateCopyUpdates refuses a saved hold without an exact known copy and
// prevents two attempts from claiming the same checkout.
func validateCopyUpdates(updates []workingCopyUpdate) error {
	slots := make(map[int]bool, len(updates))
	ids := make(map[string]bool, len(updates))
	for _, update := range updates {
		if update.ID == "" || ids[update.ID] || slots[update.Slot] ||
			update.BuildNumber < 1 || update.AttemptID == "" || update.TargetID == "" {
			return errors.New("the project has an invalid working copy update")
		}
		if err := update.validatePreparations(); err != nil {
			return err
		}
		if update.Setup != (setupCopyRecovery{}) {
			if !update.Setup.valid(update.Slot) || update.Advance != (testwriter.CopyAdvance{}) ||
				update.Base != "" || update.ReportNumber != 0 || update.TestsState != "" {
				return errors.New("the project has an invalid setup copy recovery")
			}
		} else if err := update.validateAdvance(); err != nil {
			return err
		}
		slots[update.Slot], ids[update.ID] = true, true
	}
	return nil
}

// validatePreparations checks current and legacy preparation records together.
func (update workingCopyUpdate) validatePreparations() error {
	prep := update.Preparation
	legacy := update.Recreation
	if prep.Stage != "" && legacy.Stage != "" {
		return errors.New("the project has conflicting working copy preparations")
	}
	if (prep.Stage == "") != (prep.Folder == (testwriter.WorkingCopyFolder{})) {
		return errors.New("the project has an invalid working copy preparation")
	}
	if prep.Stage != "" {
		if prep.Folder.Inode == 0 || prep.Registration.Inode == 0 ||
			!commitIDPattern.MatchString(prep.Source.Head) || prep.Source.Index == "" ||
			(prep.RegistrationID != "" && !workspaceTokenPattern.MatchString(prep.RegistrationID)) ||
			(update.Advance.Folder != (testwriter.WorkingCopyFolder{}) && prep.Folder == update.Advance.Folder) {
			return errors.New("the project has an invalid working copy preparation")
		}
	}
	if (legacy.Stage == "") != (legacy.Folder == (testwriter.WorkingCopyFolder{})) ||
		(legacy.Stage != "" && (legacy.Folder.Inode == 0 || legacy.Folder == update.Advance.Folder)) {
		return errors.New("the project has an invalid working copy recreation")
	}
	if update.PreparationToPreserve != "" && prep.Stage == "" && legacy.Stage == "" {
		return errors.New("the project has an invalid preserved working copy preparation")
	}
	return nil
}

// validateAdvance checks the exact commits and worker that admitted a branch update.
func (update workingCopyUpdate) validateAdvance() error {
	advance := update.Advance
	if !commitIDPattern.MatchString(update.Base) ||
		!commitIDPattern.MatchString(advance.From) || !commitIDPattern.MatchString(advance.To) ||
		(advance.RegistrationID != "" && !workspaceTokenPattern.MatchString(advance.RegistrationID)) ||
		advance.From == advance.To || advance.Folder.Inode == 0 || advance.Registration.Inode == 0 {
		return errors.New("the project has an invalid working copy update")
	}
	if update.Slot == testerCopySlot {
		if advance.Branch != testwriter.TestsRole.Branch(update.BuildNumber) ||
			update.ReportNumber < 0 || update.TestsState == "" {
			return errors.New("the project has an invalid Tester copy update")
		}
		return nil
	}
	number, _, slice := testwriter.ParseSliceBranch(advance.Branch)
	if update.Slot < 0 || update.Slot > testwriter.MaxParallelBuilders ||
		!slice || number != update.BuildNumber || update.ReportNumber != 0 || update.TestsState != "" {
		return errors.New("the project has an invalid Builder copy update")
	}
	return nil
}

// copyUpdateCurrent verifies the exact worker and target before a ref can
// move. A project-owned hold outlives this predicate.
func (c *ControlPlane) copyUpdateCurrent(state projectBuilds, update workingCopyUpdate) (bool, error) {
	build := state.Current
	if build == nil || build.Number != update.BuildNumber || build.AttemptID != update.AttemptID {
		return false, nil
	}
	target := build.newestAcceptedTarget()
	if target == nil || target.ID != update.TargetID {
		return false, nil
	}
	if update.Slot == testerCopySlot {
		if build.testsBaseCommit() != update.Base || build.ReportNumber != update.ReportNumber ||
			build.TestWriter.State != update.TestsState || update.Advance.Branch != testwriter.TestsRole.Branch(build.Number) {
			return false, nil
		}
	} else {
		destination, assigned := build.builderCopyDestination(update.Slot)
		if !assigned || destination.branch != update.Advance.Branch || destination.base != update.Base {
			return false, nil
		}
	}
	return c.activeBuildFound(*build, true)
}

// clearCopyUpdate removes only the operation that obtained the caller's
// authorization.
func (c *ControlPlane) clearCopyUpdate(
	ctx context.Context, state projectBuilds, update workingCopyUpdate,
) error {
	saved := state.copyUpdate(update.Slot)
	if saved == nil || *saved != update {
		return fmt.Errorf("working copy update %s changed", update.ID)
	}
	state.CopyUpdates = slices.DeleteFunc(state.CopyUpdates, func(item workingCopyUpdate) bool {
		return item.ID == update.ID
	})
	return c.cards.commitProjectBuilds(ctx, state)
}
