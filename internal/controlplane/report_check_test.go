// This file tests the report checker that a control plane with a bound team
// runs, with a stand-in for the test writer's working copy: a verdict follows
// each report without another call, a newer report or a stop saves nothing
// for the check in progress, a restarted server cannot verify the folder a
// waiting report came from and asks for a new report, a report waits for the
// last step of a check, a build that could not be read is read again within
// the retry bound, each limit and cause of a check that cannot run, who reads
// the findings' text, and what supervision sees of verdicts.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/testwriter"
)

// standInCopy is a stand-in for the test writer's working copy that the
// report checker opens. Prepare returns nil; each Check and Record call
// is answered by check and record with its call number, starting at 1, and
// Record also keeps its message. Without check, a check waits until its
// context ends, so a report stays reported.
type standInCopy struct {
	mu sync.Mutex
	// check answers Check calls.
	check func(ctx context.Context, call int) (testwriter.Verdict, error)
	// record answers Record calls; nil returns standInCommit.
	record func(ctx context.Context, call int, checkedTip string) (string, error)
	// checks and records count the calls so far.
	checks, records int
	// branches and messages list Record's target branches and commit messages
	// in call order.
	branches, parents, messages []string
}

// standInCommit is the commit the stand-in Record returns by default.
var standInCommit = strings.Repeat("a", 40)

// Project returns a folder no check reads.
func (s *standInCopy) Project() string { return "/nonexistent/stand-in" }

// Prepare returns nil: only an assignment read prepares the copy.
func (s *standInCopy) Prepare(
	context.Context, string, string, []designeval.StorySummary,
) error {
	return nil
}

// Check answers with check, or waits until ctx ends when check is nil.
func (s *standInCopy) Check(
	ctx context.Context, _, _ string, _ []designeval.StorySummary,
) (testwriter.Verdict, error) {
	s.mu.Lock()
	s.checks++
	call := s.checks
	s.mu.Unlock()
	if s.check == nil {
		<-ctx.Done()
		return testwriter.Verdict{}, ctx.Err()
	}
	return s.check(ctx, call)
}

// Record keeps branch, checked tip and message and answers with record, or standInCommit
// when record is nil.
func (s *standInCopy) Record(
	ctx context.Context, _ testwriter.Verdict, branch, checkedTip, message string,
) (string, error) {
	s.mu.Lock()
	s.records++
	call := s.records
	s.branches = append(s.branches, branch)
	s.parents = append(s.parents, checkedTip)
	s.messages = append(s.messages, message)
	s.mu.Unlock()
	if s.record == nil {
		return standInCommit, nil
	}
	return s.record(ctx, call, checkedTip)
}

// checked returns the number of Check calls so far.
func (s *standInCopy) checked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checks
}

// recordCalls returns the number of Record calls so far.
func (s *standInCopy) recordCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records
}

// recorded returns Record's commit messages so far.
func (s *standInCopy) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.messages)
}

// recordedBranches returns Record's target branches so far.
func (s *standInCopy) recordedBranches() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.branches)
}

// recordedParents returns the exact checked tip supplied to every attempt.
func (s *standInCopy) recordedParents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.parents)
}

// accepting is a stand-in check that accepts the copy.
func accepting(context.Context, int) (testwriter.Verdict, error) { return testwriter.Verdict{}, nil }

