// This file reviews and permanently deletes one owner-approved retained copy.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel"
)

// retainedDeletionScope maps the preview to the exact directories and ref
// still present. Its working copy hash is comparable after the move.
type retainedDeletionScope struct {
	folder       string
	copy         *discardedDirectory
	registration *discardedDirectory
	contents     retainedCopyContents
	tip          string
}

// PreviewDiscardedRepairDeletion reads the exact remaining work for an owner
// to review. Reading the preview never moves or deletes anything.
func (c *ControlPlane) PreviewDiscardedRepairDeletion(
	ctx context.Context, p *genhighbay.PreviewDiscardedRepairDeletionPayload,
) (*genhighbay.DiscardedRepairDeletion, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, found, err := c.cards.loadDiscardedRepair(p.ID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, genhighbay.MakeNotFound(errors.New("this discarded repair is no longer available"))
	}
	scope, err := c.reviewDiscardedDeletion(ctx, record, p.RetentionID)
	if err != nil {
		return nil, err
	}
	preview := &genhighbay.DiscardedRepairDeletion{
		Version: scope.version(record), Folder: scope.folder, FolderPresent: scope.copy != nil,
		OriginalFolder: record.Checkout.Directory,
		Branch:         record.Checkout.Branch, BranchPresent: scope.tip != "", Interrupted: record.Deletion != nil,
		Staged: nonNilSlice(scope.contents.staged), Unstaged: nonNilSlice(scope.contents.unstaged),
		Untracked: nonNilSlice(scope.contents.untracked), Ignored: nonNilSlice(scope.contents.ignored),
		Nested: nonNilSlice(scope.contents.nested), Links: nonNilSlice(scope.contents.links),
	}
	if scope.tip != "" {
		preview.BranchTip = &scope.tip
	}
	if scope.registration != nil {
		preview.Registration = &scope.registration.Path
	}
	return preview, nil
}

// DeleteDiscardedRepair removes only work the owner reviewed. A failure keeps
// the record and its last known folder for a new preview and confirmation.
func (c *ControlPlane) DeleteDiscardedRepair(ctx context.Context, p *genhighbay.DeleteDiscardedRepairPayload) error {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	record, found, err := c.cards.loadDiscardedRepair(p.ID)
	if err != nil || !found {
		return err
	}
	scope, err := c.reviewDiscardedDeletion(ctx, record, p.RetentionID)
	if err != nil {
		return err
	}
	if p.Version != scope.version(record) {
		return genhighbay.MakePreviewChanged(errors.New("The repair changed since you reviewed it. Review what remains before confirming again."))
	}
	if err := c.recordDiscardedDeletion(&record, scope); err != nil {
		return err
	}
	return c.finishDiscardedDeletion(ctx, record, scope)
}

// resumeDiscardedMoves updates a moved folder's Git backlink after restart.
// Even a successful repair of this link leaves deletion to a fresh approval.
func (c *ControlPlane) resumeDiscardedMoves() {
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	records, err := c.cards.discardedRepairs()
	if err != nil {
		otel.Handle(err)
		return
	}
	for _, record := range records {
		if record.Deletion == nil || record.Deletion.Removing || record.Copy == nil ||
			record.retainedFolder() != record.Deletion.Folder {
			continue
		}
		root, err := c.openBoundAdoptionRoot(record.boundTarget())
		if err != nil {
			continue
		}
		if err := errors.Join(repairMovedRegistration(record), root.Close()); err != nil {
			otel.Handle(err)
		}
	}
}

