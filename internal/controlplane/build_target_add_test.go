package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAddBuildTargetKeepsTheBuilderCopy reads the accepted target while its
// generation is blocked, refuses a stale action, and preserves both an active
// edit and a queued service's editing branch.
func TestAddBuildTargetKeepsTheBuilderCopy(t *testing.T) {
	t.Parallel()
	daemon := newFakeCheckGo(t)
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) { opts.CheckHelper = daemon.checkHelper(t) })
	useStudioTwoServiceGeneration(t, cp)
	project := productionBuildGit(t, repo, "rev-parse", "HEAD")
	files, evaluated, deps, module := studioTwoServiceDesign(t)
	first := confirmStudioChange(t, cp, "chg-first", project, files, module, deps, evaluated)
	ctx := asCaller(studioOwner, CallerUser)
	firstRef := &genhighbay.BuildAgreement{ChangeID: first.ChangeID, RequestRevision: first.RequestRevision}
	opened, err := cp.AddToBuild(ctx, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{firstRef},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		build, getErr := cp.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: first.ChangeID})
		if getErr != nil {
			return false
		}
		started, ok := build.Build.AsStarted()
		if !ok || started.TargetProgress == nil {
			return false
		}
		if started.TargetProgress.Setup.Progress.Kind() == genhighbay.BuildSetupStateKindReady {
			opened = started.TargetProgress
			return true
		}
		return false
	}, time.Minute, 25*time.Millisecond)
	require.Equal(t, genhighbay.BuildSetupStateKindReady, opened.Setup.Progress.Kind())
	firstBuild := mustOpenBuildFile(t, cp)
	g0 := firstBuild.CurrentBaseCommit()
	queuedBranch := testwriter.SliceBranch(firstBuild.Number, "beta")
	const betaFile = "services/beta/earlier.go"
	const betaContent = "package beta\n\nconst Earlier = true\n"
	queuedTip := commitStudioMutation(t, repo, g0, queuedBranch, map[string]string{betaFile: betaContent})
	working := filepath.Join(repo, testwriter.BuilderSlotRole(0).Folder, "services", "alpha", "unfinished.go")
	require.NoError(t, os.WriteFile(working, []byte("package alpha\n"), 0o600))
	oldBranch := productionBuildGit(t, filepath.Dir(working), "rev-parse", "HEAD")

	second := confirmStudioChange(t, cp, "chg-second", project, files, module, deps, evaluated)
	secondRef := &genhighbay.BuildAgreement{ChangeID: second.ChangeID, RequestRevision: second.RequestRevision}
	workspace, err := cp.GetWorkspace(ctx)
	require.NoError(t, err)
	require.Equal(t, []*genhighbay.BuildAgreement{secondRef}, workspace.ReadyAgreements)
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	cp.studioGenerate = func(ctx context.Context, snapshot designeval.ModuleSnapshot) (map[string][]byte, error) {
		close(entered)
		select {
		case <-release:
			return cp.evaluator.Generate(ctx, snapshot)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	observed := genhighbay.NewActiveBuildStateCurrentTarget(&genhighbay.ActiveBuildStateBranchCurrentTarget{TargetID: opened.Target.ID})
	accepted, err := cp.AddToBuild(ctx, &genhighbay.AddToBuildPayload{Agreements: []*genhighbay.BuildAgreement{secondRef}, Base: observed})
	require.NoError(t, err)
	select {
	case <-entered:
	case <-time.After(time.Minute):
		t.Fatal("the accepted target did not reach generation")
	}
	require.Equal(t, []*genhighbay.BuildAgreement{firstRef, secondRef}, accepted.Target.Agreements)
	assert.Equal(t, opened.Target, accepted.PreviousTarget)
	workspace, err = cp.GetWorkspace(ctx)
	require.NoError(t, err)
	require.NotNil(t, workspace.OpenBuild)
	assert.Equal(t, secondRef.ChangeID, workspace.OpenBuild.ChangeID)
	assert.Equal(t, secondRef.RequestRevision, workspace.OpenBuild.RequestRevision)
	_, err = cp.AddToBuild(ctx, &genhighbay.AddToBuildPayload{Agreements: []*genhighbay.BuildAgreement{firstRef}, Base: observed})
	var stale *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &stale)
	assert.Equal(t, accepted.Target, stale.Target)
	assert.Equal(t, oldBranch, productionBuildGit(t, filepath.Dir(working), "rev-parse", "HEAD"))

	unblock()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		view, err := cp.GetWorkspace(ctx)
		if !assert.NoError(c, err) || !assert.NotNil(c, view.OpenBuild) || !assert.NotNil(c, view.OpenBuild.TargetProgress) {
			return
		}
		assert.Equal(c, genhighbay.BuildSetupStateKindReady, view.OpenBuild.TargetProgress.Setup.Progress.Kind())
		assert.Equal(c, accepted.Target, view.OpenBuild.TargetProgress.Target)
	}, time.Minute, 100*time.Millisecond)
	contents, err := os.ReadFile(working)
	require.NoError(t, err)
	assert.Equal(t, "package alpha\n", string(contents))
	assert.Equal(t, oldBranch, productionBuildGit(t, filepath.Dir(working), "rev-parse", "HEAD"))
	current := mustStartedBuild(t, cp, ctx, second.ChangeID)
	require.Equal(t, "beta", current.Slices[1].ServiceKey)
	assert.Equal(t, "queued", current.Slices[1].State)
	assert.Equal(t, new(opened.Target.ID), current.Slices[1].AdoptedTargetID)
	assert.Equal(t, new("waiting"), current.Slices[1].UpdateState)
	assert.Equal(t, queuedTip, productionBuildGit(t, repo, "rev-parse", "refs/heads/"+queuedBranch))

	// Finishing the active edit releases the slot. The queued branch must adopt
	// the new base when the Builder reads it, with the earlier commit intact.
	productionBuildGit(t, filepath.Dir(working), "add", "--", filepath.Base(working))
	productionBuildGit(t, filepath.Dir(working), "commit", "-m", "Save the active Alpha edit")
	builder := asCaller(studioOwner, CallerBuilder)
	_, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	checked, err := cp.CheckProject(builder)
	require.NoError(t, err)
	require.True(t, requireCheckCompleted(t, checked).Passed)
	assignment, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, queuedBranch, assignment.Branch)
	base := mustOpenBuildFile(t, cp).CurrentBaseCommit()
	assert.Equal(t, base, assignment.BaseCommit)
	tip := productionBuildGit(t, assignment.WorkingFolder, "rev-parse", "HEAD")
	contains, err := buildCommitInHistory(t.Context(), repo, base, tip)
	require.NoError(t, err)
	assert.True(t, contains, "the queued service's checkout contains the base it was assigned")
	assertFileContent(t, filepath.Join(assignment.WorkingFolder, betaFile), betaContent)
}
