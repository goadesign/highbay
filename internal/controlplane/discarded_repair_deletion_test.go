// These tests check the owner-approved deletion of disposable linked copies.
package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDiscardedRepairDeletionRequiresUnchangedPreview checks that Git status
// and retained files are shown, and an ignored edit invalidates consent.
func TestDiscardedRepairDeletionRequiresUnchangedPreview(t *testing.T) {
	cp, _, repair := discardedRepairFixture(t, false)
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	checkout := repair.checkout(cp.cards.dir)
	outside := filepath.Join(realTempDir(t), "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte("leave me"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(checkout.Directory, "outside-link")))
	writeWorkspaceFiles(t, checkout.Directory, map[string]string{
		"repair.go": "package repair\nconst staged = true\n", ".gitignore": "local.log\n", "local.log": "ignored work",
		"nested/main.go": "package nested\n",
	})
	adoptionTestGit(t, checkout.Directory, "add", "--", "repair.go", ".gitignore", "outside-link")
	writeWorkspaceFiles(t, checkout.Directory, map[string]string{"repair.go": "package repair\nconst unstaged = true\n"})
	nested := filepath.Join(checkout.Directory, "nested")
	adoptionTestGit(t, nested, "init", "--initial-branch=main")
	adoptionTestGit(t, nested, "add", "--", "main.go")
	adoptionTestGit(t, nested, "commit", "-m", "Nested work")
	_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
	require.NoError(t, err)
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, view.DiscardedRepairs, 1)
	kept := view.DiscardedRepairs[0]
	inspect := &genhighbay.PreviewDiscardedRepairDeletionPayload{ID: kept.ID, RetentionID: kept.RetentionID}

	hold, count, err := DiscardedRepairsForReset(cp.cards.dir)
	require.NoError(t, err)
	assert.Equal(t, kept.Folder, hold)
	assert.Equal(t, 1, count)
	preview, err := cp.PreviewDiscardedRepairDeletion(owner, inspect)
	require.NoError(t, err)
	assert.True(t, preview.FolderPresent)
	assert.True(t, preview.BranchPresent)
	assert.ElementsMatch(t, []string{".gitignore", "repair.go", "outside-link"}, preview.Staged)
	assert.Equal(t, []string{"repair.go"}, preview.Unstaged)
	assert.Equal(t, []string{"local.log"}, preview.Ignored)
	assert.Contains(t, preview.Untracked, "notes.txt")
	assert.Equal(t, []string{"nested"}, preview.Nested)
	assert.Equal(t, []*genhighbay.DiscardedRepairLink{{Path: "outside-link", Target: outside}}, preview.Links)
	request := &genhighbay.DeleteDiscardedRepairPayload{ID: kept.ID, RetentionID: kept.RetentionID, Version: preview.Version}
	require.NoError(t, os.WriteFile(filepath.Join(kept.Folder, "local.log"), []byte("new data"), 0o600))
	assertServiceError(t, cp.DeleteDiscardedRepair(owner, request), "preview_changed")
	assert.DirExists(t, kept.Folder)
	assert.FileExists(t, outside)

	fresh, err := cp.PreviewDiscardedRepairDeletion(owner, inspect)
	require.NoError(t, err)
	require.NotEqual(t, preview.Version, fresh.Version)
	request.Version = fresh.Version
	require.NoError(t, cp.DeleteDiscardedRepair(owner, request))
	require.NoError(t, cp.DeleteDiscardedRepair(owner, request))
	assert.NoDirExists(t, kept.Folder)
	assert.FileExists(t, outside)
	assert.Empty(t, adoptionTestGit(t, repair.Repo, "branch", "--list", checkout.Branch))
	assert.Equal(t, string(repair.Target.Commit), adoptionTestGit(t, repair.Repo, "rev-parse", "HEAD"))
	hold, count, err = DiscardedRepairsForReset(cp.cards.dir)
	require.NoError(t, err)
	assert.Empty(t, hold)
	assert.Zero(t, count)
}

