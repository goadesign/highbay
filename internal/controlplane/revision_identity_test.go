// These tests verify how current and retained Change Cards identify their
// agreements without loading an evaluation.
package controlplane

import (
	"slices"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSavedAgreementBindsItsEarlierRevisions refuses a saved Agreement whose
// earlier revision changes without changing the Agreement's ID.
func TestSavedAgreementBindsItsEarlierRevisions(t *testing.T) {
	t.Parallel()
	const owner = "owner"
	card := &genhighbay.ChangeCard{
		ChangeID: "receipt", Status: StatusConfirmed, Summary: "Record receipts.",
		BasedOn: revisionReferences([]changeRevision{{ChangeID: "refunds", RequestRevision: strings.Repeat("a", 64)}}),
	}
	revision, err := computeCanonicalRevision(card, owner, "")
	require.NoError(t, err)
	card.RequestRevision = revision
	saved := savedCardOf(card)
	loaded, _, err := decodeRevision(card.ChangeID, owner, saved, "", nil, nil, nil, "", nil, nil, nil, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, card.BasedOn, loaded.BasedOn)

	saved.BasedOn[0].RequestRevision = strings.Repeat("b", 64)
	_, _, err = decodeRevision(card.ChangeID, owner, saved, "", nil, nil, nil, "", nil, nil, nil, nil, nil)
	assert.ErrorContains(t, err, "does not match its request_revision")
}

// TestProposalRefreshBindsReviewToSelectedCommit keeps older revision IDs
// readable and rejects reuse of review evidence on another selected source.
func TestProposalRefreshBindsReviewToSelectedCommit(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	card := &genhighbay.ChangeCard{ChangeID: "receipt", Status: StatusNeedsConfirmation, Summary: "Record receipts."}
	const owner = "owner"
	basis := &madeFromSnapshot{Start: madeFromStart{Write: 1, ProjectCommit: strings.Repeat("a", 40)}}
	before := storedRevision{card: card, madeFrom: basis}
	revision, err := computeCanonicalRevision(card, owner, "")
	require.NoError(t, err)
	legacy, err := computeCanonicalRevisionWithEvidence(card, owner, "", nil, nil, nil, nil, nil, nil, basis)
	require.NoError(t, err)
	require.Equal(t, revision, legacy, "the existing commit recorded by an ordinary proposal retains its old identity")

	selected := cloneMadeFromSnapshot(basis)
	selected.Start.Origin = projectRefreshOrigin
	after := storedRevision{card: card, madeFrom: selected}
	next, err := computeCanonicalRevisionWithEvidence(card, owner, "", nil, nil, nil, nil, nil, nil, selected)
	require.NoError(t, err)
	require.NotEqual(t, legacy, next)
	card.RequestRevision = next
	_, _, err = decodeRevision(card.ChangeID, owner, savedCardOf(card), "", nil, nil, nil, "", nil, nil, nil, nil, selected)
	require.NoError(t, err)
	same, err := cp.cards.sameSkepticInputs(t.Context(), before, after)
	require.NoError(t, err)
	assert.False(t, same, "identical design text still needs a review of the explicitly selected source")

	// Declining returns to the confirmed card. Repeating a refresh on the
	// same source may publish the same revision ID but owes its own review.
	after.draftSeq = 1
	cp.applySkepticTransition(t.Context(), before, &after, true)
	firstReview := after.skepticPass.ReviewID
	require.NotEmpty(t, firstReview)
	confirmed := *card
	confirmed.Status = StatusConfirmed
	restored := storedRevision{card: &confirmed, madeFrom: selected, skepticPass: after.skepticPass}
	again := storedRevision{card: card, madeFrom: selected, draftSeq: 2}
	cp.applySkepticTransition(t.Context(), restored, &again, true)
	assert.Equal(t, after.card.RequestRevision, again.card.RequestRevision)
	assert.NotEqual(t, firstReview, again.skepticPass.ReviewID)

	altered := cloneMadeFromSnapshot(selected)
	altered.Start.ProjectCommit = strings.Repeat("b", 40)
	_, _, err = decodeRevision(card.ChangeID, owner, savedCardOf(card), "", nil, nil, nil, "", nil, nil, nil, nil, altered)
	require.ErrorContains(t, err, "does not match its request_revision")
}

// TestPredecessorRequiresRefreshedProjectSource prevents a later Build from
// using a predecessor whose authored files match but whose project source moved.
func TestPredecessorRequiresRefreshedProjectSource(t *testing.T) {
	t.Parallel()
	// Both Agreements keep the same authored design and promises.
	card := genhighbay.ChangeCard{ChangeID: "orders", Status: StatusConfirmed, Summary: "Record orders."}
	record := storedChangeCard{owner: "owner"}
	moduleCommit := strings.Repeat("a", 40)
	architecture := &savedArchitecture{DesignDigest: strings.Repeat("a", 64)}
	ordinary := &madeFromSnapshot{Start: madeFromStart{Write: 1, ProjectCommit: strings.Repeat("b", 40)}}
	// The comparison reads only the names of the saved evaluation files.
	evaluation := evaluationBinding{ref: &evaluationReference{
		Detail:   records.EvidenceReference{Digest: strings.Repeat("d", 64), Size: 1},
		Workflow: records.EvidenceReference{Digest: strings.Repeat("e", 64), Size: 1},
	}}
	original := storedRevision{
		card: &card, designCommit: moduleCommit, architecture: architecture, evaluation: evaluation, madeFrom: ordinary,
	}
	var err error
	card.RequestRevision, err = record.confirmedRevisionIdentity(&card, &original, nil, nil, false)
	require.NoError(t, err)
	record.designHistory = map[string]savedHistoricalDesign{
		card.RequestRevision: {Revision: revisionFileOf(original)},
	}
	priorProposal := card
	priorProposal.Status = StatusNeedsConfirmation
	priorProposal.RequestRevision, err = computeCanonicalRevision(&priorProposal, record.owner, moduleCommit)
	require.NoError(t, err)
	record.designHistory[priorProposal.RequestRevision] = savedHistoricalDesign{Revision: revisionFileOf(storedRevision{
		card: &priorProposal, designCommit: moduleCommit, architecture: architecture, evaluation: evaluation, madeFrom: ordinary,
	})}
	ordinaryAgreement := record
	ordinaryAgreement.card, ordinaryAgreement.designCommit = &card, moduleCommit
	ordinaryAgreement.architecture, ordinaryAgreement.madeFrom = architecture, ordinary
	equivalent, err := sameDesignCommitments(ordinaryAgreement, priorProposal.RequestRevision, card.RequestRevision, StatusNeedsConfirmation)
	require.NoError(t, err)
	assert.True(t, equivalent, "an ordinary proposal can match its Agreement")

	for _, tc := range []struct {
		name, project string
		matches       bool
	}{
		{"same project commit", ordinary.projectCommit(), true},
		{"different project commit", strings.Repeat("c", 40), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := card
			nextSource := &madeFromSnapshot{Start: madeFromStart{
				Write: 2, ProjectCommit: tc.project, Origin: projectRefreshOrigin,
			}}
			refreshed := storedRevision{card: &next, designCommit: moduleCommit, architecture: architecture, madeFrom: nextSource}
			next.RequestRevision, err = record.confirmedRevisionIdentity(&next, &refreshed, nil, nil, false)
			require.NoError(t, err)
			require.NotEqual(t, card.RequestRevision, next.RequestRevision)
			current := record
			current.card, current.designCommit, current.architecture, current.madeFrom = &next, moduleCommit, architecture, nextSource
			matches, err := sameDesignCommitments(current, card.RequestRevision, next.RequestRevision, StatusConfirmed)
			require.NoError(t, err)
			assert.Equal(t, tc.matches, matches)
		})
	}
}

