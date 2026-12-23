// This file runs bounded local Git commands for publishing approved changes
// and starters to the selected repository.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/procgroup"
)

// runMergeGit runs a bounded local Git command with no inherited repository
// redirects. The actual merge uses the same ort defaults as merge-tree, so
// branch-specific command options cannot change the tree after preflight.
// Git still follows the project's commit signing and supplied hooks path.
func runMergeGit(ctx context.Context, repo, hooks, branch string, args ...string) (string, error) {
	return runMergeGitWithInput(ctx, repo, hooks, branch, nil, args...)
}

// runMergeGitWithInput uses the same local Git protections for commands such
// as checkout-index that take path lists on standard input.
func runMergeGitWithInput(
	ctx context.Context, repo, hooks, branch string, input []byte, args ...string,
) (string, error) {
	cmd := mergeGitCommand(ctx, repo, hooks, branch, args...)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	return runMergeCommand(cmd, args[0])
}

// mergeGitCommand keeps content-merge configuration the same for planning
// and application. The caller chooses the hooks and where new objects go.
func mergeGitCommand(ctx context.Context, repo, hooks, branch string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo, "--no-optional-locks", "--no-replace-objects", "--no-lazy-fetch",
		"-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + hooks, "-c", "core.attributesFile=" + os.DevNull}, args...)...)
	_, env := modelsettings.Split(gitread.Environment())
	cmd.Env = append(env, "GIT_ATTR_NOSYSTEM=1", "GIT_ATTR_SOURCE=HEAD")
	if branch != "" {
		cmd.Env = append(cmd.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=branch."+branch+".mergeOptions", "GIT_CONFIG_VALUE_0=")
	}
	return cmd
}

// runMergeCommand drains bounded output and waits for Git's children to
// stop before returning an outcome the merge owner can act on.
func runMergeCommand(cmd *exec.Cmd, operation string) (string, error) {
	stdout := &cappedBuffer{limit: gitReadMaxOutput}
	stderr := &cappedBuffer{limit: gitReadMaxStderr}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	runErr, stopErr := procgroup.Run(cmd, syscall.SIGTERM, time.Second, 2*time.Second)
	if stopErr != nil {
		stopErr = fmt.Errorf("%w: %w", errMergeGitProcessActive, stopErr)
	}
	if err := errors.Join(runErr, stopErr); err != nil {
		details := strings.TrimSpace(stderr.buf.String() + "\n" + stdout.buf.String())
		return stdout.buf.String(), fmt.Errorf("git %s failed: %w\n%s", operation, err, details)
	}
	return stdout.buf.String(), nil
}
