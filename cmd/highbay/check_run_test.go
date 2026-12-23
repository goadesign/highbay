// This file checks how the native check helper selects Go and its cache settings.
package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckGoToolchainKeepsDeveloperCaches verifies the settings selected by
// the actual check command, including authentication and Git fetch settings
// only for module loading.
func TestCheckGoToolchainKeepsDeveloperCaches(t *testing.T) {
	cache, modules := t.TempDir(), t.TempDir()
	t.Setenv("GOCACHE", cache)
	t.Setenv("GOMODCACHE", modules)
	t.Setenv("GOPROXY", "file:///fixture-go-proxy")
	t.Setenv("GOAUTH", "netrc")
	t.Setenv("HIGHBAY_TEST_PRIVATE_ENV", "fixture")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "color.ui")
	t.Setenv("GIT_CONFIG_VALUE_0", "always")
	tool, err := checkGoToolchain(t.Context())
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(tool.Executable))
	assert.Contains(t, tool.Env, "GOCACHE="+cache)
	assert.Contains(t, tool.Env, "GOMODCACHE="+modules)
	assert.Contains(t, tool.Env, "GOWORK=off")
	assert.NotContains(t, tool.Env, "GOAUTH=netrc")
	assert.NotContains(t, tool.Env, "GOPROXY=file:///fixture-go-proxy")
	assert.NotContains(t, tool.Env, "GIT_CONFIG_COUNT=1")
	assert.NotContains(t, tool.Env, "GIT_CONFIG_KEY_0=fetch.unpackLimit")
	assert.Contains(t, tool.ResolveEnv, "GOAUTH=netrc")
	assert.Contains(t, tool.ResolveEnv, "GOPROXY=file:///fixture-go-proxy")
	for _, setting := range []string{
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=fetch.unpackLimit", "GIT_CONFIG_VALUE_0=1",
	} {
		assert.True(t, slices.Contains(tool.ResolveEnv, setting), "missing dependency setting %s", setting)
	}
	assert.False(t, slices.Contains(tool.ResolveEnv, "GIT_CONFIG_KEY_0=color.ui"))
	assert.NotContains(t, tool.ResolveEnv, "HIGHBAY_TEST_PRIVATE_ENV=fixture")
}

// TestCheckGoToolchainReportsWhyTheReadEnded runs a fake go command and checks
// that only an operation ending during the read reports that end. The resolver's
// own limit, a missing go command and a failure go reports stay distinct.
func TestCheckGoToolchainReportsWhyTheReadEnded(t *testing.T) {
	t.Run("operation ends while go env runs", func(t *testing.T) {
		ready := installHeldGo(t)
		operation, end := context.WithCancel(t.Context())
		defer end()
		done := make(chan error, 1)
		go func() {
			_, err := checkGoToolchain(operation)
			done <- err
		}()
		started := make(chan error, 1)
		go func() {
			_, err := os.ReadFile(ready)
			started <- err
		}()
		select {
		case err := <-started:
			require.NoError(t, err)
		case err := <-done:
			t.Fatalf("go env ended before the operation did: %v", err)
		}
		end()
		err := <-done
		require.ErrorIs(t, err, context.Canceled)
		assert.NotErrorIs(t, err, errGoSettingsTimeLimit)
	})
	t.Run("operation ended before go env started", func(t *testing.T) {
		installHeldGo(t)
		operation, end := context.WithCancel(t.Context())
		end()
		_, err := checkGoToolchain(operation)
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("the resolver's limit ends go env", func(t *testing.T) {
		installHeldGo(t)
		_, err := readGoToolchain(t.Context(), time.Millisecond)
		require.ErrorIs(t, err, errGoSettingsTimeLimit)
		assert.NotErrorIs(t, err, context.Canceled)
		assert.NotErrorIs(t, err, context.DeadlineExceeded)
	})
	t.Run("go env fails on its own", func(t *testing.T) {
		installFakeGo(t, "exit 3\n")
		_, err := checkGoToolchain(t.Context())
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit)
		assert.Equal(t, 3, exit.ExitCode())
		assert.NotErrorIs(t, err, context.Canceled)
		assert.NotErrorIs(t, err, errGoSettingsTimeLimit)
	})
	t.Run("missing go stays missing after the operation ends", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		operation, end := context.WithCancel(t.Context())
		end()
		_, err := checkGoToolchain(operation)
		require.ErrorIs(t, err, exec.ErrNotFound)
		assert.NotErrorIs(t, err, context.Canceled)
		assert.Regexp(t, `^Install Go or add it to PATH, then retry the check\.\n`, err.Error())
	})
}

// installHeldGo installs a go command that opens the returned FIFO to say it
// started, then waits for a writer on a second FIFO that never comes. The
// shell waits inside open and starts no child, so a kill ends it and closes
// its output. Cleanup releases both FIFOs if a failing test left a reader.
func installHeldGo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	ready, hold := filepath.Join(dir, "ready"), filepath.Join(dir, "hold")
	require.NoError(t, syscall.Mkfifo(ready, 0o600))
	require.NoError(t, syscall.Mkfifo(hold, 0o600))
	t.Setenv("HIGHBAY_TEST_GO_READY", ready)
	t.Setenv("HIGHBAY_TEST_GO_HOLD", hold)
	installFakeGo(t, "printf started > \"$HIGHBAY_TEST_GO_READY\"\nexec cat < \"$HIGHBAY_TEST_GO_HOLD\"\n")
	t.Cleanup(func() {
		releaseFIFO(t, hold)
		releaseFIFO(t, ready)
	})
	return ready
}

// installFakeGo puts a shell script named go alone on PATH.
func installFakeGo(t *testing.T, body string) {
	t.Helper()
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\n"+body), 0o700))
	t.Setenv("PATH", bin)
}

// releaseFIFO opens path for writing without waiting and closes it, which
// ends a reader still blocked opening it. ENXIO means no reader is waiting.
func releaseFIFO(t *testing.T, path string) {
	t.Helper()
	fifo, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ENXIO) {
		return
	}
	if assert.NoError(t, err) {
		assert.NoError(t, fifo.Close())
	}
}
