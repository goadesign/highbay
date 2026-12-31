//go:build browser && (darwin || linux)

// Package testbrowser launches a headless Chromium-family browser on a
// throwaway profile, reads the DevTools address it prints, and at the end
// shuts it down and checks that no process it started is left. The browser
// also ends when the test process ends any other way:
//
//   - It reads a pipe the test process holds open as its DevTools pipe
//     (--remote-debugging-pipe) and shuts down when that pipe closes, which
//     the operating system does when the test process ends for any reason,
//     including SIGKILL and a test timeout's panic.
//   - On SIGINT or SIGTERM the test process first ends the browser and
//     removes its profile, then lets the signal end the process. The browser
//     leads its own process group, so a terminal's interrupt never reaches it
//     directly.
//
// A test process killed outright cannot remove the profile; it stays in the
// test's temporary directory, as everything else such a test leaves does.
package testbrowser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type (
	// Browser is one headless browser process the test started on a
	// throwaway profile. The test ends it and checks that nothing it started
	// is left.
	Browser struct {
		cmd      *exec.Cmd
		profile  string
		devtools string
		output   *browserOutput
		// closeLifeline closes the test's end of the pipe the browser reads
		// as its DevTools pipe, once; nothing is ever written to it. The
		// browser shuts down when it reads the pipe's end.
		closeLifeline func() error
		// exited is closed once cmd.Wait returned waitErr.
		exited  chan struct{}
		waitErr error
		// signals receives SIGINT and SIGTERM until checked cleanup finishes.
		signals      chan os.Signal
		cleanupDone  chan struct{}
		stopWatching func()
	}

	// browserOutput keeps the end of the browser's output for diagnostics
	// and hands over the DevTools address the browser prints once.
	browserOutput struct {
		mu       sync.Mutex
		tail     []byte
		line     []byte
		found    bool
		devtools chan string
	}

	// listedProcess is one process as ps lists it.
	listedProcess struct {
		pid, ppid, pgid int
		command         string
	}
)

const (
	// maxBrowserOutput bounds the browser output kept for diagnostics.
	maxBrowserOutput = 64 << 10
	// browserDeadline bounds each wait on the browser process.
	browserDeadline = 30 * time.Second
)

// Start starts a headless browser in the caller's temporary profile directory
// and returns once Chrome announces its DevTools address. The browser leads
// its own process group so the test can find and end everything it starts.
// Registered test cleanup also runs when startup fails after Chrome starts.
func Start(t *testing.T, executable, profile string) *Browser {
	t.Helper()
	tempRoot, err := filepath.EvalSymlinks(os.TempDir())
	require.NoError(t, err)
	profile, err = filepath.EvalSymlinks(profile)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(profile, tempRoot+string(filepath.Separator)),
		"browser profile %s must be inside the test's temporary directory", profile)
	require.DirExists(t, profile, "the test's browser profile")
	commands, lifeline, err := os.Pipe()
	require.NoError(t, err)
	replies, replyEnd, err := os.Pipe()
	if err != nil {
		t.Fatalf("opening the browser's reply pipe: %v", errors.Join(err, commands.Close(), lifeline.Close()))
	}
	output := &browserOutput{devtools: make(chan string, 1)}
	cmd := exec.Command(executable,
		"--headless=new",
		"--remote-debugging-port=0",
		"--remote-debugging-pipe",
		"--user-data-dir="+profile,
		"--no-first-run",
		"--no-default-browser-check",
		"--use-mock-keychain",
		"--password-store=basic",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-default-apps",
		"--disable-extensions",
		"--disable-sync",
		"--disable-updater-scheduler",
		"--disable-breakpad",
		"--mute-audio",
		// Keep drawing in windows that other browser windows cover.
		"--disable-backgrounding-occluded-windows",
		"about:blank",
	)
	cmd.Stdout = output
	cmd.Stderr = output
	// The browser reads its DevTools pipe on descriptor 3 and writes on 4.
	cmd.ExtraFiles = []*os.File{commands, replyEnd}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second
	startErr := cmd.Start()
	// A started browser holds its own copies of these pipe ends.
	closeErr := errors.Join(commands.Close(), replyEnd.Close())
	if startErr != nil {
		t.Fatalf("starting the browser: %v", errors.Join(startErr, closeErr, lifeline.Close(), replies.Close()))
	}
	b := &Browser{
		cmd:           cmd,
		profile:       profile,
		output:        output,
		closeLifeline: sync.OnceValue(lifeline.Close),
		exited:        make(chan struct{}),
		signals:       make(chan os.Signal, 1),
		cleanupDone:   make(chan struct{}),
	}
	b.stopWatching = sync.OnceFunc(func() {
		signal.Stop(b.signals)
		close(b.cleanupDone)
	})
	signal.Notify(b.signals, os.Interrupt, syscall.SIGTERM)
	go b.endOnSignal()
	go func() {
		b.waitErr = cmd.Wait()
		close(b.exited)
	}()
	go output.drain(replies)
	t.Cleanup(func() { b.StopAndCheck(t) })
	require.NoError(t, closeErr, "closing the test's copies of the browser's pipe ends")
	select {
	case b.devtools = <-output.devtools:
	case <-b.exited:
		t.Fatalf("the browser exited before it listened for DevTools: %v\n%s", b.waitErr, output.String())
	case <-time.After(browserDeadline):
		t.Fatalf("the browser printed no DevTools address within %s:\n%s", browserDeadline, output.String())
	}
	return b
}

