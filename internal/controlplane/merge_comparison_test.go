package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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

	inputs := mergeReviewInputs{
		repo: f.repo, branch: f.branch, base: base, evidence: evidence, layouts: record.diagramLayouts,
	}
	slot := t.TempDir()
	prepared, comparison, err := prepareMergeReview(f.ctx, slot, inputs)
	require.NoError(t, err)
	reopened, _, err := prepareMergeReview(f.ctx, slot, inputs)
	require.NoError(t, err)
	assert.Equal(t, prepared, reopened)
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

	assert.Equal(t, "docs/design/index.md", comparison.designPath)
	first, more, err := comparison.page(f.ctx, 0, 2)
	require.NoError(t, err)
	require.Len(t, first, 2)
	require.True(t, more)
	last, more, err := comparison.page(f.ctx, len(first), 2)
	require.NoError(t, err)
	require.Len(t, last, 2)
	assert.False(t, more)
	assert.Equal(t, []mergeFileChange{
		{path: "candidate.txt", status: 'A'},
		{path: diagramLayoutPath, status: 'M'},
		{path: comparison.designPath, status: 'M'},
		{path: "tests.txt", status: 'A'},
	}, slices.Concat(first, last))
	previewText := make(map[string]string)
	for _, file := range slices.Concat(first, last) {
		detail, found, err := comparison.file(f.ctx, file.path)
		require.NoError(t, err)
		require.True(t, found)
		text, ok := detail.after.Content.AsText()
		require.True(t, ok)
		previewText[file.path] = string(text)
		if file.status == 'A' {
			_, absent := detail.before.Content.AsAbsent()
			assert.True(t, absent, file.path)
		}
		_, hasPatch := detail.patch.Content.AsPatch()
		assert.True(t, hasPatch, file.path)
	}
	_, found, err := comparison.file(f.ctx, "owner.txt")
	require.NoError(t, err)
	assert.False(t, found, "an owner-supplied path cannot read an unchanged file")
	doc := productionBuildGit(t, comparison.repo, "show", comparison.tree+":"+comparison.designPath)
	assert.Contains(t, doc, "Keep this authored paragraph.")
	assert.Contains(t, doc, "## Review and verification")
	assert.Contains(t, doc, f.suite[:7])
	layout := productionBuildGit(t, comparison.repo, "show", comparison.tree+":"+diagramLayoutPath)
	assert.Contains(t, layout, `"landscape"`)
	assert.Contains(t, layout, `"containers"`)

	productionBuildGit(t, f.repo, "config", "commit.gpgsign", "false")
	landed, err := f.cp.MergeChange(f.ctx, &f.payload)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(f.repo, "merge-hook-ran.txt"), "the real merge uses project hooks")
	assert.Equal(t, productionBuildGit(t, f.repo, "rev-parse", landed.HeadCommit+"^{tree}"), comparison.tree)

	for path, preview := range previewText {
		landedBytes, err := os.ReadFile(filepath.Join(f.repo, path))
		require.NoError(t, err)
		assert.Equal(t, string(landedBytes), preview, path)
	}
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

