// This file tests the persisted distinction between missing and empty Story evidence.
package verifyrun

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
)

// TestWaitForCompletionObservesDetachedLock checks that restarting the
// observer neither signals an active run nor keeps waiting after shutdown.
func TestWaitForCompletionObservesDetachedLock(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	req := Request{RunID: NewRunID()}
	dir := filepath.Join(root, req.RunID)
	require.NoError(t, os.Mkdir(dir, 0o700))
	owner, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, owner.Close()) })
	require.NoError(t, syscall.Flock(int(owner.Fd()), syscall.LOCK_EX))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, WaitForCompletion(ctx, root, req), context.Canceled)
	require.NoError(t, syscall.Flock(int(owner.Fd()), syscall.LOCK_UN))
	require.NoError(t, WaitForCompletion(t.Context(), root, req))
}

// TestRunPassedRequiresPublicStoryTests covers declared, absent, and private
// scenarios, and distinguishes suites without a recorded Story mapping.
func TestRunPassedRequiresPublicStoryTests(t *testing.T) {
	stories := []designeval.StorySummary{{
		Name: "Orders",
		Flows: []designeval.StoryFlow{
			{Key: "place-order", Complete: true, ExampleIDs: []string{"in_stock"}},
			{Key: "defer-order"},
		},
	}}
	for _, test := range []struct {
		name        string
		source      verify.TestsSource
		storyState  StoryContextState
		declared    []verify.Scenario
		wantMissing bool
	}{
		{"a public match serves the finished flow", verify.TestsWritten, StoryRecorded,
			[]verify.Scenario{{ID: "place_order"}, {ID: "smoke_test"}}, false},
		{"a smoke test cannot replace it", verify.TestsWritten, StoryRecorded,
			[]verify.Scenario{{ID: "smoke_test"}}, true},
		{"a holdout cannot attest to the required public test", verify.TestsWritten, StoryRecorded,
			[]verify.Scenario{{ID: "place_order", Holdout: true}, {ID: "private_case", Holdout: true}}, true},
		{"the configured evaluator owns its scenario set", verify.TestsEvaluator, StoryRecorded,
			[]verify.Scenario{{ID: "another_test"}}, false},
		{"a legacy run with no Story has no mapping", verify.TestsWritten, StoryNotRecorded,
			[]verify.Scenario{{ID: "another_test"}}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := Run{
				Request: Request{
					Plan:         verify.Plan{Tests: test.source},
					StoryContext: StoryContext{State: test.storyState},
				},
				State: State{
					Kind: StateCompleted,
					Report: verify.Report{
						Passed: true,
						Suite:  verify.Suite{Scenarios: test.declared},
					},
				},
			}
			if test.storyState == StoryRecorded {
				run.Request.StoryContext.Stories = stories
			}
			missing, err := run.MissingStoryTests()
			require.NoError(t, err)
			assert.Equal(t, !test.wantMissing, run.Passed())
			if test.wantMissing {
				require.Len(t, missing, 1)
				assert.Equal(t, "place_order", missing[0].Scenario)
				assert.Equal(t, []string{"in_stock"}, missing[0].ExampleIDs)
			} else {
				assert.Empty(t, missing)
			}
			assert.True(t, run.State.Report.Passed)
		})
	}
}

