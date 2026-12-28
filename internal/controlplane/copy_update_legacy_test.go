// This file checks the owner's recovery actions for a saved update that
// predates proof of the Git registration: deliberate restoration from current
// staging, actionable reconciliation states, explicit confirmation for earlier
// stopped attempts, and metadata-only release. It also checks what build
// setup says about a missing copy, with and without a review to offer.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// legacyReportCopy is a real Tester checkout and the report that requested
// a working-copy update. The test decides when to remove registration proof.
type legacyReportCopy struct {
	build        buildFile
	copy         testwriter.WorkingCopy
	registration string
	next         string
	update       workingCopyUpdate
	report       *genhighbay.ReportTestsFinishedPayload
}

// TestLegacyCopyUpdateLeavesStagingWithGit checks that a legacy hold refuses
// finish/restore of its historic update, offers deliberate restoration from
// current staging when missing, distinguishes actionable reconciliation
// reasons, un-traps older stopped attempts with explicit review_version
// confirmation, and performs metadata-only release.
func TestLegacyCopyUpdateLeavesStagingWithGit(t *testing.T) {
	for _, name := range []string{
		"surviving index, restore, and actionable reconciliation",
		"registration gone",
		"successor target",
		"recorded preparation on restart",
	} {
		t.Run(name, func(t *testing.T) {
			opts := Options{WorkspaceDir: t.TempDir(), CardsDir: t.TempDir()}
			cp := newBuildControlPlane(t, opts)
			tests := &standInCopy{check: accepting}
			cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) {
				return tests, nil
			}
			owner := asCaller("alice@example.com", CallerUser)
			tester := asCaller("alice@example.com", CallerTestWriter)
			fixture := newLegacyReportCopy(t, cp)
			workspace := cp.currentWorkspaceDir()
			saved, copy, registration, next := fixture.build, fixture.copy, fixture.registration, fixture.next
			payload := fixture.report
			branch := testwriter.TestsRole.Branch(saved.Number)
			if name != "recorded preparation on restart" {
				saveLegacyCopyUpdate(t, cp, fixture.update, registration)
			}
			id := genhighbay.WorkingCopyUpdateID(fixture.update.ID)
			read := &genhighbay.GetWorkingCopyUpdatePayload{UpdateID: id}
			resolve := func(action string, version genhighbay.WorkingCopyReviewVersion) error {
				return cp.ResolveWorkingCopyUpdate(owner, &genhighbay.ResolveWorkingCopyUpdatePayload{
					UpdateID: id, Resolution: action, ReviewVersion: version,
				})
			}

			if name == "recorded preparation on restart" {
				original := filepath.Join(t.TempDir(), "original-tester")
				require.NoError(t, os.Rename(copy.Dir(), original))
				hold, err := cp.savedCopyUpdate(string(id))
				require.NoError(t, err)
				// Simulate a pre-unification saved Recreation folder in the registration.
				stageName := "highbay-recreate-legacy01"
				folder := filepath.Join(registration, stageName)
				require.NoError(t, os.Mkdir(folder, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(folder, unverifiedTestCopyFile),
					[]byte(unverifiedTestCopyContents), 0o600))
				stageID, err := testwriter.InspectMissingCopy(t.Context(), workspace, testwriter.TestsRole)
				require.NoError(t, err)
				require.Equal(t, testwriter.MissingCopyRecreatable, stageID.State)
				recorded := hold
				// The recorded preparation can have the deleted checkout's old numbers.
				recorded.Recreation = testwriter.CopyRecreation{Stage: stageName, Folder: hold.Advance.Folder}
				require.NoError(t, cp.saveCopyRecreation(t.Context(), hold, recorded))
				legacy := saveLegacyCopyUpdate(t, cp, recorded, registration)

				review, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_recreate", review.Status)
				assert.Nil(t, review.PreviousPreparation)
				before, err := cp.savedCopyUpdate(string(id))
				require.NoError(t, err)
				assert.Equal(t, legacy, before)
				require.NoError(t, cp.Close())
				cp = newBuildControlPlane(t, opts)

				// Restart assigns a review ID and exposes the located folder.
				review, err = cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_recreate", review.Status)
				require.NotNil(t, review.PreviousPreparation)
				require.NotNil(t, review.PreviousPreparation.Folder)
				assert.Equal(t, folder, *review.PreviousPreparation.Folder)
				preparationID := review.PreviousPreparation.ID
				assert.Regexp(t, opIDPattern, preparationID)
				assertRefused(t, resolve("finish", review.ReviewVersion), "conflict")
				assertRefused(t, resolve("restore", review.ReviewVersion), "conflict")
				recovered, err := cp.savedCopyUpdate(string(id))
				require.NoError(t, err)
				legacy.PreparationToPreserve = string(preparationID)
				assert.Equal(t, legacy, recovered)

				// A second restart keeps the same preparation ID and folder untouched.
				require.NoError(t, cp.Close())
				cp = newBuildControlPlane(t, opts)
				review, err = cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				require.NotNil(t, review.PreviousPreparation)
				assert.Equal(t, preparationID, review.PreviousPreparation.ID)
				assertFileContent(t, filepath.Join(folder, unverifiedTestCopyFile), unverifiedTestCopyContents)
				assert.NoDirExists(t, copy.Dir())
				assert.NoFileExists(t, filepath.Join(registration, "highbay-registration-id"))

				// Returning the clean folder unlocks metadata-only release with
				// review_version binding the located earlier folder.
				require.NoError(t, os.Rename(original, copy.Dir()))
				locatedReview, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_release_report_again", locatedReview.Status)
				require.NotNil(t, locatedReview.PreviousPreparation)
				require.NotNil(t, locatedReview.PreviousPreparation.Folder)
				assert.Equal(t, folder, *locatedReview.PreviousPreparation.Folder)

				// Replacing the worktree hides the old registration folder:
				// review_version MUST change so the earlier version is refused!
				productionBuildGit(t, workspace, "worktree", "move", copy.Dir(), original)
				productionBuildGit(t, original, "switch", "--detach", saved.Base)
				productionBuildGit(t, workspace, "worktree", "add", "--quiet", copy.Dir(), branch)
				assertRefused(t, resolve("release", locatedReview.ReviewVersion), "conflict")

				unlocatedReview, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_release_report_again", unlocatedReview.Status)
				require.NotNil(t, unlocatedReview.PreviousPreparation)
				assert.Equal(t, preparationID, unlocatedReview.PreviousPreparation.ID)
				assert.Nil(t, unlocatedReview.PreviousPreparation.Folder)
				assert.NotEqual(t, locatedReview.ReviewVersion, unlocatedReview.ReviewVersion)

				// Confirming with the fresh unlocated review_version releases
				// metadata-only, settles the exact pending report, and leaves
				// the earlier folder completely untouched on disk.
				require.NoError(t, resolve("release", unlocatedReview.ReviewVersion))
				assertFileContent(t, filepath.Join(folder, unverifiedTestCopyFile), unverifiedTestCopyContents)
				outcome := mustOpenBuildFile(t, cp).TestWriter
				assert.Equal(t, testsReadyToResubmit, outcome.State)
				assert.False(t, outcome.Read, "the Tester is woken for the reissued assignment")
				assert.Equal(t, payload.CoverageStatements, outcome.CoverageStatements)
				overview, err := cp.GetWorkspace(owner)
				require.NoError(t, err)
				assert.Empty(t, overview.WorkingCopyUpdates)
				return
			}

			if name == "successor target" {
				hold, err := cp.savedCopyUpdate(string(id))
				require.NoError(t, err)
				successor := mustOpenBuildFile(t, cp)
				target := successor.Targets[0]
				target.ID, err = newStudioAttemptID()
				require.NoError(t, err)
				successor.Targets = append(successor.Targets, target)
				successor.TestWriter, successor.ReportNumber = testWriterAssignment{State: testsAssigned, Read: true}, 0
				state := projectBuilds{Current: &successor, CopyUpdates: []workingCopyUpdate{hold}}
				saveProjectTargetFixture(t, cp, state)

				review, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_release", review.Status)
				_, err = cp.ReportTestsFinished(tester, payload)
				assertRefused(t, err, "working_copy_busy")
				assert.Equal(t, 0, mustOpenBuildFile(t, cp).ReportNumber)

				// A pending report on a different target must never be settled
				// by releasing this earlier hold; it reports different_report.
				successor.TestWriter.State = testsReported
				successor.TestWriter.CoverageStatements = payload.CoverageStatements
				successor.ReportNumber = hold.ReportNumber
				saveProjectTargetFixture(t, cp, state)
				review, err = cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "needs_reconciliation", review.Status)
				require.NotNil(t, review.Reconciliation)
				assert.Equal(t, "different_report", review.Reconciliation.Reason)
				assertRefused(t, resolve("release", review.ReviewVersion), "conflict")
				stillPending := mustOpenBuildFile(t, cp)
				assert.Equal(t, target.ID, stillPending.newestAcceptedTarget().ID)
				assert.Equal(t, successor.TestWriter, stillPending.TestWriter)
				assert.Zero(t, tests.checked())
				return
			}

			if name == "registration gone" {
				productionBuildGit(t, workspace, "worktree", "remove", copy.Dir())
				review, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "registration_gone", review.Status)
				assertRefused(t, resolve("release_deleted", review.ReviewVersion), "conflict")
				_, err = cp.DropBuild(owner, &genhighbay.DropBuildPayload{
					ChangeID: saved.ChangeID, StartedAt: saved.StartedAt.UTC().Format(time.RFC3339Nano),
				})
				require.NoError(t, err)
				review, err = cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_release_deleted", review.Status)
				require.NoError(t, resolve("release_deleted", review.ReviewVersion))
				overview, err := cp.GetWorkspace(owner)
				require.NoError(t, err)
				assert.Empty(t, overview.WorkingCopyUpdates)
				assert.Empty(t, overview.OpenBuild)
				assert.NoDirExists(t, copy.Dir())
				assert.Equal(t, saved.Base, productionBuildGit(t, workspace, "rev-parse", branch))
				assert.Zero(t, tests.checked())
				return
			}

			const draft = "package eval\n// owner staged draft\n"
			writeWorkspaceFiles(t, copy.Dir(), map[string]string{deletedCopyDraft: draft})
			productionBuildGit(t, copy.Dir(), "add", "--", deletedCopyDraft)
			index := productionBuildGit(t, copy.Dir(), "ls-files", "--stage", "--", deletedCopyDraft)
			moved := filepath.Join(t.TempDir(), "original-tester")
			productionBuildGit(t, workspace, "worktree", "move", copy.Dir(), moved)
			movedReview, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "branch_in_use", movedReview.Status)
			require.NotNil(t, movedReview.BranchInUseReason)
			assert.Contains(t, *movedReview.BranchInUseReason, branch)
			assert.Contains(t, *movedReview.BranchInUseReason, moved)
			assert.NotContains(t, *movedReview.BranchInUseReason, "Freeing a reserved branch held by an external working copy")
			assertRefused(t, resolve("release_deleted", movedReview.ReviewVersion), "conflict")
			assert.Equal(t, index, productionBuildGit(t, moved, "ls-files", "--stage", "--", deletedCopyDraft))
			productionBuildGit(t, workspace, "worktree", "move", moved, copy.Dir())

			// Missing folder with surviving Git registration offers deliberate
			// restoration from current staging alongside the earlier diff.
			require.NoError(t, os.Rename(copy.Dir(), moved))
			heldRecord := readBuildFile(t, cp, saved.ChangeID)
			review, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "ready_to_recreate", review.Status)
			assert.True(t, review.ComparisonAvailable)
			assert.Len(t, review.Files, 1)
			require.NotNil(t, review.SetupSource)
			assert.True(t, review.SetupSource.StagedEdits)
			require.Len(t, review.SetupSource.Files, 1)
			assert.Equal(t, deletedCopyDraft, review.SetupSource.Files[0].Name)
			stagedDetail, err := cp.GetWorkingCopyUpdateFile(owner, &genhighbay.GetWorkingCopyUpdateFilePayload{
				UpdateID: id, File: review.SetupSource.Files[0].Key,
			})
			require.NoError(t, err)
			stagedText, ok := stagedDetail.After.Content.AsText()
			require.True(t, ok)
			assert.Equal(t, draft, string(stagedText))
			for _, action := range []string{"finish", "restore", "release", "release_deleted"} {
				assertRefused(t, resolve(action, review.ReviewVersion), "conflict")
			}
			assert.Equal(t, heldRecord, readBuildFile(t, cp, saved.ChangeID))
			assert.NoFileExists(t, filepath.Join(registration, "highbay-registration-id"))

			// Restoring from current staging installs the staged files and
			// keeps the legacy hold open (outcome "held") without writing an ID
			// or rebinding Advance.Folder.
			beforeRestore, err := cp.savedCopyUpdate(string(id))
			require.NoError(t, err)
			require.NoError(t, os.RemoveAll(moved))
			restored, err := cp.RestoreMissingWorkingCopy(owner, &genhighbay.RestoreMissingWorkingCopyPayload{
				UpdateID: id, ReviewVersion: review.ReviewVersion,
			})
			require.NoError(t, err)
			assert.Equal(t, "held", restored.Outcome)
			assertFileContent(t, filepath.Join(copy.Dir(), deletedCopyDraft), draft)
			assert.NoFileExists(t, filepath.Join(registration, "highbay-registration-id"))
			afterRestore, err := cp.savedCopyUpdate(string(id))
			require.NoError(t, err)
			assert.Equal(t, beforeRestore.Advance.Folder, afterRestore.Advance.Folder, "legacy hold must never rebind Advance.Folder")

			// Now exercise every actionable reconciliation state on the present copy:
			// 1. Staged / changed files.
			dirtyReview, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "needs_reconciliation", dirtyReview.Status)
			require.NotNil(t, dirtyReview.Reconciliation)
			assert.Equal(t, "changed_files", dirtyReview.Reconciliation.Reason)
			assert.Equal(t, []string{deletedCopyDraft}, dirtyReview.Reconciliation.Paths)
			assertRefused(t, resolve("release", dirtyReview.ReviewVersion), "conflict")

			// Preserve the staged fixture file, then clean the index.
			preserved := filepath.Join(t.TempDir(), "staged-draft")
			require.NoError(t, os.Rename(filepath.Join(copy.Dir(), deletedCopyDraft), preserved))
			productionBuildGit(t, copy.Dir(), "restore", "--staged", "--", deletedCopyDraft)

			// 2. Detached HEAD -> unkept_commit.
			productionBuildGit(t, copy.Dir(), "switch", "--detach", saved.Base)
			detachedReview, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "needs_reconciliation", detachedReview.Status)
			require.NotNil(t, detachedReview.Reconciliation)
			assert.Equal(t, "unkept_commit", detachedReview.Reconciliation.Reason)

			// 3. Clean on another local branch during active build -> other_branch.
			productionBuildGit(t, copy.Dir(), "switch", "-c", "other-local-branch", saved.Base)
			otherBranchReview, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "needs_reconciliation", otherBranchReview.Status)
			require.NotNil(t, otherBranchReview.Reconciliation)
			assert.Equal(t, "other_branch", otherBranchReview.Reconciliation.Reason)
			require.NotNil(t, otherBranchReview.Reconciliation.Branch)
			assert.Equal(t, "other-local-branch", *otherBranchReview.Reconciliation.Branch)

			// 4. Clean on recorded branch with later commits during active build -> later_commits.
			productionBuildGit(t, copy.Dir(), "switch", branch)
			writeWorkspaceFiles(t, copy.Dir(), map[string]string{"later.txt": "later\n"})
			productionBuildGit(t, copy.Dir(), "add", "--", "later.txt")
			productionBuildGit(t, copy.Dir(), "commit", "-m", "Later commit")
			laterReview, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "needs_reconciliation", laterReview.Status)
			require.NotNil(t, laterReview.Reconciliation)
			assert.Equal(t, "later_commits", laterReview.Reconciliation.Reason)
			require.NotNil(t, laterReview.Reconciliation.Branch)
			assert.Equal(t, branch, *laterReview.Reconciliation.Branch)

			// 5. Clean on recorded branch with unrelated commit -> unrelated_commits.
			productionBuildGit(t, copy.Dir(), "checkout", "--orphan", "unrelated-tmp")
			productionBuildGit(t, copy.Dir(), "rm", "-rf", ".")
			writeWorkspaceFiles(t, copy.Dir(), map[string]string{"orphan.txt": "orphan\n"})
			productionBuildGit(t, copy.Dir(), "add", "--", "orphan.txt")
			productionBuildGit(t, copy.Dir(), "commit", "-m", "Unrelated history")
			orphanTip := productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD")
			productionBuildGit(t, copy.Dir(), "switch", branch)
			productionBuildGit(t, copy.Dir(), "reset", "--hard", orphanTip)
			unrelatedReview, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "needs_reconciliation", unrelatedReview.Status)
			require.NotNil(t, unrelatedReview.Reconciliation)
			assert.Equal(t, "unrelated_commits", unrelatedReview.Reconciliation.Reason)

			// 6. Clean at recorded commit -> ready_to_release_report_again.
			productionBuildGit(t, copy.Dir(), "reset", "--hard", saved.Base)
			review, err = cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "ready_to_release_report_again", review.Status)

			// Moving the clean checkout to next changes review_version so the
			// earlier version is refused with conflict.
			productionBuildGit(t, copy.Dir(), "read-tree", "-m", "-u", saved.Base, next)
			productionBuildGit(t, workspace, "update-ref", "refs/heads/"+branch, next, saved.Base)
			assertRefused(t, resolve("release", review.ReviewVersion), "conflict")
			assert.Equal(t, testsReported, mustOpenBuildFile(t, cp).TestWriter.State)

			// Re-reading at next gives a fresh review_version that releases
			// metadata-only and settles only this exact pending report.
			freshReview, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "ready_to_release_report_again", freshReview.Status)
			require.NoError(t, resolve("release", freshReview.ReviewVersion))
			overview, err := cp.GetWorkspace(owner)
			require.NoError(t, err)
			assert.Empty(t, overview.WorkingCopyUpdates)
			outcome := mustOpenBuildFile(t, cp).TestWriter
			assert.Equal(t, testsReadyToResubmit, outcome.State)
			assert.Equal(t, payload.CoverageStatements, outcome.CoverageStatements)
			released, ok := mustStartedBuild(t, cp, owner, saved.ChangeID).TestWriter.Tests.AsCouldNotRun()
			require.True(t, ok)
			assert.Contains(t, released.Reason, "without proof that it was the original working copy")
			assert.Equal(t, nextActorTestWriter, released.NextActor)
			assert.Zero(t, tests.checked())
			assert.Equal(t, next, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
			assert.Empty(t, productionBuildGit(t, copy.Dir(), "status", "--porcelain"))
			assertFileContent(t, preserved, draft)
			assert.NoFileExists(t, filepath.Join(registration, "highbay-registration-id"))

			// The old report is refused until the Tester reads the
			// assignment the release gave it again.
			_, err = cp.ReportTestsFinished(tester, payload)
			assertRefused(t, err, "assignment_unread")
			reissued, err := cp.GetTestWriterAssignment(tester)
			require.NoError(t, err)
			_, ok = reissued.Work.AsAssigned()
			require.True(t, ok, "the release gives the Tester its assignment again")
			cp.workingCopyTurn <- struct{}{}
			defer func() { <-cp.workingCopyTurn }()
			_, err = cp.ReportTestsFinished(tester, payload)
			require.NoError(t, err)
			fresh := mustOpenBuildFile(t, cp)
			assert.Equal(t, testsReported, fresh.TestWriter.State)
			assert.Equal(t, fixture.update.ReportNumber+1, fresh.ReportNumber)
		})
	}
}

