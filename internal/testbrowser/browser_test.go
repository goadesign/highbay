//go:build browser && (darwin || linux)

package testbrowser

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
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

// browserHelper is a running TestRealBrowserHelper process.
type browserHelper struct {
	cmd *exec.Cmd
	// stdout and stderr keep the helper's output; stdout is complete
	// once done is closed.
	stdout, stderr bytes.Buffer
	// done is closed once the helper's output ended, scanErr holding
	// why reading it failed, if it did.
	done    chan struct{}
	scanErr error
}

const (
	// helperProfileEnv names the environment variable that makes
	// TestRealBrowserHelper start a browser on the profile it names.
	helperProfileEnv = "HIGHBAY_TEST_BROWSER_HELPER_PROFILE"
	// helperReady starts the line TestRealBrowserHelper prints with its
	// browser's process ID once the browser listens.
	helperReady = "BROWSER-READY "
)

// TestRealBrowserEndsWithItsTest checks normal browser shutdown and starts
// the browser from a helper process for interrupted tests.
// It runs this test binary as TestRealBrowserHelper and ends it with SIGINT,
// SIGTERM, SIGKILL or its own test timeout's panic, and checks within a
// bounded wait that no process of the browser remains. After SIGINT or
// SIGTERM the helper has also removed the profile; after SIGKILL or the
// panic the browser ended by itself when its pipe closed, and the profile is
// left for this test's temporary directory to remove.
func TestRealBrowserEndsWithItsTest(t *testing.T) {
	executable := FindExecutable(t)
	if executable == "" {
		t.Skip(MissingExecutable)
	}

	t.Run("normal exit", func(t *testing.T) {
		browser := Start(t, executable, t.TempDir())
		browser.StopAndCheck(t)
	})

	cases := []struct {
		name string
		// signal ends the helper; without one, the helper's -test.timeout
		// of timeout ends it with a panic and exit status 2.
		signal  syscall.Signal
		timeout time.Duration
		// profileRemoved says the helper removes the profile before it ends.
		profileRemoved bool
	}{
		{name: "interrupt", signal: syscall.SIGINT, profileRemoved: true},
		{name: "terminate", signal: syscall.SIGTERM, profileRemoved: true},
		{name: "kill", signal: syscall.SIGKILL},
		{name: "test timeout", timeout: 5 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile := filepath.Join(t.TempDir(), "profile")
			require.NoError(t, os.Mkdir(profile, 0o700))
			helper, pid := startBrowserHelper(t, executable, profile, tc.timeout)
			running := false
			processes, err := listProcesses()
			require.NoError(t, err)
			for _, p := range processes {
				running = running || p.pid == pid
			}
			require.True(t, running, "the helper's browser %d is not running", pid)
			ending := time.Now()
			if tc.signal != 0 {
				require.NoError(t, helper.cmd.Process.Signal(tc.signal))
			}
			select {
			case <-helper.done:
			case <-time.After(tc.timeout + browserDeadline):
				t.Fatalf("the helper did not end within %s", tc.timeout+browserDeadline)
			}
			require.NoError(t, errors.Join(helper.scanErr, ignoreExit(helper.cmd.Wait())))
			status, ok := helper.cmd.ProcessState.Sys().(syscall.WaitStatus)
			require.True(t, ok, "the helper's wait status")
			if tc.signal != 0 {
				assert.True(t, status.Signaled() && status.Signal() == tc.signal,
					"the helper did not end by %v: %s\n%s%s", tc.signal, helper.cmd.ProcessState, helper.stdout.String(), helper.stderr.String())
			} else {
				assert.True(t, status.Exited() && status.ExitStatus() == 2 && strings.Contains(helper.stdout.String()+helper.stderr.String(), "test timed out"),
					"the helper did not end by its test timeout: %s\n%s%s", helper.cmd.ProcessState, helper.stdout.String(), helper.stderr.String())
			}

			helperEnded := time.Since(ending)
			left := waitForNoBrowser(t, pid, profile)
			assert.Empty(t, left, "processes of the browser outlived the helper")
			t.Logf("%s: the helper ended after %s, the browser's last process after %s",
				tc.name, helperEnded.Round(time.Millisecond), time.Since(ending).Round(time.Millisecond))
			for _, p := range left {
				if err := syscall.Kill(p.pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					t.Errorf("ending process %d: %v", p.pid, err)
				}
			}
			if tc.profileRemoved {
				assert.NoDirExists(t, profile, "the helper did not remove the browser's profile")
			} else {
				assert.DirExists(t, profile, "the killed helper's profile; this test's temporary directory removes it")
			}
		})
	}
}

