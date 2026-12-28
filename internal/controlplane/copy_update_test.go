// This file exercises a recorded checkout update across server restart, a
// held Tester report, and a dropped Build.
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
	"github.com/goadesign/highbay/internal/testwriter"
)

// testCopyJournal lets the lower-level carry test supply a Git-only journal.
type testCopyJournal struct{}

// dropDuringCopyAdvance drops the real Build after Git installs the files,
// before the real journal gets permission to move the branch.
type dropDuringCopyAdvance struct {
	*workingCopyJournal
	drop func()
}

const (
	// deletedCopyDraft is staged only in the disposable Tester copy.
	deletedCopyDraft = "eval/deleted_copy_draft_test.go"
	// deletedCopyAffected exists only in the interrupted update's new tree.
	deletedCopyAffected = "services/shipping/service.go"
	// unverifiedTestCopyFile represents material whose origin Highbay cannot
	// establish after an interrupted preparation in a disposable fixture.
	unverifiedTestCopyFile = "unexpected-editor-file"
	// unverifiedTestCopyContents must survive both refusal and fresh retry.
	unverifiedTestCopyContents = "keep the earlier preparation\n"
)

func (j dropDuringCopyAdvance) SetBranch(ctx context.Context, set func() error) error {
	j.drop()
	return j.workingCopyJournal.SetBranch(ctx, set)
}

