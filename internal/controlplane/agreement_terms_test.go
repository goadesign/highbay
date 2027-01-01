// These tests check that agreeing to a proposal saves only the choices, and
// ends only the earlier choices, that the person was shown.
package controlplane

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgreementSavesOnlyReviewedTerms opens a proposal, changes what agreeing
// would save or end while its ID stays the same, then agrees from the first
// view. Highbay refuses without saving. Agreeing from the current view works.
func TestAgreementSavesOnlyReviewedTerms(t *testing.T) {
	t.Parallel()
	const live, request = "Stream timeline over HTTP SSE", "Show timeline on request"
	for _, test := range []struct {
		name string
		// open saves the proposal the person reads first.
		open func(*declinedAnswersFixture)
		// change acts from another tab. It is nil when nothing changes.
		change func(*declinedAnswersFixture)
		// refused reports whether the first view may no longer agree.
		refused bool
		// choices and removals map each Decision to the current answer.
		choices, removals map[string]string
	}{
		{
			name: "changed answer",
			open: func(f *declinedAnswersFixture) {
				f.propose("design", declinedAgreedKey)
				f.answer(declinedAgreedKey, 0)
			},
			change:  func(f *declinedAnswersFixture) { f.answer(declinedAgreedKey, 1) },
			refused: true, choices: map[string]string{declinedAgreedKey: request},
		},
		{
			name: "answer changed and changed back",
			open: func(f *declinedAnswersFixture) {
				f.propose("design", declinedAgreedKey)
				f.answer(declinedAgreedKey, 1)
			},
			change: func(f *declinedAnswersFixture) {
				f.answer(declinedAgreedKey, 0)
				f.answer(declinedAgreedKey, 1)
			},
			choices: map[string]string{declinedAgreedKey: request},
		},
		{
			name: "added answer on an unfinished Flow",
			open: func(f *declinedAnswersFixture) {
				f.decisions[declinedNewKey].FlowKey = declinedLaterFlow
				f.propose("design", declinedNewKey)
			},
			change:  func(f *declinedAnswersFixture) { f.answer(declinedNewKey, 0) },
			refused: true, choices: map[string]string{declinedNewKey: "Email the summary"},
		},
		{
			name: "choice kept from the agreement",
			open: func(f *declinedAnswersFixture) {
				f.agreeToTimeline()
				f.revise("next", declinedAgreedKey)
			},
			choices: map[string]string{declinedAgreedKey: live},
		},
		{
			name: "accepted removal",
			open: func(f *declinedAnswersFixture) {
				f.agreeToTimeline()
				f.revise("without the question")
			},
			change:  func(f *declinedAnswersFixture) { f.saveAppliedRemoval() },
			refused: true, removals: map[string]string{declinedAgreedKey: live},
		},
		{
			name: "removal of an answer changed on a draft",
			open: func(f *declinedAnswersFixture) {
				f.agreeToTimeline()
				f.revise("changed", declinedAgreedKey)
				f.answer(declinedAgreedKey, 1)
				f.revise("without the question")
				f.saveAppliedRemoval()
			},
			removals: map[string]string{declinedAgreedKey: live},
		},
		{
			name: "removed choice restored",
			open: func(f *declinedAnswersFixture) {
				f.agreeToTimeline()
				f.revise("without the question")
				f.saveAppliedRemoval()
				f.revise("restored", declinedAgreedKey)
				f.answer(declinedAgreedKey, 0)
			},
			choices: map[string]string{declinedAgreedKey: live},
		},
		{
			name: "removed choice replaced",
			open: func(f *declinedAnswersFixture) {
				f.agreeToTimeline()
				f.revise("without the question")
				f.saveAppliedRemoval()
				f.revise("replaced", declinedAgreedKey)
				f.answer(declinedAgreedKey, 1)
			},
			choices: map[string]string{declinedAgreedKey: request},
		},
		{
			name: "removal on a declined proposal",
			open: func(f *declinedAnswersFixture) {
				f.agreeToTimeline()
				f.revise("without the question")
				f.saveAppliedRemoval()
				f.decline()
				f.revise("next", declinedAgreedKey)
			},
			choices: map[string]string{declinedAgreedKey: live},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newDeclinedAnswersFixture(t)
			require.Equal(t, live, f.decisions[declinedAgreedKey].Options[0].Label)
			test.open(f)
			proposal := f.latest()
			first := f.terms()
			if test.change != nil {
				test.change(f)
			}
			require.Equal(t, proposal, f.latest())
			before := loadMetadataRecord(t, f.cp, f.card.ChangeID)
			if test.refused {
				err := f.agreeTo(first)
				assertServiceError(t, err, "conflict")
				assert.ErrorContains(t, err, "This proposal wasn’t agreed")
				assert.Equal(t, before, loadMetadataRecord(t, f.cp, f.card.ChangeID), "nothing was saved")
				first = f.terms()
			}
			assert.Equal(t, test.choices, answersByDecision(first.choices))
			assert.Equal(t, test.removals, removalsByDecision(first.removals))

			require.NoError(t, f.agreeTo(first))
			saved := make(map[string]string)
			for _, answer := range loadMetadataRecord(t, f.cp, f.card.ChangeID).decisionAnswers {
				saved[answer.DecisionKey] = answer.Answer
			}
			assert.Equal(t, answersByDecision(first.choices), nilWhenEmpty(saved), "the page lists everything the Agreement saves")
		})
	}
}

