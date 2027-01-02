// This file proves that a proposal which drops or edits an agreed acceptance
// example or preserved behavior asks the person before Agreement, that
// keeping or accepting settles exactly that change, and that an acceptance
// carries to a later revision only while the agreed and proposed texts are
// unchanged.
package controlplane

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testchange"
)

const (
	obligationsSummary       = "Refunds up to $50 are instant."
	obligationsPreservedOne  = "Cross-tenant order lookups return 404 Not Found."
	obligationsPreservedTwo  = "Refund emails arrive within a minute."
	obligationsPreservedNew  = "Store credit never expires."
	obligationsEditedOutcome = "Instant store credit, emailed to the customer"
	obligationsLaterOutcome  = "Instant store credit within the hour"
)

// obligationsAnalysis is the fixture proposal: two acceptance examples
// (check_01, check_02 once confirmed) and two preserved behaviors beside the
// payout and notice questions.
func obligationsAnalysis() *genhighbay.CP1Analysis {
	return &genhighbay.CP1Analysis{
		Summary:     obligationsSummary,
		Ambiguities: answerQuestions(payoutDraft),
		Examples: []*genhighbay.CP1AnalysisExample{
			{
				Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
				ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
			},
			{
				Scenario: "Refund over the limit", InputSummary: "Order total $50.01",
				ExpectedOutcome: "Card refund in 3 days", VerificationKind: "deterministic",
			},
		},
		PreservedBehaviors: []string{obligationsPreservedOne, obligationsPreservedTwo},
	}
}

// obligationsExample is one kept revision example under its prior ID.
func obligationsExample(priorID, outcome string) *genhighbay.CP1RevisionAnalysisExample {
	scenario, input := "Refund at the limit", "Order total $50.00"
	if priorID == "check_02" {
		scenario, input = "Refund over the limit", "Order total $50.01"
	}
	return &genhighbay.CP1RevisionAnalysisExample{
		PriorID: &priorID, Scenario: scenario, InputSummary: input,
		ExpectedOutcome: outcome, VerificationKind: "deterministic",
	}
}

// obligationsRevision prepares a revision of "chg" from the given kept
// examples, removed example IDs, and preserved behaviors. Unset examples
// keep check_01 exactly as agreed.
func obligationsRevision(
	revision string, examples []*genhighbay.CP1RevisionAnalysisExample,
	removed, preserved []string, edits ...*genhighbay.AmbiguityEdit,
) *genhighbay.ReviseChangePayload {
	if examples == nil {
		examples = []*genhighbay.CP1RevisionAnalysisExample{
			obligationsExample("check_01", "Instant store credit"),
		}
	}
	if preserved == nil {
		preserved = []string{obligationsPreservedOne, obligationsPreservedTwo}
	}
	return &genhighbay.ReviseChangePayload{
		ChangeID: "chg", RequestRevision: revision, Prompt: obligationsSummary,
		RevisionNote: "Change the agreed examples and behaviors under review.",
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary: obligationsSummary, QuestionEdits: nonNilSlice(edits),
			Examples: examples, RemovedExampleIds: nonNilSlice(removed),
			PreservedBehaviors: preserved,
		},
	}
}

// confirmObligationsFixture saves and confirms the obligations proposal and
// returns the agreed revision.
func confirmObligationsFixture(t *testing.T, cp *ControlPlane) *genhighbay.ChangeCard {
	t.Helper()
	card := saveProposedCardFixture(t, cp, agreedOwner, "chg", obligationsSummary, obligationsAnalysis())
	agreed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Examples: card.Examples,
		Answers: map[string]string{card.Ambiguities[0].ID: payoutDraft, card.Ambiguities[1].ID: "Nobody"},
	})
	require.NoError(t, err)
	return agreed
}

// obligationsControlPlane is the control plane the obligations tests share.
func obligationsControlPlane(t *testing.T) (*ControlPlane, Options) {
	t.Helper()
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t), Team: testTeamBinding()}
	return newControlPlane(t, opts), opts
}

