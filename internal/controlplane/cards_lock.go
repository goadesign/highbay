// This file exposes the card-store lock operations used by Highbay commands
// to start, stop or replace a project server.
package controlplane

import "github.com/goadesign/highbay/internal/controlplane/internal/records"

// CardsLock keeps the cards directory locked across a server replacement.
type CardsLock = records.CardsLock

// InheritCardsLock receives the card-store lock from the server this process
// replaced and prevents it from being passed to any child process.
func InheritCardsLock(fd uintptr) (*CardsLock, error) {
	return records.InheritCardsLock(fd)
}

// CardStoreInUse checks whether a server holds the directory's writer lock.
// It leaves the directory untouched when it has no lock file yet.
func CardStoreInUse(dir string) (bool, error) {
	return records.CardStoreInUse(dir)
}

// WithIdleCardStore runs maintenance with the directory's writer lock held.
// When a server holds the lock already, it returns false without calling use.
func WithIdleCardStore(dir string, use func() error) (bool, error) {
	return records.WithIdleCardStore(dir, use)
}
