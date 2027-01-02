// This file checks the private Git lifetime of a saved design.
package controlplane

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// saveDesignFixture records the source bytes used by a unit test's saved revision.
func saveDesignFixture(t *testing.T, cp *ControlPlane, files map[string]string) string {
	t.Helper()
	if len(files) == 0 {
		return ""
	}
	prepared, err := cp.cards.prepareDesignCommit(t.Context(), files, "design")
	require.NoError(t, err)
	cp.mu.Lock()
	commit, err := cp.cards.anchorDesignCommit(t.Context(), prepared)
	cp.mu.Unlock()
	require.NoError(t, err)
	return commit
}

// readDesignFixture lets consumers verify the exact files held by a recorded design.
func readDesignFixture(t *testing.T, cp *ControlPlane, commit string) map[string]string {
	t.Helper()
	files, _, err := cp.cards.readDesignCommit(t.Context(), commit)
	require.NoError(t, err)
	return files
}

// authoredDesignFixture reads the recorded design while excluding its module manifests.
func authoredDesignFixture(t *testing.T, cp *ControlPlane, commit string) map[string]string {
	t.Helper()
	files, err := cp.cards.readAuthoredDesign(t.Context(), commit)
	require.NoError(t, err)
	return files
}

// designSourceFromModuleSnapshot extracts the authored 4-layer design entries
// ({design/**/*.go, services/*/design/**/*.go, diagram/**/*.go,
// docs/design/**/*.md}) from a canonical draft snapshot and
// encodes them with encodeDesignSource.
func designSourceFromModuleSnapshot(files map[string]string) (string, error) {
	var designFiles map[string]string
	for rel, content := range files {
		if designeval.IsAuthoredDesignPath(rel) && !slices.Contains(strings.Split(rel, "/"), "vendor") {
			if designFiles == nil {
				designFiles = make(map[string]string)
			}
			designFiles[rel] = content
		}
	}
	return encodeDesignSource(designFiles)
}

// decodeDesignSource decodes a saved design source into its files.
func decodeDesignSource(source string) (map[string]string, error) {
	files := map[string]string{}
	if source == "" {
		return files, nil
	}
	if err := json.Unmarshal([]byte(source), &files); err != nil {
		return nil, fmt.Errorf("decode saved design source: %w", err)
	}
	return files, nil
}

// decodeFixtureDesign adapts existing serialized test inputs to evaluated files.
func decodeFixtureDesign(t *testing.T, source, goMod string) map[string]string {
	t.Helper()
	files, err := decodeDesignSource(source)
	require.NoError(t, err)
	if goMod != "" {
		files["go.mod"] = goMod
	}
	return files
}

// fixtureStoryProvenance takes the current draft generation for a test's
// synthesized evaluation, creating the first generation if needed.
func fixtureStoryProvenance(t *testing.T, cp *ControlPlane) *madeFromSnapshot {
	t.Helper()
	provenance := fixtureDraftProvenance(t, cp)
	return cloneMadeFromSnapshot(&madeFromSnapshot{Start: provenance.Start, Entries: provenance.Entries})
}

// fixtureDraftProvenance reads the draft record for synthetic evaluations that
// need its write number alongside the history, without evaluating design files.
func fixtureDraftProvenance(t *testing.T, cp *ControlPlane) madeFromRecord {
	t.Helper()
	cp.draftMu.Lock()
	defer cp.draftMu.Unlock()
	provenance, exists, err := cp.cards.loadMadeFrom()
	require.NoError(t, err)
	if !exists {
		provenance = madeFromRecord{Write: 1, Start: madeFromStart{Write: 1}}
		require.NoError(t, cp.cards.saveMadeFrom(provenance))
	}
	return provenance
}

// TestDesignCommitSurvivesCardWriterRestart checks that a commit anchored before
// the card write can be reused after a restart, and older source remains readable.
func TestDesignCommitSurvivesCardWriterRestart(t *testing.T) {
	t.Parallel()
	first := map[string]string{
		"go.mod":               "module example.com/orders\n",
		"design/design.go":     "package design\n",
		"docs/design/index.md": "# Enter an order\n",
	}
	dir := t.TempDir()
	initial, err := openCardStore(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, initial.files.Close()) })
	prepared, err := initial.prepareDesignCommit(t.Context(), first, "design")
	require.NoError(t, err)
	firstCommit, err := initial.anchorDesignCommit(t.Context(), prepared)
	require.NoError(t, err)
	require.NoError(t, initial.files.Close())

	store, err := openCardStore(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, store.files.Close()) })
	retry, err := store.prepareDesignCommit(t.Context(), first, "design")
	require.NoError(t, err)
	assert.Equal(t, firstCommit, retry.commit)
	repo := filepath.Join(dir, designRepoName)
	// Git may create a different commit object for the same tree on a later
	// attempt. Give the retry distinct metadata to exercise that case.
	retry.commit, err = runGitPlumbingWithStdin(
		t.Context(), repo, "", nil, "commit-tree", retry.tree, "-m", "Record a second attempt",
	)
	require.NoError(t, err)
	require.NotEqual(t, firstCommit, retry.commit)
	replayedCommit, err := store.anchorDesignCommit(t.Context(), retry)
	require.NoError(t, err)
	assert.Equal(t, firstCommit, replayedCommit)

	second := map[string]string{
		"go.mod":               first["go.mod"],
		"design/design.go":     first["design/design.go"],
		"docs/design/index.md": "# Confirm an order\n",
	}
	prepared, err = store.prepareDesignCommit(t.Context(), second, "design")
	require.NoError(t, err)
	secondCommit, err := store.anchorDesignCommit(t.Context(), prepared)
	require.NoError(t, err)
	assert.NotEqual(t, firstCommit, secondCommit)

	// Reflogs do not protect the commits. The design refs must do that.
	refs, err := runGitRead(t.Context(), repo, "for-each-ref", "--format=%(objectname)", "refs/highbay/design/")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{firstCommit, secondCommit}, strings.Fields(string(refs)))
	for commit, want := range map[string]map[string]string{firstCommit: first, secondCommit: second} {
		files, _, err := store.readDesignCommit(t.Context(), commit)
		require.NoError(t, err)
		assert.Equal(t, want, files)
	}
	changed, err := store.changedDesignPaths(t.Context(), firstCommit, secondCommit)
	require.NoError(t, err)
	assert.Equal(t, []string{"docs/design/index.md"}, changed)
	changed, err = store.changedDesignPaths(t.Context(), "", firstCommit)
	require.NoError(t, err)
	assert.Equal(t, []string{"design/design.go", "docs/design/index.md"}, changed)
}
