// These tests cover child cleanup and failures without needing a Redis server.
package pulsedev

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

// TestStartRedisEarlyExit keeps the child diagnostic and retries within the
// startup bound when the endpoint could not be bound.
func TestStartRedisEarlyExit(t *testing.T) {
	_, err := Start(t.Context(), "relative", t.TempDir())
	require.ErrorContains(t, err, "must be absolute")
	server, err := Start(t.Context(), fakeRedis(t, "printf 'socket unavailable\\n'\nexit 1\n"), t.TempDir())
	assert.Nil(t, server)
	require.ErrorIs(t, err, errExitedBeforeReady)
	assert.ErrorContains(t, err, "socket unavailable")
}

// TestRedisStartupFailureKeepsReapedExit supplies the same readiness deadline
// for a child that already ended and one startup must kill during cleanup.
func TestRedisStartupFailureKeepsReapedExit(t *testing.T) {
	for _, tc := range []struct {
		name, command, diagnostic string
		exited                    bool
	}{
		{name: "status zero", command: "exit 0", exited: true},
		{name: "status one", command: "exit 1", diagnostic: "exit status 1", exited: true},
		{name: "SIGKILL before cleanup", command: "kill -KILL $$", diagnostic: "signal: killed", exited: true},
		{name: "SIGKILL from cleanup", command: "exec /bin/sleep 20"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", tc.command)
			require.NoError(t, cmd.Start())
			server := &Server{process: cmd.Process, done: make(chan struct{})}
			if tc.exited {
				server.wait(cmd)
			} else {
				go server.wait(cmd)
			}
			t.Cleanup(func() {
				_, err := server.stopAndReap()
				assert.NoError(t, err)
			})

			err := server.failedStartup(context.DeadlineExceeded)
			assert.NoError(t, ctx.Err(), "the fixture's deadline did not stop the child")
			assert.ErrorIs(t, err, context.DeadlineExceeded)
			if tc.exited {
				assert.ErrorIs(t, err, errExitedBeforeReady)
			} else {
				assert.NotErrorIs(t, err, errExitedBeforeReady)
			}
			if tc.diagnostic != "" {
				assert.ErrorContains(t, err, tc.diagnostic)
			}
			assert.ErrorIs(t, syscall.Kill(cmd.Process.Pid, 0), syscall.ESRCH)
		})
	}
}

// TestStartRedisReapsOnCancellation records the actual child PID before it
// waits, cancels startup, and verifies the owner reaped that child.
func TestStartRedisReapsOnCancellation(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	bin := fakeRedis(t, "printf '%s\\n' \"$$\" >> pid\nexec /bin/sleep 20\n")
	done := make(chan error, 1)
	go func() {
		server, err := Start(ctx, bin, dir)
		if server != nil {
			err = server.Close()
		}
		done <- err
	}()
	var childPID int
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(filepath.Join(dir, "pid"))
		if err != nil {
			return false
		}
		childPID, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil && childPID > 0
	}, 3*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(3 * time.Second):
		t.Fatal("startup did not return after cancellation")
	}
	assert.ErrorIs(t, syscall.Kill(childPID, 0), syscall.ESRCH)
	attempts, err := os.ReadFile(filepath.Join(dir, "pid"))
	require.NoError(t, err)
	assert.Equal(t, strconv.Itoa(childPID)+"\n", string(attempts), "cancellation ended startup without retrying")
}

// TestCloseRedisCanBeRepeated verifies a stopped process is reaped exactly once.
func TestCloseRedisCanBeRepeated(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "/bin/sleep", "20")
	require.NoError(t, cmd.Start())
	server := &Server{process: cmd.Process, done: make(chan struct{})}
	go server.wait(cmd)
	require.NoError(t, server.Close())
	assert.NoError(t, server.Close())
}

// fakeRedis writes a stand-in child that runs with no inherited PATH.
func fakeRedis(t *testing.T, script string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "redis-server")
	require.NoError(t, os.WriteFile(name, []byte("#!/bin/sh\n"+script), 0o700))
	return name
}
