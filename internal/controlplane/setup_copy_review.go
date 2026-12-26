// This file inspects working copy reviews, builds the unified review_version
// digest, pages staged and committed file comparisons independently, and reads
// staged Git file versions.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// workingCopyInspection holds every Git and saved-build fact observed for
	// one working copy review while the copy turn is held, together with the
	// derived status, reconciliation, previous preparation, and review_version.
	workingCopyInspection struct {
		dep               slotBuildDependency
		updateCurrent     bool
		pausedOrSetup     bool
		busy              bool
		advance           testwriter.CopyAdvanceObservation
		current           testwriter.CurrentCopyObservation
		missing           testwriter.MissingCopyObservation
		presentStaged     testwriter.StagedCopyObservation
		emptySlot         testwriter.EmptySlotObservation
		location          testwriter.RegistrationLocation
		tipRelation       testwriter.CopyTipRelation
		status            string
		reconciliation    *genhighbay.WorkingCopyReconciliation
		previous          *genhighbay.WorkingCopyPreparation
		showSetupSrc      bool
		showPresentStaged bool
		reviewVersion     genhighbay.WorkingCopyReviewVersion
	}

	// copyPageState tracks one independent paginated file list (either the
	// earlier committed comparison or the live staged comparison).
	copyPageState struct {
		files      []*genhighbay.WorkingCopyUpdateFile
		offset     int
		totalPaths int
		prevPage   *genhighbay.WorkingCopyReviewPage
		nextPage   *genhighbay.WorkingCopyReviewPage
	}
)

// inspectWorkingCopyReview reads the live checkout, registration, stopped
// preparation, and active build dependency for any open review (setup offer,
// accepted setup hold, legacy branch hold, or verified branch hold) without
// modifying Git or disk state. The caller holds workspaceMu.RLock and the
// slot's copy turn.
func (c *ControlPlane) inspectWorkingCopyReview(
	ctx context.Context, review copyUpdateReview,
) (testwriter.WorkingCopy, workingCopyInspection, error) {
	workspace := c.activeWorkspaceDir
	update := review.workingCopyUpdate

	c.mu.RLock()
	state, err := c.cards.loadProjectBuilds()
	var (
		dep           slotBuildDependency
		updateCurrent bool
		pausedOrSetup bool
	)
	if err == nil {
		var current copyUpdateReview
		current, err = c.findWorkingCopyReview(ctx, workspace, state, review.ID)
		if err == nil && current != review {
			err = genhighbay.MakeNotFound(errors.New("This working copy review is no longer open."))
		}
		if err == nil {
			dep, err = c.slotBuildDependency(ctx, workspace, state, update.Slot, review.ID)
		}
		if err == nil && update.Setup == (setupCopyRecovery{}) {
			updateCurrent, err = c.copyUpdateCurrent(state, update)
			pausedOrSetup = state.Current != nil && (state.Current.Paused || !state.Current.targetSetupAcceptsWork())
		}
	}
	c.mu.RUnlock()
	if err != nil {
		return testwriter.WorkingCopy{}, workingCopyInspection{}, err
	}

	inspected := workingCopyInspection{
		dep:           dep,
		updateCurrent: updateCurrent,
		pausedOrSetup: pausedOrSetup,
	}
	previous, err := c.inspectPreviousPreparation(ctx, workspace, update)
	if err != nil {
		return testwriter.WorkingCopy{}, workingCopyInspection{}, err
	}
	inspected.previous = previous

	switch {
	case update.Setup != (setupCopyRecovery{}):
		err = c.inspectSetupReviewState(ctx, workspace, review, &inspected)
		if err != nil {
			return testwriter.WorkingCopy{}, workingCopyInspection{}, err
		}
		inspected.reviewVersion = buildCopyReviewVersion(review, inspected)
		return testwriter.WorkingCopy{}, inspected, nil
	case update.Advance.RegistrationID == "":
		err = c.inspectLegacyBranchReviewState(ctx, workspace, review, &inspected)
		if err != nil {
			return testwriter.WorkingCopy{}, workingCopyInspection{}, err
		}
		inspected.reviewVersion = buildCopyReviewVersion(review, inspected)
		return testwriter.WorkingCopy{}, inspected, nil
	default:
		copy, err := c.inspectVerifiedBranchReviewState(ctx, workspace, review, &inspected)
		if err != nil {
			return testwriter.WorkingCopy{}, workingCopyInspection{}, err
		}
		inspected.reviewVersion = buildCopyReviewVersion(review, inspected)
		return copy, inspected, nil
	}
}

