// This file publishes a starter into an existing Git repository with no
// commits or only committed documentation, preserving its Git directory.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/repoclass"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/sys/unix"
)

// existingStarter records the exact Git change pending starter publication.
type existingStarter struct {
	Branch string `json:"branch"`
	// Base is empty before the selected branch has its first commit.
	Base   string `json:"base"`
	Commit string `json:"commit"`
	GitIno uint64 `json:"git_ino"`
}

const (
	// runStarterAgain applies before a pending setup is saved.
	runStarterAgain = "Run init_project again when ready."
	// restartPendingStarter applies once startup owns the saved setup.
	restartPendingStarter = "Restart Highbay to finish the pending setup only if the branch and its commit stay unchanged."
	// starterCleanDocumentation is shared by Discover and initialization.
	starterCleanDocumentation = "Make the working tree clean before initializing this Git repository. " +
		"Preserve other changes outside the repository and commit only documentation changes."
	// starterClearChanges lets the person recover without moving the branch.
	starterClearChanges = "Save your changes outside the repository. Resolve any Git operation in progress before clearing " +
		"the changes from the index and working tree without making a commit."
)

// inspectExistingStarter checks that a root Git repository can receive a
// starter. A folder with no Git directory uses the empty-folder path.
func inspectExistingStarter(
	ctx context.Context, dir, targetBase string, workspaceFD int, dev uint64,
) (*existingStarter, error) {
	var git unix.Stat_t
	err := unix.Fstatat(workspaceFD, ".git", &git, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if git.Mode&unix.S_IFMT != unix.S_IFDIR {
		return nil, genhighbay.MakeConflict(errors.New("initialize the main checkout containing a .git directory"))
	}
	if targetBase != "." {
		return nil, genhighbay.MakeConflict(errors.New("initialize the Git repository from its root"))
	}
	insp, err := repoclass.Inspect(ctx, dir)
	if err != nil {
		return nil, err
	}
	if insp.GitRoot != dir {
		return nil, genhighbay.MakeConflict(errors.New("initialize the Git repository from its root"))
	}
	_, _, head, err := currentProjectCommit(ctx, dir)
	if err != nil {
		return nil, err
	}
	if insp.Class != repoclass.ClassNew || !insp.ScanComplete || insp.Git.HeadCommit != head {
		return nil, genhighbay.MakeConflict(errors.New("init_project requires a new folder or a Git repository containing only documentation"))
	}
	if insp.UnbornRoot() {
		if finding, found := insp.FindingByCode(repoclass.FindingUncommittedChanges); found {
			return nil, genhighbay.MakeConflict(errors.New(finding.Detail))
		}
	} else {
		files, err := runGitRead(ctx, dir, "ls-tree", "-r", "-z", "--name-only", head)
		if err != nil {
			return nil, err
		}
		for name := range strings.SplitSeq(strings.TrimSuffix(string(files), "\x00"), "\x00") {
			if name != "" && !starterDocumentation(name) {
				return nil, genhighbay.MakeConflict(fmt.Errorf(
					"the repository includes %q; init_project requires a repository containing only documentation", name,
				))
			}
		}
	}
	gitDir := filepath.Join(dir, ".git")
	if err := checkCurrentGitAttributes(ctx, dir, gitDir, filepath.Join(gitDir, "info", "attributes")); err != nil {
		return nil, starterAttributeConflict(err, "Starter setup stopped before updating the branch.", runStarterAgain)
	}
	if insp.Git.Dirty {
		return nil, genhighbay.MakeConflict(errors.New(starterCleanDocumentation))
	}
	if err := checkMergeWorktree(ctx, dir); err != nil {
		return nil, starterWorktreeConflict(err, runStarterAgain)
	}
	branch, err := existingStarterBranch(ctx, dir)
	if err != nil {
		return nil, err
	}
	gitIno, err := starterGitInode(workspaceFD, dev)
	if err != nil {
		return nil, err
	}
	return &existingStarter{Branch: branch, Base: head, GitIno: gitIno}, nil
}

// checkWorkspaceUninitialized rejects an existing project or a collision
// with the selected destination before preparing the starter.
func checkWorkspaceUninitialized(ctx context.Context, workspaceFD int, workspaceDir, targetBase string) error {
	if targetBase == "." {
		if err := checkInPlaceWorkspaceNames(workspaceFD, workspaceDir, nil, false); err != nil {
			return err
		}
	} else {
		for _, marker := range projectMarkerNames {
			var st unix.Stat_t
			if err := unix.Fstatat(workspaceFD, marker, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil {
				return genhighbay.MakeConflict(fmt.Errorf(
					"workspace %s already contains %q; init_project requires an uninitialized workspace",
					workspaceDir,
					marker,
				))
			} else if !errors.Is(err, unix.ENOENT) {
				return fmt.Errorf("check workspace %s for %q: %w", workspaceDir, marker, err)
			}
		}
		var st unix.Stat_t
		if err := unix.Fstatat(workspaceFD, targetBase, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil {
			return genhighbay.MakeConflict(fmt.Errorf(
				"target directory %q already exists in workspace %s",
				targetBase,
				workspaceDir,
			))
		} else if !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("check target directory %q in %s: %w", targetBase, workspaceDir, err)
		}
	}
	if hasCommittedGitHEAD(ctx, workspaceDir) {
		return genhighbay.MakeConflict(fmt.Errorf(
			"workspace %s is already inside a Git repository with a committed HEAD",
			workspaceDir,
		))
	}
	return nil
}

// hasCommittedGitHEAD reports whether the folder is already inside a
// repository with a verifiable committed HEAD.
func hasCommittedGitHEAD(ctx context.Context, dir string) bool {
	gitCtx, cancel := context.WithTimeout(ctx, workspaceGitTimeout)
	defer cancel()
	return gitread.Command(gitCtx, dir, "rev-parse", "--verify", "HEAD^{commit}").Run() == nil
}

// starterDocumentation admits prose and documentation assets without assuming
// that an unknown top-level source file is part of the starter's safe scope.
func starterDocumentation(name string) bool {
	base := strings.ToLower(path.Base(name))
	switch base {
	case "readme", "license", "licence", "copying", "notice", "authors", ".gitignore":
		return true
	}
	switch path.Ext(base) {
	case ".md", ".markdown", ".rst", ".adoc", ".txt":
		return true
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".svg", ".pdf":
		return strings.HasPrefix(name, "docs/")
	default:
		return false
	}
}

// prepareExistingStarter imports the starter's root commit. For a branch with
// history it adds the starter to the original tree through a private index.
func prepareExistingStarter(
	ctx context.Context, repo, stage, source string, prior existingStarter,
) (*existingStarter, error) {
	// Import only objects from the private starter. Do not advance any live
	// branch or write FETCH_HEAD before the publication record exists.
	if _, err := runMergeGit(ctx, repo, "/dev/null", "", "fetch", "--quiet", "--no-tags",
		"--no-write-fetch-head", "--no-auto-maintenance", "--no-recurse-submodules", "--", stage, source); err != nil {
		return nil, err
	}
	if prior.Base == "" {
		prior.Commit = source
		return &prior, nil
	}
	oldFiles, err := runGitRead(ctx, repo, "ls-tree", "-r", "-z", "--name-only", prior.Base)
	if err != nil {
		return nil, err
	}
	tracked := map[string]bool{}
	for name := range strings.SplitSeq(strings.TrimSuffix(string(oldFiles), "\x00"), "\x00") {
		tracked[name] = true
	}
	starter, err := runGitRead(ctx, repo, "ls-tree", "-r", "-z", source)
	if err != nil {
		return nil, err
	}
	var added strings.Builder
	for entry := range strings.SplitSeq(strings.TrimSuffix(string(starter), "\x00"), "\x00") {
		_, name, ok := strings.Cut(entry, "\t")
		if !ok {
			return nil, errors.New("Git did not return a valid starter tree")
		}
		if tracked[name] {
			if name == ".gitignore" || name == "README.md" {
				continue
			}
			return nil, genhighbay.MakeConflict(fmt.Errorf("the starter would replace the tracked file %q", name))
		}
		added.WriteString(entry)
		added.WriteByte(0)
	}
	index := filepath.Join(stage, ".git", "highbay-starter-index")
	if _, err := runGitWithIndex(ctx, repo, index, nil, "read-tree", prior.Base); err != nil {
		return nil, err
	}
	if _, err := runGitWithIndex(ctx, repo, index, []byte(added.String()), "update-index", "-z", "--index-info"); err != nil {
		return nil, err
	}
	tree, err := runGitWithIndex(ctx, repo, index, nil, "write-tree")
	if err != nil {
		return nil, err
	}
	commit, err := runGitWithIndex(ctx, repo, index, nil, "commit-tree", "--no-gpg-sign", tree, "-p", prior.Base,
		"-m", "Initialize the Highbay starter")
	if err != nil {
		return nil, err
	}
	before, err := runGitRead(ctx, repo, "diff-tree", "-r", "--no-renames", "--name-only", "--diff-filter=DMRTUXB",
		"--ignore-submodules=none", prior.Base, commit)
	if err != nil {
		return nil, err
	}
	if len(before) != 0 {
		return nil, errors.New("the starter commit changed an existing tracked path")
	}
	prior.Commit = commit
	return &prior, nil
}

// publishExistingStarter makes the checked candidate durable before touching
// the existing branch. It consumes the verified staging directory.
func (c *ControlPlane) publishExistingStarter(
	ctx context.Context, workspaceFD, stageParentFD, stageFD int,
	stageParentDir, stageName string, stageDev, stageIno uint64,
	volID, token, source string, existing existingStarter,
) (string, error) {
	root := c.initialWorkspaceRoot
	stage := filepath.Join(stageParentDir, stageName)
	pending, prepareErr := prepareExistingStarter(ctx, root, stage, source, existing)
	cleanErr := removeOwnedStagingDir(stageParentFD, stageFD, stageParentDir, stageName, stageDev, stageIno)
	if isConflictError(prepareErr) && cleanErr == nil {
		return "", prepareErr
	}
	if err := errors.Join(prepareErr, cleanErr); err != nil {
		return "", err
	}
	current, err := inspectExistingStarter(ctx, root, ".", workspaceFD, c.initialWorkspaceDev)
	if err != nil {
		return "", err
	}
	if current == nil || *current != existing {
		return "", genhighbay.MakeConflict(errors.New("the Git branch changed while preparing the starter"))
	}
	commits := []string{pending.Commit}
	if pending.Base == "" {
		if err := checkUnbornStarterCheckout(ctx, root, pending.Commit, runStarterAgain); err != nil {
			return "", err
		}
	} else {
		commits = append(commits, pending.Base)
	}
	if err := checkCommitAttributes(ctx, root, commits); err != nil {
		return "", starterAttributeConflict(
			err,
			"Starter setup stopped before updating the branch.",
			runStarterAgain,
		)
	}
	wal := workspaceFile{
		Dir: ".", VolumeID: volID, Token: token, InPlace: true,
		WSDev: c.initialWorkspaceDev, WSIno: c.initialWorkspaceIno, ExistingStarter: pending,
	}
	if err := c.writeWorkspaceRecord(wal); err != nil {
		return "", fmt.Errorf("save pending starter publication: %w", err)
	}
	if c.initStepHook != nil {
		c.initStepHook("after_wal")
	}
	publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), layoutReadTimeout)
	defer cancel()
	if err := c.finishExistingStarter(publish, wal, workspaceFD); err != nil {
		if isConflictError(err) {
			return "", err
		}
		return "", fmt.Errorf("restart Highbay to recover pending starter publication: %w", err)
	}
	return pending.Commit, nil
}

