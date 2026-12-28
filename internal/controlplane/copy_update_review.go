// This file lets the project owner inspect a held or offered working copy,
// open files from either its recorded branch update or its verified staged
// changes, and resolve the review against the exact review_version inspected.
package controlplane

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// copyUpdatePageSize keeps each file listing readable in the detail pane.
const copyUpdatePageSize = 50

// GetWorkingCopyUpdate shows the open review's available action, any earlier
// committed branch-update comparison (paged by page), any verified staged
// comparison available for restoration (paged independently by staged_page),
// any stopped attempt folder, and the review_version required by mutations.
// Reading never changes the working copy.
func (c *ControlPlane) GetWorkingCopyUpdate(
	ctx context.Context, p *genhighbay.GetWorkingCopyUpdatePayload,
) (*genhighbay.WorkingCopyUpdateReview, error) {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_working_copy_update")
	defer span.End()
	result := &genhighbay.WorkingCopyUpdateReview{Files: []*genhighbay.WorkingCopyUpdateFile{}}
	err := c.inspectWorkingCopyUpdate(ctx, string(p.UpdateID),
		func(
			work context.Context, _ testwriter.WorkingCopy, review copyUpdateReview,
			inspected workingCopyInspection,
		) error {
			update := review.workingCopyUpdate
			result.Status = inspected.status
			result.ReviewVersion = inspected.reviewVersion
			result.Reconciliation = inspected.reconciliation
			result.PreviousPreparation = inspected.previous
			if inspected.status == "branch_in_use" {
				if refusal := inspected.emptySlot.Refusal(); refusal != nil {
					result.BranchInUseReason = new(refusal.Error())
				}
			}

			if update.Setup != (setupCopyRecovery{}) {
				if p.Page != nil {
					return copyReviewChanged()
				}
			} else {
				if err := c.readBranchUpdatePage(work, update, inspected.advance.Paths, p.Page, result); err != nil {
					return err
				}
			}
			switch {
			case inspected.showSetupSrc:
				setupSource, err := c.readSetupSourcePage(work, review, inspected.missing, p.StagedPage)
				if err != nil {
					return err
				}
				result.SetupSource = setupSource
			case inspected.showPresentStaged:
				setupSource, err := c.readPresentStagedSourcePage(work, review, inspected.presentStaged, p.StagedPage)
				if err != nil {
					return err
				}
				result.SetupSource = setupSource
			case p.StagedPage != nil:
				return copyReviewChanged()
			}
			return nil
		})
	if err != nil {
		return nil, copyUpdateReviewError(span, err)
	}
	return result, nil
}

// GetWorkingCopyUpdateFile opens a listed path's two Git versions and diff.
// Keys without a version prefix open the immutable committed branch-update
// comparison without waiting on the copy turn; versioned keys open the
// verified staged comparison under the copy turn and refuse stale versions.
func (c *ControlPlane) GetWorkingCopyUpdateFile(
	ctx context.Context, p *genhighbay.GetWorkingCopyUpdateFilePayload,
) (*genhighbay.FileChangeDetail, error) {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_working_copy_update_file")
	defer span.End()
	raw, err := base64.RawURLEncoding.Strict().DecodeString(string(p.File))
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(errors.New("Select a file from the working copy review."))
	}
	first, second, versioned := strings.Cut(string(raw), "\x00")
	var result *genhighbay.FileChangeDetail
	err = c.withCopyUpdateReview(ctx, string(p.UpdateID),
		func(work context.Context, review copyUpdateReview) error {
			if !versioned {
				if review.Setup != (setupCopyRecovery{}) || !validWorkingCopyPath(first) {
					return genhighbay.MakeUnprocessable(errors.New("Select a file from the working copy review."))
				}
				var readErr error
				result, readErr = c.readBranchCopyUpdateFile(work, review.workingCopyUpdate, first)
				return readErr
			}
			if !cardFileDigestPattern.MatchString(first) || !validWorkingCopyPath(second) {
				return genhighbay.MakeUnprocessable(errors.New("Select a file from the working copy review."))
			}
			turn := c.copyUpdateTurn(review.Slot)
			select {
			case turn <- struct{}{}:
				defer func() { <-turn }()
			default:
				return copyReviewChanged()
			}
			var readErr error
			result, readErr = c.readStagedCopyFile(work, review, first, second)
			return readErr
		})
	return result, copyUpdateReviewError(span, err)
}

