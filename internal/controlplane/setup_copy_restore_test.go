// This file exercises missing-copy setup recovery, auto-release guards,
// replacement refusal, guidance-only registration location, and active Tester
// check guards through real Git checkouts, and the reconciliation reasons a
// changed copy maps to.
package controlplane

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// TestMissingSetupWorkingCopyRestoration covers clean auto-release, staged
// restoration with independent bidirectional pagination and Drop survival,
// detached and wrong-branch auto-release refusal, and unverified replacement
// refusal on FinishBuildSetup.
func TestMissingSetupWorkingCopyRestoration(t *testing.T) {
	for _, name := range []string{
		"clean",
		"staged",
		"detached stays held",
		"other branch stays held",
		"replacement cannot bypass offer",
		"moved registration guidance",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			owner := asCaller("alice@example.com", CallerUser)
			opts := Options{WorkspaceDir: t.TempDir(), CardsDir: t.TempDir()}
			cp := newBuildControlPlane(t, opts)
			card := buildableChange(t, cp, "chg")
			build := numberedTargetFixture(t, cp, card, 1)
			base := writeAssignmentInventoryFixture(t, cp, build.Base, shopInventoryFixture)
			build.BaseCommits[0], build.Targets[0].BaseCommit = base, base
			build.TargetSetup = buildTargetSetup{State: "stopped", Step: "prepare_workers", Reason: "Setup was interrupted."}
			saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})

			workspace := cp.currentWorkspaceDir()
			role := testwriter.TestsRole
			branch := role.Branch(build.Number)
			if name == "staged" || name == "other branch stays held" {
				role = testwriter.BuilderSlotRole(0)
				branch = testwriter.SliceBranch(build.Number, "shop")
			}
			copy, err := testwriter.MakeCopy(ctx, workspace, role, branch, base)
			require.NoError(t, err)
			const updated = "eval/draft-000.txt"
			switch name {
			case "staged":
				drafts := make(map[string]string, copyUpdatePageSize+1)
				for i := 0; i <= copyUpdatePageSize; i++ {
					drafts[fmt.Sprintf("eval/draft-%03d.txt", i)] = "reviewed draft\n"
				}
				writeWorkspaceFiles(t, copy.Dir(), drafts)
				productionBuildGit(t, copy.Dir(), "add", "--", "eval")
			case "detached stays held":
				productionBuildGit(t, copy.Dir(), "switch", "--detach", base)
			case "other branch stays held":
				productionBuildGit(t, copy.Dir(), "switch", "-c", "unrelated-branch", base)
			}

			aside := filepath.Join(t.TempDir(), "original")
			require.NoError(t, os.Rename(copy.Dir(), aside))
			finish := &genhighbay.FinishBuildSetupPayload{TargetID: genhighbay.BuildTargetID(build.Targets[0].ID)}
			progress, err := cp.FinishBuildSetup(owner, finish)
			require.NoError(t, err)
			assert.Equal(t, genhighbay.BuildSetupStateKindStopped, progress.Setup.Progress.Kind())
			require.NoDirExists(t, copy.Dir())

			workspaceView, err := cp.GetWorkspace(owner)
			require.NoError(t, err)
			require.NotNil(t, workspaceView.OpenBuild)
			require.Len(t, workspaceView.WorkingCopyUpdates, 1)
			summary := workspaceView.WorkingCopyUpdates[0]
			id := summary.ID
			subject, ok := summary.Subject.AsMissingSetupCopy()
			require.True(t, ok)
			assert.Equal(t, finish.TargetID, subject.TargetID)
			assert.Equal(t, "offered", subject.State)
			read := &genhighbay.GetWorkingCopyUpdatePayload{UpdateID: id}
			review, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "ready_to_recreate", review.Status)
			require.NotNil(t, review.SetupSource)
			assert.Equal(t, base, review.SetupSource.Commit)
			assert.Equal(t, name == "staged", review.SetupSource.StagedEdits)

			_, err = cp.RestoreMissingWorkingCopy(asCaller("alice@example.com", CallerTestWriter), &genhighbay.RestoreMissingWorkingCopyPayload{
				UpdateID: id, ReviewVersion: review.ReviewVersion,
			})
			assertRefused(t, err, "forbidden")

			if name == "replacement cannot bypass offer" {
				// 1. Unlinked occupant refuses FinishBuildSetup and shows copy_replaced.
				stranger := filepath.Join(copy.Dir(), "owner-notes.txt")
				require.NoError(t, os.Mkdir(copy.Dir(), 0o700))
				require.NoError(t, os.WriteFile(stranger, []byte("keep these notes\n"), 0o600))
				_, err = cp.FinishBuildSetup(owner, finish)
				assertRefused(t, err, "conflict")
				assertFileContent(t, stranger, "keep these notes\n")
				replacedReview, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "copy_replaced", replacedReview.Status)
				require.NoError(t, os.Rename(copy.Dir(), filepath.Join(t.TempDir(), "other-folder")))

				// 2. A returned or replaced linked checkout WITHOUT a proven
				// RegistrationID must NOT silently clear the offer on Retry.
				require.NoError(t, os.Rename(aside, copy.Dir()))
				_, err = cp.FinishBuildSetup(owner, finish)
				assertRefused(t, err, "conflict")

				// Explicit owner confirmation via Review working copy clears
				// the offer (leaving setup stopped), and Retry then succeeds.
				cleanReview, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_release", cleanReview.Status)
				require.NoError(t, cp.ResolveWorkingCopyUpdate(owner, &genhighbay.ResolveWorkingCopyUpdatePayload{
					UpdateID: id, Resolution: "release", ReviewVersion: cleanReview.ReviewVersion,
				}))
				workspaceView, err = cp.GetWorkspace(owner)
				require.NoError(t, err)
				assert.Empty(t, workspaceView.WorkingCopyUpdates)
				progress, err = cp.FinishBuildSetup(owner, finish)
				require.NoError(t, err)
				assert.Equal(t, genhighbay.BuildSetupStateKindReady, progress.Setup.Progress.Kind())
				assert.Equal(t, base, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
				return
			}

			if name == "moved registration guidance" {
				// Moving the checkout elsewhere via Git leaves the slot empty
				// while another registration exists elsewhere. Retry must stay
				// refused until the owner explicitly confirms in Review.
				require.NoError(t, os.Rename(aside, copy.Dir()))
				relocated := filepath.Join(t.TempDir(), "relocated-copy")
				productionBuildGit(t, workspace, "worktree", "move", copy.Dir(), relocated)
				productionBuildGit(t, relocated, "switch", "--detach", base)
				_, err = cp.FinishBuildSetup(owner, finish)
				assertRefused(t, err, "conflict")
				movedReview, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_release_moved", movedReview.Status)
				require.NoError(t, cp.ResolveWorkingCopyUpdate(owner, &genhighbay.ResolveWorkingCopyUpdatePayload{
					UpdateID: id, Resolution: "release", ReviewVersion: movedReview.ReviewVersion,
				}))
				progress, err = cp.FinishBuildSetup(owner, finish)
				require.NoError(t, err)
				assert.Equal(t, genhighbay.BuildSetupStateKindReady, progress.Setup.Progress.Kind())
				return
			}

			if name == "staged" {
				require.Len(t, review.SetupSource.Files, copyUpdatePageSize)
				require.NotNil(t, review.SetupSource.NextPage)
				assert.Empty(t, review.Files)
				last, err := cp.GetWorkingCopyUpdate(owner, &genhighbay.GetWorkingCopyUpdatePayload{
					UpdateID: id, StagedPage: review.SetupSource.NextPage,
				})
				require.NoError(t, err)
				require.NotNil(t, last.SetupSource)
				assert.Equal(t, copyUpdatePageSize, last.SetupSource.Offset)
				require.NotNil(t, last.SetupSource.PreviousPage)
				detail := &genhighbay.GetWorkingCopyUpdateFilePayload{
					UpdateID: id, File: review.SetupSource.Files[0].Key,
				}
				file, err := cp.GetWorkingCopyUpdateFile(owner, detail)
				require.NoError(t, err)
				text, ok := file.After.Content.AsText()
				require.True(t, ok)
				assert.Equal(t, "reviewed draft\n", string(text))

				// Changing the staged index invalidates staged_page, file key,
				// and review_version alike.
				writeWorkspaceFiles(t, aside, map[string]string{updated: "new staged draft\n"})
				productionBuildGit(t, aside, "add", "--", updated)
				_, err = cp.GetWorkingCopyUpdate(owner, &genhighbay.GetWorkingCopyUpdatePayload{
					UpdateID: id, StagedPage: last.SetupSource.PreviousPage,
				})
				assertRefused(t, err, "conflict")
				_, err = cp.GetWorkingCopyUpdateFile(owner, detail)
				assertRefused(t, err, "conflict")
				_, err = cp.RestoreMissingWorkingCopy(owner, &genhighbay.RestoreMissingWorkingCopyPayload{
					UpdateID: id, ReviewVersion: review.ReviewVersion,
				})
				assertRefused(t, err, "conflict")
				require.NoDirExists(t, copy.Dir())
			}

			// Discard the fixture's original directory, refresh review, and restore.
			require.NoError(t, os.RemoveAll(aside))
			review, err = cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			require.NotNil(t, review.SetupSource)
			result, err := cp.RestoreMissingWorkingCopy(owner, &genhighbay.RestoreMissingWorkingCopyPayload{
				UpdateID: id, ReviewVersion: review.ReviewVersion,
			})
			require.NoError(t, err)
			require.DirExists(t, copy.Dir())
			assert.Equal(t, base, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
			workspaceView, err = cp.GetWorkspace(owner)
			require.NoError(t, err)
			require.NotNil(t, workspaceView.OpenBuild)
			require.NotNil(t, workspaceView.OpenBuild.TargetProgress)
			assert.Equal(t, genhighbay.BuildSetupStateKindStopped, workspaceView.OpenBuild.TargetProgress.Setup.Progress.Kind())

			if name == "clean" {
				assert.Equal(t, "released", result.Outcome)
				assert.Empty(t, workspaceView.WorkingCopyUpdates)
				progress, err = cp.FinishBuildSetup(owner, finish)
				require.NoError(t, err)
				assert.Equal(t, genhighbay.BuildSetupStateKindReady, progress.Setup.Progress.Kind())
				return
			}

			if name == "detached stays held" {
				assert.Equal(t, "held", result.Outcome)
				heldReview, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "needs_reconciliation", heldReview.Status)
				require.NotNil(t, heldReview.Reconciliation)
				assert.Equal(t, "unkept_commit", heldReview.Reconciliation.Reason)
				return
			}

			if name == "other branch stays held" {
				assert.Equal(t, "held", result.Outcome)
				heldReview, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "needs_reconciliation", heldReview.Status)
				require.NotNil(t, heldReview.Reconciliation)
				assert.Equal(t, "other_branch", heldReview.Reconciliation.Reason)
				require.NotNil(t, heldReview.Reconciliation.Branch)
				assert.Equal(t, "unrelated-branch", *heldReview.Reconciliation.Branch)
				return
			}

			// Staged restoration keeps the copy held across Drop, restart, and
			// subsequent build setup until the owner reconciles and releases it.
			assert.Equal(t, "held", result.Outcome)
			require.Len(t, workspaceView.WorkingCopyUpdates, 1)
			subject, ok = workspaceView.WorkingCopyUpdates[0].Subject.AsMissingSetupCopy()
			require.True(t, ok)
			assert.Equal(t, "held_for_setup", subject.State)
			assertFileContent(t, filepath.Join(copy.Dir(), updated), "new staged draft\n")
			assert.Contains(t, productionBuildGit(t, copy.Dir(), "diff", "--cached", "--", updated), "+new staged draft")
			_, err = cp.FinishBuildSetup(owner, finish)
			assertRefused(t, err, "conflict")

			turns, err := cp.holdTargetCopies(ctx)
			require.NoError(t, err)
			_, heldErr := cp.preparePublishedTargetFolders(owner, build, &build, workspace, "", base)
			other := build
			other.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 1, Handle: "second-builder"}}
			other.Slices = []sliceAssignment{{
				ServiceKey: "billing", WorkerSlot: 1, WorkerHandle: "second-builder", State: "active",
			}}
			folders, otherErr := cp.preparePublishedTargetFolders(owner, other, &build, workspace, "", base)
			turns()
			var held *setupCopyHeld
			require.ErrorAs(t, heldErr, &held)
			assert.Equal(t, string(id), held.id, "successor setup cannot register the recovered Builder folder")
			require.NoError(t, otherErr)
			unrelated, ok := folders.(SliceBuilders)
			require.True(t, ok)
			require.Len(t, unrelated.Builders, 1)
			assert.Equal(t, 1, unrelated.Builders[0].Slot, "the hold applies only to the recovered slot")

			_, err = cp.DropBuild(owner, &genhighbay.DropBuildPayload{
				ChangeID: build.ChangeID, StartedAt: build.StartedAt.UTC().Format(time.RFC3339Nano),
			})
			require.NoError(t, err)
			require.NoError(t, cp.Close())
			cp = newBuildControlPlane(t, opts)
			workspaceView, err = cp.GetWorkspace(owner)
			require.NoError(t, err)
			assert.Nil(t, workspaceView.OpenBuild)
			require.Len(t, workspaceView.WorkingCopyUpdates, 1)
			assert.Equal(t, id, workspaceView.WorkingCopyUpdates[0].ID)
			subject, ok = workspaceView.WorkingCopyUpdates[0].Subject.AsMissingSetupCopy()
			require.True(t, ok)
			assert.Equal(t, "held", subject.State)

			// Commit the staged files, release the hold with fresh review_version,
			// and verify the next build's setup succeeds.
			dirtyReview, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "needs_reconciliation", dirtyReview.Status)
			assertRefused(t, cp.ResolveWorkingCopyUpdate(owner, &genhighbay.ResolveWorkingCopyUpdatePayload{
				UpdateID: id, Resolution: "release", ReviewVersion: dirtyReview.ReviewVersion,
			}), "conflict")
			productionBuildGit(t, copy.Dir(), "commit", "-m", "Save the staged files")
			cleanReview, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "ready_to_release", cleanReview.Status)
			require.NoError(t, cp.ResolveWorkingCopyUpdate(owner, &genhighbay.ResolveWorkingCopyUpdatePayload{
				UpdateID: id, Resolution: "release", ReviewVersion: cleanReview.ReviewVersion,
			}))
			workspaceView, err = cp.GetWorkspace(owner)
			require.NoError(t, err)
			assert.Empty(t, workspaceView.WorkingCopyUpdates)
			assertFileContent(t, filepath.Join(copy.Dir(), updated), "new staged draft\n")
		})
	}
}