// TestProposalReportsDroppedAndEditedAgreedExamples checks that a proposal
// dropping or editing an agreed example reports the exact agreed example,
// and that confirming the proposal is refused while the review is open.
func TestProposalReportsDroppedAndEditedAgreedExamples(t *testing.T) {
	t.Parallel()

	t.Run("dropped example", func(t *testing.T) {
		cp, _ := obligationsControlPlane(t)
		agreed := confirmObligationsFixture(t, cp)
		revised, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, obligationsRevision(
			agreed.RequestRevision, nil, []string{"check_02"}, nil)))
		require.NoError(t, err)
		proposal := revised.ProposedRevision
		require.NotNil(t, proposal)
		require.Len(t, proposal.EarlierExampleReviews, 1)
		review := proposal.EarlierExampleReviews[0]
		assert.Equal(t, "removed", review.Change)
		assert.Nil(t, review.Current)
		assert.Equal(t, "check_02", review.Previous.ExampleID)
		assert.Equal(t, "Refund over the limit", review.Previous.Scenario)
		assert.Equal(t, "Order total $50.01", review.Previous.InputSummary)
		assert.Equal(t, "Card refund in 3 days", review.Previous.ExpectedOutcome)
		assert.Equal(t, "deterministic", review.Previous.VerificationKind)
		assert.Equal(t, agreed.RequestRevision, review.Previous.Source.RequestRevision)
		assert.Empty(t, proposal.EarlierPreservedReviews)
		assertProposalGateRefuses(t, cp, proposal, "1 earlier agreement")
		status, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "Review the proposed changes.", status.Attention)
	})

	t.Run("edited example", func(t *testing.T) {
		cp, _ := obligationsControlPlane(t)
		agreed := confirmObligationsFixture(t, cp)
		revised, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, obligationsRevision(
			agreed.RequestRevision,
			[]*genhighbay.CP1RevisionAnalysisExample{
				obligationsExample("check_01", obligationsEditedOutcome),
				obligationsExample("check_02", "Card refund in 3 days"),
			}, nil, nil)))
		require.NoError(t, err)
		proposal := revised.ProposedRevision
		require.NotNil(t, proposal)
		require.Len(t, proposal.EarlierExampleReviews, 1)
		review := proposal.EarlierExampleReviews[0]
		assert.Equal(t, "edited", review.Change)
		assert.Equal(t, "Instant store credit", review.Previous.ExpectedOutcome)
		require.NotNil(t, review.Current)
		assert.Equal(t, obligationsEditedOutcome, review.Current.ExpectedOutcome)
		assertProposalGateRefuses(t, cp, proposal, "1 earlier agreement")
	})
}

// TestProposalReportsDroppedPreservedBehavior checks that dropping an agreed
// preserved behavior is reviewed once per dropped text beside the behaviors
// the proposal adds, and that the gate counts it.
func TestProposalReportsDroppedPreservedBehavior(t *testing.T) {
	t.Parallel()
	cp, _ := obligationsControlPlane(t)
	agreed := confirmObligationsFixture(t, cp)
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, obligationsRevision(
		agreed.RequestRevision,
		[]*genhighbay.CP1RevisionAnalysisExample{
			obligationsExample("check_01", "Instant store credit"),
			obligationsExample("check_02", "Card refund in 3 days"),
		}, nil, []string{obligationsPreservedTwo, obligationsPreservedNew})))
	require.NoError(t, err)
	proposal := revised.ProposedRevision
	require.NotNil(t, proposal)
	require.Len(t, proposal.EarlierPreservedReviews, 1)
	review := proposal.EarlierPreservedReviews[0]
	assert.Equal(t, obligationsPreservedOne, review.Previous.Text)
	assert.Equal(t, agreed.RequestRevision, review.Previous.Source.RequestRevision)
	assert.Equal(t, []string{obligationsPreservedNew}, review.Current)
	assert.Empty(t, proposal.EarlierExampleReviews)
	assertProposalGateRefuses(t, cp, proposal, "1 earlier agreement")
}