// TestSubmittedTesterReportWaitsForIgnoredDraft checks a report saved with the
// owner's review of the Tester's copy, the state an earlier Highbay left when
// its check carried the copy onto a newer target and met an ignored draft at
// a path that target tracks. The restarted server holds no folders for the
// waiting report, so Check again saves its could_not_run verdict and keeps
// the review. That verdict gives the Tester no assignment to read, so the
// Tester's next report waits behind the same review. Once the review clears,
// the report's check finds the branch without the newer base and runs
// nothing. The Tester's read of that finding meets the draft again, and after
// the owner clears it the read carries the copy and the next report is
// checked. The test replaces only the compilation and recording operations.
func TestSubmittedTesterReportWaitsForIgnoredDraft(t *testing.T) {
	t.Parallel()
	const shipping = "services/shipping/service.go"
	const ignoredDraft = "private draft\n"
	const otherDraft = "private unrelated work\n"
	const other = "notes.local"
	const owner = "alice@example.com"
	user := asCaller(owner, CallerUser)
	team := &TeamBinding{Owner: owner, Service: &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{Team: "test-team", Roles: []*genhighbay.TeamRoleState{{
			Role: "test_writer", Handle: "tester", Availability: "stopped", Assignment: "nothing_owed",
		}}},
	}}
	opts := Options{WorkspaceDir: t.TempDir(), CardsDir: t.TempDir(), Team: team}
	cp := newBuildControlPlane(t, opts)
	tests := &standInCopy{check: accepting}
	openTests := func(context.Context, string) (buildCopy, error) { return tests, nil }
	cp.buildCopyFactory = openTests
	workspace := cp.currentWorkspaceDir()
	writeWorkspaceFiles(t, workspace, map[string]string{".gitignore": "/" + shipping + "\n/" + other + "\n"})
	commitAllForLayoutTest(t, workspace)
	card := buildableChange(t, cp, "chg")
	saved := numberedTargetFixture(t, cp, card, 1)
	base := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = base, base
	branch := testwriter.TestsRole.Branch(saved.Number)
	copy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.TestsRole, branch, base)
	require.NoError(t, err)
	productionBuildGit(t, workspace, "switch", "-c", "next-base", base)
	writeWorkspaceFiles(t, workspace, map[string]string{shipping: "package shipping\n"})
	productionBuildGit(t, workspace, "add", "-f", "--", shipping)
	productionBuildGit(t, workspace, "commit", "-m", "Add Shipping")
	next := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", saved.Targets[0].ProjectBranch)
	target := saved.Targets[0]
	target.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	target.BaseCommit = next
	saved.Targets = append(saved.Targets, target)
	writeWorkspaceFiles(t, copy.Dir(), map[string]string{shipping: ignoredDraft, other: otherDraft})
	// Save the report as an earlier Highbay admitted it: the Tester read the
	// first target and reported after the agreement changed. Then run the
	// carry that version's check ran, which meets the draft and saves the
	// owner's review while the report waits.
	saved.ReportNumber = 1
	saved.TestWriter = testWriterAssignment{
		State: testsReported, Read: true, CoverageStatements: []*genhighbay.TestCoverageStatement{},
	}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	_, err = carryTesterWork(t.Context(), copy, workspace, saved, cp.copyJournal(saved, testerCopySlot))
	var collision *testwriter.IgnoredAdvanceCollision
	require.ErrorAs(t, err, &collision)
	recorded, err := cp.startTesterAdvanceReview(t.Context(), saved, collision)
	require.NoError(t, err)
	require.True(t, recorded)
	tester := asCaller(owner, CallerTestWriter)
	waitForReview := func(previous genhighbay.WorkingCopyReviewID) genhighbay.WorkingCopyReviewID {
		var reviewID genhighbay.WorkingCopyReviewID
		require.Eventually(t, func() bool {
			state, err := cp.GetWorkspace(user)
			if err != nil || state.OpenBuild == nil || state.OpenBuild.TargetProgress == nil {
				return false
			}
			for _, item := range state.OpenBuild.TargetProgress.WorkerBlockers {
				if review, found := item.Blocker.AsWorkingCopyReview(); found && item.Worker.Handle == "tester" && review.ID != previous {
					reviewID = review.ID
					return true
				}
			}
			return false
		}, 8*time.Second, 20*time.Millisecond)
		return reviewID
	}
	reviewID := waitForReview("")
	assert.Zero(t, tests.checked())
	assertFileContent(t, filepath.Join(copy.Dir(), shipping), ignoredDraft)
	assert.Equal(t, base, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
	before := readBuildFile(t, cp, card.ChangeID)
	assert.NotContains(t, string(before), shipping)
	assert.NotContains(t, string(before), ignoredDraft)
	require.NoError(t, cp.Close())
	cp = newBuildControlPlane(t, opts)
	cp.buildCopyFactory = openTests
	assert.Empty(t, newReportChecker(cp).reported(t.Context()), "startup leaves the held report out of the queue")
	state, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	targetID := genhighbay.BuildTargetID(target.ID)
	assert.Condition(t, func() bool {
		for _, row := range state.Waiting {
			if request, ok := row.Request.AsWorkingCopyReview(); ok && request.TargetID == targetID && request.ReviewID == reviewID {
				return true
			}
		}
		return false
	}, "Needs you contains the Tester's persisted review after restart")
	check := &genhighbay.CheckBuildWorkingCopyPayload{TargetID: targetID, ReviewID: reviewID}
	list := &genhighbay.ListBuildIgnoredCollisionPathsPayload{TargetID: targetID, ReviewID: reviewID}
	_, err = cp.ListBuildIgnoredCollisionPaths(asCaller(owner, CallerTestWriter), list)
	assertRefused(t, err, "forbidden")
	staleTarget := *check
	staleTarget.TargetID = genhighbay.BuildTargetID(saved.Targets[0].ID)
	_, err = cp.CheckBuildWorkingCopy(user, &staleTarget)
	var changed *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &changed)
	assert.Equal(t, targetID, changed.Target.ID)
	_, err = cp.PauseBuild(user, &genhighbay.PauseBuildPayload{TargetID: targetID})
	require.NoError(t, err)
	_, err = cp.CheckBuildWorkingCopy(user, check)
	assertRefused(t, err, "conflict")
	page, err := cp.ListBuildIgnoredCollisionPaths(user, list)
	require.NoError(t, err)
	assert.Equal(t, []string{shipping}, page.Paths)
	_, err = cp.ResumeBuild(user, &genhighbay.ResumeBuildPayload{TargetID: targetID})
	require.NoError(t, err)
	_, err = cp.CheckBuildWorkingCopy(user, check)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, errReportCopyLost.Error())
	stopped := mustOpenBuildFile(t, cp)
	assert.Equal(t, testsCouldNotRun, stopped.TestWriter.State)
	assert.Equal(t, saved.ReportNumber, stopped.ReportNumber)
	assert.Equal(t, stepUnverifiedReportCopy, stopped.TestWriter.Step)
	require.NotNil(t, stopped.TesterCopyReview)
	assert.Equal(t, reviewID, stopped.TesterCopyReview.Evidence.ID, "the review stays")
	assert.Zero(t, tests.checked())
	assert.Equal(t, base, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
	assertFileContent(t, filepath.Join(copy.Dir(), shipping), ignoredDraft)
	// The stopped check gives the Tester no assignment to read, so the Tester
	// reports again from the same copy, and the report waits behind the same
	// review.
	report, ok := reportTests(t, cp, card.RequestRevision).Work.AsReported()
	require.True(t, ok)
	before = readBuildFile(t, cp, card.ChangeID)
	cp.workingCopyTurn <- struct{}{}
	_, err = cp.CheckBuildWorkingCopy(user, check)
	<-cp.workingCopyTurn
	assertRefused(t, err, "conflict")
	lock := productionBuildGit(t, copy.Dir(), "rev-parse", "--path-format=absolute", "--git-path", "index.lock")
	require.NoError(t, os.WriteFile(lock, nil, 0o600))
	_, err = cp.CheckBuildWorkingCopy(user, check)
	assertRefused(t, err, "conflict")
	assert.Equal(t, before, readBuildFile(t, cp, card.ChangeID))
	assert.Zero(t, tests.checked())
	require.NoError(t, os.Rename(lock, filepath.Join(t.TempDir(), "index.lock")))
	// A Tester's copy moved away is named by the Tester's own folder, and the
	// refusal saves nothing.
	away := filepath.Join(t.TempDir(), "tests-copy")
	require.NoError(t, os.Rename(copy.Dir(), away))
	_, err = cp.CheckBuildWorkingCopy(user, check)
	assertRefused(t, err, "unavailable")
	assert.EqualError(t, err, "Highbay can't find the Tester's working copy at .highbay-tests in the project. "+
		"If you moved that folder, return it there, then select Check again.")
	assert.Equal(t, before, readBuildFile(t, cp, card.ChangeID))
	require.NoError(t, os.Rename(away, copy.Dir()))

	// Simulate Git discarding an unreferenced replay commit. This stale
	// evidence cannot clear the still-present draft. Check again hands the
	// report to its check, which finds the branch without the newer base and
	// runs nothing. The Tester's read of that finding meets the draft again
	// and records a new review before writing anything.
	cp.mu.RLock()
	builds, err := cp.cards.loadProjectBuilds()
	cp.mu.RUnlock()
	require.NoError(t, err)
	builds.Current.TesterCopyReview.Advance.Result = strings.Repeat("f", 40)
	saveProjectTargetFixture(t, cp, builds)
	_, err = cp.ListBuildIgnoredCollisionPaths(user, list)
	assertRefused(t, err, "conflict")
	_, err = cp.CheckBuildWorkingCopy(user, check)
	assertRefused(t, err, "conflict")
	waitForNamedTests(t, cp, card.ChangeID, genhighbay.WrittenTestProgressKindNeedsChanges)
	moved := mustOpenBuildFile(t, cp)
	assert.Equal(t, report.Report, moved.ReportNumber)
	if assert.Len(t, moved.TestWriter.Findings, 1) {
		assert.Contains(t, moved.TestWriter.Findings[0],
			"does not include this build's current base "+next+", so Highbay did not check your tests.")
	}
	// The read of that finding meets the draft, saves a new review, and
	// answers with the owner's review as the reason to wait.
	held, err := getTestWriterOutcome(cp, tester)
	require.NoError(t, err)
	waiting, ok := held.Work.AsWaiting()
	if assert.True(t, ok, "the read waits for the owner's review") {
		assert.Equal(t, testerCopyReviewWait, waiting.Reason)
	}
	check.ReviewID = waitForReview(reviewID)
	list.ReviewID = check.ReviewID
	assert.Zero(t, tests.checked())
	assert.Equal(t, base, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
	assertFileContent(t, filepath.Join(copy.Dir(), shipping), ignoredDraft)

	backup := filepath.Join(t.TempDir(), "shipping.go")
	require.NoError(t, os.Rename(filepath.Join(copy.Dir(), shipping), backup))
	_, err = cp.CheckBuildWorkingCopy(user, check)
	require.NoError(t, err)
	// The cleared review makes the assignment unread. The read carries the
	// copy onto the newer target, and the next report is checked there.
	_, err = getTestWriterMaterial(cp, tester)
	require.NoError(t, err)
	assert.Equal(t, next, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
	assertFileContent(t, filepath.Join(copy.Dir(), other), otherDraft)
	report, ok = reportTests(t, cp, card.RequestRevision).Work.AsReported()
	require.True(t, ok)
	accepted := waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
	assert.Equal(t, report.Report, accepted.TestWriter.Report)
	assert.Equal(t, 1, tests.checked())
	assert.Equal(t, 1, tests.recordCalls())
	assert.Equal(t, next, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
	assertFileContent(t, backup, ignoredDraft)
	assertFileContent(t, filepath.Join(copy.Dir(), other), otherDraft)
	_, err = cp.ListBuildIgnoredCollisionPaths(user, list)
	assertRefused(t, err, "not_found")
	_, err = cp.CheckBuildWorkingCopy(user, check)
	require.NoError(t, err)
	require.NoError(t, cp.Close())
	assert.Equal(t, 1, tests.checked(), "a repeat check cannot run the accepted report again")
}

// TestTesterCopyReviewEndsWithItsTarget checks that a saved hold cannot be
// acted on after its target is replaced or its build is dropped.
func TestTesterCopyReviewEndsWithItsTarget(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	user := asCaller("alice@example.com", CallerUser)
	card := buildableChange(t, cp, "chg")
	saved := numberedTargetFixture(t, cp, card, 1)
	var check genhighbay.CheckBuildWorkingCopyPayload
	openReview := func() {
		saved.TestWriter.State, saved.ReportNumber = testsReported, 1
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
		collision := &testwriter.IgnoredAdvanceCollision{
			Head: saved.Base, Result: saved.DesignCommit, Folder: testwriter.WorkingCopyFolder{Inode: 1}, PathCount: 1,
		}
		opened, err := cp.startTesterAdvanceReview(t.Context(), saved, collision)
		require.NoError(t, err)
		require.True(t, opened)
		cp.mu.RLock()
		build, found, err := cp.cards.loadOpenBuild()
		cp.mu.RUnlock()
		require.NoError(t, err)
		require.True(t, found)
		check = genhighbay.CheckBuildWorkingCopyPayload{
			TargetID: genhighbay.BuildTargetID(build.TesterCopyReview.TargetID), ReviewID: build.TesterCopyReview.Evidence.ID,
		}
		saved = build
	}
	openReview()
	next := saved.Targets[0]
	var err error
	next.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	saved.Targets = append(saved.Targets, next)
	saved.TestWriter, saved.ReportNumber = testWriterAssignment{State: testsAssigned}, 0
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	_, err = cp.CheckBuildWorkingCopy(user, &check)
	var changed *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &changed)
	require.NotNil(t, changed.Target)
	assert.Equal(t, next.ID, string(changed.Target.ID))
	assert.NotContains(t, string(readBuildFile(t, cp, card.ChangeID)), string(check.ReviewID))
	assert.Empty(t, newReportChecker(cp).reported(t.Context()))

	openReview()
	_, err = cp.DropBuild(user, &genhighbay.DropBuildPayload{
		ChangeID: card.ChangeID, StartedAt: saved.StartedAt.Format(time.RFC3339Nano),
	})
	require.NoError(t, err)
	_, err = cp.CheckBuildWorkingCopy(user, &check)
	require.ErrorAs(t, err, &changed)
	assert.Nil(t, changed.Target)
	assert.Empty(t, newReportChecker(cp).reported(t.Context()))
}

// TestAReportIsJudgedWithoutAnotherCall runs the checker and reports twice. A
// report returns reported with its number at once, while the check it wakes
// is still running. Each verdict becomes unread for the Tester. An acceptance
// records the tests once and carries the commit and the fixed sentence.
func TestAReportIsJudgedWithoutAnotherCall(t *testing.T) {
	t.Parallel()
	checking, release := make(chan int, 2), make(chan struct{})
	tests := &standInCopy{check: func(_ context.Context, call int) (testwriter.Verdict, error) {
		checking <- call
		<-release
		if call == 1 {
			return needsChanges("RefundOverLimit is not implemented"), nil
		}
		return testwriter.Verdict{}, nil
	}}
	cp, revision := newReportFixture(t, Options{}, tests)
	readBothAssignments(t, cp)

	first := reportTests(t, cp, revision)
	assert.Equal(t, genhighbay.TestWriterWorkKindReported, first.Work.Kind(), "a report returns at once with its reported outcome")
	firstReported, _ := first.Work.AsReported()
	assert.Equal(t, 1, firstReported.Report)
	assert.Equal(t, 1, receive(t, checking), "the report woke the check, which is still running")
	close(release)
	build := waitForTests(t, cp, genhighbay.WrittenTestProgressKindNeedsChanges)
	needs, _ := build.TestWriter.Tests.AsNeedsChanges()
	assert.Equal(t, 1, needs.FindingCount)
	assert.False(t, build.TestWriter.Read, "a verdict marks the test writer's assignment unread")
	assert.True(t, build.Builder.Read, "findings leave the builder's assignment read")
	assignment, err := getTestWriterMaterial(cp, asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	assert.Equal(t, []string{"RefundOverLimit is not implemented"}, assignment.Findings)

	second := reportTests(t, cp, revision)
	secondReported, _ := second.Work.AsReported()
	assert.Equal(t, 2, secondReported.Report)
	assert.Equal(t, 2, receive(t, checking))
	build = waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
	accepted, _ := build.TestWriter.Tests.AsAccepted()
	assert.Equal(t, standInCommit, accepted.Commit)
	assert.Equal(t, testsNotJudged, accepted.NotJudged)
	assert.False(t, build.TestWriter.Read)
	assert.True(t, build.Builder.Read, "the Builder has already read its slice")
	assert.Equal(t, []string{"Add the tests Highbay accepted for change chg, report 2"}, tests.recorded())
	assert.Equal(t, []string{testwriter.TestsRole.Branch(1)}, tests.recordedBranches())
}

// TestASecondReportDuringACheckIsJudgedAfterIt reports again while the first
// report's check runs. If its commands stopped, the second report is judged.
// An unconfirmed stop holds both reports until confirmation. The Tester then
// reads the reissued assignment before submitting a fresh report.
func TestASecondReportDuringACheckIsJudgedAfterIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		accept     bool
		firstError error
	}{
		{name: "findings"},
		{name: "accepted", accept: true},
		{name: "first check has an unconfirmed stop", firstError: &procgroup.StopError{
			PGID: 4242, Err: errors.New("process group 4242 remains"),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checking, release := make(chan int, 2), make(chan struct{}, 2)
			defer close(release)
			tests := &standInCopy{check: func(_ context.Context, call int) (testwriter.Verdict, error) {
				checking <- call
				<-release
				if call == 1 && tc.firstError != nil {
					return testwriter.Verdict{}, tc.firstError
				}
				if tc.accept {
					return testwriter.Verdict{DeclaredScenarios: []string{"refund_over_limit"}}, nil
				}
				return needsChanges(fmt.Sprintf("finding of check %d", call)), nil
			}, record: func(_ context.Context, call int, _ string) (string, error) {
				// Each record moves the tests branch to a commit of its own.
				return strings.Repeat(fmt.Sprint(call), 40), nil
			}}
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
			cp, revision := newReportFixture(t, Options{TracerProvider: provider}, tests)

			basis := mustOpenBuildFile(t, cp)
			basis.Stories = refundStory("Refund over the limit")
			basis.Stories[0].Flows[0].ExampleIDs = []string{basis.Examples[0].ID}
			cp.mu.Lock()
			require.NoError(t, cp.cards.saveOpenBuild(basis))
			cp.mu.Unlock()
			readBothAssignments(t, cp)
			basis = mustOpenBuildFile(t, cp)
			report := func(explanation string) {
				_, err := cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), &genhighbay.ReportTestsFinishedPayload{
					ChangeID: "chg", RequestRevision: revision,
					CoverageStatements: []*genhighbay.TestCoverageStatement{{Scenario: "refund_over_limit",
						QuestionIds: []genhighbay.TestCoverageReference{},
						ExampleIds:  []genhighbay.TestCoverageReference{genhighbay.TestCoverageReference(basis.Examples[0].ID)},
						Explanation: explanation}},
				})
				require.NoError(t, err)
			}
			// A report waits with the copy it was made in.
			firstPin := reportWhileCopyTurnIsHeld(t, cp, func() {
				report("Statement from report one")
			})
			require.NotNil(t, firstPin)
			require.Equal(t, 1, receive(t, checking))
			stopped, _, err := cp.StopWhileIdle(t.Context(), func(WorkGeneration) bool { return true })
			require.NoError(t, err)
			assert.False(t, stopped, "an accepted report keeps the project server running while its checks execute")
			report("Statement from report two")
			secondPin := waitingReportPin(cp)
			assert.NoError(t, firstPin.Check(), "a later report must not close a copy a check is using")
			require.NotNil(t, secondPin)
			assert.NotSame(t, firstPin, secondPin)
			release <- struct{}{}
			owner := asCaller("alice@example.com", CallerUser)
			wantReport := 2
			wantStatement := "Statement from report two"
			if tc.firstError != nil {
				waitForTesterJudgments(t, exporter, 2)
				spans := exporter.GetSpans()
				first := slices.IndexFunc(spans, func(span tracetest.SpanStub) bool {
					return span.Name == "highbay.controlplane.check_reported_tests"
				})
				require.NotEqual(t, -1, first)
				span := spans[first]
				assert.Equal(t, codes.Error, span.Status.Code)
				assert.Contains(t, fmt.Sprint(span.Events), tc.firstError.Error())
				assert.Contains(t, fmt.Sprint(span.Events), replacedEvent)
				require.Equal(t, 1, tests.checked(), "the queued report cannot reuse the held copy")
				workspace, err := cp.GetWorkspace(owner)
				require.NoError(t, err)
				require.NotNil(t, workspace.TesterCheckRecovery)
				require.Equal(t, 1, workspace.TesterCheckRecovery.ReportNumber)
				require.NoError(t, cp.ConfirmCheckStopped(owner, &genhighbay.ConfirmCheckStoppedPayload{
					OpID: workspace.TesterCheckRecovery.OpID,
				}))
				blocked := waitForTests(t, cp, genhighbay.WrittenTestProgressKindCouldNotRun)
				require.Equal(t, 2, blocked.TestWriter.Report)
				// Confirming the stop saved the queued report's settled state,
				// and that save released the report's copy in this goroutine.
				assert.Error(t, secondPin.Check(), "the settled queued report releases its copy")
				assignment, err := getTestWriterMaterial(cp, asCaller("alice@example.com", CallerTestWriter))
				require.NoError(t, err)
				assert.Equal(t, 2, assignment.Progress.Report)
				wantReport = 3
				wantStatement = "Statement from report three"
				report(wantStatement)
			}
			require.Equal(t, 2, receive(t, checking), "the next permitted report is checked")
			assert.Error(t, firstPin.Check(), "the superseded check closed its own copy")
			if tc.firstError == nil {
				assert.NoError(t, secondPin.Check(), "the second check still holds its copy")
			}
			build := mustStartedBuild(t, cp, owner, "chg")
			assert.Equal(t, genhighbay.WrittenTestProgressKindReported, build.TestWriter.Tests.Kind(), "the latest report awaits its verdict")
			assert.Equal(t, wantReport, build.TestWriter.Report)
			assert.Empty(t, tests.recorded(), "nothing was recorded for the first report")
			assert.Empty(t, build.CoverageStatements, "pending statements are not accepted coverage")
			release <- struct{}{}
			if tc.accept {
				build = waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
				// A judgment's span ends after it returns or releases the
				// report's copy, so once the second judgment is exported the
				// accepted report's copy is released.
				waitForTesterJudgments(t, exporter, 2)
				assert.Error(t, secondPin.Check(), "a judged report releases its copy")
				assert.Equal(t, 2, build.TestWriter.Report)
				assert.Equal(t, []string{"Add the tests Highbay accepted for change chg, report 2"}, tests.recorded(),
					"only the second report's tests are recorded")
				accepted, _ := build.TestWriter.Tests.AsAccepted()
				assert.Equal(t, strings.Repeat("1", 40), accepted.Commit,
					"the tests branch is where the one record, for report 2, put it")
				require.Len(t, build.CoverageStatements, 1)
				assert.Equal(t, "Statement from report two", build.CoverageStatements[0].Explanation)
				return
			}
			waitForTests(t, cp, genhighbay.WrittenTestProgressKindNeedsChanges)
			findings, err := cp.GetTestFindings(asCaller("alice@example.com", CallerUser), &genhighbay.GetTestFindingsPayload{ChangeID: "chg"})
			require.NoError(t, err)
			assert.Equal(t, wantReport, findings.Report)
			assert.Equal(t, []string{"finding of check 2"}, findings.Findings)
			assignment, err := getTestWriterMaterial(cp, asCaller("alice@example.com", CallerTestWriter))
			require.NoError(t, err)
			require.Len(t, assignment.CoverageStatements, 1)
			assert.Equal(t, wantStatement, assignment.CoverageStatements[0].Explanation)
		})
	}
}

