// This file restores a working copy that was deleted while its registration
// survives in the project's repository, for a project owner who chose to
// restore it from what Git has staged today. The staged files survive only in
// that registration's index and the repository's objects. Highbay writes them
// into a new private folder directly in the repository's common Git folder,
// compares the folder with the index, then publishes it at the copy's path
// with one rename that never replaces anything there. The registration's
// index and objects are only read, and no Git ref moves.
//
// Nothing continues an earlier attempt. A claim holds the registration, its
// index and its new folder open until it is closed, and nothing reopens a
// claim from its saved record. A folder an attempt left stays where it is,
// as evidence the owner can open, and each attempt the owner asks for claims
// a new folder.
package testwriter

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/renameat"
)

type (
	// CopySource is the staged state a restoration copies: the branch and
	// commit the registration's HEAD names and its exact index. The owner
	// reviews one source with its registration; claiming requires today's
	// observation to equal the reviewed one, and publishing today's source
	// to equal it, so a restoration never copies a state nobody reviewed.
	// The saved CopyPreparation keeps it after it stops being current.
	CopySource struct {
		// Branch is the local branch HEAD names, as Git stores its name
		// without refs/heads/, or "" when HEAD names no local branch, as when
		// it is detached.
		Branch string `json:"branch"`
		// Head is the full ID of the commit HEAD names.
		Head string `json:"head"`
		// Index is the hexadecimal checksum that ends the registration's index
		// file. Git writes a new checksum whenever it writes the index.
		Index string `json:"index"`
		// StagedEdits says whether the index differs from Head's tree: the
		// restored copy then shows those staged changes.
		StagedEdits bool `json:"staged_edits"`
	}

	// MissingCopyObservation is what InspectMissingCopy found for a role's
	// path. It is comparable: ClaimCopyRestoration requires today's
	// observation to equal the one the owner reviewed.
	MissingCopyObservation struct {
		// State says whether the copy can be restored, or what prevents it.
		State MissingCopyState
		// Registration identifies the registration the repository keeps for
		// the path today, and RegistrationID is the ID Highbay gave it, or ""
		// when it has none. Both are zero when State is MissingCopyPresent or
		// MissingCopyRegistrationGone.
		Registration   WorkingCopyFolder
		RegistrationID string
		// Source is the staged state a restoration would copy. It is set only
		// when State is MissingCopyRecreatable.
		Source CopySource
	}

	// StagedCopyChange is one path whose staged version differs from the
	// commit a CopySource names, as git diff-index --cached --raw reports it.
	StagedCopyChange struct {
		// Path is relative to the copy's root and slash-separated, as Git
		// stores it.
		Path string
		// BeforeMode and BeforeOID are the path's octal mode and object ID in
		// the commit. Both are empty when the change adds the path.
		BeforeMode, BeforeOID string
		// AfterMode and AfterOID are its staged mode and object ID. Both are
		// empty when the change deletes the path.
		AfterMode, AfterOID string
	}

	// CopyPreparation is the saved record of one restoration: the source it
	// copies, the registration it restores and the private folder it made.
	// The control plane saves it with the hold as soon as the claim
	// returns, so that after a restart InspectCopyPreparation can say where
	// the folder is. Nothing continues a restoration from it.
	CopyPreparation struct {
		// Source is the reviewed staged state the restoration copies.
		Source CopySource `json:"source"`
		// Registration and RegistrationID identify the registration the
		// restoration publishes the folder for, as the claim found it.
		Registration   WorkingCopyFolder `json:"registration"`
		RegistrationID string            `json:"registration_id"`
		// Stage is the private folder's name directly in the repository's
		// common Git folder: one highbay-preparation-* path element.
		Stage string `json:"stage"`
		// Folder identifies the private folder. Publishing renames it, so the
		// restored copy keeps this identity at its path.
		Folder WorkingCopyFolder `json:"folder"`
	}

	// CopyRestoration is one live restoration of a deleted working copy,
	// from ClaimCopyRestoration until Close. It holds open the project
	// folder, the common Git folder, the registration, its index and the
	// private folder, so each check compares a path with a file whose device
	// and inode numbers no other file can take meanwhile. It belongs to the
	// one operation that claimed it and is not safe for concurrent use.
	CopyRestoration struct {
		// c is what the claim read about the missing copy: its path, its
		// registration and the verified index entries.
		c missingCopy
		// record is what Record returns.
		record CopyPreparation
		// project, common, registration, index and stage are the held files.
		project, common, registration, index, stage *os.File
		// used is set once Restore starts, and closed once Close runs.
		used, closed bool
	}

	// MissingCopyState says whether a role's deleted working copy can be
	// restored from its registration, or what prevents it.
	MissingCopyState int

	// MissingCopyError refuses a restoration step with the state that
	// prevents it, before any private folder's contents are judged.
	MissingCopyError struct {
		State MissingCopyState
	}

	// CopyRecreationState says where a restoration's private folder is.
	CopyRecreationState int

	// CopyRecreationObservation is where a saved restoration's private
	// folder is, for a caller that lost Restore's result or restarted.
	CopyRecreationObservation struct {
		State CopyRecreationState
		// PrivateFolder is the private folder's absolute path while it is
		// still at its name in the repository's common Git folder, whatever
		// is at the copy's path, and empty otherwise. It names a folder of
		// the person's repository, so only the project owner may see it.
		PrivateFolder string
	}

	// RegistrationLocation says where a registration with recorded device
	// and inode numbers is today. It guides wording only, and never
	// authorizes anything.
	RegistrationLocation int

	// restoreHooks run inside Restore for a test: afterFill once Git wrote
	// the staged files into the private folder, and beforeRename after the
	// last check and just before the publishing rename.
	restoreHooks struct {
		afterFill    func(stage string)
		beforeRename func()
	}
)

