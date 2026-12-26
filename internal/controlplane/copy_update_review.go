// This file lets the owner inspect a held working copy and explicitly resolve
// the record after Highbay rechecks the branch, index and affected files.
package controlplane

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"

	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// copyUpdateObservation combines the existing checkout facts with the evidence
// needed only while its original folder is missing or a recreation is pending.
type copyUpdateObservation struct {
	testwriter.CopyAdvanceObservation
	missing    testwriter.MissingCopyState
	recreation testwriter.CopyRecreationObservation
}

// copyUpdatePageSize keeps the review's list readable in the detail pane.
const copyUpdatePageSize = 50

// GetWorkingCopyUpdate shows the recorded update's affected tracked paths
// and the action currently available. It leaves the checkout unchanged.
func (c *ControlPlane) GetWorkingCopyUpdate(
	ctx context.Context, p *genhighbay.GetWorkingCopyUpdatePayload,
) (*genhighbay.WorkingCopyUpdateReview, error) {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_working_copy_update")
	defer span.End()
	result := &genhighbay.WorkingCopyUpdateReview{Files: []*genhighbay.WorkingCopyUpdateFile{}}
	err := c.inspectWorkingCopyUpdate(ctx, string(p.UpdateID),
		func(work context.Context, _ testwriter.WorkingCopy, update workingCopyUpdate, observed copyUpdateObservation) error {
			var start int
			if p.Offset != nil {
				start = *p.Offset
			}
			if err := c.readCopyUpdateFiles(work, update, observed.Paths, start, result); err != nil {
				return err
			}
			c.mu.RLock()
			defer c.mu.RUnlock()
			state, err := c.cards.loadProjectBuilds()
			if err != nil {
				return err
			}
			status, err := c.copyUpdateReviewStatus(work, state, update, observed)
			if err != nil {
				return err
			}
			result.Status = status
			if status == "ready_to_recreate" && update.PreparationToPreserve != "" {
				result.PreviousPreparation = &genhighbay.WorkingCopyPreparation{
					ID: genhighbay.WorkingCopyPreparationID(update.PreparationToPreserve),
				}
				if path := observed.recreation.PrivateFolder; path != "" {
					result.PreviousPreparation.Folder = &path
				}
			}
			return nil
		})
	if err != nil {
		return nil, copyUpdateReviewError(span, err)
	}
	return result, nil
}

