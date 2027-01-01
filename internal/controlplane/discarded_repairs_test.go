// These tests exercise retained copies through the owner's workspace operations.
package controlplane

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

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

// TestReopenedRepairDoesNotReplaceOriginalCopy checks that a second Discard
// retains an unverifiable copy without adopting its current folder or Git link.
func TestReopenedRepairDoesNotReplaceOriginalCopy(t *testing.T) {
	for _, change := range []struct {
		name   string
		change func(*testing.T, string) string
	}{
		{"replacement with original Git link", replaceDiscardedRepairFolder},
		{"different checked-out branch", func(t *testing.T, folder string) string {
			adoptionTestGit(t, folder, "switch", "-c", "other-work")
			return folder
		}},
		{"missing Git link", func(t *testing.T, folder string) string {
			require.NoError(t, os.Rename(filepath.Join(folder, ".git"), filepath.Join(folder, "saved-git-link")))
			return folder
		}},
	} {
		t.Run(change.name, func(t *testing.T) {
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
			original := change.change(t, kept.Folder)

			cp = newControlPlane(t, options)
			cp.work.wait(checkWork)
			view, err = cp.GetWorkspace(owner)
			require.NoError(t, err)
			require.NotNil(t, view.TestRepair)
			assert.Equal(t, genhighbay.TestRepairState("setup_failed"), view.TestRepair.State)
			require.NotNil(t, view.TestRepair.Message)
			assert.Contains(t, *view.TestRepair.Message, "original repair copy")

			discarded, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{
				RepairID: repair.ID, ReopenedFrom: &kept.RetentionID,
			})
			require.NoError(t, err)
			assert.EqualValues(t, "discarded", discarded.State)
			require.NoError(t, cp.Close())
			cp = newControlPlane(t, options)
			cp.work.wait(checkWork)
			view, err = cp.GetWorkspace(owner)
			require.NoError(t, err)
			require.Len(t, view.DiscardedRepairs, 1)
			second := view.DiscardedRepairs[0]
			assert.NotEqual(t, kept.RetentionID, second.RetentionID)
			assert.False(t, second.CopyAvailable)
			require.NotNil(t, second.ReopenBlocker)
			assert.Contains(t, *second.ReopenBlocker, "original working copy")
			assertServiceError(t, cp.ReopenDiscardedRepair(owner, &genhighbay.ReopenDiscardedRepairPayload{
				ID: second.ID, RetentionID: second.RetentionID,
			}), "conflict")
			assert.DirExists(t, kept.Folder)
			assert.FileExists(t, filepath.Join(original, "notes.txt"))
		})
	}
}

// TestRecoveredRepairMergeSupersedesOnlyItsBranch recovers B's Git merge,
// then replaces the active slot by reopening and discarding a copy from A.
func TestRecoveredRepairMergeSupersedesOnlyItsBranch(t *testing.T) {
	cp, options, a := discardedRepairFixture(t, false)
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	_, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: a.ID})
	require.NoError(t, err)
	adoptionTestGit(t, a.Repo, "switch", "-c", "other")
	_, target, err := cp.inspectAdoption(owner)
	require.NoError(t, err)
	b := a
	b.ID, b.Target, b.TargetRef = genhighbay.TestRepairID(newOperationID()), target, "refs/heads/other"
	require.NoError(t, b.checkout(cp.cards.dir).create(owner, string(target.Commit)))
	require.NoError(t, cp.cards.saveTestRepair(b))
	_, err = cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: b.ID})
	require.NoError(t, err)

	landed := b
	landed.ID, landed.State = genhighbay.TestRepairID(newOperationID()), "merging"
	checkout := landed.checkout(cp.cards.dir)
	require.NoError(t, checkout.create(owner, string(target.Commit)))
	adoptionTestGit(t, checkout.Directory, "commit", "--allow-empty", "-m", "Land the checked repair")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, checkout.Directory, "rev-parse", "HEAD"))
	landed.Candidate = &genhighbay.RepairCandidate{
		Commit: commit, ChangedFiles: []*genhighbay.RepairFileChange{},
		CandidateCheck: &genhighbay.RepairCheck{
			OpID: newOperationID(), State: "passed", FailedPackages: []*genhighbay.TestPackageFailure{}, BuildFailedPackages: []string{},
		},
	}
	require.NoError(t, os.MkdirAll(filepath.Join(options.CardsDir, checkWorkFolder, landed.Candidate.CandidateCheck.OpID), 0o700))
	require.NoError(t, cp.cards.saveTestRepair(landed))
	adoptionTestGit(t, a.Repo, "merge", "--ff-only", string(commit))
	require.NoError(t, cp.Close())
	options.CheckHelper, options.CheckTimeout = testCheckHelper(t), time.Minute
	cp = newControlPlane(t, options)
	cp.work.wait(checkWork)
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.TestRepair)
	assert.EqualValues(t, "merged", view.TestRepair.State)
	require.Len(t, view.DiscardedRepairs, 2)
	var olderA, olderB *genhighbay.DiscardedRepair
	for _, row := range view.DiscardedRepairs {
		if row.ID == string(a.ID) {
			olderA = row
		} else if row.ID == string(b.ID) {
			olderB = row
		}
	}
	require.NotNil(t, olderA)
	require.Nil(t, olderA.ReopenBlocker)
	require.NotNil(t, olderB)
	require.NotNil(t, olderB.ReopenBlocker)
	assert.Contains(t, *olderB.ReopenBlocker, "A later repair merged")

	adoptionTestGit(t, a.Repo, "switch", "main")
	require.NoError(t, cp.ReopenDiscardedRepair(owner, &genhighbay.ReopenDiscardedRepairPayload{
		ID: olderA.ID, RetentionID: olderA.RetentionID,
	}))
	cp.work.wait(checkWork)
	_, err = cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: a.ID, ReopenedFrom: &olderA.RetentionID})
	require.NoError(t, err)
	err = cp.ReopenDiscardedRepair(owner, &genhighbay.ReopenDiscardedRepairPayload{
		ID: olderB.ID, RetentionID: olderB.RetentionID,
	})
	assertServiceError(t, err, "conflict")
	require.ErrorContains(t, err, "A later repair merged")
	assert.DirExists(t, olderB.Folder)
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

	saved := replaceDiscardedRepairFolder(t, kept.Folder)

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

