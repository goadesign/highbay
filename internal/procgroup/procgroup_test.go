package procgroup

import (
	"context"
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
)

func TestRunEndsEveryChildOnCancel(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	ctx, cancel := context.WithCancel(t.Context())
	// The shell ignores TERM, so only Run's final KILL ends it; its background
	// child records its PID and would otherwise outlive the shell.
	cmd := exec.CommandContext(ctx, "sh", "-c", `trap "" TERM; sleep 300 & echo $! > `+pidFile+`; wait`)
	type result struct{ runErr, stopErr error }
	done := make(chan result, 1)
	go func() {
		runErr, stopErr := Run(cmd, syscall.SIGTERM, 200*time.Millisecond, 5*time.Second)
		done <- result{runErr, stopErr}
	}()
	child := waitForPID(t, pidFile)
	cancel()
	res := <-done
	assert.Error(t, res.runErr, "the canceled command reports how it ended")
	require.NoError(t, res.stopErr)
	assert.ErrorIs(t, syscall.Kill(child, 0), syscall.ESRCH, "Run returns only once the TERM-ignoring child is gone")
}

// TestRunGivesTheGroupOneGraceAfterCancel cancels a shell whose child traps
// TERM. Run must send TERM to the whole group and leave it one grace counted
// from that signal. A child that keeps running after TERM gets the full grace,
// both when the shell exits at once and when the shell ignores TERM and is
// killed only once grace ends; then the child is killed. A child that exits on
// TERM ends the wait as soon as the group is empty.
func TestRunGivesTheGroupOneGraceAfterCancel(t *testing.T) {
	const grace = time.Second
	// Each leader starts the child before it changes its own TERM handling, so
	// the child can still trap TERM, and reports ready only after that change.
	const exitsAtOnce = `sh "$1" "$2" "$3" & echo $$ > "$4"; wait`
	const ignoresTERM = `sh "$1" "$2" "$3" & trap '' TERM; echo $$ > "$4"; wait`
	cases := []struct {
		name, leader, onTERM string
		// stops says the child exits on TERM, so the group empties early.
		stops bool
		// leaderEnd is the signal that ended the leader: TERM, or KILL once
		// grace ended for a leader that ignores TERM.
		leaderEnd syscall.Signal
	}{
		{"the shell exits at once", exitsAtOnce, "", false, syscall.SIGTERM},
		{"the shell ignores TERM", ignoresTERM, "", false, syscall.SIGKILL},
		{"the group stops on TERM", exitsAtOnce, "; exit 0", true, syscall.SIGTERM},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			child := filepath.Join(dir, "child.sh")
			// A background job reports the child ready, then becomes sleep. A
			// forked shell catches TERM with the trap it inherited, and loses
			// it, until it clears its traps, which it does before running
			// anything. So once the job reports, TERM ends it whether or not
			// it has become sleep yet. wait, unlike a foreground sleep,
			// returns as soon as a trapped signal arrives, so the trap runs at
			// once wherever the TERM lands; a child that keeps running starts
			// its next sleep only after that.
			require.NoError(t, os.WriteFile(child, []byte(`trap 'echo TERM > "$2"`+tc.onTERM+`' TERM
{ echo $$ > "$1"; exec sleep 300; } &
while :; do wait $!; sleep 300 & done
`), 0o600))
			ready, stopped := filepath.Join(dir, "ready"), filepath.Join(dir, "stopped")
			leaderReady := filepath.Join(dir, "leader-ready")
			require.NoError(t, syscall.Mkfifo(ready, 0o600))
			require.NoError(t, syscall.Mkfifo(leaderReady, 0o600))
			ctx, cancel := context.WithCancel(t.Context())
			cmd := exec.CommandContext(ctx, "sh", "-c", tc.leader, "sh", child, ready, stopped, leaderReady)
			type result struct{ runErr, stopErr error }
			done := make(chan result, 1)
			go func() {
				runErr, stopErr := Run(cmd, syscall.SIGTERM, grace, 5*time.Second)
				done <- result{runErr, stopErr}
			}()
			pid, leader := readFIFOPID(t, ready), readFIFOPID(t, leaderReady)
			canceled := time.Now()
			cancel()
			res := <-done
			waited := time.Since(canceled)

			assert.Error(t, res.runErr, "the canceled command reports how it ended")
			require.NoError(t, res.stopErr)
			assert.Equal(t, cmd.Process.Pid, leader, "the leader reported ready")
			status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
			require.True(t, ok, "the leader's wait status is a Unix status")
			assert.Equal(t, tc.leaderEnd, status.Signal(), "the signal that ended the leader")
			if tc.stops {
				assert.Less(t, waited, grace, "the wait ended once the group was empty")
			} else {
				assert.GreaterOrEqual(t, waited, grace, "the group had the whole grace")
				assert.Less(t, waited, 2*grace, "the shell's exit did not extend the grace")
			}
			got, err := os.ReadFile(stopped)
			require.NoError(t, err, "the child received TERM with its group")
			assert.Equal(t, "TERM\n", string(got))
			assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "Run returns only once the TERM-trapping child is gone")
		})
	}
}

func TestRunOfACleanCommandSucceeds(t *testing.T) {
	runErr, stopErr := Run(exec.CommandContext(t.Context(), "true"), syscall.SIGTERM, time.Second, time.Second)
	assert.NoError(t, runErr)
	assert.NoError(t, stopErr)
}

func TestRunWithoutStartingReportsTheStartError(t *testing.T) {
	runErr, stopErr := Run(exec.CommandContext(t.Context(), "/nonexistent/binary"), syscall.SIGTERM, time.Second, time.Second)
	assert.Error(t, runErr)
	assert.NoError(t, stopErr, "nothing started, so nothing is left to stop")
}

// waitForPID reads the PID the test command writes.
func waitForPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil && strings.TrimSpace(string(b)) != "" {
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			require.NoError(t, err)
			return pid
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the command never recorded its child PID")
	return 0
}

// readFIFOPID reads the PID a command writes to the named pipe at path. The
// write blocks until this read opens the pipe, so the PID is there once the
// command is ready; the read gives up after 30 seconds.
func readFIFOPID(t *testing.T, path string) int {
	t.Helper()
	read := make(chan []byte, 1)
	go func() {
		b, err := os.ReadFile(path)
		if err != nil {
			b = nil
		}
		read <- b
	}()
	select {
	case b := <-read:
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		require.NoError(t, err)
		return pid
	case <-time.After(30 * time.Second):
		require.FailNow(t, "the command never wrote its PID")
		return 0
	}
}