const (
	// MissingCopyRecreatable means nothing is at the copy's path and its
	// registration holds verified staged files Highbay can write again.
	MissingCopyRecreatable MissingCopyState = iota + 1
	// MissingCopyPresent means something is at the copy's path, so nothing
	// is restored. InspectCurrentCopy says what it is.
	MissingCopyPresent
	// MissingCopyRegistrationGone means no registration in the project's
	// repository names the copy's path, so no staged files are left there.
	MissingCopyRegistrationGone
	// MissingCopyRegistrationLocked means the registration is locked with
	// git worktree lock.
	MissingCopyRegistrationLocked
	// MissingCopyIndexLocked means the registration holds index.lock. Highbay
	// never removes it: the lock alone does not show whether Git is running.
	MissingCopyIndexLocked
	// MissingCopyStagedStateUnavailable means Highbay cannot compare files
	// with the staged ones: HEAD names no commit, or the index is missing,
	// has no matching checksum, or has an entry Git's comparison skips or
	// that has no staged content (conflicted, assume-unchanged,
	// skip-worktree, or only marked to be added).
	MissingCopyStagedStateUnavailable
	// MissingCopyUnsupportedLocation means the repository's common Git
	// folder, where the private folder is made, is on another file system
	// than the copy's path, or the file system cannot rename a folder
	// without replacing what is at its destination.
	MissingCopyUnsupportedLocation
)

const (
	// CopyRecreationPrivate means the private folder is still at its name in
	// the common Git folder and nothing is at the copy's path.
	CopyRecreationPrivate CopyRecreationState = iota + 1
	// CopyRecreationInstalled means the private folder is at the copy's path
	// and the registration it was published for names that path.
	CopyRecreationInstalled
	// CopyRecreationOccupied means something else is at the copy's path.
	CopyRecreationOccupied
	// CopyRecreationLost means the private folder is in neither place.
	CopyRecreationLost
)

const (
	// RegistrationAtPath means the registration that names the role's path
	// has the recorded numbers.
	RegistrationAtPath RegistrationLocation = iota + 1
	// RegistrationElsewhere means a registration that names another path
	// has the recorded numbers. A file system can give a new registration a
	// removed one's numbers, so it may not be the recorded one.
	RegistrationElsewhere
	// RegistrationAbsent means no registration has the recorded numbers.
	RegistrationAbsent
)

