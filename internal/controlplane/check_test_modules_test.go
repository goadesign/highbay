// These tests cover declarations that cannot grant Go access to manifests.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBaselineRefusesInvalidTestModules checks the verdict for declarations
// that would read an unapproved path. No Go command runs after a refusal.
func TestBaselineRefusesInvalidTestModules(t *testing.T) {
	for _, tc := range []struct {
		name        string
		declaration string
		files       map[string]string
		link        string
		message     string
	}{
		{name: "absolute directory", declaration: "/fixture\n", message: `line 1: "/fixture"`},
		{name: "parent directory", declaration: "../fixture\n", message: `line 1: "../fixture"`},
		{name: "glob", declaration: "testdata/*\n", message: `line 1: "testdata/*"`},
		{name: "duplicate directory", declaration: "fixture\nfixture\n", message: `line 2: "fixture" is already declared`},
		{name: "nonexistent manifest", declaration: "missing\n", message: "requires a regular committed missing/go.mod"},
		{name: "directory declaration", files: map[string]string{"go.test.modules/value": "fixture"}, message: "must be a regular committed file"},
		{name: "symlink declaration", link: "go.test.modules", message: "must be a regular committed file"},
		{name: "symlink manifest", declaration: "fixture\n", link: "fixture/go.mod", message: "requires a regular committed fixture/go.mod"},
		{name: "symlink ancestor", declaration: "alias\n", link: "alias", message: "requires a regular committed alias/go.mod"},
		{name: "symlink checksum", declaration: "fixture\n", link: "fixture/go.sum", message: "requires fixture/go.sum to be a regular committed file"},
		{
			name: "outside the selected module", declaration: "fixture\n",
			files:   map[string]string{"fixture/go.mod": "module example.test/fixture\nreplace example.test/other => ../../other\n"},
			message: `fixture/go.mod replaces example.test/other with "../../other"`,
		},
		{
			name: "undeclared replacement through the selected root", declaration: "fixture\n",
			files: map[string]string{
				"fixture/go.mod": "module example.test/fixture\nreplace example.test/selected => ..\n",
				"go.mod":         "module example.test/selected\nreplace example.test/other => ./other\n",
				"other/go.mod":   "module example.test/other\n",
			},
			message: `go.mod replaces example.test/other with "./other"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := realTempDir(t)
			writeTree(t, repo, map[string]string{
				"go.mod":         "module example.test/selected\n",
				"fixture/go.mod": "module example.test/fixture\n",
				"selected.go":    "package selected\n",
			})
			writeTree(t, repo, tc.files)
			if tc.declaration != "" {
				writeTree(t, repo, map[string]string{testModuleList: tc.declaration})
			}
			if tc.link != "" {
				name := filepath.Join(repo, tc.link)
				if tc.link == "fixture/go.mod" {
					require.NoError(t, os.Remove(name))
				}
				require.NoError(t, os.Symlink("fixture", name))
			}
			require.NoError(t, initCommittedFixtureGit(repo))
			commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
			goTool := newFakeCheckGo(t)
			cp := newControlPlane(t, Options{
				CardsDir: t.TempDir(), CheckHelper: goTool.checkHelper(t), CheckTimeout: time.Minute,
			})
			result, err := cp.runBaselineHelper(t.Context(), genhighbay.BaselineCheck{
				OpID: newOperationID(), Commit: commit,
			}, repo, "")
			require.ErrorIs(t, err, errTestModuleDeclaration)
			assert.Empty(t, goTool.recorded())
			verdict := settleBaselineOutcome(t.Context(), result, err)
			assert.Equal(t, "setup_failed", verdict.State)
			assert.Equal(t, new(genhighbay.BaselineFailureReason("dependency_preparation")), verdict.FailureReason)
			assert.Contains(t, verdict.Message, tc.message)
		})
	}
}