// TestDiscardedRepairDeletionRecoversRelativeMove interrupts after the folder
// moves. Startup fixes only that Git registration, and waits for fresh consent.
func TestDiscardedRepairDeletionRecoversRelativeMove(t *testing.T) {
	for _, changedRegistration := range []bool{false, true} {
		name := "original backlink"
		if changedRegistration {
			name = "someone changed the registration"
		}
		t.Run(name, func(t *testing.T) {
			cp, options, repair := discardedRepairFixture(t, true)
			owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
			_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
			require.NoError(t, err)
			record, found, err := cp.cards.loadDiscardedRepair(string(repair.ID))
			require.NoError(t, err)
			require.True(t, found)
			require.NotNil(t, record.Copy)
			backlink := filepath.Join(record.Copy.Registration.Path, "gitdir")
			before, err := readDiscardedGitFile(backlink)
			require.NoError(t, err)
			if filepath.IsAbs(strings.TrimSpace(before)) {
				t.Skip("the installed Git does not create relative worktree links when configured")
			}
			forward, err := readDiscardedGitFile(filepath.Join(record.Checkout.Directory, ".git"))
			require.NoError(t, err)
			require.False(t, filepath.IsAbs(strings.TrimSpace(strings.TrimPrefix(forward, "gitdir: "))))

			scope, err := inspectDiscardedDeletion(owner, record)
			require.NoError(t, err)
			stale := &genhighbay.DeleteDiscardedRepairPayload{ID: record.id(), RetentionID: record.RetentionID, Version: scope.version(record)}
			require.NoError(t, cp.recordDiscardedDeletion(&record, scope))
			moved := record.Deletion.Folder
			require.NoError(t, moveRetainedRepair(record, moved))
			replacement := filepath.Join(record.Checkout.Directory, "replacement.txt")
			writeWorkspaceFiles(t, record.Checkout.Directory, map[string]string{"replacement.txt": "leave me"})
			if changedRegistration {
				require.NoError(t, os.WriteFile(backlink, []byte("unexpected/.git\n"), 0o600))
			}
			// Another process can remove and recreate the same ref at the
			// same commit while Highbay is not running.
			adoptionTestGit(t, record.Checkout.Repo, "update-ref", "-d", "refs/heads/"+record.Checkout.Branch)
			adoptionTestGit(t, record.Checkout.Repo, "update-ref", "refs/heads/"+record.Checkout.Branch, scope.tip)
			require.NoError(t, cp.Close())
			cp = newControlPlane(t, options)
			view, err := cp.GetWorkspace(owner)
			require.NoError(t, err)
			require.Len(t, view.DiscardedRepairs, 1)
			assert.Equal(t, moved, view.DiscardedRepairs[0].Folder)
			assert.True(t, view.DiscardedRepairs[0].DeletionInterrupted)
			assert.FileExists(t, replacement)
			assert.FileExists(t, filepath.Join(moved, "notes.txt"))
			want := "preview_changed"
			if changedRegistration {
				want = "conflict"
			}
			assertServiceError(t, cp.DeleteDiscardedRepair(owner, stale), want)
			assert.Equal(t, scope.tip, adoptionTestGit(t, repair.Repo, "rev-parse", "refs/heads/"+record.Checkout.Branch))
			read := &genhighbay.PreviewDiscardedRepairDeletionPayload{ID: record.id(), RetentionID: record.RetentionID}
			fresh, err := cp.PreviewDiscardedRepairDeletion(owner, read)
			if changedRegistration {
				assertServiceError(t, err, "conflict")
				assert.ErrorContains(t, err, moved)
				unchanged, readErr := readDiscardedGitFile(backlink)
				require.NoError(t, readErr)
				assert.Equal(t, "unexpected/.git\n", unchanged)
				return
			}
			require.NoError(t, err)
			require.True(t, fresh.Interrupted)
			actualLink, err := readDiscardedGitLink(backlink, "")
			require.NoError(t, err)
			assert.Equal(t, filepath.Join(moved, ".git"), actualLink)
			raw, err := readDiscardedGitFile(backlink)
			require.NoError(t, err)
			assert.False(t, filepath.IsAbs(strings.TrimSpace(raw)))
			rawForward, err := readDiscardedGitFile(filepath.Join(moved, ".git"))
			require.NoError(t, err)
			assert.Equal(t, forward, rawForward)
			stale.Version = fresh.Version
			require.NoError(t, cp.DeleteDiscardedRepair(owner, stale))
			assert.FileExists(t, replacement)
			assert.NoDirExists(t, moved)
			assert.Empty(t, adoptionTestGit(t, repair.Repo, "branch", "--list", record.Checkout.Branch))
		})
	}
}