// TestDiscardedRepairKeepsUnverifiableFirstCopy frees the active slot when
// Git metadata proves the first discarded checkout cannot be reopened.
func TestDiscardedRepairKeepsUnverifiableFirstCopy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, string)
	}{
		{"detached HEAD", func(t *testing.T, folder string) { adoptionTestGit(t, folder, "switch", "--detach") }},
		{"different branch", func(t *testing.T, folder string) { adoptionTestGit(t, folder, "switch", "-c", "other-work") }},
		{"broken link", func(t *testing.T, folder string) {
			require.NoError(t, os.WriteFile(filepath.Join(folder, ".git"), []byte("gitdir: missing-registration\n"), 0o600))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp, opts, repair := discardedRepairFixture(t, false)
			owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
			checkout := repair.checkout(cp.cards.dir)
			tc.change(t, checkout.Directory)
			gitLink, err := os.ReadFile(filepath.Join(checkout.Directory, ".git"))
			require.NoError(t, err)
			result, err := cp.DiscardTestRepair(owner, &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID})
			require.NoError(t, err)
			assert.EqualValues(t, "discarded", result.State)
			require.NoError(t, cp.Close())
			cp = newControlPlane(t, opts)
			view, err := cp.GetWorkspace(owner)
			require.NoError(t, err)
			require.Len(t, view.DiscardedRepairs, 1)
			kept := view.DiscardedRepairs[0]
			assert.False(t, kept.CopyAvailable)
			require.NotNil(t, kept.ReopenBlocker)
			assert.Contains(t, *kept.ReopenBlocker, "original working copy")
			assertServiceError(t, cp.ReopenDiscardedRepair(owner, &genhighbay.ReopenDiscardedRepairPayload{
				ID: kept.ID, RetentionID: kept.RetentionID,
			}), "conflict")
			after, err := os.ReadFile(filepath.Join(checkout.Directory, ".git"))
			require.NoError(t, err)
			assert.Equal(t, gitLink, after)
			assert.FileExists(t, filepath.Join(checkout.Directory, "notes.txt"))
			assert.Equal(t, string(repair.Target.Commit), adoptionTestGit(t, repair.Repo, "rev-parse", "refs/heads/"+checkout.Branch))
		})
	}
}

// TestDiscardedRepairRetriesAfterGitReadFailure distinguishes an unreadable
// repository from a read that established the checkout could not reopen.
func TestDiscardedRepairRetriesAfterGitReadFailure(t *testing.T) {
	cp, _, repair := discardedRepairFixture(t, false)
	owner := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerUser})
	config := filepath.Join(repair.Repo, ".git", "config")
	original, err := os.ReadFile(config)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(config, []byte("[invalid section\n"), 0o600))
	request := &genhighbay.DiscardTestRepairPayload{RepairID: repair.ID}
	_, err = cp.DiscardTestRepair(owner, request)
	require.ErrorAs(t, err, new(*exec.ExitError))
	require.NoError(t, os.WriteFile(config, original, 0o600))
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.TestRepair)
	assert.EqualValues(t, "discarding", view.TestRepair.State)
	assert.Empty(t, view.DiscardedRepairs)
	result, err := cp.DiscardTestRepair(owner, request)
	require.NoError(t, err)
	assert.EqualValues(t, "discarded", result.State)
	view, err = cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, view.DiscardedRepairs, 1)
	assert.True(t, view.DiscardedRepairs[0].CopyAvailable)
}

// replaceDiscardedRepairFolder gives another physical folder the saved Git
// registration so tests can distinguish a matching link from the original.
func replaceDiscardedRepairFolder(t *testing.T, folder string) string {
	t.Helper()
	saved := folder + "-saved"
	require.NoError(t, os.Rename(folder, saved))
	link, err := os.ReadFile(filepath.Join(saved, ".git"))
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(folder, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(folder, ".git"), link, 0o600))
	return saved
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
