// This file tests the person's three choices for a repository request while
// the baseline tests of the checked-out commit fail: Save keeps the request
// without telling anyone, Plan change lets the Architect record the scope and
// outcomes without authorizing design, and Start authorizes design.
package controlplane

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// failedTestsProject is a project server on a plain Go service whose
	// baseline tests failed on the checked-out commit, with a team that
	// records each wake.
	failedTestsProject struct {
		*heldBaselineProject
		// goCommands answers the Go commands of the check helpers.
		goCommands *fakeCheckGo
	}
)

// TestSaveTellsNobodyUntilThePersonPlansOrStarts covers a Save chosen on a
// page that showed stopped checks, arriving after the tests failed. Highbay
// keeps the words and choices, runs nothing and tells no agent: on replay,
// after a restart and after the tests pass. Another choice under the same
// submission key is refused, and the Architect cannot record outcomes.
func TestSaveTellsNobodyUntilThePersonPlansOrStarts(t *testing.T) {
	p := newFailedTestsProject(t)
	save := p.request("5d0f3a51-8b5e-4c1e-9a3b-2f6f0c1d7e42", "save", "adopt_with_request")
	saved, err := p.cp.StartRepositoryBrief(p.user, save)
	require.NoError(t, err)
	id := saved.ChangeID
	want := &genhighbay.BriefDelivery{Commit: p.commit, Service: save.Service, Strategy: save.Strategy, State: "saved"}
	assert.Equal(t, want, saved.Delivery)
	assert.EqualValues(t, "plan", saved.Action)
	assert.EqualValues(t, "brief_saved", saved.State)
	checks := len(p.goCommands.recorded())
	waits := func(when string) {
		t.Helper()
		p.cp.work.wait(checkWork)
		assert.Empty(t, p.told(id), when)
		assert.Equal(t, want, p.read(t, id).Delivery, when)
	}
	waits("after the save")

	replayed, err := p.cp.StartRepositoryBrief(p.user, save)
	require.NoError(t, err)
	assert.Equal(t, id, replayed.ChangeID)
	assert.Equal(t, want, replayed.Delivery)
	waits("after a replay")
	started := *save
	started.Progress = "start"
	_, err = p.cp.StartRepositoryBrief(p.user, &started)
	assertRefusalSays(t, err, "conflict", "already saved different input")
	waits("after a start under the same key")

	_, err = p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(id))
	assertRefusalSays(t, err, "conflict", "saved this request without starting it")
	opened, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefNextActionKindWorkspace, opened.NextAction.Action.Kind())

	p.reopen(t)
	waits("after a restart")
	assert.Len(t, p.goCommands.recorded(), checks, "a saved request runs no check")

	p.passTests(t)
	waits("after the tests pass")
	assert.EqualValues(t, "start", p.read(t, id).Action)
}

