package controlplane

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStandaloneMigrationStopsWithoutLosingEvidence proves that a standalone
// start has its own identity, cannot race with a joint start, cannot advance
// after Stop, and can be started under a fresh authorization on the same commit.
func TestStandaloneMigrationStopsWithoutLosingEvidence(t *testing.T) {
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod": "module example.com/migrate\n\ngo 1.27\n", "main.go": "package main\nfunc main() {}\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", ".")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Go program")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))

	checking, releaseCheck := make(chan struct{}), make(chan struct{})
	signalCheck := sync.OnceFunc(func() { close(checking) })
	var testRuns atomic.Int32
	finishCheck := sync.OnceFunc(func() { close(releaseCheck) })
	defer finishCheck()
	daemon := newFakeCheckGo(t)
	daemon.setOnRun(func(command *checkGoCommand) (string, string, int) {
		if command.Args[0] == "test" {
			testRuns.Add(1)
			signalCheck()
			<-releaseCheck
		}
		return "ok", "", 0
	})
	team := &migrationNoticeGate{teamServiceFixture: &teamServiceFixture{}, notifying: make(chan ArchitectTask), release: make(chan struct{})}
	finishNotice := sync.OnceFunc(func() { close(team.release) })
	defer finishNotice()
	opts := Options{
		WorkspaceDir: repo, CardsDir: t.TempDir(), ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: daemon.checkHelper(t), CheckTimeout: time.Minute,
		Team: &TeamBinding{Owner: "owner", Service: team},
	}
	cp := newControlPlane(t, opts)
	user := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerGuide, CallerID: "architect"})
	p := &genhighbay.StartRepositoryMigrationPayload{
		SubmissionKey: "3f1c2b8a-6d4e-4f7a-9b1c-2d3e4f5a6b7a", Commit: commit,
		Branch:  "main",
		Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
	}
	first, err := cp.StartRepositoryMigration(user, p)
	require.NoError(t, err)
	select {
	case <-checking:
	case <-time.After(15 * time.Second):
		t.Fatal("the accepted migration did not start its baseline")
	}
	assert.Nil(t, first.FeatureChangeID)
	assert.True(t, first.CanStop)
	_, err = cp.StartRepositoryBrief(user, heldMigrationRequest(commit))
	assert.Equal(t, "conflict", goaErrorName(err))
	stop := &genhighbay.StopRepositoryMigrationPayload{ChangeID: first.MigrationChangeID}
	stopped, err := cp.StopRepositoryMigration(user, stop)
	require.NoError(t, err)
	assert.Equal(t, "stopped", stopped.State)
	finishCheck()
	cp.work.wait(checkWork)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption.Baseline)
	assert.Equal(t, "passed", workspace.Adoption.Baseline.State)
	assert.Nil(t, workspace.Migration)
	assert.Empty(t, workspace.Designing)
	assert.NotContains(t, team.calls, "wake-migration")
	baselineID := workspace.Adoption.Baseline.OpID
	assert.Equal(t, new("main"), workspace.Adoption.Repository.Branch)

	// Reopening from the same state directory does not revive a stopped start.
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	old, err := cp.StartRepositoryMigration(user, p)
	require.NoError(t, err)
	assert.Equal(t, stopped, old)
	_, err = cp.BeginMigrationChange(guide, &genhighbay.BeginMigrationChangePayload{
		ChangeID: old.MigrationChangeID, StartingCommit: commit, Brief: "Preserve the existing program.",
	})
	assert.Equal(t, "conflict", goaErrorName(err))

	p.SubmissionKey = "3f1c2b8a-6d4e-4f7a-9b1c-2d3e4f5a6b7b"
	adoptionTestGit(t, repo, "switch", "-c", "same-commit")
	_, err = cp.StartRepositoryMigration(user, p)
	assert.Equal(t, "conflict", goaErrorName(err), "a click for main cannot start on a different branch at the same commit")
	p.Branch = "same-commit"
	fresh, err := cp.StartRepositoryMigration(user, p)
	require.NoError(t, err)
	assert.NotEqual(t, old.MigrationChangeID, fresh.MigrationChangeID)
	var task ArchitectTask
	select {
	case task = <-team.notifying:
	case <-time.After(15 * time.Second):
		t.Fatal("the new authorization did not notify the Architect")
	}
	assert.Equal(t, fresh.MigrationChangeID, task.ChangeID)
	_, err = cp.StopRepositoryMigration(user, &genhighbay.StopRepositoryMigrationPayload{ChangeID: task.ChangeID})
	assert.Equal(t, "conflict", goaErrorName(err), "the claimed notification won the race with Stop")
	finishNotice()
	cp.work.wait(checkWork)
	framed, err := testchange.OpenedRequest(cp.BeginMigrationChange(guide, &genhighbay.BeginMigrationChangePayload{
		ChangeID: task.ChangeID, StartingCommit: task.StartingCommit, Brief: "Preserve the existing program.",
	}))
	require.NoError(t, err)
	assert.Equal(t, fresh.MigrationChangeID, framed.ChangeID)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	assert.Equal(t, "designing", workspace.Migration.State)
	assert.Nil(t, workspace.Migration.FeatureChangeID)
	assert.False(t, workspace.Migration.CanStop)
	assert.Equal(t, baselineID, workspace.Adoption.Baseline.OpID)
	assert.Equal(t, int32(1), testRuns.Load(), "the fresh authorization reused the check evidence")
	require.Len(t, workspace.Designing, 1)
	assert.Equal(t, framed.ChangeID, workspace.Designing[0].ChangeID)
}

