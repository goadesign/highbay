// This file checks that the saved design carries the assets the draft embeds.
package controlplane

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/gitread"
)

// TestDraftEmbeddedFilesAreSavedWithTheDesign checks draft materialization,
// new glob matches, raw binary replay, and the outside-change admission gate.
func TestDraftEmbeddedFilesAreSavedWithTheDesign(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	const asset = "design/prompt/first.md"
	const extra = "design/prompt/second.md"
	const binary = "design/table.data"
	const settings = "design/policy.yaml"
	const blob = "\x00\xff\x00"
	files := validWorkspaceStub(`package design

import "embed"

//go:embed prompt/*.md table.data policy.yaml
var assets embed.FS
`)
	files[asset] = "Turn on the summary.\n"
	files[binary] = blob
	files[settings] = "policy:\n  summary: off\n"
	files["design/prompt/unrelated.txt"] = "outside the pattern"
	writeWorkspaceFiles(t, project, files)
	productionBuildGit(t, project, "init", "--initial-branch=main")
	productionBuildGit(t, project, "add", "go.mod", "go.sum", "design")
	productionBuildGit(t, project, "commit", "-m", "Author a design asset")
	cp := newControlPlane(t, Options{WorkspaceDir: project})
	ws, dev, ino := cp.currentWorkspaceTarget()
	snapshot, err := cp.readDraftSnapshot(t.Context(), ws, dev, ino)
	require.NoError(t, err)
	original, first := snapshot.saved, snapshot.prepared
	require.NotEmpty(t, first.commit)
	draft := filepath.Join(project, draftFolderName)
	assert.NoFileExists(t, filepath.Join(draft, "design/prompt/unrelated.txt"))
	raw, err := os.ReadFile(filepath.Join(draft, binary))
	require.NoError(t, err)
	assert.Equal(t, blob, string(raw))

	writeWorkspaceFiles(t, draft, map[string]string{
		extra: "Include follow-up actions.\n", settings: "policy:\n  summary: on\n", binary: "\x00\xfe",
	})
	snapshot, err = cp.readDraftSnapshot(t.Context(), ws, dev, ino)
	require.NoError(t, err)
	second := snapshot.prepared
	assert.NotEqual(t, first.tree, second.tree)
	changed, err := cp.cards.changedDesignPaths(t.Context(), first.commit, second.commit)
	require.NoError(t, err)
	assert.Equal(t, []string{settings, extra, binary}, changed)
	assets, err := cp.cards.embeddedChanges(t.Context(), first.commit, second.commit)
	require.NoError(t, err)
	require.NotNil(t, assets)
	require.Len(t, assets.Files, 3)
	assert.Equal(t, settings, assets.Files[0].Path)
	require.NotNil(t, assets.Files[0].Before)
	require.NotNil(t, assets.Files[0].After)
	assert.Equal(t, "policy:\n  summary: off\n", *assets.Files[0].Before)
	assert.Equal(t, "policy:\n  summary: on\n", *assets.Files[0].After)
	assert.Equal(t, extra, assets.Files[1].Path)
	assert.Equal(t, "added", assets.Files[1].Change)
	assert.Equal(t, int64(len("Include follow-up actions.\n")), assets.Files[1].SizeBytes)
	require.NotNil(t, assets.Files[1].After)
	assert.Equal(t, "Include follow-up actions.\n", *assets.Files[1].After)
	assert.Equal(t, binary, assets.Files[2].Path)
	assert.Equal(t, "modified", assets.Files[2].Change)
	assert.Equal(t, int64(2), assets.Files[2].SizeBytes)
	assert.Nil(t, assets.Files[2].Before)
	assert.Nil(t, assets.Files[2].After)
	assert.Zero(t, assets.Remaining)

	// The draft may change again before agreement replay reads the saved bytes.
	writeWorkspaceFiles(t, draft, map[string]string{binary: "unsubmitted edit"})
	source := gitread.NewModuleSource(t.Context(), filepath.Join(cp.cards.dir, designRepoName), "", first.commit)
	input, err := source.OpenFile(binary)
	require.NoError(t, err)
	raw, err = io.ReadAll(input)
	require.NoError(t, err)
	require.NoError(t, input.Close())
	require.NoError(t, source.Close())
	assert.Equal(t, blob, string(raw))

	writeWorkspaceFiles(t, project, map[string]string{asset: "Turn off the summary.\n"})
	productionBuildGit(t, project, "add", asset)
	productionBuildGit(t, project, "commit", "-m", "Edit the asset outside Highbay")
	head := productionBuildGit(t, project, "rev-parse", "HEAD")
	history := original.snapshot()
	require.ErrorContains(t, checkDesignBase(t.Context(), ws, head, &history), asset)
}
