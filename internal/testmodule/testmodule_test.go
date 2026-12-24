// This file tests compiler cache selection and the synthetic-version helpers
// that keep concurrent fixture publications from colliding.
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

// TestCompilerCacheUsesRunnerSettings covers inherited compiler storage and
// proves that callers without a reusable cache still own separate directories.
func TestCompilerCacheUsesRunnerSettings(t *testing.T) {
	inherited, override := t.TempDir(), t.TempDir()
	for _, tc := range []struct {
		name, goCache, testCache, shared string
	}{
		{name: "inherits an absolute Go cache", goCache: inherited, shared: inherited},
		{name: "prefers the test override", goCache: inherited, testCache: override, shared: override},
		{name: "keeps a private cache when Go disables caching", goCache: "off"},
		{name: "keeps a private cache for a relative Go cache", goCache: "relative"},
		{name: "keeps a private cache without runner settings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOCACHE", tc.goCache)
			t.Setenv("HIGHBAY_TEST_BUILD_CACHE", tc.testCache)

			first := CompilerCache(t)
			if tc.shared != "" {
				assert.Equal(t, tc.shared, first)
				assert.Equal(t, first, CompilerCache(t))
				return
			}
			assert.DirExists(t, first)
			assert.NotEqual(t, first, CompilerCache(t))
		})
	}

	t.Run("preserves a relative override for validation", func(t *testing.T) {
		t.Setenv("GOCACHE", inherited)
		t.Setenv("HIGHBAY_TEST_BUILD_CACHE", "relative")
		assert.Equal(t, "relative", CompilerCacheSetting())
	})
}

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

