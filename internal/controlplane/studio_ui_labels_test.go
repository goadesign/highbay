// This file verifies that every browser control or drawer label quoted in
// server-authored user guidance exists verbatim (same case) in the Studio UI
// TSX sources, preventing server recovery messages from naming stale or
// non-existent UI labels.
package controlplane

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

func TestServerQuotedUILabelsExistVerbatimInStudioSource(t *testing.T) {
	t.Parallel()

	studioDir := filepath.Join("..", "..", "ui", "checkpoint", "src", "studio")
	entries, err := os.ReadDir(studioDir)
	require.NoError(t, err)

	var combined strings.Builder
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".tsx") {
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join(studioDir, entry.Name()))
		require.NoError(t, readErr)
		combined.Write(raw)
		combined.WriteByte('\n')
	}
	tsx := combined.String()
	require.NotEmpty(t, tsx)

	// Every UI label referenced in server recovery messages must appear verbatim
	// in the Studio TSX components.
	for _, label := range []string{
		"Verification evidence",
		"Check again",
		"Approve & Merge",
		"Try it live",
		"Model",
		"Start the agents",
	} {
		assert.Contains(t, tsx, label, "Studio TSX must contain quoted server UI label %q", label)
	}

	// Verify the live server constants and helpers emit the exact Studio labels
	// and none of the retired pre-Studio labels.
	assert.Contains(t, msgLiveModelRequired, "under Model in Try it live on the views page")
	assert.NotContains(t, msgLiveModelRequired, "Try Live")

	teamStep := buildTeamStep("")
	assert.Contains(t, teamStep, "Start the agents")
	assert.NotContains(t, teamStep, "Start workers")

	target := &promotionTargetStub{artifactsErr: errors.New("unreadable release dir")}
	cp := newControlPlane(t, buildFixtureOptions(t, Options{
		BuildCacheDir:   t.TempDir(),
		Verification:    verificationConfig(t),
		PromotionTarget: target,
	}))
	alice := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	saveStoredCardBuildFixture(t, cp, &genhighbay.ApprovalItem{
		ApprovedBy:      "alice@example.com",
		ReportDigest:    strings.Repeat("d", 64),
		CandidateCommit: strings.Repeat("c", 40),
		SuiteID:         "orders",
		SuiteCommit:     strings.Repeat("b", 40),
		Environment:     "sim",
		Artifacts:       map[string]string{"orders": strings.Repeat("e", 64)},
		ScenarioCount:   5,
	})
	got, err := cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	require.NotNil(t, got.UnverifiedApproval)
	assert.Contains(t, got.UnverifiedApproval.Reason, "Check again in Verification evidence")
	assert.Contains(t, got.UnverifiedApproval.Reason, "Approve & Merge")
	for _, retired := range []string{"Check current approval", "Approve this result", "Proof view", "Live target view"} {
		assert.NotContains(t, got.UnverifiedApproval.Reason, retired)
	}
}
