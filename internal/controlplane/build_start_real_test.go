// This file drives StartBuild through the production Git and generation owners.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildProbeDesign imports a real generator dependency. Without its go.sum,
// the module-loading owner returns an authored failure before publication.
const buildProbeDesign = `package design

import . "goa.design/goa/v3/dsl"

var _ = Service("shop", func() {
	Method("read", func() { Result(String) })
})
`

// reviewEval is a minimal test module used by the production build-start tests.
var reviewEval = map[string]string{
	"go.mod":           "module example.com/shop/eval\n\ngo 1.27.3\n",
	"design/design.go": "package design\n",
}

// TestStartBuildUsesTheProductionCopy checks the real production copies for
// a system at the Git root or nested inside it. Reading the tester's copy
// reports its missing go.sum without changing the original repository.
func TestStartBuildUsesTheProductionCopy(t *testing.T) {
	t.Parallel()
	for _, subdir := range []string{".", "apps/shop"} {
		t.Run(subdir, func(t *testing.T) {
			repo, project, cp, card := studioProjectWithoutEvaluatorSums(t, subdir, studioOwner)
			ready, err := cp.StartBuild(asCaller(studioOwner, CallerUser), &genhighbay.StartBuildPayload{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			})
			require.NoError(t, err)
			assert.Equal(t, genhighbay.TestsKindAssigned, ready.Build.TestWriter.Tests.Kind())
			saved := mustOpenBuildFile(t, cp)
			g0 := saved.BaseCommits[0]
			builder := filepath.Join(project, testwriter.BuilderSlotRole(0).Folder, subdir)
			tester := filepath.Join(project, testwriter.TestsRole.Folder, subdir)
			for folder, branch := range map[string]string{
				builder: testwriter.SliceBranch(saved.Number, "alpha"),
				tester:  testwriter.TestsRole.Branch(saved.Number),
			} {
				assert.Equal(t, g0, productionBuildGit(t, folder, "rev-parse", "HEAD"))
				assert.Equal(t, branch, productionBuildGit(t, folder, "symbolic-ref", "--short", "HEAD"))
			}
			assignment, err := cp.GetTestWriterAssignment(asCaller(studioOwner, CallerTestWriter), &genhighbay.GetTestWriterAssignmentPayload{ChangeID: card.ChangeID})
			require.NoError(t, err)
			finding, ok := assignment.Progress.Tests.AsNeedsChanges()
			require.True(t, ok)
			assert.Equal(t, 1, finding.FindingCount)
			require.Len(t, assignment.Findings, 1)
			assert.Contains(t, assignment.Findings[0], "go.sum")
			assert.True(t, strings.HasSuffix(assignment.Findings[0], "Correct the problem in the test module, then report_tests_finished."))
			assert.Equal(t, tester, assignment.WorkingFolder)
			assert.Empty(t, productionBuildGit(t, repo, "status", "--porcelain", "--untracked-files=all"))
		})
	}
}

// TestStartBuildPreSaveInspectRefusals verifies that a file occupying either
// worker's folder refuses a start before saving or making a copy.
func TestStartBuildPreSaveInspectRefusals(t *testing.T) {
	t.Parallel()
	for _, role := range []testwriter.Role{testwriter.BuilderSlotRole(0), testwriter.TestsRole} {
		t.Run(role.Folder, func(t *testing.T) {
			repo, team, cp := newStudioBuildHarness(t)
			card := confirmTwoServiceBuild(t, cp, repo, "chg")
			path := filepath.Join(repo, role.Folder)
			require.NoError(t, os.WriteFile(path, []byte("occupied"), 0o600))

			_, err := cp.StartBuild(asCaller(studioOwner, CallerUser), &genhighbay.StartBuildPayload{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			})
			assertRefused(t, err, "copy_folder_in_use")
			assert.ErrorContains(t, err, shquote.Quote(path)+" is not a folder")
			assert.ErrorContains(t, err, "move it out of the project, then try again")
			assertNoBuildSaved(t, cp, card.ChangeID)
			assert.Nil(t, team.lastRegisteredFolders())
			assert.Empty(t, productionBuildGit(t, repo, "for-each-ref", "refs/heads/highbay/"))
			assert.Equal(t, 1, strings.Count(productionBuildGit(t, repo, "worktree", "list", "--porcelain"), "worktree "))
		})
	}
}

