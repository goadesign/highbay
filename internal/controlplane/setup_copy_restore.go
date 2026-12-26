// This file owns deliberate restoration of a missing working copy from Git's
// current verified staging state for setup offers, accepted setup holds, legacy
// holds, and verified branch-update holds.
package controlplane

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// RestoreMissingWorkingCopy accepts one exact reviewed Git staging state and
// restores the missing working copy into its registered slot path.
//
// Lock and atomicity contract:
//   - workspaceMu.RLock and the slot's copy turn are held for the whole request.
//   - ClaimCopyRestoration and file checkout run outside c.mu so card reads are
//     not blocked by disk I/O, using a server-owned deadline (context.WithoutCancel
//     linked to c.serverCtx) so accepted writes finish even if the browser closes.
//   - testwriter calls the publish callback only after every restored entry in
//     the private folder matches the verified index. Inside publish, Highbay
//     acquires c.mu.Lock, re-verifies the saved hold and slotBuildDependency
//     before calling rename(), executes the atomic non-replacing rename, and
//     commits either auto-release or post-publish hold state under the same c.mu
//     hold. If rename() succeeds and commitProjectBuilds fails, the folder is on
//     disk and the next inspection or startup recovery reconciles the saved hold.
//   - Auto-release (outcome "released") applies ONLY to a missing_setup_copy
//     hold when the restored source is on a local branch (Source.Branch != ""),
//     has no staged edits (!Source.StagedEdits), has no active Tester check or
//     pending Tester report, and matches the active build's expected branch when
//     the slot is assigned. Build setup remains stopped even on "released".
//   - Restored staged edits, detached commits, branch mismatches, and all
//     branch_update holds (verified or legacy) stay held (outcome "held").
func (c *ControlPlane) RestoreMissingWorkingCopy(
	ctx context.Context, p *genhighbay.RestoreMissingWorkingCopyPayload,
) (*genhighbay.RestoreMissingWorkingCopyResult, error) {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.restore_missing_working_copy")
	defer span.End()
	var outcome string
	err := c.inspectWorkingCopyUpdate(ctx, string(p.UpdateID),
		func(
			work context.Context, _ testwriter.WorkingCopy, review copyUpdateReview,
			inspected workingCopyInspection,
		) error {
			if inspected.busy || inspected.status != "ready_to_recreate" ||
				!inspected.showSetupSrc || inspected.missing.State != testwriter.MissingCopyRecreatable ||
				inspected.reviewVersion != p.ReviewVersion {
				return copyReviewChanged()
			}
			// The project server owns accepted writes even if the browser closes.
			write, cancel := c.copyRecreationDeadline(work)
			defer cancel()

			update := review.workingCopyUpdate
			if review.offered {
				var err error
				update, err = c.acceptSetupCopyReview(write, review, inspected.dep)
				if err != nil {
					return err
				}
			}
			var err error
			outcome, err = c.runMissingCopyRestoration(write, update, inspected.dep, inspected.missing)
			return err
		})
	if refusal, ok := requestErrorOwner(err).(*goa.ServiceError); ok && refusal.Name == "not_found" {
		err = copyReviewChanged()
	}
	if err != nil {
		return nil, copyUpdateReviewError(span, err)
	}
	return &genhighbay.RestoreMissingWorkingCopyResult{Outcome: outcome}, nil
}

// runMissingCopyRestoration claims a fresh private folder under the common Git
// directory, persists its CopyPreparation before writing files, runs op.Restore
// with the atomic publish callback, and always closes open handles without
// deleting any folder.
func (c *ControlPlane) runMissingCopyRestoration(
	ctx context.Context, update workingCopyUpdate, dep slotBuildDependency, reviewed testwriter.MissingCopyObservation,
) (string, error) {
	workspace := c.activeWorkspaceDir
	role := update.role()

	op, err := testwriter.ClaimCopyRestoration(ctx, workspace, role, reviewed)
	if err != nil {
		return "", copyRecreationError(err)
	}
	defer func() {
		if closeErr := op.Close(); closeErr != nil {
			recordBuildError(trace.SpanFromContext(ctx), closeErr, "close working copy restoration handles")
		}
	}()

	prep := op.Record()
	claimed := update
	claimed.Preparation = prep
	claimed.Recreation = testwriter.CopyRecreation{}
	claimed.PreparationToPreserve = ""
	if err := c.saveCopyRecreation(ctx, update, claimed); err != nil {
		return "", err
	}
	update = claimed

	outcome := "held"
	state, err := op.Restore(ctx, func(rename func() error) error {
		return c.publishRestoredWorkingCopy(ctx, update, dep, prep, rename, &outcome)
	})
	if state != testwriter.CopyRecreationInstalled {
		// Any stopped attempt that did not publish preserves its preparation ID
		// so the owner sees where the private folder lives (or that it is gone).
		blocked := update
		blocked.PreparationToPreserve = newOperationID()
		if saveErr := c.saveCopyRecreation(context.WithoutCancel(ctx), update, blocked); saveErr != nil {
			return "", saveErr
		}
		if errors.Is(err, testwriter.ErrCopyRecreationChanged) {
			return "", genhighbay.MakeConflict(errors.New("Highbay stopped because it could not verify the files from this attempt. Review the last attempt before trying again."))
		}
		if err != nil {
			return "", copyRecreationError(err)
		}
		return "", copyReviewChanged()
	}
	if err != nil {
		return "", copyRecreationError(err)
	}
	return outcome, nil
}

