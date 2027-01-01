// This file verifies the retained folder and its exact Git registration.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// captureDiscardedCopy binds the physical folder and registration to the
// already registered private branch. An absent copy is valid evidence.
func (w isolatedWorktree) captureDiscardedCopy(ctx context.Context) (*discardedRepairCopy, error) {
	folder, err := discardedDirectoryAt(w.Directory)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := w.inspect(ctx); err != nil {
		return nil, err
	}
	raw, err := runGitRead(ctx, w.Directory, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	registration, err := discardedDirectoryAt(strings.TrimSuffix(string(raw), "\n"))
	if err != nil {
		return nil, err
	}
	commonPath, err := readDiscardedGitLink(filepath.Join(registration.Path, "commondir"), "")
	if err != nil {
		return nil, err
	}
	common, err := discardedDirectoryAt(commonPath)
	if err != nil {
		return nil, err
	}
	copy := &discardedRepairCopy{Directory: folder, Registration: registration, Common: common}
	return copy, copy.verify(w)
}

// verify checks both Git links and the branch against the saved directories.
// It never looks for a replacement checkout elsewhere in the repository.
func (copy *discardedRepairCopy) verify(checkout isolatedWorktree) error {
	if copy == nil {
		return errors.New("Highbay has no verified copy of this repair")
	}
	if copy.Directory.Path != checkout.Directory {
		return errors.New("the saved repair folder has changed")
	}
	if err := copy.Directory.verify(); err != nil {
		return fmt.Errorf("the original repair folder is missing or has changed: %w", err)
	}
	if err := copy.verifyRegistration(checkout.Branch); err != nil {
		return err
	}
	dotGit := filepath.Join(copy.Directory.Path, ".git")
	linkedTo, err := readDiscardedGitLink(dotGit, "gitdir: ")
	if err != nil || linkedTo != copy.Registration.Path {
		return errors.New("the repair folder no longer points to its original Git registration")
	}
	linkedFrom, err := readDiscardedGitLink(filepath.Join(copy.Registration.Path, "gitdir"), "")
	if err != nil || linkedFrom != dotGit {
		return errors.New("the original Git registration no longer points to the repair folder")
	}
	return nil
}

// verifyRegistration checks that the original administration directory still
// uses the original repository and private branch.
func (copy *discardedRepairCopy) verifyRegistration(branch string) error {
	if err := copy.Registration.verify(); err != nil {
		return fmt.Errorf("the repair's Git registration is missing or has changed: %w", err)
	}
	if err := copy.Common.verify(); err != nil {
		return fmt.Errorf("the Git repository for this repair changed: %w", err)
	}
	common, err := readDiscardedGitLink(filepath.Join(copy.Registration.Path, "commondir"), "")
	if err != nil || common != copy.Common.Path {
		return errors.New("the repair's Git registration points to a different repository")
	}
	head, err := readDiscardedGitFile(filepath.Join(copy.Registration.Path, "HEAD"))
	if err != nil || strings.TrimRight(head, "\r\n") != "ref: refs/heads/"+branch {
		return errors.New("the repair folder no longer has its original branch checked out")
	}
	return nil
}

// discardedDirectoryAt captures a directory itself rather than a symbolic link.
func discardedDirectoryAt(path string) (discardedDirectory, error) {
	if !filepath.IsAbs(path) {
		return discardedDirectory{}, errors.New("Git did not provide an absolute directory")
	}
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return discardedDirectory{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return discardedDirectory{}, errors.New("path is not a physical directory")
	}
	return discardedDirectory{Path: path, Device: uint64(st.Dev), Inode: st.Ino}, nil
}

// verify rejects an existing but different directory at the saved path.
func (directory discardedDirectory) verify() error {
	current, err := discardedDirectoryAt(directory.Path)
	if err != nil {
		return err
	}
	if current != directory {
		return errors.New("the directory has been replaced")
	}
	return nil
}

// readDiscardedGitLink resolves Git's absolute and relative link formats
// without following a filesystem symlink at the link file itself.
func readDiscardedGitLink(path, prefix string) (string, error) {
	raw, err := readDiscardedGitFile(path)
	if err != nil {
		return "", err
	}
	link, ok := strings.CutPrefix(strings.TrimRight(raw, "\r\n"), prefix)
	if !ok || link == "" {
		return "", errors.New("invalid Git worktree link")
	}
	if !filepath.IsAbs(link) {
		link = filepath.Join(filepath.Dir(path), link)
	}
	return filepath.Clean(link), nil
}

// readDiscardedGitFile reads only a regular Git metadata file. Limiting the
// read bounds the work when a local edit replaced the file with other data.
func readDiscardedGitFile(path string) (string, error) {
	const metadataLimit = 1 << 16
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		return "", errors.Join(err, file.Close())
	}
	if !info.Mode().IsRegular() {
		return "", errors.Join(errors.New("Git metadata is not a regular file"), file.Close())
	}
	data, readErr := io.ReadAll(io.LimitReader(file, metadataLimit+1))
	if err := errors.Join(readErr, file.Close()); err != nil {
		return "", err
	}
	if len(data) > metadataLimit {
		return "", errors.New("Git metadata file exceeds the worktree link limit")
	}
	return string(data), nil
}