// TestStandaloneMigrationStopsAfterTheFirstMerge stops a migration the
// Architect has not framed, after another change landed and the migration's
// branch moved on. Stop reads no checkout. A notice being sent when the
// server stopped holds Stop only until the restart, which leaves the notice
// for the owner's retry, and a stopped migration stays stopped.
func TestStandaloneMigrationStopsAfterTheFirstMerge(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod": "module example.com/migrate\n\ngo 1.27\n", "main.go": "package main\nfunc main() {}\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", ".")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Go program")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	daemon := newFakeCheckGo(t)
	daemon.setOnRun(func(*checkGoCommand) (string, string, int) { return "ok", "", 0 })
	team := &teamServiceFixture{}
	opts := Options{
		WorkspaceDir: repo, CardsDir: t.TempDir(), ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: daemon.checkHelper(t), CheckTimeout: time.Minute,
		Team: &TeamBinding{Owner: "owner", Service: team},
	}
	cp := newControlPlane(t, opts)
	user := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerUser})
	started, err := cp.StartRepositoryMigration(user, &genhighbay.StartRepositoryMigrationPayload{
		SubmissionKey: "5a4f1e6d-8b72-4da4-9fc0-6b7c8d9eafb5", Commit: commit, Branch: "main",
		Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	require.Equal(t, 1, slicesCount(team.calls, "wake-migration"))

	// Another change lands and the branch moves on. The server then stops
	// while it notifies the Architect again.
	saveLandingFixture(t, cp, commit)
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance the branch")
	cp.mu.Lock()
	start, err := cp.cards.loadStandaloneMigration(started.MigrationChangeID)
	if err == nil {
		start.Migration.Notice = "sending"
		err = cp.cards.saveStandaloneMigration(*start, false)
	}
	cp.mu.Unlock()
	require.NoError(t, err)
	stop := &genhighbay.StopRepositoryMigrationPayload{ChangeID: started.MigrationChangeID}
	_, err = cp.StopRepositoryMigration(user, stop)
	assert.Equal(t, "conflict", goaErrorName(err), "a notice being sent may reach the Architect")

	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Migration)
	assert.True(t, view.Migration.CanStop, "the restart leaves the interrupted notice for a retry")
	stopped, err := cp.StopRepositoryMigration(user, stop)
	require.NoError(t, err)
	assert.Equal(t, "stopped", stopped.State)

	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, view.Migration, "a restart does not revive a stopped migration")
	assert.Equal(t, 1, slicesCount(team.calls, "wake-migration"), "nothing sends the notice again")
}

// migrationNoticeGate holds delivery after the control plane has claimed it.
type migrationNoticeGate struct {
	*teamServiceFixture
	notifying chan ArchitectTask
	release   chan struct{}
}

// WakeArchitect reports the actual authorized notice before returning delivery.
func (g *migrationNoticeGate) WakeArchitect(ctx context.Context, notice ArchitectNotice) error {
	select {
	case g.notifying <- notice.Task:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-g.release:
		return g.teamServiceFixture.WakeArchitect(ctx, notice)
	case <-ctx.Done():
		return ctx.Err()
	}
}
