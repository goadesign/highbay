// These tests cover run ownership and teardown when native startup is aborted.
package suite

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClusterInfrastructureWithoutNativeServices(t *testing.T) {
	t.Setenv("PATH", "")
	infra, err := StartClusterInfrastructure(t.Context(), "unused", InfrastructureNeeds{})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, infra.Close()) })
	first, err := infra.Scenario(t.Context())
	require.NoError(t, err)
	second, err := infra.Scenario(t.Context())
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(first.Namespace, "sc-"))
	assert.NotEqual(t, first.Namespace, second.Namespace)
	assert.Empty(t, first.TemporalAddress)
	assert.Empty(t, first.PulseAddress)
	assert.DirExists(t, infra.Directory())
	require.NoError(t, infra.Close())
	assert.NoDirExists(t, infra.Directory())
}

func TestTemporalStartupCancellationReapsChild(t *testing.T) {
	dir := t.TempDir()
	shim := filepath.Join(dir, "temporal")
	require.NoError(t, os.WriteFile(shim, []byte("#!/bin/sh\necho $$ > child.pid\nexec /bin/sleep 5\n"), 0o700))
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	result := make(chan error, 1)
	go func() {
		_, err := startTemporalDev(ctx, shim, dir)
		result <- err
	}()
	var pid int
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(filepath.Join(dir, "child.pid"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil && pid > 0
	}, 2*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case err := <-result:
		assert.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("startup cancellation did not complete")
	}
	assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH)
}
