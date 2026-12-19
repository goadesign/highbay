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

// discardRepositoryCheckout removes the saved attempt's verified linked
// worktree. Without a verified link, a changed workspace ends the attempt
// without removing files or refs. Inspection failures in an unchanged
// workspace leave the discard pending for retry.
func (c *ControlPlane) discardRepositoryCheckout(
	ctx context.Context, checkout isolatedWorktree, target adoptionTarget,
) (string, error) {
	present, linkErr := checkout.inspectLink(ctx)
	if linkErr != nil && !present {
		return "", linkErr
	}
	if !present || linkErr != nil {
		root, err := c.openBoundAdoptionRoot(target)
		if errors.Is(err, ErrWorkspaceReplaced) || (!present && errors.Is(err, fs.ErrNotExist)) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if present {
				return fmt.Sprintf("Discard finished. Highbay left %s in place. Check that path for files you want to recover.", checkout.Directory), nil
			}
			return checkout.retainedBranchNotice(ctx)
		}
		if err != nil {
			return "", err
		}
		if err := errors.Join(linkErr, root.Close()); err != nil {
			return "", err
		}
	}
	tip, err := checkout.branchTip(ctx)
	if err != nil {
		return "", err
	}
	if present {
		if _, err := runMergeGit(ctx, checkout.Repo, os.DevNull, "", "worktree", "remove", "--force", "--", checkout.Directory); err != nil {
			return "", err
		}
	}
	return "", checkout.deleteBranch(ctx, tip)
}

// retainedBranchNotice reports an exact branch observed in the current
// checkout after discarding an attempt whose private folder is absent.
func (w isolatedWorktree) retainedBranchNotice(ctx context.Context) (string, error) {
	repo, prefix, err := resolveStarterRepo(ctx, w.Repo)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNoRepository) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if repo != w.Repo || prefix != "" {
		return "", nil
	}
	tip, err := w.branchTip(ctx)
	if tip == "" || err != nil {
		return "", err
	}
	return fmt.Sprintf("Highbay left branch %s in the checkout because it could not verify the original workspace.", w.Branch), nil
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

// removeMerged removes a clean linked worktree and its exact approved branch.
// The caller has already verified the workspace and applied the candidate.
func (w isolatedWorktree) removeMerged(ctx context.Context, expected string) error {
	linked, err := w.inspectLink(ctx)
	if err != nil {
		return err
	}
	tip, err := w.branchTip(ctx)
	if err != nil {
		return err
	}
	if tip != "" && tip != expected {
		return errors.New("the isolated branch changed before cleanup; leaving its worktree and branch intact")
	}
	if linked {
		if err := requireCleanRepairWorktree(ctx, w.Directory); err != nil {
			return err
		}
		if _, err := runMergeGit(ctx, w.Repo, os.DevNull, "", "worktree", "remove", "--", w.Directory); err != nil {
			return err
		}
	}
	return w.deleteBranch(ctx, tip)
}

// inspectLink returns whether it observed an existing path, and any failure
// to inspect the path or verify its Git link. Absence proves nothing about
// the repository that contains the private branch.
func (w isolatedWorktree) inspectLink(ctx context.Context) (bool, error) {
	if _, err := os.Lstat(w.Directory); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, w.inspect(ctx)
}

// branchTip reads the exact private ref so another Git operation cannot move
// it between the lookup and deletion without causing deletion to fail.
func (w isolatedWorktree) branchTip(ctx context.Context) (string, error) {
	ref := "refs/heads/" + w.Branch
	raw, err := runGitRead(ctx, w.Repo, "for-each-ref", "--format=%(refname) %(objectname)", ref)
	if err != nil {
		return "", err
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
		return "", fmt.Errorf("Git returned an invalid tip for the isolated branch %s", ref)
	}
	return old, nil
}

// deleteBranch removes the private branch only if its tip still matches.
func (w isolatedWorktree) deleteBranch(ctx context.Context, tip string) error {
	if tip == "" {
		return nil
	}
	_, err := runMergeGit(ctx, w.Repo, os.DevNull, "", "update-ref", "-d", "refs/heads/"+w.Branch, tip)
	return err
}

// checkedCommit freezes the one clean commit directly on the accepted base.
func (w isolatedWorktree) checkedCommit(ctx context.Context, base string) (genhighbay.RepositoryCommit, error) {
	if err := w.inspect(ctx); err != nil {
		return "", err
	}
	worktree := w.Directory
	dirty, err := readWorktreeStatus(ctx, worktree)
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
