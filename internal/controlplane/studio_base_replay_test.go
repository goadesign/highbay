// This file exercises Studio dependency recovery across a dropped build and
// interruptions while rechecking an already accepted slice.
package controlplane

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUpdateDependenciesKeepsStoppedBase takes the Builder's copy turn while
// the target is ready, then saves a stopped base transition before the caller
// obtains the base-generation lock and can replay it.
func TestUpdateDependenciesKeepsStoppedBase(t *testing.T) {
	cp := newBuildControlPlane(t, Options{CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute})
	card := buildableChange(t, cp, "stopped-dependencies")
	saved := numberedTargetFixture(t, cp, card, 1)
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	cp.baseGenMu.Lock()
	releaseBase := sync.OnceFunc(cp.baseGenMu.Unlock)
	defer releaseBase()
	builder := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	type updateOutcome struct {
		result *genhighbay.UpdateDependenciesResult
		err    error
	}
	done := make(chan updateOutcome, 1)
	go func() {
		result, err := cp.UpdateDependencies(builder)
		done <- updateOutcome{result: result, err: err}
	}()
	require.Eventually(t, func() bool { return len(cp.builderSlotTurns[0]) == 1 }, 5*time.Second, 10*time.Millisecond)

	target := saved.Targets[0].buildTarget
	id, err := newStudioAttemptID()
	require.NoError(t, err)
	target.ID, target.Cause = id, buildTargetDependencies
	saved.PendingBaseGen = &pendingBaseGeneration{
		Generation: 1,
		GoMod:      "module example.com/shop\n\ngo 1.27.3\n",
		Target:     &target,
	}
	saved.TargetSetup = buildTargetSetup{State: "stopped", Step: "carry_work", Reason: "Fixture needs the operator."}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	releaseBase()
	outcome := receive(t, done)
	assert.Nil(t, outcome.result)
	assertRefusalSays(t, outcome.err, "conflict", "The Build setup is stopped. The project owner must review it")
	current := mustOpenBuildFile(t, cp)
	assert.Equal(t, saved.TargetSetup, current.TargetSetup)
	assert.Equal(t, saved.PendingBaseGen, current.PendingBaseGen)
	assert.Equal(t, saved.BaseGeneration, current.BaseGeneration)
	assert.Empty(t, productionBuildGit(t, cp.currentWorkspaceDir(), "branch", "--list", testwriter.BaseBranch(1, 1)))
}

// TestStudioDropWhileResolvingDependencies observes a Builder resolving root
// dependencies while the user drops the build. The older caller must stop at
// the saved drop decision, before it can publish a new base or update a copy.
func TestStudioDropWhileResolvingDependencies(t *testing.T) {

	resolving, resume := make(chan error, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	daemon := newFakeCheckGo(t)
	daemon.onRun = func(container *checkGoCommand) (string, string, int) {
		if len(container.Args) < 2 || container.Args[0] != "list" || container.Args[1] != "-mod=mod" {
			return "", "", 0
		}
		mod := filepath.Join(container.Dir, "go.mod")
		if raw, err := os.ReadFile(mod); err == nil {
			resolving <- os.WriteFile(mod, append(raw, []byte("\n// dependency resolved before drop\n")...), 0o600)
			<-resume
			return "", "", 0
		}
		return "", "no staged root module", 1
	}

	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) { opts.CheckHelper = daemon.checkHelper(t) })
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")
	files, evaluation, deps, goMod := studioTwoServiceDesign(t)
	card := confirmStudioChange(t, cp, "chg-drop-update", head, files, goMod, deps, evaluation)
	user := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	builder := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
	started, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	assignment, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	livePath := filepath.Join(assignment.WorkingFolder, "go.mod")
	before, err := os.ReadFile(livePath)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(builder, 50*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := cp.UpdateDependencies(ctx)
		done <- err
	}()
	select {
	case err := <-resolving:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	dropped, err := cp.DropBuild(user, &genhighbay.DropBuildPayload{
		ChangeID: card.ChangeID, StartedAt: started.Build.StartedAt,
	})
	require.NoError(t, err)
	droppedStarted, ok := dropped.Build.AsStarted()
	require.True(t, ok)
	require.Equal(t, genhighbay.BuildDispositionKindDropped, droppedStarted.Taking.Kind())
	release()
	assert.Error(t, <-done, "the old Builder call must refuse publication after the drop")

	assert.Empty(t, productionBuildGit(t, repo, "branch", "--list", testwriter.BaseBranch(1, 1)))
	after, err := os.ReadFile(livePath)
	require.NoError(t, err)
	assert.Equal(t, before, after, "a completed drop keeps the preserved Builder checkout")
}

