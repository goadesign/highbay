// This file recreates a missing working copy from the index Git keeps in
// its registration. A caller supplies either a held update or proof that
// the index matches the registered commit. Highbay writes the files
// into a new private folder inside that registration, compares the folder
// with the index, then publishes it at the copy's path with one rename that
// never replaces anything there. Nothing is written into the published copy,
// the registration's index and objects are only read, and no Git ref moves.
package testwriter

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/renameat"
)

type (
	// CopyRecreation names the private folder Highbay fills for one attempt
	// to recreate a deleted working copy. ClaimCopyRecreation creates it
	// empty inside the copy's registration, and the control plane saves it
	// with the held update before calling RecreateCopy, so a restart finds
	// the same folder. A retry the person asks for claims a new folder.
	CopyRecreation struct {
		// Stage is the folder's name inside the registration: one
		// highbay-recreate-* path element, checked again by every call.
		Stage string `json:"stage"`
		// Folder identifies the folder. Publishing renames it, so the
		// recreated copy keeps this identity at its path.
		Folder WorkingCopyFolder `json:"folder"`
	}

	// MissingCopyState says whether the deleted working copy of a held update
	// can be recreated from its registration, or what prevents it.
	MissingCopyState int

	// MissingCopyError refuses a recreation step, before any private folder's
	// contents are judged, with the state that prevents it.
	MissingCopyError struct {
		State MissingCopyState
	}

	// CopyRecreationState says where a claimed private folder is now.
	CopyRecreationState int

	// CopyRecreationObservation is where a claimed private folder is, for a
	// caller that lost RecreateCopy's result or restarted.
	CopyRecreationObservation struct {
		State CopyRecreationState
		// PrivateFolder is the absolute path of the claimed folder while it
		// is still in the registration Highbay recorded, whatever is at the
		// copy's path; otherwise it is empty. It names a folder of the
		// person's repository, so only the project owner may see it.
		PrivateFolder string
	}

	// missingCopy is what Highbay read about one deleted copy.
	missingCopy struct {
		// dir is the copy's path, <project>/<role.Folder>.
		dir string
		// project is the project folder holding dir.
		project string
		// registration is the copy's registration folder, set once it is
		// found to be the one the held update recorded.
		registration string
		// registrationFolder identifies registration.
		registrationFolder WorkingCopyFolder
		// index is the checksum that ends the registration's index, and
		// staged lists the index's entries, both set once the index is
		// verified.
		index  []byte
		staged []stagedEntry
	}

	// stagedEntry is one entry of a verified index.
	stagedEntry struct {
		// path is relative to the copy's root, slash-separated.
		path string
		// mode is Git's octal mode, such as 100644 or 160000.
		mode string
	}

	// absentPaths reads as the staged paths that a private folder lacks,
	// each ending in a NUL, as git checkout-index --stdin -z reads them. It
	// checks each path only when Git asks for more, so no second list of
	// the index's paths is kept.
	absentPaths struct {
		// stage is the private folder.
		stage string
		// staged holds the verified index's entries not yet checked.
		staged []stagedEntry
		// pending holds the rest of the last absent path read.
		pending []byte
	}
)

const (
	// MissingCopyRecreatable means nothing is at the copy's path and its
	// registration holds verified staged files Highbay can write again.
	MissingCopyRecreatable MissingCopyState = iota + 1
	// MissingCopyPresent means something is at the copy's path. The held
	// update's review applies to it; nothing is recreated.
	MissingCopyPresent
	// MissingCopyRegistrationGone means the project's repository no longer
	// registers the copy, so its staged files are gone with its index.
	MissingCopyRegistrationGone
	// MissingCopyRegistrationChanged means the repository registers another
	// copy at this path, or the recorded registration now names another
	// path because the copy was moved there.
	MissingCopyRegistrationChanged
	// MissingCopyRegistrationLocked means the registration is locked with
	// git worktree lock.
	MissingCopyRegistrationLocked
	// MissingCopyIndexLocked means the registration holds index.lock. Highbay
	// never removes it: the lock alone does not show whether Git is running.
	MissingCopyIndexLocked
	// MissingCopyBranchChanged means the registration's HEAD is not the held
	// update's branch, or the branch names neither of its commits.
	MissingCopyBranchChanged
	// MissingCopyStagedStateUnavailable means Highbay cannot compare files
	// with the staged ones: the index is missing, has no matching checksum,
	// changed during the call, or has an entry Git's comparison skips or
	// that has no staged content (conflicted, assume-unchanged,
	// skip-worktree, or only marked to be added).
	MissingCopyStagedStateUnavailable
	// MissingCopyUnsupportedLocation means the registration and the copy's
	// path are on different file systems, or the file system cannot rename
	// a folder without replacing what is at its destination.
	MissingCopyUnsupportedLocation
)

