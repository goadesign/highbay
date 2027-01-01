// This file checks how the first Story revisits earlier Change Card answers.
package controlplane

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestViewsPageAuthorizesCarriedAnswersAtAgreement keeps the user's original
// words visible through the Story review and checks what stacked work inherits.
func TestViewsPageAuthorizesCarriedAnswersAtAgreement(t *testing.T) {
	t.Parallel()
	cp, _, card := answerFixture(t)
	payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID
	agreed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Examples: card.Examples,
		Answers: map[string]string{payout: payoutDraft, notice: "Nobody"},
	})
	require.NoError(t, err)

	const (
		payoutDecision = "payment_method"
		payoutOption   = "Refund the original payment method"
		payoutPromise  = "Send an instant refund to the original payment method."
		noticeDecision = "refund_notification"
		noticeOption   = "Skip separate notices"
		noticePromise  = "Send no separate refund notification."
	)
	evaluation := baseStudioSystemEval()
	evaluation.ModelJSON = ""
	for i, option := range []struct{ key, question, name, commitment string }{
		{payoutDecision, payoutQuestion, payoutOption, payoutPromise},
		{noticeDecision, noticeQuestion, noticeOption, noticePromise},
	} {
		decision := evaluation.Decisions[i]
		decision.Key, decision.Prompt = option.key, option.question
		decision.Options = []*genhighbay.StudioDecisionOption{{
			Label: option.name, Commitment: new(option.commitment), NoStructuralChange: true,
			Deltas: []*genhighbay.StudioProposedDelta{},
		}}
	}
	uncommittedOption := *evaluation.Decisions[0].Options[0]
	uncommittedOption.Commitment = nil
	uncommittedDecision := *evaluation.Decisions[0]
	uncommittedDecision.Options = []*genhighbay.StudioDecisionOption{&uncommittedOption}
	invalidEvaluation := *evaluation
	invalidEvaluation.Decisions = []*genhighbay.StudioDecision{&uncommittedDecision, evaluation.Decisions[1]}
	op := seedStudioRefreshOp(t, cp, agreedOwner, "10203040102030401020304010203040", "carry-without-commitment", &invalidEvaluation)
	revise := func(revision string, update *string, edits ...*genhighbay.AmbiguityEdit) (*genhighbay.ChangeCard, error) {
		payload := answerRevision(revision, edits...)
		payload.StoryRefreshOpID, payload.DesignUpdateID = &op, update
		return testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, payload))
	}

	_, err = revise(agreed.RequestRevision, nil,
		carryQuestionEdit(payout, payoutDecision, payoutOption), removeQuestionEdit(notice))
	assertServiceError(t, err, "unprocessable")
	assert.ErrorContains(t, err, "needs an implemented Story option")
	unchanged := readChange(t, cp)
	assert.Equal(t, agreed.RequestRevision, unchanged.RequestRevision)
	assert.Equal(t, agreed.Answers, unchanged.Answers)
	assert.Nil(t, unchanged.ProposedRevision)

	op = seedStudioRefreshOp(t, cp, agreedOwner, "11223344112233441122334411223344", "carry-payout", evaluation)
	_, err = revise(agreed.RequestRevision, nil,
		carryQuestionEdit(payout, payoutDecision, "Unknown Story option"), removeQuestionEdit(notice))
	assert.ErrorContains(t, err, "needs an implemented Story option")
	_, err = revise(agreed.RequestRevision, nil, carryQuestionEdit(payout, payoutDecision, payoutOption))
	assert.ErrorContains(t, err, "remove the Change Card questions")
	_, err = revise(agreed.RequestRevision, nil, carryQuestionEdit(payout, payoutDecision, payoutOption),
		removeQuestionEdit(payout), removeQuestionEdit(notice))
	assert.ErrorContains(t, err, "repeats question")

	offer, err := revise(agreed.RequestRevision, nil,
		carryQuestionEdit(payout, payoutDecision, payoutOption), removeQuestionEdit(notice))
	require.NoError(t, err)
	proposal := offer.ProposedRevision
	require.NotNil(t, proposal)
	require.Len(t, proposal.EarlierAnswerReviews, 1)
	assert.Equal(t, notice, proposal.EarlierAnswerReviews[0].Previous.QuestionID)
	receipt, err := cp.AnswerDecisions(agreedUser, &genhighbay.AnswerDecisionsPayload{
		ChangeID: card.ChangeID, RequestRevision: proposal.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: notice, Answer: genhighbay.NewDecisionChoiceResolveRemoval(
				&genhighbay.DecisionChoiceBranchResolveRemoval{Action: "keep"}),
		}},
	})
	require.NoError(t, err)
	require.Len(t, receipt.Receipts, 1)
	queued, ok := receipt.Receipts[0].Destination.AsQueued()
	require.True(t, ok)
	assignment, err := cp.TakeDesignUpdate(agreedGuide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, queued.UpdateID, work.UpdateID)
	assert.Equal(t, designUpdateAssignedRefresh, work.ApplyWith)

	op = seedStudioRefreshOp(t, cp, agreedOwner, "55667788556677885566778855667788", "carry-notice", evaluation)
	bindSeededRefreshToAssignment(t, cp, agreedGuide, card.ChangeID, work.UpdateID, work.RequestRevision, op)
	_, err = revise(proposal.RequestRevision, &queued.UpdateID)
	assert.ErrorContains(t, err, "option that carries the earlier answer")
	updated, err := revise(proposal.RequestRevision, &queued.UpdateID, carryQuestionEdit(notice, noticeDecision, noticeOption))
	require.NoError(t, err)
	proposal = updated.ProposedRevision
	require.NotNil(t, proposal)
	require.Len(t, proposal.QuestionCarries, 2)
	assert.Empty(t, proposal.EarlierAnswerReviews)
	assert.Equal(t, "Nobody", proposal.QuestionCarries[1].Previous.Answer)
	assert.Equal(t, agreed.RequestRevision, proposal.QuestionCarries[1].Previous.Source.RequestRevision)
	unconfirmed := readDecisionSnapshot(t, cp, agreedUser, card.ChangeID, proposal.RequestRevision)
	assert.Nil(t, findAnswerByKey(unconfirmed.DecisionAnswers, noticeDecision))
	// Nothing is recorded yet, but agreeing will authorize the promise, so the
	// proposal lists it for the person to review.
	require.NotNil(t, unconfirmed.Agreement)
	assert.Contains(t, unconfirmed.Agreement.Review.Choices, &genhighbay.AgreementChoice{
		DecisionKey: noticeDecision, Question: noticeQuestion, Answer: noticeOption, Commitment: new(noticePromise),
	})
	basis, err := cp.readDecisionBasis(agreedOwner, []changeRevision{{ChangeID: card.ChangeID, RequestRevision: proposal.RequestRevision}}, refreshDecisionBasis)
	require.NoError(t, err)
	_, deferred := basis.assessDecisions("chg-later", workflowOf(evaluation), nil).standing[noticeDecision].AsDecideInPredecessor()
	assert.True(t, deferred, "stacked work still waits for the person to authorize the Story commitment")

	page := startPageServer(t, cp)
	runPageScript(t, page, map[string]any{
		"change": card.ChangeID, "revision": proposal.RequestRevision, "commitment": noticePromise,
	}, `
const search = "?" + new URLSearchParams({ change: input.change, revision: input.revision });
const view = await openPage(origin, { search, link: input.link });
const carry = await until(() => view.$$('[aria-label="Earlier choices in this design"] p').find((row) =>
  row.textContent.includes(input.commitment)), "the proposal did not show the earlier answer beside its commitment");
expect(carry.textContent.includes("Who is told about the refund?") && carry.textContent.includes("You chose Nobody"),
  "the proposal omitted the earlier question or answer");
expect(!carry.textContent.includes(input.commitment + "."), "the proposal added a second full stop");
expect(!carry.querySelector("a, button"), "the same-change earlier answer should read inline");
view.close();
`)

	confirmed, err := confirmStudioFixture(t, cp, agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: proposal.RequestRevision, Examples: proposal.Examples,
		Answers: map[string]string{}, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	authorized := readDecisionSnapshot(t, cp, agreedUser, card.ChangeID, confirmed.RequestRevision)
	answer := findAnswerByKey(authorized.DecisionAnswers, noticeDecision)
	require.NotNil(t, answer)
	assert.Equal(t, decisionStatusConfirmed, answer.Status)
	assert.Equal(t, new(noticePromise), answer.Commitment)
	assert.Equal(t, &confirmed.RequestRevision, answer.VerifiedAtRevision)
	basis, err = cp.readDecisionBasis(agreedOwner, []changeRevision{{ChangeID: card.ChangeID, RequestRevision: confirmed.RequestRevision}}, refreshDecisionBasis)
	require.NoError(t, err)
	settled, ok := basis.assessDecisions("chg-later", workflowOf(evaluation), nil).standing[noticeDecision].AsSettledInPredecessor()
	require.True(t, ok)
	assert.Equal(t, noticePromise, settled.Commitment)
}

