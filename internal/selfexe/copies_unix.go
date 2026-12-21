//go:build darwin || linux

// This file opens the per-project folder used for private executable copies.
package selfexe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// openCopies creates dir when it is missing and opens it. It refuses a link
// or a folder another account can open, so every copy runs from a folder
// only this account can change.
func openCopies(dir string) (*os.Root, error) {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("create the executable copies folder %s: %w", dir, err)
	}
	return openExistingCopies(dir)
}

// openExistingCopies opens dir, which must exist, with the checks of
// openCopies. Its error matches fs.ErrNotExist when dir is missing.
func openExistingCopies(dir string) (*os.Root, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("read the executable copies folder %s: %w", dir, err)
	}
	if !privateFolder(info) {
		return nil, fmt.Errorf("the executable copies folder %s must be a folder of this account that only this account can open", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open the executable copies folder %s: %w", dir, err)
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.Join(fmt.Errorf("the executable copies folder %s changed while it was opened", dir), err, root.Close())
	}
	return root, nil
}

// privateFolder reports whether info is a folder, not a link, that only this
// account owns and can open.
func privateFolder(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && info.Mode().Perm() == 0o700 && int(stat.Uid) == os.Geteuid()
}