// TestStartBuildCanceledDuringBaseGeneration blocks the compiler after the
// agreed design has been staged, then cancels the server-owned start phase.
// An interrupted start must leave no build or published Git references.
func TestStartBuildCanceledDuringBaseGeneration(t *testing.T) {
	repo, team, cp := newStudioBuildHarness(t)
	card := confirmTwoServiceBuild(t, cp, repo, "chg")
	bin := t.TempDir()
	reached := filepath.Join(bin, "compiler-started")
	script := "#!/bin/sh\n: > " + shquote.Quote(reached) + "\nexec sleep 60\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	phase := make(chan context.CancelFunc, 1)
	cp.buildStartWithTimeout = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		work, cancel := context.WithCancel(ctx)
		phase <- cancel
		return work, cancel
	}
	finished := make(chan error, 1)
	go func() {
		_, err := cp.StartBuild(asCaller(studioOwner, CallerUser), &genhighbay.StartBuildPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		})
		finished <- err
	}()
	cancel := receive(t, phase)
	defer cancel()
	require.Eventually(t, func() bool {
		_, err := os.Stat(reached)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "the compiler was reached during initial base generation")
	cancel()
	err := receive(t, finished)
	assertRefused(t, err, "unavailable")
	assert.ErrorContains(t, err, "Call again on a running server")
	assertNoBuildSaved(t, cp, card.ChangeID)
	assert.Empty(t, productionBuildGit(t, repo, "for-each-ref", "refs/heads/highbay/"))
	assert.Nil(t, team.lastRegisteredFolders())
}

// TestBuildAgainMakesMissingCopiesAtTheSavedBase verifies that a user can
// restart after both linked copies disappeared and the project moved on.
// The new attempt still synthesizes its base from the saved project commit.
func TestBuildAgainMakesMissingCopiesAtTheSavedBase(t *testing.T) {
	t.Parallel()
	repo, _, cp := newStudioBuildHarness(t)
	card := confirmTwoServiceBuild(t, cp, repo, "chg")
	user := asCaller(studioOwner, CallerUser)
	_, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	original := mustOpenBuildFile(t, cp)
	for _, role := range []testwriter.Role{testwriter.BuilderSlotRole(0), testwriter.TestsRole} {
		productionBuildGit(t, repo, "worktree", "remove", filepath.Join(repo, role.Folder))
	}
	writeWorkspaceFiles(t, repo, map[string]string{"later.txt": "later\n"})
	productionBuildGit(t, repo, "add", "later.txt")
	productionBuildGit(t, repo, "commit", "--quiet", "-m", "Advance the project")
	newHead := productionBuildGit(t, repo, "rev-parse", "HEAD")

	restarted, err := startBuildAgain(t, cp, user, card.ChangeID, card.RequestRevision)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TeamKindReady, restarted.Team.Kind())
	next := mustOpenBuildFile(t, cp)
	assert.NotEqual(t, original.AttemptID, next.AttemptID)
	assert.Greater(t, next.Number, original.Number)
	assert.Equal(t, original.Base, next.Base)
	assert.NotEqual(t, newHead, next.Base)
	g0 := next.BaseCommits[0]
	assert.Equal(t, original.Base, productionBuildGit(t, repo, "rev-parse", g0+"^"))
	assert.Equal(t, original.BaseCommits[0], productionBuildGit(t, repo, "rev-parse", testwriter.BaseBranch(original.Number, 0)))
	for name, branch := range map[string]string{
		testwriter.BuilderSlotRole(0).Folder: testwriter.SliceBranch(next.Number, "alpha"),
		testwriter.TestsRole.Folder:          testwriter.TestsRole.Branch(next.Number),
	} {
		dir := filepath.Join(repo, name)
		assert.Equal(t, g0, productionBuildGit(t, dir, "rev-parse", "HEAD"), "%s at the new g0", name)
		assert.Equal(t, branch, productionBuildGit(t, dir, "symbolic-ref", "--short", "HEAD"))
		assert.NoFileExists(t, filepath.Join(dir, "later.txt"))
	}
}