const (
	// CopyRecreationPrivate means the claimed folder is still in the
	// registration and nothing is at the copy's path.
	CopyRecreationPrivate CopyRecreationState = iota + 1
	// CopyRecreationInstalled means the claimed folder is at the copy's path
	// and the recorded registration still names that path.
	CopyRecreationInstalled
	// CopyRecreationOriginal means the original copy is back at its path.
	CopyRecreationOriginal
	// CopyRecreationOccupied means something else is at the copy's path.
	CopyRecreationOccupied
	// CopyRecreationLost means the claimed folder is in neither place.
	CopyRecreationLost
)

// stagePrefix starts the name of every folder ClaimCopyRecreation creates.
const stagePrefix = "highbay-recreate-"

var (
	// ErrCopyRecreationChanged means the claimed folder holds something
	// other than the staged files and Git's .git text: an entry that is not
	// staged, or a file, link or .git file whose content, mode or type
	// differs, such as one a call stopped writing or something else
	// changed. Highbay never writes into it again or deletes it; a retry
	// claims a new folder. The folder's path is in InspectCopyRecreation's
	// PrivateFolder.
	ErrCopyRecreationChanged = errors.New("Highbay's private copy of the deleted working copy does not match its staged files")
	// errCopyRecreationPublished refuses to remove a folder that is now the
	// working copy.
	errCopyRecreationPublished = errors.New("the private copy is the working copy now, so it is not removed")
	// errUnknownEntry stops a walk of a private folder at an entry that is
	// not a staged path, a folder holding one, or .git.
	errUnknownEntry = errors.New("the private copy holds an entry that is not staged")
	// errUncomparedEntry stops the index listing at an entry Git's file
	// comparison would not check: conflicted, assume-unchanged or
	// skip-worktree.
	errUncomparedEntry = errors.New("the working copy's index holds an entry Git does not compare with its file")
)

// InspectMissingCopy reports whether the deleted working copy of update at
// <project>/<role.Folder> can be recreated. It reads the project's repository
// and the copy's registration and writes nothing. The other recreation calls
// run the same check and refuse with a *MissingCopyError holding its state.
func InspectMissingCopy(ctx context.Context, projectDir string, role Role, update CopyAdvance) (MissingCopyState, error) {
	state, _, err := inspectMissingCopy(ctx, projectDir, role, update)
	return state, err
}

// ClaimCopyRecreation creates one new, empty private folder with a random
// name in the deleted copy's registration and returns its name and
// identity. It writes nothing else and never adopts an existing folder. Like
// Git's own copies, the folder's permissions follow the process's umask. The
// caller saves the result with the held update before calling RecreateCopy.
// A folder whose result was never saved stays empty and blocks nothing.
func ClaimCopyRecreation(ctx context.Context, projectDir string, role Role, update CopyAdvance) (CopyRecreation, error) {
	state, c, err := inspectMissingCopy(ctx, projectDir, role, update)
	if err != nil {
		return CopyRecreation{}, err
	}
	if state != MissingCopyRecreatable {
		return CopyRecreation{}, &MissingCopyError{State: state}
	}
	stage := filepath.Join(c.registration, stagePrefix+strings.ToLower(rand.Text()))
	if err := os.Mkdir(stage, 0o777); err != nil {
		return CopyRecreation{}, privateFolderError("create", err)
	}
	folder, err := folderIdentity(stage)
	if err != nil {
		return CopyRecreation{}, privateFolderError("identify", err)
	}
	return CopyRecreation{Stage: filepath.Base(stage), Folder: folder}, nil
}

// RecreateCopy fills the saved private folder with the staged files, then
// publishes it at the copy's path once every entry in it matches the index:
// .git names the registration, every staged file is there with its content,
// mode and type, and nothing else is. It writes only into a folder whose
// entries all match already, as ClaimCopyRecreation or a call that stopped
// left it, and then only the .git file and staged files the folder lacks,
// replacing nothing. Any other folder, including one with an empty or
// partly written file, refuses with ErrCopyRecreationChanged and is never
// written again. Just before the rename it checks again that the index did
// not change and nothing locks the copy.
//
// It returns CopyRecreationInstalled once the folder is the copy, including
// when an earlier call published it. When the original copy or anything else
// won the path, it returns CopyRecreationOriginal or CopyRecreationOccupied
// and the folder stays private; when the folder is gone, CopyRecreationLost.
// These are results, not errors. A *MissingCopyError refuses before the
// folder is judged.
//
// The rename is saved to disk before it returns. The files are not, as Git
// never saves checked-out files to disk either: after a crash, the held
// update's review shows any file that did not survive, and the staged files
// stay in the registration's index and objects.
func RecreateCopy(ctx context.Context, projectDir string, role Role, update CopyAdvance,
	recreation CopyRecreation) (CopyRecreationState, error) {
	return recreateCopy(ctx, projectDir, role, update, recreation, func() {})
}

