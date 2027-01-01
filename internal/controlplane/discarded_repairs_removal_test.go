package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/foldertrash"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDiscardedRepairRemovalBindsAction checks that both writes require the
// exact current discard and the confirmed action, even if the folder returns.
func TestDiscardedRepairRemovalBindsAction(t *testing.T) {
	cp, _, repair := discardedRepairFixture(t)
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
	require.NoError(t, err)
	row := onlyDiscardedRepair(t, cp, owner)
	assert.Equal(t, "trash", row.Removal)
	trash := &genhighbay.TrashDiscardedRepairPayload{ID: row.ID, RetentionID: row.RetentionID}
	remove := &genhighbay.RemoveDiscardedRepairFromListPayload{ID: row.ID, RetentionID: row.RetentionID}
	assertServiceError(t, cp.RemoveDiscardedRepairFromList(owner, remove), "conflict")
	trash.RetentionID = newOperationID()
	assertServiceError(t, cp.TrashDiscardedRepair(owner, trash), "conflict")
	trash.RetentionID = row.RetentionID
	where := row.Folder + "-original"
	require.NoError(t, os.Rename(row.Folder, where))
	assert.Equal(t, "remove_missing", onlyDiscardedRepair(t, cp, owner).Removal)
	assertServiceError(t, cp.TrashDiscardedRepair(owner, trash), "conflict")
	require.NoError(t, os.Rename(where, row.Folder))
	assertServiceError(t, cp.RemoveDiscardedRepairFromList(owner, remove), "conflict")
	require.FileExists(t, filepath.Join(row.Folder, "notes.txt"))

	where = replaceDiscardedRepairFolder(t, row.Folder)
	assert.Equal(t, "remove_present", onlyDiscardedRepair(t, cp, owner).Removal)
	require.NoError(t, cp.RemoveDiscardedRepairFromList(owner, remove))
	assertServiceError(t, cp.RemoveDiscardedRepairFromList(owner, remove), "not_found")
	assert.FileExists(t, filepath.Join(where, "notes.txt"))
	assert.FileExists(t, filepath.Join(row.Folder, ".git"))
	assert.Equal(t, string(repair.Target.Commit), adoptionTestGit(t, repair.Repo, "rev-parse", row.Branch))
}

// TestDiscardedRepairTrashOnlyClearsConfirmedMove exercises host failure,
// uncertain completion, and success without ever touching the user's Trash.
func TestDiscardedRepairTrashOnlyClearsConfirmedMove(t *testing.T) {
	for _, mode := range []string{"refused", "unknown", "save failed", "success"} {
		t.Run(mode, func(t *testing.T) {
			cp, opts, repair := discardedRepairFixture(t)
			owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
			_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
			require.NoError(t, err)
			row := onlyDiscardedRepair(t, cp, owner)
			record, found, err := cp.cards.loadDiscardedRepair(row.ID)
			require.NoError(t, err)
			require.True(t, found)
			require.NotNil(t, record.Copy)
			entry := cp.cards.discardedRepairPath(row.ID)
			moved := filepath.Join(realTempDir(t), "trashed")
			moves := 0
			cp.moveRepairFolderToTrash = func(_ context.Context, folder foldertrash.Folder, verify func() error) error {
				assert.Equal(t, foldertrash.Folder{Path: row.Folder, Device: record.Copy.Directory.Device, Inode: record.Copy.Directory.Inode}, folder)
				if err := verify(); err != nil {
					return err
				}
				if mode == "refused" {
					return errors.New("Trash is unavailable on this volume")
				}
				moves++
				if err := os.Rename(folder.Path, moved); err != nil {
					return err
				}
				switch mode {
				case "unknown":
					return errors.New("the response from the host was interrupted")
				case "save failed":
					return os.Rename(entry, entry+".saved-test")
				default:
					return nil
				}
			}
			request := &genhighbay.TrashDiscardedRepairPayload{ID: row.ID, RetentionID: row.RetentionID}
			err = cp.TrashDiscardedRepair(owner, request)
			switch mode {
			case "refused":
				assertServiceError(t, err, "unavailable")
				assert.ErrorContains(t, err, "Highbay couldn’t move this folder to Trash (Trash is unavailable on this volume). Nothing was changed.")
				assert.FileExists(t, filepath.Join(row.Folder, "notes.txt"))
				assert.Equal(t, "trash", onlyDiscardedRepair(t, cp, owner).Removal)
				assert.Zero(t, moves)
				return
			case "unknown":
				assert.ErrorContains(t, err, "could not confirm")
			case "save failed":
				assertServiceError(t, err, "trash_entry_not_removed")
				require.NoError(t, os.Rename(entry+".saved-test", entry))
			case "success":
				require.NoError(t, err)
				assertServiceError(t, cp.TrashDiscardedRepair(owner, request), "not_found")
			}
			assert.Equal(t, 1, moves)
			assert.FileExists(t, filepath.Join(moved, "notes.txt"))
			assert.DirExists(t, record.Copy.Registration.Path)
			assert.Equal(t, string(repair.Target.Commit), adoptionTestGit(t, repair.Repo, "rev-parse", row.Branch))
			require.NoError(t, cp.Close())
			cp = newControlPlane(t, opts)
			if mode == "success" {
				view, err := cp.GetWorkspace(owner)
				require.NoError(t, err)
				assert.Empty(t, view.DiscardedRepairs)
			} else {
				assert.Equal(t, "remove_missing", onlyDiscardedRepair(t, cp, owner).Removal)
			}
		})
	}
}

