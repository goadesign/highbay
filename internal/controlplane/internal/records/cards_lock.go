// Package records owns the writer lock for saved Change Cards. It passes the
// lock between project server processes without opening a window for another
// writer.
package records

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/goadesign/highbay/internal/abspath"
	"golang.org/x/sys/unix"
)

// CardsLock is the writer lock of a project's card store, the lock that
// lets one process at a time use a cards directory, held through an open
// file. A project server that replaces itself through exec keeps it from
// its control plane's close (ControlPlane.HandOverCardsLock) until the
// build that replaces it opens the store with it (Options.CardsLock), so
// the lock is never free in between: a highbay command that starts a
// server only on a free card store starts none meanwhile.
type CardsLock struct {
	// file is the lock file whose open file description holds the lock.
	file *os.File
}

// AcquireWriter resolves and creates the cards directory and locks its writer
// file. It returns the physical directory and the held lock. Another process
// holding the lock prevents the store from opening.
func AcquireWriter(dir string) (string, *CardsLock, error) {
	physical, err := cardStoreDir(dir)
	if err != nil {
		return "", nil, err
	}
	lock, busy, err := tryCardStoreWriterLock(physical, os.O_CREATE)
	if err != nil {
		return "", nil, err
	}
	if busy {
		return "", nil, fmt.Errorf("cards directory %s is in use by another process", physical)
	}
	return physical, &CardsLock{file: lock}, nil
}

// AdoptWriter resolves the cards directory and confirms that the inherited
// lock still belongs to it. On failure it releases the inherited lock.
func AdoptWriter(dir string, held *CardsLock) (string, error) {
	physical, err := cardStoreDir(dir)
	if err == nil {
		err = held.confirm(physical)
	}
	if err != nil {
		return "", errors.Join(err, held.Release())
	}
	return physical, nil
}

// InheritCardsLock takes over the card store's writer lock that the process
// this one replaced through exec held at descriptor fd (CardsLock.Inherit),
// and keeps programs this process starts from inheriting it. AdoptWriter
// confirms that it is still the cards directory’s current lock.
func InheritCardsLock(fd uintptr) (*CardsLock, error) {
	file := os.NewFile(fd, "cards lock")
	if file == nil {
		return nil, errors.New("the inherited cards directory lock is not an open descriptor")
	}
	syscall.CloseOnExec(int(fd))
	return &CardsLock{file: file}, nil
}

// Inherit lets the process that replaces this one through exec hold the
// lock: it clears close-on-exec on the lock's descriptor and returns the
// descriptor's number, which the caller names to the next process
// (InheritCardsLock). Call it only just before the exec, since every program
// this process starts afterwards inherits the descriptor too.
func (l *CardsLock) Inherit() (uintptr, error) {
	fd := l.file.Fd()
	if _, err := unix.FcntlInt(fd, unix.F_SETFD, 0); err != nil {
		return 0, fmt.Errorf("pass the cards directory lock on: %w", err)
	}
	return fd, nil
}

// Release gives the lock up, so another process may open the card store. A
// server that hands the lock over calls it when it does not become the
// build that replaces it.
func (l *CardsLock) Release() error {
	return releaseCardStoreWriterLock(l.file)
}

// confirm reports an error unless the lock is the writer lock of the cards
// directory dir as dir is now, held through this lock's descriptor: the
// directory may have been moved, or its lock file replaced, since the lock
// was passed on.
func (l *CardsLock) confirm(dir string) error {
	held, err := l.file.Stat()
	if err != nil {
		return fmt.Errorf("check the inherited cards directory lock: %w", err)
	}
	current, err := os.Lstat(filepath.Join(dir, "lock"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check the inherited cards directory lock: %w", err)
	}
	if err != nil || !held.Mode().IsRegular() || !os.SameFile(held, current) {
		return fmt.Errorf("the inherited lock is not the lock of cards directory %s", dir)
	}
	// The inherited open file description already holds the lock: taking it
	// again through the same description succeeds at once and confirms it.
	if err := syscall.Flock(int(l.file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("hold the inherited cards directory lock: %w", err)
	}
	return nil
}

// CardStoreInUse probes the writer lock without creating a store or reading any cards.
// The caller must serialize start decisions separately. The lock proves liveness.
func CardStoreInUse(dir string) (bool, error) {
	lock, busy, err := tryCardStoreWriterLock(dir, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || busy {
		return busy, err
	}
	return false, releaseCardStoreWriterLock(lock)
}

// WithIdleCardStore calls use while holding the card-store writer lock in a
// private project directory. It creates a missing lock before use so a server
// starting its first card store must compete for the same lock. A busy lock
// skips use and returns false.
func WithIdleCardStore(dir string, use func() error) (idle bool, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("create cards directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return false, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || int(owner.Uid) != os.Geteuid() || info.Mode().Perm() != 0o700 {
		return false, fmt.Errorf("cards directory %s must be a private directory owned by this account", dir)
	}
	lock, busy, err := tryCardStoreWriterLock(dir, os.O_CREATE)
	if err != nil || busy {
		return false, err
	}
	defer func() { err = errors.Join(err, releaseCardStoreWriterLock(lock)) }()
	return true, use()
}

// cardStoreDir resolves dir to its physical path and creates it (0700) when
// missing.
func cardStoreDir(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("cards directory is required")
	}
	physDir, err := abspath.EvalMissing(dir)
	if err != nil {
		return "", fmt.Errorf("resolve cards directory: %w", err)
	}
	if err := os.MkdirAll(physDir, 0o700); err != nil {
		return "", fmt.Errorf("create cards directory: %w", err)
	}
	physDir, err = abspath.Eval(physDir)
	if err != nil {
		return "", fmt.Errorf("resolve created cards directory: %w", err)
	}
	return physDir, nil
}

// tryCardStoreWriterLock takes an exclusive lock on the currently published
// inode. When a project directory has been moved, an open descriptor to its
// previous lock cannot admit another writer at the original path.
func tryCardStoreWriterLock(dir string, creationFlag int) (*os.File, bool, error) {
	path := filepath.Join(dir, "lock")
	lock, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|creationFlag, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("open cards directory lock: %w", err)
	}
	info, err := lock.Stat()
	if err != nil {
		return nil, false, errors.Join(err, lock.Close())
	}
	if !info.Mode().IsRegular() {
		return nil, false, errors.Join(
			fmt.Errorf("cards directory %s has a non-regular lock", dir), lock.Close())
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, true, lock.Close()
		}
		return nil, false, errors.Join(fmt.Errorf("lock cards directory: %w", err), lock.Close())
	}
	current, err := os.Lstat(path)
	if err != nil {
		return nil, false, errors.Join(err, releaseCardStoreWriterLock(lock))
	}
	if !os.SameFile(info, current) {
		return nil, false, errors.Join(
			fmt.Errorf("cards directory %s changed during lock acquisition", dir), releaseCardStoreWriterLock(lock))
	}
	return lock, false, nil
}

// releaseCardStoreWriterLock unlocks the shared descriptor and closes this copy.
func releaseCardStoreWriterLock(lock *os.File) error {
	return errors.Join(syscall.Flock(int(lock.Fd()), syscall.LOCK_UN), lock.Close())
}
