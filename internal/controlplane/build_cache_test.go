// These tests exercise the required project compilation input at construction.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testmodule"
)

// TestNewRequiresBuildCacheForExecution refuses missing inputs without deriving
// an operation cache, and validates the supplied cache against the workspace.
func TestNewRequiresBuildCacheForExecution(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"stored", "written"} {
		t.Run(source, func(t *testing.T) {
			opts := Options{CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(), RunsDir: t.TempDir(), Team: testTeamBinding()}
			if source == "stored" {
				opts.Verification = &VerificationConfig{RunsDir: opts.RunsDir}
			} else {
				opts.WrittenTestRuns = &WrittenTestRuns{}
			}
			_, err := newControlPlaneFixture(opts)
			assert.ErrorContains(t, err, "require BuildCacheDir")
			opts.BuildCacheDir = filepath.Join(opts.WorkspaceDir, "cache")
			_, err = newControlPlaneFixture(opts)
			assert.ErrorContains(t, err, "build cache directory")
			assert.ErrorContains(t, err, "must be outside workspace")
		})
	}
}

// TestProjectCompilerCacheOutlivesEvaluators checks that both the server's
// evaluator and its fresh init generator select the configured cache and leave
// it to the project owner. The evaluator package tests real compilation and
// reuse of the cache across evaluator lifetimes.
func TestProjectCompilerCacheOutlivesEvaluators(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("prepares the Go harness for the design compiler")
	}
	cache := filepath.Join(realTempDir(t), "packages")
	cp := newControlPlane(t, Options{
		CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(), BuildCacheDir: cache,
	})
	parent := filepath.Join(cp.cards.dir, "designeval")
	initGenerator, err := cp.makeInitGenerator(parent)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, initGenerator.Close()) })

	files := testmodule.FixtureManifests(t, filepath.Join("..", "testmodule", "testdata", "goa-goaai-dsl"))
	files["design/design.go"] = `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("orders", func() { Method("get", func() { Result(String) }) })
`
	snapshot := designeval.ModuleSnapshot{Files: files}

	// Occupy the configured directory with a file so the real compiler
	// boundary reports which path it would use without compiling the design.
	require.NoError(t, os.WriteFile(cache, []byte("occupied cache path"), 0o600))
	_, err = cp.evaluator.Evaluate(t.Context(), snapshot)
	var evaluationPathError *os.PathError
	require.ErrorAs(t, err, &evaluationPathError, "the server evaluator must select the project cache")
	assert.Equal(t, cache, evaluationPathError.Path)
	_, err = initGenerator.Generate(t.Context(), snapshot)
	var generationPathError *os.PathError
	require.ErrorAs(t, err, &generationPathError, "the init generator must select the project cache")
	assert.Equal(t, cache, generationPathError.Path)

	// An ordinary populated cache remains the project's when either owner
	// closes. Only the temporary compiler work belongs to the evaluators.
	require.NoError(t, os.Remove(cache))
	require.NoError(t, os.Mkdir(cache, 0o700))
	entry := filepath.Join(cache, "retained")
	const retained = "project compiler input"
	require.NoError(t, os.WriteFile(entry, []byte(retained), 0o600))
	require.NoError(t, initGenerator.Close())
	assert.FileExists(t, entry)
	require.NoError(t, cp.Close())
	content, err := os.ReadFile(entry)
	require.NoError(t, err)
	assert.Equal(t, retained, string(content))
	scratch, err := os.ReadDir(parent)
	require.NoError(t, err)
	assert.Empty(t, scratch, "both evaluator owners released only their scratch")
}
