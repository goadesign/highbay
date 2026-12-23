// Package procgroup runs a command in its own process group and stops the
// whole group, so a command that starts children (go build starting the
// compiler, a suite starting candidates and Temporal) never leaves them
// running after it returns.
package procgroup

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

// StopError reports a process group that Run or Stop could not confirm is
// empty. Processes the command started may still run and use its files, so a
// caller that gets a StopError keeps those files, and anything else the
// processes may use, instead of releasing them. A non-nil error from Stop,
// and a non-nil stopErr from Run, is always a *StopError itself; callers that
// join it with other errors find it with errors.As.
type StopError struct {
	// PGID is the ID of the process group that may still have processes.
	PGID int
	// Err says what Run or Stop observed.
	Err error
}

// pollInterval is how often Stop checks whether the group has emptied.
const pollInterval = 50 * time.Millisecond

// Run runs cmd to completion as the leader of a new process group and returns
// only once every process in that group has exited. When cmd's context is
// canceled, sig goes to the whole group, and grace, counted from that signal,
// bounds how long the group gets to stop on its own: the command to exit and
// flush its output, and the processes it started to finish their own cleanup,
// such as git removing its lock files. The command's exit does not extend
// grace, and a group sent SIGKILL gets no such wait. Whatever ended the
// command, every process still left in the group is then killed and Run waits
// up to stopTimeout for the group to empty. A group that stopped on its own
// within grace is not signaled again. A command that exits without a
// cancellation has its remaining processes killed at once.
//
// runErr is cmd's own result, as from exec.Cmd.Run. stopErr is nil once the
// group is confirmed empty, and then the caller may release what the command
// used. Otherwise it is a *StopError, and the caller must keep whatever the
// remaining processes may use. cmd must come from exec.CommandContext.
func Run(cmd *exec.Cmd, sig syscall.Signal, grace, stopTimeout time.Duration) (runErr, stopErr error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// signaled is when Cancel signaled the group. cmd.Run returns only after
	// the goroutine that calls Cancel has finished, so reading it then is safe.
	var signaled time.Time
	cmd.Cancel = func() error {
		signaled = time.Now()
		return syscall.Kill(-cmd.Process.Pid, sig)
	}
	cmd.WaitDelay = grace
	runErr = cmd.Run()
	if cmd.Process == nil {
		return runErr, nil
	}
	// After a cancel signal other than SIGKILL, the group gets the rest of
	// grace to stop on its own. A group confirmed empty is done and is not
	// signaled again: its number may already lead a new group. A group still
	// running, or one the check could not observe, goes to Stop, whose own
	// result alone says whether the group emptied.
	if !signaled.IsZero() && sig != syscall.SIGKILL {
		if empty, err := awaitEmpty(cmd.Process.Pid, signaled.Add(grace)); empty && err == nil {
			return runErr, nil
		}
	}
	return runErr, Stop(cmd.Process.Pid, stopTimeout)
}

// Stop kills every process remaining in the group led by pgid and waits, up to
// timeout, until the group no longer exists. A group that does not empty in
// time is an error; the caller must then not release resources its remaining
// processes may use. EPERM does not mean the group is gone: on macOS,
// signaling a group whose remaining members have exited but are not yet
// reaped can fail with EPERM, and EPERM also reports a real permission
// denial. So EPERM from the kill, as from the checks that follow, means
// waiting, and Stop succeeds only once the group no longer exists (ESRCH).
func Stop(pgid int, timeout time.Duration) error {
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, syscall.EPERM) {
		return &StopError{PGID: pgid, Err: fmt.Errorf("kill process group %d: %w", pgid, err)}
	}
	empty, err := awaitEmpty(pgid, time.Now().Add(timeout))
	if err != nil {
		return err
	}
	if !empty {
		return &StopError{PGID: pgid, Err: fmt.Errorf("process group %d still has processes after %s", pgid, timeout)}
	}
	return nil
}

// Error says what Run or Stop observed.
func (e *StopError) Error() string {
	return e.Err.Error()
}

// Unwrap returns what Run or Stop observed.
func (e *StopError) Unwrap() error {
	return e.Err
}

// awaitEmpty waits until the group led by pgid no longer exists or deadline
// passes, and reports whether the group is gone. EPERM means waiting, as Stop
// explains; any other failure to check the group is a *StopError.
func awaitEmpty(pgid int, deadline time.Time) (bool, error) {
	for {
		err := syscall.Kill(-pgid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return true, nil
		}
		if err != nil && !errors.Is(err, syscall.EPERM) {
			return false, &StopError{PGID: pgid, Err: fmt.Errorf("check process group %d: %w", pgid, err)}
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		time.Sleep(pollInterval)
	}
}
