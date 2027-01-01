// This file tests how a saved dependency check resumes after its server
// stopped, how a check whose Go commands were never confirmed stopped holds
// every other check, and how the owner's confirmation releases it.
package controlplane

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/testmodule"
)

// savedDependencyCheck is a project server with a dependency check saved as
// checking for its checkout, as an earlier run of the server left it.
type savedDependencyCheck struct {
	opts    Options
	cp      *ControlPlane
	user    context.Context
	repo    string
	insp    repoclass.Inspection
	target  adoptionTarget
	pending adoptionDependencies
	// dir is the pending check's operation folder.
	dir string
}

// dependencyResultShutdown stops the fixture after the helper returns its
// verdict, before the server saves the dependency check result.
type dependencyResultShutdown struct {
	*tracetest.SpanRecorder
	cancel context.CancelFunc
}

// OnEnd cancels only the server that received this dependency check.
func (s dependencyResultShutdown) OnEnd(span sdktrace.ReadOnlySpan) {
	if span.Name() == "highbay.controlplane.check_design_dependencies" {
		s.cancel()
	}
}

// dependencyCheckStart is the start time the fixtures save with the check.
var dependencyCheckStart = time.Date(2026, 12, 21, 14, 2, 0, 0, time.UTC)

// TestSavedDependencyCheckResumesOnlyWhenItsGoCommandsStopped covers a check
// an earlier run of the server left checking. While a helper from that run
// still holds the check's folder, the check keeps the slot, so no request on
// any commit starts a check; once the helper exits, the request saved on the
// current checkout starts its own check. A folder whose Go commands were never
// confirmed stopped saves cleanup_failed without starting Go and keeps the
// slot, whatever is checked out.
func TestSavedDependencyCheckResumesOnlyWhenItsGoCommandsStopped(t *testing.T) {
	t.Run("a helper still holds the folder", func(t *testing.T) {
		checkGo, bin := newFakeEvaluatorGo(t)
		s := newSavedDependencyCheck(t, checkGo.checkHelper(t))
		fd := holdOperationFolder(t, s.dir)
		s.restart(t)
		// The resumed check runs the controlled Go, first on PATH only after
		// the fixture resolved its module with the developer's.
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

		assert.Equal(t, s.pending.OpID, s.slot())
		saved := s.load(t)
		assert.Equal(t, s.pending, *saved.Dependencies)
		reading, err := s.cp.readWorkspaceAdoption(s.user)
		shown := reading.adoption
		require.NoError(t, err)
		assert.EqualValues(t, "checking_design_dependencies", shown.NextAction)
		if assert.NotNil(t, shown.RunningCheck) {
			assert.Equal(t, s.pending.OpID, shown.RunningCheck.OpID)
			_, unobserved := shown.RunningCheck.Progress.AsUnobserved()
			assert.True(t, unobserved, "this server cannot follow the earlier check")
		}
		assertRefusalSays(t, s.cp.StopRepositoryCheck(s.user, &genhighbay.StopRepositoryCheckPayload{
			OpID: s.pending.OpID,
		}), "conflict", "it started before this Highbay server started")
		assert.Empty(t, s.load(t).Stopped, "the refusal records no owner stop")
		// A request saved meanwhile waits for the held check.
		assert.EqualValues(t, "queued", s.saveRequest(t, s.target.Commit, "5c1d6e0b-2f9e-4a37-9d63-2b0f61c4a8e1").Delivery.State)

		// The earlier helper exits.
		require.NoError(t, unix.Close(fd))
		s.cp.work.wait(checkWork)
		resumed := s.load(t).Dependencies
		require.NotNil(t, resumed)
		assert.NotEqual(t, s.pending.OpID, resumed.OpID, "the request starts the check afresh")
		assert.Equal(t, "failed", resumed.State, "the controlled Go cannot list the module graph")
		assert.Equal(t, "Highbay couldn’t load this commit’s Go dependencies. "+
			"Check that Go can load them on the machine running Highbay.",
			resumed.Message)
	})
	t.Run("a helper still holds the folder of another commit", func(t *testing.T) {
		checkGo, bin := newFakeEvaluatorGo(t)
		s := newSavedDependencyCheck(t, checkGo.checkHelper(t))
		fd := holdOperationFolder(t, s.dir)
		later := s.advance(t)
		s.restart(t)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

		// The later commit's request waits without replacing the held record.
		assert.EqualValues(t, "queued", s.saveRequest(t, later, "8d0e2a47-6b13-4c9f-a521-3e7f90b1d6c4").Delivery.State)
		assert.Equal(t, s.pending.OpID, s.slot())
		assert.Equal(t, s.pending, *s.load(t).Dependencies)

		require.NoError(t, unix.Close(fd))
		s.cp.work.wait(checkWork)
		resumed := s.load(t).Dependencies
		require.NotNil(t, resumed)
		assert.Equal(t, later, resumed.Target.Commit, "the current checkout's request gets its turn")
		assert.NotEqual(t, s.pending.OpID, resumed.OpID)
		assert.Equal(t, "failed", resumed.State)
	})
	t.Run("a helper still holds the folder, then exits without confirming", func(t *testing.T) {
		s := newSavedDependencyCheck(t, func() *exec.Cmd {
			t.Error("the check started a helper while its earlier Go commands may still run")
			return exec.Command("false")
		})
		fd := holdOperationFolder(t, s.dir)
		require.NoError(t, os.WriteFile(filepath.Join(s.dir, activeCheckFile), nil, 0o600))
		s.restart(t)
		assert.EqualValues(t, "queued", s.saveRequest(t, s.target.Commit, "0b7e4c19-3d2a-4f86-a9e5-6c1f08d3b247").Delivery.State)

		require.NoError(t, unix.Close(fd))
		s.cp.work.wait(checkWork)
		stuck := s.pending
		stuck.State = "cleanup_failed"
		assert.Equal(t, stuck, *s.load(t).Dependencies)
		assert.Equal(t, s.pending.OpID, s.slot())
		assert.FileExists(t, filepath.Join(s.dir, activeCheckFile))
	})
	t.Run("the folder never confirmed its Go commands stopped", func(t *testing.T) {
		s := newSavedDependencyCheck(t, func() *exec.Cmd {
			t.Error("the check started a helper while its earlier Go commands may still run")
			return exec.Command("false")
		})
		markOperationActive(t, s.dir)
		later := s.advance(t)
		s.restart(t)

		stuck := s.pending
		stuck.State = "cleanup_failed"
		assert.Equal(t, stuck, *s.load(t).Dependencies)
		assert.Equal(t, s.pending.OpID, s.slot())
		// A request on the later commit waits and cannot replace the record.
		assert.EqualValues(t, "queued", s.saveRequest(t, later, "f3a9c1d2-7e48-4b05-8c6a-91d2e4b7a035").Delivery.State)
		s.cp.work.wait(checkWork)
		assert.Equal(t, stuck, *s.load(t).Dependencies)
		overview, err := s.cp.GetWorkspace(s.user)
		require.NoError(t, err)
		assert.EqualValues(t, "confirm_check_stopped", overview.Adoption.NextAction)
		// The later commit's own step, its dependency check, admits a request.
		assert.Equal(t, &genhighbay.UnconfirmedCheck{
			OpID: s.pending.OpID, Check: stoppedDependencies, Commit: s.target.Commit, ModulePath: s.target.Module,
			StartedAt: "2026-12-21T14:02:00Z", AcceptsRequests: true,
		}, overview.Adoption.UnconfirmedCheck)
		// Saving or retrying a request never clears it, on either commit.
		s.cp.mu.Lock()
		err = s.cp.acceptDesignCheckRetry(&briefDelivery{DesignTarget: &s.target})
		s.cp.mu.Unlock()
		require.NoError(t, err)
		assert.Equal(t, stuck, *s.load(t).Dependencies)
		// Another restart leaves it for the person.
		s.restart(t)
		assert.Equal(t, stuck, *s.load(t).Dependencies)
		assert.Equal(t, s.pending.OpID, s.slot())
		assert.FileExists(t, filepath.Join(s.dir, activeCheckFile))
	})
}

