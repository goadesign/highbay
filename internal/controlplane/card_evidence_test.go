// This file checks previous-format conversion and reads of exact saved revisions.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// TestInlineEvaluationConversionPreservesExactHistory proves interrupted
// conversion leaves the old card intact and a restart reuses its durable evidence.
func TestInlineEvaluationConversionPreservesExactHistory(t *testing.T) {
	t.Parallel()
	const owner = "alice@example.com"
	opts := Options{CardsDir: t.TempDir(), Team: &TeamBinding{Owner: owner, Service: &teamServiceFixture{}}}
	cp := newControlPlane(t, opts)
	mustPropose(t, cp, asCaller(owner, CallerGuide),
		"chg", "Keep refunds bounded", refundAnalysis("Keep refunds bounded"))
	record := loadMetadataRecord(t, cp, "chg")
	setMetadataFixture(t, cp, &record, "a")
	next := nextMetadataRevision(t, cp, record, "b")
	first := &designeval.SystemEvaluation{Outcome: designeval.OutcomeSucceeded}
	first.Declarations = map[string]string{"Service:Refunds": strings.Repeat("first draft\n", 4096)}
	first.SystemName = "First refund design"
	second := &designeval.SystemEvaluation{Outcome: designeval.OutcomeSucceeded}
	second.Declarations = map[string]string{"Service:Refunds": strings.Repeat("second draft\n", 4096)}
	second.SystemName = "Second refund design"
	second.Flows = []*genhighbay.StudioFlow{{Key: "refund", Complete: true}}
	second.ServiceContracts = []*genhighbay.StudioServiceContract{{ServiceKey: "refunds"}}
	baseline := &designeval.SystemEvaluation{Outcome: designeval.OutcomeSucceeded}
	baseline.SystemName = "Refund baseline"
	older := revisionFileOf(record.revisionInForce())
	older.SystemEval, older.BaselineEval = first, baseline
	older.Architecture = architectureFromEvaluation(older.Architecture.DesignDigest, first)
	older.Architecture.SystemName = "Earlier saved preview title"
	history := map[string]savedHistoricalDesign{
		record.card.RequestRevision: {Revision: older, AgreedLayout: json.RawMessage(`{"layout":[]}`)},
	}
	savedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	inline := cardFile{
		Card: savedCardOf(next.card), Owner: record.owner, DesignCommit: next.designCommit,
		Architecture: architectureFromEvaluation(next.architecture.DesignDigest, second), MadeFrom: next.madeFrom,
		SystemEval: second, BaselineEval: baseline, DesignHistory: history, SavedAt: savedAt,
		DraftSeq: 2, SkepticStatus: skepticStatusPending,
	}
	before, err := json.Marshal(inline)
	require.NoError(t, err)
	path, blockedStaging := cp.cards.path(record.card.ChangeID), filepath.Join(cp.cards.dir, stagingFile)
	require.NoError(t, os.WriteFile(path, before, 0o600))
	require.NoError(t, os.Mkdir(blockedStaging, 0o700))
	require.NoError(t, cp.Close())

	store, err := openCardStore(opts.CardsDir)
	require.ErrorContains(t, err, "convert previous Change Card format")
	require.Nil(t, store)
	intact, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, intact, "failed publication retains the previous-format card")
	require.NoError(t, os.Remove(blockedStaging))

	reopened := newControlPlane(t, opts)
	converted, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Less(t, len(converted), len(before)/10)
	file, err := decodeCardFile(record.card.ChangeID, converted)
	require.NoError(t, err)
	assert.False(t, file.hasInlineEvaluations())
	assert.True(t, savedAt.Equal(file.SavedAt))
	assert.Equal(t, inline.Architecture.DesignDigest, file.ArchitectureDigest)
	assert.Equal(t, file.BaselineEvaluation, file.DesignHistory[record.card.RequestRevision].Revision.BaselineEvaluation)
	loaded := loadMetadataRecord(t, reopened, record.card.ChangeID)
	assert.Equal(t, next.card.RequestRevision, loaded.card.RequestRevision)
	assert.Equal(t, inline.Architecture, loaded.architecture)
	assert.Equal(t, second, loaded.systemEval)
	user := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})
	workspace, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, workspace.ReadyProposals)
	require.Len(t, workspace.Designing, 1)
	assert.Equal(t, next.card.RequestRevision, derefStr(workspace.Designing[0].RequestRevision))
	require.Len(t, workspace.Waiting, 1)
	proposal, ok := workspace.Waiting[0].Request.AsProposal()
	require.True(t, ok)
	assert.Equal(t, next.card.RequestRevision, proposal.RequestRevision)
	page, err := reopened.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &proposal.ChangeID, RequestRevision: &proposal.RequestRevision,
	})
	require.NoError(t, err)
	unavailable, ok := page.DependencyChanges.AsUnavailable()
	require.True(t, ok)
	assert.Equal(t, dependencyComparisonNeedsRefresh, unavailable.Reason)
	require.NotNil(t, page.Agreement)
	assert.Equal(t, "blocked", page.Agreement.State)

	// Damage the unrequested current body without changing its file size.
	// The workflow must still deliver the assignment and the intact earlier
	// revision. Reading the exact damaged body must report the error.
	ref := file.Evaluation.Detail
	currentBody := filepath.Join(reopened.cards.dir, cardEvidenceDirectory, ref.Digest+".json")
	require.NoError(t, os.WriteFile(currentBody, []byte(strings.Repeat("x", int(ref.Size))), 0o600))
	records, unreadable, err := reopened.cards.scan()
	require.NoError(t, err)
	require.Empty(t, unreadable)
	require.Len(t, records, 1)
	queue, err := deriveSkepticOwed(records, reopened.loadSkepticOpenBuild)
	require.NoError(t, err)
	owed := queue.work
	require.Len(t, owed, 1)
	assert.Equal(t, next.card.RequestRevision, owed[0].reviewedRevision)
	updatedWorkspace, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, workspace.ReadyProposals, updatedWorkspace.ReadyProposals)
	assert.Equal(t, workspace.Waiting, updatedWorkspace.Waiting)
	prior, found, err := records[0].revisionAt(record.card.RequestRevision)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, first, prior.systemEval)
	assert.Equal(t, baseline, prior.baselineEval)
	assert.Equal(t, older.Architecture, prior.architecture)
	assert.JSONEq(t, string(history[record.card.RequestRevision].AgreedLayout), prior.agreedLayoutJSON)
	_, _, err = records[0].revisionAt(next.card.RequestRevision)
	assert.ErrorContains(t, err, "read evaluation detail")
}
