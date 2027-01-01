// These tests exercise retained copies through the owner's workspace operations.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestDiscardedRepairRestoresOriginalCopy verifies an interrupted discard,
// reopen, and a stale request after the same attempt has been discarded again.
func TestDiscardedRepairRestoresOriginalCopy(t *testing.T) {
	for _, interrupt := range []bool{false, true} {
		name := "owner discards"
		if interrupt {
			name = "restart before active discard was saved"
		}
		t.Run(name, func(t *testing.T) {
			cp, options, repair := discardedRepairFixture(t, false)
			owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
			checkout := repair.checkout(cp.cards.dir)
			notes := filepath.Join(checkout.Directory, "notes.txt")
			if interrupt {
				cp.mu.Lock()
				err := cp.beginDiscardedRepair(discardedRepair{Repair: &repair, Checkout: checkout})
				cp.mu.Unlock()
				require.NoError(t, err)
				require.NoError(t, cp.Close())
				cp = newControlPlane(t, options)
				cp.work.wait(checkWork)
			} else {
				_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
				require.NoError(t, err)
			}

			view, err := cp.GetWorkspace(owner)
			require.NoError(t, err)
			require.Len(t, view.DiscardedRepairs, 1)
			kept := view.DiscardedRepairs[0]
			assert.Equal(t, checkout.Directory, kept.Folder)
			assert.Equal(t, checkout.Branch, kept.Branch)
			assert.True(t, kept.CopyAvailable)
			assert.Nil(t, kept.ReopenBlocker)
			note, err := os.ReadFile(notes)
			require.NoError(t, err)
			assert.Equal(t, "unfinished edit", string(note))
			assert.Equal(t, string(repair.Target.Commit), adoptionTestGit(t, repair.Repo, "rev-parse", "refs/heads/"+checkout.Branch))

			request := &genhighbay.ReopenDiscardedRepairPayload{ID: kept.ID, RetentionID: kept.RetentionID}
			require.NoError(t, cp.ReopenDiscardedRepair(owner, request))
			cp.work.wait(checkWork)
			require.NoError(t, cp.ReopenDiscardedRepair(owner, request))
			view, err = cp.GetWorkspace(owner)
			require.NoError(t, err)
			require.NotNil(t, view.TestRepair)
			assert.Equal(t, repair.ID, view.TestRepair.RepairID)
			assert.Equal(t, genhighbay.TestRepairState("working"), view.TestRepair.State)
			assert.Empty(t, view.DiscardedRepairs)
			assert.FileExists(t, notes)
			_, err = cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
			assertServiceError(t, err, "conflict")
			_, err = cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID, ReopenedFrom: &kept.RetentionID})
			require.NoError(t, err)
			assertServiceError(t, cp.ReopenDiscardedRepair(owner, request), "conflict")
		})
	}
}

// TestReopenedRepairDoesNotReplaceOriginalCopy moves the folder after reopening
// and checks the same checkout is required again on restart.
func TestReopenedRepairDoesNotReplaceOriginalCopy(t *testing.T) {
	cp, options, repair := discardedRepairFixture(t, false)
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
	require.NoError(t, err)
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, view.DiscardedRepairs, 1)
	kept := view.DiscardedRepairs[0]
	require.NoError(t, cp.ReopenDiscardedRepair(owner, &genhighbay.ReopenDiscardedRepairPayload{ID: kept.ID, RetentionID: kept.RetentionID}))
	cp.work.wait(checkWork)
	require.NoError(t, cp.Close())
	archive := kept.Folder + "-saved"
	require.NoError(t, os.Rename(kept.Folder, archive))

	cp = newControlPlane(t, options)
	cp.work.wait(checkWork)
	view, err = cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.TestRepair)
	assert.Equal(t, genhighbay.TestRepairState("setup_failed"), view.TestRepair.State)
	require.NotNil(t, view.TestRepair.Message)
	assert.Contains(t, *view.TestRepair.Message, "original repair copy")
	assert.NoDirExists(t, kept.Folder)
	assert.FileExists(t, filepath.Join(archive, "notes.txt"))
}

