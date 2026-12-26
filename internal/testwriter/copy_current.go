// This file reports what is at a role's copy path now, for the project owner
// settling a hold whose copy Highbay cannot verify: the linked checkout there
// and whether it is strictly clean (InspectCurrentCopy), how its tip relates
// to a recorded update (RelateCopyTip), what making the copy again would do
// to an empty path (InspectEmptySlot), and where a recorded private folder is
// (RecordedStage), named in a hold saved before restorations made their
// folders in the common Git folder. None of them writes, and none says that
// what it finds is the folder a hold was recorded in.
package testwriter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type (
	// CurrentCopyState is what InspectCurrentCopy found at a role's path.
	CurrentCopyState int

	// CopyChange names why InspectCurrentCopy found a checkout changed.
	CopyChange int

	// CopyTipRelation is how a clean checkout's tip relates to the commits
	// of a recorded update.
	CopyTipRelation int

	// CurrentCopyObservation is what is at a role's path now. It is
	// comparable, so a caller can require two observations to be equal.
	CurrentCopyObservation struct {
		// State is what was found.
		State CurrentCopyState
		// Branch is the local branch HEAD names, exactly as Git stores its
		// name, when State is CurrentCopyChanged or CurrentCopyClean. It is
		// empty in every other state and when HEAD is detached.
		Branch string
		// Tip is the full commit ID HEAD names when State is
		// CurrentCopyChanged or CurrentCopyClean. It is empty in every other
		// state and when HEAD names no commit.
		Tip string
		// Reason is the first check that found the checkout changed, when
		// State is CurrentCopyChanged; zero otherwise.
		Reason CopyChange
		// ExamplePath is the first path behind Reason, relative to the
		// checkout's root as Git prints it: the first status entry, ignored
		// file or unchecked index entry. It is empty for CopyChangeDetached
		// and in every state but CurrentCopyChanged.
		ExamplePath string
	}

	// EmptySlotState is what making a role's copy again would do with what
	// the project's repository registers for the role's path.
	EmptySlotState int

	// EmptySlotObservation is what InspectEmptySlot found for a role's copy
	// path that holds nothing: what MakeCopy would do there and, when
	// another working copy holds the branch, what is at that copy's path. It
	// is comparable, so two readings of an unchanged repository are equal.
	EmptySlotObservation struct {
		// State is what MakeCopy would do.
		State EmptySlotState
		// role is the copy's role, and holder the working copy that holds the
		// branch when State is EmptySlotBranchElsewhere.
		role   Role
		holder branchHolder
	}

	// CopyRecreation names the private folder an earlier attempt to recreate
	// a deleted copy made inside the copy's registration, as a hold saved
	// before CopyPreparation records it. RecordedStage still finds that
	// folder for the owner; nothing writes into it.
	CopyRecreation struct {
		// Stage is the folder's name inside the registration: one
		// highbay-recreate-* path element.
		Stage string `json:"stage"`
		// Folder identifies the folder as the attempt made it.
		Folder WorkingCopyFolder `json:"folder"`
	}
)

const (
	// CurrentCopyMissing means nothing is at the role's path.
	CurrentCopyMissing CurrentCopyState = iota + 1
	// CurrentCopyNotLinked means a file or folder at the role's path is not
	// a checkout of the registration the repository keeps for that path.
	CurrentCopyNotLinked
	// CurrentCopyLocked means the checkout's registration is locked with
	// git worktree lock.
	CurrentCopyLocked
	// CurrentCopyBusy means the checkout has a Git operation in progress
	// or a locked index.
	CurrentCopyBusy
	// CurrentCopyChanged means the checkout is not strictly clean on a local
	// branch; Reason says why.
	CurrentCopyChanged
	// CurrentCopyClean means the checkout is on a local branch whose commit
	// it holds exactly: no tracked, staged, untracked or ignored change and
	// only index entries Git compares with their files. It says nothing
	// about which branch or commit; Branch and RelateCopyTip do.
	CurrentCopyClean
)

const (
	// CopyChangeDetached means HEAD is detached, or names a branch that has
	// no commit yet.
	CopyChangeDetached CopyChange = iota + 1
	// CopyChangeFiles means git status lists a tracked, staged or untracked
	// change.
	CopyChangeFiles
	// CopyChangeIgnored means the checkout holds an ignored file, which git
	// status does not list.
	CopyChangeIgnored
	// CopyChangeUnchecked means the index holds an entry Git does not
	// compare with its file: conflicted, assume-unchanged or skip-worktree.
	CopyChangeUnchecked
)