// GetWorkingCopyUpdateFile opens a changed path from the saved pair of Git
// commits. The review remains readable after Drop until its hold is released.
func (c *ControlPlane) GetWorkingCopyUpdateFile(
	ctx context.Context, p *genhighbay.GetWorkingCopyUpdateFilePayload,
) (*genhighbay.FileChangeDetail, error) {
	if err := c.requireCopyUpdateOwner(ctx); err != nil {
		return nil, err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_working_copy_update_file")
	defer span.End()
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	update, err := c.savedCopyUpdate(string(p.UpdateID))
	if err != nil {
		return nil, copyUpdateReviewError(span, err)
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(string(p.File))
	path := string(raw)
	if err != nil || !validWorkingCopyPath(path) {
		return nil, genhighbay.MakeUnprocessable(errors.New("Select a file from the working copy update."))
	}
	comparison := c.copyUpdateComparison(update)
	available, err := copyUpdateCommitsAvailable(work, comparison)
	if err != nil {
		return nil, copyUpdateReviewError(span, err)
	}
	if !available {
		return nil, genhighbay.MakeCommitUnavailable(errors.New("A recorded commit is unavailable. Check the working copy again for its current recovery actions."))
	}
	file, changed, err := comparison.file(work, path)
	if err != nil {
		return nil, copyUpdateReviewError(span, err)
	}
	if !changed {
		return nil, genhighbay.MakeNotFound(errors.New("The recorded update does not change this file."))
	}
	if _, err := c.savedCopyUpdate(update.ID); err != nil {
		return nil, copyUpdateReviewError(span, err)
	}
	return &genhighbay.FileChangeDetail{Before: file.before, After: file.after, Patch: file.patch}, nil
}

// ResolveWorkingCopyUpdate applies only the owner-selected effect. Finishing
// a current update moves its branch. Restoring an obsolete update puts back
// the affected paths. Releasing a coherent copy or confirming that a deleted
// copy is gone clears its hold. Recreating a deleted folder installs its
// staged files and keeps the hold for review.
func (c *ControlPlane) ResolveWorkingCopyUpdate(
	ctx context.Context, p *genhighbay.ResolveWorkingCopyUpdatePayload,
) error {
	return c.resolveWorkingCopyUpdate(ctx, string(p.UpdateID), p.Resolution, nil)
}

// RetryWorkingCopyRecreation replaces the exact ambiguous preparation the
// owner reviewed with a new one while leaving the earlier folder in place.
func (c *ControlPlane) RetryWorkingCopyRecreation(
	ctx context.Context, p *genhighbay.RetryWorkingCopyRecreationPayload,
) error {
	return c.resolveWorkingCopyUpdate(ctx, string(p.UpdateID), "recreate", &p.PreparationID)
}

// resolveWorkingCopyUpdate keeps the working-copy turn shared by the initial
// recreation, an explicit retry, and the actions that release a hold.
func (c *ControlPlane) resolveWorkingCopyUpdate(
	ctx context.Context, id, resolution string, retry *genhighbay.WorkingCopyPreparationID,
) error {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.resolve_working_copy_update")
	defer span.End()
	err := c.inspectWorkingCopyUpdate(ctx, id,
		func(ctx context.Context, copy testwriter.WorkingCopy, update workingCopyUpdate, observed copyUpdateObservation) error {
			if err := c.resolveCopyUpdate(ctx, copy, update, observed, resolution, retry); err != nil {
				return err
			}
			if resolution == "recreate" || resolution == "release_deleted" {
				return nil
			}
			if update.Recreation.Stage != "" && update.PreparationToPreserve == "" &&
				observed.recreation.State == testwriter.CopyRecreationOriginal {
				c.cleanupUnusedCopyRecreation(ctx, span, update)
			}
			if update.Slot == testerCopySlot {
				select {
				case c.reportWake <- struct{}{}:
				default:
				}
			}
			return nil
		})
	if refusal, ok := requestErrorOwner(err).(*goa.ServiceError); ok && refusal.Name == "not_found" {
		return genhighbay.MakeConflict(errors.New("This working copy update is no longer open. Read the current project."))
	}
	return copyUpdateReviewError(span, err)
}

// resolveCopyUpdate checks availability under the card lock. Restore and
// recreate release it before writing files. The copy turn protects the hold.
func (c *ControlPlane) resolveCopyUpdate(
	ctx context.Context, copy testwriter.WorkingCopy, update workingCopyUpdate,
	observed copyUpdateObservation, resolution string, retry *genhighbay.WorkingCopyPreparationID,
) error {
	c.mu.Lock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	status, err := c.copyUpdateReviewStatus(ctx, state, update, observed)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	if resolution == "recreate" {
		c.mu.Unlock()
		if retry != nil {
			if status == "ready_to_recreate" && update.PreparationToPreserve != "" &&
				string(*retry) == update.PreparationToPreserve {
				return c.recreateCopyUpdate(ctx, update, observed.recreation.State)
			}
		} else if update.PreparationToPreserve == "" {
			installed := observed.recreation.State == testwriter.CopyRecreationInstalled &&
				observed.State != testwriter.CopyAdvanceMissingFolder && observed.State != testwriter.CopyAdvanceDifferentFolder
			if status == "ready_to_recreate" || installed {
				return c.recreateCopyUpdate(ctx, update, observed.recreation.State)
			}
		}
		return genhighbay.MakeConflict(errors.New("Open the current working copy review before trying to make a copy."))
	}
	if resolution == "restore" && status == "ready_to_restore" {
		c.mu.Unlock()
		return c.restoreCopyUpdate(ctx, copy, update, observed)
	}
	defer c.mu.Unlock()
	switch {
	case resolution == "finish" && status == "ready_to_finish":
		if err := copy.FinishCopyAdvance(ctx, update.inspectedAdvance(observed.recreation.State)); err != nil {
			return err
		}
	case resolution == "release" && status == "ready_to_release":
	case resolution == "release_deleted" && status == "ready_to_release_deleted":
	case resolution == "release_deleted":
		return genhighbay.MakeConflict(errors.New("Highbay kept this working copy update open."))
	default:
		return genhighbay.MakeConflict(errors.New("The working copy changed. Review its current state before choosing an action."))
	}
	return c.clearCopyUpdate(ctx, state, update)
}

// restoreCopyUpdate completes the admitted restoration even if the browser
// disconnects. It clears only the exact record after Git confirms the result.
func (c *ControlPlane) restoreCopyUpdate(
	ctx context.Context, copy testwriter.WorkingCopy, update workingCopyUpdate, observed copyUpdateObservation,
) error {
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), layoutReadTimeout)
	defer cancel()
	if err := copy.RestoreCopyAdvance(work, update.inspectedAdvance(observed.recreation.State), observed.State); err != nil {
		if errors.Is(err, testwriter.ErrCopyAdvanceChanged) {
			return genhighbay.MakeConflict(errors.New("The working copy changed. Review its current state before restoring files."))
		}
		return err
	}
	return (&workingCopyJournal{control: c, update: update}).Clear(work)
}

