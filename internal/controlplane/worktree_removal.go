// This file decides whether removing a linked Git working tree without
// --force would lose anything. Project reset and the cleanup after an approved
// repair or Legacy cleanup share it, so both remove a working tree only when
// everything in it is committed and a ref keeps the commit.
package controlplane

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

type (
	// WorktreeRemoval is what InspectWorktreeRemoval found in one linked
	// working tree. git worktree remove without --force refuses uncommitted
	// and untracked files, but it deletes the files Git ignores without
	// asking, it does not see edits to files Git is set not to check, and it
	// cannot know whether another ref keeps a detached commit.
	WorktreeRemoval struct {
		// GitDir is the linked working tree's own Git administration folder
		// (<common-dir>/worktrees/<name>), populated when Loss is
		// WorktreeLosesNothing.
		GitDir string
		// CommonDir is the repository's shared Git administration folder
		// (--git-common-dir), populated when Loss is WorktreeLosesNothing.
		CommonDir string
		// Loss is what removing the working tree would lose.
		Loss WorktreeLoss
		// Example names one instance of Loss for the person who owns the
		// working tree: the first entry Git lists for WorktreeIgnoredFiles,
		// or the short ID of the commit for WorktreeUnkeptCommit. It is empty
		// for other losses. It names a file, so it never goes to telemetry.
		Example string
	}

	// WorktreeLoss is what removing a linked working tree would lose.
	WorktreeLoss int

	// listedWorktree is one working tree in git worktree list --porcelain.
	listedWorktree struct {
		// path is the working tree's top folder as Git records it, which
		// may no longer exist.
		path string
		// branch is the full name of the branch checked out there, such as
		// refs/heads/highbay/fix-3f2a, and "" for a detached HEAD or a bare
		// repository.
		branch string
		// detached reports a working tree whose HEAD names a commit rather
		// than a branch, as during a rebase or bisect.
		detached bool
		// bare reports the repository entry for a Git directory with no main worktree.
		bare bool
		// locked reports a lock the repository holds on the working tree.
		locked bool
		// prunable reports a working tree Git would prune because its
		// folder or Git link is gone.
		prunable bool
	}
)

const (
	// WorktreeLosesNothing means every file is committed and a ref keeps
	// the checked-out commit.
	WorktreeLosesNothing WorktreeLoss = iota + 1
	// WorktreeLocked means the repository holds a lock on the working tree.
	WorktreeLocked
	// WorktreeChanged means the working tree has uncommitted or untracked
	// files, including changes inside a submodule.
	WorktreeChanged
	// WorktreeIgnoredFiles means the working tree holds files Git ignores,
	// such as a build output or a local .env, that removal would delete.
	WorktreeIgnoredFiles
	// WorktreeUnkeptCommit means the working tree's detached commit is kept
	// by no branch or tag.
	WorktreeUnkeptCommit
	// WorktreeUncheckedFiles means Highbay could not check every tracked file
	// for changes: Git is set not to check some of them (assume-unchanged, or
	// skip-worktree, which a sparse checkout sets on the files outside it),
	// or Git listed more tracked files than one read allows. Neither Git's
	// status nor git worktree remove reports an edit to such a file.
	WorktreeUncheckedFiles
)

// ErrWorktreeUnlisted reports a folder that is not a linked working tree its
// repository lists, such as one without a .git file or a copy of a checkout.
var ErrWorktreeUnlisted = errors.New("the folder is not a linked working tree its repository lists")

// errWorktreeInspectionUnconfirmed reports a Git inspection that printed
// diagnostics and did not establish whether the checkout can be removed safely.
var errWorktreeInspectionUnconfirmed = errors.New("Git reported diagnostics while inspecting the working tree")

