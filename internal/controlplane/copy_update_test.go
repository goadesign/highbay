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
// Drop after Git installs the new tree but before the ref can move.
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

			advance, err := copy.NewCopyAdvance(branch, old, next)
			require.NoError(t, err)
			journal := cp.copyJournal(saved, testerCopySlot)
			require.NoError(t, journal.Save(t.Context(), advance))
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
				require.NoError(t, cp.ResolveWorkingCopyUpdate(user, finish))
				accepted := waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
				assert.Equal(t, saved.ReportNumber, accepted.TestWriter.Report)
				assert.Equal(t, next, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
				assert.Equal(t, 1, tests.checked())
				assert.Equal(t, 1, tests.recordCalls())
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