// inspectPreviousPreparation locates any stopped attempt folder read-only.
// Highbay never moves or deletes this folder; its presence or absence is bound
// into review_version so consent is never inferred from a stale view.
func (c *ControlPlane) inspectPreviousPreparation(
	ctx context.Context, workspace string, update workingCopyUpdate,
) (*genhighbay.WorkingCopyPreparation, error) {
	if update.PreparationToPreserve == "" {
		return nil, nil
	}
	previous := &genhighbay.WorkingCopyPreparation{
		ID: genhighbay.WorkingCopyPreparationID(update.PreparationToPreserve),
	}
	role := update.role()
	switch {
	case update.Preparation.Stage != "":
		obs, err := testwriter.InspectCopyPreparation(ctx, workspace, role, update.Preparation)
		if err != nil {
			var missingErr *testwriter.MissingCopyError
			if !errors.As(err, &missingErr) {
				return nil, err
			}
		} else if obs.PrivateFolder != "" {
			previous.Folder = new(obs.PrivateFolder)
		}
	case update.Recreation.Stage != "":
		folder, found, err := testwriter.RecordedStage(ctx, workspace, role, update.Recreation.Stage)
		if err != nil {
			return nil, err
		}
		if found && folder != "" {
			previous.Folder = new(folder)
		}
	}
	return previous, nil
}

// inspectSetupReviewState classifies a build-setup missing-copy offer or hold.
func (c *ControlPlane) inspectSetupReviewState(
	ctx context.Context, workspace string, review copyUpdateReview, inspected *workingCopyInspection,
) error {
	update := review.workingCopyUpdate
	role := update.role()
	dep := inspected.dep

	current, err := testwriter.InspectCurrentCopy(ctx, workspace, role)
	if errors.Is(err, testwriter.ErrCopyInspectionIncomplete) {
		inspected.status = "inspection_incomplete"
		return nil
	}
	if err != nil {
		return err
	}
	inspected.current = current

	switch current.State {
	case testwriter.CurrentCopyMissing:
		missing, err := testwriter.InspectMissingCopy(ctx, workspace, role)
		if err != nil {
			return err
		}
		inspected.missing = missing
		switch missing.State {
		case testwriter.MissingCopyRecreatable:
			inspected.showSetupSrc = true
			if dep.testerCheckActive {
				inspected.status = "waiting_for_tester_check"
			} else if update.Slot == testerCopySlot && dep.active && dep.testsState == testsReported {
				inspected.status = "needs_reconciliation"
				inspected.reconciliation = &genhighbay.WorkingCopyReconciliation{
					Reason: "different_report", Paths: []string{},
				}
			} else {
				inspected.status = "ready_to_recreate"
			}
		case testwriter.MissingCopyRegistrationGone:
			emptySlot, err := testwriter.InspectEmptySlot(ctx, workspace, role, emptySlotBranch(dep, update))
			if err != nil {
				return err
			}
			inspected.emptySlot = emptySlot
			switch emptySlot.State {
			case testwriter.EmptySlotBranchElsewhere:
				inspected.status = "branch_in_use"
			case testwriter.EmptySlotOccupied:
				inspected.status = "copy_replaced"
			case testwriter.EmptySlotRegistered:
				inspected.status = "registration_changed"
			default:
				if dep.testerCheckActive {
					inspected.status = "waiting_for_tester_check"
					return nil
				}
				if !dep.canReleaseDeleted(update.Slot) {
					inspected.status = "registration_gone"
					return nil
				}
				// Guidance only: device and inode never prove the external
				// registration is the original copy.
				loc, err := testwriter.LocateRegistration(ctx, workspace, role, update.Setup.Registration)
				if err != nil {
					return err
				}
				inspected.location = loc
				if loc == testwriter.RegistrationElsewhere {
					inspected.status = "ready_to_release_moved"
				} else {
					inspected.status = "ready_to_release_deleted"
				}
			}
		default:
			status, err := missingCopyReviewStatus(missing.State)
			if err != nil {
				return err
			}
			inspected.status = status
		}
		return nil

	case testwriter.CurrentCopyNotLinked:
		inspected.status = "copy_replaced"
		return nil
	case testwriter.CurrentCopyLocked:
		inspected.status = "registration_locked"
		return nil
	case testwriter.CurrentCopyBusy:
		inspected.status = "busy"
		return nil
	case testwriter.CurrentCopyChanged:
		return c.inspectPresentChangedStaged(ctx, workspace, role, current, inspected)
	case testwriter.CurrentCopyClean:
		if dep.testerCheckActive {
			inspected.status = "waiting_for_tester_check"
			return nil
		}
		if dep.active && dep.assigned && dep.expectedBranch != "" && current.Branch != dep.expectedBranch {
			inspected.status = "needs_reconciliation"
			inspected.reconciliation = &genhighbay.WorkingCopyReconciliation{
				Reason: "other_branch", Branch: new(current.Branch), Paths: []string{},
			}
			return nil
		}
		if update.Slot == testerCopySlot && dep.active && dep.testsState == testsReported {
			inspected.status = "needs_reconciliation"
			inspected.reconciliation = &genhighbay.WorkingCopyReconciliation{
				Reason: "different_report", Paths: []string{},
			}
			return nil
		}
		inspected.status = "ready_to_release"
		return nil
	default:
		inspected.status = "inspection_incomplete"
		return nil
	}
}

