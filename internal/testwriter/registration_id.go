// This file gives a working copy's registration in the project's repository
// (<common git folder>/worktrees/<name>) a random ID the first time Highbay
// admits an update of the copy, and reads it back for every later check of
// that update. Git names a registration by a folder name only: after
// git worktree prune and git worktree add under the same name, a file system
// can give the new registration the old one's device and inode numbers, and
// only the ID, which the new one lacks, tells them apart. The ID proves
// nothing about the copy's own folder.
package testwriter

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/renameat"
	"github.com/goadesign/highbay/internal/shquote"
)

type (
	// recordMatch is how a saved update's checkout, registration and
	// registration ID compare with what is at their paths now.
	recordMatch int
)

const (
	// recordSame means the checkout and registration are the recorded ones
	// and the registration holds the recorded ID.
	recordSame recordMatch = iota + 1
	// recordDifferent means the checkout or the registration is another
	// folder, or the registration holds no ID or another one.
	recordDifferent
	// recordUnverified means both folders have the recorded device and inode
	// numbers, but the update was saved without a registration ID, so a
	// registration replaced under the same name cannot be told apart.
	recordUnverified
)

const (
	// registrationIDFile names the ID file in a registration folder. Git
	// keeps it through git worktree move, lock and repair, and deletes it
	// with the folder on git worktree prune and remove.
	registrationIDFile = "highbay-registration-id"
	// registrationIDSize is the length of an ID and of the whole file: 128
	// random bits in lowercase hex without a line ending, like the
	// project's workspace ID.
	registrationIDSize = 32
)

var (
	// errRegistrationIDForeign means something other than one ID is at the
	// ID's name: a link, a folder, a FIFO, or a file of another size or
	// content. Highbay writes the ID whole with a rename, so it never
	// leaves such a file there itself.
	errRegistrationIDForeign = errors.New("the registration's ID file holds something Highbay did not write")
	// errNoRegistrationID means nothing is at the ID's name. Only the first
	// read of an admission, which then publishes an ID, and read-only
	// observations take it as the expected absence; anywhere else it
	// refuses the update.
	errNoRegistrationID = errors.New("the working copy's registration has no ID")
	// errRegistrationNotTheCopys means the folder at the copy's
	// registration path is not, or is no longer, the registration Git keeps
	// for the copy: its gitdir file does not name the copy, or the copy's
	// .git file no longer names that path.
	errRegistrationNotTheCopys = errors.New("the working copy's Git registration changed after Highbay opened " +
		"the copy, so Highbay changed nothing; try again")
)

// matchRegistration compares the registration update recorded with the one
// found now, folder and id, where id is "" when that one holds none.
func (u CopyAdvance) matchRegistration(folder WorkingCopyFolder, id string) recordMatch {
	switch {
	case folder != u.Registration:
		return recordDifferent
	case u.RegistrationID == "":
		return recordUnverified
	case id != u.RegistrationID:
		return recordDifferent
	}
	return recordSame
}

// recordedCopy compares update's recorded checkout, registration and
// registration ID with the copy as it is now. It writes nothing. A pinned
// copy is identified by the folder its pin holds.
func (w WorkingCopy) recordedCopy(update CopyAdvance) (recordMatch, error) {
	if err := w.opened(); err != nil {
		return 0, err
	}
	folder, err := w.copyFolderIdentity()
	if err != nil {
		return 0, err
	}
	registration, id, err := currentRegistration(w.gitDir)
	if err != nil {
		return 0, fmt.Errorf("identify the working copy's registration: %w", err)
	}
	if folder != update.Folder {
		return recordDifferent, nil
	}
	return update.matchRegistration(registration, id), nil
}

// admitRegistration returns the identity and ID of the copy's registration
// for an update about to be saved, giving the registration an ID first when
// it has none. Everything goes through one handle on the registration
// folder (registrationFolder): the one a pinned copy holds, or the folder at
// w.gitDir, opened without following a link. Before anything is written,
// the folder's gitdir file, read through that handle, must name the copy,
// and the copy's .git file must name w.gitDir, so the ID goes only into the
// registration Git keeps for the copy. The identity and the ID are that
// folder's even if Git's path names another one afterwards; a later check of
// the update then finds a different registration there.
func (w WorkingCopy) admitRegistration() (WorkingCopyFolder, string, error) {
	dir, folder, done, err := w.registrationFolder()
	if err != nil {
		return WorkingCopyFolder{}, "", fmt.Errorf("identify the working copy's registration: %w", err)
	}
	if err := w.linkedThrough(dir); err != nil {
		return WorkingCopyFolder{}, "", errors.Join(err, done())
	}
	id, err := giveRegistrationID(dir)
	if err := errors.Join(err, done()); err != nil {
		return WorkingCopyFolder{}, "", err
	}
	return folder, id, nil
}