// TestBuildNeverMovesAnExistingCopy verifies that restarting leaves changes
// in both existing copies and defers test generation until an assignment read.
func TestBuildNeverMovesAnExistingCopy(t *testing.T) {
	t.Parallel()
	repo, team, cp := newStudioBuildHarness(t)
	card := confirmTwoServiceBuild(t, cp, repo, "chg")
	user := asCaller(studioOwner, CallerUser)
	_, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	originalRoles := team.lastRegisteredFolders()
	tests := filepath.Join(repo, testwriter.TestsRole.Folder)
	for _, role := range []testwriter.Role{testwriter.BuilderSlotRole(0), testwriter.TestsRole} {
		dir := filepath.Join(repo, role.Folder)
		productionBuildGit(t, dir, "switch", "--quiet", "-c", "mine-"+role.Folder[1:])
		writeWorkspaceFiles(t, dir, map[string]string{"wip.txt": "wip\n"})
	}
	_, err = startBuildAgain(t, cp, user, card.ChangeID, card.RequestRevision)
	require.NoError(t, err)
	for _, role := range []testwriter.Role{testwriter.BuilderSlotRole(0), testwriter.TestsRole} {
		dir := filepath.Join(repo, role.Folder)
		assert.Equal(t, "mine-"+role.Folder[1:], productionBuildGit(t, dir, "symbolic-ref", "--short", "HEAD"))
		assert.FileExists(t, filepath.Join(dir, "wip.txt"))
	}
	assert.NoDirExists(t, filepath.Join(tests, "eval", "gen"))
	assert.Equal(t, originalRoles, team.lastRegisteredFolders())
}

// TestMakeCopyFailsAfterTheSave checks the caller receives the saved attempt
// and its recovery action when a missing worker's copy cannot be recreated.
func TestMakeCopyFailsAfterTheSave(t *testing.T) {
	t.Parallel()
	for _, role := range []testwriter.Role{testwriter.BuilderSlotRole(0), testwriter.TestsRole} {
		t.Run(role.Folder, func(t *testing.T) {
			repo, team, cp := newStudioBuildHarness(t)
			card := confirmTwoServiceBuild(t, cp, repo, "chg")
			user := asCaller(studioOwner, CallerUser)
			first, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			})
			require.NoError(t, err)
			folder := filepath.Join(repo, role.Folder)
			productionBuildGit(t, repo, "worktree", "lock", folder)
			require.NoError(t, os.RemoveAll(folder))
			team.register = func(context.Context, BuildFolders) error {
				t.Fatal("a build with a missing required copy cannot register all its roles")
				return nil
			}

			result, err := startBuildAgain(t, cp, user, card.ChangeID, card.RequestRevision)
			require.NoError(t, err)
			unavailable, ok := result.Team.AsUnavailable()
			require.True(t, ok)
			assert.Equal(t, genhighbay.BuildStartStep("Build this change again on the views page."), unavailable.Step)
			assert.NotEqual(t, first.Build.StartedAt, result.Build.StartedAt)
			assert.Equal(t, result.Build, mustStartedBuild(t, cp, user, card.ChangeID))
		})
	}
}

// cachedProductionBuildProjects memoizes initialized Git repositories by subdir and eval files.
var cachedProductionBuildProjects sync.Map

