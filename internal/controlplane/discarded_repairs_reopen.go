// This file owns whether retained work can return to its original active slot.
package controlplane

import (
	"context"
	"errors"
	"fmt"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	goa "goa.design/goa/v3/pkg"
)

// ReopenDiscardedRepair restores the exact discard the owner reviewed. A
// repeated request returns the result of the same transfer without launching
// another worker. A more recent discard needs a new review.
func (c *ControlPlane) ReopenDiscardedRepair(ctx context.Context, p *genhighbay.ReopenDiscardedRepairPayload) error {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.reopen_discarded_repair")
	defer span.End()
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	record, found, err := c.cards.loadDiscardedRepair(p.ID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read discarded repair")
		return err
	}
	if !found {
		return genhighbay.MakeNotFound(errors.New("this discarded repair is no longer available"))
	}
	if p.RetentionID != record.RetentionID {
		return genhighbay.MakeConflict(errors.New("This repair was discarded again. Review its current copy in Discarded repairs."))
	}
	if record.Phase == reopenedDiscard {
		return nil
	}
	if err := c.restoreDiscardedRepair(ctx, record, true); err != nil {
		if !expectedRequestRefusal(err) {
			span.RecordError(err)
			span.SetStatus(codes.Error, "restore discarded repair")
		}
		return err
	}
	return nil
}

// discardedRepairViews exposes the same eligibility as the reopen write. A
// blocked copy stays in the list with the reason returned by that decision.
func (c *ControlPlane) discardedRepairViews() ([]*genhighbay.DiscardedRepair, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.RLock()
	defer c.mu.RUnlock()
	pool, err := c.cards.discardedRepairs()
	if err != nil {
		return nil, err
	}
	results := []*genhighbay.DiscardedRepair{}
	for _, record := range pool {
		if record.Phase != keptDiscard && record.Phase != pendingReopen {
			continue
		}
		kind := "test_repair"
		if record.Cleanup != nil {
			kind = "legacy_cleanup"
		}
		_, available, err := c.reopenEligibility(record)
		result := &genhighbay.DiscardedRepair{
			ID: record.id(), RetentionID: record.RetentionID, Kind: kind,
			Folder: record.retainedFolder(), Branch: record.Checkout.Branch, CopyAvailable: available,
			DeletionInterrupted: record.Deletion != nil,
		}
		if err != nil {
			var refusal *goa.ServiceError
			if !errors.As(err, &refusal) || refusal.Name != "conflict" {
				return nil, err
			}
			result.ReopenBlocker = &refusal.Message
		}
		results = append(results, result)
	}
	return results, nil
}

// resumeDiscardedReopens settles the transfer before startup resumes the
// active workers. A later owner decision returns the copy to the list.
func (c *ControlPlane) resumeDiscardedReopens() {
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	records, err := c.cards.discardedRepairs()
	if err != nil {
		otel.Handle(err)
		return
	}
	for _, record := range records {
		if record.Phase != pendingReopen {
			continue
		}
		if err := c.restoreDiscardedRepair(c.serverCtx, record, false); err != nil {
			if !expectedRequestRefusal(err) {
				otel.Handle(err)
				continue
			}
			record.Phase = keptDiscard
			if err := c.cards.saveDiscardedRepair(record); err != nil {
				otel.Handle(err)
			}
		}
	}
}

// reopenEligibility is the one decision used by Work and the write. Callers
// hold the workspace and card locks. A retained copy can still be inspected
// when later work or a missing slot makes reopening impossible.
func (c *ControlPlane) reopenEligibility(
	record discardedRepair,
) (migrationAuthorization, bool, error) {
	var start migrationAuthorization
	if record.Deletion != nil {
		var available bool
		if record.Copy != nil {
			copy, checkout := *record.Copy, record.Checkout
			checkout.Directory = record.retainedFolder()
			copy.Directory.Path = checkout.Directory
			available = copy.verify(checkout) == nil
		}
		return start, available, genhighbay.MakeConflict(errors.New("Review what remains of the interrupted deletion before trying again."))
	}
	copyErr := record.Copy.verify(record.Checkout)
	if copyErr != nil {
		return start, false, genhighbay.MakeConflict(errors.New("Highbay could not verify the original working copy and Git registration."))
	}
	if record.Phase != keptDiscard && record.Phase != pendingReopen {
		return start, true, genhighbay.MakeConflict(errors.New("This repair is still changing. Refresh Discarded repairs before reopening it."))
	}
	if c.repositoryWork != nil || c.activeAdoptionBaseline != "" || c.serverCtx.Err() != nil {
		return start, true, genhighbay.MakeConflict(errors.New("Wait for the current repository operation to finish before reopening this copy."))
	}
	if record.Superseded {
		return start, true, genhighbay.MakeConflict(errors.New("A later repair merged. Its folder and branch remain on disk."))
	}
	var target adoptionTarget
	if record.Repair != nil {
		current, found, err := c.cards.loadTestRepair()
		if err != nil {
			return start, true, err
		}
		if found && current.State == "merged" &&
			current.Repo == record.Repair.Repo && current.TargetRef == record.Repair.TargetRef {
			return start, true, genhighbay.MakeConflict(errors.New("A later repair merged. Its folder and branch remain on disk."))
		}
		if found && current.State != "discarded" && current.State != "merged" {
			return start, true, genhighbay.MakeConflict(errors.New("Finish or discard the active repair before reopening this copy."))
		}
		if record.Repair.State == "discarding" {
			return start, true, genhighbay.MakeConflict(errors.New("Highbay did not record the original repair phase. Its folder and branch remain on disk."))
		}
		target = record.Repair.Target
	} else {
		var err error
		start, err = c.loadMigrationAuthorization(record.MigrationID)
		if expectedRequestRefusal(err) {
			return start, true, genhighbay.MakeConflict(errors.New("The migration’s cleanup is no longer available. Its folder and branch remain on disk."))
		}
		if err != nil {
			return start, true, err
		}
		if cleanup := start.binding.Cleanup; cleanup != nil {
			if cleanup.settled() {
				return start, true, genhighbay.MakeConflict(errors.New("The cleanup was skipped or merged. Its folder and branch remain on disk."))
			}
			if cleanup.State != "discarded" {
				return start, true, genhighbay.MakeConflict(errors.New("Finish or discard the active cleanup before reopening this copy."))
			}
		}
		if record.Cleanup.State == "discarding" || (start.standalone != nil && start.standalone.Stopped) {
			return start, true, genhighbay.MakeConflict(errors.New("The original cleanup can no longer be reopened. Its folder and branch remain on disk."))
		}
		target = start.binding.Target
	}
	root, err := c.openBoundAdoptionRoot(target)
	if err != nil {
		return start, true, genhighbay.MakeConflict(errors.New("The original project folder is unavailable. Reopen the project from its original folder."))
	}
	return start, true, root.Close()
}

