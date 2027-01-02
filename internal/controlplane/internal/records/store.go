// Package records owns the files of saved Change Cards and of the evaluated
// designs they name, and the lock that lets one process at a time write them.
// It decides where a file is, how a save becomes visible and durable, and
// whether a file is the one that was saved. What a card says, and which
// design belongs to which revision, is the control plane's to decide.
package records

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// Store reads and writes the cards directory of one project. One process at a
// time may open a directory. Within that process the control plane's lock
// guards the store: its read lock for reads of cards, and its write lock for
// every save, Close and HandOver. Evidence never changes once it is saved, so
// ReadEvidence and CheckEvidence need no lock.
type Store struct {
	// dir is the physical path of the cards directory.
	dir string
	// lock keeps other processes out. Close and HandOver set it to nil. Cards
	// can then be neither read nor written, so a request still running when
	// the lock is released cannot write to a directory another process may
	// now hold.
	lock *CardsLock
	// syncCards makes a card's rename, or a new evidence directory, durable.
	// syncEvidence does it for an evidence file. Tests replace either to fail
	// only that step.
	syncCards    func(*os.File) error
	syncEvidence func(fd int) error
}

// stagingFile is the name each save writes before it renames the file into
// place. A card and an evidence file each have it in their own directory. No
// read opens it, so a save that was cut short leaves nothing anyone uses.
const stagingFile = "pending"

// ErrClosed reports a request that reached the store after the control plane
// was closed.
var ErrClosed = errors.New("control plane is closed")

// Open resolves dir to its physical path, creates it (0700) when missing and
// takes its writer lock. It fails when another process holds the lock.
func Open(dir string) (*Store, error) {
	physical, err := cardStoreDir(dir)
	if err != nil {
		return nil, err
	}
	lock, busy, err := tryCardStoreWriterLock(physical, os.O_CREATE)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, fmt.Errorf("cards directory %s is in use by another process", physical)
	}
	return newStore(physical, &CardsLock{file: lock}), nil
}

// Adopt opens the store in dir with held, the writer lock that the server
// this process replaced through exec held, once held proves to be the current
// lock of dir. Every failure releases held, which is then of no use to this
// process.
func Adopt(dir string, held *CardsLock) (*Store, error) {
	physical, err := cardStoreDir(dir)
	if err == nil {
		err = held.confirm(physical)
	}
	if err != nil {
		return nil, errors.Join(err, held.Release())
	}
	return newStore(physical, held), nil
}

// newStore serves the cards in physical under lock, which the store owns from
// here on.
func newStore(physical string, lock *CardsLock) *Store {
	return &Store{dir: physical, lock: lock, syncCards: (*os.File).Sync, syncEvidence: unix.Fsync}
}

// Dir returns the physical path of the cards directory. Other owners keep
// their files there too. Card and evidence files go through the store.
func (s *Store) Dir() string {
	return s.dir
}

// Closed reports whether the store gave up its writer lock.
func (s *Store) Closed() bool {
	return s.lock == nil
}

// Close releases the directory lock. Closing a closed store does nothing.
func (s *Store) Close() error {
	if s.lock == nil {
		return nil
	}
	// A child between fork and exec can still hold a duplicate descriptor.
	// The store owns the lock lifetime, so release it before closing our copy.
	err := s.lock.Release()
	s.lock = nil
	return err
}

// HandOver closes the store as Close does but keeps its writer lock held, and
// returns it for the server that replaces this process through exec. It
// returns nil when the store is already closed.
func (s *Store) HandOver() *CardsLock {
	lock := s.lock
	s.lock = nil
	return lock
}

// flush makes the names in the cards directory durable, so a completed rename
// survives a crash.
func (s *Store) flush() error {
	dir, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	return errors.Join(s.syncCards(dir), dir.Close())
}

// writeStaged writes data to the open staging file, flushes and closes it. The
// caller renames the file only when this succeeds.
func writeStaged(file *os.File, data []byte) error {
	_, err := file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}
