// These tests cover when a boundary migration can be offered for the service
// imports a passing baseline found, and the refusal when it cannot.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/verify/candidate"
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

	review := serviceImportSummary([]importguard.SourceFinding{owned, owned})
	_, available := review.Migration.AsAvailable()
	assert.True(t, available)

	review = serviceImportSummary([]importguard.SourceFinding{
		owned, stray("services/stray/helper.go"), stray("services/stray/util.go"),
	})
	unowned, blocked := review.Migration.AsUnownedFiles()
	require.True(t, blocked)
	assert.Equal(t, &genhighbay.ServiceFilesWithoutOwner{Count: 2, File: "services/stray/helper.go"}, unowned)
	assert.Equal(t, 3, review.Total)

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
		Checker: candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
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
		SubmissionKey: "5b0f3c8e-2d1a-4c6b-9e7f-1a2b3c4d5e6f", Commit: target.Commit,
		Brief: "Add an order report.", Service: genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}),
		Strategy: new(genhighbay.RepositoryStrategy("migrate_first")),
	}
	_, err = reopened.StartRepositoryBrief(user, request)
	require.Error(t, err)
	assert.Equal(t, "unprocessable", goaErrorName(err))
	assert.ErrorContains(t, err, "1 Go file belongs to no service in the design")
	_, migrating, err := reopened.savedRepositoryMigration()
	require.NoError(t, err)
	assert.False(t, migrating, "a refused migration saves no hold")
	again, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, again.Designing, "a refused request saves nothing")

	request.Strategy = new(genhighbay.RepositoryStrategy("leave_as_is"))
	_, err = reopened.StartRepositoryBrief(user, request)
	require.NoError(t, err)
}
