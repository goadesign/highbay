// This file moves an assigned checkout between commits and verifies the
// checkout before its owner can finish an interrupted move.
package testwriter

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

type (
	// CopyAdvance identifies the checkout and the exact commits of one
	// same-branch update. The control plane saves it before changing files.
	CopyAdvance struct {
		// Folder identifies the registered directory even after reopening it.
		Folder WorkingCopyFolder `json:"folder"`
		// Registration identifies the copy's registration in the project's
		// repository (<common git folder>/worktrees/<name>), which keeps the
		// copy's HEAD and index. The update's checks require this
		// registration as well as Folder, so a registration replaced under
		// the same name is a different copy. After the folder is deleted,
		// only this registration still holds its staged files, and
		// RecreateCopy recreates the copy from it.
		Registration WorkingCopyFolder `json:"registration"`
		// Branch is the checked-out local branch whose ref the update moves.
		Branch string `json:"branch"`
		// From is the commit the branch must name before the update.
		From string `json:"from"`
		// To is the commit the update installs in the index and files.
		To string `json:"to"`
	}

	// CopyAdvanceJournal saves one update while its caller holds the copy
	// turn. SetBranch verifies the admitted assignment before publishing the
	// ref. Clear releases the checkout only after a known result.
	CopyAdvanceJournal interface {
		Save(context.Context, CopyAdvance) error
		SetBranch(context.Context, func() error) error
		Clear(context.Context) error
	}

	// CopyAdvanceState describes the parts of the checkout changed by an
	// update. Paths outside the two commits' difference are left alone.
	CopyAdvanceState int

	// CopyAdvanceObservation keeps the affected tracked paths and the current
	// checkout state. It never includes ignored files or their contents.
	CopyAdvanceObservation struct {
		State CopyAdvanceState
		Paths []string
	}
)

const (
	// CopyAdvanceUnverified means the folder, branch, index or files cannot
	// establish where the update stopped.
	CopyAdvanceUnverified CopyAdvanceState = iota
	// CopyAdvanceOriginal means the affected index entries and files match
	// the original branch commit.
	CopyAdvanceOriginal
	// CopyAdvanceInstalled means the affected entries and files are installed
	// but the branch still points to the original commit.
	CopyAdvanceInstalled
	// CopyAdvanceRestoreBlocked means the update is installed, but restoring
	// the previous files would collide with an ignored path.
	CopyAdvanceRestoreBlocked
	// CopyAdvanceFinished means the branch and its affected paths match the
	// proposed commit. Only the project owner rechecks this after interruption.
	CopyAdvanceFinished
	// CopyAdvanceDifferentFolder means the recorded checkout was replaced.
	CopyAdvanceDifferentFolder
	// CopyAdvanceMissingFolder means the recorded checkout cannot be opened.
	CopyAdvanceMissingFolder
	// CopyAdvanceBusy means Git is still using the recorded checkout.
	CopyAdvanceBusy
	// CopyAdvanceIndexLocked means the checkout has an index lock. The lock
	// alone does not establish whether any command is running.
	CopyAdvanceIndexLocked
	// CopyAdvanceEvidenceMissing means one of the commits is unavailable.
	CopyAdvanceEvidenceMissing
)

var (
	// ErrCopyAdvanceInterrupted directs the worker to the owner without
	// printing paths that may contain another person's work.
	ErrCopyAdvanceInterrupted = errors.New("The working copy update stopped. Ask the project owner to review the working copy in Project")
	// ErrCopyAdvanceObsolete means the assignment changed. A live update
	// can reverse its own installed files before returning this refusal.
	ErrCopyAdvanceObsolete = errors.New("the working copy update is no longer for the current assignment")
	// ErrCopyAdvanceChanged means the affected files could not safely be
	// restored or the copy changed before restoration could be confirmed.
	ErrCopyAdvanceChanged = errors.New("the working copy changed while restoring the previous files")
	// errCopyAdvanceDirty marks Git's refusal to install over a concurrent edit.
	errCopyAdvanceDirty = errors.New("the working copy changed before Git installed the update")
)

