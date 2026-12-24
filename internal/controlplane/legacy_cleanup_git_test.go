package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLegacyCleanupRetiresOnlyUnchangedLegacyFiles checks the exact Git trees
// an owner can review, including the old command that cleanup exists to remove.
func TestLegacyCleanupRetiresOnlyUnchangedLegacyFiles(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	files := []string{"backend/cmd/old/main.go", "backend/design/contract.go",
		"backend/internal/adapter.go", "backend/go.mod", "outside.txt",
		"backend/.gitignore", "backend/LICENSE.md", "backend/README-legacy.md", "backend/.github/workflows/legacy.yml",
		"backend/tools/go.mod", "backend/tools/old.go",
	}
	for _, name := range files {
		file := filepath.Join(repo, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte("before migration\n"), 0o600))
	}
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, append([]string{"add", "--"}, files...)...)
	adoptionTestGit(t, repo, "commit", "-m", "Original repository")
	starting := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "backend/internal/adapter.go"), []byte("belongs to migration\n"), 0o600))
	adoptionTestGit(t, repo, "add", "--", "backend/internal/adapter.go")
	adoptionTestGit(t, repo, "commit", "-m", "Verified migration")
	migrated := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	cp := newControlPlane(t, Options{WorkspaceDir: filepath.Join(repo, "backend")})
	migration := repositoryMigration{Repo: repo, Prefix: "backend", Target: adoptionTarget{Commit: starting}}

	for _, tc := range []struct {
		name, path, refused string
		modify              bool
	}{
		{"retired root command", "backend/cmd/old/main.go", "", false},
		{"migrated path outside protected roots", "backend/internal/adapter.go", "is protected", false},
		{"protected design", "backend/design/contract.go", "is protected", false},
		{"module manifest", "backend/go.mod", "is protected", false},
		{"module ignore rules", "backend/.gitignore", "is protected", false},
		{"module license", "backend/LICENSE.md", "is protected", false},
		{"retired command documentation", "backend/README-legacy.md", "", false},
		{"retired command workflow", "backend/.github/workflows/legacy.yml", "", false},
		{"path outside the selected module", "outside.txt", "outside the selected module", false},
		{"retired file in a separate module", "backend/tools/old.go", `separate Go module at "tools"`, false},
		{"edited legacy command", "backend/cmd/old/main.go", "can only delete", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cleanup := legacyCleanupRecord{ID: genhighbay.LegacyCleanupID(newOperationID()), Base: migrated}
			worktree := cleanup.checkout(cp.cards.dir, migration)
			require.NoError(t, worktree.create(t.Context(), string(migrated)))
			if tc.modify {
				require.NoError(t, os.WriteFile(filepath.Join(worktree.Directory, tc.path), []byte("changed legacy code\n"), 0o600))
				adoptionTestGit(t, worktree.Directory, "add", "--", tc.path)
			} else {
				adoptionTestGit(t, worktree.Directory, "rm", "--", tc.path)
			}
			adoptionTestGit(t, worktree.Directory, "commit", "-m", "Candidate cleanup")

			commit, retired, err := cp.checkedLegacyCleanup(t.Context(), migration, cleanup)
			if tc.refused != "" {
				require.ErrorContains(t, err, tc.refused)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, adoptionTestGit(t, worktree.Directory, "rev-parse", "HEAD"), string(commit))
			assert.Equal(t, []string{strings.TrimPrefix(tc.path, "backend/")}, retired)
		})
	}
}