// InspectCopyRecreation reports where the saved private folder is and, while
// the folder is still in the recorded registration, its path. It compares
// folder identities only and writes nothing. It refuses with a
// *MissingCopyError when the path holds the original copy or the folder but
// the recorded registration no longer names the path, and when the path is
// empty and the repository registers another copy for it.
func InspectCopyRecreation(ctx context.Context, projectDir string, role Role, update CopyAdvance,
	recreation CopyRecreation) (CopyRecreationObservation, error) {
	if err := recreation.check(); err != nil {
		return CopyRecreationObservation{}, err
	}
	c, err := locateMissingCopy(ctx, projectDir, role)
	if err != nil {
		return CopyRecreationObservation{}, err
	}
	registered, err := c.findRegistration(ctx, role, update.Registration)
	if err != nil {
		return CopyRecreationObservation{}, err
	}
	state, present, err := c.pathState(registered, update, recreation)
	if err != nil {
		return CopyRecreationObservation{}, err
	}
	var private string
	if registered == MissingCopyRecreatable && state != CopyRecreationInstalled {
		stage := filepath.Join(c.registration, recreation.Stage)
		found, err := sameFolder(stage, recreation.Folder)
		if err != nil {
			return CopyRecreationObservation{}, privateFolderError("inspect", err)
		}
		if found {
			private = stage
		}
	}
	switch {
	case present:
	case private != "":
		state = CopyRecreationPrivate
	case registered == MissingCopyRegistrationChanged:
		return CopyRecreationObservation{}, &MissingCopyError{State: registered}
	default:
		state = CopyRecreationLost
	}
	return CopyRecreationObservation{State: state, PrivateFolder: private}, nil
}

// RemoveCopyRecreation deletes the saved private folder once the held update
// resolved without it, for example after the original copy came back. It
// first examines every entry and deletes nothing unless each one is the .git
// file naming the registration, a staged file matching the index, or a
// folder holding them; staged files the folder lacks are fine. It then
// removes those entries one by one, so anything that appears meanwhile
// stops it. A folder that is gone already, including with a registration Git
// pruned, is not an error. It refuses a folder that is now the working copy,
// refuses with ErrCopyRecreationChanged a folder holding anything else, and
// refuses with a *MissingCopyError when the registration changed or its
// index cannot be compared.
func RemoveCopyRecreation(ctx context.Context, projectDir string, role Role, update CopyAdvance,
	recreation CopyRecreation) error {
	if err := recreation.check(); err != nil {
		return err
	}
	c, err := locateMissingCopy(ctx, projectDir, role)
	if err != nil {
		return err
	}
	registered, err := c.findRegistration(ctx, role, update.Registration)
	switch {
	case err != nil:
		return err
	case registered == MissingCopyRegistrationGone:
		return nil
	case registered != MissingCopyRecreatable:
		return &MissingCopyError{State: registered}
	}
	stage := filepath.Join(c.registration, recreation.Stage)
	private, err := sameFolder(stage, recreation.Folder)
	if err != nil {
		return privateFolderError("inspect", err)
	}
	if !private {
		published, err := sameFolder(c.dir, recreation.Folder)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", c.dir, err)
		}
		if published {
			return errCopyRecreationPublished
		}
		return nil
	}
	state, err := c.inspectIndex(ctx)
	if err != nil {
		return err
	}
	if state != MissingCopyRecreatable {
		return &MissingCopyError{State: state}
	}
	entries, err := c.stageEntries(ctx, stage, true)
	if err != nil {
		return err
	}
	for _, entry := range append(entries, stage) {
		if err := os.Remove(entry); err != nil {
			return privateFolderError("remove", err)
		}
	}
	return nil
}