// TestSweepStaleSyntheticVersions proves the sweep removes a whole stale
// synthetic version — download files and extracted tree together — only
// when its exact generated grammar matches and its lifetime owner lock is
// free. A neighboring prefixed version it did not create survives, a fresh
// version survives, and a stale version whose owner still holds the lock
// survives until the lock is released.
func TestSweepStaleSyntheticVersions(t *testing.T) {
	cache := t.TempDir()
	// Surviving trees stay read-only; make them removable for TempDir
	// cleanup (registered after TempDir, so it runs first).
	t.Cleanup(func() {
		if err := filepath.WalkDir(cache, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				return os.Chmod(p, 0o700)
			}
			return nil
		}); err != nil {
			t.Logf("chmod surviving synthetic trees for cleanup: %v", err)
		}
	})
	modVerDir := filepath.Join(cache, "cache", "download", "github.com", "goadesign", "highbay", "@v")
	require.NoError(t, os.MkdirAll(modVerDir, 0o700))
	stale := time.Now().Add(-48 * time.Hour)
	writeAt := func(path string, at time.Time) {
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
		require.NoError(t, os.Chtimes(path, at, at))
	}
	parent := filepath.Join(cache, "github.com", "goadesign")
	makeTree := func(version string, at time.Time) string {
		tree := filepath.Join(parent, "highbay@"+version)
		require.NoError(t, os.MkdirAll(filepath.Join(tree, "sub"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(tree, "sub", "f.go"), []byte("x"), 0o400))
		require.NoError(t, os.Chmod(filepath.Join(tree, "sub"), 0o500))
		require.NoError(t, os.Chmod(tree, 0o500))
		require.NoError(t, os.Chtimes(tree, at, at))
		return tree
	}

	// Abandoned owned version: stale files and tree plus the owner file
	// its dead publisher left behind, unlocked.
	abandoned := "v0.99.0-test-cp.111-0123456789abcdef"
	writeAt(filepath.Join(modVerDir, abandoned+".info"), stale)
	writeAt(filepath.Join(modVerDir, abandoned+".zip"), stale)
	writeAt(filepath.Join(modVerDir, abandoned+".ownerlock"), stale)
	abandonedTree := makeTree(abandoned, stale)

	// Stale grammar-shaped version with no owner file: unproven, survives.
	ownerless := "v0.99.0-test-cp.444-0123456789abcdef"
	writeAt(filepath.Join(modVerDir, ownerless+".info"), stale)
	ownerlessTree := makeTree(ownerless, stale)

	// Fresh lock-only marker: a helper that just armed its lock before
	// publishing anything; survives on owner-file age alone.
	markerOnly := "v0.99.0-test-cp.555-0123456789abcdef"
	writeAt(filepath.Join(modVerDir, markerOnly+".ownerlock"), time.Now())

	// Mixed ages: stale data from an older publication but a fresh owner
	// file (a new helper armed its lock for this version after the data
	// was written, or the marker is simply newer). The newest age wins,
	// so the version survives until the marker itself ages out.
	mixed := "v0.99.0-test-cp.666-0123456789abcdef"
	writeAt(filepath.Join(modVerDir, mixed+".info"), stale)
	mixedTree := makeTree(mixed, stale)
	writeAt(filepath.Join(modVerDir, mixed+".ownerlock"), time.Now())

	// Neighboring prefixed version these helpers never created.
	neighbor := "v0.99.0-test-cp-tools"
	writeAt(filepath.Join(modVerDir, neighbor+".info"), stale)
	neighborTree := makeTree(neighbor, stale)

	// Fresh owned version.
	fresh := "v0.99.0-test-cp.333-0123456789abcdef"
	writeAt(filepath.Join(modVerDir, fresh+".info"), time.Now())
	freshTree := makeTree(fresh, time.Now())

	// Stale owned version whose owner is still live.
	live := "v0.99.0-test-cp.222-0123456789abcdef"
	writeAt(filepath.Join(modVerDir, live+".info"), stale)
	liveTree := makeTree(live, stale)
	release, err := LockSyntheticVersion(cache, live)
	require.NoError(t, err)

	writeAt(filepath.Join(modVerDir, "v0.3.0.info"), stale)

	require.NoError(t, SweepStaleSyntheticVersions(cache, "v0.99.0-test-cp", time.Hour))

	_, err = os.Stat(filepath.Join(modVerDir, abandoned+".info"))
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(abandonedTree)
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(filepath.Join(modVerDir, abandoned+".ownerlock"))
	assert.ErrorIs(t, err, os.ErrNotExist, "sweep removes the dead owner's file with its version")
	assert.FileExists(t, filepath.Join(modVerDir, neighbor+".info"))
	assert.DirExists(t, neighborTree)
	assert.FileExists(t, filepath.Join(modVerDir, fresh+".info"))
	assert.DirExists(t, freshTree)
	assert.FileExists(t, filepath.Join(modVerDir, live+".info"), "live owner's stale files survive the sweep")
	assert.DirExists(t, liveTree)
	assert.FileExists(t, filepath.Join(modVerDir, "v0.3.0.info"))
	assert.FileExists(t, filepath.Join(modVerDir, ownerless+".info"), "version with no owner file is unproven and survives")
	assert.DirExists(t, ownerlessTree)
	assert.FileExists(t, filepath.Join(modVerDir, markerOnly+".ownerlock"), "fresh lock-only marker survives")
	assert.FileExists(t, filepath.Join(modVerDir, mixed+".info"), "fresh owner file protects stale data")
	assert.DirExists(t, mixedTree)

	// Once the owner is gone (lock released, owner file left behind as a
	// dead publisher leaves it) and its marker has aged past the cutoff,
	// the same stale version is abandoned and the next sweep removes it
	// as a unit.
	require.NoError(t, release(false))
	require.NoError(t, os.Chtimes(filepath.Join(modVerDir, live+".ownerlock"), stale, stale))
	require.NoError(t, SweepStaleSyntheticVersions(cache, "v0.99.0-test-cp", time.Hour))
	_, err = os.Stat(filepath.Join(modVerDir, live+".info"))
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(liveTree)
	assert.ErrorIs(t, err, os.ErrNotExist)

	// Eventual cleanup: once the mixed version's owner file ages past the
	// cutoff too, the next sweep removes the whole version.
	require.NoError(t, os.Chtimes(filepath.Join(modVerDir, mixed+".ownerlock"), stale, stale))
	require.NoError(t, SweepStaleSyntheticVersions(cache, "v0.99.0-test-cp", time.Hour))
	_, err = os.Stat(filepath.Join(modVerDir, mixed+".info"))
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(mixedTree)
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(filepath.Join(modVerDir, mixed+".ownerlock"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}
