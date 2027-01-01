package controlplane

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/testchange"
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
		Progress:      "start",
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
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: commit, Service: request.Service,
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
	})
	require.ErrorContains(t, err, "already has a migration strategy")
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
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
	migration, err := testchange.OpenedRequest(cp.BeginMigrationChange(guide, begin))
	require.NoError(t, err)
	require.NotNil(t, migration.Adoption.ServiceImports)
	assert.Equal(t, 1, migration.Adoption.ServiceImports.Total)
	known, err := cp.approvedServiceImports(user, repo, "", string(commit))
	require.NoError(t, err)
	assert.Empty(t, known, "a migration must fix the import rather than keep it")
	assert.NotEqual(t, feature.ChangeID, migration.ChangeID)
	replay, err := testchange.OpenedRequest(cp.BeginMigrationChange(guide, begin))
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
	// The person's Start migration authorized the framed migration's own
	// request, so neither it nor the held feature offers another Start.
	assertMigrationBriefAction(t, cp, user, migration.ChangeID, "none")
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "none")
	changes, err = cp.ListChanges(guide)
	require.NoError(t, err)
	assert.Nil(t, changes.MigrationToFrame)
}

// TestMigrationContinuesAfterChecksPassAway covers a migration whose
// baseline passes while another commit is checked out. On return the owner
// plans it once through the shared continue operation; a page from an
// earlier moment never sends a second notice.
func TestMigrationContinuesAfterChecksPassAway(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		feature bool
	}{
		{name: "standalone migration"},
		{name: "feature behind its migration", feature: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newHeldBaselineProject(t)
			saved := startAwayMigration(t, f, row.feature)
			f.passAway(t)

			elsewhere := readAwayMigration(t, f)
			assert.NotEqual(t, "ready_to_plan", elsewhere.State, "nothing is ready on another commit")
			f.returnToChecked(t)

			migration := readAwayMigration(t, f)
			assert.Equal(t, "ready_to_plan", migration.State)
			assert.Equal(t, f.commit, migration.StartingCommit)
			if row.feature {
				assertMigrationBriefAction(t, f.cp, f.user, saved, "continue")
			}
			changes, err := f.cp.ListChanges(f.guide)
			require.NoError(t, err)
			assert.Equal(t, &genhighbay.MigrationAssignment{
				ChangeID: migration.MigrationChangeID, StartingCommit: f.commit,
			}, changes.MigrationToFrame)
			assert.Empty(t, migrationWakes(f))

			// A page that showed the migration on another starting commit,
			// such as a feature's migration since restarted, is refused.
			stale := &genhighbay.ContinueRepositoryDesignPayload{ChangeID: saved, Commit: f.away}
			err = f.cp.ContinueRepositoryDesign(f.user, stale)
			assert.Equal(t, "conflict", goaErrorName(err))
			assert.ErrorContains(t, err, "This page was out of date. It sent no new message.")
			assert.Empty(t, migrationWakes(f))

			continued := &genhighbay.ContinueRepositoryDesignPayload{ChangeID: saved, Commit: f.commit}
			require.NoError(t, f.cp.ContinueRepositoryDesign(f.user, continued))
			assert.Equal(t, []string{"wake-migration"}, migrationWakes(f))
			assert.Equal(t, "waiting_for_architect", readAwayMigration(t, f).State)
			assert.Equal(t, "conflict", goaErrorName(f.cp.ContinueRepositoryDesign(f.user, continued)),
				"a second click finds the notice sent")

			_, err = f.cp.BeginMigrationChange(f.guide, &genhighbay.BeginMigrationChangePayload{
				ChangeID: migration.MigrationChangeID, StartingCommit: f.commit,
				Brief: "Preserve the existing program.",
			})
			require.NoError(t, err)
			// Framing saves a request under the migration's ID with a sent
			// delivery, so continuing it again finds nothing outstanding.
			assert.Equal(t, "conflict", goaErrorName(f.cp.ContinueRepositoryDesign(f.user, continued)))
			assert.Equal(t, []string{"wake-migration"}, migrationWakes(f))

			// The framed request holds the person's Start migration on the
			// migration's saved checkout only. On another commit it offers
			// nothing, and the Architect is told to wait for the checkout.
			framed := migration.MigrationChangeID
			adoptionTestGit(t, f.opts.WorkspaceDir, "switch", "away")
			_, err = f.cp.GetBrief(f.guide, &genhighbay.GetBriefPayload{ChangeID: framed})
			require.NoError(t, err)
			assertMigrationBriefAction(t, f.cp, f.user, framed, "none")
			f.returnToChecked(t)
			assertMigrationBriefAction(t, f.cp, f.user, framed, "continue")
			// A Start from a page read earlier repeats nothing on the saved
			// scope and is refused on another; neither changes the request.
			f.cp.mu.RLock()
			before, _, loadErr := f.cp.cards.loadBrief(framed)
			f.cp.mu.RUnlock()
			require.NoError(t, loadErr)
			start := &genhighbay.StartSavedRepositoryBriefPayload{
				Progress: "start", ChangeID: framed, Commit: f.commit,
				Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
			}
			_, err = f.cp.StartSavedRepositoryBrief(f.user, start)
			assert.NoError(t, err)
			start.Strategy = new(genhighbay.RepositoryStrategy("adopt_with_request"))
			_, err = f.cp.StartSavedRepositoryBrief(f.user, start)
			assert.Equal(t, "conflict", goaErrorName(err))
			f.cp.mu.RLock()
			after, _, loadErr := f.cp.cards.loadBrief(framed)
			f.cp.mu.RUnlock()
			require.NoError(t, loadErr)
			assert.Equal(t, before, after)
			assert.Zero(t, f.wakes("wake-brief-ready:"+framed))
			// The owed follow-up goes out once, from a restart or from the
			// owner's Continue, and the page and Work agree after a restart.
			// Behind a feature, the held feature is queued on the same commit
			// too, so only the standalone migration leaves the framed request
			// alone in the restart's step.
			if row.feature {
				require.NoError(t, f.continueDesign(framed, f.commit))
			} else {
				f.reopen(t)
			}
			assert.Equal(t, 1, f.wakes("wake-brief-ready:"+framed))
			f.reopen(t)
			assert.Equal(t, 1, f.wakes("wake-brief-ready:"+framed))
			assertMigrationBriefAction(t, f.cp, f.user, framed, "none")
		})
	}
	t.Run("another baseline replaced the ready result", func(t *testing.T) {
		t.Parallel()
		f := newHeldBaselineProject(t)
		saved := startAwayMigration(t, f, false)
		f.passAway(t)
		f.returnToChecked(t)
		ready := readAwayMigration(t, f)
		require.Equal(t, "ready_to_plan", ready.State)
		require.Equal(t, f.commit, ready.StartingCommit)

		// A second session checks another commit, then returns to the
		// migration's starting commit before the stale page sends Continue.
		adoptionTestGit(t, f.opts.WorkspaceDir, "switch", "away")
		alternate, err := f.cp.RunBaselineCheck(f.user, &genhighbay.RunBaselineCheckPayload{Commit: f.away})
		require.NoError(t, err)
		f.cp.work.wait(checkWork)
		f.returnToChecked(t)

		workspace, err := f.cp.GetWorkspace(f.user)
		require.NoError(t, err)
		require.NotNil(t, workspace.Adoption)
		require.NotNil(t, workspace.Adoption.Baseline)
		require.Equal(t, alternate.OpID, workspace.Adoption.Baseline.OpID)
		require.Equal(t, "passed", workspace.Adoption.Baseline.State)
		require.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), workspace.Adoption.NextAction)
		require.NotNil(t, workspace.Migration)
		require.Equal(t, "checkout_changed", workspace.Migration.State)

		srv := roleServer(t, f.cp)
		path := "/workspace/adoption/changes/" + saved + "/continue"
		body := `{"commit":"` + string(f.commit) + `"}`
		status, response := httpCall(t, srv.URL, "user", http.MethodPost, path, body)
		assert.Equal(t, http.StatusConflict, status, response)
		assert.Contains(t, response, `"name":"conflict"`)
		assert.Contains(t, response, "This page was out of date. It sent no new message.")
		assert.Empty(t, migrationWakes(f))
		assert.Equal(t, workspace.Migration, readAwayMigration(t, f))
	})
	t.Run("Continue refusals keep recovery", func(t *testing.T) {
		t.Parallel()
		f := newHeldBaselineProject(t)
		saved := startAwayMigration(t, f, false)
		f.passAway(t)
		f.returnToChecked(t)
		require.Equal(t, "ready_to_plan", readAwayMigration(t, f).State)

		srv := roleServer(t, f.cp)
		path := "/workspace/adoption/changes/" + saved + "/continue"
		body := `{"commit":"` + string(f.commit) + `"}`
		t.Run("removed project folder", func(t *testing.T) {
			moved := filepath.Join(realTempDir(t), "project")
			require.NoError(t, os.Rename(f.opts.WorkspaceDir, moved))
			t.Cleanup(func() { assert.NoError(t, os.Rename(moved, f.opts.WorkspaceDir)) })

			status, response := httpCall(t, srv.URL, "user", http.MethodPost, path, body)
			assert.Equal(t, http.StatusUnprocessableEntity, status, response)
			assert.Contains(t, response, `"name":"unprocessable"`)
			assert.Contains(t, response, "was replaced or removed after startup")
			assert.Empty(t, migrationWakes(f), "the inaccessible checkout prevents any delivery")
		})

		t.Run("Architect client policy", func(t *testing.T) {
			require.Equal(t, "ready_to_plan", readAwayMigration(t, f).State)
			f.setWakeErr(&TeamPolicyRefusal{
				Kind: PolicyCodexServerDisabled, Client: "codex", Server: "highbay",
			})
			status, response := httpCall(t, srv.URL, "user", http.MethodPost, path, body)
			assert.Equal(t, http.StatusUnprocessableEntity, status, response)
			assert.Contains(t, response, `"name":"unprocessable"`)
			assert.Contains(t, response, "then send it to the Architect again.")
			assert.Equal(t, []string{"wake-migration"}, migrationWakes(f))
			assert.Equal(t, "retry_architect", readAwayMigration(t, f).State)
		})
	})
	t.Run("stale page after the automatic post failed", func(t *testing.T) {
		t.Parallel()
		f := newHeldBaselineProject(t)
		saved := startAwayMigration(t, f, false)
		f.passAway(t)
		f.returnToChecked(t)
		require.Equal(t, "ready_to_plan", readAwayMigration(t, f).State)
		// The page shows Request migration plan; startup then delivers the same notice
		// and the Architect is offline.
		f.setWakeErr(errors.New("the Architect was offline"))
		f.reopen(t)
		require.Equal(t, []string{"wake-migration"}, migrationWakes(f))
		require.Equal(t, "retry_architect", readAwayMigration(t, f).State)

		continued := &genhighbay.ContinueRepositoryDesignPayload{ChangeID: saved, Commit: f.commit}
		assert.Equal(t, "conflict", goaErrorName(f.cp.ContinueRepositoryDesign(f.user, continued)))
		assert.Equal(t, []string{"wake-migration"}, migrationWakes(f), "only the owner's retry may post again")
		assert.Equal(t, "retry_architect", readAwayMigration(t, f).State)
	})
}

