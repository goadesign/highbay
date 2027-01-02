// This file saves and checks evidence: the evaluated designs and comparisons
// that cards name. An evidence file is named by the digest of its content and
// never changes.

package records

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/goadesign/highbay/internal/renameat"
	"golang.org/x/sys/unix"
)

// evidenceDirectory holds the evidence files, inside the cards directory.
const evidenceDirectory = "evaluations"

// EvidenceReference identifies one evidence file by its exact encoded bytes.
// Cards save it.
type EvidenceReference struct {
	// Digest identifies the exact encoded bytes.
	Digest string `json:"digest"`
	// Size lets work scans verify the referenced file's length without decoding it.
	Size int64 `json:"size"`
}

// Valid reports whether the reference can name an evidence file.
func (ref EvidenceReference) Valid() bool {
	return ref.Size > 0 && digestPattern.MatchString(ref.Digest)
}

// SaveEvidence makes value durable before it returns its reference, so a card
// saved afterwards never names a file that is missing. Saving the same value
// again returns the same reference.
func (s *Store) SaveEvidence(value any) (_ EvidenceReference, retErr error) {
	if s.lock == nil {
		return EvidenceReference{}, ErrClosed
	}
	data, err := json.Marshal(value)
	if err != nil {
		return EvidenceReference{}, fmt.Errorf("encode saved design evidence: %w", err)
	}
	sum := sha256.Sum256(data)
	ref := EvidenceReference{Digest: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	switch err := os.Mkdir(filepath.Join(s.dir, evidenceDirectory), 0o700); {
	case err == nil:
		if err := s.flush(); err != nil {
			return EvidenceReference{}, fmt.Errorf("sync design evaluation directory: %w", err)
		}
	case errors.Is(err, os.ErrExist):
	default:
		return EvidenceReference{}, fmt.Errorf("create design evaluation directory: %w", err)
	}

	dirFD, err := s.openEvidenceDirectory()
	if err != nil {
		return EvidenceReference{}, err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(dirFD)) }()

	// Verify an existing file before using it as the published identity of a
	// new value. Card updates that already hold a reference do not encode its
	// body again.
	body, err := openEvidence(dirFD, ref)
	switch {
	case err == nil:
		hash := sha256.New()
		_, readErr := io.Copy(hash, body)
		if err := errors.Join(readErr, body.Close()); err != nil {
			return EvidenceReference{}, fmt.Errorf("read saved design evaluation: %w", err)
		}
		if !bytes.Equal(hash.Sum(nil), sum[:]) {
			return EvidenceReference{}, errors.New("saved design evidence does not match its reference")
		}
	case errors.Is(err, os.ErrNotExist):
		if err := publishEvidence(dirFD, evidenceFileName(ref), data); err != nil {
			return EvidenceReference{}, fmt.Errorf("save design evidence: %w", err)
		}
	default:
		return EvidenceReference{}, err
	}
	if err := s.syncEvidence(dirFD); err != nil {
		return EvidenceReference{}, fmt.Errorf("sync saved design evaluation: %w", err)
	}
	return ref, nil
}

// ReadEvidence verifies an evidence file before it returns the decoded value.
func ReadEvidence[T any](s *Store, ref EvidenceReference) (_ *T, retErr error) {
	dirFD, err := s.openEvidenceDirectory()
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(dirFD)) }()
	body, err := openEvidence(dirFD, ref)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, body.Close()) }()

	var value *T
	hash := sha256.New()
	decoder := json.NewDecoder(io.TeeReader(body, hash))
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode saved design evaluation: %w", err)
	}
	if err := decoder.Decode(new(struct{})); !errors.Is(err, io.EOF) {
		return nil, errors.New("saved design evaluation contains trailing data")
	}
	if value == nil || hex.EncodeToString(hash.Sum(nil)) != ref.Digest {
		return nil, errors.New("saved design evidence does not match its reference")
	}
	return value, nil
}

// CheckEvidence reports the first reference whose file is missing or has
// another length. It reads no file's content, so scans of every card can use
// it. ReadEvidence verifies the content as well.
func (s *Store) CheckEvidence(refs ...EvidenceReference) (retErr error) {
	if len(refs) == 0 {
		return nil
	}
	dirFD, err := s.openEvidenceDirectory()
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(dirFD)) }()
	for i, ref := range refs {
		if slices.Contains(refs[:i], ref) {
			continue
		}
		file, err := openEvidence(dirFD, ref)
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
	}
	return nil
}

// openEvidenceDirectory opens the evidence directory without following a link
// and requires it to be private to this account. The caller closes the
// descriptor.
func (s *Store) openEvidenceDirectory() (int, error) {
	fd, err := unix.Open(
		filepath.Join(s.dir, evidenceDirectory), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0,
	)
	if err != nil {
		return -1, fmt.Errorf("open design evaluation directory: %w", err)
	}
	var info unix.Stat_t
	err = unix.Fstat(fd, &info)
	if err == nil && (info.Uid != uint32(os.Geteuid()) || info.Mode&0o777 != 0o700) {
		err = fmt.Errorf("design evaluation directory must be private to this account: %w", fs.ErrPermission)
	}
	if err != nil {
		return -1, errors.Join(err, unix.Close(fd))
	}
	return fd, nil
}

// evidenceFileName names the file of a reference in the evidence directory.
func evidenceFileName(ref EvidenceReference) string {
	return ref.Digest + ".json"
}

// openEvidence checks the reference, the file type and the exact length before
// anyone reads the body.
func openEvidence(dirFD int, ref EvidenceReference) (*os.File, error) {
	if !ref.Valid() {
		return nil, errors.New("invalid saved design evaluation reference")
	}
	name := evidenceFileName(ref)
	fd, err := unix.Openat(dirFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open saved design evaluation: %w", err)
	}
	file := os.NewFile(uintptr(fd), name)
	info, err := file.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Size() != ref.Size) {
		err = errors.New("saved design evaluation length or file type does not match its reference")
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

// publishEvidence gives data its final name in the open evidence directory,
// and never replaces a file that has that name already. The caller flushes the
// directory before any card names the file.
func publishEvidence(dirFD int, name string, data []byte) error {
	// An interrupted save may have left its staging file.
	if err := unix.Unlinkat(dirFD, stagingFile, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("remove an unfinished save: %w", err)
	}
	fd, err := unix.Openat(
		dirFD, stagingFile, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644,
	)
	if err != nil {
		return fmt.Errorf("create temporary %s: %w", name, err)
	}
	err = writeStaged(os.NewFile(uintptr(fd), stagingFile), data)
	if err == nil {
		err = renameat.NoReplace(dirFD, stagingFile, dirFD, name)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", name, err), unix.Unlinkat(dirFD, stagingFile, 0))
	}
	return nil
}
