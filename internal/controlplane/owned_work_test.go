// These tests verify that each work owner can defer idle shutdown.
package controlplane

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStopWhileIdle consults each owner independently before allowing a stop.
func TestStopWhileIdle(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		occupy func(*testing.T, *ControlPlane)
	}{
		{name: "idle"},
		{name: "check", occupy: func(t *testing.T, cp *ControlPlane) {
			cp.work.begin(checkWork)
			t.Cleanup(func() { cp.work.finish(checkWork) })
		}},
		{name: "build preparation", occupy: func(t *testing.T, cp *ControlPlane) {
			cp.work.begin(buildStartWork)
			t.Cleanup(func() { cp.work.finish(buildStartWork) })
		}},
		{name: "Story refresh", occupy: func(t *testing.T, cp *ControlPlane) {
			cp.work.begin(storyRefreshWork)
			t.Cleanup(func() { cp.work.finish(storyRefreshWork) })
		}},
		{name: "initializing project", occupy: func(_ *testing.T, cp *ControlPlane) {
			phase := "Checking the project"
			cp.initPhase.Store(&phase)
		}},
		{name: "live prompt target", occupy: func(_ *testing.T, cp *ControlPlane) {
			cp.owned = &liveTarget{}
		}},
		{name: "verification supervisor", occupy: holdIdleTestRunLock},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cp := &ControlPlane{runsDir: t.TempDir()}
			idle := tc.occupy == nil
			if !idle {
				tc.occupy(t, cp)
			}
			called := false
			stopped, err := cp.StopWhileIdle(t.Context(), func() bool {
				called = true
				return true
			})
			require.NoError(t, err)
			assert.Equal(t, idle, called, "the host may attempt to stop only after every owner is idle")
			assert.Equal(t, idle, stopped, "report whether the host stopped the server")
		})
	}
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