// TestMissingSetupCopyTesterCheckAndVerifiedReturn proves that an active or
// unconfirmed Tester check keeps missing-copy recovery in waiting_for_tester_check,
// while a returned copy carrying a matching RegistrationID lets Retry build
// setup proceed directly and a replacement without that ID is refused.
func TestMissingSetupCopyTesterCheckAndVerifiedReturn(t *testing.T) {
	ctx := t.Context()
	owner := asCaller("alice@example.com", CallerUser)
	opts := Options{WorkspaceDir: t.TempDir(), CardsDir: t.TempDir()}
	cp := newBuildControlPlane(t, opts)
	card := buildableChange(t, cp, "chg")
	build := numberedTargetFixture(t, cp, card, 1)
	base := writeAssignmentInventoryFixture(t, cp, build.Base, shopInventoryFixture)
	build.BaseCommits[0], build.Targets[0].BaseCommit = base, base
	build.TargetSetup = buildTargetSetup{State: "stopped", Step: "prepare_workers", Reason: "Setup was interrupted."}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})

	workspace := cp.currentWorkspaceDir()
	role := testwriter.TestsRole
	branch := role.Branch(build.Number)
	copy, err := testwriter.MakeCopy(ctx, workspace, role, branch, base)
	require.NoError(t, err)

	// Give the registration a real RegistrationID through BeginCopyAdvance,
	// then clear that hold so setup itself encounters the missing folder.
	productionBuildGit(t, workspace, "switch", "-c", "id-seed", base)
	writeWorkspaceFiles(t, workspace, map[string]string{"seed.txt": "seed\n"})
	productionBuildGit(t, workspace, "add", "--", "seed.txt")
	productionBuildGit(t, workspace, "commit", "-m", "Seed commit")
	seedNext := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", build.Targets[0].ProjectBranch)
	ready := build
	ready.TargetSetup = buildTargetSetup{State: "ready"}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &ready})
	journal := cp.copyJournal(ready, testerCopySlot)
	advance, err := copy.BeginCopyAdvance(ctx, branch, base, seedNext, journal)
	require.NoError(t, err)
	require.NotEmpty(t, advance.RegistrationID)
	require.NoError(t, journal.Clear(ctx))

	// Put setup back into stopped prepare_workers and move the copy aside.
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})
	aside := filepath.Join(t.TempDir(), "original-with-id")
	require.NoError(t, os.Rename(copy.Dir(), aside))
	finish := &genhighbay.FinishBuildSetupPayload{TargetID: genhighbay.BuildTargetID(build.Targets[0].ID)}
	progress, err := cp.FinishBuildSetup(owner, finish)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuildSetupStateKindStopped, progress.Setup.Progress.Kind())

	workspaceView, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, workspaceView.WorkingCopyUpdates, 1)
	id := workspaceView.WorkingCopyUpdates[0].ID
	read := &genhighbay.GetWorkingCopyUpdatePayload{UpdateID: id}

	// 1. An unconfirmed Tester check forces waiting_for_tester_check and
	// refuses both restoration and Retry build setup.
	cp.mu.Lock()
	state, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	opID := newOperationID()
	state.TesterCheck = &testerCheckOperation{
		ID: opID, BuildNumber: build.Number, StartedAt: time.Now().UTC(), Confirmed: true,
		Report: reportIdentity{ChangeID: build.ChangeID, Revision: build.RequestRevision, StartedAt: build.StartedAt, Report: 1},
	}
	require.NoError(t, cp.cards.saveProjectBuilds(state))
	cp.mu.Unlock()

	waitingReview, err := cp.GetWorkingCopyUpdate(owner, read)
	require.NoError(t, err)
	assert.Equal(t, "waiting_for_tester_check", waitingReview.Status)
	_, err = cp.RestoreMissingWorkingCopy(owner, &genhighbay.RestoreMissingWorkingCopyPayload{
		UpdateID: id, ReviewVersion: waitingReview.ReviewVersion,
	})
	assertRefused(t, err, "conflict")
	_, err = cp.FinishBuildSetup(owner, finish)
	assertRefused(t, err, "conflict")

	// Clear the Tester check once confirmed stopped.
	cp.mu.Lock()
	state, err = cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	state.TesterCheck = nil
	require.NoError(t, cp.cards.saveProjectBuilds(state))
	cp.mu.Unlock()

	// 2. Returning the folder cleanly still refuses FinishBuildSetup until the
	// owner explicitly reviews and releases the offer, then FinishBuildSetup
	// succeeds.
	require.NoError(t, os.Rename(aside, copy.Dir()))
	_, err = cp.FinishBuildSetup(owner, finish)
	assertRefused(t, err, "conflict")
	returnedReview, err := cp.GetWorkingCopyUpdate(owner, read)
	require.NoError(t, err)
	assert.Equal(t, "ready_to_release", returnedReview.Status)
	require.NoError(t, cp.ResolveWorkingCopyUpdate(owner, &genhighbay.ResolveWorkingCopyUpdatePayload{
		UpdateID: id, Resolution: "release", ReviewVersion: returnedReview.ReviewVersion,
	}))
	progress, err = cp.FinishBuildSetup(owner, finish)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, progress.Setup.Progress.Kind())
}

