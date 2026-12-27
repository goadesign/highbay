// This file checks that saved answers retain their identity until the Architect takes them.
package controlplane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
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
	const timeline = "keep_sse_timeline"
	const firstTimeline = "Send timeline changes once per minute."
	const correctedTimeline = "Send timeline changes on demand."
	const laterTimeline = "Send one timeline summary per hour."
	const rollback = "rollback_gate"
	const words = "Tell the owner when someone rolls back."
	updateID := submit(timeline, firstTimeline)
	first, err := cp.GetChange(user, read)
	require.NoError(t, err)
	require.Len(t, first.DesignUpdates.Items, 1)
	assert.Equal(t, updateID, first.DesignUpdates.Items[0].UpdateID)
	// The first Decision in this batch could be saved by itself. The second
	// belongs to a stale question view and refuses the whole HTTP submission.
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return Principal{ID: studioOwner, Kind: CallerUser}, nil
	}))
	t.Cleanup(server.Close)
	client := genhighbayclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		currentPageTestClient{server.Client()}, goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	_, err = client.AnswerDecisions()(t.Context(), &genhighbay.AnswerDecisionsPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{
			{DecisionKey: rollback, Answer: genhighbay.NewDecisionChoiceCustomAnswer(words)},
			{DecisionKey: timeline, Answer: genhighbay.NewDecisionChoiceCustomAnswer(laterTimeline)},
		},
	})
	var conflict *genhighbay.AnswerChangeConflict
	require.ErrorAs(t, err, &conflict)
	assert.Equal(t, "answer_changed", conflict.Name)
	assert.Equal(t, updateID, conflict.UpdateID)
	assert.Equal(t, timeline, conflict.DecisionKey)
	assert.Equal(t, &genhighbay.AcceptedDecisionAnswer{
		SeenRevision: card.RequestRevision,
		Choice:       genhighbay.NewAcceptedDecisionChoiceCustomAnswer(firstTimeline),
	}, conflict.CurrentAnswer)
	afterConflict, err := cp.GetChange(user, read)
	require.NoError(t, err)
	assert.Equal(t, first.DesignUpdates, afterConflict.DesignUpdates)
	assert.Equal(t, updateID, submit(rollback, words))
	assert.Equal(t, updateID, submit(rollback, words))
	changed, err := cp.ChangeDesignAnswer(user, &genhighbay.ChangeDesignAnswerPayload{
		ChangeID: card.ChangeID, UpdateID: updateID, RequestRevision: card.RequestRevision,
		PreviousAnswer: &genhighbay.AcceptedDecisionAnswer{
			SeenRevision: card.RequestRevision,
			Choice:       genhighbay.NewAcceptedDecisionChoiceCustomAnswer(firstTimeline),
		},
		Answer: &genhighbay.DecisionSubmission{
			DecisionKey: timeline,
			Answer:      genhighbay.NewDecisionChoiceCustomAnswer(correctedTimeline),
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
	assert.Equal(t, timeline, input.Choices[0].DecisionKey)
	assert.Equal(t, correctedTimeline, input.Choices[0].Answer)
	assert.Equal(t, rollback, input.Choices[1].DecisionKey)
	assert.Equal(t, words, input.Choices[1].Answer)

	// Once the Architect takes the first choice, a deliberate follow-up
	// gets its own receipt. The old choice cannot impersonate a replay.
	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	applying, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, updateID, applying.UpdateID)
	followUp := submit(timeline, laterTimeline)
	require.NotEqual(t, updateID, followUp)
	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{DecisionKey: timeline,
			Answer: genhighbay.NewDecisionChoiceCustomAnswer(correctedTimeline)}},
	})
	require.ErrorAs(t, err, &conflict)
	assert.Equal(t, followUp, conflict.UpdateID)
	assert.Equal(t, &genhighbay.AcceptedDecisionAnswer{
		SeenRevision: card.RequestRevision,
		Choice:       genhighbay.NewAcceptedDecisionChoiceCustomAnswer(laterTimeline),
	}, conflict.CurrentAnswer)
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