// inspectLegacyBranchReviewState inspects an older hold saved without a
// RegistrationID. Release is metadata-only and never touches Git; restoring a
// missing folder uses current staging with separate confirmation and keeps the
// hold open. Every blocked condition names an actionable reason.
func (c *ControlPlane) inspectLegacyBranchReviewState(
	ctx context.Context, workspace string, review copyUpdateReview, inspected *workingCopyInspection,
) error {
	update := review.workingCopyUpdate
	role := update.role()
	dep := inspected.dep

	current, err := testwriter.InspectCurrentCopy(ctx, workspace, role)
	if errors.Is(err, testwriter.ErrCopyInspectionIncomplete) {
		inspected.status = "inspection_incomplete"
		return nil
	}
	if err != nil {
		return err
	}
	inspected.current = current

	switch current.State {
	case testwriter.CurrentCopyNotLinked:
		inspected.status = "copy_replaced"
		return nil
	case testwriter.CurrentCopyLocked:
		inspected.status = "registration_locked"
		return nil
	case testwriter.CurrentCopyBusy:
		inspected.status = "busy"
		return nil
	case testwriter.CurrentCopyChanged:
		return c.inspectPresentChangedStaged(ctx, workspace, role, current, inspected)
	case testwriter.CurrentCopyMissing:
		emptySlot, err := testwriter.InspectEmptySlot(ctx, workspace, role, emptySlotBranch(dep, update))
		if err != nil {
			return err
		}
		inspected.emptySlot = emptySlot
		switch emptySlot.State {
		case testwriter.EmptySlotOccupied:
			inspected.status = "copy_replaced"
		case testwriter.EmptySlotBranchElsewhere:
			inspected.status = "branch_in_use"
		case testwriter.EmptySlotRegistered:
			missing, err := testwriter.InspectMissingCopy(ctx, workspace, role)
			if err != nil {
				return err
			}
			inspected.missing = missing
			switch missing.State {
			case testwriter.MissingCopyRecreatable:
				inspected.showSetupSrc = true
				if dep.testerCheckActive {
					inspected.status = "waiting_for_tester_check"
				} else {
					inspected.status = "ready_to_recreate"
				}
			case testwriter.MissingCopyRegistrationGone:
				if dep.testerCheckActive {
					inspected.status = "waiting_for_tester_check"
				} else if dep.canReleaseDeleted(update.Slot) {
					inspected.status = "ready_to_release_deleted"
				} else {
					inspected.status = "registration_gone"
				}
			default:
				status, err := missingCopyReviewStatus(missing.State)
				if err != nil {
					return err
				}
				inspected.status = status
			}
		default:
			if dep.testerCheckActive {
				inspected.status = "waiting_for_tester_check"
			} else if dep.canReleaseDeleted(update.Slot) {
				inspected.status = "ready_to_release_deleted"
			} else {
				inspected.status = "registration_gone"
			}
		}
		return nil

	case testwriter.CurrentCopyClean:
		if dep.testerCheckActive {
			inspected.status = "waiting_for_tester_check"
			return nil
		}
		// Check the active build's expected branch first so a successor build
		// expecting its own branch never treats an older branch as ready.
		if dep.active && dep.assigned && dep.expectedBranch != "" && current.Branch != dep.expectedBranch {
			inspected.status = "needs_reconciliation"
			inspected.reconciliation = &genhighbay.WorkingCopyReconciliation{
				Reason: "other_branch", Branch: new(current.Branch), Paths: []string{},
			}
			return nil
		}
		if current.Branch == update.Advance.Branch {
			rel, err := testwriter.RelateCopyTip(ctx, workspace, current.Tip, update.Advance)
			if err != nil {
				return err
			}
			inspected.tipRelation = rel
			if dep.active && dep.assigned {
				switch rel {
				case testwriter.CopyTipAfterRecorded:
					inspected.status = "needs_reconciliation"
					inspected.reconciliation = &genhighbay.WorkingCopyReconciliation{
						Reason: "later_commits", Branch: new(current.Branch), Paths: []string{},
					}
					return nil
				case testwriter.CopyTipUnrelated:
					inspected.status = "needs_reconciliation"
					inspected.reconciliation = &genhighbay.WorkingCopyReconciliation{
						Reason: "unrelated_commits", Branch: new(current.Branch), Paths: []string{},
					}
					return nil
				}
			}
		}
		if update.Slot == testerCopySlot && dep.active && dep.testsState == testsReported {
			if inspected.updateCurrent {
				inspected.status = "ready_to_release_report_again"
			} else {
				inspected.status = "needs_reconciliation"
				inspected.reconciliation = &genhighbay.WorkingCopyReconciliation{
					Reason: "different_report", Paths: []string{},
				}
			}
			return nil
		}
		inspected.status = "ready_to_release"
		return nil
	default:
		inspected.status = "inspection_incomplete"
		return nil
	}
}

