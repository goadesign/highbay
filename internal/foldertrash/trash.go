// Package foldertrash moves a verified folder to the host user's Trash.
package foldertrash

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Trash holds the host paths used for a same-filesystem Trash move.
type Trash struct {
	homeDir  string
	dataHome string
	mounts   func() ([]string, error)
}

// Folder identifies the physical directory its owner approved for the move.
type Folder struct {
	// Path is the absolute path saved when the owner kept the copy.
	Path string
	// Device identifies the filesystem that contains the original directory.
	Device uint64
	// Inode identifies the original directory on that filesystem.
	Inode uint64
}

// New binds the host user's home and freedesktop data directories to the mover.
func New(homeDir, dataHome string) Trash {
	if !filepath.IsAbs(dataHome) && filepath.IsAbs(homeDir) {
		dataHome = filepath.Join(homeDir, ".local", "share")
	}
	return Trash{homeDir: homeDir, dataHome: dataHome, mounts: mountPaths}
}

// Move moves folder once. Verify runs after the host checks and before any
// Trash writes, to let its owner check the saved folder and Git metadata.
func (trash Trash) Move(ctx context.Context, folder Folder, verify func() error) error {
	if !filepath.IsAbs(folder.Path) || filepath.Clean(folder.Path) != folder.Path ||
		filepath.Dir(folder.Path) == folder.Path {
		return errors.New("the saved folder has no movable absolute path")
	}
	resolved, err := filepath.EvalSymlinks(folder.Path)
	if err != nil {
		return err
	}
	paths, err := trash.mounts()
	if err != nil {
		return fmt.Errorf("check mounted folders: %w", err)
	}
	for _, path := range paths {
		if pathWithin(folder.Path, path) || pathWithin(resolved, path) {
			return fmt.Errorf("a filesystem is mounted at %q", path)
		}
	}
	return trash.move(ctx, folder, verify)
}

// verifyPath checks that the original path still names the approved folder.
func (folder Folder) verifyPath() error {
	stat, err := folderID(folder.Path)
	if err != nil {
		return err
	}
	if !folder.matches(stat) {
		return fmt.Errorf("the original folder at %q changed before the move", folder.Path)
	}
	return nil
}

// matches checks the saved identity against a physical directory's metadata.
func (folder Folder) matches(stat unix.Stat_t) bool {
	return stat.Mode&unix.S_IFMT == unix.S_IFDIR && uint64(stat.Dev) == folder.Device &&
		uint64(stat.Ino) == folder.Inode
}

// pathWithin includes the directory itself when checking for a mounted path.
func pathWithin(directory, path string) bool {
	relative, err := filepath.Rel(directory, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// folderID reads a physical folder without accepting a symlink at its path.
func folderID(folder string) (unix.Stat_t, error) {
	var stat unix.Stat_t
	if err := unix.Lstat(folder, &stat); err != nil {
		return stat, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return stat, fmt.Errorf("%q is no longer a physical folder", folder)
	}
	return stat, nil
}