// TestDiscardedRepairRemovalWaitsForFinalSave exercises the window between
// the kept row and the active slot save, at both discard owners.
func TestDiscardedRepairRemovalWaitsForFinalSave(t *testing.T) {
	for _, kind := range []string{"repair", "cleanup"} {
		t.Run(kind, func(t *testing.T) {
			cp, opts, repair := discardedRepairFixture(t)
			owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
			if kind == "repair" {
				pending, _, err := cp.admitRepairDiscard(repair.ID, nil)
				require.NoError(t, err)
				staging := filepath.Join(cp.cards.dir, testRepairFile+".tmp")
				require.NoError(t, os.Mkdir(staging, 0o700))
				_, err = cp.finishRepairDiscard(owner, pending)
				require.ErrorAs(t, err, new(*storageError))
				require.NoError(t, os.Remove(staging))
			} else {
				interruptCleanupDiscardSave(t, cp, owner, repair)
			}
			row := onlyDiscardedRepair(t, cp, owner)
			assert.Equal(t, "unavailable", row.Removal)
			require.NotNil(t, row.RemovalBlocker)
			assert.Contains(t, *row.RemovalBlocker, "restart Highbay to finish it")
			remove := &genhighbay.RemoveDiscardedRepairFromListPayload{ID: row.ID, RetentionID: row.RetentionID}
			trash := &genhighbay.TrashDiscardedRepairPayload{ID: row.ID, RetentionID: row.RetentionID}
			assertServiceError(t, cp.TrashDiscardedRepair(owner, trash), "conflict")
			assertServiceError(t, cp.RemoveDiscardedRepairFromList(owner, remove), "conflict")
			// An unverifiable folder also stays in Work until the same active
			// attempt finishes releasing its slot.
			require.NoError(t, os.Rename(filepath.Join(row.Folder, ".git"), filepath.Join(row.Folder, "saved-link")))
			assert.Equal(t, "unavailable", onlyDiscardedRepair(t, cp, owner).Removal)
			assertServiceError(t, cp.RemoveDiscardedRepairFromList(owner, remove), "conflict")

			require.NoError(t, cp.Close())
			cp = newControlPlane(t, opts)
			cp.work.wait(checkWork)
			assert.Equal(t, "remove_present", onlyDiscardedRepair(t, cp, owner).Removal)
			require.NoError(t, cp.RemoveDiscardedRepairFromList(owner, remove))
			require.NoError(t, cp.Close())
			cp = newControlPlane(t, opts)
			cp.work.wait(checkWork)
			view, err := cp.GetWorkspace(owner)
			require.NoError(t, err)
			assert.Empty(t, view.DiscardedRepairs)
			assert.DirExists(t, row.Folder)
		})
	}
}

