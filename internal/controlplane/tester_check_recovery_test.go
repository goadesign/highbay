// This fixture checks recovery without starting real Go command groups.
package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/testwriter"
)

// TestTesterCopyUsesItsOwnOperationWhileRepositoryCheckIsHeld verifies the
// report checker can use its copy while an earlier check of a different
// resource still owns a separate operation and its files.
func TestTesterCopyUsesItsOwnOperationWhileRepositoryCheckIsHeld(t *testing.T) {
	copy := &standInCopy{check: func(context.Context, int) (testwriter.Verdict, error) {
		return needsChanges("Tighten the test evidence."), nil
	}}
	cp, revision := newReportFixture(t, Options{}, copy)
	repositoryOperation := cp.testerCheckDir(newOperationID())
	require.NoError(t, os.MkdirAll(repositoryOperation, 0o700))
	lock, held, err := lockCheckOperation(repositoryOperation)
	require.NoError(t, err)
	require.False(t, held)
	require.NotNil(t, lock)
	scan := serviceImportScan{
		Outcome: needsDesignInventory, Generation: &serviceImportGeneration{ID: newOperationID(), StartedAt: time.Now().UTC()},
	}
	require.NoError(t, scan.saveLocked(lock))
	require.NoError(t, releaseCheckLock(lock))
	recovered, err := RecoverCheckOperations(cp.cards.dir)
	require.NoError(t, err)
	require.True(t, recovered.InUse, "common recovery must keep the service check's operation")

	readBothAssignments(t, cp)
	reportTests(t, cp, revision)
	waitForTests(t, cp, genhighbay.WrittenTestProgressKindNeedsChanges)
	require.Equal(t, 1, copy.checked(), "the Tester read its own operation and ran its own check")
	saved, err := readServiceImports(repositoryOperation)
	require.NoError(t, err)
	require.Equal(t, scan, saved, "Tester work cannot consume another operation's hold")
}

