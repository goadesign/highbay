// This file tests the persisted distinction between missing and empty Story evidence.
package verifyrun

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
)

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
	}{
		{name: "old request without field", state: StoryNotRecorded},
		{name: "explicit not recorded", context: `{"state":"not_recorded"}`, state: StoryNotRecorded},
		{name: "recorded empty Story", context: `{"state":"recorded","build_number":1,"build_started_at":"2026-11-01T12:00:00Z","stories":[]}`, state: StoryRecorded},
		{name: "recorded Studio attempt and base_generation", context: `{"state":"recorded","build_number":1,"build_started_at":"2026-11-01T12:00:00Z","target_id":"att-1","base_generation":2,"stories":[]}`, state: StoryRecorded},
		{name: "recorded negative base_generation", context: `{"state":"recorded","build_number":1,"build_started_at":"2026-11-01T12:00:00Z","base_generation":-1}`, wantErr: "non-negative"},
		{name: "missing state", context: `{}`, wantErr: "state is required"},
		{name: "null context", context: `null`, wantErr: "state is required"},
		{name: "unknown state", context: `{"state":"guessed"}`, wantErr: "unknown Story context state"},
		{name: "removed field ignored", context: `{"state":"not_recorded","guess":true}`, state: StoryNotRecorded},
		{name: "recorded without binding", context: `{"state":"recorded"}`, wantErr: "requires its build"},
		{name: "unrecorded with evidence", context: `{"state":"not_recorded","build_number":1}`, wantErr: "must not carry"},
		{name: "unrecorded with target_id", context: `{"state":"not_recorded","target_id":"att-1"}`, wantErr: "must not carry"},
		{name: "unrecorded with base_generation", context: `{"state":"not_recorded","base_generation":0}`, wantErr: "must not carry"},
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
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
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
			StudioBuild:    true,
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

	// Reject a foreign example_id even when TargetID and BaseGeneration are valid.
	req.StoryContext.TestCoverage.CoverageStatements[0].ExampleIds = []genhighbay.TestCoverageReference{"ex_unknown"}
	badRaw, err := json.Marshal(req)
	require.NoError(t, err)
	_, err = decodeRequest(runID, badRaw)
	assert.ErrorContains(t, err, `example "ex_unknown" outside its candidate Example IDs in the assignment`)
}
