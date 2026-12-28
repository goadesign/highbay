// This file checks which source the suite manifest resolver reads for embedded
// design files.
package designeval

import (
	"io"
	"io/fs"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// suiteEmbedReadError reports a chosen failure when the resolver opens an
// asset selected from the real directory.
type suiteEmbedReadError struct {
	ModuleSource
	err error
}

// TestResolveSuiteManifestsUsesDesignEmbedSource verifies the resolver selects
// the committed source by default and preserves a missing draft asset error.
// The read errors distinguish the sources before starting Go.
func TestResolveSuiteManifestsUsesDesignEmbedSource(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, stageSnapshot(dir, map[string]string{"design/limits.txt": "limit: 12\n"}))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	source := SourceFromRoot(root)
	snapshot := SystemSnapshot{
		Authored: map[string]string{
			"design/limits.go": `package design
import _ "embed"

//go:embed limits.txt
var limits string
`,
		},
		Manifests: map[string]string{"go.mod": "module example.com/project\n\ngo 1.27\n", "go.sum": ""},
		Source:    suiteEmbedReadError{ModuleSource: source, err: fs.ErrPermission},
		EntryDir:  "design",
	}
	files := map[string]string{
		"go.mod": "module example.com/project/eval\n\ngo 1.27\nreplace example.com/project => ..\n",
		"go.sum": "",
	}
	t.Run("committed design", func(t *testing.T) {
		_, err := testEvaluator.ResolveSuiteManifests(t.Context(), snapshot, nil, nil, files)
		assert.ErrorIs(t, err, fs.ErrPermission)
		assert.ErrorContains(t, err, "stage embedded design file design/limits.txt")
	})
	t.Run("explicit draft source", func(t *testing.T) {
		draft := snapshot
		draft.Embedded = suiteEmbedReadError{ModuleSource: source, err: fs.ErrNotExist}
		_, err := testEvaluator.ResolveSuiteManifests(t.Context(), draft, nil, nil, files)
		assert.ErrorIs(t, err, fs.ErrNotExist)
		assert.ErrorContains(t, err, "stage embedded design file design/limits.txt")
	})
}

// OpenFile returns the source-specific failure for an asset the resolver opens.
func (s suiteEmbedReadError) OpenFile(string) (io.ReadCloser, error) {
	return nil, s.err
}