// reviewDiscardedDeletion checks ownership and inventories the current scope.
func (c *ControlPlane) reviewDiscardedDeletion(
	ctx context.Context, record discardedRepair, retentionID string,
) (retainedDeletionScope, error) {
	if record.Phase != keptDiscard || record.RetentionID != retentionID {
		return retainedDeletionScope{}, genhighbay.MakeConflict(errors.New("This discarded repair changed. Review the current copy in Work."))
	}
	if filepath.Dir(record.Checkout.Directory) != c.cards.dir {
		return retainedDeletionScope{}, genhighbay.MakeConflict(errors.New("The retained folder is outside of this project's saved work."))
	}
	root, err := c.openBoundAdoptionRoot(record.boundTarget())
	if err != nil {
		return retainedDeletionScope{}, genhighbay.MakeConflict(errors.New("Open this project from its original folder before deleting a retained repair."))
	}
	scope, err := inspectDiscardedDeletion(ctx, record)
	if err = errors.Join(err, root.Close()); err != nil {
		return retainedDeletionScope{}, genhighbay.MakeConflict(fmt.Errorf("Highbay could not review the retained repair. %w", err))
	}
	return scope, nil
}

// boundTarget is the original project folder that owns the private ref.
func (record discardedRepair) boundTarget() adoptionTarget {
	if record.Repair != nil {
		return record.Repair.Target
	}
	return record.CleanupTarget
}

// inspectDiscardedDeletion verifies the tracked folder and registration. A
// missing component is eligible only when its absence was already recorded
// or removal started after the original copy was verified and moved.
func inspectDiscardedDeletion(ctx context.Context, record discardedRepair) (retainedDeletionScope, error) {
	scope := retainedDeletionScope{folder: record.retainedFolder()}
	checkout := record.Checkout
	checkout.Directory = scope.folder
	_, err := os.Lstat(scope.folder)
	present := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return scope, err
	}
	removing := record.Deletion != nil && record.Deletion.Removing
	switch {
	case present && record.Copy == nil:
		return scope, fmt.Errorf("Highbay cannot identify the working copy at %s", scope.folder)
	case present:
		copy := *record.Copy
		copy.Directory.Path = scope.folder
		if err := copy.Directory.verify(); err != nil {
			return scope, fmt.Errorf("the original working copy changed at %s: %w", scope.folder, err)
		}
		scope.copy = &copy.Directory
		missingLink, err := discardedEmptyMetadata(copy.Directory.Path, ".git", removing)
		if err != nil {
			return scope, err
		}
		if !missingLink {
			if err := copy.verify(checkout); err != nil {
				return scope, fmt.Errorf("check the working copy at %s: %w", scope.folder, err)
			}
			scope.contents, err = inspectRetainedCopy(ctx, scope.folder)
			if err != nil {
				return scope, err
			}
		}
	}
	if record.Copy != nil {
		scope.registration, err = retainedDeletionRegistration(record, scope.folder, removing || !present)
		if err != nil {
			return scope, err
		}
	}
	scope.tip, err = checkout.branchTip(ctx)
	if err != nil {
		return scope, err
	}
	if !present && !removing && scope.registration != nil {
		return scope, fmt.Errorf("Restore the original working copy to %s before deleting. Its Git registration can hold staged work", scope.folder)
	}
	if scope.copy == nil && scope.registration == nil && scope.tip != "" {
		inUse, err := branchCheckedOut(ctx, checkout.Repo, checkout.Branch)
		if err != nil {
			return scope, err
		}
		if inUse {
			return scope, fmt.Errorf("Review the working copy that uses branch %s before deleting it", checkout.Branch)
		}
	}
	return scope, err
}

// retainedDeletionRegistration verifies only the saved administrative folder.
// Git may continue to list this branch until the folder is removed.
func retainedDeletionRegistration(
	record discardedRepair, folder string, removing bool,
) (*discardedDirectory, error) {
	admin := record.Copy.Registration
	if err := admin.verify(); removing && errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("the Git registration changed. The folder is at %s: %w", folder, err)
	}
	empty, err := discardedEmptyMetadata(admin.Path, "gitdir", removing)
	if err != nil {
		return nil, err
	}
	if !empty {
		target, err := readDiscardedGitLink(filepath.Join(admin.Path, "gitdir"), "")
		if err != nil || target != filepath.Join(folder, ".git") {
			return nil, fmt.Errorf("the Git registration changed. The folder is at %s", folder)
		}
	}
	return &admin, nil
}

