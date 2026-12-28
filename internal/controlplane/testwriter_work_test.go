// This file tests the test writer's saved work read, report, and notice outcomes.
package controlplane

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestTestWriterWorkWithoutAnAssignmentWaitsForANotice checks that a Tester
// with no work is not instructed to call again.
func TestTestWriterWorkWithoutAnAssignmentWaitsForANotice(t *testing.T) {
	cp := newBuildControlPlane(t, Options{})
	cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
	outcome := testWriterOutcome(t, cp, asCaller("alice@example.com", CallerTestWriter))
	assert.Equal(t, genhighbay.TestWriterWorkKindNoWork, outcome.Work.Kind())
	assert.Equal(t, []genhighbay.TestWriterNextAction{}, outcome.NextActions)
}

// TestTestWriterWorkWaitsForTargetSetup reads a preparing build through
// its bound, then lets a second read receive the assignment once it is ready.
func TestTestWriterWorkWaitsForTargetSetup(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	cp.assignmentWait, cp.assignmentPoll = time.Second, 20*time.Millisecond
	card := buildableChange(t, cp, "chg")
	ready := saveAssignedBuildFixture(t, cp, card)
	preparing := ready
	preparing.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
	cp.mu.Lock()
	err := cp.cards.saveOpenBuild(preparing)
	cp.mu.Unlock()
	require.NoError(t, err)

	writer := asCaller("alice@example.com", CallerTestWriter)
	started := time.Now()
	first := testWriterOutcome(t, cp, writer)
	waiting, ok := first.Work.AsWaiting()
	require.True(t, ok, "waiting for target setup, got %q", first.Work.Kind())
	assert.Equal(t, "target_setup", waiting.Reason)
	assert.Equal(t, []genhighbay.TestWriterNextAction{}, first.NextActions)
	assert.GreaterOrEqual(t, time.Since(started), 900*time.Millisecond)
	assert.False(t, mustOpenBuildFile(t, cp).TestWriter.Read)

	// The ready state must reach this already-open call within its wait.
	cp.assignmentWait = 5 * time.Second
	ctx, cancel := context.WithTimeout(writer, 10*time.Second)
	defer cancel()
	type result struct {
		outcome *genhighbay.TestWriterAssignmentOutcome
		err     error
	}
	resultReady := make(chan result, 1)
	go func() {
		outcome, err := cp.GetTestWriterAssignment(ctx)
		resultReady <- result{outcome, err}
	}()
	select {
	case next := <-resultReady:
		t.Fatalf("the read completed before the target became ready: %+v", next)
	case <-time.After(100 * time.Millisecond):
	}
	cp.mu.Lock()
	err = cp.cards.saveOpenBuild(ready)
	cp.mu.Unlock()
	require.NoError(t, err)
	select {
	case next := <-resultReady:
		require.NoError(t, next.err)
		got, ok := next.outcome.Work.AsAssigned()
		require.True(t, ok, "the setup finished with %q", next.outcome.Work.Kind())
		assert.Equal(t, card.ChangeID, got.Assignment.ChangeID)
		assert.True(t, mustOpenBuildFile(t, cp).TestWriter.Read)
	case <-ctx.Done():
		t.Fatal("the work read did not pick up the ready target")
	}
}

// TestTestWriterWorkWaitsWhileFindingsArePaused checks that the person can
// pause a build with saved findings. Reading a completed verdict remains
// possible while the build is paused.
func TestTestWriterWorkWaitsWhileFindingsArePaused(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	cp.assignmentWait, cp.assignmentPoll = time.Second, 20*time.Millisecond
	card := buildableChange(t, cp, "chg")
	saved := saveAssignedBuildFixture(t, cp, card)
	save := func() {
		cp.mu.Lock()
		err := cp.cards.saveOpenBuild(saved)
		cp.mu.Unlock()
		require.NoError(t, err)
	}
	saved.Paused, saved.ReportNumber = true, 1
	saved.TestWriter = testWriterAssignment{
		State: testsNeedChanges, Findings: []string{"Implement the refund scenario."},
		CheckedAt: time.Now().UTC(),
	}
	save()

	writer := asCaller("alice@example.com", CallerTestWriter)
	started := time.Now()
	outcome := testWriterOutcome(t, cp, writer)
	waiting, ok := outcome.Work.AsWaiting()
	require.True(t, ok, "waiting for the person, got %q", outcome.Work.Kind())
	assert.Equal(t, "owner", waiting.Reason)
	assert.Equal(t, []genhighbay.TestWriterNextAction{}, outcome.NextActions)
	assert.GreaterOrEqual(t, time.Since(started), 900*time.Millisecond)
	assert.False(t, mustOpenBuildFile(t, cp).TestWriter.Read)

	saved.Paused = false
	save()
	material := testWriterMaterial(t, cp, writer)
	assert.Equal(t, saved.TestWriter.Findings, material.Findings)

	// A verdict needs no working copy and remains available during a pause.
	saved.Paused, saved.ReportNumber = true, 2
	saved.TestWriter = testWriterAssignment{
		State: testsAccepted, Commit: strings.Repeat("c", 40), CheckedAt: time.Now().UTC(),
	}
	save()
	outcome = testWriterOutcome(t, cp, writer)
	got, ok := outcome.Work.AsAccepted()
	require.True(t, ok, "the paused build reads as %q", outcome.Work.Kind())
	assert.Equal(t, saved.ReportNumber, got.Report)
	assert.Equal(t, saved.TestWriter.Commit, got.Commit)
}

