// This file proves the test writer's one work read tells the whole story
// from its result alone: the waiting instruction follows the client Highbay
// launched the session with, a superseded in-flight cycle reports as
// replaced exactly once, and a coverage statement naming an ID outside its
// scenario's candidates is refused without recording the report.
package controlplane

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestTestWriterWorkWaitingInstructionFollowsTheClient proves the waiting
// instruction on a no-work outcome: sessions Highbay launched with a native
// wake client (codex, claude) finish their turn and are woken by the next
// verdict, while every other session (attached terminal, unknown client)
// reads again.
func TestTestWriterWorkWaitingInstructionFollowsTheClient(t *testing.T) {
	cp := newBuildControlPlane(t, Options{})
	for _, tc := range []struct {
		client string
		want   genhighbay.WaitingInstruction
	}{
		{client: "codex", want: waitingFinishTurn},
		{client: "claude", want: waitingFinishTurn},
		{client: "cursor", want: waitingReadAgain},
		{client: "", want: waitingReadAgain},
	} {
		ctx := WithPrincipal(context.Background(), Principal{
			ID: "alice@example.com", CallerID: string(CallerTestWriter),
			Kind: CallerTestWriter, Client: tc.client,
		})
		outcome := testWriterOutcome(t, cp, ctx)
		assert.Equal(t, genhighbay.TestWriterWorkKindNoWork, outcome.Work.Kind(),
			"client %q", tc.client)
		noWork, ok := outcome.Work.AsNoWork()
		require.True(t, ok, "client %q", tc.client)
		assert.Equal(t, tc.want, noWork.WhileWaiting, "client %q", tc.client)
		assert.Equal(t, []genhighbay.TestWriterNextAction{nextGetTestWriterAssignment},
			outcome.NextActions, "client %q", tc.client)
	}
}

// TestTestWriterWorkReplacedReportsOnce proves the replaced outcome: when a
// cycle with an unread in-flight report is superseded by a newer build, the
// writer's next read reports the replacement (naming the new change and
// revision) instead of the new assignment, and the read after that serves
// the new assignment normally.
func TestTestWriterWorkReplacedReportsOnce(t *testing.T) {
	cp := newBuildControlPlane(t, Options{})
	card := buildableChange(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, card)
	second := saveAssignedBuildFixture(t, cp, card)
	require.Equal(t, 2, second.Number)

	cp.mu.RLock()
	builds, err := cp.cards.loadProjectBuilds()
	cp.mu.RUnlock()
	require.NoError(t, err)
	builds.Finished = []finishedBuild{{
		Number: 1, ChangeID: card.ChangeID, StartedAt: second.StartedAt.Add(-time.Hour),
		TestWriterState: testsReported, TestWriterRevision: card.RequestRevision,
		TestWriterReport: 1, TestWriterRead: false,
		Targets: []buildTarget{{
			ID: strings.Repeat("1", 32), ProjectCommit: strings.Repeat("a", 40),
			DesignCommit: strings.Repeat("b", 40), Cause: buildTargetAgreement,
			Agreements: []buildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}},
		}},
	}}
	cp.mu.Lock()
	require.NoError(t, cp.cards.saveProjectBuilds(builds))
	cp.mu.Unlock()

	ctx := asCaller("alice@example.com", CallerTestWriter)
	outcome := testWriterOutcome(t, cp, ctx)
	assert.Equal(t, genhighbay.TestWriterWorkKindReplaced, outcome.Work.Kind())
	replaced, ok := outcome.Work.AsReplaced()
	require.True(t, ok)
	assert.Equal(t, card.ChangeID, replaced.ReplacementChangeID)
	assert.Equal(t, card.RequestRevision, replaced.ReplacementRequestRevision)
	assert.Equal(t, []genhighbay.TestWriterNextAction{nextGetTestWriterAssignment}, outcome.NextActions)

	// The replaced notice is read once: the finished cycle now records the
	// read, and the next read serves the current build's assignment.
	cp.mu.RLock()
	after, err := cp.cards.loadProjectBuilds()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.Len(t, after.Finished, 1)
	assert.True(t, after.Finished[0].TestWriterRead)
	next := testWriterOutcome(t, cp, ctx)
	assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, next.Work.Kind())
}

// TestReportRefusesIDOutsideScenarioCandidates proves report-time coverage
// validation is scoped to the assignment's per-scenario candidates: a
// statement for a real scenario naming an example outside that scenario's
// candidates is refused as invalid coverage and records nothing, while the
// same statement with a candidate example reports and carries the waiting
// instruction for the reporting client.
func TestReportRefusesIDOutsideScenarioCandidates(t *testing.T) {
	tests := &standInCopy{check: accepting}
	cp, revision := newReportFixture(t, Options{}, tests)
	readBothAssignments(t, cp)

	basis := mustOpenBuildFile(t, cp)
	basis.Stories = refundStory("Refund over the limit")
	basis.Answers = []*genhighbay.ConfirmedAnswer{{
		ID: "answer-1", Question: "Who decides a large refund?", Answer: "A manager",
	}}
	basis.Examples = []*genhighbay.AcceptanceExample{{
		ID: "check_01", Scenario: "Large refund",
		InputSummary:     "A customer asks for a $60 refund.",
		ExpectedOutcome:  "A manager approves the refund.",
		VerificationKind: "deterministic",
	}}
	cp.mu.Lock()
	require.NoError(t, cp.cards.saveOpenBuild(basis))
	cp.mu.Unlock()
	basis = mustOpenBuildFile(t, cp)
	question := genhighbay.TestCoverageReference("answer-1")

	statement := &genhighbay.TestCoverageStatement{
		Scenario:    "refund_over_limit",
		QuestionIds: []genhighbay.TestCoverageReference{question},
		ExampleIds:  []genhighbay.TestCoverageReference{"foreign_example"},
		Explanation: "Names an example outside the scenario's candidates.",
	}
	_, err := cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter),
		&genhighbay.ReportTestsFinishedPayload{
			ChangeID: basis.ChangeID, RequestRevision: revision,
			CoverageStatements: []*genhighbay.TestCoverageStatement{statement},
		})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `names example "foreign_example" outside its candidate Example IDs`)
	assert.Zero(t, mustOpenBuildFile(t, cp).ReportNumber, "a refused report records nothing")

	statement.ExampleIds = []genhighbay.TestCoverageReference{"check_01"}
	nativeCtx := WithPrincipal(context.Background(), Principal{
		ID: "alice@example.com", CallerID: string(CallerTestWriter),
		Kind: CallerTestWriter, Client: "codex",
	})
	outcome, err := cp.ReportTestsFinished(nativeCtx, &genhighbay.ReportTestsFinishedPayload{
		ChangeID: basis.ChangeID, RequestRevision: revision,
		CoverageStatements: []*genhighbay.TestCoverageStatement{statement},
	})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindReported, outcome.Work.Kind())
	reported, ok := outcome.Work.AsReported()
	require.True(t, ok)
	assert.Equal(t, 1, reported.Report)
	assert.Equal(t, waitingFinishTurn, reported.WhileWaiting)
	assert.Equal(t,
		[]genhighbay.TestWriterNextAction{nextGetTestWriterAssignment, nextReportProgress},
		outcome.NextActions)
}
