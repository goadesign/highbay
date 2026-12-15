package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestIsolatedCommitChangesStayInSelectedModule checks the Git boundary that
// repairs and cleanups share: a commit may change any path of the selected
// module, but nothing below a directory with its own go.mod at the base
// commit, even a module the selected one replaces with a local directory.
func TestIsolatedCommitChangesStayInSelectedModule(t *testing.T) {
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":                     "module example.com/root\n",
		"README.md":                  "repository notes\n",
		"backend/go.mod":             "module example.com/service\n\nreplace example.com/lib => ./lib\n",
		"backend/service.go":         "package service\n",
		"backend/internal/a/b.go":    "package a\n",
		"backend/tools2/tool.go":     "package tools2\n",
		"backend/tools/go.mod":       "module example.com/tools\n",
		"backend/tools/go.sum":       "",
		"backend/tools/tool.go":      "package tools\n",
		"backend/tools/deep/deep.go": "package deep\n",
		"backend/lib/go.mod":         "module example.com/lib\n",
		"backend/lib/lib.go":         "package lib\n",
		"backend/eval/go.mod":        "module example.com/service/eval\n",
		"backend/eval/suite.go":      "package eval\n",
		"backend/assets/go.mod/note": "a directory, not a module manifest\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "--all")
	adoptionTestGit(t, repo, "commit", "-m", "Starting repository")
	base := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	edit := func(name string) func() {
		return func() {
			require.NoError(t, os.WriteFile(filepath.Join(repo, name), []byte("// changed\n"), 0o600))
		}
	}
	git := func(args ...string) func() { return func() { adoptionTestGit(t, repo, args...) } }

	for _, tc := range []struct {
		name, prefix string
		change       func()
		refused      string
	}{
		{"selected module source", "backend", edit("backend/service.go"), ""},
		{"selected module manifest", "backend", edit("backend/go.mod"), ""},
		{"selected module package", "backend", edit("backend/internal/a/b.go"), ""},
		{"directory named like a separate module", "backend", edit("backend/tools2/tool.go"), ""},
		{"separate module source", "backend", edit("backend/tools/tool.go"),
			`"tools/tool.go" in the separate Go module at "tools"`},
		{"package inside a separate module", "backend", edit("backend/tools/deep/deep.go"),
			`"tools/deep/deep.go" in the separate Go module at "tools"`},
		{"file added to a separate module", "backend", edit("backend/tools/new.go"), `separate Go module at "tools"`},
		{"file deleted from a separate module", "backend", git("rm", "-q", "backend/tools/tool.go"),
			`separate Go module at "tools"`},
		{"separate module checksums", "backend", edit("backend/tools/go.sum"), `separate Go module at "tools"`},
		{"separate module manifest deleted", "backend", git("rm", "-q", "backend/tools/go.mod"),
			`"tools/go.mod" in the separate Go module at "tools"`},
		{"module replaced with a local directory", "backend", edit("backend/lib/lib.go"),
			`separate Go module at "lib"`},
		{"generated evaluator module", "backend", edit("backend/eval/suite.go"), `separate Go module at "eval"`},
		{"file moved out of a separate module", "backend", git("mv", "backend/tools/tool.go", "backend/tool.go"),
			`"tools/tool.go" in the separate Go module at "tools"`},
		{"file moved into a separate module", "backend", git("mv", "backend/service.go", "backend/tools/service.go"),
			`"tools/service.go" in the separate Go module at "tools"`},
		{"separate module manifest edited", "backend", edit("backend/tools/go.mod"), "module boundary"},
		{"new module manifest", "backend", edit("backend/extra/go.mod"), "module boundary"},
		{"directory named go.mod", "backend", edit("backend/assets/logo.txt"),
			`unexpected entry for "assets/go.mod"`},
		{"repository root module", "", edit("README.md"), ""},
		{"module below the repository root module", "", edit("backend/service.go"),
			`"backend/service.go" in the separate Go module at "backend"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adoptionTestGit(t, repo, "switch", "-q", "--detach", string(base))
			require.NoError(t, os.MkdirAll(filepath.Join(repo, "backend", "extra"), 0o700))
			tc.change()
			adoptionTestGit(t, repo, "add", "--all")
			adoptionTestGit(t, repo, "commit", "-q", "-m", tc.name)
			commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))

			changes, err := isolatedCommitChanges(t.Context(), repo, tc.prefix, base, commit)
			if tc.refused != "" {
				require.ErrorContains(t, err, tc.refused)
				return
			}
			require.NoError(t, err)
			assert.NotEmpty(t, changes)
		})
	}

	// Approval reads these paths from a saved candidate. A path that is not
	// module-relative fails the check instead of reaching the Git query.
	for _, saved := range []string{"/tools/tool.go", "/", "../outside.go", "tools//tool.go", "tools/", "", "."} {
		_, _, err := separateModulePath(t.Context(), repo, "backend", base, []string{"service.go", saved})
		assert.ErrorContains(t, err, "not a path in the selected module", "saved path %q", saved)
	}
}
