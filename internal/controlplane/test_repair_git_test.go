package controlplane

import (
	"fmt"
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
	t.Parallel()
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		".gitmodules":                "[submodule \"lib\"]\n path = lib\n ignore = all\n",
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
		"backend/legacy/Go.Mod":      "module example.com/legacy\n",
		"backend/caf\u00e9/go.mod":   "module example.com/cafe\n",
		"backend/legacy/old.go":      "package legacy\n",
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
	// stage adds a path through the index alone, so a spelling that differs
	// only in letter case or Unicode composition reaches the commit as written,
	// even where the disk or Git on macOS would merge the two spellings.
	stage := func(name string) func() {
		return func() {
			blob := adoptionTestGit(t, repo, "hash-object", "-w", "backend/service.go")
			adoptionTestGit(t, repo, "-c", "core.precomposeunicode=false",
				"update-index", "--add", "--cacheinfo", "100644,"+blob+","+name)
		}
	}

	// A valid edit cannot hide a sibling submodule in either the scope
	// check or the patch the owner would review.
	t.Run("selected module edit and ignored sibling submodule", func(t *testing.T) {
		edit("backend/service.go")()
		adoptionTestGit(t, repo, "add", "backend/service.go")
		adoptionTestGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+string(base)+",lib")
		adoptionTestGit(t, repo, "commit", "-m", "Edit service and add library")
		commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
		_, err := isolatedCommitChanges(t.Context(), repo, "backend", base, commit)
		assert.ErrorContains(t, err, `"lib" outside the selected module`)
		repair := testRepairRecord{
			Repo: repo, Prefix: "backend", Target: adoptionTarget{Commit: base},
			Candidate: &genhighbay.RepairCandidate{Commit: commit, ChangedFiles: []*genhighbay.RepairFileChange{
				{Path: "service.go", Change: "modified", Category: "production"},
			}},
		}
		assert.ErrorContains(t, repair.requireReviewedChanges(t.Context()), `"lib" outside the selected module; discard it and start again`)
		evidence := t.TempDir()
		require.NoError(t, captureRepositoryDiff(t.Context(), repo, string(base), string(commit), openTestEvidenceRoot(t, evidence)))
		diff, err := os.ReadFile(filepath.Join(evidence, repositoryDiffFile))
		require.NoError(t, err)
		assert.Contains(t, string(diff), "diff --git a/lib b/lib")
	})

	for _, tc := range []struct {
		name, prefix string
		change       func()
		refused      string
		staged       bool
	}{
		{"selected module source", "backend", edit("backend/service.go"), "", false},
		{"selected module manifest", "backend", edit("backend/go.mod"), "", false},
		{"selected module package", "backend", edit("backend/internal/a/b.go"), "", false},
		{"directory named like a separate module", "backend", edit("backend/tools2/tool.go"), "", false},
		{"separate module source", "backend", edit("backend/tools/tool.go"),
			`"tools/tool.go" in the separate Go module at "tools"`, false},
		{"package inside a separate module", "backend", edit("backend/tools/deep/deep.go"),
			`"tools/deep/deep.go" in the separate Go module at "tools"`, false},
		{"file added to a separate module", "backend", edit("backend/tools/new.go"), `separate Go module at "tools"`, false},
		{"file deleted from a separate module", "backend", git("rm", "-q", "backend/tools/tool.go"),
			`separate Go module at "tools"`, false},
		{"separate module checksums", "backend", edit("backend/tools/go.sum"), `separate Go module at "tools"`, false},
		{"separate module manifest deleted", "backend", git("rm", "-q", "backend/tools/go.mod"),
			`"tools/go.mod" in the separate Go module at "tools"`, false},
		{"module replaced with a local directory", "backend", edit("backend/lib/lib.go"),
			`separate Go module at "lib"`, false},
		{"generated evaluator module", "backend", edit("backend/eval/suite.go"), `separate Go module at "eval"`, false},
		{"file moved out of a separate module", "backend", git("mv", "backend/tools/tool.go", "backend/tool.go"),
			`"tools/tool.go" in the separate Go module at "tools"`, false},
		{"file moved into a separate module", "backend", git("mv", "backend/service.go", "backend/tools/service.go"),
			`"tools/service.go" in the separate Go module at "tools"`, false},
		{"separate module manifest edited", "backend", edit("backend/tools/go.mod"), "module boundary", false},
		{"new module manifest", "backend", edit("backend/extra/go.mod"), "module boundary", false},
		{"directory named go.mod", "backend", edit("backend/assets/logo.txt"), "", false},
		{"manifest spelled in another letter case", "backend", edit("backend/legacy/old.go"),
			`"legacy/old.go" in the separate Go module at "legacy"`, false},
		{"manifest added in another letter case", "backend", edit("backend/extra/Go.Mod"), "module boundary", false},
		{"workspace file in another letter case", "backend", edit("backend/GO.WORK"), "module boundary", false},
		{"separate module reached in another letter case", "backend", stage("backend/TOOLS/new.go"),
			`"TOOLS/new.go" in the separate Go module at "tools"`, true},
		{"separate module reached with a combining accent", "backend", stage("backend/cafe\u0301/new.go"),
			"in the separate Go module at \"caf\u00e9\"", true},
		{"repository root module", "", edit("README.md"), "", false},
		{"module below the repository root module", "", edit("backend/service.go"),
			`"backend/service.go" in the separate Go module at "backend"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adoptionTestGit(t, repo, "switch", "-q", "--detach", string(base))
			require.NoError(t, os.MkdirAll(filepath.Join(repo, "backend", "extra"), 0o700))
			tc.change()
			if !tc.staged {
				adoptionTestGit(t, repo, "add", "--all")
			}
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

	// Thousands of deep paths need one streamed listing of the module, not a
	// reply per directory that would grow with the paths.
	deep := make([]string, 0, 2001)
	for i := range 2000 {
		deep = append(deep, fmt.Sprintf("testdata/client%04d/one/two/three/four/five/six/old.txt", i+1))
	}
	file, module, err := separateModulePath(t.Context(), repo, "backend", base, deep)
	require.NoError(t, err)
	assert.Empty(t, file+module)
	file, module, err = separateModulePath(t.Context(), repo, "backend", base, append(deep, "tools/deep/deep.go"))
	require.NoError(t, err)
	assert.Equal(t, []string{"tools/deep/deep.go", "tools"}, []string{file, module})
	// An alternate Unicode spelling still identifies the same module.
	file, module, err = separateModulePath(t.Context(), repo, "backend", base, []string{"CAFE\u0301/new.go"})
	require.NoError(t, err)
	assert.Equal(t, []string{"CAFE\u0301/new.go", "caf\u00e9"}, []string{file, module})
}
