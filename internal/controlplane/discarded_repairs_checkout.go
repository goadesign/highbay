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

// discardedCopyMismatch means the observed metadata cannot identify the
// original checkout. A failed read does not establish a mismatch.
type discardedCopyMismatch string

// captureDiscardedCopy returns nil evidence when the physical checkout can no
// longer be verified. A failed read leaves the discard available to retry.
func (w isolatedWorktree) captureDiscardedCopy(ctx context.Context) (*discardedRepairCopy, error) {
	copy, err := w.readDiscardedCopy()
	if canceled := ctx.Err(); canceled != nil {
		return nil, canceled
	}
	if err != nil {
		var mismatch discardedCopyMismatch
		if errors.As(err, &mismatch) || errors.Is(err, fs.ErrNotExist) ||
			errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			return nil, nil
		}
		return nil, err
	}
	common, err := runGitRead(ctx, w.Repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	if strings.TrimSuffix(string(common), "\n") != copy.Common.Path {
		return nil, nil
	}
	checkout, err := runGitRead(ctx, w.Directory, "rev-parse", "--show-toplevel", "--show-prefix", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(string(checkout), "\n"), "\n")
	if len(lines) != 3 {
		return nil, errors.New("Git did not report the working copy's root, prefix, and commit")
	}
	if lines[0] != w.Directory || lines[1] != "" {
		return nil, nil
	}
	return copy, nil
}

// readDiscardedCopy observes the linked folder and the same Git metadata that
// Reopen and approved-repair cleanup require. It cannot turn a Git command failure into a
// positive claim that the checkout changed.
func (w isolatedWorktree) readDiscardedCopy() (*discardedRepairCopy, error) {
	folder, err := discardedDirectoryAt(w.Directory)
	if err != nil {
		return nil, err
	}
	registrationPath, err := readDiscardedGitLink(filepath.Join(w.Directory, ".git"), "gitdir: ")
	if err != nil {
		return nil, err
	}
	registration, err := discardedDirectoryAt(registrationPath)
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

// Error describes the observed checkout difference.
func (err discardedCopyMismatch) Error() string { return string(err) }

// verify checks both Git links and the branch against the saved directories.
// It never looks for a replacement checkout elsewhere in the repository.
func (copy *discardedRepairCopy) verify(checkout isolatedWorktree) error {
	if copy == nil {
		return discardedCopyMismatch("Highbay has no verified copy of this repair")
	}
	if copy.Directory.Path != checkout.Directory {
		return discardedCopyMismatch("the saved repair folder has changed")
	}
	if err := copy.Directory.verify(); err != nil {
		return fmt.Errorf("the original repair folder is missing or has changed: %w", err)
	}
	if err := copy.verifyRegistration(checkout.Branch); err != nil {
		return err
	}
	dotGit := filepath.Join(copy.Directory.Path, ".git")
	linkedTo, err := readDiscardedGitLink(dotGit, "gitdir: ")
	if err != nil {
		return fmt.Errorf("read the repair folder's Git link: %w", err)
	}
	if linkedTo != copy.Registration.Path {
		return discardedCopyMismatch("the repair folder no longer points to its original Git registration")
	}
	linkedFrom, err := readDiscardedGitLink(filepath.Join(copy.Registration.Path, "gitdir"), "")
	if err != nil {
		return fmt.Errorf("read the Git registration's link to the repair folder: %w", err)
	}
	if linkedFrom != dotGit {
		return discardedCopyMismatch("the original Git registration no longer points to the repair folder")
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
	if err != nil {
		return fmt.Errorf("read the Git registration's common directory: %w", err)
	}
	if common != copy.Common.Path {
		return discardedCopyMismatch("the repair's Git registration points to a different repository")
	}
	head, err := readDiscardedGitFile(filepath.Join(copy.Registration.Path, "HEAD"))
	if err != nil {
		return fmt.Errorf("read the Git registration's HEAD: %w", err)
	}
	if strings.TrimRight(head, "\r\n") != "ref: refs/heads/"+branch {
		return discardedCopyMismatch("the repair folder no longer has its original branch checked out")
	}
	return nil
}

// discardedDirectoryAt captures a directory itself rather than a symbolic link.
func discardedDirectoryAt(path string) (discardedDirectory, error) {
	if !filepath.IsAbs(path) {
		return discardedDirectory{}, discardedCopyMismatch("Git did not provide an absolute directory")
	}
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return discardedDirectory{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return discardedDirectory{}, discardedCopyMismatch("path is not a physical directory")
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
		return discardedCopyMismatch("the directory has been replaced")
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
		return "", discardedCopyMismatch("invalid Git worktree link")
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
		return "", errors.Join(discardedCopyMismatch("Git metadata is not a regular file"), file.Close())
	}
	data, readErr := io.ReadAll(io.LimitReader(file, metadataLimit+1))
	if err := errors.Join(readErr, file.Close()); err != nil {
		return "", err
	}
	if len(data) > metadataLimit {
		return "", discardedCopyMismatch("Git metadata file exceeds the worktree link limit")
	}
	return string(data), nil
}