// TestPlanLetsTheArchitectPlanButNotDesign covers Plan change on a saved
// request while the tests fail. The Architect is told once, records the
// scope and outcomes on this commit and waits; passing tests start nothing.
// The person's Start keeps what the Architect recorded and tells it to
// continue.
func TestPlanLetsTheArchitectPlanButNotDesign(t *testing.T) {
	p := newFailedTestsProject(t)
	save := p.request("9c4e2b17-3d6a-4f08-b1e5-7a2c9d0f6b83", "save", "adopt_with_request")
	saved, err := p.cp.StartRepositoryBrief(p.user, save)
	require.NoError(t, err)
	id := saved.ChangeID
	plan := &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "plan", ChangeID: id, Commit: p.commit, Service: save.Service, Strategy: save.Strategy,
	}
	planned, err := p.cp.StartSavedRepositoryBrief(p.user, plan)
	require.NoError(t, err)
	assert.True(t, planned.Delivery.Planning)
	assert.EqualValues(t, "none", planned.Action)
	p.cp.work.wait(checkWork)
	checks := len(p.goCommands.recorded())
	assert.Equal(t, []string{"wake:" + id}, p.told(id))
	assert.Equal(t, &genhighbay.BriefDelivery{
		Commit: p.commit, Service: save.Service, Strategy: save.Strategy, State: "sent", Planning: true,
	}, p.read(t, id).Delivery)

	_, err = p.cp.StartSavedRepositoryBrief(p.user, plan)
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	assert.Equal(t, []string{"wake:" + id}, p.told(id), "a repeated plan sends no second notice")

	opened, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefNextActionKindRecordOutcomes, opened.NextAction.Action.Kind())
	if checks, ok := opened.NextAction.Action.AsRecordOutcomes(); assert.True(t, ok) {
		failed, ok := checks.State.AsTestsFailed()
		if assert.True(t, ok, "the Architect plans around the failed tests") && assert.Len(t, failed.Failures, 1) {
			assert.Equal(t, [3]any{p.commit, "TestService", 1},
				[3]any{checks.Commit, failed.Failures[0].Test, failed.FailureCount})
		}
	}
	recorded, err := p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(id))
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefNextActionKindWaitForChecks, recorded.NextAction.Action.Kind())
	assert.Len(t, p.goCommands.recorded(), checks, "a plan runs no check")

	p.passTests(t)
	assert.Equal(t, []string{"wake:" + id}, p.told(id), "passing tests authorize no design")
	assert.EqualValues(t, "start", p.read(t, id).Action)
	waiting, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefNextActionKindWorkspace, waiting.NextAction.Action.Kind())
	assertRefusalSays(t, p.continueDesign(id, p.commit), "conflict", "sent no new message")
	p.cp.work.wait(checkWork)
	assert.Equal(t, []string{"wake:" + id}, p.told(id), "a Continue from an older page authorizes no design")

	start := *plan
	start.Progress = "start"
	_, err = p.cp.StartSavedRepositoryBrief(p.user, &start)
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	assert.Equal(t, []string{"wake:" + id, "wake-brief-ready:" + id}, p.told(id))
	assert.False(t, p.read(t, id).Delivery.Planning)
	resumed, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefNextActionKindContinueDesign, resumed.NextAction.Action.Kind())
}

// TestPlanKeepsAnEarlierStart covers Plan change on a request the person
// already started on this commit, which waits for the tests to pass. The
// Architect is told now, and the start stays authorized: once the tests
// pass, the request continues without another choice.
func TestPlanKeepsAnEarlierStart(t *testing.T) {
	p := newFailedTestsProject(t)
	start := p.request("1e7b9f40-6c2d-4a85-8f13-d4b0a6e5c297", "start", "adopt_with_request")
	started, err := p.cp.StartRepositoryBrief(p.user, start)
	require.NoError(t, err)
	id := started.ChangeID
	p.cp.work.wait(checkWork)
	assert.Empty(t, p.told(id), "a start waits for passing tests")
	assert.EqualValues(t, "plan", p.read(t, id).Action)

	_, err = p.cp.StartSavedRepositoryBrief(p.user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "plan", ChangeID: id, Commit: p.commit, Service: start.Service, Strategy: start.Strategy,
	})
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	assert.Equal(t, []string{"wake:" + id}, p.told(id))
	assert.Equal(t, &genhighbay.BriefDelivery{
		Commit: p.commit, Service: start.Service, Strategy: start.Strategy, State: "sent",
	}, p.read(t, id).Delivery, "the start stays authorized")
	_, err = p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(id))
	require.NoError(t, err)

	p.passTests(t)
	assert.Equal(t, []string{"wake:" + id, "wake-brief-ready:" + id}, p.told(id))
}

