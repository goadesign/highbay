// This file carries the Tester's uncommitted authored files under eval/ across
// base-generation advances using Git's native two-tree merge (read-tree -m -u),
// which updates only paths changed between oldHead and newTip and never opens,
// resets, or overwrites disjoint Tester-authored files.
package testwriter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// beforeTesterCarryReadTree is an optional test hook run after the final
// pre-write recheck and immediately before git read-tree -m -u.
var beforeTesterCarryReadTree func()

// beforeTesterCarryUpdateRef is an optional test hook run immediately after
// git read-tree -m -u and before git update-ref.
var beforeTesterCarryUpdateRef func()

// isTesterAuthoredPath reports whether local (a project-relative path) belongs
// to the Tester's authored eval/ module rather than Highbay's generated files.
func isTesterAuthoredPath(local string) bool {
	return (local == "eval" || strings.HasPrefix(local, "eval/")) && !isTestOutput(local)
}

// classifyTesterUncommitted splits the working copy's uncommitted paths into
// Tester-authored eval/ paths, whether any Highbay-generated test output is
// dirty, and whether any disallowed path is present (outside eval/, staged
// generated test outputs, non-regular files such as symlinks or nested repos,
// or non-directory parents).
func (w WorkingCopy) classifyTesterUncommitted(
	ctx context.Context, cleanPrefix string,
) (authored []string, hasGenerated, hasDisallowed bool, err error) {
	authored, err = w.ignoredTesterFiles(ctx, cleanPrefix)
	if err != nil {
		return nil, false, false, err
	}
	out, err := w.git(ctx, w.dir, nil, copyStatusArgs...)
	if err != nil {
		return nil, false, false, fmt.Errorf("read the working copy's status: %w", err)
	}
	for _, entry := range strings.Split(out, "\x00") {
		if len(entry) <= 3 {
			continue
		}
		xy := entry[:2]
		p := entry[3:]
		local, inProject := stripRepoPrefix(p, cleanPrefix)
		if !inProject || p != path.Join(cleanPrefix, local) {
			return nil, false, true, nil
		}
		if isTestOutput(local) {
			if xy[0] != ' ' && xy[0] != '?' {
				return nil, false, true, nil
			}
			hasGenerated = true
			continue
		}
		if !isTesterAuthoredPath(local) {
			return nil, false, true, nil
		}
		_, hasNonDir, dirErr := realParentDirs(w.dir, p)
		if dirErr != nil {
			return nil, false, false, dirErr
		}
		if hasNonDir {
			return nil, false, true, nil
		}
		abs := filepath.Join(w.dir, filepath.FromSlash(p))
		if info, statErr := os.Lstat(abs); statErr == nil && !info.Mode().IsRegular() {
			return nil, false, true, nil
		} else if statErr != nil && !os.IsNotExist(statErr) {
			return nil, false, false, statErr
		}
		authored = append(authored, p)
	}
	slices.Sort(authored)
	authored = slices.Compact(authored)
	return authored, hasGenerated, false, nil
}

// changedPathsBetween returns the sorted repository-relative paths whose tree
// entries differ between oldHead and newTip.
func (w WorkingCopy) changedPathsBetween(ctx context.Context, oldHead, newTip string) ([]string, error) {
	out, err := w.git(ctx, w.dir, nil, "diff-tree", "-r", "-z", "--name-only", "--no-renames",
		"--ignore-submodules=none", oldHead, newTip)
	if err != nil {
		return nil, fmt.Errorf("list base paths changed from %s to %s: %w", oldHead, newTip, err)
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

// overlappingPaths returns the sorted subset of authored paths that match or
// collide as ancestor/descendant with any path in changedBase.
func overlappingPaths(authored, changedBase []string) []string {
	var overlap []string
	for _, a := range authored {
		for _, b := range changedBase {
			if a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") {
				overlap = append(overlap, a)
				break
			}
		}
	}
	slices.Sort(overlap)
	return slices.Compact(overlap)
}

// isReadTreeDirtyError reports whether git read-tree -m -u aborted because a
// working-tree or index entry touched by oldHead..newTip changed concurrently.
func isReadTreeDirtyError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "not uptodate") ||
		strings.Contains(msg, "would be overwritten") ||
		strings.Contains(msg, "would be removed") ||
		strings.Contains(msg, "Cannot merge")
}