// TestInterruptedTesterCopyUpdateKeepsItsReport exercises a crash and a real
// Drop after Git installs the new tree but before the ref can move. The
// report waits through the interrupted update; once the update finishes, the
// restarted server, which holds no copy for that report, saves could_not_run.
func TestInterruptedTesterCopyUpdateKeepsItsReport(t *testing.T) {
	for _, name := range []string{
		"finish current report",
		"restore dropped update",
		"drop during live update",
		"release coherent copy",
		"reopen recreated folder",
		"retry unverified preparation",
	} {
		t.Run(name, func(t *testing.T) {
			const shipping = "services/shipping/service.go"
			const draft = "eval/handwritten_test.go"
			const retired = "retired.txt"
			const link = "sample-link"
			const ignored = "local-notes.txt"
			const owner = "alice@example.com"
			team := &TeamBinding{Owner: owner, Service: &teamServiceFixture{
				snapshot: genhighbay.TeamSnapshot{Team: "test-team", Roles: []*genhighbay.TeamRoleState{{
					Role: "test_writer", Handle: "tester", Availability: "stopped", Assignment: "nothing_owed",
				}}},
			}}
			opts := Options{WorkspaceDir: t.TempDir(), CardsDir: t.TempDir(), Team: team}
			cp := newBuildControlPlane(t, opts)
			tests := &standInCopy{check: accepting}
			openTests := func(context.Context, string) (buildCopy, error) { return tests, nil }
			cp.buildCopyFactory = openTests
			user := asCaller(owner, CallerUser)
			card := buildableChange(t, cp, "chg")
			saved := numberedTargetFixture(t, cp, card, 1)
			old := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
			branch := testwriter.TestsRole.Branch(saved.Number)
			workspace := cp.currentWorkspaceDir()
			productionBuildGit(t, workspace, "switch", "-c", "before-update", old)
			writeWorkspaceFiles(t, workspace, map[string]string{
				retired: "old tracked file\n", ".gitignore": "/" + ignored + "\n/" + retired + "\n",
			})
			productionBuildGit(t, workspace, "add", "-f", "--", retired, ".gitignore")
			productionBuildGit(t, workspace, "commit", "-m", "Prepare paths for comparison")
			old = productionBuildGit(t, workspace, "rev-parse", "HEAD")
			saved.BaseCommits[0], saved.Targets[0].BaseCommit = old, old
			copy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.TestsRole, branch, old)
			require.NoError(t, err)
			productionBuildGit(t, workspace, "switch", "-c", "next-base", old)
			writeWorkspaceFiles(t, workspace, map[string]string{shipping: "package shipping\n"})
			require.NoError(t, os.Symlink(retired, filepath.Join(workspace, link)))
			productionBuildGit(t, workspace, "rm", "--", retired)
			productionBuildGit(t, workspace, "add", "--", shipping, link)
			productionBuildGit(t, workspace, "commit", "-m", "Add Shipping")
			next := productionBuildGit(t, workspace, "rev-parse", "HEAD")
			productionBuildGit(t, workspace, "switch", saved.Targets[0].ProjectBranch)
			target := saved.Targets[0]
			target.ID, err = newStudioAttemptID()
			require.NoError(t, err)
			target.BaseCommit = next
			saved.Targets = append(saved.Targets, target)
			saved.TestWriter.State, saved.TestWriter.Read, saved.ReportNumber = testsReported, true, 1

			cp.workingCopyTurn <- struct{}{}
			saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
			writeWorkspaceFiles(t, copy.Dir(), map[string]string{
				draft: "package eval\n// staged\n", ignored: "owner's ignored notes\n",
			})
			productionBuildGit(t, copy.Dir(), "add", "--", draft)
			writeWorkspaceFiles(t, copy.Dir(), map[string]string{draft: "package eval\n// editor draft\n"})
			drop := func() {
				_, err := cp.DropBuild(user, &genhighbay.DropBuildPayload{
					ChangeID: saved.ChangeID, StartedAt: saved.StartedAt.UTC().Format(time.RFC3339Nano),
				})
				require.NoError(t, err)
			}
			if name == "drop during live update" {
				journal := dropDuringCopyAdvance{cp.copyJournal(saved, testerCopySlot), func() {
					assertFileContent(t, filepath.Join(copy.Dir(), shipping), "package shipping\n")
					drop()
				}}
				_, err := carryTesterWork(t.Context(), copy, workspace, saved, journal)
				<-cp.workingCopyTurn
				require.ErrorIs(t, err, testwriter.ErrCopyAdvanceObsolete)
				assert.NotErrorIs(t, err, testwriter.ErrCopyAdvanceInterrupted)
				overview, err := cp.GetWorkspace(user)
				require.NoError(t, err)
				assert.Empty(t, overview.WorkingCopyUpdates)
				assert.Nil(t, overview.OpenBuild)
				assert.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
				assert.NoFileExists(t, filepath.Join(copy.Dir(), shipping))
				assert.Empty(t, productionBuildGit(t, copy.Dir(), "ls-files", "--", shipping))
				assertFileContent(t, filepath.Join(copy.Dir(), retired), "old tracked file\n")
				assertFileContent(t, filepath.Join(copy.Dir(), draft), "package eval\n// editor draft\n")
				assert.Contains(t, productionBuildGit(t, copy.Dir(), "show", ":"+draft), "// staged")
				assert.Zero(t, tests.checked())
				return
			}

			journal := cp.copyJournal(saved, testerCopySlot)
			_, err = copy.BeginCopyAdvance(t.Context(), branch, old, next, journal)
			require.NoError(t, err)
			if name != "release coherent copy" {
				productionBuildGit(t, copy.Dir(), "read-tree", "-m", "-u", old, next)
			}
			<-cp.workingCopyTurn
			if name == "reopen recreated folder" || name == "retry unverified preparation" {
				drop()
				require.NoError(t, os.RemoveAll(copy.Dir()))
			}
			require.NoError(t, cp.Close())

			cp = newBuildControlPlane(t, opts)
			cp.buildCopyFactory = openTests
			assert.Empty(t, newReportChecker(cp).reported(t.Context()))
			assert.Zero(t, tests.checked())
			overview, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.Nil(t, overview.TesterCheckRecovery, "no Go commands were admitted")
			require.Len(t, overview.WorkingCopyUpdates, 1)
			update := overview.WorkingCopyUpdates[0]
			assert.Equal(t, genhighbay.WorkingCopyUpdateID(journal.update.ID), update.ID)
			read := &genhighbay.GetWorkingCopyUpdatePayload{UpdateID: update.ID}
			resolve := func(resolution string, version genhighbay.WorkingCopyReviewVersion) error {
				return cp.ResolveWorkingCopyUpdate(user, &genhighbay.ResolveWorkingCopyUpdatePayload{
					UpdateID: update.ID, Resolution: resolution, ReviewVersion: version,
				})
			}

			if name == "retry unverified preparation" {
				beforePrepReview, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_recreate", beforePrepReview.Status)
				require.NotNil(t, beforePrepReview.SetupSource)
				assert.True(t, beforePrepReview.SetupSource.StagedEdits)

				recorded, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				previousFolder := prepareUnverifiedTestCopy(t, cp, recorded)
				// A stale review_version captured before the stopped attempt is refused.
				_, err = cp.RestoreMissingWorkingCopy(user, &genhighbay.RestoreMissingWorkingCopyPayload{
					UpdateID: update.ID, ReviewVersion: beforePrepReview.ReviewVersion,
				})
				assertRefused(t, err, "conflict")
				assertFileContent(t, filepath.Join(previousFolder, unverifiedTestCopyFile), unverifiedTestCopyContents)

				// Restarting reconciles the unpublished preparation into PreviousPreparation.
				require.NoError(t, cp.Close())
				cp = newBuildControlPlane(t, opts)
				cp.buildCopyFactory = openTests
				refused, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				require.NotEmpty(t, refused.PreparationToPreserve)

				attempt, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_recreate", attempt.Status)
				require.NotNil(t, attempt.PreviousPreparation)
				require.NotNil(t, attempt.PreviousPreparation.Folder)
				assert.Equal(t, previousFolder, *attempt.PreviousPreparation.Folder)
				assert.Equal(t, refused.PreparationToPreserve, string(attempt.PreviousPreparation.ID))
				worker := asCaller(owner, CallerTestWriter)
				_, err = cp.GetWorkingCopyUpdate(worker, read)
				assertRefused(t, err, "forbidden")
				retry := &genhighbay.RestoreMissingWorkingCopyPayload{
					UpdateID: update.ID, ReviewVersion: attempt.ReviewVersion,
				}
				_, err = cp.RestoreMissingWorkingCopy(worker, retry)
				assertRefused(t, err, "forbidden")
				stale := &genhighbay.RestoreMissingWorkingCopyPayload{
					UpdateID: update.ID, ReviewVersion: beforePrepReview.ReviewVersion,
				}
				_, err = cp.RestoreMissingWorkingCopy(user, stale)
				assertRefused(t, err, "conflict")
				stillRefused, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				assert.Equal(t, refused, stillRefused)

				restored, err := cp.RestoreMissingWorkingCopy(user, retry)
				require.NoError(t, err)
				assert.Equal(t, "held", restored.Outcome)
				_, err = cp.RestoreMissingWorkingCopy(user, retry)
				assertRefused(t, err, "conflict")
				result, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_restore", result.Status)
				assert.Nil(t, result.PreviousPreparation)
				assertFileContent(t, filepath.Join(previousFolder, unverifiedTestCopyFile), unverifiedTestCopyContents)
				assertFileContent(t, filepath.Join(copy.Dir(), shipping), "package shipping\n")
				assert.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
				assert.Zero(t, tests.checked())
				return
			}

			if name == "reopen recreated folder" {
				review, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_recreate", review.Status)
				require.NotNil(t, review.SetupSource)
				restoreReq := &genhighbay.RestoreMissingWorkingCopyPayload{
					UpdateID: update.ID, ReviewVersion: review.ReviewVersion,
				}
				_, err = cp.RestoreMissingWorkingCopy(asCaller(owner, CallerTestWriter), restoreReq)
				assertRefused(t, err, "forbidden")
				assertRefused(t, resolve("restore", review.ReviewVersion), "conflict")

				// Claim a preparation as a real request would, then let an
				// unrelated file appear before publication.
				recorded, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				missingObs, err := testwriter.InspectMissingCopy(t.Context(), workspace, testwriter.TestsRole)
				require.NoError(t, err)
				require.Equal(t, testwriter.MissingCopyRecreatable, missingObs.State)
				op, err := testwriter.ClaimCopyRestoration(t.Context(), workspace, testwriter.TestsRole, missingObs)
				require.NoError(t, err)
				defer func() { assert.NoError(t, op.Close()) }()
				prep := op.Record()
				prepared := recorded
				prepared.Preparation = prep
				// Linux can give this private folder the deleted checkout's
				// device and inode. Prove that the update can be saved and read.
				recycled := prepared
				recycled.Advance.Folder = prep.Folder
				require.NoError(t, cp.saveCopyRecreation(t.Context(), recorded, recycled))
				readBack, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				require.Equal(t, recycled, readBack)
				// Use the originally observed numbers to exercise rebinding on restart.
				require.NoError(t, cp.saveCopyRecreation(t.Context(), readBack, prepared))
				const replacementContents = "unrelated file\n"
				require.NoError(t, os.Mkdir(copy.Dir(), 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(copy.Dir(), "notes.txt"), []byte(replacementContents), 0o600))
				review, err = cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "copy_replaced", review.Status)
				assert.True(t, review.ComparisonAvailable)
				_, err = cp.RestoreMissingWorkingCopy(user, &genhighbay.RestoreMissingWorkingCopyPayload{
					UpdateID: update.ID, ReviewVersion: review.ReviewVersion,
				})
				assertRefused(t, err, "conflict")
				backup := filepath.Join(t.TempDir(), "unrelated")
				require.NoError(t, os.Rename(copy.Dir(), backup))
				assertFileContent(t, filepath.Join(backup, "notes.txt"), replacementContents)

				// Stop right after real Git publication, before build.json
				// records the new folder identity. An editor writes immediately.
				published, err := op.Restore(t.Context(), func(rename func() error) error { return rename() })
				require.NoError(t, err)
				require.Equal(t, testwriter.CopyRecreationInstalled, published)
				writeWorkspaceFiles(t, copy.Dir(), map[string]string{shipping: "package shipping\n// owner saved after publish\n"})
				require.NoError(t, cp.Close())

				// Startup recovery detects the installed verified folder,
				// rebinds Advance.Folder, and clears Preparation without
				// disturbing the editor's post-publish edits.
				cp = newBuildControlPlane(t, opts)
				cp.buildCopyFactory = openTests
				held, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				assert.Equal(t, prep.Folder, held.Advance.Folder)
				assert.Empty(t, held.Preparation.Stage)
				review, err = cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "mixed", review.Status)
				assertRefused(t, resolve("restore", review.ReviewVersion), "conflict")
				project, err := cp.GetWorkspace(user)
				require.NoError(t, err)
				require.Len(t, project.WorkingCopyUpdates, 1)
				assert.Equal(t, update.ID, project.WorkingCopyUpdates[0].ID)
				assert.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
				assertFileContent(t, filepath.Join(copy.Dir(), shipping), "package shipping\n// owner saved after publish\n")
				assertFileContent(t, filepath.Join(copy.Dir(), draft), "package eval\n// staged\n")
				assert.Contains(t, productionBuildGit(t, copy.Dir(), "show", ":"+draft), "// staged")
				assert.NoFileExists(t, filepath.Join(copy.Dir(), ignored))
				assert.Zero(t, tests.checked())
				return
			}

			assert.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
			inspection, err := cp.GetWorkingCopyUpdate(user, read)
			require.NoError(t, err)
			assertRefused(t, cp.ResolveWorkingCopyUpdate(asCaller(owner, CallerTestWriter), &genhighbay.ResolveWorkingCopyUpdatePayload{
				UpdateID: update.ID, Resolution: "finish", ReviewVersion: inspection.ReviewVersion,
			}), "forbidden")
			if name == "release coherent copy" {
				drop()
				inspection, err = cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_release", inspection.Status)
				require.NoError(t, resolve("release", inspection.ReviewVersion))
				assert.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
				assert.NoFileExists(t, filepath.Join(copy.Dir(), shipping))
				assertFileContent(t, filepath.Join(copy.Dir(), draft), "package eval\n// editor draft\n")
				overview, err := cp.GetWorkspace(user)
				require.NoError(t, err)
				assert.Empty(t, overview.WorkingCopyUpdates)
				assert.Zero(t, tests.checked())
				return
			}
			assert.Equal(t, "ready_to_finish", inspection.Status)
			assert.True(t, inspection.ComparisonAvailable)
			require.Len(t, inspection.Files, 3)
			assert.Equal(t, &genhighbay.WorkingCopyUpdateFile{
				Key: genhighbay.WorkingCopyReviewFileKey(gitPathKey(shipping)), Name: shipping,
			}, inspection.Files[2])
			open := &genhighbay.GetWorkingCopyUpdateFilePayload{
				UpdateID: update.ID, File: genhighbay.WorkingCopyReviewFileKey(gitPathKey(shipping)),
			}
			_, err = cp.GetWorkingCopyUpdateFile(asCaller("other@example.com", CallerUser), open)
			assertRefused(t, err, "forbidden")
			_, err = cp.GetWorkingCopyUpdateFile(asCaller(owner, CallerTestWriter), open)
			assertRefused(t, err, "forbidden")
			assertRefused(t, resolve("release", inspection.ReviewVersion), "conflict")
			assertRefused(t, resolve("restore", inspection.ReviewVersion), "conflict")
			assert.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))

			if name == "restore dropped update" {
				drop()
				inspection, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_restore", inspection.Status)
				indexLock := productionBuildGit(t, copy.Dir(), "rev-parse", "--path-format=absolute", "--git-path", "index.lock")
				require.NoError(t, os.WriteFile(indexLock, []byte("owner lock\n"), 0o600))
				lockedReview, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "git_index_locked", lockedReview.Status)
				assertRefused(t, resolve("restore", lockedReview.ReviewVersion), "conflict")
				assertFileContent(t, indexLock, "owner lock\n")
				require.NoError(t, os.Remove(indexLock))

				writeWorkspaceFiles(t, copy.Dir(), map[string]string{retired: "owner's ignored draft\n"})
				blockedReview, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "restore_blocked", blockedReview.Status)
				assertRefused(t, resolve("restore", blockedReview.ReviewVersion), "conflict")
				ignoredBackup := filepath.Join(t.TempDir(), retired)
				require.NoError(t, os.Rename(filepath.Join(copy.Dir(), retired), ignoredBackup))
				assertFileContent(t, ignoredBackup, "owner's ignored draft\n")
				for _, bad := range []string{".gitignore", ignored, draft, "services/shipping"} {
					_, err := cp.GetWorkingCopyUpdateFile(user, &genhighbay.GetWorkingCopyUpdateFilePayload{
						UpdateID: update.ID, File: genhighbay.WorkingCopyReviewFileKey(gitPathKey(bad)),
					})
					assertRefused(t, err, "not_found")
				}
				for _, bad := range []string{"../outside", "/absolute", ".git/config", "x\x00y"} {
					_, err := cp.GetWorkingCopyUpdateFile(user, &genhighbay.GetWorkingCopyUpdateFilePayload{
						UpdateID: update.ID, File: genhighbay.WorkingCopyReviewFileKey(gitPathKey(bad)),
					})
					assertRefused(t, err, "unprocessable")
				}
				assertRefused(t, resolve("finish", inspection.ReviewVersion), "conflict")
				assert.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
				assertFileContent(t, filepath.Join(copy.Dir(), shipping), "package shipping\n")
				overview, err = cp.GetWorkspace(user)
				require.NoError(t, err)
				require.Len(t, overview.WorkingCopyUpdates, 1)
				assert.Nil(t, overview.OpenBuild)
				writeWorkspaceFiles(t, copy.Dir(), map[string]string{shipping: "package shipping\n// owner draft\n"})
				detail, err := cp.GetWorkingCopyUpdateFile(user, open)
				require.NoError(t, err)
				_, absent := detail.Before.Content.AsAbsent()
				assert.True(t, absent)
				added, ok := detail.After.Content.AsText()
				assert.True(t, ok)
				assert.Equal(t, "package shipping\n", string(added))
				patch, ok := detail.Patch.Content.AsPatch()
				assert.True(t, ok)
				assert.Contains(t, string(patch), "+package shipping")
				for _, file := range inspection.Files {
					if file.Key == open.File {
						continue
					}
					detail, err := cp.GetWorkingCopyUpdateFile(user, &genhighbay.GetWorkingCopyUpdateFilePayload{
						UpdateID: update.ID, File: file.Key,
					})
					require.NoError(t, err)
					if file.Name == retired {
						removed, ok := detail.Before.Content.AsText()
						assert.True(t, ok)
						assert.Equal(t, "old tracked file\n", string(removed))
						_, absent := detail.After.Content.AsAbsent()
						assert.True(t, absent)
					} else {
						omitted, ok := detail.After.Content.AsOmitted()
						assert.True(t, ok)
						assert.Equal(t, genhighbay.FileTextOmission("non_regular"), omitted)
					}
				}
				mixedReview, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "mixed", mixedReview.Status)
				assertRefused(t, resolve("release", mixedReview.ReviewVersion), "conflict")
				assertFileContent(t, filepath.Join(copy.Dir(), shipping), "package shipping\n// owner draft\n")
				assertRefused(t, resolve("restore", mixedReview.ReviewVersion), "conflict")
				backup := filepath.Join(t.TempDir(), "shipping.go")
				require.NoError(t, os.Rename(filepath.Join(copy.Dir(), shipping), backup))
				writeWorkspaceFiles(t, copy.Dir(), map[string]string{shipping: "package shipping\n"})
				readyReview, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_restore", readyReview.Status)
				require.NoError(t, resolve("restore", readyReview.ReviewVersion))
				assertRefused(t, resolve("restore", readyReview.ReviewVersion), "conflict")
				assert.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
				assert.NoFileExists(t, filepath.Join(copy.Dir(), shipping))
				assert.Empty(t, productionBuildGit(t, copy.Dir(), "ls-files", "--", shipping))
				assertFileContent(t, filepath.Join(copy.Dir(), retired), "old tracked file\n")
				assertFileContent(t, backup, "package shipping\n// owner draft\n")
				assert.Zero(t, tests.checked())
			} else {
				// The update finishes, and the report the earlier server run
				// accepted, which no copy is held for, could not run.
				require.NoError(t, resolve("finish", inspection.ReviewVersion))
				stopped := waitForTests(t, cp, genhighbay.WrittenTestProgressKindCouldNotRun)
				assert.Equal(t, saved.ReportNumber, stopped.TestWriter.Report)
				verdict, ok := stopped.TestWriter.Tests.AsCouldNotRun()
				require.True(t, ok)
				assert.Equal(t, errReportCopyLost.Error()+".", verdict.Reason)
				assert.Equal(t, next, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
				assert.Zero(t, tests.checked())
				assert.Zero(t, tests.recordCalls())
			}
			overview, err = cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.Empty(t, overview.WorkingCopyUpdates)
			_, err = cp.GetWorkingCopyUpdateFile(user, open)
			assertRefused(t, err, "not_found")
			assertRefused(t, resolve("finish", inspection.ReviewVersion), "conflict")
			assertFileContent(t, filepath.Join(copy.Dir(), draft), "package eval\n// editor draft\n")
			assert.Contains(t, productionBuildGit(t, copy.Dir(), "show", ":"+draft), "// staged")
		})
	}
}

