// These tests cover run ownership and teardown when native startup is aborted.
package suite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/depinstall"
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

// TestNativeInfrastructureOutlivesStartup checks shutdown ownership with both
// native servers. It takes about a second with tools installed in the native
// integration job; the root partition exercises the startup and cleanup shims.
func TestNativeInfrastructureOutlivesStartup(t *testing.T) {
	if testing.Short() || os.Getenv("HIGHBAY_TEST_DOWNLOAD_BUILD_TOOLS") != "1" {
		t.Skip("uses the native integration job's Redis and Temporal executables")
	}
	for _, test := range []struct {
		name  string
		needs InfrastructureNeeds
	}{
		{"redis", InfrastructureNeeds{Pulse: true}},
		{"temporal", InfrastructureNeeds{Temporal: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.needs.Pulse {
				_, err := depinstall.ResolveBuildTools(t.Context(), "", depinstall.Redis, depinstall.Options{})
				if errors.Is(err, depinstall.ErrRedisUnavailable) {
					t.Skip("Redis or Valkey 7+ is unavailable")
				}
				require.NoError(t, err)
			}
			startup, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			infra, err := StartClusterInfrastructure(startup, "", test.needs)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, infra.Close()) })
			first, err := infra.Scenario(t.Context())
			require.NoError(t, err)
			cancel()
			if test.needs.Pulse {
				db := redis.NewClient(&redis.Options{Addr: first.PulseAddress, Password: first.PulsePassword, Protocol: 2, MaxRetries: -1})
				defer func() { require.NoError(t, db.Close()) }()
				require.Never(t, func() bool {
					return db.Ping(t.Context()).Err() != nil
				}, 200*time.Millisecond, 10*time.Millisecond)
			} else {
				select {
				case <-infra.temporal.done:
					t.Fatal("startup cancellation also stopped the owned Temporal process")
				case <-time.After(200 * time.Millisecond):
				}
			}
			second, err := infra.Scenario(t.Context())
			require.NoError(t, err)
			require.NotEqual(t, first.Namespace, second.Namespace)
			require.NoError(t, infra.Close())
		})
	}
}