// TestDiscardedRepairTrashRefusesOutsideWorktree keeps a nested repository
// and names the outside checkout whose registration would be moved.
func TestDiscardedRepairTrashRefusesOutsideWorktree(t *testing.T) {
	cp, _, repair := discardedRepairFixture(t)
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
	require.NoError(t, err)
	row := onlyDiscardedRepair(t, cp, owner)
	nested := filepath.Join(row.Folder, "nested")
	require.NoError(t, os.Mkdir(nested, 0o700))
	adoptionTestGit(t, nested, "init", "--initial-branch=main")
	adoptionTestGit(t, nested, "commit", "--allow-empty", "-m", "nested repository")
	outside := filepath.Join(realTempDir(t), "outside")
	adoptionTestGit(t, nested, "worktree", "add", "-b", "outside", outside)
	cp.moveRepairFolderToTrash = func(_ context.Context, _ foldertrash.Folder, verify func() error) error { return verify() }
	err = cp.TrashDiscardedRepair(owner, &genhighbay.TrashDiscardedRepairPayload{ID: row.ID, RetentionID: row.RetentionID})
	assertServiceError(t, err, "unavailable")
	assert.ErrorContains(t, err, outside)
	assert.DirExists(t, nested)
	assert.DirExists(t, outside)
	assert.Equal(t, "trash", onlyDiscardedRepair(t, cp, owner).Removal)
}

// TestNestedGitDirectoryCannotProveMainCheckout checks a real separate Git
// directory whose outside checkout Git omits from its worktree list.
func TestNestedGitDirectoryCannotProveMainCheckout(t *testing.T) {
	folder := realTempDir(t)
	outside := realTempDir(t)
	gitDir := filepath.Join(folder, "relocated.git")
	adoptionTestGit(t, outside, "init", "--separate-git-dir", gitDir)
	err := checkNestedWorktrees(t.Context(), folder)
	assert.ErrorContains(t, err, "could not verify")
	assert.ErrorContains(t, err, gitDir)
	assert.FileExists(t, filepath.Join(outside, ".git"))
}

// onlyDiscardedRepair reads the visible Work row through the owner endpoint.
func onlyDiscardedRepair(t *testing.T, cp *ControlPlane, owner context.Context) *genhighbay.DiscardedRepair {
	t.Helper()
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, view.DiscardedRepairs, 1)
	return view.DiscardedRepairs[0]
}

// interruptCleanupDiscardSave blocks the actual final migration save after
// admitting the discard, then exposes the original active record to recovery.
func interruptCleanupDiscardSave(t *testing.T, cp *ControlPlane, owner context.Context, repair testRepairRecord) {
	t.Helper()
	repair.State = "discarded"
	require.NoError(t, cp.cards.saveTestRepair(repair))
	cleanup := &legacyCleanupRecord{ID: genhighbay.LegacyCleanupID(newOperationID()), Base: repair.Target.Commit, State: "setup_failed"}
	migration := &standaloneMigration{
		ChangeID: "cleanup-removal", Owner: cp.team.Owner,
		Migration: repositoryMigration{Repo: repair.Repo, Ref: repair.TargetRef, Target: repair.Target, Notice: "sent", Cleanup: cleanup},
	}
	require.NoError(t, cleanup.checkout(cp.cards.dir, migration.Migration).create(owner, string(cleanup.Base)))
	require.NoError(t, cp.cards.saveStandaloneMigration(*migration, true))
	cp.mu.Lock()
	start, _, err := cp.admitLegacyCleanupDiscard(cleanup.ID, nil)
	cp.mu.Unlock()
	require.NoError(t, err)
	path := filepath.Join(cp.cards.dir, migrationAuthorizationsDirectory, briefDirectoryName(migration.ChangeID)+".json")
	require.NoError(t, os.Rename(path, path+".saved-test"))
	require.NoError(t, os.Mkdir(path, 0o700))
	err = cp.finishLegacyCleanupDiscard(owner, &start)
	require.ErrorContains(t, err, "replace")
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Rename(path+".saved-test", path))
}