// TestAReportDuringRecordWaitsAndKeepsItsNumber reports while an accepted
// check records its commit: the report waits until the verdict is saved,
// then counts as report 2, which is judged next.
func TestAReportDuringRecordWaitsAndKeepsItsNumber(t *testing.T) {
	t.Parallel()
	recording, release := make(chan int, 2), make(chan struct{})
	tests := &standInCopy{check: accepting, record: func(_ context.Context, call int, _ string) (string, error) {
		recording <- call
		if call == 1 {
			<-release
		}
		return standInCommit, nil
	}}
	cp, revision := newReportFixture(t, Options{}, tests)
	readBothAssignments(t, cp)

	reportTests(t, cp, revision)
	require.Equal(t, 1, receive(t, recording))
	reported := make(chan *genhighbay.TestWriterAssignmentOutcome, 1)
	go func() {
		item, err := cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), &genhighbay.ReportTestsFinishedPayload{
			ChangeID: "chg", RequestRevision: revision, CoverageStatements: []*genhighbay.TestCoverageStatement{}})
		assert.NoError(t, err)
		reported <- item
	}()
	select {
	case <-reported:
		t.Fatal("a report returned while the check recorded its commit")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	second := receive(t, reported)
	secondReported, ok := second.Work.AsReported()
	require.True(t, ok, "the waiting report returns its reported outcome, got %q", second.Work.Kind())
	assert.Equal(t, 2, secondReported.Report, "the waiting report keeps its number")
	require.Equal(t, 2, receive(t, recording), "report 2 is judged next")
	build := waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
	assert.Equal(t, 2, build.TestWriter.Report)
	assert.Equal(t, []string{
		"Add the tests Highbay accepted for change chg, report 1",
		"Add the tests Highbay accepted for change chg, report 2",
	}, tests.recorded())
}

// TestAVerdictThatCannotBeSavedIsJudgedAgain makes the save of a verdict
// fail once, by putting a folder where the card store writes its staging
// file. Only the retry timer wakes the checker again. Storage is restored
// before the retry saves a new operation for the same report.
func TestAVerdictThatCannotBeSavedIsJudgedAgain(t *testing.T) {
	t.Parallel()
	const judgmentSpan = "highbay.controlplane.check_reported_tests"
	hold := &spanHold{name: judgmentSpan, started: make(chan struct{}), release: make(chan struct{})}
	defer hold.releaseOnce()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(hold), sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	checking, release := make(chan int, 2), make(chan struct{}, 2)
	defer close(release)
	tests := &standInCopy{check: func(_ context.Context, call int) (testwriter.Verdict, error) {
		checking <- call
		<-release
		return testwriter.Verdict{}, nil
	}}
	cp, revision := newReportFixture(t, Options{TracerProvider: provider}, tests)
	readBothAssignments(t, cp)
	cp.reports.retry = 200 * time.Millisecond
	reportTests(t, cp, revision)
	require.Equal(t, 1, receive(t, checking))
	staging := filepath.Join(cp.cards.dir, openBuildStagingFile)
	require.NoError(t, os.Mkdir(staging, 0o700))
	hold.armed.Store(true)
	release <- struct{}{}
	receive(t, hold.started)
	require.Equal(t, 1, tests.checked(), "the retry has reached the point before saving admission")
	first, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	require.NotNil(t, first.TesterCheck)
	assert.Equal(t, genhighbay.WrittenTestProgressKindReported, mustStartedBuild(t, cp, asCaller("alice@example.com", CallerUser), "chg").TestWriter.Tests.Kind(),
		"the first verdict was not saved")
	require.NoError(t, os.Remove(staging))
	hold.releaseOnce()
	require.Equal(t, 2, receive(t, checking), "the checker judges the build again by itself")
	second, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	require.NotNil(t, second.TesterCheck)
	assert.Equal(t, first.TesterCheck.Report, second.TesterCheck.Report)
	assert.NotEqual(t, first.TesterCheck.ID, second.TesterCheck.ID)
	release <- struct{}{}
	build := waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
	assert.Equal(t, 1, build.TestWriter.Report, "no other report was needed")

	waitForTesterJudgments(t, exporter, 2)
	judgments := slices.DeleteFunc(exporter.GetSpans(), func(span tracetest.SpanStub) bool {
		return span.Name != judgmentSpan
	})
	require.Len(t, judgments, 2)
	assert.Equal(t, codes.Error, judgments[0].Status.Code)
	assert.Equal(t, "save verdict", judgments[0].Status.Description)
	assert.NotEqual(t, codes.Error, judgments[1].Status.Code)
}

// TestRetriesAfterAFailedSaveAreBounded breaks storage after a check starts.
// Its verdict cannot save, and the checker retries saving admission at most
// maxRetriesAfterFailure times without running another check. Each failure
// is visible in the trace and the build stays reported.
// Once saving works again, the next report is judged and its verdict saved.
func TestRetriesAfterAFailedSaveAreBounded(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	// Break saving after the first check has durably claimed its operation.
	checking := make(chan int, 1)
	broken := make(chan struct{}, 1)
	defer close(broken)
	tests := &standInCopy{check: func(_ context.Context, call int) (testwriter.Verdict, error) {
		if call == 1 {
			checking <- call
			<-broken
		}
		return testwriter.Verdict{}, nil
	}}
	cp, revision := newReportFixture(t, Options{TracerProvider: provider}, tests)
	readBothAssignments(t, cp)
	cp.reports.retry = 50 * time.Millisecond
	firstPin := reportWhileCopyTurnIsHeld(t, cp, func() { reportTests(t, cp, revision) })
	require.NotNil(t, firstPin)
	require.Equal(t, 1, receive(t, checking))
	staging := filepath.Join(cp.cards.dir, openBuildStagingFile)
	require.NoError(t, os.Mkdir(staging, 0o700))
	broken <- struct{}{}

	judgments := 1 + maxRetriesAfterFailure
	waitForTesterJudgments(t, exporter, judgments)
	time.Sleep(10 * cp.reports.retry)
	assert.Equal(t, 1, tests.checked(), "no check can start without saving its own operation")
	assert.Equal(t, genhighbay.WrittenTestProgressKindReported, mustStartedBuild(t, cp, asCaller("alice@example.com", CallerUser), "chg").TestWriter.Tests.Kind())
	var failures []string
	for _, span := range exporter.GetSpans() {
		if span.Name == "highbay.controlplane.check_reported_tests" {
			assert.Equal(t, codes.Error, span.Status.Code)
			failures = append(failures, span.Status.Description)
		}
	}
	require.Len(t, failures, judgments)
	assert.Equal(t, "save verdict", failures[0])
	for _, failure := range failures[1:] {
		assert.Equal(t, "save tester check admission", failure)
	}
	_, err := cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), &genhighbay.ReportTestsFinishedPayload{
		ChangeID: "chg", RequestRevision: revision, CoverageStatements: []*genhighbay.TestCoverageStatement{},
	})
	require.Error(t, err)
	assert.Equal(t, 1, mustOpenBuildFile(t, cp).ReportNumber)
	assert.NoError(t, firstPin.Check(), "a failed submission does not release the saved report's copy")

	require.NoError(t, os.Remove(staging))
	second := reportTests(t, cp, revision)
	assert.Error(t, firstPin.Check(), "a new saved report releases the waiting copy")
	secondReported, _ := second.Work.AsReported()
	build := waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
	assert.Equal(t, secondReported.Report, build.TestWriter.Report)
	assert.Equal(t, 2, tests.checked())
}

