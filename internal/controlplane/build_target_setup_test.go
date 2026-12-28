package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFinishBuildSetupKeepsWork interrupts setup after the actual working
// copies exist, then retries and reads the same target from the service. A
// retry that stops again, and whose stop's flush fails, keeps the stop, starts
// nobody and says the stop is at risk. A retry whose save fails before it
// publishes runs nothing and is the declared unavailable. A retry whose save
// published but did not flush still prepares the target, and its answer is a
// fault that says so. A setup end Highbay couldn't record is a fault too.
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
	accepted, err := cp.AddToBuild(ctx, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.NoError(t, err)
	require.NotNil(t, accepted)
	var stopped *genhighbay.BuildTargetProgress
	require.Eventually(t, func() bool {
		build, getErr := cp.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
		if getErr != nil {
			return false
		}
		started, ok := build.Build.AsStarted()
		if !ok || started.TargetProgress == nil {
			return false
		}
		if started.TargetProgress.Setup.Progress.Kind() == genhighbay.BuildSetupStateKindStopped {
			stopped = started.TargetProgress
			return true
		}
		return false
	}, time.Minute, 25*time.Millisecond)
	require.NotNil(t, stopped)
	assert.Equal(t, accepted.Target, stopped.Target)
	assert.Equal(t, stopped, mustStartedBuild(t, cp, ctx, card.ChangeID).TargetProgress)
	refusal, ok := stopped.Setup.Progress.AsStopped()
	require.True(t, ok)
	assert.Equal(t, "prepare_workers", refusal.Step)
	assert.Contains(t, refusal.Reason, "fixture role registration stopped")
	base := productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testwriter.BaseBranch(1, 0))
	edit := filepath.Join(repo, testwriter.BuilderSlotRole(0).Folder, "unfinished.go")
	require.NoError(t, os.WriteFile(edit, []byte("package unfinished\n"), 0o600))

	retry := &genhighbay.FinishBuildSetupPayload{TargetID: stopped.Target.ID}
	starts := team.workerStarts()
	failBuildFlushOf(cp, func(saved buildFile) bool { return saved.TargetSetup.State == "stopped" })
	_, err = cp.FinishBuildSetup(ctx, retry)
	assertRefusalSays(t, err, "fault",
		"Highbay recorded where this build's setup stopped, but a disk error means restarting this computer can undo it.")
	stopped = mustStartedBuild(t, cp, ctx, card.ChangeID).TargetProgress
	assert.Equal(t, genhighbay.BuildSetupStateKindStopped, stopped.Setup.Progress.Kind())
	assert.Equal(t, starts, team.workerStarts(), "a stopped setup starts nobody")

	team.register = register
	staging := filepath.Join(cp.cards.dir, openBuildStagingFile)
	require.NoError(t, os.Mkdir(staging, 0o700))
	_, err = cp.FinishBuildSetup(ctx, retry)
	assertRefused(t, err, "unavailable")
	assert.Equal(t, stopped, mustStartedBuild(t, cp, ctx, card.ChangeID).TargetProgress)
	require.NoError(t, os.Remove(staging))
	failNextBuildFlush(cp)
	_, err = cp.FinishBuildSetup(ctx, retry)
	assertRefusalSays(t, err, "fault", "a disk error means restarting this computer can undo it")
	finished := mustStartedBuild(t, cp, ctx, card.ChangeID).TargetProgress
	assert.Equal(t, stopped.Target, finished.Target)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, finished.Setup.Progress.Kind())
	owned, err := cp.ownedTeam(ctx)
	require.NoError(t, err)
	unsaved := errors.New("save failed")
	_, err = cp.startPreparedBuildWorkers(ctx, owned, string(stopped.Target.ID), setupEnd{record: unsaved})
	assertRefusalSays(t, err, "fault", "Highbay couldn't record that this build's setup finished.")
	_, err = cp.startPreparedBuildWorkers(ctx, owned, string(stopped.Target.ID),
		setupEnd{failure: errors.New("preparation failed"), record: unsaved})
	assertRefusalSays(t, err, "fault", "its setup didn't finish, and Highbay couldn't record where it stopped")
	assert.Equal(t, base, productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testwriter.BaseBranch(1, 0)))
	contents, err := os.ReadFile(edit)
	require.NoError(t, err)
	assert.Equal(t, "package unfinished\n", string(contents))
}