// TestAgreementGateCountsEveryUnresolvedKind checks that one proposal
// changing an earlier answer, an agreed example, and a preserved behavior
// is refused with the total count, whichever kind the person answers first.
func TestAgreementGateCountsEveryUnresolvedKind(t *testing.T) {
	t.Parallel()
	cp, _ := obligationsControlPlane(t)
	agreed := confirmObligationsFixture(t, cp)
	payout := agreed.Ambiguities[0].ID
	storeCredit := "Store credit"
	changedQuestion := &genhighbay.CP1AnalysisAmbiguity{
		Question: payoutQuestion, Options: []string{"Store credit", "Gift card"},
		DraftOption: &storeCredit,
	}
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, obligationsRevision(
		agreed.RequestRevision, nil, []string{"check_02"},
		[]string{obligationsPreservedTwo}, reviseQuestionEdit(payout, changedQuestion))))
	require.NoError(t, err)
	proposal := revised.ProposedRevision
	require.NotNil(t, proposal)
	require.Len(t, proposal.EarlierAnswerReviews, 1)
	assert.Equal(t, "changed_answer", proposal.EarlierAnswerReviews[0].Change)
	assert.Len(t, proposal.EarlierExampleReviews, 1)
	assert.Len(t, proposal.EarlierPreservedReviews, 1)
	assertProposalGateRefuses(t, cp, proposal, "3 earlier agreements")

	// Needs you carries one entry for the whole revision's example and
	// preserved-behavior reviews, keyed to the step that lists them, not
	// one entry per item.
	workspace, err := cp.GetWorkspace(agreedUser)
	require.NoError(t, err)
	var obligationsEntries []*genhighbay.WorkspaceQuestion
	for _, entry := range workspace.Waiting {
		if question, ok := entry.Request.AsQuestion(); ok && question.ChangeID == agreed.ChangeID {
			assert.NotEqual(t, obligationsPreservedOne, question.DecisionKey)
			assert.NotEqual(t, "check_02", question.DecisionKey)
			if question.DecisionKey == "earlier-agreements" {
				obligationsEntries = append(obligationsEntries, question)
			}
		}
	}
	if assert.Len(t, obligationsEntries, 1) {
		assert.Equal(t, "This revision changes 2 things you agreed to", obligationsEntries[0].Prompt)
		assert.Equal(t, proposal.RequestRevision, obligationsEntries[0].RequestRevision)
	}

	// Answering only one row (still pending, not yet applied by the
	// Architect) keeps the entry: the step and Needs you read the same
	// server list, so they settle together on the last row.
	_, err = cp.AnswerDecisions(agreedUser, &genhighbay.AnswerDecisionsPayload{
		ChangeID: agreed.ChangeID, RequestRevision: proposal.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{
			{DecisionKey: "check_02", Answer: genhighbay.NewDecisionChoiceResolveExample(
				&genhighbay.DecisionChoiceBranchResolveExample{Action: "accept"})},
		},
	})
	require.NoError(t, err)
	workspace, err = cp.GetWorkspace(agreedUser)
	require.NoError(t, err)
	obligationsEntries = obligationsEntries[:0]
	for _, entry := range workspace.Waiting {
		if question, ok := entry.Request.AsQuestion(); ok && question.ChangeID == agreed.ChangeID &&
			question.DecisionKey == "earlier-agreements" {
			obligationsEntries = append(obligationsEntries, question)
		}
	}
	assert.Len(t, obligationsEntries, 1, "one answered row of two must keep the entry")

	_, err = cp.AnswerDecisions(agreedUser, &genhighbay.AnswerDecisionsPayload{
		ChangeID: agreed.ChangeID, RequestRevision: proposal.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{
			{DecisionKey: obligationsPreservedOne, Answer: genhighbay.NewDecisionChoiceResolvePreserved(
				&genhighbay.DecisionChoiceBranchResolvePreserved{Action: "accept"})},
		},
	})
	require.NoError(t, err)
	workspace, err = cp.GetWorkspace(agreedUser)
	require.NoError(t, err)
	for _, entry := range workspace.Waiting {
		if question, ok := entry.Request.AsQuestion(); ok && question.ChangeID == agreed.ChangeID {
			assert.NotEqual(t, "earlier-agreements", question.DecisionKey,
				"settled obligations must not keep a Needs-you entry")
		}
	}
}

