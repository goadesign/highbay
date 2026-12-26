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
		func(work context.Context, _ testwriter.WorkingCopy, update workingCopyUpdate, observed testwriter.CopyAdvanceObservation) error {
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
			status, err := c.copyUpdateReviewStatus(state, update, observed.State)
			if err != nil {
				return err
			}
			result.Status = status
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
// the affected paths. Releasing a coherent copy clears the hold.
func (c *ControlPlane) ResolveWorkingCopyUpdate(
	ctx context.Context, p *genhighbay.ResolveWorkingCopyUpdatePayload,
) error {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.resolve_working_copy_update")
	defer span.End()
	err := c.inspectWorkingCopyUpdate(ctx, string(p.UpdateID),
		func(ctx context.Context, copy testwriter.WorkingCopy, update workingCopyUpdate, observed testwriter.CopyAdvanceObservation) error {
			if err := c.resolveCopyUpdate(ctx, copy, update, observed.State, p.Resolution); err != nil {
				return err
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

// resolveCopyUpdate checks availability under the card lock. Restore releases
// that lock before writing files. The copy turn still protects the saved hold.
func (c *ControlPlane) resolveCopyUpdate(
	ctx context.Context, copy testwriter.WorkingCopy, update workingCopyUpdate,
	observed testwriter.CopyAdvanceState, resolution string,
) error {
	c.mu.Lock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	status, err := c.copyUpdateReviewStatus(state, update, observed)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	if resolution == "restore" && status == "ready_to_restore" {
		c.mu.Unlock()
		return c.restoreCopyUpdate(ctx, copy, update, observed)
	}
	defer c.mu.Unlock()
	switch {
	case resolution == "finish" && status == "ready_to_finish":
		if err := copy.FinishCopyAdvance(ctx, update.Advance); err != nil {
			return err
		}
	case resolution == "release" && status == "ready_to_release":
	default:
		return genhighbay.MakeConflict(errors.New("The working copy changed. Review its current state before choosing an action."))
	}
	return c.clearCopyUpdate(ctx, state, update)
}

// restoreCopyUpdate completes the admitted restoration even if the browser
// disconnects. It clears only the exact record after Git confirms the result.
func (c *ControlPlane) restoreCopyUpdate(
	ctx context.Context, copy testwriter.WorkingCopy, update workingCopyUpdate, observed testwriter.CopyAdvanceState,
) error {
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), layoutReadTimeout)
	defer cancel()
	if err := copy.RestoreCopyAdvance(work, update.Advance, observed); err != nil {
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
	visit func(context.Context, testwriter.WorkingCopy, workingCopyUpdate, testwriter.CopyAdvanceObservation) error,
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
		return visit(ctx, testwriter.WorkingCopy{}, update,
			testwriter.CopyAdvanceObservation{State: testwriter.CopyAdvanceBusy})
	}
	copy, found, err := testwriter.OpenCopy(ctx, c.activeWorkspaceDir, update.role())
	if err != nil {
		if errors.Is(err, testwriter.ErrFolderInUse) {
			return visit(ctx, copy, update, testwriter.CopyAdvanceObservation{State: testwriter.CopyAdvanceDifferentFolder})
		}
		return err
	}
	if !found {
		return visit(ctx, copy, update, testwriter.CopyAdvanceObservation{State: testwriter.CopyAdvanceMissingFolder})
	}
	observed, err := copy.InspectCopyAdvance(ctx, update.Advance)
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
	state projectBuilds, update workingCopyUpdate, observed testwriter.CopyAdvanceState,
) (string, error) {
	saved := state.copyUpdate(update.Slot)
	if saved == nil || *saved != update {
		return "", genhighbay.MakeNotFound(errors.New("This working copy update is no longer open."))
	}
	switch observed {
	case testwriter.CopyAdvanceOriginal, testwriter.CopyAdvanceFinished:
		return "ready_to_release", nil
	case testwriter.CopyAdvanceInstalled, testwriter.CopyAdvanceRestoreBlocked:
		current, err := c.copyUpdateCurrent(state, update)
		if err != nil {
			return "", err
		}
		if !current {
			if observed == testwriter.CopyAdvanceRestoreBlocked {
				return "restore_blocked", nil
			}
			return "ready_to_restore", nil
		}
		if state.Current.Paused || !state.Current.targetSetupAcceptsWork() {
			return "paused", nil
		}
		return "ready_to_finish", nil
	case testwriter.CopyAdvanceMissingFolder:
		return "copy_missing", nil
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

// copyUpdateReviewError preserves business refusals and traces actual failures.
func copyUpdateReviewError(span trace.Span, err error) error {
	if err == nil || expectedRequestRefusal(err) {
		return err
	}
	recordBuildError(span, err, "read or resolve the working copy update")
	return genhighbay.MakeUnavailable(errors.New("Highbay could not read or save the working copy update. Review the copy again."))
}
