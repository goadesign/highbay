// These tests cover when a boundary migration can be offered for the service
// imports a passing baseline found, and the refusal when it cannot.
package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
)

// TestServiceImportSummaryOffersMigrationOnlyForOwnedFiles derives migration
// from the exact findings: one in a file no service owns makes it unavailable.
func TestServiceImportSummaryOffersMigrationOnlyForOwnedFiles(t *testing.T) {
	t.Parallel()
	owned := importguard.SourceFinding{SourceIssue: importguard.SourceIssue{
		Rule: importguard.RuleOtherService, Service: "orders", File: "services/orders/order.go",
		Imported: "example.com/shop/services/billing",
	}, Message: "imports another service"}
	stray := func(file string) importguard.SourceFinding {
		return importguard.SourceFinding{SourceIssue: importguard.SourceIssue{
			Rule: importguard.RuleUnknownService, File: file, Content: "digest",
		}, Message: "package belongs to a service absent from the system design"}
	}

	review, err := serviceImportSummary([]importguard.SourceFinding{owned, owned})
	require.NoError(t, err)
	_, available := review.Migration.AsAvailable()
	assert.True(t, available)

	// A design no service owns counts once however many imports it has refused.
	design := func(imported string) importguard.SourceFinding {
		return importguard.SourceFinding{SourceIssue: importguard.SourceIssue{
			Rule: importguard.RuleOtherService, File: "services/stray/design/design.go", Imported: imported,
		}, Message: "imports another service"}
	}
	review, err = serviceImportSummary([]importguard.SourceFinding{
		owned, stray("services/stray/helper.go"), design("example.com/shop/apps/a"),
		stray("services/stray/util.go"), design("example.com/shop/apps/b"),
	})
	require.NoError(t, err)
	unowned, blocked := review.Migration.AsUnownedFiles()
	require.True(t, blocked)
	assert.Equal(t, &genhighbay.ServiceFilesWithoutOwner{Count: 3, File: "services/stray/helper.go"}, unowned)
	assert.Equal(t, 5, review.Total)

	// A review saved before it recorded migration is checked again.
	stale := savedAdoption{
		Baseline: &genhighbay.BaselineCheck{State: "passed"}, ImportScan: importsChecked,
		ServiceImports: &genhighbay.ServiceImportReview{Total: 1, Groups: review.Groups},
	}
	assert.True(t, stale.needsImportScan())
	stale.ServiceImports.Migration = review.Migration
	assert.False(t, stale.needsImportScan())
}

// TestMigrateFirstRefusedForFilesWithoutOwner starts a request on a tested
// commit whose only service file belongs to no designed service. Migrate first
// is refused before anything is saved, and Leave as is still starts design.
func TestMigrateFirstRefusedForFilesWithoutOwner(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	const stray = "services/orders/order.go"
	writeTree(t, repo, map[string]string{
		"go.mod":                  "module example.com/shop\n\ngo 1.27\n",
		stray:                     "package orders\n",
		importguard.InventoryPath: "{}",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", stray, importguard.InventoryPath)
	adoptionTestGit(t, repo, "commit", "-m", "Existing service")
	team := testTeamBinding()
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
	}
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	cp := newControlPlane(t, opts)
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	baseline := genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "passed",
	}
	require.NoError(t, os.Mkdir(filepath.Join(cp.checkWorkDir, baseline.OpID), 0o700))
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{Baseline: &baseline, BaselineTarget: target}))
	require.NoError(t, cp.Close())

	reopened := newControlPlane(t, opts)
	reopened.work.wait(checkWork)
	view, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	require.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), view.Adoption.NextAction)
	require.NotNil(t, view.Adoption.ServiceImports)
	unowned, blocked := view.Adoption.ServiceImports.Migration.AsUnownedFiles()
	require.True(t, blocked)
	assert.Equal(t, &genhighbay.ServiceFilesWithoutOwner{Count: 1, File: stray}, unowned)

	request := &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "5b0f3c8e-2d1a-4c6b-9e7f-1a2b3c4d5e6f", Commit: target.Commit,
		Brief: "Add an order report.", Service: genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}),
		Strategy: new(genhighbay.RepositoryStrategy("migrate_first")),
	}
	_, err = reopened.StartRepositoryBrief(user, request)
	require.Error(t, err)
	assert.Equal(t, "unprocessable", goaErrorName(err))
	assert.ErrorContains(t, err, "1 Go file belongs to no service in the design")
	starts, err := reopened.migrationAuthorizations()
	require.NoError(t, err)
	assert.Empty(t, starts, "a refused migration saves no hold")
	again, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, again.Designing, "a refused request saves nothing")

	request.Strategy = new(genhighbay.RepositoryStrategy("leave_as_is"))
	_, err = reopened.StartRepositoryBrief(user, request)
	require.NoError(t, err)
}