// restoreDiscardedRepair first records the accepted transfer, then changes
// the one active slot. Recovery can finish either save by the same attempt ID.
func (c *ControlPlane) restoreDiscardedRepair(ctx context.Context, record discardedRepair, launch bool) error {
	if record.Phase == pendingReopen {
		saved, prepare, err := c.restoredDiscardSlot(record)
		if err != nil {
			return err
		}
		if saved {
			return c.finishDiscardedReopen(ctx, record, launch, prepare)
		}
	}
	start, _, err := c.reopenEligibility(record)
	if err != nil {
		return err
	}
	record.Phase = pendingReopen
	if err := c.cards.saveDiscardedRepair(record); err != nil {
		return err
	}
	var prepare func(context.Context)
	if record.Repair != nil {
		repair := *record.Repair
		switch repair.State {
		case "working", "preparing":
			repair.State = "preparing"
			prepare = func(ctx context.Context) { c.prepareTestRepair(ctx, repair) }
		case "checking":
			repair.interruptCheck()
		}
		if err := c.cards.saveTestRepair(repair); err != nil {
			return err
		}
	} else {
		cleanup := *record.Cleanup
		start.binding.Cleanup = &cleanup
		switch cleanup.State {
		case "working", "preparing":
			cleanup.State = "preparing"
			prepare = func(ctx context.Context) { c.prepareLegacyCleanup(ctx, start) }
		case "checking":
			c.interruptLegacyCleanupCheck(&cleanup)
		}
		if err := start.save(c.cards); err != nil {
			return err
		}
	}
	return c.finishDiscardedReopen(ctx, record, launch, prepare)
}

// finishDiscardedReopen publishes the restored slot before starting its agent.
// An unchanged preparing slot can still start after a retry of this save.
func (c *ControlPlane) finishDiscardedReopen(
	ctx context.Context, record discardedRepair, launch bool, prepare func(context.Context),
) error {
	record.Phase = reopenedDiscard
	if err := c.cards.saveDiscardedRepair(record); err != nil {
		return err
	}
	if launch && prepare != nil && c.repositoryWork == nil {
		c.startRepositoryWork(ctx, record.id(), prepare)
	}
	return nil
}

// restoredDiscardSlot recognizes the active record if the transfer reached
// that save before interruption. A different attempt or a settled cleanup
// never counts as a restored slot.
func (c *ControlPlane) restoredDiscardSlot(record discardedRepair) (bool, func(context.Context), error) {
	if record.Repair != nil {
		current, found, err := c.cards.loadTestRepair()
		if err != nil || !found || current.ID != record.Repair.ID || current.State == "discarded" || current.State == "discarding" {
			return false, nil, err
		}
		if current.State == "preparing" {
			return true, func(ctx context.Context) { c.prepareTestRepair(ctx, current) }, nil
		}
		return true, nil, nil
	}
	start, err := c.loadMigrationAuthorization(record.MigrationID)
	if expectedRequestRefusal(err) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	cleanup := start.binding.Cleanup
	if cleanup == nil || cleanup.ID != record.Cleanup.ID || cleanup.State == "discarded" || cleanup.State == "discarding" || cleanup.settled() {
		return false, nil, nil
	}
	if cleanup.State == "preparing" {
		return true, func(ctx context.Context) { c.prepareLegacyCleanup(ctx, start) }, nil
	}
	return true, nil, nil
}

// supersedeDiscardedRepairs records the merge before Start replaces the only
// active repair slot that remembers it. These copies remain available to inspect.
func (c *ControlPlane) supersedeDiscardedRepairs(merged testRepairRecord) error {
	records, err := c.cards.discardedRepairs()
	if err != nil {
		return err
	}
	for _, record := range records {
		if record.Repair == nil || record.Repair.ID == merged.ID || record.Superseded ||
			record.Repair.Repo != merged.Repo || record.Repair.TargetRef != merged.TargetRef {
			continue
		}
		record.Superseded = true
		if err := c.cards.saveDiscardedRepair(record); err != nil {
			return fmt.Errorf("record the merge for discarded repairs: %w", err)
		}
	}
	return nil
}
