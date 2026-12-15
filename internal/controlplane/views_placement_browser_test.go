//go:build browser && (darwin || linux)

// This test renders service placement and recovery from an older generation
// record in the real proposal views.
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

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
)

func TestViewsPageShowsServicePlacementInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	key := "refunds"
	author := asCaller(pageOwner, CallerGuide)
	propose := func(id string, evaluated *designeval.SystemEvaluation) *genhighbay.ChangeCard {
		t.Helper()
		op := seedStudioRefreshOp(t, cp, pageOwner, id, id, evaluated)
		card, err := proposeWithBriefFixture(t, cp, author, "Add refunds", &genhighbay.ProposeChangePayload{
			ChangeID: id, StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
		})
		require.NoError(t, err)
		return card
	}
	choosing := baseStudioSystemEval()
	choosing.ServiceContracts = append(choosing.ServiceContracts, &genhighbay.StudioServiceContract{
		ServiceKey: key, Title: "Refunds",
	})
	choosing.Outcome = designeval.OutcomeSucceededWithDiagnostics
	choosing.Diagnostics = []*genhighbay.StudioDesignDiagnostic{{
		Code: "service_location", TargetKey: &key,
		Message: "no committed implementation found. Declare both implementationPackage and commandPackage.",
	}}
	unresolved := propose("placement-choosing", choosing)
	// The Skeptic uses the diagnostic to tell the Architect what to fix.
	snapshot, err := cp.GetStudioSnapshot(asCaller(pageOwner, CallerSkeptic), &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &unresolved.ChangeID, RequestRevision: &unresolved.RequestRevision,
	})
	require.NoError(t, err)
	require.Contains(t, snapshot.Diagnostics, choosing.Diagnostics[0])

	reserved := baseStudioSystemEval()
	reserved.ServiceContracts = append(reserved.ServiceContracts,
		&genhighbay.StudioServiceContract{ServiceKey: key, Title: "Refunds"},
		&genhighbay.StudioServiceContract{ServiceKey: "receipts", Title: "Receipts"},
	)
	reserved.ServiceLocations = map[string]importguard.ServiceLocation{
		key: {Composition: importguard.ProjectComposition, Implementation: "services/refudns-api",
			Command: "services/refudns-api/cmd/run"},
		"receipts": {Composition: importguard.ProjectComposition, Implementation: "services/receipts-api",
			Command: "cmd/receipts"},
	}
	reserved.NewServiceCode = []string{"receipts", key}
	placed := propose("placement-reserved", reserved)

	outdated := propose("placement-outdated", baseStudioSystemEval())
	ws, dev, ino := cp.currentWorkspaceTarget()
	cp.storyRefreshMu.Lock()
	refresh := cp.storyRefreshes[storyRefreshKey{owner: pageOwner, workspaceDir: ws, workspaceDev: dev, workspaceIno: ino}]
	refresh.state = storyRefreshStateFailed
	refresh.diagnostic = "Tell the person to run the command and commit it. After they commit, call update_draft and refresh_story."
	refresh.generationOutdated = true
	cp.storyRefreshMu.Unlock()

	devtools, stop := startMilestoneBrowser(t)
	defer stop()
	ps := startPageServer(t, cp)
	raw, err := json.Marshal(map[string]any{
		"devtools": devtools, "origin": ps.server.URL, "link": pageLink,
		"service_placement": true, "capture_directory": os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
		"choosing_url": "?change=" + unresolved.ChangeID + "&revision=" + unresolved.RequestRevision,
		"reserved_url": "?change=" + placed.ChangeID + "&revision=" + placed.RequestRevision,
		"outdated_url": "?change=" + outdated.ChangeID + "&revision=" + outdated.RequestRevision,
	})
	require.NoError(t, err)
	input := filepath.Join(t.TempDir(), "placement.json")
	require.NoError(t, os.WriteFile(input, raw, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, node, "../../ui/testing/browser_harness.cjs", input).CombinedOutput()
	require.NoError(t, err, "%s", output)
}
