package controlplane

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/importguard"
)

// TestDrawingReviewPrerequisitesRefuseUnusableInputs checks the reasons the
// proposal and drawing-only Build get from the committed project inputs.
func TestDrawingReviewPrerequisitesRefuseUnusableInputs(t *testing.T) {
	t.Parallel()
	const suite = "module example.com/shop/eval\n\ngo 1.27\nreplace example.com/shop => ..\n"
	const suiteManifest = "eval/go.mod"
	cp := newControlPlane(t, Options{})
	inventory := importguard.Inventory{
		"orders": {
			ServiceLocation: importguard.HighbayServiceLocation("orders"),
			ServicePackageOwnership: importguard.ServicePackageOwnership{
				ServicePackage: "gen/orders", Generated: []string{"gen/orders"}, Clients: []string{},
			},
		},
	}
	ref, err := cp.cards.files.SaveEvidence(&importguard.ServiceSourceLayout{EntryDir: "design", Inventory: inventory})
	require.NoError(t, err)
	other, err := importguard.EncodeInventory(importguard.Inventory{})
	require.NoError(t, err)
	for _, tc := range []struct {
		name         string
		files        map[string]string
		withoutRules bool
		verifier     verifier
		reason       string
	}{
		{name: "operator runs verification", verifier: storedVerification{}, reason: "operator_evaluator"},
		{name: "existing suite path is incompatible", files: map[string]string{"eval/README.md": "No suite yet\n"}, reason: "test_layout"},
		{name: "missing suite requires an exact version", reason: "generation_version"},
		{name: "inventory cannot be read", files: map[string]string{
			suiteManifest: suite, importguard.InventoryPath: "{",
		}, reason: "invalid_inventory"},
		{name: "inventory does not match the design", files: map[string]string{
			suiteManifest: suite, importguard.InventoryPath: string(other),
		}, reason: "invalid_inventory"},
		{name: "no original service rules", files: map[string]string{suiteManifest: suite}, withoutRules: true, reason: "prerequisites_unavailable"},
		{name: "service command is missing", files: map[string]string{suiteManifest: suite}, reason: "missing_service_command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := realTempDir(t)
			productionBuildGit(t, repo, "init", "--initial-branch=main")
			writeWorkspaceFiles(t, repo, map[string]string{"go.mod": "module example.com/shop\n\ngo 1.27\n"})
			productionBuildGit(t, repo, "add", "--", "go.mod")
			for name, contents := range tc.files {
				writeWorkspaceFiles(t, repo, map[string]string{name: contents})
				productionBuildGit(t, repo, "add", "--", name)
			}
			productionBuildGit(t, repo, "commit", "-m", "Save drawing review inputs")
			commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
			review := &proposalArchitectureReview{OriginalRules: &ref}
			if tc.withoutRules {
				review.OriginalRules = nil
			}
			owner := &ControlPlane{cards: cp.cards, verifier: tc.verifier}
			_, reason, err := owner.drawingReviewRequirements(t.Context(), repo, "", commit, review)
			require.NoError(t, err)
			assert.Equal(t, tc.reason, reason)
		})
	}
}
