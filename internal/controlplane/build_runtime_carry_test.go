// These tests verify the project history that can prevent runtime dependency carry.
package controlplane

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRuntimeDependencyHistoryReadsOnlyTheNewProjectHistory checks both
// manifest paths across sibling branches and in shallow repositories.
func TestRuntimeDependencyHistoryReadsOnlyTheNewProjectHistory(t *testing.T) {
	t.Parallel()
	const (
		prefix   = "app"
		mod      = "app/go.mod"
		sum      = "app/go.sum"
		module   = "example.com/runtime"
		checksum = "example.com/runtime v1.0.0 h1:example"
		baseline = "module example.com/app\n\ngo 1.27.3\n"
	)
	repo := realTempDir(t)
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	writeWorkspaceFiles(t, repo, map[string]string{mod: baseline, sum: ""})
	productionBuildGit(t, repo, "add", "--", mod, sum)
	productionBuildGit(t, repo, "commit", "-m", "Start the app module")
	common := productionBuildGit(t, repo, "rev-parse", "HEAD")
	productionBuildGit(t, repo, "commit", "--allow-empty", "-m", "Select a Build starting point")
	previous := productionBuildGit(t, repo, "rev-parse", "HEAD")
	productionBuildGit(t, repo, "switch", "-c", "owner-edits", common)
	writeWorkspaceFiles(t, repo, map[string]string{
		mod: baseline + "\nrequire " + module + " v1.0.0\n", sum: checksum + "\n",
	})
	productionBuildGit(t, repo, "commit", "-m", "Add the owner's runtime dependency", "--", mod, sum)
	writeWorkspaceFiles(t, repo, map[string]string{mod: baseline, sum: ""})
	productionBuildGit(t, repo, "commit", "-m", "Remove the owner's runtime dependency", "--", mod, sum)
	selected := productionBuildGit(t, repo, "rev-parse", "HEAD")

	for _, example := range []struct {
		file         string
		requirements map[string]string
		checksums    string
		dependency   string
	}{
		{file: mod, requirements: map[string]string{module: "v1.0.0"}, dependency: "requirement for " + module + " v1.0.0"},
		{file: sum, checksums: checksum, dependency: "checksum for " + module + " v1.0.0"},
	} {
		err := checkRuntimeDependencyHistory(
			t.Context(), repo, prefix, previous, selected, nil, example.requirements, example.checksums,
		)
		assertRefusalSays(t, err, "conflict", example.file+" at project commit "+selected)
		assert.ErrorContains(t, err, example.dependency)
	}

	shallow := realTempDir(t)
	productionBuildGit(t, shallow,
		"clone", "--depth", "1", "--no-single-branch", "--branch", "owner-edits", "file://"+repo, ".",
	)
	assert.Equal(t, "true", productionBuildGit(t, shallow, "rev-parse", "--is-shallow-repository"))
	assert.Equal(t, previous, productionBuildGit(t, shallow, "rev-parse", "origin/main"))
	err := checkRuntimeDependencyHistory(t.Context(), shallow, prefix, previous, selected, nil, nil, checksum)
	assert.ErrorContains(t, err, "Fetch the missing Git history")

	// A shallow boundary already included in the preceding Build does
	// not conceal any change in its new successor.
	productionBuildGit(t, shallow, "switch", "-c", "complete-range", previous)
	productionBuildGit(t, shallow, "commit", "--allow-empty", "-m", "Continue from the shared shallow boundary")
	next := productionBuildGit(t, shallow, "rev-parse", "HEAD")
	require.NoError(t, checkRuntimeDependencyHistory(t.Context(), shallow, prefix, previous, next, nil, nil, checksum))
}