// TestReleaseDeletedWorkingCopy keeps an old report held until its build
// ends, then lets the next build's worker setup create the missing copy.
func TestReleaseDeletedWorkingCopy(t *testing.T) {
	for _, method := range []string{"remove", "prune after preparation"} {
		t.Run(method, func(t *testing.T) {
			const owner = "alice@example.com"
			opts := Options{
				WorkspaceDir: t.TempDir(),
				CardsDir:     t.TempDir(),
				Team:         &TeamBinding{Owner: owner, Service: &teamServiceFixture{}},
			}
			cp := newBuildControlPlane(t, opts)
			user := asCaller(owner, CallerUser)
			card := buildableChange(t, cp, "chg")
			update, oldBuild, aside, before := holdDeletedTesterCopy(t, cp, card, method == "prune after preparation")
			workspace := cp.currentWorkspaceDir()
			dir := filepath.Join(workspace, testwriter.TestsRole.Folder)
			read := &genhighbay.GetWorkingCopyUpdatePayload{UpdateID: update}
			resolve := func(resolution string, version genhighbay.WorkingCopyReviewVersion) error {
				return cp.ResolveWorkingCopyUpdate(user, &genhighbay.ResolveWorkingCopyUpdatePayload{
					UpdateID: update, Resolution: resolution, ReviewVersion: version,
				})
			}

			if method == "remove" {
				_, err := cp.DropBuild(user, &genhighbay.DropBuildPayload{
					ChangeID: oldBuild.ChangeID, StartedAt: oldBuild.StartedAt.UTC().Format(time.RFC3339Nano),
				})
				require.NoError(t, err)
				review, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				require.Equal(t, "ready_to_release_deleted", review.Status)
				require.NoError(t, resolve("release_deleted", review.ReviewVersion))
				overview, err := cp.GetWorkspace(user)
				require.NoError(t, err)
				assert.Empty(t, overview.WorkingCopyUpdates)
				assert.NoDirExists(t, dir)
				return
			}

			require.NoError(t, cp.Close())
			cp = newBuildControlPlane(t, opts)
			review, err := cp.GetWorkingCopyUpdate(user, read)
			require.NoError(t, err)
			assert.Equal(t, "registration_gone", review.Status)
			assert.True(t, review.ComparisonAvailable)
			assertRefused(t, resolve("release_deleted", review.ReviewVersion), "conflict")
			assertRefused(t, resolve("release", review.ReviewVersion), "conflict")
			assert.Empty(t, newReportChecker(cp).reported(t.Context()))

			target := oldBuild.newestAcceptedTarget()
			agreement := target.Agreements[0].reference()
			_, err = cp.SetAsideChange(user, &genhighbay.SetAsideChangePayload{
				Agreement: agreement,
				From: genhighbay.NewAgreementPlacementCurrentTarget(&genhighbay.AgreementPlacementBranchCurrentTarget{
					TargetID: genhighbay.BuildTargetID(target.ID),
				}),
			})
			require.NoError(t, err)
			overview, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.Nil(t, overview.OpenBuild)
			require.Len(t, overview.WorkingCopyUpdates, 1)
			review, err = cp.GetWorkingCopyUpdate(user, read)
			require.NoError(t, err)
			assert.Equal(t, "ready_to_release_deleted", review.Status)
			assertRefused(t, cp.ResolveWorkingCopyUpdate(asCaller(owner, CallerTestWriter), &genhighbay.ResolveWorkingCopyUpdatePayload{
				UpdateID: update, Resolution: "release_deleted", ReviewVersion: review.ReviewVersion,
			}), "forbidden")
			assertRefused(t, resolve("release", review.ReviewVersion), "conflict")

			// Returning the original folder invalidates the earlier confirmation.
			require.NoError(t, os.Rename(aside, dir))
			assertRefused(t, resolve("release_deleted", review.ReviewVersion), "conflict")
			occupiedReview, err := cp.GetWorkingCopyUpdate(user, read)
			require.NoError(t, err)
			assert.Equal(t, "copy_replaced", occupiedReview.Status)
			assertRefused(t, resolve("release_deleted", occupiedReview.ReviewVersion), "conflict")
			assertFileContent(t, filepath.Join(dir, deletedCopyDraft), "package eval\n// staged draft\n")
			require.NoError(t, os.Rename(dir, aside))

			const unrelated = "owner's unrelated file\n"
			require.NoError(t, os.WriteFile(dir, []byte(unrelated), 0o600))
			unrelatedReview, err := cp.GetWorkingCopyUpdate(user, read)
			require.NoError(t, err)
			assert.Equal(t, "copy_replaced", unrelatedReview.Status)
			assertRefused(t, resolve("release_deleted", unrelatedReview.ReviewVersion), "conflict")
			assertFileContent(t, dir, unrelated)
			require.NoError(t, os.Rename(dir, filepath.Join(t.TempDir(), "unrelated")))

			// The next build's actual setup cannot get past this hold, while
			// stopped-setup retry still preserves safe release_deleted.
			next := numberedTargetFixture(t, cp, card, oldBuild.Number+1)
			next.BaseCommits[0], next.Targets[0].BaseCommit = before, before
			next.TargetSetup = buildTargetSetup{
				State: "stopped", Step: "prepare_workers", Reason: "The Tester's copy was held.",
			}
			cp.mu.RLock()
			state, err := cp.cards.loadProjectBuilds()
			cp.mu.RUnlock()
			require.NoError(t, err)
			require.Len(t, state.Finished, 1)
			assert.Equal(t, testsReported, state.Finished[0].TestWriterState)
			assert.Equal(t, oldBuild.ReportNumber, state.Finished[0].TestWriterReport)
			state.Current = &next
			saveProjectTargetFixture(t, cp, state)
			retrySetup := &genhighbay.FinishBuildSetupPayload{TargetID: genhighbay.BuildTargetID(next.newestAcceptedTarget().ID)}
			stopped, err := cp.FinishBuildSetup(user, retrySetup)
			require.NoError(t, err)
			assert.Equal(t, genhighbay.BuildSetupStateKindStopped, stopped.Setup.Progress.Kind())
			assert.NoDirExists(t, dir)
			review, err = cp.GetWorkingCopyUpdate(user, read)
			require.NoError(t, err)
			assert.Equal(t, "ready_to_release_deleted", review.Status)

			require.NoError(t, resolve("release_deleted", review.ReviewVersion))
			assert.NoDirExists(t, dir)
			oldBranch := testwriter.TestsRole.Branch(oldBuild.Number)
			assert.Equal(t, before, productionBuildGit(t, workspace, "rev-parse", "refs/heads/"+oldBranch))
			require.NoError(t, cp.Close())
			cp = newBuildControlPlane(t, opts)
			overview, err = cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.Empty(t, overview.WorkingCopyUpdates)
			assertRefused(t, resolve("release_deleted", review.ReviewVersion), "conflict")
			assert.Empty(t, newReportChecker(cp).reported(t.Context()))

			finished, err := cp.FinishBuildSetup(user, retrySetup)
			require.NoError(t, err)
			assert.Equal(t, genhighbay.BuildSetupStateKindReady, finished.Setup.Progress.Kind())
			assert.Equal(t, before, productionBuildGit(t, dir, "rev-parse", "HEAD"))
			assert.Equal(t, testwriter.TestsRole.Branch(next.Number), productionBuildGit(t, dir, "branch", "--show-current"))
			assert.NoFileExists(t, filepath.Join(dir, deletedCopyDraft))
			assert.Empty(t, newReportChecker(cp).reported(t.Context()))
			outcome, err := cp.GetTestWriterAssignment(asCaller(owner, CallerTestWriter))
			require.NoError(t, err)
			assigned, ok := outcome.Work.AsAssigned()
			require.True(t, ok, "new setup returned %s", outcome.Work.Kind())
			assert.Equal(t, dir, assigned.Assignment.WorkingFolder)
		})
	}
}

