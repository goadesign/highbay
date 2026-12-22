package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPrepareMergeComparisonMatchesNativeMerge compares complete trees after
// two independent integrations and Highbay's generated layout and review.
func TestPrepareMergeComparisonMatchesNativeMerge(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "written", "")
	require.NoError(t, os.MkdirAll(filepath.Join(f.repo, "docs", "design"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(f.repo, "diagram"), 0o700))
	f.write(t, "docs/design/index.md", "# Orders\n\nKeep this authored paragraph.\n")
	f.write(t, diagramLayoutPath, "{\"landscape\": {\"operator\": {\"x\": 20, \"y\": 40}}}\n")
	f.write(t, "owner.txt", "The owner advanced the destination independently.\n")
	productionBuildGit(t, f.repo, "add", "--", "docs/design/index.md", diagramLayoutPath, "owner.txt")
	productionBuildGit(t, f.repo, "commit", "-m", "Advance the project branch")
	base := productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	f.payload.ExpectedHeadCommit = base
	_, err := f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
		ChangeID:       &f.payload.ChangeID,
		ViewKey:        "containers",
		ViewLayoutJSON: `{"orders":{"x":80,"y":120}}`,
	})
	require.NoError(t, err)
	record := loadMetadataRecord(t, f.cp, f.payload.ChangeID)
	evidence := comparisonFixtureEvidence(t, f)

	productionBuildGit(t, f.repo, "config", "merge.ff", "only")
	_, err = prepareMergeComparison(f.ctx, f.repo, "", f.branch, base,
		t.TempDir(), evidence, record.diagramLayouts)
	requireMergeRefusal(t, err, "merge_conflict", "allow only fast-forward merges")
	productionBuildGit(t, f.repo, "config", "--unset", "merge.ff")

	hooks := t.TempDir()
	for _, name := range []string{"pre-merge-commit", "post-merge", "post-index-change"} {
		require.NoError(t, os.WriteFile(filepath.Join(hooks, name),
			[]byte("#!/bin/sh\nprintf 'ran\\n' >> merge-hook-ran.txt\n"), 0o700))
	}
	signer := filepath.Join(hooks, "fixture-signer")
	require.NoError(t, os.WriteFile(signer,
		[]byte("#!/bin/sh\nprintf 'ran\\n' >> signer-ran.txt\nexit 1\n"), 0o700))
	productionBuildGit(t, f.repo, "config", "core.hooksPath", hooks)
	productionBuildGit(t, f.repo, "config", "gpg.format", "openpgp")
	productionBuildGit(t, f.repo, "config", "gpg.program", signer)
	productionBuildGit(t, f.repo, "config", "commit.gpgsign", "true")
	index := filepath.Join(f.repo, ".git", "index")
	before, err := os.ReadFile(index)
	require.NoError(t, err)
	refs := productionBuildGit(t, f.repo, "for-each-ref", "--format=%(refname) %(objectname)")

	comparison, err := prepareMergeComparison(f.ctx, f.repo, "", f.branch, base,
		t.TempDir(), evidence, record.diagramLayouts)
	require.NoError(t, err)
	after, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.Equal(t, before, after, "preparing does not modify the project index")
	assert.Equal(t, refs, productionBuildGit(t, f.repo, "for-each-ref", "--format=%(refname) %(objectname)"))
	assert.Equal(t, base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
	assert.NoFileExists(t, filepath.Join(f.repo, "candidate.txt"))
	assert.NoFileExists(t, filepath.Join(f.repo, "tests.txt"))
	assert.NoFileExists(t, filepath.Join(f.repo, "merge-hook-ran.txt"))
	assert.NoFileExists(t, filepath.Join(f.repo, "signer-ran.txt"))
	_, err = runGitRead(f.ctx, f.repo, "cat-file", "-t", comparison.tree)
	require.Error(t, err, "the prepared object belongs exclusively to the private store")

	productionBuildGit(t, f.repo, "config", "commit.gpgsign", "false")
	landed, err := f.cp.MergeChange(f.ctx, &f.payload)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(f.repo, "merge-hook-ran.txt"), "the real merge uses project hooks")
	assert.Equal(t, productionBuildGit(t, f.repo, "rev-parse", landed.HeadCommit+"^{tree}"), comparison.tree)
	assert.Equal(t, "docs/design/index.md", comparison.designPath)
	previewPaths := productionBuildGit(t, comparison.repo, "diff-tree", "-r", "--name-only", base, comparison.tree)
	assert.ElementsMatch(t, []string{"candidate.txt", "tests.txt", diagramLayoutPath, comparison.designPath},
		strings.Split(previewPaths, "\n"))
	doc := productionBuildGit(t, comparison.repo, "show", comparison.tree+":"+comparison.designPath)
	assert.Contains(t, doc, "Keep this authored paragraph.")
	assert.Contains(t, doc, "## Review and verification")
	assert.Contains(t, doc, f.suite[:7])
	layout := productionBuildGit(t, comparison.repo, "show", comparison.tree+":"+diagramLayoutPath)
	assert.Contains(t, layout, `"landscape"`)
	assert.Contains(t, layout, `"containers"`)
}

// TestPrepareMergeComparisonRefusesInvalidResult proves a changed destination
// or a conflict in the second integration has no mergeable preview.
func TestPrepareMergeComparisonRefusesInvalidResult(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "written", "conflict")
	evidence := comparisonFixtureEvidence(t, f)
	base := f.payload.ExpectedHeadCommit
	scratch := t.TempDir()
	_, err := prepareMergeComparison(f.ctx, f.repo, "", f.branch, base, scratch, evidence, nil)
	requireMergeRefusal(t, err, "merge_conflict", f.suite)
	entries, err := os.ReadDir(scratch)
	require.NoError(t, err)
	assert.Empty(t, entries, "a refused preparation removes its private objects")
	assert.Equal(t, base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
	assert.Empty(t, productionBuildGit(t, f.repo, "status", "--porcelain"))

	f.write(t, "newer.txt", "new destination tip\n")
	productionBuildGit(t, f.repo, "add", "--", "newer.txt")
	productionBuildGit(t, f.repo, "commit", "-m", "Advance the destination")
	_, err = prepareMergeComparison(f.ctx, f.repo, "", f.branch, base, t.TempDir(), evidence, nil)
	requireMergeRefusal(t, err, "branch_changed", base)
}

// comparisonFixtureEvidence reads the actual saved run and revisions used by
// the live merge fixture, including the accepted test commit.
func comparisonFixtureEvidence(t *testing.T, f *mergeFixture) mergedDesignEvidence {
	t.Helper()
	request, state, err := verifyrun.Read(f.cp.runsDir, f.payload.RunID)
	require.NoError(t, err)
	target := f.build.newestAcceptedTarget()
	require.NotNil(t, target)
	require.Equal(t, string(f.payload.TargetID), target.ID)
	f.cp.mu.RLock()
	evidence, err := f.cp.mergedDesignEvidence(f.repo, *target, verifyrun.Run{Request: request, State: state})
	f.cp.mu.RUnlock()
	require.NoError(t, err)
	return evidence
}