// linkedThrough checks that dir, the folder opened at w.gitDir, is the
// registration Git keeps for the copy: its gitdir file, read through dir
// without following a link or waiting on a FIFO, names w.dir/.git, and the
// copy's .git names w.gitDir (linksBack). It returns
// errRegistrationNotTheCopys when either does not, and any failure to read
// them as it is.
func (w WorkingCopy) linkedThrough(dir *os.File) error {
	fd, err := unix.Openat(int(dir.Fd()), "gitdir", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP):
		return errRegistrationNotTheCopys
	case err != nil:
		return fmt.Errorf("open the working copy's registration: %w", err)
	}
	f := os.NewFile(uintptr(fd), "gitdir")
	var st unix.Stat_t
	err = unix.Fstat(fd, &st)
	var raw []byte
	if err == nil && st.Mode&unix.S_IFMT == unix.S_IFREG {
		raw, err = io.ReadAll(io.LimitReader(f, maxGitFileSize+1))
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("read the working copy's registration: %w", err)
	}
	if len(raw) == 0 || len(raw) > maxGitFileSize || !namesCopy(w.gitDir, raw, w.dir) {
		return errRegistrationNotTheCopys
	}
	linked, err := w.linksBack()
	switch {
	case err != nil:
		return err
	case !linked:
		return errRegistrationNotTheCopys
	}
	return nil
}

// giveRegistrationID returns the ID of dir, a registration folder held
// open, publishing a new one when there is none. It refuses a foreign file
// at the ID's name and leaves it as it is. It syncs dir before returning,
// so the ID is on disk before any saved update names it, also when a
// concurrent admission published it.
func giveRegistrationID(dir *os.File) (string, error) {
	id, err := readRegistrationID(dir)
	if errors.Is(err, errNoRegistrationID) {
		id, err = publishRegistrationID(dir)
	}
	if errors.Is(err, errRegistrationIDForeign) {
		return "", fmt.Errorf("%w: %s is not a file Highbay wrote; move it out of that folder, then try again",
			err, shquote.Quote(filepath.Join(dir.Name(), registrationIDFile)))
	}
	if err != nil {
		return "", err
	}
	if err := dir.Sync(); err != nil {
		return "", fmt.Errorf("save the working copy's registration ID: %w", err)
	}
	return id, nil
}

// currentRegistration reads the identity and ID of the registration folder
// at path through one handle, writing nothing. The ID is "" when the folder
// has none or something else is at the ID's name.
func currentRegistration(path string) (WorkingCopyFolder, string, error) {
	dir, folder, err := openRegistration(path)
	if err != nil {
		return WorkingCopyFolder{}, "", err
	}
	id, err := readRegistrationID(dir)
	if errors.Is(err, errNoRegistrationID) || errors.Is(err, errRegistrationIDForeign) {
		id, err = "", nil
	}
	if err := errors.Join(err, dir.Close()); err != nil {
		return WorkingCopyFolder{}, "", err
	}
	return folder, id, nil
}

// openRegistration opens the folder at path without following a link or
// waiting on a FIFO, and identifies it. Anything other than a directory is
// ErrFolderInUse, as folderIdentity reports it.
func openRegistration(path string) (*os.File, WorkingCopyFolder, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP):
		return nil, WorkingCopyFolder{}, ErrFolderInUse
	case err != nil:
		return nil, WorkingCopyFolder{}, &os.PathError{Op: "open", Path: path, Err: err}
	}
	dir := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, WorkingCopyFolder{}, errors.Join(&os.PathError{Op: "fstat", Path: path, Err: err}, dir.Close())
	}
	return dir, WorkingCopyFolder{Device: uint64(st.Dev), Inode: uint64(st.Ino)}, nil
}