// holdDeletedTesterCopy installs an update without moving the Tester's branch,
// then simulates Git forgetting the copy and its staging area. With a saved
// preparation, it keeps the original folder aside so a test can return it.
func holdDeletedTesterCopy(
	t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard, savePreparation bool,
) (genhighbay.WorkingCopyUpdateID, buildFile, string, string) {
	t.Helper()
	workspace := cp.currentWorkspaceDir()
	saved := numberedTargetFixture(t, cp, card, 1)
	before := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = before, before
	branch := testwriter.TestsRole.Branch(saved.Number)
	copy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.TestsRole, branch, before)
	require.NoError(t, err)
	productionBuildGit(t, workspace, "switch", "-c", "copy-update-target", before)
	writeWorkspaceFiles(t, workspace, map[string]string{deletedCopyAffected: "package shipping\n"})
	productionBuildGit(t, workspace, "add", "--", deletedCopyAffected)
	productionBuildGit(t, workspace, "commit", "-m", "Add Shipping")
	after := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", saved.Targets[0].ProjectBranch)
	target := saved.Targets[0]
	target.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	target.BaseCommit = after
	saved.Targets = append(saved.Targets, target)
	saved.TestWriter.State, saved.TestWriter.Read, saved.ReportNumber = testsReported, true, 1
	writeWorkspaceFiles(t, copy.Dir(), map[string]string{deletedCopyDraft: "package eval\n// staged draft\n"})
	productionBuildGit(t, copy.Dir(), "add", "--", deletedCopyDraft)

	journal := cp.copyJournal(saved, testerCopySlot)
	func() {
		cp.workingCopyTurn <- struct{}{}
		defer func() { <-cp.workingCopyTurn }()
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
		_, err := copy.BeginCopyAdvance(t.Context(), branch, before, after, journal)
		require.NoError(t, err)
		productionBuildGit(t, copy.Dir(), "read-tree", "-m", "-u", before, after)
	}()
	id := genhighbay.WorkingCopyUpdateID(journal.update.ID)
	if !savePreparation {
		moved := filepath.Join(t.TempDir(), "moved-tester")
		productionBuildGit(t, workspace, "worktree", "move", copy.Dir(), moved)
		user := asCaller(cp.team.Owner, CallerUser)
		review, err := cp.GetWorkingCopyUpdate(user, &genhighbay.GetWorkingCopyUpdatePayload{UpdateID: id})
		require.NoError(t, err)
		assert.Equal(t, "branch_in_use", review.Status)
		require.NotNil(t, review.BranchInUseReason)
		assert.Contains(t, *review.BranchInUseReason, branch)
		assert.Contains(t, *review.BranchInUseReason, moved)
		assert.NotContains(t, *review.BranchInUseReason, "Freeing a reserved branch held by an external working copy")
		assertRefused(t, cp.ResolveWorkingCopyUpdate(user, &genhighbay.ResolveWorkingCopyUpdatePayload{
			UpdateID: id, Resolution: "release_deleted", ReviewVersion: review.ReviewVersion,
		}), "conflict")
		assert.Contains(t, productionBuildGit(t, moved, "show", ":"+deletedCopyDraft), "// staged draft")
		productionBuildGit(t, workspace, "worktree", "move", moved, copy.Dir())
		productionBuildGit(t, workspace, "worktree", "remove", "--force", copy.Dir())
		return id, saved, "", before
	}

	aside := filepath.Join(t.TempDir(), "original-tester")
	require.NoError(t, os.Rename(copy.Dir(), aside))
	missingObs, err := testwriter.InspectMissingCopy(t.Context(), workspace, testwriter.TestsRole)
	require.NoError(t, err)
	require.Equal(t, testwriter.MissingCopyRecreatable, missingObs.State)
	op, err := testwriter.ClaimCopyRestoration(t.Context(), workspace, testwriter.TestsRole, missingObs)
	require.NoError(t, err)
	prep := op.Record()
	require.NoError(t, op.Close())
	prepared := journal.update
	prepared.Preparation = prep
	require.NoError(t, cp.saveCopyRecreation(t.Context(), journal.update, prepared))
	productionBuildGit(t, workspace, "worktree", "prune")
	return id, saved, aside, before
}

