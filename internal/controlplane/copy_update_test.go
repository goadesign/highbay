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
	"github.com/goadesign/highbay/internal/scaffold"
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
			openTests := func(context.Context, string, scaffold.Layout) (buildCopy, error) { return tests, nil }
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
			if name == "retry unverified preparation" {
				recorded, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				previousFolder := prepareUnverifiedTestCopy(t, cp, recorded)
				recreate := &genhighbay.ResolveWorkingCopyUpdatePayload{UpdateID: update.ID, Resolution: "recreate"}
				assertRefused(t, cp.ResolveWorkingCopyUpdate(user, recreate), "conflict")
				refused, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				require.NotEmpty(t, refused.PreparationToPreserve)
				assertFileContent(t, filepath.Join(previousFolder, unverifiedTestCopyFile), unverifiedTestCopyContents)

				require.NoError(t, cp.Close())
				cp = newBuildControlPlane(t, opts)
				cp.buildCopyFactory = openTests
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
				retry := &genhighbay.RetryWorkingCopyRecreationPayload{
					UpdateID: update.ID, PreparationID: attempt.PreviousPreparation.ID,
				}
				assertRefused(t, cp.RetryWorkingCopyRecreation(worker, retry), "forbidden")
				wrong := *retry
				wrong.PreparationID = genhighbay.WorkingCopyPreparationID(newOperationID())
				assertRefused(t, cp.RetryWorkingCopyRecreation(user, &wrong), "conflict")
				assertRefused(t, cp.ResolveWorkingCopyUpdate(user, recreate), "conflict")
				stillRefused, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				assert.Equal(t, refused, stillRefused)

				require.NoError(t, cp.RetryWorkingCopyRecreation(user, retry))
				assertRefused(t, cp.RetryWorkingCopyRecreation(user, retry), "conflict")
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
				recreate := &genhighbay.ResolveWorkingCopyUpdatePayload{UpdateID: update.ID, Resolution: "recreate"}
				restore := &genhighbay.ResolveWorkingCopyUpdatePayload{UpdateID: update.ID, Resolution: "restore"}
				assertRefused(t, cp.ResolveWorkingCopyUpdate(asCaller(owner, CallerTestWriter), recreate), "forbidden")
				assertRefused(t, cp.ResolveWorkingCopyUpdate(user, restore), "conflict")

				// Save the private identity as a real request would, then
				// let an unrelated file appear before it can publish.
				recorded, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				stage, err := testwriter.ClaimCopyRecreation(t.Context(), workspace, testwriter.TestsRole, recorded.Advance)
				require.NoError(t, err)
				prepared := recorded
				prepared.Recreation = stage
				require.NoError(t, cp.saveCopyRecreation(t.Context(), recorded, prepared))
				const replacementContents = "unrelated file\n"
				require.NoError(t, os.WriteFile(copy.Dir(), []byte(replacementContents), 0o600))
				review, err = cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "copy_replaced", review.Status)
				assert.True(t, review.ComparisonAvailable)
				assertRefused(t, cp.ResolveWorkingCopyUpdate(user, recreate), "conflict")
				backup := filepath.Join(t.TempDir(), "unrelated")
				require.NoError(t, os.Rename(copy.Dir(), backup))
				assertFileContent(t, backup, replacementContents)

				// Stop after real Git publication, before ProjectBuilds
				// acknowledges it. An editor can write immediately there.
				published, err := testwriter.RecreateCopy(t.Context(), workspace, testwriter.TestsRole, recorded.Advance, stage)
				require.NoError(t, err)
				require.Equal(t, testwriter.CopyRecreationInstalled, published)
				writeWorkspaceFiles(t, copy.Dir(), map[string]string{shipping: "package shipping\n// owner saved after publish\n"})
				require.NoError(t, cp.Close())

				cp = newBuildControlPlane(t, opts)
				cp.buildCopyFactory = openTests
				review, err = cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "mixed", review.Status)
				stillPrepared, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				assert.Equal(t, prepared, stillPrepared, "inspection writes nothing")
				assertRefused(t, cp.ResolveWorkingCopyUpdate(user, restore), "conflict")
				require.NoError(t, cp.ResolveWorkingCopyUpdate(user, recreate))
				held, err := cp.savedCopyUpdate(journal.update.ID)
				require.NoError(t, err)
				assert.Equal(t, stage.Folder, held.Advance.Folder)
				assert.Empty(t, held.Recreation.Stage)
				review, err = cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "mixed", review.Status)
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
			finish := &genhighbay.ResolveWorkingCopyUpdatePayload{UpdateID: update.ID, Resolution: "finish"}
			release := &genhighbay.ResolveWorkingCopyUpdatePayload{UpdateID: update.ID, Resolution: "release"}
			restore := &genhighbay.ResolveWorkingCopyUpdatePayload{UpdateID: update.ID, Resolution: "restore"}
			assertRefused(t, cp.ResolveWorkingCopyUpdate(asCaller(owner, CallerTestWriter), finish), "forbidden")
			inspection, err := cp.GetWorkingCopyUpdate(user, read)
			require.NoError(t, err)
			if name == "release coherent copy" {
				drop()
				assert.Equal(t, "ready_to_release", inspection.Status)
				require.NoError(t, cp.ResolveWorkingCopyUpdate(user, release))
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
			assert.Equal(t, &genhighbay.WorkingCopyUpdateFile{Key: gitPathKey(shipping), Name: shipping}, inspection.Files[2])
			open := &genhighbay.GetWorkingCopyUpdateFilePayload{UpdateID: update.ID, File: gitPathKey(shipping)}
			_, err = cp.GetWorkingCopyUpdateFile(asCaller("other@example.com", CallerUser), open)
			assertRefused(t, err, "forbidden")
			_, err = cp.GetWorkingCopyUpdateFile(asCaller(owner, CallerTestWriter), open)
			assertRefused(t, err, "forbidden")
			assertRefused(t, cp.ResolveWorkingCopyUpdate(user, release), "conflict")
			assertRefused(t, cp.ResolveWorkingCopyUpdate(user, restore), "conflict")
			assert.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))

			if name == "restore dropped update" {
				drop()
				inspection, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "ready_to_restore", inspection.Status)
				indexLock := productionBuildGit(t, copy.Dir(), "rev-parse", "--path-format=absolute", "--git-path", "index.lock")
				require.NoError(t, os.WriteFile(indexLock, []byte("owner lock\n"), 0o600))
				inspection, err = cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "git_index_locked", inspection.Status)
				assertRefused(t, cp.ResolveWorkingCopyUpdate(user, restore), "conflict")
				assertFileContent(t, indexLock, "owner lock\n")
				require.NoError(t, os.Remove(indexLock))

				writeWorkspaceFiles(t, copy.Dir(), map[string]string{retired: "owner's ignored draft\n"})
				inspection, err = cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "restore_blocked", inspection.Status)
				assertRefused(t, cp.ResolveWorkingCopyUpdate(user, restore), "conflict")
				ignoredBackup := filepath.Join(t.TempDir(), retired)
				require.NoError(t, os.Rename(filepath.Join(copy.Dir(), retired), ignoredBackup))
				assertFileContent(t, ignoredBackup, "owner's ignored draft\n")
				for _, name := range []string{".gitignore", ignored, draft, "services/shipping"} {
					_, err := cp.GetWorkingCopyUpdateFile(user, &genhighbay.GetWorkingCopyUpdateFilePayload{
						UpdateID: update.ID, File: gitPathKey(name),
					})
					assertRefused(t, err, "not_found")
				}
				for _, name := range []string{"../outside", "/absolute", ".git/config", "x\x00y"} {
					_, err := cp.GetWorkingCopyUpdateFile(user, &genhighbay.GetWorkingCopyUpdateFilePayload{
						UpdateID: update.ID, File: gitPathKey(name),
					})
					assertRefused(t, err, "unprocessable")
				}
				assertRefused(t, cp.ResolveWorkingCopyUpdate(user, finish), "conflict")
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
				inspection, err = cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				assert.Equal(t, "mixed", inspection.Status)
				assertRefused(t, cp.ResolveWorkingCopyUpdate(user, release), "conflict")
				assertFileContent(t, filepath.Join(copy.Dir(), shipping), "package shipping\n// owner draft\n")
				assertRefused(t, cp.ResolveWorkingCopyUpdate(user, restore), "conflict")
				backup := filepath.Join(t.TempDir(), "shipping.go")
				require.NoError(t, os.Rename(filepath.Join(copy.Dir(), shipping), backup))
				writeWorkspaceFiles(t, copy.Dir(), map[string]string{shipping: "package shipping\n"})
				require.NoError(t, cp.ResolveWorkingCopyUpdate(user, restore))
				assertRefused(t, cp.ResolveWorkingCopyUpdate(user, restore), "conflict")
				assert.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
				assert.NoFileExists(t, filepath.Join(copy.Dir(), shipping))
				assert.Empty(t, productionBuildGit(t, copy.Dir(), "ls-files", "--", shipping))
				assertFileContent(t, filepath.Join(copy.Dir(), retired), "old tracked file\n")
				assertFileContent(t, backup, "package shipping\n// owner draft\n")
				assert.Zero(t, tests.checked())
			} else {
				// The update finishes, and the report the earlier server run
				// accepted, which no copy is held for, could not run.
				require.NoError(t, cp.ResolveWorkingCopyUpdate(user, finish))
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
			assertRefused(t, cp.ResolveWorkingCopyUpdate(user, finish), "conflict")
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
			resolve := &genhighbay.ResolveWorkingCopyUpdatePayload{UpdateID: update, Resolution: "release_deleted"}
			ordinary := &genhighbay.ResolveWorkingCopyUpdatePayload{UpdateID: update, Resolution: "release"}

			if method == "remove" {
				// Git can remove both parts of the copy in one command.
				// A hold with no saved preparation clears after Drop.
				_, err := cp.DropBuild(user, &genhighbay.DropBuildPayload{
					ChangeID: oldBuild.ChangeID, StartedAt: oldBuild.StartedAt.UTC().Format(time.RFC3339Nano),
				})
				require.NoError(t, err)
				review, err := cp.GetWorkingCopyUpdate(user, read)
				require.NoError(t, err)
				require.Equal(t, "ready_to_release_deleted", review.Status)
				require.NoError(t, cp.ResolveWorkingCopyUpdate(user, resolve))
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
			assertRefused(t, cp.ResolveWorkingCopyUpdate(user, resolve), "conflict")
			assertRefused(t, cp.ResolveWorkingCopyUpdate(user, ordinary), "conflict")
			assert.Empty(t, newReportChecker(cp).reported(t.Context()))

			target := oldBuild.newestAcceptedTarget()
			agreement := target.Agreements[0].reference()
			overview, err := cp.SetAsideChange(user, &genhighbay.SetAsideChangePayload{
				Agreement: agreement,
				From: genhighbay.NewAgreementPlacementCurrentTarget(&genhighbay.AgreementPlacementBranchCurrentTarget{
					TargetID: genhighbay.BuildTargetID(target.ID),
				}),
			})
			require.NoError(t, err)
			require.Nil(t, overview.OpenBuild)
			require.Len(t, overview.WorkingCopyUpdates, 1)
			review, err = cp.GetWorkingCopyUpdate(user, read)
			require.NoError(t, err)
			assert.Equal(t, "ready_to_release_deleted", review.Status)
			assertRefused(t, cp.ResolveWorkingCopyUpdate(asCaller(owner, CallerTestWriter), resolve), "forbidden")
			assertRefused(t, cp.ResolveWorkingCopyUpdate(user, ordinary), "conflict")

			// The original folder wins even after the owner opened a
			// confirmation and Git has forgotten its staging area.
			require.NoError(t, os.Rename(aside, dir))
			review, err = cp.GetWorkingCopyUpdate(user, read)
			require.NoError(t, err)
			assert.Equal(t, "copy_replaced", review.Status)
			assertRefused(t, cp.ResolveWorkingCopyUpdate(user, resolve), "conflict")
			assertFileContent(t, filepath.Join(dir, deletedCopyDraft), "package eval\n// staged draft\n")
			require.NoError(t, os.Rename(dir, aside))

			const unrelated = "owner's unrelated file\n"
			require.NoError(t, os.WriteFile(dir, []byte(unrelated), 0o600))
			review, err = cp.GetWorkingCopyUpdate(user, read)
			require.NoError(t, err)
			assert.Equal(t, "copy_replaced", review.Status)
			assertRefused(t, cp.ResolveWorkingCopyUpdate(user, resolve), "conflict")
			assertFileContent(t, dir, unrelated)
			require.NoError(t, os.Rename(dir, filepath.Join(t.TempDir(), "unrelated")))

			// The next build's actual setup cannot get past this hold.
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

			require.NoError(t, cp.ResolveWorkingCopyUpdate(user, resolve))
			assert.NoDirExists(t, dir)
			oldBranch := testwriter.TestsRole.Branch(oldBuild.Number)
			assert.Equal(t, before, productionBuildGit(t, workspace, "rev-parse", "refs/heads/"+oldBranch))
			require.NoError(t, cp.Close())
			cp = newBuildControlPlane(t, opts)
			overview, err = cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.Empty(t, overview.WorkingCopyUpdates)
			assertRefused(t, cp.ResolveWorkingCopyUpdate(user, resolve), "conflict")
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
		// Git can move a copy and keep its staged files. Missing the
		// customary folder is insufficient to release the hold.
		moved := filepath.Join(t.TempDir(), "moved-tester")
		productionBuildGit(t, workspace, "worktree", "move", copy.Dir(), moved)
		user := asCaller(cp.team.Owner, CallerUser)
		review, err := cp.GetWorkingCopyUpdate(user, &genhighbay.GetWorkingCopyUpdatePayload{UpdateID: id})
		require.NoError(t, err)
		assert.Equal(t, "registration_changed", review.Status)
		assertRefused(t, cp.ResolveWorkingCopyUpdate(user, &genhighbay.ResolveWorkingCopyUpdatePayload{
			UpdateID: id, Resolution: "release_deleted",
		}), "conflict")
		assert.Contains(t, productionBuildGit(t, moved, "show", ":"+deletedCopyDraft), "// staged draft")
		productionBuildGit(t, workspace, "worktree", "move", moved, copy.Dir())
		productionBuildGit(t, workspace, "worktree", "remove", "--force", copy.Dir())
		return id, saved, "", before
	}

	aside := filepath.Join(t.TempDir(), "original-tester")
	require.NoError(t, os.Rename(copy.Dir(), aside))
	stage, err := testwriter.ClaimCopyRecreation(t.Context(), workspace, testwriter.TestsRole, journal.update.Advance)
	require.NoError(t, err)
	prepared := journal.update
	prepared.Recreation = stage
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

// prepareUnverifiedTestCopy saves a real private preparation and adds a file
// outside Git's index, as if the owner had saved work in it after an interruption.
func prepareUnverifiedTestCopy(t *testing.T, cp *ControlPlane, update workingCopyUpdate) string {
	t.Helper()
	turn := cp.copyUpdateTurn(update.Slot)
	turn <- struct{}{}
	defer func() { <-turn }()
	ctx := t.Context()
	workspace := cp.currentWorkspaceDir()
	stage, err := testwriter.ClaimCopyRecreation(ctx, workspace, update.role(), update.Advance)
	require.NoError(t, err)
	prepared := update
	prepared.Recreation = stage
	require.NoError(t, cp.saveCopyRecreation(ctx, update, prepared))
	observed, err := testwriter.InspectCopyRecreation(ctx, workspace, update.role(), update.Advance, stage)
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