// studioProjectWithoutEvaluatorSums provides the agreed system and a test
// module that cannot prepare or check until its author adds go.sum.
func studioProjectWithoutEvaluatorSums(t *testing.T, subdir, owner string) (
	string, string, *ControlPlane, *genhighbay.ChangeCardResult,
) {
	t.Helper()
	files, system, deps, goMod := studioTwoServiceDesign(t)
	eval := map[string]string{
		"go.mod":           "module example.com/studiobuild/eval\n\ngo 1.27.3\n\nreplace example.com/studiobuild => ..\n",
		"design/design.go": "package design\n",
	}
	repo, project := productionBuildProject(t, subdir, eval)
	writeWorkspaceFiles(t, project, map[string]string{"go.mod": goMod, "go.sum": studioBuildSeed.goSum})
	productionBuildGit(t, project, "add", "go.mod", "go.sum")
	productionBuildGit(t, repo, "commit", "--quiet", "-m", "Pin the system module")
	cp := newControlPlane(t, Options{
		WorkspaceDir: project, Team: &TeamBinding{Owner: owner, Service: &teamServiceFixture{}},
	})
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	card := confirmStudioChange(t, cp, "chg", base, files, goMod, deps, system)
	return repo, project, cp, card
}

// productionBuildProject creates and commits only trusted fixture files, with
// explicit local identity and no hooks/signing, for the real production owners.
func productionBuildProject(
	t *testing.T, subdir string, eval map[string]string,
) (string, string) {
	t.Helper()
	h := sha256.New()
	h.Write([]byte(subdir))
	h.Write([]byte{0})
	for _, k := range slices.Sorted(maps.Keys(eval)) {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(eval[k]))
		h.Write([]byte{0})
	}
	key := hex.EncodeToString(h.Sum(nil))
	actual, _ := cachedProductionBuildProjects.LoadOrStore(key, &cachedFixtureTree{})
	entry := actual.(*cachedFixtureTree)
	entry.once.Do(func() {
		entry.owner = t.Name()
		seedRepo, err := os.MkdirTemp("", "highbay-prod-build-fixture-*")
		if err != nil {
			entry.err = err
			return
		}
		defer os.RemoveAll(seedRepo)
		seedProject := filepath.Join(seedRepo, subdir)
		files := map[string]string{"go.mod": "module example.com/shop\n\ngo 1.27.3\n"}
		for name, content := range eval {
			files["eval/"+name] = content
		}
		for rel, content := range files {
			target := filepath.Join(seedProject, rel)
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				entry.err = err
				return
			}
			if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
				entry.err = err
				return
			}
		}
		if err := initCommittedFixtureGit(seedRepo); err != nil {
			entry.err = err
			return
		}
		entry.entries, entry.err = snapshotFixtureTree(seedRepo)
		entry.ready = entry.err == nil
	})
	require.NoError(t, entry.err)
	require.Truef(t, entry.ready, "production build fixture setup failed in %s", entry.owner)
	repo := realTempDir(t)
	require.NoError(t, materializeFixtureTree(repo, entry.entries))
	return repo, filepath.Join(repo, subdir)
}

// productionBuildGit reads the real owner's Git postconditions without shell
// interpretation. It starts no authored program and receives no standard input.
func productionBuildGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo, "-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

// reviewProject makes a production project and control plane that records
// registrations.
func reviewProject(t *testing.T, opts Options) (string, string, *ControlPlane, *[]BuildFolders) {
	t.Helper()
	repo, project := productionBuildProject(t, ".", reviewEval)
	f := &teamServiceFixture{}
	var registered []BuildFolders
	f.register = func(_ context.Context, folders BuildFolders) error {
		registered = append(registered, folders)
		return nil
	}
	opts.WorkspaceDir = project
	opts.Team = &TeamBinding{Owner: "alice@example.com", Service: f}
	cp := newControlPlane(t, opts)
	return repo, project, cp, &registered
}