// TestRecoveredAgreementCoversEndedChoices agrees to a dropped agreement's
// design from a newer source commit. Equal decisions keep its ID. Ending an
// earlier request's choice gives a new one, and older references stop matching.
func TestRecoveredAgreementCoversEndedChoices(t *testing.T) {
	t.Parallel()
	record := storedChangeCard{
		card:         &genhighbay.ChangeCard{ChangeID: "receipts", Status: StatusConfirmed, Summary: "Send receipts."},
		owner:        "owner",
		designCommit: "dropped",
	}
	ended := []savedDecisionChange{{DecisionKey: "format", Ended: &savedEndedChoice{
		Source: changeRevision{ChangeID: "earlier", RequestRevision: "agreed"}, Commitment: "Send a brief receipt.",
	}}}
	original := record.revisionInForce()
	first, err := record.confirmedRevisionIdentity(record.card, &original, nil, nil, false)
	require.NoError(t, err)
	recover := func(changes []savedDecisionChange) string {
		base := record.revisionInForce()
		base.designCommit = "recovered"
		revision, err := record.confirmedRevisionIdentity(record.card, &base, nil, changes, true)
		require.NoError(t, err)
		assert.Equal(t, "dropped", base.designCommit)
		return revision
	}
	assert.Equal(t, first, recover(nil))
	assert.NotEqual(t, first, recover(ended))

	current := original
	current.decisionChanges = ended
	assert.False(t, studioCommitmentsMatch(original, current, StatusConfirmed))
	assert.True(t, studioCommitmentsMatch(current, current, StatusConfirmed))
}