const (
	// CopyTipAtRecorded means the tip is exactly the update's From or To
	// commit.
	CopyTipAtRecorded CopyTipRelation = iota + 1
	// CopyTipAfterRecorded means the tip is a commit made after From or To.
	CopyTipAfterRecorded
	// CopyTipUnrelated means the tip is neither, nor descends from either.
	CopyTipUnrelated
)

// recreationPrefix starts the name of every folder a CopyRecreation names.
const recreationPrefix = "highbay-recreate-"

// ErrCopyInspectionIncomplete means Git ran on the checkout but could not
// finish reading its status, ignored files or index, so InspectCurrentCopy
// cannot say whether the checkout is clean. It is never reported as a
// change; the error it wraps says what Git refused.
var ErrCopyInspectionIncomplete = errors.New("Git could not finish inspecting the working copy")

const (
	// EmptySlotFree means nothing is at the path and the repository keeps
	// nothing for it: MakeCopy creates the copy and removes nothing.
	EmptySlotFree EmptySlotState = iota + 1
	// EmptySlotRegistered means nothing is at the path but the repository
	// still registers a copy there. MakeCopy refuses and leaves any staged
	// changes in the registration's index.
	EmptySlotRegistered
	// EmptySlotBranchElsewhere means another working copy has the branch
	// checked out, so MakeCopy refuses.
	EmptySlotBranchElsewhere
	// EmptySlotOccupied means something is at the path.
	EmptySlotOccupied
)

// InspectCurrentCopy observes the linked checkout at the role's path in
// projectDir, writing nothing. It reads the registration's lock, Git's
// status, the ignored files and the index once each. The checkout is
// CurrentCopyClean only when HEAD names a local branch with a commit and
// none of them shows anything else; otherwise CurrentCopyChanged names the
// first check that failed, in the order of the CopyChange values.
//
// It compares no recorded identity, branch or commit: the result says what is
// there now, never that it is the folder a hold was recorded in. The caller
// compares Branch, and RelateCopyTip compares Tip, with what it recorded.
//
// When a Git command ran on the checkout and exited with an error, the error
// wraps ErrCopyInspectionIncomplete. Any other failure, such as a cancelled
// context or an unreadable file, is returned as it is.
func InspectCurrentCopy(ctx context.Context, projectDir string, role Role) (CurrentCopyObservation, error) {
	wc, found, err := OpenCopy(ctx, projectDir, role)
	switch {
	case errors.Is(err, ErrFolderInUse):
		return CurrentCopyObservation{State: CurrentCopyNotLinked}, nil
	case err != nil:
		return CurrentCopyObservation{}, err
	case !found:
		return CurrentCopyObservation{State: CurrentCopyMissing}, nil
	}
	if _, err := os.Lstat(filepath.Join(wc.gitDir, "locked")); err == nil {
		return CurrentCopyObservation{State: CurrentCopyLocked}, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return CurrentCopyObservation{}, fmt.Errorf("inspect the lock of the working copy's registration: %w", err)
	}
	branch, facts, changes, err := wc.readFactsAndChanges(ctx)
	if err != nil {
		return CurrentCopyObservation{}, inspectionError(err)
	}
	if facts.Operation != "none" || facts.IndexLock != "" {
		return CurrentCopyObservation{State: CurrentCopyBusy}, nil
	}
	tip, found, err := wc.lookupCommit(ctx, "HEAD")
	if err != nil {
		return CurrentCopyObservation{}, inspectionError(err)
	}
	observed := CurrentCopyObservation{State: CurrentCopyChanged, Branch: branch}
	if found {
		observed.Tip = tip
	}
	switch {
	case branch == "" || !found:
		observed.Reason = CopyChangeDetached
		return observed, nil
	case len(changes) > 0:
		observed.Reason, observed.ExamplePath = CopyChangeFiles, changes[0].Path
		return observed, nil
	}
	if observed.Reason, observed.ExamplePath, err = wc.hiddenChange(ctx); err != nil {
		return CurrentCopyObservation{}, inspectionError(err)
	}
	if observed.Reason == 0 {
		observed.State = CurrentCopyClean
	}
	return observed, nil
}