// TestChooseWithRefreshedDesignCarriesTheChosenAnswerIntoStory saves a new
// option for an earlier question on a proposal without a design, then
// applies it after a Story refresh evaluated a design: revise_change
// accepts the op with a carry naming the Story option that implements
// the chosen answer, and refuses the same revision without that carry.
// Before A10 every refreshed snapshot refused choose outright.
func TestChooseWithRefreshedDesignCarriesTheChosenAnswerIntoStory(t *testing.T) {
	t.Parallel()
	cp, _, card := answerFixture(t)
	payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID
	agreed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Examples: card.Examples,
		Answers: map[string]string{payout: payoutDraft, notice: "Nobody"},
	})
	require.NoError(t, err)

	questions := answerQuestions(payoutDraft)
	questions[1].Question = "Who hears about the refund?"
	offer, err := reviseAnswered(cp, agreed.RequestRevision, reviseQuestionEdit(notice, questions[1]))
	require.NoError(t, err)
	revised := offer.ProposedRevision
	require.NotNil(t, revised)

	const (
		payoutDecision = "payment_method"
		giftCardOption = "Gift card"
	)
	widened := answerQuestions(payoutDraft, "Gift card")
	offer, err = reviseAnswered(cp, revised.RequestRevision, reviseQuestionEdit(payout, widened[0]))
	require.NoError(t, err)
	proposal := offer.ProposedRevision
	require.NotNil(t, proposal)
	require.Len(t, proposal.EarlierAnswerReviews, 1)
	assert.Equal(t, "new_options", proposal.EarlierAnswerReviews[0].Change)
	assert.Equal(t, payoutDraft, proposal.EarlierAnswerReviews[0].Previous.Answer)

	receipt, err := cp.AnswerDecisions(agreedUser, &genhighbay.AnswerDecisionsPayload{
		ChangeID: card.ChangeID, RequestRevision: proposal.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: payout,
			Answer:      genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption("Gift card")),
		}},
	})
	require.NoError(t, err)
	require.Len(t, receipt.Receipts, 1)
	queued, ok := receipt.Receipts[0].Destination.AsQueued()
	require.True(t, ok)

	assignment, err := cp.TakeDesignUpdate(agreedGuide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, queued.UpdateID, work.UpdateID)
	assert.Equal(t, proposal.RequestRevision, work.RequestRevision)
	// The proposal has no evaluated design, so the assignment names
	// revise_change; the Architect still refreshes below, which is the
	// designed-snapshot path this journey proves.
	assert.Equal(t, "revise_change", work.ApplyWith)

	evaluation := baseStudioSystemEval()
	evaluation.ModelJSON = ""
	decision := evaluation.Decisions[0]
	decision.Key, decision.Prompt = payoutDecision, payoutQuestion
	decision.Options = []*genhighbay.StudioDecisionOption{
		{
			Label: "Refund the original payment method", Commitment: new("Send an instant refund to the original payment method."),
			NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
		},
		{
			Label: giftCardOption, Commitment: new("Send the refund as a gift card."),
			NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
		},
	}
	op := seedStudioRefreshOp(t, cp, agreedOwner, "33333333333333333333333333333333", "choose-refreshed", evaluation)
	revise := func(edits ...*genhighbay.AmbiguityEdit) (*genhighbay.ChangeCard, error) {
		p := answerRevision(proposal.RequestRevision, edits...)
		p.StoryRefreshOpID, p.DesignUpdateID = &op, &queued.UpdateID
		return testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, p))
	}
	_, err = revise(removeQuestionEdit(payout), removeQuestionEdit(notice))
	assertServiceError(t, err, "unprocessable")
	assert.ErrorContains(t, err, "implements the chosen answer")

	// Carrying a different valid option than the one the person chose is
	// refused too: the carry's option must be labelled with the chosen words.
	_, err = revise(carryQuestionEdit(payout, payoutDecision, "Refund the original payment method"), removeQuestionEdit(notice))
	assertServiceError(t, err, "unprocessable")
	assert.ErrorContains(t, err, "the answer the person chose")

	updated, err := revise(carryQuestionEdit(payout, payoutDecision, giftCardOption), removeQuestionEdit(notice))
	require.NoError(t, err)
	next := updated.ProposedRevision
	require.NotNil(t, next)
	for _, review := range next.EarlierAnswerReviews {
		assert.NotEqual(t, payout, review.Previous.QuestionID, "the payout review clears once the chosen answer is carried")
	}
	require.Len(t, next.QuestionCarries, 1)
	carry := next.QuestionCarries[0]
	assert.Equal(t, payout, carry.Previous.QuestionID)
	assert.Equal(t, payoutDraft, carry.Previous.Answer, "the carry attributes the earlier answer, not the chosen one")
	assert.Equal(t, agreed.RequestRevision, carry.Previous.Source.RequestRevision)
	assert.Equal(t, payoutDecision, carry.DecisionKey)
	assert.Equal(t, giftCardOption, carry.Option)
	current := readChange(t, cp)
	if assert.NotNil(t, current.DesignUpdates) {
		for _, item := range current.DesignUpdates.Items {
			if item.UpdateID == queued.UpdateID {
				assert.Equal(t, genhighbay.DesignUpdateStateKindApplied, item.Status.Kind())
			}
		}
	}
}