// TestDependencyCheckWhoseGoCommandsMayStillRunWaitsForThePerson verifies
// that a check whose helper ended while the check's folder still says its Go
// commands may be running saves cleanup_failed and keeps the slot, even while
// the server shuts down, after the checkout moved or when the save is
// published but not flushed, so no check starts until the owner confirms.
// Nothing retries a published save: the owner's confirmation alone frees the
// slot, and a later pass could free the slot of the check the owner started
// next.
func TestDependencyCheckWhoseGoCommandsMayStillRunWaitsForThePerson(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before func(t *testing.T, s *savedDependencyCheck)
		// flushErr is what the check's finish returns: nil, or the flush
		// failure of a published save.
		flushErr error
	}{
		{name: "while serving", before: func(*testing.T, *savedDependencyCheck) {}},
		{name: "while the server shuts down", before: func(_ *testing.T, s *savedDependencyCheck) { s.cp.cancelServer() }},
		{name: "after the checkout moved", before: func(t *testing.T, s *savedDependencyCheck) { s.advance(t) }},
		{name: "whose save is not flushed", before: func(t *testing.T, s *savedDependencyCheck) {
			// A retry left scheduled would still wait when the checks settle.
			s.cp.dependencyRecoveryRetry = time.Hour
			failAdoptionFlushes(t, s.cp, everyAdoption)
		}, flushErr: syscall.EIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newCrashedDependencyCheck(t)
			tc.before(t, &s)

			err := s.cp.finishAdoptionDependencyCheck(s.user, s.insp, s.pending)
			require.ErrorIs(t, err, tc.flushErr)
			settleChecks(t, s.cp)
			stuck := s.pending
			stuck.State = "cleanup_failed"
			assert.Equal(t, stuck, *s.load(t).Dependencies)
			assert.Equal(t, s.pending.OpID, s.slot())
			assert.FileExists(t, filepath.Join(s.dir, activeCheckFile))
		})
	}
}

// TestUnconfirmedDependencyCheckIsSavedOnceStorageRecovers covers a check
// whose cleanup_failed save is refused before it is published: it keeps the
// slot and reads as running, and once the card store accepts writes again the
// running server saves it and asks for the owner's confirmation, without a
// restart. A save that is published but not flushed settles the check as a
// flushed one does, also when startup found the check: the owner can confirm
// from then on, so no later pass may act on the slot.
func TestUnconfirmedDependencyCheckIsSavedOnceStorageRecovers(t *testing.T) {
	t.Run("while serving", testUnconfirmedDependencyCheckSavedWhileServing)
	for _, check := range []string{"dependency check", "baseline"} {
		t.Run("a "+check+" found at startup and saved without a flush", func(t *testing.T) {
			s := newSavedDependencyCheck(t, func() *exec.Cmd {
				t.Error("a check started while the saved check's Go commands may still run")
				return exec.Command("false")
			})
			op := s.pending.OpID
			if check == "baseline" {
				saved := s.load(t)
				op = newOperationID()
				saved.Dependencies, saved.BaselineTarget, saved.BaselineStartedAt = nil, s.target, dependencyCheckStart
				saved.Baseline = &genhighbay.BaselineCheck{
					OpID: op, Commit: s.target.Commit, ModulePath: s.target.Module, State: "running",
				}
				require.NoError(t, s.cp.cards.saveAdoption(saved))
			}
			running := s.load(t)
			markOperationActive(t, filepath.Join(s.cp.checkWorkDir, op))
			// A folder at the staging path refuses each repository setup save
			// before its rename, and no retry falls due during the test.
			staging := filepath.Join(s.cp.cards.dir, adoptionStaging)
			require.NoError(t, os.Mkdir(staging, 0o700))
			s.opts.checkRecoveryRetry = time.Hour
			s.restart(t)
			assert.Equal(t, running, s.load(t), "the check still reads as running")
			assert.Equal(t, op, s.slot())
			// The restarted server reports its own save retry, not a check
			// an earlier server still runs, and refuses Stop for it.
			reading, err := s.cp.readWorkspaceAdoption(s.user)
			shown := reading.adoption
			require.NoError(t, err)
			if assert.NotNil(t, shown.RunningCheck) {
				_, unsaved := shown.RunningCheck.Progress.AsUnsaved()
				assert.True(t, unsaved, "the check reports its unsaved result")
			}
			assertRefusalSays(t, s.cp.StopRepositoryCheck(s.user, &genhighbay.StopRepositoryCheckPayload{OpID: op}),
				"conflict", unsavedCheckMessage)

			// The next pass's save is published but not flushed.
			restore := failAdoptionFlushes(t, s.cp, everyAdoption)
			require.NoError(t, os.Remove(staging))
			settled, err := s.cp.settleSavedDependencyCheck()
			restore()
			assert.ErrorIs(t, err, syscall.EIO)
			assert.True(t, settled, "the owner's confirmation alone frees the slot")
			assert.Equal(t, op, s.slot())
			overview, err := s.cp.GetWorkspace(s.user)
			require.NoError(t, err)
			assert.EqualValues(t, "confirm_check_stopped", overview.Adoption.NextAction)
			if assert.NotNil(t, overview.Adoption.UnconfirmedCheck) {
				assert.Equal(t, op, overview.Adoption.UnconfirmedCheck.OpID)
			}
			assert.Nil(t, overview.Adoption.RunningCheck, "the published save ends the retry")
		})
	}
}

