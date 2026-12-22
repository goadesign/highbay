// This file decides the Architect's next step on a saved brief while
// Highbay's own repository checks run, and keeps the one notice Highbay
// owes the Architect once those checks pass.
package controlplane

import (
	"context"
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
)

type (
	// briefNotice names the Architect notices one claim took for a request:
	// the first notice that a new request is waiting, the follow-up that its
	// checks passed, or both in one message.
	briefNotice struct {
		first    bool
		followup bool
	}
)

// architectHasRequest reports whether the Architect already holds this
// request: it opened the request, or it reported outcomes for it directly.
// Either one satisfies the first notice, so the owner is never offered a
// retry for a request the Architect already answered.
func (brief briefRecord) architectHasRequest() bool {
	return brief.ArchitectReadAt != nil || brief.Outcomes != nil
}

// briefChecksInProgress names the commit Highbay is still checking for a
// started request: the workspace is on the request's commit and one of
// Highbay's first-use checks is running there. Nil means no check is running
// for the request, either because none is due or because one needs the owner.
func briefChecksInProgress(
	adoption *genhighbay.WorkspaceAdoption, delivery *briefDelivery,
) *genhighbay.BriefChecksInProgress {
	if adoption == nil || delivery == nil || adoption.Repository.Commit == nil ||
		*adoption.Repository.Commit != delivery.Commit {
		return nil
	}
	switch adoption.NextAction {
	case "wait_for_baseline", "checking_design_dependencies", "checking_service_imports":
		return &genhighbay.BriefChecksInProgress{Commit: delivery.Commit}
	}
	return nil
}

// architectNextAction is the one derivation of the step get_brief and
// record_brief_outcomes give the Architect. A correction comes first, so the
// Architect is never told to stop before it opens one. While Highbay checks
// the request's commit, the Architect records the scope and outcomes, then
// waits for Highbay. Otherwise the step follows the request's setup. Nil
// means an established project with no setup step.
func (brief briefRecord) architectNextAction(
	adoption *genhighbay.WorkspaceAdoption,
) *genhighbay.BriefNextActionOutcome {
	if next := brief.correctionNextAction(); next != nil {
		return next
	}
	if checks := briefChecksInProgress(adoption, brief.Delivery); checks != nil {
		if brief.Outcomes == nil {
			return &genhighbay.BriefNextActionOutcome{
				Actor: "architect", Action: genhighbay.NewBriefNextActionRecordOutcomes(checks),
			}
		}
		return &genhighbay.BriefNextActionOutcome{
			Actor: "highbay", Action: genhighbay.NewBriefNextActionWaitForChecks(checks),
		}
	}
	var scope *genhighbay.RepositoryScope
	if brief.Delivery != nil {
		scope = brief.Delivery.briefRepositoryScope.result()
	}
	return briefSetupAction(adoption, scope)
}

// noteArchitectStep keeps the saved follow-up in step with the step the
// Architect was just given, in the same card-lock hold that returns it.
// Continuing design settles the follow-up. A wait for Highbay's checks, or for
// an owner step that ends in a check (fixing tests, reviewing service imports,
// retrying a check), leaves one notice owed for when the checks next pass.
// Choosing a service or restarting on a newer commit replaces the delivery
// itself, and corrections and project initialization have their own owners,
// so those leave it unchanged. It reports whether the record changed.
func (brief *briefRecord) noteArchitectStep(next *genhighbay.BriefNextActionOutcome) bool {
	delivery := brief.Delivery
	if delivery == nil || next == nil {
		return false
	}
	resume := delivery.Resume
	switch next.Action.Kind() {
	case genhighbay.BriefNextActionKindContinueDesign:
		resume = ""
	case genhighbay.BriefNextActionKindRecordOutcomes, genhighbay.BriefNextActionKindWaitForChecks,
		genhighbay.BriefNextActionKindWorkspace:
		if resume != "sending" {
			resume = "owed"
		}
	}
	if resume == delivery.Resume {
		return false
	}
	delivery.Resume = resume
	return true
}