// TestBuildTargetStartWorkersAcceptsWorkAndResumesCleanly verifies that:
//  1. During preparing(start_workers), workers can already read their
//     assignment instead of being refused with no_build; and
//  2. Resuming after a server restart or FinishBuildSetup on a published
//     successor target (BaseGeneration >= 1) in start_workers or
//     stopped(prepare_workers) completes without replaying g0 base publication.
func TestBuildTargetStartWorkersAcceptsWorkAndResumesCleanly(t *testing.T) {
	t.Parallel()
	repo, team, cp := newStudioBuildHarness(t)
	project := productionBuildGit(t, repo, "rev-parse", "HEAD")
	files, evaluated, deps, module := studioTwoServiceDesign(t)
	card := confirmStudioChange(t, cp, "chg-start-workers", project, files, module, deps, evaluated)
	user := asCaller(studioOwner, CallerUser)
	builder := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})

	startEntered, releaseStart := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(releaseStart) })
	defer releaseOnce()
	origStart := team.start
	team.start = func(ctx context.Context) (*genhighbay.ProjectTeam, error) {
		close(startEntered)
		select {
		case <-releaseStart:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if origStart != nil {
			return origStart(ctx)
		}
		return &genhighbay.ProjectTeam{Team: "team", Roles: []*genhighbay.ProjectTeamRole{}, Step: "ok"}, nil
	}

	_, err := cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.NoError(t, err)
	select {
	case <-startEntered:
	case <-time.After(time.Minute):
		require.FailNow(t, "build setup did not reach start_workers")
	}

	// While StartBuildWorkers is still running (preparing/start_workers),
	// GetBuilderAssignment must accept work rather than returning no_build.
	assign, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.True(t, assign.Read)
	releaseOnce()
	require.Eventually(t, func() bool {
		build, getErr := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
		if getErr != nil {
			return false
		}
		s, ok := build.Build.AsStarted()
		return ok && s.TargetProgress != nil && s.TargetProgress.Setup.Progress.Kind() == genhighbay.BuildSetupStateKindReady
	}, time.Minute, 25*time.Millisecond)

	// Simulate a published successor target (g1) stopped during prepare_workers
	// with BaseCommits[0] pointing elsewhere: FinishBuildSetup must use g1
	// (CurrentBaseCommit) and never replay g0.
	team.start = origStart
	cp.mu.Lock()
	saved, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)
	g0 := saved.BaseCommits[0]
	saved.BaseGeneration = 1
	saved.BaseCommits[0] = "0000000000000000000000000000000000000000"
	saved.BaseCommits[1] = g0
	targetID := saved.newestAcceptedTarget().ID
	saved.TargetSetup = buildTargetSetup{State: "stopped", Step: "prepare_workers", Reason: "simulated interruption"}
	require.NoError(t, cp.cards.saveOpenBuild(saved))
	cp.mu.Unlock()

	finished, err := cp.FinishBuildSetup(user, &genhighbay.FinishBuildSetupPayload{TargetID: genhighbay.BuildTargetID(targetID)})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, finished.Setup.Progress.Kind())

	// Also verify resumeSavedBuildSetup handles preparing(start_workers) directly
	// without replaying g0 base publication.
	cp.mu.Lock()
	saved, found, err = cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)
	saved.TargetSetup = buildTargetSetup{State: "preparing", Step: "start_workers"}
	require.NoError(t, cp.cards.saveOpenBuild(saved))
	cp.mu.Unlock()

	require.NoError(t, cp.resumeSavedBuildSetup())
	require.Eventually(t, func() bool {
		build, getErr := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
		if getErr != nil {
			return false
		}
		s, ok := build.Build.AsStarted()
		return ok && s.TargetProgress != nil && s.TargetProgress.Setup.Progress.Kind() == genhighbay.BuildSetupStateKindReady
	}, time.Minute, 25*time.Millisecond)

	// validateBuildTargets rejects an empty preparing step instead of silently
	// falling back to prepare_base.
	cp.mu.RLock()
	saved, found, err = cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	saved.TargetSetup = buildTargetSetup{State: "preparing", Step: ""}
	require.ErrorContains(t, validateBuildTargets(saved), "unknown step")
}

// TestReadAfterABuildAction reads the build after an owner's action. A failed
// read is a fault, so the page reads the build again, and a change of target
// stays the typed target_changed refusal.
func TestReadAfterABuildAction(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{}
	cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: "alice@example.com", Service: team}})
	user := asCaller("alice@example.com", CallerUser)
	a := orderedAgreementFixture(t, cp, "a-refunds")
	card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: a.ChangeID})
	require.NoError(t, err)
	saved := numberedTargetFixture(t, cp, card, 1)
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	_, err = cp.readBuildTarget(t.Context(), failingTeamRead{team}, saved.AttemptID)
	assertRefusalSays(t, err, "fault", buildReadAfterAction)
	_, err = cp.readBuildTarget(t.Context(), team, strings.Repeat("f", 32))
	var changed *genhighbay.BuildTargetChanged
	assert.ErrorAs(t, err, &changed)
}

// failingTeamRead is a team whose read of the workspace's team fails.
type failingTeamRead struct{ Team }

// ReadWorkspaceTeam fails as a team that cannot be read does.
func (failingTeamRead) ReadWorkspaceTeam(context.Context) (WorkspaceTeam, error) {
	return WorkspaceTeam{}, errors.New("team read failed")
}
