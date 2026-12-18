// This file checks how the native check helper selects Go and its cache settings.
package main

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckGoToolchainKeepsDeveloperCaches verifies the settings selected by
// the actual check command, including authentication only for module loading.
func TestCheckGoToolchainKeepsDeveloperCaches(t *testing.T) {
	cache, modules := t.TempDir(), t.TempDir()
	t.Setenv("GOCACHE", cache)
	t.Setenv("GOMODCACHE", modules)
	t.Setenv("GOPROXY", "file:///fixture-go-proxy")
	t.Setenv("GOAUTH", "netrc")
	t.Setenv("HIGHBAY_TEST_PRIVATE_ENV", "fixture")
	tool, err := checkGoToolchain(t.Context())
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(tool.Executable))
	assert.Contains(t, tool.Env, "GOCACHE="+cache)
	assert.Contains(t, tool.Env, "GOMODCACHE="+modules)
	assert.Contains(t, tool.Env, "GOWORK=off")
	assert.NotContains(t, tool.Env, "GOAUTH=netrc")
	assert.NotContains(t, tool.Env, "GOPROXY=file:///fixture-go-proxy")
	assert.Contains(t, tool.ResolveEnv, "GOAUTH=netrc")
	assert.Contains(t, tool.ResolveEnv, "GOPROXY=file:///fixture-go-proxy")
	assert.NotContains(t, tool.ResolveEnv, "HIGHBAY_TEST_PRIVATE_ENV=fixture")
}
