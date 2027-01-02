// This file checks reads of exact saved revisions and what Highbay reports
// when a saved design or its evaluation can't be read.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSavedDesignWithoutStepActionsReturnsARefusal verifies that a missing
// required action list is refused when a person opens the saved revision.
func TestSavedDesignWithoutStepActionsReturnsARefusal(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}},
	})
	eval := baseStudioSystemEval()
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("c", 32), "missing-step-actions", eval)
	card, err := proposeWithBriefFixture(t, cp, asCaller(studioOwner, CallerGuide), "Review the rollout.",
		&genhighbay.ProposeChangePayload{
			ChangeID: "review-rollout", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
		})
	require.NoError(t, err)

	// Simulate older evidence for the same revision after it has been saved.
	record := loadMetadataRecord(t, cp, card.ChangeID)
	require.NotNil(t, record.systemEval)
	record.systemEval.Flows[0].Steps[0].UsesTools = nil
	record.evaluation = evaluationBinding{}
	saveMetadataRecord(t, cp, record)

	snapshot, err := cp.GetStudioSnapshot(asCaller(studioOwner, CallerUser), &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &card.ChangeID, RequestRevision: &card.RequestRevision,
	})
	require.ErrorContains(t, err, "Open it with the Highbay version that saved it, or start a new request.")
	assert.Equal(t, "conflict", goaErrorName(err))
	assert.Nil(t, snapshot)
}

// TestRequestSavedByAnOlderVersionIsReportedAsUnreadable opens a project whose
// request has its design's evaluation inside the request's file, or none at
// all. Highbay starts, names the request as unreadable, lists it nowhere as
// work, and leaves its file as it is.
func TestRequestSavedByAnOlderVersionIsReportedAsUnreadable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(file map[string]any, eval *designeval.SystemEvaluation)
	}{
		{name: "evaluation inside the file", change: func(file map[string]any, eval *designeval.SystemEvaluation) {
			file["system_eval"] = eval
		}},
		{name: "no evaluation", change: func(map[string]any, *designeval.SystemEvaluation) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := Options{CardsDir: t.TempDir(), Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}}
			cp := newControlPlane(t, opts)
			eval := baseStudioSystemEval()
			op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("d", 32), "older-version", eval)
			card, err := proposeWithBriefFixture(t, cp, asCaller(studioOwner, CallerGuide), "Review the rollout.",
				&genhighbay.ProposeChangePayload{
					ChangeID: "review-rollout", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
				})
			require.NoError(t, err)
			path := cp.cards.path(card.ChangeID)
			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			require.NoError(t, cp.Close())
			var file map[string]any
			require.NoError(t, json.Unmarshal(raw, &file))
			require.Contains(t, file, "evaluation")
			delete(file, "evaluation")
			tc.change(file, eval)
			older, err := json.Marshal(file)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, older, 0o600))

			cp = newControlPlane(t, opts)
			_, unreadable, err := cp.cards.scan()
			require.NoError(t, err)
			require.Len(t, unreadable, 1)
			require.ErrorContains(t, unreadable[0].err, "the saved design does not name its evaluation")
			user := asCaller(studioOwner, CallerUser)
			workspace, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.Len(t, workspace.Unreadable, 1)
			assert.Equal(t, card.ChangeID, derefStr(workspace.Unreadable[0].ChangeID))
			assert.Equal(t, "Review the rollout.", derefStr(workspace.Unreadable[0].Summary))
			assert.Empty(t, workspace.ReadyProposals)
			assert.Empty(t, workspace.Designing)
			assert.Empty(t, workspace.Waiting)
			list, err := cp.ListChanges(asCaller(studioOwner, CallerGuide))
			require.NoError(t, err)
			assert.Empty(t, list.Changes)
			assert.Empty(t, list.Designing)
			require.Len(t, list.UnreadableChanges, 1)
			assert.Equal(t, card.ChangeID, derefStr(list.UnreadableChanges[0].ChangeID))
			_, err = cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
			require.Error(t, err)
			kept, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, older, kept)
		})
	}
}

