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
		// registration as well as Folder. After the folder is deleted, only
		// this registration still holds its staged files, and RecreateCopy
		// recreates the copy from it.
		Registration WorkingCopyFolder `json:"registration"`
		// RegistrationID is the 128-bit lowercase hex ID BeginCopyAdvance
		// keeps in the registration's highbay-registration-id file. A
		// registration Git pruned and added again under the same name lacks
		// it, even with the same device and inode numbers, so it is a
		// different copy. Updates saved before registration IDs have none,
		// and their checks report the registration unverified.
		RegistrationID string `json:"registration_id"`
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
	// proposed commit. Right after a ref command whose result Git did not
	// give, the install reads it to finish; after any other interruption
	// only the project owner rechecks it.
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
	// CopyAdvanceRegistrationUnverified means the checkout and its
	// registration have the recorded device and inode numbers, but the
	// update was saved without a registration ID, so Highbay cannot tell
	// whether Git replaced the registration under the same name.
	CopyAdvanceRegistrationUnverified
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
	// errBranchWriteUnknown marks a ref command that Git ran but whose result
	// it did not give: it ended with a status other than Git's fatal 128, or
	// a signal stopped it, so the branch may name either commit.
	errBranchWriteUnknown = errors.New("Git did not report whether it moved the branch")
)

// BeginCopyAdvance binds an update of branch from one commit to another to
// the copy's folder, its registration and the registration's ID, then saves
// it with journal before the caller cleans prepared files or installs the
// new tree. It is the only call that gives a registration an ID, the first
// time one of its updates is admitted; later updates reuse it. The ID is on
// disk before journal saves the update. Tests that seed a held update call
// it too, so they hold the same identities as production.
func (w WorkingCopy) BeginCopyAdvance(
	ctx context.Context, branch, from, to string, journal CopyAdvanceJournal,
) (CopyAdvance, error) {
	if err := w.opened(); err != nil {
		return CopyAdvance{}, err
	}
	folder, err := w.copyFolderIdentity()
	if err != nil {
		return CopyAdvance{}, err
	}
	registration, id, err := w.admitRegistration()
	if err != nil {
		return CopyAdvance{}, err
	}
	update := CopyAdvance{
		Folder: folder, Registration: registration, RegistrationID: id, Branch: branch, From: from, To: to,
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
	match, err := w.recordedCopy(update)
	if err != nil {
		return CopyAdvanceObservation{}, err
	}
	switch match {
	case recordDifferent:
		return CopyAdvanceObservation{State: CopyAdvanceDifferentFolder}, nil
	case recordUnverified:
		return CopyAdvanceObservation{State: CopyAdvanceRegistrationUnverified}, nil
	}
	branch, facts, changes, err := w.readFactsAndChanges(ctx)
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
			state, err := w.inspectCopyWithoutDelta(ctx, update, branch, head, changes)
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
	files, err := w.copyAdvanceFileChanges(ctx, changes)
	if err != nil || len(overlappingPaths(files, paths)) != 0 {
		return observation, err
	}
	index, err := indexChanges(ctx, w, update.To)
	if err != nil {
		return observation, err
	}
	if len(overlappingPaths(index, paths)) == 0 {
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
		if err == nil && len(overlappingPaths(index, paths)) == 0 {
			observation.State = CopyAdvanceOriginal
		}
	}
	return observation, err
}

// inspectCopyWithoutDelta can prove release after Git prunes the proposed or
// original commit. Without both trees the entire checkout must agree with
// the recorded branch, so there is never a forward action in this case.
func (w WorkingCopy) inspectCopyWithoutDelta(
	ctx context.Context, update CopyAdvance, branch, head string, changes []CopyPathChange,
) (CopyAdvanceState, error) {
	if branch != update.Branch || (head != update.From && head != update.To) || len(changes) != 0 {
		return CopyAdvanceEvidenceMissing, nil
	}
	files, err := w.copyAdvanceFileChanges(ctx, changes)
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
	match, err := w.recordedCopy(update)
	if err != nil || match != recordSame {
		return errors.Join(errHeadMoved, err)
	}
	branch, err := w.git(ctx, w.dir, nil, "symbolic-ref", "--quiet", "HEAD")
	ref := "refs/heads/" + update.Branch
	if err != nil || branch != ref {
		return errors.Join(errHeadMoved, err)
	}
	if _, err := w.git(ctx, w.dir, nil, "update-ref", "--no-deref", ref, update.To, update.From); err != nil {
		if branchWriteUnknown(err) {
			err = errors.Join(errBranchWriteUnknown, err)
		}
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

// copyAdvanceFileChanges reports the unstaged and untracked changes among
// changes, the copy's status as the caller just read it. Entries with an
// index hint that can hide changes also require manual inspection. The
// index listing grows with the project, so it is read as git prints it and
// only the hinted paths are kept.
func (w WorkingCopy) copyAdvanceFileChanges(ctx context.Context, changes []CopyPathChange) ([]string, error) {
	var changed []string
	for _, change := range changes {
		if change.Worktree != ' ' {
			changed = append(changed, change.Path)
		}
	}
	if err := w.checkPin(w.dir); err != nil {
		return nil, err
	}
	err := listIndex(ctx, w.dir, w.repo(w.dir), func(entry indexEntry) error {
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

// installCopyAdvance installs files before moving the branch. If the ref
// fails while this operation owns the copy, a proven reverse can restore
// the affected paths without touching unrelated edits or ignored files.
// When Git ran the admitted ref command but did not give its result, and
// the copy then reads CopyAdvanceFinished, the update is done whoever moved
// the branch; any other state after a failed ref keeps the copy held.
func (w WorkingCopy) installCopyAdvance(
	ctx context.Context, update CopyAdvance, journal CopyAdvanceJournal, afterFiles func(),
) error {
	if err := w.requireRecordedCopy(update); err != nil {
		return err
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
	if errors.Is(refErr, errBranchWriteUnknown) && observed.State == CopyAdvanceFinished {
		return clearCopyAdvance(ctx, journal)
	}
	if err := w.RestoreCopyAdvance(ctx, update, observed.State); err != nil {
		return errors.Join(ErrCopyAdvanceInterrupted, refErr, err)
	}
	return errors.Join(refErr, clearCopyAdvance(ctx, journal))
}

// requireRecordedCopy returns ErrCopyAdvanceInterrupted, keeping the update
// held, unless the copy's checkout, registration and registration ID are
// still the ones update recorded. Every write between saving update and
// moving its branch runs it first, because Git finds the registration by
// path for each command and a registration replaced meanwhile would take
// the write.
func (w WorkingCopy) requireRecordedCopy(update CopyAdvance) error {
	match, err := w.recordedCopy(update)
	if err != nil || match != recordSame {
		return errors.Join(ErrCopyAdvanceInterrupted, err)
	}
	return nil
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

// branchWriteUnknown reports whether err, the ref command's failure, leaves
// its result unknown: Git ran and ended with a status other than its fatal
// 128, or a signal stopped it. Git's fatal exit usually means it refused
// before writing, but it can also follow a write, so the copy is held
// conservatively. A command that never started has no result to lose.
func branchWriteUnknown(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() != 128
}

// clearCopyAdvance preserves the owner hold if saving the result fails.
func clearCopyAdvance(ctx context.Context, journal CopyAdvanceJournal) error {
	if err := journal.Clear(ctx); err != nil {
		return errors.Join(ErrCopyAdvanceInterrupted, err)
	}
	return nil
}