// discardedEmptyMetadata recognizes an empty directory interrupted just before
// removing its root. The marker is removed only after every other entry.
func discardedEmptyMetadata(dir, marker string, removing bool) (bool, error) {
	if !removing {
		return false, nil
	}
	if _, err := os.Lstat(filepath.Join(dir, marker)); !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	if len(entries) != 0 {
		return false, fmt.Errorf("the Git metadata disappeared and files remain at %s", dir)
	}
	return true, nil
}

// recordDiscardedDeletion saves the target and the backlink before moving.
// Each confirmed attempt invalidates any preview made before its write.
func (c *ControlPlane) recordDiscardedDeletion(record *discardedRepair, scope retainedDeletionScope) error {
	if record.Deletion == nil ||
		(record.Deletion.Folder == record.Checkout.Directory && scope.copy != nil) {
		record.Deletion = &discardedRepairDeletion{Folder: scope.folder}
		if scope.copy != nil {
			record.Deletion.Folder = filepath.Join(filepath.Dir(scope.folder), "discarded-delete-"+newOperationID())
		}
		if scope.registration != nil {
			raw, err := readDiscardedGitFile(filepath.Join(scope.registration.Path, "gitdir"))
			if err != nil {
				return err
			}
			record.Deletion.Backlink = raw
		}
	}
	record.Deletion.Approval = newOperationID()
	return c.cards.saveDiscardedRepair(*record)
}

// finishDiscardedDeletion isolates the copy before checking the approved
// contents again. After an interruption, a new preview describes what remains.
func (c *ControlPlane) finishDiscardedDeletion(
	ctx context.Context, record discardedRepair, reviewed retainedDeletionScope,
) error {
	if reviewed.copy != nil && reviewed.folder == record.Checkout.Directory {
		if err := moveRetainedRepair(record, record.Deletion.Folder); err != nil {
			return genhighbay.MakeConflict(err)
		}
		if err := repairMovedRegistration(record); err != nil {
			return genhighbay.MakeConflict(err)
		}
	}
	current, err := inspectDiscardedDeletion(ctx, record)
	if err != nil {
		return genhighbay.MakeConflict(err)
	}
	if (reviewed.copy == nil) != (current.copy == nil) || (reviewed.registration == nil) != (current.registration == nil) ||
		reviewed.tip != current.tip || reviewed.contents.fingerprint != current.contents.fingerprint {
		return genhighbay.MakePreviewChanged(fmt.Errorf("The copy changed after you confirmed. Review what remains at %s", current.folder))
	}
	record.Deletion.Removing = true
	if err := c.cards.saveDiscardedRepair(record); err != nil {
		return err
	}
	if current.copy != nil {
		if current.folder == record.Checkout.Directory {
			return genhighbay.MakeConflict(errors.New("Highbay kept the working copy because it could not verify the move."))
		}
		if err := removeDiscardedDirectory(*current.copy, ".git"); err != nil {
			return genhighbay.MakeConflict(fmt.Errorf("Review the remaining files at %s: %w", current.folder, err))
		}
	}
	if current.registration != nil {
		if current.copy == nil {
			if _, err := os.Lstat(current.folder); !errors.Is(err, fs.ErrNotExist) {
				return genhighbay.MakePreviewChanged(fmt.Errorf("A folder appeared at %s. Highbay kept the Git registration.", current.folder))
			}
		}
		if _, err := retainedDeletionRegistration(record, current.folder, true); err != nil {
			return genhighbay.MakeConflict(err)
		}
		if err := removeDiscardedDirectory(*current.registration, "gitdir"); err != nil {
			return genhighbay.MakeConflict(fmt.Errorf("Highbay could not remove the Git registration for %s: %w", current.folder, err))
		}
	}
	if current.tip != "" {
		root, err := c.openBoundAdoptionRoot(record.boundTarget())
		if err != nil {
			return genhighbay.MakeConflict(errors.New("The project folder changed. Reopen the original project before deleting the branch."))
		}
		defer func() {
			if err := root.Close(); err != nil {
				otel.Handle(err)
			}
		}()
		checkedOut, err := branchCheckedOut(ctx, record.Checkout.Repo, record.Checkout.Branch)
		if err != nil {
			return err
		}
		if checkedOut {
			return genhighbay.MakeConflict(fmt.Errorf("Branch %s is checked out in another folder. Switch branches there before trying again.", record.Checkout.Branch))
		}
		if err := record.Checkout.deleteBranch(ctx, current.tip); err != nil {
			return genhighbay.MakeConflict(fmt.Errorf("Highbay kept branch %s. Review it before confirming again.", record.Checkout.Branch))
		}
	}
	if err := os.Remove(discardedRepairPath(c.cards.dir, record.id())); err != nil {
		return err
	}
	return syncDir(c.cards.dir)
}