// TestHeldMigrationWaitsForEveryFileToHaveAService saves migrate first before
// the baseline of a commit with a file that no service owns. The finished
// baseline holds the migration: no wake, Architect task or migration card,
// and the saved request offers Leave as is for the commit it reviewed.
func TestHeldMigrationWaitsForEveryFileToHaveAService(t *testing.T) {
	t.Parallel()
	cp, repo, fixture := newHeldMigrationProject(t)
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	user := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerGuide, CallerID: "architect"})
	request := heldMigrationRequest(commit)
	feature, err := cp.StartRepositoryBrief(user, request)
	require.NoError(t, err)
	cp.work.wait(checkWork)

	assert.NotContains(t, fixture.calls, "wake-migration", "a migration that cannot assign every file is not started")
	assertHeldByUnownedFiles(t, cp, user, guide, feature.ChangeID, 1, "unprocessable")
	// A notice an earlier server marked as sent is not advertised either.
	setMigrationNotice(t, cp, feature.ChangeID, "sent")
	assertHeldByUnownedFiles(t, cp, user, guide, feature.ChangeID, 1, "unprocessable")

	leave := &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: commit, Service: request.Service,
		Strategy: new(genhighbay.RepositoryStrategy("leave_as_is")),
	}
	// A notice being sent right now keeps the migration.
	setMigrationNotice(t, cp, feature.ChangeID, "sending")
	_, err = cp.StartSavedRepositoryBrief(user, leave)
	assert.Equal(t, "conflict", goaErrorName(err))
	setMigrationNotice(t, cp, feature.ChangeID, "sent")

	_, err = cp.StartSavedRepositoryBrief(user, leave)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	assert.Contains(t, fixture.calls, "wake:"+feature.ChangeID)
	starts, err := cp.migrationAuthorizations()
	require.NoError(t, err)
	assert.Empty(t, starts, "leaving the exceptions as is removes the migration hold")
	saved, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: feature.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, feature.Brief, saved.Brief)
	assert.Equal(t, feature.Attachments, saved.Attachments)
	require.NotNil(t, saved.Delivery)
	assert.Equal(t, new(genhighbay.RepositoryStrategy("leave_as_is")), saved.Delivery.Strategy)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, workspace.Migration)
}

// TestRerunMigrationNeedsTheNewImportReview keeps an existing migrate-first
// request queued until the owner chooses against the passing rerun's findings.
func TestRerunMigrationNeedsTheNewImportReview(t *testing.T) {
	t.Parallel()
	cp, repo, fixture := newHeldMigrationProject(t)
	adoptionTestGit(t, repo, "rm", "-q", heldMigrationStray)
	adoptionTestGit(t, repo, "commit", "-q", "-m", "Only designed services")
	user := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerGuide, CallerID: "architect"})
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	failed := &genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "tests_failed",
	}
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{Baseline: failed, BaselineTarget: target}))
	request := heldMigrationRequest(target.Commit)
	feature, err := cp.StartRepositoryBrief(user, request)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	rerun, err := cp.RerunBaselineCheck(user, &genhighbay.RerunBaselineCheckPayload{OpID: failed.OpID})
	require.NoError(t, err)
	cp.work.wait(checkWork)

	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	require.NotNil(t, workspace.Migration)
	assert.Equal(t, "review_service_imports", workspace.Migration.State)
	assert.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), workspace.Adoption.NextAction)
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "start")
	assert.NotContains(t, fixture.calls, "wake-migration")
	_, err = cp.BeginMigrationChange(guide, &genhighbay.BeginMigrationChangePayload{
		ChangeID: workspace.Migration.MigrationChangeID, StartingCommit: target.Commit, Brief: "Migrate.",
	})
	assert.Equal(t, "unprocessable", goaErrorName(err))

	newRequest := heldMigrationRequest(target.Commit)
	newRequest.SubmissionKey = "3f1c2b8a-6d4e-4f7a-9b1c-2d3e4f5a6b7d"
	newRequest.Strategy = new(genhighbay.RepositoryStrategy("leave_as_is"))
	newRequest.ImportCheckOpID = &failed.OpID
	_, err = cp.StartRepositoryBrief(user, newRequest)
	assert.Equal(t, "conflict", goaErrorName(err))
	newRequest.ImportCheckOpID = nil
	_, err = cp.StartRepositoryBrief(user, newRequest)
	assert.Equal(t, "conflict", goaErrorName(err))

	choose := &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: target.Commit, Service: request.Service, Strategy: request.Strategy,
	}
	_, err = cp.StartSavedRepositoryBrief(user, choose)
	assert.Equal(t, "conflict", goaErrorName(err))
	choose.ImportCheckOpID = &failed.OpID
	_, err = cp.StartSavedRepositoryBrief(user, choose)
	assert.Equal(t, "conflict", goaErrorName(err))
	cp.work.wait(checkWork)
	assert.NotContains(t, fixture.calls, "wake-migration")

	choose.ImportCheckOpID = &rerun.OpID
	changeService := *choose
	changeService.Service = genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{})
	_, err = cp.StartSavedRepositoryBrief(user, &changeService)
	require.Equal(t, "conflict", goaErrorName(err), "a rerun cannot change the saved service on the same commit")

	reuseService := *choose
	reuseService.Service = genhighbay.AdoptionService{}
	resumed, err := cp.StartSavedRepositoryBrief(user, &reuseService)
	require.NoError(t, err)
	assert.Equal(t, feature.Brief, resumed.Brief)
	assert.Equal(t, feature.Attachments, resumed.Attachments)
	require.NotNil(t, resumed.Delivery)
	assert.Equal(t, choose.Service, resumed.Delivery.Service)
	cp.work.wait(checkWork)
	_, err = cp.StartSavedRepositoryBrief(user, choose)
	require.NoError(t, err)
	_, err = cp.StartSavedRepositoryBrief(user, &changeService)
	assert.Equal(t, "conflict", goaErrorName(err), "a replay cannot claim to have changed the saved service")
	cp.work.wait(checkWork)
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake-migration"))
	saved, err := cp.loadMigrationAuthorization(workspace.Migration.MigrationChangeID)
	require.NoError(t, err)
	assert.Equal(t, rerun.OpID, saved.importCheck())
	assert.Equal(t, "sent", saved.binding.Notice)
}

