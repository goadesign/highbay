// This file checks what a design's earlier requests show now and which of
// them Agree can include.
package controlplane

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEarlierRequestStatesFollowEachChangeCard reads one design's earlier
// requests against Change Cards in every state they can be in. Each request
// keeps the revision the design recorded. Only a leading run of agreements
// that keep the recorded commitments is included by Agree; a later agreement
// keeps its state without being included.
func TestEarlierRequestStatesFollowEachChangeCard(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, buildFixtureOptions(t, Options{}))
	// agreed is confirmed with the commitments its proposal recorded.
	agreedProposal := evaluatedProposal(t, cp, "chg-agreed", "Refunds up to $50 are instant.")
	agreed := confirmUnchanged(t, cp, agreedProposal)
	require.NotEqual(t, agreedProposal.RequestRevision, agreed.RequestRevision, "Agree saves a new revision")
	// later has an agreement and a newer proposal waiting beside it.
	laterProposal := evaluatedProposal(t, cp, "chg-later", "Send a refund receipt.")
	laterAgreed := confirmUnchanged(t, cp, laterProposal)
	laterNext := proposeRevision(t, cp, "chg-later", laterAgreed.RequestRevision, "Send a refund receipt by email.").ProposedRevision
	require.NotNil(t, laterNext)
	// waiting is a proposal nobody agreed to yet.
	waiting := evaluatedProposal(t, cp, "chg-waiting", "Refund to the original card.")
	// answered was agreed with an answer its proposal left open.
	answeredProposal := evaluatedProposal(t, cp, "chg-answered", "Refunds up to $50 are instant.", refundTaxQuestion())
	answered, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg-answered", RequestRevision: answeredProposal.RequestRevision,
		Answers: map[string]string{"chg-answered-ambiguity-01": "with_tax"}, Examples: answeredProposal.Examples,
	})
	require.NoError(t, err)
	// elsewhere belongs to another person.
	elsewhere := saveProposedCardFixture(t, cp, "bob@example.com", "chg-elsewhere", "Refund in store credit.",
		refundAnalysis("Refund in store credit."))
	missing := changeRevision{ChangeID: "chg-missing", RequestRevision: agreedProposal.RequestRevision}

	for _, tc := range []struct {
		name     string
		basis    []changeRevision
		states   []genhighbay.EarlierRequestState
		included []*genhighbay.BuildAgreement
	}{
		{
			name:     "an agreement that keeps the recorded commitments",
			basis:    []changeRevision{{ChangeID: "chg-agreed", RequestRevision: agreedProposal.RequestRevision}},
			states:   []genhighbay.EarlierRequestState{agreedAt(agreed)},
			included: []*genhighbay.BuildAgreement{{ChangeID: "chg-agreed", RequestRevision: agreed.RequestRevision}},
		},
		{
			name:     "an agreement recorded with a newer proposal waiting beside it",
			basis:    []changeRevision{{ChangeID: "chg-later", RequestRevision: laterProposal.RequestRevision}},
			states:   []genhighbay.EarlierRequestState{agreedAt(laterAgreed)},
			included: []*genhighbay.BuildAgreement{{ChangeID: "chg-later", RequestRevision: laterAgreed.RequestRevision}},
		},
		{
			name:   "the newer proposal beside an agreement",
			basis:  []changeRevision{{ChangeID: "chg-later", RequestRevision: laterNext.RequestRevision}},
			states: []genhighbay.EarlierRequestState{waitingAt(laterNext.Summary, laterNext.Examples)},
		},
		{
			name:   "a proposal that waits for Agree",
			basis:  []changeRevision{{ChangeID: "chg-waiting", RequestRevision: waiting.RequestRevision}},
			states: []genhighbay.EarlierRequestState{waitingAt(waiting.Summary, waiting.Examples)},
		},
		{
			name:   "an agreement with different commitments than recorded",
			basis:  []changeRevision{{ChangeID: "chg-answered", RequestRevision: answeredProposal.RequestRevision}},
			states: []genhighbay.EarlierRequestState{revisedState},
		},
		{
			name:   "the agreement itself",
			basis:  []changeRevision{{ChangeID: "chg-answered", RequestRevision: answered.RequestRevision}},
			states: []genhighbay.EarlierRequestState{agreedAt(answered)},
			included: []*genhighbay.BuildAgreement{
				{ChangeID: "chg-answered", RequestRevision: answered.RequestRevision},
			},
		},
		{
			name:   "a missing card and another person's card",
			basis:  []changeRevision{missing, {ChangeID: "chg-elsewhere", RequestRevision: elsewhere.RequestRevision}},
			states: []genhighbay.EarlierRequestState{unavailableState, unavailableState},
		},
		{
			name: "an agreement after a proposal",
			basis: []changeRevision{
				{ChangeID: "chg-waiting", RequestRevision: waiting.RequestRevision},
				{ChangeID: "chg-agreed", RequestRevision: agreedProposal.RequestRevision},
			},
			states: []genhighbay.EarlierRequestState{waitingAt(waiting.Summary, waiting.Examples), agreedAt(agreed)},
		},
		{
			name: "an agreement, a proposal, then another agreement",
			basis: []changeRevision{
				{ChangeID: "chg-agreed", RequestRevision: agreedProposal.RequestRevision},
				{ChangeID: "chg-waiting", RequestRevision: waiting.RequestRevision},
				{ChangeID: "chg-later", RequestRevision: laterProposal.RequestRevision},
			},
			states: []genhighbay.EarlierRequestState{
				agreedAt(agreed), waitingAt(waiting.Summary, waiting.Examples), agreedAt(laterAgreed),
			},
			included: []*genhighbay.BuildAgreement{{ChangeID: "chg-agreed", RequestRevision: agreed.RequestRevision}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			basis := make([]*genhighbay.ChangeRevision, len(tc.basis))
			want := make([]*genhighbay.EarlierRequest, len(tc.basis))
			for i, reference := range tc.basis {
				basis[i] = &genhighbay.ChangeRevision{ChangeID: reference.ChangeID, RequestRevision: reference.RequestRevision}
				want[i] = &genhighbay.EarlierRequest{
					ChangeID: reference.ChangeID, RequestRevision: reference.RequestRevision, State: tc.states[i],
				}
			}
			cp.mu.RLock()
			included, earlier, err := cp.designPredecessors(agreedOwner, &genhighbay.ChangeCard{
				Status: StatusNeedsConfirmation, BasedOn: basis,
			})
			cp.mu.RUnlock()
			require.NoError(t, err)
			assert.Equal(t, want, earlier, "each earlier request keeps its recorded revision")
			assert.Equal(t, nonNilSlice(tc.included), included)
		})
	}
}

