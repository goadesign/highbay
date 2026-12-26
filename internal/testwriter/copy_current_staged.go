// This file lets the owner review the staged changes of a role's present,
// linked working copy, such as one Highbay just restored: what its
// registration's index holds against the commit its HEAD names. It reads
// only the registration, its index and the repository's objects, never the
// copy's files, ignored files or link targets, and writes nothing.
package testwriter

import (
	"context"
	"errors"
	"fmt"
)

type (
	// StagedCopyState says whether the staged changes of a role's present
	// copy can be listed, or what prevents it.
	StagedCopyState int

	// StagedCopyObservation is what InspectCurrentCopyStaged found for a
	// role's present copy. Registration, RegistrationID and Source are set
	// only for StagedCopyReadable. It is comparable:
	// VisitCurrentCopyStagedChanges requires today's observation to equal
	// the one the owner reviewed.
	StagedCopyObservation struct {
		// State says whether the staged changes can be listed.
		State StagedCopyState
		// Registration identifies the registration folder Git keeps for the
		// copy, by its device and inode numbers.
		Registration WorkingCopyFolder
		// RegistrationID is the registration's Highbay ID, or "" when it has
		// none.
		RegistrationID string
		// Source is the branch and commit the registration's HEAD names and
		// its exact index. Source.StagedEdits false means nothing is staged.
		Source CopySource
	}
)

const (
	// StagedCopyReadable means the staged changes can be listed.
	StagedCopyReadable StagedCopyState = iota + 1
	// StagedCopyNotLinked means no linked working copy of the project is at
	// the role's path now; InspectCurrentCopy says what is there.
	StagedCopyNotLinked
	// StagedCopyRegistrationLocked means git worktree lock holds the copy's
	// registration, so its staged changes are not offered for review.
	StagedCopyRegistrationLocked
	// StagedCopyIndexLocked means Git is writing the copy's index
	// (index.lock), so it cannot be read as one state until Git finishes.
	StagedCopyIndexLocked
	// StagedCopyUnreadable means HEAD names no commit, or the index is
	// missing, cannot be verified, or holds an entry the listing cannot
	// show: conflicted, marked assume-unchanged or skip-worktree, or only
	// marked to be added. The owner reviews them in the folder itself.
	StagedCopyUnreadable
)

// errStagedCopyNotReadable refuses a listing for an observation that is not
// StagedCopyReadable, which has no source to list against.
var errStagedCopyNotReadable = errors.New("only a readable observation of a working copy's staged changes can be listed")

// InspectCurrentCopyStaged opens the role's linked working copy in projectDir
// at <project>/<role.Folder>, as OpenCopy checks it, and reports whether its
// staged changes can be listed and, when they can, its registration and
// source. A git worktree lock or index.lock comes before the source, which
// is read as a restoration reads a deleted copy's: the commit HEAD names
// and an index whose every entry Git compares with its file. It writes
// nothing. A project that is not a Git repository or has no commit is
// refused as OpenCopy refuses it.
func InspectCurrentCopyStaged(ctx context.Context, projectDir string, role Role) (StagedCopyObservation, error) {
	observed, _, err := inspectCurrentCopyStaged(ctx, projectDir, role)
	return observed, err
}

// VisitCurrentCopyStagedChanges passes visit each path whose staged version
// in the role's present copy differs from reviewed.Source.Head, in Git's path
// order, until visit returns false, for an owner reviewing the copy's staged
// changes. It refuses with ErrCopySourceChanged when today's observation is
// not reviewed, compared before the listing and again after it, so every
// change visit saw belongs to the reviewed registration, HEAD and index.
// Edits to the copy's files that are not staged do not change the
// observation. It writes nothing, and reviewed must be StagedCopyReadable.
func VisitCurrentCopyStagedChanges(ctx context.Context, projectDir string, role Role,
	reviewed StagedCopyObservation, visit func(StagedCopyChange) bool) error {
	if reviewed.State != StagedCopyReadable {
		return errStagedCopyNotReadable
	}
	observed, c, err := inspectCurrentCopyStaged(ctx, projectDir, role)
	switch {
	case err != nil:
		return err
	case observed != reviewed:
		return ErrCopySourceChanged
	}
	if err := c.listStagedChanges(ctx, reviewed.Source.Head, visit); err != nil {
		return err
	}
	after, _, err := inspectCurrentCopyStaged(ctx, projectDir, role)
	switch {
	case err != nil:
		return err
	case after != reviewed:
		return ErrCopySourceChanged
	}
	return nil
}

// inspectCurrentCopyStaged reads what InspectCurrentCopyStaged reports and,
// when the staged changes can be listed, the registration they are read
// from.
func inspectCurrentCopyStaged(ctx context.Context, projectDir string,
	role Role) (StagedCopyObservation, copyRegistration, error) {
	w, found, err := OpenCopy(ctx, projectDir, role)
	switch {
	case errors.Is(err, ErrFolderInUse):
		return StagedCopyObservation{State: StagedCopyNotLinked}, copyRegistration{}, nil
	case err != nil:
		return StagedCopyObservation{}, copyRegistration{}, err
	case !found:
		return StagedCopyObservation{State: StagedCopyNotLinked}, copyRegistration{}, nil
	}
	// Every read below names only the registration Git keeps for the copy.
	c := copyRegistration{registration: w.gitDir}
	folder, id, err := currentRegistration(c.registration)
	if err != nil {
		return StagedCopyObservation{}, c, fmt.Errorf("identify the working copy's registration: %w", err)
	}
	locked, indexLocked, err := c.locks()
	switch {
	case err != nil:
		return StagedCopyObservation{}, c, err
	case locked:
		return StagedCopyObservation{State: StagedCopyRegistrationLocked}, c, nil
	case indexLocked:
		return StagedCopyObservation{State: StagedCopyIndexLocked}, c, nil
	}
	readable, err := c.readSource(ctx)
	switch {
	case err != nil:
		return StagedCopyObservation{}, c, err
	case !readable:
		return StagedCopyObservation{State: StagedCopyUnreadable}, c, nil
	}
	return StagedCopyObservation{
		State: StagedCopyReadable, Registration: folder, RegistrationID: id, Source: c.source,
	}, c, nil
}