// TestRealBrowserHelper starts a browser on the profile helperProfileEnv
// names, prints its process ID, and waits to be ended by
// TestRealBrowserEndsWithItsTest. It skips when run on its own.
func TestRealBrowserHelper(t *testing.T) {
	profile := os.Getenv(helperProfileEnv)
	if profile == "" {
		t.Skip("runs only as the helper process of TestRealBrowserEndsWithItsTest")
	}
	b := Start(t, FindExecutable(t), profile)
	_, err := fmt.Printf("%s%d\n", helperReady, b.cmd.Process.Pid)
	require.NoError(t, err)
	// The browser's end is not awaited here: on a signal it ends while the
	// signal handler still has the profile to remove.
	time.Sleep(browserDeadline)
	t.Fatalf("the helper was not ended within %s", browserDeadline)
}

// startBrowserHelper runs this test binary as TestRealBrowserHelper with a
// browser on profile and returns it with its browser's process ID once the
// browser listens. A non-zero timeout becomes the helper's -test.timeout.
func startBrowserHelper(t *testing.T, executable, profile string, timeout time.Duration) (*browserHelper, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*browserDeadline)
	t.Cleanup(cancel)
	h := &browserHelper{done: make(chan struct{})}
	args := []string{"-test.run=^TestRealBrowserHelper$"}
	if timeout > 0 {
		args = append(args, "-test.timeout="+timeout.String())
	}
	h.cmd = exec.CommandContext(ctx, os.Args[0], args...)
	h.cmd.Env = append(os.Environ(), helperProfileEnv+"="+profile, browserEnv+"="+executable)
	h.cmd.Stderr = &h.stderr
	stdout, err := h.cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, h.cmd.Start())
	ready := make(chan int, 1)
	go func() {
		defer close(h.done)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			h.stdout.WriteString(scanner.Text() + "\n")
			if pid, ok := strings.CutPrefix(scanner.Text(), helperReady); ok {
				n, err := strconv.Atoi(pid)
				if err != nil {
					h.scanErr = err
					continue
				}
				ready <- n
			}
		}
		h.scanErr = errors.Join(h.scanErr, scanner.Err())
	}()
	select {
	case pid := <-ready:
		return h, pid
	case <-h.done:
		t.Fatalf("the helper ended before its browser listened: %v\n%s%s", ignoreExit(h.cmd.Wait()), h.stdout.String(), h.stderr.String())
	case <-time.After(browserDeadline):
		t.Fatalf("the helper's browser did not listen within %s", browserDeadline)
	}
	return nil, 0
}

// waitForNoBrowser waits up to browserDeadline until no process is the
// browser pid, in its process group, or names profile, and returns those
// still running at the deadline.
func waitForNoBrowser(t *testing.T, pid int, profile string) []listedProcess {
	t.Helper()
	deadline := time.Now().Add(browserDeadline)
	for {
		var left []listedProcess
		processes, err := listProcesses()
		require.NoError(t, err)
		for _, p := range processes {
			if ofBrowser(p, pid, profile) {
				left = append(left, p)
			}
		}
		if len(left) == 0 || time.Now().After(deadline) {
			return left
		}
		time.Sleep(50 * time.Millisecond)
	}
}
