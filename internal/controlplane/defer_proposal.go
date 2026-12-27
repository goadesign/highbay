// This file records when the owner postpones a proposal review.
package controlplane

import (
	"context"
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// DeferProposal removes the exact proposal's actions from Needs you while
// keeping its review, open questions, and available Agreement in Work.
func (c *ControlPlane) DeferProposal(ctx context.Context, p *genhighbay.ChangeRevision) (*genhighbay.WorkspaceOverview, error) {
	if _, err := c.ownedTeam(ctx); err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	if err := c.deferProposal(principal, *p); err != nil {
		return nil, err
	}
	return c.GetWorkspace(ctx)
}

// deferProposal saves the postponed review only while that proposal is current.
func (c *ControlPlane) deferProposal(principal Principal, proposal genhighbay.ChangeRevision) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	record, err := c.ownedCard(principal, proposal.ChangeID)
	if err != nil {
		return err
	}
	latest := record.latest().card
	if latest.Status != StatusNeedsConfirmation || latest.RequestRevision != proposal.RequestRevision {
		return genhighbay.MakeConflict(errors.New("Read the current proposal before postponing its review."))
	}
	if record.deferredProposalRevision == proposal.RequestRevision {
		return nil
	}
	record.deferredProposalRevision = proposal.RequestRevision
	return c.cards.save(record)
}

// proposalDeferred reports whether the owner postponed the review of the
// record's current proposal. GetWorkspace keeps its actions in Work,
// ProjectStatus names no request for it, and saving the card keeps the
// postponement. A newer revision can ask the owner to act.
func (r storedChangeCard) proposalDeferred() bool {
	latest := r.latest().card
	return latest.Status == StatusNeedsConfirmation && latest.RequestRevision == r.deferredProposalRevision
}
