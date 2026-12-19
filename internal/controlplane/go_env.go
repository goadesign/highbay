// This file runs go env for the check helper's Go resolvers and tells
// whether the end of their context stopped it.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"syscall"
)

// ReadGoEnv runs `go env -json` for names under read and returns the values
// Go prints. env is the command's whole environment. The command's resolver
// for RunCheckHelper and this package's test resolver call it; each chooses
// its own environment, names and time limit.
//
// When the end of read stopped go env, the error wraps context.Cause(read),
// plus the process's exit error when go env had started. Any other failure is
// returned as go env or os/exec reported it. That includes a missing go
// command, and an exit with an error that happened before the kill took
// effect.
func ReadGoEnv(read context.Context, env, names []string) (map[string]string, error) {
	cmd := exec.CommandContext(read, "go", append([]string{"env", "-json"}, names...)...)
	cmd.Env = env
	if len(env) == 0 {
		// A nil Env would give go env this process's environment.
		cmd.Env = []string{}
	}
	// A successful Kill only means the signal was sent. Wait reports whether
	// it stopped the process. Wait returns only after Cancel does, so sent is
	// safe to read afterwards.
	sent := false
	cmd.Cancel = func() error {
		err := cmd.Process.Kill()
		sent = err == nil
		return err
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, goEnvFailure(read, sent, err)
	}
	var values map[string]string
	if err := json.Unmarshal(out, &values); err != nil {
		return nil, fmt.Errorf("decode the local Go settings: %w", err)
	}
	return values, nil
}

// goEnvFailure explains err, the failure of a go env command run under read.
// sent reports that the end of read sent the command a kill signal.
//
// The end of read stopped go env in two cases. os/exec returns read's own
// error when read ended before go env started, or when go env exited without
// an error after the kill was sent. Wait reports the process killed by
// SIGKILL when the signal Highbay sent stopped it. Then the error wraps
// context.Cause(read), plus err when it is the process's exit error.
// Otherwise go env failed on its own, and the error is err.
func goEnvFailure(read context.Context, sent bool, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("go env was stopped: %w", context.Cause(read))
	}
	var exit *exec.ExitError
	if sent && errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGKILL {
			return fmt.Errorf("go env was stopped: %w: %w", context.Cause(read), err)
		}
	}
	return err
}
