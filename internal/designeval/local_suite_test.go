// These tests exercise the filesystem boundary between a Studio system and its evaluator.
package designeval

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/gomod"
)

// TestGenerateSystemSuiteRequiresTheAdjacentEvaluator checks held directory
// identity before the compiler reads or executes any design source.
func TestGenerateSystemSuiteRequiresTheAdjacentEvaluator(t *testing.T) {
	for _, name := range []string{"unrelated evaluator", "replaced evaluator", "symlink"} {
		t.Run(name, func(t *testing.T) {
			project := t.TempDir()
			evalPath := filepath.Join(project, gomod.TestModuleDir)
			other := filepath.Join(project, "other")
			require.NoError(t, os.Mkdir(other, 0o700))
			if name == "symlink" {
				require.NoError(t, os.Symlink("other", evalPath))
			} else {
				require.NoError(t, os.Mkdir(evalPath, 0o700))
			}
			parent, err := os.OpenRoot(project)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, parent.Close()) })
			suitePath := evalPath
			if name == "unrelated evaluator" {
				suitePath = other
			}
			suite, err := os.OpenRoot(suitePath)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, suite.Close()) })
			if name == "replaced evaluator" {
				require.NoError(t, os.Rename(evalPath, filepath.Join(project, "moved-eval")))
				require.NoError(t, os.Mkdir(evalPath, 0o700))
			}
			var e Evaluator
			_, err = e.GenerateSystemSuite(t.Context(), parent, suite, nil, "example.com/shop")
			require.ErrorContains(t, err, "the adjacent eval directory")
		})
	}
}
