// This file checks the owner's recovery actions for a saved update that
// predates proof of the Git registration.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/scaffold"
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

// TestLegacyCopyUpdateLeavesStagingWithGit checks that an unverifiable hold
// cannot run old Git actions. The owner can release a clean returned copy
// or, after ending its build, stop waiting for a genuinely absent copy.
func TestLegacyCopyUpdateLeavesStagingWithGit(t *testing.T) {
	for _, name := range []string{
		"surviving index and returned copy", "registration gone", "successor target", "recorded preparation on restart",
	} {
		t.Run(name, func(t *testing.T) {
			opts := Options{WorkspaceDir: t.TempDir(), CardsDir: t.TempDir()}
			cp := newBuildControlPlane(t, opts)
			tests := &standInCopy{check: accepting}
			cp.buildCopyFactory = func(context.Context, string, scaffold.Layout) (buildCopy, error) {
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
			resolve := func(action string) error {
				return cp.ResolveWorkingCopyUpdate(owner, &genhighbay.ResolveWorkingCopyUpdatePayload{
					UpdateID: id, Resolution: action,
				})
			}

			if name == "recorded preparation on restart" {
				original := filepath.Join(t.TempDir(), "original-tester")
				require.NoError(t, os.Rename(copy.Dir(), original))
				hold, err := cp.savedCopyUpdate(string(id))
				require.NoError(t, err)
				folder := prepareUnverifiedTestCopy(t, cp, hold)
				recorded, err := cp.savedCopyUpdate(string(id))
				require.NoError(t, err)
				legacy := saveLegacyCopyUpdate(t, cp, recorded, registration)

				review, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "registration_unverified", review.Status)
				assert.Nil(t, review.PreviousPreparation)
				before, err := cp.savedCopyUpdate(string(id))
				require.NoError(t, err)
				assert.Equal(t, legacy, before)
				require.NoError(t, cp.Close())
				cp = newBuildControlPlane(t, opts)

				review, err = cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "registration_unverified", review.Status)
				require.NotNil(t, review.PreviousPreparation)
				require.NotNil(t, review.PreviousPreparation.Folder)
				assert.Equal(t, folder, *review.PreviousPreparation.Folder)
				preparationID := review.PreviousPreparation.ID
				assert.Regexp(t, opIDPattern, preparationID)
				assertRefused(t, resolve("recreate"), "conflict")
				assertRefused(t, cp.RetryWorkingCopyRecreation(owner, &genhighbay.RetryWorkingCopyRecreationPayload{
					UpdateID: id, PreparationID: preparationID,
				}), "conflict")
				recovered, err := cp.savedCopyUpdate(string(id))
				require.NoError(t, err)
				legacy.PreparationToPreserve = string(preparationID)
				assert.Equal(t, legacy, recovered)

				require.NoError(t, cp.Close())
				cp = newBuildControlPlane(t, opts)
				review, err = cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				require.NotNil(t, review.PreviousPreparation)
				assert.Equal(t, preparationID, review.PreviousPreparation.ID)
				assertFileContent(t, filepath.Join(folder, unverifiedTestCopyFile), unverifiedTestCopyContents)
				assert.NoDirExists(t, copy.Dir())
				assert.NoFileExists(t, filepath.Join(registration, "highbay-registration-id"))

				require.NoError(t, os.Rename(original, copy.Dir()))
				review, err = cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "registration_unverified", review.Status)
				assertRefused(t, resolve("release"), "conflict")

				// A clean replacement may not see the old Git preparation.
				// Its absence from today's registration does not prove loss.
				productionBuildGit(t, workspace, "worktree", "move", copy.Dir(), original)
				productionBuildGit(t, original, "switch", "--detach", saved.Base)
				productionBuildGit(t, workspace, "worktree", "add", "--quiet", copy.Dir(), branch)
				review, err = cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "registration_unverified", review.Status)
				require.NotNil(t, review.PreviousPreparation)
				assert.Equal(t, preparationID, review.PreviousPreparation.ID)
				assert.Nil(t, review.PreviousPreparation.Folder)
				assertRefused(t, resolve("release"), "conflict")
				assertFileContent(t, filepath.Join(folder, unverifiedTestCopyFile), unverifiedTestCopyContents)
				assert.Equal(t, testsReported, mustOpenBuildFile(t, cp).TestWriter.State)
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

				// Also retain a pending successor report if one was already
				// present when the old saved state was read at startup.
				successor.TestWriter.State = testsReported
				successor.TestWriter.CoverageStatements = payload.CoverageStatements
				successor.ReportNumber = hold.ReportNumber
				saveProjectTargetFixture(t, cp, state)
				review, err = cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "registration_unverified", review.Status)
				assertRefused(t, resolve("release"), "conflict")
				stillPending := mustOpenBuildFile(t, cp)
				assert.Equal(t, target.ID, stillPending.newestAcceptedTarget().ID)
				assert.Equal(t, successor.TestWriter, stillPending.TestWriter)
				assert.Zero(t, tests.checked())
				return
			}

			if name == "registration gone" {
				// Only the clean fixture copy is removed. Its branch stays.
				productionBuildGit(t, workspace, "worktree", "remove", copy.Dir())
				review, err := cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "registration_gone", review.Status)
				assertRefused(t, resolve("release_deleted"), "conflict")
				_, err = cp.DropBuild(owner, &genhighbay.DropBuildPayload{
					ChangeID: saved.ChangeID, StartedAt: saved.StartedAt.UTC().Format(time.RFC3339Nano),
				})
				require.NoError(t, err)
				review, err = cp.GetWorkingCopyUpdate(owner, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_release_deleted", review.Status)
				require.NoError(t, resolve("release_deleted"))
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
			assert.Equal(t, "registration_changed", movedReview.Status)
			assertRefused(t, resolve("release_deleted"), "conflict")
			assert.Equal(t, index, productionBuildGit(t, moved, "ls-files", "--stage", "--", deletedCopyDraft))
			productionBuildGit(t, workspace, "worktree", "move", moved, copy.Dir())

			require.NoError(t, os.Rename(copy.Dir(), moved))
			heldRecord := readBuildFile(t, cp, saved.ChangeID)
			review, err := cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "registration_unverified", review.Status)
			assert.True(t, review.ComparisonAvailable)
			assert.Len(t, review.Files, 1)
			for _, action := range []string{"finish", "restore", "recreate", "release", "release_deleted"} {
				assertRefused(t, resolve(action), "conflict")
			}
			assert.Equal(t, heldRecord, readBuildFile(t, cp, saved.ChangeID))
			assert.Equal(t, index, productionBuildGit(t, workspace,
				"--git-dir="+registration, "--work-tree="+moved, "ls-files", "--stage", "--", deletedCopyDraft))
			assert.NoFileExists(t, filepath.Join(registration, "highbay-registration-id"))
			assert.NoDirExists(t, copy.Dir())

			require.NoError(t, os.Rename(moved, copy.Dir()))
			review, err = cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "registration_unverified", review.Status)
			assertRefused(t, resolve("release"), "conflict")
			assert.Equal(t, index, productionBuildGit(t, copy.Dir(), "ls-files", "--stage", "--", deletedCopyDraft))
			assertFileContent(t, filepath.Join(copy.Dir(), deletedCopyDraft), draft)

			// Preserve the staged fixture file independently before making
			// the returned copy clean. Release changes only the saved hold.
			preserved := filepath.Join(t.TempDir(), "staged-draft")
			require.NoError(t, os.Rename(filepath.Join(copy.Dir(), deletedCopyDraft), preserved))
			productionBuildGit(t, copy.Dir(), "restore", "--staged", "--", deletedCopyDraft)
			review, err = cp.GetWorkingCopyUpdate(owner, read)
			require.NoError(t, err)
			assert.Equal(t, "ready_to_release_report_again", review.Status)
			err = cp.inspectWorkingCopyUpdate(owner, string(id),
				func(ctx context.Context, wc testwriter.WorkingCopy, update workingCopyUpdate, observed copyUpdateObservation) error {
					// The owner moves the clean checkout to the proposed
					// commit after the request's first observation.
					productionBuildGit(t, copy.Dir(), "read-tree", "-m", "-u", saved.Base, next)
					productionBuildGit(t, workspace, "update-ref", "refs/heads/"+branch, next, saved.Base)
					return cp.resolveCopyUpdate(ctx, wc, update, observed, "release", nil)
				})
			assertRefused(t, err, "conflict")
			assert.Equal(t, testsReported, mustOpenBuildFile(t, cp).TestWriter.State)
			require.NoError(t, resolve("release"))
			overview, err := cp.GetWorkspace(owner)
			require.NoError(t, err)
			assert.Empty(t, overview.WorkingCopyUpdates)
			outcome := mustOpenBuildFile(t, cp).TestWriter
			assert.Equal(t, testsCouldNotRun, outcome.State)
			assert.Equal(t, payload.CoverageStatements, outcome.CoverageStatements)
			assert.Zero(t, tests.checked())
			assert.Equal(t, next, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
			assert.Empty(t, productionBuildGit(t, copy.Dir(), "status", "--porcelain"))
			assertFileContent(t, preserved, draft)
			assert.NoFileExists(t, filepath.Join(registration, "highbay-registration-id"))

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

// TestBuildSetupKeepsStagedWorkInAMissingCopy verifies that the owner's setup
// retry leaves a surviving Git index and an earlier preparation at the
// registered location, even when no saved working copy update holds it.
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
	assert.Contains(t, stopped.Reason, "Git still holds its registration and any staged changes")
	assert.NoDirExists(t, copy.Dir())
	currentIndex, err := os.ReadFile(filepath.Join(admin, "index"))
	require.NoError(t, err)
	assert.Equal(t, index, currentIndex)
	assertFileContent(t, draft, unverifiedTestCopyContents)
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
