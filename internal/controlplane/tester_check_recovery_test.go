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
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/testwriter"
)

// testerConfirmationRestartCase describes the stopped report and evidence
// left after the owner confirms the check and a filesystem write fails.
type testerConfirmationRestartCase struct {
	name        string
	queued      bool
	keepMarker  bool
	savedStep   string
	replacement bool
	unrelated   bool
}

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
	inUse, err := CheckOperationsInUse(cp.cards.dir)
	require.NoError(t, err)
	require.True(t, inUse, "common recovery must keep the service check's operation")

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
	require.Equal(t, stepTesterReportAgain, failure.Step)
	require.Empty(t, reopened.reports.reported(t.Context()), "confirmation requires a fresh report")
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
		reopened.buildCopyFactory = func(context.Context, string, scaffold.Layout) (buildCopy, error) { return copy, nil }
	}()
	waitForTesterJudgments(t, exporter, 3)
	require.Equal(t, 1, copy.checked(), "startup cannot launch another check")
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
	writer := asCaller("alice@example.com", CallerTestWriter)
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
	_, err = reopened.GetTestWriterAssignment(writer)
	require.NoError(t, err)
	failBuildSync.Store(true)
	_, err = reopened.ReportTestsFinished(writer, payload)
	require.ErrorContains(t, err, "Highbay accepted report 2")
	require.Equal(t, 2, receive(t, checks))
	require.Equal(t, 2, waitForTests(t, reopened, genhighbay.WrittenTestProgressKindNeedsChanges).TestWriter.Report)
}

// TestTesterConfirmationResumesQueuedReport keeps the second report stopped
// while the first check's cleanup fails, then reissues the second report's
// assignment after the owner finishes that exact operation. It also reopens
// a saved confirmation for the checked report or a newer queued report.
func TestTesterConfirmationResumesQueuedReport(t *testing.T) {
	for _, tc := range []testerConfirmationRestartCase{
		{name: "queued report", queued: true},
		{name: "interrupted confirmation of checked report", keepMarker: true, savedStep: stepTesterReportAgain},
		{name: "interrupted confirmation of queued report", queued: true, savedStep: stepTesterReportAgain},
		{name: "unrelated stopped verdict", savedStep: "Check the project's Go environment.", unrelated: true},
		{name: "replacement build", savedStep: stepTesterReportAgain, replacement: true, unrelated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testTesterConfirmationAfterRestart(t, tc)
		})
	}
}

// testTesterConfirmationAfterRestart saves a confirmed stop while evidence
// cleanup fails. A new server must recover only work owed by that operation.
func testTesterConfirmationAfterRestart(t *testing.T, scenario testerConfirmationRestartCase) {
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
	reportNumber := 1
	if scenario.queued {
		reportTests(t, cp, revision)
		receive(t, firstStarted)
		reportNumber = 2
	}
	submitted, err := cp.ReportTestsFinished(writer, payload)
	require.NoError(t, err)
	report, ok := submitted.Work.AsReported()
	require.True(t, ok)
	require.Equal(t, reportNumber, report.Report)
	if !scenario.queued {
		receive(t, firstStarted)
	}
	close(finishFirst)
	waitForTesterJudgments(t, exporter, reportNumber)

	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.TesterCheckRecovery)
	require.Equal(t, 1, workspace.TesterCheckRecovery.ReportNumber)
	confirm := &genhighbay.ConfirmCheckStoppedPayload{OpID: workspace.TesterCheckRecovery.OpID}
	dir := cp.testerCheckDir(confirm.OpID)
	failingDirectory, fault := dir, "A disk error interrupted temporary file cleanup"
	if scenario.keepMarker {
		failingDirectory, fault = cp.cards.dir, "A disk error interrupted saving it"
	}
	var failSync atomic.Bool
	failSync.Store(true)
	cp.mu.Lock()
	cp.cards.syncBuildDir = func(open *os.File) error {
		if open.Name() == failingDirectory && failSync.Swap(false) {
			return errors.New("injected check evidence sync failure")
		}
		return open.Sync()
	}
	cp.mu.Unlock()
	require.ErrorContains(t, cp.ConfirmCheckStopped(user, confirm), fault)
	marker := filepath.Join(dir, activeCheckFile)
	if scenario.keepMarker {
		require.FileExists(t, marker)
	} else {
		require.NoFileExists(t, marker)
	}
	if scenario.savedStep != "" {
		// The installed server saved could_not_run and the recovery step
		// before removing evidence. Preserve its exact interrupted record.
		func() {
			cp.mu.Lock()
			defer cp.mu.Unlock()
			state, err := cp.cards.loadProjectBuilds()
			require.NoError(t, err)
			require.True(t, state.TesterCheck.Confirmed)
			state.Current.TestWriter.State = testsCouldNotRun
			state.Current.TestWriter.Step = scenario.savedStep
			if scenario.replacement {
				state.Current.Number++
				state.Current.StartedAt = state.Current.StartedAt.Add(time.Second)
			}
			require.NoError(t, cp.cards.saveProjectBuilds(state))
		}()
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
	if scenario.unrelated {
		require.NoError(t, reopened.ConfirmCheckStopped(user, confirm))
		state, err := reopened.cards.loadProjectBuilds()
		require.NoError(t, err)
		assert.Nil(t, state.TesterCheck)
		assert.Equal(t, testsCouldNotRun, state.Current.TestWriter.State)
		assert.Equal(t, scenario.savedStep, state.Current.TestWriter.Step)
		return
	}
	before := mustStartedBuild(t, reopened, user, payload.ChangeID)
	stopped, ok := before.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, reportNumber, before.TestWriter.Report)
	assert.Equal(t, stepFinishTesterCheckCleanup, stopped.Step)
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
	assert.Equal(t, stepFinishTesterCheckCleanup, stoppedForTester.Step)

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
	assert.Equal(t, reportNumber, assignment.Assignment.Progress.Report)
	assert.Equal(t, payload.CoverageStatements, assignment.Assignment.CoverageStatements)
	recovered, ok := assignment.Assignment.Progress.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, stopped.CheckedAt, recovered.CheckedAt)
	assert.Equal(t, stepTesterReportAgain, recovered.Step)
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
	assert.Equal(t, reportNumber, dropped.Report)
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