// TestTesterCheckRetryRejectsEarlierConfirmation verifies that retrying the
// same saved report starts a distinct check and keeps that check's evidence
// until the owner confirms the new operation.
func TestTesterCheckRetryRejectsEarlierConfirmation(t *testing.T) {
	firstStarted, finishFirst := make(chan struct{}), make(chan struct{})
	copy := &standInCopy{check: func(ctx context.Context, call int) (testwriter.Verdict, error) {
		if call == 1 {
			close(firstStarted)
			select {
			case <-finishFirst:
				return needsChanges("Tighten the test evidence."), nil
			case <-ctx.Done():
				return testwriter.Verdict{}, ctx.Err()
			}
		}
		return testwriter.Verdict{}, unconfirmedTesterFixtureError()
	}}
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(), TracerProvider: provider}
	cp, revision := newReportFixture(t, opts, copy)
	readBothAssignments(t, cp)
	user := asCaller("alice@example.com", CallerUser)
	reportTests(t, cp, revision)
	receive(t, firstStarted)
	state, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	require.NotNil(t, state.TesterCheck)
	first := *state.TesterCheck
	dir := cp.testerCheckDir(first.ID)
	require.FileExists(t, filepath.Join(dir, activeCheckFile))

	staging := filepath.Join(cp.cards.dir, openBuildStagingFile)
	require.NoError(t, os.Mkdir(staging, 0o700))
	close(finishFirst)
	waitForTesterJudgments(t, exporter, 1)
	require.NoFileExists(t, filepath.Join(dir, activeCheckFile))
	require.Equal(t, testsReported, mustOpenBuildFile(t, cp).TestWriter.State)
	idle, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Nil(t, idle.TesterCheckRecovery)

	// A temporary evidence read failure can offer confirmation while the
	// report is queued for retry, even though its last check stopped.
	moved := dir + "-moved"
	require.NoError(t, os.Rename(dir, moved))
	require.NoError(t, os.WriteFile(dir, nil, 0o600))
	earlier, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, earlier.TesterCheckRecovery)
	require.Equal(t, first.ID, earlier.TesterCheckRecovery.OpID)
	require.NoError(t, os.Remove(dir))
	require.NoError(t, os.Rename(moved, dir))
	require.NoError(t, os.Remove(staging))

	cp.reportWake <- struct{}{}
	waitForTesterJudgments(t, exporter, 2)
	require.Equal(t, 2, copy.checked())
	require.Equal(t, testsCouldNotRun, mustOpenBuildFile(t, cp).TestWriter.State)
	state, err = cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	require.NotNil(t, state.TesterCheck)
	retry := *state.TesterCheck
	require.Equal(t, first.Report, retry.Report, "retry the saved report without submitting again")
	assert.NotEqual(t, first.ID, retry.ID, "each execution has its own confirmation")
	assert.NotEqual(t, first.StartedAt, retry.StartedAt)
	// While another holder keeps the check's lock, Highbay is still finishing
	// that check: Build offers no confirmation and one is refused. Freeing the
	// lock changes the page version, so a waiting page reads the notice.
	lock, held, err := lockCheckOperation(cp.testerCheckDir(retry.ID))
	require.NoError(t, err)
	require.False(t, held)
	finishing, ok := mustStartedBuild(t, cp, user, "chg").TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, stepTesterCheckFinishing, finishing.Step)
	assert.Equal(t, nextActorHighbay, finishing.NextActor, "nobody else can act while Highbay holds the files")
	busy, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, busy.TesterCheckRecovery)
	err = cp.ConfirmCheckStopped(user, &genhighbay.ConfirmCheckStoppedPayload{OpID: retry.ID})
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "Confirm after the check ends")
	require.NoError(t, releaseCheckLock(lock))
	changed, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: busy.Version})
	require.NoError(t, err)
	assert.NotEqual(t, busy.Version, changed.Version)
	paused, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, paused.TesterCheckRecovery)
	stopped, ok := mustStartedBuild(t, cp, user, "chg").TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, stepConfirmTesterCheckStop, stopped.Step)
	assert.Equal(t, nextActorUser, stopped.NextActor)
	require.NoError(t, cp.Close())

	opts.Team = &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}}
	reopened := newControlPlane(t, opts)
	current, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, current.TesterCheckRecovery)
	require.Equal(t, retry.ID, current.TesterCheckRecovery.OpID, "reopen the same attempt")
	require.Equal(t, retry.StartedAt.Format(time.RFC3339Nano), current.TesterCheckRecovery.StartedAt)
	marker := filepath.Join(reopened.testerCheckDir(retry.ID), activeCheckFile)
	require.FileExists(t, marker)
	assertRefused(t, reopened.ConfirmCheckStopped(user,
		&genhighbay.ConfirmCheckStoppedPayload{OpID: earlier.TesterCheckRecovery.OpID}), "conflict")
	require.FileExists(t, marker, "the older confirmation cannot clear the retry's evidence")
	retained, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, current.TesterCheckRecovery, retained.TesterCheckRecovery)
	require.NoError(t, reopened.ConfirmCheckStopped(user, &genhighbay.ConfirmCheckStoppedPayload{OpID: retry.ID}))
	require.NoFileExists(t, marker)
	resumed := mustStartedBuild(t, reopened, user, "chg")
	failure, ok := resumed.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	require.Equal(t, stepTesterAskedForReport, failure.Step)
	assert.Equal(t, nextActorTestWriter, failure.NextActor, "Highbay gave the Tester its assignment again")
	require.Empty(t, reopened.reports.reported(t.Context()), "confirmation requires a fresh report")
}

