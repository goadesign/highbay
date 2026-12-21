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

var (
	// reviewEval is a minimal test module used by the production build-start tests.
	reviewEval = map[string]string{
		"go.mod":           "module example.com/shop/eval\n\ngo 1.27.3\n",
		"design/design.go": "package design\n",
	}

	// cachedProductionBuildProjects memoizes initialized Git repositories by subdir and eval files.
	cachedProductionBuildProjects sync.Map
)

// TestStartBuildUsesTheProductionCopy checks the real production copies for
// a system at the Git root or nested inside it. Reading the tester's copy
// reports its missing go.sum without changing the original repository.
func TestStartBuildUsesTheProductionCopy(t *testing.T) {
	t.Parallel()
	for _, subdir := range []string{".", "apps/shop"} {
		t.Run(subdir, func(t *testing.T) {
			repo, project, cp, card := studioProjectWithoutEvaluatorSums(t, subdir, studioOwner)
			ready, err := addSingleAgreement(cp, asCaller(studioOwner, CallerUser), &genhighbay.BuildAgreement{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			})
			require.NoError(t, err)
			assert.Equal(t, genhighbay.WrittenTestProgressKindAssigned, ready.Build.TestWriter.Tests.Kind())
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
			assignment, err := getTestWriterMaterial(cp, asCaller(studioOwner, CallerTestWriter))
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

			_, err := addSingleAgreement(cp, asCaller(studioOwner, CallerUser), &genhighbay.BuildAgreement{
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

// TestStartBuildCanceledDuringBaseGeneration cancels compilation after the
// agreement has been accepted. Build setup stops with the phase that was
// running and leaves its target available to retry, without any published refs
// or registered workers.
func TestStartBuildCanceledDuringBaseGeneration(t *testing.T) {
	for _, tc := range []struct {
		name           string
		previousDesign bool
		phase          string
	}{
		{name: "generate_base", phase: "generate base contracts and clients"},
		{
			name:           "evaluate_previous_design",
			previousDesign: true,
			phase:          "evaluate the previous design at the build base",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertBasePreparationCancellation(t, tc.previousDesign, tc.phase)
		})
	}
}

// assertBasePreparationCancellation verifies the saved failure names the phase
// canceled by the server and leaves no published work.
func assertBasePreparationCancellation(t *testing.T, previousDesign bool, expectedPhase string) {
	t.Helper()
	repo, team, cp := newStudioBuildHarness(t)
	if previousDesign {
		const previous = "design/previous.go"
		writeWorkspaceFiles(t, repo, map[string]string{previous: "package design\n"})
		productionBuildGit(t, repo, "add", previous)
		productionBuildGit(t, repo, "commit", "-m", "Record previous design")
	}
	card := confirmTwoServiceBuild(t, cp, repo, "chg")
	bin := t.TempDir()
	reached := filepath.Join(bin, "compiler-started")
	script := "#!/bin/sh\n: > " + shquote.Quote(reached) + "\nexec sleep 60\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	phase := make(chan context.CancelFunc, 4)
	cp.buildStartWithTimeout = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		work, cancel := context.WithCancel(ctx)
		phase <- cancel
		return work, cancel
	}
	started, err := cp.AddToBuild(asCaller(studioOwner, CallerUser), &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		}},
		Base: genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.NoError(t, err)
	require.Equal(t, genhighbay.BuildSetupStateKindPreparing, started.Setup.Progress.Kind(),
		"AddToBuild must return immediately while base generation runs asynchronously")
	prep, ok := started.Setup.Progress.AsPreparing()
	require.True(t, ok)
	assert.Equal(t, "prepare_base", prep.Step)

	// First deadline belongs to startStudioBuild admission; second belongs to prepareTargetTransitions.
	admissionCancel := receive(t, phase)
	defer admissionCancel()
	prepCancel := receive(t, phase)
	defer prepCancel()
	require.Eventually(t, func() bool {
		_, err := os.Stat(reached)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "the compiler was reached during initial base generation")
	prepCancel()

	require.Eventually(t, func() bool {
		view, readErr := cp.GetBuild(asCaller(studioOwner, CallerUser), &genhighbay.GetBuildPayload{
			ChangeID: card.ChangeID,
		})
		if readErr != nil {
			return false
		}
		build, startedOK := view.Build.AsStarted()
		if !startedOK || build.TargetProgress == nil ||
			build.TargetProgress.Setup.Progress.Kind() != genhighbay.BuildSetupStateKindStopped {
			return false
		}
		stopped, stoppedOK := build.TargetProgress.Setup.Progress.AsStopped()
		if !stoppedOK {
			return false
		}
		assert.Equal(t, "prepare_base", stopped.Step)
		assert.Contains(t, stopped.Reason, expectedPhase)
		if previousDesign {
			assert.Contains(t, stopped.Reason, context.Canceled.Error())
		}
		return true
	}, 10*time.Second, 20*time.Millisecond, "canceled initial preparation must transition setup to stopped at prepare_base")
	assert.Empty(t, productionBuildGit(t, repo, "for-each-ref", "refs/heads/highbay/"))
	assert.Nil(t, team.lastRegisteredFolders())
}

// studioProjectWithoutEvaluatorSums provides the agreed system and a test
// module that cannot prepare or check until its author adds go.sum.
func studioProjectWithoutEvaluatorSums(t *testing.T, subdir, owner string) (
	string, string, *ControlPlane, *genhighbay.ChangeCard,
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
	cmd := exec.CommandContext(
		t.Context(),
		"git",
		append([]string{
			"-C", repo,
			"-c", "user.name=Highbay Test",
			"-c", "user.email=test@example.com",
			"-c", "commit.gpgsign=false",
			"-c", "maintenance.auto=false",
			"-c", "gc.auto=0",
		}, args...)...,
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

// waitForGitRef waits for an asynchronously synthesized branch ref to appear
// and returns its commit hash. Build start launches base synthesis in the
// background, so a test that reads the base ref right after starting a build
// must wait for the ref instead of assuming synthesis has already finished.
func waitForGitRef(t *testing.T, repo string, ref string) string {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		cmd := exec.CommandContext(t.Context(), "git", "-C", repo, "rev-parse", ref)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return strings.TrimSpace(string(out))
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for git ref %s in %s: %v: %s", ref, repo, err, out)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// reviewProject makes a production project and control plane for assignment and report tests.
func reviewProject(t *testing.T, opts Options) (string, string, *ControlPlane) {
	t.Helper()
	repo, project := productionBuildProject(t, ".", reviewEval)
	opts.WorkspaceDir = project
	opts.Team = &TeamBinding{Owner: "alice@example.com", Service: &teamServiceFixture{}}
	cp := newControlPlane(t, opts)
	return repo, project, cp
}
