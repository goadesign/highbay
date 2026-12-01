// This file verifies the D1-B Studio examples contract: Studio Change Cards
// may use empty card-level examples: [] across propose_change, revise_change,
// and confirm_intent while flow-level ExampleIDs flow into RequiredTests,
// report_tests_finished coverage validation, persisted open builds, and frozen
// verifyrun.StoryContext records; legacy non-Studio cards still require >= 1
// card-level example.
package controlplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestStudioCardAllowsEmptyExamplesAndScopesFlowCoverage exercises the full
// D1-B Studio lifecycle: propose_change, revise_change, confirm_intent with
// empty card examples: [], two finished flows reusing a local example key,
// RequiredTests[].ExampleIds propagation, scoped report_tests_finished
// validation, open-build reload, and verifyrun.StoryContext round-trip.
func TestStudioCardAllowsEmptyExamplesAndScopesFlowCoverage(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	userCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})

	sysEval := baseStudioSystemEval()
	sysEval.Decisions = []*genhighbay.StudioDecisionItem{}
	sysEval.Stories = []designeval.StorySummary{{
		Name: "Incidents",
		Flows: []designeval.StoryFlow{
			{
				Key:        "auto-triage",
				Title:      "Auto Triage",
				Complete:   true,
				ExampleIDs: []string{"happy_path", "triage_escalates"},
			},
			{
				Key:        "canary-rollback",
				Title:      "Canary Rollback",
				Complete:   true,
				ExampleIDs: []string{"happy_path", "rollback_aborted"},
			},
		},
	}}
	opID := seedStudioRefreshOp(t, cp, "alice@example.com", "op-d1b-empty", "empty-examples", sysEval)

	// 1. Studio propose_change accepts empty examples: [] via HTTP wire decoder too.
	srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{
		"alice": {ID: "alice@example.com"},
	})))
	t.Cleanup(srv.Close)
	proposeRaw, err := json.Marshal(map[string]any{
		"change_id":           "studio-empty-examples",
		"prompt":              "Auto triage alerts and gate canary rollbacks",
		"story_refresh_op_id": opID,
		"analysis": map[string]any{
			"summary":             "Correlate alerts and roll back faulty canaries with responder confirmation.",
			"ambiguities":         []any{},
			"examples":            []any{},
			"preserved_behaviors": []any{},
		},
	})
	require.NoError(t, err)
	status, rawResp := httpCall(t, srv.URL, "alice-guide", http.MethodPost, "/changes/propose", string(proposeRaw))
	require.Equal(t, http.StatusOK, status, rawResp)
	assert.Contains(t, rawResp, `"examples":[]`)
	proposed, err := cp.GetChange(userCtx, &genhighbay.GetChangePayload{ChangeID: "studio-empty-examples"})
	require.NoError(t, err)
	assert.NotNil(t, proposed.Examples)
	assert.Empty(t, proposed.Examples)

	// 2. Studio revise_change accepts empty examples: [] without needing a card example.
	revised, err := cp.ReviseChange(userCtx, &genhighbay.ReviseChangePayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Prompt:          proposed.Prompt,
		RevisionNote:    "Refine flow notes without card-level examples",
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            "Correlate alerts and roll back faulty canaries cleanly.",
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{},
			PreservedBehaviors: []string{},
		},
	})
	require.NoError(t, err)
	assert.NotNil(t, revised.Examples)
	assert.Empty(t, revised.Examples)

	// 3. Studio confirm_intent accepts empty examples: [] (waiving pending Skeptic).
	confirmed, err := cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        revised.ChangeID,
		RequestRevision: revised.RequestRevision,
		Answers:         map[string]string{},
		Examples:        []*genhighbay.ExampleItem{},
		WaiveSkeptic:    true,
	})
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, confirmed.Status)
	assert.NotNil(t, confirmed.Examples)
	assert.Empty(t, confirmed.Examples)

	// 4. RequiredTests carry each finished flow's ExampleIDs in declaration order.
	required, err := requiredStoryTests(sysEval.Stories)
	require.NoError(t, err)
	require.Len(t, required, 2)
	assert.Equal(t, "auto_triage", required[0].Scenario)
	assert.Equal(t, []string{"happy_path", "triage_escalates"}, required[0].ExampleIds)
	assert.Equal(t, "canary_rollback", required[1].Scenario)
	assert.Equal(t, []string{"happy_path", "rollback_aborted"}, required[1].ExampleIds)

	// 5. Open build + report_tests_finished validate flow-scoped ExampleIDs,
	// accept shared local keys across distinct flows, reject cross-flow keys,
	// and round-trip cleanly through open-build storage and verifyrun.StoryContext.
	saved := buildFile{
		ChangeID:           confirmed.ChangeID,
		RequestRevision:    confirmed.RequestRevision,
		StartedAt:          time.Now().UTC(),
		Roles:              buildRolesBuilderAndTestWriter,
		Stories:            sysEval.Stories,
		DesignSource:       "studio",
		Answers:            []*genhighbay.ConfirmedAnswer{},
		Examples:           confirmed.Examples,
		PreservedBehaviors: []string{},
		Number:             1,
		Base:               standInCommit,
		GoMod:              "module example.com/incidents\n\ngo 1.24\n",
		MadeFrom:           codecOpenBuild().MadeFrom,
		StudioBuild:        true,
		AttemptID:          "attempt-d1b",
		BaseGeneration:     0,
		BaseCommits:        map[int]string{0: standInCommit},
		WorkerSlots:        []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder"}},
		Slices:             []sliceAssignment{{ServiceKey: "intake", State: "active", WorkerSlot: 0}},
		TestWriter:         testWriterAssignment{State: testsAssigned, Read: true},
	}
	cp.mu.Lock()
	err = cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, err)

	twCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "tests", Kind: CallerTestWriter})
	_, err = cp.ReportTestsFinished(twCtx, &genhighbay.ReportTestsFinishedPayload{
		ChangeID:        confirmed.ChangeID,
		RequestRevision: confirmed.RequestRevision,
		CoverageStatements: []*genhighbay.TestCoverageStatement{{
			Scenario:    "auto_triage",
			QuestionIds: []genhighbay.TestCoverageReference{},
			ExampleIds:  []genhighbay.TestCoverageReference{"rollback_aborted"},
			Explanation: "Cross-flow example key must be rejected.",
		}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `example "rollback_aborted" outside`)

	validRows := []*genhighbay.TestCoverageStatement{
		{
			Scenario:    "auto_triage",
			QuestionIds: []genhighbay.TestCoverageReference{},
			ExampleIds:  []genhighbay.TestCoverageReference{"happy_path", "triage_escalates"},
			Explanation: "Exercises auto triage flow examples.",
		},
		{
			Scenario:    "canary_rollback",
			QuestionIds: []genhighbay.TestCoverageReference{},
			ExampleIds:  []genhighbay.TestCoverageReference{"happy_path", "rollback_aborted"},
			Explanation: "Exercises canary rollback flow examples.",
		},
	}
	_, err = cp.ReportTestsFinished(twCtx, &genhighbay.ReportTestsFinishedPayload{
		ChangeID:           confirmed.ChangeID,
		RequestRevision:    confirmed.RequestRevision,
		CoverageStatements: validRows,
	})
	require.NoError(t, err)

	// Persisted open build reloads cleanly via decodeOpenBuild (validateStoredCoverage).
	cp.mu.RLock()
	reloaded, found, loadErr := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, loadErr)
	require.True(t, found)
	assert.Len(t, reloaded.TestWriter.CoverageStatements, 2)

	// Frozen verifyrun.StoryContext + runStoryContext round-trip with empty card examples.
	snap := testCoverageSnapshot(reloaded)
	storyCtx := verifyrun.StoryContext{
		State:          verifyrun.StoryRecorded,
		BuildNumber:    reloaded.Number,
		BuildStartedAt: reloaded.StartedAt,
		Stories:        reloaded.Stories,
		TestCoverage:   snap,
	}
	rawCtx, err := json.Marshal(storyCtx)
	require.NoError(t, err)
	var decodedCtx verifyrun.StoryContext
	require.NoError(t, json.Unmarshal(rawCtx, &decodedCtx))
	assert.Equal(t, storyCtx, decodedCtx)

	rendered, err := runStoryContext(verifyrun.Request{
		Plan:         verify.Plan{Tests: verify.TestsWritten},
		StoryContext: decodedCtx,
	})
	require.NoError(t, err)
	rec, ok := rendered.AsRecorded()
	require.True(t, ok)
	mapped, ok := rec.Mapping.AsMapped()
	require.True(t, ok)
	require.Len(t, mapped.RequiredTests, 2)
	assert.Equal(t, []string{"happy_path", "triage_escalates"}, mapped.RequiredTests[0].ExampleIds)
	assert.Equal(t, []string{"happy_path", "rollback_aborted"}, mapped.RequiredTests[1].ExampleIds)
}

