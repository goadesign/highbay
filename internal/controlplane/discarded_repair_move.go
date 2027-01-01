// This file moves one retained working copy and repairs only its Git link.
package controlplane

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/goadesign/highbay/internal/renameat"
	"golang.org/x/sys/unix"
)

// moveRetainedRepair reserves the new path without replacing anything. The
// caller has durably recorded both paths before attempting this move.
func moveRetainedRepair(record discardedRepair, destination string) error {
	if filepath.Dir(destination) != filepath.Dir(record.Checkout.Directory) {
		return errors.New("a retained repair can only move beside its original folder")
	}
	if err := record.Copy.verify(record.Checkout); err != nil {
		return err
	}
	if err := renameat.NoReplace(unix.AT_FDCWD, record.Checkout.Directory, unix.AT_FDCWD, destination); err != nil {
		return fmt.Errorf("move the retained folder: %w", err)
	}
	return syncDir(filepath.Dir(destination))
}

// repairMovedRegistration validates the moved folder, its Git link, and the
// exact administrative directory. It only updates a backlink still pointing
// to the original path. It never scans or modifies unrelated registrations.
func repairMovedRegistration(record discardedRepair) error {
	destination := record.Deletion.Folder
	copy := *record.Copy
	copy.Directory.Path = destination
	checkout := record.Checkout
	checkout.Directory = destination
	if err := copy.Directory.verify(); err != nil {
		return fmt.Errorf("the moved original folder is unavailable at %s: %w", destination, err)
	}
	if err := copy.verifyRegistration(checkout.Branch); err != nil {
		return fmt.Errorf("the Git registration changed. The folder is at %s: %w", destination, err)
	}
	link, err := readDiscardedGitLink(filepath.Join(destination, ".git"), "gitdir: ")
	if err != nil || link != copy.Registration.Path {
		return fmt.Errorf("the moved folder no longer points to its original Git registration. The folder is at %s", destination)
	}

	backlink := filepath.Join(copy.Registration.Path, "gitdir")
	raw, err := readDiscardedGitFile(backlink)
	if err != nil {
		return fmt.Errorf("read the Git registration for the folder at %s: %w", destination, err)
	}
	recorded := strings.TrimRight(raw, "\r\n")
	relative := !filepath.IsAbs(recorded)
	if relative != !filepath.IsAbs(strings.TrimRight(record.Deletion.Backlink, "\r\n")) {
		return fmt.Errorf("the Git registration changed. The folder is at %s", destination)
	}
	resolved := recorded
	if relative {
		resolved = filepath.Join(copy.Registration.Path, resolved)
	}
	oldLink := filepath.Join(record.Checkout.Directory, ".git")
	newLink := filepath.Join(destination, ".git")
	switch resolved {
	case newLink:
		return copy.verify(checkout)
	case oldLink:
		if raw != record.Deletion.Backlink {
			return fmt.Errorf("the Git registration changed. The folder is at %s", destination)
		}
	default:
		return fmt.Errorf("the Git registration changed. The folder is at %s", destination)
	}

	updated := newLink
	if relative {
		updated, err = filepath.Rel(copy.Registration.Path, newLink)
		if err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(copy.Registration.Path)
	if err != nil {
		return err
	}
	err = publishMovedBacklink(root, copy.Registration, raw, updated+"\n")
	if err := errors.Join(err, root.Close()); err != nil {
		return fmt.Errorf("update the Git registration for the folder at %s: %w", destination, err)
	}
	written, err := readDiscardedGitFile(backlink)
	if err != nil || written != updated+"\n" {
		return fmt.Errorf("the Git registration changed. The folder is at %s", destination)
	}
	return copy.verify(checkout)
}

// publishMovedBacklink writes a complete replacement through the registered
// directory, after checking the existing bytes still name the same folder.
func publishMovedBacklink(
	root *os.Root, registration discardedDirectory, from, to string,
) error {
	staging := "highbay-gitdir-" + newOperationID()
	file, err := root.OpenFile(staging, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	removeStage := func() error {
		err := root.Remove(staging)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := writeBriefData(file, []byte(to)); err != nil {
		return errors.Join(err, removeStage())
	}
	if err := registration.verify(); err != nil {
		return errors.Join(err, removeStage())
	}
	current, err := readDiscardedGitFile(filepath.Join(registration.Path, "gitdir"))
	if err != nil || current != from {
		return errors.Join(errors.New("the Git registration changed during the move"), err, removeStage())
	}
	if err := root.Rename(staging, "gitdir"); err != nil {
		return errors.Join(err, removeStage())
	}
	return syncDir(registration.Path)
}