// TestBuildSetupKeepsStagedWorkInAMissingCopy verifies that build setup stops
// with a reviewable CopyOffer while leaving the surviving Git index and any
// earlier preparation folder intact.
func TestBuildSetupKeepsStagedWorkInAMissingCopy(t *testing.T) {
	cp := newBuildControlPlane(t, Options{})
	ctx := asCaller("alice@example.com", CallerUser)
	card := buildableChange(t, cp, "chg")
	build := numberedTargetFixture(t, cp, card, 1)
	base := writeAssignmentInventoryFixture(t, cp, build.Base, shopInventoryFixture)
	build.BaseCommits[0], build.Targets[0].BaseCommit = base, base
	build.TargetSetup = buildTargetSetup{State: "stopped", Step: "prepare_workers", Reason: "Setup was interrupted."}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})

	workspace := cp.currentWorkspaceDir()
	role := testwriter.TestsRole
	copy, err := testwriter.MakeCopy(t.Context(), workspace, role, role.Branch(build.Number), base)
	require.NoError(t, err)
	writeWorkspaceFiles(t, copy.Dir(), map[string]string{deletedCopyDraft: "package eval\n// keep this staged file\n"})
	productionBuildGit(t, copy.Dir(), "add", "--", deletedCopyDraft)
	admin := productionBuildGit(t, copy.Dir(), "rev-parse", "--path-format=absolute", "--git-dir")
	index, err := os.ReadFile(filepath.Join(admin, "index"))
	require.NoError(t, err)
	prepared := filepath.Join(admin, "highbay-recreate-earlier")
	require.NoError(t, os.Mkdir(prepared, 0o700))
	draft := filepath.Join(prepared, unverifiedTestCopyFile)
	require.NoError(t, os.WriteFile(draft, []byte(unverifiedTestCopyContents), 0o600))
	require.NoError(t, os.Rename(copy.Dir(), filepath.Join(t.TempDir(), "moved-tester")))

	result, err := cp.FinishBuildSetup(ctx, &genhighbay.FinishBuildSetupPayload{
		TargetID: genhighbay.BuildTargetID(build.Targets[0].ID),
	})
	require.NoError(t, err)
	stopped, ok := result.Setup.Progress.AsStopped()
	require.True(t, ok)
	assert.Equal(t, "prepare_workers", stopped.Step)
	assert.Contains(t, stopped.Reason, "Git still has its registration")
	assert.NoDirExists(t, copy.Dir())
	currentIndex, err := os.ReadFile(filepath.Join(admin, "index"))
	require.NoError(t, err)
	assert.Equal(t, index, currentIndex)
	assertFileContent(t, draft, unverifiedTestCopyContents)

	overview, err := cp.GetWorkspace(ctx)
	require.NoError(t, err)
	require.Len(t, overview.WorkingCopyUpdates, 1)
	subject, ok := overview.WorkingCopyUpdates[0].Subject.AsMissingSetupCopy()
	require.True(t, ok)
	assert.Equal(t, "offered", subject.State)
}

