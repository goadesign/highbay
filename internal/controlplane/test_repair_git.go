// This file verifies and prepares Git trees for one isolated repair attempt.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

// createRepairWorktree checks out the saved base in a separate linked
// worktree. A previously created matching registration can be reused.
func (c *ControlPlane) createRepairWorktree(ctx context.Context, repair testRepairRecord) error {
	worktree := repair.worktree(c.cards.dir)
	if info, err := os.Lstat(worktree); err == nil {
		if !info.IsDir() {
			return errors.New("the repair checkout path was replaced")
		}
		return c.inspectRepairWorktree(ctx, repair)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	gitDir, err := runGitRead(ctx, repair.Repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	commonDir := strings.TrimSuffix(string(gitDir), "\n")
	if !filepath.IsAbs(commonDir) {
		return errors.New("Git did not return the repository's absolute administrative directory")
	}
	base := string(repair.Target.Commit)
	if err := checkMergeAttributes(ctx, repair.Repo, commonDir, filepath.Join(commonDir, "info", "attributes"),
		[]string{base}); err != nil {
		return err
	}
	_, err = runMergeGit(ctx, repair.Repo, os.DevNull, "",
		"worktree", "add", "--quiet", "-b", repair.branch(), "--", worktree, base)
	if err != nil {
		return err
	}
	return c.inspectRepairWorktree(ctx, repair)
}

// inspectRepairWorktree verifies the exact registered folder, branch, and
// shared Git object store before the server trusts a candidate from it.
func (c *ControlPlane) inspectRepairWorktree(ctx context.Context, repair testRepairRecord) error {
	worktree := repair.worktree(c.cards.dir)
	info, err := os.Lstat(worktree)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("the repair checkout path was replaced")
	}
	ref, prefix, _, err := currentProjectCommit(ctx, worktree)
	if err != nil {
		return err
	}
	if ref != worktree || prefix != "" {
		return errors.New("the repair worktree moved")
	}
	branch, err := existingStarterBranch(ctx, worktree)
	if err != nil {
		return err
	}
	if branch != "refs/heads/"+repair.branch() {
		return errors.New("the repair worktree has a different branch checked out")
	}
	projectGitDir, err := runGitRead(ctx, repair.Repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	repairGitDir, err := runGitRead(ctx, worktree, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	if string(projectGitDir) != string(repairGitDir) {
		return errors.New("the repair worktree is no longer linked to the starting repository")
	}
	return nil
}

// checkedRepairCandidate freezes a clean, single-parent commit and reports
// every changed path inside the originally selected module.
func (c *ControlPlane) checkedRepairCandidate(
	ctx context.Context, repair testRepairRecord,
) (genhighbay.RepositoryCommit, []*genhighbay.RepairFileChange, error) {
	if err := c.inspectRepairWorktree(ctx, repair); err != nil {
		return "", nil, err
	}
	worktree := repair.worktree(c.cards.dir)
	dirty, err := runGitRead(ctx, worktree, "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return "", nil, err
	}
	if len(dirty) != 0 {
		return "", nil, genhighbay.MakeUnprocessable(errors.New("commit the repair and leave its worktree clean before checking"))
	}
	parents, err := runGitRead(ctx, worktree, "rev-list", "--parents", "-n", "1", "HEAD", "--")
	if err != nil {
		return "", nil, err
	}
	fields := strings.Fields(string(parents))
	if len(fields) != 2 || fields[1] != string(repair.Target.Commit) || !commitIDPattern.MatchString(fields[0]) {
		return "", nil, genhighbay.MakeUnprocessable(errors.New("the repair must be one commit directly on the starting commit"))
	}
	commit := genhighbay.RepositoryCommit(fields[0])
	changes, err := testRepairChanges(ctx, repair, commit)
	if err != nil {
		return "", nil, err
	}
	insp, err := repoclass.Inspect(ctx, filepath.Join(worktree, filepath.FromSlash(repair.Prefix)))
	if err != nil {
		return "", nil, err
	}
	if insp.Git.HeadCommit != string(commit) || insp.Git.Dirty {
		return "", nil, genhighbay.MakeConflict(errors.New("the repair commit changed during inspection"))
	}
	if !insp.ScanComplete || !insp.Class.IsGo() {
		return "", nil, genhighbay.MakeUnprocessable(errors.New("the repair candidate must retain the selected Go module"))
	}
	for _, finding := range insp.Findings {
		if finding.Severity == repoclass.SeverityBlocker {
			return "", nil, genhighbay.MakeUnprocessable(fmt.Errorf("the repair candidate cannot be tested: %s", finding.Title))
		}
	}
	return commit, changes, nil
}

// testRepairChanges classifies both sides of a rename as separate paths.
// Fast-forwarding this single-parent commit cannot hide intermediate changes.
func testRepairChanges(
	ctx context.Context, repair testRepairRecord, commit genhighbay.RepositoryCommit,
) ([]*genhighbay.RepairFileChange, error) {
	raw, err := runGitRead(ctx, repair.Repo, "diff-tree", "--no-commit-id", "-r", "-z", "--name-status",
		"--no-renames", string(repair.Target.Commit), string(commit), "--")
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, genhighbay.MakeUnprocessable(errors.New("the repair commit changes no files"))
	}
	fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return nil, errors.New("Git returned an incomplete list of changed repair files")
	}
	changes := make([]*genhighbay.RepairFileChange, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		name := fields[i+1]
		if repair.Prefix != "" {
			var ok bool
			name, ok = strings.CutPrefix(name, strings.TrimSuffix(repair.Prefix, "/")+"/")
			if !ok {
				return nil, genhighbay.MakeUnprocessable(fmt.Errorf("the repair changes %q outside the selected module", fields[i+1]))
			}
		}
		if !fs.ValidPath(name) || name == "." {
			return nil, errors.New("Git returned an invalid path for a changed repair file")
		}
		var change string
		switch fields[i] {
		case "A":
			change = "added"
		case "D":
			change = "deleted"
		case "M", "T":
			change = "modified"
		default:
			return nil, errors.New("Git returned an unknown repair file change")
		}
		if change != "deleted" && (path.Base(name) == "go.work" || (name != "go.mod" && path.Base(name) == "go.mod")) {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("the repair cannot introduce or alter a module boundary at %q", name))
		}
		changes = append(changes, &genhighbay.RepairFileChange{
			Path: name, Change: change, Category: repairFileCategory(name),
		})
	}
	return changes, nil
}

// repairFileCategory is shared by the reviewed change list and selection of
// original test files. Conventional Go test fixtures include any testdata path.
func repairFileCategory(name string) string {
	for part := range strings.SplitSeq(name, "/") {
		if part == "testdata" {
			return "test"
		}
	}
	if strings.HasSuffix(name, "_test.go") {
		return "test"
	}
	if base := path.Base(name); base == "go.mod" || base == "go.sum" {
		return "manifest"
	}
	return "production"
}
