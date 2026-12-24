package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMigrationHoldsTheFeatureAndOpensOneMigration follows a browser decision
// through a real linked repository, the baseline helper, and Architect replay.
func TestMigrationHoldsTheFeatureAndOpensOneMigration(t *testing.T) {
	t.Parallel()

	daemon := newFakeCheckGo(t)

	repo := realTempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/migration\n\ngo 1.27\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600))
	writeWorkspaceFiles(t, repo, map[string]string{
		"gen/highbay_imports.json": shopInventoryFixture,
		"services/shop/shop.go":    "package shop\nimport _ \"example.com/migration/shared\"\n",
		"shared/state.go":          "package shared\nvar Enabled bool\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go", "gen/highbay_imports.json",
		"services/shop/shop.go", "shared/state.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Go service")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))

	running, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	daemon.setOnRun(func(container *checkGoCommand) (string, string, int) {
		if container.Args[0] == "test" {
			close(running)
			<-release
		}
		return "ok", "", 0
	})
	fixture := &teamServiceFixture{wakeErr: errors.New("the Architect was offline")}
	team := &TeamBinding{Owner: "owner", Service: fixture}
	cp := newControlPlane(t, Options{
		WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: daemon.checkHelper(t), CheckTimeout: time.Minute,
	})
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerGuide, CallerID: "architect"})
	begin := &genhighbay.BeginMigrationChangePayload{
		ChangeID: "change-unavailable", StartingCommit: commit,
		Brief: "Preserve behavior of the service at its existing entry point.",
	}
	_, err := cp.BeginMigrationChange(guide, begin)
	require.Equal(t, "not_found", goaErrorName(err))
	request := &genhighbay.StartRepositoryBriefPayload{
		SubmissionKey: "ed29bde1-6540-4e91-b861-ba7ce8a623ba",
		Commit:        commit, Brief: "Add a report after migration.",
		Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
		Attachments: []*genhighbay.TeamMessageAttachment{{
			Name: "notes.txt", MediaType: "text/plain", Data: []byte("The original feature constraints."),
		}},
	}
	_, err = cp.StartRepositoryBrief(user, request)
	require.ErrorContains(t, err, "choose an adoption strategy")
	request.Strategy = new(genhighbay.RepositoryStrategy("migrate_first"))
	// A Golden Path layout normally skips migration choices. A boundary
	// review must still allow a separate migration on the observed branch.
	inspected := repoclass.Inspection{GitRoot: repo, Class: repoclass.ClassGoaGoldenPath}
	target := adoptionTarget{Class: inspected.Class, Directory: repo, Commit: commit}
	review := &genhighbay.WorkspaceAdoption{NextAction: "review_service_imports", ServiceImports: &genhighbay.ServiceImportReview{
		Total: 1, Groups: []*genhighbay.ServiceImportGroup{{
			Policy: "Imports of shared module or design packages", Count: 1, File: "services/orders/order.go",
			Detail: "imports module package example.com/shop/shared outside this service's directory and generated contract",
		}},
		Migration: genhighbay.NewBoundaryMigrationAvailable(&genhighbay.MigrationAvailable{}),
	}}
	delivery := queuedRepositoryDelivery(commit, request.Service)
	delivery.Strategy = request.Strategy
	require.NoError(t, cp.admitRepositoryStrategy(user, inspected, target, review, delivery, nil, false))
	require.NotNil(t, delivery.Migration)
	assert.Equal(t, target, delivery.Migration.Target)
	assert.Empty(t, delivery.ImportCheck)

	feature, err := cp.StartRepositoryBrief(user, request)
	require.NoError(t, err)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	begin.ChangeID = workspace.Migration.MigrationChangeID
	select {
	case <-running:
	case <-time.After(15 * time.Second):
		t.Fatal("the baseline did not start for the queued feature")
	}
	second := *request
	second.SubmissionKey = "70a9ec31-f407-4409-b4b7-36eb45867d9b"
	_, err = cp.StartRepositoryBrief(user, &second)
	require.ErrorContains(t, err, "already has a saved migration")
	_, err = cp.BeginMigrationChange(guide, begin)
	require.ErrorContains(t, err, "needs a passing baseline")
	unblock()
	cp.work.wait(checkWork)
	assert.Contains(t, fixture.calls, "wake-migration")
	assert.NotContains(t, fixture.calls, "wake:"+feature.ChangeID)
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "retry")
	work, err := cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{Kind: ArchitectMigration, ChangeID: begin.ChangeID, StartingCommit: commit}, work)
	changes, err := cp.ListChanges(guide)
	require.NoError(t, err)
	assert.Equal(t, &genhighbay.MigrationAssignment{ChangeID: begin.ChangeID, StartingCommit: commit}, changes.MigrationToFrame)

	// The Architect may have read the workspace record before initialization
	// publishes the bound path. Its inspected target must suffice even when
	// the saved migration points at a different inode.
	cp.mu.Lock()
	held, loadErr := cp.loadMigrationAuthorization(begin.ChangeID)
	cp.mu.Unlock()
	require.NoError(t, loadErr)
	originalTarget := held.binding.Target
	held.binding.Target.Inode++
	cp.mu.Lock()
	saveErr := held.save(cp.cards)
	cp.mu.Unlock()
	require.NoError(t, saveErr)
	var publishing sync.WaitGroup
	publishing.Go(func() {
		cp.workspaceMu.Lock()
		defer cp.workspaceMu.Unlock()
		cp.activeWorkspaceDir = filepath.Join(repo, "initialized")
	})
	work, err = cp.NextArchitectTask(guide)
	publishing.Wait()
	cp.workspaceMu.Lock()
	cp.activeWorkspaceDir = repo
	cp.workspaceMu.Unlock()
	require.NoError(t, err)
	assert.Empty(t, work, "the Architect cannot open the migration for a different saved folder")
	held.binding.Target = originalTarget
	cp.mu.Lock()
	saveErr = held.save(cp.cards)
	cp.mu.Unlock()
	require.NoError(t, saveErr)

	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: feature.ChangeID})
	require.ErrorContains(t, err, "waiting for its repository migration")
	_, err = cp.RecordBriefOutcomes(guide, &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: feature.ChangeID,
		Direction: &genhighbay.BriefDesignDirection{
			SystemScope: "Build reports from existing records.",
			Outcomes:    []string{"The owner can download a report."},
		},
	})
	require.ErrorContains(t, err, "waiting for its repository migration")
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		ChangeID: feature.ChangeID, Commit: commit, Service: request.Service,
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
	})
	require.ErrorContains(t, err, "already has a migration strategy")
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		ChangeID: feature.ChangeID, Commit: commit,
		Service: genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}),
	})
	require.ErrorContains(t, err, "waiting for its repository migration")
	adoptionTestGit(t, repo, "switch", "-c", "another-branch")
	_, err = cp.BeginMigrationChange(guide, begin)
	require.ErrorContains(t, err, "original branch")
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "none")
	adoptionTestGit(t, repo, "switch", "main")
	fixture.wakeErr = nil
	fixture.calls = nil
	require.NoError(t, cp.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{ChangeID: feature.ChangeID}))
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "none")
	assert.Contains(t, fixture.calls, "wake-migration")
	assert.NotContains(t, fixture.calls, "wake:"+feature.ChangeID)
	migration, err := cp.BeginMigrationChange(guide, begin)
	require.NoError(t, err)
	require.NotNil(t, migration.Adoption.ServiceImports)
	assert.Equal(t, 1, migration.Adoption.ServiceImports.Total)
	known, err := cp.approvedServiceImports(user, repo, "", string(commit))
	require.NoError(t, err)
	assert.Empty(t, known, "a migration must fix the import rather than keep it")
	assert.NotEqual(t, feature.ChangeID, migration.ChangeID)
	replay, err := cp.BeginMigrationChange(guide, begin)
	require.NoError(t, err)
	assert.Equal(t, migration.ChangeID, replay.ChangeID)
	opened, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: migration.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, begin.Brief, opened.Brief)
	saved, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: feature.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, feature.Brief, saved.Brief)
	assert.Equal(t, feature.Attachments, saved.Attachments)
	assert.Nil(t, saved.ArchitectReadAt)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	assert.Equal(t, &feature.ChangeID, workspace.Migration.FeatureChangeID)
	assert.Equal(t, migration.ChangeID, workspace.Migration.MigrationChangeID)
	assert.Equal(t, "designing", workspace.Migration.State)
	changes, err = cp.ListChanges(guide)
	require.NoError(t, err)
	assert.Nil(t, changes.MigrationToFrame)
}

// assertMigrationBriefAction checks both places the owner can open the saved feature.
func assertMigrationBriefAction(
	t *testing.T, cp *ControlPlane, ctx context.Context, changeID string, expected genhighbay.BriefAction,
) {
	t.Helper()
	saved, err := cp.ReadSubmittedBrief(ctx, &genhighbay.ReadSubmittedBriefPayload{ChangeID: changeID})
	require.NoError(t, err)
	assert.Equal(t, expected, saved.Action)
	workspace, err := cp.GetWorkspace(ctx)
	require.NoError(t, err)
	index := slices.IndexFunc(workspace.Designing, func(row *genhighbay.WorkspaceChange) bool {
		return row.ChangeID == changeID
	})
	require.NotEqual(t, -1, index)
	assert.Equal(t, &expected, workspace.Designing[index].Action)
}
