package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRepositoryDiffKeepsOneFormatWhateverTheRepositorySettings checks the
// format the owner's view relies on to open each file from its heading: every
// file, a submodule included, starts with the "diff --git" line the shared
// fixture gives for its path, even when the repository's own settings change
// prefixes, quoting and submodule summaries.
func TestRepositoryDiffKeepsOneFormatWhateverTheRepositorySettings(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../ui/testing/saved_patch_headings.json")
	require.NoError(t, err)
	var fixture struct {
		Cases []struct {
			Path    string `json:"path"`
			Heading string `json:"heading"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.NotEmpty(t, fixture.Cases)

	// The index alone names each file, so names no disk would keep as written
	// still reach both commits.
	repo := realTempDir(t)
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	content := filepath.Join(t.TempDir(), "content")
	commit := func(text string, extra ...string) string {
		require.NoError(t, os.WriteFile(content, []byte(text), 0o600))
		blob := adoptionTestGit(t, repo, "hash-object", "-w", content)
		for _, c := range fixture.Cases {
			adoptionTestGit(t, repo, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+c.Path)
		}
		if len(extra) > 0 {
			adoptionTestGit(t, repo, append([]string{"update-index", "--add"}, extra...)...)
		}
		adoptionTestGit(t, repo, "commit", "-q", "-m", "Change every file")
		return adoptionTestGit(t, repo, "rev-parse", "HEAD")
	}
	base := commit("before\n")
	head := commit("after\n", "--cacheinfo", "160000,"+base+",lib")
	for _, setting := range [][2]string{
		{"diff.noPrefix", "true"}, {"diff.mnemonicPrefix", "true"},
		{"diff.srcPrefix", "SRC/"}, {"diff.dstPrefix", "DST/"},
		{"diff.submodule", "log"}, {"core.quotePath", "false"},
	} {
		adoptionTestGit(t, repo, "config", setting[0], setting[1])
	}

	parent := realTempDir(t)
	dir := filepath.Join(parent, "evidence")
	require.NoError(t, os.Mkdir(dir, 0o700))
	evidence := openTestEvidenceRoot(t, dir)
	moved := filepath.Join(parent, "original")
	require.NoError(t, os.Rename(dir, moved))
	require.NoError(t, os.Mkdir(dir, 0o700))
	replacement := filepath.Join(dir, repositoryDiffFile)
	require.NoError(t, os.WriteFile(replacement, []byte("replacement diff"), 0o600))
	require.NoError(t, captureRepositoryDiff(t.Context(), repo, base, head, evidence))
	assertFileContent(t, replacement, "replacement diff")
	diff, err := os.ReadFile(filepath.Join(moved, repositoryDiffFile))
	require.NoError(t, err)
	var headings []string
	for line := range strings.SplitSeq(string(diff), "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			headings = append(headings, line)
		}
	}
	want := []string{"diff --git a/lib b/lib"}
	for _, c := range fixture.Cases {
		want = append(want, c.Heading)
	}
	assert.ElementsMatch(t, want, headings)
	assert.Contains(t, string(diff), "+Subproject commit "+base+"\n", "the submodule keeps its own section")
}