// preparationPrefix starts the name of every private folder
// ClaimCopyRestoration creates.
const preparationPrefix = "highbay-preparation-"

var (
	// ErrCopySourceChanged means the deleted copy is not the one reviewed or
	// claimed: its registration has other device and inode numbers or
	// another ID, its index or the commit or branch its HEAD names changed,
	// or a held folder left its path. Nothing is published; the owner
	// reviews what is there today and asks for a new restoration.
	ErrCopySourceChanged = errors.New("the deleted working copy's staged state changed since it was reviewed")
	// ErrCopyRecreationChanged means the private folder holds something
	// other than the staged files and Git's .git text: an entry that is not
	// staged, or a file, link or .git file whose content, mode or type
	// differs, such as one something else changed. Highbay never writes into
	// it again or deletes it, and InspectCopyPreparation gives its path.
	ErrCopyRecreationChanged = errors.New("Highbay's private copy of the deleted working copy does not match its staged files")
	// errRestorationUsed refuses a second Restore: each restoration
	// publishes at most once, and a retry claims a new one.
	errRestorationUsed = errors.New("this restoration already ran; claim a new one to try again")
	// errRestorationClosed refuses Restore after Close.
	errRestorationClosed = errors.New("this restoration is closed; claim a new one to try again")
	// errRenameUsed refuses a rename called twice or after publish returned.
	errRenameUsed = errors.New("the restored working copy's rename can run once, while publish runs")
	// errCopyPathTaken refuses the rename when something is at the copy's
	// path. It wraps fs.ErrExist.
	errCopyPathTaken = fmt.Errorf("something is at the working copy's path, so Highbay moved nothing: %w", fs.ErrExist)
	// errPrivateFolderLost refuses the rename when the private folder left
	// its name.
	errPrivateFolderLost = errors.New("Highbay's private copy left its name in the repository's Git folder, so Highbay moved nothing")
	// errStopVisit ends a staged-change listing whose visitor asked to stop.
	errStopVisit = errors.New("the visitor stopped the listing")
)

// InspectMissingCopy reports whether the deleted working copy at the role's
// path, <project>/<role.Folder>, can be restored, and from which staged
// state. It finds the registration that names the path today and compares no
// recorded identity: the owner reviews what is there. It reads the
// registration's HEAD, its locks, its index and the repository's objects,
// and writes nothing. The other restoration calls run the same check and
// refuse with a *MissingCopyError holding its state.
func InspectMissingCopy(ctx context.Context, projectDir string, role Role) (MissingCopyObservation, error) {
	observed, _, err := inspectMissingCopy(ctx, projectDir, role)
	return observed, err
}

// VisitCopyStagedChanges passes visit each path whose staged version in the
// deleted copy's registration differs from source.Head, in Git's path order,
// until visit returns false, for an owner reviewing what a restoration would
// write. It writes nothing. It refuses with a *MissingCopyError when the copy
// can no longer be restored, and with ErrCopySourceChanged when today's
// source is not source, checked before the listing and again after it, so
// every change visit saw belongs to source.
func VisitCopyStagedChanges(ctx context.Context, projectDir string, role Role, source CopySource,
	visit func(StagedCopyChange) bool) error {
	observed, c, err := inspectMissingCopy(ctx, projectDir, role)
	switch {
	case err != nil:
		return err
	case observed.State != MissingCopyRecreatable:
		return &MissingCopyError{State: observed.State}
	case observed.Source != source:
		return ErrCopySourceChanged
	}
	// With -z, each change prints its modes, IDs and status, then its path.
	var meta string
	err = gitEntries(ctx, c.registration, nil, func(entry string) error {
		if meta == "" {
			meta = entry
			return nil
		}
		change, err := parseStagedChange(meta, entry)
		meta = ""
		switch {
		case err != nil:
			return err
		case !visit(change):
			return errStopVisit
		}
		return nil
	}, append(c.repo(), "diff-index", "--cached", "--raw", "-z", "--no-renames", source.Head, "--")...)
	switch {
	case errors.Is(err, errStopVisit):
	case err != nil:
		return err
	case meta != "":
		return errors.New("git diff-index ended its listing inside a change")
	}
	same, err := c.sameSource(ctx)
	if err != nil {
		return err
	}
	if !same {
		return ErrCopySourceChanged
	}
	return nil
}