// inspectVerifiedBranchReviewState inspects a branch-update hold that carries
// a verified RegistrationID.
func (c *ControlPlane) inspectVerifiedBranchReviewState(
	ctx context.Context, workspace string, review copyUpdateReview, inspected *workingCopyInspection,
) (testwriter.WorkingCopy, error) {
	update := review.workingCopyUpdate
	role := update.role()
	dep := inspected.dep

	copy, found, err := testwriter.OpenCopy(ctx, workspace, role)
	switch {
	case errors.Is(err, testwriter.ErrFolderInUse):
		inspected.advance = testwriter.CopyAdvanceObservation{State: testwriter.CopyAdvanceDifferentFolder}
		inspected.status = "copy_replaced"
		return testwriter.WorkingCopy{}, nil
	case err != nil:
		return testwriter.WorkingCopy{}, err
	case !found:
		inspected.advance = testwriter.CopyAdvanceObservation{State: testwriter.CopyAdvanceMissingFolder}
		missing, err := testwriter.InspectMissingCopy(ctx, workspace, role)
		if err != nil {
			return testwriter.WorkingCopy{}, err
		}
		inspected.missing = missing
		switch missing.State {
		case testwriter.MissingCopyRegistrationGone:
			emptySlot, err := testwriter.InspectEmptySlot(ctx, workspace, role, emptySlotBranch(dep, update))
			if err != nil {
				return testwriter.WorkingCopy{}, err
			}
			inspected.emptySlot = emptySlot
			switch emptySlot.State {
			case testwriter.EmptySlotBranchElsewhere:
				inspected.status = "branch_in_use"
			case testwriter.EmptySlotOccupied:
				inspected.status = "copy_replaced"
			case testwriter.EmptySlotRegistered:
				inspected.status = "registration_changed"
			default:
				if dep.testerCheckActive {
					inspected.status = "waiting_for_tester_check"
				} else if dep.canReleaseDeleted(update.Slot) {
					inspected.status = "ready_to_release_deleted"
				} else {
					inspected.status = "registration_gone"
				}
			}
		case testwriter.MissingCopyRecreatable:
			// Rebind and restore for a verified branch update only when the
			// registration and its ID still match the update's original copy.
			if missing.Registration != update.Advance.Registration ||
				missing.RegistrationID != update.Advance.RegistrationID {
				inspected.status = "registration_changed"
				return testwriter.WorkingCopy{}, nil
			}
			inspected.showSetupSrc = true
			if dep.testerCheckActive {
				inspected.status = "waiting_for_tester_check"
			} else {
				inspected.status = "ready_to_recreate"
			}
		default:
			status, err := missingCopyReviewStatus(missing.State)
			if err != nil {
				return testwriter.WorkingCopy{}, err
			}
			inspected.status = status
		}
		return testwriter.WorkingCopy{}, nil
	}

	advance, err := copy.InspectCopyAdvance(ctx, update.Advance)
	if err != nil {
		return testwriter.WorkingCopy{}, err
	}
	inspected.advance = advance

	switch advance.State {
	case testwriter.CopyAdvanceOriginal, testwriter.CopyAdvanceFinished:
		if dep.testerCheckActive {
			inspected.status = "waiting_for_tester_check"
		} else {
			inspected.status = "ready_to_release"
		}
	case testwriter.CopyAdvanceInstalled, testwriter.CopyAdvanceRestoreBlocked:
		if !inspected.updateCurrent {
			if advance.State == testwriter.CopyAdvanceRestoreBlocked {
				inspected.status = "restore_blocked"
			} else if dep.testerCheckActive {
				inspected.status = "waiting_for_tester_check"
			} else {
				inspected.status = "ready_to_restore"
			}
		} else if inspected.pausedOrSetup {
			inspected.status = "paused"
		} else if dep.testerCheckActive {
			inspected.status = "waiting_for_tester_check"
		} else {
			inspected.status = "ready_to_finish"
		}
	case testwriter.CopyAdvanceDifferentFolder:
		inspected.status = "copy_replaced"
	case testwriter.CopyAdvanceBusy:
		inspected.status = "busy"
	case testwriter.CopyAdvanceIndexLocked:
		inspected.status = "git_index_locked"
	case testwriter.CopyAdvanceEvidenceMissing:
		inspected.status = "evidence_missing"
	default:
		inspected.status = "mixed"
	}
	return copy, nil
}