// testUnconfirmedDependencyCheckSavedWhileServing refuses the cleanup_failed
// save of a check that ends while the server runs, then lets the card store
// accept writes again.
func testUnconfirmedDependencyCheckSavedWhileServing(t *testing.T) {
	s := newCrashedDependencyCheck(t)
	require.NoError(t, os.Chmod(s.opts.CardsDir, 0o500))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(s.opts.CardsDir, 0o700)) })

	err := s.cp.finishAdoptionDependencyCheck(s.user, s.insp, s.pending)
	require.ErrorIs(t, err, fs.ErrPermission)
	saved := s.load(t)
	assert.Equal(t, s.pending, *saved.Dependencies, "the check still reads as checking")
	assert.Equal(t, s.pending.OpID, s.slot())
	assert.EqualValues(t, "checking_design_dependencies",
		s.cp.adoptionForDesign(s.insp, s.target, saved, s.slot()).NextAction)

	// On the other checkout, a save refused before publication still keeps
	// the earlier check's slot, and the wait says its result is unsaved. The
	// owner cannot confirm it just yet.
	current := s.advance(t)
	waiting, err := s.cp.GetWorkspace(s.user)
	require.NoError(t, err)
	assert.Equal(t, &current, waiting.Adoption.Repository.Commit)
	assert.EqualValues(t, "wait_for_repository_check", waiting.Adoption.NextAction)
	assert.Nil(t, waiting.Adoption.UnconfirmedCheck)
	require.NotNil(t, waiting.Adoption.RepositoryCheckWait)
	earlier, found := waiting.Adoption.RepositoryCheckWait.Reason.AsUnsavedCheck()
	require.True(t, found, "the wait says the earlier check's result is unsaved")
	assert.Equal(t, &genhighbay.UnsavedEarlierRepositoryCheck{
		Check: "dependencies", Commit: s.target.Commit, ModulePath: s.target.Module, Reason: "storage",
	}, earlier)
	assert.True(t, waiting.Adoption.RepositoryCheckWait.AcceptsRequests)
	// Activity reads the earlier check from its own record, never from the
	// selected checkout's readiness: its result is not saved.
	assert.Nil(t, waiting.Adoption.RunningCheck, "the selected checkout runs no check")
	if shown := projectRepositoryCheck(waiting); assert.NotNil(t, shown) {
		observed, ok := shown.State.AsProgress()
		if assert.True(t, ok, "the check holding the slot reports its progress") {
			assert.Equal(t, stoppedDependencies, observed.Check)
			assert.Equal(t, s.pending.OpID, observed.Observation.OpID)
			_, unsaved := observed.Observation.Progress.AsUnsaved()
			assert.True(t, unsaved, "the check reports its unsaved result")
		}
	}
	_, err = s.cp.RunBaselineCheck(s.user, &genhighbay.RunBaselineCheckPayload{Commit: current})
	assertRefusalSays(t, err, "conflict", "wait for the repository check shown in Discover")
	confirmation := &genhighbay.ConfirmCheckStoppedPayload{OpID: s.pending.OpID}
	assertRefusalSays(t, s.cp.ConfirmCheckStopped(s.user, confirmation), "conflict", "waits for confirmation")

	// The storage fault clears.
	require.NoError(t, os.Chmod(s.opts.CardsDir, 0o700))
	s.cp.work.wait(checkWork)
	stuck := s.pending
	stuck.State = "cleanup_failed"
	assert.Equal(t, stuck, *s.load(t).Dependencies)
	assert.Equal(t, s.pending.OpID, s.slot())
	overview, err := s.cp.GetWorkspace(s.user)
	require.NoError(t, err)
	assert.EqualValues(t, "confirm_check_stopped", overview.Adoption.NextAction)
	require.NotNil(t, overview.Adoption.UnconfirmedCheck)
	assert.Equal(t, s.pending.OpID, overview.Adoption.UnconfirmedCheck.OpID)
	assert.Equal(t, s.target.Commit, overview.Adoption.UnconfirmedCheck.Commit)
	assert.Nil(t, overview.Adoption.RepositoryCheckWait)
	require.NoError(t, s.cp.ConfirmCheckStopped(s.user, confirmation))
	s.cp.work.wait(checkWork)
	resumed, err := s.cp.GetWorkspace(s.user)
	require.NoError(t, err)
	assert.Equal(t, &current, resumed.Adoption.Repository.Commit)
	assert.EqualValues(t, "run_baseline", resumed.Adoption.NextAction)
}

// TestServerWaitsUntilItReadsItsSavedDependencyCheck covers a saved adoption
// the server cannot read at startup. The server starts and saving the owner's
// words stays available, but no repository check starts until a later read
// settles the saved check. That read keeps a check whose Go commands may still
// run waiting for the owner, and with no such check resumes the deferred work
// once: the import scan of the passed baseline and the queued request.
func TestServerWaitsUntilItReadsItsSavedDependencyCheck(t *testing.T) {
	t.Run("a readable check that is still settling keeps the baseline waiting", func(t *testing.T) {
		s := newSavedDependencyCheck(t, func() *exec.Cmd {
			t.Error("a baseline started before its saved check could be settled")
			return exec.Command("false")
		})
		s.opts.checkRecoveryRetry = time.Hour
		current := s.advance(t)
		path := s.unreadableRestart(t)
		require.NoError(t, os.Chmod(path, 0o600))
		saved := s.load(t)

		waiting, err := s.cp.GetWorkspace(s.user)
		require.NoError(t, err)
		assert.Equal(t, &current, waiting.Adoption.Repository.Commit)
		assert.EqualValues(t, "wait_for_repository_check", waiting.Adoption.NextAction)
		require.NotNil(t, waiting.Adoption.RepositoryCheckWait)
		_, found := waiting.Adoption.RepositoryCheckWait.Reason.AsReadingSavedCheck()
		assert.True(t, found)
		assert.Nil(t, waiting.Adoption.UnconfirmedCheck)
		_, err = s.cp.RunBaselineCheck(s.user, &genhighbay.RunBaselineCheckPayload{Commit: current})
		assertRefusalSays(t, err, "conflict", "wait for the repository check shown in Discover")

		settled, err := s.cp.settleSavedDependencyCheck()
		require.NoError(t, err)
		require.True(t, settled)
		assert.Empty(t, s.slot())
		assert.Equal(t, saved, s.load(t), "settling did not change the saved check")
		changed, err := s.cp.WaitForChanges(s.user, &genhighbay.WaitForChangesPayload{Since: waiting.Version})
		require.NoError(t, err)
		assert.NotEqual(t, waiting.Version, changed.Version, "freeing the slot alone wakes Discover")
		resumed, err := s.cp.GetWorkspace(s.user)
		require.NoError(t, err)
		assert.EqualValues(t, "run_baseline", resumed.Adoption.NextAction)
		assert.Nil(t, resumed.Adoption.RepositoryCheckWait)
	})
	t.Run("a check whose Go commands may still run waits for the owner", func(t *testing.T) {
		s := newSavedDependencyCheck(t, func() *exec.Cmd {
			t.Error("a check started before the owner confirmed the saved one ended")
			return exec.Command("false")
		})
		markOperationActive(t, s.dir)
		saved := s.unreadableRestart(t)
		_, err := s.cp.SubmitBrief(s.user, &genhighbay.SubmitBriefPayload{
			SubmissionKey: "6c1f5b0e-8a43-4c1e-9d3a-2b7f0c9e4d11", Brief: "Add an order lookup.",
			Attachments: []*genhighbay.TeamMessageAttachment{},
		})
		require.NoError(t, err, "saving the owner's words does not read the saved check")
		err = s.cp.ConfirmCheckStopped(s.user, &genhighbay.ConfirmCheckStoppedPayload{OpID: s.pending.OpID})
		require.ErrorIs(t, err, fs.ErrPermission, "no confirmation before the check is read")

		require.NoError(t, os.Chmod(saved, 0o600))
		s.cp.work.wait(checkWork)
		assert.Equal(t, "cleanup_failed", s.load(t).Dependencies.State)
		assert.Equal(t, s.pending.OpID, s.slot())
		overview, err := s.cp.GetWorkspace(s.user)
		require.NoError(t, err)
		assert.EqualValues(t, "confirm_check_stopped", overview.Adoption.NextAction)
	})
	t.Run("with no check to wait for, the deferred work resumes once", func(t *testing.T) {
		var started atomic.Int32
		s := newSavedDependencyCheck(t, func() *exec.Cmd {
			started.Add(1)
			return exec.Command("false")
		})
		baseline := genhighbay.BaselineCheck{
			OpID: newOperationID(), State: "passed", Commit: s.target.Commit, ModulePath: s.target.Module,
		}
		adoption := s.load(t)
		adoption.Dependencies, adoption.Baseline, adoption.BaselineTarget = nil, &baseline, s.target
		require.NoError(t, s.cp.cards.saveAdoption(adoption))
		require.True(t, adoption.needsImportScan())
		require.NoError(t, os.Mkdir(filepath.Join(s.cp.checkWorkDir, baseline.OpID), 0o700))
		// Another check holds the slot, so the request waits for its turn.
		s.cp.mu.Lock()
		s.cp.activeAdoptionBaseline = newOperationID()
		s.cp.mu.Unlock()
		s.saveRequest(t, s.target.Commit, "8d2e6c1f-9b54-4d2f-8e4b-3c8a1d0f5e22")

		saved := s.unreadableRestart(t)
		assert.Zero(t, started.Load(), "no check starts before the saved adoption is read")
		require.NoError(t, os.Chmod(saved, 0o600))
		s.cp.work.wait(checkWork)
		assert.NotEqual(t, importScanOutcome(""), s.load(t).ImportScan, "the deferred import scan ran")
		assert.Equal(t, int32(1), started.Load(), "the queued request started its check once")
	})
}

