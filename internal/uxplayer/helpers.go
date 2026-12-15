// This file is the preview executable's check and verification boundary.
// Checks use fixture results; verification uses the real supervisor and evaluator.
package uxplayer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// RunFixtureCommand runs a check or verification when the caller starts the
// preview or browser test executable with the corresponding child arguments.
// It returns false for arguments that belong to the caller's normal entry point.
func RunFixtureCommand(args []string, in io.Reader, out, errLog io.Writer) (bool, error) {
	switch {
	case len(args) == 1 && args[0] == "fixture-check":
		return true, fixtureCheck(in, out)
	case len(args) == 4 && args[0] == "verify-run":
		self, err := os.Executable()
		if err != nil {
			return true, err
		}
		return true, fixtureVerification(args[1], args[2], args[3], self, out, errLog)
	default:
		return false, nil
	}
}

// checkCommand is invoked through the project's normal check helper launcher.
func checkCommand(self string) controlplane.CheckHelper {
	return func() *exec.Cmd {
		return exec.Command(self, "fixture-check")
	}
}

// fixtureCheck returns deterministic outcomes in the helper process. It
// checks the operation's inherited directory before writing its public output.
func fixtureCheck(in io.Reader, out io.Writer) error {
	var spec struct {
		Tool string `json:"tool"`
		Dir  string `json:"dir"`
	}
	if err := json.NewDecoder(in).Decode(&spec); err != nil {
		return err
	}
	dir := os.NewFile(3, "check operation")
	if dir == nil {
		return errors.New("missing check operation descriptor")
	}
	defer dir.Close()
	expected, err := dir.Stat()
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(spec.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	actual, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(expected, actual) {
		return errors.New("check operation directory does not match its descriptor")
	}
	message := "The fixture checks passed.\n"
	if err := root.WriteFile("output.log", []byte(message), 0o600); err != nil {
		return err
	}
	if err := root.WriteFile("output.json", []byte(fmt.Sprintf(
		"{\"captured\":%d,\"dropped\":0}", len(message))), 0o600); err != nil {
		return err
	}
	switch spec.Tool {
	case "run_baseline_check":
		return json.NewEncoder(out).Encode(map[string]any{"baseline": map[string]string{
			"state": "passed", "message": message,
		}})
	case "check_project":
		return json.NewEncoder(out).Encode(map[string]any{"check": &genhighbay.ProjectCheckCompleted{
			Passed: true, Message: message, NextActions: []genhighbay.BuilderNextAction{},
		}})
	default:
		return fmt.Errorf("the preview does not script check %q", spec.Tool)
	}
}

// fixtureVerification keeps the actual process and result contracts of a
// verification run. The fixture repository's suite contains no model call.
func fixtureVerification(role, dir, cache, self string, out, errLog io.Writer) error {
	switch role {
	case "supervise":
		return verifyrun.Supervise(dir, []string{self}, cache)
	case "execute":
		return verifyrun.Execute(dir, func(
			ctx context.Context, plan verify.Plan, env []string, values map[string]string,
			record verify.ProgressRecorder,
		) (verify.Report, error) {
			return verify.RunWithStartup(ctx, plan, env, values, cache, record)
		}, out, errLog)
	default:
		return fmt.Errorf("unknown fixture verification process %q", role)
	}
}