// TestEarlierProposalListsItsTerms reads a proposal made on a request that
// still waits. The reader sees what agreeing to that request first would save.
func TestEarlierProposalListsItsTerms(t *testing.T) {
	t.Parallel()
	f := newDeclinedAnswersFixture(t)
	f.propose("earlier", declinedAgreedKey)
	f.answer(declinedAgreedKey, 1)
	f.earlier = f.card
	own := readDecisionSnapshot(t, f.cp, f.user, f.card.ChangeID, f.latest()).Agreement.Review
	require.NotNil(t, own)
	require.Len(t, own.Choices, 1)
	require.NotNil(t, own.Choices[0].Commitment)
	f.proposeChange("chg-dependent", "dependent", declinedAgreedKey)
	snapshot := readDecisionSnapshot(t, f.cp, f.user, f.card.ChangeID, f.latest())
	require.Len(t, snapshot.BasedOn, 1)
	waiting, ok := snapshot.BasedOn[0].State.AsProposal()
	require.True(t, ok)
	assert.Equal(t, own, waiting.Review)
}

// terms reads what the latest proposal shows the person.
func (f *declinedAnswersFixture) terms() agreementTerms {
	f.t.Helper()
	snapshot := readDecisionSnapshot(f.t, f.cp, f.user, f.card.ChangeID, f.latest())
	require.NotNil(f.t, snapshot.Agreement)
	require.NotNil(f.t, snapshot.Agreement.Review)
	return agreementTerms{choices: snapshot.Agreement.Review.Choices, removals: snapshot.Agreement.Review.Removals}
}

// agreeTo agrees to the latest proposal after reading the given terms.
func (f *declinedAnswersFixture) agreeTo(terms agreementTerms) error {
	f.t.Helper()
	card, err := confirmStudioFixture(f.t, f.cp, f.user, &genhighbay.ConfirmIntentPayload{
		ChangeID: f.card.ChangeID, RequestRevision: f.latest(), ReviewedPredecessors: []*genhighbay.ChangeRevision{},
		ReviewedChoices: terms.choices, ReviewedRemovals: terms.removals,
		Answers: map[string]string{}, Examples: f.card.Examples, WaiveSkeptic: true,
	})
	if err == nil {
		f.card = card
	}
	return err
}

// answersByDecision maps each listed choice to its answer.
func answersByDecision(choices []*genhighbay.AgreementChoice) map[string]string {
	answers := make(map[string]string)
	for _, choice := range choices {
		answers[choice.DecisionKey] = choice.Answer
	}
	return nilWhenEmpty(answers)
}

// removalsByDecision maps each listed removal to the option it ends.
func removalsByDecision(removals []*genhighbay.DroppedChoice) map[string]string {
	options := make(map[string]string)
	for _, removal := range removals {
		options[removal.DecisionKey] = removal.Previous.Option
	}
	return nilWhenEmpty(options)
}

// nilWhenEmpty lets a table case leave out an empty expectation.
func nilWhenEmpty(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	return values
}