// restoreTesterForCarry restores generated outputs before either kind of
// Tester base advance. A concurrent Git change requires the Tester to read
// the assignment again. Other failures still report the underlying error.
func (w WorkingCopy) restoreTesterForCarry(ctx context.Context, head string) (bool, CopyFacts, error) {
	err := w.restoreTestsGenerated(ctx, head)
	if err == nil {
		return true, CopyFacts{}, nil
	}
	var staged *stagedOnlyError
	var lock *IndexLockError
	var step string
	switch {
	case errors.Is(err, errHeadMoved):
		step = "The tests branch moved while Highbay was updating the test working copy. Inspect the new commit, then call get_test_writer_assignment again."
	case errors.As(err, &staged):
		step = fmt.Sprintf("Updating the test working copy would discard staged work for %s. Reconcile the staged versions with your files, then call get_test_writer_assignment again.", ShownStagedPaths(staged.paths))
	case errors.As(err, &lock):
		step = indexLockStep(TestsRole, lock.Path)
	default:
		return false, CopyFacts{}, err
	}
	facts, readErr := w.Facts(ctx)
	if readErr != nil {
		return false, CopyFacts{}, errors.Join(err, readErr)
	}
	facts.Step = step
	if staged != nil {
		facts.StagedOnly = staged.paths
	}
	return false, facts, nil
}

