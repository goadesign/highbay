// This file owns removal of the exact discarded repair the project owner saw.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/foldertrash"
	"go.opentelemetry.io/otel/codes"
	goa "goa.design/goa/v3/pkg"
)

// discardedRepairRemoval gives Work the single action the owner can confirm.
type discardedRepairRemoval struct {
	action  string
	blocker *string
}

// TrashDiscardedRepair asks the host to move the verified folder. It removes
// the saved row only once the host confirms the move.
func (c *ControlPlane) TrashDiscardedRepair(
	ctx context.Context, p *genhighbay.TrashDiscardedRepairPayload,
) error {
	return c.removeDiscardedRepair(ctx, p.ID, p.RetentionID, true)
}

// RemoveDiscardedRepairFromList removes only the confirmed saved row when the
// original working copy is missing or cannot be verified.
func (c *ControlPlane) RemoveDiscardedRepairFromList(
	ctx context.Context, p *genhighbay.RemoveDiscardedRepairFromListPayload,
) error {
	return c.removeDiscardedRepair(ctx, p.ID, p.RetentionID, false)
}

// removeDiscardedRepair binds the action and discard ID under the same locks
// as Reopen. Finishing an accepted move does not depend on the browser staying
// connected. The host never runs for a list removal.
func (c *ControlPlane) removeDiscardedRepair(
	ctx context.Context, id, retentionID string, trash bool,
) (err error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	operation := "highbay.controlplane.remove_discarded_repair_from_list"
	if trash {
		operation = "highbay.controlplane.trash_discarded_repair"
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, operation)
	defer span.End()
	defer func() {
		if err != nil && !expectedRequestRefusal(err) {
			span.RecordError(err)
			span.SetStatus(codes.Error, "remove discarded repair")
		}
	}()
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	record, found, err := c.cards.loadDiscardedRepair(id)
	if err != nil {
		return err
	}
	if !found {
		return genhighbay.MakeNotFound(errors.New("This entry is no longer in Discarded repairs."))
	}
	if record.RetentionID != retentionID {
		return genhighbay.MakeConflict(errors.New("This repair was discarded again. Check Discarded repairs before choosing what to remove."))
	}
	removal, err := c.discardedRepairRemoval(record, record.Copy.verify(record.Checkout) == nil)
	if err != nil {
		return err
	}
	if removal.blocker != nil {
		return genhighbay.MakeConflict(errors.New(*removal.blocker))
	}
	if trash != (removal.action == "trash") {
		return genhighbay.MakeConflict(errors.New("The checkout changed. Check Discarded repairs and confirm the action now shown for this entry."))
	}
	if trash {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), mergeWriteTimeout)
		defer cancel()
		folder := record.Checkout.Directory
		if c.moveRepairFolderToTrash == nil {
			return discardedTrashRefusal(errors.New("the server user's Trash is unavailable"))
		}
		original := record.Copy.Directory
		saved := foldertrash.Folder{Path: original.Path, Device: original.Device, Inode: original.Inode}
		err := c.moveRepairFolderToTrash(work, saved, func() error {
			if err := checkNestedWorktrees(work, folder); err != nil {
				return err
			}
			if err := work.Err(); err != nil {
				return err
			}
			return record.Copy.verify(record.Checkout)
		})
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "move discarded repair to Trash")
			if record.Copy.Directory.verify() != nil {
				return fmt.Errorf("could not confirm whether %q moved to Trash: %w", folder, err)
			}
			return discardedTrashRefusal(err)
		}
	}
	if err := c.cards.removeDiscardedRepair(record); err != nil {
		if !trash {
			return err
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "save removal after moving to Trash")
		return genhighbay.MakeTrashEntryNotRemoved(fmt.Errorf(
			"Moved folder to Trash. Branch %s stays in your repository. Highbay couldn’t save the removal of its entry from Work. Check Discarded repairs.",
			record.Checkout.Branch,
		))
	}
	return nil
}

