//go:build browser && (darwin || linux)

// These helpers share the project browser suite's prerequisite checks with
// the external project_test UX scenario runner.
package project

import (
	"testing"

	"github.com/goadesign/highbay/internal/testbrowser"
)

// FindTestBrowser locates a Chromium-family executable or skips the test.
func FindTestBrowser(t *testing.T) string {
	t.Helper()
	executable := testbrowser.FindExecutable(t)
	if executable == "" {
		t.Skip(testbrowser.MissingExecutable)
	}
	return executable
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
