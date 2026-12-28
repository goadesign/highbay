// This file owns the person's Start of a request they saved, or only let the
// Architect plan, and routes it by whether the project is still in first use:
// a first-use Start runs the first-use admission on the current checkout,
// and a Start after the project's first merge sends the request on as an
// established request, with only the earlier choices that still apply.
package controlplane

import (
	"context"
	"errors"
	"reflect"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
	"go.opentelemetry.io/otel"
)

// savedStart is what a person's Start of a saved request saved, which decides
// the work StartSavedRepositoryBrief starts once it releases the card lock.
type savedStart int

const (
	// startNothing saved nothing new, so no work follows.
	startNothing savedStart = iota
	// startFirstUse saved a first-use scope: its checks and notice, or the
	// migrated feature, follow.
	startFirstUse
	// startEstablished sent on a request saved or planned before the
	// project's first merge (startEstablishedRequest): only its notice follows.
	startEstablished
)

// StartSavedRepositoryBrief authorizes design for the same saved request and
// files, or with progress plan, only the Architect's planning while the tests
// fail (planSavedRepositoryBrief). The owner can choose a different commit
// while the project is in first use, including for a Change Card whose
// checkout moved (requireOwnStart). Once a change lands, a request the
// person only saved or planned starts as an established request.
func (c *ControlPlane) StartSavedRepositoryBrief(
	ctx context.Context, p *genhighbay.StartSavedRepositoryBriefPayload,
) (*genhighbay.SubmittedBrief, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	if p.Progress == "plan" {
		brief, err := c.planSavedRepositoryBrief(ctx, p)
		if err != nil {
			return nil, err
		}
		return c.submittedBriefResponse(ctx, brief), nil
	}
	c.workspaceMu.RLock()
	delivery := queuedRepositoryDelivery(p.Commit, p.Service)
	delivery.Strategy = p.Strategy
	brief, started, err := c.setSavedRepositoryScope(ctx, p.ChangeID, delivery, p.ImportCheckOpID)
	if err == nil {
		switch {
		case started == startEstablished:
			// The notice claim lets one sender post it; a failed post leaves
			// the request's Retry.
			work := context.WithoutCancel(ctx)
			c.work.start(checkWork, func() {
				err := c.deliverRepositoryBrief(work, brief.ChangeID, brief.Delivery.Commit, false)
				if err != nil && !expectedRequestRefusal(err) {
					otel.Handle(err)
				}
			})
		case started == startFirstUse && delivery.Migration != nil && !briefNeedsMigration(brief):
			c.work.start(checkWork, func() { c.resumeMigratedFeature(context.WithoutCancel(ctx), brief) })
		case started == startFirstUse:
			c.startAcceptedBrief(ctx, brief, true)
		}
	}
	c.workspaceMu.RUnlock()
	if err != nil {
		return nil, err
	}
	return c.submittedBriefResponse(ctx, brief), nil
}

// setSavedRepositoryScope saves a first or renewed scope without touching the
// original words, attachments, or browser submission identity. One card-lock
// hold decides whether the project is still in first use and saves the
// Start, so a landing recorded meanwhile decides before or after it.
func (c *ControlPlane) setSavedRepositoryScope(
	ctx context.Context, changeID string, delivery *briefDelivery, importCheck *string,
) (briefRecord, savedStart, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return briefRecord{}, startNothing, err
	}
	if !found || brief.Owner != c.team.Owner {
		return briefRecord{}, startNothing, genhighbay.MakeNotFound(errors.New("there is no saved brief for this change"))
	}
	record, carded, err := c.cards.loadWorkflow(changeID)
	if err != nil {
		return briefRecord{}, startNothing, err
	}
	work, err := c.cards.classifyArchitectureBrief(brief, record)
	if err != nil {
		return briefRecord{}, startNothing, err
	}
	if err := work.requireOpen(); err != nil {
		return briefRecord{}, startNothing, err
	}
	if work.state == architectureBriefRefresh {
		return briefRecord{}, startNothing, genhighbay.MakeConflict(errors.New("The Architect is refreshing this feature on the authorized commit. Open its proposal to see the current step."))
	}
	if work.state == architectureBriefRepair {
		if err := work.checkCheckout(ctx, brief); err != nil {
			return briefRecord{}, startNothing, err
		}
		if !c.matchesBoundAdoption(*brief.Delivery.DesignTarget) ||
			!reflect.DeepEqual(brief.Delivery.briefRepositoryScope, delivery.briefRepositoryScope) {
			return briefRecord{}, startNothing, architectureRepairCheckoutChanged()
		}
	}
	if brief.startsEstablished() {
		established, err := c.firstUseEnded(ctx)
		if err != nil {
			return briefRecord{}, startNothing, err
		}
		if established {
			return c.startEstablishedRequest(ctx, brief, delivery)
		}
	}
	brief, changed, err := c.setFirstUseScope(ctx, brief, delivery, importCheck, carded)
	if !changed {
		return brief, startNothing, err
	}
	return brief, startFirstUse, err
}

