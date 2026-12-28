// This file proves the owner's recovery of a failed test preparation on the
// same build: prepare_tests_again and confirm_check_stopped act only on the
// failure the page showed, a paused build refuses both, an earlier version's
// failure stays readable without an action, and a server stop saves nothing.
package controlplane

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbaytools "github.com/goadesign/highbay/gen/highbay/toolsets/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// preparationFixture is a saved build whose Tester has not read its
// assignment yet. The Tester's marking read prepares the required tests
// through a copy whose preparation calls onPrepare, when set, and returns
// whatever fail last set.
type preparationFixture struct {
	cp           *ControlPlane
	user, writer context.Context
	mu           sync.Mutex
	err          error
	onPrepare    func()
}

// newPreparationFixture saves the build and installs the copy.
func newPreparationFixture(t *testing.T, opts Options) *preparationFixture {
	t.Helper()
	f := &preparationFixture{
		cp:     newBuildControlPlane(t, opts),
		user:   asCaller("alice@example.com", CallerUser),
		writer: asCaller("alice@example.com", CallerTestWriter),
	}
	saveMarkingReadBuild(t, f.cp, buildableChange(t, f.cp, "chg"))
	copy := &buildCopyFixture{folder: fixtureTestWriterFolder(t, f.cp)}
	copy.prepare = func(context.Context, []designeval.StorySummary) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.onPrepare != nil {
			f.onPrepare()
		}
		return f.err
	}
	f.cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) { return copy, nil }
	return f
}

// fail sets what every later preparation returns, after calling
// onPrepare; nil for both lets it succeed.
func (f *preparationFixture) fail(err error, onPrepare func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err, f.onPrepare = err, onPrepare
}

// read is the Tester's get_test_writer_assignment.
func (f *preparationFixture) read(t *testing.T) (*genhighbay.TestWriterAssignmentOutcome, error) {
	t.Helper()
	read, cancel := context.WithTimeout(f.writer, 10*time.Second)
	defer cancel()
	return f.cp.GetTestWriterAssignment(read)
}

// preparation returns get_build's step and preparation recovery, which
// must describe a preparation that could not run.
func (f *preparationFixture) preparation(t *testing.T) (string, genhighbay.TestPreparationRecovery) {
	t.Helper()
	build := mustStartedBuild(t, f.cp, f.user, "chg")
	failure, ok := build.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok, "tests are %s", build.TestWriter.Tests.Kind())
	require.NotNil(t, failure.Preparation)
	return failure.Step, *failure.Preparation
}

// retry returns the prepare_again action get_build offers.
func (f *preparationFixture) retry(t *testing.T) genhighbay.PrepareTestsAgainPayload {
	t.Helper()
	_, recovery := f.preparation(t)
	retry, ok := recovery.Next.AsPrepareAgain()
	require.True(t, ok, "next is %s", recovery.Next.Kind())
	return genhighbay.PrepareTestsAgainPayload{TargetID: retry.TargetID, Attempt: retry.Attempt}
}

// unreadTesterGeneration returns the Tester's one notice generation, which
// must announce unread work.
func unreadTesterGeneration(t *testing.T, cp *ControlPlane) string {
	t.Helper()
	assignments, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	var tester []AssignmentGeneration
	for generation := range assignments.Generations {
		if generation.Role == "test_writer" {
			tester = append(tester, generation)
		}
	}
	require.Len(t, tester, 1)
	assert.Equal(t, AssignmentUnreadWork, tester[0].Delivery)
	return tester[0].Generation
}