// DevTools returns the WebSocket URL for the browser's DevTools endpoint.
func (b *Browser) DevTools() string {
	return b.devtools
}

// StopAndCheck closes the browser's pipe, as the test process ending would,
// waits for the browser to shut down, and checks that no process it started
// is left. It ends leftover processes in the browser's group or naming its
// profile. It reports other leftovers, such as a system updater the browser woke.
func (b *Browser) StopAndCheck(t *testing.T) {
	t.Helper()
	select {
	case <-b.cleanupDone:
		return
	default:
	}
	defer b.stopWatching()

	before, scanErr := listProcesses()
	started := b.processes(before)
	for _, p := range started {
		t.Logf("browser process %d (group %d): %s", p.pid, p.pgid, truncate(p.command, 160))
	}
	require.NoError(t, b.shutdown(), "the browser's output:\n%s", b.output.String())
	assert.NoError(t, scanErr, "listing processes before stopping the browser")
	t.Logf("browser exit: %s", b.cmd.ProcessState)
	assert.True(t, b.cmd.ProcessState.Exited(), "the browser did not shut down by itself: %s", b.cmd.ProcessState)
	if errors.Is(b.waitErr, exec.ErrWaitDelay) {
		t.Logf("a process the browser started kept its output open after the browser exited; it is checked below")
	} else if err := ignoreExit(b.waitErr); err != nil {
		t.Errorf("waiting for the browser: %v", err)
	}

	deadline := time.Now().Add(browserDeadline)
	var left []listedProcess
	for {
		after, err := listProcesses()
		require.NoError(t, err, "listing processes after stopping the browser")
		left = b.leftover(after, started)
		if len(left) == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, p := range left {
		t.Errorf("process %d (group %d) outlived the browser: %s", p.pid, p.pgid, truncate(p.command, 160))
		if !b.belongs(p) {
			continue
		}
		if err := syscall.Kill(p.pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Errorf("ending process %d: %v", p.pid, err)
		}
	}
}

// ofBrowser reports whether p is the browser pid, is in its process group,
// or names its profile.
func ofBrowser(p listedProcess, pid int, profile string) bool {
	if p.pid == pid || p.pgid == pid {
		return true
	}
	resolved, err := filepath.EvalSymlinks(profile)
	if err != nil {
		resolved = profile
	}
	return strings.Contains(p.command, profile) || strings.Contains(p.command, resolved)
}

// ignoreExit returns err unless it only reports how a process exited.
func ignoreExit(err error) error {
	if errors.As(err, new(*exec.ExitError)) {
		return nil
	}
	return err
}

// listProcesses lists every process on the machine with ps, which macOS and
// Linux both provide.
func listProcesses() ([]listedProcess, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-A", "-ww", "-o", "pid=,ppid=,pgid=,command=").Output()
	if err != nil {
		return nil, fmt.Errorf("listing processes: %w", err)
	}
	var processes []listedProcess
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		var numbers [3]int
		for i := range numbers {
			numbers[i], err = strconv.Atoi(fields[i])
			if err != nil {
				return nil, fmt.Errorf("reading process %q: %w", line, err)
			}
		}
		processes = append(processes, listedProcess{pid: numbers[0], ppid: numbers[1], pgid: numbers[2], command: strings.Join(fields[3:], " ")})
	}
	return processes, nil
}