// TestAcceptedExampleEditCarriesOnlyWhileTextsAreUnchanged checks that
// accepting an edited example settles that exact edit, and that a later
// revision editing it differently is reviewed again.
func TestAcceptedExampleEditCarriesOnlyWhileTextsAreUnchanged(t *testing.T) {
	t.Parallel()
	cp, opts := obligationsControlPlane(t)
	agreed := confirmObligationsFixture(t, cp)
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, obligationsRevision(
		agreed.RequestRevision,
		[]*genhighbay.CP1RevisionAnalysisExample{
			obligationsExample("check_01", obligationsEditedOutcome),
			obligationsExample("check_02", "Card refund in 3 days"),
		}, nil, nil)))
	require.NoError(t, err)
	proposal := revised.ProposedRevision
	require.NotNil(t, proposal)
	require.Len(t, proposal.EarlierExampleReviews, 1)

	answerObligation(t, cp, proposal.RequestRevision, "check_01",
		genhighbay.NewDecisionChoiceResolveExample(&genhighbay.DecisionChoiceBranchResolveExample{Action: "accept"}))
	applied := applyObligationUpdate(t, cp, obligationsRevision(
		proposal.RequestRevision,
		[]*genhighbay.CP1RevisionAnalysisExample{
			obligationsExample("check_01", obligationsEditedOutcome),
			obligationsExample("check_02", "Card refund in 3 days"),
		}, nil, nil))
	assert.Empty(t, applied.ProposedRevision.EarlierExampleReviews,
		"the accepted edit is settled on the replacement proposal")

	require.NoError(t, cp.Close())
	reopened := newControlPlane(t, opts)
	assert.Empty(t, readChange(t, reopened).ProposedRevision.EarlierExampleReviews,
		"the acceptance survives a restart")

	reviseAgain := obligationsRevision(
		applied.ProposedRevision.RequestRevision,
		[]*genhighbay.CP1RevisionAnalysisExample{
			obligationsExample("check_01", obligationsLaterOutcome),
			obligationsExample("check_02", "Card refund in 3 days"),
		}, nil, nil)
	reviseAgain.RevisionNote = "Edit the example outcome again."
	again, err := testchange.OpenedDesignCard(reopened.ReviseChange(agreedGuide, reviseAgain))
	require.NoError(t, err)
	require.Len(t, again.ProposedRevision.EarlierExampleReviews, 1,
		"accepting one edit does not approve a different edit")
	assert.Equal(t, obligationsLaterOutcome, again.ProposedRevision.EarlierExampleReviews[0].Current.ExpectedOutcome)
	assertProposalGateRefuses(t, reopened, again.ProposedRevision, "1 earlier agreement")
}

