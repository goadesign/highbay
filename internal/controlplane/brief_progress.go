// This file owns the Architect's notices for a saved repository request: the
// first notice, sent while a check of the request's own checkout runs or once
// its checks pass, and one follow-up only when the Architect was told to
// wait. It also decides the Architect's next step while those checks run.
package controlplane

import (
	"context"
	"errors"
	"slices"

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

// confirmFirstNotice settles the first notice in the hold that saves any
// Architect read or outcome report of the request, whatever step it returns:
// the Architect has the request, and a wait it was told leaves its follow-up
// owed (see noteArchitectStep). A notice not yet sent, still sending or failed
// is then no longer owed, so neither the step after the checks nor the
// owner's retry sends another, and a retry left on the request always means
// the follow-up. A request the Architect reached before Highbay sent it keeps
// its checks authorized as "checking". A migration keeps its own notice
// order. It reports whether the record changed.
func (brief *briefRecord) confirmFirstNotice() bool {
	delivery := brief.Delivery
	if delivery == nil || delivery.Migration != nil ||
		!slices.Contains([]string{"queued", "sending", "retry"}, delivery.State) {
		return false
	}
	if delivery.State == "queued" && delivery.Resume == "" {
		delivery.Resume = "checking"
	}
	delivery.State = "sent"
	return true
}

// firstNoticeUnconfirmed reports whether the owner's retry would send the
// first notice: Highbay could not confirm it, and the Architect has not opened
// the request at this scope. Older records can hold a retry the Architect
// read before reads settled it.
func (brief briefRecord) firstNoticeUnconfirmed() bool {
	return brief.Delivery.State == "retry" && brief.ArchitectReadAt == nil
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
// Continuing design settles the follow-up. A wait for Highbay's checks or for
// the owner leaves one notice owed for when the checks next pass, so "owed"
// means exactly that the Architect was told to wait. Recording outcomes,
// corrections and project initialization are the Architect's own steps and
// leave it unchanged. It reports whether the record changed.
func (brief *briefRecord) noteArchitectStep(next *genhighbay.BriefNextActionOutcome) bool {
	delivery := brief.Delivery
	if delivery == nil || next == nil {
		return false
	}
	resume := delivery.Resume
	switch kind := next.Action.Kind(); {
	case kind == genhighbay.BriefNextActionKindContinueDesign || kind == genhighbay.BriefNextActionKindReadyToDraft:
		resume = ""
	case architectToldToWait(next):
		resume = "owed"
	}
	if resume == delivery.Resume {
		return false
	}
	delivery.Resume = resume
	return true
}

// architectToldToWait reports whether next tells the Architect to wait for
// Highbay's checks or for the person before it continues the request. A nil
// next gives no step. noteArchitectStep saves such a step as an owed
// follow-up, and the Architect's operation activity ends with it.
func architectToldToWait(next *genhighbay.BriefNextActionOutcome) bool {
	if next == nil {
		return false
	}
	switch next.Action.Kind() {
	case genhighbay.BriefNextActionKindWaitForChecks, genhighbay.BriefNextActionKindWorkspace,
		genhighbay.BriefNextActionKindChooseService, genhighbay.BriefNextActionKindRestartForCurrentCommit:
		return true
	default:
		return false
	}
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
		claim.first = brief.firstNoticeUnconfirmed()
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

// releaseForNotices frees the slot the step kept and lists, in the same
// card-lock hold, the requests on commit for the inspected checkout that wait
// for an Architect notice: a first notice, or a follow-up owed once checks
// pass. A request saved or told to wait before this hold is listed even when
// its own pickup ran while the slot was held. An Architect step recorded after
// this hold sees the current readiness under the card lock. The caller makes
// each team call after the hold.
func (c *ControlPlane) releaseForNotices(
	held *checkHandoff, commit genhighbay.RepositoryCommit, target adoptionTarget,
) (briefsToNotify []briefRecord, migrationToNotify string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handOn(held)
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		return nil, "", err
	}
	for _, brief := range briefs.pending {
		if repositoryBriefQueuedFor(brief, commit) && c.belongsToTarget(brief, target) {
			briefsToNotify = append(briefsToNotify, brief)
		}
	}
	starts, err := c.migrationAuthorizationsFor(briefs.pending)
	if err != nil {
		return nil, "", err
	}
	migration, err := activeMigration(starts)
	if err != nil {
		return nil, "", err
	}
	if migration.standalone != nil && migration.binding.Notice == "queued" &&
		c.sameAdoptionTarget(migration.binding.Target, target) {
		migrationToNotify = migration.changeID
	}
	return briefsToNotify, migrationToNotify, nil
}

// deliverRepositoryBrief persists the exclusive right to post before calling
// the team; see postBriefNotice.
func (c *ControlPlane) deliverRepositoryBrief(
	ctx context.Context, changeID string, commit genhighbay.RepositoryCommit,
	adoption *genhighbay.WorkspaceAdoption, explicit bool,
) error {
	claim, err := c.claimRepositoryBrief(changeID, commit, explicit)
	if err != nil || claim == (briefNotice{}) {
		return err
	}
	return c.postBriefNotice(ctx, changeID, commit, claim, adoption, explicit)
}

// postBriefNotice sends the notices one claim took, after the claim's card
// lock is released, and settles them; see finishBriefNotice. A failed or
// uncertain post becomes eligible for explicit retry. One message carries
// every notice the claim took; a follow-up alone uses its own task, so an
// Architect launched for the first notice cannot absorb it. The step after a
// request's checks and the owner's Continue both post through it.
func (c *ControlPlane) postBriefNotice(
	ctx context.Context, changeID string, commit genhighbay.RepositoryCommit, claim briefNotice,
	adoption *genhighbay.WorkspaceAdoption, explicit bool,
) error {
	task := ArchitectTask{Kind: ArchitectBrief, ChangeID: changeID}
	if !claim.first {
		task.Kind = ArchitectBriefReady
	}
	// A running first-brief prompt cannot also deliver a newly owed follow-up.
	wakeErr := c.notifyArchitect(ctx, ArchitectNotice{
		Task: task, FreshDelivery: explicit || claim.first && claim.followup,
	}, adoption)
	return errors.Join(wakeErr, c.finishBriefNotice(changeID, commit, claim, wakeErr))
}

// claimRepositoryBrief admits one sender for the notices a request is owed on
// this commit, or for an explicit retry; see claimBriefNotice.
func (c *ControlPlane) claimRepositoryBrief(
	changeID string, commit genhighbay.RepositoryCommit, explicit bool,
) (briefNotice, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return briefNotice{}, err
	}
	if !found || brief.Owner != c.team.Owner || brief.Delivery == nil {
		return briefNotice{}, genhighbay.MakeNotFound(errors.New("there is no saved repository brief for this change"))
	}
	if briefNeedsMigration(brief) {
		return briefNotice{}, migrationHoldsFeature()
	}
	if brief.Delivery.Commit != commit {
		return briefNotice{}, nil
	}
	claim, changed := brief.claimBriefNotice(explicit)
	if !changed {
		return claim, nil
	}
	if err := c.cards.replaceBriefManifest(brief); err != nil {
		return briefNotice{}, err
	}
	return claim, nil
}

// deliverEarly tells the Architect about a request the owner just started
// while a first-use check of the request's own checkout holds the check slot,
// so the Architect can record the scope and outcomes meanwhile. The check can
// be the one the start began, one already running when the owner started it
// (such as a test the owner ran first), or the next check that one handed the
// slot to. Only an explicit start calls it: recovery and requests saved
// earlier are delivered when their checks pass, as before. The request then
// owes a follow-up only if the Architect is told to wait. It reads no
// readiness, and the first-notice wording is the same for every running check.
func (c *ControlPlane) deliverEarly(ctx context.Context, changeID string) {
	commit, claimed, err := c.claimEarlyNotice(changeID)
	if err != nil {
		otel.Handle(err)
		return
	}
	if !claimed {
		return
	}
	wakeErr := c.notifyArchitect(ctx, ArchitectNotice{
		Task: ArchitectTask{Kind: ArchitectBrief, ChangeID: changeID},
	}, nil)
	if err := c.finishBriefNotice(changeID, commit, briefNotice{first: true}, wakeErr); err != nil {
		otel.Handle(err)
	}
}

// claimEarlyNotice claims the first notice of a queued request while the
// operation holding the check slot is a saved check of the request's commit
// and checkout; see checkSlotTarget and checksRequestCheckout. A free slot,
// another checkout or module on the same commit, a migration or any other
// state leaves the request to the step that follows its checks.
func (c *ControlPlane) claimEarlyNotice(changeID string) (genhighbay.RepositoryCommit, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil || !found || brief.Owner != c.team.Owner {
		return "", false, err
	}
	delivery := brief.Delivery
	if delivery == nil || delivery.State != "queued" || delivery.Migration != nil || briefNeedsMigration(brief) ||
		(delivery.Strategy != nil && *delivery.Strategy == "migrate_first") {
		return "", false, nil
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return "", false, err
	}
	saved.ImportGeneration, _, err = c.readServiceImportGeneration(saved)
	if err != nil {
		return "", false, err
	}
	target, running := checkSlotTarget(saved, c.activeAdoptionBaseline)
	if !running || delivery.Commit != target.Commit || !c.checksRequestCheckout(brief, target) {
		return "", false, nil
	}
	if _, proposed, err := c.cards.load(changeID); err != nil || proposed {
		return "", false, err
	}
	delivery.State = "sending"
	delivery.Resume = "checking"
	return delivery.Commit, true, c.cards.replaceBriefManifest(brief)
}

// checksRequestCheckout reports whether target is the checkout the owner
// accepted the request on. A request saved with a design target names it. A
// request without one (a service that is not a Goa design) was accepted on
// the bound project folder, so only that folder's checks are its own. The
// caller holds the card lock.
func (c *ControlPlane) checksRequestCheckout(brief briefRecord, target adoptionTarget) bool {
	if design := brief.Delivery.DesignTarget; design != nil {
		return c.sameAdoptionTarget(*design, target)
	}
	return c.matchesStartupAdoption(target)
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