// TestPrepareTestsAgainRetriesOnlyTheFailureShown follows two pages that
// show the same failed preparation. The first click gives the Tester its
// assignment again as the next attempt, with a new notice generation so the
// Tester is told. The other page's click, before and after that attempt
// fails again, changes nothing, and neither does a click for another target
// or one while the build is paused. Once the pause ends, the current
// attempt's click prepares the tests and the Tester gets its assignment.
func TestPrepareTestsAgainRetriesOnlyTheFailureShown(t *testing.T) {
	t.Parallel()
	f := newPreparationFixture(t, Options{})
	f.fail(fmt.Errorf("%w: create design evaluator workspace: permission denied", testwriter.ErrGeneration), nil)
	initial := unreadTesterGeneration(t, f.cp)
	outcome, err := f.read(t)
	require.NoError(t, err)
	require.Equal(t, genhighbay.TestWriterWorkKindCouldNotRun, outcome.Work.Kind())
	shown := f.retry(t)
	assert.Zero(t, shown.Attempt)
	assert.Equal(t, reportIdentityOf(mustOpenBuildFile(t, f.cp)).Target, string(shown.TargetID))

	first, second := shown, shown
	require.NoError(t, f.cp.PrepareTestsAgain(f.user, &first))
	reissued := mustOpenBuildFile(t, f.cp).TestWriter
	assert.Equal(t, testsAssigned, reissued.State)
	assert.Equal(t, 1, reissued.Attempt)
	assert.False(t, reissued.Read, "the Tester's next read prepares the tests")
	assert.True(t, reissued.CheckedAt.IsZero())
	assert.Empty(t, reissued.Reason+reissued.Repair)
	assert.NotEqual(t, initial, unreadTesterGeneration(t, f.cp), "the Tester is told about the new attempt")

	err = f.cp.PrepareTestsAgain(f.user, &second)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "no longer the build's current one")
	assert.Equal(t, reissued, mustOpenBuildFile(t, f.cp).TestWriter, "a second click changes nothing")

	_, err = f.read(t)
	require.NoError(t, err)
	failedAgain := mustOpenBuildFile(t, f.cp).TestWriter
	require.Equal(t, testsCouldNotRun, failedAgain.State)
	require.Equal(t, 1, failedAgain.Attempt)
	current := f.retry(t)
	assert.Equal(t, 1, current.Attempt)
	assertRefused(t, f.cp.PrepareTestsAgain(f.user, &second), "conflict")
	other := current
	other.TargetID = "tgt-other"
	assertRefused(t, f.cp.PrepareTestsAgain(f.user, &other), "conflict")
	assert.Equal(t, failedAgain, mustOpenBuildFile(t, f.cp).TestWriter,
		"neither the first failure's click nor another target's authorizes the second failure")

	_, err = f.cp.PauseBuild(f.user, &genhighbay.PauseBuildPayload{TargetID: current.TargetID})
	require.NoError(t, err)
	step, recovery := f.preparation(t)
	assert.Equal(t, genhighbay.TestPreparationNextKindResumeFirst, recovery.Next.Kind())
	assert.Equal(t, stepResumeThenPrepare, step)
	err = f.cp.PrepareTestsAgain(f.user, &current)
	assertRefused(t, err, "conflict")
	assert.EqualError(t, err, "Nothing changed. "+stepResumeThenPrepare)
	assert.Equal(t, failedAgain, mustOpenBuildFile(t, f.cp).TestWriter, "a paused build is not retried")

	f.unpause(t)
	assert.Equal(t, current, f.retry(t))
	require.NoError(t, f.cp.PrepareTestsAgain(f.user, &current))
	assert.Equal(t, 2, mustOpenBuildFile(t, f.cp).TestWriter.Attempt)
	f.fail(nil, nil)
	outcome, err = f.read(t)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, outcome.Work.Kind(), "the Tester gets its assignment")
	assert.True(t, mustOpenBuildFile(t, f.cp).TestWriter.Read)
}