// finishExistingStarter publishes the starter on the recorded branch or
// recovers a previous attempt. It finalizes the workspace only after both the
// Git ref and the files are in place.
func (c *ControlPlane) finishExistingStarter(
	ctx context.Context, wf workspaceFile, workspaceFD int,
) error {
	pending := wf.ExistingStarter
	repo := c.initialWorkspaceRoot
	dev := c.initialWorkspaceDev
	gitIno, err := starterGitInode(workspaceFD, dev)
	if err != nil || gitIno != pending.GitIno {
		return errors.Join(errors.New("the Git directory was replaced during starter publication"), err)
	}
	branch, err := existingStarterBranch(ctx, repo)
	if err != nil {
		return err
	}
	_, _, head, err := currentProjectCommit(ctx, repo)
	if err != nil {
		return err
	}
	if branch != pending.Branch || (head != pending.Base && head != pending.Commit) {
		return genhighbay.MakeConflict(fmt.Errorf(
			"the Git branch changed while Highbay prepared the starter; keep the branch changes and move the pending project state from %s before restarting Highbay",
			c.cards.dir,
		))
	}
	if pending.Base == "" {
		err = c.finishUnbornStarter(ctx, repo, head, *pending)
	} else {
		err = finishCommittedStarter(ctx, repo, head, *pending)
	}
	if err != nil {
		return err
	}
	if c.initStepHook != nil {
		c.initStepHook("after_existing_fast_forward")
	}
	present, err := workspaceGitIDPresent(workspaceFD, dev, wf.Token)
	if err != nil {
		return err
	}
	if !present {
		if err := writeWorkspaceGitID(workspaceFD, dev, wf.Token); err != nil {
			return err
		}
	}
	wf.ExistingStarter = nil
	return c.writeWorkspaceRecord(wf)
}

