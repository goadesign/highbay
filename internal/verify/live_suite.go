// This file starts a prepared suite for interactive use.
package verify

import (
	"context"
	"io"
	"os/exec"
	"syscall"

	"github.com/goadesign/highbay/internal/buildversion"
)

// StartLiveSuite checks the generated runtime before launching the prepared
// suite. The live executor owns its process group and existing ready stream.
func StartLiveSuite(
	ctx context.Context, plan Plan, prep Prepared, environment []string, values map[string]string,
	out, diagnostics io.Writer,
) (func() error, error) {
	env := LiveProgramEnv(plan, environment)
	required := buildversion.Current()
	if plan.Tests == TestsWritten && (required != "" || plan.Startup != nil) {
		declaration, err := prep.runner.describe(ctx, env, prep.SuiteBin)
		if err != nil {
			return nil, err
		}
		if err := checkSuiteRuntime(plan, declaration, required); err != nil {
			return nil, err
		}
	}
	launch, err := prepareLaunchInvocation(ctx, plan.Startup, prep, values)
	if err != nil {
		return nil, err
	}
	args := append([]string{"--live"}, prep.ArtifactFlags...)
	if launch != nil {
		args = append(args, "--launch-setup", launch.file)
	}
	cmd := exec.CommandContext(ctx, prep.SuiteBin, args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = out, diagnostics
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	if launch != nil {
		return startSuiteWithValues(cmd, launch.values)
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd.Wait, nil
}
