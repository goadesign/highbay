// This file supplies saved review IDs to fixtures that exercise other Studio behavior.
package controlplane

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// fixtureReviewID reads the server-issued identity of the desired occurrence.
func fixtureReviewID(t *testing.T, cp *ControlPlane, changeID, revision string) genhighbay.ReviewID {
	t.Helper()
	cp.mu.RLock()
	record, found, err := cp.cards.loadWorkflow(changeID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	if !found {
		return "review_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	}
	latest := record.latest()
	if latest.card.Status == StatusNeedsConfirmation && latest.card.RequestRevision == revision {
		return genhighbay.ReviewID(latest.skepticPass.ReviewID)
	}
	if waived := record.earlyAgreementReview; waived.ProposalRevision == revision {
		return genhighbay.ReviewID(waived.ReviewID)
	}
	for _, waived := range record.waivedReviewHistory {
		if waived.ProposalRevision == revision {
			return genhighbay.ReviewID(waived.ReviewID)
		}
	}
	if past := record.designHistory[revision].Revision; past != nil && past.SkepticPass.ReviewID != "" {
		return genhighbay.ReviewID(past.SkepticPass.ReviewID)
	}
	return genhighbay.ReviewID(latest.skepticPass.ReviewID)
}

// submitDesignReviewFixture binds the report once so a retry keeps its identity.
func submitDesignReviewFixture(
	t *testing.T, cp *ControlPlane, ctx context.Context, payload *genhighbay.SubmitDesignReviewPayload,
) (*genhighbay.SkepticAssignmentOutcome, error) {
	t.Helper()
	if payload.ReviewID == "" {
		payload.ReviewID = fixtureReviewID(t, cp, payload.ChangeID, payload.ReviewedRevision)
	}
	return cp.SubmitDesignReview(ctx, payload)
}

// readAgreementReviewFixture opens the exact waiting proposal as its reader.
func readAgreementReviewFixture(
	t *testing.T, cp *ControlPlane, ctx context.Context, card *genhighbay.ChangeCard,
) *genhighbay.AgreementReview {
	t.Helper()
	snapshot := readDecisionSnapshot(t, cp, ctx, card.ChangeID, card.RequestRevision)
	require.NotNil(t, snapshot.Agreement)
	require.NotNil(t, snapshot.Agreement.Review)
	return snapshot.Agreement.Review
}

// confirmStudioFixture submits the exact waiver, and the choices the waiting
// proposal lists now, when an unrelated fixture leaves them out.
func confirmStudioFixture(
	t *testing.T, cp *ControlPlane, ctx context.Context, payload *genhighbay.ConfirmIntentPayload,
) (*genhighbay.ChangeCard, error) {
	t.Helper()
	if payload.WaiveSkeptic && payload.WaiveReviewID == nil {
		payload.WaiveReviewID = new(fixtureReviewID(t, cp, payload.ChangeID, payload.RequestRevision))
	}
	if payload.ReviewedChoices == nil && payload.ReviewedRemovals == nil {
		cp.mu.RLock()
		record, found, err := cp.cards.loadWorkflow(payload.ChangeID)
		var review *genhighbay.AgreementReview
		if err == nil && found && record.latest().card.Status == StatusNeedsConfirmation {
			review, err = cp.proposalAgreementReview(record, record.latest())
		}
		cp.mu.RUnlock()
		require.NoError(t, err)
		if review != nil {
			payload.ReviewedChoices, payload.ReviewedRemovals = review.Choices, review.Removals
		}
	}
	return cp.ConfirmIntent(ctx, payload)
}