// finishCommittedStarter fast-forwards a clean branch with committed
// documentation, or checks that an earlier fast-forward finished.
func finishCommittedStarter(ctx context.Context, repo, head string, pending existingStarter) error {
	if err := checkMergeWorktree(ctx, repo); err != nil {
		return starterWorktreeConflict(err, restartPendingStarter)
	}
	dirty, err := readWorktreeStatus(ctx, repo)
	if err != nil {
		return err
	}
	if head == pending.Base {
		gitDir := filepath.Join(repo, ".git")
		if err := checkMergeAttributes(ctx, repo, gitDir, filepath.Join(gitDir, "info", "attributes"),
			[]string{pending.Base, pending.Commit}); err != nil {
			return starterAttributeConflict(
				err,
				"Pending starter setup stopped before updating the branch.",
				restartPendingStarter,
			)
		}
	}
	if len(dirty) != 0 {
		return genhighbay.MakeConflict(fmt.Errorf(
			"The working tree changed during starter setup. %s %s", starterClearChanges, restartPendingStarter,
		))
	}
	if head == pending.Base {
		if _, err := runMergeGit(ctx, repo, "/dev/null", strings.TrimPrefix(pending.Branch, "refs/heads/"),
			"merge", "--ff-only", "--no-overwrite-ignore", "--no-edit", pending.Commit); err != nil {
			return err
		}
		return checkStarterTip(ctx, repo, pending)
	}
	return nil
}

