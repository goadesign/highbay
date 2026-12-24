// This file records when the owner postpones a proposal review.
package controlplane

import (
	"context"
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// DeferProposal removes the exact proposal and its open questions from Needs
// you while retaining the ability to read, answer, and agree to it.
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
// record's current proposal. GetWorkspace then keeps the proposal and its
// questions in Work rather than Needs you, ProjectStatus names no request for
// it, and saving the card keeps the postponement. A newer revision is not
// deferred.
func (r storedChangeCard) proposalDeferred() bool {
	latest := r.latest().card
	return latest.Status == StatusNeedsConfirmation && latest.RequestRevision == r.deferredProposalRevision
}