// TestStoppedTesterCheckWithoutEvidenceAsksForANewReport covers a stopped
// check whose evidence was removed outside Highbay. Nothing holds the
// Tester's working copy then: no confirmation is offered or accepted, Build
// and the Tester both read that the Tester reports again, and its report is
// admitted.
func TestStoppedTesterCheckWithoutEvidenceAsksForANewReport(t *testing.T) {
	copy := &standInCopy{check: func(_ context.Context, call int) (testwriter.Verdict, error) {
		if call == 1 {
			return testwriter.Verdict{}, unconfirmedTesterFixtureError()
		}
		return needsChanges("Review the fixture's assertion."), nil
	}}
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(), TracerProvider: provider}
	cp, revision := newReportFixture(t, opts, copy)
	readBothAssignments(t, cp)
	reportTests(t, cp, revision)
	waitForTesterJudgments(t, exporter, 1)
	state, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	require.NotNil(t, state.TesterCheck)
	id := state.TesterCheck.ID
	require.NoError(t, os.Remove(filepath.Join(cp.testerCheckDir(id), activeCheckFile)))

	user := asCaller("alice@example.com", CallerUser)
	verdict, ok := mustStartedBuild(t, cp, user, "chg").TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, stepAskTesterReportAgain, verdict.Step)
	assert.Equal(t, nextActorUser, verdict.NextActor)
	page, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, page.TesterCheckRecovery)
	err = cp.ConfirmCheckStopped(user, &genhighbay.ConfirmCheckStoppedPayload{OpID: id})
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "no longer waits for confirmation")
	work, err := cp.GetTestWriterAssignment(asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	stopped, ok := work.Work.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, stepAskTesterReportAgain, stopped.Step)
	reportTests(t, cp, revision)
	assert.Equal(t, 2, waitForTests(t, cp, genhighbay.WrittenTestProgressKindNeedsChanges).TestWriter.Report)
}