// finishUnbornStarter creates only the recorded branch, then fills missing
// starter files. After a restart the ref or index may already be in place.
func (c *ControlPlane) finishUnbornStarter(
	ctx context.Context, repo, head string, pending existingStarter,
) error {
	root, _, err := resolveStarterRepo(ctx, repo)
	if err != nil {
		return err
	}
	if root != repo {
		return genhighbay.MakeConflict(errors.New("the Git working tree changed during starter publication"))
	}
	gitDir := filepath.Join(repo, ".git")
	if head == "" {
		if err := checkMergeAttributes(ctx, repo, gitDir, filepath.Join(gitDir, "info", "attributes"),
			[]string{pending.Commit}); err != nil {
			return starterAttributeConflict(
				err,
				"Pending starter setup stopped before updating the branch.",
				restartPendingStarter,
			)
		}
		if err := checkUnbornStarterCheckout(ctx, repo, pending.Commit, restartPendingStarter); err != nil {
			return err
		}
		if c.initStepHook != nil {
			c.initStepHook("before_unborn_ref")
		}
		if _, err := runMergeGit(ctx, repo, "/dev/null", "", "update-ref", "--no-deref",
			pending.Branch, pending.Commit, ""); err != nil {
			current, readErr := runGitRead(ctx, repo, "rev-parse", "--verify", pending.Branch+"^{commit}")
			if readErr != nil {
				return errors.Join(err, readErr)
			}
			if strings.TrimSpace(string(current)) != pending.Commit {
				return genhighbay.MakeConflict(errors.New(
					"the Git branch changed while publishing the starter. Your commit is preserved. Inspect the branch before restarting Highbay.",
				))
			}
			return err
		}
		if c.initStepHook != nil {
			c.initStepHook("after_unborn_ref")
		}
	}
	if err := checkStarterTip(ctx, repo, pending); err != nil {
		return err
	}
	if err := checkMergeAttributes(ctx, repo, gitDir, filepath.Join(gitDir, "info", "attributes"),
		[]string{pending.Commit}); err != nil {
		return starterAttributeConflict(
			err,
			"Pending starter checkout stopped after updating the branch.",
			restartPendingStarter,
		)
	}
	// Seed only an empty index. The two-tree merge preserves entries that an
	// external Git command adds concurrently, and the check below rejects them.
	index, err := runGitRead(ctx, repo, "ls-files", "--cached", "-z")
	if err != nil {
		return err
	}
	if len(index) == 0 {
		empty, err := emptyGitTree(ctx, repo)
		if err != nil {
			return err
		}
		if _, err := runMergeGit(ctx, repo, "/dev/null", "", "read-tree", "-m", "--no-sparse-checkout",
			empty, pending.Commit); err != nil {
			return err
		}
	}
	changes, err := runGitRead(ctx, repo, "diff-index", "--cached", "--name-only", "-z",
		"--ignore-submodules=none", pending.Commit)
	if err != nil {
		return err
	}
	if len(changes) != 0 {
		return genhighbay.MakeConflict(fmt.Errorf(
			"the staged files changed during starter publication. %s %s", starterClearChanges, restartPendingStarter,
		))
	}
	if c.initStepHook != nil {
		c.initStepHook("after_unborn_index")
	}
	// Checkout only the missing entries. Git refuses to overwrite a file
	// created after this read, and the final status check catches other edits.
	missing, err := runGitRead(ctx, repo, "ls-files", "--deleted", "-z")
	if err != nil {
		return err
	}
	if len(missing) != 0 {
		if _, err := runMergeGitWithInput(ctx, repo, "/dev/null", "", missing,
			"checkout-index", "--stdin", "-z"); err != nil {
			return err
		}
	}
	if err := checkMergeWorktree(ctx, repo); err != nil {
		return starterWorktreeConflict(err, restartPendingStarter)
	}
	return checkStarterTip(ctx, repo, pending)
}

