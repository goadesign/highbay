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
	changes, err := w.ChangedPaths(ctx)
	if err != nil {
		return nil, false, false, err
	}
	for _, change := range changes {
		p := change.Path
		local, inProject := stripRepoPrefix(p, cleanPrefix)
		if !inProject || p != path.Join(cleanPrefix, local) {
			return nil, false, true, nil
		}
		if isTestOutput(local) {
			if change.Index != ' ' && change.Index != '?' {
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
// entries differ between oldHead and newTip, without duplicates, as
// overlappingPaths needs them. The list grows with the change, so it is read
// as git prints it.
func (w WorkingCopy) changedPathsBetween(ctx context.Context, oldHead, newTip string) ([]string, error) {
	var paths []string
	err := w.gitEntries(ctx, w.dir, nil, func(p string) error {
		paths = append(paths, p)
		return nil
	}, "diff-tree", "-r", "-z", "--name-only", "--no-renames", "--ignore-submodules=none", oldHead, newTip)
	if err != nil {
		return nil, fmt.Errorf("list base paths changed from %s to %s: %w", oldHead, newTip, err)
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

// overlappingPaths returns the sorted subset of authored paths that match or
// collide as ancestor/descendant with any path in changedBase, at "/"
// boundaries: a/b collides with a and a/b/c, never with a/bc. changedBase
// is sorted, as changedPathsBetween returns it, so binary searches find
// each authored path, each of its parent folders, and the first changed
// path at or after the path and a slash. The paths inside it start there,
// together: a sibling such as a/b-c sorts before them and a/b0 after.
func overlappingPaths(authored, changedBase []string) []string {
	listed := func(name string) bool {
		_, found := slices.BinarySearch(changedBase, name)
		return found
	}
	var overlap []string
	for _, a := range authored {
		hit := listed(a)
		for i := 0; i < len(a) && !hit; i++ {
			hit = a[i] == '/' && listed(a[:i])
		}
		if !hit {
			inside := a + "/"
			i, _ := slices.BinarySearch(changedBase, inside)
			hit = i < len(changedBase) && strings.HasPrefix(changedBase[i], inside)
		}
		if hit {
			overlap = append(overlap, a)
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

// restoreTesterForCarry restores generated outputs to update.From before
// either kind of Tester base advance, once update is saved, and only while
// the copy is still the one update recorded. A concurrent Git change
// requires the Tester to read the assignment again. Other failures still
// report the underlying error.
func (w WorkingCopy) restoreTesterForCarry(ctx context.Context, update CopyAdvance) (bool, CopyFacts, error) {
	if err := w.requireRecordedCopy(update); err != nil {
		return false, CopyFacts{}, err
	}
	err := w.restoreTestsGenerated(ctx, update.From)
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
	journal CopyAdvanceJournal,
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
	update, err := w.BeginCopyAdvance(writeCtx, sliceBranch, oldHead, newTip, journal)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	if hasGenerated {
		ok, current, err := w.restoreTesterForCarry(writeCtx, update)
		if err != nil {
			return 0, "", CopyFacts{}, errors.Join(ErrCopyAdvanceInterrupted, err)
		}
		if !ok {
			return SliceRebaseDirty, "", current, clearCopyAdvance(writeCtx, journal)
		}
	}

	if beforeTesterCarryReadTree != nil {
		beforeTesterCarryReadTree()
	}

	if err := w.requireRecordedCopy(update); err != nil {
		return 0, "", CopyFacts{}, err
	}
	// Refresh stat metadata for clean base files; -q succeeds even with dirty
	// Tester-authored files in the working tree.
	if _, err := w.git(writeCtx, w.dir, nil, "update-index", "-q", "--refresh"); err != nil {
		if afterFacts, fErr := w.Facts(writeCtx); fErr == nil && afterFacts.IndexLock != "" {
			afterFacts.Step = indexLockStep(TestsRole, afterFacts.IndexLock)
			return SliceRebaseDirty, "", afterFacts, clearCopyAdvance(writeCtx, journal)
		}
		return 0, "", CopyFacts{}, errors.Join(
			fmt.Errorf("refresh tester index before base advance: %w", err),
			clearCopyAdvance(writeCtx, journal),
		)
	}
	// Two-tree merge updates only changedBase under .git/index.lock, leaving
	// every disjoint Tester-authored file and index entry untouched and aborting
	// cleanly without writes if any changedBase path became dirty concurrently.
	if err := w.installCopyAdvance(writeCtx, update, journal, beforeTesterCarryUpdateRef); err != nil {
		facts, refusal := w.copyAdvanceRefusal(writeCtx, TestsRole, err)
		if refusal != nil {
			return 0, "", CopyFacts{}, refusal
		}
		return SliceRebaseDirty, "", facts, nil
	}
	updatedFacts, err := w.Facts(writeCtx)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	return SliceRebased, newTip, updatedFacts, nil
}