// TestTesterCheckRecoveryAfterFailedSave verifies the hold survives a failed
// verdict, another wake, a server restart and a replacement folder. Only a
// durable confirmation followed by a fresh report starts another check.
func TestTesterCheckRecoveryAfterFailedSave(t *testing.T) {
	checks := make(chan int, 2)
	finishFirst := make(chan struct{})
	copy := &standInCopy{check: func(ctx context.Context, call int) (testwriter.Verdict, error) {
		checks <- call
		if call > 1 {
			return needsChanges("Review the fixture's assertion."), nil
		}
		select {
		case <-finishFirst:
			return testwriter.Verdict{}, unconfirmedTesterFixtureError()
		case <-ctx.Done():
			return testwriter.Verdict{}, ctx.Err()
		}
	}}
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(), TracerProvider: provider}
	cp, revision := newReportFixture(t, opts, copy)
	readBothAssignments(t, cp)
	user := asCaller("alice@example.com", CallerUser)
	reportTests(t, cp, revision)
	require.Equal(t, 1, receive(t, checks))
	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Nil(t, before.TesterCheckRecovery, "a running check does not ask for confirmation")
	staging := filepath.Join(cp.cards.dir, openBuildStagingFile)
	require.NoError(t, os.Mkdir(staging, 0o700))
	cp.reportWake <- struct{}{}
	close(finishFirst)
	waitForTesterJudgments(t, exporter, 2)
	require.Equal(t, 1, copy.checked(), "a queued wake cannot launch another check")
	blocked, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, blocked.TesterCheckRecovery, "recover from the evidence when the verdict could not save")
	require.NotEqual(t, before.Version, blocked.Version)
	id := blocked.TesterCheckRecovery.OpID
	require.Equal(t, 1, blocked.TesterCheckRecovery.ReportNumber)
	require.NoError(t, cp.Close())
	require.NoError(t, os.Remove(staging))

	started, release := make(chan struct{}), make(chan struct{})
	hold := &spanHold{name: "highbay.controlplane.check_reported_tests", started: started, release: release}
	hold.armed.Store(true)
	restartedTracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(hold), sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { require.NoError(t, restartedTracer.Shutdown(context.Background())) })
	opts.TracerProvider = restartedTracer
	opts.Team = &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}}
	reopened := newControlPlane(t, opts)
	func() {
		defer close(release)
		receive(t, started)
		reopened.buildCopyFactory = func(context.Context, string) (buildCopy, error) { return copy, nil }
	}()
	waitForTesterJudgments(t, exporter, 3)
	require.Equal(t, 1, copy.checked(), "startup cannot launch another check")
	assert.Equal(t, testsReported, mustOpenBuildFile(t, reopened).TestWriter.State,
		"the report waits for the owner to confirm the earlier check stopped")
	workspace, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, blocked.TesterCheckRecovery, workspace.TesterCheckRecovery)

	copyPath := filepath.Join(opts.WorkspaceDir, testwriter.Folder)
	moved := copyPath + "-moved"
	require.NoError(t, os.Rename(copyPath, moved))
	require.NoError(t, os.Mkdir(copyPath, 0o700))
	require.ErrorIs(t, reopened.requireTesterCopyAvailable(), errTesterCheckHeld)
	require.NoError(t, os.Remove(copyPath))
	require.NoError(t, os.Rename(moved, copyPath))

	confirm := &genhighbay.ConfirmCheckStoppedPayload{OpID: id}
	marker := filepath.Join(reopened.testerCheckDir(id), activeCheckFile)
	require.NoError(t, os.Mkdir(staging, 0o700))
	require.Error(t, reopened.ConfirmCheckStopped(user, confirm))
	_, err = os.Lstat(marker)
	require.NoError(t, err, "a failed confirmation save keeps the active evidence")
	require.NoError(t, os.Remove(staging))

	// The confirmation is readable after the rename, but its failed sync
	// leaves the marker in place. Confirming the same operation retries it.
	var failBuildSync, failEvidenceSync atomic.Bool
	syncFailure := errors.New("injected directory sync failure after publication")
	reopened.mu.Lock()
	reopened.cards.syncBuildDir = func(dir *os.File) error {
		if dir.Name() == reopened.cards.dir && failBuildSync.Swap(false) ||
			dir.Name() == reopened.testerCheckDir(id) && failEvidenceSync.Swap(false) {
			return syncFailure
		}
		return dir.Sync()
	}
	reopened.mu.Unlock()
	failBuildSync.Store(true)
	require.ErrorContains(t, reopened.ConfirmCheckStopped(user, confirm), "A disk error interrupted saving it")
	state, err := reopened.cards.loadProjectBuilds()
	require.NoError(t, err)
	require.NotNil(t, state.TesterCheck)
	require.True(t, state.TesterCheck.Confirmed)
	require.FileExists(t, marker, "the unsynced confirmation leaves the marker intact")
	saveInterruptedTesterConfirmation(t, reopened)
	writer := asCaller("alice@example.com", CallerTestWriter)
	stopped := mustStartedBuild(t, reopened, user, "chg")
	verdict, ok := stopped.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	work, err := reopened.GetTestWriterAssignment(writer)
	require.NoError(t, err)
	stoppedForTester, ok := work.Work.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, stepConfirmTesterCheckAgain, verdict.Step)
	require.Equal(t, stepConfirmTesterCheckAgain, stoppedForTester.Step)
	workspace, err = reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.TesterCheckRecovery)
	require.Equal(t, id, workspace.TesterCheckRecovery.OpID)
	require.ErrorIs(t, reopened.requireTesterCopyAvailable(), errTesterCheckHeld)

	// A directory at the marker path makes the confirmation cleanup fail
	// after its decision is saved without leaving any process running.
	require.NoError(t, os.Remove(marker))
	require.NoError(t, os.Mkdir(marker, 0o700))
	require.Error(t, reopened.ConfirmCheckStopped(user, confirm))
	require.ErrorIs(t, reopened.requireTesterCopyAvailable(), errTesterCheckHeld)
	require.NoError(t, os.Remove(marker))
	require.NoError(t, os.WriteFile(marker, nil, 0o600))
	failEvidenceSync.Store(true)
	require.ErrorContains(t, reopened.ConfirmCheckStopped(user, confirm), "A disk error interrupted temporary file cleanup")
	workspace, err = reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.TesterCheckRecovery, "cleanup is still discoverable after the marker's sync failed")
	require.Equal(t, id, workspace.TesterCheckRecovery.OpID)
	require.ErrorIs(t, reopened.requireTesterCopyAvailable(), errTesterCheckHeld)
	payload := &genhighbay.ReportTestsFinishedPayload{
		ChangeID: "chg", RequestRevision: revision, CoverageStatements: []*genhighbay.TestCoverageStatement{},
	}
	_, err = reopened.ReportTestsFinished(writer, payload)
	assertRefused(t, err, "conflict")
	require.ErrorContains(t, err, "confirm the earlier check again")
	stillHeld, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, workspace.TesterCheckRecovery, stillHeld.TesterCheckRecovery)
	reopened.reports.judge(t.Context(), "chg")
	require.Equal(t, 1, copy.checked(), "confirmation cannot start a queued report")
	require.NoError(t, reopened.ConfirmCheckStopped(user, confirm))
	work, err = reopened.GetTestWriterAssignment(writer)
	require.NoError(t, err)
	assignment, ok := work.Work.AsAssigned()
	require.True(t, ok)
	assert.Equal(t, 1, assignment.Assignment.Progress.Report)
	recovered, ok := assignment.Assignment.Progress.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, verdict.CheckedAt, recovered.CheckedAt)
	assert.Equal(t, stepTesterAskedForReport, recovered.Step)
	failBuildSync.Store(true)
	_, err = reopened.ReportTestsFinished(writer, payload)
	require.ErrorContains(t, err, "Highbay accepted report 2")
	require.Equal(t, 2, receive(t, checks))
	require.Equal(t, 2, waitForTests(t, reopened, genhighbay.WrittenTestProgressKindNeedsChanges).TestWriter.Report)
}

