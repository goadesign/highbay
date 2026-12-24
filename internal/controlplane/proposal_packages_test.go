// Tests for proposalPackageDirectories, which finds code that imports a
// service contract in the pinned project commit a proposal is based on.
package controlplane

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/designeval"
)

// TestProposalPackageDirectoriesSelectsEligibleSources proves the
// translated git grep query selects exactly the eligible sources in one
// committed repo, at both a repository-root module and a module whose
// directory contains glob characters (we[ird]):
//
//   - root-level and nested Go sources importing the contract are found;
//   - test files and documents are excluded — each sits in a directory with
//     no other matching source, so dropping either exclusion adds that
//     directory to the result and fails this test;
//   - the module-root gen tree is excluded while nested gen code is kept;
//   - the lookalike sibling wei, which the unescaped glob we[ird] would
//     match, is never crossed into from the we[ird] module.
func TestProposalPackageDirectoriesSelectsEligibleSources(t *testing.T) {
	t.Parallel()
	const svcImport = "example.com/orders/gen/orders"
	source := "package x\n\nimport _ \"" + svcImport + "\"\n"
	repo := t.TempDir()
	writeWorkspaceFiles(t, repo, map[string]string{
		// Repository-root module.
		"main.go":               source,
		"sub/uses.go":           source,
		"testonly/only_test.go": source,
		"docsonly/readme.txt":   "docs mention " + svcImport + "\n",
		"gen/gen.go":            source,
		"x/gen/deep.go":         source,
		// Module in a directory with glob characters, plus its sibling.
		"we[ird]/main.go":       source,
		"we[ird]/gen/gen.go":    source,
		"we[ird]/x/gen/deep.go": source,
		"wei/main.go":           source,
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	eval := &designeval.SystemEvaluation{
		ServicePackages: map[string]string{"orders": svcImport},
	}

	dirs, err := proposalPackageDirectories(t.Context(), repo, "", commit, eval)
	require.NoError(t, err)
	// At repository-root scope, we[ird]/gen is nested gen code and is kept;
	// only the root gen tree itself is excluded.
	assert.Equal(t, map[string]bool{
		".": true, "sub": true, "x/gen": true,
		"we[ird]": true, "we[ird]/gen": true, "we[ird]/x/gen": true, "wei": true,
	}, dirs)

	dirs, err = proposalPackageDirectories(t.Context(), repo, "we[ird]", commit, eval)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{".": true, "x/gen": true}, dirs)
}
