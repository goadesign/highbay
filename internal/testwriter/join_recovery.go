// This file determines whether an earlier worker checkout can finish a join.
package testwriter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// stoppedCheckout records what Git can prove about a switch that may have
// stopped before moving HEAD. The checkout itself has not been changed.
type stoppedCheckout struct {
	installed  bool
	incomplete bool
	stagedOnly []string
}

// skipsLeftovers reports when the handoff must leave the earlier branch
// alone. Git can finish an installed checkout, while other cases need the
// owner to reconcile the index or working files first.
func (state stoppedCheckout) skipsLeftovers() bool {
	return state.installed || state.incomplete || len(state.stagedOnly) > 0
}

// inspectBuilderCheckout checks for an interrupted handoff and then for any
// staged version the ordinary Builder leftover commit would replace. The
// owner review and the Builder's first assignment read use the same check.
func (w WorkingCopy) inspectBuilderCheckout(
	ctx context.Context, head, destination string,
) (stoppedCheckout, error) {
	state, err := w.inspectStoppedCheckout(ctx, head, destination)
	if err != nil || state.skipsLeftovers() {
		return state, err
	}
	state.stagedOnly, err = w.inspectOrdinaryStaging(ctx, head)
	return state, err
}

// inspectStoppedCheckout compares the working files with the earlier and
// assigned commits. A complete index and file set can finish via git switch.
// A partial match, including one ambiguous empty file, needs owner recovery.
func (w WorkingCopy) inspectStoppedCheckout(
	ctx context.Context, head, destination string,
) (result stoppedCheckout, err error) {
	if head == destination {
		return result, nil
	}
	folder, err := os.MkdirTemp(w.gitDir, "highbay-join-probe-*")
	if err != nil {
		return result, fmt.Errorf("prepare to compare the working copy with its branches: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(folder)) }()
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(folder, "index")}
	fromHead, err := w.worktreePathsAgainst(ctx, env, head)
	if err != nil || len(fromHead) == 0 {
		return result, err
	}
	fromDestination, err := w.worktreePathsAgainst(ctx, env, destination)
	if err != nil {
		return result, err
	}
	if len(fromDestination) != 0 {
		partial, err := w.hasPartialCheckoutEvidence(ctx, head, destination, fromHead, fromDestination)
		if err != nil || !partial {
			return result, err
		}
	}
	result.stagedOnly, err = stagedOnlyPaths(ctx, w, head, destination)
	if err != nil {
		return result, err
	}
	if len(result.stagedOnly) != 0 {
		return result, nil
	}
	if len(fromDestination) == 0 {
		_, err := w.git(ctx, w.dir, nil, "diff-index", "--cached", "--quiet",
			"--no-ext-diff", "--ignore-submodules=none", destination, "--")
		if err == nil {
			result.installed = true
			return result, nil
		}
		if exitCode(err) != 1 {
			return result, fmt.Errorf("compare the working copy's index with the assigned commit: %w", err)
		}
	}
	result.incomplete = true
	return result, nil
}

// inspectOrdinaryStaging compares the real index with the same tree an
// Builder leftover commit would install. Put new objects in a private
// directory so the observation leaves no working content in the project's
// object store. No checkout, reference or real index is changed.
func (w WorkingCopy) inspectOrdinaryStaging(ctx context.Context, head string) (_ []string, err error) {
	fromHead, err := indexChanges(ctx, w, head)
	if err != nil || len(fromHead) == 0 {
		return nil, err
	}
	folder, err := os.MkdirTemp(w.gitDir, "highbay-join-probe-*")
	if err != nil {
		return nil, fmt.Errorf("prepare to inspect the Builder's staged work: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(folder)) }()
	objects, err := w.git(ctx, w.dir, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return nil, err
	}
	probeObjects := filepath.Join(folder, "objects")
	info := filepath.Join(probeObjects, "info")
	if err := os.MkdirAll(info, 0o700); err != nil {
		return nil, err
	}
	// A relative alternate avoids interpreting characters in the project
	// path as syntax in Git's line-based alternates file.
	if err := os.Symlink(objects, filepath.Join(folder, "project-objects")); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(info, "alternates"), []byte("../project-objects\n"), 0o600); err != nil {
		return nil, err
	}
	objectEnv := "GIT_OBJECT_DIRECTORY=" + probeObjects
	tree, err := w.stageSnapshotTree(ctx, head, []string{objectEnv, "GIT_INDEX_FILE=" + filepath.Join(folder, "index")})
	if err != nil {
		return nil, err
	}
	return stagedOnlyPaths(ctx, w, head, tree, objectEnv)
}

// worktreePathsAgainst reads working-tree status against a private index
// loaded from commit. Staged changes relative to the actual HEAD do not
// describe the files on disk. Git never stages their bytes into the probe.
func (w WorkingCopy) worktreePathsAgainst(ctx context.Context, env []string, commit string) (map[string]struct{}, error) {
	if _, err := w.git(ctx, w.dir, env, "read-tree", commit); err != nil {
		return nil, fmt.Errorf("prepare the index for a working copy comparison: %w", err)
	}
	changes, err := w.changedPaths(ctx, env)
	if err != nil {
		return nil, err
	}
	paths := make(map[string]struct{})
	for _, change := range changes {
		if change.Worktree != ' ' {
			paths[change.Path] = struct{}{}
		}
	}
	return paths, nil
}

// hasPartialCheckoutEvidence reports whether any changed incoming path could
// have been written or left empty by a switch that stopped during checkout.
// Other earlier edits can coexist with those paths and tell us nothing about
// how the incoming bytes or empty file got there.
func (w WorkingCopy) hasPartialCheckoutEvidence(
	ctx context.Context, head, destination string, fromHead, fromDestination map[string]struct{},
) (bool, error) {
	targets, err := w.rawDiffTargets(ctx, "diff-tree", "-r", "-z", "--no-commit-id", "--no-renames",
		"--ignore-submodules=none", head, destination)
	if err != nil {
		return false, err
	}
	for path := range fromHead {
		mode, incoming := targets[path]
		if !incoming {
			continue
		}
		if _, changed := fromDestination[path]; !changed {
			return true, nil
		}
		if !strings.HasPrefix(mode, "100") {
			continue
		}
		allParents, _, err := realParentDirs(w.dir, path)
		if err != nil {
			return false, err
		}
		if !allParents {
			continue
		}
		info, err := os.Lstat(filepath.Join(w.dir, filepath.FromSlash(path)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if info.Mode().IsRegular() && info.Size() == 0 {
			return true, nil
		}
	}
	return false, nil
}

// rawDiffTargets maps each path a raw -z comparison by args lists, from
// diff-tree -r or diff-index --raw, to its mode on the destination side.
// The listing prints a header with both modes, both object IDs and the
// status, then the path; it grows with the change, so it is read as git
// prints it. A header without its path, or without those fields, is an
// error.
func (w WorkingCopy) rawDiffTargets(ctx context.Context, args ...string) (map[string]string, error) {
	targets := make(map[string]string)
	var mode string
	var header bool
	err := w.gitEntries(ctx, w.dir, nil, func(entry string) error {
		if header {
			targets[entry], header = mode, false
			return nil
		}
		parts := strings.Fields(strings.TrimPrefix(entry, ":"))
		if len(parts) < 5 {
			return fmt.Errorf("parse git's raw comparison header %q", entry)
		}
		mode, header = parts[1], true
		return nil
	}, args...)
	if err == nil && header {
		err = errors.New("git's raw comparison ended after a header without its path")
	}
	return targets, err
}
