// This file moves an assigned checkout between commits and verifies the
// checkout before its owner can finish an interrupted move.
package testwriter

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

type (
	// CopyAdvance identifies the checkout and the exact commits of one
	// same-branch update. The control plane saves it before changing files.
	CopyAdvance struct {
		// Folder identifies the registered directory even after reopening it.
		Folder WorkingCopyFolder `json:"folder"`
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
	// CopyAdvanceFinished means the branch and its affected paths match the
	// proposed commit. Only the project owner rechecks this after interruption.
	CopyAdvanceFinished
	// CopyAdvanceDifferentFolder means the recorded checkout was replaced.
	CopyAdvanceDifferentFolder
	// CopyAdvanceMissingFolder means the recorded checkout cannot be opened.
	CopyAdvanceMissingFolder
	// CopyAdvanceBusy means Git is still using the recorded checkout.
	CopyAdvanceBusy
	// CopyAdvanceEvidenceMissing means one of the commits is unavailable.
	CopyAdvanceEvidenceMissing
)

var (
	// ErrCopyAdvanceInterrupted directs the worker to the owner without
	// printing paths that may contain another person's work.
	ErrCopyAdvanceInterrupted = errors.New("The working copy update stopped. Ask the project owner to review the working copy in Project")
	// ErrCopyAdvanceObsolete means the saved update no longer belongs to the
	// current work. The caller leaves any installed files for inspection.
	ErrCopyAdvanceObsolete = errors.New("the working copy update is no longer for the current assignment")
	// errCopyAdvanceDirty marks Git's refusal to install over a concurrent edit.
	errCopyAdvanceDirty = errors.New("the working copy changed before Git installed the update")
)

// beginCopyAdvance binds the commits to the checkout and saves the update
// before the caller cleans prepared files or installs the new tree.
func (w WorkingCopy) beginCopyAdvance(
	ctx context.Context, branch, from, to string, journal CopyAdvanceJournal,
) (CopyAdvance, error) {
	folder, err := w.workingCopyFolder()
	if err != nil {
		return CopyAdvance{}, err
	}
	update := CopyAdvance{Folder: folder, Branch: branch, From: from, To: to}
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
	folder, err := w.workingCopyFolder()
	if err != nil {
		return CopyAdvanceObservation{}, err
	}
	if folder != update.Folder {
		return CopyAdvanceObservation{State: CopyAdvanceDifferentFolder}, nil
	}
	branch, facts, err := w.readFacts(ctx)
	if err != nil {
		return CopyAdvanceObservation{}, err
	}
	if facts.Operation != "none" || facts.IndexLock != "" {
		return CopyAdvanceObservation{State: CopyAdvanceBusy}, nil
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
	folder, err := w.workingCopyFolder()
	if err != nil || folder != update.Folder {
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

// copyAdvanceFileChanges reports unstaged and untracked changes. Entries with
// an index hint that can hide changes also require manual inspection.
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
	flags, err := w.git(ctx, w.dir, nil, "ls-files", "-v", "-z")
	if err != nil {
		return nil, err
	}
	for _, entry := range copyAdvancePaths(flags) {
		if len(entry) > 2 && (entry[0] == 'S' || (entry[0] >= 'a' && entry[0] <= 'z')) {
			changed = append(changed, entry[2:])
		}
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
	folder, err := w.workingCopyFolder()
	if err != nil || folder != update.Folder {
		return errors.Join(ErrCopyAdvanceInterrupted, err)
	}
	if err := w.refuseIgnoredAdvance(ctx, update.From, update.To); err != nil {
		return errors.Join(err, clearCopyAdvance(ctx, journal))
	}
	if _, err := w.git(ctx, w.dir, nil, "read-tree", "-m", "-u", update.From, update.To); err != nil {
		if ctx.Err() == nil && isReadTreeDirtyError(err) {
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
	if errors.Is(refErr, ErrCopyAdvanceObsolete) {
		return errors.Join(ErrCopyAdvanceInterrupted, refErr)
	}
	observation, err := w.InspectCopyAdvance(ctx, update)
	if err != nil || observation.State != CopyAdvanceInstalled {
		return errors.Join(ErrCopyAdvanceInterrupted, refErr, err)
	}
	if err := w.refuseIgnoredAdvance(ctx, update.To, update.From); err != nil {
		return errors.Join(ErrCopyAdvanceInterrupted, refErr, err)
	}
	if _, err := w.git(ctx, w.dir, nil, "read-tree", "-m", "-u", update.To, update.From); err != nil {
		return errors.Join(ErrCopyAdvanceInterrupted, refErr, err)
	}
	observation, err = w.InspectCopyAdvance(ctx, update)
	if err != nil || observation.State != CopyAdvanceOriginal {
		return errors.Join(ErrCopyAdvanceInterrupted, refErr, err)
	}
	return errors.Join(refErr, clearCopyAdvance(ctx, journal))
}

// clearCopyAdvance preserves the owner hold if saving the result fails.
func clearCopyAdvance(ctx context.Context, journal CopyAdvanceJournal) error {
	if err := journal.Clear(ctx); err != nil {
		return errors.Join(ErrCopyAdvanceInterrupted, err)
	}
	return nil
}
