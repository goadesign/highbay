// Build setup restores a missing unheld working copy only after proving
// that its surviving index matches the commit already checked out there.
package testwriter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/renameat"
)

// registeredHead records both the branch and the commit of a copy. A
// detached HEAD has a commit and an empty branch.
type registeredHead struct {
	branch string
	commit string
}

// setupRecreationStage is a private folder inside the surviving Git
// registration. A later setup can finish it if every entry still matches.
const setupRecreationStage = "highbay-setup-recreation"

// restoreRegisteredCopy recreates a clean missing copy under its existing
// Git registration. It leaves any staged edits, unresolved Git operation,
// or competing folder for the owner, and never changes a ref or the index.
func restoreRegisteredCopy(ctx context.Context, project string, wc WorkingCopy, role Role) error {
	registration, err := folderIdentity(wc.gitDir)
	if err != nil {
		return fmt.Errorf("identify the working copy's registration: %w", err)
	}
	c := missingCopy{dir: wc.dir, project: project}
	head, err := c.inspectCleanRegistration(ctx, role, registration)
	if err != nil {
		return err
	}

	stage := filepath.Join(c.registration, setupRecreationStage)
	if err := os.Mkdir(stage, 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
		return privateFolderError("create", err)
	}
	folder, err := folderIdentity(stage)
	if errors.Is(err, ErrFolderInUse) {
		return setupCopyRefusal(role, "Highbay's private checkout path is occupied")
	}
	if err != nil {
		return privateFolderError("identify", err)
	}
	if err := c.completeStage(ctx, stage); errors.Is(err, ErrCopyRecreationChanged) {
		return setupCopyRefusal(role, "files left by the earlier checkout differ from the Git index")
	} else if err != nil {
		return err
	}

	// Writing files may take time. Verify the same registration, branch,
	// commit, index and private folder again before installing anything.
	again := missingCopy{dir: c.dir, project: c.project}
	currentHead, err := again.inspectCleanRegistration(ctx, role, registration)
	if err != nil {
		return err
	}
	if currentHead != head || c.registration != again.registration || !bytes.Equal(c.index, again.index) {
		return setupCopyRefusal(role, "the Git registration, HEAD or index changed during checkout")
	}
	if same, err := sameFolder(stage, folder); err != nil {
		return privateFolderError("inspect", err)
	} else if !same {
		return setupCopyRefusal(role, "the private checkout folder changed during setup")
	}
	err = c.publishStage(stage)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrExist):
		return roleError{
			sentinel: ErrFolderInUse,
			msg: fmt.Sprintf("A folder appeared at %s in the project during setup. Check that folder, then retry build setup.",
				role.Folder),
		}
	case errors.Is(err, renameat.ErrUnsupported) || errors.Is(err, unix.EXDEV):
		return setupCopyRefusal(role, "the filesystem cannot publish the checkout without replacing another folder")
	default:
		return err
	}
	state, err := again.findRegistration(ctx, role, registration)
	if err != nil {
		return err
	}
	if state != MissingCopyRecreatable || again.registration != c.registration {
		return setupCopyRefusal(role, "the Git registration changed while the checkout was being installed")
	}
	if same, err := sameFolder(c.dir, folder); err != nil {
		return fmt.Errorf("inspect the installed working copy: %w", err)
	} else if !same {
		return setupCopyRefusal(role, "the working copy changed while the checkout was being installed")
	}
	return nil
}

// inspectCleanRegistration identifies the exact registration, then verifies
// that its index matches HEAD and that no Git operation owns the copy.
func (c *missingCopy) inspectCleanRegistration(
	ctx context.Context, role Role, registration WorkingCopyFolder,
) (registeredHead, error) {
	state, err := c.findRegistration(ctx, role, registration)
	if err != nil {
		return registeredHead{}, err
	}
	if state != MissingCopyRecreatable {
		return registeredHead{}, setupCopyRefusal(role, "the Git registration changed during setup")
	}
	state, err = c.inspectRegistrationLocation()
	if err != nil {
		return registeredHead{}, err
	}
	switch state {
	case MissingCopyRegistrationLocked:
		return registeredHead{}, setupCopyRefusal(role, "Git has locked the registration")
	case MissingCopyIndexLocked:
		return registeredHead{}, setupCopyRefusal(role, "a Git index lock is present")
	case MissingCopyUnsupportedLocation:
		return registeredHead{}, setupCopyRefusal(role, "the Git registration and working copy are on different filesystems")
	}
	wc := WorkingCopy{dir: c.dir, gitDir: c.registration}
	op, err := wc.readOperation()
	if err != nil {
		return registeredHead{}, err
	}
	if op != "none" {
		return registeredHead{}, setupCopyRefusal(role, "a Git operation is in progress")
	}
	_, err = os.Lstat(filepath.Join(c.registration, "BISECT_START"))
	if err == nil {
		return registeredHead{}, setupCopyRefusal(role, "a Git bisect is in progress")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return registeredHead{}, fmt.Errorf("check whether a Git bisect is in progress: %w", err)
	}
	branch, err := c.query(ctx, "symbolic-ref", "--quiet", "--no-recurse", "HEAD")
	if err != nil && exitCode(err) != 1 {
		return registeredHead{}, err
	}
	commit, err := c.query(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", "HEAD^{commit}")
	if exitCode(err) == 1 {
		return registeredHead{}, setupCopyRefusal(role, "Git cannot identify the checked-out commit")
	}
	if err != nil {
		return registeredHead{}, err
	}
	state, err = c.inspectIndex(ctx)
	if err != nil {
		return registeredHead{}, err
	}
	if state != MissingCopyRecreatable {
		return registeredHead{}, setupCopyRefusal(role, "Git's index could not be verified")
	}
	_, err = c.query(ctx, "diff-index", "--cached", "--quiet", "--no-ext-diff", "--ignore-submodules=none", commit, "--")
	if exitCode(err) == 1 {
		return registeredHead{}, setupCopyRefusal(role, "the Git index holds staged changes")
	}
	if err != nil {
		return registeredHead{}, err
	}
	return registeredHead{branch: branch, commit: commit}, nil
}

// setupCopyRefusal gives the owner the role's folder and the recovery step
// for a folder that was moved or deleted.
func setupCopyRefusal(role Role, reason string) error {
	return roleError{
		sentinel: ErrFolderInUse,
		msg: fmt.Sprintf("Highbay could not restore %s in the project because %s. "+
			"If you moved the folder, return it and finish any Git operation there. "+
			"If you deleted it, preserve any staged changes in Git before repairing the checkout. "+
			"Then retry build setup.",
			role.Folder, reason),
	}
}