// ClaimCopyRestoration starts restoring the role's deleted working copy from
// reviewed, the observation the owner reviewed. Before it opens or creates
// anything, it inspects the copy again and requires the path to be empty and
// today's observation to equal reviewed: the same registration device and
// inode numbers and ID, and the same source. A replacement registration
// with the same staged files therefore conflicts, though one that took the
// reviewed registration's numbers cannot be told from it. It then opens the
// project folder, the common Git folder, the registration and its index,
// and checks that they are what it inspected; from then on, the held files
// pin them. Last, it creates one new, empty private folder with a random
// name in the common Git folder and opens it. The folder is readable and
// writable by its owner alone (0700, which the umask can only narrow), so
// nobody else who can reach the repository's Git folder can read partly
// written files or write into it, and the restored copy keeps that mode.
//
// It writes nothing else: no registration ID, nothing in the registration,
// and never into an existing folder. The caller saves Record() with the hold
// before calling Restore, and calls Close when the operation ends. It
// refuses with a *MissingCopyError when the copy cannot be restored, and
// with ErrCopySourceChanged when today's observation is not reviewed.
func ClaimCopyRestoration(ctx context.Context, projectDir string, role Role,
	reviewed MissingCopyObservation) (*CopyRestoration, error) {
	observed, c, err := inspectMissingCopy(ctx, projectDir, role)
	switch {
	case err != nil:
		return nil, err
	case observed.State != MissingCopyRecreatable:
		return nil, &MissingCopyError{State: observed.State}
	case observed != reviewed:
		return nil, ErrCopySourceChanged
	}
	r := &CopyRestoration{c: c, record: CopyPreparation{
		Source: reviewed.Source, Registration: reviewed.Registration, RegistrationID: reviewed.RegistrationID,
	}}
	if err := r.hold(); err != nil {
		return nil, errors.Join(err, r.Close())
	}
	if err := r.makeStage(); err != nil {
		return nil, errors.Join(err, r.Close())
	}
	return r, nil
}

// InspectCopyPreparation reports where p's private folder is, for a caller
// that lost Restore's result or restarted. It compares identities only and
// writes nothing. CopyRecreationInstalled needs the role's path to hold p's
// folder and the registration that names the path to have p's identity and
// ID. Anything else at the path is CopyRecreationOccupied. With nothing
// there, a folder with p's identity at p's name in the common Git folder is
// CopyRecreationPrivate, which says nothing about what it holds, and
// otherwise CopyRecreationLost.
func InspectCopyPreparation(ctx context.Context, projectDir string, role Role,
	p CopyPreparation) (CopyRecreationObservation, error) {
	if err := checkStageName(p.Stage, preparationPrefix); err != nil {
		return CopyRecreationObservation{}, err
	}
	c, err := locateMissingCopy(ctx, projectDir, role)
	if err != nil {
		return CopyRecreationObservation{}, err
	}
	var observed CopyRecreationObservation
	stage := filepath.Join(c.common, p.Stage)
	if private, err := sameFolder(stage, p.Folder); err != nil {
		return CopyRecreationObservation{}, privateFolderError("inspect", err)
	} else if private {
		observed.PrivateFolder = stage
	}
	folder, err := folderIdentity(c.dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		observed.State = CopyRecreationLost
		if observed.PrivateFolder != "" {
			observed.State = CopyRecreationPrivate
		}
		return observed, nil
	case errors.Is(err, ErrFolderInUse):
		observed.State = CopyRecreationOccupied
		return observed, nil
	case err != nil:
		return CopyRecreationObservation{}, fmt.Errorf("inspect %s: %w", c.dir, err)
	case folder != p.Folder:
		observed.State = CopyRecreationOccupied
		return observed, nil
	}
	registration, err := registeredCopy(ctx, c.project, c.dir, role)
	switch {
	case errors.Is(err, ErrFolderInUse):
		observed.State = CopyRecreationOccupied
		return observed, nil
	case err != nil:
		return CopyRecreationObservation{}, err
	}
	identity, id, err := currentRegistration(registration)
	if err != nil {
		return CopyRecreationObservation{}, fmt.Errorf("identify the working copy's registration: %w", err)
	}
	observed.State = CopyRecreationOccupied
	if identity == p.Registration && id == p.RegistrationID {
		observed.State = CopyRecreationInstalled
	}
	return observed, nil
}