// TestConfirmedStudioChoicesKeepExactAgreementReferences preserves an
// unchanged authorization and can read both earlier Agreements after a new
// authorization. Replacing a saved choice invalidates the Agreement's ID.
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
	decisions := revisionDecisionAssessment{}
	firstChanges := record.agreementDecisionChanges(1, decisions, original)
	first, err := record.confirmedRevisionIdentity(card, &base, original, firstChanges, false)
	require.NoError(t, err)
	card.RequestRevision = first
	record.decisionAnswers = original
	record.decisionChanges = firstChanges
	record.draftSeq = 1

	// Reviewing the same choices again can change their order and evidence IDs.
	reordered := cloneDecisionAnswers(original)
	slices.Reverse(reordered)
	reordered[0].SeenRevision = "second proposal"
	base = record.revisionInForce()
	unchangedChanges := record.agreementDecisionChanges(2, decisions, reordered)
	unchanged, err := record.confirmedRevisionIdentity(card, &base, reordered, unchangedChanges, false)
	require.NoError(t, err)
	assert.Equal(t, first, unchanged)

	changed := cloneDecisionAnswers(original)
	changed[1].Answer = "Both teams"
	changed[1].Commitment = new("Send the receipt to the requester and the operating team.")
	nextChanges := record.agreementDecisionChanges(2, decisions, changed)
	next, err := record.confirmedRevisionIdentity(card, &base, changed, nextChanges, false)
	require.NoError(t, err)
	require.NotEqual(t, first, next, "a changed choice must produce a different agreement ID")

	reordered = cloneDecisionAnswers(changed)
	slices.Reverse(reordered)
	reordered[0].SeenRevision = "another proposal"
	reordered[0].VerifiedAtRevision = new("another reviewed proposal")
	sameChanges := record.agreementDecisionChanges(2, decisions, reordered)
	same, err := record.confirmedRevisionIdentity(card, &base, reordered, sameChanges, false)
	require.NoError(t, err)
	assert.Equal(t, next, same)

	secondCard := *card
	secondCard.RequestRevision = next
	firstFile := revisionFileOf(record.revisionInForce())
	record.designHistory = map[string]savedHistoricalDesign{first: {Revision: firstFile}}
	record.card = &secondCard
	record.decisionAnswers = changed
	record.decisionChanges = nextChanges
	record.draftSeq = 2

	base = record.revisionInForce()
	restoredChanges := record.agreementDecisionChanges(3, decisions, changed)
	restored, err := record.confirmedRevisionIdentity(&secondCard, &base, changed, restoredChanges, false)
	require.NoError(t, err)
	assert.Equal(t, next, restored)
	require.Len(t, restoredChanges, 2)
	assert.Equal(t, first, restoredChanges[0].AuthorizationRevision, "the older authorization is still carried")
	assert.Empty(t, restoredChanges[1].AuthorizationRevision, "the restored Agreement remains the source of the newer choice")

	read, found, err := record.revisionMetadataAt(first)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, original, read.decisionAnswers)
	matches, err := sameDesignCommitments(record, first, next, StatusConfirmed)
	require.NoError(t, err)
	assert.False(t, matches, "an earlier agreement cannot use the changed promise")

	base = record.revisionInForce()
	retakeChanges := record.agreementDecisionChanges(3, decisions, original)
	retake, err := record.confirmedRevisionIdentity(card, &base, original, retakeChanges, false)
	require.NoError(t, err)
	assert.NotEqual(t, first, retake, "reauthorizing the first promise gives it a new Agreement ID")

	secondFile := revisionFileOf(record.revisionInForce())
	record.designHistory[next] = savedHistoricalDesign{Revision: secondFile}
	record.card = card
	record.decisionAnswers = original
	record.decisionChanges = firstChanges
	record.draftSeq = 1
	read, found, err = record.revisionMetadataAt(next)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, changed, read.decisionAnswers)
	secondFile.DecisionAnswers = original
	_, _, err = record.revisionMetadataAt(next)
	assert.ErrorContains(t, err, "does not match its request_revision")
}

