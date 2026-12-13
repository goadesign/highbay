// Coverage persistence uses generated codecs and the recorded agreement only.
package verifyrun

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
)

// TestCoverageSnapshotPersistence distinguishes old absence from recorded
// empty statements, rejects malformed stored references at decode, and
// rejects foreign stored references at acceptance (StoryContext.check).
func TestCoverageSnapshotPersistence(t *testing.T) {
	record := &TestCoverageSnapshot{Report: 2,
		Answers: []*genhighbay.ConfirmedAnswer{{ID: "tax", Question: "Is tax included?", Answer: "No"}},
		Examples: []*genhighbay.AcceptanceExample{{ID: "check_01", Scenario: "Refund at the limit",
			InputSummary: "$50 before tax", ExpectedOutcome: "Refund", VerificationKind: "deterministic"}},
		CoverageStatements: []*genhighbay.TestCoverageStatement{},
	}
	context := StoryContext{State: StoryRecorded, BuildNumber: 1, BuildStartedAt: time.Now().UTC(), TestCoverage: record}
	recordRaw, err := json.Marshal(record)
	require.NoError(t, err)
	raw, err := json.Marshal(context)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"coverage_statements":[]`)
	var loaded StoryContext
	require.NoError(t, json.Unmarshal(raw, &loaded))
	assert.Equal(t, context, loaded)
	for _, tc := range []struct {
		name, raw string
	}{
		{name: "null snapshot", raw: strings.Replace(string(raw), `"test_coverage":`+string(recordRaw), `"test_coverage":null`, 1)},
		{name: "unknown field", raw: strings.Replace(string(raw), `"report":2`, `"report":2,"invented":true`, 1)},
		{name: "null rows", raw: strings.Replace(string(raw), `"coverage_statements":[]`, `"coverage_statements":null`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bad StoryContext
			assert.Error(t, json.Unmarshal([]byte(tc.raw), &bad))
		})
	}
	// A foreign question reference is well-shaped stored evidence: decoding
	// accepts it and acceptance (check) refuses it.
	unknownQuestion := strings.Replace(string(raw), `"coverage_statements":[]`, `"coverage_statements":[{"scenario":"refund","question_ids":["other"],"example_ids":[],"explanation":"Exercises a refund."}]`, 1)
	var badQuestion StoryContext
	require.NoError(t, json.Unmarshal([]byte(unknownQuestion), &badQuestion))
	assert.Error(t, badQuestion.check())
	req := Request{RunID: NewRunID(), Owner: "fixture-user", AcceptedAt: time.Now().UTC(),
		Plan: evaluatorPlan, StoryContext: context}
	requestRaw, err := json.Marshal(req)
	require.NoError(t, err)
	_, err = decodeRequest(req.RunID, requestRaw)
	assert.NoError(t, err, "reading checks shape and identity only; the written-test rule is acceptance policy")
	supervisor, err := Start(t.TempDir(), req, nil, nil, t.TempDir())
	assert.Zero(t, supervisor)
	assert.ErrorContains(t, err, "only written-test runs")
	req.Plan.Tests = verify.TestsWritten
	requestRaw, err = json.Marshal(req)
	require.NoError(t, err)
	_, err = decodeRequest(req.RunID, requestRaw)
	assert.NoError(t, err)

	// Studio StoryContext with empty card Examples validates statement example_ids
	// against each owning Story flow's ExampleIDs, allowing shared local keys
	// across distinct flows while rejecting cross-flow foreign example keys.
	studioStories := []designeval.StorySummary{{
		Name: "Incidents",
		Flows: []designeval.StoryFlow{
			{Key: "flow-a", Title: "Flow A", Complete: true, ExampleIDs: []string{"happy_path", "only_a"}},
			{Key: "flow-b", Title: "Flow B", Complete: true, ExampleIDs: []string{"happy_path", "only_b"}},
		},
	}}
	studioRecord := &TestCoverageSnapshot{
		Report:   1,
		Answers:  []*genhighbay.ConfirmedAnswer{},
		Examples: []*genhighbay.AcceptanceExample{},
		CoverageStatements: []*genhighbay.TestCoverageStatement{
			{
				Scenario:    "flow_a",
				QuestionIds: []genhighbay.TestCoverageReference{},
				ExampleIds:  []genhighbay.TestCoverageReference{"happy_path", "only_a"},
				Explanation: "Covers Flow A examples.",
			},
			{
				Scenario:    "flow_b",
				QuestionIds: []genhighbay.TestCoverageReference{},
				ExampleIds:  []genhighbay.TestCoverageReference{"happy_path", "only_b"},
				Explanation: "Covers Flow B examples.",
			},
		},
	}
	studioCtx := StoryContext{
		State:          StoryRecorded,
		BuildNumber:    2,
		BuildStartedAt: time.Now().UTC(),
		Stories:        studioStories,
		StudioBuild:    true,
		TestCoverage:   studioRecord,
	}
	studioRaw, err := json.Marshal(studioCtx)
	require.NoError(t, err)
	var loadedStudio StoryContext
	require.NoError(t, json.Unmarshal(studioRaw, &loadedStudio))
	assert.Equal(t, studioCtx, loadedStudio)

	// TestCoverageSnapshot itself round-trips symmetrically via MarshalJSON /
	// UnmarshalJSON for Studio snapshots carrying flow-scoped example IDs.
	snapRaw, err := json.Marshal(studioRecord)
	require.NoError(t, err)
	var loadedSnap TestCoverageSnapshot
	require.NoError(t, json.Unmarshal(snapRaw, &loadedSnap))
	assert.Equal(t, *studioRecord, loadedSnap)

	badCrossRecord := *studioRecord
	badCrossRecord.CoverageStatements = []*genhighbay.TestCoverageStatement{{
		Scenario:    "flow_a",
		QuestionIds: []genhighbay.TestCoverageReference{},
		ExampleIds:  []genhighbay.TestCoverageReference{"only_b"},
		Explanation: "Cross-flow example key must fail validation.",
	}}
	badCrossCtx := studioCtx
	badCrossCtx.TestCoverage = &badCrossRecord
	crossFlowRaw, err := json.Marshal(badCrossCtx)
	require.NoError(t, err)
	var badCrossFlow StoryContext
	require.NoError(t, json.Unmarshal(crossFlowRaw, &badCrossFlow), "decoding accepts the well-shaped record")
	assert.ErrorContains(t, badCrossFlow.check(), `example "only_b" outside`)
}