// TestBuildSetupNamesWhyAMissingCopyHasNoReview verifies that when Highbay
// cannot check a missing copy's Git registration, the first setup and a
// later target's setup both give the owner one step without the check's
// error, offer no review, keep that error on the check's span only, and keep
// MakeCopy's refusal for their callers.
func TestBuildSetupNamesWhyAMissingCopyHasNoReview(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	cp := newBuildControlPlane(t, Options{TracerProvider: tracer})
	ctx := asCaller("alice@example.com", CallerUser)
	card := buildableChange(t, cp, "chg")
	build := numberedTargetFixture(t, cp, card, 1)
	base := writeAssignmentInventoryFixture(t, cp, build.Base, shopInventoryFixture)
	build.BaseCommits[0], build.Targets[0].BaseCommit = base, base
	build.TargetSetup = buildTargetSetup{State: "stopped", Step: "prepare_workers", Reason: "Setup was interrupted."}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})

	workspace := cp.currentWorkspaceDir()
	role := testwriter.TestsRole
	copy, err := testwriter.MakeCopy(t.Context(), workspace, role, role.Branch(build.Number), base)
	require.NoError(t, err)
	// A folder in place of the registration's index fails the inspection's
	// read of it, while MakeCopy still finds the registration.
	admin := productionBuildGit(t, copy.Dir(), "rev-parse", "--path-format=absolute", "--git-dir")
	index := filepath.Join(admin, "index")
	require.NoError(t, os.Remove(index))
	require.NoError(t, os.Mkdir(index, 0o700))
	require.NoError(t, os.Rename(copy.Dir(), filepath.Join(t.TempDir(), "moved-tester")))
	const reason = "Highbay couldn't check the Tester's working copy at .highbay-tests. " +
		"Check that Highbay can read the project and its Git files, then choose Retry build setup."
	// assertInspections checks that each inspection so far kept its error.
	assertInspections := func(count int) {
		t.Helper()
		inspected := endedSpansByName(spans, "highbay.controlplane.missing_working_copy.inspect")
		if assert.Len(t, inspected, count) {
			for _, span := range inspected {
				assert.Equal(t, codes.Error, span.Status().Code)
				assert.Contains(t, strings.Join(exceptionMessages(span), "\n"), "read the working copy's index: read ")
			}
		}
	}

	result, err := cp.FinishBuildSetup(ctx, &genhighbay.FinishBuildSetupPayload{
		TargetID: genhighbay.BuildTargetID(build.Targets[0].ID),
	})
	require.NoError(t, err)
	stopped, ok := result.Setup.Progress.AsStopped()
	require.True(t, ok)
	assert.Equal(t, "prepare_workers", stopped.Step)
	assert.Equal(t, reason, stopped.Reason)
	overview, err := cp.GetWorkspace(ctx)
	require.NoError(t, err)
	assert.Empty(t, overview.WorkingCopyUpdates)
	assertInspections(1)

	release, err := cp.holdTargetCopies(t.Context())
	require.NoError(t, err)
	_, err = cp.preparePublishedTargetFolders(ctx, build, nil, workspace, "", base)
	release()
	require.ErrorIs(t, err, testwriter.ErrFolderInUse)
	assert.EqualError(t, err, "prepare the Tester's working copy: "+reason)
	var failure *setupCopyFailure
	assert.NotErrorAs(t, err, &failure)
	assertInspections(2)
}