// rebaseTesterWithAuthoredWork advances sliceBranch from oldHead to newTip
// while preserving uncommitted Tester-authored files under eval/ in place.
// Because git read-tree -m -u touches only paths changed in oldHead..newTip,
// disjoint authored files (unstaged, staged, or both) are never opened,
// reset, or overwritten, so concurrent Tester saves survive untouched. Any
// authored path overlapping oldHead..newTip is refused untouched as a conflict.
func (w WorkingCopy) rebaseTesterWithAuthoredWork(
	ctx context.Context,
	cleanPrefix, sliceBranch, oldHead, newTip string,
	authored []string,
) (SliceRebaseOutcome, string, CopyFacts, error) {
	changedBase, err := w.changedPathsBetween(ctx, oldHead, newTip)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	if conflicts := overlappingPaths(authored, changedBase); len(conflicts) > 0 {
		_, facts, fErr := w.readFacts(ctx)
		if fErr != nil {
			return 0, "", CopyFacts{}, fErr
		}
		facts.ConflictPaths = conflicts
		return SliceRebaseConflict, "", facts, nil
	}

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyWriteTimeout)
	defer cancel()

	// Re-verify worktree identity, branch head, path classification, and
	// disjointness right before updating generated outputs and base files.
	raw, facts, err := w.readFacts(writeCtx)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	if facts.Detached || raw != sliceBranch || facts.Operation != "none" || facts.IndexLock != "" {
		if facts.IndexLock != "" {
			facts.Step = indexLockStep(TestsRole, facts.IndexLock)
		}
		return SliceRebaseDirty, "", facts, nil
	}
	currentHead, err := w.requireCommit(writeCtx, "refs/heads/"+sliceBranch)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	if currentHead != oldHead {
		return SliceRebaseDirty, "", facts, nil
	}
	currentAuthored, hasGenerated, hasDisallowed, err := w.classifyTesterUncommitted(writeCtx, cleanPrefix)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	if hasDisallowed {
		return SliceRebaseDirty, "", facts, nil
	}
	if conflicts := overlappingPaths(currentAuthored, changedBase); len(conflicts) > 0 {
		facts.ConflictPaths = conflicts
		return SliceRebaseConflict, "", facts, nil
	}
	if err := w.refuseIgnoredAdvance(writeCtx, oldHead, newTip); err != nil {
		return 0, "", CopyFacts{}, err
	}
	if hasGenerated {
		ok, current, err := w.restoreTesterForCarry(writeCtx, oldHead)
		if err != nil {
			return 0, "", CopyFacts{}, err
		}
		if !ok {
			return SliceRebaseDirty, "", current, nil
		}
	}

	if beforeTesterCarryReadTree != nil {
		beforeTesterCarryReadTree()
	}

	// Refresh stat metadata for clean base files; -q succeeds even with dirty
	// Tester-authored files in the working tree.
	if _, err := w.git(writeCtx, w.dir, nil, "update-index", "-q", "--refresh"); err != nil {
		if afterFacts, fErr := w.Facts(writeCtx); fErr == nil && afterFacts.IndexLock != "" {
			afterFacts.Step = indexLockStep(TestsRole, afterFacts.IndexLock)
			return SliceRebaseDirty, "", afterFacts, nil
		}
		return 0, "", CopyFacts{}, fmt.Errorf("refresh tester index before base advance: %w", err)
	}
	// Two-tree merge updates only changedBase under .git/index.lock, leaving
	// every disjoint Tester-authored file and index entry untouched and aborting
	// cleanly without writes if any changedBase path became dirty concurrently.
	if _, err := w.git(writeCtx, w.dir, nil, "read-tree", "-m", "-u", oldHead, newTip); err != nil {
		if afterFacts, fErr := w.Facts(writeCtx); fErr == nil {
			if afterFacts.IndexLock != "" {
				afterFacts.Step = indexLockStep(TestsRole, afterFacts.IndexLock)
				return SliceRebaseDirty, "", afterFacts, nil
			}
			if isReadTreeDirtyError(err) {
				return SliceRebaseDirty, "", afterFacts, nil
			}
		}
		return 0, "", CopyFacts{}, fmt.Errorf("update tester working tree to %s: %w", newTip, err)
	}

	if beforeTesterCarryUpdateRef != nil {
		beforeTesterCarryUpdateRef()
	}

	if _, err := w.git(writeCtx, w.dir, nil, "update-ref", "refs/heads/"+sliceBranch, newTip, oldHead); err != nil {
		return w.recoverTesterCarryAdvance(writeCtx, sliceBranch, oldHead, newTip, err)
	}
	updatedFacts, err := w.Facts(writeCtx)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	return SliceRebased, newTip, updatedFacts, nil
}

// recoverTesterCarryAdvance checks whether the CAS ref update landed. When the
// branch still points to oldHead, it rolls back only the base files with
// read-tree -m -u newTip oldHead so Tester-authored files stay untouched.
func (w WorkingCopy) recoverTesterCarryAdvance(
	ctx context.Context, sliceBranch, oldHead, newTip string, updateErr error,
) (SliceRebaseOutcome, string, CopyFacts, error) {
	failure := fmt.Errorf("advance %s to %s: %w", sliceBranch, newTip, updateErr)
	inspect := errors.New("inspect git status and git diff --cached in your working copy before retrying")
	branch, facts, err := w.readFacts(ctx)
	if err != nil {
		return 0, "", CopyFacts{}, errors.Join(failure, inspect, err)
	}
	ref, err := w.requireCommit(ctx, "refs/heads/"+sliceBranch)
	if err != nil {
		return 0, "", facts, errors.Join(failure, inspect, err)
	}
	if branch == sliceBranch && ref == newTip {
		return SliceRebased, newTip, facts, nil
	}
	if branch != sliceBranch || ref != oldHead || facts.Operation != "none" || facts.IndexLock != "" {
		return 0, "", facts, errors.Join(failure, inspect)
	}
	if _, err := w.git(ctx, w.dir, nil, "read-tree", "-m", "-u", newTip, oldHead); err != nil {
		return 0, "", facts, errors.Join(failure, inspect, err)
	}
	return 0, "", facts, failure
}
