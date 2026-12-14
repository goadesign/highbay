// This file tests which startup approval a Studio candidate can use.
package controlplane

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/goadesign/highbay/verify/suite"
)

// TestTesterProposesStartupForAnExistingSuite exercises the operating path
// when the Tester has startup work even though the Build has its own tests.
func TestTesterProposesStartupForAnExistingSuite(t *testing.T) {
	const owner = "alice@example.com"
	const source = "dev.env.example"
	executable, err := os.Executable()
	require.NoError(t, err)
	cp := newBuildControlPlane(t, Options{
		Team:          &TeamBinding{Owner: owner, Service: &teamServiceFixture{}},
		BuildCacheDir: t.TempDir(), RunsDir: t.TempDir(), HighbayVersion: "v0.4.1",
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute},
		Live:            &LiveConfig{Command: []string{executable}},
	})
	repo := cp.currentWorkspaceDir()
	writeWorkspaceFiles(t, repo, map[string]string{
		source:                            "SHOP_LISTEN=127.0.0.1:8443\n",
		"cmd/shop/main.go":                "package main\nfunc main() {}\n",
		"eval/go.mod":                     "module example.com/shop/eval\n\ngo 1.27.3\n\nrequire github.com/goadesign/highbay v0.4.1\n",
		"eval/gen/cmd/shop-evals/main.go": "package main\nfunc main() {}\n",
		"gen/highbay_imports.json": `{"shop":{"service_package":"gen/shop","composition":"project",
			"implementation_dir":"services/shop","command_dir":"cmd/shop","generated":[],"clients":[]}}`,
	})
	productionBuildGit(t, repo, "add", "--", source, "gen/highbay_imports.json",
		"cmd/shop/main.go", "eval/go.mod", "eval/gen/cmd/shop-evals/main.go")
	productionBuildGit(t, repo, "commit", "-m", "Record the project command and development configuration")
	card := buildableChange(t, cp, "startup")
	build := numberedTargetFixture(t, cp, card, 1)
	build.Roles = buildRolesBuilderOnly
	build.Targets[0].UsesExistingSuite = true
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})

	tester, user := asCaller(owner, CallerTestWriter), asCaller(owner, CallerUser)
	outcome, err := cp.GetTestWriterAssignment(tester)
	require.NoError(t, err)
	assignment, ok := outcome.Work.AsStartup()
	require.True(t, ok)
	assert.Equal(t, build.Base, assignment.SourceCommit)
	assert.Equal(t, map[string]string{"shop": "cmd/shop"}, assignment.Commands)
	assert.Nil(t, assignment.RuntimeUpdate)
	_, err = cp.StartLiveTarget(asCaller(owner, CallerBuilder), &genhighbay.StartLiveTargetPayload{
		ChangeID: card.ChangeID, CandidateCommit: assignment.SourceCommit,
	})
	assertRefusalSays(t, err, "conflict", "Review service startup")
	dirs, err := verifyrun.LeftoverLiveDirs(cp.liveRoot)
	require.NoError(t, err)
	assert.Empty(t, dirs)
	assert.Equal(t, []genhighbay.TestWriterNextAction{"propose_service_startup"}, outcome.NextActions)
	team, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, team.TestWriterHasWork)

	setup := launchSetupResult(suite.LaunchSetup{Services: map[string]suite.ServiceLaunch{
		"shop": {
			Env: map[string]suite.LaunchValue{"SHOP_LISTEN": {{Endpoint: &suite.LaunchEndpoint{
				Service: "shop", Listener: suite.HTTPListener, Format: suite.EndpointAddress,
			}}}},
			Listeners: []suite.ListenerKind{suite.HTTPListener},
			Readiness: suite.LaunchReadiness{Listener: suite.HTTPListener, Probe: suite.ProbeTCP},
			Sources:   []suite.StartupCitation{{File: source, Section: "SHOP_LISTEN"}},
		},
	}})
	request := &genhighbay.ProposeServiceStartupPayload{
		TargetID: assignment.TargetID, Setup: setup,
	}
	_, err = cp.ProposeServiceStartup(user, request)
	assertRefusalSays(t, err, "forbidden", "assigned Tester")
	proposal, err := cp.ProposeServiceStartup(tester, request)
	require.NoError(t, err)
	assert.Equal(t, "awaiting_review", proposal.State)
	repeated, err := cp.ProposeServiceStartup(tester, request)
	require.NoError(t, err)
	assert.Equal(t, proposal.Version, repeated.Version)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.OpenBuild)
	require.NotNil(t, workspace.OpenBuild.TargetProgress.ServiceStartup)
	startupReview, ok := workspace.OpenBuild.TargetProgress.ServiceStartup.Progress.AsFirstReview()
	require.True(t, ok)
	assert.Equal(t, proposal.Version, startupReview.Proposal.Version)
	assert.Equal(t, setup, startupReview.Proposal.Setup)
	team, err = cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, team.TestWriterHasWork)

	approval := &genhighbay.ApproveServiceStartupPayload{TargetID: assignment.TargetID, Version: proposal.Version}
	_, err = cp.ApproveServiceStartup(tester, approval)
	assertRefusalSays(t, err, "forbidden", "project owner")
	stale := *approval
	stale.Version = genhighbay.ServiceStartupVersion(verifyrun.NewRunID())
	_, err = cp.ApproveServiceStartup(user, &stale)
	assertRefusalSays(t, err, "conflict", "Open the current setup")
	saved, err := cp.ApproveServiceStartup(user, approval)
	require.NoError(t, err)
	assert.Equal(t, startupReview.Proposal, saved)
	change, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	started, ok := change.Build.AsStarted()
	require.True(t, ok)
	require.NotNil(t, started.TargetProgress.ServiceStartup)
	approved, ok := started.TargetProgress.ServiceStartup.Progress.AsApproved()
	require.True(t, ok)
	assert.Equal(t, saved, approved.Review)
	plan := verify.Plan{CandidateCommit: build.Base}
	require.NoError(t, bindStartupForTest(t.Context(), cp, repo, build, &plan))
	assert.Equal(t, string(saved.Version), plan.Startup.ID)
}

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
			Sources:   []suite.StartupCitation{{File: source, Section: "SHOP_CONFIG"}},
		},
	}}
	inputs := serviceStartupInputs{repo: repo, sourceCommit: base, commands: map[string]string{"shop": "cmd/shop"}}
	first, err := prepareServiceStartup(t.Context(), inputs, launch)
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
	assert.ErrorContains(t, bindStartupForTest(t.Context(), cp, repo, build, &plan), "Review service startup")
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
	require.NoError(t, bindStartupForTest(t.Context(), cp, repo, build, &plan))
	assert.Equal(t, &first, plan.Startup)
	assert.Equal(t, map[string]string{"shop": "./cmd/shop"}, plan.Binaries)
	require.NoError(t, cp.checkStartupApproval(plan.Startup))

	writeWorkspaceFiles(t, repo, map[string]string{source: "SHOP_CONFIG=alternate\n"})
	productionBuildGit(t, repo, "--literal-pathspecs", "add", "--", source)
	productionBuildGit(t, repo, "commit", "-m", "Change the development configuration")
	changed := productionBuildGit(t, repo, "rev-parse", "HEAD")
	changedPlan := verify.Plan{CandidateCommit: changed}
	assert.ErrorContains(t, bindStartupForTest(t.Context(), cp, repo, build, &changedPlan), "Review service startup")

	inputs.sourceCommit = changed
	second, err := prepareServiceStartup(t.Context(), inputs, launch)
	require.NoError(t, err)
	record.Pending = &startupProposal{TargetID: "second-target", Setup: second}
	require.NoError(t, cp.cards.saveServiceStartup(record))
	require.NoError(t, cp.checkStartupApproval(plan.Startup))
	require.NoError(t, record.approve("second-target", second.ID))
	require.NoError(t, cp.cards.saveServiceStartup(record))
	require.NoError(t, bindStartupForTest(t.Context(), cp, repo, build, &changedPlan))
	assert.Equal(t, &second, changedPlan.Startup)
	assert.ErrorContains(t, cp.checkStartupApproval(plan.Startup), "approved launch setup changed")
	assert.Equal(t, &first, plan.Startup, "the accepted plan retains its own startup snapshot")

	writeWorkspaceFiles(t, repo, map[string]string{inventory: `{
		"shop":{"service_package":"gen/shop","composition":"project",
			"implementation_dir":"services/shop","command_dir":"cmd/shop","generated":[],"clients":[]},
		"billing":{"service_package":"gen/billing","composition":"project",
			"implementation_dir":"services/billing","command_dir":"cmd/billing","generated":[],"clients":[]}
	}`})
	productionBuildGit(t, repo, "add", "--", inventory)
	productionBuildGit(t, repo, "commit", "-m", "Add an adopted service")
	withBilling := productionBuildGit(t, repo, "rev-parse", "HEAD")
	build.Base = withBilling
	build.Targets = []publishedBuildTarget{{buildTarget: buildTarget{ID: "third-target"}, BaseCommit: withBilling}}
	planWithBilling := verify.Plan{CandidateCommit: withBilling}
	assert.ErrorIs(t, bindStartupForTest(t.Context(), cp, repo, build, &planWithBilling), errStartupReviewNeeded)

	inputs.sourceCommit = withBilling
	inputs.commands = map[string]string{"shop": "cmd/shop", "billing": "cmd/billing"}
	launch.Services = maps.Clone(launch.Services)
	launch.Services["billing"] = launch.Services["shop"]
	third, err := prepareServiceStartup(t.Context(), inputs, launch)
	require.NoError(t, err)
	record.Pending = &startupProposal{TargetID: "third-target", Setup: third}
	require.NoError(t, cp.cards.saveServiceStartup(record))
	ready, err := cp.verificationReadinessAt(t.Context(), repo, build, withBilling, record)
	require.NoError(t, err)
	assert.Nil(t, ready.approved)
	require.NotNil(t, ready.pending)
	assert.Equal(t, third.ID, ready.pending.Setup.ID)
	assert.ErrorIs(t, bindStartupForTest(t.Context(), cp, repo, build, &planWithBilling), errStartupReviewNeeded)

	require.NoError(t, record.approve("third-target", third.ID))
	require.NoError(t, cp.cards.saveServiceStartup(record))
	require.NoError(t, bindStartupForTest(t.Context(), cp, repo, build, &planWithBilling))
	assert.Equal(t, &third, planWithBilling.Startup)
	assert.Equal(t, map[string]string{"shop": "./cmd/shop", "billing": "./cmd/billing"}, planWithBilling.Binaries)
}

// bindStartupForTest applies the same readiness decision as Verify and Try it live.
func bindStartupForTest(
	ctx context.Context, cp *ControlPlane, repo string, build buildFile, plan *verify.Plan,
) error {
	ready, err := cp.runReadiness(ctx, repo, build, plan.CandidateCommit)
	if err != nil {
		return err
	}
	ready.bind(plan)
	return nil
}