// TestConfirmCheckStoppedReleasesOnlyThatCheck follows the owner from a plain
// Go commit checked out after the dependency check whose Go commands were never
// confirmed stopped. Discover asks for the confirmation there, and only the
// owner's confirmation of that exact check, while no helper holds its folder,
// removes its files and lets the commit take its own next step.
func TestConfirmCheckStoppedReleasesOnlyThatCheck(t *testing.T) {
	s := newCrashedDependencyCheck(t)
	require.NoError(t, s.cp.finishAdoptionDependencyCheck(s.user, s.insp, s.pending))
	require.FileExists(t, filepath.Join(s.dir, checkScratchFile), "the helper left the check's scratch")
	t.Run("a test repair, whose dependency probe runs Go, waits too", func(t *testing.T) {
		bin := realTempDir(t)
		ran := filepath.Join(bin, "ran")
		require.NoError(t, os.WriteFile(filepath.Join(bin, "go"),
			[]byte("#!/bin/sh\n: > "+shellQuoteForTest(ran)+"\nexit 1\n"), 0o700))
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		_, err := s.cp.StartTestRepair(s.user, &genhighbay.StartTestRepairPayload{Commit: s.target.Commit})
		assertRefusalSays(t, err, "conflict", "wait for the repository check shown in Discover")
		assert.NoFileExists(t, ran, "a refused repair runs no Go command")
	})
	adoptionTestGit(t, s.repo, "rm", "-q", "-r", "design")
	writeWorkspaceFiles(t, s.repo, map[string]string{"main.go": "package main\n\nfunc main() {}\n"})
	adoptionTestGit(t, s.repo, "add", "main.go")
	adoptionTestGit(t, s.repo, "commit", "-q", "-m", "Keep only the program")
	plain := genhighbay.RepositoryCommit(adoptionTestGit(t, s.repo, "rev-parse", "HEAD"))
	confirm := func(ctx context.Context, opID string) error {
		return s.cp.ConfirmCheckStopped(ctx, &genhighbay.ConfirmCheckStoppedPayload{OpID: opID})
	}

	overview, err := s.cp.GetWorkspace(s.user)
	require.NoError(t, err)
	require.EqualValues(t, repoclass.ClassGo, overview.Adoption.Repository.Class)
	assert.EqualValues(t, "confirm_check_stopped", overview.Adoption.NextAction)
	require.NotNil(t, overview.Adoption.UnconfirmedCheck)
	assert.Equal(t, s.target.Commit, overview.Adoption.UnconfirmedCheck.Commit)
	_, err = s.cp.RunBaselineCheck(s.user, &genhighbay.RunBaselineCheckPayload{Commit: plain})
	assertRefusalSays(t, err, "unprocessable", "resolve the repository setup shown in Discover")

	stranger := WithPrincipal(t.Context(), Principal{ID: "someone-else", Kind: CallerUser})
	assertRefusalSays(t, confirm(stranger, s.pending.OpID), "forbidden", "only the project owner")
	assertRefusalSays(t, confirm(s.user, newOperationID()), "conflict", "no check with this operation ID")
	fd := holdOperationFolder(t, s.dir)
	assertRefusalSays(t, confirm(s.user, s.pending.OpID), "conflict", "a check helper still holds")
	require.NoError(t, unix.Close(fd))
	assert.FileExists(t, filepath.Join(s.dir, activeCheckFile), "a refused confirmation removes nothing")
	assert.Equal(t, s.pending.OpID, s.slot())

	// The confirmation is published but not flushed: it takes effect, and the
	// owner hears that a restart of the computer could ask again.
	restore := failAdoptionFlushes(t, s.cp, everyAdoption)
	assertRefusalSays(t, confirm(s.user, s.pending.OpID), "fault", "You confirmed the earlier commands stopped")
	s.cp.work.wait(checkWork)
	restore()
	assert.NoFileExists(t, filepath.Join(s.dir, activeCheckFile))
	assert.NoFileExists(t, filepath.Join(s.dir, checkScratchFile))
	unfinished := s.pending
	unfinished.State, unfinished.Message = "failed", "The dependency check did not finish on this commit."
	saved := s.load(t)
	assert.Equal(t, unfinished, *saved.Dependencies)
	assert.Empty(t, s.slot())
	overview, err = s.cp.GetWorkspace(s.user)
	require.NoError(t, err)
	assert.EqualValues(t, "run_baseline", overview.Adoption.NextAction, "the plain Go commit takes its own step")
	assert.Nil(t, overview.Adoption.UnconfirmedCheck)
	// The check's own commit offers the owner's retry.
	onCheckedCommit := s.cp.adoptionForDesign(s.insp, s.target, saved, "")
	assert.EqualValues(t, "retry_design_dependencies", onCheckedCommit.NextAction)
	assert.Equal(t, &genhighbay.DependencyCheck{
		OpID: unfinished.OpID, Commit: s.target.Commit, State: "failed", Message: &unfinished.Message,
	}, onCheckedCommit.DependencyCheck)
	// A page that still shows the confirmation is refused.
	assertRefusalSays(t, confirm(s.user, s.pending.OpID), "conflict", "no check with this operation ID")
}