// TestTestWriterWorkReplacedReportsOnce checks the notice and read for a
// replaced report. The next read gives the Tester its new assignment.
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
	builds.Current.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_workers"}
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

	owed, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	replacementIndex := slices.IndexFunc(owed.Unread, func(notice AssignmentGeneration) bool {
		return notice.Role == "test_writer"
	})
	require.NotEqual(t, -1, replacementIndex, "the Tester is owed notice of the replacement")
	replacementNotice := owed.Unread[replacementIndex]
	assert.False(t, replacementNotice.Owed(), "the replacement is news before checkout material is ready")
	ctx := asCaller("alice@example.com", CallerTestWriter)
	outcome := testWriterOutcome(t, cp, ctx)
	assert.Equal(t, genhighbay.TestWriterWorkKindReplaced, outcome.Work.Kind())
	replaced, ok := outcome.Work.AsReplaced()
	require.True(t, ok)
	assert.Equal(t, card.ChangeID, replaced.ReplacementChangeID)
	assert.Equal(t, card.RequestRevision, replaced.ReplacementRequestRevision)
	assert.Equal(t, []genhighbay.TestWriterNextAction{nextGetTestWriterAssignment}, outcome.NextActions)

	// The replaced notice is read once: the finished cycle now records the
	// read, and a later scan announces only work from the replacement itself.
	cp.mu.RLock()
	after, err := cp.cards.loadProjectBuilds()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.Len(t, after.Finished, 1)
	assert.True(t, after.Finished[0].TestWriterRead)
	afterRead, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.NotContains(t, afterRead.Unread, replacementNotice)
	ready := mustOpenBuildFile(t, cp)
	ready.TargetSetup = buildTargetSetup{State: "ready"}
	cp.mu.Lock()
	err = cp.cards.saveOpenBuild(ready)
	cp.mu.Unlock()
	require.NoError(t, err)
	next := testWriterOutcome(t, cp, ctx)
	assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, next.Work.Kind())
}

// TestReportRefusesIDOutsideScenarioCandidates proves report-time coverage
// validation is scoped to the assignment's per-scenario candidates: a
// statement for a real scenario naming an example outside that scenario's
// candidates is refused as invalid coverage and records nothing, while the
// same statement with an offered example reports and waits for the verdict.
func TestReportRefusesIDOutsideScenarioCandidates(t *testing.T) {
	tests := &standInCopy{check: accepting}
	cp, revision := newReportFixture(t, Options{}, tests)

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
	basis.Stories[0].Flows[0].DecisionKeys = []string{basis.Answers[0].ID}
	basis.Stories[0].Flows[0].ExampleIDs = []string{basis.Examples[0].ID}
	cp.mu.Lock()
	require.NoError(t, cp.cards.saveOpenBuild(basis))
	cp.mu.Unlock()
	readBothAssignments(t, cp)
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
	outcome, err := cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), &genhighbay.ReportTestsFinishedPayload{
		ChangeID: basis.ChangeID, RequestRevision: revision,
		CoverageStatements: []*genhighbay.TestCoverageStatement{statement},
	})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindReported, outcome.Work.Kind())
	reported, ok := outcome.Work.AsReported()
	require.True(t, ok)
	assert.Equal(t, 1, reported.Report)
	assert.Empty(t, outcome.NextActions, "the verdict is delivered through Project channel")
}