// TestRerunMigrationReviewShowsUnownedFiles keeps the original service when
// a passing rerun allows the owner to leave imports in place but cannot migrate.
func TestRerunMigrationReviewShowsUnownedFiles(t *testing.T) {
	t.Parallel()
	cp, _, fixture := newHeldMigrationProject(t)
	user := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerUser})
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	failed := &genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "tests_failed",
	}
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{Baseline: failed, BaselineTarget: target}))
	request := heldMigrationRequest(target.Commit)
	feature, err := cp.StartRepositoryBrief(user, request)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	rerun, err := cp.RerunBaselineCheck(user, &genhighbay.RerunBaselineCheckPayload{OpID: failed.OpID})
	require.NoError(t, err)
	cp.work.wait(checkWork)

	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Migration)
	assert.Equal(t, "review_service_imports", view.Migration.State)
	assert.Equal(t, target.Commit, view.Migration.CheckoutCommit)
	require.NotNil(t, view.Adoption)
	require.NotNil(t, view.Adoption.ServiceImports)
	unowned, blocked := view.Adoption.ServiceImports.Migration.AsUnownedFiles()
	require.True(t, blocked)
	assert.Equal(t, heldMigrationStray, unowned.File)
	choose := &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: target.Commit, Service: request.Service,
		Strategy: request.Strategy, ImportCheckOpID: &rerun.OpID,
	}
	_, err = cp.StartSavedRepositoryBrief(user, choose)
	assert.Equal(t, "unprocessable", goaErrorName(err))
	assert.NotContains(t, fixture.calls, "wake-migration")

	choose.Strategy = new(genhighbay.RepositoryStrategy("leave_as_is"))
	resumed, err := cp.StartSavedRepositoryBrief(user, choose)
	require.NoError(t, err)
	require.NotNil(t, resumed.Delivery)
	assert.Equal(t, request.Service, resumed.Delivery.Service)
	cp.work.wait(checkWork)
	_, err = cp.StartSavedRepositoryBrief(user, choose)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+feature.ChangeID))
}

