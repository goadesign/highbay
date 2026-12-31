//go:build browser

package testbrowser

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	// MissingExecutable tells a test runner how to supply its browser.
	MissingExecutable = "no Chromium-family browser found; install Google Chrome or Chromium, or set HIGHBAY_TEST_BROWSER to its executable"

	// browserEnv names the environment variable that selects the executable explicitly.
	browserEnv = "HIGHBAY_TEST_BROWSER"
)

// wellKnownBrowsers are the executables tried, in order, when browserEnv is
// unset: macOS application bundles, then names on PATH.
var wellKnownBrowsers = []string{
	"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
	"/Applications/Chromium.app/Contents/MacOS/Chromium",
	"google-chrome",
	"google-chrome-stable",
	"chromium",
	"chromium-browser",
}

// ExplicitExecutable verifies the configured browser path when present. An
// empty result lets the caller choose its usual browser discovery.
func ExplicitExecutable(t *testing.T) string {
	t.Helper()
	explicit := os.Getenv(browserEnv)
	if explicit == "" {
		return ""
	}
	info, err := os.Stat(explicit)
	require.NoError(t, err, "%s names a browser that does not exist", browserEnv)
	require.False(t, info.IsDir(), "%s must name the browser's executable, not a directory", browserEnv)
	return explicit
}

// FindExecutable returns the explicit or first installed Chromium executable.
// The caller chooses whether to fail or skip when no executable is found.
func FindExecutable(t *testing.T) string {
	t.Helper()
	if explicit := ExplicitExecutable(t); explicit != "" {
		return explicit
	}
	for _, candidate := range wellKnownBrowsers {
		if filepath.IsAbs(candidate) {
			if _, err := os.Stat(candidate); err == nil {
				return candidate
			}
			continue
		}
		if found, err := exec.LookPath(candidate); err == nil {
			return found
		}
	}
	return ""
}