// inspectPresentChangedStaged classifies a present changed copy and, when
// changes can include staged entries (changed files or a detached commit),
// reads Git's index safely without opening working-tree, ignored, or linked
// files. A locked or unreadable index never produces a false "no changes".
func (c *ControlPlane) inspectPresentChangedStaged(
	ctx context.Context, workspace string, role testwriter.Role,
	current testwriter.CurrentCopyObservation, inspected *workingCopyInspection,
) error {
	reconciliation, err := reconciliationFromCurrentCopy(current)
	if err != nil {
		return err
	}
	inspected.status = "needs_reconciliation"
	inspected.reconciliation = reconciliation
	if current.Reason != testwriter.CopyChangeFiles && current.Reason != testwriter.CopyChangeDetached {
		return nil
	}
	staged, err := testwriter.InspectCurrentCopyStaged(ctx, workspace, role)
	if err != nil {
		return err
	}
	inspected.presentStaged = staged
	switch staged.State {
	case testwriter.StagedCopyReadable:
		inspected.showPresentStaged = true
	case testwriter.StagedCopyIndexLocked:
		inspected.status = "git_index_locked"
		inspected.reconciliation = nil
	case testwriter.StagedCopyRegistrationLocked:
		inspected.status = "registration_locked"
		inspected.reconciliation = nil
	case testwriter.StagedCopyNotLinked:
		inspected.status = "copy_replaced"
		inspected.reconciliation = nil
	case testwriter.StagedCopyUnreadable:
		// Keep needs_reconciliation with showPresentStaged false so the review
		// directs the owner to the local folder without claiming zero staged edits.
	}
	return nil
}

// reconciliationFromCurrentCopy maps InspectCurrentCopy's first failing check
// to the structured reconciliation reason and display-escaped example path.
// InspectCurrentCopy sets one of the four reasons on every changed copy, so
// this mapping reports any other value as an error, never as a reason.
func reconciliationFromCurrentCopy(
	current testwriter.CurrentCopyObservation,
) (*genhighbay.WorkingCopyReconciliation, error) {
	rec := &genhighbay.WorkingCopyReconciliation{Paths: []string{}}
	switch current.Reason {
	case testwriter.CopyChangeDetached:
		rec.Reason = "unkept_commit"
	case testwriter.CopyChangeFiles:
		rec.Reason = "changed_files"
	case testwriter.CopyChangeIgnored:
		rec.Reason = "ignored_files"
	case testwriter.CopyChangeUnchecked:
		rec.Reason = "unchecked_files"
	default:
		return nil, fmt.Errorf("the working copy check reported a change without a known reason (%d)", current.Reason)
	}
	if current.ExamplePath != "" {
		rec.Paths = append(rec.Paths, workingCopyDisplayName(current.ExamplePath))
	}
	return rec, nil
}

// readSetupSourcePage builds the independently paged setup_source section from
// Git's current verified staging state.
func (c *ControlPlane) readSetupSourcePage(
	ctx context.Context, review copyUpdateReview, missing testwriter.MissingCopyObservation,
	stagedPage *genhighbay.WorkingCopyReviewPage,
) (*genhighbay.WorkingCopySetupSource, error) {
	source := missing.Source
	version := stagedComparisonVersion(review.ID, missing)
	offset, err := copyReviewOffset(stagedPage, version)
	if err != nil {
		return nil, err
	}
	pager := copyPageState{files: []*genhighbay.WorkingCopyUpdateFile{}, offset: offset}
	err = testwriter.VisitCopyStagedChanges(ctx, c.activeWorkspaceDir, review.role(), source,
		func(change testwriter.StagedCopyChange) bool {
			pager.addPath(version, change.Path)
			return true
		})
	if err != nil {
		return nil, copyRecreationError(err)
	}
	if err := pager.finish(true, version); err != nil {
		return nil, err
	}
	out := &genhighbay.WorkingCopySetupSource{
		Commit:       source.Head,
		StagedEdits:  source.StagedEdits,
		Files:        pager.files,
		Offset:       pager.offset,
		TotalPaths:   pager.totalPaths,
		PreviousPage: pager.prevPage,
		NextPage:     pager.nextPage,
	}
	if source.Branch != "" {
		out.Branch = new(source.Branch)
	}
	return out, nil
}

