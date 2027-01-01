// Linux uses the freedesktop home Trash and one same-filesystem rename.
package foldertrash

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/goadesign/highbay/internal/renameat"
	"golang.org/x/sys/unix"
)

// move writes the restore information before publishing the folder in Trash.
func (trash Trash) move(ctx context.Context, folder Folder, verify func() error) (moveErr error) {
	if !filepath.IsAbs(trash.dataHome) {
		return errors.New("the server user's Trash is unavailable")
	}
	root, err := openTrashDirectory(unix.AT_FDCWD, filepath.Join(trash.dataHome, "Trash"), 0o077)
	if err != nil {
		return err
	}
	defer func() { moveErr = errors.Join(moveErr, unix.Close(root)) }()
	files, err := openTrashDirectory(root, "files", 0o022)
	if err != nil {
		return err
	}
	defer func() { moveErr = errors.Join(moveErr, unix.Close(files)) }()
	info, err := openTrashDirectory(root, "info", 0o022)
	if err != nil {
		return err
	}
	defer func() { moveErr = errors.Join(moveErr, unix.Close(info)) }()
	parent, err := unix.Open(filepath.Dir(folder.Path), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { moveErr = errors.Join(moveErr, unix.Close(parent)) }()

	var destination unix.Stat_t
	if err := unix.Fstat(files, &destination); err != nil {
		return err
	}
	if folder.Device != uint64(destination.Dev) {
		return errors.New("the folder is on a different filesystem from the user's Trash")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := verify(); err != nil {
		return err
	}
	name := "highbay-" + rand.Text()
	infoName := name + ".trashinfo"
	fd, err := unix.Openat(info, infoName, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("reserve Trash restore information: %w", err)
	}
	moved := false
	defer func() {
		if !moved {
			moveErr = errors.Join(moveErr, unix.Unlinkat(info, infoName, 0))
		}
	}()
	record := os.NewFile(uintptr(fd), infoName)
	escaped := (&url.URL{Path: folder.Path}).EscapedPath()
	_, err = fmt.Fprintf(record, "[Trash Info]\nPath=%s\nDeletionDate=%s\n", escaped, time.Now().Format("2006-01-02T15:04:05"))
	if err := errors.Join(err, record.Sync(), record.Close(), unix.Fsync(info)); err != nil {
		return fmt.Errorf("save Trash restore information: %w", err)
	}
	// The path used by verify can diverge from the opened parent. Both must
	// still identify the saved folder. Another process can still race a rename
	// by path after these checks.
	if err := folder.verifyPath(); err != nil {
		return err
	}
	var current unix.Stat_t
	base := filepath.Base(folder.Path)
	if err := unix.Fstatat(parent, base, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if !folder.matches(current) {
		return fmt.Errorf("the opened parent no longer contains the original folder at %q", folder.Path)
	}
	if err := renameat.NoReplace(parent, base, files, name); err != nil {
		return fmt.Errorf("rename the folder into Trash: %w", err)
	}
	moved = true
	return errors.Join(unix.Fsync(files), unix.Fsync(parent))
}

// openTrashDirectory confines Trash writes to directories owned by this user.
func openTrashDirectory(parent int, name string, denied uint32) (int, error) {
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open the user's Trash directory %q: %w", name, err)
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return -1, errors.Join(err, unix.Close(fd))
	}
	if int(stat.Uid) != os.Geteuid() || stat.Mode&denied != 0 {
		return -1, errors.Join(fmt.Errorf("the Trash directory %q is not private to the server user", name), unix.Close(fd))
	}
	return fd, nil
}

// mountPaths reads the namespace's mount points, including bind mounts on the
// same device as the directory they cover.
func mountPaths() ([]string, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	paths, err := readMountPaths(f)
	return paths, errors.Join(err, f.Close())
}

// readMountPaths decodes the mount point field in the kernel's mount table.
func readMountPaths(table io.Reader) ([]string, error) {
	var paths []string
	decode := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")
	scanner := bufio.NewScanner(table)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 || !filepath.IsAbs(fields[4]) {
			return nil, errors.New("Linux did not report an absolute mount path")
		}
		paths = append(paths, decode.Replace(fields[4]))
	}
	return paths, scanner.Err()
}
