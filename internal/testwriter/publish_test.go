package testwriter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
)

// TestPublishMarksAFailureToWriteTheGeneratedFolder publishes into a module
// whose gen is a symbolic link, which is never followed or replaced. The
// error wraps ErrWriteGenerated, so a caller can say that writing failed and
// not generation, and what the link names is untouched.
func TestPublishMarksAFailureToWriteTheGeneratedFolder(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	writeFiles(t, outside, map[string]string{"keep.txt": "keep\n"})
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "gen")))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })

	err = publish(t.Context(), root, map[string][]byte{"gen/evals/suite.go": []byte("new\n")}, genpublish.Publish)
	require.ErrorIs(t, err, ErrWriteGenerated)
	assert.NotErrorIs(t, err, ErrGeneration)
	assert.ErrorContains(t, err, "write the generated folder: gen is not a directory")
	assert.Equal(t, map[string]string{"keep.txt": "keep\n"}, projectFiles(t, outside))
}

// TestPublishUsesTheBuildToIdentifyObsoleteOutputs changes the writable
// output record to claim a project file. Preparation may still refresh the
// evaluator and prune the obsolete file that the Build actually generated.
func TestPublishUsesTheBuildToIdentifyObsoleteOutputs(t *testing.T) {
	repo, _ := newProject(t, map[string]string{"eval/go.mod": "module example.com/checkout/eval\n"})
	dir := filepath.Join(repo, "eval")
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	files := map[string][]byte{"gen/active": []byte("old"), "gen/obsolete": []byte("generated"), "gen/edited": []byte("original")}
	_, err = genpublish.Publish(t.Context(), root, files)
	require.NoError(t, err)
	runGit(t, repo, "add", "--", "eval/gen")
	runGit(t, repo, "commit", "-m", "Generate evaluation suite")
	source := gitread.NewModuleSource(t.Context(), repo, "eval", runGit(t, repo, "rev-parse", "HEAD"))
	defer func() { assert.NoError(t, source.Close()) }()
	outputs, err := genpublish.ReadOutputs(source)
	require.NoError(t, err)
	files["gen/orders/assets/labels"] = []byte("project")
	files["gen/edited"] = []byte("edit")
	_, err = genpublish.Publish(t.Context(), root, files)
	require.NoError(t, err)
	require.NoError(t, publish(t.Context(), root, map[string][]byte{"gen/active": []byte("refreshed")}, outputs.Publish))
	got := projectFiles(t, dir)
	assert.Equal(t, "refreshed", got["gen/active"])
	assert.NotContains(t, got, "gen/obsolete")
	assert.Equal(t, "project", got["gen/orders/assets/labels"])
	assert.Equal(t, "edit", got["gen/edited"])
}