// TestTesterConfirmationResumesQueuedReport keeps the second report stopped
// while the first check's cleanup fails, then reissues the second report's
// assignment after the owner finishes that exact operation, including when
// the installed server saved the verdict before removing the marker.
func TestTesterConfirmationResumesQueuedReport(t *testing.T) {
	t.Run("queued report", func(t *testing.T) { testTesterConfirmationAfterRestart(t, false) })
	t.Run("interrupted confirmation", func(t *testing.T) { testTesterConfirmationAfterRestart(t, true) })
}

// TestTesterCleanupAssignmentMatchesTheConfirmedOperation recognizes a stopped
// verdict an earlier server saved under a confirmed operation from the
// operation and the exact report identity alone, whatever its step says, and
// leaves every other state, operation and report unchanged.
func TestTesterCleanupAssignmentMatchesTheConfirmedOperation(t *testing.T) {
	started := time.Date(2026, time.March, 4, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		update    func(*buildFile, *testerCheckOperation)
		pending   bool
		completed bool
	}{
		{name: "checked report", pending: true},
		{name: "newer queued report", pending: true, update: func(build *buildFile, _ *testerCheckOperation) {
			build.ReportNumber++
		}},
		{name: "any saved step", pending: true, update: func(build *buildFile, _ *testerCheckOperation) {
			build.TestWriter.Step = "Check the project's Go environment."
		}},
		{name: "unconfirmed operation", update: func(_ *buildFile, operation *testerCheckOperation) {
			operation.Confirmed = false
		}},
		{name: "replacement build", update: func(build *buildFile, _ *testerCheckOperation) {
			build.Number++
		}},
		{name: "another change", update: func(build *buildFile, _ *testerCheckOperation) {
			build.ChangeID = "other-change"
		}},
		{name: "another revision", update: func(build *buildFile, _ *testerCheckOperation) {
			build.RequestRevision = "other-revision"
		}},
		{name: "another start", update: func(build *buildFile, _ *testerCheckOperation) {
			build.StartedAt = started.Add(time.Hour)
		}},
		{name: "another target", update: func(_ *buildFile, operation *testerCheckOperation) {
			operation.Report.Target = "earlier-target"
		}},
		{name: "older stopped report", update: func(_ *buildFile, operation *testerCheckOperation) {
			operation.Report.Report++
		}},
		{name: "completed cleanup", completed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build := buildFile{
				Number: 2, ChangeID: "change", RequestRevision: "revision", StartedAt: started, ReportNumber: 1,
				TestWriter: testWriterAssignment{
					State: testsCouldNotRun, Step: interruptedConfirmationStep, Reason: "The check stopped.",
					Read: true, OutcomeRead: true, CheckedAt: started.Add(time.Minute),
				},
			}
			operation := &testerCheckOperation{Confirmed: true, BuildNumber: build.Number, Report: reportIdentityOf(build)}
			if tc.update != nil {
				tc.update(&build, operation)
			}
			if tc.completed {
				operation = nil
			}
			want := build
			if tc.pending {
				want.TestWriter.State = testsAwaitingCheckCleanup
				want.TestWriter.Step = ""
			}
			build.deriveTesterCleanupAssignment(operation)
			assert.Equal(t, want, build)
		})
	}
	for _, state := range []string{
		testsAssigned, testsReported, testsNeedChanges, testsAccepted, testsAwaitingCheckCleanup, testsReadyToResubmit,
	} {
		t.Run(state, func(t *testing.T) {
			build := buildFile{
				Number: 2, ChangeID: "change", RequestRevision: "revision", StartedAt: started, ReportNumber: 1,
				TestWriter: testWriterAssignment{State: state},
			}
			want := build
			build.deriveTesterCleanupAssignment(
				&testerCheckOperation{Confirmed: true, BuildNumber: build.Number, Report: reportIdentityOf(build)})
			assert.Equal(t, want, build)
		})
	}
}

