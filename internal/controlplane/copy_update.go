// This file keeps a same-branch checkout update attached to its physical copy
// while builds, assignments and reports change.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// workingCopyUpdate keeps the admitted checkout change after its build or
	// report is dropped, replaced, or closed. It holds one copy at a time.
	workingCopyUpdate struct {
		ID           string                 `json:"id"`
		BuildNumber  int                    `json:"build_number"`
		AttemptID    string                 `json:"attempt_id"`
		TargetID     string                 `json:"target_id"`
		Base         string                 `json:"base"`
		Slot         int                    `json:"slot"`
		ReportNumber int                    `json:"report_number,omitempty"`
		TestsState   string                 `json:"tests_state,omitempty"`
		Advance      testwriter.CopyAdvance `json:"advance"`
		// Recreation identifies the private folder before any staged file
		// is written into it. The same identity proves publication on reopen.
		Recreation testwriter.CopyRecreation `json:"recreation,omitzero"`
		// PreparationToPreserve identifies an attempt whose contents Highbay
		// could not verify. A retry must name that attempt and the review
		// still has to show that recreation is available.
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

// workingCopyUpdates reports the saved update to both Project and Build,
// without exposing repository paths outside the registered copy.
func (c *ControlPlane) workingCopyUpdates(state projectBuilds) []*genhighbay.WorkingCopyUpdate {
	updates := make([]*genhighbay.WorkingCopyUpdate, 0, len(state.CopyUpdates))
	for _, update := range state.CopyUpdates {
		var role genhighbay.WorkingCopyAssignment
		if update.Slot == testerCopySlot {
			role = genhighbay.NewWorkingCopyAssignmentTestWriter(&genhighbay.TesterCopyAssignment{})
		} else {
			_, key, _ := testwriter.ParseSliceBranch(update.Advance.Branch)
			role = genhighbay.NewWorkingCopyAssignmentBuilder(&genhighbay.BuilderCopyAssignment{ServiceKey: key})
		}
		updates = append(updates, &genhighbay.WorkingCopyUpdate{
			ID: genhighbay.WorkingCopyUpdateID(update.ID), Role: role, Folder: update.role().Folder,
			Branch: update.Advance.Branch, Busy: len(c.copyUpdateTurn(update.Slot)) != 0,
		})
	}
	return updates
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

// requireCopyAvailable refuses a worker operation before it reads an
// assignment from or changes an interrupted checkout.
func (state projectBuilds) requireCopyAvailable(slot int) error {
	if state.copyUpdate(slot) != nil {
		return genhighbay.MakeWorkingCopyBusy(testwriter.ErrCopyAdvanceInterrupted)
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

// prepareWorkingCopy lets a new build register an existing held copy without
// creating a replacement directory or changing its old registration.
func (c *ControlPlane) prepareWorkingCopy(
	ctx context.Context, workspace, branch, base string, role testwriter.Role, slot int,
) (testwriter.WorkingCopy, error) {
	c.mu.RLock()
	state, err := c.cards.loadProjectBuilds()
	c.mu.RUnlock()
	if err != nil {
		return testwriter.WorkingCopy{}, err
	}
	if state.copyUpdate(slot) == nil {
		return testwriter.MakeCopy(ctx, workspace, role, branch, base)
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
		advance := update.Advance
		if update.ID == "" || ids[update.ID] || slots[update.Slot] ||
			update.BuildNumber < 1 || update.AttemptID == "" || update.TargetID == "" ||
			!commitIDPattern.MatchString(update.Base) ||
			!commitIDPattern.MatchString(advance.From) || !commitIDPattern.MatchString(advance.To) ||
			(advance.RegistrationID != "" && !workspaceTokenPattern.MatchString(advance.RegistrationID)) ||
			advance.From == advance.To || advance.Folder.Inode == 0 || advance.Registration.Inode == 0 {
			return errors.New("the project has an invalid working copy update")
		}
		stage := update.Recreation
		if (stage.Stage == "") != (stage.Folder == (testwriter.WorkingCopyFolder{})) ||
			stage.Folder == advance.Folder || (stage.Stage != "" && stage.Folder.Inode == 0) ||
			(update.PreparationToPreserve != "" && stage.Stage == "") {
			return errors.New("the project has an invalid working copy recreation")
		}
		if update.Slot == testerCopySlot {
			if advance.Branch != testwriter.TestsRole.Branch(update.BuildNumber) ||
				update.ReportNumber < 0 || update.TestsState == "" {
				return errors.New("the project has an invalid Tester copy update")
			}
		} else {
			number, _, slice := testwriter.ParseSliceBranch(advance.Branch)
			if update.Slot < 0 || update.Slot > testwriter.MaxParallelBuilders ||
				!slice || number != update.BuildNumber || update.ReportNumber != 0 || update.TestsState != "" {
				return errors.New("the project has an invalid Builder copy update")
			}
		}
		slots[update.Slot], ids[update.ID] = true, true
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
// authorization. The assignment wake is published with the saved result.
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