// InspectWorktreeRemoval reads, without changing anything, what removing the
// linked working tree whose top folder is dir would lose. dir is a physical
// path. Project reset refuses a working tree that would lose anything, and the
// cleanup after an approved merge keeps it; both remove it only after this
// reports WorktreeLosesNothing. Each Git query runs with the read settings of
// runGitRead, and the status query reports submodule changes and untracked
// files even when the project's Git settings hide them. The check is not one
// step with the removal: a file written after it is not covered. It returns
// ErrWorktreeUnlisted for a folder its repository does not list, and the error
// of a Git query that failed, including a worktree, status or ignored-file
// listing longer than a Git read allows. Git diagnostics also stop removal
// because a listing can omit unreadable work even when Git exits successfully.
func InspectWorktreeRemoval(ctx context.Context, dir string) (WorktreeRemoval, error) {
	worktrees, err := listWorktrees(ctx, dir)
	if err != nil {
		return WorktreeRemoval{}, err
	}
	// Git lists the main working tree first.
	at := slices.IndexFunc(worktrees, func(listed listedWorktree) bool { return listed.path == dir })
	if at < 1 {
		return WorktreeRemoval{}, ErrWorktreeUnlisted
	}
	if worktrees[at].locked {
		return WorktreeRemoval{Loss: WorktreeLocked}, nil
	}
	changes, statusDiagnostics, err := runGitReadWithDiagnostics(ctx, dir, nil, worktreeStatusArgs...)
	if err != nil {
		return WorktreeRemoval{}, err
	}
	if len(changes) != 0 {
		return WorktreeRemoval{Loss: WorktreeChanged}, nil
	}
	ignored, ignoredDiagnostics, err := runGitReadWithDiagnostics(ctx, dir, nil,
		"ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return WorktreeRemoval{}, err
	}
	if first, _, _ := strings.Cut(string(ignored), "\x00"); first != "" {
		return WorktreeRemoval{Loss: WorktreeIgnoredFiles, Example: first}, nil
	}
	unchecked, err := hasUncheckedFiles(ctx, dir)
	if err != nil {
		return WorktreeRemoval{}, err
	}
	if unchecked {
		return WorktreeRemoval{Loss: WorktreeUncheckedFiles}, nil
	}
	if statusDiagnostics != "" || ignoredDiagnostics != "" {
		return WorktreeRemoval{}, errWorktreeInspectionUnconfirmed
	}
	if _, err := runGitRead(ctx, dir, "symbolic-ref", "--quiet", "HEAD"); err != nil {
		// A detached HEAD is kept only if some ref contains its commit.
		head, err := runGitRead(ctx, dir, "rev-parse", "--verify", "HEAD")
		if err != nil {
			return WorktreeRemoval{}, err
		}
		commit := strings.TrimSuffix(string(head), "\n")
		kept, err := runGitRead(ctx, dir, "for-each-ref", "--count=1", "--format=%(refname)", "--contains", commit)
		if err != nil {
			return WorktreeRemoval{}, err
		}
		if len(kept) == 0 {
			return WorktreeRemoval{Loss: WorktreeUnkeptCommit, Example: commit[:min(len(commit), 12)]}, nil
		}
	}
	paths, revDiagnostics, err := runGitReadWithDiagnostics(ctx, dir, nil,
		"rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir")
	if err != nil {
		return WorktreeRemoval{}, err
	}
	if revDiagnostics != "" {
		return WorktreeRemoval{}, errWorktreeInspectionUnconfirmed
	}
	// Git prints one path per newline; never split on ordinary whitespace.
	lines := strings.Split(strings.TrimSuffix(string(paths), "\n"), "\n")
	if len(lines) != 3 || filepath.Clean(lines[0]) != dir || !filepath.IsAbs(lines[1]) || !filepath.IsAbs(lines[2]) {
		return WorktreeRemoval{}, errors.New("Git did not return the working tree's absolute directory paths")
	}
	return WorktreeRemoval{
		GitDir: filepath.Clean(lines[1]), CommonDir: filepath.Clean(lines[2]), Loss: WorktreeLosesNothing,
	}, nil
}

// listWorktrees reads the working trees of the repository that contains dir,
// the main working tree first, as git worktree list --porcelain reports them.
// A folder Git still lists after it was deleted is included. It returns the
// error of the Git query, diagnostics that leave the list unconfirmed, or a
// listing that does not start each entry with its folder.
func listWorktrees(ctx context.Context, dir string, gitOptions ...string) ([]listedWorktree, error) {
	args := append(gitOptions, "worktree", "list", "--porcelain", "-z")
	listing, diagnostics, err := runGitReadWithDiagnostics(ctx, dir, nil, args...)
	if err != nil {
		return nil, err
	}
	if diagnostics != "" {
		return nil, errWorktreeInspectionUnconfirmed
	}
	var worktrees []listedWorktree
	for record := range strings.SplitSeq(strings.TrimRight(string(listing), "\x00"), "\x00\x00") {
		fields := strings.Split(record, "\x00")
		path, ok := strings.CutPrefix(fields[0], "worktree ")
		if !ok {
			return nil, errors.New("git worktree list returned an entry without its folder")
		}
		listed := listedWorktree{path: filepath.Clean(path)}
		for _, field := range fields[1:] {
			if branch, ok := strings.CutPrefix(field, "branch "); ok {
				listed.branch = branch
			}
			switch {
			case field == "detached":
				listed.detached = true
			case field == "bare":
				listed.bare = true
			case field == "locked" || strings.HasPrefix(field, "locked "):
				listed.locked = true
			case field == "prunable" || strings.HasPrefix(field, "prunable "):
				listed.prunable = true
			}
		}
		worktrees = append(worktrees, listed)
	}
	return worktrees, nil
}

// hasUncheckedFiles reports whether the working tree at dir has a tracked
// file Git is set not to check for changes, or more tracked files than one Git
// read allows, so neither Git's status nor Highbay can confirm the file holds
// no edit. git ls-files -v tags a file marked assume-unchanged with a
// lowercase letter and one marked skip-worktree with S, or s for both.
func hasUncheckedFiles(ctx context.Context, dir string) (bool, error) {
	entries, diagnostics, err := runGitReadWithDiagnostics(ctx, dir, nil, "ls-files", "-z", "-v")
	if errors.Is(err, errGitReadOutputLimit) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	for entry := range strings.SplitSeq(string(entries), "\x00") {
		if entry != "" && (entry[0] == 'S' || 'a' <= entry[0] && entry[0] <= 'z') {
			return true, nil
		}
	}
	if diagnostics != "" {
		return false, errWorktreeInspectionUnconfirmed
	}
	return false, nil
}
