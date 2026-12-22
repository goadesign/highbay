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
// generation is blocked, refuses a stale action, and preserves an active edit.
func TestAddBuildTargetKeepsTheBuilderCopy(t *testing.T) {
	t.Parallel()
	repo, _, cp := newStudioBuildHarness(t)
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
	working := filepath.Join(repo, testwriter.BuilderSlotRole(0).Folder, "services", "alpha", "unfinished.go")
	require.NoError(t, os.WriteFile(working, []byte("package alpha\n"), 0o600))
	oldBranch := productionBuildGit(t, filepath.Dir(working), "rev-parse", "HEAD")

	second := confirmStudioChange(t, cp, "chg-second", project, files, module, deps, evaluated)
	secondRef := &genhighbay.BuildAgreement{ChangeID: second.ChangeID, RequestRevision: second.RequestRevision}
	workspace, err := cp.GetWorkspace(ctx, nil)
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
	workspace, err = cp.GetWorkspace(ctx, nil)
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
		view, err := cp.GetWorkspace(ctx, nil)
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
}
