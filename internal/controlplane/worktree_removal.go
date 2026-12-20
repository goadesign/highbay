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
	// asking, and it cannot know whether another ref keeps a detached commit.
	WorktreeRemoval struct {
		// Main is the repository's main working tree, where git worktree
		// remove runs.
		Main string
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
)

// ErrWorktreeUnlisted reports a folder that is not a linked working tree its
// repository lists, such as one without a .git file or a copy of a checkout.
var ErrWorktreeUnlisted = errors.New("the folder is not a linked working tree its repository lists")

// InspectWorktreeRemoval reads, without changing anything, what removing the
// linked working tree whose top folder is dir would lose. dir is a physical
// path. Project reset refuses a working tree that would lose anything, and the
// cleanup after an approved merge keeps it; both remove it only after this
// reports WorktreeLosesNothing. Each Git query runs with the read settings of
// runGitRead, and the status query reports submodule changes even when the
// project's Git settings hide them. It returns ErrWorktreeUnlisted for a
// folder its repository does not list, and the error of a Git query that
// failed, including a listing longer than a Git read allows.
func InspectWorktreeRemoval(ctx context.Context, dir string) (WorktreeRemoval, error) {
	listing, err := runGitRead(ctx, dir, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return WorktreeRemoval{}, err
	}
	var main string
	registered, locked := false, false
	for i, record := range strings.Split(strings.TrimRight(string(listing), "\x00"), "\x00\x00") {
		fields := strings.Split(record, "\x00")
		path, ok := strings.CutPrefix(fields[0], "worktree ")
		if !ok {
			continue
		}
		if i == 0 {
			main = path
			continue
		}
		if filepath.Clean(path) == dir {
			registered = true
			locked = slices.ContainsFunc(fields, func(field string) bool { return strings.HasPrefix(field, "locked") })
		}
	}
	if !registered || main == "" {
		return WorktreeRemoval{}, ErrWorktreeUnlisted
	}
	if locked {
		return WorktreeRemoval{Main: main, Loss: WorktreeLocked}, nil
	}
	changes, err := readWorktreeStatus(ctx, dir)
	if err != nil {
		return WorktreeRemoval{}, err
	}
	if len(changes) != 0 {
		return WorktreeRemoval{Main: main, Loss: WorktreeChanged}, nil
	}
	ignored, err := runGitRead(ctx, dir, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return WorktreeRemoval{}, err
	}
	if first, _, _ := strings.Cut(string(ignored), "\x00"); first != "" {
		return WorktreeRemoval{Main: main, Loss: WorktreeIgnoredFiles, Example: first}, nil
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
			return WorktreeRemoval{Main: main, Loss: WorktreeUnkeptCommit, Example: commit[:min(len(commit), 12)]}, nil
		}
	}
	return WorktreeRemoval{Main: main, Loss: WorktreeLosesNothing}, nil
}