// TestTheTesterReadsAPreparationFailureThroughItsTool reads a failure to
// prepare the tests, before the first report, through the Tester's MCP tool
// and decodes it with the generated tool reader, which accepts report 0. The
// owner's prepare_tests_again route then admits the attempt shown once.
func TestTheTesterReadsAPreparationFailureThroughItsTool(t *testing.T) {
	t.Parallel()
	f := newPreparationFixture(t, Options{})
	f.fail(fmt.Errorf("%w: create design evaluator workspace: permission denied", testwriter.ErrGeneration), nil)
	srv := httptest.NewServer(NewHTTPHandler(f.cp, fixtureCredentials(map[string]Principal{
		"user":  {ID: "alice@example.com", CallerID: "user", Kind: CallerUser},
		"tests": {ID: "alice@example.com", CallerID: "tests", Kind: CallerTestWriter},
	})))
	t.Cleanup(srv.Close)
	failure, raw := mcpToolCall(t, srv.URL, "tests", "get_test_writer_assignment", `{}`)
	require.Empty(t, failure)
	result, err := genhighbaytools.UnmarshalGetTestWriterAssignmentResult(raw)
	require.NoError(t, err, "the generated tool reader accepts a failure before the first report")
	stopped, ok := result.Work.AsCouldNotRun()
	require.True(t, ok, "work is %s", result.Work.Kind())
	assert.Zero(t, stopped.Report)
	assert.Equal(t, stepPrepareAgain, stopped.Step)
	path := "/build/target/" + string(f.retry(t).TargetID) + "/tests/prepare-again"
	status, body := httpCall(t, srv.URL, "user", http.MethodPost, path, `{"attempt":0}`)
	assert.Equal(t, http.StatusNoContent, status, body)
	status, body = httpCall(t, srv.URL, "user", http.MethodPost, path, `{"attempt":0}`)
	assert.Equal(t, http.StatusConflict, status, body)
	assert.Equal(t, 1, mustOpenBuildFile(t, f.cp).TestWriter.Attempt)
}

// TestAnEarlierVersionsPreparationFailureStaysReadable reads a failure an
// earlier Highbay version saved before the first report, with its own step
// and no repair. The build still loads and keeps its reason. get_build
// offers no recovery and does not present the saved step as the current
// one. prepare_tests_again refuses the current failure with the step every
// view shows, and a stale attempt as no longer current. A later save, here
// the owner's pause, carries the failure forward beside the Builder's
// progress saved since, and both stay readable.
func TestAnEarlierVersionsPreparationFailureStaysReadable(t *testing.T) {
	t.Parallel()
	f := newPreparationFixture(t, Options{})
	f.fail(fmt.Errorf("%w: create design evaluator workspace: permission denied", testwriter.ErrGeneration), nil)
	_, err := f.read(t)
	require.NoError(t, err)
	const savedStep = "Fix the design compiler's folder, then ask the Tester to report again."
	f.cp.mu.Lock()
	saved, found, err := f.cp.cards.loadOpenBuild()
	if err == nil && found {
		saved.TestWriter.Repair, saved.TestWriter.Step = "", savedStep
		checkedAt, passed := time.Date(2026, time.December, 20, 10, 0, 0, 0, time.UTC), true
		saved.Builder = builderAssignment{Read: true, LastCheckPassed: &passed, LastCheckAt: &checkedAt}
		err = f.cp.cards.saveOpenBuild(saved)
	}
	f.cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, found)

	build := mustStartedBuild(t, f.cp, f.user, "chg")
	failure, ok := build.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, saved.TestWriter.Reason, failure.Reason, "the earlier failure keeps its evidence")
	assert.Equal(t, stepEarlierVersionPreparation, failure.Step)
	assert.Equal(t, nextActorUser, failure.NextActor)
	assert.Nil(t, failure.Preparation, "no recovery is offered for it")
	target := genhighbay.BuildTargetID(reportIdentityOf(saved).Target)
	err = f.cp.PrepareTestsAgain(f.user, &genhighbay.PrepareTestsAgainPayload{TargetID: target})
	assertRefused(t, err, "conflict")
	assert.EqualError(t, err, "Nothing changed. "+stepEarlierVersionPreparation)
	err = f.cp.PrepareTestsAgain(f.user, &genhighbay.PrepareTestsAgainPayload{TargetID: target, Attempt: 1})
	assert.EqualError(t, err, "Nothing changed. This failure is no longer the build's current one.")
	assert.Equal(t, savedStep, mustOpenBuildFile(t, f.cp).TestWriter.Step)

	_, err = f.cp.PauseBuild(f.user, &genhighbay.PauseBuildPayload{TargetID: target})
	require.NoError(t, err)
	reloaded := mustOpenBuildFile(t, f.cp)
	assert.True(t, reloaded.Paused)
	assert.Equal(t, saved.TestWriter, reloaded.TestWriter, "the pause's save carries the failure forward")
	assert.Equal(t, saved.Builder, reloaded.Builder)
	build = mustStartedBuild(t, f.cp, f.user, "chg")
	failure, ok = build.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, saved.TestWriter.Reason, failure.Reason)
	assert.Nil(t, failure.Preparation)
	require.NotNil(t, build.Builder.LastCheckPassed)
	assert.True(t, build.Builder.Read && *build.Builder.LastCheckPassed, "the Builder's progress shows beside it")
}