// NewCopyAdvance binds an update of branch from one commit to another to the
// copy's folder and its registration, as they are now. beginCopyAdvance
// saves its result before changing files; tests that seed a held update use
// it too, so they hold the same identities as production.
func (w WorkingCopy) NewCopyAdvance(branch, from, to string) (CopyAdvance, error) {
	if err := w.opened(); err != nil {
		return CopyAdvance{}, err
	}
	folder, err := folderIdentity(w.dir)
	if err != nil {
		return CopyAdvance{}, err
	}
	registration, err := folderIdentity(w.gitDir)
	if err != nil {
		return CopyAdvance{}, fmt.Errorf("identify the working copy's registration: %w", err)
	}
	return CopyAdvance{Folder: folder, Registration: registration, Branch: branch, From: from, To: to}, nil
}

// beginCopyAdvance binds the commits to the checkout and saves the update
// before the caller cleans prepared files or installs the new tree.
func (w WorkingCopy) beginCopyAdvance(
	ctx context.Context, branch, from, to string, journal CopyAdvanceJournal,
) (CopyAdvance, error) {
	update, err := w.NewCopyAdvance(branch, from, to)
	if err != nil {
		return CopyAdvance{}, err
	}
	if err := journal.Save(ctx, update); err != nil {
		return CopyAdvance{}, err
	}
	return update, nil
}

// InspectCopyAdvance reads the recorded branch, index and on-disk files.
// The owner can use its result after reopening the same registered copy.
func (w WorkingCopy) InspectCopyAdvance(
	ctx context.Context, update CopyAdvance,
) (CopyAdvanceObservation, error) {
	current, err := w.NewCopyAdvance(update.Branch, update.From, update.To)
	if err != nil {
		return CopyAdvanceObservation{}, err
	}
	if current != update {
		return CopyAdvanceObservation{State: CopyAdvanceDifferentFolder}, nil
	}
	branch, facts, err := w.readFacts(ctx)
	if err != nil {
		return CopyAdvanceObservation{}, err
	}
	if facts.Operation != "none" {
		return CopyAdvanceObservation{State: CopyAdvanceBusy}, nil
	}
	if facts.IndexLock != "" {
		return CopyAdvanceObservation{State: CopyAdvanceIndexLocked}, nil
	}
	head, err := w.Head(ctx)
	if err != nil {
		return CopyAdvanceObservation{}, err
	}
	for _, commit := range []string{update.From, update.To} {
		_, found, err := w.lookupCommit(ctx, commit)
		if err != nil {
			return CopyAdvanceObservation{}, err
		}
		if !found {
			state, err := w.inspectCopyWithoutDelta(ctx, update, branch, head, facts.UncommittedCount)
			return CopyAdvanceObservation{State: state}, err
		}
	}
	paths, err := w.changedPathsBetween(ctx, update.From, update.To)
	if err != nil {
		return CopyAdvanceObservation{}, err
	}
	observation := CopyAdvanceObservation{Paths: paths}
	if branch != update.Branch || (head != update.From && head != update.To) {
		return observation, nil
	}
	if len(paths) == 0 && head == update.From {
		observation.State = CopyAdvanceOriginal
		return observation, nil
	}
	files, err := w.copyAdvanceFileChanges(ctx)
	if err != nil || len(overlappingPaths(files, paths)) != 0 {
		return observation, err
	}
	index, err := indexChanges(ctx, w, update.To)
	if err != nil {
		return observation, err
	}
	if len(overlappingPaths(copyAdvancePaths(index), paths)) == 0 {
		observation.State = CopyAdvanceInstalled
		if head == update.To {
			observation.State = CopyAdvanceFinished
			return observation, nil
		}
		if err := w.refuseIgnoredAdvance(ctx, update.To, update.From); err != nil {
			var collision *IgnoredAdvanceCollision
			if !errors.As(err, &collision) {
				return observation, err
			}
			observation.State = CopyAdvanceRestoreBlocked
		}
		return observation, nil
	}
	if head == update.From {
		index, err = indexChanges(ctx, w, update.From)
		if err == nil && len(overlappingPaths(copyAdvancePaths(index), paths)) == 0 {
			observation.State = CopyAdvanceOriginal
		}
	}
	return observation, err
}