// TestRerunOnNewerCommitRequiresFreshMigrationChoice starts with a migration
// notice for an older commit. A passing rerun cannot move that approval or
// send another notice until the owner chooses against its exact evidence.
// When another change landed before the branch moved, setup has ended: the
// migration card alone reports and admits the new commit's checks
// (recovery), a failed test asks for a fix and a newer head for its own
// check, and an unrelated new request goes to the Architect at once.
func TestRerunOnNewerCommitRequiresFreshMigrationChoice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		strategy genhighbay.RepositoryStrategy
		landed   bool
	}{{"migrate_first", false}, {"leave_as_is", false}, {"migrate_first", true}, {"leave_as_is", true}} {
		strategy := tc.strategy
		t.Run(fmt.Sprintf("%s/landed=%t", strategy, tc.landed), func(t *testing.T) {
			cp, repo, fixture := newHeldMigrationProject(t)
			adoptionTestGit(t, repo, "rm", "-q", heldMigrationStray)
			adoptionTestGit(t, repo, "commit", "-q", "-m", "Only designed services")
			older := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
			user := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerUser})
			request := heldMigrationRequest(older)
			feature, err := cp.StartRepositoryBrief(user, request)
			require.NoError(t, err)
			cp.work.wait(checkWork)
			require.Equal(t, 1, slicesCount(fixture.calls, "wake-migration"))
			// setupStep reads the step of the checks the held feature waits
			// for: Discover's during setup, the migration card's after a landing.
			setupStep := func() genhighbay.WorkspaceNextAction {
				t.Helper()
				view, err := cp.GetWorkspace(user)
				require.NoError(t, err)
				require.NotNil(t, view.Migration)
				setup := view.Adoption
				if tc.landed {
					assert.Nil(t, view.Adoption, "setup ended with the landing")
					setup = view.Migration.Recovery
				} else {
					assert.Nil(t, view.Migration.Recovery, "Discover reports setup checks")
				}
				require.NotNil(t, setup)
				return setup.NextAction
			}
			// failTests saves a failed baseline of the checkout's commit.
			failTests := func() (*genhighbay.BaselineCheck, adoptionTarget) {
				t.Helper()
				_, target, err := cp.inspectAdoption(user)
				require.NoError(t, err)
				failed := &genhighbay.BaselineCheck{
					OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "tests_failed",
				}
				require.NoError(t, cp.cards.saveAdoption(savedAdoption{Baseline: failed, BaselineTarget: target}))
				return failed, target
			}
			if tc.landed {
				saveLandingFixture(t, cp, older)
				unrelated, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
					SubmissionKey: "4f3e0d5c-7a61-4c93-8ebf-5a6b7c8d9ea4", Brief: "Add a refund report.",
					Attachments: []*genhighbay.TeamMessageAttachment{},
				})
				require.NoError(t, err)
				assert.Contains(t, fixture.calls, "wake:"+unrelated.ChangeID, "a new request waits for no setup")
				// On another branch the card names the migration's branch,
				// and no check of this checkout runs.
				adoptionTestGit(t, repo, "switch", "-q", "-c", "elsewhere")
				adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Elsewhere")
				elsewhere, _ := failTests()
				view, err := cp.GetWorkspace(user)
				require.NoError(t, err)
				require.NotNil(t, view.Migration)
				assert.Equal(t, [3]any{"checkout_changed", "main", (*genhighbay.WorkspaceAdoption)(nil)},
					[3]any{view.Migration.State, view.Migration.TargetBranch, view.Migration.Recovery})
				_, err = cp.RerunBaselineCheck(user, &genhighbay.RerunBaselineCheckPayload{OpID: elsewhere.OpID})
				assertRefusalSays(t, err, "unprocessable", establishedWorkspaceRefusal)
				adoptionTestGit(t, repo, "switch", "-q", "main")
				// A failed test asks for a fix; a fix on a newer head runs
				// that commit's check, not a rerun of the failed one.
				adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Break a test")
				failTests()
				assert.Equal(t, genhighbay.WorkspaceNextAction("fix_tests"), setupStep())
			}
			// Another module on the migration's branch holds the feature and
			// names the approved module, in first use as after a landing: no
			// Start runs for it, and restoring the module brings back the
			// checks. After a landing no check runs there, and other requests
			// go on.
			writeWorkspaceFiles(t, repo, map[string]string{"go.mod": "module example.com/renamed\n\ngo 1.27\n"})
			adoptionTestGit(t, repo, "commit", "-q", "-am", "Rename the module")
			renamed := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
			held, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.NotNil(t, held.Migration)
			assert.Equal(t, [3]any{"module_changed", "example.com/migration", (*genhighbay.WorkspaceAdoption)(nil)},
				[3]any{held.Migration.State, held.Migration.ModulePath, held.Migration.Recovery})
			assertMigrationBriefAction(t, cp, user, feature.ChangeID, "none")
			_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
				Progress: "start", ChangeID: feature.ChangeID, Commit: renamed, Service: request.Service,
			})
			assertRefusalSays(t, err, "conflict", "use the current commit that passed its baseline")
			if tc.landed {
				_, err = cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: renamed})
				assertRefusalSays(t, err, "unprocessable", establishedWorkspaceRefusal)
				other, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
					SubmissionKey: "9b2d4c6e-8f10-4a2b-9c3d-4e5f6a7b8c9d", Brief: "Add a stock report.",
					Attachments: []*genhighbay.TeamMessageAttachment{},
				})
				require.NoError(t, err)
				assert.Contains(t, fixture.calls, "wake:"+other.ChangeID)
			}
			writeWorkspaceFiles(t, repo, map[string]string{"go.mod": "module example.com/migration\n\ngo 1.27\n"})
			adoptionTestGit(t, repo, "commit", "-q", "-am", "Restore the module")
			assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), setupStep())

			adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance the original branch")
			if tc.landed {
				assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), setupStep())
			}
			failed, target := failTests()
			rerun, err := cp.RerunBaselineCheck(user, &genhighbay.RerunBaselineCheckPayload{OpID: failed.OpID})
			require.NoError(t, err)
			cp.work.wait(checkWork)

			choose := &genhighbay.StartSavedRepositoryBriefPayload{
				Progress: "start",
				ChangeID: feature.ChangeID, Commit: target.Commit,
				Service:  genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}),
				Strategy: &strategy, ImportCheckOpID: &rerun.OpID,
			}
			view, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.NotNil(t, view.Migration)
			assert.Equal(t, "review_service_imports", view.Migration.State)
			assert.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), setupStep())
			assertMigrationBriefAction(t, cp, user, feature.ChangeID, "start")
			missing := *choose
			missing.Strategy, missing.ImportCheckOpID = nil, nil
			_, err = cp.StartSavedRepositoryBrief(user, &missing)
			assert.Equal(t, "conflict", goaErrorName(err))
			stale := *choose
			stale.ImportCheckOpID = &failed.OpID
			_, err = cp.StartSavedRepositoryBrief(user, &stale)
			assert.Equal(t, "conflict", goaErrorName(err))
			cp.work.wait(checkWork)
			assert.Equal(t, 1, slicesCount(fixture.calls, "wake-migration"))

			resumed, err := cp.StartSavedRepositoryBrief(user, choose)
			require.NoError(t, err)
			cp.work.wait(checkWork)
			assert.Equal(t, feature.ChangeID, resumed.ChangeID)
			assert.Equal(t, feature.Brief, resumed.Brief)
			assert.Equal(t, feature.Attachments, resumed.Attachments)
			saved, found, err := cp.cards.loadBrief(feature.ChangeID)
			require.NoError(t, err)
			require.True(t, found)
			require.NotNil(t, saved.Delivery)
			assert.Equal(t, target.Commit, saved.Delivery.Commit)
			assert.Equal(t, &choose.Service, saved.Delivery.Service)
			assert.Equal(t, rerun.OpID, saved.Delivery.ImportCheck)
			_, err = cp.StartSavedRepositoryBrief(user, choose)
			require.NoError(t, err)
			cp.work.wait(checkWork)
			if strategy == "migrate_first" {
				require.NotNil(t, saved.Delivery.Migration)
				assert.Equal(t, target, saved.Delivery.Migration.Target)
				assert.Equal(t, 2, slicesCount(fixture.calls, "wake-migration"))
			} else {
				assert.Nil(t, saved.Delivery.Migration)
				assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+feature.ChangeID))
				assert.Equal(t, 1, slicesCount(fixture.calls, "wake-migration"))
			}
		})
	}
}