// TestUnconfirmedCheckAcceptsRequestsWhereTheCheckoutDoes covers the request
// start Discover offers beside the owner's confirmation: exactly where the
// checkout's own step admits a new request, never one that would answer a
// pending service import review.
func TestUnconfirmedCheckAcceptsRequestsWhereTheCheckoutDoes(t *testing.T) {
	unconfirmed := savedAdoption{Dependencies: &adoptionDependencies{
		OpID: newOperationID(), State: "cleanup_failed", StartedAt: dependencyCheckStart,
	}}
	for _, tc := range []struct {
		name, next string
		baseline   *genhighbay.BaselineCheck
		accepts    bool
	}{
		{name: "the checkout can send a request", next: "send_request", accepts: true},
		{name: "the check's own commit", next: "checking_design_dependencies", accepts: true},
		{name: "an untested commit", next: "run_baseline", accepts: true},
		{name: "a baseline saved as running", next: "run_baseline", baseline: &genhighbay.BaselineCheck{State: "running"}},
		{name: "repository blockers", next: "resolve_findings"},
		{name: "a new repository", next: "write_request"},
		{name: "a dependency update", next: "prepare_dependency_update"},
		{name: "a pending service import review", next: "review_service_imports"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp := &ControlPlane{}
			state := &genhighbay.WorkspaceAdoption{NextAction: genhighbay.WorkspaceNextAction(tc.next), Baseline: tc.baseline}
			cp.presentUnconfirmedCheck(state, unconfirmed)
			assert.EqualValues(t, "confirm_check_stopped", state.NextAction)
			require.NotNil(t, state.UnconfirmedCheck)
			assert.Equal(t, tc.accepts, state.UnconfirmedCheck.AcceptsRequests)
			assert.Equal(t, tc.accepts, cp.adoptionAllowsBriefStart(state))
		})
	}
}

// TestConfirmCheckStoppedRefusesAReplacedFolderOrShutdown covers the remaining
// refusals, each leaving the check unconfirmed with its files: a project
// folder replaced since the server opened it, a saved check of another
// folder, and a server shutting down.
func TestConfirmCheckStoppedRefusesAReplacedFolderOrShutdown(t *testing.T) {
	t.Run("the project folder was replaced", func(t *testing.T) {
		s := newUnconfirmedDependencyCheck(t)
		moved := s.repo + "-moved"
		require.NoError(t, os.Rename(s.repo, moved))
		t.Cleanup(func() { require.NoError(t, os.Rename(moved, s.repo)) })
		require.NoError(t, os.Mkdir(s.repo, 0o700))
		t.Cleanup(func() { require.NoError(t, os.Remove(s.repo)) })
		err := s.cp.ConfirmCheckStopped(s.user, &genhighbay.ConfirmCheckStoppedPayload{OpID: s.pending.OpID})
		assertRefusalSays(t, err, "unprocessable", "was replaced or removed")
		assert.Equal(t, "cleanup_failed", s.load(t).Dependencies.State)
		assert.FileExists(t, filepath.Join(s.dir, activeCheckFile))
	})
	t.Run("the check read another folder", func(t *testing.T) {
		s := newUnconfirmedDependencyCheck(t)
		saved := s.load(t)
		elsewhere := *saved.Dependencies
		elsewhere.Target.Directory, elsewhere.Target.Inode = realTempDir(t), s.target.Inode+1
		saved.Dependencies = &elsewhere
		require.NoError(t, s.cp.cards.saveAdoption(saved))
		err := s.cp.ConfirmCheckStopped(s.user, &genhighbay.ConfirmCheckStoppedPayload{OpID: s.pending.OpID})
		assertRefusalSays(t, err, "conflict", "no check with this operation ID")
		assert.Equal(t, "cleanup_failed", s.load(t).Dependencies.State)
		assert.FileExists(t, filepath.Join(s.dir, activeCheckFile))
	})
	t.Run("the server is shutting down", func(t *testing.T) {
		s := newUnconfirmedDependencyCheck(t)
		s.cp.cancelServer()
		err := s.cp.ConfirmCheckStopped(s.user, &genhighbay.ConfirmCheckStoppedPayload{OpID: s.pending.OpID})
		assertRefusalSays(t, err, "unavailable", "shutting down")
		assert.Equal(t, "cleanup_failed", s.load(t).Dependencies.State)
		assert.FileExists(t, filepath.Join(s.dir, activeCheckFile))
	})
	t.Run("the server has not read the check since it started", func(t *testing.T) {
		s := newUnconfirmedDependencyCheck(t)
		// As between restoring access to the saved adoption and the next read.
		s.cp.mu.Lock()
		s.cp.activeAdoptionBaseline = savedCheckUnread
		s.cp.mu.Unlock()
		err := s.cp.ConfirmCheckStopped(s.user, &genhighbay.ConfirmCheckStoppedPayload{OpID: s.pending.OpID})
		assertRefusalSays(t, err, "conflict", "still reading this check's saved state")
		assert.Equal(t, "cleanup_failed", s.load(t).Dependencies.State)
		assert.FileExists(t, filepath.Join(s.dir, activeCheckFile))
	})
}

// TestSavedAdoptionReadErrorsNameTheirCause covers the two ways a saved
// adoption can fail to load once its file exists: only a file Highbay may not
// read asks the owner to restore access, and a file that does not decode says
// so instead. A missing file is no saved setup at all.
func TestSavedAdoptionReadErrorsNameTheirCause(t *testing.T) {
	cp := newControlPlane(t, Options{})
	path := filepath.Join(cp.cards.dir, adoptionFile)
	cp.mu.Lock()
	defer cp.mu.Unlock()
	saved, err := cp.cards.loadAdoption()
	require.NoError(t, err, "a missing file is no saved setup")
	assert.Equal(t, savedAdoption{}, saved)

	require.NoError(t, os.WriteFile(path, []byte("{"), 0o600))
	_, err = cp.cards.loadAdoption()
	assert.ErrorContains(t, err, path+" does not hold a valid saved repository setup")
	assert.NotContains(t, err.Error(), "access")

	require.NoError(t, os.Chmod(path, 0))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(path, 0o600)) })
	_, err = cp.cards.loadAdoption()
	require.ErrorIs(t, err, fs.ErrPermission)
	assert.ErrorContains(t, err, "cannot read "+path+"; restore that user's access to it")
}

