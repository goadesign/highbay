// This file reads, lists and replaces the card files.

package records

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// cardFileSuffix follows the hashed change ID in a card's file name.
const cardFileSuffix = ".json"

// digestPattern matches a lowercase hex SHA-256 digest, which names every card
// and evidence file.
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// CardFileName names the card file of changeID. Hashing the ID keeps any
// change ID inside the directory and gives IDs that differ only in case
// different files.
func CardFileName(changeID string) string {
	sum := sha256.Sum256([]byte(changeID))
	return hex.EncodeToString(sum[:]) + cardFileSuffix
}

// CardFileKey returns the hashed change ID in a card's file name. The same
// hash names the folder of the request's submitted text. It is false for the
// name of any other file.
func CardFileKey(name string) (string, bool) {
	key, found := strings.CutSuffix(name, cardFileSuffix)
	return key, found && digestPattern.MatchString(key)
}

// CardFileNames lists the card files in directory order. Another owner's file
// in the same directory is not listed.
func (s *Store) CardFileNames() ([]string, error) {
	if s.lock == nil {
		return nil, ErrClosed
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("read cards directory: %w", err)
	}
	var names []string
	for _, entry := range entries {
		if _, card := CardFileKey(entry.Name()); card {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// ReadCard returns the saved bytes of changeID's card. False means that no
// card was saved for that ID.
func (s *Store) ReadCard(changeID string) ([]byte, bool, error) {
	if s.lock == nil {
		return nil, false, ErrClosed
	}
	data, err := s.ReadCardFile(CardFileName(changeID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read change card %q: %w", changeID, err)
	}
	return data, true, nil
}

// ReadCardFile returns the saved bytes of the card file with this name, one
// that CardFileNames or CardFileName returned.
func (s *Store) ReadCardFile(name string) ([]byte, error) {
	if s.lock == nil {
		return nil, ErrClosed
	}
	return ReadRegularFile(filepath.Join(s.dir, name))
}

// SaveCard replaces changeID's card with data in one step. It writes and
// flushes the staging file, then renames it over the card's file. Only one
// save runs at a time, so one staging file is enough, and the next save
// overwrites what an interrupted one left in it. An error before the rename
// leaves the previous card in place. An error flushing the directory after it
// means that the new card is in place but may not survive a crash, and the
// error says so.
func (s *Store) SaveCard(changeID string, data []byte) error {
	if s.lock == nil {
		return ErrClosed
	}
	staging := filepath.Join(s.dir, stagingFile)
	// O_NOFOLLOW: a link planted at the staging name must not redirect the
	// write to another file.
	file, err := os.OpenFile(staging, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err == nil {
		err = writeStaged(file, data)
	}
	if err == nil {
		err = os.Rename(staging, filepath.Join(s.dir, CardFileName(changeID)))
	}
	if err != nil {
		return fmt.Errorf("save change card %q: %w", changeID, err)
	}
	if err := s.flush(); err != nil {
		return fmt.Errorf("change card %q is saved but may not survive a crash: %w", changeID, err)
	}
	return nil
}

// ReadRegularFile reads path without following a link in its last element and
// refuses anything but a regular file. The control plane reads its other
// private records with it too.
func ReadRegularFile(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	data, err := io.ReadAll(file)
	return data, errors.Join(err, file.Close())
}