// DiscardedRepairsForReset counts the retained copies the owner needs to
// review before Reset. This read never repairs Git or deletes files.
func DiscardedRepairsForReset(cardsDir string) (firstFolder string, count int, err error) {
	records, err := readDiscardedRepairs(cardsDir)
	if err != nil {
		return "", 0, err
	}
	for _, record := range records {
		if record.Phase != reopenedDiscard {
			count++
			if firstFolder == "" {
				firstFolder = record.retainedFolder()
			}
		}
	}
	return firstFolder, count, nil
}

// removeDiscardedDirectory deletes entries through the verified directory
// handle. A replacement at its name can never be recursively removed.
func removeDiscardedDirectory(dir discardedDirectory, marker string) error {
	root, err := os.OpenRoot(dir.Path)
	if err != nil {
		return err
	}
	err = removeDiscardedDirectoryEntries(root, dir, marker)
	if err := errors.Join(err, root.Close()); err != nil {
		return err
	}
	if err := dir.verify(); err != nil {
		return err
	}
	if err := os.Remove(dir.Path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(dir.Path))
}

// removeDiscardedDirectoryEntries keeps the Git link until everything else
// is gone, allowing an interrupted removal to be reviewed again.
func removeDiscardedDirectoryEntries(root *os.Root, dir discardedDirectory, marker string) error {
	captured, err := root.Stat(".")
	if err != nil {
		return err
	}
	if err := dir.verify(); err != nil {
		return err
	}
	live, err := os.Lstat(dir.Path)
	if err != nil || !os.SameFile(captured, live) {
		return errors.New("the directory changed before removing its contents")
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != marker {
			if err := root.RemoveAll(entry.Name()); err != nil {
				return err
			}
		}
	}
	if err := root.Remove(marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// retainedFolder names the moved folder when it exists. Once removal started,
// a missing moved folder never falls back to a replacement at the old path.
func (record discardedRepair) retainedFolder() string {
	if move := record.Deletion; move != nil && record.Copy != nil {
		if _, err := os.Lstat(move.Folder); move.Removing || !errors.Is(err, fs.ErrNotExist) {
			return move.Folder
		}
	}
	return record.Checkout.Directory
}

// version binds a confirmation to the reviewed evidence and previous action.
func (scope retainedDeletionScope) version(record discardedRepair) string {
	digest := sha256.New()
	fmt.Fprintf(digest, "%q\n%q\n%q\n%q\n%t\n", record.RetentionID, scope.folder, scope.tip,
		scope.contents.fingerprint, scope.copy != nil)
	if scope.registration != nil {
		fmt.Fprintf(digest, "%d %d\n", scope.registration.Device, scope.registration.Inode)
	}
	if record.Deletion != nil {
		fmt.Fprintln(digest, record.Deletion.Approval)
	}
	return hex.EncodeToString(digest.Sum(nil))
}