// TestLoadAdoptionValidatesSavedChecks rejects incomplete operation records
// before their IDs or outcomes can direct recovery or the workspace view.
func TestLoadAdoptionValidatesSavedChecks(t *testing.T) {
	t.Parallel()
	store := &cardStore{dir: t.TempDir(), syncAdoptionDir: syncDir}
	commit := genhighbay.RepositoryCommit("1111111111111111111111111111111111111111")
	check := adoptionDependencies{
		Target: adoptionTarget{
			Directory: store.dir, Device: 1, Inode: 1, Class: repoclass.ClassGoaGoldenPath,
			Commit: commit, Module: "example.com/orders",
		},
		Policy: "test-policy", OpID: newOperationID(), StartedAt: dependencyCheckStart, State: "checking",
	}
	baseline := genhighbay.BaselineCheck{
		OpID: newOperationID(), State: "passed", Commit: commit, ModulePath: check.Target.Module,
	}
	for _, tc := range []struct {
		name   string
		change func(*savedAdoption)
		want   string
	}{
		{"missing dependency operation", func(s *savedAdoption) { s.Dependencies.OpID = "" }, "dependency check has an invalid operation ID"},
		{"invalid dependency operation", func(s *savedAdoption) { s.Dependencies.OpID = "incomplete" }, "dependency check has an invalid operation ID"},
		{"invalid dependency state", func(s *savedAdoption) { s.Dependencies.State = "unknown" }, "invalid dependency check state"},
		{"missing workspace identity", func(s *savedAdoption) { s.Dependencies.Target.Inode = 0 }, "dependency check has an invalid workspace identity"},
		{"missing target commit", func(s *savedAdoption) { s.Dependencies.Target.Commit = "" }, "dependency check has an invalid target commit"},
		{"missing module", func(s *savedAdoption) { s.Dependencies.Target.Module = "" }, "dependency check has no module path"},
		{"missing policy", func(s *savedAdoption) { s.Dependencies.Policy = "" }, "dependency check has no policy"},
		{"missing running start time", func(s *savedAdoption) { s.Dependencies.StartedAt = time.Time{} }, "dependency check has no start time"},
		{"missing unconfirmed start time", func(s *savedAdoption) {
			s.Dependencies.State, s.Dependencies.StartedAt = "cleanup_failed", time.Time{}
		}, "dependency check has no start time"},
		{"missing update details", func(s *savedAdoption) { s.Dependencies.State = "update" }, "invalid saved dependency update"},
		{"unreadable manifest without guidance", func(s *savedAdoption) {
			s.Dependencies.State = "unreadable_manifest"
		}, "saved unreadable manifest has no guidance"},
		{"invalid current baseline operation", func(s *savedAdoption) { s.Baseline.OpID = "incomplete" }, "saved baseline has an invalid operation ID"},
		{"invalid previous baseline state", func(s *savedAdoption) { s.PreviousBaseline.State = "unknown" }, "invalid saved baseline"},
		{"missing running baseline start time", func(s *savedAdoption) { s.Baseline.State = "running" }, "saved baseline has no start time"},
		{"missing unconfirmed baseline start time", func(s *savedAdoption) {
			s.Baseline.State, s.Baseline.FailureReason = "interrupted", new(genhighbay.BaselineFailureReason("cleanup_failed"))
		}, "saved baseline has no start time"},
		{"missing stop operation", func(s *savedAdoption) { s.Stopped[0].OpID = "" }, "saved stop has an invalid operation ID"},
		{"unknown stopped check", func(s *savedAdoption) { s.Stopped[0].Check = "tests" }, "saved stop names an unknown check"},
		{"missing stop workspace identity", func(s *savedAdoption) { s.Stopped[0].Target.Inode = 0 }, "saved stop has an invalid workspace identity"},
		{"missing stop commit", func(s *savedAdoption) { s.Stopped[0].Target.Commit = "" }, "saved stop has an invalid target commit"},
		{"stopped dependency check without a start time", func(s *savedAdoption) {
			s.Dependencies.State, s.Dependencies.StartedAt = "stopped", time.Time{}
		}, ""},
		{"running baseline with its start time", func(s *savedAdoption) {
			s.Baseline.State, s.BaselineStartedAt = "running", dependencyCheckStart
		}, ""},
		{"settled result without a start time", func(s *savedAdoption) {
			s.Dependencies.State, s.Dependencies.StartedAt = "passed", time.Time{}
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, previous, dependency := baseline, baseline, check
			previous.OpID, previous.State = newOperationID(), "tests_failed"
			saved := savedAdoption{
				Baseline: &current, BaselineTarget: check.Target, PreviousBaseline: &previous,
				Dependencies: &dependency,
				Stopped:      []stoppedCheck{{Target: check.Target, Check: stoppedBaseline, OpID: newOperationID()}},
			}
			tc.change(&saved)
			require.NoError(t, store.saveAdoption(saved))
			loaded, err := store.loadAdoption()
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				assert.ErrorContains(t, err, filepath.Join(store.dir, adoptionFile))
				assert.Equal(t, savedAdoption{}, loaded)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, saved, loaded)
		})
	}
}