// discardedRepairRemoval is the read and write decision. The kept row can
// reach storage before the active record releases its slot. Removing it in
// that window lets recovery recreate the same row. Callers hold both locks.
func (c *ControlPlane) discardedRepairRemoval(
	record discardedRepair, verified bool,
) (discardedRepairRemoval, error) {
	const finishDiscard = "Highbay is still finishing this discard. If it stays here, restart Highbay to finish it, then check Discarded repairs."
	if record.Phase != keptDiscard {
		return discardedRepairRemovalBlocked("Wait for this repair to finish reopening, then check Discarded repairs."), nil
	}
	if record.Repair != nil {
		active, found, err := c.cards.loadTestRepair()
		if err != nil {
			return discardedRepairRemoval{}, err
		}
		if found && active.ID == record.Repair.ID && active.State != "discarded" && active.State != "merged" {
			return discardedRepairRemovalBlocked(finishDiscard), nil
		}
	} else {
		start, err := c.loadMigrationAuthorization(record.MigrationID)
		if err != nil {
			var refusal *goa.ServiceError
			if !errors.As(err, &refusal) || refusal.Name != "not_found" {
				return discardedRepairRemoval{}, err
			}
		} else if cleanup := start.binding.Cleanup; cleanup != nil && cleanup.ID == record.Cleanup.ID &&
			cleanup.State != "discarded" && !cleanup.settled() {
			return discardedRepairRemovalBlocked(finishDiscard), nil
		}
	}
	if verified {
		return discardedRepairRemoval{action: "trash"}, nil
	}
	if _, err := os.Lstat(record.Checkout.Directory); errors.Is(err, fs.ErrNotExist) {
		return discardedRepairRemoval{action: "remove_missing"}, nil
	}
	return discardedRepairRemoval{action: "remove_present"}, nil
}

// discardedRepairRemovalBlocked exposes why the person has to wait.
func discardedRepairRemovalBlocked(reason string) discardedRepairRemoval {
	return discardedRepairRemoval{action: "unavailable", blocker: &reason}
}

// discardedTrashRefusal tells the owner how to finish with the folder shown in Work.
func discardedTrashRefusal(err error) error {
	return genhighbay.MakeUnavailable(fmt.Errorf(
		"Highbay couldn’t move this folder to Trash (%v). Nothing was changed. Remove the folder yourself, then remove this entry from the list.",
		err,
	))
}

// checkNestedWorktrees refuses to move Git administration directories that
// are still used by working trees outside the folder. The host has already
// checked for mounted paths before calling this read-only walk.
func checkNestedWorktrees(ctx context.Context, folder string) error {
	return filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		// Both standard .git directories and bare or relocated Git directories
		// have HEAD and objects. A .git link to an outside directory is a file
		// and does not move the Git administration it points to.
		for _, name := range []string{"HEAD", "objects"} {
			if _, err := os.Lstat(filepath.Join(path, name)); err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
		}
		worktrees, err := listWorktrees(ctx, path, "--git-dir", path)
		if err != nil {
			return fmt.Errorf("could not verify nested Git repository at %s: %w", path, err)
		}
		for _, worktree := range worktrees {
			inside, err := abspath.Within(folder, worktree.path)
			if err != nil {
				return fmt.Errorf("check the nested Git working copy at %s: %w", worktree.path, err)
			}
			if !inside {
				return fmt.Errorf("the Git repository at %s has a working copy outside this folder at %s", path, worktree.path)
			}
		}
		// A main checkout with a .git link to a separate Git directory is not
		// registered in that directory. Git can report the Git directory or its
		// parent as the main checkout even when the checkout is outside folder.
		if len(worktrees) == 0 || !worktrees[0].bare {
			return fmt.Errorf("could not verify that the Git directory at %s has no working copy outside this folder", path)
		}
		return nil
	})
}