// LocateRegistration reports where a registration with recorded's device and
// inode numbers is in the project's repository today, so a review can say
// whether a copy was probably moved. It reads only the repository's
// registrations and writes nothing. A file system can give a new
// registration a removed one's numbers, so the result never proves which
// registration it is, and nothing may be authorized by it.
func LocateRegistration(ctx context.Context, projectDir string, role Role,
	recorded WorkingCopyFolder) (RegistrationLocation, error) {
	c, err := locateMissingCopy(ctx, projectDir, role)
	if err != nil {
		return 0, err
	}
	registration, err := registeredCopy(ctx, c.project, c.dir, role)
	switch {
	case errors.Is(err, ErrFolderInUse):
	case err != nil:
		return 0, err
	default:
		at, err := sameFolder(registration, recorded)
		if err != nil {
			return 0, fmt.Errorf("inspect the working copy's registration: %w", err)
		}
		if at {
			return RegistrationAtPath, nil
		}
	}
	elsewhere, err := registrationElsewhere(c.common, recorded)
	switch {
	case err != nil:
		return 0, err
	case elsewhere:
		return RegistrationElsewhere, nil
	}
	return RegistrationAbsent, nil
}

// Record returns the restoration's saved record. The caller saves it with
// the hold before Restore, so a restart can find the private folder.
func (r *CopyRestoration) Record() CopyPreparation {
	return r.record
}

// Restore fills the private folder with the staged files, compares every
// entry in it with the index, and then calls publish once, which publishes
// the folder by calling rename. It runs once per restoration; a retry
// claims a new one.
//
// Before writing anything, and again inside rename, it checks that nothing
// is at the copy's path, that the private folder, the registration, its index
// and both parent folders are still the held ones at their paths, that the
// registration still names the path with the claimed ID, that no lock
// appeared, and that the index and HEAD are still the claimed source. The
// folder then holds exactly the staged files: .git names the registration,
// every staged file is there with its content, mode and type, and nothing
// else is. Any difference refuses with ErrCopyRecreationChanged, and Highbay
// never writes into that folder again.
//
// publish belongs to the caller: it saves what the caller must know before
// and after the rename, and returns its own error. rename may run once, only
// while publish runs. After its last check, it moves the folder to the
// copy's path with one rename between the held parent folders, which never
// replaces anything: the folder is then either still private or wholly at
// the path. It then syncs both parent folders. It returns nil once the
// rename is on disk, an error wrapping fs.ErrExist when something is at the
// path, ErrCopySourceChanged or a *MissingCopyError when a check fails, and
// an error saying the copy is at its path when only the sync failed. Every
// refusal moves nothing.
//
// Restore returns publish's error as it is, with where the folder ended:
// CopyRecreationInstalled once the rename happened, even when the sync or
// publish failed after it; CopyRecreationOccupied or CopyRecreationLost when
// rename found the path taken or the folder gone; CopyRecreationPrivate
// otherwise. Before publish runs, a path that was taken or a folder that left
// its name returns that state with no error, and a failed check or write
// returns its error with CopyRecreationPrivate, as Highbay moved nothing. A
// second call, or a call after Close, returns an error and no state.
//
// The rename is on disk before rename returns. The files are not, as Git
// never syncs checked-out files either: after a crash, a review of the
// restored copy shows any file that did not survive, and the staged files
// stay in the registration's index and objects.
func (r *CopyRestoration) Restore(ctx context.Context,
	publish func(rename func() error) error) (CopyRecreationState, error) {
	return r.restore(ctx, publish, restoreHooks{})
}