// TestAReportedBuildThatCouldNotBeReadIsJudgedOnceItCanBe makes the checker
// fail to read a reported build, as a passing storage failure does, in each
// place it reads one: the scan a server start or a wake begins with, and the
// read a judgment begins with. Nothing reports again. The checker reads again
// by itself, and once the build can be read it is judged and its verdict
// saved. The scan's build stands for one an earlier server run left
// reported, so no copy is held for it and its verdict is could_not_run.
func TestAReportedBuildThatCouldNotBeReadIsJudgedOnceItCanBe(t *testing.T) {
	t.Parallel()
	for _, place := range []string{"the scan", "the judgment's read"} {
		t.Run(place, func(t *testing.T) {
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
			tests := &standInCopy{check: accepting}
			cp, revision := newReportFixture(t, Options{TracerProvider: provider}, tests)
			readBothAssignments(t, cp)
			// The build is made readable again well within the retries: three
			// of them, half a second apart.
			cp.reports.retry = 500 * time.Millisecond
			file := filepath.Join(cp.cards.dir, openBuildRecordFile)
			var reported []byte
			if place == "the scan" {
				// The build is saved as reported with no wake, as a server
				// that stopped during its check left it; the wake stands for
				// the next server's start, which scans the same way.
				editBuildFile(t, cp, "chg", savedTestWriter(map[string]any{"state": testsReported}))
				reported = readBuildFile(t, cp, "chg")
				require.NoError(t, os.WriteFile(file, []byte("{"), 0o600))
				cp.reportWake <- struct{}{}
			} else {
				// The judgment waits for the working-copy turn after its scan
				// read the build; the build is unreadable when it gets the turn.
				cp.workingCopyTurn <- struct{}{}
				reportTests(t, cp, revision)
				reported = readBuildFile(t, cp, "chg")
				require.NoError(t, os.WriteFile(file, []byte("{"), 0o600))
				<-cp.workingCopyTurn
			}
			failed := waitForSpan(t, exporter, "highbay.controlplane.read_reported_tests")
			assert.Equal(t, codes.Error, failed.Status.Code, "the failed read is an error on its span")
			assert.Zero(t, tests.checked(), "an unreadable build is not judged")

			require.NoError(t, os.WriteFile(file, reported, 0o600))
			if place == "the scan" {
				// No report call in this server's run holds the report's copy.
				build := waitForTests(t, cp, genhighbay.WrittenTestProgressKindCouldNotRun)
				verdict, ok := build.TestWriter.Tests.AsCouldNotRun()
				require.True(t, ok)
				assert.Equal(t, errReportCopyLost.Error()+".", verdict.Reason)
				assert.Zero(t, tests.checked())
				return
			}
			build := waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
			assert.Equal(t, 1, build.TestWriter.Report, "no other report was needed")
		})
	}
}

// TestRetriesAfterAFailedReadAreBounded leaves a reported build unreadable.
// The checker reads again by itself only maxRetriesAfterFailure times in a
// row, then stays idle however long the test waits. Once the build can be
// read, the next wake judges it: no copy is held for a build saved reported
// without a report, so its verdict is could_not_run. That round starts the
// count again: a build left unreadable afterwards gets the same number of
// retries.
func TestRetriesAfterAFailedReadAreBounded(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	tests := &standInCopy{check: func(context.Context, int) (testwriter.Verdict, error) {
		return needsChanges("RefundOverLimit is not implemented"), nil
	}}
	cp, _ := newReportBuildFixture(t, Options{TracerProvider: provider}, tests)
	cp.reports.retry = 50 * time.Millisecond
	file := filepath.Join(cp.cards.dir, openBuildRecordFile)
	editBuildFile(t, cp, "chg", savedTestWriter(map[string]any{"state": testsReported}))
	reported := readBuildFile(t, cp, "chg")
	failedReads := func() int {
		var n int
		for _, span := range exporter.GetSpans() {
			if span.Name == "highbay.controlplane.read_reported_tests" {
				n++
			}
		}
		return n
	}

	require.NoError(t, os.WriteFile(file, []byte("{"), 0o600))
	cp.reportWake <- struct{}{}
	reads := 1 + maxRetriesAfterFailure
	require.Eventually(t, func() bool { return failedReads() == reads }, 10*time.Second, 10*time.Millisecond)
	time.Sleep(10 * cp.reports.retry)
	assert.Equal(t, reads, failedReads(), "no read after the last retry")
	assert.Zero(t, tests.checked())

	require.NoError(t, os.WriteFile(file, reported, 0o600))
	cp.reportWake <- struct{}{}
	// No report call in this server's run holds the report's copy.
	waitForTests(t, cp, genhighbay.WrittenTestProgressKindCouldNotRun)
	assert.Zero(t, tests.checked())

	// A round that read everything started the count again.
	require.NoError(t, os.WriteFile(file, []byte("{"), 0o600))
	cp.reportWake <- struct{}{}
	require.Eventually(t, func() bool { return failedReads() == 2*reads }, 10*time.Second, 10*time.Millisecond)
	time.Sleep(10 * cp.reports.retry)
	assert.Equal(t, 2*reads, failedReads(), "the same bound applies again")
	require.NoError(t, os.WriteFile(file, reported, 0o600))
}

// TestRepeatingAddDuringATestCheckKeepsTheTarget holds a check open while
// the owner repeats the original request to add the same agreement.
func TestRepeatingAddDuringATestCheckKeepsTheTarget(t *testing.T) {
	t.Parallel()
	checking, release := make(chan int, 1), make(chan struct{})
	tests := &standInCopy{check: func(ctx context.Context, call int) (testwriter.Verdict, error) {
		checking <- call
		select {
		case <-release:
		case <-ctx.Done():
			return testwriter.Verdict{}, ctx.Err()
		}
		return testwriter.Verdict{}, nil
	}}
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.Team.Owner = "alice@example.com"
	})
	card := confirmTwoServiceBuild(t, cp, repo, "chg")
	useStudioTwoServiceGeneration(t, cp)
	user := asCaller("alice@example.com", CallerUser)
	start := &genhighbay.BuildAgreement{ChangeID: "chg", RequestRevision: card.RequestRevision}
	opened, err := addSingleAgreement(cp, user, start)
	require.NoError(t, err)
	cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) { return tests, nil }
	_, err = getTestWriterOutcome(cp, asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	reportTests(t, cp, card.RequestRevision)
	receive(t, checking)
	repeated, err := cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{start},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	close(release)
	require.NoError(t, err)
	require.NotNil(t, repeated)
	assert.Equal(t, opened.Progress.Target, repeated.Target)
	savedAfter := mustStartedBuild(t, cp, user, card.ChangeID)
	require.NotNil(t, savedAfter.TargetProgress)
	assert.Equal(t, opened.Progress.Target, savedAfter.TargetProgress.Target)
	waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
}

// TestAStoppedServerSavesNothingAndARestartedOneAsksForANewReport stops the
// server while a check runs: Close waits until the check, which takes a
// moment to stop, has returned, and nothing is saved, so the build stays
// reported. While the server is stopped, the reported copy moves away and a
// folder with the same .git file, branch and files takes its path. A server
// started again holds no folders for the report, so it cannot verify which
// folder the report came from: it saves the report's could_not_run verdict
// with its coverage and leaves the folder at the path as it was.
func TestAStoppedServerSavesNothingAndARestartedOneAsksForANewReport(t *testing.T) {
	t.Parallel()
	checking, ended := make(chan int, 1), make(chan struct{})
	// pin is set before Close ends the check's context, so the check reads it
	// after it is set.
	var pin *testwriter.CopyPin
	var checkCopyErr error
	tests := &standInCopy{check: func(ctx context.Context, call int) (testwriter.Verdict, error) {
		checking <- call
		<-ctx.Done()
		// A step that runs the author's code takes a moment to stop; Close waits for it.
		time.Sleep(300 * time.Millisecond)
		checkCopyErr = pin.Check()
		close(ended)
		return testwriter.Verdict{}, ctx.Err()
	}}
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: t.TempDir()}
	cp, revision := newReportFixture(t, opts, tests)
	payload := testerConfirmationReport(t, cp, revision)
	readBothAssignments(t, cp)
	pin = reportWhileCopyTurnIsHeld(t, cp, func() {
		_, err := cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), payload)
		require.NoError(t, err)
	})
	require.NotNil(t, pin)
	receive(t, checking)
	reported := readBuildFile(t, cp, "chg")
	require.NoError(t, cp.Close())
	select {
	case <-ended:
	default:
		t.Fatal("Close returned before the check saw its context end")
	}
	assert.NoError(t, checkCopyErr, "the check kept its copy until it stopped")
	assert.Error(t, pin.Check(), "shutdown released the copy after the check returned")
	assert.Equal(t, reported, readBuildFile(t, cp, "chg"), "nothing is saved after the report")
	assert.Empty(t, tests.recorded())

	folder := filepath.Join(opts.WorkspaceDir, testwriter.TestsRole.Folder)
	link, err := os.ReadFile(filepath.Join(folder, ".git"))
	require.NoError(t, err)
	head := productionBuildGit(t, folder, "rev-parse", "HEAD")
	replaceTesterCopy(t, folder, link)
	productionBuildGit(t, folder, "checkout-index", "--all")
	require.Equal(t, head, productionBuildGit(t, folder, "rev-parse", "HEAD"))
	files := copiedFiles(t, folder)
	indexFile := productionBuildGit(t, folder, "rev-parse", "--path-format=absolute", "--git-path", "index")
	index, err := os.ReadFile(indexFile)
	require.NoError(t, err)

	// The restarted server runs the production checker.
	opts.Team = &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}}
	restarted := newControlPlane(t, opts)
	build := waitForTests(t, restarted, genhighbay.WrittenTestProgressKindCouldNotRun)
	assert.Equal(t, 1, build.TestWriter.Report)
	verdict, ok := build.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, errReportCopyLost.Error()+".", verdict.Reason)
	assert.Equal(t, stepUnverifiedReportCopy, verdict.Step)
	assert.Equal(t, payload.CoverageStatements, mustOpenBuildFile(t, restarted).TestWriter.CoverageStatements)
	assert.Equal(t, files, copiedFiles(t, folder), "no tests are written into the folder at the path")
	after, err := os.ReadFile(indexFile)
	require.NoError(t, err)
	assert.Equal(t, index, after, "Git's index of the folder at the path is unchanged")
	assert.Equal(t, head, productionBuildGit(t, folder, "rev-parse", "HEAD"))
	assert.Empty(t, tests.recorded())
}