// Error describes the state that refused the recreation step.
func (e *MissingCopyError) Error() string {
	switch e.State {
	case MissingCopyRecreatable:
		return "the deleted working copy can be recreated"
	case MissingCopyPresent:
		return "a folder or file is at the working copy's path"
	case MissingCopyRegistrationGone:
		return "the project's repository no longer registers the deleted working copy, so its staged files are gone"
	case MissingCopyRegistrationChanged:
		return "the project's repository registers another working copy for this path, or the working copy moved"
	case MissingCopyRegistrationLocked:
		return "the deleted working copy's registration is locked with git worktree lock"
	case MissingCopyIndexLocked:
		return "the deleted working copy's index is locked (index.lock)"
	case MissingCopyBranchChanged:
		return "the deleted working copy is no longer on the branch and commit of its held update"
	case MissingCopyStagedStateUnavailable:
		return "Highbay cannot compare files with the deleted working copy's staged files"
	case MissingCopyUnsupportedLocation:
		return "the file system cannot recreate the working copy at its path without risking what is there"
	default:
		return fmt.Sprintf("unknown missing working copy state %d", e.State)
	}
}

// Read copies into p what fits of the next absent path. A path the folder
// holds, as a file, a link or a folder, is skipped; one that cannot be
// checked stops the listing with that error.
func (a *absentPaths) Read(p []byte) (int, error) {
	for len(a.pending) == 0 {
		if len(a.staged) == 0 {
			return 0, io.EOF
		}
		entry := a.staged[0]
		a.staged = a.staged[1:]
		_, err := os.Lstat(filepath.Join(a.stage, filepath.FromSlash(entry.path)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			a.pending = append(append(a.pending, entry.path...), 0)
		case err != nil:
			return 0, err
		}
	}
	n := copy(p, a.pending)
	a.pending = a.pending[n:]
	return n, nil
}

// recreateCopy is RecreateCopy with beforeRename, which runs just before the
// publishing rename so a test can put something at the path first.
func recreateCopy(ctx context.Context, projectDir string, role Role, update CopyAdvance,
	recreation CopyRecreation, beforeRename func()) (CopyRecreationState, error) {
	if err := recreation.check(); err != nil {
		return 0, err
	}
	state, c, err := inspectMissingCopy(ctx, projectDir, role, update)
	if err != nil {
		return 0, err
	}
	if state == MissingCopyPresent {
		return c.occupiedState(ctx, role, update, recreation)
	}
	if state != MissingCopyRecreatable {
		return 0, &MissingCopyError{State: state}
	}
	stage := filepath.Join(c.registration, recreation.Stage)
	if private, err := sameFolder(stage, recreation.Folder); err != nil {
		return 0, privateFolderError("inspect", err)
	} else if !private {
		return CopyRecreationLost, nil
	}

	if err := c.completeStage(ctx, stage); err != nil {
		return 0, err
	}

	// Check the copy again just before publishing: the comparison read every
	// file, and Git or the person may have acted meanwhile.
	state, again, err := inspectMissingCopy(ctx, projectDir, role, update)
	if err != nil {
		return 0, err
	}
	if state == MissingCopyPresent {
		return c.occupiedState(ctx, role, update, recreation)
	}
	if state != MissingCopyRecreatable {
		return 0, &MissingCopyError{State: state}
	}
	if !bytes.Equal(again.index, c.index) {
		return 0, &MissingCopyError{State: MissingCopyStagedStateUnavailable}
	}
	if private, err := sameFolder(stage, recreation.Folder); err != nil {
		return 0, privateFolderError("inspect", err)
	} else if !private {
		return CopyRecreationLost, nil
	}
	beforeRename()
	err = c.publishStage(stage)
	switch {
	case errors.Is(err, fs.ErrExist):
		return c.occupiedState(ctx, role, update, recreation)
	case errors.Is(err, renameat.ErrUnsupported) || errors.Is(err, unix.EXDEV):
		return 0, &MissingCopyError{State: MissingCopyUnsupportedLocation}
	case err != nil:
		return 0, err
	}
	return c.occupiedState(ctx, role, update, recreation)
}

// inspectMissingCopy reads what InspectMissingCopy reports and, when the copy
// is recreatable, the registration and its verified index.
func inspectMissingCopy(ctx context.Context, projectDir string, role Role,
	update CopyAdvance) (MissingCopyState, missingCopy, error) {
	c, err := locateMissingCopy(ctx, projectDir, role)
	if err != nil {
		return 0, c, err
	}
	if _, err := os.Lstat(c.dir); err == nil {
		return MissingCopyPresent, c, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, c, fmt.Errorf("inspect %s: %w", c.dir, err)
	}
	state, err := c.findRegistration(ctx, role, update.Registration)
	if err != nil || state != MissingCopyRecreatable {
		return state, c, err
	}
	state, err = c.inspectRegistration(ctx, update)
	return state, c, err
}

// locateMissingCopy resolves the project folder and the role's copy path in
// it, <project>/<role.Folder>, as OpenCopy does.
func locateMissingCopy(ctx context.Context, projectDir string, role Role) (missingCopy, error) {
	project, _, err := resolveProject(ctx, projectDir)
	if err != nil {
		return missingCopy{}, err
	}
	return missingCopy{dir: filepath.Join(project, role.Folder), project: project}, nil
}

// registrationElsewhere reports whether the repository still keeps the
// registration identified by saved, under any name.
func registrationElsewhere(ctx context.Context, project string, saved WorkingCopyFolder) (bool, error) {
	common, err := git(ctx, project, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return false, err
	}
	admins := filepath.Join(common, "worktrees")
	entries, err := os.ReadDir(admins)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("list the repository's linked working copies: %w", err)
	}
	for _, e := range entries {
		found, err := sameFolder(filepath.Join(admins, e.Name()), saved)
		if err != nil {
			return false, fmt.Errorf("inspect the linked working copy registration %s: %w", e.Name(), err)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// sameFolder reports whether path is the directory folder identifies. Its
// error is folderIdentity's, which names no path: callers say which one.
func sameFolder(path string, folder WorkingCopyFolder) (bool, error) {
	found, err := folderIdentity(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrFolderInUse):
		return false, nil
	case err != nil:
		return false, err
	}
	return found == folder, nil
}

// privateFolderError describes a failed action on the private folder without
// its path, which only CopyRecreationObservation.PrivateFolder carries. It
// keeps a file operation's error number and a git command's exit status or
// cancellation; a git command's arguments and output would name the folder.
func privateFolderError(action string, err error) error {
	if err == nil {
		return nil
	}
	var pathErr *fs.PathError
	var exit *exec.ExitError
	switch {
	case errors.As(err, &pathErr):
		err = fmt.Errorf("%s: %w", pathErr.Op, pathErr.Err)
	case errors.Is(err, context.Canceled):
		err = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		err = context.DeadlineExceeded
	case errors.As(err, &exit):
		err = exit
	default:
		var errno unix.Errno
		switch {
		case errors.As(err, &errno):
			err = errno
		case errors.Is(err, ErrFolderInUse):
			err = ErrFolderInUse
		default:
			return fmt.Errorf("%s Highbay's private copy of the deleted working copy: git failed", action)
		}
	}
	return fmt.Errorf("%s Highbay's private copy of the deleted working copy: %w", action, err)
}

// indexChecksum returns the checksum that ends a Git index file when the
// file starts with Git's index signature and the checksum, computed with
// the repository's object format, matches the rest. A zero checksum, which
// index.skipHash writes, cannot be verified.
func indexChecksum(raw []byte, format string) ([]byte, bool) {
	var sum hash.Hash
	switch format {
	case "sha1":
		sum = sha1.New()
	case "sha256":
		sum = sha256.New()
	default:
		return nil, false
	}
	size := sum.Size()
	if len(raw) < 12+size || string(raw[:4]) != "DIRC" {
		return nil, false
	}
	body, trailer := raw[:len(raw)-size], raw[len(raw)-size:]
	if !slices.ContainsFunc(trailer, func(b byte) bool { return b != 0 }) {
		return nil, false
	}
	sum.Write(body)
	return trailer, bytes.Equal(sum.Sum(nil), trailer)
}

// syncFolder makes folder's entries durable.
func syncFolder(folder string) error {
	f, err := os.Open(folder)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// check refuses a saved name that is not one folder ClaimCopyRecreation
// could have created.
func (r CopyRecreation) check() error {
	if !strings.HasPrefix(r.Stage, stagePrefix) || len(r.Stage) == len(stagePrefix) ||
		filepath.Base(r.Stage) != r.Stage {
		return fmt.Errorf("the saved private copy name %q is not one folder Highbay created", r.Stage)
	}
	return nil
}

// findRegistration finds the registration that names c.dir and returns
// MissingCopyRecreatable when it is the one the held update recorded.
func (c *missingCopy) findRegistration(ctx context.Context, role Role, saved WorkingCopyFolder) (MissingCopyState, error) {
	registration, err := registeredCopy(ctx, c.project, c.dir, role)
	if errors.Is(err, ErrFolderInUse) {
		moved, err := registrationElsewhere(ctx, c.project, saved)
		if err != nil {
			return 0, err
		}
		if moved {
			return MissingCopyRegistrationChanged, nil
		}
		return MissingCopyRegistrationGone, nil
	}
	if err != nil {
		return 0, err
	}
	folder, err := folderIdentity(registration)
	if err != nil {
		return 0, fmt.Errorf("identify the working copy's registration: %w", err)
	}
	if folder != saved {
		return MissingCopyRegistrationChanged, nil
	}
	c.registration, c.registrationFolder = registration, folder
	return MissingCopyRecreatable, nil
}

// inspectRegistration checks the found registration's location, locks and
// branch, then its index, reading only its HEAD, index and objects.
func (c *missingCopy) inspectRegistration(ctx context.Context, update CopyAdvance) (MissingCopyState, error) {
	state, err := c.inspectRegistrationLocation()
	if err != nil || state != MissingCopyRecreatable {
		return state, err
	}
	head, err := c.query(ctx, "symbolic-ref", "--quiet", "HEAD")
	if exitCode(err) == 1 || err == nil && head != "refs/heads/"+update.Branch {
		return MissingCopyBranchChanged, nil
	}
	if err != nil {
		return 0, err
	}
	tip, err := c.query(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", head+"^{commit}")
	if exitCode(err) == 1 || err == nil && tip != update.From && tip != update.To {
		return MissingCopyBranchChanged, nil
	}
	if err != nil {
		return 0, err
	}
	return c.inspectIndex(ctx)
}

// inspectRegistrationLocation confirms the private folder can be renamed
// to the copy's path and neither Git lock prevents reading its index.
func (c *missingCopy) inspectRegistrationLocation() (MissingCopyState, error) {
	parent, err := folderIdentity(c.project)
	if err != nil {
		return 0, fmt.Errorf("identify the project folder: %w", err)
	}
	if parent.Device != c.registrationFolder.Device {
		return MissingCopyUnsupportedLocation, nil
	}
	for _, lock := range []struct {
		name  string
		state MissingCopyState
	}{
		{"locked", MissingCopyRegistrationLocked},
		{"index.lock", MissingCopyIndexLocked},
	} {
		_, err := os.Lstat(filepath.Join(c.registration, lock.name))
		if err == nil {
			return lock.state, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return 0, fmt.Errorf("inspect %s in the working copy's registration: %w", lock.name, err)
		}
	}
	return MissingCopyRecreatable, nil
}

// inspectIndex verifies the registration's index and reads its entries. It
// refuses an index Git's file comparison cannot fully check: one without a
// matching checksum, or with an entry that is conflicted, marked
// assume-unchanged or skip-worktree, or only marked to be added.
func (c *missingCopy) inspectIndex(ctx context.Context) (MissingCopyState, error) {
	raw, err := os.ReadFile(filepath.Join(c.registration, "index"))
	if errors.Is(err, fs.ErrNotExist) {
		return MissingCopyStagedStateUnavailable, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the working copy's index: %w", err)
	}
	format, err := c.query(ctx, "rev-parse", "--show-object-format")
	if err != nil {
		return 0, err
	}
	checksum, verified := indexChecksum(raw, format)
	if !verified {
		return MissingCopyStagedStateUnavailable, nil
	}
	// Every entry is kept for the folder's comparison. H marks an entry Git
	// compares with its file, at stage 0 when not conflicted.
	var staged []stagedEntry
	err = listIndex(ctx, c.registration, c.repo(), func(entry indexEntry) error {
		if entry.tag != 'H' || entry.stage != "0" {
			return errUncomparedEntry
		}
		staged = append(staged, stagedEntry{path: entry.path, mode: entry.mode})
		return nil
	})
	if errors.Is(err, errUncomparedEntry) {
		return MissingCopyStagedStateUnavailable, nil
	}
	if err != nil {
		return 0, err
	}
	// A path only marked to be added (git add -N) has no staged content, yet
	// it is listed as an ordinary entry of an empty file. Diffed against
	// HEAD, it shows only when such paths count as in the index: as added,
	// or as modified instead of deleted for a committed path. Both listings
	// grow with the staged changes, so only their digests are compared.
	added := func(ita string) ([]byte, error) {
		digest := sha256.New()
		err := gitEntries(ctx, c.registration, nil, func(entry string) error {
			_, err := digest.Write([]byte(entry + "\x00"))
			return err
		}, append(c.repo(), "diff-index", "--cached", "--name-status", "-z", "--no-renames",
			"--diff-filter=AD", ita, "HEAD", "--")...)
		return digest.Sum(nil), err
	}
	withMarked, err := added("--ita-visible-in-index")
	if err != nil {
		return 0, err
	}
	withoutMarked, err := added("--ita-invisible-in-index")
	if err != nil {
		return 0, err
	}
	if !bytes.Equal(withMarked, withoutMarked) {
		return MissingCopyStagedStateUnavailable, nil
	}
	c.index, c.staged = checksum, staged
	return MissingCopyRecreatable, nil
}

// completeStage finishes a private folder whose entries all match the
// index, then verifies that every staged file is present and matches.
func (c missingCopy) completeStage(ctx context.Context, stage string) error {
	if _, err := c.stageEntries(ctx, stage, true); err != nil {
		return err
	}
	if err := c.writeMissing(ctx, stage); err != nil {
		return err
	}
	_, err := c.stageEntries(ctx, stage, false)
	return err
}

// publishStage moves the verified folder to the copy's path, replacing
// nothing, and saves the rename before the caller records success.
func (c missingCopy) publishStage(stage string) error {
	if err := renameat.NoReplace(unix.AT_FDCWD, stage, unix.AT_FDCWD, c.dir); err != nil {
		return fmt.Errorf("publish the recreated working copy: %w", err)
	}
	if err := errors.Join(syncFolder(c.registration), syncFolder(c.project)); err != nil {
		return fmt.Errorf("save the recreated working copy's rename: %w", err)
	}
	return nil
}

// writeMissing writes the .git file and each staged file that the private
// folder stage lacks, once stageEntries found every entry already there
// matching the index. It replaces nothing: the .git file is only created,
// and Git writes only the staged paths absent from the folder. Git writes
// each file directly, so a call that stops leaves complete files the next
// call keeps, or a file the comparison refuses.
func (c missingCopy) writeMissing(ctx context.Context, stage string) error {
	pointer, err := c.pointer()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(stage, ".git"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	switch {
	case errors.Is(err, fs.ErrExist):
		// The comparison found the .git text Git writes, and checks it again.
	case err != nil:
		return privateFolderError("create the .git file of", err)
	default:
		_, err = f.WriteString(pointer)
		if err := errors.Join(err, f.Close()); err != nil {
			return privateFolderError("write the .git file of", err)
		}
	}
	return c.checkout(ctx, stage, &absentPaths{stage: stage, staged: c.staged})
}

// checkout writes the staged files that paths names, each ending in a NUL,
// into the private folder stage. Without --force, git checkout-index writes
// no path where something exists: a path that appeared after the caller
// found it absent fails the call and stays as it is. Without -u, the index
// is only read.
func (c missingCopy) checkout(ctx context.Context, stage string, paths io.Reader) error {
	wc := WorkingCopy{dir: c.dir, gitDir: c.registration}
	args := append(wc.repo(stage), "checkout-index", "--stdin", "-z")
	cmd, stderr := gitCommand(ctx, stage, nil, args)
	cmd.Stdin = paths
	if err := cmd.Run(); err != nil {
		return privateFolderError("write the staged files into", gitFailed(args, err, stderr))
	}
	return nil
}

// stageEntries compares every entry of the private folder stage with the
// verified index and returns them with each folder after what it holds. The
// folder matches when .git names the registration, every other entry is a
// staged path or a folder holding staged paths, and Git finds each staged
// file there with its staged content, mode and type. With missingAllowed,
// staged files the folder lacks are fine, and so is a missing .git. Any
// other difference is ErrCopyRecreationChanged. It writes nothing: git
// status reads the registration's index without refreshing it.
func (c missingCopy) stageEntries(ctx context.Context, stage string, missingAllowed bool) ([]string, error) {
	pointer, err := c.pointer()
	if err != nil {
		return nil, err
	}
	gitFile := filepath.Join(stage, ".git")
	info, err := os.Lstat(gitFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !missingAllowed {
			return nil, ErrCopyRecreationChanged
		}
	case err != nil:
		return nil, privateFolderError("inspect the .git file of", err)
	case !info.Mode().IsRegular() || info.Size() != int64(len(pointer)):
		return nil, ErrCopyRecreationChanged
	default:
		raw, err := os.ReadFile(gitFile)
		if err != nil {
			return nil, privateFolderError("read the .git file of", err)
		}
		if string(raw) != pointer {
			return nil, ErrCopyRecreationChanged
		}
	}

	// Walk every entry: git status reports neither empty folders nor
	// entries that are not files, folders or links.
	modes := make(map[string]string, len(c.staged))
	folders := map[string]bool{}
	for _, entry := range c.staged {
		modes[entry.path] = entry.mode
		for dir := path.Dir(entry.path); dir != "."; dir = path.Dir(dir) {
			folders[dir] = true
		}
	}
	var entries []string
	err = filepath.WalkDir(stage, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(stage, name)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		mode, staged := modes[rel]
		switch {
		case rel == ".":
			return nil
		case rel == ".git" && d.Type().IsRegular():
		case d.IsDir() && (folders[rel] || mode == "160000"):
		case (d.Type().IsRegular() || d.Type() == fs.ModeSymlink) && staged && mode != "160000":
		default:
			return errUnknownEntry
		}
		entries = append(entries, name)
		return nil
	})
	if errors.Is(err, errUnknownEntry) {
		return nil, ErrCopyRecreationChanged
	}
	if err != nil {
		return nil, privateFolderError("read", err)
	}

	// Compare each staged file's content, mode and type. These settings apply
	// to this read only: modes count, and a file is reread unless all of its
	// metadata matches the index, which recorded the deleted copy's files.
	// Status lists staged changes and missing files too, so it grows with
	// both and is read as git prints it.
	wc := WorkingCopy{dir: c.dir, gitDir: c.registration}
	err = gitEntries(ctx, stage, nil, func(entry string) error {
		// Only the files' status compares the folder with the index.
		change, err := parseStatusEntry(entry)
		if err == nil && change.Worktree != ' ' && (!missingAllowed || change.Worktree != 'D') {
			err = ErrCopyRecreationChanged
		}
		return err
	}, append(wc.repo(stage),
		"-c", "core.fileMode=true", "-c", "core.checkStat=default", "-c", "core.trustctime=true",
		"status", "--porcelain", "-z", "--no-renames", "--untracked-files=no", "--ignore-submodules=none")...)
	if errors.Is(err, ErrCopyRecreationChanged) {
		return nil, err
	}
	if err != nil {
		return nil, privateFolderError("compare the staged files with", err)
	}
	slices.Reverse(entries)
	return entries, nil
}

// pathState reports what is at the copy's path, or false when nothing is.
// registered is findRegistration's result: the original copy and the claimed
// folder count only while the recorded registration names the path, and
// otherwise refuse with a *MissingCopyError.
func (c missingCopy) pathState(registered MissingCopyState, update CopyAdvance,
	recreation CopyRecreation) (CopyRecreationState, bool, error) {
	folder, err := folderIdentity(c.dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 0, false, nil
	case errors.Is(err, ErrFolderInUse):
		return CopyRecreationOccupied, true, nil
	case err != nil:
		return 0, false, fmt.Errorf("inspect %s: %w", c.dir, err)
	case folder != update.Folder && folder != recreation.Folder:
		return CopyRecreationOccupied, true, nil
	case registered != MissingCopyRecreatable:
		return 0, true, &MissingCopyError{State: registered}
	case folder == update.Folder:
		return CopyRecreationOriginal, true, nil
	default:
		return CopyRecreationInstalled, true, nil
	}
}

// occupiedState is pathState, with the registration found again, for a path
// a check just found occupied. A path that is empty again changed while
// Highbay was recreating the copy.
func (c *missingCopy) occupiedState(ctx context.Context, role Role, update CopyAdvance,
	recreation CopyRecreation) (CopyRecreationState, error) {
	registered, err := c.findRegistration(ctx, role, update.Registration)
	if err != nil {
		return 0, err
	}
	state, present, err := c.pathState(registered, update, recreation)
	if err == nil && !present {
		return 0, fmt.Errorf("%s emptied again while Highbay recreated the working copy", c.dir)
	}
	return state, err
}

// pointer returns the .git file text Git writes for the copy at c.dir: the
// registration's path, relative to the copy when the registration records
// the copy by a relative path.
func (c missingCopy) pointer() (string, error) {
	recorded, err := os.ReadFile(filepath.Join(c.registration, "gitdir"))
	if err != nil {
		return "", fmt.Errorf("read the working copy's registration: %w", err)
	}
	registration, err := abspath.Eval(c.registration)
	if err != nil {
		return "", fmt.Errorf("resolve the working copy's registration: %w", err)
	}
	if !filepath.IsAbs(strings.TrimSpace(string(recorded))) {
		if registration, err = filepath.Rel(c.dir, registration); err != nil {
			return "", fmt.Errorf("relate the working copy to its registration: %w", err)
		}
	}
	return "gitdir: " + registration + "\n", nil
}

// query runs a git command that reads only the registration's HEAD, index
// and objects, never a working copy's files: the copy is gone.
func (c missingCopy) query(ctx context.Context, args ...string) (string, error) {
	return git(ctx, c.registration, nil, append(c.repo(), args...)...)
}

// repo returns the arguments that make git run on the registration alone,
// as query does, for a listing read through gitEntries.
func (c missingCopy) repo() []string {
	return []string{"--git-dir=" + c.registration}
}