// ResolveWorkingCopyUpdate applies only the owner-selected action bound to
// p.ReviewVersion. Finishing moves a current verified branch update's ref;
// restoring reverses an obsolete verified update; releasing clears a verified
// clean copy, a moved setup copy, or a legacy hold (metadata-only, settling an
// exact matching Tester report when indicated); release_deleted clears a hold
// whose folder and Git registration are both gone.
func (c *ControlPlane) ResolveWorkingCopyUpdate(
	ctx context.Context, p *genhighbay.ResolveWorkingCopyUpdatePayload,
) error {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.resolve_working_copy_update")
	defer span.End()
	err := c.inspectWorkingCopyUpdate(ctx, string(p.UpdateID),
		func(
			work context.Context, copy testwriter.WorkingCopy, review copyUpdateReview,
			inspected workingCopyInspection,
		) error {
			if inspected.busy || inspected.reviewVersion != p.ReviewVersion {
				return copyReviewChanged()
			}
			update := review.workingCopyUpdate
			if update.Setup != (setupCopyRecovery{}) {
				return c.resolveSetupCopy(work, review, inspected, p.Resolution)
			}
			if err := c.resolveBranchCopyUpdate(work, copy, update, inspected, p.Resolution); err != nil {
				return err
			}
			if p.Resolution != "release_deleted" && update.Slot == testerCopySlot && update.Advance.RegistrationID != "" {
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

// resolveBranchCopyUpdate applies finish, restore, release, or release_deleted
// to a saved branch-update hold (verified or legacy). Legacy holds allow
// metadata-only release or release_deleted and never touch Git or files.
func (c *ControlPlane) resolveBranchCopyUpdate(
	ctx context.Context, copy testwriter.WorkingCopy, update workingCopyUpdate,
	inspected workingCopyInspection, resolution string,
) error {
	if update.Advance.RegistrationID == "" {
		return c.resolveLegacyBranchUpdate(ctx, update, inspected, resolution)
	}
	if resolution == "restore" && inspected.status == "ready_to_restore" {
		return c.restoreCopyUpdate(ctx, copy, update, inspected.advance.State)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	saved := state.copyUpdate(update.Slot)
	if saved == nil || *saved != update {
		return copyReviewChanged()
	}
	currentDep, err := c.slotBuildDependency(ctx, c.activeWorkspaceDir, state, update.Slot, update.ID)
	if err != nil {
		return err
	}
	if currentDep != inspected.dep || currentDep.testerCheckActive {
		return copyReviewChanged()
	}
	switch {
	case resolution == "finish" && inspected.status == "ready_to_finish":
		current, err := c.copyUpdateCurrent(state, update)
		if err != nil {
			return err
		}
		if !current || state.Current.Paused || !state.Current.targetSetupAcceptsWork() {
			return copyReviewChanged()
		}
		if err := copy.FinishCopyAdvance(ctx, update.Advance); err != nil {
			return err
		}
	case resolution == "release" && inspected.status == "ready_to_release":
	case resolution == "release_deleted" && inspected.status == "ready_to_release_deleted":
		nowSlot, err := testwriter.InspectEmptySlot(
			ctx, c.activeWorkspaceDir, update.role(), emptySlotBranch(currentDep, update),
		)
		if err != nil {
			return err
		}
		if nowSlot != inspected.emptySlot {
			return genhighbay.MakeConflict(errors.New("The working copy changed. Review it again before releasing it."))
		}
	case resolution == "release_deleted":
		return genhighbay.MakeConflict(errors.New("Highbay kept this working copy update open."))
	default:
		return genhighbay.MakeConflict(errors.New("The working copy changed. Review its current state before choosing an action."))
	}
	return c.clearCopyUpdate(ctx, state, update)
}

// resolveLegacyBranchUpdate clears a legacy hold (saved without a
// RegistrationID) using metadata only, leaving Git and all earlier files
// untouched. When status is ready_to_release_report_again, the same atomic
// save marks only that exact pending Tester report Could not run, retaining
// its saved coverage statements, and gives the Tester its assignment again.
func (c *ControlPlane) resolveLegacyBranchUpdate(
	ctx context.Context, update workingCopyUpdate, inspected workingCopyInspection, resolution string,
) error {
	reportAgain := false
	switch {
	case resolution == "release" && inspected.status == "ready_to_release":
	case resolution == "release" && inspected.status == "ready_to_release_report_again":
		reportAgain = true
	case resolution == "release_deleted" && inspected.status == "ready_to_release_deleted":
	case resolution == "release_deleted":
		return genhighbay.MakeConflict(errors.New("Highbay kept this working copy update open."))
	default:
		return genhighbay.MakeConflict(errors.New("The working copy changed. Review its current state before choosing an action."))
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	saved := state.copyUpdate(update.Slot)
	if saved == nil || *saved != update {
		return copyReviewChanged()
	}
	currentDep, err := c.slotBuildDependency(ctx, c.activeWorkspaceDir, state, update.Slot, update.ID)
	if err != nil {
		return err
	}
	if currentDep != inspected.dep || currentDep.testerCheckActive {
		return copyReviewChanged()
	}
	nowCurrent, err := testwriter.InspectCurrentCopy(ctx, c.activeWorkspaceDir, update.role())
	if err != nil || nowCurrent != inspected.current {
		if err != nil && !errors.Is(err, testwriter.ErrCopyInspectionIncomplete) {
			return err
		}
		return genhighbay.MakeConflict(errors.New("The working copy changed. Review it again before releasing it."))
	}
	if nowCurrent.State == testwriter.CurrentCopyMissing {
		nowSlot, err := testwriter.InspectEmptySlot(
			ctx, c.activeWorkspaceDir, update.role(), emptySlotBranch(currentDep, update),
		)
		if err != nil {
			return err
		}
		if nowSlot != inspected.emptySlot {
			return genhighbay.MakeConflict(errors.New("The working copy changed. Review it again before releasing it."))
		}
	}
	if reportAgain {
		same, err := c.copyUpdateCurrent(state, update)
		if err != nil {
			return err
		}
		if !same || state.Current == nil || state.Current.TestWriter.State != testsReported {
			return copyReviewChanged()
		}
		// The report is settled as could not run and the Tester gets its
		// assignment again, unread, so Highbay wakes it for a new report.
		// Admission refuses the old report until the Tester reads the
		// reissue (ReportTestsFinished).
		state.Current.TestWriter = testWriterAssignment{
			State:              testsReadyToResubmit,
			CheckedAt:          time.Now().UTC(),
			CoverageStatements: state.Current.TestWriter.CoverageStatements,
			Reason:             "Highbay released the folder without proof that it was the original working copy for this report.",
		}
	}
	return c.clearCopyUpdate(ctx, state, update)
}

// restoreCopyUpdate completes the admitted reversal of an obsolete verified
// branch update even if the browser disconnects. It clears only the exact hold
// after Git confirms the restored files.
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

// withCopyUpdateReview authorizes the project owner and selects the open
// review under workspaceMu.RLock.
func (c *ControlPlane) withCopyUpdateReview(
	ctx context.Context, id string, visit func(context.Context, copyUpdateReview) error,
) error {
	if err := c.requireCopyUpdateOwner(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.RLock()
	state, err := c.cards.loadProjectBuilds()
	var review copyUpdateReview
	if err == nil {
		review, err = c.findWorkingCopyReview(ctx, c.activeWorkspaceDir, state, id)
	}
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	return visit(ctx, review)
}

// inspectWorkingCopyUpdate authorizes the owner, acquires the slot's copy
// turn, runs the unified review inspection, and passes its results to visit.
func (c *ControlPlane) inspectWorkingCopyUpdate(
	ctx context.Context, id string,
	visit func(context.Context, testwriter.WorkingCopy, copyUpdateReview, workingCopyInspection) error,
) error {
	return c.withCopyUpdateReview(ctx, id, func(work context.Context, review copyUpdateReview) error {
		turn := c.copyUpdateTurn(review.Slot)
		select {
		case turn <- struct{}{}:
			defer func() { <-turn }()
		default:
			busy := workingCopyInspection{busy: true, status: "busy"}
			busy.reviewVersion = buildCopyReviewVersion(review, busy)
			return visit(work, testwriter.WorkingCopy{}, review, busy)
		}
		copy, inspected, err := c.inspectWorkingCopyReview(work, review)
		if err != nil {
			return err
		}
		return visit(work, copy, review, inspected)
	})
}

// readBranchUpdatePage populates the earlier committed branch-update file
// comparison on result using the independent page token.
func (c *ControlPlane) readBranchUpdatePage(
	ctx context.Context, update workingCopyUpdate, paths []string,
	page *genhighbay.WorkingCopyReviewPage, result *genhighbay.WorkingCopyUpdateReview,
) error {
	version := copyReviewVersion("branch", update.ID, update.Advance.From, update.Advance.To)
	offset, err := copyReviewOffset(page, version)
	if err != nil {
		return err
	}
	pager := copyPageState{files: []*genhighbay.WorkingCopyUpdateFile{}, offset: offset}
	available := false
	if paths != nil {
		available = true
		for _, path := range paths {
			pager.addPath("", path)
		}
	} else {
		comparison := c.copyUpdateComparison(update)
		var checkErr error
		available, checkErr = copyUpdateCommitsAvailable(ctx, comparison)
		if checkErr != nil {
			return checkErr
		}
		if available {
			if err := comparison.visitPaths(ctx, func(change committedFileChange) bool {
				pager.addPath("", change.path)
				return true
			}); err != nil {
				return err
			}
		}
	}
	if err := pager.finish(available, version); err != nil {
		return err
	}
	result.Files = pager.files
	result.ComparisonAvailable = available
	result.Offset = pager.offset
	result.TotalPaths = pager.totalPaths
	result.PreviousPage = pager.prevPage
	result.NextPage = pager.nextPage
	return nil
}

// readBranchCopyUpdateFile serves the immutable committed comparison even when
// the checkout is currently missing, busy, or replaced.
func (c *ControlPlane) readBranchCopyUpdateFile(
	ctx context.Context, update workingCopyUpdate, path string,
) (*genhighbay.FileChangeDetail, error) {
	comparison := c.copyUpdateComparison(update)
	available, err := copyUpdateCommitsAvailable(ctx, comparison)
	if err != nil {
		return nil, err
	}
	if !available {
		return nil, genhighbay.MakeCommitUnavailable(errors.New("A recorded commit is unavailable. Check the working copy again for its current recovery actions."))
	}
	file, changed, err := comparison.file(ctx, path)
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, genhighbay.MakeNotFound(errors.New("The recorded update does not change this file."))
	}
	if _, err := c.savedCopyUpdate(update.ID); err != nil {
		return nil, err
	}
	return &genhighbay.FileChangeDetail{Before: file.before, After: file.after, Patch: file.patch}, nil
}

// requireCopyUpdateOwner protects inspection, file review, restoration, and resolution.
func (c *ControlPlane) requireCopyUpdateOwner(ctx context.Context) error {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return genhighbay.MakeForbidden(errors.New("Only the project owner can review a working copy update."))
	}
	return nil
}

// savedCopyUpdate selects the exact hold in the running project.
func (c *ControlPlane) savedCopyUpdate(id string) (workingCopyUpdate, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return workingCopyUpdate{}, err
	}
	update := state.copyUpdateByID(id)
	if update == nil {
		return workingCopyUpdate{}, genhighbay.MakeNotFound(errors.New("This working copy update is no longer open."))
	}
	return *update, nil
}

// copyUpdateComparison reads the immutable committed objects in the project
// repository, including when the working copy is busy, missing, or replaced.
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

// copyUpdateReviewError preserves business refusals and traces actual failures.
func copyUpdateReviewError(span trace.Span, err error) error {
	if err == nil || expectedRequestRefusal(err) {
		return err
	}
	recordBuildError(span, err, "read or resolve the working copy update")
	return genhighbay.MakeUnavailable(errors.New("Highbay could not read or save the working copy update. Review the copy again."))
}