// TestRequestStoryContextPersistence checks the owner boundary, including old
// records, malformed explicit contexts and newly written standalone requests.
func TestRequestStoryContextPersistence(t *testing.T) {
	runID := NewRunID()
	req := Request{RunID: runID, Owner: "cli", AcceptedAt: time.Now().UTC(), Plan: evaluatorPlan}
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"story_context":{"state":"not_recorded"}`)
	var original map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &original))
	for _, tc := range []struct {
		name    string
		context string
		state   StoryContextState
		wantErr string
		// atCheck marks acceptance policy: decoding accepts the shape and
		// check (run by Start) refuses it.
		atCheck bool
	}{
		{name: "missing context", wantErr: "story_context is required"},
		{name: "explicit not recorded", context: `{"state":"not_recorded"}`, state: StoryNotRecorded},
		{name: "recorded empty Story", context: `{"state":"recorded","build_number":1,"build_started_at":"2026-11-01T12:00:00Z","stories":[]}`, state: StoryRecorded},
		{name: "recorded Studio attempt and base_generation", context: `{"state":"recorded","build_number":1,"build_started_at":"2026-11-01T12:00:00Z","target_id":"att-1","base_generation":2,"stories":[]}`, state: StoryRecorded},
		{name: "recorded negative base_generation", context: `{"state":"recorded","build_number":1,"build_started_at":"2026-11-01T12:00:00Z","base_generation":-1}`, wantErr: "non-negative", atCheck: true},
		{name: "missing state", context: `{}`, wantErr: "state is required"},
		{name: "null context", context: `null`, wantErr: "story_context is required"},
		{name: "unknown state", context: `{"state":"guessed"}`, wantErr: "unknown Story context state"},
		{name: "removed field ignored", context: `{"state":"not_recorded","guess":true}`, state: StoryNotRecorded},
		{name: "recorded without binding", context: `{"state":"recorded"}`, wantErr: "requires its build", atCheck: true},
		{name: "unrecorded with evidence", context: `{"state":"not_recorded","build_number":1}`, wantErr: "must not carry", atCheck: true},
		{name: "unrecorded with target_id", context: `{"state":"not_recorded","target_id":"att-1"}`, wantErr: "must not carry", atCheck: true},
		{name: "unrecorded with base_generation", context: `{"state":"not_recorded","base_generation":0}`, wantErr: "must not carry", atCheck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := make(map[string]json.RawMessage, len(original))
			for key, value := range original {
				wire[key] = value
			}
			if tc.context == "" {
				delete(wire, "story_context")
			} else {
				wire["story_context"] = json.RawMessage(tc.context)
			}
			input, err := json.Marshal(wire)
			require.NoError(t, err)
			got, err := decodeRequest(runID, input)
			if tc.atCheck {
				require.NoError(t, err, "reading a saved request checks shape and identity only")
				assert.ErrorContains(t, got.StoryContext.check(), tc.wantErr)
				return
			}
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
				assert.Equal(t, req.RunID, got.RunID)
				assert.Equal(t, req.Owner, got.Owner)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.state, got.StoryContext.State)
			assert.Empty(t, got.StoryContext.Stories)
			assert.Equal(t, "cli", got.Owner)
		})
	}
}

// TestRequestStoryContextStudioAttemptAndFlowExampleCoverage proves that the
// combined 2B-3 + D1-B StoryContext persistence contract preserves TargetID
// and BaseGeneration while validating TestCoverage references against flow-owned
// ExampleIDs when card-level Examples is empty.
func TestRequestStoryContextStudioAttemptAndFlowExampleCoverage(t *testing.T) {
	t.Parallel()

	runID := NewRunID()
	gen := 2
	plan := evaluatorPlan
	plan.Tests = verify.TestsWritten
	req := Request{
		RunID:      runID,
		Owner:      "alice@example.com",
		ChangeID:   "chg-studio-seam",
		AcceptedAt: time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC),
		Plan:       plan,
		StoryContext: StoryContext{
			State:          StoryRecorded,
			BuildNumber:    1,
			BuildStartedAt: time.Date(2026, 11, 20, 11, 0, 0, 0, time.UTC),
			TargetID:       "attempt-seam-1",
			BaseGeneration: &gen,
			Stories: []designeval.StorySummary{{
				Name:   "Incidents",
				Actors: []designeval.StoryActor{{Key: "caller", Title: "Caller"}},
				Flows: []designeval.StoryFlow{{
					Key:        "open-incident",
					Title:      "Open incident",
					Complete:   true,
					ExampleIDs: []string{"ex_open_valid"},
					Steps: []designeval.StoryStep{
						{Key: "start", ActorKey: "caller", Summary: "Caller submits alert", Kind: "start"},
						{Key: "done", ActorKey: "caller", Summary: "Incident created", Kind: "outcome"},
					},
				}},
			}},
			TestCoverage: &TestCoverageSnapshot{
				Report:   1,
				Answers:  []*genhighbay.ConfirmedAnswer{},
				Examples: []*genhighbay.AcceptanceExample{},
				CoverageStatements: []*genhighbay.TestCoverageStatement{{
					Scenario:    "open_incident",
					QuestionIds: []genhighbay.TestCoverageReference{},
					ExampleIds:  []genhighbay.TestCoverageReference{"ex_open_valid"},
					Explanation: "Exercises open-incident flow example",
				}},
			},
		},
	}

	raw, err := json.Marshal(req)
	require.NoError(t, err)
	got, err := decodeRequest(runID, raw)
	require.NoError(t, err)
	assert.Equal(t, StoryRecorded, got.StoryContext.State)
	assert.Equal(t, "attempt-seam-1", got.StoryContext.TargetID)
	require.NotNil(t, got.StoryContext.BaseGeneration)
	assert.Equal(t, 2, *got.StoryContext.BaseGeneration)
	require.NotNil(t, got.StoryContext.TestCoverage)
	assert.Empty(t, got.StoryContext.TestCoverage.Examples)
	require.Len(t, got.StoryContext.TestCoverage.CoverageStatements, 1)
	assert.Equal(t, []genhighbay.TestCoverageReference{"ex_open_valid"}, got.StoryContext.TestCoverage.CoverageStatements[0].ExampleIds)

	// Acceptance rejects a foreign example_id even when TargetID and
	// BaseGeneration are valid; reading the saved record still succeeds.
	req.StoryContext.TestCoverage.CoverageStatements[0].ExampleIds = []genhighbay.TestCoverageReference{"ex_unknown"}
	badRaw, err := json.Marshal(req)
	require.NoError(t, err)
	got, err = decodeRequest(runID, badRaw)
	require.NoError(t, err)
	assert.ErrorContains(t, got.StoryContext.check(), `example "ex_unknown" outside its candidate Example IDs in the assignment`)
}

// TestSavedRunWithOutdatedCoverageRuleStillReads saves a run whose coverage
// statement names an example today's candidate rule rejects, as a run
// accepted under an older rule would look. Reading it back through List and
// LatestByChange returns the run with its result; acceptance (check) still
// refuses the same coverage today.
func TestSavedRunWithOutdatedCoverageRuleStillReads(t *testing.T) {
	root := t.TempDir()
	runID := NewRunID()
	gen := 2
	plan := evaluatorPlan
	plan.Tests = verify.TestsWritten
	req := Request{
		RunID:      runID,
		Owner:      "alice",
		ChangeID:   "chg-1",
		AcceptedAt: time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC),
		Plan:       plan,
		StoryContext: StoryContext{
			State:          StoryRecorded,
			BuildNumber:    1,
			BuildStartedAt: time.Date(2026, 11, 20, 11, 0, 0, 0, time.UTC),
			TargetID:       "attempt-seam-1",
			BaseGeneration: &gen,
			Stories: []designeval.StorySummary{{
				Name:   "Incidents",
				Actors: []designeval.StoryActor{{Key: "caller", Title: "Caller"}},
				Flows: []designeval.StoryFlow{{
					Key:        "open-incident",
					Title:      "Open incident",
					Complete:   true,
					ExampleIDs: []string{"ex_open_valid"},
					Steps: []designeval.StoryStep{
						{Key: "start", ActorKey: "caller", Summary: "Caller submits alert", Kind: "start"},
						{Key: "done", ActorKey: "caller", Summary: "Incident created", Kind: "outcome"},
					},
				}},
			}},
			TestCoverage: &TestCoverageSnapshot{
				Report:   1,
				Answers:  []*genhighbay.ConfirmedAnswer{},
				Examples: []*genhighbay.AcceptanceExample{},
				CoverageStatements: []*genhighbay.TestCoverageStatement{{
					Scenario:    "open_incident",
					QuestionIds: []genhighbay.TestCoverageReference{},
					// ex_unknown was an assignment candidate when this run was
					// accepted; today's flow-scoped candidates reject it.
					ExampleIds:  []genhighbay.TestCoverageReference{"ex_unknown"},
					Explanation: "Exercises open-incident flow example",
				}},
			},
		},
	}
	assert.ErrorContains(t, req.StoryContext.check(), `example "ex_unknown" outside its candidate Example IDs in the assignment`,
		"acceptance still refuses this coverage today")
	dir := filepath.Join(root, runID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, requestFile), raw, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, lockFile), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "result.json"),
		[]byte(`{"kind":"no_report","failure":"execution_failed","stage":"build","summary":"Stopped at build."}`), 0o600))

	runs, damaged, err := List(root, "alice", "chg-1")
	require.NoError(t, err)
	assert.Empty(t, damaged)
	require.Len(t, runs, 1, "the saved run reads with its result")
	assert.Equal(t, runID, runs[0].Request.RunID)
	assert.Equal(t, StateNotCompleted, runs[0].State.Kind)

	latest, damaged, err := LatestByChange(root, "alice")
	require.NoError(t, err)
	assert.Empty(t, damaged)
	require.Len(t, latest, 1)
	assert.Equal(t, runID, latest["chg-1"].Request.RunID)
}