// TestReportWithUnconfirmedStopStaysStoppedAfterRestart checks the saved
// verdict when shutdown interrupts the same Go work a Tester uses to prepare.
// After the owner confirms the stop, the Tester receives the complete work
// again. Only a new report starts another check.
func TestReportWithUnconfirmedStopStaysStoppedAfterRestart(t *testing.T) {
	const kept = "/private/kept-test-check"
	checking := make(chan int, 1)
	raw := errors.Join(
		&procgroup.StopError{PGID: 4242, Err: errors.New("process group 4242 remains")},
		fmt.Errorf("close the check folder %s: %w", kept, context.Canceled),
	)
	tests := &standInCopy{check: func(ctx context.Context, call int) (testwriter.Verdict, error) {
		checking <- call
		<-ctx.Done()
		return testwriter.Verdict{}, raw
	}}
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(), TracerProvider: provider}
	cp, revision := newReportFixture(t, opts, tests)
	payload := testerConfirmationReport(t, cp, revision)
	readBothAssignments(t, cp)
	writer := asCaller("alice@example.com", CallerTestWriter)
	_, err := cp.ReportTestsFinished(writer, payload)
	require.NoError(t, err)
	assert.Equal(t, 1, receive(t, checking))
	require.NoError(t, cp.Close())
	captured := string(readBuildFile(t, cp, "chg"))
	require.Regexp(t, `"state":\s*"could_not_run"`, captured)
	assert.NotContains(t, captured, kept)
	assert.NotContains(t, captured, "process group 4242 remains")
	assert.Empty(t, tests.recorded())
	span := waitForSpan(t, exporter, "highbay.controlplane.check_reported_tests")
	assert.Equal(t, codes.Error, span.Status.Code)
	var causes []string
	for _, event := range span.Events {
		for _, attr := range event.Attributes {
			if attr.Key == "exception.message" {
				causes = append(causes, attr.Value.AsString())
			}
		}
	}
	assert.Equal(t, []string{raw.Error()}, causes)

	team := &testerConfirmationWaitTeam{read: make(chan struct{}, 1)}
	opts.Team = &TeamBinding{Owner: "alice@example.com", Service: team}
	reopened := newControlPlane(t, opts)
	build := mustStartedBuild(t, reopened, asCaller("alice@example.com", CallerUser), "chg")
	failure, ok := build.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, 1, build.TestWriter.Report)
	assert.Contains(t, failure.Reason, "could not confirm that the test check's Go commands stopped")
	assert.Equal(t, stepConfirmTesterCheckStop, failure.Step, "the marker is still active after reopening")
	assert.NotContains(t, failure.Reason, "4242")
	assert.NotContains(t, failure.Step, "4242")
	assert.Empty(t, reopened.reports.reported(t.Context()))
	principal, ok := PrincipalFromContext(writer)
	require.True(t, ok)
	oldWork, err := reopened.deriveTestWriterWork(writer, principal)
	require.NoError(t, err)
	oldNotice, err := oldWork.notice()
	require.NoError(t, err)
	require.NotEmpty(t, oldNotice.Generation)
	assert.False(t, oldNotice.Owed())
	work, err := reopened.GetTestWriterAssignment(writer)
	require.NoError(t, err)
	stopped, ok := work.Work.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, failure.Reason, stopped.Reason)
	assert.Empty(t, work.NextActions)
	receive(t, team.read)
	stoppedWork, err := reopened.deriveTestWriterWork(writer, principal)
	require.NoError(t, err)

	recheck := &standInCopy{check: func(context.Context, int) (testwriter.Verdict, error) {
		return needsChanges("Review the fixture's assertions."), nil
	}}
	reopened.buildCopyFactory = func(context.Context, string) (buildCopy, error) { return recheck, nil }
	// A fresh report cannot replace the process hold before the owner confirms.
	_, err = reopened.ReportTestsFinished(writer, payload)
	assertServiceError(t, err, "conflict")
	state, err := reopened.cards.loadProjectBuilds()
	require.NoError(t, err)
	require.NotNil(t, state.TesterCheck)
	user := asCaller("alice@example.com", CallerUser)
	confirm := &genhighbay.ConfirmCheckStoppedPayload{OpID: state.TesterCheck.ID}
	// Hold a report in its Git inspection while the owner confirms the stop
	// and the Tester reads the assignment. Its admission predates both.
	stalePayload := *payload
	stalePayload.CoverageStatements = []*genhighbay.TestCoverageStatement{}
	stale := startTesterReportPausedInGit(t, reopened, writer, &stalePayload)

	type assignmentRead struct {
		work *genhighbay.TestWriterAssignmentOutcome
		err  error
	}
	read, cancelRead := context.WithTimeout(writer, 5*time.Second)
	defer cancelRead()
	waitingRead := make(chan assignmentRead, 1)
	go func() {
		work, err := reopened.GetTestWriterAssignment(read)
		waitingRead <- assignmentRead{work, err}
	}()
	// This call has derived the already-read stopped result and begun waiting.
	receive(t, team.read)
	require.NoError(t, reopened.ConfirmCheckStopped(user, confirm))
	assert.Zero(t, recheck.checked(), "confirming does not start a check")
	marked, err := reopened.markTestWriterCycleRead(writer, stoppedWork, principal)
	require.NoError(t, err)
	assert.False(t, marked, "a read of the stopped result cannot acknowledge resubmission")

	got := receive(t, waitingRead)
	require.NoError(t, got.err)
	work = got.work
	assigned, ok := work.Work.AsAssigned()
	require.True(t, ok)
	assert.Contains(t, work.NextActions, nextReportTestsFinished)
	assert.Equal(t, payload.ChangeID, assigned.Assignment.ChangeID)
	assert.Equal(t, payload.RequestRevision, assigned.Assignment.RequestRevision)
	assert.Equal(t, 1, assigned.Assignment.Progress.Report)
	assert.Equal(t, payload.CoverageStatements, assigned.Assignment.CoverageStatements)
	assert.NotEmpty(t, assigned.Assignment.WorkingFolder)
	require.Len(t, assigned.Assignment.RequiredTests, 1)
	assert.Equal(t, []string{"check_01"}, assigned.Assignment.RequiredTests[0].ExampleIds)
	recovery, ok := assigned.Assignment.Progress.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, failure.CheckedAt, recovery.CheckedAt)
	assert.Equal(t, stepTesterAskedForReport, recovery.Step, "the confirmation gave the Tester its assignment")
	assertRefused(t, reopened.ConfirmCheckStopped(user, confirm), "conflict")
	opened, err := reopened.deriveTestWriterWork(writer, principal)
	require.NoError(t, err)
	openedNotice, err := opened.notice()
	require.NoError(t, err)
	assert.Equal(t, AssignmentOpenedWork, openedNotice.Delivery)
	assert.True(t, openedNotice.Owed())

	// The first response may have been lost after the read marker was saved.
	retry, cancelRetry := context.WithTimeout(writer, 3*time.Second)
	defer cancelRetry()
	replayed, err := reopened.GetTestWriterAssignment(retry)
	if assert.NoError(t, err, "the opened assignment remains available until submission") {
		assert.Equal(t, work, replayed)
	}
	assertRefused(t, stale(), "assignment_unread")
	current := mustStartedBuild(t, reopened, user, payload.ChangeID)
	assert.Equal(t, 1, current.TestWriter.Report, "the in-flight report cannot consume the reissue")
	assert.Zero(t, recheck.checked(), "the in-flight report cannot start another check")
	_, err = reopened.ReportTestsFinished(writer, payload)
	require.NoError(t, err)
	retried := waitForTests(t, reopened, genhighbay.WrittenTestProgressKindNeedsChanges)
	assert.Equal(t, 2, retried.TestWriter.Report)
}

// startTesterReportPausedInGit admits one report to Git inspection. Its
// returned function releases the Git command and collects the report result.
func startTesterReportPausedInGit(
	t *testing.T, cp *ControlPlane, caller context.Context, payload *genhighbay.ReportTestsFinishedPayload,
) func() error {
	t.Helper()
	return startPausedInGit(t, "show-ref --verify --quiet refs/heads/highbay/tests-", "the report reached Git inspection",
		func() error {
			_, err := cp.ReportTestsFinished(caller, payload)
			return err
		})
}

// startPausedInGit runs call until its first git command whose arguments
// contain args, holds that command there, and returns once call reached it.
// Later git commands run without waiting. The returned function releases the
// held command and collects call's result. It sets PATH, so its test cannot
// run in parallel.
func startPausedInGit(t *testing.T, args, reached string, call func() error) func() error {
	t.Helper()
	// An earlier pause in this test put its shim first on PATH, so every
	// shim runs the real git that pause found.
	realGit := os.Getenv("HIGHBAY_TEST_GIT")
	if realGit == "" {
		var err error
		realGit, err = exec.LookPath("git")
		require.NoError(t, err)
	}
	bin := t.TempDir()
	entered, release := filepath.Join(bin, "entered"), filepath.Join(bin, "release")
	shim := `#!/bin/sh
case "$*" in
  *" $HIGHBAY_TEST_GIT_PAUSE"*)
    if mkdir "$HIGHBAY_TEST_GIT_ENTERED" 2>/dev/null; then
        while [ ! -f "$HIGHBAY_TEST_GIT_RELEASE" ]; do sleep 0.02; done
    fi ;;
esac
exec "$HIGHBAY_TEST_GIT" "$@"
`
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HIGHBAY_TEST_GIT", realGit)
	t.Setenv("HIGHBAY_TEST_GIT_PAUSE", args)
	t.Setenv("HIGHBAY_TEST_GIT_ENTERED", entered)
	t.Setenv("HIGHBAY_TEST_GIT_RELEASE", release)
	resume := sync.OnceFunc(func() { assert.NoError(t, os.WriteFile(release, nil, 0o600)) })
	t.Cleanup(resume)
	finished := make(chan error, 1)
	go func() { finished <- call() }()
	ended, early := false, error(nil)
	require.Eventually(t, func() bool {
		if _, err := os.Stat(entered); err == nil {
			return true
		}
		select {
		case early = <-finished:
			ended = true
			return true
		default:
			return false
		}
	}, 5*time.Second, 10*time.Millisecond, reached)
	require.False(t, ended, "%s: the call ended first with %v", reached, early)
	return func() error {
		resume()
		return receive(t, finished)
	}
}

// testerConfirmationWaitTeam signals after a waiting read derives its work.
type testerConfirmationWaitTeam struct {
	teamServiceFixture
	read chan struct{}
}

// PendingPersonAnswers tells the test the first work snapshot has been derived.
func (team *testerConfirmationWaitTeam) PendingPersonAnswers(
	ctx context.Context, handle string,
) ([]*genhighbay.PersonQuestionAnswer, error) {
	select {
	case team.read <- struct{}{}:
	default:
	}
	return team.teamServiceFixture.PendingPersonAnswers(ctx, handle)
}

// testerConfirmationReport supplies saved requirements and a coverage
// statement the tests can match in the resumed assignment.
func testerConfirmationReport(t *testing.T, cp *ControlPlane, revision string) *genhighbay.ReportTestsFinishedPayload {
	t.Helper()
	basis := mustOpenBuildFile(t, cp)
	basis.Stories = refundStory("Refund over the limit")
	basis.Examples = []*genhighbay.AcceptanceExample{{
		ID: "check_01", Scenario: "Large refund", InputSummary: "The customer asks for a $60 refund.",
		ExpectedOutcome: "A manager approves the refund.", VerificationKind: "deterministic",
	}}
	basis.Stories[0].Flows[0].ExampleIDs = []string{basis.Examples[0].ID}
	cp.mu.Lock()
	err := cp.cards.saveOpenBuild(basis)
	cp.mu.Unlock()
	require.NoError(t, err)
	return &genhighbay.ReportTestsFinishedPayload{
		ChangeID: "chg", RequestRevision: revision, CoverageStatements: []*genhighbay.TestCoverageStatement{{
			Scenario: "refund_over_limit", QuestionIds: []genhighbay.TestCoverageReference{},
			ExampleIds: []genhighbay.TestCoverageReference{"check_01"}, Explanation: "The scenario checks the manager's approval.",
		}},
	}
}