// TestChooseCarryAttributesTheArchivedDraftAnswer saves one new option as a
// draft answer, widens the question again, and has the person choose the
// second new option. The carry into the refreshed design must attribute the
// archived Gift card draft answer the person reviewed, not the confirmed
// original answer behind it.
func TestChooseCarryAttributesTheArchivedDraftAnswer(t *testing.T) {
	t.Parallel()
	cp, _, card := answerFixture(t)
	payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID
	agreed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Examples: card.Examples,
		Answers: map[string]string{payout: payoutDraft, notice: "Nobody"},
	})
	require.NoError(t, err)

	widened := answerQuestions("Gift card", "Gift card")
	offer, err := reviseAnswered(cp, agreed.RequestRevision, reviseQuestionEdit(payout, widened[0]))
	require.NoError(t, err)
	first := offer.ProposedRevision
	require.NotNil(t, first)
	require.NoError(t, sendAnswers(cp, first.RequestRevision, map[string]string{payout: "Gift card"}))

	widened = answerQuestions("Gift card", "Gift card", "Bank transfer")
	offer, err = reviseAnswered(cp, first.RequestRevision, reviseQuestionEdit(payout, widened[0]))
	require.NoError(t, err)
	proposal := offer.ProposedRevision
	require.NotNil(t, proposal)
	var archived *genhighbay.RecordedQuestionAnswer
	for _, review := range proposal.EarlierAnswerReviews {
		if review.Previous.QuestionID == payout {
			archived = review.Previous
		}
	}
	require.NotNil(t, archived)
	assert.Equal(t, "Gift card", archived.Answer)
	assert.Equal(t, first.RequestRevision, archived.Source.RequestRevision)

	receipt, err := cp.AnswerDecisions(agreedUser, &genhighbay.AnswerDecisionsPayload{
		ChangeID: card.ChangeID, RequestRevision: proposal.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: payout,
			Answer:      genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption("Bank transfer")),
		}},
	})
	require.NoError(t, err)
	require.Len(t, receipt.Receipts, 1)
	queued, ok := receipt.Receipts[0].Destination.AsQueued()
	require.True(t, ok)

	assignment, err := cp.TakeDesignUpdate(agreedGuide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, queued.UpdateID, work.UpdateID)
	assert.Equal(t, "revise_change", work.ApplyWith)

	const bankTransferOption = "Bank transfer"
	evaluation := baseStudioSystemEval()
	evaluation.ModelJSON = ""
	decision := evaluation.Decisions[0]
	decision.Key, decision.Prompt = "payment_method", payoutQuestion
	decision.Options = []*genhighbay.StudioDecisionOption{
		{
			Label: "Refund the original payment method", Commitment: new("Send an instant refund to the original payment method."),
			NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
		},
		{
			Label: bankTransferOption, Commitment: new("Send the refund by bank transfer."),
			NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
		},
	}
	op := seedStudioRefreshOp(t, cp, agreedOwner, "44444444444444444444444444444444", "choose-two-choices", evaluation)
	updated, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, func() *genhighbay.ReviseChangePayload {
		p := answerRevision(proposal.RequestRevision,
			carryQuestionEdit(payout, "payment_method", bankTransferOption), removeQuestionEdit(notice))
		p.StoryRefreshOpID, p.DesignUpdateID = &op, &queued.UpdateID
		return p
	}()))
	require.NoError(t, err)
	next := updated.ProposedRevision
	require.NotNil(t, next)
	for _, review := range next.EarlierAnswerReviews {
		assert.NotEqual(t, payout, review.Previous.QuestionID, "the payout review clears once the chosen answer is carried")
	}
	require.Len(t, next.QuestionCarries, 1)
	carry := next.QuestionCarries[0]
	assert.Equal(t, "Gift card", carry.Previous.Answer, "the carry attributes the archived draft answer")
	assert.Equal(t, first.RequestRevision, carry.Previous.Source.RequestRevision)
	assert.Equal(t, bankTransferOption, carry.Option)
}

// carryQuestionEdit names the Story option that now implements an earlier answer.
func carryQuestionEdit(id, key, option string) *genhighbay.AmbiguityEdit {
	return &genhighbay.AmbiguityEdit{Edit: genhighbay.NewQuestionEditCarry(&genhighbay.QuestionEditBranchCarry{
		QuestionID: id, DecisionKey: key, Option: option,
	})}
}
