// This file verifies and prepares Git trees for one isolated repair attempt.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

// checkedRepairCandidate freezes a clean, single-parent commit and reports
// every changed path inside the originally selected module.
func (c *ControlPlane) checkedRepairCandidate(
	ctx context.Context, repair testRepairRecord,
) (genhighbay.RepositoryCommit, []*genhighbay.RepairFileChange, error) {
	commit, err := repair.checkout(c.cards.dir).checkedCommit(ctx, string(repair.Target.Commit))
	if err != nil {
		return "", nil, err
	}
	worktree := repair.worktree(c.cards.dir)
	changes, err := isolatedCommitChanges(ctx, repair.Repo, repair.Prefix, repair.Target.Commit, commit)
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
	if (repair.DependencyFloor != nil || repair.GenerationUpdate != nil) &&
		(!insp.Class.IsGoa() || insp.Module == nil || insp.Module.Path != repair.Target.Module) {
		return "", nil, genhighbay.MakeUnprocessable(errors.New("the project update must retain the module path and Goa design"))
	}
	for _, finding := range insp.Findings {
		if finding.Severity == repoclass.SeverityBlocker {
			return "", nil, genhighbay.MakeUnprocessable(fmt.Errorf("the repair candidate cannot be tested: %s", finding.Title))
		}
	}
	return commit, changes, nil
}

// isolatedCommitChanges classifies both sides of a rename as separate paths.
// Fast-forwarding this single-parent commit cannot hide intermediate changes.
func isolatedCommitChanges(
	ctx context.Context, repo, prefix string, base, commit genhighbay.RepositoryCommit,
) ([]*genhighbay.RepairFileChange, error) {
	raw, err := runGitRead(ctx, repo, "diff-tree", "--no-commit-id", "-r", "-z", "--name-status",
		"--no-renames", string(base), string(commit), "--")
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, genhighbay.MakeUnprocessable(errors.New("this commit changes no files"))
	}
	fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return nil, errors.New("Git returned an incomplete list of changed files")
	}
	changes := make([]*genhighbay.RepairFileChange, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		name := fields[i+1]
		if prefix != "" {
			var ok bool
			name, ok = strings.CutPrefix(name, strings.TrimSuffix(prefix, "/")+"/")
			if !ok {
				return nil, genhighbay.MakeUnprocessable(fmt.Errorf("this commit changes %q outside the selected module", fields[i+1]))
			}
		}
		if !fs.ValidPath(name) || name == "." {
			return nil, errors.New("Git returned an invalid path for a changed file")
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
			return nil, errors.New("Git returned an unknown file change")
		}
		if change != "deleted" && (path.Base(name) == "go.work" || (name != "go.mod" && path.Base(name) == "go.mod")) {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("this commit cannot introduce or alter a module boundary at %q", name))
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
