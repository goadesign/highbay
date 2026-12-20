// This file manages the private linked worktrees used for repository changes.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	goa "goa.design/goa/v3/pkg"
)

type (
	// isolatedWorktree identifies one registered checkout and its private branch.
	isolatedWorktree struct {
		// Directory is the project's private path for this checkout.
		Directory string
		// Repo is the original repository that owns objects and refs.
		Repo string
		// Branch names the exact private local branch.
		Branch string
	}

	// mergedCheckout is what the cleanup after a merge did with the applied
	// candidate's private working copy and branch.
	mergedCheckout struct {
		// outcome is the telemetry value: "removed", or "kept_" and why, such
		// as "kept_ignored_files" or "kept_branch_moved".
		outcome string
		// notice tells the owner which working copy and branch Highbay kept
		// and why, and is saved as the merged record's message. It is ""
		// when Highbay removed them or found them already gone.
		notice string
	}

	// checkoutStepError is a failed check or Git command of the cleanup after
	// a merge. Its message names only the step and Git's exit status; the
	// cause, which can hold paths and Git output, stays reachable through
	// errors.Is and errors.As.
	checkoutStepError struct {
		// step says what the cleanup was doing, such as "remove the working copy".
		step string
		// cause is the underlying failure.
		cause error
	}
)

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
				return fmt.Sprintf("Discard finished. The checkout changed, so Highbay kept this folder for recovery.\n%s", checkout.Directory), nil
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

// cleanUpMergedCheckout removes the private working copy and branch of a
// candidate that landed as commit, when that loses nothing, and returns the
// notice the merged record saves: "" when it kept nothing. The merge has
// succeeded either way. The span records the outcome and a failed step, never
// a path, a file name or Git output.
func (c *ControlPlane) cleanUpMergedCheckout(
	ctx context.Context, checkout isolatedWorktree, commit genhighbay.RepositoryCommit,
) string {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.clean_up_merged_checkout")
	defer span.End()
	result, err := checkout.removeMerged(ctx, string(commit))
	span.SetAttributes(attribute.String("highbay.merged_checkout.outcome", result.outcome))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "clean up the merged working copy")
	}
	return result.notice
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

// removeMerged removes the linked worktree and its branch after the candidate
// expected landed on the project branch, when removing them loses nothing.
// It keeps both when the branch no longer points at expected, and keeps them
// when the working copy holds files Git ignores, uncommitted or untracked
// files, tracked files it could not check, or a lock, or when a check fails.
// Without the copy's folder it keeps the branch, and after removing the copy
// it keeps the branch when a working tree Git lists has it checked out or may
// still need it (see branchUser). Its result names what it kept and why. A
// kept working copy is an expected result: err reports only a failed check or
// Git command, and its message holds no path or Git output. The caller has
// already stopped the worker and applied the candidate.
func (w isolatedWorktree) removeMerged(ctx context.Context, expected string) (mergedCheckout, error) {
	present, err := w.inspectLink(ctx)
	if err != nil {
		return w.unconfirmed(present), &checkoutStepError{step: "verify the working copy's Git link", cause: err}
	}
	tip, err := w.branchTip(ctx)
	if err != nil {
		return w.unconfirmed(present), &checkoutStepError{step: "read the private branch", cause: err}
	}
	if tip != "" && tip != expected {
		// The branch may hold new work, so the notice suggests no removal.
		if present {
			return mergedCheckout{
				outcome: "kept_branch_moved",
				notice: fmt.Sprintf("Highbay kept this working copy and branch %s because the branch changed after "+
					"the approval. Check both for work you want to keep.\n%s", w.Branch, w.Directory),
			}, nil
		}
		return mergedCheckout{
			outcome: "kept_branch_moved",
			notice: fmt.Sprintf("Highbay kept branch %s because it changed after the approval. "+
				"Check it for work you want to keep.", w.Branch),
		}, nil
	}
	if !present {
		if tip == "" {
			return mergedCheckout{outcome: "removed"}, nil
		}
		// The copy may have moved to another folder, where it may still have
		// the branch checked out, or Highbay removed it before an
		// interruption. Highbay does not reconstruct which, so it keeps the
		// branch.
		return mergedCheckout{
			outcome: "kept_branch_without_copy",
			notice: fmt.Sprintf("Highbay kept branch %s because its working copy was already gone, so it could not "+
				"confirm that no other working copy uses the branch. Check it for work you want to keep.", w.Branch),
		}, nil
	}
	removal, err := InspectWorktreeRemoval(ctx, w.Directory)
	if err != nil {
		return w.unconfirmed(true), &checkoutStepError{step: "check the working copy before removing it", cause: err}
	}
	if removal.Loss != WorktreeLosesNothing {
		return w.keptFor(removal.Loss), nil
	}
	// Without --force, Git checks the copy again just before it deletes
	// it and refuses uncommitted or untracked files; the setting makes it
	// see untracked files whatever the repository's own setting says.
	// Neither check is one step with the deletion, so a file written
	// after Git's check is deleted, and so is an ignored file or an edit
	// to an unchecked file written after Highbay's.
	if _, err := runMergeGit(ctx, w.Repo, os.DevNull, "", "-c", "status.showUntrackedFiles=all",
		"worktree", "remove", "--", w.Directory); err != nil {
		_, statErr := os.Lstat(w.Directory)
		return w.unconfirmed(statErr == nil), &checkoutStepError{step: "remove the working copy", cause: err}
	}
	if tip == "" {
		return mergedCheckout{outcome: "removed"}, nil
	}
	// Deleting a branch that a working tree has checked out would leave that
	// working tree on a branch with no commits, and deleting one a rebase or
	// bisect started from leaves that operation unable to finish. The
	// working trees are read before the deletion, so a checkout, rebase or
	// bisect started in between is not covered.
	kept, used, err := w.branchUser(ctx)
	if err != nil {
		return w.unconfirmed(false), &checkoutStepError{step: "check which working copies use the private branch", cause: err}
	}
	if used {
		return kept, nil
	}
	if err := w.deleteBranch(ctx, tip); err != nil {
		return w.unconfirmed(false), &checkoutStepError{step: "delete the private branch", cause: err}
	}
	return mergedCheckout{outcome: "removed"}, nil
}

