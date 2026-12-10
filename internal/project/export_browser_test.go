//go:build browser && (darwin || linux)

// This test-only bridge exposes the package's leak-checked Chromium launcher
// to external package project_test suites so they never duplicate browser
// process lifecycle management or introduce import cycles with internal/uxplayer.
package project

import "testing"

// TestBrowserHandle wraps one running headless Chromium browser started by
// StartTestBrowser.
type TestBrowserHandle struct {
	inner *realBrowser
}

// DevTools returns the WebSocket URL of the browser's DevTools endpoint.
func (h *TestBrowserHandle) DevTools() string {
	return h.inner.devtools
}

// StopAndCheck shuts the browser down and fails the test if any child process
// outlives it.
func (h *TestBrowserHandle) StopAndCheck(t *testing.T) {
	t.Helper()
	h.inner.stopAndCheck(t)
}

// FindTestBrowser locates a Chromium-family executable or skips the test.
func FindTestBrowser(t *testing.T) string {
	t.Helper()
	return findBrowser(t)
}

// StartTestBrowser launches a leak-checked headless browser on profile.
func StartTestBrowser(t *testing.T, executable, profile string) *TestBrowserHandle {
	t.Helper()
	return &TestBrowserHandle{inner: startBrowser(t, executable, profile)}
}

// SkipWithoutNodeWebSocket skips when Node lacks the built-in WebSocket client.
func SkipWithoutNodeWebSocket(t *testing.T, node string) {
	t.Helper()
	skipWithoutNodeWebSocket(t, node)
}

// MissingPageTool fails or skips when an external browser-test tool is absent.
func MissingPageTool(t *testing.T, reason string) {
	t.Helper()
	missingPageTool(t, reason)
}
