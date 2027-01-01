// macOS sends one folder to the system Trash command.
package foldertrash

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// move uses the user's Trash on the home volume. Other volumes are refused
// because Highbay promises a single move without a cross-volume fallback.
func (trash Trash) move(ctx context.Context, folder Folder, verify func() error) error {
	return moveOnMac(ctx, folder, trash.homeDir, verify, runTrashCommand)
}

// moveOnMac checks the home volume and calls the system command once.
func moveOnMac(
	ctx context.Context, folder Folder, home string, verify func() error,
	run func(context.Context, string, ...string) ([]byte, error),
) error {
	if !filepath.IsAbs(home) {
		return errors.New("the server user's home folder is unavailable")
	}
	var userHome unix.Stat_t
	if err := unix.Stat(home, &userHome); err != nil {
		return fmt.Errorf("read the server user's home folder: %w", err)
	}
	if folder.Device != uint64(userHome.Dev) {
		return errors.New("the folder is on a different volume from the user's Trash")
	}
	if err := verify(); err != nil {
		return err
	}
	if err := folder.verifyPath(); err != nil {
		return err
	}
	output, err := run(ctx, "/usr/bin/trash", "-s", folder.Path)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("this macOS version does not have /usr/bin/trash")
	}
	if err != nil && len(output) != 0 {
		return fmt.Errorf("macOS Trash reported %s: %w", strings.TrimSpace(string(output)), err)
	}
	return err
}

// runTrashCommand runs macOS Trash without a shell or interactive input.
func runTrashCommand(ctx context.Context, path string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, path, args...).CombinedOutput()
}

// mountPaths reads the host's mounted paths without opening those folders.
func mountPaths() ([]string, error) {
	count, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return nil, err
	}
	stats := make([]unix.Statfs_t, count+1)
	count, err = unix.Getfsstat(stats, unix.MNT_NOWAIT)
	if err != nil {
		return nil, err
	}
	if count >= len(stats) {
		return nil, errors.New("mounted filesystems changed during the check")
	}
	paths := make([]string, 0, count)
	for _, stat := range stats[:count] {
		paths = append(paths, unix.ByteSliceToString(stat.Mntonname[:]))
	}
	return paths, nil
}
