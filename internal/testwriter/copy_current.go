// This file reports what is at a role's copy path now, for the project owner
// settling a held update whose copy Highbay cannot verify: the linked
// checkout there and its state (InspectCurrentCopy), what making the copy
// again would do to an empty path (InspectEmptySlot), and where a recorded
// private folder is (RecordedStage). None of them writes, and none says that
// what it finds is the folder the update was recorded in.
package testwriter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

type (
	// CurrentCopyState is what InspectCurrentCopy found at a role's path.
	CurrentCopyState int

	// CurrentCopyObservation is what is at a role's path now and, for a
	// linked checkout, the commit its HEAD names. It is comparable, so a
	// caller can require two observations to be equal.
	CurrentCopyObservation struct {
		// State is what was found.
		State CurrentCopyState
		// Tip is the full commit ID HEAD names, or empty when nothing linked
		// is at the path or HEAD names no commit.
		Tip string
	}

	// EmptySlotState is what making a role's copy again would do with what
	// the project's repository registers for the role's path.
	EmptySlotState int
)

const (
	// CurrentCopyMissing means nothing is at the role's path.
	CurrentCopyMissing CurrentCopyState = iota + 1
	// CurrentCopyNotLinked means a file or folder at the role's path is not
	// a checkout of the registration the repository keeps for that path.
	CurrentCopyNotLinked
	// CurrentCopyBusy means the checkout has a Git operation in progress
	// or a locked index.
	CurrentCopyBusy
	// CurrentCopyChanged means the checkout is not on the recorded branch,
	// its tip neither is nor descends from the recorded commits, or it has a
	// tracked, staged, untracked or ignored change, or an index entry Git
	// does not compare with its file.
	CurrentCopyChanged
	// CurrentCopyClean means the checkout is on the recorded branch at
	// exactly its From or To commit, with nothing changed.
	CurrentCopyClean
	// CurrentCopyCleanDescendant means the checkout is on the recorded
	// branch at a commit made after From or To, with nothing changed.
	CurrentCopyCleanDescendant
)

const (
	// EmptySlotFree means nothing is at the path and the repository keeps
	// nothing for it: MakeCopy creates the copy and removes nothing.
	EmptySlotFree EmptySlotState = iota + 1
	// EmptySlotRegistered means nothing is at the path but the repository
	// still registers a copy there. MakeCopy would remove that registration
	// with git worktree remove, and the staged changes its index keeps.
	EmptySlotRegistered
	// EmptySlotBranchElsewhere means another working copy has the branch
	// checked out, so MakeCopy refuses.
	EmptySlotBranchElsewhere
	// EmptySlotOccupied means something is at the path.
	EmptySlotOccupied
)

// InspectCurrentCopy observes the role's path in projectDir against update's
// branch and commits, writing nothing. A linked checkout counts as clean when
// it is on update.Branch, has no Git operation, no index lock, no tracked,
// staged, untracked or ignored change, and only index entries Git compares
// with their files; it is CurrentCopyClean at exactly update.From or
// update.To and CurrentCopyCleanDescendant at a commit descending from either.
// It compares none of update's recorded identities: the result says what is
// there now, never that it is the folder update was recorded in.
func InspectCurrentCopy(
	ctx context.Context, projectDir string, role Role, update CopyAdvance,
) (CurrentCopyObservation, error) {
	wc, found, err := OpenCopy(ctx, projectDir, role)
	switch {
	case errors.Is(err, ErrFolderInUse):
		return CurrentCopyObservation{State: CurrentCopyNotLinked}, nil
	case err != nil:
		return CurrentCopyObservation{}, err
	case !found:
		return CurrentCopyObservation{State: CurrentCopyMissing}, nil
	}
	branch, facts, changes, err := wc.readFactsAndChanges(ctx)
	if err != nil {
		return CurrentCopyObservation{}, err
	}
	if facts.Operation != "none" || facts.IndexLock != "" {
		return CurrentCopyObservation{State: CurrentCopyBusy}, nil
	}
	tip, found, err := wc.lookupCommit(ctx, "HEAD")
	if err != nil {
		return CurrentCopyObservation{}, err
	}
	observed := CurrentCopyObservation{State: CurrentCopyChanged}
	if found {
		observed.Tip = tip
	}
	// A detached HEAD reads as no branch, which is never update.Branch.
	if !found || branch != update.Branch || len(changes) > 0 {
		return observed, nil
	}
	clean, err := wc.unchangedBeyondStatus(ctx)
	if err != nil || !clean {
		return observed, err
	}
	if tip == update.From || tip == update.To {
		observed.State = CurrentCopyClean
		return observed, nil
	}
	for _, recorded := range []string{update.From, update.To} {
		descends, err := wc.descendsFrom(ctx, tip, recorded)
		if err != nil {
			return CurrentCopyObservation{}, err
		}
		if descends {
			observed.State = CurrentCopyCleanDescendant
			return observed, nil
		}
	}
	return observed, nil
}

