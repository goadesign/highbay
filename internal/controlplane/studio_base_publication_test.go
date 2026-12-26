// This file tests the Git facts used to carry service work to a new Studio base.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
)

// TestQueuedStudioBranchesSupplyEditingBases keeps existing branches on their
// bases, recovers the base of a reintroduced service, and distinguishes a
// never-started service from a branch whose commit Git could not read.
func TestQueuedStudioBranchesSupplyEditingBases(t *testing.T) {
	repo := t.TempDir()
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": "module example.com/shop\n"})
	require.NoError(t, initCommittedFixtureGit(repo))
	g0 := productionBuildGit(t, repo, "rev-parse", "HEAD")
	g1 := commitStudioMutation(t, repo, g0, testwriter.BaseBranch(1, 1), map[string]string{"first": "g1\n"})
	g2 := commitStudioMutation(t, repo, g1, testwriter.BaseBranch(1, 2), map[string]string{"second": "g2\n"})
	productionBuildGit(t, repo, "branch", testwriter.SliceBranch(1, "stock"), g0)
	productionBuildGit(t, repo, "branch", testwriter.SliceBranch(1, "orders"), g1)
	productionBuildGit(t, repo, "branch", testwriter.SliceBranch(2, "never_started"), g1)
	saved := buildFile{
		Number: 1, BaseGeneration: 2, BaseCommits: map[int]string{0: g0, 1: g1, 2: g2},
		Slices: []sliceAssignment{
			{ServiceKey: "stock", State: "queued"},
			{ServiceKey: "packing", State: "queued", PendingBaseGen: new(2)},
		},
	}
	next := studioSlicesForTarget(saved.Slices, []string{"stock", "packing", "orders", "never_started"})
	bases, err := queuedEditingBaseGenerations(t.Context(), repo, saved, next)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"stock": 0, "orders": 1}, bases)

	t.Run("unrelated_history", func(t *testing.T) {
		outside := productionBuildGit(t, repo, "commit-tree", "-m", "Unrelated history", "HEAD^{tree}")
		productionBuildGit(t, repo, "branch", testwriter.SliceBranch(1, "outside"), outside)
		_, err := queuedEditingBaseGenerations(t.Context(), repo, saved, []sliceAssignment{
			{ServiceKey: "outside", State: "queued"},
		})
		require.ErrorContains(t, err, "does not contain a saved build base")
	})
	t.Run("malformed_ref", func(t *testing.T) {
		branch := testwriter.SliceBranch(1, "broken")
		writeWorkspaceFiles(t, repo, map[string]string{".git/refs/heads/" + branch: "broken\n"})
		_, err := queuedEditingBaseGenerations(t.Context(), repo, saved, []sliceAssignment{
			{ServiceKey: "broken", State: "queued"},
		})
		require.ErrorContains(t, err, branch)
	})
}

// TestAgreedTargetCarriesOnlyTheCheckedBranchTip checks the original editing
// commit before carrying a separately retained result to an agreed target.
func TestAgreedTargetCarriesOnlyTheCheckedBranchTip(t *testing.T) {
	repo := t.TempDir()
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": "module example.com/shop\n"})
	require.NoError(t, initCommittedFixtureGit(repo))
	source := productionBuildGit(t, repo, "rev-parse", "HEAD")
	branch := testwriter.SliceBranch(1, "orders")
	productionBuildGit(t, repo, "branch", branch, source)
	rechecked := commitStudioMutation(t, repo, source, "result", map[string]string{"go.mod": "module example.com/shop\n// g1\n"})
	slice := sliceAssignment{
		ServiceKey: "orders", SliceCommit: rechecked,
		SourceBranch: &checkedSliceSource{Commit: source, BaseGeneration: 0},
	}

	available, err := checkedSliceCanCarry(t.Context(), repo, 1, slice)
	require.NoError(t, err)
	assert.True(t, available, "the detached editing branch still holds the checked source")
	copy, err := testwriter.MakeCopy(t.Context(), repo, testwriter.BuilderRole, branch, source)
	require.NoError(t, err)
	available, err = checkedSliceCanCarry(t.Context(), repo, 1, slice)
	require.NoError(t, err)
	assert.False(t, available, "an attached branch stays with its Builder")

	writeWorkspaceFiles(t, copy.Project(), map[string]string{"services/orders/later.go": "package orders\n"})
	productionBuildGit(t, copy.Project(), "add", "--", "services/orders/later.go")
	productionBuildGit(t, copy.Project(), "commit", "-m", "Save later Orders work")
	later := productionBuildGit(t, copy.Project(), "rev-parse", "HEAD")
	productionBuildGit(t, copy.Project(), "switch", "--detach", later)
	available, err = checkedSliceCanCarry(t.Context(), repo, 1, slice)
	require.NoError(t, err)
	assert.False(t, available, "the later commit is not part of the checked result")
	assert.Equal(t, later, productionBuildGit(t, repo, "rev-parse", "refs/heads/"+branch))

	slice.ServiceKey = "missing"
	available, err = checkedSliceCanCarry(t.Context(), repo, 1, slice)
	require.NoError(t, err)
	assert.False(t, available, "the carry never invents a missing editing branch")
}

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