// TestAgreementIDCoversUnfinishedAnswers changes one part of an answer the
// design does not implement yet. What the person said changes the ID. How and
// when it was recorded does not.
func TestAgreementIDCoversUnfinishedAnswers(t *testing.T) {
	t.Parallel()
	card := &genhighbay.ChangeCard{ChangeID: "receipts", Status: StatusConfirmed, Summary: "Send receipts."}
	record := storedChangeCard{card: card, owner: "owner"}
	identity := func(answers []*genhighbay.DecisionAnswerState) string {
		base := record.revisionInForce()
		revision, err := record.confirmedRevisionIdentity(card, &base, answers, nil, false)
		require.NoError(t, err)
		return revision
	}
	original := []*genhighbay.DecisionAnswerState{
		{DecisionKey: "delivery", Answer: "Send it on Monday.", Status: decisionStatusPendingArchitect, SeenRevision: "first"},
		{
			DecisionKey: "format", Answer: "Brief", Commitment: new("Record the result."),
			Status: decisionStatusOptionsUpdated, SeenRevision: "first",
		},
	}
	for name, test := range map[string]struct {
		change func(answers []*genhighbay.DecisionAnswerState)
		sameID bool
	}{
		"own words":      {change: func(a []*genhighbay.DecisionAnswerState) { a[0].Answer = "Send it on Friday." }},
		"question":       {change: func(a []*genhighbay.DecisionAnswerState) { a[0].DecisionKey = "schedule" }},
		"option label":   {change: func(a []*genhighbay.DecisionAnswerState) { a[1].Answer = "Short" }},
		"option promise": {change: func(a []*genhighbay.DecisionAnswerState) { a[1].Commitment = new("Record the time.") }},
		"order":          {change: slices.Reverse[[]*genhighbay.DecisionAnswerState], sameID: true},
		"status and version": {sameID: true, change: func(a []*genhighbay.DecisionAnswerState) {
			a[0].Status, a[0].SeenRevision = decisionStatusOptionsUpdated, "second"
			a[1].Status, a[1].SupersededBy = decisionStatusSuperseded, new("intervening_edit")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			changed := cloneDecisionAnswers(original)
			test.change(changed)
			assert.Equal(t, test.sameID, identity(original) == identity(changed))
		})
	}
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
	_, _, err = decodeRevision(card.ChangeID, owner, savedCardOf(card), "", nil, nil, nil, "", nil, choices, nil, nil, nil)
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
	assert.True(t, studioCommitmentsMatch(proposal, agreement, StatusNeedsConfirmation))
	assert.False(t, studioCommitmentsMatch(proposal, agreement, StatusConfirmed),
		"a pending predecessor cannot add authorization to a saved Agreement")

	proposal.decisionAnswers = []*genhighbay.DecisionAnswerState{
		confirmedChoiceForIdentity("recipient", "Requester only", "Send the receipt to the requester."),
	}
	assert.True(t, studioCommitmentsMatch(proposal, agreement, StatusNeedsConfirmation), "the authorized promise is unchanged")

	proposal.decisionAnswers[0].Commitment = new("Send the receipt to both teams.")
	assert.False(t, studioCommitmentsMatch(proposal, agreement, StatusNeedsConfirmation))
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
