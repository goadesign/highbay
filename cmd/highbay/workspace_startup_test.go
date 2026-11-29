// This file checks workspace Git admission through startup and settings callers
// with a real stand-in process and a shortened private deadline factory.
package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/verify"
)

// TestWorkspaceGitAdmission checks the actual startup and settings boundaries:
// both request the shared 30s policy, refuse failed Git reads before writes, and
// give a recovery step for the command being attempted.
func TestWorkspaceGitAdmission(t *testing.T) {
	for _, caller := range []string{"startup", "verification", "promotion"} {
		for _, outcome := range []struct {
			name    string
			script  string
			message string
			timeout bool
		}{
			{name: "timeout", script: "exec /bin/sleep 60\n", message: "timed out", timeout: true},
			{name: "execution error", script: "printf 'fatal: repository unavailable\\n' >&2\nexit 7\n", message: "repository unavailable"},
		} {
			t.Run(caller+"/"+outcome.name, func(t *testing.T) {
				workspace, err := abspath.Eval(t.TempDir())
				require.NoError(t, err)
				state, err := project.Discover(t.TempDir(), workspace)
				require.NoError(t, err)
				bin := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+outcome.script), 0o700))
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				called := false
				withTimeout := func(ctx context.Context, allowance time.Duration) (context.Context, context.CancelFunc) {
					called = true
					assert.Equal(t, 30*time.Second, allowance)
					assert.Equal(t, verify.WorkspaceGitTimeout, allowance)
					if outcome.timeout {
						allowance = 100 * time.Millisecond
					}
					return context.WithTimeout(ctx, allowance)
				}
				step := "run highbay again"
				if caller == "startup" {
					_, err = configureProjectWorkspaceWithTimeout(state, withTimeout)
				} else {
					var snapshot []byte
					snapshot, err = validatedSettingsWithTimeout(caller, filepath.Join(t.TempDir(), "settings.json"), state, withTimeout)
					assert.Nil(t, snapshot)
					step = "run highbay " + caller + " set <file> again"
				}
				require.Error(t, err)
				assert.True(t, called)
				assert.Contains(t, err.Error(), "git rev-parse")
				assert.Contains(t, err.Error(), outcome.message)
				assert.Contains(t, err.Error(), step)
				assert.Equal(t, outcome.timeout, errors.Is(err, context.DeadlineExceeded))
				var exitErr *exec.ExitError
				assert.ErrorAs(t, err, &exitErr)
				_, statErr := os.Stat(state.Dir)
				assert.ErrorIs(t, statErr, os.ErrNotExist, "failed admission must not create private project state")
				entries, readErr := os.ReadDir(workspace)
				require.NoError(t, readErr)
				assert.Empty(t, entries, "failed admission must not change the workspace")
			})
		}
	}
}

// TestSharedBuildCacheRejectsWorkspaceBeforeWriting verifies that a bad
// operator cache path is refused before creating any cache or project state.
func TestSharedBuildCacheRejectsWorkspaceBeforeWriting(t *testing.T) {
	workspace, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	state, err := project.Discover(workspace, workspace)
	require.NoError(t, err)
	_, err = configureProjectWorkspace(state)
	require.ErrorContains(t, err, "build cache directory")
	assert.NoDirExists(t, filepath.Join(workspace, "build-cache"))
	assert.NoDirExists(t, state.Dir)
}

// TestProjectToolDirFollowsState rejects a tool directory redirected into the
// workspace and finds the replacement at the loaded state's operator root.
func TestProjectToolDirFollowsState(t *testing.T) {
	workspace, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	operator, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	state, err := project.Discover(operator, workspace)
	require.NoError(t, err)
	tools := filepath.Join(operator, "tools")
	require.NoError(t, os.Symlink(workspace, tools))
	_, err = configureProjectWorkspace(state)
	require.ErrorContains(t, err, "build tools directory")
	assert.NoDirExists(t, state.Dir)
	require.NoError(t, os.Remove(tools))
	config, err := configureProjectWorkspace(state)
	require.NoError(t, err)
	assert.Equal(t, tools, config.toolsDir)
}

// TestLocalBuildToolDirRejectsEnclosingGitWorkspace calls both installation
// entry points with the configured tool root inside the project's Git tree.
func TestLocalBuildToolDirRejectsEnclosingGitWorkspace(t *testing.T) {
	root := t.TempDir()
	git := exec.CommandContext(t.Context(), "git", "init", "-q", root)
	output, err := git.CombinedOutput()
	require.NoError(t, err, "%s", output)
	target := filepath.Join(root, "services", "intake")
	require.NoError(t, os.MkdirAll(target, 0o700))
	config := filepath.Join(root, "untrusted-config")
	runtime := testProjectRuntimeAt(config)
	t.Run("up from nested workspace", func(t *testing.T) {
		t.Chdir(target)
		err := runtime.runUp([]string{"-protobuf"}, io.Discard)
		require.ErrorContains(t, err, "must be outside the workspace")
		assert.NoDirExists(t, config)
	})
	t.Run("generate against nested target", func(t *testing.T) {
		t.Chdir(t.TempDir())
		_, err := runtime.protobufResolver(false, io.Discard, target)(t.Context())
		require.ErrorContains(t, err, "must be outside the workspace")
		assert.NoDirExists(t, config)
	})
}