// TestConfirmingAPreparationsStopPreparesAgain makes a preparation end
// without Highbay confirming that its Go commands stopped. Highbay keeps the
// operation and its files, and the paused check notice says confirming
// prepares the tests. While the build is paused, the confirmation is
// refused and nothing changes, and every view says to resume first, also
// after a confirmation whose file cleanup failed. After the owner resumes
// and confirms, the Tester gets its assignment again as the next attempt.
// When that attempt stops the same way, the first operation's confirmation
// does not confirm the second.
func TestConfirmingAPreparationsStopPreparesAgain(t *testing.T) {
	t.Parallel()
	f := newPreparationFixture(t, Options{})
	f.fail(fmt.Errorf("%w: %w", testwriter.ErrGeneration, unconfirmedTesterFixtureError()), nil)
	_, err := f.read(t)
	require.NoError(t, err)
	step, recovery := f.preparation(t)
	assert.Equal(t, stepConfirmTesterCheckStop, step)
	stopped, ok := recovery.Next.AsConfirmStopped()
	require.True(t, ok, "next is %s", recovery.Next.Kind())
	notice := f.testerRecovery(t)
	require.NotNil(t, notice)
	assert.Equal(t, stopped.OpID, notice.OpID)
	assert.Zero(t, notice.ReportNumber)
	assert.Equal(t, confirmationPrepareTests, notice.Confirmation)
	require.FileExists(t, filepath.Join(f.cp.testerCheckDir(stopped.OpID), activeCheckFile))
	confirm := &genhighbay.ConfirmCheckStoppedPayload{OpID: stopped.OpID}

	target := genhighbay.BuildTargetID(reportIdentityOf(mustOpenBuildFile(t, f.cp)).Target)
	_, err = f.cp.PauseBuild(f.user, &genhighbay.PauseBuildPayload{TargetID: target})
	require.NoError(t, err)
	step, recovery = f.preparation(t)
	assert.Equal(t, stepResumeThenConfirm, step)
	assert.Equal(t, genhighbay.TestPreparationNextKindResumeFirst, recovery.Next.Kind())
	assert.Equal(t, confirmationResumeFirst, f.testerRecovery(t).Confirmation)
	// A confirmation whose cleanup failed saves the operation confirmed and
	// keeps its files; confirming again waits for Resume build as well.
	setConfirmed := func(confirmed bool) {
		f.cp.mu.Lock()
		defer f.cp.mu.Unlock()
		state, err := f.cp.cards.loadProjectBuilds()
		if assert.NoError(t, err) {
			state.TesterCheck.Confirmed = confirmed
			assert.NoError(t, f.cp.cards.saveProjectBuilds(state))
		}
	}
	setConfirmed(true)
	step, recovery = f.preparation(t)
	assert.Equal(t, stepResumeThenConfirm, step)
	assert.Equal(t, genhighbay.TestPreparationNextKindResumeFirst, recovery.Next.Kind())
	setConfirmed(false)
	paused := mustOpenBuildFile(t, f.cp).TestWriter
	err = f.cp.ConfirmCheckStopped(f.user, confirm)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "is paused")
	assert.Equal(t, paused, mustOpenBuildFile(t, f.cp).TestWriter)
	require.FileExists(t, filepath.Join(f.cp.testerCheckDir(stopped.OpID), activeCheckFile),
		"the files stay until the owner confirms")

	f.unpause(t)
	assert.Equal(t, confirmationPrepareTests, f.testerRecovery(t).Confirmation)
	require.NoError(t, f.cp.ConfirmCheckStopped(f.user, confirm))
	reissued := mustOpenBuildFile(t, f.cp).TestWriter
	assert.Equal(t, testsAssigned, reissued.State)
	assert.Equal(t, 1, reissued.Attempt)
	assert.False(t, reissued.Read)
	assert.Nil(t, f.testerRecovery(t))
	assert.NoFileExists(t, filepath.Join(f.cp.testerCheckDir(stopped.OpID), activeCheckFile))

	_, err = f.read(t)
	require.NoError(t, err)
	_, recovery = f.preparation(t)
	again, ok := recovery.Next.AsConfirmStopped()
	require.True(t, ok, "next is %s", recovery.Next.Kind())
	require.NotEqual(t, stopped.OpID, again.OpID)
	failedAgain := mustOpenBuildFile(t, f.cp).TestWriter
	assertRefused(t, f.cp.ConfirmCheckStopped(f.user, confirm), "conflict")
	assert.Equal(t, failedAgain, mustOpenBuildFile(t, f.cp).TestWriter)
	require.FileExists(t, filepath.Join(f.cp.testerCheckDir(again.OpID), activeCheckFile),
		"the first click never confirms the second stop")

	require.NoError(t, f.cp.ConfirmCheckStopped(f.user, &genhighbay.ConfirmCheckStoppedPayload{OpID: again.OpID}))
	f.fail(nil, nil)
	outcome, err := f.read(t)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, outcome.Work.Kind())
	assert.Equal(t, 2, mustOpenBuildFile(t, f.cp).TestWriter.Attempt)
}