// TestDamagedDesignDetailLeavesTheWorkflowReadable damages the evaluation of
// the current design. The workspace still lists the request, the Skeptic still
// gets its review, and the earlier design opens in full. Only opening the
// damaged design reports the error.
func TestDamagedDesignDetailLeavesTheWorkflowReadable(t *testing.T) {
	t.Parallel()
	const owner = "alice@example.com"
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: owner, Service: &teamServiceFixture{}}})
	mustPropose(t, cp, asCaller(owner, CallerGuide),
		"chg", "Keep refunds bounded", refundAnalysis("Keep refunds bounded"))

	// The first design has a baseline, and its preview has its own title.
	record := loadMetadataRecord(t, cp, "chg")
	setMetadataFixture(t, cp, &record, "a")
	first, baseline := evaluationFixture(), evaluationFixture()
	first.SystemName, baseline.SystemName = "First refund design", "Refund baseline"
	record.systemEval, record.baselineEval = first, baseline
	record.architecture = architectureFromEvaluation(record.architecture.DesignDigest, first)
	record.architecture.SystemName = "Earlier saved preview title"
	architecture := record.architecture
	saveMetadataRecord(t, cp, record)

	// The second design replaces it and waits for its review.
	record = loadMetadataRecord(t, cp, "chg")
	earlier := record.revisionInForce()
	layout := json.RawMessage(`{"layout":[]}`)
	next := nextMetadataRevision(t, cp, record, "b")
	next.systemEval.SystemName = "Second refund design"
	next.systemEval.Declarations = map[string]string{"Service:Refunds": "second design"}
	next.systemEval.Flows = []*genhighbay.StudioFlow{{Key: "refund", Complete: true}}
	next.systemEval.ServiceContracts = []*genhighbay.StudioServiceContract{{ServiceKey: "refunds"}}
	next.architecture = architectureFromEvaluation(next.architecture.DesignDigest, next.systemEval)
	next.draftSeq, next.skepticStatus, next.skepticPass = 2, skepticStatusPending, newSkepticPass(2)
	record.designHistory = map[string]savedHistoricalDesign{
		earlier.card.RequestRevision: {Revision: revisionFileOf(earlier), AgreedLayout: layout},
	}
	record.setRevisionInForce(next)
	saveMetadataRecord(t, cp, record)
	raw, err := os.ReadFile(cp.cards.path("chg"))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "second design", "the request's file only names the evaluation")

	user := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, workspace.ReadyProposals)
	require.Len(t, workspace.Designing, 1)
	assert.Equal(t, next.card.RequestRevision, derefStr(workspace.Designing[0].RequestRevision))
	require.Len(t, workspace.Waiting, 1)
	proposal, ok := workspace.Waiting[0].Request.AsProposal()
	require.True(t, ok)
	assert.Equal(t, next.card.RequestRevision, proposal.RequestRevision)

	// Damage the body without changing its file size.
	saved := loadMetadataRecord(t, cp, "chg")
	ref := saved.evaluation.ref.Detail
	body := filepath.Join(cp.cards.dir, cardEvidenceDirectory, ref.Digest+".json")
	require.NoError(t, os.WriteFile(body, []byte(strings.Repeat("x", int(ref.Size))), 0o600))
	records, unreadable, err := cp.cards.scan()
	require.NoError(t, err)
	require.Empty(t, unreadable)
	require.Len(t, records, 1)
	queue, err := deriveSkepticOwed(records, cp.loadSkepticOpenBuild)
	require.NoError(t, err)
	require.Len(t, queue.work, 1)
	assert.Equal(t, next.card.RequestRevision, queue.work[0].reviewedRevision)
	updated, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, workspace.ReadyProposals, updated.ReadyProposals)
	assert.Equal(t, workspace.Waiting, updated.Waiting)
	prior, found, err := records[0].revisionAt(earlier.card.RequestRevision)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, first, prior.systemEval)
	assert.Equal(t, baseline, prior.baselineEval)
	assert.Equal(t, architecture, prior.architecture)
	assert.JSONEq(t, string(layout), prior.agreedLayoutJSON)
	_, _, err = records[0].revisionAt(next.card.RequestRevision)
	assert.ErrorContains(t, err, "read evaluation detail")
}