// TestPlanIsRefusedWhenItNoLongerHolds covers the refusals of Plan change: a
// request that migrates first plans only after the tests pass, and a plan
// arriving after the tests passed is refused for a new and for a saved
// request. A refusal saves and tells nothing; Save keeps migrate_first.
func TestPlanIsRefusedWhenItNoLongerHolds(t *testing.T) {
	p := newFailedTestsProject(t)
	migrate := p.request("3a8d5c62-0f4b-4e97-a2c1-6b9e7f0d4a15", "plan", "migrate_first")
	_, err := p.cp.StartRepositoryBrief(p.user, migrate)
	assertRefusalSays(t, err, "unprocessable", "migrates first")
	migrate.Progress = "save"
	migrating, err := p.cp.StartRepositoryBrief(p.user, migrate)
	require.NoError(t, err)
	assert.Equal(t, migrate.Strategy, p.read(t, migrating.ChangeID).Delivery.Strategy)
	assert.EqualValues(t, "none", migrating.Action)
	save := p.request("7f2c0e98-4b1a-4d63-9e5f-0a8b3c6d2e71", "save", "adopt_with_request")
	saved, err := p.cp.StartRepositoryBrief(p.user, save)
	require.NoError(t, err)

	p.passTests(t)
	_, err = p.cp.StartSavedRepositoryBrief(p.user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "plan", ChangeID: saved.ChangeID, Commit: p.commit, Service: save.Service, Strategy: save.Strategy,
	})
	assertRefusalSays(t, err, "conflict", "the checks of this commit changed")
	assert.EqualValues(t, "saved", p.read(t, saved.ChangeID).Delivery.State)
	stale := p.request("c5e1a7d3-2f90-4b68-8d4e-1b7a0f3c9e26", "plan", "adopt_with_request")
	_, err = p.cp.StartRepositoryBrief(p.user, stale)
	assertRefusalSays(t, err, "conflict", "the checks of this commit changed")
	stale.Progress = "save"
	_, err = p.cp.StartRepositoryBrief(p.user, stale)
	require.NoError(t, err, "the refused plan saved nothing under its key")
	p.cp.work.wait(checkWork)
	assert.Empty(t, p.told(migrating.ChangeID))
	assert.Empty(t, p.told(saved.ChangeID))
}

// TestStartOnTheRepairedCommitRechecksThePlan covers the commit that fixes the
// tests. The person starts the planned request there, which replaces its
// scope: a report prepared on the earlier scope is refused, even with the same
// words, and the Architect records the scope and outcomes on the repaired
// commit before it may propose. A lost reply to that report replays.
func TestStartOnTheRepairedCommitRechecksThePlan(t *testing.T) {
	p := newFailedTestsProject(t)
	plan := p.request("8b3f6d20-5e1c-4a79-b0d4-3c9e2a7f1b58", "plan", "adopt_with_request")
	planned, err := p.cp.StartRepositoryBrief(p.user, plan)
	require.NoError(t, err)
	id := planned.ChangeID
	p.cp.work.wait(checkWork)
	first, err := p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(id))
	require.NoError(t, err)

	adoptionTestGit(t, p.opts.WorkspaceDir, "commit", "--allow-empty", "-m", "Fix the tests")
	repaired := genhighbay.RepositoryCommit(adoptionTestGit(t, p.opts.WorkspaceDir, "rev-parse", "HEAD"))
	p.goCommands.setOnRun(nil)
	_, err = p.cp.RunBaselineCheck(p.user, &genhighbay.RunBaselineCheckPayload{Commit: repaired})
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	assert.EqualValues(t, "start", p.read(t, id).Action)
	_, err = p.cp.StartSavedRepositoryBrief(p.user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start", ChangeID: id, Commit: repaired, Service: plan.Service, Strategy: plan.Strategy,
	})
	require.NoError(t, err)
	p.cp.work.wait(checkWork)

	stale := healthOutcomes(id)
	stale.PreviousRevision = first.Revision
	_, err = p.cp.RecordBriefOutcomes(p.guide, stale)
	assertRefusalSays(t, err, "conflict", "scope, outcomes or corrections changed")
	opened, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	recheck, ok := opened.NextAction.Action.AsRecheckOutcomes()
	require.True(t, ok, "the Architect records the plan again on the repaired commit")
	assert.Equal(t, repaired, recheck.Commit)
	_, err = p.cp.ProposeChange(p.guide, &genhighbay.ProposeChangePayload{
		ChangeID: id, Analysis: refundAnalysis("Add a health page."), OutcomesRevision: opened.Revision,
	})
	assertRefusalSays(t, err, "conflict", "record the scope and outcomes on commit "+string(repaired))

	again := healthOutcomes(id)
	again.PreviousRevision = opened.Revision
	rechecked, err := p.cp.RecordBriefOutcomes(p.guide, again)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefNextActionKindContinueDesign, rechecked.NextAction.Action.Kind())
	replayed, err := p.cp.RecordBriefOutcomes(p.guide, again)
	require.NoError(t, err, "a lost reply replays")
	assert.Equal(t, rechecked.Revision, replayed.Revision)
}

