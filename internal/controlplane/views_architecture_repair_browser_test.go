//go:build browser && (darwin || linux)

// This file serves the architecture repair journey over real Highbay
// handlers and a test browser session, using a temporary Git project.
package controlplane

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestArchitectureRepairRecoveryInARealBrowser checks that two owner tabs
// act on the same saved proposal and that a stale Start cannot save or wake
// another repair. The browser scenario ends with Agreement to that evidence.
func TestArchitectureRepairRecoveryInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	fixture := newProposalArchitectureFixture(t, "gen/shared")
	cp, proposed := fixture.cp, fixture.card
	require.Equal(t, pageOwner, cp.team.Owner)
	user := WithPrincipal(t.Context(), Principal{ID: pageOwner, CallerID: pageUserID, Kind: CallerUser})
	initialBrief, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: proposed.ChangeID})
	require.NoError(t, err)
	initial, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &proposed.ChangeID, RequestRevision: &proposed.RequestRevision,
	})
	require.NoError(t, err)
	require.NotNil(t, initial.ProposalArchitecture)
	offer, available := initial.ProposalArchitecture.SeparateRepair.AsAvailable()
	require.True(t, available)
	team, ok := cp.team.Service.(*teamServiceFixture)
	require.True(t, ok)
	ps := startPageServer(t, cp)
	// Exercise the checkout recovery through the real Work and proposal
	// handlers with another branch at the same commit.
	directory := fixture.target.Directory
	branch, err := architectureRepairBranch(t.Context(), directory, fixture.target.Commit)
	require.NoError(t, err)
	const comparisonBranch = "compare-drawing-review"
	productionBuildGit(t, directory, "branch", comparisonBranch)
	ps.act("drawing-review-compare-branch", func() {
		productionBuildGit(t, directory, "switch", comparisonBranch)
	})
	ps.act("drawing-review-restore-branch", func() {
		productionBuildGit(t, directory, "switch", branch)
	})
	driveArchitectureRepairBrowser(t, node, ps.server.URL, proposed.ChangeID, proposed.RequestRevision)
	require.Equal(t, branch, productionBuildGit(t, directory, "branch", "--show-current"))

	agreed, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: proposed.ChangeID})
	require.NoError(t, err)
	require.Equal(t, StatusConfirmed, agreed.Status)
	require.NotNil(t, agreed.EarlyAgreementReview)
	assert.Equal(t, proposed.RequestRevision, agreed.EarlyAgreementReview.ProposalRevision)
	finalBrief, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: proposed.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, initialBrief.Brief, finalBrief.Brief)
	record := loadMetadataRecord(t, cp, proposed.ChangeID)
	require.Len(t, record.architectureRepairs, 2)
	assert.Equal(t, offer.RepairChangeID, record.architectureRepairs[0].ChangeID)
	assert.NotEqual(t, offer.RepairChangeID, record.architectureRepairs[1].ChangeID)
	for _, repair := range record.architectureRepairs {
		assert.True(t, repair.Abandoned)
		assert.Equal(t, proposed.RequestRevision, repair.ProposalRevision)
		assert.Equal(t, fixture.target.Commit, repair.StartingCommit)
	}
	review := record.latest().architectureReview
	require.NotNil(t, review)
	assert.True(t, review.Kept)
	require.NoError(t, cp.Close())
	var wakes []string
	for _, call := range team.recorded() {
		if change, ok := strings.CutPrefix(call, "wake:"); ok {
			wakes = append(wakes, change)
		}
	}
	assert.ElementsMatch(t, []string{
		record.architectureRepairs[0].ChangeID, record.architectureRepairs[1].ChangeID,
	}, wakes, "only the two accepted Starts wake the Architect")
	entries, err := os.ReadDir(filepath.Join(cp.cards.dir, briefsDirectory))
	require.NoError(t, err)
	briefs := slices.DeleteFunc(entries, func(entry os.DirEntry) bool {
		return !entry.IsDir() || strings.HasPrefix(entry.Name(), ".")
	})
	assert.Len(t, briefs, 3, "the original request and both accepted repairs are the only saved briefs")
}

// driveArchitectureRepairBrowser closes the browser before the caller
// verifies the saved state and drains any server-owned notices.
func driveArchitectureRepairBrowser(
	t *testing.T, node, origin, changeID, revision string,
) {
	t.Helper()
	devtools, stop := startMilestoneBrowser(t)
	defer stop()
	input, err := json.Marshal(map[string]any{
		"devtools":            devtools,
		"origin":              origin,
		"link":                pageLink,
		"change":              changeID,
		"revision":            revision,
		"architecture_repair": true,
		"capture_directory":   os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "architecture-repair.json")
	require.NoError(t, os.WriteFile(path, input, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, "../../ui/testing/browser_harness.cjs", path)
	output, err := command.CombinedOutput()
	require.NoError(t, err, "%s", output)
}