// inspectWorkingCopyUpdate authorizes the owner and binds the copy turn to
// the exact record before observing the branch's affected paths.
func (c *ControlPlane) inspectWorkingCopyUpdate(
	ctx context.Context, id string,
	visit func(context.Context, testwriter.WorkingCopy, workingCopyUpdate, copyUpdateObservation) error,
) error {
	if err := c.requireCopyUpdateOwner(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	update, err := c.savedCopyUpdate(id)
	if err != nil {
		return err
	}
	turn := c.copyUpdateTurn(update.Slot)
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
	default:
		return visit(ctx, testwriter.WorkingCopy{}, update, copyUpdateObservation{
			CopyAdvanceObservation: testwriter.CopyAdvanceObservation{State: testwriter.CopyAdvanceBusy},
		})
	}
	var observed copyUpdateObservation
	if update.Recreation.Stage != "" {
		observed.recreation, err = testwriter.InspectCopyRecreation(
			ctx, c.activeWorkspaceDir, update.role(), update.Advance, update.Recreation,
		)
		var changed *testwriter.MissingCopyError
		if errors.As(err, &changed) {
			observed.State = testwriter.CopyAdvanceMissingFolder
			observed.missing = changed.State
			// A preparation can be back at the role path even when its
			// registration is gone. Inspect the path before admitting release.
			if observed.missing == testwriter.MissingCopyRegistrationGone {
				observed.missing, err = testwriter.InspectMissingCopy(ctx, c.activeWorkspaceDir, update.role(), update.Advance)
				if err != nil {
					return err
				}
			}
			return visit(ctx, testwriter.WorkingCopy{}, update, observed)
		}
		if err != nil {
			return err
		}
	}
	copy, found, err := testwriter.OpenCopy(ctx, c.activeWorkspaceDir, update.role())
	switch {
	case errors.Is(err, testwriter.ErrFolderInUse):
		observed.State = testwriter.CopyAdvanceDifferentFolder
		return visit(ctx, copy, update, observed)
	case err != nil:
		return err
	case !found:
		if observed.recreation.State == testwriter.CopyRecreationInstalled {
			return visit(ctx, copy, update, copyUpdateObservation{
				CopyAdvanceObservation: testwriter.CopyAdvanceObservation{State: testwriter.CopyAdvanceBusy},
			})
		}
		observed.State = testwriter.CopyAdvanceMissingFolder
		observed.missing, err = testwriter.InspectMissingCopy(ctx, c.activeWorkspaceDir, update.role(), update.Advance)
	default:
		observed.CopyAdvanceObservation, err = copy.InspectCopyAdvance(ctx, update.inspectedAdvance(observed.recreation.State))
	}
	if err != nil {
		return err
	}
	return visit(ctx, copy, update, observed)
}

// requireCopyUpdateOwner protects inspection, file review, and resolution.
func (c *ControlPlane) requireCopyUpdateOwner(ctx context.Context) error {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return genhighbay.MakeForbidden(errors.New("Only the project owner can review a working copy update."))
	}
	return nil
}

// savedCopyUpdate selects the exact hold in the running project. Clearing a
// hold ends access through this ID even if the Git objects still exist.
func (c *ControlPlane) savedCopyUpdate(id string) (workingCopyUpdate, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return workingCopyUpdate{}, err
	}
	index := slices.IndexFunc(state.CopyUpdates, func(update workingCopyUpdate) bool { return update.ID == id })
	if index < 0 {
		return workingCopyUpdate{}, genhighbay.MakeNotFound(errors.New("This working copy update is no longer open."))
	}
	return state.CopyUpdates[index], nil
}

// copyUpdateComparison reads the immutable objects in the project repository,
// including when the working copy is busy, missing, or replaced.
func (c *ControlPlane) copyUpdateComparison(update workingCopyUpdate) committedFileComparison {
	return committedFileComparison{
		repo: c.activeWorkspaceDir, scratch: c.cards.dir,
		before: update.Advance.From, after: update.Advance.To,
	}
}

// copyUpdateCommitsAvailable distinguishes pruned commits from Git failures.
func copyUpdateCommitsAvailable(ctx context.Context, comparison committedFileComparison) (bool, error) {
	for _, commit := range []string{comparison.before, comparison.after} {
		if found, err := commitExists(ctx, comparison.repo, commit); err != nil || !found {
			return found, err
		}
	}
	return true, nil
}

