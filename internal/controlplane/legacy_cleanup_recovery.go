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
	feature, err := c.findLegacyCleanup(func(cleanup legacyCleanupRecord) bool {
		return !cleanup.settled() && cleanup.State != "discarded"
	})
	if err != nil {
		if !expectedRequestRefusal(err) {
			otel.Handle(err)
		}
		return
	}
	cleanup := feature.Delivery.Migration.Cleanup
	switch cleanup.State {
	case "preparing", "working":
		if c.repositoryWork != nil {
			return
		}
		if err := c.requireRepositoryWorkWorkspace(feature.Delivery.Migration.Target, "cleanup"); err != nil {
			cleanup.State, cleanup.Message = "setup_failed", err.Error()
			if err := c.cards.replaceBriefManifest(feature); err != nil {
				otel.Handle(err)
			}
			return
		}
		cleanup.State, cleanup.Message = "preparing", ""
		if err := c.cards.replaceBriefManifest(feature); err != nil {
			otel.Handle(err)
			return
		}
		c.startRepositoryWork(c.serverCtx, string(cleanup.ID), func(ctx context.Context) { c.prepareLegacyCleanup(ctx, feature) })
	case "checking":
		c.suspendInterruptedCleanupCheck(feature)
	case "merging", "discarding":
		c.work.start(checkWork, func() { c.reconcileLegacyCleanupWrite(feature) })
	}
}

// suspendInterruptedCleanupCheck preserves accepted Story runs and otherwise
// lets the worker check the same candidate again.
func (c *ControlPlane) suspendInterruptedCleanupCheck(feature briefRecord) {
	cleanup := feature.Delivery.Migration.Cleanup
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
	if err := c.cards.replaceBriefManifest(feature); err != nil {
		otel.Handle(err)
	}
}

// reconcileLegacyCleanupWrite resumes the exact owner's saved decision.
func (c *ControlPlane) reconcileLegacyCleanupWrite(expected briefRecord) {
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.RLock()
	current, err := c.loadMigrationFeature(expected.ChangeID)
	c.mu.RUnlock()
	if err != nil {
		otel.Handle(err)
		return
	}
	want, cleanup := expected.Delivery.Migration.Cleanup, current.Delivery.Migration.Cleanup
	if cleanup == nil || cleanup.ID != want.ID || cleanup.State != want.State {
		return
	}
	ctx, cancel := context.WithTimeout(c.serverCtx, mergeWriteTimeout)
	defer cancel()
	if cleanup.State == "merging" {
		if err := c.applyLegacyCleanup(ctx, &current, true); err != nil {
			c.settleLegacyMergeError(ctx, current, err)
			otel.Handle(err)
		}
	} else if err := c.finishLegacyCleanupDiscard(ctx, &current); err != nil {
		c.updateLegacyCleanup(current, "discarding", func(cleanup *legacyCleanupRecord) {
			cleanup.Message = err.Error()
		})
		otel.Handle(err)
	}
}