// assertMigrationBriefAction checks both places the owner can open the saved feature.
func assertMigrationBriefAction(
	t *testing.T, cp *ControlPlane, ctx context.Context, changeID, expected string,
) {
	t.Helper()
	saved, err := cp.ReadSubmittedBrief(ctx, &genhighbay.ReadSubmittedBriefPayload{ChangeID: changeID})
	require.NoError(t, err)
	assert.Equal(t, expected, offeredActions(saved.Actions))
	workspace, err := cp.GetWorkspace(ctx)
	require.NoError(t, err)
	index := slices.IndexFunc(workspace.Designing, func(row *genhighbay.WorkspaceChange) bool {
		return row.ChangeID == changeID
	})
	require.NotEqual(t, -1, index)
	assert.Equal(t, expected, offeredActions(workspace.Designing[index].Actions))
}

// startAwayMigration accepts a migration on the fixture's checked commit and
// returns the ID the page continues: the standalone migration's, or the
// feature's when the migration holds a feature.
func startAwayMigration(t *testing.T, f *heldBaselineProject, feature bool) string {
	t.Helper()
	service := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."})
	if feature {
		saved, err := f.cp.StartRepositoryBrief(f.user, &genhighbay.StartRepositoryBriefPayload{
			Progress:      "start",
			SubmissionKey: "0d6f5b0e-3b55-4f58-9a6d-2f3c4e5a6b7c", Commit: f.commit,
			Brief: "Add a report after migration.", Attachments: []*genhighbay.TeamMessageAttachment{},
			Strategy: new(genhighbay.RepositoryStrategy("migrate_first")), Service: service,
		})
		require.NoError(t, err)
		return saved.ChangeID
	}
	started, err := f.cp.StartRepositoryMigration(f.user, &genhighbay.StartRepositoryMigrationPayload{
		Commit: f.commit, SubmissionKey: "5b1c7e2a-8d3f-4a6b-9c0d-1e2f3a4b5c6d", Branch: "main",
		Service: service,
	})
	require.NoError(t, err)
	return started.MigrationChangeID
}

// readAwayMigration reads the workspace's migration as the owner's page does.
func readAwayMigration(t *testing.T, f *heldBaselineProject) *genhighbay.RepositoryMigration {
	t.Helper()
	workspace, err := f.cp.GetWorkspace(f.user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	return workspace.Migration
}

// migrationWakes lists the Architect's migration notices in send order.
func migrationWakes(f *heldBaselineProject) []string {
	var wakes []string
	for _, call := range f.team.recorded() {
		if call == "wake-migration" {
			wakes = append(wakes, call)
		}
	}
	return wakes
}