// readRegistrationID returns the ID in the registration folder dir, which
// is never "": errNoRegistrationID when nothing is at its name, and
// errRegistrationIDForeign when anything but a regular file holding exactly
// one ID is there. It never follows a link or waits on a FIFO. Any other
// failure is returned as it is, never as a mismatch.
func readRegistrationID(dir *os.File) (string, error) {
	dirFD := int(dir.Fd())
	var named unix.Stat_t
	err := unix.Fstatat(dirFD, registrationIDFile, &named, unix.AT_SYMLINK_NOFOLLOW)
	switch {
	case errors.Is(err, unix.ENOENT):
		return "", errNoRegistrationID
	case err != nil:
		return "", fmt.Errorf("inspect the registration's ID: %w", err)
	case named.Mode&unix.S_IFMT != unix.S_IFREG:
		return "", errRegistrationIDForeign
	}
	fd, err := unix.Openat(dirFD, registrationIDFile, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP):
		// Replaced since the check above.
		return "", errRegistrationIDForeign
	case err != nil:
		return "", fmt.Errorf("open the registration's ID: %w", err)
	}
	f := os.NewFile(uintptr(fd), registrationIDFile)
	id, err := readOneID(f, named)
	return id, errors.Join(err, f.Close())
}

// readOneID reads f, opened at the ID's name, when it is still the regular
// file named describes, and returns its ID.
func readOneID(f *os.File, named unix.Stat_t) (string, error) {
	var opened unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &opened); err != nil {
		return "", fmt.Errorf("inspect the registration's ID: %w", err)
	}
	if opened.Dev != named.Dev || opened.Ino != named.Ino || opened.Mode&unix.S_IFMT != unix.S_IFREG {
		return "", errRegistrationIDForeign
	}
	raw, err := io.ReadAll(io.LimitReader(f, registrationIDSize+1))
	if err != nil {
		return "", fmt.Errorf("read the registration's ID: %w", err)
	}
	if !validRegistrationID(string(raw)) {
		return "", errRegistrationIDForeign
	}
	return string(raw), nil
}

// publishRegistrationID writes a new ID into the registration folder dir
// and returns the ID the folder holds afterwards: the new one, or one a
// concurrent admission published first, read back as readRegistrationID
// reads it, so an ID removed meanwhile is an error. The ID is written whole
// to a new temporary file and synced, then renamed to its name by a rename
// that never replaces what is there, so the name only ever holds a complete
// ID.
// A crash before the rename leaves the small temporary file, which blocks
// nothing and goes with the folder. The caller syncs dir.
func publishRegistrationID(dir *os.File) (string, error) {
	var raw [registrationIDSize / 2]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate the registration's ID: %w", err)
	}
	id := hex.EncodeToString(raw[:])
	dirFD := int(dir.Fd())
	temp := registrationIDFile + "." + strings.ToLower(rand.Text()) + ".tmp"
	fd, err := unix.Openat(dirFD, temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return "", fmt.Errorf("create the registration's ID: %w", err)
	}
	f := os.NewFile(uintptr(fd), temp)
	var own unix.Stat_t
	err = unix.Fstat(fd, &own)
	if err == nil {
		_, err = io.WriteString(f, id)
	}
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		err = renameat.NoReplace(dirFD, temp, dirFD, registrationIDFile)
		switch {
		case err == nil:
			return id, f.Close()
		case errors.Is(err, unix.EEXIST):
			if err := errors.Join(removeOwnFile(dirFD, temp, own), f.Close()); err != nil {
				return "", fmt.Errorf("remove the unused registration ID: %w", err)
			}
			id, err := readRegistrationID(dir)
			if err != nil {
				return "", fmt.Errorf("Highbay changed nothing because it could not read the ID another update gave "+
					"the working copy's registration: %w", err)
			}
			return id, nil
		case errors.Is(err, renameat.ErrUnsupported):
			err = fmt.Errorf("the file system cannot add a file without replacing what may be there, which Highbay needs "+
				"to give the working copy's registration an ID: %w", err)
		}
	}
	if own.Ino == 0 {
		return "", errors.Join(fmt.Errorf("write the registration's ID: %w", err), f.Close())
	}
	return "", errors.Join(fmt.Errorf("write the registration's ID: %w", err), removeOwnFile(dirFD, temp, own), f.Close())
}

// removeOwnFile unlinks name in dirFD only while it is still own, a file
// this call created and holds open, so its inode cannot have been reused.
func removeOwnFile(dirFD int, name string, own unix.Stat_t) error {
	var named unix.Stat_t
	err := unix.Fstatat(dirFD, name, &named, unix.AT_SYMLINK_NOFOLLOW)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil
	case err != nil:
		return err
	case named.Dev != own.Dev || named.Ino != own.Ino:
		return nil
	}
	return unix.Unlinkat(dirFD, name, 0)
}

// validRegistrationID reports whether id is one ID as publishRegistrationID
// writes it.
func validRegistrationID(id string) bool {
	if len(id) != registrationIDSize {
		return false
	}
	for _, c := range []byte(id) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