// readPresentStagedSourcePage builds the independently paged staged-changes
// section for a present linked copy in needs_reconciliation without reading
// working-tree files.
func (c *ControlPlane) readPresentStagedSourcePage(
	ctx context.Context, review copyUpdateReview, staged testwriter.StagedCopyObservation,
	stagedPage *genhighbay.WorkingCopyReviewPage,
) (*genhighbay.WorkingCopySetupSource, error) {
	source := staged.Source
	version := presentStagedComparisonVersion(review.ID, staged)
	offset, err := copyReviewOffset(stagedPage, version)
	if err != nil {
		return nil, err
	}
	pager := copyPageState{files: []*genhighbay.WorkingCopyUpdateFile{}, offset: offset}
	if source.StagedEdits {
		err = testwriter.VisitCurrentCopyStagedChanges(ctx, c.activeWorkspaceDir, review.role(), staged,
			func(change testwriter.StagedCopyChange) bool {
				pager.addPath(version, change.Path)
				return true
			})
		if err != nil {
			return nil, copyRecreationError(err)
		}
	}
	if err := pager.finish(true, version); err != nil {
		return nil, err
	}
	out := &genhighbay.WorkingCopySetupSource{
		Commit:       source.Head,
		StagedEdits:  source.StagedEdits,
		Files:        pager.files,
		Offset:       pager.offset,
		TotalPaths:   pager.totalPaths,
		PreviousPage: pager.prevPage,
		NextPage:     pager.nextPage,
	}
	if source.Branch != "" {
		out.Branch = new(source.Branch)
	}
	return out, nil
}

// readStagedCopyFile opens one path from the verified staged comparison bound
// to the exact staged comparison version the owner listed, covering both
// missing-copy and present-copy staged reviews with distinct version keys and
// before/after Git-state rechecks.
func (c *ControlPlane) readStagedCopyFile(
	ctx context.Context, review copyUpdateReview, version, path string,
) (*genhighbay.FileChangeDetail, error) {
	workspace := c.activeWorkspaceDir
	role := review.role()

	var (
		selected testwriter.StagedCopyChange
		recheck  func() error
	)
	missing, err := testwriter.InspectMissingCopy(ctx, workspace, role)
	if err != nil {
		return nil, err
	}
	if missing.State == testwriter.MissingCopyRecreatable &&
		string(stagedComparisonVersion(review.ID, missing)) == version {
		err = testwriter.VisitCopyStagedChanges(ctx, workspace, role, missing.Source,
			func(change testwriter.StagedCopyChange) bool {
				if change.Path != path {
					return true
				}
				selected = change
				return false
			})
		if err != nil {
			return nil, copyRecreationError(err)
		}
		recheck = func() error {
			afterMissing, checkErr := testwriter.InspectMissingCopy(ctx, workspace, role)
			if checkErr != nil {
				return checkErr
			}
			if afterMissing != missing {
				return copyReviewChanged()
			}
			return nil
		}
	} else {
		staged, err := testwriter.InspectCurrentCopyStaged(ctx, workspace, role)
		if err != nil {
			return nil, err
		}
		if staged.State != testwriter.StagedCopyReadable || !staged.Source.StagedEdits ||
			string(presentStagedComparisonVersion(review.ID, staged)) != version {
			return nil, copyReviewChanged()
		}
		err = testwriter.VisitCurrentCopyStagedChanges(ctx, workspace, role, staged,
			func(change testwriter.StagedCopyChange) bool {
				if change.Path != path {
					return true
				}
				selected = change
				return false
			})
		if err != nil {
			return nil, copyRecreationError(err)
		}
		recheck = func() error {
			afterStaged, checkErr := testwriter.InspectCurrentCopyStaged(ctx, workspace, role)
			if checkErr != nil {
				return checkErr
			}
			if afterStaged != staged {
				return copyReviewChanged()
			}
			return nil
		}
	}
	if selected.Path == "" {
		return nil, genhighbay.MakeNotFound(errors.New("The reviewed staged files do not change this path."))
	}
	before, err := readStagedFileVersion(ctx, workspace, selected.BeforeMode, selected.BeforeOID)
	if err != nil {
		return nil, err
	}
	after, err := readStagedFileVersion(ctx, workspace, selected.AfterMode, selected.AfterOID)
	if err != nil {
		return nil, err
	}
	patch, err := compareFileVersions(ctx, c.cards.dir, before, after)
	if err != nil {
		return nil, err
	}
	if err := recheck(); err != nil {
		return nil, err
	}
	// Recheck that the review itself is still open before returning file text.
	c.mu.RLock()
	state, loadErr := c.cards.loadProjectBuilds()
	if loadErr == nil {
		var current copyUpdateReview
		current, loadErr = c.findWorkingCopyReview(ctx, workspace, state, review.ID)
		if loadErr == nil && current != review {
			loadErr = copyReviewChanged()
		}
	}
	c.mu.RUnlock()
	if loadErr != nil {
		return nil, loadErr
	}
	return &genhighbay.FileChangeDetail{Before: before.fileText(), After: after.fileText(), Patch: patch}, nil
}

