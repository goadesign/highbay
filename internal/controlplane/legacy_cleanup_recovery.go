// This file recovers accepted cleanup work after a project server restarts.
package controlplane

import (
	"context"

	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel"
)

// resumeLegacyCleanup restores worker preparation and retains any Story
// run already accepted by its independent supervisor.
func (c *ControlPlane) resumeLegacyCleanup() {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	start, err := c.findLegacyCleanup(func(cleanup legacyCleanupRecord) bool {
		return !cleanup.settled() && cleanup.State != "discarded"
	})
	if err != nil {
		if !expectedRequestRefusal(err) {
			otel.Handle(err)
		}
		return
	}
	cleanup := start.binding.Cleanup
	pending, err := c.discardPending(string(cleanup.ID))
	if err != nil {
		otel.Handle(err)
		return
	}
	if pending {
		cleanup.State = "discarding"
	}
	if cleanup.State != "discarding" && cleanup.State != "merging" {
		if err := c.verifyResumedDiscardedCopy(string(cleanup.ID), cleanup.checkout(c.cards.dir, *start.binding)); err != nil {
			cleanup.State, cleanup.Message = "setup_failed", err.Error()
			if err := start.save(c.cards); err != nil {
				otel.Handle(err)
			}
			return
		}
	}
	switch cleanup.State {
	case "preparing", "working":
		if c.repositoryWork != nil {
			return
		}
		if err := c.requireRepositoryWorkWorkspace(start.binding.Target, "cleanup"); err != nil {
			cleanup.State, cleanup.Message = "setup_failed", err.Error()
			if err := start.save(c.cards); err != nil {
				otel.Handle(err)
			}
			return
		}
		cleanup.State = "preparing"
		if err := start.save(c.cards); err != nil {
			otel.Handle(err)
			return
		}
		c.startRepositoryWork(c.serverCtx, string(cleanup.ID), func(ctx context.Context) { c.prepareLegacyCleanup(ctx, start) })
	case "checking":
		c.suspendInterruptedCleanupCheck(start)
	case "merging", "discarding":
		c.work.start(checkWork, func() { c.reconcileLegacyCleanupWrite(start) })
	}
}

// suspendInterruptedCleanupCheck preserves accepted Story runs and otherwise
// lets the worker check the same candidate again.
func (c *ControlPlane) suspendInterruptedCleanupCheck(start migrationAuthorization) {
	c.interruptLegacyCleanupCheck(start.binding.Cleanup)
	if err := start.save(c.cards); err != nil {
		otel.Handle(err)
	}
}

// interruptLegacyCleanupCheck keeps the candidate's accepted Story run.
func (c *ControlPlane) interruptLegacyCleanupCheck(cleanup *legacyCleanupRecord) {
	cleanup.State = "interrupted"
	if cleanup.Candidate != nil && cleanup.Candidate.StoryRunID != nil {
		if _, _, err := verifyrun.Read(c.runsDir, *cleanup.Candidate.StoryRunID); err == nil {
			cleanup.State = "verifying_story"
		}
	}
	if cleanup.State == "interrupted" {
		cleanup.Message = "The cleanup check was interrupted. Start the same cleanup to check its candidate again."
		if cleanup.Candidate != nil && cleanup.Candidate.ModuleCheck.State == "running" {
			cleanup.Candidate.ModuleCheck.State = "interrupted"
			cleanup.Candidate.ModuleCheck.Message = &cleanup.Message
		}
	}
}

// reconcileLegacyCleanupWrite resumes the exact owner's saved decision.
func (c *ControlPlane) reconcileLegacyCleanupWrite(expected migrationAuthorization) {
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.RLock()
	current, err := c.loadMigrationAuthorization(expected.changeID)
	c.mu.RUnlock()
	if err != nil {
		otel.Handle(err)
		return
	}
	want, cleanup := expected.binding.Cleanup, current.binding.Cleanup
	if cleanup != nil && want.State == "discarding" && !cleanup.settled() && cleanup.State != "discarded" {
		c.mu.RLock()
		pending, err := c.discardPending(string(cleanup.ID))
		c.mu.RUnlock()
		if err != nil {
			otel.Handle(err)
			return
		}
		if pending {
			cleanup.State = "discarding"
		}
	}
	if cleanup == nil || cleanup.ID != want.ID || cleanup.State != want.State {
		return
	}
	ctx, cancel := context.WithTimeout(c.serverCtx, mergeWriteTimeout)
	defer cancel()
	if cleanup.State == "merging" {
		if err := c.applyLegacyCleanup(ctx, &current, true); err != nil {
			otel.Handle(c.settleLegacyMergeError(ctx, current, err))
		}
	} else if err := c.finishLegacyCleanupDiscard(ctx, &current); err != nil {
		c.updateLegacyCleanup(current, "discarding", func(cleanup *legacyCleanupRecord) {
			cleanup.Message = err.Error()
		})
		otel.Handle(err)
	}
}