// TestAReportIsJudgedThroughTheProductionCopy starts a build of a real project
// whose test module lacks its go.sum, through the production working copy,
// then reports. The report checker opens the same copy through the production
// owner, writes the required tests again and saves its own verdict for the
// report, with the module's finding for the test writer to fix.
func TestAReportIsJudgedThroughTheProductionCopy(t *testing.T) {
	t.Parallel()
	_, project, cp, card := studioProjectWithoutEvaluatorSums(t, ".", "alice@example.com")
	started, err := addSingleAgreement(cp, asCaller("alice@example.com", CallerUser), &genhighbay.BuildAgreement{
		ChangeID: "chg", RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	require.Equal(t, genhighbay.WrittenTestProgressKindAssigned, started.Build.TestWriter.Tests.Kind())
	initial, err := getTestWriterMaterial(cp, asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	require.Equal(t, genhighbay.WrittenTestProgressKindNeedsChanges, initial.Progress.Tests.Kind(), "the marking read found the module's problem")
	assert.Equal(t, 0, initial.Progress.Report)

	reported := reportTests(t, cp, card.RequestRevision)
	reportedWork, _ := reported.Work.AsReported()
	assert.Equal(t, 1, reportedWork.Report)
	build := waitForTests(t, cp, genhighbay.WrittenTestProgressKindNeedsChanges)
	assert.Equal(t, 1, build.TestWriter.Report, "the verdict answers the report")
	assignment, err := getTestWriterMaterial(cp, asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	require.Len(t, assignment.Findings, 1)
	assert.Contains(t, assignment.Findings[0], "go.sum")
	assert.NotContains(t, assignment.Findings[0], "report_tests_finished", "the checker's own finding, not the start's")

	// When the test writer's copy is switched to a side branch after reporting
	// (while the checker waits for the working-copy turn), the checker produces
	// a working_copy finding rather than could_not_run and writes no generated
	// files on the side branch.
	testsDir := filepath.Join(project, testwriter.TestsRole.Folder)
	cp.workingCopyTurn <- struct{}{}
	reported2 := reportTests(t, cp, card.RequestRevision)
	reported2Work, _ := reported2.Work.AsReported()
	assert.Equal(t, 2, reported2Work.Report)
	runGitForTest(t, testsDir, "switch", "--quiet", "-c", "mine")
	runGitForTest(t, testsDir, "commit", "--quiet", "--allow-empty", "-m", "side commit")
	<-cp.workingCopyTurn
	build = waitForTests(t, cp, genhighbay.WrittenTestProgressKindNeedsChanges)
	assert.Equal(t, 2, build.TestWriter.Report)
	runGitForTest(t, testsDir, "switch", "--quiet", testwriter.TestsRole.Branch(1))
	assignment, err = getTestWriterMaterial(cp, asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	require.Len(t, assignment.Findings, 1)
	assert.Contains(t, assignment.Findings[0], "Your working copy (.highbay-tests) is on branch 'mine'.")
	assert.Contains(t, assignment.Findings[0], "Put your test files on highbay/tests-1, uncommitted (Highbay commits what it accepts), and report again.")
	assert.Empty(t, productionBuildGit(t, testsDir, "status", "--porcelain", "--untracked-files=all"))
}

// TestTheWholeCheckLimit accepts an immediate check within the normal limit,
// without requiring the fixture and recording to fit in a timing margin.
// Stand-in checks at and above a shortened limit could not run, naming the
// limit and the user's step. A check that ends with its context at the limit
// could not run either, while findings given at the limit stand.
func TestTheWholeCheckLimit(t *testing.T) {
	t.Parallel()
	const limit = 500 * time.Millisecond
	// A late success must become a deadline verdict before the branch tip
	// is read. A subsequent tip read could also fail at the deadline.
	checker := reportChecker{limit: limit}
	verdict := checker.verdictOf(testwriter.Verdict{}, nil, time.Now())
	assert.Equal(t, testsCouldNotRun, verdict.State, "the deadline verdict precedes the tip read")

	sleepThen := func(d time.Duration, v testwriter.Verdict) func(context.Context, int) (testwriter.Verdict, error) {
		return func(context.Context, int) (testwriter.Verdict, error) {
			time.Sleep(d)
			return v, nil
		}
	}
	cases := []struct {
		name  string
		limit time.Duration
		check func(context.Context, int) (testwriter.Verdict, error)
		want  genhighbay.WrittenTestProgressKind
	}{
		{name: "below", limit: checkLimit, check: accepting, want: genhighbay.WrittenTestProgressKindAccepted},
		{name: "at", limit: limit, check: sleepThen(limit, testwriter.Verdict{}), want: genhighbay.WrittenTestProgressKindCouldNotRun},
		{name: "just above", limit: limit, check: sleepThen(limit+200*time.Millisecond, testwriter.Verdict{}), want: genhighbay.WrittenTestProgressKindCouldNotRun},
		{name: "ended with its context", limit: limit, check: func(ctx context.Context, int2 int) (testwriter.Verdict, error) {
			<-ctx.Done()
			return testwriter.Verdict{}, ctx.Err()
		}, want: genhighbay.WrittenTestProgressKindCouldNotRun},
		{name: "findings at the limit", limit: limit, check: sleepThen(limit, needsChanges("The suite command did not finish building within 10 minutes.")),
			want: genhighbay.WrittenTestProgressKindNeedsChanges},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cp, revision := newReportFixture(t, Options{}, &standInCopy{check: tc.check})
			readBothAssignments(t, cp)
			cp.reports.limit = tc.limit
			reportTests(t, cp, revision)
			build := waitForTests(t, cp, tc.want)
			if failed, ok := build.TestWriter.Tests.AsCouldNotRun(); ok {
				assert.Contains(t, failed.Reason, "did not finish within 500ms")
				assert.Equal(t, stepLimit, failed.Step)
			}
		})
	}
	assert.Equal(t, "15 minutes", limitWords(checkLimit))
}

// TestACheckThatCannotRunNamesTheUsersStep makes each step of a judgment fail
// for a cause the test writer cannot fix. Each saves could_not_run with a
// reason holding no absolute path and at most the contract's length, the
// step for its cause, and an error on the judgment's span; the test writer's
// assignment becomes unread and the builder's stays read. Once the copy that
// could not be opened opens, the next report is accepted, as its step says.
func TestACheckThatCannotRunNamesTheUsersStep(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		copyErr    error
		tests      *standInCopy
		wantKind   genhighbay.WrittenTestProgressKind
		wantReason []string
		wantStep   string
	}{
		{name: "the working copy cannot be opened", copyErr: errors.New("open /Users/someone/shop/.highbay-tests: permission denied"),
			tests: &standInCopy{check: accepting}, wantKind: genhighbay.WrittenTestProgressKindCouldNotRun,
			wantReason: []string{"could not open the Tester's working copy", "open <absolute path>: permission denied"}, wantStep: stepOpenCopy},
		{name: "the required tests cannot be written", tests: &standInCopy{check: failing(fmt.Errorf(
			"%w: create staging directory: mkdirat /Users/someone/shop/.highbay-tests/eval/.highbay-gen-abc: permission denied", testwriter.ErrWriteGenerated))},
			wantKind: genhighbay.WrittenTestProgressKindCouldNotRun, wantReason: []string{"could not write the required tests", "permission denied"},
			wantStep: stepWriteCopy + ", then ask the Tester to report again."},
		{name: "the dependencies cannot be downloaded where Highbay runs", tests: &standInCopy{check: failing(fmt.Errorf(
			"%w, and its go.mod and go.sum are those of the project's commit %s, so the cause is not in the test writer's changes",
			testwriter.ErrDependencies, standInCommit))},
			wantKind: genhighbay.WrittenTestProgressKindCouldNotRun, wantReason: []string{
				"check could not run", "dependencies could not be downloaded where Highbay runs", "commit " + standInCommit},
			wantStep: stepDependencies + ", then ask the Tester to report again."},
		{name: "the copy's folder was briefly away while it was opened", tests: &standInCopy{check: failing(fmt.Errorf(
			"%w: openat /Users/someone/shop/.highbay-tests: no such file or directory", testwriter.ErrCopyInterrupted))},
			wantKind: genhighbay.WrittenTestProgressKindCouldNotRun, wantReason: []string{"could not be opened at its path", "no such file"},
			wantStep: stepReportAfterInterruptedCopy},
		{name: "git fails", tests: &standInCopy{check: failing(errors.New("git write-tree in /private/var/folders/x/check: exit status 128"))},
			wantKind: genhighbay.WrittenTestProgressKindCouldNotRun, wantReason: []string{"check could not run", "git write-tree in <absolute path>: exit status 128"}, wantStep: stepFailure},
		{name: "recording fails", tests: &standInCopy{check: accepting, record: func(context.Context, int, string) (string, error) {
			return "", errors.New("git commit-tree: exit status 1")
		}}, wantKind: genhighbay.WrittenTestProgressKindCouldNotRun, wantReason: []string{"could not record the accepted tests", "exit status 1"}, wantStep: stepFailure},
		{name: "a long failure", tests: &standInCopy{check: failing(errors.New(strings.Repeat("é", 2*maxCheckReason)))},
			wantKind: genhighbay.WrittenTestProgressKindCouldNotRun, wantReason: []string{"…"}, wantStep: stepFailure},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
			cp, revision := newReportFixture(t, Options{TracerProvider: provider}, &standInCopy{})
			readBothAssignments(t, cp)
			// Only the first check meets tc.copyErr: the person then fixed its cause.
			var opens atomic.Int32
			cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) {
				if tc.copyErr != nil && opens.Add(1) == 1 {
					return nil, tc.copyErr
				}
				return tc.tests, nil
			}
			reportTests(t, cp, revision)

			build := waitForTests(t, cp, tc.wantKind)
			assert.False(t, build.TestWriter.Read)
			assert.True(t, build.Builder.Read)
			span := waitForSpan(t, exporter, "highbay.controlplane.check_reported_tests")
			failed, ok := build.TestWriter.Tests.AsCouldNotRun()
			require.True(t, ok)
			assert.Equal(t, codes.Error, span.Status.Code)
			for _, want := range tc.wantReason {
				assert.Contains(t, failed.Reason, want)
			}
			assert.NotRegexp(t, `(^|[\s"'(=:])/[A-Za-z]`, failed.Reason, "no absolute path")
			assert.LessOrEqual(t, utf8.RuneCountInString(failed.Reason), maxCheckReason)
			assert.Equal(t, tc.wantStep, failed.Step)
			if tc.copyErr == nil {
				return
			}
			_, err := getTestWriterOutcome(cp, asCaller("alice@example.com", CallerTestWriter))
			require.NoError(t, err)
			reportTests(t, cp, revision)
			accepted := waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
			assert.Equal(t, 2, accepted.TestWriter.Report, "the report after the fix opened the copy again")
		})
	}
	for _, step := range []string{
		stepOpenCopy, stepLimit, stepFailure, stepReportOnMovedBranch, stepReportAfterInterruptedCopy,
		stepWriteCopy + ", then ask the Tester to report again.",
		stepDependencies + ", then ask the Tester to report again.",
	} {
		assert.True(t, boundedText(step, maxCheckStep), "each step fits the contract: %s", step)
	}
}

// TestStoredEvaluatorProjectsNeverJudge uses a project that verifies with its
// stored evaluator. A report on its builder-only build is refused as for a
// change with no test assignment. A build saved with a test writer before
// the settings were stored reads as not used: a report on it is refused,
// saying why, the findings read is refused, and the build, saved as
// reported, is never judged.
func TestStoredEvaluatorProjectsNeverJudge(t *testing.T) {
	t.Parallel()
	cp, revision := newReportFixture(t, Options{BuildCacheDir: t.TempDir(), Verification: &VerificationConfig{RunsDir: t.TempDir()}}, &standInCopy{})
	tests := asCaller("alice@example.com", CallerTestWriter)
	report := &genhighbay.ReportTestsFinishedPayload{ChangeID: "chg", RequestRevision: revision, CoverageStatements: []*genhighbay.TestCoverageStatement{}}
	before := readBuildFile(t, cp, "chg")
	_, err := cp.ReportTestsFinished(tests, report)
	assertRefused(t, err, "not_found")
	assert.Equal(t, before, readBuildFile(t, cp, "chg"), "a refused report changes nothing")

	editBuildFile(t, cp, "chg", func(f map[string]any) map[string]any {
		f["roles"] = buildRolesBuilderAndTestWriter
		return f
	})
	before = readBuildFile(t, cp, "chg")
	_, err = cp.ReportTestsFinished(tests, report)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "no test writer is used: this project has stored verification settings")
	assert.Equal(t, before, readBuildFile(t, cp, "chg"), "a refused report changes nothing")
	editBuildFile(t, cp, "chg", savedTestWriter(map[string]any{"state": testsReported}))
	assert.Empty(t, cp.reports.reported(t.Context()), "no build is judged")
	_, err = cp.GetTestFindings(asCaller("alice@example.com", CallerUser), &genhighbay.GetTestFindingsPayload{ChangeID: "chg"})
	assertRefused(t, err, "conflict")
}

