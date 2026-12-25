//go:build browser && (darwin || linux)

// This browser test checks that a held feature's migration action is fully
// reachable when the owner reopens its saved request.
package controlplane

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestViewsPageKeepsMigrationPlanActionReachableInARealBrowser checks the
// held feature's primary action at desktop and phone widths before scrolling.
// A click near its lower edge on the phone asks the Architect once and leaves
// the migration waiting for the Architect on the checked commit.
func TestViewsPageKeepsMigrationPlanActionReachableInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}

	// Let the checks finish on another checkout so returning to the checked
	// commit offers the owner the saved migration's first notice.
	fixture := newHeldBaselineProject(t)
	require.Equal(t, pageOwner, fixture.opts.Team.Owner, "the browser session owns the migration")
	featureID := startAwayMigration(t, fixture, true)
	fixture.passAway(t)
	fixture.returnToChecked(t)
	before := readAwayMigration(t, fixture)
	require.Equal(t, "ready_to_plan", before.State)
	require.Equal(t, &featureID, before.FeatureChangeID)
	require.Empty(t, migrationWakes(fixture))

	// Serve the real change page and accept its write through the owner session.
	devtools, stop := startMilestoneBrowser(t)
	defer stop()
	server := startPageServer(t, fixture.cp)
	raw, err := json.Marshal(map[string]any{
		"devtools": devtools, "origin": server.server.URL, "link": pageLink,
		"migration_plan_action": true, "change": featureID,
	})
	require.NoError(t, err)
	input := filepath.Join(t.TempDir(), "migration-plan-action.json")
	require.NoError(t, os.WriteFile(input, raw, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, node, "../../ui/testing/browser_harness.cjs", input).CombinedOutput()
	require.NoError(t, err, "%s", output)

	// Read the same migration back after the browser's accepted request.
	after := readAwayMigration(t, fixture)
	assert.Equal(t, before.MigrationChangeID, after.MigrationChangeID)
	assert.Equal(t, before.StartingCommit, after.StartingCommit)
	assert.Equal(t, "waiting_for_architect", after.State)
	assert.Equal(t, []string{"wake-migration"}, migrationWakes(fixture))
}
