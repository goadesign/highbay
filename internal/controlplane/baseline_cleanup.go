// This file settles a baseline whose verdict waits for its files to be
// removed: the owner's Retry cleanup, and the same settlement at startup.
package controlplane

import (
	"context"
	"errors"
	"path/filepath"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// RetryCheckCleanup retries removing the temporary files of the
// cleanup_pending baseline the owner sees in Discover for the current
// checkout. Once every file is verified removed, the saved verdict becomes
// the baseline's state and the requests waiting on it move on. A cleanup
// that still cannot be verified keeps the hold and is refused as
// unprocessable with a plain reason; one that nothing can verify anymore
// saves cleanup_unverified, which only a fresh check replaces.
func (c *ControlPlane) RetryCheckCleanup(
	ctx context.Context, p *genhighbay.RetryCheckCleanupPayload,
) (*genhighbay.BaselineCheck, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	if c.serverCtx.Err() != nil {
		return nil, genhighbay.MakeUnavailable(errors.New("the project server is shutting down"))
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	_, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	saved, err := c.cards.loadAdoption()
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if c.checkWorkDir == "" || saved.Baseline == nil || saved.Baseline.OpID != p.OpID ||
		saved.Baseline.State != "cleanup_pending" || !c.sameAdoptionTarget(saved.BaselineTarget, target) {
		return nil, genhighbay.MakeConflict(errors.New(
			"The baseline check or selected commit changed. Review the current baseline status in Discover."))
	}
	return c.settleHeldBaseline(ctx, p.OpID)
}

// resumeHeldBaseline settles, once at startup, the cleanup_pending baseline
// an earlier run of the server saved, whatever checkout it tested. A cleanup
// that still cannot be verified keeps the hold for the owner's retry.
func (c *ControlPlane) resumeHeldBaseline() {
	if c.checkWorkDir == "" {
		return
	}
	c.mu.Lock()
	saved, err := c.cards.loadAdoption()
	c.mu.Unlock()
	if err != nil {
		otel.Handle(err)
		return
	}
	if saved.Baseline == nil || saved.Baseline.State != "cleanup_pending" {
		return
	}
	if _, err := c.settleHeldBaseline(c.serverCtx, saved.Baseline.OpID); err != nil && !expectedRequestRefusal(err) {
		otel.Handle(err)
	}
}

// settleHeldBaseline retries the cleanup of the cleanup_pending baseline
// opID under its operation lock, then saves what the cleanup allows: the
// verdict once every file is verified removed, cleanup_unverified once
// nothing can verify them. It deletes the receipt only after the verdict's
// save was published, so a crash in between settles again from the receipt.
// A check whose files another process holds is refused as a conflict.
func (c *ControlPlane) settleHeldBaseline(ctx context.Context, opID string) (_ *genhighbay.BaselineCheck, retErr error) {
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.retry_check_cleanup")
	defer func() {
		if retErr != nil && !expectedRequestRefusal(retErr) {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "retry check cleanup")
		}
		span.End()
	}()
	lock, held, err := lockCheckOperation(filepath.Join(c.checkWorkDir, opID))
	switch {
	case held:
		return nil, errors.Join(genhighbay.MakeConflict(errors.New(
			"Another Highbay process is using this check's files. Retry cleanup once it finishes.")), err)
	case lock == nil && err != nil:
		return nil, err
	case lock == nil:
		// The operation folder that kept the receipt is gone.
		span.RecordError(errCheckReceiptLost)
		return c.saveBaselineCleanup(opID, checkFilesUnverified)
	}
	defer func() { retErr = errors.Join(retErr, releaseCheckLock(lock)) }()
	cleanup, left, err := settleHeldCheck(lock)
	if err != nil {
		// The reason can name the check's folder, so only the trace keeps it.
		span.RecordError(err)
	}
	if cleanup == checkFilesPending {
		return nil, genhighbay.MakeUnprocessable(errors.New(heldCleanupRefusal(left)))
	}
	baseline, err := c.saveBaselineCleanup(opID, cleanup)
	if baseline == nil || cleanup != checkFilesRemoved {
		return baseline, err
	}
	// A save whose flush failed may come back as the hold after a crash,
	// so its receipt stays for that settlement. Every later read returns
	// the published verdict, so the requests waiting for it move on.
	if err == nil {
		if deleteErr := deleteSettledReceipt(lock); deleteErr != nil {
			// The verdict is saved; startup prunes a receipt no hold uses.
			span.RecordError(deleteErr)
		}
	}
	commit, state := baseline.Commit, baseline.State
	c.work.start(checkWork, func() {
		if state == "passed" || state == "tests_failed" {
			c.notifyQueuedBriefs(c.serverCtx, commit)
		}
		c.advanceBriefsAfterCheckoutChange(commit)
	})
	return baseline, err
}

// saveBaselineCleanup saves what cleanup allows for the cleanup_pending
// baseline opID under the card lock: its verdict for checkFilesRemoved, or
// cleanup_unverified. A baseline the owner replaced or that another call
// settled first is refused as a conflict.
func (c *ControlPlane) saveBaselineCleanup(opID string, cleanup checkCleanup) (*genhighbay.BaselineCheck, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return nil, err
	}
	if saved.Baseline == nil || saved.Baseline.OpID != opID || saved.Baseline.State != "cleanup_pending" {
		return nil, genhighbay.MakeConflict(errors.New(
			"The baseline check changed. Review the current baseline status in Discover."))
	}
	settled := *saved.Baseline
	if cleanup == checkFilesRemoved {
		settled.State, settled.Verdict = string(*settled.Verdict), nil
	} else {
		settled.State = "cleanup_unverified"
	}
	saved.Baseline = &settled
	saved, err = c.saveCheckedAdoption(saved)
	if !savePublished(err) {
		return nil, err
	}
	return saved.Baseline, err
}

// heldCleanupRefusal tells the owner why a retry could not verify the
// check's files and what they can do, without naming a folder Highbay could
// not verify.
func heldCleanupRefusal(left recordedScratch) string {
	if left == scratchUnknown {
		return "Highbay couldn't confirm that the folder holding this check's temporary files is the one it created, " +
			"for example because the disk changed. The result stays saved: retry cleanup once the disk is back, or run a fresh check."
	}
	return "Some of this check's temporary files couldn't be removed. The result stays saved: retry cleanup, or run a fresh check."
}
