// This file owns the project's private state files: it reads and atomically
// replaces files and folders that only this account can open.
package project

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

type (
	// unsyncedReplace reports a private file whose new content replaced the
	// old content, so every reader on this machine already sees it, but whose
	// folder could not be synced afterwards: the replacement may not survive
	// a power loss or an operating-system crash. writePrivate and writeJSON
	// return it; fileReplaced recognizes it.
	unsyncedReplace struct {
		// err is the failure to open, sync or close the folder.
		err error
	}
)

var (
	// errNotPrivateFolder refuses a state folder that is a link, can be opened by another
	// account, or belongs to another account; stateFolderError names its repair.
	errNotPrivateFolder = errors.New("project state directory must be private and owned by this account")
	// errNotPrivateFile refuses a state file that is a link, can be read by another account,
	// or belongs to another account; stateFileError names its repair.
	errNotPrivateFile = errors.New("project state file must be private and owned by this account")
)

// Error says that the file was replaced and why its folder was not synced.
func (e *unsyncedReplace) Error() string {
	return "the file was replaced but its folder could not be synced: " + e.err.Error()
}

// Unwrap returns the folder failure.
func (e *unsyncedReplace) Unwrap() error { return e.err }

// readJSON rejects trailing data and unsafe private files. Unknown fields
// are ignored: every record it reads (project.json, running.json, managed
// sessions) is written only by the project server into its private state
// folder, so a field a later build removed must not make the record
// unreadable.
func readJSON(path string, value any) error {
	raw, err := readPrivate(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(value); err != nil {
		return fmt.Errorf("decode project state: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("trailing project state")
	}
	return nil
}

// writeJSON writes the complete owner-private current-format document, then
// syncs its folder with syncFolder (see replacePrivate).
func writeJSON(path string, value any, syncFolder func(string) error) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return replacePrivate(path, raw, syncFolder)
}

// privateDirectory refuses symlinks, permissive directories, and another account's state.
func privateDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !ownedDirectory(info) || info.Mode().Perm() != 0o700 {
		return errNotPrivateFolder
	}
	return nil
}

// ownedDirectory verifies that info names a real directory of this account.
func ownedDirectory(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && int(st.Uid) == os.Geteuid()
}

// readPrivate refuses links and non-private files before reading their credential-bearing bytes.
func readPrivate(path string) (raw []byte, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || int(st.Uid) != os.Geteuid() {
		return nil, errNotPrivateFile
	}
	return io.ReadAll(f)
}

// writePrivate atomically publishes and syncs a private file, never following
// a destination symlink (see replacePrivate).
func writePrivate(path string, raw []byte) error {
	return replacePrivate(path, raw, syncDirectory)
}

// replacePrivate atomically replaces a private file, never following a
// destination symlink, then syncs its folder with syncFolder. When the file
// was replaced but that sync failed, it returns an *unsyncedReplace: the
// caller already changed what every reader sees, so it keeps any matching
// change it made in memory.
func replacePrivate(path string, raw []byte, syncFolder func(string) error) error {
	published, err := publishPrivate(context.Background(), path, raw, syncFolder)
	if published && err != nil {
		return &unsyncedReplace{err: err}
	}
	return err
}

// fileReplaced reports whether a write that failed with err still replaced
// its file: only syncing the file's folder failed. Memory the caller changed
// before writing then matches the file and stays.
func fileReplaced(err error) bool {
	var unsynced *unsyncedReplace
	return errors.As(err, &unsynced)
}

// syncDirectory makes the entries of the folder dir durable.
func syncDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// publishPrivate stages a private file before checking the caller at the
// replacement, then syncs the containing folder with syncFolder. It reports
// whether the replacement went through even if that sync failed.
func publishPrivate(
	ctx context.Context, path string, raw []byte, syncFolder func(string) error,
) (published bool, err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".write-")
	if err != nil {
		return false, err
	}
	name := f.Name()
	defer func() {
		if published {
			return
		}
		removeErr := os.Remove(name)
		if !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()
	_, writeErr := f.Write(raw)
	if err = errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return false, err
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	if err = os.Rename(name, path); err != nil {
		return false, err
	}
	return true, syncFolder(filepath.Dir(path))
}

// readCredential validates the persisted random-token format without exposing credential bytes in errors.
func readCredential(path string) (string, error) {
	raw, err := readPrivate(path)
	if err != nil {
		return "", err
	}
	if len(raw) != 64 {
		return "", errors.New("invalid credential file")
	}
	if _, err := hex.DecodeString(string(raw)); err != nil {
		return "", errors.New("invalid credential file")
	}
	return string(raw), nil
}