// TestMigrationRestartWaitsForEveryFileToHaveAService moves a held migration's
// checkout to a newer commit with a file no service owns. Restart is neither
// offered nor accepted there, a tab still showing the older commit cannot
// leave exceptions in place, and a commit that gives the file an owner
// restarts the migration. An opened migration card keeps its replay and its hold.
func TestMigrationRestartWaitsForEveryFileToHaveAService(t *testing.T) {
	t.Parallel()
	cp, repo, fixture := newHeldMigrationProject(t)
	adoptionTestGit(t, repo, "rm", "-q", heldMigrationStray)
	adoptionTestGit(t, repo, "commit", "-q", "-m", "Only designed services")
	owned := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	user := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerGuide, CallerID: "architect"})
	request := heldMigrationRequest(owned)
	feature, err := cp.StartRepositoryBrief(user, request)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	require.Contains(t, fixture.calls, "wake-migration")

	blocked := commitHeldMigrationStray(t, repo)
	_, err = cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: blocked})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	assertHeldByUnownedFiles(t, cp, user, guide, feature.ChangeID, 1, "conflict")
	restart := &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: blocked, Service: request.Service,
	}
	_, err = cp.StartSavedRepositoryBrief(user, restart)
	assert.Equal(t, "unprocessable", goaErrorName(err))
	assert.ErrorContains(t, err, "1 Go file belongs to no service in the design")
	// The tab that still shows the first commit cannot leave exceptions there.
	stale := &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: owned, Service: request.Service,
		Strategy: new(genhighbay.RepositoryStrategy("leave_as_is")),
	}
	_, err = cp.StartSavedRepositoryBrief(user, stale)
	assert.Equal(t, "conflict", goaErrorName(err))
	saved, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: feature.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, owned, saved.Delivery.Commit, "a refused restart or choice saves nothing")
	assert.Equal(t, new(genhighbay.RepositoryStrategy("migrate_first")), saved.Delivery.Strategy)

	adoptionTestGit(t, repo, "rm", "-q", heldMigrationStray)
	adoptionTestGit(t, repo, "commit", "-q", "-m", "Give every file a service")
	fixed := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	_, err = cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: fixed})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	assert.Equal(t, "restart", workspace.Migration.State)
	restart.Commit = fixed
	_, err = cp.StartSavedRepositoryBrief(user, restart)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	begin := &genhighbay.BeginMigrationChangePayload{
		ChangeID: workspace.Migration.MigrationChangeID, StartingCommit: owned,
		Brief: "Move existing behavior onto designed services.",
	}
	_, err = cp.BeginMigrationChange(guide, begin)
	assert.Equal(t, "conflict", goaErrorName(err), "the original notice cannot frame a restarted migration")
	begin.StartingCommit = fixed
	savedMigration, err := cp.BeginMigrationChange(guide, begin)
	require.NoError(t, err)
	opened, ok := savedMigration.Request.AsOpened()
	require.True(t, ok)
	assert.Equal(t, begin.Brief, opened.Brief)

	// Once the migration card exists, a newer blocked commit neither drops
	// the hold nor changes the card the Architect replays.
	blocked = commitHeldMigrationStray(t, repo)
	_, err = cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: blocked})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	stale.Commit = blocked
	_, err = cp.StartSavedRepositoryBrief(user, stale)
	assert.Equal(t, "conflict", goaErrorName(err))
	begin.Brief = "This retry must not replace the saved request."
	repeatedMigration, err := cp.BeginMigrationChange(guide, begin)
	require.NoError(t, err)
	replay, ok := repeatedMigration.Request.AsOpened()
	require.True(t, ok)
	assert.Equal(t, opened.ChangeID, replay.ChangeID)
	assert.Equal(t, opened.Brief, replay.Brief)
	assert.Equal(t, opened.Revision, replay.Revision)
}