// establishedStrategyRefusal refuses a strategy in a Start after the
// project's first merge: a strategy chose how first use set the project up.
const establishedStrategyRefusal = "this project's first change has merged, so a setup strategy no longer applies; " +
	"omit strategy and start the request on the current commit"

// startEstablishedRequest sends on brief, a request the person saved or let
// the Architect only plan before the project's first merge (startsEstablished),
// as an established request on the current checkout. No first-use check,
// baseline or migration runs, so a Start that names a strategy is refused, as
// are a commit other than the checkout's and a service the current inspection
// does not admit (validateRepositoryService), the rule savedScopeRecheck shows
// the person first. The request's original submission keeps its earlier
// choices. The Architect gets the request's first notice, or after a plan it
// already received, the notice that design may continue. The caller holds the
// workspace read lock and the card lock, so a landing is recorded wholly
// before or after this Start.
func (c *ControlPlane) startEstablishedRequest(
	ctx context.Context, brief briefRecord, delivery *briefDelivery,
) (briefRecord, savedStart, error) {
	if delivery.Strategy != nil {
		return briefRecord{}, startNothing, genhighbay.MakeUnprocessable(errors.New(establishedStrategyRefusal))
	}
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return briefRecord{}, startNothing, err
	}
	if err := validateAdoptionCommit(insp, target, delivery.Commit); err != nil {
		return briefRecord{}, startNothing, err
	}
	if err := validateRepositoryService(insp, delivery.Service); err != nil {
		return briefRecord{}, startNothing, err
	}
	delivery.DesignTarget = &target
	prior := brief.Delivery
	if prior != nil && !brief.firstNoticeUnconfirmed() {
		// The Architect knows the planned request; design may now continue.
		delivery.State, delivery.Resume = "sent", "owed"
	}
	if brief.OriginalSubmission == nil && brief.SubmissionKey != brief.ChangeID {
		brief.OriginalSubmission = &briefSubmissionScope{}
		if prior != nil {
			brief.OriginalSubmission.Scope = &prior.briefRepositoryScope
		}
	}
	if prior == nil || !reflect.DeepEqual(prior.briefRepositoryScope, delivery.briefRepositoryScope) {
		// The Architect reads the request again at the scope it now has.
		brief.ArchitectReadAt = nil
		brief.noteScopeChanged()
	}
	brief.Delivery = delivery
	return brief, startEstablished, c.cards.replaceBriefManifest(brief)
}

// readSavedScopeRecheck inspects the current checkout for the page of brief,
// a request startsEstablished names, after the project's first merge. It
// takes the workspace read lock for the inspection.
func (c *ControlPlane) readSavedScopeRecheck(
	ctx context.Context, brief briefRecord,
) (*genhighbay.SavedScopeRecheck, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return nil, err
	}
	return savedScopeRecheck(brief, insp, target), nil
}

// savedScopeRecheck reports the commit and service a Start of brief sends on
// the checkout insp read, by the rule startEstablishedRequest applies
// (validateRepositoryService): the saved service when it still applies, none
// once the repository has a serving entry point, and otherwise a choice of
// the module's main packages or a new service.
func savedScopeRecheck(
	brief briefRecord, insp repoclass.Inspection, target adoptionTarget,
) *genhighbay.SavedScopeRecheck {
	recheck := &genhighbay.SavedScopeRecheck{Commit: target.Commit}
	saved := brief.deliveryResult().Service
	switch {
	case !insp.HasFinding(repoclass.FindingNoServingEntrypoint):
		recheck.Service.SetOmit(&genhighbay.ServingEntrypointFound{})
	case saved.Kind() != "" && validateRepositoryService(insp, &saved) == nil:
		recheck.Service.SetKeep(&genhighbay.SavedServiceApplies{})
	default:
		recheck.Service.SetChoose(&genhighbay.ServiceChoiceRequired{MainPackages: adoptionPackages(insp)})
	}
	return recheck
}