// TestStudioRevisionRetiresPriorCardExamples verifies that a Studio revision
// transitioning from legacy card examples to empty examples: [] requires
// accounting for every prior card example in removed_example_ids.
func TestStudioRevisionRetiresPriorCardExamples(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	userCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})

	sysEval := baseStudioSystemEval()
	sysEval.Decisions = []*genhighbay.StudioDecisionItem{}
	opID := seedStudioRefreshOp(t, cp, "alice@example.com", "op-d1b-empty", "empty-examples", sysEval)

	proposed, err := cp.ProposeChange(userCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "studio-retire",
		Prompt:           "Retire card-level examples into flow examples",
		StoryRefreshOpID: &opID,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	require.Len(t, proposed.Examples, 1)

	// Silently omitting check_01 is still refused even on a Studio card.
	_, err = cp.ReviseChange(userCtx, &genhighbay.ReviseChangePayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Prompt:          proposed.Prompt,
		RevisionNote:    "Drop card examples without listing check_01",
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            proposed.Summary,
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{},
			PreservedBehaviors: []string{},
		},
	})
	require.ErrorContains(t, err, `prior example ID "check_01" is omitted`)

	// Explicitly listing check_01 in removed_example_ids succeeds with examples: [].
	revised, err := cp.ReviseChange(userCtx, &genhighbay.ReviseChangePayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Prompt:          proposed.Prompt,
		RevisionNote:    "Retire legacy card example into flow examples",
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            proposed.Summary,
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{"check_01"},
			PreservedBehaviors: []string{},
		},
	})
	require.NoError(t, err)
	assert.Empty(t, revised.Examples)
}