// unpause clears the saved build's pause, as resume_build does when the
// project has not moved. resume_build itself may accept a successor target,
// whose setup this fixture's build cannot run.
func (f *preparationFixture) unpause(t *testing.T) {
	t.Helper()
	f.cp.mu.Lock()
	saved, found, err := f.cp.cards.loadOpenBuild()
	if err == nil && found {
		saved.Paused = false
		err = f.cp.cards.saveOpenBuild(saved)
	}
	f.cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, found)
}

// testerRecovery returns the workspace's paused check notice, nil when none.
func (f *preparationFixture) testerRecovery(t *testing.T) *genhighbay.TesterCheckRecovery {
	t.Helper()
	workspace, err := f.cp.GetWorkspace(f.user)
	require.NoError(t, err)
	return workspace.TesterCheckRecovery
}

// TestALatePreparationOutcomeNeverOverwritesTheNextAttempt runs the
// Tester's read when a preparation whose commands may still run meets the
// owner's confirmation, which the server accepts once the preparation
// releases its lock and before it saves its outcome. The confirmation
// retires the operation and gives the Tester its assignment again as the
// next attempt. The first Prepare saves that same effect through
// retireTesterConfirmation, because no hook runs between the release and
// the save. The late save refuses to serve the next attempt, so the read
// derives it again and prepares it before serving it, and nothing of the
// earlier attempt is saved over it.
func TestALatePreparationOutcomeNeverOverwritesTheNextAttempt(t *testing.T) {
	t.Parallel()
	f := newPreparationFixture(t, Options{})
	prepared := 0
	var confirmErr error
	f.fail(fmt.Errorf("%w: %w", testwriter.ErrGeneration, unconfirmedTesterFixtureError()), func() {
		prepared++
		if prepared > 1 {
			f.err = nil
			return
		}
		f.cp.mu.Lock()
		defer f.cp.mu.Unlock()
		state, err := f.cp.cards.loadProjectBuilds()
		if err == nil {
			err = f.cp.retireTesterConfirmation(t.Context(), state, confirmationPrepareTests)
		}
		confirmErr = err
	})
	outcome, err := f.read(t)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, outcome.Work.Kind())
	f.mu.Lock()
	confirmed, preparations := confirmErr, prepared
	f.mu.Unlock()
	require.NoError(t, confirmed)
	assert.Equal(t, 2, preparations, "the read prepares the next attempt before serving it")
	next := mustOpenBuildFile(t, f.cp).TestWriter
	assert.Equal(t, testsAssigned, next.State)
	assert.Equal(t, 1, next.Attempt)
	assert.True(t, next.Read)
	assert.True(t, next.CheckedAt.IsZero(), "the earlier attempt's failure is not saved over the next")
}