// TestOnlyTheTestWriterAndTheUserReadFindings saves findings and reads the
// build as every role over HTTP and over MCP: every read of the build carries
// their number and never their text; the test writer reads the text in its
// assignment and the user in get_test_findings, an HTTP read no other caller
// may make and no tool offers. Once the tests are reported again, the
// findings read is refused.
func TestOnlyTheTestWriterAndTheUserReadFindings(t *testing.T) {
	t.Parallel()
	const finding = "RefundOverLimit is not implemented"
	cp, revision := newReportFixture(t, Options{}, &standInCopy{})
	srv := roleServer(t, cp)
	at := "2026-11-13T09:30:00Z"
	editBuildFile(t, cp, "chg", savedTestWriter(map[string]any{"state": testsNeedChanges, "findings": []string{finding}, "checked_at": at}))
	started := mustStartedBuild(t, cp, asCaller("alice@example.com", CallerUser), "chg").StartedAt

	for _, token := range []string{"user", "guide", "builder", "tests"} {
		status, body := httpCall(t, srv.URL, token, http.MethodGet, "/changes/chg/build", "")
		require.Equal(t, http.StatusOK, status, body)
		assert.JSONEq(t, "1", jsonAt(t, []byte(body), "build", "test_writer", "tests", "finding_count"), token)
		assert.NotContains(t, body, finding, "get_build over HTTP as %s", token)
		failure, result := mcpToolCall(t, srv.URL, token, "get_build", `{"change_id":"chg"}`)
		require.Empty(t, failure)
		assert.NotContains(t, string(result), finding, "get_build over MCP as %s", token)
		assert.False(t, listToolNames(t, srv.URL, token)["get_test_findings"], "no tool reads the findings")
	}
	makeBuildFixtureBuilderCopy(t, cp)
	status, body := httpCall(t, srv.URL, "builder", http.MethodGet, "/assignments/builder", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.NotContains(t, body, finding)
	status, body = httpCall(t, srv.URL, "tests", http.MethodGet, "/assignments/test-writer", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `["`+finding+`"]`, jsonAt(t, []byte(body), "work", "assignment", "findings"), "the test writer reads the text over HTTP")
	failure, result := mcpToolCall(t, srv.URL, "tests", "get_test_writer_assignment", `{}`)
	require.Empty(t, failure)
	assert.JSONEq(t, `["`+finding+`"]`, jsonAt(t, result, "work", "assignment", "findings"), "the test writer reads the text over MCP")

	status, body = httpCall(t, srv.URL, "user", http.MethodGet, "/changes/chg/build/findings", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, fmt.Sprintf(`{"change_id":"chg","request_revision":%q,"started_at":%q,"report":1,"checked_at":%q,"findings":[%q]}`,
		revision, started, at, finding), body)
	for _, token := range []string{"guide", "builder", "tests"} {
		status, body := httpCall(t, srv.URL, token, http.MethodGet, "/changes/chg/build/findings", "")
		assert.Equal(t, http.StatusForbidden, status, token)
		assert.Contains(t, body, "may not call get_test_findings")
	}
	reportTests(t, cp, revision)
	status, body = httpCall(t, srv.URL, "user", http.MethodGet, "/changes/chg/build/findings", "")
	assert.Equal(t, http.StatusConflict, status, body)
	assert.Contains(t, body, "their state is reported")
}

// TestAcceptedTestsCarryTheContractsSentence passes the sentence the server
// writes through the generated client's validation of an accepted result,
// which allows only the design's sentence.
func TestAcceptedTestsCarryTheContractsSentence(t *testing.T) {
	t.Parallel()
	commit, at := standInCommit, "2026-11-13T09:30:00Z"
	for _, tc := range []struct {
		sentence string
		valid    bool
	}{
		{sentence: testsNotJudged, valid: true},
		{sentence: "Highbay judged everything.", valid: false},
	} {
		err := genclient.ValidateTestsAcceptedResponseBody(&genclient.TestsAcceptedResponseBody{Commit: &commit, CheckedAt: &at, NotJudged: &tc.sentence})
		assert.Equal(t, tc.valid, err == nil, "%q: %v", tc.sentence, err)
	}
}

// TestVerdictsGiveSupervisionNewGenerations reads both assignments, then
// saves verdicts. The Tester must read each new verdict. Acceptance ends the
// Tester's work and updates the already-open Builder assignment. Assigned
// work and findings become owed when the Build can serve their material.
func TestVerdictsGiveSupervisionNewGenerations(t *testing.T) {
	t.Parallel()
	answers := []testwriter.Verdict{needsChanges("RefundOverLimit is not implemented"), {}}
	tests := &standInCopy{check: func(_ context.Context, call int) (testwriter.Verdict, error) { return answers[call-1], nil }}
	cp, revision := newReportFixture(t, Options{}, tests)
	saveBuild := func(build buildFile) {
		cp.mu.Lock()
		err := cp.cards.saveOpenBuild(build)
		cp.mu.Unlock()
		require.NoError(t, err)
	}
	ready := mustOpenBuildFile(t, cp)
	preparing := ready
	preparing.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
	saveBuild(preparing)
	duringSetup, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, duringSetup.TestWriterHasWork)
	assert.Empty(t, duringSetup.Unread, "the build cannot serve assignment material during setup")

	saveBuild(ready)
	unread, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, unread.BuilderHasWork)
	assert.True(t, unread.TestWriterHasWork)
	require.Len(t, unread.Unread, 2)
	readBothAssignments(t, cp)
	owed, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, owed.BuilderHasWork)
	assert.True(t, owed.TestWriterHasWork)
	assert.Empty(t, owed.Unread)
	require.Len(t, owed.Opened, 2)
	for i, opened := range owed.Opened {
		assert.Equal(t, unread.Unread[i].Generation, opened.Generation)
		assert.True(t, opened.Owed(), "opening the checkout leaves the same work owed")
	}

	reportTests(t, cp, revision)
	waitForTests(t, cp, genhighbay.WrittenTestProgressKindNeedsChanges)
	findings := mustOpenBuildFile(t, cp)
	paused := findings
	paused.Paused = true
	saveBuild(paused)
	duringPause, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, duringPause.TestWriterHasWork)
	assert.Empty(t, duringPause.Unread, "the build cannot serve findings while paused")
	assert.Empty(t, duringPause.Opened)

	saveBuild(findings)
	afterFindings, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, afterFindings.BuilderHasWork)
	assert.True(t, afterFindings.TestWriterHasWork)
	require.Len(t, afterFindings.Unread, 1)
	assert.Equal(t, "test_writer", afterFindings.Unread[0].Role)
	assert.NotEqual(t, unread.Unread[1].Generation, afterFindings.Unread[0].Generation)

	readBothAssignments(t, cp)
	reportTests(t, cp, revision)
	waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
	afterAcceptance, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, afterAcceptance.BuilderHasWork)
	assert.False(t, afterAcceptance.TestWriterHasWork)
	require.Len(t, afterAcceptance.Unread, 1)
	assert.Equal(t, "test_writer", afterAcceptance.Unread[0].Role)
	require.Len(t, afterAcceptance.Opened, 1)
	assert.Equal(t, "builder", afterAcceptance.Opened[0].Role)
	assert.NotEqual(t, unread.Unread[0].Generation, afterAcceptance.Opened[0].Generation)

	// The verdict alone stays readable even though no checkout can be opened.
	paused = mustOpenBuildFile(t, cp)
	paused.Paused = true
	saveBuild(paused)
	pausedAcceptance, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, pausedAcceptance.Unread, 1)
	assert.Equal(t, afterAcceptance.Unread, pausedAcceptance.Unread)
	assert.False(t, pausedAcceptance.Unread[0].Owed())
	tester := asCaller("alice@example.com", CallerTestWriter)
	assert.Equal(t, genhighbay.TestWriterWorkKindAccepted, testWriterOutcome(t, cp, tester).Work.Kind())
	afterAcceptedRead, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Empty(t, afterAcceptedRead.Unread)

	paused.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_workers"}
	paused.Paused = false
	paused.TestWriter.State = testsCouldNotRun
	paused.TestWriter.Commit = ""
	paused.TestWriter.OutcomeRead = false
	paused.TestWriter.Reason = "The test check could not start."
	paused.TestWriter.Step = "Fix the test check."
	saveBuild(paused)
	preparingVerdict, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, preparingVerdict.Unread, 1)
	assert.Equal(t, "test_writer", preparingVerdict.Unread[0].Role)
	assert.False(t, preparingVerdict.Unread[0].Owed())
	assert.Equal(t, genhighbay.TestWriterWorkKindCouldNotRun, testWriterOutcome(t, cp, tester).Work.Kind())
	afterFailureRead, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Empty(t, afterFailureRead.Unread)
}