// InspectEmptySlot reports what MakeCopy would do at the role's path in
// projectDir for a copy of branch, writing nothing. It reads the same
// listing of the repository's working copies MakeCopy acts on, so
// EmptySlotFree means MakeCopy removes no registration. A path that holds
// anything is EmptySlotOccupied, and a branch checked out elsewhere comes
// before a registration that still names the path.
func InspectEmptySlot(
	ctx context.Context, projectDir string, role Role, branch string,
) (EmptySlotState, error) {
	project, _, err := resolveProject(ctx, projectDir)
	if err != nil {
		return 0, err
	}
	dir := filepath.Join(project, role.Folder)
	if _, err := os.Lstat(dir); err == nil {
		return EmptySlotOccupied, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("inspect %s: %w", dir, err)
	}
	slot, err := readEmptySlot(ctx, project, dir, branch)
	switch {
	case err != nil:
		return 0, err
	case slot.holder != nil:
		return EmptySlotBranchElsewhere, nil
	case slot.registered:
		return EmptySlotRegistered, nil
	}
	return EmptySlotFree, nil
}

// RecordedStage returns the path of the private folder named stage in the
// registration the project's repository keeps today for the role's path,
// when a directory of that name is there. It lets the project owner find a
// private folder a held update recorded when Highbay cannot verify the
// registration: it writes nothing and says nothing about who made the
// folder or what it holds. found is false when no registration names the
// path or nothing of that name is a directory there.
func RecordedStage(
	ctx context.Context, projectDir string, role Role, stage string,
) (string, bool, error) {
	if err := (CopyRecreation{Stage: stage}).check(); err != nil {
		return "", false, err
	}
	c, err := locateMissingCopy(ctx, projectDir, role)
	if err != nil {
		return "", false, err
	}
	registration, err := registeredCopy(ctx, c.project, c.dir, role)
	switch {
	case errors.Is(err, ErrFolderInUse):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	path := filepath.Join(registration, stage)
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", false, nil
	case err != nil:
		return "", false, privateFolderError("inspect", err)
	case !info.IsDir():
		return "", false, nil
	}
	return path, true, nil
}

// unchangedBeyondStatus reports whether the copy has neither ignored files
// nor index entries Git does not compare with their files (assume-unchanged
// or skip-worktree, or conflicted), which hide changes git status does not
// list.
func (w WorkingCopy) unchangedBeyondStatus(ctx context.Context) (bool, error) {
	ignored, err := w.git(ctx, w.dir, nil, "ls-files", "-z", "--others", "--ignored", "--exclude-standard")
	if err != nil || ignored != "" {
		return false, err
	}
	err = listIndex(ctx, w.dir, w.repo(w.dir), func(entry indexEntry) error {
		if entry.tag != 'H' || entry.stage != "0" {
			return errUncomparedEntry
		}
		return nil
	})
	switch {
	case errors.Is(err, errUncomparedEntry):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// descendsFrom reports whether commit tip descends from commit recorded.
func (w WorkingCopy) descendsFrom(ctx context.Context, tip, recorded string) (bool, error) {
	_, err := w.git(ctx, w.dir, nil, "merge-base", "--is-ancestor", recorded, tip)
	switch {
	case err == nil:
		return true, nil
	case exitCode(err) == 1:
		return false, nil
	default:
		return false, err
	}
}