// checkUnbornStarterCheckout refuses staged work and names every existing
// entry the starter would replace before changing the new branch or index.
func checkUnbornStarterCheckout(ctx context.Context, repo, commit, nextStep string) (retErr error) {
	if err := checkMergeWorktree(ctx, repo); err != nil {
		return starterWorktreeConflict(err, nextStep)
	}
	paths, err := runGitRead(ctx, repo, "ls-tree", "-r", "-z", "--name-only", commit)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		return err
	}
	defer func() {
		if err := root.Close(); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	var collisions []string
	for name := range strings.SplitSeq(strings.TrimSuffix(string(paths), "\x00"), "\x00") {
		// Check parents first so a symlink is reported as the existing
		// entry, without inspecting the directory it points to.
		parts := strings.Split(name, "/")
		for i := range parts {
			if err := ctx.Err(); err != nil {
				return err
			}
			prefix := strings.Join(parts[:i+1], "/")
			info, err := root.Lstat(prefix)
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			if err != nil {
				return err
			}
			if i == len(parts)-1 || !info.IsDir() {
				quoted := fmt.Sprintf("%q", prefix)
				if !slices.Contains(collisions, quoted) {
					collisions = append(collisions, quoted)
				}
				break
			}
		}
	}
	if len(collisions) > 0 {
		return genhighbay.MakeConflict(fmt.Errorf(
			"The starter would replace %s. Move or rename the existing paths. %s",
			strings.Join(collisions, ", "), nextStep,
		))
	}
	return nil
}