// TestLegacyCardStillRequiresAtLeastOneExample verifies that non-Studio cards
// (systemEval == nil) continue rejecting empty examples: [] across
// propose_change, revise_change, and confirm_intent.
func TestLegacyCardStillRequiresAtLeastOneExample(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	userCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})

	_, err := cp.ProposeChange(userCtx, &genhighbay.ProposeChangePayload{
		ChangeID: "legacy-empty",
		Prompt:   "Legacy change without examples",
		Analysis: &genhighbay.CP1Analysis{
			Summary:            "Legacy summary.",
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           []*genhighbay.CP1AnalysisExample{},
			PreservedBehaviors: []string{},
		},
	})
	require.ErrorContains(t, err, "at least one example is required")

	proposed, err := cp.ProposeChange(userCtx, &genhighbay.ProposeChangePayload{
		ChangeID: "legacy-nonempty",
		Prompt:   "Legacy change with one example",
		Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)

	_, err = cp.ReviseChange(userCtx, &genhighbay.ReviseChangePayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Prompt:          proposed.Prompt,
		RevisionNote:    "Try removing all examples on a legacy card",
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            proposed.Summary,
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{"check_01"},
			PreservedBehaviors: []string{},
		},
	})
	require.ErrorContains(t, err, "at least one example is required")

	_, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Answers:         map[string]string{},
		Examples:        []*genhighbay.ExampleItem{},
	})
	require.ErrorContains(t, err, "at least one example is required")
}
