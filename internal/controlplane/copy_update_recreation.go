// This file owns startup reconciliation of stopped working copy preparations,
// build-record persistence helpers for restoration attempts, and error mapping
// for missing-copy inspections.
package controlplane

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// recoverStoppedCopyPreparations reconciles saved restoration attempts before
// requests and background workers start. A preparation already published at
// the role path clears its preparation record (and rebinds a verified
// branch update's folder identity when its registration and ID match). Any
// unpublished preparation or older saved recreation receives a review ID so
// restarts never resume writing into or removing earlier folders.
func (c *ControlPlane) recoverStoppedCopyPreparations(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return err
	}
	changed := false
	for i := range state.CopyUpdates {
		update := &state.CopyUpdates[i]
		if update.PreparationToPreserve != "" {
			continue
		}
		switch {
		case update.Preparation.Stage != "":
			obs, inspectErr := testwriter.InspectCopyPreparation(
				ctx, c.activeWorkspaceDir, update.role(), update.Preparation,
			)
			if inspectErr == nil && obs.State == testwriter.CopyRecreationInstalled {
				if update.Setup == (setupCopyRecovery{}) && update.Advance.RegistrationID != "" &&
					update.Preparation.Registration == update.Advance.Registration &&
					update.Preparation.RegistrationID == update.Advance.RegistrationID {
					update.Advance.Folder = update.Preparation.Folder
				}
				update.Preparation = testwriter.CopyPreparation{}
				changed = true
				continue
			}
			if inspectErr != nil {
				recordBuildError(trace.SpanFromContext(ctx), inspectErr, "inspect a stopped working copy preparation during startup")
			}
			update.PreparationToPreserve = newOperationID()
			changed = true
		case update.Recreation.Stage != "":
			update.PreparationToPreserve = newOperationID()
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return c.cards.commitProjectBuilds(ctx, state)
}

// copyRecreationDeadline lets the server finish an accepted restoration
// within its build deadline even if the browser closes. The caller holds
// workspaceMu.RLock.
func (c *ControlPlane) copyRecreationDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	life, stop := context.WithCancel(context.WithoutCancel(ctx))
	stopOnClose := context.AfterFunc(c.serverCtx, stop)
	if c.serverCtx.Err() != nil {
		stop()
	}
	work, cancel := c.buildStartDeadline(life)
	return work, func() {
		cancel()
		stopOnClose()
		stop()
	}
}

// saveCopyRecreation updates only the exact hold while preserving changes to
// the current build or other holds that occurred during Git operations.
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

// missingCopyReviewStatus maps a missing-copy observation to the review status
// explaining which condition enables the owner's next action.
func missingCopyReviewStatus(state testwriter.MissingCopyState) (string, error) {
	switch state {
	case testwriter.MissingCopyRecreatable:
		return "ready_to_recreate", nil
	case testwriter.MissingCopyPresent:
		return "copy_replaced", nil
	case testwriter.MissingCopyRegistrationLocked:
		return "registration_locked", nil
	case testwriter.MissingCopyIndexLocked:
		return "git_index_locked", nil
	case testwriter.MissingCopyStagedStateUnavailable:
		return "staged_state_unusable", nil
	case testwriter.MissingCopyUnsupportedLocation:
		return "recreation_unsupported", nil
	default:
		return "", fmt.Errorf("no working copy review status for missing copy state %d", state)
	}
}

// copyRecreationError maps changed Git evidence to a conflict refusal that
// asks the owner to reopen the current review rather than treating it as a
// server failure.
func copyRecreationError(err error) error {
	if errors.Is(err, testwriter.ErrCopySourceChanged) {
		return copyReviewChanged()
	}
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