// inspectCopyWithoutDelta can prove release after Git prunes the proposed or
// original commit. Without both trees the entire checkout must agree with
// the recorded branch, so there is never a forward action in this case.
func (w WorkingCopy) inspectCopyWithoutDelta(
	ctx context.Context, update CopyAdvance, branch, head string, uncommitted int,
) (CopyAdvanceState, error) {
	if branch != update.Branch || (head != update.From && head != update.To) || uncommitted != 0 {
		return CopyAdvanceEvidenceMissing, nil
	}
	files, err := w.copyAdvanceFileChanges(ctx)
	if err != nil || len(files) != 0 {
		return CopyAdvanceEvidenceMissing, err
	}
	if head == update.From {
		return CopyAdvanceOriginal, nil
	}
	return CopyAdvanceFinished, nil
}

// FinishCopyAdvance moves only the recorded branch ref. Its caller authorizes
// it only for the current assignment after inspecting the installed checkout.
func (w WorkingCopy) FinishCopyAdvance(ctx context.Context, update CopyAdvance) error {
	current, err := w.NewCopyAdvance(update.Branch, update.From, update.To)
	if err != nil || current != update {
		return errors.Join(errHeadMoved, err)
	}
	branch, err := w.git(ctx, w.dir, nil, "symbolic-ref", "--quiet", "HEAD")
	ref := "refs/heads/" + update.Branch
	if err != nil || branch != ref {
		return errors.Join(errHeadMoved, err)
	}
	if _, err := w.git(ctx, w.dir, nil, "update-ref", "--no-deref", ref, update.To, update.From); err != nil {
		return fmt.Errorf("advance %s: %w", update.Branch, err)
	}
	branch, err = w.git(ctx, w.dir, nil, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || branch != ref {
		return errors.Join(errHeadMoved, err)
	}
	return nil
}

// RestoreCopyAdvance puts back the affected files and staged entries while
// leaving the branch and unrelated edits in place. The caller holds the copy
// turn and passes the state it just inspected for this exact update. It
// authorizes restoration for its own failed write or an explicit owner request.
func (w WorkingCopy) RestoreCopyAdvance(
	ctx context.Context, update CopyAdvance, observed CopyAdvanceState,
) error {
	if observed != CopyAdvanceInstalled {
		return ErrCopyAdvanceChanged
	}
	// The affected files can match their staged contents after an editor
	// rewrites them. Refresh cached file metadata before the two-tree merge.
	if _, err := w.git(ctx, w.dir, nil, "update-index", "-q", "--refresh"); err != nil {
		if ctx.Err() == nil && w.gitIndexAlreadyLocked(err) {
			return errors.Join(ErrCopyAdvanceChanged, err)
		}
		return fmt.Errorf("refresh index metadata before restoring files: %w", err)
	}
	if _, err := w.git(ctx, w.dir, nil, "read-tree", "-m", "-u", update.To, update.From); err != nil {
		if ctx.Err() == nil && (w.gitIndexAlreadyLocked(err) || isReadTreeDirtyError(err)) {
			return errors.Join(ErrCopyAdvanceChanged, err)
		}
		return fmt.Errorf("restore the previous index and files: %w", err)
	}
	observation, err := w.InspectCopyAdvance(ctx, update)
	if err != nil {
		return err
	}
	if observation.State != CopyAdvanceOriginal {
		return ErrCopyAdvanceChanged
	}
	return nil
}

// copyAdvanceFileChanges reports unstaged and untracked changes. Entries with
// an index hint that can hide changes also require manual inspection. The
// index listing grows with the project, so it is read as git prints it and
// only the hinted paths are kept.
func (w WorkingCopy) copyAdvanceFileChanges(ctx context.Context) ([]string, error) {
	entries, err := w.git(ctx, w.dir, nil, copyStatusArgs...)
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, entry := range copyAdvancePaths(entries) {
		if len(entry) > 3 && entry[1] != ' ' {
			changed = append(changed, entry[3:])
		}
	}
	err = listIndex(ctx, w.dir, w.repo(w.dir), func(entry indexEntry) error {
		if entry.tag == 'S' || entry.tag >= 'a' && entry.tag <= 'z' {
			changed = append(changed, entry.path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return changed, nil
}

// copyAdvancePaths splits paths printed with Git's NUL separator.
func copyAdvancePaths(out string) []string {
	if out == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
}

// installCopyAdvance installs files before moving the branch. If the ref
// fails while this operation owns the copy, a proven reverse can restore
// the affected paths without touching unrelated edits or ignored files.
func (w WorkingCopy) installCopyAdvance(
	ctx context.Context, update CopyAdvance, journal CopyAdvanceJournal, afterFiles func(),
) error {
	current, err := w.NewCopyAdvance(update.Branch, update.From, update.To)
	if err != nil || current != update {
		return errors.Join(ErrCopyAdvanceInterrupted, err)
	}
	if err := w.refuseIgnoredAdvance(ctx, update.From, update.To); err != nil {
		return errors.Join(err, clearCopyAdvance(ctx, journal))
	}
	if _, err := w.git(ctx, w.dir, nil, "read-tree", "-m", "-u", update.From, update.To); err != nil {
		if ctx.Err() == nil && (w.gitIndexAlreadyLocked(err) || isReadTreeDirtyError(err)) {
			return errors.Join(errCopyAdvanceDirty, err, clearCopyAdvance(ctx, journal))
		}
		return errors.Join(ErrCopyAdvanceInterrupted, fmt.Errorf("install the proposed index and files: %w", err))
	}
	if afterFiles != nil {
		afterFiles()
	}
	refErr := journal.SetBranch(ctx, func() error { return w.FinishCopyAdvance(ctx, update) })
	if refErr == nil {
		return clearCopyAdvance(ctx, journal)
	}
	if errors.Is(refErr, ErrCopyAdvanceInterrupted) {
		return refErr
	}
	observed, err := w.InspectCopyAdvance(ctx, update)
	if err != nil {
		return errors.Join(ErrCopyAdvanceInterrupted, refErr, err)
	}
	if err := w.RestoreCopyAdvance(ctx, update, observed.State); err != nil {
		return errors.Join(ErrCopyAdvanceInterrupted, refErr, err)
	}
	return errors.Join(refErr, clearCopyAdvance(ctx, journal))
}

// copyAdvanceRefusal records the current facts after a known Git refusal
// before the two-tree write. Uncertain outcomes retain the saved hold.
func (w WorkingCopy) copyAdvanceRefusal(ctx context.Context, role Role, err error) (CopyFacts, error) {
	if !errors.Is(err, errCopyAdvanceDirty) || errors.Is(err, ErrCopyAdvanceInterrupted) {
		return CopyFacts{}, err
	}
	facts, readErr := w.Facts(ctx)
	if readErr != nil {
		return CopyFacts{}, errors.Join(err, readErr)
	}
	if facts.IndexLock != "" {
		facts.Step = indexLockStep(role, facts.IndexLock)
	}
	return facts, nil
}

// gitIndexAlreadyLocked recognizes Git's fatal failure to create this
// copy's index lock. read-tree takes that lock before installing files.
// A lock that merely exists after a failed write proves nothing.
func (w WorkingCopy) gitIndexAlreadyLocked(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 128 {
		return false
	}
	lock := filepath.Join(w.gitDir, "index.lock")
	return strings.HasPrefix(string(exit.Stderr), fmt.Sprintf("fatal: Unable to create '%s': File exists.\n", lock))
}

// clearCopyAdvance preserves the owner hold if saving the result fails.
func clearCopyAdvance(ctx context.Context, journal CopyAdvanceJournal) error {
	if err := journal.Clear(ctx); err != nil {
		return errors.Join(ErrCopyAdvanceInterrupted, err)
	}
	return nil
}