// TestServerHoldsInvalidDependencyCheckUntilRestored verifies that a
// decodable but incomplete check goes through the existing unread-state
// hold, then waits for confirmation of the original check after repair.
func TestServerHoldsInvalidDependencyCheckUntilRestored(t *testing.T) {
	s := newSavedDependencyCheck(t, func() *exec.Cmd {
		t.Error("a check started before the owner confirmed the saved one ended")
		return exec.Command("false")
	})
	markOperationActive(t, s.dir)
	valid := s.load(t)
	incomplete := *valid.Dependencies
	incomplete.OpID = ""
	saved := valid
	saved.Dependencies = &incomplete
	require.NoError(t, s.cp.cards.saveAdoption(saved))
	s.restart(t)

	assert.Equal(t, savedCheckUnread, s.slot())
	_, err := s.cp.GetWorkspace(s.user)
	require.ErrorContains(t, err, "dependency check has an invalid operation ID")
	assert.ErrorContains(t, err, filepath.Join(s.cp.cards.dir, adoptionFile))
	assert.FileExists(t, filepath.Join(s.dir, activeCheckFile))

	err = s.cp.ConfirmCheckStopped(s.user, &genhighbay.ConfirmCheckStoppedPayload{OpID: s.pending.OpID})
	require.ErrorContains(t, err, "dependency check has an invalid operation ID")
	s.cp.mu.Lock()
	err = s.cp.cards.saveAdoption(valid)
	s.cp.mu.Unlock()
	require.NoError(t, err)
	s.cp.work.wait(checkWork)

	restored := s.pending
	restored.State = "cleanup_failed"
	assert.Equal(t, restored, *s.load(t).Dependencies)
	assert.Equal(t, s.pending.OpID, s.slot())
	assert.FileExists(t, filepath.Join(s.dir, activeCheckFile))
	workspace, err := s.cp.GetWorkspace(s.user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	require.NotNil(t, workspace.Adoption.UnconfirmedCheck)
	assert.Equal(t, s.pending.OpID, workspace.Adoption.UnconfirmedCheck.OpID)
	assert.Equal(t, dependencyCheckStart.Format(time.RFC3339), workspace.Adoption.UnconfirmedCheck.StartedAt)
}

// TestConfirmedCheckStaysUnconfirmedUntilSaved covers a server that stops
// after the confirmation removed the check's marker but before it saved the
// check: the next run still asks for the confirmation, and confirming again
// finishes.
func TestConfirmedCheckStaysUnconfirmedUntilSaved(t *testing.T) {
	s := newUnconfirmedDependencyCheck(t)
	require.NoError(t, clearConfirmedCheck(s.dir))
	require.NoFileExists(t, filepath.Join(s.dir, activeCheckFile))
	s.restart(t)

	assert.Equal(t, s.pending.OpID, s.slot())
	overview, err := s.cp.GetWorkspace(s.user)
	require.NoError(t, err)
	assert.EqualValues(t, "confirm_check_stopped", overview.Adoption.NextAction)
	require.NoError(t, s.cp.ConfirmCheckStopped(s.user, &genhighbay.ConfirmCheckStoppedPayload{OpID: s.pending.OpID}))
	assert.Equal(t, "failed", s.load(t).Dependencies.State)
	assert.Empty(t, s.slot())
}

// TestDependencyCheckReadsOnlyTheVerifiedRepository verifies that the check
// refuses a Git root path that no longer contains the checkout's verified
// folder, as when another repository replaced the path after inspection.
func TestDependencyCheckReadsOnlyTheVerifiedRepository(t *testing.T) {
	s := newSavedDependencyCheck(t, func() *exec.Cmd {
		t.Error("the check started a helper on another repository")
		return exec.Command("false")
	})
	replaced := s.insp
	replaced.GitRoot = newCommittedDesignModule(t)
	op := &checkOperation{grantFD: -1, workspaceFD: -1}
	err := s.cp.openCheckedRepository(op, replaced, s.target)
	require.NoError(t, op.closeLive())
	assert.ErrorIs(t, err, ErrWorkspaceReplaced)
}

// TestDependencyCheckResultStandsOnceItsFilesAreRecovered runs the
// dependency check through the check helper when the helper cannot remove
// the check's files after its result is ready. The helper sends the result
// with that failure, the project server's recovery removes the folder it
// verifies, and the result stands.
func TestDependencyCheckResultStandsOnceItsFilesAreRecovered(t *testing.T) {
	checkGo, bin := newFakeEvaluatorGo(t)
	start := checkGo.checkHelper(t)
	s := newSavedDependencyCheck(t, func() *exec.Cmd {
		cmd := start()
		cmd.Env = append(cmd.Env, checkHelperScratchFaultEnv+"="+checkScratchFaultFilesLeft)
		return cmd
	})
	// The check claims a short temporary folder only where the host has one
	// on the data volume; without it there is no folder for recovery to find.
	if !checkClaimsShortScratch(t, s.cp.checkWorkDir) {
		t.Skip("the test host has no short executable directory on the data volume")
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	outcome, unconfirmed, err := s.cp.runModuleFloorsHelper(t.Context(), s.insp, s.pending)
	require.NoError(t, err)
	assert.False(t, unconfirmed)
	require.NotNil(t, outcome)
	assert.Equal(t, "unresolved", outcome.State, "the controlled Go cannot list the module graph")
	parent, err := abspath.Eval(tempLinkRoot)
	require.NoError(t, err)
	assert.NoDirExists(t, filepath.Join(parent, checkScratchLeaf(s.pending.OpID)), "recovery removed the recorded folder")
	assert.NoFileExists(t, filepath.Join(s.dir, checkScratchFile))
}

// TestDependencyCheckKeepsObservedVersionsUntilRetry follows the saved
// request through an unverified cleanup, reopening Discover, and retrying
// until a verified check offers the dependency repair.
func TestDependencyCheckKeepsObservedVersionsUntilRetry(t *testing.T) {
	update := testmodule.HighbayVersion(t, "goa.design/goa/v3")
	for _, tc := range []struct {
		name, selected, message string
		stopBeforeSave          bool
	}{
		{"compatible during shutdown", "v3.99.0", "Go selected compatible design dependencies.", true},
		{"below the floor", "v3.20.0", "goa.design/goa/v3 uses v3.20.0. Highbay would update it to " + update + ".", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkGo, bin := newFakeEvaluatorGo(t)
			start := checkGo.checkHelper(t)
			var hold atomic.Bool
			hold.Store(true)
			s := newSavedDependencyCheck(t, func() *exec.Cmd {
				cmd := start()
				if hold.Load() {
					cmd.Env = append(cmd.Env, checkHelperScratchFaultEnv+"="+checkScratchFaultReceiptRemoved)
				}
				return cmd
			})
			if !checkClaimsShortScratch(t, s.cp.checkWorkDir) {
				t.Skip("the test host has no short executable directory on the data volume")
			}
			scratch := ownHeldCheckScratch(t, s.pending.OpID)
			checkGo.mu.Lock()
			goEnv := checkGo.onRun
			checkGo.mu.Unlock()
			checkGo.setOnRun(func(command *checkGoCommand) (string, string, int) {
				if command.Args[0] == "list" {
					version := "v3.20.0"
					if hold.Load() {
						version = tc.selected
					}
					return fmt.Sprintf(`{"Path":"goa.design/goa/v3","Version":%q}`+"\n", version), "", 0
				}
				return goEnv(command)
			})
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			s.cp.mu.Lock()
			s.cp.activeAdoptionBaseline = s.pending.OpID
			s.cp.mu.Unlock()
			brief := s.saveRequest(t, s.target.Commit, "80db091c-1a0c-4a57-96b3-c0119dede585")
			if tc.stopBeforeSave {
				shutdown := dependencyResultShutdown{SpanRecorder: tracetest.NewSpanRecorder(), cancel: s.cp.cancelServer}
				provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(shutdown))
				previous := otel.GetTracerProvider()
				otel.SetTracerProvider(provider)
				t.Cleanup(func() {
					otel.SetTracerProvider(previous)
					assert.NoError(t, provider.Shutdown(context.Background()))
				})
			}
			require.NoError(t, s.cp.finishAdoptionDependencyCheck(s.user, s.insp, s.pending))
			if tc.stopBeforeSave {
				require.ErrorIs(t, s.cp.serverCtx.Err(), context.Canceled)
			}
			require.NotEmpty(t, checkGo.recorded())
			require.DirExists(t, scratch, "the helper left the check's scratch")

			readHeld := func() *genhighbay.DependencyCheck {
				view, err := s.cp.GetWorkspace(s.user)
				require.NoError(t, err)
				require.EqualValues(t, "retry_design_dependencies", view.Adoption.NextAction)
				assert.Nil(t, view.Adoption.Repository.DependencyFloorBlock)
				assert.Nil(t, view.Adoption.Baseline)
				assert.Nil(t, view.Adoption.UnconfirmedCheck)
				held := view.Adoption.DependencyCheck
				require.NotNil(t, held)
				assert.Equal(t, s.pending.OpID, held.OpID)
				assert.EqualValues(t, "failed", held.State)
				require.NotNil(t, held.Message)
				assert.Contains(t, *held.Message, tc.message)
				assert.Contains(t, *held.Message, "could not verify removal")
				assert.NotContains(t, *held.Message, scratch)
				return held
			}
			var beforeRestart *genhighbay.DependencyCheck
			if !tc.stopBeforeSave {
				beforeRestart = readHeld()
			}
			priorCheck := *s.load(t).Dependencies
			commands := len(checkGo.recorded())
			s.restart(t)
			s.cp.work.wait(checkWork)
			held := readHeld()
			if beforeRestart != nil {
				assert.Equal(t, beforeRestart, held)
			}
			assert.Len(t, checkGo.recorded(), commands, "restart must not retry a held dependency check")
			_, err := s.cp.StartTestRepair(s.user, &genhighbay.StartTestRepairPayload{Commit: s.target.Commit})
			assertRefusalSays(t, err, "unprocessable", "retry the dependency check in Discover")
			assert.Len(t, checkGo.recorded(), commands, "a held check must not start another Go probe")

			// A late save from the held check cannot displace the new run
			// while its helper is resolving dependencies.
			var triedLateSave atomic.Bool
			checkGo.setBeforeRun(func(_ context.Context, command string) {
				if command != "list" {
					return
				}
				active := s.slot()
				assert.NotEmpty(t, active)
				assert.NotEqual(t, held.OpID, active)
				_, err := s.cp.saveAdoptionDependencyResult(priorCheck)
				assert.ErrorContains(t, err, "lost its active operation")
				assert.Equal(t, active, s.slot())
				triedLateSave.Store(true)
			})
			hold.Store(false)
			_, err = s.cp.StartSavedRepositoryBrief(s.user, &genhighbay.StartSavedRepositoryBriefPayload{
				Progress: "start",
				ChangeID: brief.ChangeID, Commit: s.target.Commit,
				Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
			})
			require.NoError(t, err)
			s.cp.work.wait(checkWork)
			assert.True(t, triedLateSave.Load(), "the replacement reached its dependency query")
			view, err := s.cp.GetWorkspace(s.user)
			require.NoError(t, err)
			require.EqualValues(t, "prepare_dependency_update", view.Adoption.NextAction)
			assert.Nil(t, view.Adoption.DependencyCheck)
			require.NotNil(t, view.Adoption.Repository.DependencyFloorBlock)
			assert.NotEqual(t, held.OpID, s.load(t).Dependencies.OpID)
			repair, err := s.cp.StartTestRepair(s.user, &genhighbay.StartTestRepairPayload{Commit: s.target.Commit})
			require.NoError(t, err)
			reason, ok := repair.Reason.AsDependencyFloor()
			require.True(t, ok)
			assert.Equal(t, view.Adoption.Repository.DependencyFloorBlock, reason)
			s.cp.work.wait(checkWork)
		})
	}
}