// TestHeldMigrationRestartAfterALandingKeepsItsChecks lands a change while a
// migration holds a saved feature, then checks a newer commit of the
// migration's branch. The card's restart keeps the passing check beside it,
// with the operation that opens its output and the service import findings
// with their files, and its Start is the feature's only action. A Start of a
// commit whose check a newer one replaced is refused. The Start of the
// current check moves the migration to it and records no import review.
func TestHeldMigrationRestartAfterALandingKeepsItsChecks(t *testing.T) {
	t.Parallel()
	cp, repo, fixture := newHeldMigrationProject(t)
	adoptionTestGit(t, repo, "rm", "-q", heldMigrationStray)
	adoptionTestGit(t, repo, "commit", "-q", "-m", "Only designed services")
	owned := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	user := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerGuide, CallerID: "architect"})
	request := heldMigrationRequest(owned)
	feature, err := cp.StartRepositoryBrief(user, request)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	require.Contains(t, fixture.calls, "wake-migration")
	saveLandingFixture(t, cp, owned)

	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance the original branch")
	advanced := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	check, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: advanced})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, view.Adoption)
	require.NotNil(t, view.Migration)
	assert.Equal(t, [2]any{"restart", advanced}, [2]any{view.Migration.State, view.Migration.CheckoutCommit})
	recovery := view.Migration.Recovery
	require.NotNil(t, recovery, "the passing check stays beside the restart")
	assert.Equal(t, genhighbay.WorkspaceNextAction("send_request"), recovery.NextAction)
	require.NotNil(t, recovery.Baseline)
	assert.Equal(t, [3]any{check.OpID, advanced, "passed"},
		[3]any{recovery.Baseline.OpID, recovery.Baseline.Commit, recovery.Baseline.State})
	require.NotNil(t, recovery.ServiceImports, "the findings the migration covers stay")
	assert.Positive(t, recovery.ServiceImports.Total)
	require.NotEmpty(t, recovery.ServiceImports.Groups)
	assert.NotEmpty(t, recovery.ServiceImports.Groups[0].File)
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "start")

	// A check of a newer commit replaces the one the card showed.
	before, _, err := cp.cards.loadBrief(feature.ChangeID)
	require.NoError(t, err)
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance again")
	newest := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	_, err = cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: newest})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	restart := &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start", ChangeID: feature.ChangeID, Commit: advanced, Service: request.Service,
	}
	_, err = cp.StartSavedRepositoryBrief(user, restart)
	assertRefusalSays(t, err, "conflict", "use the current commit that passed its baseline")
	restart.Commit = newest
	_, err = cp.StartSavedRepositoryBrief(user, restart)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	after, _, err := cp.cards.loadBrief(feature.ChangeID)
	require.NoError(t, err)
	require.NotNil(t, after.Delivery.Migration)
	assert.Equal(t, newest, after.Delivery.Migration.Target.Commit)
	assert.Equal(t, [2]any{before.Delivery.ImportCheck, before.Delivery.KeptServiceImports},
		[2]any{after.Delivery.ImportCheck, after.Delivery.KeptServiceImports}, "a restart records no import review")
	_, err = cp.BeginMigrationChange(guide, &genhighbay.BeginMigrationChangePayload{
		ChangeID: view.Migration.MigrationChangeID, StartingCommit: newest,
		Brief: "Move existing behavior onto designed services.",
	})
	require.NoError(t, err, "the restarted migration starts on the checked commit")
}

// heldMigrationStray is a Go file in a service folder that the inventory does not declare.
const heldMigrationStray = "services/stray/helper.go"

// newHeldMigrationProject links a committed Go module whose service imports
// a shared package, so its findings have an owner, plus heldMigrationStray,
// whose finding has none. Baselines pass through a fake container engine.
func newHeldMigrationProject(t *testing.T) (*ControlPlane, string, *teamServiceFixture) {
	t.Helper()

	daemon := newFakeCheckGo(t)

	daemon.setOnRun(func(*checkGoCommand) (string, string, int) { return "ok", "", 0 })
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":                   "module example.com/migration\n\ngo 1.27\n",
		"main.go":                  "package main\nfunc main() {}\n",
		"gen/highbay_imports.json": shopInventoryFixture,
		"services/shop/shop.go":    "package shop\nimport _ \"example.com/migration/shared\"\n",
		"shared/state.go":          "package shared\nvar Enabled bool\n",
		heldMigrationStray:         "package stray\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", ".")
	adoptionTestGit(t, repo, "commit", "-q", "-m", "Existing Go service")
	fixture := &teamServiceFixture{}
	cp := newControlPlane(t, Options{
		WorkspaceDir: repo, Team: &TeamBinding{Owner: "owner", Service: fixture}, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: daemon.checkHelper(t), CheckTimeout: time.Minute,
	})
	return cp, repo, fixture
}

