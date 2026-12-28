// This file owns the person's Plan change on a repository request: it
// admits a plan where the request's actions offer it (canPlan), saves the
// planning delivery with its first notice claimed, sends that notice, and
// refuses a proposal until the person starts design.
package controlplane

import (
	"context"
	"errors"
	"reflect"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// planSavedRepositoryBrief carries out the person's Plan change on a saved
// request where its actions offer Plan (briefActions). A request without a
// delivery, or planned or started on another commit, gets a planning delivery
// on the current commit. A request started on this commit and still waiting
// for its first notice while the tests fail keeps its start and gets that
// notice now. Either way the notice is claimed under the card lock that
// admits the plan, and the server sends it. A repeated plan, after the notice
// was claimed for the same scope on this commit, returns the request as it
// is.
func (c *ControlPlane) planSavedRepositoryBrief(
	ctx context.Context, p *genhighbay.StartSavedRepositoryBriefPayload,
) (briefRecord, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	brief, claimed, err := c.admitSavedPlan(ctx, p)
	c.mu.Unlock()
	if err != nil {
		return briefRecord{}, err
	}
	if claimed {
		c.deliverPlanningNotice(ctx, brief.ChangeID, brief.Delivery.Commit)
	}
	return brief, nil
}

// admitSavedPlan checks the plan against the saved request and the checkout
// and saves it with its first notice claimed, which claimed reports. The
// caller holds the workspace read lock and the card lock.
func (c *ControlPlane) admitSavedPlan(
	ctx context.Context, p *genhighbay.StartSavedRepositoryBriefPayload,
) (_ briefRecord, claimed bool, _ error) {
	brief, found, err := c.cards.loadBrief(p.ChangeID)
	if err != nil {
		return briefRecord{}, false, err
	}
	if !found || brief.Owner != c.team.Owner {
		return briefRecord{}, false, genhighbay.MakeNotFound(errors.New("there is no saved brief for this change"))
	}
	if brief.ArchitectureRepairFor != "" {
		return briefRecord{}, false, genhighbay.MakeConflict(errors.New("Open the original proposal to work on its separate architecture repair."))
	}
	if _, proposed, err := c.cards.loadWorkflow(p.ChangeID); err != nil {
		return briefRecord{}, false, err
	} else if proposed {
		return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this request already has a Change Card; open it in the workspace"))
	}
	delivery := queuedRepositoryDelivery(p.Commit, p.Service)
	delivery.Strategy, delivery.Planning = p.Strategy, true
	prior := brief.Delivery
	if prior != nil && prior.Commit == p.Commit && (prior.State == "sending" || prior.State == "sent") &&
		reflect.DeepEqual(prior.briefRepositoryScope, delivery.briefRepositoryScope) {
		// The Architect was already told about this scope on this commit.
		return brief, false, nil
	}
	reading, err := c.repositoryBriefAdoption(ctx, p.ChangeID, delivery, p.ImportCheckOpID)
	if err != nil {
		return briefRecord{}, false, err
	}
	plan := c.briefActions(brief, reading, nil).Plan
	if prior != nil && !prior.Planning && prior.Commit == p.Commit {
		// A start on this commit stays authorized; only its first notice is sent early.
		if !reflect.DeepEqual(prior.briefRepositoryScope, delivery.briefRepositoryScope) {
			return briefRecord{}, false, genhighbay.MakeConflict(errors.New("this brief already started with a different repository scope"))
		}
		if !plan {
			return briefRecord{}, false, planChanged()
		}
		prior.State, prior.Resume = "sending", "checking"
		return brief, true, c.cards.replaceBriefManifest(brief)
	}
	if err := admitPlan(plan, delivery); err != nil {
		return briefRecord{}, false, err
	}
	if brief.OriginalSubmission == nil && brief.SubmissionKey != brief.ChangeID {
		brief.OriginalSubmission = &briefSubmissionScope{}
		if prior != nil {
			brief.OriginalSubmission.Scope = &prior.briefRepositoryScope
		}
	}
	brief.Delivery = delivery
	// The plan authorizes a scope the Architect has not read, as a start
	// does: a write it prepared on an earlier read no longer names the
	// current revision.
	brief.ArchitectReadAt = nil
	brief.noteScopeChanged()
	return brief, true, c.cards.replaceBriefManifest(brief)
}

// admitPlan makes delivery, admitted for the inspected commit, the request's
// planning delivery when plan reports that the request's actions offer Plan
// there (briefActions, or canPlan for a new request): the notice is claimed,
// and no design target is authorized. A plan that no longer holds is refused
// so the browser keeps the draft and shows the current choices.
func admitPlan(plan bool, delivery *briefDelivery) error {
	if delivery.Strategy != nil && *delivery.Strategy == "migrate_first" {
		return genhighbay.MakeUnprocessable(errors.New("a request that migrates first starts once the tests pass; save it or start it"))
	}
	if !plan {
		return planChanged()
	}
	delivery.Planning, delivery.State, delivery.DesignTarget = true, "sending", nil
	return nil
}

// planChanged refuses a plan the checkout no longer allows.
func planChanged() error {
	return genhighbay.MakeConflict(errors.New("the checks of this commit changed; review the request and choose again"))
}

// deliverPlanningNotice sends, in server-owned work, the first notice a plan
// claimed; see postFirstNotice.
func (c *ControlPlane) deliverPlanningNotice(ctx context.Context, changeID string, commit genhighbay.RepositoryCommit) {
	ctx = context.WithoutCancel(ctx)
	c.work.start(checkWork, func() { c.postFirstNotice(ctx, changeID, commit) })
}

// planWaitsForStart refuses a proposal for a request the person let the
// Architect plan without starting design.
func planWaitsForStart() error {
	return genhighbay.MakeConflict(errors.New("the person asked only for a plan of this request; wait until they start it"))
}