// TestPublishedDependencyBaseKeepsAnIgnoredDraft proves that a refusal in
// the requesting Builder's copy does not republish or undo the shared base.
func TestPublishedDependencyBaseKeepsAnIgnoredDraft(t *testing.T) {
	const draftPath = "go.sum"
	const draft = "owner's local notes\n"
	cp := newBuildControlPlane(t, Options{})
	card := buildableChange(t, cp, "chg")
	saved := numberedTargetFixture(t, cp, card, 1)
	workspace := cp.currentWorkspaceDir()
	base := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	productionBuildGit(t, workspace, "switch", "-c", "before-dependencies", base)
	productionBuildGit(t, workspace, "rm", "--", draftPath)
	writeWorkspaceFiles(t, workspace, map[string]string{".gitignore": "/" + draftPath + "\n"})
	productionBuildGit(t, workspace, "add", "--", ".gitignore")
	productionBuildGit(t, workspace, "commit", "-m", "Ignore the draft")
	old := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	role := testwriter.BuilderSlotRole(0)
	copy, err := testwriter.MakeCopy(t.Context(), workspace, role, testwriter.SliceBranch(1, "shop"), old)
	require.NoError(t, err)
	writeWorkspaceFiles(t, copy.Dir(), map[string]string{draftPath: draft})
	index := productionBuildGit(t, copy.Dir(), "rev-parse", "--path-format=absolute", "--git-path", "index")
	beforeIndex, err := os.ReadFile(index)
	require.NoError(t, err)

	writeWorkspaceFiles(t, workspace, map[string]string{draftPath: "resolved module sums\n"})
	productionBuildGit(t, workspace, "add", "-f", "--", draftPath)
	productionBuildGit(t, workspace, "commit", "-m", "Advance the shared base")
	next := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", saved.Targets[0].ProjectBranch)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = old, old
	target := saved.Targets[0]
	target.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	target.Cause = buildTargetDependencies
	target.BaseCommit = next
	saved.Targets = append(saved.Targets, target)
	applyCommittedBaseGeneration(&saved, 1, next, nil, nil)
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	ready := builderReadyCopy{slot: 0, sliceServiceKey: "shop"}
	res := &genhighbay.UpdateDependenciesResult{}
	cp.builderSlotTurns[0] <- struct{}{}
	message := cp.adoptDependencyBase(builder, ready, saved, []string{draftPath}, res)
	<-cp.builderSlotTurns[0]
	assert.Contains(t, message, "Ignored files block the update")
	assert.Contains(t, message, "After the owner resolves the hold, call get_builder_assignment")
	assert.NotContains(t, message, "call update_dependencies")
	assert.Empty(t, res.FilesWritten)
	after := mustOpenBuildFile(t, cp)
	require.Len(t, after.Targets, 2)
	assert.Equal(t, next, after.CurrentBaseCommit())
	assert.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
	assertFileContent(t, filepath.Join(copy.Dir(), draftPath), draft)
	afterIndex, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.Equal(t, beforeIndex, afterIndex)
	review, ok := after.copyReview(0)
	require.True(t, ok)
	assert.Equal(t, target.ID, review.TargetID)
	require.NotNil(t, review.Evidence.IgnoredPathCount)
	assert.Equal(t, 1, *review.Evidence.IgnoredPathCount)
}