// newSavedDependencyCheck starts a project server with helper as its check
// helper on an existing Goa project still awaiting an adoption choice. It
// saves a dependency check for the checkout as checking, without starting it.
func newSavedDependencyCheck(t *testing.T, helper CheckHelper) savedDependencyCheck {
	t.Helper()
	repo := newCommittedDesignModule(t)
	writeWorkspaceFiles(t, repo, map[string]string{"app.go": "package shop\n"})
	adoptionTestGit(t, repo, "add", "app.go")
	adoptionTestGit(t, repo, "commit", "-m", "Add application code")
	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: helper, CheckTimeout: time.Minute, checkRecoveryRetry: 10 * time.Millisecond,
	}
	cp := newControlPlane(t, opts)
	insp, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	pending := adoptionDependencies{
		Target: target, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), StartedAt: dependencyCheckStart,
		State: "checking",
	}
	adoption, err := cp.cards.loadAdoption()
	require.NoError(t, err)
	adoption.Dependencies = &pending
	require.NoError(t, cp.cards.saveAdoption(adoption))
	return savedDependencyCheck{
		opts: opts, cp: cp, user: user, repo: repo, insp: insp, target: target, pending: pending,
		dir: filepath.Join(cp.checkWorkDir, pending.OpID),
	}
}

// newCrashedDependencyCheck returns a saved check that holds the slot, whose
// helper marks the operation's Go commands as started and exits without a
// result, as a helper killed mid-check does.
func newCrashedDependencyCheck(t *testing.T) savedDependencyCheck {
	t.Helper()
	script := filepath.Join(realTempDir(t), "check-run")
	s := newSavedDependencyCheck(t, func() *exec.Cmd { return exec.Command(script) })
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\n: > "+
		shellQuoteForTest(filepath.Join(s.dir, activeCheckFile))+"\nexit 1\n"), 0o700))
	s.cp.mu.Lock()
	s.cp.activeAdoptionBaseline = s.pending.OpID
	s.cp.mu.Unlock()
	return s
}

// newUnconfirmedDependencyCheck returns a saved check that the restarted
// server found with its active marker, so it is cleanup_failed.
func newUnconfirmedDependencyCheck(t *testing.T) savedDependencyCheck {
	t.Helper()
	s := newSavedDependencyCheck(t, func() *exec.Cmd {
		t.Error("the check started a helper while its earlier Go commands may still run")
		return exec.Command("false")
	})
	markOperationActive(t, s.dir)
	s.restart(t)
	require.Equal(t, "cleanup_failed", s.load(t).Dependencies.State)
	return s
}

// holdOperationFolder holds the lock of the operation folder dir, creating it
// when missing, as a check helper from an earlier run of the server does,
// until the test closes the returned descriptor.
func holdOperationFolder(t *testing.T, dir string) int {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	fd, err := unix.Open(dir, openDirFlags, 0)
	require.NoError(t, err)
	require.NoError(t, unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB))
	return fd
}

// markOperationActive creates the operation folder dir with the marker a
// helper writes before it starts the check's Go commands.
func markOperationActive(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, activeCheckFile), nil, 0o600))
}

// restart closes the server and starts another on the same project state, as
// when the server stopped while the check ran.
func (s *savedDependencyCheck) restart(t *testing.T) {
	t.Helper()
	require.NoError(t, s.cp.Close())
	s.cp = newControlPlane(t, s.opts)
}

// unreadableRestart closes the server, makes the saved adoption unreadable and
// starts another server, which waits to read the saved check: the check slot
// keeps savedCheckUnread and Discover names the file and the fix. It returns
// the file's path, for the test to restore access.
func (s *savedDependencyCheck) unreadableRestart(t *testing.T) string {
	t.Helper()
	require.NoError(t, s.cp.Close())
	saved := filepath.Join(s.cp.cards.dir, adoptionFile)
	require.NoError(t, os.Chmod(saved, 0))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(saved, 0o600)) })
	s.cp = newControlPlane(t, s.opts)
	assert.Equal(t, savedCheckUnread, s.slot())
	_, err := s.cp.GetWorkspace(s.user)
	require.ErrorIs(t, err, fs.ErrPermission)
	assert.ErrorContains(t, err, "cannot read "+saved+"; restore that user's access to it")
	return saved
}

// advance commits an empty change, so the checkout moves to a later commit
// of the same module, and returns that commit.
func (s *savedDependencyCheck) advance(t *testing.T) genhighbay.RepositoryCommit {
	t.Helper()
	adoptionTestGit(t, s.repo, "commit", "-q", "--allow-empty", "-m", "Advance while checking dependencies")
	return genhighbay.RepositoryCommit(adoptionTestGit(t, s.repo, "rev-parse", "HEAD"))
}

// saveRequest saves the owner's request on commit under the submission key
// key, as Discover does.
func (s savedDependencyCheck) saveRequest(
	t *testing.T, commit genhighbay.RepositoryCommit, key string,
) *genhighbay.SubmittedBrief {
	t.Helper()
	brief, err := s.cp.StartRepositoryBrief(s.user, &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: key, Commit: commit,
		Brief: "Add an order lookup.", Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
		Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	return brief
}

// slot reads the check slot.
func (s savedDependencyCheck) slot() string {
	s.cp.mu.RLock()
	defer s.cp.mu.RUnlock()
	return s.cp.activeAdoptionBaseline
}

// load reads the saved adoption.
func (s savedDependencyCheck) load(t *testing.T) savedAdoption {
	t.Helper()
	saved, err := s.cp.cards.loadAdoption()
	require.NoError(t, err)
	return saved
}