// truncate shortens s to at most n bytes for logs.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// Write keeps the end of the browser's output and hands over the first
// "DevTools listening on <address>" line's address.
func (o *browserOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tail = append(o.tail, p...)
	if len(o.tail) > maxBrowserOutput {
		o.tail = o.tail[len(o.tail)-maxBrowserOutput:]
	}
	if o.found {
		return len(p), nil
	}
	o.line = append(o.line, p...)
	for {
		end := bytes.IndexByte(o.line, '\n')
		if end < 0 {
			break
		}
		line := strings.TrimSpace(string(o.line[:end]))
		o.line = o.line[end+1:]
		if address, ok := strings.CutPrefix(line, "DevTools listening on "); ok {
			o.found = true
			o.line = nil
			o.devtools <- address
			break
		}
	}
	return len(p), nil
}

// String returns the kept end of the browser's output.
func (o *browserOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return string(o.tail)
}

// drain reads and discards what the browser writes on its DevTools pipe
// until the browser closes it, so the browser never blocks writing there,
// and keeps any failure with the browser's output.
func (o *browserOutput) drain(replies *os.File) {
	_, copyErr := io.Copy(io.Discard, replies)
	if err := errors.Join(copyErr, replies.Close()); err != nil {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.tail = append(o.tail, []byte("reading the DevTools pipe: "+err.Error()+"\n")...)
	}
}

// shutdown closes the browser's pipe and waits for the browser to exit. If
// it has not exited within browserDeadline, shutdown ends the browser's
// process group and waits again. It reports any step that failed.
func (b *Browser) shutdown() error {
	closeErr := b.closeLifeline()
	if closeErr != nil {
		closeErr = fmt.Errorf("closing the browser's pipe: %w", closeErr)
	}
	select {
	case <-b.exited:
		return closeErr
	case <-time.After(browserDeadline):
	}
	failure := errors.Join(closeErr, fmt.Errorf("the browser did not exit within %s of its pipe closing", browserDeadline))
	if err := syscall.Kill(-b.cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		failure = errors.Join(failure, fmt.Errorf("ending its process group: %w", err))
	}
	select {
	case <-b.exited:
	case <-time.After(browserDeadline):
		failure = errors.Join(failure, fmt.Errorf("the browser %d did not exit after SIGKILL", b.cmd.Process.Pid))
	}
	return failure
}

// endOnSignal waits for SIGINT or SIGTERM while the browser runs. On one,
// it ends the browser and removes its profile, since an ended test runs no
// cleanup, then restores the signal's default action and sends the signal
// to this process again, so it ends the test as it would have.
func (b *Browser) endOnSignal() {
	var sig os.Signal
	select {
	case <-b.cleanupDone:
		return
	case sig = <-b.signals:
	}
	if err := errors.Join(b.shutdown(), os.RemoveAll(b.profile)); err != nil {
		fmt.Fprintf(os.Stderr, "ending the browser on %v: %v\n", sig, err)
	}
	signal.Reset(os.Interrupt, syscall.SIGTERM)
	if err := syscall.Kill(os.Getpid(), sig.(syscall.Signal)); err != nil {
		fmt.Fprintf(os.Stderr, "ending the test on %v: %v\n", sig, err)
		os.Exit(1)
	}
}

// processes lists the browser and every process it started: its
// descendants, its process group, and anything naming its profile.
func (b *Browser) processes(all []listedProcess) []listedProcess {
	root := b.cmd.Process.Pid
	family := map[int]bool{root: true}
	for grew := true; grew; {
		grew = false
		for _, p := range all {
			if family[p.ppid] && !family[p.pid] {
				family[p.pid] = true
				grew = true
			}
		}
	}
	var out []listedProcess
	for _, p := range all {
		if family[p.pid] || b.belongs(p) {
			out = append(out, p)
		}
	}
	return out
}

// leftover returns the processes of started still running, and any other
// process that belongs to the browser.
func (b *Browser) leftover(all, started []listedProcess) []listedProcess {
	alive := map[int]string{}
	for _, p := range started {
		alive[p.pid] = p.command
	}
	var out []listedProcess
	for _, p := range all {
		if command, ok := alive[p.pid]; ok && command == p.command || b.belongs(p) {
			out = append(out, p)
		}
	}
	return out
}

// belongs reports whether p is in the browser's process group or names the
// browser's profile.
func (b *Browser) belongs(p listedProcess) bool {
	return ofBrowser(p, b.cmd.Process.Pid, b.profile)
}