// prepareUnverifiedTestCopy claims a real restoration preparation, saves it on
// the hold (without clearing), and adds a file outside Git's index to simulate
// an interrupted attempt that stopped with files behind.
func prepareUnverifiedTestCopy(t *testing.T, cp *ControlPlane, update workingCopyUpdate) string {
	t.Helper()
	turn := cp.copyUpdateTurn(update.Slot)
	turn <- struct{}{}
	defer func() { <-turn }()
	ctx := t.Context()
	workspace := cp.currentWorkspaceDir()
	missingObs, err := testwriter.InspectMissingCopy(ctx, workspace, update.role())
	require.NoError(t, err)
	require.Equal(t, testwriter.MissingCopyRecreatable, missingObs.State)
	op, err := testwriter.ClaimCopyRestoration(ctx, workspace, update.role(), missingObs)
	require.NoError(t, err)
	prep := op.Record()
	require.NoError(t, op.Close())
	prepared := update
	prepared.Preparation = prep
	prepared.PreparationToPreserve = ""
	require.NoError(t, cp.saveCopyRecreation(ctx, update, prepared))
	observed, err := testwriter.InspectCopyPreparation(ctx, workspace, update.role(), prep)
	require.NoError(t, err)
	require.Equal(t, testwriter.CopyRecreationPrivate, observed.State)
	require.NotEmpty(t, observed.PrivateFolder)
	require.NoError(t, os.WriteFile(filepath.Join(observed.PrivateFolder, unverifiedTestCopyFile),
		[]byte(unverifiedTestCopyContents), 0o600))
	return observed.PrivateFolder
}

// Save supplies no project state to the isolated Git-only carry test.
func (testCopyJournal) Save(context.Context, testwriter.CopyAdvance) error { return nil }

// SetBranch runs the actual conditional ref update in that test.
func (testCopyJournal) SetBranch(_ context.Context, write func() error) error { return write() }

// Clear has no stored claim to release in that test.
func (testCopyJournal) Clear(context.Context) error { return nil }
