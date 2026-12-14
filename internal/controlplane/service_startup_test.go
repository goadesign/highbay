// This file tests which startup approval a Studio candidate can use.
package controlplane

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/verify/suite"
)

// TestVerificationPinsApprovedServiceStartup checks the project decision after
// reload, through candidate selection, and through another approval.
func TestVerificationPinsApprovedServiceStartup(t *testing.T) {
	repo := t.TempDir()
	const source = "config/dev[1].env.example"
	const inventory = "gen/highbay_imports.json"
	writeWorkspaceFiles(t, repo, map[string]string{
		source:   "SHOP_CONFIG=development\n",
		"go.mod": "module example.com/shop\n",
		inventory: `{"shop":{"service_package":"gen/shop","composition":"project",
			"implementation_dir":"services/shop","command_dir":"cmd/shop","generated":[],"clients":[]}}`,
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	build := buildFile{StudioBuild: true, Base: base}
	launch := suite.LaunchSetup{Services: map[string]suite.ServiceLaunch{
		"shop": {
			Args:      []suite.LaunchValue{{{ProjectFile: source}}},
			Env:       map[string]suite.LaunchValue{"SHOP_KEY": {{DevelopmentEnv: "LOCAL_SHOP_KEY"}}},
			Listeners: []suite.ListenerKind{suite.HTTPListener},
			Readiness: suite.LaunchReadiness{Listener: suite.HTTPListener, Probe: suite.ProbeHTTP, Path: "/ready"},
		},
	}}
	first, err := prepareServiceStartup(t.Context(), repo, "", base, launch, []string{source})
	require.NoError(t, err)
	assert.Equal(t, productionBuildGit(t, repo, "rev-parse", base+":"+source), first.SourceBlobs[source])

	cardsDir := filepath.Join(t.TempDir(), "cards")
	store, err := openCardStore(cardsDir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, store.close()) })
	record := serviceStartupRecord{Pending: &startupProposal{TargetID: "first-target", Setup: first}}
	require.NoError(t, store.saveServiceStartup(record))
	require.NoError(t, store.close())

	cp := newControlPlane(t, Options{WorkspaceDir: repo, CardsDir: cardsDir})
	plan := verify.Plan{CandidateCommit: base}
	assert.ErrorContains(t, cp.bindVerificationStartup(t.Context(), repo, build, &plan), "Review how Highbay will start")
	record, err = cp.cards.loadServiceStartup()
	require.NoError(t, err)
	require.NotNil(t, record.Pending)
	assert.ErrorIs(t, record.approve("later-target", first.ID), errStartupReviewChanged)
	assert.ErrorIs(t, record.approve("first-target", "superseded"), errStartupReviewChanged)
	require.NoError(t, record.approve("first-target", first.ID))
	require.NoError(t, cp.cards.saveServiceStartup(record))

	writeWorkspaceFiles(t, repo, map[string]string{"README.md": "Unrelated documentation.\n"})
	productionBuildGit(t, repo, "add", "--", "README.md")
	productionBuildGit(t, repo, "commit", "-m", "Update documentation")
	plan.CandidateCommit = productionBuildGit(t, repo, "rev-parse", "HEAD")
	require.NoError(t, cp.bindVerificationStartup(t.Context(), repo, build, &plan))
	assert.Equal(t, &first, plan.Startup)
	assert.Equal(t, map[string]string{"shop": "./cmd/shop"}, plan.Binaries)
	require.NoError(t, cp.checkStartupApproval(plan.Startup))

	writeWorkspaceFiles(t, repo, map[string]string{source: "SHOP_CONFIG=alternate\n"})
	productionBuildGit(t, repo, "--literal-pathspecs", "add", "--", source)
	productionBuildGit(t, repo, "commit", "-m", "Change the development configuration")
	changed := productionBuildGit(t, repo, "rev-parse", "HEAD")
	changedPlan := verify.Plan{CandidateCommit: changed}
	assert.ErrorContains(t, cp.bindVerificationStartup(t.Context(), repo, build, &changedPlan), "startup files changed")

	second, err := prepareServiceStartup(t.Context(), repo, "", changed, launch, []string{source})
	require.NoError(t, err)
	record.Pending = &startupProposal{TargetID: "second-target", Setup: second}
	require.NoError(t, cp.cards.saveServiceStartup(record))
	require.NoError(t, cp.checkStartupApproval(plan.Startup))
	require.NoError(t, record.approve("second-target", second.ID))
	require.NoError(t, cp.cards.saveServiceStartup(record))
	require.NoError(t, cp.bindVerificationStartup(t.Context(), repo, build, &changedPlan))
	assert.Equal(t, &second, changedPlan.Startup)
	assert.ErrorContains(t, cp.checkStartupApproval(plan.Startup), "approved launch setup changed")
	assert.Equal(t, &first, plan.Startup, "the accepted plan retains its own startup snapshot")
}
