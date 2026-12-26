// This file tests the check that decides whether removing a linked working
// tree would lose anything, for a case the cleanup tests cannot reach cheaply.
package controlplane

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUncheckedFilesIncludeAListingTooLongToRead checks that a working tree
// whose tracked-file listing is longer than one Git read allows, as in a large
// repository, counts as having files Highbay could not check, so the cleanup
// keeps it and reset refuses it rather than failing the check.
func TestUncheckedFilesIncludeAListingTooLongToRead(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	adoptionTestGit(t, repo, "init", "--quiet", "--initial-branch=main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "empty"), nil, 0o600))
	blob := adoptionTestGit(t, repo, "hash-object", "-w", "--", "empty")
	// git ls-files -v prints "H <path>" and a NUL for each entry.
	var index strings.Builder
	folder := strings.Repeat("d", 200)
	for i, listed := 0, 0; listed <= gitReadMaxOutput; i++ {
		path := fmt.Sprintf("%s/%06d", folder, i)
		fmt.Fprintf(&index, "100644 %s\t%s\n", blob, path)
		listed += len("H ") + len(path) + 1
	}
	cmd := inPlaceTestGit(t.Context(), repo, "update-index", "--index-info")
	cmd.Stdin = strings.NewReader(index.String())
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)

	unchecked, err := hasUncheckedFiles(t.Context(), repo)

	require.NoError(t, err)
	assert.True(t, unchecked)
}

// TestInspectWorktreeRemovalReturnsExactDirsWithSpaces checks that
// InspectWorktreeRemoval returns Main, GitDir, and CommonDir without splitting
// paths on ordinary whitespace.
func TestInspectWorktreeRemovalReturnsExactDirsWithSpaces(t *testing.T) {
	t.Parallel()
	base := realTempDir(t)
	repo := filepath.Join(base, "my project repo")
	require.NoError(t, os.MkdirAll(repo, 0o700))
	adoptionTestGit(t, repo, "init", "--quiet", "--initial-branch=main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("ok\n"), 0o600))
	adoptionTestGit(t, repo, "add", "--", "README.md")
	adoptionTestGit(t, repo, "commit", "--quiet", "-m", "init")

	worktree := filepath.Join(base, "private state dir", ".highbay-test-repair-"+strings.Repeat("a", 32))
	require.NoError(t, os.MkdirAll(filepath.Dir(worktree), 0o700))
	adoptionTestGit(t, repo, "worktree", "add", "--quiet", "--detach", worktree, "HEAD")

	removal, err := InspectWorktreeRemoval(t.Context(), worktree)
	require.NoError(t, err)
	assert.Equal(t, WorktreeLosesNothing, removal.Loss)
	assert.Equal(t, repo, removal.Main)
	assert.Equal(t, filepath.Join(repo, ".git"), removal.CommonDir)
	assert.Equal(t, filepath.Join(repo, ".git", "worktrees"), filepath.Dir(removal.GitDir))
}