// Close releases the held files. It deletes nothing: a private folder that
// was not published stays at its name as evidence. Later calls do nothing.
func (r *CopyRestoration) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	var closed []error
	for _, f := range []*os.File{r.stage, r.index, r.registration, r.common, r.project} {
		if f != nil {
			closed = append(closed, f.Close())
		}
	}
	return errors.Join(closed...)
}

// Error describes the state that refused the restoration step.
func (e *MissingCopyError) Error() string {
	switch e.State {
	case MissingCopyRecreatable:
		return "the deleted working copy can be restored"
	case MissingCopyPresent:
		return "a folder or file is at the working copy's path"
	case MissingCopyRegistrationGone:
		return "no registration in the project's repository names the working copy's path, so no staged files are left to restore"
	case MissingCopyRegistrationLocked:
		return "the deleted working copy's registration is locked with git worktree lock"
	case MissingCopyIndexLocked:
		return "the deleted working copy's index is locked (index.lock)"
	case MissingCopyStagedStateUnavailable:
		return "Highbay cannot compare files with the deleted working copy's staged files"
	case MissingCopyUnsupportedLocation:
		return "the file system cannot restore the working copy at its path without risking what is there"
	default:
		return fmt.Sprintf("unknown missing working copy state %d", e.State)
	}
}

// registrationElsewhere reports whether the repository whose common Git
// folder is common keeps a registration identified by saved, under any name.
func registrationElsewhere(common string, saved WorkingCopyFolder) (bool, error) {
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

// stillAt reports whether path is the folder f holds open. While f is open,
// no other file can take its device and inode numbers.
func stillAt(f *os.File, path string) (bool, error) {
	var held unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &held); err != nil {
		return false, err
	}
	return sameFolder(path, WorkingCopyFolder{Device: uint64(held.Dev), Inode: uint64(held.Ino)})
}

// checkStageName refuses a saved private folder name that is not one path
// element starting with prefix and holding more than it.
func checkStageName(name, prefix string) error {
	if !strings.HasPrefix(name, prefix) || len(name) == len(prefix) || filepath.Base(name) != name {
		return fmt.Errorf("the saved private copy name %q is not one folder Highbay created", name)
	}
	return nil
}

