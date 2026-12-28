// This file owns Continue: the owner's way to send the Architect the notice a
// saved request or migration waits for once its checks pass on a commit. The
// step after a check sends that notice only while the checkout is on the
// checked commit, so a check that finished while the checkout was on another
// commit leaves it to the owner, who continues after returning to the commit.
package controlplane

import (
	"context"
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

// ContinueRepositoryDesign sends the notice the change waits for on the
// observed commit, exactly the notice the step after its checks would have
// sent: a request's first notice or owed follow-up, or a migration's notice.
// The ID names a saved request, a framed migration's own request, a feature
// waiting behind its migration (whose migration notice is sent), or a
// migration the owner started without a feature. It takes that step's claim,
// never an explicit retry, so it starts no check, clears no failure and never
// resends an unconfirmed notice. The claim compares the observed commit,
// rereads readiness and claims in one card-lock hold, and a page that no
// longer matches gets a conflict that changes nothing. The notice is part of
// the accepted call: closing the page does not cancel it.
func (c *ControlPlane) ContinueRepositoryDesign(
	ctx context.Context, p *genhighbay.ContinueRepositoryDesignPayload,
) error {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(c.serverCtx, cancel)
	defer stop()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	// A framed migration's ID also names its own request, which the step after
	// checks treats as one; a migration before framing has only its start.
	c.mu.RLock()
	brief, found, err := c.cards.loadBrief(p.ChangeID)
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	switch {
	case !found || brief.Owner != c.team.Owner:
		return c.continueMigration(ctx, p.ChangeID, p.Commit)
	case briefNeedsMigration(brief):
		return c.continueMigration(ctx, migrationChangeID(brief), p.Commit)
	}
	insp, target, err := c.inspectFirstUseRepository(ctx)
	if err != nil {
		return err
	}
	claim, err := c.claimContinuedBrief(ctx, p.ChangeID, p.Commit, insp, target)
	if err != nil {
		return err
	}
	return c.postBriefNotice(ctx, p.ChangeID, p.Commit, claim, false)
}

// claimContinuedBrief takes the notice a request waits for in one card-lock
// hold, where the checks of its commit also save their results: the checkout
// inspected under the workspace lock and the request are both on the observed
// commit, the request belongs to that checkout, and awaitsReadinessNotice
// holds for the readiness read from the saved checks. Either this claim or
// the step after a check of the commit takes the notice, never both.
func (c *ControlPlane) claimContinuedBrief(
	ctx context.Context, changeID string, commit genhighbay.RepositoryCommit,
	insp repoclass.Inspection, target adoptionTarget,
) (briefNotice, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return briefNotice{}, err
	}
	if !found || brief.Owner != c.team.Owner {
		return briefNotice{}, genhighbay.MakeNotFound(errors.New("there is no saved request for this change"))
	}
	record, _, err := c.cards.loadWorkflow(changeID)
	if err != nil {
		return briefNotice{}, err
	}
	work, err := c.cards.classifyArchitectureBrief(brief, record)
	if err != nil {
		return briefNotice{}, err
	}
	switch work.state {
	case architectureBriefRepair:
		if err := work.checkCheckout(ctx, brief); err != nil {
			return briefNotice{}, err
		}
		if work.commit != commit || work.notice(brief) != "continue" {
			return briefNotice{}, staleContinueNotice()
		}
	case architectureBriefOrdinary:
		reading, err := c.currentInspectedAdoption(insp, target)
		if err != nil {
			return briefNotice{}, err
		}
		if target.Commit != commit || !brief.awaitsReadinessNotice(reading.adoption) ||
			!c.belongsToTarget(brief, reading.migration, target) {
			return briefNotice{}, staleContinueNotice()
		}
	default:
		return briefNotice{}, staleContinueNotice()
	}
	claim, _ := brief.claimBriefNotice(false)
	if err := c.cards.replaceBriefManifest(brief); err != nil {
		return briefNotice{}, err
	}
	return claim, nil
}

// staleContinueNotice refuses a Continue that could not claim a notice.
// The browser reads the saved request or migration again before showing its next step.
func staleContinueNotice() error {
	return genhighbay.MakeConflict(errors.New("This page was out of date. It sent no new message."))
}

// owesReadinessNotice reports whether the request still waits for a notice
// that only the step after its checks sends, which is what claimBriefNotice
// takes at readiness: a first notice never claimed, or the follow-up owed to
// an Architect told to wait. A request the Architect received while its
// checks ran ("checking") waits for none: its next read reports the passed
// checks, and a proposal or agreement is told only of its card's work
// (claimRepositoryBrief). An unconfirmed notice ("retry") waits for the
// owner's Retry. A request a migration holds or released keeps the
// migration's own notices.
func (brief briefRecord) owesReadinessNotice() bool {
	delivery := brief.Delivery
	return delivery != nil && delivery.Migration == nil && !delivery.Planning && !briefNeedsMigration(brief) &&
		(delivery.State == "queued" || delivery.Resume == "owed")
}

// awaitsReadinessNotice reports whether the step after a check would send the
// request a notice now: Discover is Ready on the request's own commit and the
// request owes one. briefActions offers Continue, and claimContinuedBrief
// accepts it, by this one predicate.
func (brief briefRecord) awaitsReadinessNotice(adoption *genhighbay.WorkspaceAdoption) bool {
	return adoption != nil && adoption.NextAction == "send_request" && adoption.Repository.Commit != nil &&
		brief.Delivery != nil && brief.Delivery.Commit == *adoption.Repository.Commit && brief.owesReadinessNotice()
}