// readStagedFileVersion sizes an immutable Git blob before applying the same
// display and omission limits as the committed branch-update reader.
func readStagedFileVersion(ctx context.Context, repo, mode, oid string) (fileVersion, error) {
	leaf := committedLeaf{committedTreeEntry: committedTreeEntry{mode: mode, oid: oid}}
	if leaf.regular() {
		size, err := runGitRead(ctx, repo, "cat-file", "-s", oid)
		if err != nil {
			return fileVersion{}, err
		}
		leaf.size, err = strconv.ParseInt(strings.TrimSpace(string(size)), 10, 64)
		if err != nil || leaf.size < 0 {
			return fileVersion{}, errors.New("Git did not report a valid staged file size")
		}
	}
	return readCommittedFileVersion(ctx, repo, leaf)
}

// buildCopyReviewVersion computes one SHA-256 digest binding every saved hold
// field, active build and Tester dependency, live Git observation, derived
// status, reconciliation, and stopped-attempt visibility (present or absent).
func buildCopyReviewVersion(
	review copyUpdateReview, inspected workingCopyInspection,
) genhighbay.WorkingCopyReviewVersion {
	u := review.workingCopyUpdate
	dep := inspected.dep
	var prevID, prevFolder string
	if inspected.previous != nil {
		prevID = string(inspected.previous.ID)
		if inspected.previous.Folder != nil {
			prevFolder = *inspected.previous.Folder
		}
	}
	var recReason, recBranch, recPaths string
	if inspected.reconciliation != nil {
		recReason = inspected.reconciliation.Reason
		if inspected.reconciliation.Branch != nil {
			recBranch = *inspected.reconciliation.Branch
		}
		recPaths = strings.Join(inspected.reconciliation.Paths, "\x1f")
	}
	var branchInUseReason string
	if refusal := inspected.emptySlot.Refusal(); refusal != nil {
		branchInUseReason = refusal.Error()
	}
	return copyReviewVersion(
		"review",
		u.ID, strconv.FormatBool(review.offered), strconv.Itoa(u.Slot),
		strconv.Itoa(u.BuildNumber), u.AttemptID, u.TargetID, u.Base,
		strconv.Itoa(u.ReportNumber), u.TestsState,
		u.Advance.Branch, u.Advance.From, u.Advance.To,
		strconv.FormatUint(u.Advance.Folder.Device, 10), strconv.FormatUint(u.Advance.Folder.Inode, 10),
		strconv.FormatUint(u.Advance.Registration.Device, 10), strconv.FormatUint(u.Advance.Registration.Inode, 10),
		u.Advance.RegistrationID,
		strconv.FormatUint(u.Setup.Registration.Device, 10), strconv.FormatUint(u.Setup.Registration.Inode, 10),
		u.Setup.RegistrationID, u.Setup.ServiceKey,
		u.Preparation.Stage, strconv.FormatUint(u.Preparation.Folder.Device, 10), strconv.FormatUint(u.Preparation.Folder.Inode, 10),
		u.Recreation.Stage, strconv.FormatUint(u.Recreation.Folder.Device, 10), strconv.FormatUint(u.Recreation.Folder.Inode, 10),
		u.PreparationToPreserve,
		strconv.FormatBool(dep.active), strconv.Itoa(dep.buildNumber), dep.attemptID, dep.targetID,
		strconv.FormatBool(dep.assigned), dep.expectedBranch,
		strconv.FormatBool(dep.retryingSetup), strconv.FormatBool(dep.stoppedForReview),
		strconv.Itoa(dep.reportNumber), dep.testsState, strconv.FormatBool(dep.testerCheckActive),
		strconv.FormatBool(inspected.updateCurrent), strconv.FormatBool(inspected.pausedOrSetup),
		strconv.FormatBool(inspected.busy),
		strconv.Itoa(int(inspected.advance.State)),
		strconv.Itoa(int(inspected.current.State)), inspected.current.Branch, inspected.current.Tip,
		strconv.Itoa(int(inspected.current.Reason)), inspected.current.ExamplePath,
		strconv.Itoa(int(inspected.missing.State)),
		strconv.FormatUint(inspected.missing.Registration.Device, 10), strconv.FormatUint(inspected.missing.Registration.Inode, 10),
		inspected.missing.RegistrationID,
		inspected.missing.Source.Branch, inspected.missing.Source.Head, inspected.missing.Source.Index,
		strconv.FormatBool(inspected.missing.Source.StagedEdits),
		strconv.Itoa(int(inspected.presentStaged.State)),
		strconv.FormatUint(inspected.presentStaged.Registration.Device, 10), strconv.FormatUint(inspected.presentStaged.Registration.Inode, 10),
		inspected.presentStaged.RegistrationID,
		inspected.presentStaged.Source.Branch, inspected.presentStaged.Source.Head, inspected.presentStaged.Source.Index,
		strconv.FormatBool(inspected.presentStaged.Source.StagedEdits),
		strconv.Itoa(int(inspected.emptySlot.State)), branchInUseReason,
		strconv.Itoa(int(inspected.location)),
		strconv.Itoa(int(inspected.tipRelation)),
		inspected.status, recReason, recBranch, recPaths,
		prevID, prevFolder,
	)
}

