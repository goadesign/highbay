// This file selects compiler storage at trusted test composition roots. Test
// scratch and deliberately cold/lifecycle controls keep their own directories.
package testmodule

import (
	"os"
	"path/filepath"
	"testing"
)

// CompilerCacheSetting returns the explicit test override, then the absolute
// cache the Go runner passed to the tests. An empty result leaves cache storage
// to the fixture owner. A relative explicit override is returned to the
// caller's existing path validation instead of being replaced by GOCACHE.
func CompilerCacheSetting() string {
	if cache := os.Getenv("HIGHBAY_TEST_BUILD_CACHE"); cache != "" {
		return cache
	}
	if cache := os.Getenv("GOCACHE"); filepath.IsAbs(cache) {
		return cache
	}
	return ""
}

// CompilerCache selects the runner's compiler cache or allocates one for the
// test. Callers testing isolation or cleanup must supply their own directories.
func CompilerCache(t testing.TB) string {
	t.Helper()
	cache := CompilerCacheSetting()
	if cache == "" {
		return t.TempDir()
	}
	if !filepath.IsAbs(cache) {
		t.Fatalf("HIGHBAY_TEST_BUILD_CACHE must be absolute: %q", cache)
	}
	return cache
}
