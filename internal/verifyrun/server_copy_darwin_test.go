// This file proves on macOS that a verification supervisor holds the private
// copy of the executable its project server runs, after that server exits.
package verifyrun

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// TestSupervisorHoldsItsServersCopy starts a hanging run from a process that
// runs a private copy of this test binary, as a macOS project server does,
// and lets that process release its copy and exit. The supervisor Start
// launched still holds the copy, so it stays. Once the run is cancelled, the
// supervisor, its last holder, removes it. It starts this test binary three
// times (about 150 ms); nothing cheaper observes which processes inherit a
// lock.
func TestSupervisorHoldsItsServersCopy(t *testing.T) {
	copies := filepath.Join(t.TempDir(), "executables")
	root, reports := t.TempDir(), t.TempDir()
	start := exec.Command(os.Args[0], "copy-start", copies, root, reports, t.TempDir())
	start.Env = append(os.Environ(), fakeModeEnv+"=hang")
	start.Stderr = os.Stderr
	out, err := start.Output()
	require.NoError(t, err)
	fields := strings.Fields(string(out))
	require.Len(t, fields, 2, "the starting process printed %q", out)
	runID := fields[0]
	supervisor, err := strconv.Atoi(fields[1])
	require.NoError(t, err)
	run := filepath.Join(root, runID)
	t.Cleanup(func() {
		// Only a test that failed before stopping the run gets here with the
		// supervisor still holding the run.
		if signalRunSupervisor(t, run, supervisor, syscall.SIGKILL) {
			waitRunReleased(t, run)
		}
	})
	locks, err := filepath.Glob(filepath.Join(copies, "copy-*", "lock"))
	require.NoError(t, err)
	require.Len(t, locks, 1)
	executor, child := hangingPIDs(t, root, runID)

	probe, err := os.Open(locks[0])
	require.NoError(t, err)
	assert.ErrorIs(t, unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB), unix.EWOULDBLOCK,
		"no process holds the copy once the server that started the run exited")
	require.NoError(t, probe.Close())

	require.True(t, signalRunSupervisor(t, run, supervisor, syscall.SIGTERM),
		"the supervisor let the run go before the test stopped it")
	waitRunReleased(t, run)
	assertGone(t, supervisor)
	assertGone(t, executor)
	assertGone(t, child)
	assert.NoDirExists(t, filepath.Dir(locks[0]), "the copy stayed after its last holder ended")
}

// signalRunSupervisor sends sig to pid, the supervisor of the run in dir,
// only while that run's lock is held exclusively, and reports whether it
// did. Start passes the lock, already held, to the supervisor alone, which
// keeps it from its start until its run ends; the fixture's run hangs for an
// hour, so until this test signals it the lock proves that pid still names
// the supervisor. The supervisor is not this test's child, so once it has
// ended its PID could name an unrelated process.
func signalRunSupervisor(t *testing.T, dir string, pid int, sig syscall.Signal) bool {
	t.Helper()
	lock, err := os.Open(filepath.Join(dir, lockFile))
	if !assert.NoError(t, err) {
		return false
	}
	defer func() { assert.NoError(t, lock.Close()) }()
	switch err := unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB); {
	case err == nil:
		return false
	case errors.Is(err, unix.EWOULDBLOCK):
		return assert.NoError(t, syscall.Kill(pid, sig))
	default:
		assert.NoError(t, err)
		return false
	}
}

// waitRunReleased waits up to 10s for the supervisor of the run in dir to
// let its lock go, which it does as its run ends.
func waitRunReleased(t *testing.T, dir string) {
	t.Helper()
	lock, err := os.Open(filepath.Join(dir, lockFile))
	if !assert.NoError(t, err) {
		return
	}
	defer func() { assert.NoError(t, lock.Close()) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB)
		if err == nil {
			return
		}
		if !assert.ErrorIs(t, err, unix.EWOULDBLOCK) || !assert.True(t, time.Now().Before(deadline),
			"the supervisor still holds its run") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}