// readCopyUpdateFiles reuses the comparison paths read by Git inspection.
// When inspection could not read the trees, the project objects still provide
// the same file evidence without opening or waiting on the role's checkout.
func (c *ControlPlane) readCopyUpdateFiles(
	ctx context.Context, update workingCopyUpdate, paths []string, offset int, result *genhighbay.WorkingCopyUpdateReview,
) error {
	visit := func(path string) {
		if !validWorkingCopyPath(path) {
			return
		}
		if result.TotalPaths >= offset && len(result.Files) < copyUpdatePageSize {
			result.Files = append(result.Files, &genhighbay.WorkingCopyUpdateFile{
				Key: gitPathKey(path), Name: workingCopyDisplayName(path),
			})
		}
		result.TotalPaths++
	}
	if paths != nil {
		result.ComparisonAvailable = true
		for _, path := range paths {
			visit(path)
		}
	} else {
		comparison := c.copyUpdateComparison(update)
		available, err := copyUpdateCommitsAvailable(ctx, comparison)
		if err != nil || !available {
			return err
		}
		result.ComparisonAvailable = true
		if err := comparison.visitPaths(ctx, func(change committedFileChange) bool {
			visit(change.path)
			return true
		}); err != nil {
			return err
		}
	}
	if end := offset + len(result.Files); end < result.TotalPaths {
		result.NextOffset = &end
	}
	return nil
}

// copyUpdateReviewStatus derives the same readiness in the inspection and
// each resolution. The caller holds the card lock.
func (c *ControlPlane) copyUpdateReviewStatus(
	ctx context.Context, state projectBuilds, update workingCopyUpdate, observed copyUpdateObservation,
) (string, error) {
	saved := state.copyUpdate(update.Slot)
	if saved == nil || *saved != update {
		return "", genhighbay.MakeNotFound(errors.New("This working copy update is no longer open."))
	}
	switch observed.State {
	case testwriter.CopyAdvanceOriginal, testwriter.CopyAdvanceFinished:
		return "ready_to_release", nil
	case testwriter.CopyAdvanceInstalled, testwriter.CopyAdvanceRestoreBlocked:
		current, err := c.copyUpdateCurrent(state, update)
		if err != nil {
			return "", err
		}
		if !current {
			if observed.State == testwriter.CopyAdvanceRestoreBlocked {
				return "restore_blocked", nil
			}
			return "ready_to_restore", nil
		}
		if state.Current.Paused || !state.Current.targetSetupAcceptsWork() {
			return "paused", nil
		}
		return "ready_to_finish", nil
	case testwriter.CopyAdvanceMissingFolder:
		if observed.missing == testwriter.MissingCopyRegistrationGone {
			return c.deletedCopyReviewStatus(ctx, state, update.Slot)
		}
		return missingCopyReviewStatus(observed.missing)
	case testwriter.CopyAdvanceDifferentFolder:
		return "copy_replaced", nil
	case testwriter.CopyAdvanceBusy:
		return "busy", nil
	case testwriter.CopyAdvanceIndexLocked:
		return "git_index_locked", nil
	case testwriter.CopyAdvanceEvidenceMissing:
		return "evidence_missing", nil
	default:
		return "mixed", nil
	}
}

// deletedCopyReviewStatus allows release once Git and the filesystem have
// confirmed the loss and no active assignment still depends on this folder.
// The owner can also release a copy during a stopped worker setup that will
// actually prepare it on retry. An old Tester report must stay held until its
// build ends so the checker cannot judge that report against a fresh copy.
// The caller holds the card lock.
func (c *ControlPlane) deletedCopyReviewStatus(ctx context.Context, state projectBuilds, slot int) (string, error) {
	build := state.Current
	if build == nil {
		return "ready_to_release_deleted", nil
	}
	assigned := build.Roles != buildRolesBuilderOnly && build.TestWriter.State != testsAccepted
	if slot != testerCopySlot {
		_, assigned = build.builderCopyDestination(slot)
	}
	if !assigned {
		return "ready_to_release_deleted", nil
	}
	open, _, _, err := c.observeTargetsInProject(ctx, c.activeWorkspaceDir, *build)
	if err != nil {
		return "", err
	}
	retryingSetup := build.TargetSetup.State == "stopped" && build.TargetSetup.Step == "prepare_workers" &&
		build.PendingBaseGen == nil && len(build.PendingTargets) == 0
	if open == nil || retryingSetup && (slot != testerCopySlot || build.ReportNumber == 0) {
		return "ready_to_release_deleted", nil
	}
	return "registration_gone", nil
}

// copyUpdateReviewError preserves business refusals and traces actual failures.
func copyUpdateReviewError(span trace.Span, err error) error {
	if err == nil || expectedRequestRefusal(err) {
		return err
	}
	recordBuildError(span, err, "read or resolve the working copy update")
	return genhighbay.MakeUnavailable(errors.New("Highbay could not read or save the working copy update. Review the copy again."))
}
