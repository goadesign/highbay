// This file gives a native check's Go commands a temporary folder whose path
// is short enough for Unix sockets, while every file stays in the operation's
// own folder.
package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

type (
	// tempLinkRecord names the private folder that holds an operation's
	// temporary-folder link, by path and by the identity it had when the
	// operation created it, so cleanup acts only on that same folder.
	tempLinkRecord struct {
		// Path is the folder's absolute path.
		Path string `json:"path"`
		// Dev is the folder's device number at creation.
		Dev uint64 `json:"dev"`
		// Ino is the folder's inode number at creation.
		Ino uint64 `json:"ino"`
	}
)

const (
	// tempLinkFile, inside the operation folder, holds the tempLinkRecord.
	tempLinkFile = "temp-link.json"
	// tempLinkPattern names the private folder in the helper's temporary
	// folder; os.MkdirTemp replaces the star with random digits.
	tempLinkPattern = "highbay-*"
	// tempLinkName is the link inside that folder. Go commands receive its
	// path as TMPDIR.
	tempLinkName = "t"
)

// createTempLink sets op.tempLink, the TMPDIR every Go command of the
// operation receives. A Unix socket path holds at most 103 bytes on macOS
// and 107 on Linux, and dir/tmp inside the project state folder is already
// longer, so a test that binds a socket in a fresh temporary folder could not
// run there. The link is <helper's temporary folder>/highbay-<digits>/t, a
// folder this operation creates exclusively and privately, and it points at
// dir/tmp, where every file the tests write still lives. It adds about 20
// bytes to the developer's own temporary folder path; whether a given socket
// fits still depends on that folder and the names the test chooses.
//
// The folder is recorded in dir before the link exists, so
// removeOperationScratch can find it after an interrupted run.
func (op *checkOperation) createTempLink() error {
	root, err := filepath.Abs(os.TempDir())
	if err != nil {
		return fmt.Errorf("resolve the temporary folder for the check: %w", err)
	}
	holder, err := os.MkdirTemp(root, tempLinkPattern)
	if err != nil {
		return fmt.Errorf("create the check's short temporary folder: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Lstat(holder, &st); err != nil {
		return errors.Join(fmt.Errorf("read the check's short temporary folder: %w", err), unix.Rmdir(holder))
	}
	record, err := json.Marshal(tempLinkRecord{Path: holder, Dev: uint64(st.Dev), Ino: st.Ino})
	if err != nil {
		return errors.Join(err, unix.Rmdir(holder))
	}
	if err := os.WriteFile(op.path(tempLinkFile), record, 0o600); err != nil {
		return errors.Join(fmt.Errorf("record the check's short temporary folder: %w", err), unix.Rmdir(holder))
	}
	link := filepath.Join(holder, tempLinkName)
	if err := os.Symlink(op.path("tmp"), link); err != nil {
		return fmt.Errorf("link the check's short temporary folder: %w", err)
	}
	op.tempLink = link
	return nil
}

// removeTempLink removes the private folder recorded in dir and the link in
// it. It acts only on the folder this operation created: the recorded path
// must still name a folder with the recorded device and inode, so the link
// inside it is this operation's own. It removes the link only while it still
// points at dir/tmp, and the folder only when that leaves it empty, so
// anything else found there stays. A missing record or folder means there is
// nothing to remove.
func removeTempLink(dir string) error {
	raw, err := os.ReadFile(filepath.Join(dir, tempLinkFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the check's short temporary folder record: %w", err)
	}
	var record tempLinkRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return fmt.Errorf("decode the check's short temporary folder record: %w", err)
	}
	holder := record.Path
	var st unix.Stat_t
	if err := unix.Lstat(holder, &st); errors.Is(err, unix.ENOENT) {
		return nil
	} else if err != nil {
		return fmt.Errorf("read the check's short temporary folder: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || uint64(st.Dev) != record.Dev || st.Ino != record.Ino {
		return nil
	}
	link := filepath.Join(holder, tempLinkName)
	if target, err := os.Readlink(link); err == nil && target == filepath.Join(dir, "tmp") {
		if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the check's short temporary folder link: %w", err)
		}
	}
	err = unix.Rmdir(holder)
	if err == nil || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
		return nil
	}
	return fmt.Errorf("remove the check's short temporary folder: %w", err)
}
