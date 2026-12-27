// This file holds what lets one operation prove, before each write, that a
// working copy is still the folder it opened: CopyPin holds the copy's
// folder and the registration folder Git keeps for it open from Pin until
// Close. The files Highbay itself writes for a pinned copy, such as the
// index lock, go through those held folders; Git opens them by path.

package testwriter

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

type (
	// CopyPin holds open the folder of one working copy and the
	// registration folder the project's repository keeps for it, from Pin
	// until Close. While a folder is held open, the file system gives its
	// device and inode to no other folder, so Check's comparison of those
	// held folders with what the copy's path and its registration's path
	// open now is exact, even on a file system that reuses numbers. The
	// operation that took the pin owns it alone: a pin is never looked up,
	// shared with another operation or made again from a path. Check, Close
	// and the methods of the copy Copy returns are not safe for concurrent
	// use: only the pin's current owner calls them, one at a time, and an
	// owner hands the pin to another goroutine only through a synchronized
	// handoff, such as a slot guarded by a mutex.
	CopyPin struct {
		// copy is the working copy Pin opened, carrying this pin.
		copy WorkingCopy
		// folder is the copy's folder, opened without following a link.
		folder *os.File
		// registration is the copy's registration folder, opened the same
		// way.
		registration *os.File
		// closed is set once Close has run.
		closed bool
	}
)

var (
	// ErrCopyTemporarilyMissing means nothing is at the pinned copy's path,
	// while the pinned registration is still at its own path, so the folder
	// can return: moved back with the file system, or with git worktree move
	// when Git moved it.
	ErrCopyTemporarilyMissing = errors.New("the working copy's folder is not at its path, and Git still registers it there: return the folder to its path")
	// ErrCopyReplaced means the pinned copy's path, or its registration's
	// path, now holds a different folder, or the registration no longer
	// names the copy's path or is gone.
	ErrCopyReplaced = errors.New("the working copy's path or Git's registration of it now holds a different folder than the one this operation opened")
	// ErrCopyInterrupted means the copy's folder could not be opened at its
	// path during an operation, though the folder the pin holds was back at
	// that path when the pin was checked right after. Repeating the
	// operation reads the same folder.
	ErrCopyInterrupted = errors.New("the working copy's folder could not be opened at its path while Highbay read it, though it is back there now")
	// errPinClosed refuses a pin's use after Close.
	errPinClosed = errors.New("the working copy's pin is closed")
)

// Pin opens the copy's folder and its registration folder without following
// a link and returns a pin holding both, once Check finds the copy's path and
// its registration's path open those same folders and still link to each
// other. The caller owns the pin and closes it when its operation ends.
func (w WorkingCopy) Pin() (*CopyPin, error) {
	if err := w.opened(); err != nil {
		return nil, err
	}
	folder, _, err := openRegistration(w.dir)
	if err != nil {
		return nil, fmt.Errorf("open the working copy's folder: %w", err)
	}
	registration, _, err := openRegistration(w.gitDir)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open the working copy's registration: %w", err), folder.Close())
	}
	pin := &CopyPin{folder: folder, registration: registration}
	pin.copy = w
	pin.copy.pin = pin
	if err := pin.Check(); err != nil {
		return nil, errors.Join(err, pin.Close())
	}
	return pin, nil
}

// Check reports whether the copy's path and its registration's path still
// open the folders the pin holds, the registration still names the copy's
// path, and the copy's .git still links back to the registration. It returns
// ErrCopyTemporarilyMissing when nothing is at the copy's path while the
// pinned registration is still at its own, ErrCopyReplaced for any other
// difference, and a plain error when a path or a held folder cannot be read.
// A pinned WorkingCopy calls it before every Git command on the copy's
// folder. Git opens the folder by its path, which the pin does not hold, so a
// replacement made between Check and that command is not seen.
func (p *CopyPin) Check() error {
	if p.closed {
		return errPinClosed
	}
	held, err := opensHeld(p.copy.gitDir, p.registration)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ErrCopyReplaced
	case err != nil:
		return fmt.Errorf("inspect the working copy's registration: %w", err)
	case !held:
		return ErrCopyReplaced
	}
	// The pinned registration is still there, so a folder missing from the
	// path can return: moved back with the file system, or with git worktree
	// move when Git moved it.
	held, err = opensHeld(p.copy.dir, p.folder)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ErrCopyTemporarilyMissing
	case err != nil:
		return fmt.Errorf("inspect the working copy's folder: %w", err)
	case !held:
		return ErrCopyReplaced
	}
	err = p.copy.linkedThrough(p.registration)
	if errors.Is(err, errRegistrationNotTheCopys) {
		return ErrCopyReplaced
	}
	return err
}

// Close releases both held folders. Later calls do nothing and return nil;
// every later Check, and every Git command of the pinned copy, is refused.
func (p *CopyPin) Close() error {
	if p.closed {
		return nil
	}
	p.closed = true
	return errors.Join(p.folder.Close(), p.registration.Close())
}

// Copy returns the pinned working copy. Every Git command it runs on its
// folder, Record of a Verdict Check made from it, and Prepare's opening of
// its module first pass the pin's Check.
func (p *CopyPin) Copy() WorkingCopy {
	return p.copy
}