// commitHeldMigrationStray adds heldMigrationStray back and returns the new commit.
func commitHeldMigrationStray(t *testing.T, repo string) genhighbay.RepositoryCommit {
	t.Helper()
	writeWorkspaceFiles(t, repo, map[string]string{heldMigrationStray: "package stray\n"})
	adoptionTestGit(t, repo, "add", heldMigrationStray)
	adoptionTestGit(t, repo, "commit", "-q", "-m", "Add a file outside every service")
	return genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
}

// heldMigrationRequest chooses migrate first for the module's root package.
func heldMigrationRequest(commit genhighbay.RepositoryCommit) *genhighbay.StartRepositoryBriefPayload {
	return &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "3f1c2b8a-6d4e-4f7a-9b1c-2d3e4f5a6b7c", Commit: commit,
		Brief:    "Add a report after migration.",
		Service:  genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
		Strategy: new(genhighbay.RepositoryStrategy("migrate_first")),
		Attachments: []*genhighbay.TeamMessageAttachment{{
			Name: "notes.txt", MediaType: "text/plain", Data: []byte("The original feature constraints."),
		}},
	}
}

// assertHeldByUnownedFiles checks every reader of a held migration while the
// current review has count files without an owner: Discover and the saved
// request show the review, and the Architect has no migration to open.
// BeginMigrationChange refuses with beginRefusal: unprocessable on the
// migration's commit, conflict once the checkout moved.
func assertHeldByUnownedFiles(
	t *testing.T, cp *ControlPlane, user, guide context.Context, featureID string, count int, beginRefusal string,
) {
	t.Helper()
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), workspace.Adoption.NextAction)
	require.NotNil(t, workspace.Adoption.ServiceImports)
	unowned, blocked := workspace.Adoption.ServiceImports.Migration.AsUnownedFiles()
	require.True(t, blocked)
	assert.Equal(t, &genhighbay.ServiceFilesWithoutOwner{Count: count, File: heldMigrationStray}, unowned)
	require.NotNil(t, workspace.Migration)
	assert.Equal(t, "unowned_files", workspace.Migration.State)
	assertMigrationBriefAction(t, cp, user, featureID, "start")
	work, err := cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{}, work)
	_, err = cp.BeginMigrationChange(guide, &genhighbay.BeginMigrationChangePayload{
		ChangeID: workspace.Migration.MigrationChangeID, StartingCommit: workspace.Migration.StartingCommit, Brief: "Migrate.",
	})
	assert.Equal(t, beginRefusal, goaErrorName(err))
}

// setMigrationNotice rewrites the held feature's saved notice state, as an
// earlier server or a concurrent sender would have left it.
func setMigrationNotice(t *testing.T, cp *ControlPlane, featureID, notice string) {
	t.Helper()
	cp.mu.Lock()
	defer cp.mu.Unlock()
	feature, found, err := cp.cards.loadBrief(featureID)
	require.NoError(t, err)
	require.True(t, found)
	feature.Delivery.Migration.Notice = notice
	require.NoError(t, cp.cards.replaceBriefManifest(feature))
}

