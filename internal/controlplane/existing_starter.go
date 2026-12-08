// This file publishes a starter into an existing documentation-only Git
// repository without replacing its Git directory or tracked documentation.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/repoclass"
	"golang.org/x/sys/unix"
)

// existingStarter records the exact Git change pending starter publication.
type existingStarter struct {
	Branch string `json:"branch"`
	Base   string `json:"base"`
	Commit string `json:"commit"`
	GitIno uint64 `json:"git_ino"`
}

// inspectExistingStarter checks that a committed workspace can receive a
// starter. An unborn or absent repository uses the existing empty-folder path.
func inspectExistingStarter(
	ctx context.Context, dir, targetBase string, workspaceFD int, dev uint64,
) (*existingStarter, error) {
	var git unix.Stat_t
	err := unix.Fstatat(workspaceFD, ".git", &git, unix.AT_SYMLINK_NOFOLLOW)
	if err == nil && git.Mode&unix.S_IFMT != unix.S_IFDIR {
		return nil, genhighbay.MakeConflict(errors.New("initialize the main checkout containing a .git directory"))
	}
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return nil, err
	}
	repo, _, head, err := currentProjectCommit(ctx, dir)
	if err != nil || head == "" {
		return nil, err
	}
	if dir != repo || targetBase != "." {
		return nil, genhighbay.MakeConflict(errors.New("initialize a documentation-only Git repository from its root"))
	}
	insp, err := repoclass.Inspect(ctx, dir)
	if err != nil {
		return nil, err
	}
	if insp.Class != repoclass.ClassNew || !insp.ScanComplete || insp.Git.HeadCommit != head {
		return nil, genhighbay.MakeConflict(errors.New("init_project requires a new folder or a Git repository containing only documentation"))
	}
	files, err := runGitRead(ctx, repo, "ls-tree", "-r", "-z", "--name-only", head)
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
	if insp.Git.Dirty {
		return nil, genhighbay.MakeConflict(errors.New("commit the working tree changes before initializing the existing Git repository"))
	}
	if err := checkMergeWorktree(ctx, repo); err != nil {
		return nil, genhighbay.MakeConflict(err)
	}
	branch, err := existingStarterBranch(ctx, repo)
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

// prepareExistingStarter makes a commit parented by the original branch tip.
// The private index starts with the original tree and accepts only new files.
func prepareExistingStarter(
	ctx context.Context, repo, stage, source string, prior existingStarter,
) (*existingStarter, error) {
	// Import only objects from the private starter. Do not advance any live
	// branch or write FETCH_HEAD before the publication record exists.
	if _, err := runMergeGit(ctx, repo, "/dev/null", "", "fetch", "--quiet", "--no-tags",
		"--no-write-fetch-head", "--no-auto-maintenance", "--no-recurse-submodules", "--", stage, source); err != nil {
		return nil, err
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
		prior.Base, commit)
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
		return "", fmt.Errorf("restart Highbay to recover pending starter publication: %w", err)
	}
	return pending.Commit, nil
}

// finishExistingStarter completes publication if the same clean branch still
// points at the recorded parent. Recovery can also finalize an already
// fast-forwarded branch without applying the starter again.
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
	if err := checkMergeWorktree(ctx, repo); err != nil {
		return genhighbay.MakeConflict(err)
	}
	dirty, err := runGitRead(ctx, repo, "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return err
	}
	if len(dirty) != 0 {
		return genhighbay.MakeConflict(errors.New("the working tree changed while Highbay prepared the starter; preserve those files before continuing"))
	}
	if head == pending.Base {
		if err := checkMergeAttributes(ctx, repo, filepath.Join(repo, ".git"), filepath.Join(repo, ".git", "info", "attributes"),
			[]string{pending.Base, pending.Commit}); err != nil {
			return err
		}
		if _, err := runMergeGit(ctx, repo, "/dev/null", strings.TrimPrefix(branch, "refs/heads/"),
			"merge", "--ff-only", "--no-overwrite-ignore", "--no-edit", pending.Commit); err != nil {
			return err
		}
		after, err := existingStarterBranch(ctx, repo)
		if err != nil || after != branch {
			return errors.Join(errors.New("the branch changed during starter publication"), err)
		}
		_, _, tip, err := currentProjectCommit(ctx, repo)
		if err != nil || tip != pending.Commit {
			return errors.Join(errors.New("the branch did not reach the starter commit"), err)
		}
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