// publishRestoredWorkingCopy serializes final build-dependency revalidation,
// the non-replacing folder rename, and post-publish build-record update under
// one c.mu lock hold while the caller already holds workspaceMu.RLock and the
// slot's copy turn.
func (c *ControlPlane) publishRestoredWorkingCopy(
	ctx context.Context, update workingCopyUpdate, dep slotBuildDependency,
	prep testwriter.CopyPreparation, rename func() error, outcome *string,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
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
	if currentDep != dep || currentDep.testerCheckActive {
		return copyReviewChanged()
	}
	if err := rename(); err != nil {
		return err
	}

	// Only a missing_setup_copy restored strictly clean onto the active build's
	// expected local branch (with no staged edits, active check, or pending
	// report) releases automatically; build setup remains stopped.
	if shouldAutoReleaseRestoredCopy(update, currentDep, prep.Source) {
		if build := state.Current; build != nil && build.TargetSetup.CopyHoldID == update.ID {
			build.TargetSetup.CopyHoldID = ""
			build.TargetSetup.Reason = "The working copy was restored and released. Retry build setup to continue."
		}
		if err := c.clearCopyUpdate(ctx, state, update); err != nil {
			return err
		}
		*outcome = "released"
		return nil
	}

	// Keep the copy held and clear the now-published preparation record. For a
	// verified branch update, rebind Advance.Folder only when both
	// Registration and RegistrationID still match the recorded original copy.
	if saved.Setup == (setupCopyRecovery{}) && saved.Advance.RegistrationID != "" &&
		prep.Registration == saved.Advance.Registration && prep.RegistrationID == saved.Advance.RegistrationID {
		saved.Advance.Folder = prep.Folder
	}
	saved.Preparation = testwriter.CopyPreparation{}
	if err := c.cards.commitProjectBuilds(ctx, state); err != nil {
		return err
	}
	*outcome = "held"
	return nil
}

// shouldAutoReleaseRestoredCopy encodes the strict post-publish release rule.
func shouldAutoReleaseRestoredCopy(
	update workingCopyUpdate, dep slotBuildDependency, source testwriter.CopySource,
) bool {
	if update.Setup == (setupCopyRecovery{}) {
		return false
	}
	if source.Branch == "" || source.StagedEdits {
		return false
	}
	if dep.testerCheckActive {
		return false
	}
	if update.Slot == testerCopySlot && dep.active && dep.testsState == testsReported {
		return false
	}
	if dep.active && dep.assigned && dep.expectedBranch != "" && source.Branch != dep.expectedBranch {
		return false
	}
	return true
}

// resolveSetupCopy clears an offered or accepted setup working copy review
// after verifying its live state and review_version. It never touches Git or
// deletes files, and build setup stays stopped until the owner retries it.
func (c *ControlPlane) resolveSetupCopy(
	ctx context.Context, review copyUpdateReview, inspected workingCopyInspection, resolution string,
) error {
	switch resolution {
	case "release":
		if inspected.status != "ready_to_release" && inspected.status != "ready_to_release_moved" {
			return copyReviewChanged()
		}
	case "release_deleted":
		if inspected.status != "ready_to_release_deleted" {
			return copyReviewChanged()
		}
	default:
		return copyReviewChanged()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	currentReview, err := c.findWorkingCopyReview(ctx, c.activeWorkspaceDir, state, review.ID)
	if err != nil {
		return err
	}
	if currentReview != review {
		return copyReviewChanged()
	}
	currentDep, err := c.slotBuildDependency(ctx, c.activeWorkspaceDir, state, review.Slot, review.ID)
	if err != nil {
		return err
	}
	if currentDep != inspected.dep || currentDep.testerCheckActive {
		return copyReviewChanged()
	}
	// Re-verify live filesystem state under the lock before clearing the review.
	nowCurrent, err := testwriter.InspectCurrentCopy(ctx, c.activeWorkspaceDir, review.role())
	if err != nil || nowCurrent != inspected.current {
		if err != nil && !errors.Is(err, testwriter.ErrCopyInspectionIncomplete) {
			return err
		}
		return copyReviewChanged()
	}
	if nowCurrent.State == testwriter.CurrentCopyMissing {
		nowSlot, err := testwriter.InspectEmptySlot(
			ctx, c.activeWorkspaceDir, review.role(), emptySlotBranch(currentDep, review.workingCopyUpdate),
		)
		if err != nil {
			return err
		}
		if nowSlot != inspected.emptySlot {
			return copyReviewChanged()
		}
	}

	if review.offered {
		state.Current.TargetSetup.CopyOffer = setupCopyOffer{}
		state.Current.TargetSetup.Reason = "The working copy review is complete. Retry build setup to continue."
		return c.cards.commitProjectBuilds(ctx, state)
	}
	if build := state.Current; build != nil && build.TargetSetup.CopyHoldID == review.ID {
		build.TargetSetup.CopyHoldID = ""
		build.TargetSetup.Reason = "The working copy review is complete. Retry build setup to continue."
	}
	return c.clearCopyUpdate(ctx, state, review.workingCopyUpdate)
}