// TestKeptExampleAndAcceptedPreservedRemovalClearTheGate checks that keeping
// a dropped example (restored by the applied revision) and accepting a
// dropped preserved behavior settle both reviews, after which confirming
// the proposal succeeds.
func TestKeptExampleAndAcceptedPreservedRemovalClearTheGate(t *testing.T) {
	t.Parallel()
	cp, _ := obligationsControlPlane(t)
	agreed := confirmObligationsFixture(t, cp)
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, obligationsRevision(
		agreed.RequestRevision, nil, []string{"check_02"},
		[]string{obligationsPreservedTwo})))
	require.NoError(t, err)
	proposal := revised.ProposedRevision
	require.NotNil(t, proposal)
	assertProposalGateRefuses(t, cp, proposal, "2 earlier agreements")

	answerObligation(t, cp, proposal.RequestRevision, "check_02",
		genhighbay.NewDecisionChoiceResolveExample(&genhighbay.DecisionChoiceBranchResolveExample{Action: "keep"}))
	answerObligation(t, cp, proposal.RequestRevision, obligationsPreservedOne,
		genhighbay.NewDecisionChoiceResolvePreserved(&genhighbay.DecisionChoiceBranchResolvePreserved{Action: "accept"}))

	// The applied revision leaves check_02 out: recording the keep restores
	// the agreed example itself, exactly as a kept answer restores its
	// question.
	restored := applyObligationUpdate(t, cp, obligationsRevision(
		proposal.RequestRevision, nil, nil, []string{obligationsPreservedTwo}))
	assert.Empty(t, restored.ProposedRevision.EarlierExampleReviews)
	assert.Len(t, restored.ProposedRevision.EarlierPreservedReviews, 1,
		"the preserved response is still queued behind the example update")

	// The second queued response applies on the replacement proposal, still
	// dropping the preserved behavior; its acceptance carries from there.
	second := applyObligationUpdate(t, cp, obligationsRevision(
		restored.ProposedRevision.RequestRevision,
		[]*genhighbay.CP1RevisionAnalysisExample{
			obligationsExample("check_01", "Instant store credit"),
			obligationsExample("check_02", "Card refund in 3 days"),
		}, nil, []string{obligationsPreservedTwo}))
	assert.Empty(t, second.ProposedRevision.EarlierExampleReviews)
	assert.Empty(t, second.ProposedRevision.EarlierPreservedReviews)

	confirmed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: second.ProposedRevision.RequestRevision,
		Examples: second.ProposedRevision.Examples,
		Answers: map[string]string{
			second.ProposedRevision.Ambiguities[0].ID: payoutDraft,
			second.ProposedRevision.Ambiguities[1].ID: "Nobody",
		},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{obligationsPreservedTwo}, confirmed.PreservedBehaviors)
}

// TestEarlierExampleReviewsSkipStudioProposals checks the derivation
// boundary directly: Studio flow examples belong to Story review whether or
// not a read opens the evaluation. Preserved behaviors still need a decision.
func TestEarlierExampleReviewsSkipStudioProposals(t *testing.T) {
	t.Parallel()
	agreed := &genhighbay.ChangeCard{
		ChangeID: "chg", Summary: obligationsSummary, RequestRevision: "agreed-revision",
		Examples: []*genhighbay.AcceptanceExample{{
			ID: "check_01", Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
			ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
		}},
		PreservedBehaviors: []string{obligationsPreservedOne},
	}
	record := storedChangeCard{
		card: agreed,
		proposed: &storedRevision{
			card: &genhighbay.ChangeCard{
				ChangeID: "chg", Examples: []*genhighbay.AcceptanceExample{},
				PreservedBehaviors: []string{},
			},
			systemEval: &designeval.SystemEvaluation{},
		},
	}
	assert.Empty(t, record.earlierExampleReviews())
	require.Len(t, record.earlierPreservedReviews(), 1)

	cp, _ := obligationsControlPlane(t)
	ref, err := cp.cards.saveEvaluation(record.proposed.systemEval)
	require.NoError(t, err)
	record.proposed.systemEval = nil
	record.proposed.evaluation.ref = &ref
	assert.Empty(t, record.earlierExampleReviews(), "workflow readers already know this is a Studio proposal")
	assert.Equal(t, 1, record.agreedObligationCount(), "only the removed preserved behavior needs a decision")
	blocker := record.agreedObligationBlocker()
	require.NotNil(t, blocker)
	preserved := obligationsPreservedOne
	assert.Equal(t, &preserved, blocker.TargetKey)
}