// restore is Restore with hooks, which a test uses to change the folder or
// the path at the two moments a race matters.
func (r *CopyRestoration) restore(ctx context.Context, publish func(rename func() error) error,
	hooks restoreHooks) (CopyRecreationState, error) {
	switch {
	case r.closed:
		return 0, errRestorationClosed
	case r.used:
		return 0, errRestorationUsed
	}
	r.used = true

	// Check nothing changed since the claim, then fill the empty folder.
	// Until publish runs, Highbay moves nothing.
	if state, err := r.recheck(ctx); err != nil {
		return CopyRecreationPrivate, err
	} else if state != 0 {
		return state, nil
	}
	stage := filepath.Join(r.c.common, r.record.Stage)
	if err := r.c.writeMissing(ctx, stage); err != nil {
		return CopyRecreationPrivate, err
	}
	if hooks.afterFill != nil {
		hooks.afterFill(stage)
	}
	// A folder compared with an index that changed meanwhile says nothing
	// about the folder, so that refusal names the changed source instead.
	if err := r.c.verifyStage(ctx, stage); err != nil {
		if same, again := r.indexIsSource(); again == nil && !same {
			return CopyRecreationPrivate, ErrCopySourceChanged
		}
		return CopyRecreationPrivate, err
	}

	// Publish through the caller, which records the rename around it.
	var open, renamed, published, occupied, lost = true, false, false, false, false
	rename := func() error {
		if !open || renamed {
			return errRenameUsed
		}
		renamed = true
		state, err := r.recheck(ctx)
		switch {
		case err != nil:
			return err
		case state == CopyRecreationOccupied:
			occupied = true
			return errCopyPathTaken
		case state == CopyRecreationLost:
			lost = true
			return errPrivateFolderLost
		}
		if hooks.beforeRename != nil {
			hooks.beforeRename()
		}
		err = renameat.NoReplace(int(r.common.Fd()), r.record.Stage, int(r.project.Fd()), r.c.folder)
		switch {
		case errors.Is(err, fs.ErrExist):
			occupied = true
			return errCopyPathTaken
		case errors.Is(err, renameat.ErrUnsupported) || errors.Is(err, unix.EXDEV):
			return &MissingCopyError{State: MissingCopyUnsupportedLocation}
		case err != nil:
			return fmt.Errorf("publish the restored working copy: %w", err)
		}
		published = true
		if err := errors.Join(r.common.Sync(), r.project.Sync()); err != nil {
			return fmt.Errorf("the restored working copy is at its path, but saving the rename to disk failed: %w", err)
		}
		return nil
	}
	err := publish(rename)
	open = false
	switch {
	case published:
		return CopyRecreationInstalled, err
	case occupied:
		return CopyRecreationOccupied, err
	case lost:
		return CopyRecreationLost, err
	default:
		return CopyRecreationPrivate, err
	}
}

// hold opens the project folder, the common Git folder, the registration and
// its index, and checks each against what the claim inspected: the common
// Git folder on the project folder's file system, the registration with the
// observed identity and ID, and an index whose checksum is the reviewed one.
func (r *CopyRestoration) hold() error {
	var project, common, registration WorkingCopyFolder
	var err error
	if r.project, project, err = openRegistration(r.c.project); err != nil {
		return fmt.Errorf("open the project folder: %w", err)
	}
	if r.common, common, err = openRegistration(r.c.common); err != nil {
		return fmt.Errorf("open the repository's Git folder: %w", err)
	}
	if common.Device != project.Device {
		return &MissingCopyError{State: MissingCopyUnsupportedLocation}
	}
	if r.registration, registration, err = openRegistration(r.c.registration); err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrFolderInUse) {
			return ErrCopySourceChanged
		}
		return fmt.Errorf("open the working copy's registration: %w", err)
	}
	if id, err := r.registrationID(); err != nil {
		return err
	} else if registration != r.record.Registration || id != r.record.RegistrationID {
		return ErrCopySourceChanged
	}
	fd, err := unix.Openat(int(r.registration.Fd()), "index", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP):
		return ErrCopySourceChanged
	case err != nil:
		return fmt.Errorf("open the working copy's index: %w", err)
	}
	r.index = os.NewFile(uintptr(fd), "index")
	same, err := r.indexIsSource()
	if err != nil {
		return err
	}
	if !same {
		return ErrCopySourceChanged
	}
	return nil
}