// TestMergeComparisonFileDistinguishesNonTextChanges checks the exact paths,
// including literal metacharacters, in two trees without projecting a checkout.
func TestMergeComparisonFileDistinguishesNonTextChanges(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "written", "")
	filename := "literal[1].txt"
	f.write(t, filename, "A file with a literal name\n")
	f.write(t, "removed.txt", "Gone after the merge\n")
	productionBuildGit(t, f.repo, "add", "--", filename, "removed.txt")
	productionBuildGit(t, f.repo, "commit", "-m", "Seed comparison files")
	base := productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	require.NoError(t, os.Chmod(filepath.Join(f.repo, filename), 0o700))
	require.NoError(t, os.Symlink("removed.txt", filepath.Join(f.repo, "reference")))
	f.write(t, "binary.txt", "abc\x00def")
	f.write(t, "large.txt", strings.Repeat("a", browserFileTextLimit+1))
	productionBuildGit(t, f.repo, "rm", "--", "removed.txt")
	productionBuildGit(t, f.repo, "add", "--", filename, "reference", "binary.txt", "large.txt")
	productionBuildGit(t, f.repo, "commit", "-m", "Change file types and modes")
	repo := t.TempDir()
	require.NoError(t, initMergeObjectRepository(f.ctx, f.repo, repo))
	comparison := mergeComparison{repo: repo, base: base, tree: productionBuildGit(t, f.repo, "rev-parse", "HEAD^{tree}")}
	mode, found, err := comparison.file(f.ctx, filename)
	require.NoError(t, err)
	require.True(t, found)
	_, metadataOnly := mode.patch.Content.AsMetadataOnly()
	assert.True(t, metadataOnly)

	removed, found, err := comparison.file(f.ctx, "removed.txt")
	require.NoError(t, err)
	require.True(t, found)
	_, absent := removed.after.Content.AsAbsent()
	assert.True(t, absent)

	for _, file := range []struct {
		name   string
		reason genhighbay.FileTextOmission
	}{
		{name: "reference", reason: "non_regular"},
		{name: "binary.txt", reason: "non_text"},
		{name: "large.txt", reason: "too_large"},
	} {
		detail, found, err := comparison.file(f.ctx, file.name)
		require.NoError(t, err)
		require.True(t, found)
		omission, ok := detail.after.Content.AsOmitted()
		assert.True(t, ok, file.name)
		assert.Equal(t, file.reason, omission, file.name)
		patch, ok := detail.patch.Content.AsOmitted()
		assert.True(t, ok, file.name)
		assert.Equal(t, file.reason, patch, file.name)
	}
}

// TestPrepareMergeReviewReusesOnlyCurrentInputs proves two reads of the same
// owner offer share its objects, while a layout edit invalidates that review.
func TestPrepareMergeReviewReusesOnlyCurrentInputs(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "written", "")
	// The result contains no design report, so its preparation must work
	// without a local Git committer identity.
	productionBuildGit(t, f.repo, "config", "user.name", "")
	_, err := runGitRead(f.ctx, f.repo, "var", "GIT_COMMITTER_IDENT")
	require.Error(t, err)
	slot := t.TempDir()
	inputs := mergeReviewInputs{
		repo: f.repo, branch: f.branch, base: f.payload.ExpectedHeadCommit,
		evidence: comparisonFixtureEvidence(t, f),
		layouts: map[string]json.RawMessage{
			"containers": json.RawMessage(`{"orders":{"x":20,"y":40}}`),
		},
	}
	first, comparison, err := prepareMergeReview(f.ctx, slot, inputs)
	require.NoError(t, err)
	originalRecord, err := os.Stat(filepath.Join(slot, mergeReviewPreparationFile))
	require.NoError(t, err)
	again, repeated, err := prepareMergeReview(f.ctx, slot, inputs)
	require.NoError(t, err)
	reopenedRecord, err := os.Stat(filepath.Join(slot, mergeReviewPreparationFile))
	require.NoError(t, err)
	assert.True(t, os.SameFile(originalRecord, reopenedRecord), "reopening did not rewrite the record")
	assert.Equal(t, first, again)
	assert.Equal(t, comparison, repeated)
	otherSlot := t.TempDir()
	other, independent, err := prepareMergeReview(f.ctx, otherSlot, inputs)
	require.NoError(t, err)
	assert.Equal(t, first.ID, other.ID, "equivalent inputs identify the same proposed integration")

	inputs.layouts["containers"] = json.RawMessage(`{"orders":{"x":80,"y":120}}`)
	changed, pending, err := prepareMergeReview(f.ctx, slot, inputs)
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, changed.ID)
	assert.NotEqual(t, comparison.tree, pending.tree)
	assert.NoDirExists(t, comparison.repo)
	assert.DirExists(t, independent.repo, "replacing this slot did not change another offer's files")
	layout, found, err := pending.file(f.ctx, diagramLayoutPath)
	require.NoError(t, err)
	require.True(t, found)
	source, ok := layout.after.Content.AsText()
	require.True(t, ok)
	assert.Contains(t, string(source), `"x": 80`)
	assert.Equal(t, inputs.base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
	assert.NoFileExists(t, filepath.Join(f.repo, diagramLayoutPath))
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
