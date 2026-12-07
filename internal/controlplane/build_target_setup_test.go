package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFinishBuildSetupKeepsWork interrupts setup after the actual working
// copies exist, then retries and reads the same target from the service.
func TestFinishBuildSetupKeepsWork(t *testing.T) {
	t.Parallel()
	repo, team, cp := newStudioBuildHarness(t)
	project := productionBuildGit(t, repo, "rev-parse", "HEAD")
	files, evaluated, deps, module := studioTwoServiceDesign(t)
	card := confirmStudioChange(t, cp, "chg-setup", project, files, module, deps, evaluated)
	ctx := asCaller(studioOwner, CallerUser)
	register := team.register
	team.register = func(_ context.Context, _ BuildFolders) error {
		return errors.New("fixture role registration stopped")
	}
	stopped, err := cp.AddToBuild(ctx, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.NoError(t, err)
	require.NotNil(t, stopped)
	assert.Equal(t, stopped, mustStartedBuild(t, cp, ctx, card.ChangeID).TargetProgress)
	refusal, ok := stopped.Setup.Progress.AsStopped()
	require.True(t, ok)
	assert.Equal(t, "prepare_workers", refusal.Step)
	assert.Contains(t, refusal.Reason, "fixture role registration stopped")
	base := productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testwriter.BaseBranch(1, 0))
	edit := filepath.Join(repo, testwriter.BuilderSlotRole(0).Folder, "unfinished.go")
	require.NoError(t, os.WriteFile(edit, []byte("package unfinished\n"), 0o600))

	team.register = register
	finished, err := cp.FinishBuildSetup(ctx, &genhighbay.FinishBuildSetupPayload{TargetID: stopped.Target.ID})
	require.NoError(t, err)
	assert.Equal(t, stopped.Target, finished.Target)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, finished.Setup.Progress.Kind())
	assert.Equal(t, finished, mustStartedBuild(t, cp, ctx, card.ChangeID).TargetProgress)
	assert.Equal(t, base, productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testwriter.BaseBranch(1, 0)))
	contents, err := os.ReadFile(edit)
	require.NoError(t, err)
	assert.Equal(t, "package unfinished\n", string(contents))
}
