// This file describes the files and Git state a deletion would remove.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"golang.org/x/sys/unix"
)

// retainedCopyContents is the reviewable inventory and one fingerprint of the
// checkout. The fingerprint is independent of the checkout's location.
type retainedCopyContents struct {
	fingerprint string
	staged      []string
	unstaged    []string
	untracked   []string
	ignored     []string
	nested      []string
	links       []*genhighbay.DiscardedRepairLink
}

// inspectRetainedCopy inventories one verified worktree. Its caller compares
// the same fingerprint against the files after the exclusive move.
func inspectRetainedCopy(ctx context.Context, folder string) (retainedCopyContents, error) {
	contents := retainedCopyContents{
		staged: []string{}, unstaged: []string{}, untracked: []string{},
		ignored: []string{}, nested: []string{},
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return contents, err
	}
	digest := sha256.New()
	scanErr := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == ".git" {
			// The linked registration lives outside the working copy.
			// Its identity, branch and links are checked by the caller.
			return nil
		}
		if path.Base(name) == ".git" {
			if err := checkNestedGitStorage(root, name, entry); err != nil {
				return fmt.Errorf("%s: %w", path.Dir(name), err)
			}
			contents.nested = append(contents.nested, path.Dir(name))
		}
		if err := fingerprintRetainedFile(root, digest, name, entry, &contents); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	})
	if err := errors.Join(scanErr, root.Close()); err != nil {
		return contents, err
	}

	status, err := runGitRead(ctx, folder, "status", "--porcelain=v1", "-z", "--no-renames",
		"--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
	if err != nil {
		return contents, err
	}
	index, err := runGitRead(ctx, folder, "ls-files", "--stage", "-z")
	if err != nil {
		return contents, err
	}
	for record := range strings.SplitSeq(string(status), "\x00") {
		if record == "" {
			continue
		}
		if len(record) < 4 || record[2] != ' ' {
			return contents, errors.New("Git returned an unreadable working copy status")
		}
		name := record[3:]
		switch record[:2] {
		case "??":
			contents.untracked = append(contents.untracked, name)
		case "!!":
			contents.ignored = append(contents.ignored, name)
		default:
			if record[0] != ' ' {
				contents.staged = append(contents.staged, name)
			}
			if record[1] != ' ' {
				contents.unstaged = append(contents.unstaged, name)
			}
		}
	}
	fmt.Fprintf(digest, "%q\n%q\n", status, index)
	contents.fingerprint = hex.EncodeToString(digest.Sum(nil))
	return contents, nil
}

// fingerprintRetainedFile records link text without following it and refuses
// special files. Regular-file reads stay inside the checked-out folder.
func fingerprintRetainedFile(
	root *os.Root, digest hash.Hash, name string, entry fs.DirEntry, contents *retainedCopyContents,
) error {
	info, err := entry.Info()
	if err != nil {
		return err
	}
	fmt.Fprintf(digest, "%q %o\n", name, info.Mode())
	switch {
	case info.IsDir():
		return nil
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := root.Readlink(name)
		if err != nil {
			return err
		}
		fmt.Fprintf(digest, "%q\n", target)
		contents.links = append(contents.links, &genhighbay.DiscardedRepairLink{Path: name, Target: target})
		return nil
	case info.Mode().IsRegular():
		file, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		opened, err := file.Stat()
		if err != nil {
			return errors.Join(err, file.Close())
		}
		if !os.SameFile(opened, info) || !opened.Mode().IsRegular() {
			return errors.Join(errors.New("the file was replaced during the review"), file.Close())
		}
		fmt.Fprintf(digest, "%d\n", info.Size())
		size, readErr := io.Copy(digest, file)
		after, statErr := file.Stat()
		if err := errors.Join(readErr, statErr, file.Close()); err != nil {
			return err
		}
		if size != info.Size() || after.Size() != size || !info.ModTime().Equal(after.ModTime()) {
			return errors.New("the file changed during the review")
		}
		return nil
	default:
		return errors.New("this special file cannot be reviewed for deletion")
	}
}

// checkNestedGitStorage refuses linked repositories whose data cannot be
// verified inside the copy. An embedded standalone .git directory is walked.
func checkNestedGitStorage(root *os.Root, name string, entry fs.DirEntry) error {
	if entry.IsDir() {
		for _, marker := range []string{"commondir", "objects/info/alternates", "objects/info/http-alternates"} {
			if _, err := root.Lstat(path.Join(name, marker)); err == nil {
				return errors.New("Back up this nested repository's files and history and remove its checkout before trying again.")
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	if entry.Type().IsRegular() {
		// Resolve the marker only for classification. Do not open a Git
		// repository that a .git file points to outside the copy.
		directory, err := readDiscardedGitLink(filepath.Join(root.Name(), filepath.FromSlash(name)), "gitdir: ")
		if err != nil {
			return err
		}
		if relative, err := filepath.Rel(root.Name(), directory); err == nil && filepath.IsLocal(relative) {
			return errors.New("Back up this linked repository's files and history and remove its checkout before trying again.")
		}
	}
	return errors.New("Back up this nested repository's files and external Git history and remove its checkout before trying again.")
}