// TestCleanCommitReleasesHeldMigration holds a migrate-first request on a
// Golden Path commit with an import finding. A commit that only drops the
// service inventory keeps the hold: no completed scan shows the finding gone.
// Then the owner commits the fix. Before the
// new commit is checked, the migration waits for its baseline instead of
// claiming the Architect is opening it. Once it passes with no findings,
// nothing is left to migrate: the same request starts on that commit.
func TestCleanCommitReleasesHeldMigration(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs the staged Go generator")
	}
	goTests := startFakeGoTests(t, "", 0)
	repo := realTempDir(t)
	project := studioTwoServiceFiles()
	project["go.mod"], project["go.sum"] = studioManifests(t)
	inventory := importguard.Inventory{}
	for _, key := range []string{"alpha", "beta"} {
		inventory[key] = importguard.Service{
			ServiceLocation: importguard.HighbayServiceLocation(key),
			ServicePackageOwnership: importguard.ServicePackageOwnership{
				ServicePackage: "gen/" + key,
				Generated:      []string{},
				Clients:        []string{},
			},
		}
	}
	raw, err := json.Marshal(inventory)
	require.NoError(t, err)
	project[importguard.InventoryPath] = string(raw)
	project["services/alpha/handler.go"] = "package alpha\nimport _ \"example.com/studiobuild/shared\"\n"
	project["shared/state.go"] = "package shared\nvar Enabled bool\n"
	writeTree(t, repo, project)
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", ".")
	adoptionTestGit(t, repo, "commit", "-q", "-m", "Golden Path services with a shared import")
	held := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	fixture := &teamServiceFixture{}
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: &TeamBinding{Owner: "owner", Service: fixture},
		ObserveWorkspace: ObserveLocalWorkspace, CheckHelper: goTests.checkHelper(t), CheckTimeout: 2 * time.Minute,
	}
	cp := newControlPlane(t, opts)
	user := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: "owner", Kind: CallerGuide, CallerID: "architect"})
	_, err = cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: held})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	request := &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "9d2b6c1e-4f3a-4b8e-a1c2-7e6f5d4c3b2a", Commit: held,
		Brief: "Add a report after migration.", Strategy: new(genhighbay.RepositoryStrategy("migrate_first")),
		Attachments: []*genhighbay.TeamMessageAttachment{{
			Name: "notes.txt", MediaType: "text/plain", Data: []byte("The original feature constraints."),
		}},
	}
	feature, err := cp.StartRepositoryBrief(user, request)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	require.Contains(t, fixture.calls, "wake-migration")

	// Removing the inventory proves nothing. The held request offers the
	// boundary check but baseline testing alone does not generate evidence.
	adoptionTestGit(t, repo, "rm", "-q", importguard.InventoryPath)
	adoptionTestGit(t, repo, "commit", "-q", "-m", "Drop the service inventory")
	bare := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	adoptionTestGit(t, repo, "switch", "-c", "boundary-review")
	_, err = cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: bare})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	wrongBranch, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, wrongBranch.Migration)
	assert.Equal(t, "checkout_changed", wrongBranch.Migration.State)
	assert.NotEmpty(t, wrongBranch.Migration.MigrationChangeID)
	assert.Equal(t, "main", wrongBranch.Migration.TargetBranch)
	assert.Equal(t, held, wrongBranch.Migration.StartingCommit)
	assert.Equal(t, bare, wrongBranch.Migration.CheckoutCommit)
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "none")
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: bare,
	})
	assert.Equal(t, "conflict", goaErrorName(err))
	adoptionTestGit(t, repo, "switch", "main")
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	assert.Equal(t, "waiting_for_baseline", workspace.Migration.State)
	require.NotNil(t, workspace.Adoption)
	// The tests authorized no dependency check on this commit; the held
	// request's Start runs it, then the boundary check the step names.
	assert.Equal(t, genhighbay.WorkspaceNextAction("prepare_service_imports"), workspace.Adoption.NextAction)
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "start")
	starts, err := cp.migrationAuthorizations()
	require.NoError(t, err)
	assert.Len(t, starts, 1, "missing evidence keeps the migrate-first hold")

	// This design-only project removes its two placeholder source files but
	// still has no inventory. Only the accepted check evaluates its design.
	adoptionTestGit(t, repo, "rm", "-q", "services/alpha/handler.go", "shared/state.go")
	adoptionTestGit(t, repo, "commit", "-q", "-m", "Stop importing shared state")
	clean := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	assert.Equal(t, "waiting_for_baseline", workspace.Migration.State)

	baseline, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: clean})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	require.NoError(t, cp.Close())
	fixture.calls = nil
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	require.Equal(t, genhighbay.WorkspaceNextAction("prepare_service_imports"), workspace.Adoption.NextAction)
	assert.NotContains(t, fixture.calls, "wake:"+feature.ChangeID)
	assert.NotContains(t, fixture.calls, "wake-migration")
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: clean,
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Migration)
	require.NotNil(t, workspace.Adoption)
	assert.Equal(t, baseline.OpID, workspace.Adoption.Baseline.OpID)
	require.Equal(t, "ready", workspace.Migration.State, "boundary check: %+v", workspace.Adoption.ImportCheckFailure)
	assert.Equal(t, &clean, workspace.Migration.FeatureCommit)
	assert.Nil(t, workspace.Migration.MigrationCommit, "no migration ran")
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "start")
	assert.NotContains(t, fixture.calls, "wake:"+feature.ChangeID)
	assert.NotContains(t, fixture.calls, "wake-migration")
	unchanged, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: feature.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, unchanged.Delivery)
	assert.Equal(t, held, unchanged.Delivery.Commit)
	assert.Equal(t, feature.Brief, unchanged.Brief)
	assert.Equal(t, feature.Attachments, unchanged.Attachments)
	assert.NoFileExists(t, filepath.Join(repo, importguard.InventoryPath))

	fixture.calls = nil
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: feature.ChangeID, Commit: clean,
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+feature.ChangeID))
	assert.NotContains(t, fixture.calls, "wake-migration")
	// The one Start authorized the feature on this checkout, so the sent
	// request offers no second Start.
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "none")
	starts, err = cp.migrationAuthorizations()
	require.NoError(t, err)
	assert.Empty(t, starts)
	_, err = cp.BeginMigrationChange(guide, &genhighbay.BeginMigrationChangePayload{
		ChangeID: workspace.Migration.MigrationChangeID, StartingCommit: workspace.Migration.StartingCommit, Brief: "Migrate.",
	})
	assert.Equal(t, "not_found", goaErrorName(err))
	saved, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: feature.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, feature.Brief, saved.Brief)
	assert.Equal(t, feature.Attachments, saved.Attachments)
	require.NotNil(t, saved.Delivery)
	assert.Equal(t, clean, saved.Delivery.Commit)
	assert.Nil(t, saved.Delivery.Strategy)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, workspace.Migration)
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	assertMigrationBriefAction(t, cp, user, feature.ChangeID, "none")
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+feature.ChangeID), "reopening sends the request once")
}