// claimBriefNotice takes the notices one Architect message carries, under the
// card lock. At readiness (explicit false) a queued request gets its first
// notice, and an owed follow-up its notice. A request delivered while its
// checks ran, whose Architect was never told to wait, needs no follow-up: its
// first read reports the passed checks. An explicit retry sends only a notice
// that could not be confirmed. The caller sends the message for the claimed
// notices and then calls finishBriefNotice.
func (brief *briefRecord) claimBriefNotice(explicit bool) (briefNotice, bool) {
	delivery := brief.Delivery
	var claim briefNotice
	if explicit {
		claim.first = delivery.State == "retry"
		claim.followup = delivery.Resume == "retry"
	} else {
		claim.first = delivery.State == "queued"
		claim.followup = delivery.Resume == "owed"
	}
	changed := false
	if !explicit && delivery.Resume == "checking" {
		delivery.Resume = ""
		changed = true
	}
	if claim.first {
		delivery.State = "sending"
		changed = true
	}
	if claim.followup {
		delivery.Resume = "sending"
		changed = true
	}
	return claim, changed
}

// deliverEarly tells the Architect about a request the owner just started
// while Highbay's own checks on its commit still run, so the Architect can
// record the scope and outcomes meanwhile. Only an explicit start calls it:
// a request saved earlier, or one waiting on the owner, is delivered when its
// checks pass, as before. The request then owes a follow-up only if the
// Architect is told to wait.
func (c *ControlPlane) deliverEarly(ctx context.Context, changeID string) {
	reading, err := c.readAdoption(ctx, false)
	if err != nil {
		if ctx.Err() == nil {
			otel.Handle(err)
		}
		return
	}
	commit, claimed, err := c.claimEarlyNotice(changeID, reading)
	if err != nil {
		otel.Handle(err)
		return
	}
	if !claimed {
		return
	}
	wakeErr := c.notifyArchitect(ctx, ArchitectTask{Kind: ArchitectBrief, ChangeID: changeID}, reading.adoption)
	if err := c.finishBriefNotice(changeID, commit, briefNotice{first: true}, wakeErr); err != nil {
		otel.Handle(err)
	}
}

// claimEarlyNotice claims the first notice of a queued request whose checks
// are still running according to a reading that is still current. A stale
// reading, a migration or any other state leaves the request to the step that
// follows its checks.
func (c *ControlPlane) claimEarlyNotice(
	changeID string, reading adoptionReading,
) (genhighbay.RepositoryCommit, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil || !found || brief.Owner != c.team.Owner {
		return "", false, err
	}
	delivery := brief.Delivery
	if delivery == nil || delivery.State != "queued" || delivery.Migration != nil || briefNeedsMigration(brief) ||
		(delivery.Strategy != nil && *delivery.Strategy == "migrate_first") || !c.current(reading) ||
		briefChecksInProgress(reading.adoption, delivery) == nil {
		return "", false, nil
	}
	if _, proposed, err := c.cards.load(changeID); err != nil || proposed {
		return "", false, err
	}
	delivery.State = "sending"
	delivery.Resume = "checking"
	return delivery.Commit, true, c.cards.replaceBriefManifest(brief)
}

// finishBriefNotice saves the result of the message a claim sent. It writes
// only a notice still sending for the same commit, so a late result never
// overrides a newer scope, a retry, or a step the Architect already received.
func (c *ControlPlane) finishBriefNotice(
	changeID string, commit genhighbay.RepositoryCommit, claim briefNotice, wakeErr error,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("saved brief disappeared during Architect notification")
	}
	delivery := brief.Delivery
	if delivery == nil || delivery.Commit != commit {
		return nil
	}
	changed := false
	if claim.first && delivery.State == "sending" {
		delivery.State = "sent"
		if wakeErr != nil {
			delivery.State = "retry"
		}
		changed = true
	}
	if claim.followup && delivery.Resume == "sending" {
		delivery.Resume = ""
		if wakeErr != nil {
			delivery.Resume = "retry"
		}
		changed = true
	}
	if !changed {
		return nil
	}
	return c.cards.replaceBriefManifest(brief)
}
