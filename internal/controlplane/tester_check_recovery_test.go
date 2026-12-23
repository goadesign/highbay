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

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/testwriter"
)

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
	require.ErrorContains(t, reopened.ConfirmCheckStopped(user, confirm), "recorded your confirmation")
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
	require.ErrorContains(t, reopened.ConfirmCheckStopped(user, confirm), "Your confirmation is saved")
	workspace, err = reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.TesterCheckRecovery, "cleanup is still discoverable after the marker's sync failed")
	require.Equal(t, id, workspace.TesterCheckRecovery.OpID)
	require.ErrorIs(t, reopened.requireTesterCopyAvailable(), errTesterCheckHeld)
	writer := asCaller("alice@example.com", CallerTestWriter)
	payload := &genhighbay.ReportTestsFinishedPayload{
		ChangeID: "chg", RequestRevision: revision, CoverageStatements: []*genhighbay.TestCoverageStatement{},
	}
	failEvidenceSync.Store(true)
	_, err = reopened.ReportTestsFinished(writer, payload)
	require.ErrorContains(t, err, "could not make test check cleanup durable")
	reopened.reports.judge(t.Context(), "chg")
	require.Equal(t, 1, copy.checked(), "confirmation cannot start a queued report")
	failBuildSync.Store(true)
	_, err = reopened.ReportTestsFinished(writer, payload)
	require.ErrorContains(t, err, "recorded report 2 in this server")
	require.Equal(t, 2, receive(t, checks))
	require.Equal(t, 2, waitForTests(t, reopened, genhighbay.WrittenTestProgressKindNeedsChanges).TestWriter.Report)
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
	require.Contains(t, fault.Message, "released the Tester copy")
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