// makeStage creates the private folder, empty and for its owner alone, with
// a new random name in the held common Git folder, opens it and records its
// name and identity.
func (r *CopyRestoration) makeStage() error {
	name := preparationPrefix + strings.ToLower(rand.Text())
	if err := unix.Mkdirat(int(r.common.Fd()), name, 0o700); err != nil {
		return privateFolderError("create", err)
	}
	fd, err := unix.Openat(int(r.common.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return privateFolderError("open", err)
	}
	r.stage = os.NewFile(uintptr(fd), name)
	var held unix.Stat_t
	if err := unix.Fstat(fd, &held); err != nil {
		return privateFolderError("identify", err)
	}
	r.record.Stage = name
	r.record.Folder = WorkingCopyFolder{Device: uint64(held.Dev), Inode: uint64(held.Ino)}
	return nil
}

// recheck reads again everything the restoration relies on, writing nothing.
// Something at the copy's path returns CopyRecreationOccupied, and a private
// folder that left its name CopyRecreationLost, both with no error. A
// registration that no longer names the path, or is locked, refuses with a
// *MissingCopyError; a registration, ID, index or HEAD other than the
// claimed ones, or a held folder that left its path, with
// ErrCopySourceChanged.
func (r *CopyRestoration) recheck(ctx context.Context) (CopyRecreationState, error) {
	if _, err := os.Lstat(r.c.dir); err == nil {
		return CopyRecreationOccupied, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("inspect %s: %w", r.c.dir, err)
	}
	if private, err := stillAt(r.stage, filepath.Join(r.c.common, r.record.Stage)); err != nil {
		return 0, privateFolderError("inspect", err)
	} else if !private {
		return CopyRecreationLost, nil
	}
	registration, err := registeredCopy(ctx, r.c.project, r.c.dir, r.c.role)
	switch {
	case errors.Is(err, ErrFolderInUse):
		return 0, &MissingCopyError{State: MissingCopyRegistrationGone}
	case err != nil:
		return 0, err
	case registration != r.c.registration:
		return 0, ErrCopySourceChanged
	}
	for _, held := range []struct {
		f    *os.File
		path string
	}{{r.project, r.c.project}, {r.common, r.c.common}, {r.registration, r.c.registration}} {
		if same, err := stillAt(held.f, held.path); err != nil {
			return 0, fmt.Errorf("inspect %s: %w", held.path, err)
		} else if !same {
			return 0, ErrCopySourceChanged
		}
	}
	if id, err := r.registrationID(); err != nil {
		return 0, err
	} else if id != r.record.RegistrationID {
		return 0, ErrCopySourceChanged
	}
	for _, lock := range []struct {
		name  string
		state MissingCopyState
	}{
		{"locked", MissingCopyRegistrationLocked},
		{"index.lock", MissingCopyIndexLocked},
	} {
		var named unix.Stat_t
		err := unix.Fstatat(int(r.registration.Fd()), lock.name, &named, unix.AT_SYMLINK_NOFOLLOW)
		if err == nil {
			return 0, &MissingCopyError{State: lock.state}
		}
		if !errors.Is(err, unix.ENOENT) {
			return 0, fmt.Errorf("inspect %s in the working copy's registration: %w", lock.name, err)
		}
	}
	if same, err := r.indexIsSource(); err != nil {
		return 0, err
	} else if !same {
		return 0, ErrCopySourceChanged
	}
	branch, head, found, err := r.c.readHead(ctx)
	switch {
	case err != nil:
		return 0, err
	case !found || branch != r.record.Source.Branch || head != r.record.Source.Head:
		return 0, ErrCopySourceChanged
	}
	return 0, nil
}

// registrationID reads the ID of the held registration, or "" when it has
// none or something else is at the ID's name.
func (r *CopyRestoration) registrationID() (string, error) {
	id, err := readRegistrationID(r.registration)
	if errors.Is(err, errNoRegistrationID) || errors.Is(err, errRegistrationIDForeign) {
		return "", nil
	}
	return id, err
}

// indexIsSource reports whether the held registration's index name still
// holds the index file the restoration holds open, and that file's content
// still ends with the reviewed checksum. Git writes a new index file and
// renames it over the old one, so any write Git makes changes the file.
func (r *CopyRestoration) indexIsSource() (bool, error) {
	var named, held unix.Stat_t
	err := unix.Fstatat(int(r.registration.Fd()), "index", &named, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect the working copy's index: %w", err)
	}
	if err := unix.Fstat(int(r.index.Fd()), &held); err != nil {
		return false, fmt.Errorf("inspect the working copy's index: %w", err)
	}
	if named.Dev != held.Dev || named.Ino != held.Ino {
		return false, nil
	}
	raw, err := io.ReadAll(io.NewSectionReader(r.index, 0, held.Size))
	if err != nil {
		return false, fmt.Errorf("read the working copy's index: %w", err)
	}
	checksum, verified := indexChecksum(raw, r.c.format)
	return verified && hex.EncodeToString(checksum) == r.record.Source.Index, nil
}