// TestTesterConfirmationEffect is the one decision of what confirming an
// operation's stop does to the open build: a fresh report for the report it
// checked or one waiting behind it, the assignment again for the preparation
// of the current attempt unless the build is paused, and otherwise only the
// release of the Tester copy.
func TestTesterConfirmationEffect(t *testing.T) {
	t.Parallel()
	build := codecOpenBuild()
	identity := reportIdentityOf(build)
	report := &testerCheckOperation{ID: "op", BuildNumber: build.Number, Report: identity}
	report.Report.Report = 1
	earlierTarget := &testerCheckOperation{ID: "op", BuildNumber: build.Number, Report: report.Report}
	earlierTarget.Report.Target = "tgt-earlier"
	preparing := &testerCheckOperation{ID: "op", BuildNumber: build.Number, Report: identity, Attempt: 2}
	with := func(edit func(*buildFile)) *buildFile {
		b := codecOpenBuild()
		b.TestWriter.Attempt = 2
		edit(&b)
		return &b
	}
	reportFailed := func(b *buildFile) {
		b.ReportNumber = 1
		b.TestWriter = testWriterAssignment{State: testsCouldNotRun, Reason: "Stopped.", Step: "Confirm."}
	}
	cases := []struct {
		name    string
		op      *testerCheckOperation
		current *buildFile
		want    string
	}{
		{"no open build", preparing, nil, confirmationReleaseCopy},
		{"its report could not run", report, with(reportFailed), confirmationFreshReport},
		{"a report waits behind it", preparing, with(func(b *buildFile) {
			b.ReportNumber, b.TestWriter.State = 1, testsReported
		}), confirmationFreshReport},
		{"another target's report could not run", earlierTarget, with(reportFailed), confirmationReleaseCopy},
		{"its report's build was replaced", report, with(func(b *buildFile) { b.Number++ }), confirmationReleaseCopy},
		{"it prepares the current assignment", preparing, with(func(*buildFile) {}), confirmationPrepareTests},
		{"its preparation could not run", preparing, with(func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsCouldNotRun, Reason: "Stopped.", Repair: "none", Attempt: 2}
		}), confirmationPrepareTests},
		{"the build is paused", preparing, with(func(b *buildFile) { b.Paused = true }), confirmationResumeFirst},
		{"a later attempt is current", preparing, with(func(b *buildFile) { b.TestWriter.Attempt = 3 }),
			confirmationReleaseCopy},
		{"the tests were accepted", preparing, with(func(b *buildFile) {
			b.TestWriter = testWriterAssignment{State: testsAccepted, Attempt: 2}
		}), confirmationReleaseCopy},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, testerConfirmationEffect(tc.op, tc.current))
		})
	}
}

// TestDependencyStepNamesTheDownloadEnvironment ties the settings the
// dependency step names to the environment designeval.GoEnv gives
// Highbay's download: it keeps PATH, HOME and Go's module settings and
// leaves out the proxy variable and the SSH agent the step says it does.
func TestDependencyStepNamesTheDownloadEnvironment(t *testing.T) {
	t.Setenv("GOPROXY", "https://proxy.example.test")
	t.Setenv("GOPRIVATE", "example.test/private")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:3128")
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(t.TempDir(), "agent.sock"))
	kept := map[string]bool{}
	for _, entry := range designeval.GoEnv() {
		name, _, _ := strings.Cut(entry, "=")
		kept[name] = true
	}
	for _, name := range []string{"PATH", "HOME", "GOPROXY", "GOPRIVATE"} {
		assert.True(t, kept[name], "%s reaches the download", name)
		assert.Contains(t, stepDependencies, name)
	}
	for _, name := range []string{"HTTPS_PROXY", "SSH_AUTH_SOCK"} {
		assert.False(t, kept[name], "%s does not reach the download", name)
	}
	assert.Contains(t, stepDependencies, "not HTTPS_PROXY or the SSH agent")
	assert.NotContains(t, dependencyDownloadCommand, "$", "the command holds no setting values")
}
