// This file tests the synthetic-version helpers testmodule provides so
// hermetic fixtures can publish into the shared host module cache without
// colliding with concurrent runs.
package testmodule

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUniqueSyntheticVersion proves every call returns a distinct version
// under the given prefix, so concurrent hermetic helpers publishing into
// the shared module cache never share a cache entry.
func TestUniqueSyntheticVersion(t *testing.T) {
	seen := map[string]struct{}{}
	for range 100 {
		version, err := UniqueSyntheticVersion("v0.99.0-test-cp")
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(version, "v0.99.0-test-cp."), version)
		_, duplicate := seen[version]
		assert.False(t, duplicate, "duplicate synthetic version %s", version)
		seen[version] = struct{}{}
	}
}

// TestSweepStaleSyntheticVersions proves the sweep removes only stale
// entries for the given prefix, from both the download cache and the
// extracted trees, and keeps fresh and unrelated entries.
func TestSweepStaleSyntheticVersions(t *testing.T) {
	cache := t.TempDir()
	modVerDir := filepath.Join(cache, "cache", "download", "github.com", "goadesign", "highbay", "@v")
	require.NoError(t, os.MkdirAll(modVerDir, 0o700))
	stale := time.Now().Add(-48 * time.Hour)
	writeAt := func(path string, at time.Time) {
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
		require.NoError(t, os.Chtimes(path, at, at))
	}
	writeAt(filepath.Join(modVerDir, "v0.99.0-test-cp.1-old.info"), stale)
	writeAt(filepath.Join(modVerDir, "v0.99.0-test-cp.2-new.info"), time.Now())
	writeAt(filepath.Join(modVerDir, "v0.3.0.info"), stale)

	parent := filepath.Join(cache, "github.com", "goadesign")
	staleTree := filepath.Join(parent, "highbay@v0.99.0-test-cp.1-old")
	require.NoError(t, os.MkdirAll(filepath.Join(staleTree, "sub"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(staleTree, "sub", "f.go"), []byte("x"), 0o400))
	require.NoError(t, os.Chmod(filepath.Join(staleTree, "sub"), 0o500))
	require.NoError(t, os.Chmod(staleTree, 0o500))
	require.NoError(t, os.Chtimes(staleTree, stale, stale))
	freshTree := filepath.Join(parent, "highbay@v0.99.0-test-cp.2-new")
	require.NoError(t, os.MkdirAll(freshTree, 0o700))
	require.NoError(t, os.Chmod(freshTree, 0o500))

	require.NoError(t, SweepStaleSyntheticVersions(cache, "v0.99.0-test-cp", time.Hour))

	_, err := os.Stat(filepath.Join(modVerDir, "v0.99.0-test-cp.1-old.info"))
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(staleTree)
	assert.ErrorIs(t, err, os.ErrNotExist)
	assert.FileExists(t, filepath.Join(modVerDir, "v0.99.0-test-cp.2-new.info"))
	assert.FileExists(t, filepath.Join(modVerDir, "v0.3.0.info"))
	assert.DirExists(t, freshTree)
}