// keptFor names why removal would lose what InspectWorktreeRemoval found.
// The check stops at the first finding, so the notice never implies that
// what it names is the only work there. It never names a file either: the
// owner opens the working copy to see them.
func (w isolatedWorktree) keptFor(loss WorktreeLoss) mergedCheckout {
	switch loss {
	case WorktreeIgnoredFiles:
		return w.kept("kept_ignored_files", "removing the copy would delete files Git ignores in it")
	case WorktreeChanged:
		return w.kept("kept_changed_files", "the copy has uncommitted or untracked files")
	case WorktreeLocked:
		return w.kept("kept_locked", "Git has locked the copy")
	case WorktreeUncheckedFiles:
		return w.kept("kept_unchecked_files", "it could not check every tracked file in the copy for changes")
	default:
		// A detached commit cannot occur after inspect found the branch
		// checked out, so another process changed the copy in between.
		return w.unconfirmed(true)
	}
}

// kept reports the present working copy and its branch as kept for reason,
// a clause that completes "because". It asks the owner to check both for
// work to keep before removing them, and puts the folder on its own line.
func (w isolatedWorktree) kept(outcome, reason string) mergedCheckout {
	return mergedCheckout{
		outcome: outcome,
		notice: fmt.Sprintf("Highbay kept this working copy and branch %s because %s. "+
			"Check both for work you want to keep before you remove them.\n%s", w.Branch, reason, w.Directory),
	}
}

