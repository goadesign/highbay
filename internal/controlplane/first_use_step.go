// This file owns the order of the checks a saved request authorizing an
// inspected checkout waits for, and the hand-over of the first-use check slot
// from a finished check to the step after it.
package controlplane

import (
	"context"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

// firstUseStep names what Highbay does next for the requests saved on an
// inspected checkout.
type firstUseStep int

const (
	// firstUseWaits leaves the requests to the owner or to a running check:
	// blocking findings, a stopped check, or a check of service imports.
	firstUseWaits firstUseStep = iota
	// firstUseChecksDependencies starts the Goa design's dependency check.
	firstUseChecksDependencies
	// firstUseChecksImports starts the check of the committed design's services.
	firstUseChecksImports
	// firstUseAdmitsBaseline starts the baseline, reuses its saved result, or
	// completes a passing result an earlier server saved.
	firstUseAdmitsBaseline
	// firstUseDelivers notifies the Architect.
	firstUseDelivers
)

// checkHandoff is the first-use check slot a finished check kept for the step
// after it, so Discover offers no step while that step reads the checkout. The
// step takes it once: it passes the slot to the check it claims within the
// same card-lock hold, or releases it before delivering or on any other exit.
// An empty opID hands nothing on.
type checkHandoff struct {
	// opID is the finished check's operation ID until the step takes the slot.
	opID string
}

// nextFirstUseStep owns the order of the checks a request authorizing this
// exact checkout waits for: dependencies for a Goa design, the baseline, the
// design's service imports, then delivery. adoption is the readiness of the
// inspected checkout with the saved results; authorizedDesign reports a saved
// request whose design target is this checkout.
func (c *ControlPlane) nextFirstUseStep(
	adoption *genhighbay.WorkspaceAdoption, saved savedAdoption, target adoptionTarget, authorizedDesign bool,
) firstUseStep {
	switch adoption.NextAction {
	case "resolve_findings", "wait_for_repository_check", "confirm_check_stopped":
		return firstUseWaits
	}
	if target.Class.IsGoa() {
		switch result := c.adoptionDependencyResult(saved, target); {
		case result == nil || result.State == "checking":
			return firstUseChecksDependencies
		case result.State != "passed":
			return firstUseWaits
		}
	}
	switch {
	case authorizedDesign && adoption.NextAction == "prepare_service_imports":
		return firstUseChecksImports
	case adoption.NextAction == "send_request":
		return firstUseDelivers
	case adoption.NextAction == "checking_service_imports", adoption.NextAction == "retry_service_imports":
		return firstUseWaits
	case adoption.NextAction == "retry_check_cleanup", adoption.NextAction == "rerun_baseline":
		// The baseline's verdict waits for the owner's retry or fresh check.
		return firstUseWaits
	}
	return firstUseAdmitsBaseline
}

// takeFirstUseStep claims step's check under the card lock; see
// claimFirstUseStep.
func (c *ControlPlane) takeFirstUseStep(
	ctx context.Context, step firstUseStep, next queuedBaseline, baseline *genhighbay.BaselineCheck,
	held *checkHandoff,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if next.migrationID != "" {
		start, err := c.loadMigrationAuthorization(next.migrationID)
		if err != nil {
			return err
		}
		if start.standalone.Stopped {
			return nil
		}
		if _, framed, err := c.cards.loadBrief(start.changeID); err != nil || framed {
			return err
		}
		if err := c.requireMigrationCheckout(ctx, *start.binding, next.target.Commit); err != nil {
			return err
		}
	}
	return c.claimFirstUseStep(ctx, step, next.insp, next.target, baseline, held)
}

// claimFirstUseStep claims the check step names for the inspected checkout,
// taking the slot held hands on in the same hold, so no reader sees the slot
// free between the finished check and the next one. baseline is the saved
// baseline whose operation the design imports check. A refused claim leaves
// the saved request for the owner's step. The caller holds the workspace read
// lock and the card lock.
func (c *ControlPlane) claimFirstUseStep(
	ctx context.Context, step firstUseStep, insp repoclass.Inspection, target adoptionTarget,
	baseline *genhighbay.BaselineCheck, held *checkHandoff,
) error {
	c.handOn(held)
	switch step {
	case firstUseChecksDependencies:
		return c.claimAdoptionDependencyCheck(ctx, insp, target, "")
	case firstUseChecksImports:
		return c.claimDesignImports(ctx, insp, target, baseline.OpID)
	case firstUseAdmitsBaseline:
		if err := c.requireBaselineRunner(); err != nil {
			return err
		}
		_, err := c.admitBaselineCheck(ctx, insp, target, target.Commit, false, "")
		return err
	}
	return nil
}

// releaseHandoff frees the slot held still keeps, on any exit of the step that
// did not pass it to a check.
func (c *ControlPlane) releaseHandoff(held *checkHandoff) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handOn(held)
}

// handOn takes the slot from held: it frees the slot when the finished check
// still holds it, and leaves held empty so nothing releases it again. The
// caller holds the card lock.
func (c *ControlPlane) handOn(held *checkHandoff) {
	if held.opID != "" && c.activeAdoptionBaseline == held.opID {
		c.activeAdoptionBaseline = ""
	}
	held.opID = ""
}
