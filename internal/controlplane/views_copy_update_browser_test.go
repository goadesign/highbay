//go:build browser && (darwin || linux)

// This file drives the owner from a saved interrupted Git update on Build
// to its inspection and restoration in Project after dropping the build.
package controlplane

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/require"
)

// TestInterruptedWorkingCopyUpdateInARealBrowser watches the real HTTP and
// Git owners behind the browser. Merely opening the review never moves Git.
func TestInterruptedWorkingCopyUpdateInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	const affected = "services/shipping/service.go"
	const draft = "eval/local_test.go"
	cp := newBuildControlPlane(t, Options{})
	workspace := cp.currentWorkspaceDir()
	card := buildableChange(t, cp, "chg")
	saved := numberedTargetFixture(t, cp, card, 1)
	old := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = old, old
	branch := testwriter.TestsRole.Branch(saved.Number)
	copy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.TestsRole, branch, old)
	require.NoError(t, err)
	builderBranch := testwriter.SliceBranch(saved.Number, "shop")
	builderCopy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.BuilderSlotRole(0), builderBranch, old)
	require.NoError(t, err)
	productionBuildGit(t, workspace, "switch", "-c", "next-base", old)
	writeWorkspaceFiles(t, workspace, map[string]string{affected: "package shipping\n"})
	productionBuildGit(t, workspace, "add", "--", affected)
	productionBuildGit(t, workspace, "commit", "-m", "Add Shipping")
	next := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", saved.Targets[0].ProjectBranch)
	target := saved.Targets[0]
	target.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	target.BaseCommit = next
	saved.Targets = append(saved.Targets, target)
	advance, err := copy.NewCopyAdvance(branch, old, next)
	require.NoError(t, err)

	cp.workingCopyTurn <- struct{}{}
	cp.builderSlotTurns[0] <- struct{}{}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	journal := cp.copyJournal(saved, testerCopySlot)
	require.NoError(t, journal.Save(t.Context(), advance))
	productionBuildGit(t, copy.Dir(), "read-tree", "-m", "-u", old, next)
	writeWorkspaceFiles(t, copy.Dir(), map[string]string{draft: "package eval\n// staged\n"})
	productionBuildGit(t, copy.Dir(), "add", "--", draft)
	writeWorkspaceFiles(t, copy.Dir(), map[string]string{draft: "package eval\n// editor draft\n"})
	<-cp.workingCopyTurn
	builderAdvance, err := builderCopy.NewCopyAdvance(builderBranch, old, next)
	require.NoError(t, err)
	require.NoError(t, cp.copyJournal(saved, 0).Save(t.Context(), builderAdvance))
	productionBuildGit(t, builderCopy.Dir(), "read-tree", "-m", "-u", old, next)
	<-cp.builderSlotTurns[0]

	ps := startPageServer(t, cp)
	ps.act("drop-copy-update-build", func() {
		_, err := cp.DropBuild(asCaller(pageOwner, CallerUser), &genhighbay.DropBuildPayload{
			ChangeID: saved.ChangeID, StartedAt: saved.StartedAt.UTC().Format(time.RFC3339Nano),
		})
		require.NoError(t, err)
	})
	ps.act("delete-copy-update-folder", func() {
		// Only the fixture checkout is deleted. Git keeps its registration.
		require.NoError(t, os.RemoveAll(copy.Dir()))
	})
	preserved := make(chan string, 1)
	ps.act("prepare-unverified-copy", func() {
		recorded, err := cp.savedCopyUpdate(journal.update.ID)
		require.NoError(t, err)
		preserved <- prepareUnverifiedTestCopy(t, cp, recorded)
	})
	devtools, stop := startMilestoneBrowser(t)
	defer stop()
	input, err := json.Marshal(map[string]any{
		"devtools": devtools, "origin": ps.server.URL, "link": pageLink,
		"change": card.ChangeID, "affected": affected, "interrupted_copy_update": true,
		"capture_directory": os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NoError(t, err)
	fixture := filepath.Join(t.TempDir(), "copy-update.json")
	require.NoError(t, os.WriteFile(fixture, input, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, node, "../../ui/testing/browser_harness.cjs", fixture).CombinedOutput()
	require.NoError(t, err, "%s", output)
	select {
	case folder := <-preserved:
		assertFileContent(t, filepath.Join(folder, unverifiedTestCopyFile), unverifiedTestCopyContents)
	default:
		t.Fatal("the browser skipped the preparation retry")
	}
	require.Equal(t, old, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
	require.Equal(t, next, productionBuildGit(t, builderCopy.Dir(), "rev-parse", "HEAD"))
	require.NoFileExists(t, filepath.Join(copy.Dir(), affected))
	require.Empty(t, productionBuildGit(t, copy.Dir(), "ls-files", "--", affected))
	require.Equal(t, "package eval\n// staged", productionBuildGit(t, copy.Dir(), "show", ":"+draft))
	assertFileContent(t, filepath.Join(copy.Dir(), draft), "package eval\n// staged\n")
	overview, err := cp.GetWorkspace(asCaller(pageOwner, CallerUser))
	require.NoError(t, err)
	require.Empty(t, overview.WorkingCopyUpdates)
}

// TestDeletedWorkingCopyReleaseInARealBrowser lets the owner end a build and
// explicitly release a lost checkout. A folder that returns while the
// confirmation is open must be preserved.
func TestDeletedWorkingCopyReleaseInARealBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		missingPageTool(t, "node is required to drive the browser through DevTools")
	}
	cp := newBuildControlPlane(t, Options{})
	workspace := cp.currentWorkspaceDir()
	card := buildableChange(t, cp, "chg")
	_, saved, aside, before := holdDeletedTesterCopy(t, cp, card, true)
	dir := filepath.Join(workspace, testwriter.TestsRole.Folder)
	ps := startPageServer(t, cp)
	ps.act("return-deleted-copy-folder", func() {
		require.NoError(t, os.Rename(aside, dir))
	})
	ps.act("remove-returned-copy-folder", func() {
		require.NoError(t, os.Rename(dir, aside))
	})

	devtools, stop := startMilestoneBrowser(t)
	defer stop()
	input, err := json.Marshal(map[string]any{
		"devtools": devtools, "origin": ps.server.URL, "link": pageLink,
		"change": card.ChangeID, "affected": deletedCopyAffected, "release_deleted_copy": true,
		"capture_directory": os.Getenv("HIGHBAY_TEST_LINK_CAPTURE_DIR"),
	})
	require.NoError(t, err)
	fixture := filepath.Join(t.TempDir(), "release-deleted-copy.json")
	require.NoError(t, os.WriteFile(fixture, input, 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, node, "../../ui/testing/browser_harness.cjs", fixture).CombinedOutput()
	require.NoError(t, err, "%s", output)

	branch := testwriter.TestsRole.Branch(saved.Number)
	require.Equal(t, before, productionBuildGit(t, workspace, "rev-parse", "refs/heads/"+branch))
	require.NoDirExists(t, dir)
	assertFileContent(t, filepath.Join(aside, deletedCopyDraft), "package eval\n// staged draft\n")
	overview, err := cp.GetWorkspace(asCaller(pageOwner, CallerUser))
	require.NoError(t, err)
	require.Nil(t, overview.OpenBuild)
	require.Empty(t, overview.WorkingCopyUpdates)
	require.Empty(t, newReportChecker(cp).reported(t.Context()))
}