// stagedComparisonVersion binds staged_page tokens and staged file keys to the
// exact verified Git staging state of a missing copy.
func stagedComparisonVersion(
	reviewID string, missing testwriter.MissingCopyObservation,
) genhighbay.WorkingCopyReviewVersion {
	return copyReviewVersion(
		"staged",
		reviewID,
		strconv.FormatUint(missing.Registration.Device, 10),
		strconv.FormatUint(missing.Registration.Inode, 10),
		missing.RegistrationID,
		missing.Source.Branch,
		missing.Source.Head,
		missing.Source.Index,
		strconv.FormatBool(missing.Source.StagedEdits),
	)
}

// presentStagedComparisonVersion binds staged_page tokens and staged file keys
// to the exact verified Git staging state of a present linked copy, using a
// distinct domain tag so missing-copy and present-copy keys never cross.
func presentStagedComparisonVersion(
	reviewID string, staged testwriter.StagedCopyObservation,
) genhighbay.WorkingCopyReviewVersion {
	return copyReviewVersion(
		"present-staged",
		reviewID,
		strconv.FormatUint(staged.Registration.Device, 10),
		strconv.FormatUint(staged.Registration.Inode, 10),
		staged.RegistrationID,
		staged.Source.Branch,
		staged.Source.Head,
		staged.Source.Index,
		strconv.FormatBool(staged.Source.StagedEdits),
	)
}

// copyReviewVersion hashes length-prefixed parts into a 64-hex SHA-256 token.
func copyReviewVersion(parts ...string) genhighbay.WorkingCopyReviewVersion {
	var b strings.Builder
	for _, part := range parts {
		b.WriteString(strconv.Itoa(len(part)))
		b.WriteByte(':')
		b.WriteString(part)
		b.WriteByte(0)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return genhighbay.WorkingCopyReviewVersion(hex.EncodeToString(sum[:]))
}

// copyReviewOffset refuses a page token from a different review or comparison.
func copyReviewOffset(
	key *genhighbay.WorkingCopyReviewPage, version genhighbay.WorkingCopyReviewVersion,
) (int, error) {
	if key == nil {
		return 0, nil
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(string(*key))
	saved, position, _ := strings.Cut(string(decoded), ":")
	offset, numberErr := strconv.Atoi(position)
	if err != nil || saved != string(version) || numberErr != nil || offset < 0 {
		return 0, copyReviewChanged()
	}
	return offset, nil
}

// addPath counts each addressable path and keeps only entries in the requested page.
func (p *copyPageState) addPath(version genhighbay.WorkingCopyReviewVersion, path string) {
	if !validWorkingCopyPath(path) {
		return
	}
	if p.totalPaths >= p.offset && len(p.files) < copyUpdatePageSize {
		p.files = append(p.files, &genhighbay.WorkingCopyUpdateFile{
			Key: copyReviewFileKey(version, path), Name: workingCopyDisplayName(path),
		})
	}
	p.totalPaths++
}

// finish validates the requested page offset and builds bidirectional page tokens.
func (p *copyPageState) finish(available bool, version genhighbay.WorkingCopyReviewVersion) error {
	if p.offset > 0 && (!available || p.offset >= p.totalPaths) {
		return copyReviewChanged()
	}
	token := func(offset int) *genhighbay.WorkingCopyReviewPage {
		raw := base64.RawURLEncoding.EncodeToString([]byte(string(version) + ":" + strconv.Itoa(offset)))
		return new(genhighbay.WorkingCopyReviewPage(raw))
	}
	if p.offset > 0 {
		p.prevPage = token(max(0, p.offset-copyUpdatePageSize))
	}
	if end := p.offset + len(p.files); end < p.totalPaths {
		p.nextPage = token(end)
	}
	return nil
}

// copyReviewFileKey encodes an exact Git path key. Staged entries carry their
// staged comparison version before a NUL separator; committed branch-update
// entries carry the raw path bytes alone.
func copyReviewFileKey(
	version genhighbay.WorkingCopyReviewVersion, path string,
) genhighbay.WorkingCopyReviewFileKey {
	if version != "" {
		path = string(version) + "\x00" + path
	}
	return genhighbay.WorkingCopyReviewFileKey(gitPathKey(path))
}

// copyReviewChanged returns the conflict refusal directing the owner to reopen
// the current first page of the review.
func copyReviewChanged() error {
	return genhighbay.MakeConflict(errors.New("The working copy review changed. Open its current first page."))
}
