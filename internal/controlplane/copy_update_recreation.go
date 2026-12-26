// This file owns the saved decisions before and after publishing a
// reconstructed working copy. Git inspection and file writes belong to
// testwriter, and every effect here keeps the copy turn held.
package controlplane

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// recoverUnverifiedCopyPreparations assigns review IDs to recorded older
// preparations before requests and the report worker start. Their saved
// location helps the owner find files without authorizing any Git operation.
func (c *ControlPlane) recoverUnverifiedCopyPreparations(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	changed := false
	for i := range state.CopyUpdates {
		update := &state.CopyUpdates[i]
		if update.Advance.RegistrationID == "" && update.Recreation.Stage != "" && update.PreparationToPreserve == "" {
			update.PreparationToPreserve = newOperationID()
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return c.cards.commitProjectBuilds(ctx, state)
}

// inspectedAdvance lets review recognize the exact published folder if the
// process stopped before it could save that folder as the held checkout.
func (update workingCopyUpdate) inspectedAdvance(state testwriter.CopyRecreationState) testwriter.CopyAdvance {
	advance := update.Advance
	if update.Recreation.Stage != "" && update.PreparationToPreserve == "" &&
		state == testwriter.CopyRecreationInstalled {
		advance.Folder = update.Recreation.Folder
	}
	return advance
}

// recreateCopyUpdate saves the private stage before filling it. Publication
// creates the missing checkout without moving its branch. The copy stays held
// for a fresh review once the exact new directory is recorded.
func (c *ControlPlane) recreateCopyUpdate(
	ctx context.Context, update workingCopyUpdate, observed testwriter.CopyRecreationState,
) error {
	life, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	stopOnClose := context.AfterFunc(c.serverCtx, stop)
	defer stopOnClose()
	if c.serverCtx.Err() != nil {
		stop()
	}
	work, cancel := c.buildStartDeadline(life)
	defer cancel()
	if err := work.Err(); err != nil {
		return err
	}

	if update.Recreation.Stage == "" || update.PreparationToPreserve != "" ||
		observed == testwriter.CopyRecreationLost {
		stage, err := testwriter.ClaimCopyRecreation(work, c.activeWorkspaceDir, update.role(), update.Advance)
		if err != nil {
			return copyRecreationError(err)
		}
		claimed := update
		claimed.Recreation = stage
		claimed.PreparationToPreserve = ""
		if err := c.saveCopyRecreation(work, update, claimed); err != nil {
			return err
		}
		update = claimed
		observed = testwriter.CopyRecreationPrivate
	}
	if observed != testwriter.CopyRecreationInstalled {
		state, err := testwriter.RecreateCopy(work, c.activeWorkspaceDir, update.role(), update.Advance, update.Recreation)
		if errors.Is(err, testwriter.ErrCopyRecreationChanged) {
			blocked := update
			blocked.PreparationToPreserve = newOperationID()
			if err := c.saveCopyRecreation(work, update, blocked); err != nil {
				return err
			}
			return genhighbay.MakeConflict(errors.New("Highbay stopped because it could not verify the files from this attempt. Review the last attempt before trying again."))
		}
		if err != nil {
			return copyRecreationError(err)
		}
		if state != testwriter.CopyRecreationInstalled {
			return genhighbay.MakeConflict(errors.New("The working copy path changed. Review it again before recreating the copy."))
		}
	}

	published := update
	published.Advance.Folder = update.Recreation.Folder
	published.Recreation = testwriter.CopyRecreation{}
	return c.saveCopyRecreation(work, update, published)
}

// saveCopyRecreation advances just the same hold while preserving changes to
// the current build or other holds that happened during the Git operations.
func (c *ControlPlane) saveCopyRecreation(ctx context.Context, before, after workingCopyUpdate) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	saved := state.copyUpdate(before.Slot)
	if saved == nil || *saved != before {
		return genhighbay.MakeConflict(errors.New("This working copy update changed. Read the current project."))
	}
	*saved = after
	return c.cards.commitProjectBuilds(ctx, state)
}

// cleanupUnusedCopyRecreation releases a stage that became unnecessary when
// the original came back. A stage with unverified files stays where it is.
func (c *ControlPlane) cleanupUnusedCopyRecreation(ctx context.Context, span trace.Span, update workingCopyUpdate) {
	err := testwriter.RemoveCopyRecreation(ctx, c.activeWorkspaceDir, update.role(), update.Advance, update.Recreation)
	var changed *testwriter.MissingCopyError
	if errors.As(err, &changed) || errors.Is(err, testwriter.ErrCopyRecreationChanged) {
		span.AddEvent("kept the prepared folder because it could not be verified for removal")
	} else if err != nil {
		recordBuildError(span, err, "remove the unused working copy preparation")
	}
}

// missingCopyReviewStatus explains which condition enables the owner's next
// action after the registered checkout folder could not be opened.
func missingCopyReviewStatus(state testwriter.MissingCopyState) (string, error) {
	switch state {
	case testwriter.MissingCopyRecreatable:
		return "ready_to_recreate", nil
	case testwriter.MissingCopyPresent:
		return "copy_replaced", nil
	case testwriter.MissingCopyRegistrationChanged:
		return "registration_changed", nil
	case testwriter.MissingCopyRegistrationUnverified:
		return "registration_unverified", nil
	case testwriter.MissingCopyRegistrationLocked:
		return "registration_locked", nil
	case testwriter.MissingCopyIndexLocked:
		return "git_index_locked", nil
	case testwriter.MissingCopyBranchChanged, testwriter.MissingCopyStagedStateUnavailable:
		return "staged_state_unusable", nil
	case testwriter.MissingCopyUnsupportedLocation:
		return "recreation_unsupported", nil
	default:
		return "", fmt.Errorf("no working copy review status for missing copy state %d", state)
	}
}

// copyRecreationError maps changed Git evidence to a refusal that asks the
// owner to read the new condition without treating it as a server failure.
func copyRecreationError(err error) error {
	var changed *testwriter.MissingCopyError
	if !errors.As(err, &changed) {
		return err
	}
	switch changed.State {
	case testwriter.MissingCopyUnsupportedLocation:
		return genhighbay.MakeConflict(errors.New("Highbay cannot safely put a new working copy at this location. Return the original folder if you have it."))
	case testwriter.MissingCopyStagedStateUnavailable:
		return genhighbay.MakeConflict(errors.New("Highbay could not verify the staged files. Return the original folder if you have it, then check again."))
	default:
		return genhighbay.MakeConflict(errors.New("The working copy changed. Review its current state before recreating it."))
	}
}
