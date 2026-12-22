package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCommittedFileComparisonDistinguishesNonTextChanges checks the exact paths,
// including literal metacharacters, in two trees without projecting a checkout.
func TestCommittedFileComparisonDistinguishesNonTextChanges(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "written", "")
	filename := "literal[1].txt"
	f.write(t, filename, "A file with a literal name\n")
	f.write(t, "removed.txt", "Gone after the merge\n")
	productionBuildGit(t, f.repo, "add", "--", filename, "removed.txt")
	productionBuildGit(t, f.repo, "commit", "-m", "Seed comparison files")
	base := productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	require.NoError(t, os.Symlink("removed.txt", filepath.Join(f.repo, "reference")))
	f.write(t, "binary.txt", "abc\x00def")
	f.write(t, "large.txt", strings.Repeat("a", browserFileTextLimit+1))
	productionBuildGit(t, f.repo, "rm", "--", "removed.txt")
	productionBuildGit(t, f.repo, "add", "--", "reference", "binary.txt", "large.txt")
	productionBuildGit(t, f.repo, "update-index", "--chmod=+x", "--", filename)
	productionBuildGit(t, f.repo, "commit", "-m", "Change file types and modes")
	comparison := committedFileComparison{
		repo: f.repo, scratch: t.TempDir(),
		before: base, after: productionBuildGit(t, f.repo, "rev-parse", "HEAD^{tree}"),
	}
	visited := make(map[string]byte)
	require.NoError(t, comparison.visitPaths(f.ctx, func(change committedFileChange) bool {
		visited[change.path] = change.status
		return true
	}))
	assert.Equal(t, map[string]byte{
		"binary.txt": 'A', "large.txt": 'A', filename: 'M', "reference": 'A', "removed.txt": 'D',
	}, visited)
	first, more, err := comparison.page(f.ctx, 0, 3)
	require.NoError(t, err)
	require.True(t, more)
	assert.Equal(t, []committedFileChange{
		{path: "binary.txt", status: 'A'},
		{path: "large.txt", status: 'A'},
		{path: filename, status: 'M'},
	}, first)
	last, more, err := comparison.page(f.ctx, len(first), 3)
	require.NoError(t, err)
	assert.False(t, more)
	assert.Equal(t, []committedFileChange{
		{path: "reference", status: 'A'},
		{path: "removed.txt", status: 'D'},
	}, last)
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