// newLegacyReportCopy prepares the older comparison against real commits and
// admits the exact pending report while keeping the checker out of its copy.
func newLegacyReportCopy(t *testing.T, cp *ControlPlane) legacyReportCopy {
	t.Helper()
	workspace := cp.currentWorkspaceDir()
	card := buildableChange(t, cp, "chg")
	saved := numberedTargetFixture(t, cp, card, 1)
	base := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	saved.Base, saved.BaseCommits[0], saved.Targets[0].BaseCommit = base, base, base
	saved.TestWriter.Read = true
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	payload := testerConfirmationReport(t, cp, card.RequestRevision)

	branch := testwriter.TestsRole.Branch(saved.Number)
	copy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.TestsRole, branch, saved.Base)
	require.NoError(t, err)
	registration := productionBuildGit(t, copy.Dir(), "rev-parse", "--path-format=absolute", "--git-dir")
	productionBuildGit(t, workspace, "switch", "-c", "proposed-update", saved.Base)
	writeWorkspaceFiles(t, workspace, map[string]string{deletedCopyAffected: "package shipping\n"})
	productionBuildGit(t, workspace, "add", "--", deletedCopyAffected)
	productionBuildGit(t, workspace, "commit", "-m", "Add Shipping")
	next := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", saved.Targets[0].ProjectBranch)

	cp.workingCopyTurn <- struct{}{}
	defer func() { <-cp.workingCopyTurn }()
	_, err = cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), payload)
	require.NoError(t, err)
	reported := mustOpenBuildFile(t, cp)
	journal := cp.copyJournal(reported, testerCopySlot)
	advance, err := copy.BeginCopyAdvance(t.Context(), branch, saved.Base, next, journal)
	require.NoError(t, err)
	require.NotEmpty(t, advance.RegistrationID)
	return legacyReportCopy{
		build: saved, copy: copy, registration: registration, next: next,
		update: journal.update, report: payload,
	}
}

// saveLegacyCopyUpdate puts a fixture in its pre-upgrade shape and removes the
// ID file created while setting up that fixture.
func saveLegacyCopyUpdate(t *testing.T, cp *ControlPlane, update workingCopyUpdate, registration string) workingCopyUpdate {
	t.Helper()
	legacy := update
	legacy.Advance.RegistrationID = ""
	require.NoError(t, cp.saveCopyRecreation(t.Context(), update, legacy))
	require.NoError(t, os.Remove(filepath.Join(registration, "highbay-registration-id")))
	return legacy
}