// TestSavedStudioProposalKeepsAgreementReadersConsistent follows one proposal
// from an agreed Change Card with acceptance examples into Studio Flow review.
func TestSavedStudioProposalKeepsAgreementReadersConsistent(t *testing.T) {
	t.Parallel()
	cp, _ := obligationsControlPlane(t)
	analysis := obligationsAnalysis()
	analysis.Ambiguities = []*genhighbay.CP1AnalysisAmbiguity{}
	card := saveProposedCardFixture(t, cp, agreedOwner, "chg", obligationsSummary, analysis)
	agreed, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Examples: card.Examples,
		Answers: map[string]string{},
	})
	require.NoError(t, err)

	evaluation := baseStudioSystemEval()
	evaluation.Decisions = nil
	refresh := seedStudioRefreshOp(t, cp, agreedOwner, "efab0123efab0123efab0123efab0123", "studio-obligations", evaluation)
	revision := obligationsRevision(
		agreed.RequestRevision, []*genhighbay.CP1RevisionAnalysisExample{}, []string{"check_01", "check_02"}, nil,
	)
	revision.StoryRefreshOpID = &refresh
	changed, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, revision))
	require.NoError(t, err)
	require.NotNil(t, changed.ProposedRevision)
	requestRevision := changed.ProposedRevision.RequestRevision

	// The owner can open the revision and waive the review while the Skeptic
	// works. The workspace and status ask for Agreement after the review.
	overview, err := cp.GetWorkspace(agreedUser)
	require.NoError(t, err)
	require.Len(t, overview.ReadyProposals, 1)
	assert.Equal(t, requestRevision, overview.ReadyProposals[0].RequestRevision)
	assert.Empty(t, overview.Waiting)
	status, err := cp.ProjectStatus(t.Context())
	require.NoError(t, err)
	assert.Empty(t, status.Attention)
	detail := readDecisionSnapshot(t, cp, agreedUser, card.ChangeID, requestRevision)
	require.NotNil(t, detail.Agreement)
	require.Equal(t, "skeptic_running", detail.Agreement.State, "%+v", detail.Agreement.Blockers)
	guideView := mustGetChange(t, cp, agreedGuide, card.ChangeID)
	require.NotNil(t, guideView.ProposedRevision)
	assert.Empty(t, guideView.ProposedRevision.EarlierExampleReviews)

	confirmed, err := confirmStudioFixture(t, cp, agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: requestRevision,
		Answers: map[string]string{}, Examples: []*genhighbay.AcceptanceExample{}, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, confirmed.Status)
	assert.Empty(t, confirmed.Examples)
}

// assertProposalGateRefuses checks that confirming proposal is refused with
// want in the error and the refusal naming Needs you.
func assertProposalGateRefuses(
	t *testing.T, cp *ControlPlane, proposal *genhighbay.ProposedRevision, want string,
) {
	t.Helper()
	_, err := cp.ConfirmIntent(agreedUser, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: proposal.RequestRevision, Examples: proposal.Examples,
		Answers: map[string]string{
			proposal.Ambiguities[0].ID: proposal.Ambiguities[0].Options[0],
			proposal.Ambiguities[1].ID: "Nobody",
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), want)
	assert.Contains(t, err.Error(), "Needs you")
}

