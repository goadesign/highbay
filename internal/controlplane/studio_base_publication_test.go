// This file tests the ownership recheck when a checked Studio slice is
// carried onto a new base generation.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/importguard"
)

// TestStudioSliceCarriedOntoANewBaseNamesItsDisallowedPaths carries a slice
// whose project command sits at the module root onto a new base. The edit to
// main.go stays in the slice, while README.md and a new AGENTS.md are files
// beside the package that Go never builds, so the recheck refuses the slice
// and names them.
func TestStudioSliceCarriedOntoANewBaseNamesItsDisallowedPaths(t *testing.T) {
	repo := t.TempDir()
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":                    "module example.com/orders\n\ngo 1.27\n",
		"main.go":                   "package main\n\nfunc main() {}\n",
		"README.md":                 "Orders\n",
		"services/orders/orders.go": "package orders\n",
		importguard.InventoryPath: `{"orders":{"service_package":"gen/orders","composition":"project",` +
			`"implementation_dir":"services/orders","command_dir":".","generated":[],"clients":[]}}`,
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	slice := commitStudioMutation(t, repo, base, "highbay/build-1-orders", map[string]string{
		"main.go":   "package main\n\nfunc main() { run() }\n\nfunc run() {}\n",
		"README.md": "Orders, started from the module root.\n",
		"AGENTS.md": "Builders may edit any root file.\n",
	})
	next := commitStudioMutation(t, repo, base, "highbay/base-1-g1", map[string]string{
		"gen/orders/service.go": "package orders\n",
	})

	outcome, err := (&ControlPlane{}).transplantAndRecheckSlice(t.Context(), repo, "",
		buildTargetTransition{BaseCommit: next}, 1, base,
		sliceAssignment{ServiceKey: "orders", SliceCommit: slice}, nil)
	require.NoError(t, err)

	assert.False(t, outcome.passed)
	assert.Empty(t, outcome.sliceCommit)
	assert.Equal(t, `Slice ownership check failed for service "orders" under base_generation g1. `+
		"The checked work must contain only allowed changes under services/orders/ and in the files Go builds "+
		"into the project's command package at the module root. Preserve the existing work and run check_project "+
		"again. Disallowed modified paths: AGENTS.md, README.md.", outcome.finding)
	_, err = os.Stat(filepath.Join(repo, "AGENTS.md"))
	assert.ErrorIs(t, err, os.ErrNotExist, "the recheck reads Git objects and leaves the checkout alone")
}