// opensHeld reports whether path, not following a link there, is the folder
// f holds. A missing path is an error matching fs.ErrNotExist.
func opensHeld(path string, f *os.File) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	held, err := f.Stat()
	if err != nil {
		return false, err
	}
	return os.SameFile(info, held), nil
}

// checkPin runs the pin's Check when w carries one and worktree is the
// copy's own folder; a snapshot of the copy is Highbay's private folder and
// needs none.
func (w WorkingCopy) checkPin(worktree string) error {
	if w.pin == nil || worktree != w.dir {
		return nil
	}
	return w.pin.Check()
}

// registrationFolder returns a handle on the copy's registration folder, and
// its identity, for one change Highbay makes there itself, such as taking the
// index lock: for a pinned copy, the folder the pin holds, once its Check
// passes; otherwise the folder at the registration's path, opened now without
// following a link. done closes a handle it opened and leaves the pin's open.
func (w WorkingCopy) registrationFolder() (dir *os.File, folder WorkingCopyFolder, done func() error, err error) {
	if w.pin == nil {
		dir, folder, err = openRegistration(w.gitDir)
		if err != nil {
			return nil, WorkingCopyFolder{}, nil, err
		}
		return dir, folder, dir.Close, nil
	}
	if err := w.pin.Check(); err != nil {
		return nil, WorkingCopyFolder{}, nil, err
	}
	folder, err = heldIdentity(w.pin.registration)
	if err != nil {
		return nil, WorkingCopyFolder{}, nil, err
	}
	return w.pin.registration, folder, func() error { return nil }, nil
}

// copyFolderIdentity identifies the copy's folder: for a pinned copy, the
// folder the pin holds, once its Check passes; otherwise the folder at its
// path, as folderIdentity reads it.
func (w WorkingCopy) copyFolderIdentity() (WorkingCopyFolder, error) {
	if w.pin == nil {
		return folderIdentity(w.dir)
	}
	if err := w.pin.Check(); err != nil {
		return WorkingCopyFolder{}, err
	}
	return heldIdentity(w.pin.folder)
}

// linksBack reports whether the copy's .git file names w.gitDir, as linksTo
// decides it: for a pinned copy, read through the folder the pin holds,
// without following a link or waiting on a FIFO; otherwise read at w.dir.
func (w WorkingCopy) linksBack() (bool, error) {
	if w.pin == nil {
		return linksTo(w.dir, w.gitDir)
	}
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	fd, err := unix.Openat(int(w.pin.folder.Fd()), ".git", flags, 0)
	switch {
	case errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("open the working copy's .git: %w", err)
	}
	f := os.NewFile(uintptr(fd), ".git")
	var st unix.Stat_t
	err = unix.Fstat(fd, &st)
	var raw []byte
	regular := err == nil && st.Mode&unix.S_IFMT == unix.S_IFREG && st.Size <= maxGitFileSize
	if regular {
		raw, err = io.ReadAll(io.LimitReader(f, maxGitFileSize+1))
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return false, fmt.Errorf("read the working copy's .git: %w", err)
	}
	return regular && len(raw) <= maxGitFileSize && gitFileNames(raw, w.dir, w.gitDir), nil
}

// heldIdentity identifies f, a folder held open.
func heldIdentity(f *os.File) (WorkingCopyFolder, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return WorkingCopyFolder{}, &os.PathError{Op: "fstat", Path: f.Name(), Err: err}
	}
	return WorkingCopyFolder{Device: uint64(st.Dev), Inode: uint64(st.Ino)}, nil
}

// heldFolder returns the folder w's pin holds when path is the copy's own
// folder, for openModule to compare, and nil for an unpinned copy or another
// folder, such as the private snapshot Checker.Check generates in.
func (w WorkingCopy) heldFolder(path string) *os.File {
	if w.pin == nil || path != w.dir {
		return nil
	}
	return w.pin.folder
}

// readFailure is err, a failed read of committed objects through the copy's
// Git registration, as the pin explains it: when the pin's Check finds a
// pinned copy's folder away from its path or replaced, the pin's
// ErrCopyTemporarilyMissing or ErrCopyReplaced wraps err, so the caller can
// give its recovery step. Otherwise, and for an unpinned copy, err returns as
// it is. Only a failed read is checked: a read of immutable object IDs that
// succeeded needs no check.
func (w WorkingCopy) readFailure(err error) error {
	if pinErr := w.checkPin(w.dir); errors.Is(pinErr, ErrCopyTemporarilyMissing) ||
		errors.Is(pinErr, ErrCopyReplaced) {
		return fmt.Errorf("%w: %w", pinErr, err)
	}
	return err
}

// openFailure says why opening the pinned copy's own folder at its path
// failed with err. The pin's Check names a folder away from its path or
// replaced. When the held folder is back at its path, the opening was
// interrupted, which ErrCopyInterrupted marks: it is never the copy's
// author's to fix.
func (p *CopyPin) openFailure(err error) error {
	if checkErr := p.Check(); checkErr != nil {
		return checkErr
	}
	return fmt.Errorf("%w: %w", ErrCopyInterrupted, err)
}
