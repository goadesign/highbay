// These tests verify how current and retained Change Cards identify their
// agreements without loading an evaluation.
package controlplane

import (
	"slices"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestConfirmedStudioChoicesKeepExactAgreementReferences reuses the ID of an
// identical retake and reads both agreements after adopting A, B, then A again.
// Replacing a saved choice invalidates the agreement's ID.
func TestConfirmedStudioChoicesKeepExactAgreementReferences(t *testing.T) {
	t.Parallel()
	card := &genhighbay.ChangeCard{
		ChangeID: "receipts", Status: StatusConfirmed, Summary: "Send receipts.",
	}
	record := storedChangeCard{card: card, owner: "owner"}
	original := []*genhighbay.DecisionAnswerState{
		confirmedChoiceForIdentity("format", "Brief", "Record the result."),
		confirmedChoiceForIdentity("recipient", "Requester", "Send the receipt to the requester."),
	}
	base := record.revisionInForce()
	first, err := record.confirmedRevisionIdentity(card, &base, original, false)
	require.NoError(t, err)
	card.RequestRevision = first
	record.decisionAnswers = original

	// Reviewing the same choices again can change their order and evidence IDs.
	reordered := cloneDecisionAnswers(original)
	slices.Reverse(reordered)
	reordered[0].SeenRevision = "second proposal"
	base = record.revisionInForce()
	unchanged, err := record.confirmedRevisionIdentity(card, &base, reordered, false)
	require.NoError(t, err)
	assert.Equal(t, first, unchanged)

	changed := cloneDecisionAnswers(original)
	changed[1].Answer = "Both teams"
	changed[1].Commitment = new("Send the receipt to the requester and the operating team.")
	next, err := record.confirmedRevisionIdentity(card, &base, changed, false)
	require.NoError(t, err)
	require.NotEqual(t, first, next, "a changed choice must produce a different agreement ID")

	reordered = cloneDecisionAnswers(changed)
	slices.Reverse(reordered)
	reordered[0].SeenRevision = "another proposal"
	reordered[0].VerifiedAtRevision = new("another reviewed proposal")
	same, err := record.confirmedRevisionIdentity(card, &base, reordered, false)
	require.NoError(t, err)
	assert.Equal(t, next, same)

	secondCard := *card
	secondCard.RequestRevision = next
	firstFile := revisionFileOf(record.revisionInForce())
	record.designHistory = map[string]savedHistoricalDesign{first: {Revision: firstFile}}
	record.card = &secondCard
	record.decisionAnswers = changed

	read, found, err := record.revisionMetadataAt(first)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, original, read.decisionAnswers)
	matches, err := sameDesignCommitments(record, first, next)
	require.NoError(t, err)
	assert.False(t, matches, "an earlier agreement cannot use the changed promise")

	base = record.revisionInForce()
	retake, err := record.confirmedRevisionIdentity(card, &base, original, false)
	require.NoError(t, err)
	assert.Equal(t, first, retake)

	secondFile := revisionFileOf(record.revisionInForce())
	record.designHistory[next] = savedHistoricalDesign{Revision: secondFile}
	record.card = card
	record.decisionAnswers = original
	read, found, err = record.revisionMetadataAt(next)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, changed, read.decisionAnswers)
	secondFile.DecisionAnswers = original
	_, _, err = record.revisionMetadataAt(next)
	assert.ErrorContains(t, err, "does not match its request_revision")
}

// TestSavedAgreementRejectsAddedChoices requires the reader to reject choices
// added to an agreement whose ID was computed without them.
func TestSavedAgreementRejectsAddedChoices(t *testing.T) {
	t.Parallel()
	const owner = "owner"
	card := &genhighbay.ChangeCard{
		ChangeID: "receipts", Status: StatusConfirmed, Summary: "Send receipts.",
	}
	revision, err := computeCanonicalRevision(card, owner, "")
	require.NoError(t, err)
	card.RequestRevision = revision
	choices := []*genhighbay.DecisionAnswerState{
		confirmedChoiceForIdentity("recipient", "Requester", "Send the receipt to the requester."),
	}
	_, _, err = decodeRevision(card.ChangeID, owner, savedCardOf(card), "", nil, nil, nil, "", nil, choices, nil)
	assert.ErrorContains(t, err, "does not match its request_revision")
}

// TestStudioPredecessorCanAuthorizeAnOpenChoice allows a pending proposal to
// gain a commitment at Agreement while preserving one it already authorized.
func TestStudioPredecessorCanAuthorizeAnOpenChoice(t *testing.T) {
	t.Parallel()
	proposal := storedRevision{card: &genhighbay.ChangeCard{Status: StatusNeedsConfirmation}}
	agreement := storedRevision{
		card: &genhighbay.ChangeCard{Status: StatusConfirmed},
		decisionAnswers: []*genhighbay.DecisionAnswerState{
			confirmedChoiceForIdentity("recipient", "Requester", "Send the receipt to the requester."),
		},
	}
	assert.True(t, studioCommitmentsMatch(proposal, agreement))

	proposal.decisionAnswers = []*genhighbay.DecisionAnswerState{
		confirmedChoiceForIdentity("recipient", "Requester only", "Send the receipt to the requester."),
	}
	assert.True(t, studioCommitmentsMatch(proposal, agreement), "the authorized promise is unchanged")

	proposal.decisionAnswers[0].Commitment = new("Send the receipt to both teams.")
	assert.False(t, studioCommitmentsMatch(proposal, agreement))
}

// confirmedChoiceForIdentity supplies one verified option for identity tests.
func confirmedChoiceForIdentity(key, label, commitment string) *genhighbay.DecisionAnswerState {
	return &genhighbay.DecisionAnswerState{
		DecisionKey:        key,
		Answer:             label,
		Commitment:         &commitment,
		SeenRevision:       "proposal",
		VerifiedAtRevision: new("reviewed proposal"),
		Status:             decisionStatusConfirmed,
	}
}
