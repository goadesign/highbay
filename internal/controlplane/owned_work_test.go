// These tests verify that each work owner can defer idle shutdown or an
// update's replacement of the server.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStopWhileIdle consults each owner independently before allowing a stop
// or a replacement by another build. Verification runs keep the server from
// stopping but not from being replaced: they finish in their own processes.
func TestStopWhileIdle(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		work ProjectWork
		// generation remains visible after the work drains.
		generation WorkGeneration
		// outlivesReplacement is work that a replacement does not interrupt.
		outlivesReplacement bool
		occupy              func(*testing.T, *ControlPlane)
	}{
		{name: "idle"},
		{name: "finished test report", generation: 1, occupy: func(_ *testing.T, cp *ControlPlane) {
			cp.work.begin(reportWork)
			cp.work.finish(reportWork)
		}},
		{name: "check", work: "check", occupy: func(t *testing.T, cp *ControlPlane) {
			cp.work.begin(checkWork)
			t.Cleanup(func() { cp.work.finish(checkWork) })
		}},
		{name: "build preparation", work: "build_preparation", occupy: func(t *testing.T, cp *ControlPlane) {
			cp.work.begin(buildStartWork)
			t.Cleanup(func() { cp.work.finish(buildStartWork) })
		}},
		{name: "Story refresh", work: "story_refresh", occupy: func(t *testing.T, cp *ControlPlane) {
			cp.work.begin(storyRefreshWork)
			t.Cleanup(func() { cp.work.finish(storyRefreshWork) })
		}},
		{name: "test report", work: "test_report", occupy: func(t *testing.T, cp *ControlPlane) {
			cp.work.begin(reportWork)
			t.Cleanup(func() { cp.work.finish(reportWork) })
		}},
		{name: "initializing project", work: "initialization", occupy: func(_ *testing.T, cp *ControlPlane) {
			phase := "Checking the project"
			cp.initPhase.Store(&phase)
		}},
		{name: "live prompt target", work: "live_target", occupy: func(_ *testing.T, cp *ControlPlane) {
			cp.owned = &liveTarget{}
		}},
		{name: "live target starting", work: "live_target", occupy: func(t *testing.T, cp *ControlPlane) {
			cp.liveMu.Lock()
			t.Cleanup(cp.liveMu.Unlock)
		}},
		{name: "verification supervisor", work: "verification", outlivesReplacement: true, occupy: holdIdleTestRunLock},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cp := idleTestControlPlane(t)
			idle := tc.work == NoProjectWork
			if tc.occupy != nil {
				tc.occupy(t, cp)
			}
			called := false
			stopped, work, err := cp.StopWhileIdle(t.Context(), func(generation WorkGeneration) bool {
				assert.Equal(t, tc.generation, generation)
				called = true
				return true
			})
			require.NoError(t, err)
			assert.Equal(t, idle, called, "the host may attempt to stop only after every owner is idle")
			assert.Equal(t, idle, stopped, "report whether the host stopped the server")
			assert.Equal(t, tc.work, work)

			interrupted := tc.work
			if tc.outlivesReplacement {
				interrupted = NoProjectWork
			}
			assert.Equal(t, interrupted, cp.InterruptedWork(), "an update reads the same work before installing")
			called = false
			replaced, work := cp.ReplaceWhileIdle(func(ModelState) bool {
				called = true
				return true
			})
			free := interrupted == NoProjectWork
			assert.Equal(t, free, called, "the host may start a replacement only when it interrupts nothing")
			assert.Equal(t, free, replaced)
			assert.Equal(t, interrupted, work)
			assert.Equal(t, free, cp.serverCtx.Err() != nil, "a replacement ends admission of new work; a refusal keeps it")
		})
	}
}

// TestReplaceWhileIdleOrdersWorkAdmission shows the replacement decision and
// work admission exclude each other: a request already inside the workspace
// finishes before the replacement starts, every later one is refused as the
// server shutting down, and a host that declines leaves admission open.
func TestReplaceWhileIdleOrdersWorkAdmission(t *testing.T) {
	t.Parallel()
	t.Run("a request inside the workspace finishes first, later ones are refused", func(t *testing.T) {
		cp := idleTestControlPlane(t)
		// The request holds the workspace as a draft edit or a check admission does.
		cp.workspaceMu.RLock()
		var replacing atomic.Bool
		done := make(chan bool)
		go func() {
			replaced, _ := cp.ReplaceWhileIdle(func(ModelState) bool {
				replacing.Store(true)
				return true
			})
			done <- replaced
		}()
		// A waiting writer turns away new readers: the decision now waits for the request.
		require.Eventually(t, func() bool {
			if !cp.workspaceMu.TryRLock() {
				return true
			}
			cp.workspaceMu.RUnlock()
			return false
		}, 10*time.Second, time.Millisecond, "the replacement does not wait for the workspace")
		assert.False(t, replacing.Load(), "the replacement waits for the request in progress")
		assert.NoError(t, cp.serverCtx.Err())
		cp.workspaceMu.RUnlock()
		assert.True(t, <-done)
		assert.True(t, replacing.Load())

		_, _, err := cp.admitBuildStart(t.Context())
		assertRefusalSays(t, err, "unavailable", "the server is shutting down")
		err = cp.withDraftSnapshot(t.Context(), draftWorkspace{}, func(*os.Root, *os.Root, madeFromRecord, string) error {
			t.Fatal("a draft edit ran after the replacement began")
			return nil
		})
		assertRefusalSays(t, err, "unavailable", "the control plane is shutting down")
	})

	t.Run("a host that declines leaves work admission open", func(t *testing.T) {
		cp := idleTestControlPlane(t)
		replaced, work := cp.ReplaceWhileIdle(func(ModelState) bool { return false })
		assert.False(t, replaced)
		assert.Equal(t, NoProjectWork, work)
		_, finish, err := cp.admitBuildStart(t.Context())
		require.NoError(t, err, "nothing was closed")
		finish()
	})
}

// idleTestControlPlane is a control plane with only what the work owners
// read: a server lifetime and an empty runs directory.
func idleTestControlPlane(t *testing.T) *ControlPlane {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	cp := &ControlPlane{runsDir: t.TempDir()}
	cp.serverCtx, cp.cancelServer = ctx, cancel
	return cp
}

// holdIdleTestRunLock holds a verification supervisor's actual kernel lock in
// a test-owned run directory for the duration of the case.
func holdIdleTestRunLock(t *testing.T, cp *ControlPlane) {
	t.Helper()
	dir := filepath.Join(cp.runsDir, verifyrun.NewRunID())
	require.NoError(t, os.Mkdir(dir, 0o700))
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, lock.Close()) })
	require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
}