// TestDiscardedRepairRefusesReplacement gives a different directory the
// original Git link and checks both the workspace version and reopen write.
func TestDiscardedRepairRefusesReplacement(t *testing.T) {
	cp, _, repair := discardedRepairFixture(t, false)
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
	require.NoError(t, err)
	before, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, before.DiscardedRepairs, 1)
	kept := before.DiscardedRepairs[0]
	require.True(t, kept.CopyAvailable)

	saved := kept.Folder + "-saved"
	require.NoError(t, os.Rename(kept.Folder, saved))
	link, err := os.ReadFile(filepath.Join(saved, ".git"))
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(kept.Folder, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(kept.Folder, ".git"), link, 0o600))

	after, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, after.DiscardedRepairs, 1)
	assert.NotEqual(t, before.Version, after.Version)
	assert.False(t, after.DiscardedRepairs[0].CopyAvailable)
	assert.NotNil(t, after.DiscardedRepairs[0].ReopenBlocker)
	request := &genhighbay.ReopenDiscardedRepairPayload{ID: kept.ID, RetentionID: kept.RetentionID}
	assertServiceError(t, cp.ReopenDiscardedRepair(owner, request), "conflict")
	assert.FileExists(t, filepath.Join(saved, "notes.txt"))
	assert.FileExists(t, filepath.Join(kept.Folder, ".git"))
}

// TestDiscardedRepairRefusesDifferentGitDirectory keeps the checkout and both
// worktree links intact while changing which repository its registration uses.
func TestDiscardedRepairRefusesDifferentGitDirectory(t *testing.T) {
	cp, _, repair := discardedRepairFixture(t, false)
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
	require.NoError(t, err)
	record, found, err := cp.cards.loadDiscardedRepair(string(repair.ID))
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, record.Copy)
	require.NoError(t, os.WriteFile(filepath.Join(record.Copy.Registration.Path, "commondir"), []byte("changed\n"), 0o600))
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, view.DiscardedRepairs, 1)
	assert.False(t, view.DiscardedRepairs[0].CopyAvailable)
	request := &genhighbay.ReopenDiscardedRepairPayload{ID: record.id(), RetentionID: record.RetentionID}
	assertServiceError(t, cp.ReopenDiscardedRepair(owner, request), "conflict")
	assert.FileExists(t, filepath.Join(record.Checkout.Directory, "notes.txt"))
}

// discardedRepairFixture prepares a linked repair with uncommitted work and a
// stoppable worker fixture. No check runs to create the fixture.
func discardedRepairFixture(t *testing.T, relativeLinks bool) (*ControlPlane, Options, testRepairRecord) {
	t.Helper()
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod": "module example.com/repair\n", "repair.go": "package repair\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	if relativeLinks {
		adoptionTestGit(t, repo, "config", "worktree.useRelativePaths", "true")
	}
	adoptionTestGit(t, repo, "add", "go.mod", "repair.go")
	adoptionTestGit(t, repo, "commit", "-m", "Starting module")
	options := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace,
		Team: &TeamBinding{Owner: "owner", Service: &teamServiceFixture{}},
	}
	cp := newControlPlane(t, options)
	_, target, err := cp.inspectAdoption(t.Context())
	require.NoError(t, err)
	repair := testRepairRecord{
		ID: genhighbay.TestRepairID(newOperationID()), Repo: repo, Target: target,
		TargetRef: "refs/heads/main", State: "working",
		Baseline: &genhighbay.BaselineCheck{
			OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "tests_failed",
		},
	}
	checkout := repair.checkout(cp.cards.dir)
	require.NoError(t, checkout.create(t.Context(), string(target.Commit)))
	require.NoError(t, os.WriteFile(filepath.Join(checkout.Directory, "notes.txt"), []byte("unfinished edit"), 0o600))
	require.NoError(t, cp.cards.saveTestRepair(repair))
	return cp, options, repair
}