// acceptAllObligations settles the review of every removed question, changed
// acceptance example and changed preserved behavior on changeID's waiting
// proposal: it accepts each review, applies the queued responses with the
// proposal's own example table and preserved behaviors unchanged, and repeats
// until no review remains. It returns the change as last reported.
func acceptAllObligations(
	t *testing.T, cp *ControlPlane, ctx context.Context, changeID string,
) *genhighbay.ChangeCard {
	t.Helper()
	for range 10 {
		current := mustGetChange(t, cp, ctx, changeID)
		proposal := current.ProposedRevision
		if proposal == nil {
			return current
		}
		var submissions []*genhighbay.DecisionSubmission
		for _, review := range proposal.EarlierAnswerReviews {
			if review.Change != "removed" {
				continue
			}
			submissions = append(submissions, &genhighbay.DecisionSubmission{
				DecisionKey: review.Previous.QuestionID,
				Answer: genhighbay.NewDecisionChoiceResolveRemoval(
					&genhighbay.DecisionChoiceBranchResolveRemoval{Action: "remove"}),
			})
		}
		for _, review := range proposal.EarlierExampleReviews {
			submissions = append(submissions, &genhighbay.DecisionSubmission{
				DecisionKey: review.Previous.ExampleID,
				Answer: genhighbay.NewDecisionChoiceResolveExample(
					&genhighbay.DecisionChoiceBranchResolveExample{Action: "accept"}),
			})
		}
		for _, review := range proposal.EarlierPreservedReviews {
			submissions = append(submissions, &genhighbay.DecisionSubmission{
				DecisionKey: review.Previous.Text,
				Answer: genhighbay.NewDecisionChoiceResolvePreserved(
					&genhighbay.DecisionChoiceBranchResolvePreserved{Action: "accept"}),
			})
		}
		if len(submissions) == 0 {
			return current
		}
		_, err := cp.AnswerDecisions(ctx, &genhighbay.AnswerDecisionsPayload{
			ChangeID: changeID, RequestRevision: proposal.RequestRevision, Answers: submissions,
		})
		require.NoError(t, err)
		assignment, err := cp.TakeDesignUpdate(ctx, &genhighbay.TakeDesignUpdatePayload{ChangeID: changeID})
		require.NoError(t, err)
		work, ok := assignment.Work.AsApplying()
		require.True(t, ok)
		examples := make([]*genhighbay.CP1RevisionAnalysisExample, 0, len(proposal.Examples))
		for _, example := range proposal.Examples {
			id := example.ID
			examples = append(examples, &genhighbay.CP1RevisionAnalysisExample{
				PriorID: &id, Scenario: example.Scenario, InputSummary: example.InputSummary,
				ExpectedOutcome: example.ExpectedOutcome, VerificationKind: example.VerificationKind,
			})
		}
		updateID := work.UpdateID
		_, err = cp.ReviseChange(ctx, &genhighbay.ReviseChangePayload{
			ChangeID: changeID, RequestRevision: work.RequestRevision, Prompt: proposal.Prompt,
			RevisionNote:   "Apply the accepted question, example and preserved-behavior changes.",
			DesignUpdateID: &updateID,
			Analysis: &genhighbay.CP1RevisionAnalysis{
				Summary: proposal.Summary, QuestionEdits: []*genhighbay.AmbiguityEdit{},
				Examples: examples, RemovedExampleIds: []string{},
				PreservedBehaviors: append([]string{}, proposal.PreservedBehaviors...),
			},
		})
		require.NoError(t, err)
	}
	t.Fatal("question, example and preserved-behavior reviews did not settle")
	return nil
}

// answerObligation submits one example or preserved-behavior response for
// the proposal revision, as the person does from Needs you.
func answerObligation(
	t *testing.T, cp *ControlPlane, revision, key string, choice genhighbay.DecisionChoice,
) {
	t.Helper()
	_, err := cp.AnswerDecisions(agreedUser, &genhighbay.AnswerDecisionsPayload{
		ChangeID: "chg", RequestRevision: revision,
		Answers: []*genhighbay.DecisionSubmission{{DecisionKey: key, Answer: choice}},
	})
	require.NoError(t, err)
}

// applyObligationUpdate takes the next queued Design update and applies the
// prepared revision as its outcome, returning the change as reported.
func applyObligationUpdate(
	t *testing.T, cp *ControlPlane, payload *genhighbay.ReviseChangePayload,
) *genhighbay.ChangeCard {
	t.Helper()
	assignment, err := cp.TakeDesignUpdate(agreedGuide, &genhighbay.TakeDesignUpdatePayload{ChangeID: "chg"})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	payload.RequestRevision = work.RequestRevision
	updateID := work.UpdateID
	payload.DesignUpdateID = &updateID
	applied, err := testchange.OpenedDesignCard(cp.ReviseChange(agreedGuide, payload))
	require.NoError(t, err)
	require.NotNil(t, applied.ProposedRevision)
	return applied
}
