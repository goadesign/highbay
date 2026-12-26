// This file verifies read-only inspection of saved working-copy reviews and
// earlier restoration-attempt pointers for highbay reset.
package controlplane

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/testwriter"
)

// TestInspectResetWorkingCopiesReadsSavedStateWithoutSideEffects verifies that
// InspectResetWorkingCopies reports empty state when build.json is absent,
// projects open offers and holds with located, installed, legacy, and
// unlocated restoration folders without mutating disk or Git state, marks
// unreadable records without failing reset, and honors canceled contexts.
func TestInspectResetWorkingCopiesReadsSavedStateWithoutSideEffects(t *testing.T) {
	ctx := t.Context()

	t.Run("missing build file stays empty and creates nothing", func(t *testing.T) {
		cardsDir := filepath.Join(t.TempDir(), "missing-cards")
		summary, err := InspectResetWorkingCopies(ctx, t.TempDir(), cardsDir)
		require.NoError(t, err)
		assert.Equal(t, WorkingCopyResetSummary{}, summary)
		assert.NoDirExists(t, cardsDir, "inspecting a missing build record must not create the cards folder")
	})

	t.Run("canceled context fails before reading disk", func(t *testing.T) {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, err := InspectResetWorkingCopies(canceled, t.TempDir(), t.TempDir())
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("open setup offer, setup hold with located preparation, and legacy branch hold", func(t *testing.T) {
		cp := newBuildControlPlane(t, Options{})
		card := buildableChange(t, cp, "chg")
		build := numberedTargetFixture(t, cp, card, 1)
		base := writeAssignmentInventoryFixture(t, cp, build.Base, shopInventoryFixture)
		build.BaseCommits[0], build.Targets[0].BaseCommit = base, base
		workspace := cp.currentWorkspaceDir()

		// Seed a deleted Tester copy with a claimed highbay-preparation-* folder.
		testsRole := testwriter.TestsRole
		testsCopy, err := testwriter.MakeCopy(ctx, workspace, testsRole, testsRole.Branch(build.Number), base)
		require.NoError(t, err)
		writeWorkspaceFiles(t, testsCopy.Dir(), map[string]string{deletedCopyDraft: "package eval\n// staged\n"})
		productionBuildGit(t, testsCopy.Dir(), "add", "--", deletedCopyDraft)
		require.NoError(t, os.RemoveAll(testsCopy.Dir()))
		missingTests, err := testwriter.InspectMissingCopy(ctx, workspace, testsRole)
		require.NoError(t, err)
		restoration, err := testwriter.ClaimCopyRestoration(ctx, workspace, testsRole, missingTests)
		require.NoError(t, err)
		prep := restoration.Record()
		require.NoError(t, restoration.Close())
		commonDir := productionBuildGit(t, workspace, "rev-parse", "--path-format=absolute", "--git-common-dir")
		expectedPrepFolder := filepath.Join(commonDir, prep.Stage)
		require.DirExists(t, expectedPrepFolder)

		// Seed a Builder slot 0 copy with a legacy highbay-recreate-* folder.
		builderRole := testwriter.BuilderSlotRole(0)
		builderBranch := testwriter.SliceBranch(build.Number, "orders")
		builderCopy, err := testwriter.MakeCopy(ctx, workspace, builderRole, builderBranch, base)
		require.NoError(t, err)
		builderAdmin := productionBuildGit(t, builderCopy.Dir(), "rev-parse", "--path-format=absolute", "--git-dir")
		legacyStage := "highbay-recreate-legacy01"
		legacyFolder := filepath.Join(builderAdmin, legacyStage)
		require.NoError(t, os.Mkdir(legacyFolder, 0o700))

		// Commit a second commit so CopyAdvance has distinct From/To commits.
		productionBuildGit(t, workspace, "switch", "-c", "next-commit", base)
		writeWorkspaceFiles(t, workspace, map[string]string{"extra.txt": "next\n"})
		productionBuildGit(t, workspace, "add", "--", "extra.txt")
		productionBuildGit(t, workspace, "commit", "-m", "Add extra")
		nextCommit := productionBuildGit(t, workspace, "rev-parse", "HEAD")
		productionBuildGit(t, workspace, "switch", build.Targets[0].ProjectBranch)

		offerID := strings.Repeat("1", 32)
		setupHoldID := strings.Repeat("2", 32)
		branchHoldID := strings.Repeat("3", 32)
		preserveID := strings.Repeat("4", 32)
		build.TargetSetup = buildTargetSetup{
			State:  "stopped",
			Step:   "prepare_workers",
			Reason: "Missing copy awaits review.",
			CopyOffer: setupCopyOffer{
				ID:       offerID,
				TargetID: build.Targets[0].ID,
				Slot:     1,
				Copy: setupCopyRecovery{
					Registration: testwriter.WorkingCopyFolder{Device: 1, Inode: 11},
					ServiceKey:   "billing",
				},
			},
		}
		state := projectBuilds{
			Current: &build,
			CopyUpdates: []workingCopyUpdate{
				{
					ID:          setupHoldID,
					BuildNumber: build.Number,
					AttemptID:   build.AttemptID,
					TargetID:    build.Targets[0].ID,
					Slot:        testerCopySlot,
					Setup: setupCopyRecovery{
						Registration:   missingTests.Registration,
						RegistrationID: missingTests.RegistrationID,
					},
					Preparation:           prep,
					PreparationToPreserve: preserveID,
				},
				{
					ID:          branchHoldID,
					BuildNumber: build.Number,
					AttemptID:   build.AttemptID,
					TargetID:    build.Targets[0].ID,
					Base:        base,
					Slot:        0,
					Advance: testwriter.CopyAdvance{
						Branch:       builderBranch,
						From:         base,
						To:           nextCommit,
						Folder:       testwriter.WorkingCopyFolder{Device: 1, Inode: 21},
						Registration: testwriter.WorkingCopyFolder{Device: 1, Inode: 22},
					},
					Recreation: testwriter.CopyRecreation{
						Stage:  legacyStage,
						Folder: testwriter.WorkingCopyFolder{Device: 1, Inode: 23},
					},
				},
			},
		}
		saveProjectTargetFixture(t, cp, state)
		cardsDir := cp.cards.dir
		require.NoError(t, cp.Close())
		beforeEntries, err := os.ReadDir(cardsDir)
		require.NoError(t, err)
		beforeWorktrees := productionBuildGit(t, workspace, "worktree", "list")

		summary, err := InspectResetWorkingCopies(ctx, workspace, cardsDir)
		require.NoError(t, err)
		assert.False(t, summary.Unreadable)
		assert.Equal(t, []WorkingCopyResetReview{
			{
				ID:                branchHoldID,
				Kind:              "branch_update",
				Folder:            builderRole.Folder,
				PreparationStage:  legacyStage,
				PreparationFolder: legacyFolder,
			},
			{
				ID:                setupHoldID,
				Kind:              "setup_hold",
				Folder:            testsRole.Folder,
				PreparationID:     preserveID,
				PreparationStage:  prep.Stage,
				PreparationFolder: expectedPrepFolder,
			},
			{
				ID:     offerID,
				Kind:   "setup_offer",
				Folder: testwriter.BuilderSlotRole(1).Folder,
			},
		}, summary.Reviews)

		// Removing the private folder flips the review to unlocated.
		require.NoError(t, os.RemoveAll(expectedPrepFolder))
		unlocated, err := InspectResetWorkingCopies(ctx, workspace, cardsDir)
		require.NoError(t, err)
		assert.Equal(t, WorkingCopyResetReview{
			ID:                   setupHoldID,
			Kind:                 "setup_hold",
			Folder:               testsRole.Folder,
			PreparationID:        preserveID,
			PreparationStage:     prep.Stage,
			PreparationUnlocated: true,
		}, unlocated.Reviews[1])

		afterEntries, err := os.ReadDir(cardsDir)
		require.NoError(t, err)
		assert.Equal(t, len(beforeEntries), len(afterEntries), "inspection must not create files in cardsDir")
		assert.Equal(t, beforeWorktrees, productionBuildGit(t, workspace, "worktree", "list"))
	})

	t.Run("cleanly installed preparation leaves no private folder warning", func(t *testing.T) {
		cp := newBuildControlPlane(t, Options{})
		card := buildableChange(t, cp, "chg")
		build := numberedTargetFixture(t, cp, card, 1)
		base := writeAssignmentInventoryFixture(t, cp, build.Base, shopInventoryFixture)
		workspace := cp.currentWorkspaceDir()

		testsRole := testwriter.TestsRole
		testsCopy, err := testwriter.MakeCopy(ctx, workspace, testsRole, testsRole.Branch(build.Number), base)
		require.NoError(t, err)
		writeWorkspaceFiles(t, testsCopy.Dir(), map[string]string{deletedCopyDraft: "package eval\n"})
		productionBuildGit(t, testsCopy.Dir(), "add", "--", deletedCopyDraft)
		require.NoError(t, os.RemoveAll(testsCopy.Dir()))
		missing, err := testwriter.InspectMissingCopy(ctx, workspace, testsRole)
		require.NoError(t, err)
		restoration, err := testwriter.ClaimCopyRestoration(ctx, workspace, testsRole, missing)
		require.NoError(t, err)
		prep := restoration.Record()
		installed, err := restoration.Restore(ctx, func(rename func() error) error { return rename() })
		require.NoError(t, err)
		require.Equal(t, testwriter.CopyRecreationInstalled, installed)
		require.NoError(t, restoration.Close())

		holdID := strings.Repeat("5", 32)
		saveProjectTargetFixture(t, cp, projectBuilds{
			CopyUpdates: []workingCopyUpdate{{
				ID:          holdID,
				BuildNumber: build.Number,
				AttemptID:   build.AttemptID,
				TargetID:    build.Targets[0].ID,
				Slot:        testerCopySlot,
				Setup: setupCopyRecovery{
					Registration:   missing.Registration,
					RegistrationID: missing.RegistrationID,
				},
				Preparation: prep,
			}},
		})
		cardsDir := cp.cards.dir
		require.NoError(t, cp.Close())

		summary, err := InspectResetWorkingCopies(ctx, workspace, cardsDir)
		require.NoError(t, err)
		assert.Equal(t, WorkingCopyResetSummary{
			Reviews: []WorkingCopyResetReview{{
				ID:               holdID,
				Kind:             "setup_hold",
				Folder:           testsRole.Folder,
				PreparationStage: prep.Stage,
			}},
		}, summary)
	})

	t.Run("unreadable, invalid, or symlinked build.json reports Unreadable without failing", func(t *testing.T) {
		invalidState, err := json.Marshal(projectBuilds{
			CopyUpdates: []workingCopyUpdate{{ID: "bad"}},
		})
		require.NoError(t, err)
		for _, tc := range []struct {
			name  string
			setup func(t *testing.T, cardsDir string)
		}{
			{
				name: "corrupt JSON",
				setup: func(t *testing.T, cardsDir string) {
					require.NoError(t, os.WriteFile(filepath.Join(cardsDir, openBuildRecordFile), []byte("{corrupt"), 0o600))
				},
			},
			{
				name: "structurally invalid build state",
				setup: func(t *testing.T, cardsDir string) {
					require.NoError(t, os.WriteFile(filepath.Join(cardsDir, openBuildRecordFile), invalidState, 0o600))
				},
			},
			{
				name: "symlinked build.json",
				setup: func(t *testing.T, cardsDir string) {
					target := filepath.Join(t.TempDir(), "other.json")
					require.NoError(t, os.WriteFile(target, []byte(`{}`), 0o600))
					require.NoError(t, os.Symlink(target, filepath.Join(cardsDir, openBuildRecordFile)))
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cardsDir := t.TempDir()
				tc.setup(t, cardsDir)
				summary, err := InspectResetWorkingCopies(ctx, t.TempDir(), cardsDir)
				require.NoError(t, err)
				assert.Equal(t, WorkingCopyResetSummary{Unreadable: true}, summary)
			})
		}
	})
}
