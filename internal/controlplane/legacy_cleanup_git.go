// This file limits a cleanup commit to retired paths from the old module.
package controlplane

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// legacyCleanupFolderPrefix identifies the checkout owned by a cleanup role.
const legacyCleanupFolderPrefix = ".highbay-cleanup-"

// IsLegacyCleanupFolder identifies a cleanup checkout so stdio can bind its
// own agent credential instead of reusing the Architect's.
func IsLegacyCleanupFolder(name string) bool {
	id, ok := strings.CutPrefix(name, legacyCleanupFolderPrefix)
	return ok && opIDPattern.MatchString(id)
}

// workerHandle identifies the exact cleanup worker in the project roster.
func (cleanup legacyCleanupRecord) workerHandle() string {
	return "cleanup-" + string(cleanup.ID[:24])
}

// checkout binds the retained cleanup to its registered private branch.
func (cleanup legacyCleanupRecord) checkout(cardsDir string, migration repositoryMigration) isolatedWorktree {
	return isolatedWorktree{
		Directory: filepath.Join(cardsDir, legacyCleanupFolderPrefix+string(cleanup.ID)),
		Repo:      migration.Repo, Branch: "highbay/cleanup-" + string(cleanup.ID),
	}
}

// checkedLegacyCleanup proves the one-parent commit only deletes unchanged
// files from before the migration, outside the migrated system's inputs.
func (c *ControlPlane) checkedLegacyCleanup(
	ctx context.Context, migration repositoryMigration, cleanup legacyCleanupRecord,
) (genhighbay.RepositoryCommit, []string, error) {
	worktree := cleanup.checkout(c.cards.dir, migration)
	commit, err := worktree.checkedCommit(ctx, string(cleanup.Base))
	if err != nil {
		return "", nil, err
	}
	retired, err := migration.retiredFiles(ctx, cleanup.Base, commit)
	return commit, retired, err
}

// retiredFiles derives eligible deletions from the exact commits, even if
// a saved cleanup no longer has its private working tree.
func (migration repositoryMigration) retiredFiles(
	ctx context.Context, base, commit genhighbay.RepositoryCommit,
) ([]string, error) {
	changes, err := isolatedCommitChanges(ctx, migration.Repo, migration.Prefix, base, commit)
	if err != nil {
		return nil, err
	}
	migrated, err := runGitRead(ctx, migration.Repo, "diff", "--name-only", "-z", "--no-renames",
		"--ignore-submodules=none", string(migration.Target.Commit), string(base), "--")
	if err != nil {
		return nil, err
	}
	migrationPaths := make(map[string]struct{})
	for name := range strings.SplitSeq(string(migrated), "\x00") {
		migrationPaths[name] = struct{}{}
	}
	retired := make([]string, 0, len(changes))
	for _, change := range changes {
		_, ownedByMigration := migrationPaths[path.Join(migration.Prefix, change.Path)]
		if change.Change != "deleted" || ownedByMigration || protectedCleanupPath(change.Path) {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
				"cleanup can only delete retired files left unchanged by the migration; %q is protected", change.Path,
			))
		}
		retired = append(retired, change.Path)
	}
	return retired, nil
}

// protectedCleanupPath keeps the accepted design, generated system, tests,
// manifests, and repository rules. Legacy entry points and their docs and
// workflows can be retired.
func protectedCleanupPath(name string) bool {
	root, _, _ := strings.Cut(name, "/")
	switch root {
	case "design", "services", "eval", "diagram", "gen", ".highbay", ".git":
		return true
	}
	switch path.Base(name) {
	case "go.mod", "go.sum", "go.work", "go.work.sum", "AGENTS.md":
		return true
	}
	return name == ".gitignore" || root == name && strings.HasPrefix(name, "LICENSE")
}
