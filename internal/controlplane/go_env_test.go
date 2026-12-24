// This file checks how ReadGoEnv names a go env command that failed after its
// context ended.
package controlplane

import (
	"context"
	"errors"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGoEnvFailureNamesTheStopOnlyWhenItEndedGoEnv gives goEnvFailure real
// process results under an ended context. A sent kill signal names the end of
// the context only when Wait reports the process killed. An exit with an error
// that happened before the kill took effect stays go env's own failure.
func TestGoEnvFailureNamesTheStopOnlyWhenItEndedGoEnv(t *testing.T) {
	t.Parallel()
	cause := errors.New("the operation ended")
	read, end := context.WithCancelCause(t.Context())
	end(cause)
	exited := exec.Command("sh", "-c", "exit 3").Run()
	killedItself := exec.Command("sh", "-c", "kill -KILL $$").Run()
	for _, tc := range []struct {
		// name describes how go env ended.
		name string
		// err is what os/exec returned for the command.
		err error
		// sent reports that the end of the context sent the kill signal.
		sent bool
		// stopped reports that the failure names the context's end.
		stopped bool
		// code is the exit code the failure keeps, or -1 for a signal.
		code int
	}{
		{"exited 3 after the kill was sent", exited, true, false, 3},
		{"killed by the kill that was sent", killedItself, true, true, -1},
		{"killed when no kill was sent", killedItself, false, false, -1},
		{"os/exec reported the context's end", context.Canceled, false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := goEnvFailure(read, tc.sent, tc.err)
			assert.Equal(t, tc.stopped, errors.Is(err, cause), "names the context's end: %v", err)
			if tc.code == 0 {
				return
			}
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit)
			assert.Equal(t, tc.code, exit.ExitCode())
		})
	}
}