// TestDiscardedRepairDeletionRefusesExternalNestedGit names the path whose
// Git data live outside the approved working copy.
func TestDiscardedRepairDeletionRefusesExternalNestedGit(t *testing.T) {
	cp, _, repair := discardedRepairFixture(t, false)
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	checkout := repair.checkout(cp.cards.dir)
	separate := filepath.Join(realTempDir(t), "external-git")
	adoptionTestGit(t, checkout.Directory, "init", "--separate-git-dir", separate, "nested")
	_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
	require.NoError(t, err)
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, view.DiscardedRepairs, 1)
	kept := view.DiscardedRepairs[0]
	_, err = cp.PreviewDiscardedRepairDeletion(owner, &genhighbay.PreviewDiscardedRepairDeletionPayload{ID: kept.ID, RetentionID: kept.RetentionID})
	assertServiceError(t, err, "conflict")
	assert.ErrorContains(t, err, "nested")
	assert.ErrorContains(t, err, "external Git history")
	assert.DirExists(t, separate)
	assert.FileExists(t, filepath.Join(kept.Folder, "nested", ".git"))
}

// TestDiscardedRepairDeletionClearsMissingFolder leaves a replacement at the
// old name alone until the owner can confirm what remains.
func TestDiscardedRepairDeletionClearsMissingFolder(t *testing.T) {
	cp, _, repair := discardedRepairFixture(t, false)
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
	require.NoError(t, err)
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, view.DiscardedRepairs, 1)
	kept := view.DiscardedRepairs[0]
	saved := kept.Folder + "-saved"
	require.NoError(t, os.Rename(kept.Folder, saved))
	read := &genhighbay.PreviewDiscardedRepairDeletionPayload{ID: kept.ID, RetentionID: kept.RetentionID}
	_, err = cp.PreviewDiscardedRepairDeletion(owner, read)
	assertServiceError(t, err, "conflict")
	assert.ErrorContains(t, err, "Git registration can hold staged work")
	assert.FileExists(t, filepath.Join(saved, "notes.txt"))
	require.NoError(t, os.Rename(saved, kept.Folder))
	adoptionTestGit(t, repair.Repo, "worktree", "remove", "--force", "--", kept.Folder)
	preview, err := cp.PreviewDiscardedRepairDeletion(owner, read)
	require.NoError(t, err)
	assert.False(t, preview.FolderPresent)
	assert.True(t, preview.BranchPresent)
	assert.Nil(t, preview.Registration)
	confirm := &genhighbay.DeleteDiscardedRepairPayload{ID: kept.ID, RetentionID: kept.RetentionID, Version: preview.Version}
	writeWorkspaceFiles(t, kept.Folder, map[string]string{"replacement.txt": "leave me"})
	assertServiceError(t, cp.DeleteDiscardedRepair(owner, confirm), "conflict")
	assert.FileExists(t, filepath.Join(kept.Folder, "replacement.txt"))
	require.NoError(t, os.Rename(kept.Folder, kept.Folder+"-replacement"))
	require.NoError(t, cp.DeleteDiscardedRepair(owner, confirm))
	assert.FileExists(t, filepath.Join(kept.Folder+"-replacement", "replacement.txt"))
	assert.Empty(t, adoptionTestGit(t, repair.Repo, "branch", "--list", kept.Branch))
}
