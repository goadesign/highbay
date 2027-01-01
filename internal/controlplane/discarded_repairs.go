// This file admits discarded repository work and restores its original slot.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
)

// beginDiscardedRepair saves the original phase before the active record is
// changed. A retry of an accepted discard keeps that same original snapshot.
func (c *ControlPlane) beginDiscardedRepair(record discardedRepair) error {
	current, found, err := c.cards.loadDiscardedRepair(record.id())
	if err != nil {
		return err
	}
	if found {
		if current.Phase == pendingDiscard || current.Phase == keptDiscard {
			return syncDir(c.cards.dir)
		}
		// Reopening never authorizes a different folder at the same path.
		record.Copy = current.Copy
	}
	record.Phase = pendingDiscard
	record.RetentionID = newOperationID()
	return c.cards.saveDiscardedRepair(record)
}

// discardPending reports a discard saved before its active phase was published.
// It also blocks work when publishing the phase has to be retried.
func (c *ControlPlane) discardPending(id string) (bool, error) {
	record, found, err := c.cards.loadDiscardedRepair(id)
	return found && (record.Phase == pendingDiscard || record.Phase == keptDiscard), err
}

// checkDiscardVersion prevents a late retry from discarding an attempt after
// it was reopened. A first discard needs only the attempt ID.
func (c *ControlPlane) checkDiscardVersion(id string, seen *string) error {
	record, found, err := c.cards.loadDiscardedRepair(id)
	if err != nil {
		return err
	}
	var current *string
	if found && record.Phase == pendingReopen {
		return genhighbay.MakeConflict(errors.New("Wait for the repair to finish reopening before discarding it again."))
	}
	if found && record.Phase == reopenedDiscard {
		current = &record.RetentionID
	}
	if (current == nil) != (seen == nil) || current != nil && *current != *seen {
		return genhighbay.MakeConflict(errors.New("This copy was reopened. Review the current repair before discarding it again."))
	}
	return nil
}

// reopenedFrom gives the owner's active view the exact reopen that it can
// discard. The caller holds the card lock.
func (c *ControlPlane) reopenedFrom(id string) *string {
	if id == "" {
		return nil
	}
	record, found, err := c.cards.loadDiscardedRepair(id)
	if err != nil {
		otel.Handle(err)
	}
	if found && record.Phase == reopenedDiscard {
		return &record.RetentionID
	}
	return nil
}

// keepDiscardedRepair runs after the worker and its task have stopped. It
// publishes the retained evidence before freeing the existing active slot.
func (c *ControlPlane) keepDiscardedRepair(
	ctx context.Context, fallback discardedRepair, target adoptionTarget,
) (string, error) {
	c.mu.RLock()
	record, found, err := c.cards.loadDiscardedRepair(fallback.id())
	c.mu.RUnlock()
	if err != nil {
		return "", err
	}
	if !found {
		// A pending discard from before retained copies has no original phase.
		record = fallback
		record.RetentionID = newOperationID()
	}
	if found && record.Phase == keptDiscard {
		if err := syncDir(c.cards.dir); err != nil {
			return "", err
		}
		return record.discardNotice(ctx)
	}
	// Only the first discard captures a copy. A later discard frees the
	// active slot even when the original copy is no longer available.
	if record.Copy == nil {
		copy, err := record.Checkout.captureDiscardedCopy(ctx)
		if err != nil {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			root, boundErr := c.openBoundAdoptionRoot(target)
			if boundErr == nil {
				return "", errors.Join(err, root.Close())
			}
			if !errors.Is(boundErr, ErrWorkspaceReplaced) && !errors.Is(boundErr, fs.ErrNotExist) {
				return "", boundErr
			}
			// A replacement repository cannot vouch for the old working copy.
			copy = nil
		}
		record.Copy = copy
	}
	record.Phase = keptDiscard
	message, err := record.discardNotice(ctx)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return message, c.cards.saveDiscardedRepair(record)
}

// discardNotice reports the kept folder or the surviving branch to the owner.
func (record discardedRepair) discardNotice(ctx context.Context) (string, error) {
	checkout := record.Checkout
	if record.Copy != nil {
		return "", nil
	}
	if _, err := os.Lstat(checkout.Directory); err == nil {
		return fmt.Sprintf("The checkout changed, so Highbay kept this folder for recovery.\n%s", checkout.Directory), nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return checkout.retainedBranchNotice(ctx)
}

// verifyReopenedRepairCopy requires the saved identity before work can resume,
// be approved, or remove its checkout. The caller holds the card lock.
func (c *ControlPlane) verifyReopenedRepairCopy(id string, checkout isolatedWorktree) error {
	record, found, err := c.cards.loadDiscardedRepair(id)
	if err != nil || !found {
		return err
	}
	if record.Phase != reopenedDiscard {
		return genhighbay.MakeConflict(errors.New("The discarded repair has not been reopened."))
	}
	if err := record.Copy.verify(checkout); err != nil {
		return genhighbay.MakeConflict(fmt.Errorf(
			"Highbay could not verify the original repair copy at %s. Check its folder and Git registration.", checkout.Directory,
		))
	}
	return nil
}

// prepareRepositoryCheckout creates a copy only for an attempt that has never
// been retained. A reopened attempt must still have its verified original.
func (c *ControlPlane) prepareRepositoryCheckout(
	ctx context.Context, id string, w isolatedWorktree, base string,
) (string, error) {
	c.mu.RLock()
	record, found, err := c.cards.loadDiscardedRepair(id)
	c.mu.RUnlock()
	if err != nil {
		return "Highbay could not read the saved repair copy.", err
	}
	if !found {
		if err := w.create(ctx, base); err != nil {
			return isolatedCheckoutFailure(err), err
		}
		return "", nil
	}
	if record.Phase != reopenedDiscard {
		return "Reopen the repair before starting its agent.", errors.New("the discarded work is not ready to start")
	}
	if err := record.Copy.verify(w); err != nil {
		return fmt.Sprintf("Highbay could not reopen the original repair copy at %s. Check that the folder and its Git registration are still in place.", w.Directory), err
	}
	return "", nil
}