// TestExternalBranchHolderAndRegistrationSwapGuards proves three boundaries:
//  1. A review observing an external working copy on the reserved branch
//     reports branch_in_use with the exact testwriter message, updates
//     review_version when that external registration becomes locked, and
//     refuses release_deleted.
//  2. Stopped build setup encountering an external branch holder preserves
//     WithoutAbsolutePaths on its persisted reason while retaining the branch
//     name and the Reference section title.
//  3. Swapping a missing copy's registration with byte-identical staged files
//     between review and restoration conflicts with zero private folder created.
func TestExternalBranchHolderAndRegistrationSwapGuards(t *testing.T) {
	ctx := t.Context()
	owner := asCaller("alice@example.com", CallerUser)
	opts := Options{WorkspaceDir: t.TempDir(), CardsDir: t.TempDir()}
	cp := newBuildControlPlane(t, opts)
	card := buildableChange(t, cp, "chg")
	build := numberedTargetFixture(t, cp, card, 1)
	base := writeAssignmentInventoryFixture(t, cp, build.Base, shopInventoryFixture)
	build.BaseCommits[0], build.Targets[0].BaseCommit = base, base
	build.TargetSetup = buildTargetSetup{State: "stopped", Step: "prepare_workers", Reason: "Setup was interrupted."}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})

	workspace := cp.currentWorkspaceDir()
	role := testwriter.TestsRole
	branch := role.Branch(build.Number)
	copy, err := testwriter.MakeCopy(ctx, workspace, role, branch, base)
	require.NoError(t, err)
	copyDir := copy.Dir()

	// Move the folder aside without updating Git so FinishBuildSetup saves an offer.
	const stagedFile = "eval/staged_swap.go"
	const stagedBody = "package eval\n// byte-identical staged draft\n"
	writeWorkspaceFiles(t, copyDir, map[string]string{stagedFile: stagedBody})
	productionBuildGit(t, copyDir, "add", "--", stagedFile)
	aside := filepath.Join(t.TempDir(), "aside-tester")
	require.NoError(t, os.Rename(copyDir, aside))

	finish := &genhighbay.FinishBuildSetupPayload{TargetID: genhighbay.BuildTargetID(build.Targets[0].ID)}
	progress, err := cp.FinishBuildSetup(owner, finish)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuildSetupStateKindStopped, progress.Setup.Progress.Kind())

	overview, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, overview.WorkingCopyUpdates, 1)
	id := overview.WorkingCopyUpdates[0].ID
	read := &genhighbay.GetWorkingCopyUpdatePayload{UpdateID: id}

	reviewed, err := cp.GetWorkingCopyUpdate(owner, read)
	require.NoError(t, err)
	assert.Equal(t, "ready_to_recreate", reviewed.Status)

	// 1. Swap the missing registration for a brand-new registration holding
	// byte-identical staged files before calling RestoreMissingWorkingCopy.
	productionBuildGit(t, workspace, "worktree", "prune")
	replacement, err := testwriter.MakeCopy(ctx, workspace, role, branch, base)
	require.NoError(t, err)
	writeWorkspaceFiles(t, replacement.Dir(), map[string]string{stagedFile: stagedBody})
	productionBuildGit(t, replacement.Dir(), "add", "--", stagedFile)
	aside2 := filepath.Join(t.TempDir(), "aside-replacement")
	require.NoError(t, os.Rename(replacement.Dir(), aside2))

	_, err = cp.RestoreMissingWorkingCopy(owner, &genhighbay.RestoreMissingWorkingCopyPayload{
		UpdateID: id, ReviewVersion: reviewed.ReviewVersion,
	})
	assertRefused(t, err, "conflict")
	commonGit := productionBuildGit(t, workspace, "rev-parse", "--path-format=absolute", "--git-common-dir")
	entries, err := os.ReadDir(commonGit)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.NotContains(t, entry.Name(), "highbay-preparation-", "swapped registration must create no private folder")
	}

	// 2. Move the replacement registration to an external folder holding the
	// reserved branch: review reports branch_in_use with the exact message and
	// updates review_version when the external holder is locked.
	require.NoError(t, os.Rename(aside2, replacement.Dir()))
	external := filepath.Join(t.TempDir(), "external-holder")
	productionBuildGit(t, workspace, "worktree", "move", replacement.Dir(), external)

	inUse, err := cp.GetWorkingCopyUpdate(owner, read)
	require.NoError(t, err)
	assert.Equal(t, "branch_in_use", inUse.Status)
	require.NotNil(t, inUse.BranchInUseReason)
	assert.Contains(t, *inUse.BranchInUseReason, branch)
	assert.Contains(t, *inUse.BranchInUseReason, external)
	assert.NotContains(t, *inUse.BranchInUseReason, "Freeing a reserved branch held by an external working copy")
	assertRefused(t, cp.ResolveWorkingCopyUpdate(owner, &genhighbay.ResolveWorkingCopyUpdatePayload{
		UpdateID: id, Resolution: "release_deleted", ReviewVersion: inUse.ReviewVersion,
	}), "conflict")

	productionBuildGit(t, workspace, "worktree", "lock", "--reason", "in use", external)
	lockedInUse, err := cp.GetWorkingCopyUpdate(owner, read)
	require.NoError(t, err)
	assert.Equal(t, "branch_in_use", lockedInUse.Status)
	assert.NotEqual(t, inUse.ReviewVersion, lockedInUse.ReviewVersion)
	require.NotNil(t, lockedInUse.BranchInUseReason)
	assert.Contains(t, *lockedInUse.BranchInUseReason, "locked")
	assert.NotContains(t, *lockedInUse.BranchInUseReason, "Freeing a reserved branch held by an external working copy")
	productionBuildGit(t, workspace, "worktree", "unlock", external)

	// 3. Stopped build setup encountering an external branch holder preserves
	// WithoutAbsolutePaths on its persisted reason while keeping the branch
	// name and Reference section title.
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})
	stoppedProgress, err := cp.FinishBuildSetup(owner, finish)
	require.NoError(t, err)
	stopped, ok := stoppedProgress.Setup.Progress.AsStopped()
	require.True(t, ok)
	assert.Contains(t, stopped.Reason, branch)
	assert.Contains(t, stopped.Reason, "Freeing a reserved branch held by an external working copy")
	assert.NotContains(t, stopped.Reason, external, "persisted stopped-setup reason must not store raw absolute paths")
}

