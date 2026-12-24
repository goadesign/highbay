// This file checks that saved answers retain their identity until the Architect takes them.
package controlplane

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestPendingDecisionAnswersKeepTheirUpdate accepts two picks on one proposal.
// Both choices must stay in the same queue position, including on replay.
func TestPendingDecisionAnswersKeepTheirUpdate(t *testing.T) {
	t.Parallel()

	cp := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}},
	})
	guide := asCaller(studioOwner, CallerGuide)
	user := asCaller(studioOwner, CallerUser)
	op := seedStudioRefreshOp(t, cp, studioOwner, "41111111111111111111111111111111", "answer-receipt", baseStudioSystemEval())
	card, err := proposeWithBriefFixture(t, cp, guide, "Record successive decisions", &genhighbay.ProposeChangePayload{
		ChangeID: "decision-receipts", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)

	submit := func(key, words string) string {
		t.Helper()
		result, err := cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			Answers: []*genhighbay.DecisionSubmission{{
				DecisionKey: key, Answer: genhighbay.NewDecisionChoiceCustomAnswer(genhighbay.DecisionChoiceBranchCustomAnswer(words)),
			}},
		})
		require.NoError(t, err)
		require.Len(t, result.Receipts, 1)
		assert.Equal(t, key, result.Receipts[0].DecisionKey)
		queued, ok := result.Receipts[0].Destination.AsQueued()
		require.True(t, ok)
		return queued.UpdateID
	}
	read := &genhighbay.GetChangePayload{ChangeID: card.ChangeID}
	updateID := submit("keep_sse_timeline", "Send timeline changes once per minute.")
	first, err := cp.GetChange(user, read)
	require.NoError(t, err)
	require.Len(t, first.DesignUpdates.Items, 1)
	assert.Equal(t, updateID, first.DesignUpdates.Items[0].UpdateID)
	words := "Tell the owner when someone rolls back."
	assert.Equal(t, updateID, submit("rollback_gate", words))
	assert.Equal(t, updateID, submit("rollback_gate", words))
	changed, err := cp.ChangeDesignAnswer(user, &genhighbay.ChangeDesignAnswerPayload{
		ChangeID: card.ChangeID, UpdateID: updateID, RequestRevision: card.RequestRevision,
		PreviousAnswer: &genhighbay.AcceptedDecisionAnswer{
			SeenRevision: card.RequestRevision,
			Choice:       genhighbay.NewAcceptedDecisionChoiceCustomAnswer("Send timeline changes once per minute."),
		},
		Answer: &genhighbay.DecisionSubmission{
			DecisionKey: "keep_sse_timeline",
			Answer:      genhighbay.NewDecisionChoiceCustomAnswer("Send timeline changes on demand."),
		},
	})
	require.NoError(t, err)
	assert.Equal(t, updateID, changed.UpdateID)
	after, err := cp.GetChange(user, read)
	require.NoError(t, err)
	require.Len(t, after.DesignUpdates.Items, 1)
	assert.Equal(t, updateID, after.DesignUpdates.Items[0].UpdateID)
	input, ok := after.DesignUpdates.Items[0].Input.AsAnswer()
	require.True(t, ok)
	require.Len(t, input.Choices, 2)
	assert.Equal(t, "keep_sse_timeline", input.Choices[0].DecisionKey)
	assert.Equal(t, "Send timeline changes on demand.", input.Choices[0].Answer)
	assert.Equal(t, "rollback_gate", input.Choices[1].DecisionKey)
	assert.Equal(t, words, input.Choices[1].Answer)
}

// readDecisionSnapshot reads answer and agreement facts from their owner.
func readDecisionSnapshot(t *testing.T, cp *ControlPlane, user context.Context, changeID, revision string) *genhighbay.StudioSnapshot {
	t.Helper()
	snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &changeID, RequestRevision: &revision})
	require.NoError(t, err)
	return snapshot
}

// TestDesignUpdatePreparationRejectsChangedInput checks the comparison used
// both when taking a prepared update and when publishing its result.
func TestDesignUpdatePreparationRejectsChangedInput(t *testing.T) {
	t.Parallel()

	before := savedDesignUpdate{Item: genhighbay.DesignUpdate{
		UpdateID: "update",
		Input: genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{
			Path: "docs/design.md", Markdown: "Original words.",
		}),
	}}
	changed := before
	changed.Item.Input = genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{
		Path: "docs/design.md", Markdown: "Updated words.",
	})
	assert.True(t, sameDesignUpdatePreparation(&before, &before))
	assert.False(t, sameDesignUpdatePreparation(&before, &changed))
}