// interruptedConfirmationStep is the step an earlier server saved with the
// stopped verdict before removing the check evidence.
const interruptedConfirmationStep = "The project owner confirmed the earlier commands ended. " +
	"Report the tests again when they are ready."

// saveInterruptedTesterConfirmation stores the stopped verdict and step an
// earlier server saved before removing the check evidence.
func saveInterruptedTesterConfirmation(t *testing.T, cp *ControlPlane) {
	t.Helper()
	cp.mu.Lock()
	defer cp.mu.Unlock()
	state, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	require.NotNil(t, state.TesterCheck)
	require.True(t, state.TesterCheck.Confirmed)
	require.NotNil(t, state.Current)
	state.Current.TestWriter.State = testsCouldNotRun
	state.Current.TestWriter.Step = interruptedConfirmationStep
	require.NoError(t, cp.cards.saveProjectBuilds(state))
}

// testTesterConfirmationAfterRestart saves a confirmed stop while evidence
// cleanup fails. A new server must recover only work owed by that operation.
func testTesterConfirmationAfterRestart(t *testing.T, interrupted bool) {
	t.Helper()
	firstStarted, finishFirst := make(chan struct{}), make(chan struct{})
	copy := &standInCopy{check: func(ctx context.Context, call int) (testwriter.Verdict, error) {
		if call > 1 {
			return needsChanges("This report should only run after a fresh submission."), nil
		}
		close(firstStarted)
		select {
		case <-finishFirst:
			return testwriter.Verdict{}, unconfirmedTesterFixtureError()
		case <-ctx.Done():
			return testwriter.Verdict{}, ctx.Err()
		}
	}}
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(), TracerProvider: provider,
		Team: &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}},
	}
	cp, revision := newReportFixture(t, opts, copy)
	payload := testerConfirmationReport(t, cp, revision)
	readBothAssignments(t, cp)
	user := asCaller("alice@example.com", CallerUser)
	writer := asCaller("alice@example.com", CallerTestWriter)
	reportTests(t, cp, revision)
	receive(t, firstStarted)
	submitted, err := cp.ReportTestsFinished(writer, payload)
	require.NoError(t, err)
	report, ok := submitted.Work.AsReported()
	require.True(t, ok)
	require.Equal(t, 2, report.Report)
	close(finishFirst)
	waitForTesterJudgments(t, exporter, 2)

	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.TesterCheckRecovery)
	require.Equal(t, 1, workspace.TesterCheckRecovery.ReportNumber)
	confirm := &genhighbay.ConfirmCheckStoppedPayload{OpID: workspace.TesterCheckRecovery.OpID}
	dir := cp.testerCheckDir(confirm.OpID)
	cp.mu.Lock()
	cp.cards.syncBuildDir = func(open *os.File) error {
		if open.Name() == dir {
			return errors.New("injected check evidence sync failure")
		}
		return open.Sync()
	}
	cp.mu.Unlock()
	require.ErrorContains(t, cp.ConfirmCheckStopped(user, confirm), "A disk error interrupted temporary file cleanup")
	require.NoFileExists(t, filepath.Join(dir, activeCheckFile))
	if interrupted {
		saveInterruptedTesterConfirmation(t, cp)
	}
	require.NoError(t, cp.Close())

	// Restart while the confirmation remains saved but cleanup still owns
	// the copy. Neither the old check nor a wake may judge the stopped report.
	reopened := newControlPlane(t, opts)
	workspace, err = reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.TesterCheckRecovery)
	assert.Equal(t, confirm.OpID, workspace.TesterCheckRecovery.OpID)
	require.Equal(t, 1, workspace.TesterCheckRecovery.ReportNumber)
	before := mustStartedBuild(t, reopened, user, payload.ChangeID)
	stopped, ok := before.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, 2, before.TestWriter.Report)
	assert.Equal(t, stepConfirmTesterCheckAgain, stopped.Step)
	_, err = reopened.ReportTestsFinished(writer, payload)
	assertRefused(t, err, "conflict")
	old, err := reopened.assignmentGenerations(t.Context())
	require.NoError(t, err)
	var stoppedNotice AssignmentGeneration
	for generation := range old.Generations {
		if generation.Role == "test_writer" {
			stoppedNotice = generation
		}
	}
	require.NotEmpty(t, stoppedNotice.Generation)
	assert.False(t, stoppedNotice.Owed())
	assert.Empty(t, reopened.reports.reported(t.Context()), "a blocked cleanup leaves no report to check")
	stoppedWork, err := reopened.GetTestWriterAssignment(writer)
	require.NoError(t, err)
	stoppedForTester, ok := stoppedWork.Work.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, stepConfirmTesterCheckAgain, stoppedForTester.Step)

	require.NoError(t, reopened.ConfirmCheckStopped(user, confirm))
	ready, err := reopened.assignmentGenerations(t.Context())
	require.NoError(t, err)
	var resumed []AssignmentGeneration
	for generation := range ready.Generations {
		if generation.Role == "test_writer" {
			resumed = append(resumed, generation)
		}
	}
	require.Len(t, resumed, 1)
	assert.Equal(t, AssignmentUnreadWork, resumed[0].Delivery)
	assert.NotEqual(t, stoppedNotice.Generation, resumed[0].Generation)
	stale := *payload
	stale.CoverageStatements = []*genhighbay.TestCoverageStatement{}
	_, err = reopened.ReportTestsFinished(writer, &stale)
	assertRefused(t, err, "assignment_unread")
	assert.Empty(t, reopened.reports.reported(t.Context()), "the assignment requires a fresh report")
	assert.Equal(t, 1, copy.checked(), "only report 1 was sent to the checker")
	read, cancel := context.WithTimeout(writer, 5*time.Second)
	defer cancel()
	work, err := reopened.GetTestWriterAssignment(read)
	require.NoError(t, err)
	assignment, ok := work.Work.AsAssigned()
	require.True(t, ok)
	assert.Equal(t, 2, assignment.Assignment.Progress.Report)
	assert.Equal(t, payload.CoverageStatements, assignment.Assignment.CoverageStatements)
	recovered, ok := assignment.Assignment.Progress.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, stopped.CheckedAt, recovered.CheckedAt)
	assert.Equal(t, stepTesterAskedForReport, recovered.Step)
	opened, err := reopened.assignmentGenerations(t.Context())
	require.NoError(t, err)
	var openedNotices []AssignmentGeneration
	for generation := range opened.Generations {
		if generation.Role == "test_writer" {
			openedNotices = append(openedNotices, generation)
		}
	}
	require.Len(t, openedNotices, 1)
	assert.Equal(t, AssignmentOpenedWork, openedNotices[0].Delivery)
	assert.Equal(t, resumed[0].Generation, openedNotices[0].Generation, "the read keeps its existing generation")

	_, err = reopened.DropBuild(user, &genhighbay.DropBuildPayload{
		ChangeID: payload.ChangeID, StartedAt: before.StartedAt,
	})
	require.NoError(t, err)
	work, err = reopened.GetTestWriterAssignment(read)
	require.NoError(t, err)
	dropped, ok := work.Work.AsDropped()
	require.True(t, ok, "reading the resumed assignment does not acknowledge a later drop")
	assert.Equal(t, 2, dropped.Report)
}