// TestPresentCopyStagedInspectionAndStaleRefusal proves that after restoring a
// working copy with staged edits, the owner can inspect those staged files via
// GetWorkingCopyUpdate and GetWorkingCopyUpdateFile without reading
// working-tree or ignored files, while missing-copy keys and stale/locked/
// unreadable states are truthfully classified or refused.
func TestPresentCopyStagedInspectionAndStaleRefusal(t *testing.T) {
	ctx := t.Context()
	owner := asCaller("alice@example.com", CallerUser)
	opts := Options{WorkspaceDir: t.TempDir(), CardsDir: t.TempDir()}
	cp := newBuildControlPlane(t, opts)
	card := buildableChange(t, cp, "chg")
	build := numberedTargetFixture(t, cp, card, 1)
	base := writeAssignmentInventoryFixture(t, cp, build.Base, shopInventoryFixture)
	build.BaseCommits[0], build.Targets[0].BaseCommit = base, base
	build.TargetSetup = buildTargetSetup{State: "stopped", Step: "prepare_workers", Reason: "Setup was interrupted."}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})

	workspace := cp.currentWorkspaceDir()
	role := testwriter.BuilderSlotRole(0)
	branch := testwriter.SliceBranch(build.Number, "shop")
	copy, err := testwriter.MakeCopy(ctx, workspace, role, branch, base)
	require.NoError(t, err)
	copyDir := copy.Dir()

	const stagedFile = "eval/present_staged.go"
	const stagedBody = "package eval\n// staged after restore\n"
	writeWorkspaceFiles(t, copyDir, map[string]string{stagedFile: stagedBody})
	productionBuildGit(t, copyDir, "add", "--", stagedFile)
	require.NoError(t, os.RemoveAll(copyDir))

	finish := &genhighbay.FinishBuildSetupPayload{TargetID: genhighbay.BuildTargetID(build.Targets[0].ID)}
	_, err = cp.FinishBuildSetup(owner, finish)
	require.NoError(t, err)

	overview, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Len(t, overview.WorkingCopyUpdates, 1)
	id := overview.WorkingCopyUpdates[0].ID
	read := &genhighbay.GetWorkingCopyUpdatePayload{UpdateID: id}

	// Capture missing-copy staged key before restoration.
	beforeRestore, err := cp.GetWorkingCopyUpdate(owner, read)
	require.NoError(t, err)
	require.Equal(t, "ready_to_recreate", beforeRestore.Status)
	require.NotNil(t, beforeRestore.SetupSource)
	require.Len(t, beforeRestore.SetupSource.Files, 1)
	missingFileKey := beforeRestore.SetupSource.Files[0].Key

	// Restore the copy; it stays held with staged edits on disk.
	restored, err := cp.RestoreMissingWorkingCopy(owner, &genhighbay.RestoreMissingWorkingCopyPayload{
		UpdateID: id, ReviewVersion: beforeRestore.ReviewVersion,
	})
	require.NoError(t, err)
	assert.Equal(t, "held", restored.Outcome)

	// 1. Present copy exposes its staged changes through setup_source and opens
	// the exact Before/After/Patch via GetWorkingCopyUpdateFile.
	afterRestore, err := cp.GetWorkingCopyUpdate(owner, read)
	require.NoError(t, err)
	assert.Equal(t, "needs_reconciliation", afterRestore.Status)
	require.NotNil(t, afterRestore.Reconciliation)
	assert.Equal(t, "changed_files", afterRestore.Reconciliation.Reason)
	require.NotNil(t, afterRestore.SetupSource)
	assert.True(t, afterRestore.SetupSource.StagedEdits)
	require.Len(t, afterRestore.SetupSource.Files, 1)
	assert.Equal(t, stagedFile, afterRestore.SetupSource.Files[0].Name)
	presentFileKey := afterRestore.SetupSource.Files[0].Key
	assert.NotEqual(t, missingFileKey, presentFileKey, "present-copy staged keys must not collide with missing-copy keys")

	detail, err := cp.GetWorkingCopyUpdateFile(owner, &genhighbay.GetWorkingCopyUpdateFilePayload{
		UpdateID: id, File: presentFileKey,
	})
	require.NoError(t, err)
	afterText, ok := detail.After.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, stagedBody, string(afterText))

	// 2. The earlier missing-copy key is refused now that the copy is present.
	_, err = cp.GetWorkingCopyUpdateFile(owner, &genhighbay.GetWorkingCopyUpdateFilePayload{
		UpdateID: id, File: missingFileKey,
	})
	assertRefused(t, err, "conflict")

	// 3. An unstaged working-tree edit does NOT invalidate the staged key and
	// does NOT expose working-tree bytes (the staged blob stays returned).
	const unstagedFile = "eval/unstaged_only.txt"
	writeWorkspaceFiles(t, copyDir, map[string]string{
		stagedFile:   "package eval\n// unstaged worktree edit\n",
		unstagedFile: "untracked secret\n",
	})
	stillDetail, err := cp.GetWorkingCopyUpdateFile(owner, &genhighbay.GetWorkingCopyUpdateFilePayload{
		UpdateID: id, File: presentFileKey,
	})
	require.NoError(t, err)
	stillText, ok := stillDetail.After.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, stagedBody, string(stillText), "staged reader must read only Git index blobs, never working-tree files")

	// 4. Staging another file invalidates the earlier present-copy key.
	productionBuildGit(t, copyDir, "add", "--", unstagedFile)
	_, err = cp.GetWorkingCopyUpdateFile(owner, &genhighbay.GetWorkingCopyUpdateFilePayload{
		UpdateID: id, File: presentFileKey,
	})
	assertRefused(t, err, "conflict")

	// 5. Locking the copy refuses staged reads (never widens to locked copies).
	productionBuildGit(t, workspace, "worktree", "lock", "--reason", "held", copyDir)
	lockedReview, err := cp.GetWorkingCopyUpdate(owner, read)
	require.NoError(t, err)
	assert.Equal(t, "registration_locked", lockedReview.Status)
	assert.Nil(t, lockedReview.SetupSource)
	productionBuildGit(t, workspace, "worktree", "unlock", copyDir)

	// 6. An index lock reports git_index_locked rather than false "no staged changes".
	gitDir := productionBuildGit(t, copyDir, "rev-parse", "--path-format=absolute", "--git-dir")
	lockPath := filepath.Join(gitDir, "index.lock")
	require.NoError(t, os.WriteFile(lockPath, []byte("lock"), 0o600))
	indexLocked, err := cp.GetWorkingCopyUpdate(owner, read)
	require.NoError(t, err)
	assert.Equal(t, "busy", indexLocked.Status)
	assert.Nil(t, indexLocked.SetupSource)
	require.NoError(t, os.Remove(lockPath))

	// 7. An unreadable index entry (git add -N intent-to-add) keeps
	// needs_reconciliation with nil SetupSource (never false StagedEdits=false).
	productionBuildGit(t, copyDir, "reset", "HEAD", "--", stagedFile, unstagedFile)
	const intentFile = "eval/intent.txt"
	writeWorkspaceFiles(t, copyDir, map[string]string{intentFile: "intent\n"})
	productionBuildGit(t, copyDir, "add", "-N", "--", intentFile)
	unreadable, err := cp.GetWorkingCopyUpdate(owner, read)
	require.NoError(t, err)
	assert.Equal(t, "needs_reconciliation", unreadable.Status)
	assert.Nil(t, unreadable.SetupSource, "unreadable index must not report SetupSource with StagedEdits=false")

	// 8. Removing intent-to-add leaves only unstaged/untracked changes ->
	// SetupSource is present with StagedEdits=false and empty Files.
	productionBuildGit(t, copyDir, "reset", "HEAD", "--", intentFile)
	unstagedOnly, err := cp.GetWorkingCopyUpdate(owner, read)
	require.NoError(t, err)
	assert.Equal(t, "needs_reconciliation", unstagedOnly.Status)
	require.NotNil(t, unstagedOnly.SetupSource)
	assert.False(t, unstagedOnly.SetupSource.StagedEdits)
	assert.Empty(t, unstagedOnly.SetupSource.Files)
}

// TestReconciliationRefusesAChangeWithoutAReason verifies that a changed copy
// without one of InspectCurrentCopy's reasons is an error, never a review
// that claims changed files.
func TestReconciliationRefusesAChangeWithoutAReason(t *testing.T) {
	rec, err := reconciliationFromCurrentCopy(testwriter.CurrentCopyObservation{State: testwriter.CurrentCopyChanged})
	assert.ErrorContains(t, err, "a change without a known reason (0)")
	assert.Nil(t, rec)
}
