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
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testchange"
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
	sysEval.Decisions = []*genhighbay.StudioDecision{}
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
	saveBriefFixture(t, cp, "alice@example.com", "studio-empty-examples", "Auto triage alerts and gate canary rollbacks")
	srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{
		"alice": {ID: "alice@example.com"},
	})))
	t.Cleanup(srv.Close)
	proposeRaw, err := json.Marshal(map[string]any{
		"change_id":           "studio-empty-examples",
		"story_refresh_op_id": opID,
		"outcomes_revision":   0,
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
	proposed := mustGetChange(t, cp, userCtx, "studio-empty-examples")
	assert.NotNil(t, proposed.Examples)
	assert.Empty(t, proposed.Examples)

	// 2. Studio revise_change accepts empty examples: [] without needing a card example.
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(userCtx, &genhighbay.ReviseChangePayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Prompt:          proposed.Prompt,
		RevisionNote:    "Refine flow notes without card-level examples",
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            "Correlate alerts and roll back faulty canaries cleanly.",
			QuestionEdits:      []*genhighbay.AmbiguityEdit{},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{},
			PreservedBehaviors: []string{},
		},
	}))
	require.NoError(t, err)
	assert.NotNil(t, revised.Examples)
	assert.Empty(t, revised.Examples)

	// 3. Studio confirm_intent rejects nil Examples (matching HTTP/MCP Required)
	// and accepts explicit empty examples: [] (waiving pending Skeptic).
	_, err = confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        revised.ChangeID,
		RequestRevision: revised.RequestRevision,
		Answers:         map[string]string{},
		Examples:        nil,
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, "examples is required")

	confirmed, err := confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        revised.ChangeID,
		RequestRevision: revised.RequestRevision,
		Answers:         map[string]string{},
		Examples:        []*genhighbay.AcceptanceExample{},
		WaiveSkeptic:    true,
	})
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, confirmed.Status)
	assert.NotNil(t, confirmed.Examples)
	assert.Empty(t, confirmed.Examples)

	// 4. Persisted card reload (through cloneStorySummaries & cards.save/load)
	// preserves flow ExampleIDs, and RequiredTests carry each finished flow's
	// ExampleIDs in declaration order.
	cp.mu.RLock()
	reloadedCard, cardFound, cardErr := cp.cards.load(confirmed.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, cardErr)
	require.True(t, cardFound)
	required, err := requiredStoryTests(reloadedCard.stories, []*genhighbay.ConfirmedAnswer{})
	require.NoError(t, err)
	require.Len(t, required, 2)
	assert.Equal(t, "auto_triage", required[0].Scenario)
	assert.Equal(t, []string{"happy_path", "triage_escalates"}, required[0].ExampleIds)
	assert.Equal(t, "canary_rollback", required[1].Scenario)
	assert.Equal(t, []string{"happy_path", "rollback_aborted"}, required[1].ExampleIds)

	// Studio question candidates are the flow's Decision answers that were
	// actually confirmed, in answer order: a confirmed answer to another
	// flow's Decision, or to no Decision, is not a candidate here.
	questionStories := []designeval.StorySummary{{
		Name:   "Triage",
		Actors: []designeval.StoryActor{{Key: "operator", Title: "Operator"}},
		Flows: []designeval.StoryFlow{
			{Key: "triage-flow", Title: "Triage", Complete: true,
				DecisionKeys: []string{"triage_mode", "triage_limit"},
				Steps: []designeval.StoryStep{
					{Key: "start", ActorKey: "operator", Summary: "Operator starts triage", Kind: "start"},
					{Key: "done", ActorKey: "operator", Summary: "Triage finishes", Kind: "outcome"},
				}},
			{Key: "canary-flow", Title: "Canary", Complete: true,
				DecisionKeys: []string{"canary_mode"},
				Steps: []designeval.StoryStep{
					{Key: "start", ActorKey: "operator", Summary: "Operator starts canary", Kind: "start"},
					{Key: "done", ActorKey: "operator", Summary: "Canary finishes", Kind: "outcome"},
				}},
		},
	}}
	questionAnswers := []*genhighbay.ConfirmedAnswer{
		{ID: "not_a_decision"},
		{ID: "triage_limit"},
		{ID: "canary_mode"},
		{ID: "triage_mode"},
	}
	requiredQuestions, err := requiredStoryTests(questionStories, questionAnswers)
	require.NoError(t, err)
	require.Len(t, requiredQuestions, 2)
	assert.Equal(t, []string{"triage_limit", "triage_mode"}, requiredQuestions[0].QuestionIds)
	assert.Equal(t, []string{"canary_mode"}, requiredQuestions[1].QuestionIds)

	// 5. Open build (from cloned card stories) + report_tests_finished validate
	// flow-scoped ExampleIDs, accept shared local keys across distinct flows,
	// reject cross-flow keys, and round-trip cleanly through open-build storage
	// and verifyrun.StoryContext. The build's base is the project's real HEAD,
	// where the Tester copy report_tests_finished needs is made.
	base := productionBuildGit(t, cp.currentWorkspaceDir(), "rev-parse", "HEAD")
	saved := buildFile{
		ChangeID:           confirmed.ChangeID,
		RequestRevision:    confirmed.RequestRevision,
		StartedAt:          time.Now().UTC(),
		Roles:              buildRolesBuilderAndTestWriter,
		Stories:            cloneStorySummaries(reloadedCard.stories),
		DesignCommit:       reloadedCard.designCommit,
		Answers:            []*genhighbay.ConfirmedAnswer{},
		Examples:           confirmed.Examples,
		PreservedBehaviors: []string{},
		Number:             1,
		Base:               base,
		MadeFrom:           codecOpenBuild().MadeFrom,
		AttemptID:          "attempt-d1b",
		BaseGeneration:     0,
		BaseCommits:        map[int]string{0: base},
		WorkerSlots:        []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder"}},
		Slices:             []sliceAssignment{{ServiceKey: "intake", State: "active", WorkerSlot: 0}},
		TestWriter:         testWriterAssignment{State: testsAssigned, Read: true},
	}
	cp.mu.Lock()
	err = cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, err)

	// GetBuild and GetTestWriterAssignment both expose RequiredTests[].ExampleIds
	// while accepting empty Examples: [] on a Studio build (exercising hasAgreedTerms).
	gotBuild, err := cp.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: confirmed.ChangeID})
	require.NoError(t, err)
	startedBuild, ok := gotBuild.Build.AsStarted()
	require.True(t, ok)
	require.Len(t, startedBuild.RequiredTests, 2)
	assert.Equal(t, []string{"happy_path", "triage_escalates"}, startedBuild.RequiredTests[0].ExampleIds)
	assert.Equal(t, []string{"happy_path", "rollback_aborted"}, startedBuild.RequiredTests[1].ExampleIds)

	makeBuildFixtureTesterCopy(t, cp)
	twCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "tests", Kind: CallerTestWriter})
	twAssign, err := getTestWriterMaterial(cp, twCtx)
	require.NoError(t, err)
	assert.Empty(t, twAssign.Examples)
	require.Len(t, twAssign.RequiredTests, 2)
	assert.Equal(t, []string{"happy_path", "triage_escalates"}, twAssign.RequiredTests[0].ExampleIds)
	assert.Equal(t, []string{"happy_path", "rollback_aborted"}, twAssign.RequiredTests[1].ExampleIds)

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
	sysEval.Decisions = []*genhighbay.StudioDecision{}
	opID := seedStudioRefreshOp(t, cp, "alice@example.com", "op-d1b-empty", "empty-examples", sysEval)

	proposed, err := proposeWithBriefFixture(t, cp, userCtx, "Retire card-level examples into flow examples", &genhighbay.ProposeChangePayload{
		ChangeID:         "studio-retire",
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
			QuestionEdits:      []*genhighbay.AmbiguityEdit{},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{},
			PreservedBehaviors: []string{},
		},
	})
	require.ErrorContains(t, err, `prior example ID "check_01" is omitted`)

	// Explicitly listing check_01 in removed_example_ids succeeds with examples: [].
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(userCtx, &genhighbay.ReviseChangePayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Prompt:          proposed.Prompt,
		RevisionNote:    "Retire legacy card example into flow examples",
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            proposed.Summary,
			QuestionEdits:      []*genhighbay.AmbiguityEdit{},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{"check_01"},
			PreservedBehaviors: []string{},
		},
	}))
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

	_, err := proposeWithBriefFixture(t, cp, userCtx, "Legacy change without examples", &genhighbay.ProposeChangePayload{
		ChangeID: "legacy-empty",
		Analysis: &genhighbay.CP1Analysis{
			Summary:            "Legacy summary.",
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           []*genhighbay.CP1AnalysisExample{},
			PreservedBehaviors: []string{},
		},
	})
	require.ErrorContains(t, err, "at least one example is required")

	proposed, err := proposeWithBriefFixture(t, cp, userCtx, "Legacy change with one example", &genhighbay.ProposeChangePayload{
		ChangeID: "legacy-nonempty",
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
			QuestionEdits:      []*genhighbay.AmbiguityEdit{},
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
		Examples:        []*genhighbay.AcceptanceExample{},
	})
	require.ErrorContains(t, err, "at least one example is required")

	// HTTP boundary: omitted / null examples return 400 (missing_field), while
	// legacy empty examples: [] returns 422 (unprocessable).
	saveBriefFixture(t, cp, "alice@example.com", "http-empty", "Legacy")
	srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{
		"alice": {ID: "alice@example.com"},
	})))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "null examples",
			body:       `{"change_id":"http-null","outcomes_revision":0,"analysis":{"summary":"S","ambiguities":[],"examples":null,"preserved_behaviors":[]}}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "omitted examples",
			body:       `{"change_id":"http-omit","outcomes_revision":0,"analysis":{"summary":"S","ambiguities":[],"preserved_behaviors":[]}}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "legacy empty examples",
			body:       `{"change_id":"http-empty","outcomes_revision":0,"analysis":{"summary":"S","ambiguities":[],"examples":[],"preserved_behaviors":[]}}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := httpCall(t, srv.URL, "alice-guide", http.MethodPost, "/changes/propose", tc.body)
			assert.Equal(t, tc.wantStatus, status, raw)
		})
	}
}

// TestStudioExamplesTransitionsAndValidation verifies Legacy->Studio and
// Studio->Legacy revision transitions, example changes through reviewed
// proposals, blank/duplicate flow ExampleIDs rejection, and zero-service
// Studio agreement rejection.
func TestStudioExamplesTransitionsAndValidation(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	userCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	skepticCtx := asCaller("alice@example.com", CallerSkeptic)
	agreeReviewed := func(changeID, revision string, examples []*genhighbay.AcceptanceExample) *genhighbay.ChangeCard {
		t.Helper()
		outcome, err := cp.GetSkepticAssignment(skepticCtx)
		require.NoError(t, err)
		review, ok := outcome.Work.AsReviewOwed()
		require.True(t, ok)
		require.Equal(t, changeID, review.ChangeID)
		require.Equal(t, revision, review.ReviewedRevision)
		_, err = cp.SubmitDesignReview(skepticCtx, &genhighbay.SubmitDesignReviewPayload{
			ChangeID: changeID, ReviewedRevision: revision, ReviewID: review.ReviewID,
			Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
		})
		require.NoError(t, err)
		agreed, err := cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
			ChangeID: changeID, RequestRevision: revision, Answers: map[string]string{}, Examples: examples,
		})
		require.NoError(t, err)
		return agreed
	}

	// 1. Legacy card transitions to Studio via story_refresh_op_id and retires
	// check_01, then transitions back to a legacy refresh where examples: [] is
	// rejected again until a card-level example is provided.
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	seedLegacyOp := func(opID, tag string) string {
		provenance := fixtureStoryProvenance(t, cp)
		cp.storyRefreshMu.Lock()
		if cp.storyRefreshes == nil {
			cp.storyRefreshes = make(map[storyRefreshKey]*storyRefreshOp)
		}
		cp.storyRefreshes[storyRefreshKey{
			owner:        "alice@example.com",
			workspaceDir: wsDir,
			workspaceDev: wsDev,
			workspaceIno: wsIno,
		}] = &storyRefreshOp{
			id:             opID,
			state:          storyRefreshStateSucceeded,
			evalOutcome:    designeval.OutcomeSucceeded,
			snapshotDigest: "snap-legacy-" + tag,
			files:          map[string]string{"design/design.go": "package design\n", "go.mod": "module example.com/studio\n"},
			architecture:   &savedArchitecture{DesignDigest: strings.Repeat("a", 64)}, madeFrom: provenance,
			systemEval: nil,
		}
		cp.storyRefreshMu.Unlock()
		return opID
	}
	legacyOp := seedLegacyOp("op-trans-legacy-1", "1")
	legacy, err := proposeWithBriefFixture(t, cp, userCtx, "Transition from legacy to Studio and back", &genhighbay.ProposeChangePayload{
		ChangeID:         "transition-card",
		StoryRefreshOpID: &legacyOp,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	require.Len(t, legacy.Examples, 1)

	sysEval := baseStudioSystemEval()
	sysEval.Decisions = []*genhighbay.StudioDecision{}
	sysEval.Stories = []designeval.StorySummary{{
		Name: "Incidents",
		Flows: []designeval.StoryFlow{{
			Key: "auto-triage", Title: "Auto Triage", Complete: true,
			ExampleIDs: []string{"happy_path"},
		}},
	}}
	studioOp := seedStudioRefreshOp(t, cp, "alice@example.com", "op-trans-studio", "trans-studio", sysEval)
	toStudio, err := testchange.OpenedDesignCard(cp.ReviseChange(userCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         legacy.ChangeID,
		RequestRevision:  legacy.RequestRevision,
		Prompt:           legacy.Prompt,
		RevisionNote:     "Adopt 4-layer Studio snapshot and retire legacy card example",
		StoryRefreshOpID: &studioOp,
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            legacy.Summary,
			QuestionEdits:      []*genhighbay.AmbiguityEdit{},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{"check_01"},
			PreservedBehaviors: []string{},
		},
	}))
	require.NoError(t, err)
	assert.Empty(t, toStudio.Examples)

	// Studio -> Legacy refresh re-enforces >= 1 card-level example.
	backToLegacyOp := seedLegacyOp("op-trans-legacy-2", "2")
	_, err = cp.ReviseChange(userCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         toStudio.ChangeID,
		RequestRevision:  toStudio.RequestRevision,
		Prompt:           toStudio.Prompt,
		RevisionNote:     "Drop back to non-Studio without card examples",
		StoryRefreshOpID: &backToLegacyOp,
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            toStudio.Summary,
			QuestionEdits:      []*genhighbay.AmbiguityEdit{},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{},
			PreservedBehaviors: []string{},
		},
	})
	require.ErrorContains(t, err, "at least one example is required")

	// Confirm, propose a Studio revision adding a Flow Example beside the
	// confirmed card, and adopt it with empty card-level examples [].
	confirmed := agreeReviewed(toStudio.ChangeID, toStudio.RequestRevision, toStudio.Examples)
	sysEval2 := baseStudioSystemEval()
	sysEval2.Decisions = []*genhighbay.StudioDecision{}
	sysEval2.Flows[0].Examples = append(sysEval2.Flows[0].Examples, &genhighbay.StudioFlowExample{
		Key:    "escalated_alert",
		Title:  "Escalated alert",
		Input:  "severity=critical",
		Expect: "pages responder",
	})
	sysEval2.Stories = []designeval.StorySummary{{
		Name: "Incidents",
		Flows: []designeval.StoryFlow{{
			Key: "auto-triage", Title: "Auto Triage", Complete: true,
			ExampleIDs: []string{"happy_path", "escalated_alert"},
		}},
	}}
	studioOp2 := seedStudioRefreshOp(t, cp, "alice@example.com", "op-trans-studio-2", "trans-studio-2", sysEval2)
	proposedBeside, err := testchange.OpenedDesignCard(cp.ReviseChange(userCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         confirmed.ChangeID,
		RequestRevision:  confirmed.RequestRevision,
		Prompt:           confirmed.Prompt,
		RevisionNote:     "Add escalated_alert Flow Example beside confirmed Studio card",
		StoryRefreshOpID: &studioOp2,
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            "Refined Studio summary.",
			QuestionEdits:      []*genhighbay.AmbiguityEdit{},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{},
			PreservedBehaviors: []string{},
		},
	}))
	require.NoError(t, err)
	require.NotNil(t, proposedBeside.ProposedRevision)
	adopted := agreeReviewed(confirmed.ChangeID, proposedBeside.ProposedRevision.RequestRevision, proposedBeside.ProposedRevision.Examples)
	assert.Empty(t, adopted.Examples)
	assert.Nil(t, adopted.ProposedRevision)

	// The owner can confirm the saved table again, but editing it at Agreement
	// does not change the proposal or the accepted examples.
	unchangedConfirm, err := cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        adopted.ChangeID,
		RequestRevision: adopted.RequestRevision,
		Answers:         map[string]string{},
		Examples:        []*genhighbay.AcceptanceExample{},
	})
	require.NoError(t, err)
	assert.Empty(t, unchangedConfirm.Examples)

	const extraScenario = "Critical alert opens a response"
	_, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        unchangedConfirm.ChangeID,
		RequestRevision: unchangedConfirm.RequestRevision,
		Answers:         map[string]string{},
		Examples: []*genhighbay.AcceptanceExample{{
			ID:               "extra_check",
			Scenario:         extraScenario,
			InputSummary:     "Critical alert",
			ExpectedOutcome:  "Pages the responder and records the page",
			VerificationKind: "deterministic",
		}},
	})
	require.ErrorContains(t, err, "the submitted examples differ from the saved Studio design")
	unchanged := mustGetChange(t, cp, userCtx, adopted.ChangeID)
	assert.Equal(t, adopted.RequestRevision, unchanged.RequestRevision)
	assert.Equal(t, adopted.Status, unchanged.Status)
	assert.Empty(t, unchanged.Examples)
	assert.Nil(t, unchanged.ProposedRevision)

	// The Architect adds the card example through a revised design, then
	// retires it when the same coverage lives in the finished Flow.
	reviseExamples := func(
		previous *genhighbay.ChangeCard, tag, expect string, analysis *genhighbay.CP1RevisionAnalysis,
	) *genhighbay.ChangeCard {
		t.Helper()
		evaluation := baseStudioSystemEval()
		evaluation.Decisions = []*genhighbay.StudioDecision{}
		evaluation.Flows[0].Examples = append(evaluation.Flows[0].Examples, &genhighbay.StudioFlowExample{
			Key: "escalated_alert", Title: "Escalated alert", Input: "severity=critical", Expect: expect,
		})
		evaluation.Stories = sysEval2.Stories
		op := seedStudioRefreshOp(t, cp, "alice@example.com", "op-trans-"+tag, tag, evaluation)
		revised, err := testchange.OpenedDesignCard(cp.ReviseChange(userCtx, &genhighbay.ReviseChangePayload{
			ChangeID: previous.ChangeID, RequestRevision: previous.RequestRevision, Prompt: previous.Prompt,
			RevisionNote: analysis.Summary, StoryRefreshOpID: &op, Analysis: analysis,
		}))
		require.NoError(t, err)
		require.NotNil(t, revised.ProposedRevision)
		revised = acceptAllObligations(t, cp, userCtx, previous.ChangeID)
		proposal := revised.ProposedRevision
		require.NotNil(t, proposal)
		return agreeReviewed(revised.ChangeID, proposal.RequestRevision, proposal.Examples)
	}
	withAddedExample := reviseExamples(adopted, "add-example", "pages responder and records the page", &genhighbay.CP1RevisionAnalysis{
		Summary: "Record the page sent after a critical alert.",
		Examples: []*genhighbay.CP1RevisionAnalysisExample{{
			Scenario: extraScenario, InputSummary: "Critical alert",
			ExpectedOutcome: "Pages the responder and records the page", VerificationKind: "deterministic",
		}},
		QuestionEdits: []*genhighbay.AmbiguityEdit{}, RemovedExampleIds: []string{},
		PreservedBehaviors: []string{},
	})
	require.Len(t, withAddedExample.Examples, 1)
	assert.Equal(t, extraScenario, withAddedExample.Examples[0].Scenario)
	clearedConfirm := reviseExamples(
		withAddedExample, "clear-example", "pages responder and verifies the recorded page",
		&genhighbay.CP1RevisionAnalysis{
			Summary:  "Check the recorded page in the finished flow.",
			Examples: []*genhighbay.CP1RevisionAnalysisExample{}, QuestionEdits: []*genhighbay.AmbiguityEdit{},
			RemovedExampleIds: []string{withAddedExample.Examples[0].ID}, PreservedBehaviors: []string{},
		},
	)
	assert.Empty(t, clearedConfirm.Examples)

	// 2. Studio card with zero ServiceContracts is blocked at Agreement so
	// StartBuild never falls through to a non-Studio build with empty examples.
	zeroSvcEval := baseStudioSystemEval()
	zeroSvcEval.Decisions = []*genhighbay.StudioDecision{}
	zeroSvcEval.ServiceContracts = nil
	zeroSvcOp := seedStudioRefreshOp(t, cp, "alice@example.com", "op-zero-svc", "zero-svc", zeroSvcEval)
	zeroCard, err := proposeWithBriefFixture(t, cp, userCtx, "Story-only draft before declaring Goa services", &genhighbay.ProposeChangePayload{
		ChangeID:         "zero-svc-studio",
		StoryRefreshOpID: &zeroSvcOp,
		Analysis: &genhighbay.CP1Analysis{
			Summary:            "Frame 1 Story-only draft.",
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           []*genhighbay.CP1AnalysisExample{},
			PreservedBehaviors: []string{},
		},
	})
	require.NoError(t, err)
	_, err = confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        zeroCard.ChangeID,
		RequestRevision: zeroCard.RequestRevision,
		Answers:         map[string]string{},
		Examples:        []*genhighbay.AcceptanceExample{},
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, "at least one Goa service contract")

	// 3. Blank and duplicate flow ExampleIDs are rejected by StoryScenarios and
	// open-build validation.
	for _, tc := range []struct {
		name string
		ids  []string
		want string
	}{
		{name: "blank example ID", ids: []string{"   "}, want: "blank example ID"},
		{name: "duplicate example ID", ids: []string{"happy_path", "happy_path"}, want: "repeats example ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badStories := []designeval.StorySummary{{
				Name:  "Incidents",
				Flows: []designeval.StoryFlow{{Key: "auto-triage", Title: "Auto Triage", Complete: true, ExampleIDs: tc.ids}},
			}}
			_, _, sErr := designeval.StoryScenarios(badStories)
			require.ErrorContains(t, sErr, tc.want)

			badBuild := codecOpenBuild()
			badBuild.Stories = badStories
			require.ErrorContains(t, validateOpenBuild(badBuild), tc.want)
		})
	}
}

// TestValidateStudioOpenBuildSliceInvariants verifies the persisted slice state
// invariants enforced when loading or saving a System Studio buildFile.
func TestValidateStudioOpenBuildSliceInvariants(t *testing.T) {
	commit := strings.Repeat("a", 40)
	tree := strings.Repeat("b", 40)
	baseBuild := func(sl sliceAssignment) buildFile {
		b := codecOpenBuild()
		b.AttemptID = "attempt-1"
		b.Answers = []*genhighbay.ConfirmedAnswer{}
		b.Examples = []*genhighbay.AcceptanceExample{}
		b.PreservedBehaviors = []string{}
		b.BaseGeneration = 0
		b.BaseCommits = map[int]string{0: commit}
		b.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder-1"}}
		b.Slices = []sliceAssignment{sl}
		return b
	}

	for _, tc := range []struct {
		name string
		sl   sliceAssignment
		want string
	}{
		{
			name: "valid_needs_changes",
			sl:   sliceAssignment{ServiceKey: "alpha", State: "needs_changes", WorkerSlot: 0, FindingCount: 1, Findings: []string{"test failed"}},
		},
		{
			name: "needs_changes_without_findings_rejected",
			sl:   sliceAssignment{ServiceKey: "alpha", State: "needs_changes", WorkerSlot: 0, FindingCount: 0},
			want: "needs_changes slice requires assigned worker_slot, empty checked commit, and nonempty findings",
		},
		{
			name: "needs_changes_with_slice_commit_rejected",
			sl:   sliceAssignment{ServiceKey: "alpha", State: "needs_changes", WorkerSlot: 0, SliceCommit: commit, FindingCount: 1, Findings: []string{"err"}},
			want: "needs_changes slice requires assigned worker_slot, empty checked commit, and nonempty findings",
		},
		{
			name: "active_with_findings_rejected",
			sl:   sliceAssignment{ServiceKey: "alpha", State: "active", WorkerSlot: 0, FindingCount: 1, Findings: []string{"stale"}},
			want: "active slice requires assigned worker_slot, empty checked commit, and zero findings",
		},
		{
			name: "checked_with_findings_rejected",
			sl:   sliceAssignment{ServiceKey: "alpha", State: "checked", WorkerSlot: 0, SliceCommit: commit, TreeDigest: tree, ProofDigest: "p", FindingCount: 1, Findings: []string{"stale"}},
			want: "checked slice requires valid slice_commit, tree_digest, proof_digest, and zero findings",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateOpenBuild(baseBuild(tc.sl))
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}