// TestARecordWithAnOnBranchLockRetriesOnlyRecord verifies that when an
// index.lock is planted while the report checker waits for workingCopyTurn:
//   - if the lock is removed during Record's retries, Check ran once, Record
//     succeeded on retry, and the build ends in accepted with one commit on
//     highbay/tests-1;
//   - if the lock stays across all retries, Check ran once, Record retried
//     recordLockRetries times, the branch tip stays unmoved, and the build ends
//     in could_not_run naming the lock file in Step;
//   - if Record fails for any non-lock reason, Record is attempted only once.
func TestARecordWithAnOnBranchLockRetriesOnlyRecord(t *testing.T) {
	t.Parallel()
	t.Run("lock removed during retries ends accepted with one commit", func(t *testing.T) {
		repo, project, cp := reviewProject(t, Options{})
		cp.reports.retry = 20 * time.Millisecond
		c1 := buildableChange(t, cp, "chg")
		saveStudioWorkerBuildFixture(t, cp, c1)
		testsDir := filepath.Join(project, testwriter.TestsRole.Folder)
		testsGitDir := productionBuildGit(t, testsDir, "rev-parse", "--path-format=absolute", "--git-dir")
		lockFile := filepath.Join(testsGitDir, "index.lock")

		var standIn *standInCopy
		cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) {
			return standIn, nil
		}
		standIn = &standInCopy{}
		readBothAssignments(t, cp)

		tip := productionBuildGit(t, repo, "rev-parse", "highbay/tests-1")
		require.NoError(t, os.WriteFile(filepath.Join(testsDir, "eval", "accepted_test.go"), []byte("package eval\n"), 0o600))
		runGitForTest(t, testsDir, "add", "eval/accepted_test.go")
		tree := productionBuildGit(t, testsDir, "write-tree")
		commit := productionBuildGit(t, testsDir, "commit-tree", "--no-gpg-sign", tree, "-p", tip, "-m", "Add accepted tests")

		standIn = &standInCopy{
			check: accepting,
			record: func(ctx context.Context, call int, _ string) (string, error) {
				_, err := runGitRead(ctx, testsDir, "--git-dir="+testsGitDir, "--work-tree="+testsDir, "read-tree", commit)
				if err != nil {
					if call == 1 {
						if rmErr := os.Remove(lockFile); rmErr != nil {
							return "", rmErr
						}
					}
					return "", &testwriter.IndexLockError{Path: lockFile, Err: err}
				}
				if _, err := runGitRead(ctx, testsDir, "update-ref", "refs/heads/highbay/tests-1", commit, tip); err != nil {
					return "", err
				}
				return commit, nil
			},
		}

		// Hold workingCopyTurn so ReportTestsFinished passes the door before the
		// lock is planted while the checker waits for the turn.
		cp.workingCopyTurn <- struct{}{}
		reportTests(t, cp, c1.RequestRevision)
		require.NoError(t, os.WriteFile(lockFile, []byte("transient\n"), 0o600))
		<-cp.workingCopyTurn

		build := waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
		assert.Equal(t, 1, standIn.checked(), "Check must not be rerun when Record retries on index.lock")
		assert.Equal(t, 2, standIn.recordCalls(), "Record succeeded on the second attempt after the lock cleared")
		assert.Equal(t, []string{tip, tip}, standIn.recordedParents(), "every retry stays bound to the same checked parent")
		head := productionBuildGit(t, repo, "rev-parse", "highbay/tests-1")
		assert.NotEqual(t, tip, head)
		assert.Equal(t, tip, productionBuildGit(t, repo, "rev-parse", head+"^"), "exactly one commit recorded on highbay/tests-1")
		accepted, ok := build.TestWriter.Tests.AsAccepted()
		require.True(t, ok)
		assert.Equal(t, head, accepted.Commit)
	})

	t.Run("stale lock ends in could_not_run naming the lock file with branch unmoved", func(t *testing.T) {
		repo, project, cp := reviewProject(t, Options{})
		cp.reports.retry = 20 * time.Millisecond
		c1 := buildableChange(t, cp, "chg")
		saveStudioWorkerBuildFixture(t, cp, c1)
		testsDir := filepath.Join(project, testwriter.TestsRole.Folder)
		testsGitDir := productionBuildGit(t, testsDir, "rev-parse", "--path-format=absolute", "--git-dir")
		lockFile := filepath.Join(testsGitDir, "index.lock")

		var standIn *standInCopy
		cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) {
			return standIn, nil
		}
		standIn = &standInCopy{}
		readBothAssignments(t, cp)

		tip := productionBuildGit(t, repo, "rev-parse", "highbay/tests-1")
		require.NoError(t, os.WriteFile(filepath.Join(testsDir, "eval", "accepted_test.go"), []byte("package eval\n"), 0o600))
		runGitForTest(t, testsDir, "add", "eval/accepted_test.go")
		tree := productionBuildGit(t, testsDir, "write-tree")
		commit := productionBuildGit(t, testsDir, "commit-tree", "--no-gpg-sign", tree, "-p", tip, "-m", "Add accepted tests")
		standIn = &standInCopy{
			check: accepting,
			record: func(ctx context.Context, _ int, _ string) (string, error) {
				_, err := runGitRead(ctx, testsDir, "--git-dir="+testsGitDir, "--work-tree="+testsDir, "read-tree", commit)
				if err != nil {
					return "", &testwriter.IndexLockError{Path: lockFile, Err: err}
				}
				return commit, nil
			},
		}

		cp.workingCopyTurn <- struct{}{}
		reportTests(t, cp, c1.RequestRevision)
		require.NoError(t, os.WriteFile(lockFile, []byte("stale\n"), 0o600))
		<-cp.workingCopyTurn

		build := waitForTests(t, cp, genhighbay.WrittenTestProgressKindCouldNotRun)
		require.NoError(t, os.Remove(lockFile))
		assert.Equal(t, 1, standIn.checked(), "Check ran once")
		assert.Equal(t, 1+recordLockRetries, standIn.recordCalls(), "Record retried recordLockRetries times")
		assert.Equal(t, tip, productionBuildGit(t, repo, "rev-parse", "highbay/tests-1"), "branch tip stays unmoved")
		failed, ok := build.TestWriter.Tests.AsCouldNotRun()
		require.True(t, ok)
		assert.Equal(t, "Highbay could not record the accepted tests: Git's index is locked.", failed.Reason)
		assert.Equal(t,
			fmt.Sprintf("A Git command, another tool or Highbay may be changing the Tester's working copy. "+
				"Wait for it to finish, then ask the Tester to report again. If %s stays, find which "+
				"program created it and confirm that its work has ended before you remove the file.", lockFile),
			failed.Step,
		)
	})

	t.Run("non-lock Record failure is attempted once", func(t *testing.T) {
		tests := &standInCopy{
			check: accepting,
			record: func(context.Context, int, string) (string, error) {
				return "", errors.New("git update-ref: cannot lock ref")
			},
		}
		cp, revision := newReportFixture(t, Options{}, tests)
		cp.reports.retry = 20 * time.Millisecond
		readBothAssignments(t, cp)
		reportTests(t, cp, revision)

		build := waitForTests(t, cp, genhighbay.WrittenTestProgressKindCouldNotRun)
		assert.Equal(t, 1, tests.checked())
		assert.Equal(t, 1, tests.recordCalls(), "non-lock Record failure must not be retried")
		failed, ok := build.TestWriter.Tests.AsCouldNotRun()
		require.True(t, ok)
		assert.Contains(t, failed.Reason, "Highbay could not record the accepted tests")
		assert.Equal(t, stepFailure, failed.Step)
	})

	t.Run("wait between retries ends when check context ends", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			firstAttempt := make(chan struct{})
			tests := &standInCopy{
				check: accepting,
				record: func(_ context.Context, call int, _ string) (string, error) {
					if call == 1 {
						close(firstAttempt)
					}
					return "", &testwriter.IndexLockError{Path: "index.lock", Err: errors.New("index.lock")}
				},
			}
			cp, revision := newReportFixture(t, Options{}, tests)
			readBothAssignments(t, cp)
			workspace := cp.currentWorkspaceDir()
			branch := testwriter.TestsRole.Branch(mustOpenBuildFile(t, cp).Number)
			tip := productionBuildGit(t, workspace, "rev-parse", branch)

			// Capture the accepted report before the checker can claim the copy.
			cp.workingCopyTurn <- struct{}{}
			reportTests(t, cp, revision)
			before, err := cp.cards.loadProjectBuilds()
			<-cp.workingCopyTurn
			require.NoError(t, err)
			require.NotNil(t, before.Current)
			require.Equal(t, testsReported, before.Current.TestWriter.State)
			require.Nil(t, before.TesterCheck)

			// Let Record return its lock error and the checker wait on the retry timer.
			receive(t, firstAttempt)
			synctest.Wait()
			during, err := cp.cards.loadProjectBuilds()
			require.NoError(t, err)
			require.Equal(t, before.Current, during.Current)
			operation := during.TesterCheck
			require.NotNil(t, operation)
			assert.Equal(t, reportIdentityOf(*before.Current), operation.Report)
			assert.Equal(t, before.Current.Number, operation.BuildNumber)
			state, err := cp.testerCheckState(operation)
			require.NoError(t, err)
			assert.Equal(t, checkOperationHeld, state)
			_, err = os.Lstat(filepath.Join(cp.testerCheckDir(operation.ID), activeCheckFile))
			assert.ErrorIs(t, err, os.ErrNotExist, "the Go commands have already stopped")
			assert.Equal(t, tip, productionBuildGit(t, workspace, "rev-parse", branch))

			require.NoError(t, cp.Close())
			var stopped projectBuilds
			require.NoError(t, json.Unmarshal(readBuildFile(t, cp, "chg"), &stopped))
			assert.Equal(t, before.Current, stopped.Current, "the same report still awaits a verdict")
			assert.Equal(t, operation, stopped.TesterCheck, "the pending report keeps its matching admission")
			state, err = cp.testerCheckState(stopped.TesterCheck)
			require.NoError(t, err)
			assert.Equal(t, checkOperationIdle, state)
			assert.Nil(t, cp.readTesterCheck(t.Context(), stopped.TesterCheck).recovery(stopped.Current))
			assert.Equal(t, tip, productionBuildGit(t, workspace, "rev-parse", branch))
			assert.Equal(t, 1, tests.checked(), "closing does not run the check again")
			assert.Equal(t, 1, tests.recordCalls(), "closing during the retry wait stops before a second Record")
		})
	})
}

// newReportFixture also creates the numbered Tester working copy that the
// checker reads when it validates and records an accepted report.
func newReportFixture(t *testing.T, opts Options, copy *standInCopy) (*ControlPlane, string) {
	t.Helper()
	cp, saved := newReportBuildFixture(t, opts, copy)
	if !cp.storedEvaluator() {
		makeBuildFixtureTesterCopy(t, cp)
	}
	return cp, saved.RequestRevision
}

// newReportBuildFixture starts the checker with the saved build for alice's
// change "chg" and installs the test's simulated Prepare, Check, and Record.
func newReportBuildFixture(t *testing.T, opts Options, copy *standInCopy) (*ControlPlane, buildFile) {
	t.Helper()
	cp := newBuildControlPlane(t, opts)
	card := buildableChange(t, cp, "chg")
	saved := saveAssignedBuildFixture(t, cp, card)
	cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) { return copy, nil }
	return cp, saved
}

// reportTests reports alice's change "chg" finished at revision as its test
// writer.
func reportTests(t *testing.T, cp *ControlPlane, revision string) *genhighbay.TestWriterAssignmentOutcome {
	t.Helper()
	item, err := cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), &genhighbay.ReportTestsFinishedPayload{
		ChangeID: "chg", RequestRevision: revision, CoverageStatements: []*genhighbay.TestCoverageStatement{}})
	require.NoError(t, err)
	return item
}

// readBothAssignments reads the builder's and the test writer's assignments of
// alice's change "chg", recording both as read.
func readBothAssignments(t *testing.T, cp *ControlPlane) {
	t.Helper()
	makeBuildFixtureBuilderCopy(t, cp)
	_, err := getBuilderMaterial(cp, asCaller("alice@example.com", CallerBuilder))
	require.NoError(t, err)
	_, err = getTestWriterOutcome(cp, asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
}

// waitForTests reads alice's build of "chg" until its tests are in state
// want, for at most ten seconds, and returns it.
func waitForTests(t *testing.T, cp *ControlPlane, want genhighbay.WrittenTestProgressKind) *genhighbay.StartedBuild {
	t.Helper()
	return waitForNamedTests(t, cp, "chg", want)
}

// waitForNamedTests waits for the selected change without changing an
// assignment read or assuming the old change still owns the open build.
func waitForNamedTests(t *testing.T, cp *ControlPlane, changeID string, want genhighbay.WrittenTestProgressKind) *genhighbay.StartedBuild {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		build := mustStartedBuild(t, cp, asCaller("alice@example.com", CallerUser), changeID)
		if build.TestWriter.Tests.Kind() == want {
			return build
		}
		if time.Now().After(deadline) {
			require.Failf(t, "no verdict", "the tests are %s after ten seconds, not %s", build.TestWriter.Tests.Kind(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// receive returns the next value from ch, failing the test after ten
// seconds.
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		require.FailNow(t, "nothing arrived within ten seconds")
		var zero T
		return zero
	}
}

// needsChanges returns a stand-in verdict with one build finding per message.
func needsChanges(messages ...string) testwriter.Verdict {
	var v testwriter.Verdict
	for _, m := range messages {
		v.Findings = append(v.Findings, testwriter.Finding{Kind: testwriter.FindingBuild, Message: m})
	}
	return v
}

// failing returns a stand-in check that fails with err.
func failing(err error) func(context.Context, int) (testwriter.Verdict, error) {
	return func(context.Context, int) (testwriter.Verdict, error) { return testwriter.Verdict{}, err }
}

// waitForSpan returns the last ended span named name, waiting for one for at
// most ten seconds: a judgment ends its span just after it saves its verdict.
func waitForSpan(t *testing.T, exporter *tracetest.InMemoryExporter, name string) tracetest.SpanStub {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		spans := exporter.GetSpans()
		for i := len(spans) - 1; i >= 0; i-- {
			if spans[i].Name == name {
				return spans[i]
			}
		}
		if time.Now().After(deadline) {
			require.FailNow(t, "no span named "+name+" after ten seconds")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