// TestStudioBaseReplayKeepsCheckedSlice retains the accepted proof on an
// interrupted check and binds a completed replay to the retained commit
// while its editing branch remains checked out at the original commit.
func TestStudioBaseReplayKeepsCheckedSlice(t *testing.T) {
	checkGo := newFakeCheckGo(t)

	for _, caseName := range []string{"interrupted check", "already published slice", "Go commands that may still run"} {
		t.Run(caseName, func(t *testing.T) {
			repo := realTempDir(t)
			saved := codecOpenBuild()
			manifest := "module example.com/shop\n\ngo 1.27.3\n"
			productionBuildGit(t, repo, "init")
			productionBuildGit(t, repo, "config", "user.name", "Base Replay Test")
			productionBuildGit(t, repo, "config", "user.email", "base-replay-test@example.test")
			writeTree(t, repo, map[string]string{
				"go.mod":                  manifest,
				importguard.InventoryPath: `{"one":{"service_package":"gen/one","composition":"highbay","implementation_dir":"services/one","command_dir":"services/one/cmd/one","generated":[],"clients":[]}}`,
			})
			productionBuildGit(t, repo, "add", "go.mod", importguard.InventoryPath)
			productionBuildGit(t, repo, "commit", "-m", "Record initial manifests")
			base := productionBuildGit(t, repo, "rev-parse", "HEAD")
			writeTree(t, repo, map[string]string{"services/one/service.go": "package one\n"})
			productionBuildGit(t, repo, "add", "services/one/service.go")
			productionBuildGit(t, repo, "commit", "-m", "Implement the service")
			tip := productionBuildGit(t, repo, "rev-parse", "HEAD")
			tree := productionBuildGit(t, repo, "rev-parse", "HEAD^{tree}")
			ref := "refs/heads/" + testwriter.SliceBranch(saved.Number, "one")
			productionBuildGit(t, repo, "update-ref", ref, tip)
			saved.Base = base
			saved.Answers = []*genhighbay.ConfirmedAnswer{}
			saved.Examples = []*genhighbay.AcceptanceExample{}
			saved.PreservedBehaviors = []string{}
			saved.AttemptID = strings.Repeat("d", 32)
			saved.BaseCommits = map[int]string{0: base}
			saved.Slices = []sliceAssignment{{
				ServiceKey: "one", State: "checked", WorkerSlot: -1,
				SliceCommit: tip, TreeDigest: tree, ProofDigest: "original-proof",
			}}
			saved.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder"}}
			saved.PendingBaseGen = &pendingBaseGeneration{
				Generation: 1,
				GoMod:      manifest + "// Resolved dependencies\n",
			}
			if caseName != "interrupted check" {
				productionBuildGit(t, repo, "switch", "-c", "project", base)
				saved.Roles = buildRolesBuilderOnly
				saved.RequestRevision = strings.Repeat("a", 64)
				target := buildTarget{
					ID: strings.Repeat("b", 32), DesignCommit: saved.DesignCommit, ProjectCommit: base, ProjectBranch: "project",
					Agreements: []buildAgreement{{ChangeID: saved.ChangeID, RequestRevision: saved.RequestRevision}},
					Cause:      buildTargetAgreement,
				}
				saved.Targets = []publishedBuildTarget{{buildTarget: target, BaseCommit: base, UsesExistingSuite: true}}
				saved.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
				target.ID, target.Cause = strings.Repeat("c", 32), buildTargetDependencies
				saved.PendingBaseGen.Target = &target
			}
			copy, err := testwriter.MakeCopy(t.Context(), repo, testwriter.BuilderRole,
				testwriter.SliceBranch(saved.Number, "one"), tip)
			require.NoError(t, err)
			manifestPath := filepath.Join(copy.Project(), "go.mod")
			cards, err := openCardStore(realTempDir(t))
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, cards.files.Close()) })
			require.NoError(t, cards.saveOpenBuild(saved))
			cp := &ControlPlane{
				cards: cards, activeWorkspaceDir: repo, checkWorkDir: realTempDir(t),
				checkHelper: checkGo.checkHelper(t), checkTimeout: 30 * time.Second,
				serverCtx: t.Context(),
			}

			var previousRef string
			switch caseName {
			case "Go commands that may still run":
				// The server is stopping, and the recheck's helper kept its files.
				server, stop := context.WithCancel(t.Context())
				stop()
				cp.serverCtx = server
				standInCheckHelper(t, cp, checkHelperResult{Error: &checkHelperError{Message: "/private/kept-slice: group remains"}})
				var starts atomic.Int32
				standIn := cp.checkHelper
				cp.checkHelper = func() *exec.Cmd {
					starts.Add(1)
					return standIn()
				}
				require.NoError(t, cp.reconcilePendingBaseGeneration(t.Context()), "the saved stop is the outcome")
				stopped, found, err := cards.loadOpenBuild()
				require.NoError(t, err)
				require.True(t, found)
				assert.Equal(t, buildTargetSetup{
					State: "stopped", Step: "carry_work",
					Reason: "Highbay could not confirm that the Build setup's Go commands stopped, so it kept their files. " +
						"The person running Highbay must make sure none of them is still running before the Build setup runs again.",
				}, stopped.TargetSetup)
				assert.Equal(t, saved.PendingBaseGen, stopped.PendingBaseGen)
				assert.Equal(t, 0, stopped.BaseGeneration)
				assert.Equal(t, saved.Slices, stopped.Slices, "the slice is not judged by a recheck that did not finish")
				assert.Equal(t, tip, productionBuildGit(t, repo, "rev-parse", ref))
				// A restarted server reads the stop and does not replay the recheck.
				require.NoError(t, cp.reconcilePendingBaseGeneration(t.Context()))
				assert.EqualValues(t, 1, starts.Load())
				return
			case "interrupted check":
				t.Run("cancel", func(t *testing.T) {
					cancelStudioTransplant(t, cp)
					interrupted, found, err := cards.loadOpenBuild()
					require.NoError(t, err)
					require.True(t, found)
					assert.Equal(t, saved.PendingBaseGen, interrupted.PendingBaseGen)
					assert.Equal(t, 0, interrupted.BaseGeneration)
					assert.Equal(t, saved.Slices, interrupted.Slices)
					assert.Equal(t, tip, productionBuildGit(t, repo, "rev-parse", ref))
				})
			case "already published slice":
				t.Run("simulate process exit after checked commit retention", func(t *testing.T) {
					t.Setenv("GIT_COMMITTER_DATE", "2000-01-01T00:00:00Z")
					current := saved.PendingBaseGen
					next, err := cp.commitManifestBaseGeneration(
						t.Context(), repo, "", base, saved.Number, 1, current.GoMod, current.GoSum,
					)
					require.NoError(t, err)
					previous, conflict, err := testwriter.TransplantOntoBase(t.Context(), repo, base, next, tip)
					require.NoError(t, err)
					require.Empty(t, conflict)
					previousTree := productionBuildGit(t, repo, "rev-parse", previous+"^{tree}")
					previousRef, err = testwriter.RetainCheckedSlice(t.Context(), repo, testwriter.CheckedSlice{
						Number: saved.Number, Attempt: saved.AttemptID, Generation: 1,
						Service: "one", Base: next, Commit: previous, Tree: previousTree,
					})
					require.NoError(t, err)
				})
			}

			require.NoError(t, cp.reconcilePendingBaseGeneration(t.Context()))
			recovered, found, err := cards.loadOpenBuild()
			require.NoError(t, err)
			require.True(t, found)
			assert.Nil(t, recovered.PendingBaseGen)
			assert.Equal(t, 1, recovered.BaseGeneration)
			if saved.PendingBaseGen.Target != nil {
				assert.Equal(t, saved.PendingBaseGen.Target.ID, recovered.newestAcceptedTarget().ID)
				assert.Equal(t, recovered.CurrentBaseCommit(), recovered.writtenSuiteCommit())
				assert.Equal(t, buildRolesBuilderOnly, recovered.Roles)
			}
			assert.Equal(t, tip, productionBuildGit(t, repo, "rev-parse", ref))
			assert.Equal(t, tip, productionBuildGit(t, copy.Project(), "rev-parse", "HEAD"))
			assertFileContent(t, manifestPath, manifest)
			require.Len(t, recovered.Slices, 1)
			actual := recovered.Slices[0].SliceCommit
			if previousRef != "" {
				assert.Equal(t, previousRef, actual)
			}
			assert.Equal(t, actual, productionBuildGit(t, repo, "for-each-ref", "--format=%(objectname)", "refs/highbay/checked"))
			assert.Equal(t, "checked", recovered.Slices[0].State)
			assert.Equal(t, 1, recovered.Slices[0].BaseGeneration)
			require.NotNil(t, recovered.Slices[0].SourceBranch)
			assert.Equal(t, checkedSliceSource{Commit: tip, BaseGeneration: 0}, *recovered.Slices[0].SourceBranch)
			assert.Equal(t, computeSliceProofDigest(
				saved.AttemptID, 1, "one", actual, recovered.Slices[0].TreeDigest, "transplant",
			), recovered.Slices[0].ProofDigest)
			assert.NotEmpty(t, recovered.AssembledCommit)
		})
	}
}

// cancelStudioTransplant interrupts Git after replay published the shared base
// and before the checked slice can be transplanted.
func cancelStudioTransplant(t *testing.T, cp *ControlPlane) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	shim := t.TempDir()
	marker := filepath.Join(shim, "transplanting")
	require.NoError(t, os.WriteFile(filepath.Join(shim, "git"), []byte(`#!/bin/sh
for arg in "$@"; do
    if [ "$arg" = --merges ]; then
        touch "$HIGHBAY_TEST_STUDIO_GIT_MARKER"
        exec sleep 5
    fi
done
exec "$HIGHBAY_TEST_STUDIO_REAL_GIT" "$@"
`), 0o700))
	t.Setenv("HIGHBAY_TEST_STUDIO_REAL_GIT", realGit)
	t.Setenv("HIGHBAY_TEST_STUDIO_GIT_MARKER", marker)
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- cp.reconcilePendingBaseGeneration(ctx) }()
	require.NoError(t, waitForStudioGitMarker(ctx, marker), "replay reached the checked slice")
	cancel()
	assert.ErrorIs(t, <-done, context.Canceled)
}
