// This file manages the private linked worktrees used for repository changes.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	goa "goa.design/goa/v3/pkg"
)

// isolatedWorktree identifies one registered checkout and its private branch.
type isolatedWorktree struct {
	// Directory is the project's private path for this checkout.
	Directory string
	// Repo is the original repository that owns objects and refs.
	Repo string
	// Branch names the exact private local branch.
	Branch string
}

// create checks out the starting commit in a separate linked
// worktree. A previously created matching registration can be reused.
func (w isolatedWorktree) create(ctx context.Context, base string) error {
	worktree := w.Directory
	if info, err := os.Lstat(worktree); err == nil {
		if !info.IsDir() {
			return errors.New("the isolated checkout path was replaced")
		}
		return w.inspect(ctx)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	gitDir, err := runGitRead(ctx, w.Repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	commonDir := strings.TrimSuffix(string(gitDir), "\n")
	if !filepath.IsAbs(commonDir) {
		return errors.New("Git did not return the repository's absolute administrative directory")
	}
	if err := checkMergeAttributes(ctx, w.Repo, commonDir, filepath.Join(commonDir, "info", "attributes"),
		[]string{base}); err != nil {
		return err
	}
	_, err = runMergeGit(ctx, w.Repo, os.DevNull, "",
		"worktree", "add", "--quiet", "-b", w.Branch, "--", worktree, base)
	if err != nil {
		return err
	}
	return w.inspect(ctx)
}

// isolatedCheckoutFailure explains why checkout setup stopped without saving
// diagnostics that can contain Git output or private paths. Only the attribute
// check in create returns a merge conflict.
func isolatedCheckoutFailure(err error) string {
	if refusal, ok := requestErrorOwner(err).(*goa.ServiceError); ok && refusal.Name == "merge_conflict" {
		return "Git attribute rules blocked the isolated checkout. Review .gitattributes and local Git attribute rules before retrying."
	}
	return "Highbay could not create the isolated checkout. Check repository access before retrying."
}

// inspect verifies the exact registered folder, branch, and
// shared Git object store before the server trusts a candidate from it.
func (w isolatedWorktree) inspect(ctx context.Context) error {
	worktree := w.Directory
	info, err := os.Lstat(worktree)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("the isolated checkout path was replaced")
	}
	ref, prefix, _, err := currentProjectCommit(ctx, worktree)
	if err != nil {
		return err
	}
	if ref != worktree || prefix != "" {
		return errors.New("the isolated worktree moved")
	}
	branch, err := existingStarterBranch(ctx, worktree)
	if err != nil {
		return err
	}
	if branch != "refs/heads/"+w.Branch {
		return errors.New("the isolated worktree has a different branch checked out")
	}
	projectGitDir, err := runGitRead(ctx, w.Repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	repairGitDir, err := runGitRead(ctx, worktree, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	if string(projectGitDir) != string(repairGitDir) {
		return errors.New("the isolated worktree is no longer linked to the starting repository")
	}
	return nil
}

// remove removes only the registered copy and its private ref.
// The owner explicitly authorizes discarding that copy's worktree changes.
func (w isolatedWorktree) remove(ctx context.Context, expected string, discard bool) error {
	ref := "refs/heads/" + w.Branch
	raw, err := runGitRead(ctx, w.Repo, "for-each-ref", "--format=%(refname) %(objectname)", ref)
	if err != nil {
		return err
	}
	var old string
	for line := range strings.SplitSeq(string(raw), "\n") {
		name, tip, _ := strings.Cut(line, " ")
		if name == ref {
			old = tip
			break
		}
	}
	if old != "" && !commitIDPattern.MatchString(old) {
		return fmt.Errorf("Git returned an invalid tip for the isolated branch %s", ref)
	}
	if !discard && old != "" && old != expected {
		return errors.New("the isolated branch changed before cleanup; leaving its worktree and branch intact")
	}
	worktree := w.Directory
	if _, err := os.Lstat(worktree); err == nil {
		if err := w.inspect(ctx); err != nil {
			return err
		}
		if !discard {
			if err := requireCleanRepairWorktree(ctx, worktree); err != nil {
				return err
			}
		}
		args := []string{"worktree", "remove"}
		if discard {
			args = append(args, "--force")
		}
		if _, err := runMergeGit(ctx, w.Repo, os.DevNull, "", append(args, "--", worktree)...); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if old == "" {
		return nil
	}
	_, err = runMergeGit(ctx, w.Repo, os.DevNull, "", "update-ref", "-d", ref, old)
	return err
}

// checkedCommit freezes the one clean commit directly on the accepted base.
func (w isolatedWorktree) checkedCommit(ctx context.Context, base string) (genhighbay.RepositoryCommit, error) {
	if err := w.inspect(ctx); err != nil {
		return "", err
	}
	worktree := w.Directory
	dirty, err := runGitRead(ctx, worktree, "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return "", err
	}
	if len(dirty) != 0 {
		return "", genhighbay.MakeUnprocessable(errors.New("commit the changes and leave the isolated worktree clean before checking"))
	}
	parents, err := runGitRead(ctx, worktree, "rev-list", "--parents", "-n", "1", "HEAD", "--")
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(parents))
	if len(fields) != 2 || fields[1] != base || !commitIDPattern.MatchString(fields[0]) {
		return "", genhighbay.MakeUnprocessable(errors.New("the changes must be one commit directly on the starting commit"))
	}
	return genhighbay.RepositoryCommit(fields[0]), nil
}