// newFailedTestsProject commits a plain Go service and opens a project server
// whose baseline of that commit failed its tests.
func newFailedTestsProject(t *testing.T) *failedTestsProject {
	t.Helper()
	goCommands := newFakeCheckGo(t)
	goCommands.setOnRun(func(command *checkGoCommand) (string, string, int) {
		if command.Args[0] != "test" {
			return "", "", 0
		}
		return `{"Action":"start","Package":"example.com/service"}
{"Action":"output","Package":"example.com/service","Test":"TestService","Output":"service failure\n"}
{"Action":"fail","Package":"example.com/service","Test":"TestService"}
{"Action":"fail","Package":"example.com/service"}
`, "", 1
	})
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":       "module example.com/service\n\ngo 1.27\n",
		"main.go":      "package main\nfunc main() {}\n",
		"main_test.go": "package main\nimport \"testing\"\nfunc TestService(t *testing.T) {}\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go", "main_test.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Go service")
	binding := testTeamBinding()
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: binding, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: goCommands.checkHelper(t), CheckTimeout: time.Minute,
	}
	p := &failedTestsProject{
		heldBaselineProject: &heldBaselineProject{
			cp: newControlPlane(t, opts), opts: opts, team: binding.Service.(*teamServiceFixture),
			user:   WithPrincipal(t.Context(), Principal{ID: binding.Owner, Kind: CallerUser}),
			guide:  WithPrincipal(t.Context(), Principal{ID: binding.Owner, CallerID: "guide", Kind: CallerGuide}),
			commit: genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD")),
		},
		goCommands: goCommands,
	}
	_, err := p.cp.RunBaselineCheck(p.user, &genhighbay.RunBaselineCheckPayload{Commit: p.commit})
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	workspace, err := p.cp.GetWorkspace(p.user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	require.EqualValues(t, "fix_tests", workspace.Adoption.NextAction)
	return p
}

// request is the person's request for the existing service on the failing
// commit, with the button they chose and the adoption strategy.
func (p *failedTestsProject) request(
	key string, progress genhighbay.BriefProgress, strategy genhighbay.RepositoryStrategy,
) *genhighbay.StartRepositoryBriefPayload {
	return &genhighbay.StartRepositoryBriefPayload{
		Progress: progress, SubmissionKey: key, Brief: "Add a health page.",
		Attachments: []*genhighbay.TeamMessageAttachment{}, Commit: p.commit,
		Service:  genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
		Strategy: new(strategy),
	}
}

// passTests makes the tests pass and has the owner rerun the failed baseline.
func (p *failedTestsProject) passTests(t *testing.T) {
	t.Helper()
	failed, err := p.cp.GetWorkspace(p.user)
	require.NoError(t, err)
	require.NotNil(t, failed.Adoption.Baseline)
	p.goCommands.setOnRun(nil)
	_, err = p.cp.RerunBaselineCheck(p.user, &genhighbay.RerunBaselineCheckPayload{OpID: failed.Adoption.Baseline.OpID})
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	passed, err := p.cp.GetWorkspace(p.user)
	require.NoError(t, err)
	require.NotNil(t, passed.Adoption.Baseline)
	require.EqualValues(t, "passed", passed.Adoption.Baseline.State)
}

// told lists, in order, the wakes the team recorded for one request.
func (p *failedTestsProject) told(changeID string) []string {
	p.team.mu.Lock()
	defer p.team.mu.Unlock()
	var calls []string
	for _, call := range p.team.calls {
		if strings.HasSuffix(call, ":"+changeID) {
			calls = append(calls, call)
		}
	}
	return calls
}
