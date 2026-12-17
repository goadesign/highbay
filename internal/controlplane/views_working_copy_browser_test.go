//go:build browser && (darwin || linux)

// This test renders the Build file review and its return states in Chromium.
package controlplane

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestViewsPageShowsWorkingCopyFilesInARealBrowser inspects a current file
// and goes back to its row on a phone and to the review on desktop.
func TestViewsPageShowsWorkingCopyFilesInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	fixture, _ := newWorkingCopyPageFixture(t)
	ps := startPageServer(t, fixture)
	devtools, stop := startMilestoneBrowser(t)
	defer stop()
	raw, err := json.Marshal(map[string]any{
		"devtools": devtools, "origin": ps.server.URL, "link": pageLink,
		"working_copy_review": true, "capture_directory": os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NoError(t, err)
	input := filepath.Join(t.TempDir(), "working-copy.json")
	require.NoError(t, os.WriteFile(input, raw, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, node, "../../ui/testing/browser_harness.cjs", input).CombinedOutput()
	require.NoError(t, err, "%s", output)
}