// checkStarterTip verifies the exact branch and commit that were published.
func checkStarterTip(ctx context.Context, repo string, pending existingStarter) error {
	branch, err := existingStarterBranch(ctx, repo)
	if err != nil || branch != pending.Branch {
		return errors.Join(errors.New("the branch changed during starter publication"), err)
	}
	_, _, tip, err := currentProjectCommit(ctx, repo)
	if err != nil || tip != pending.Commit {
		return errors.Join(errors.New("the branch did not reach the starter commit"), err)
	}
	return nil
}

// existingStarterBranch returns the checked-out local branch, refusing a
// detached worktree because publication must preserve a named branch.
func existingStarterBranch(ctx context.Context, repo string) (string, error) {
	raw, err := runGitRead(ctx, repo, "symbolic-ref", "--quiet", "HEAD")
	branch := strings.TrimSpace(string(raw))
	if err != nil || !strings.HasPrefix(branch, "refs/heads/") {
		return "", genhighbay.MakeConflict(errors.New("check out the local branch before initializing the repository"))
	}
	return branch, nil
}

// starterGitInode identifies the real Git directory inside the held workspace.
func starterGitInode(workspaceFD int, dev uint64) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(workspaceFD, ".git", &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return 0, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || uint64(st.Dev) != dev {
		return 0, genhighbay.MakeConflict(errors.New("initialize the main Git checkout, whose Git directory is stored with the workspace"))
	}
	return st.Ino, nil
}

// starterAttributeConflict turns a merge_conflict refusal from
// checkMergeAttributes into the declared init_project conflict, preserving the
// attribute source from the shared refusal and adding caller-supplied phase
// and next-step wording, while leaving all other errors unchanged.
func starterAttributeConflict(err error, phase, nextStep string) error {
	if refusal := mergeSettingsConflict(err); refusal != nil {
		return genhighbay.MakeConflict(fmt.Errorf("%s %s %s", phase, refusal.Message, nextStep))
	}
	return err
}

// starterWorktreeConflict maps the shared status and Git operation refusals
// to recovery steps that preserve the branch expected by starter setup.
func starterWorktreeConflict(err error, nextStep string) error {
	refusal, ok := requestErrorOwner(err).(*goa.ServiceError)
	if !ok {
		return err
	}
	switch refusal.Name {
	case "dirty_worktree":
		return genhighbay.MakeConflict(fmt.Errorf("The working tree has changes. %s %s", starterClearChanges, nextStep))
	case "working_copy_busy":
		return genhighbay.MakeConflict(fmt.Errorf(
			"A Git operation is in progress. Preserve any work it holds before deciding how to resolve it. %s", nextStep,
		))
	default:
		return err
	}
}
