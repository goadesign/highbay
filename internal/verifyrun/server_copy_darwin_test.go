// This file proves on macOS that a verification supervisor holds the private
// copy of the executable its project server runs, after that server exits.
package verifyrun

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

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
	t.Cleanup(func() {
		if err := syscall.Kill(supervisor, syscall.SIGKILL); err != nil {
			assert.ErrorIs(t, err, syscall.ESRCH)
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

	require.NoError(t, syscall.Kill(supervisor, syscall.SIGTERM))
	assertGone(t, supervisor)
	assertGone(t, executor)
	assertGone(t, child)
	assert.NoDirExists(t, filepath.Dir(locks[0]), "the copy stayed after its last holder ended")
}