// TestTestWriterWorkReadDroppedWaitsOnceRead checks that a drop owes one
// notice even after the assignment was read. Recovery reads still return
// the drop, after waiting for a newer build.
func TestTestWriterWorkReadDroppedWaitsOnceRead(t *testing.T) {
	cp := newBuildControlPlane(t, Options{})
	cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
	card := buildableChange(t, cp, "chg")
	saved := saveAssignedBuildFixture(t, cp, card)
	writer := asCaller("alice@example.com", CallerTestWriter)

	require.Equal(t, genhighbay.TestWriterWorkKindAssigned,
		testWriterOutcome(t, cp, writer).Work.Kind())
	_, err := cp.DropBuild(asCaller("alice@example.com", CallerUser),
		&genhighbay.DropBuildPayload{ChangeID: card.ChangeID, StartedAt: verdictTime(saved.StartedAt)})
	require.NoError(t, err)
	owed, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	unreadForTester := 0
	for _, notice := range owed.Unread {
		if notice.Role == "test_writer" {
			unreadForTester++
		}
	}
	require.Equal(t, 1, unreadForTester)

	// The first dropped read must serve the news at once, not after waiting
	// out its bound. Give that one read a long bound and assert it returns
	// within seconds: a read that wrongly waits fails clearly, and a correct
	// read passes with a wide margin even on a loaded runner. Repeat reads
	// keep the short bound above.
	cp.assignmentWait = 30 * time.Second
	start := time.Now()
	first := testWriterOutcome(t, cp, writer)
	assert.Equal(t, genhighbay.TestWriterWorkKindDropped, first.Work.Kind())
	assert.Less(t, time.Since(start), 5*time.Second, "the first dropped read serves the news at once")
	cp.assignmentWait = 400 * time.Millisecond
	assert.Empty(t, first.NextActions)
	after, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	for _, notice := range after.Unread {
		assert.NotEqual(t, "test_writer", notice.Role, "the Tester read the drop")
	}

	start = time.Now()
	second := testWriterOutcome(t, cp, writer)
	assert.Equal(t, genhighbay.TestWriterWorkKindDropped, second.Work.Kind())
	assert.GreaterOrEqual(t, time.Since(start), 350*time.Millisecond,
		"a dropped cycle already read waits for the next news instead of spinning")

}

// TestTestWriterWorkCouldNotRunWaitsOnceRead proves the same waiting rule
// for a check that could not run: once the verdict has been read, reads
// wait server-side for the next news, and the Tester has no calls to make.
func TestTestWriterWorkCouldNotRunWaitsOnceRead(t *testing.T) {
	cp := newBuildControlPlane(t, Options{})
	cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
	card := buildableChange(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, card)

	saved := mustOpenBuildFile(t, cp)
	saved.ReportNumber = 1
	saved.TestWriter = testWriterAssignment{
		State: testsCouldNotRun, Read: true, OutcomeRead: true,
		Reason: "The check helper could not start.", Step: "Ask the person to fix the check setup.",
		CheckedAt: time.Now().UTC(),
	}
	cp.mu.Lock()
	require.NoError(t, cp.cards.saveOpenBuild(saved))
	cp.mu.Unlock()

	writer := asCaller("alice@example.com", CallerTestWriter)
	start := time.Now()
	outcome := testWriterOutcome(t, cp, writer)
	assert.GreaterOrEqual(t, time.Since(start), 350*time.Millisecond,
		"a could_not_run verdict already read waits for the next news")
	assert.Equal(t, genhighbay.TestWriterWorkKindCouldNotRun, outcome.Work.Kind())
	assert.Empty(t, outcome.NextActions)
}

// TestTestWriterWorkWaitsWhenTesterCheckHoldsCopy verifies that assignment
// states wait with the owning reason whenever a Tester check holds the copy,
// while a reported cycle stays reported during an active held check.
func TestTestWriterWorkWaitsWhenTesterCheckHoldsCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, twState, mode, wantReason string
		wantKind                        genhighbay.TestWriterWorkKind
	}{
		{"assigned held lock", testsAssigned, "held", stepTesterCheckFinishing, genhighbay.TestWriterWorkKindWaiting},
		{"assigned confirmed cleanup", testsAssigned, "confirmed", stepConfirmTesterCheckAgain, genhighbay.TestWriterWorkKindWaiting},
		{"reported held lock", testsReported, "held", "", genhighbay.TestWriterWorkKindReported},
		{"reported unconfirmed", testsReported, "unconfirmed", errTesterCheckHeld.Error(), genhighbay.TestWriterWorkKindWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cp := newBuildControlPlane(t, Options{})
			build := numberedTargetFixture(t, cp, buildableChange(t, cp, "chg"), 1)
			build.TargetSetup = buildTargetSetup{State: "ready"}
			prior := build
			prior.ReportNumber = 1
			if tc.twState == testsReported {
				build.ReportNumber = 1
				build.TestWriter = testWriterAssignment{State: testsReported, Read: true}
			}
			snap := cp.testWriterWork(t.Context(), projectBuilds{
				Current: &build, TesterCheck: seedTesterCheckOp(t, cp, prior, tc.mode),
			}, madeFromRecord{}, false)
			assert.Equal(t, tc.wantKind, snap.kind)
			assert.Equal(t, tc.wantReason, snap.waitingReason)
		})
	}
}