// evaluatedProposal saves agreedOwner's proposal for changeID with its
// evaluated design, as a real proposal has, so Agree keeps it in the card's
// history.
func evaluatedProposal(
	t *testing.T, cp *ControlPlane, changeID, summary string, questions ...*genhighbay.CP1AnalysisAmbiguity,
) *genhighbay.ChangeCard {
	t.Helper()
	saveProposedCardFixture(t, cp, agreedOwner, changeID, summary, refundAnalysis(summary, questions...))
	return attachBuildSnapshot(t, cp, changeID)
}

// TestStudioSnapshotIncludesEarlierRequestStates reads a dependent proposal
// and checks each predecessor's current state alongside its recorded revision.
func TestStudioSnapshotIncludesEarlierRequestStates(t *testing.T) {
	t.Parallel()
	cp, earlier, dependent := dependentProposalFixture(t)
	user := asCaller(pageOwner, CallerUser)
	snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &dependent.ChangeID, RequestRevision: &dependent.RequestRevision,
	})
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.EarlierRequest{{
		ChangeID: earlier.ChangeID, RequestRevision: earlier.RequestRevision, State: waitingAt(earlier.Summary, earlier.Examples),
	}}, snapshot.BasedOn)
	assert.Empty(t, snapshot.AgreedPredecessors, "a waiting proposal is not included by Agree")
}

// The states an earlier request can show without any terms to review.
var (
	revisedState     = genhighbay.NewEarlierRequestStateRevised(&genhighbay.RevisedEarlierRequest{})
	unavailableState = genhighbay.NewEarlierRequestStateUnavailable(&genhighbay.UnavailableEarlierRequest{})
)

// waitingAt names a waiting fixture proposal that has no decisions or draft answers.
func waitingAt(summary string, examples []*genhighbay.AcceptanceExample) genhighbay.EarlierRequestState {
	return genhighbay.NewEarlierRequestStateProposal(&genhighbay.EarlierProposal{
		Summary: summary,
		Review: &genhighbay.AgreementReview{
			Predecessors: []*genhighbay.ChangeRevision{}, Answers: []*genhighbay.AgreementAnswer{},
			Examples: nonNilSlice(examples), Choices: []*genhighbay.AgreementChoice{}, Removals: []*genhighbay.DroppedChoice{},
		},
	})
}

// agreedAt is the state of an earlier request whose current agreement is
// agreement, naming its exact revision.
func agreedAt(agreement *genhighbay.ChangeCard) genhighbay.EarlierRequestState {
	return genhighbay.NewEarlierRequestStateAgreed(&genhighbay.EarlierRequestAgreement{
		AgreedRevision: agreement.RequestRevision,
	})
}

// confirmUnchanged agrees to proposal exactly as proposed.
func confirmUnchanged(t *testing.T, cp *ControlPlane, proposal *genhighbay.ChangeCard) *genhighbay.ChangeCard {
	t.Helper()
	agreed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
		Answers: map[string]string{}, Examples: proposal.Examples,
	})
	require.NoError(t, err)
	return agreed
}