// unconfirmed reports what a failed check or Git command left: the working
// copy and its branch when present is true, otherwise only the branch, which
// Highbay did not delete.
func (w isolatedWorktree) unconfirmed(present bool) mergedCheckout {
	if present {
		return w.kept("kept_unconfirmed", "it could not confirm that removing them would lose nothing")
	}
	return mergedCheckout{
		outcome: "kept_unconfirmed",
		notice: fmt.Sprintf("Highbay did not delete branch %s because it could not confirm that deleting it "+
			"would lose nothing. Check it for work you want to keep before you delete it.", w.Branch),
	}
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

// branchUser returns what the cleanup keeps when a working tree Git lists
// uses the private branch or may still need it, and used false when every
// listed working tree has another branch, is a bare repository, or has a
// detached HEAD Git describes in an ordinary form (see ordinaryDetachedHead).
//
// Git lists a working tree in the middle of a rebase or bisect with a
// detached HEAD, yet its git branch -d refuses the branch that operation
// started from. A copy forced onto the branch with git worktree add --force
// can start one without naming the branch, so the listing alone cannot clear
// a detached working tree. For each one, branchUser asks git branch in that
// working tree how Git describes its HEAD. It keeps the branch when Git
// names a rebase or bisect of it, and also, as unconfirmed, when the working
// tree's folder is gone, belongs to another repository, or Git describes
// anything other than an ordinary detached HEAD: a rebase of another branch
// can be set to move this one when it finishes. A read that fails is err.
// A folder Git still lists after it was deleted counts, as it does for git
// branch -d.
func (w isolatedWorktree) branchUser(ctx context.Context) (mergedCheckout, bool, error) {
	worktrees, err := listWorktrees(ctx, w.Repo)
	if err != nil {
		return mergedCheckout{}, false, err
	}
	ref := "refs/heads/" + w.Branch
	for _, listed := range worktrees {
		if listed.branch == ref {
			return w.keptInUse("a working copy Git lists has it checked out", listed.path), true, nil
		}
	}
	var commonDir string
	for _, listed := range worktrees {
		if !listed.detached {
			continue
		}
		if listed.prunable {
			return w.keptUnconfirmed(listed.path), true, nil
		}
		if commonDir == "" {
			raw, err := runGitRead(ctx, w.Repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
			if err != nil {
				return mergedCheckout{}, false, err
			}
			commonDir = strings.TrimSuffix(string(raw), "\n")
		}
		head, ours, err := detachedHead(ctx, commonDir, listed.path)
		if err != nil {
			return mergedCheckout{}, false, err
		}
		switch {
		case ours && ordinaryDetachedHead(head):
			continue
		case ours && (head == "(no branch, rebasing "+w.Branch+")" ||
			head == "(no branch, bisect started on "+w.Branch+")"):
			use := "a working copy Git lists is in the middle of a rebase or bisect of it"
			return w.keptInUse(use, listed.path), true, nil
		default:
			return w.keptUnconfirmed(listed.path), true, nil
		}
	}
	return mergedCheckout{}, false, nil
}

// keptInUse reports the branch as kept because of use, a clause that
// completes "because", and puts the folder of the working tree that uses it
// on its own line.
func (w isolatedWorktree) keptInUse(use, folder string) mergedCheckout {
	return mergedCheckout{
		outcome: "kept_branch_in_use",
		notice: fmt.Sprintf("Highbay kept branch %s because %s. Check that copy for work you want to keep.\n%s",
			w.Branch, use, folder),
	}
}

// keptUnconfirmed reports the branch as kept because Highbay could not tell
// whether the detached working tree Git lists at folder still needs it.
func (w isolatedWorktree) keptUnconfirmed(folder string) mergedCheckout {
	return mergedCheckout{
		outcome: "kept_branch_unconfirmed",
		notice: fmt.Sprintf("Highbay kept branch %s because a working copy Git lists has no branch checked out, "+
			"and Highbay could not confirm that a rebase or bisect there does not need the branch. "+
			"Check that copy for work you want to keep.\n%s", w.Branch, folder),
	}
}

// detachedHead returns how git branch describes the HEAD of the working tree
// whose top folder Git lists as dir, such as "(HEAD detached at 3f2a9c1)" or
// "(no branch, rebasing highbay/fix-3f2a)", or "" when Git prints no single
// current entry. ours is false when dir is not the top folder of a working
// tree of the repository whose common Git folder is commonDir, as when
// another repository now uses a folder Git still lists. Both reads use
// runGitRead, so the description is Git's untranslated text.
func detachedHead(ctx context.Context, commonDir, dir string) (head string, ours bool, err error) {
	where, err := runGitRead(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel")
	if err != nil {
		return "", false, err
	}
	if string(where) != commonDir+"\n"+dir+"\n" {
		return "", false, nil
	}
	// --points-at HEAD lists, besides the current entry, only the branches
	// at the same commit. --no-sort drops a configured branch.sort, which
	// could run a signature program to sort by signature.
	entries, err := runGitRead(ctx, dir, "branch", "--list", "--points-at", "HEAD", "--no-color",
		"--no-sort", "--sort=refname", "--format=%(HEAD)%(refname)")
	if err != nil {
		return "", true, err
	}
	var current []string
	for entry := range strings.SplitSeq(string(entries), "\n") {
		if described, ok := strings.CutPrefix(entry, "*"); ok {
			current = append(current, described)
		}
	}
	if len(current) != 1 {
		return "", true, nil
	}
	return current[0], true, nil
}

// ordinaryDetachedHead reports whether head is one of the forms git branch
// gives a detached HEAD while no rebase or bisect is in progress: "(no
// branch)", "(HEAD detached at <name>)" or "(HEAD detached from <name>)".
// Any other text, including a form a later Git introduces, is not ordinary.
func ordinaryDetachedHead(head string) bool {
	if head == "(no branch)" {
		return true
	}
	for _, form := range []string{"(HEAD detached at ", "(HEAD detached from "} {
		if name, ok := strings.CutPrefix(head, form); ok && len(name) > 1 && strings.HasSuffix(name, ")") {
			return true
		}
	}
	return false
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

// Error names the failed step and, when Git ran, its exit status or the
// ended deadline, without the cause's paths or Git output.
func (e *checkoutStepError) Error() string {
	var exit *exec.ExitError
	switch {
	case errors.As(e.cause, &exit):
		return fmt.Sprintf("%s: Git exited with status %d", e.step, exit.ExitCode())
	case errors.Is(e.cause, context.DeadlineExceeded):
		return e.step + ": the time limit ended"
	case errors.Is(e.cause, context.Canceled):
		return e.step + ": canceled"
	default:
		return e.step + " failed"
	}
}

// Unwrap returns the underlying failure for errors.Is and errors.As.
func (e *checkoutStepError) Unwrap() error {
	return e.cause
}