// TestTesterCheckRecoveryAfterDrop shows the exact recovery in Project after
// the build no longer accepts work, and confirms it without starting a build.
func TestTesterCheckRecoveryAfterDrop(t *testing.T) {
	copy := &standInCopy{check: failing(unconfirmedTesterFixtureError())}
	cp, revision := newReportFixture(t, Options{}, copy)
	readBothAssignments(t, cp)
	admissionPublished := make(chan struct{}, 1)
	var failAdmission, failVerdict, failRetirement atomic.Bool
	failAdmission.Store(true)
	failVerdict.Store(true)
	cp.mu.Lock()
	cp.cards.syncBuildDir = func(dir *os.File) error {
		if dir.Name() != cp.cards.dir {
			return dir.Sync()
		}
		state, err := cp.cards.loadProjectBuilds()
		if err != nil {
			return err
		}
		if state.TesterCheck == nil && failRetirement.Swap(false) {
			return errors.New("injected directory sync failure after retirement rename")
		}
		if state.TesterCheck != nil && state.Current != nil {
			switch state.Current.TestWriter.State {
			case testsReported:
				if failAdmission.Swap(false) {
					admissionPublished <- struct{}{}
					return errors.New("injected directory sync failure after admission rename")
				}
			case testsCouldNotRun:
				if failVerdict.Swap(false) {
					return errors.New("injected directory sync failure after verdict rename")
				}
			}
		}
		return dir.Sync()
	}
	cp.mu.Unlock()
	reportTests(t, cp, revision)
	receive(t, admissionPublished)
	cp.mu.RLock()
	state, err := cp.cards.loadProjectBuilds()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.NotNil(t, state.TesterCheck)
	require.Zero(t, copy.checked(), "a readable admission is not proof that it is durable")
	require.NoDirExists(t, cp.testerCheckDir(state.TesterCheck.ID))
	cp.reportWake <- struct{}{}
	waitForTests(t, cp, genhighbay.WrittenTestProgressKindCouldNotRun)
	require.False(t, failVerdict.Load(), "the visible verdict did not have a successful directory sync")
	user := asCaller("alice@example.com", CallerUser)
	build := mustOpenBuildFile(t, cp)
	_, err = cp.DropBuild(user, &genhighbay.DropBuildPayload{ChangeID: build.ChangeID, StartedAt: verdictTime(build.StartedAt)})
	require.NoError(t, err)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Nil(t, workspace.OpenBuild)
	require.NotNil(t, workspace.TesterCheckRecovery)
	require.Equal(t, build.Number, workspace.TesterCheckRecovery.BuildNumber)
	failRetirement.Store(true)
	err = cp.ConfirmCheckStopped(user, &genhighbay.ConfirmCheckStoppedPayload{
		OpID: workspace.TesterCheckRecovery.OpID,
	})
	var fault *goa.ServiceError
	require.ErrorAs(t, err, &fault)
	require.True(t, fault.Fault)
	require.Contains(t, fault.Message, "The Tester's working copy is available again")
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Nil(t, workspace.OpenBuild)
	require.Nil(t, workspace.TesterCheckRecovery)
	require.NoError(t, cp.requireTesterCopyAvailable())
	require.Equal(t, 1, copy.checked())
}

// unconfirmedTesterFixtureError models a command group whose exit is unknown.
func unconfirmedTesterFixtureError() error {
	return &procgroup.StopError{PGID: 4242, Err: errors.New("the simulated command group did not exit")}
}

// waitForTesterJudgments waits for the worker to finish processing each wake.
func waitForTesterJudgments(t *testing.T, exporter *tracetest.InMemoryExporter, want int) {
	t.Helper()
	require.Eventually(t, func() bool {
		count := 0
		for _, span := range exporter.GetSpans() {
			if span.Name == "highbay.controlplane.check_reported_tests" {
				count++
			}
		}
		return count >= want
	}, 10*time.Second, 10*time.Millisecond)
}