// RelateCopyTip reports how tip, a commit of the project's repository in
// projectDir, relates to update's From and To commits, for a caller that
// found a checkout clean and compared its branch with update.Branch. It
// writes nothing and compares no identity.
func RelateCopyTip(ctx context.Context, projectDir, tip string, update CopyAdvance) (CopyTipRelation, error) {
	if tip == update.From || tip == update.To {
		return CopyTipAtRecorded, nil
	}
	project, _, err := resolveProject(ctx, projectDir)
	if err != nil {
		return 0, err
	}
	for _, recorded := range []string{update.From, update.To} {
		_, err := git(ctx, project, nil, "merge-base", "--is-ancestor", recorded, tip)
		switch {
		case err == nil:
			return CopyTipAfterRecorded, nil
		case exitCode(err) != 1:
			return 0, err
		}
	}
	return CopyTipUnrelated, nil
}

// InspectEmptySlot reports what MakeCopy would do at the role's path in
// projectDir for a copy of branch, writing nothing. It reads the same
// listing of the repository's working copies MakeCopy acts on, so
// EmptySlotFree means MakeCopy removes no registration. A path that holds
// anything is EmptySlotOccupied, and a branch checked out elsewhere comes
// before a registration that still names the path. The result's Refusal is
// the error MakeCopy gives from the same reading, so setup and review say
// the same thing.
func InspectEmptySlot(
	ctx context.Context, projectDir string, role Role, branch string,
) (EmptySlotObservation, error) {
	project, _, err := resolveProject(ctx, projectDir)
	if err != nil {
		return EmptySlotObservation{}, err
	}
	dir := filepath.Join(project, role.Folder)
	if _, err := os.Lstat(dir); err == nil {
		return EmptySlotObservation{State: EmptySlotOccupied, role: role}, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return EmptySlotObservation{}, fmt.Errorf("inspect %s: %w", dir, err)
	}
	return observeEmptySlot(ctx, project, dir, role, branch)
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
	if err := checkStageName(stage, recreationPrefix); err != nil {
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

// Refusal returns the error MakeCopy refuses with at the empty path, built
// from the same facts: for EmptySlotRegistered, ErrFolderInUse saying Git
// still holds the registration and its staged changes; for
// EmptySlotBranchElsewhere, ErrBranchInUse naming the branch, where its
// holder is when the path can be shown, what is there, and the owner's next
// step. It returns nil for EmptySlotFree, and for EmptySlotOccupied, which
// InspectCurrentCopy describes.
func (o EmptySlotObservation) Refusal() error {
	switch o.State {
	case EmptySlotRegistered:
		return roleError{
			sentinel: ErrFolderInUse,
			msg: fmt.Sprintf("Highbay could not find the working copy at %s. Git still holds its registration and any staged changes. "+
				"If you moved the folder, return it there before choosing Retry build setup.", o.role.Folder),
		}
	case EmptySlotBranchElsewhere:
		return branchInUse(o.holder, o.role)
	}
	return nil
}

// hiddenChange returns the first change git status does not list, with its
// path: an ignored file, then an index entry Git does not compare with its
// file (conflicted, assume-unchanged or skip-worktree). It returns a zero
// CopyChange when there is neither.
func (w WorkingCopy) hiddenChange(ctx context.Context) (CopyChange, string, error) {
	ignored, err := w.git(ctx, w.dir, nil, "ls-files", "-z", "--others", "--ignored", "--exclude-standard")
	if err != nil {
		return 0, "", err
	}
	if first, _, _ := strings.Cut(ignored, "\x00"); first != "" {
		return CopyChangeIgnored, first, nil
	}
	var unchecked string
	err = listIndex(ctx, w.dir, w.repo(w.dir), func(entry indexEntry) error {
		if entry.tag != 'H' || entry.stage != "0" {
			unchecked = entry.path
			return errUncomparedEntry
		}
		return nil
	})
	switch {
	case errors.Is(err, errUncomparedEntry):
		return CopyChangeUnchecked, unchecked, nil
	case err != nil:
		return 0, "", err
	}
	return 0, "", nil
}

// inspectionError marks err with ErrCopyInspectionIncomplete when a Git
// command ran and exited with a status, and returns any other failure as it
// is, so a refused read is never taken for a cancelled one.
func inspectionError(err error) error {
	if exitCode(err) >= 0 {
		return fmt.Errorf("%w: %w", ErrCopyInspectionIncomplete, err)
	}
	return err
}
