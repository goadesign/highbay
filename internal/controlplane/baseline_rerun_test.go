// This file proves that an owner's rerun targets one displayed failure and
// preserves the evidence and requests attached to earlier operations.
package controlplane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhttpclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
)

// TestRerunBaselineChecksTheDisplayedFailure goes through HTTP, a supervised
// helper, and a reopened project. Only the newly accepted operation may run.
func TestRerunBaselineChecksTheDisplayedFailure(t *testing.T) {
	goCommands := newFakeCheckGo(t)
	goCommands.setOnRun(func(command *checkGoCommand) (string, string, int) {
		if command.Args[0] != "test" {
			return "", "", 0
		}
		return `{"Action":"start","Package":"example.com/shop"}
{"Action":"output","Package":"example.com/shop","Test":"TestShop","Output":"original failure\n"}
{"Action":"fail","Package":"example.com/shop","Test":"TestShop"}
{"Action":"fail","Package":"example.com/shop"}
`, "", 1
	})
	repo := realTempDir(t)
	const testSource = "package main\nimport \"testing\"\nfunc TestShop(t *testing.T) {}\n"
	writeTree(t, repo, map[string]string{
		"go.mod":       "module example.com/shop\n\ngo 1.27\n",
		"main.go":      "package main\nfunc main() {}\n",
		"main_test.go": testSource,
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go", "main_test.go")
	adoptionTestGit(t, repo, "commit", "-m", "Starting module")
	base := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Approved repair applied")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))

	team := testTeamBinding()
	owner := Principal{ID: team.Owner, Kind: CallerUser}
	user := WithPrincipal(t.Context(), owner)
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: goCommands.checkHelper(t), CheckTimeout: time.Minute,
	}
	cp := newControlPlane(t, opts)
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) { return owner, nil }))
	t.Cleanup(server.Close)
	transport := genhttpclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		currentPageTestClient{server.Client()}, goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{
		GetWorkspaceEndpoint:       transport.GetWorkspace(),
		RerunBaselineCheckEndpoint: transport.RerunBaselineCheck(),
	}
	_, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	current, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, current.Adoption)
	require.Equal(t, genhighbay.WorkspaceNextAction("fix_tests"), current.Adoption.NextAction)
	failed := current.Adoption.Baseline
	request := &genhighbay.RerunBaselineCheckPayload{OpID: failed.OpID}
	outsider := WithPrincipal(t.Context(), Principal{ID: "another person", Kind: CallerUser})
	_, err = cp.RerunBaselineCheck(outsider, request)
	assert.Equal(t, "forbidden", goaErrorName(err))
	adoptionTestGit(t, repo, "switch", "--detach", string(base))
	_, err = client.RerunBaselineCheck(user, request)
	assert.Equal(t, "conflict", goaErrorName(err))
	adoptionTestGit(t, repo, "switch", "main")

	t.Run("an earlier check holds up rerun and new repair", func(t *testing.T) {
		adoptionTestGit(t, repo, "switch", "-c", "check-design")
		writeWorkspaceFiles(t, repo, testmodule.Module(t, "example.com/shop", "", map[string]string{
			"design/design.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\nvar _ = API(\"shop\", func() {})\n",
		}))
		adoptionTestGit(t, repo, "add", "go.mod", "go.sum", "design/design.go")
		adoptionTestGit(t, repo, "commit", "-m", "Add design on another checkout")
		insp, earlier, err := cp.inspectAdoption(user)
		require.NoError(t, err)
		require.True(t, earlier.Class.IsGoa())
		checkGo, bin := newFakeEvaluatorGo(t)
		held := holdGoCommands(t, checkGo, bin, "list")
		defer held.release()
		cp.workspaceMu.RLock()
		cp.mu.Lock()
		err = cp.claimAdoptionDependencyCheck(user, insp, earlier, "")
		cp.mu.Unlock()
		cp.workspaceMu.RUnlock()
		require.NoError(t, err)
		held.await(t)
		adoptionTestGit(t, repo, "switch", "main")
		waiting, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.EqualValues(t, "wait_for_repository_check", waiting.Adoption.NextAction)
		require.NotNil(t, waiting.Adoption.RepositoryCheckWait)
		assert.Equal(t, "fix_tests", waiting.Adoption.RepositoryCheckWait.BlockedStep)
		assert.Equal(t, failed, waiting.Adoption.Baseline, "the failure still names the tested operation")
		_, err = client.RerunBaselineCheck(user, request)
		assertRefusalSays(t, err, "conflict", "wait for the current repository operation")
		_, err = cp.StartTestRepair(user, &genhighbay.StartTestRepairPayload{Commit: commit})
		assertRefusalSays(t, err, "conflict", "wait for the repository check shown in Discover")

		// Retain the other checkout's operation while switching this baseline
		// from a failure to each cleanup hold. A fresh client read still sees
		// the verdict, but neither hold can take the occupied slot.
		saveBaseline := func(baseline *genhighbay.BaselineCheck) {
			t.Helper()
			cp.mu.Lock()
			defer cp.mu.Unlock()
			saved, err := cp.cards.loadAdoption()
			require.NoError(t, err)
			saved.Baseline = baseline
			require.NoError(t, cp.cards.saveAdoption(saved))
		}
		func() {
			defer saveBaseline(failed)
			for _, state := range []string{"cleanup_pending", "cleanup_unverified"} {
				hold := *failed
				hold.State, hold.Verdict = state, new(genhighbay.BaselineVerdict("tests_failed"))
				saveBaseline(&hold)
				refreshed, err := client.GetWorkspace(user)
				require.NoError(t, err)
				require.NotNil(t, refreshed.Adoption)
				assert.EqualValues(t, "wait_for_repository_check", refreshed.Adoption.NextAction)
				require.NotNil(t, refreshed.Adoption.RepositoryCheckWait)
				assert.Equal(t, "rerun_baseline", refreshed.Adoption.RepositoryCheckWait.BlockedStep)
				assert.Equal(t, &hold, refreshed.Adoption.Baseline)
				_, err = client.RerunBaselineCheck(user, request)
				assertRefusalSays(t, err, "conflict", "wait for the current repository operation")
				_, err = cp.StartTestRepair(user, &genhighbay.StartTestRepairPayload{Commit: commit})
				assertRefusalSays(t, err, "conflict", "wait for the repository check shown in Discover")
				if state == "cleanup_pending" {
					// This fixture has no receipt to retry, so the owner
					// can settle the hold as unverified while B still runs.
					result, err := cp.RetryCheckCleanup(user, &genhighbay.RetryCheckCleanupPayload{OpID: hold.OpID})
					require.NoError(t, err)
					assert.Equal(t, "cleanup_unverified", result.State)
				}
			}
		}()
		held.release()
		settleChecks(t, cp)
		resumed, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.EqualValues(t, "fix_tests", resumed.Adoption.NextAction)
		assert.Equal(t, failed, resumed.Adoption.Baseline)
	})

	// Set up an approved repair and a sent-and-read request from an earlier
	// server. The request's old authorization stays in the same manifest.
	saved, err := cp.cards.loadAdoption()
	require.NoError(t, err)
	repairBase := saved.BaselineTarget
	repairBase.Commit = base
	repair := testRepairRecord{
		ID: genhighbay.TestRepairID(newOperationID()), Repo: repo, Prefix: ".", TargetRef: "refs/heads/main",
		Target: repairBase, Baseline: &genhighbay.BaselineCheck{
			OpID: newOperationID(), Commit: base, ModulePath: repairBase.Module, State: "tests_failed",
		},
	}.withCandidateCheck(commit, []*genhighbay.RepairFileChange{})
	repair.State, repair.Candidate.CandidateCheck.State = "merged", "passed"
	repair.Candidate.OriginalTestProof = repair.Candidate.CandidateCheck
	require.NoError(t, cp.cards.saveTestRepair(repair))

	sent, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "d55e73ba-5a23-49d6-a8a2-e03b0564a135", Brief: "Add a health page.",
		Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	historical, found, err := cp.cards.loadBrief(sent.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	service := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."})
	historical.Delivery = queuedRepositoryDelivery(commit, service)
	historical.Delivery.State = "sent"
	historical.Delivery.Strategy = new(genhighbay.RepositoryStrategy("adopt_with_request"))
	priorTarget := saved.BaselineTarget
	priorTarget.Device, priorTarget.VolumeID = priorTarget.Device+1, ""
	historical.Delivery.DesignTarget = &priorTarget
	historical.ArchitectReadAt = new(time.Now().UTC())
	require.NoError(t, cp.cards.replaceBriefManifest(historical))
	historical, found, err = cp.cards.loadBrief(sent.ChangeID)
	require.NoError(t, err)
	require.True(t, found)

	queued, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "e1319d08-e98e-4476-b6b6-857c04cbfffb", Brief: "Add a status endpoint.",
		Attachments: []*genhighbay.TeamMessageAttachment{}, Commit: commit, Service: service,
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
	})
	require.NoError(t, err)
	require.Equal(t, "queued", queued.Delivery.State)
	draft, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "3ff5613f-1a4f-4736-ae37-9ecb8a238fcc", Brief: "Save an unsent request.",
		Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	goCommands.reset()
	goCommands.setOnRun(nil)
	inTest, finishTest := make(chan struct{}), make(chan struct{})
	reportTest := sync.OnceFunc(func() { close(inTest) })
	release := sync.OnceFunc(func() { close(finishTest) })
	defer release()
	goCommands.setBeforeRun(func(ctx context.Context, command string) {
		if command != "test" {
			return
		}
		reportTest()
		select {
		case <-finishTest:
		case <-ctx.Done():
		}
	})

	browser, disconnect := context.WithCancel(user)
	rerun, err := client.RerunBaselineCheck(browser, request)
	disconnect()
	require.NoError(t, err)
	assert.Equal(t, "running", rerun.State)
	assert.Equal(t, commit, rerun.Commit)
	assert.NotEqual(t, failed.OpID, rerun.OpID)
	select {
	case <-inTest:
	case <-time.After(15 * time.Second):
		t.Fatal("the accepted baseline did not reach Go tests")
	}
	_, err = client.RerunBaselineCheck(user, request)
	assert.Equal(t, "conflict", goaErrorName(err))
	assert.ErrorContains(t, err, "Review the current baseline status in Discover.")
	checking, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, checking.Adoption)
	assert.Equal(t, rerun, checking.Adoption.Baseline)
	assert.Equal(t, failed, checking.Adoption.PreviousBaseline)
	assertMigrationBriefAction(t, cp, user, draft.ChangeID, "none")
	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		ChangeID: draft.ChangeID, Commit: commit, Service: service,
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
	})
	assert.Equal(t, "conflict", goaErrorName(err))
	release()
	cp.work.wait(checkWork)
	_, err = client.RerunBaselineCheck(user, request)
	assert.Equal(t, "conflict", goaErrorName(err))
	_, err = client.RerunBaselineCheck(user, &genhighbay.RerunBaselineCheckPayload{OpID: rerun.OpID})
	assert.Equal(t, "unprocessable", goaErrorName(err))
	require.NoError(t, cp.Close())

	reopened := newControlPlane(t, opts)
	reopened.work.wait(checkWork)
	after, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, after.Adoption)
	assert.Equal(t, rerun.OpID, after.Adoption.Baseline.OpID)
	assert.Equal(t, "passed", after.Adoption.Baseline.State)
	assert.Equal(t, failed, after.Adoption.PreviousBaseline)
	result, err := reopened.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{OpID: &failed.OpID})
	require.NoError(t, err)
	assert.Contains(t, result.Text, "original failure")
	source, err := reopened.GetBaselineTestSource(user, &genhighbay.GetBaselineTestSourcePayload{
		OpID: failed.OpID, Package: "example.com/shop", Test: "TestShop",
	})
	require.NoError(t, err)
	require.Len(t, source.Files, 1)
	assert.Equal(t, testSource, source.Files[0].Text)
	afterRepair, found, err := reopened.cards.loadTestRepair()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, repair, afterRepair)
	afterSent, found, err := reopened.cards.loadBrief(sent.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, historical, afterSent)
	afterQueued, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: queued.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, "sent", afterQueued.Delivery.State)
	fixture := team.Service.(*teamServiceFixture)
	assert.NotContains(t, fixture.calls, "wake:"+sent.ChangeID)
	assert.NotContains(t, fixture.calls, "wake:"+draft.ChangeID)
	assert.Equal(t, 1, strings.Count(strings.Join(fixture.calls, "\n"), "wake:"+queued.ChangeID))
	var testRuns int
	for _, command := range goCommands.recorded() {
		if command.Args[0] == "test" {
			testRuns++
		}
	}
	assert.Equal(t, 1, testRuns)
}

// TestRerunBaselineWaitsForOwnerAfterRestart leaves interrupted work visible
// even when a queued request would otherwise restart its first baseline.
func TestRerunBaselineWaitsForOwnerAfterRestart(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":  "module example.com/shop\n\ngo 1.27\n",
		"main.go": "package main\nfunc main() {}\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing module")
	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: func() *exec.Cmd {
			t.Error("a check started before the owner restarted the interrupted baseline")
			return exec.Command("false")
		},
		CheckTimeout: time.Minute,
	}
	cp := newControlPlane(t, opts)
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	failed := &genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "tests_failed",
	}
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{BaselineTarget: target, Baseline: failed}))
	brief, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "3f1c2b8a-6d4e-4f7a-9b1c-2d3e4f5a6b7c", Commit: target.Commit,
		Brief: "Add a report.", Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	started := &genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "running",
	}
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{
		BaselineTarget: target, Baseline: started, BaselineStartedAt: dependencyCheckStart, PreviousBaseline: failed,
		Rerun: true,
	}))
	require.NoError(t, cp.Close())

	reopened := newControlPlane(t, opts)
	reopened.work.wait(checkWork)
	view, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	assert.Equal(t, started.OpID, view.Adoption.Baseline.OpID)
	assert.Equal(t, "interrupted", view.Adoption.Baseline.State)
	assert.Equal(t, failed, view.Adoption.PreviousBaseline)
	held, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, "queued", held.Delivery.State)
}

// TestRerunKeepsOlderBaselineEvidence checks that the first failure is still
// addressable by its original operation after two reruns and a restart.
func TestRerunKeepsOlderBaselineEvidence(t *testing.T) {
	t.Parallel()
	commands := newFakeCheckGo(t)
	commands.setOnRun(func(command *checkGoCommand) (string, string, int) {
		if command.Args[0] != "test" {
			return "", "", 0
		}
		return `{"Action":"start","Package":"example.com/shop"}
{"Action":"output","Package":"example.com/shop","Test":"TestShop","Output":"original failure\n"}
{"Action":"fail","Package":"example.com/shop","Test":"TestShop"}
{"Action":"fail","Package":"example.com/shop"}
`, "", 1
	})
	repo := realTempDir(t)
	const source = "package main\nimport \"testing\"\nfunc TestShop(t *testing.T) {}\n"
	writeTree(t, repo, map[string]string{
		"go.mod":       "module example.com/shop\n\ngo 1.27\n",
		"main.go":      "package main\nfunc main() {}\n",
		"main_test.go": source,
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go", "main_test.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing project")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: commands.checkHelper(t), CheckTimeout: time.Minute,
	}
	cp := newControlPlane(t, opts)
	first, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	second, err := cp.RerunBaselineCheck(user, &genhighbay.RerunBaselineCheckPayload{OpID: first.OpID})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	third, err := cp.RerunBaselineCheck(user, &genhighbay.RerunBaselineCheckPayload{OpID: second.OpID})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	require.NoError(t, cp.Close())

	reopened := newControlPlane(t, opts)
	view, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	assert.Equal(t, second.OpID, view.Adoption.PreviousBaseline.OpID)
	assert.Equal(t, third.OpID, view.Adoption.Baseline.OpID)
	failures, err := reopened.GetBaselineTestFailures(user, &genhighbay.GetBaselineTestFailuresPayload{OpID: first.OpID})
	require.NoError(t, err)
	require.Len(t, failures.Failures, 1)
	assert.Equal(t, "TestShop", failures.Failures[0].Test)
	files, err := reopened.GetBaselineTestSource(user, &genhighbay.GetBaselineTestSourcePayload{
		OpID: first.OpID, Package: "example.com/shop", Test: "TestShop",
	})
	require.NoError(t, err)
	require.Len(t, files.Files, 1)
	assert.Equal(t, source, files.Files[0].Text)
	_, err = reopened.GetBaselineTestFailures(user, &genhighbay.GetBaselineTestFailuresPayload{OpID: newOperationID()})
	assert.Equal(t, "not_found", goaErrorName(err))
}

// TestBaselineCheckAfterRemountKeepsFailureEvidence uses the ordinary owner
// action for a changed physical target with the same committed module. The
// request's Start covers only the earlier target, so passing tests on the new
// one start no dependency check.
func TestBaselineCheckAfterRemountKeepsFailureEvidence(t *testing.T) {
	t.Parallel()
	commands := newFakeCheckGo(t)
	repo := realTempDir(t)
	const source = "package main\nimport \"testing\"\nfunc TestShop(t *testing.T) {}\n"
	writeTree(t, repo, map[string]string{
		"go.mod":       "module example.com/shop\n\ngo 1.27\n",
		"go.sum":       "",
		"main.go":      "package main\nfunc main() {}\n",
		"main_test.go": source,
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "go.sum", "main.go", "main_test.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing module")
	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team,
		CheckHelper: commands.checkHelper(t), CheckTimeout: time.Minute,
		ObserveWorkspace: func(ctx context.Context, root string) (WorkspaceObservation, error) {
			view, err := ObserveLocalWorkspace(ctx, root)
			view.Inspection.Class = repoclass.ClassGoaOffPath
			return view, err
		},
	}
	cp := newControlPlane(t, opts)
	_, current, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	stale := current
	stale.Device, stale.VolumeID = stale.Device+1, ""
	failed := &genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: stale.Commit, ModulePath: stale.Module, State: "tests_failed",
	}
	dep := &adoptionDependencies{Target: stale, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "passed"}
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{Baseline: failed, BaselineTarget: stale, Dependencies: dep}))
	dir := filepath.Join(cp.checkWorkDir, failed.OpID)
	writeTree(t, dir, map[string]string{
		baselineTestFailuresFile: `{"complete":true,"failures":[{"package":"example.com/shop","test":"TestShop"}]}`,
		outputFile:               "earlier test log",
		outputMetaFile:           `{"captured":16,"dropped":0}`,
	})
	require.NoError(t, saveBaselineSource(dir, stale.Directory, "."))
	submitted, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "454cf80d-4214-45de-ab66-002b18e38607", Brief: "Add a status endpoint.",
		Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	brief, found, err := cp.cards.loadBrief(submitted.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	brief.Delivery = queuedRepositoryDelivery(stale.Commit, genhighbay.NewAdoptionServiceExisting(
		&genhighbay.ExistingService{PackageDir: "."},
	))
	brief.Delivery.State = "sent"
	brief.Delivery.Strategy = new(genhighbay.RepositoryStrategy("adopt_with_request"))
	brief.Delivery.DesignTarget = &stale
	brief.ArchitectReadAt = new(time.Now().UTC().Round(0))
	require.NoError(t, cp.cards.replaceBriefManifest(brief))
	repair := testRepairRecord{
		ID: genhighbay.TestRepairID(newOperationID()), Repo: repo, Prefix: ".", TargetRef: "refs/heads/main", Target: stale,
		DependencyFloor: &genhighbay.DependencyFloorBlock{Modules: []*genhighbay.ModuleFloorBlock{
			{Module: "example.com/dependency", ResolvedVersion: "v1.0.0", Floor: "v1.1.0"},
		}},
	}.withCandidateCheck(stale.Commit, []*genhighbay.RepairFileChange{})
	repair.State, repair.Candidate.CandidateCheck.State = "merged", "passed"
	require.NoError(t, cp.cards.saveTestRepair(repair))
	require.NoError(t, cp.Close())

	reopened := newControlPlane(t, opts)
	reopened.work.wait(checkWork)
	view, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), view.Adoption.NextAction)
	assert.Equal(t, failed, view.Adoption.Baseline)
	_, err = reopened.RerunBaselineCheck(user, &genhighbay.RerunBaselineCheckPayload{OpID: failed.OpID})
	assert.Equal(t, "conflict", goaErrorName(err))
	rechecked, err := reopened.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: current.Commit})
	require.NoError(t, err)
	reopened.work.wait(checkWork)
	require.NoError(t, reopened.Close())

	settled := newControlPlane(t, opts)
	settled.work.wait(checkWork)
	after, err := settled.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, after.Adoption)
	assert.Equal(t, rechecked.OpID, after.Adoption.Baseline.OpID)
	assert.Equal(t, "passed", after.Adoption.Baseline.State)
	assert.Equal(t, failed, after.Adoption.PreviousBaseline)
	log, err := settled.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{OpID: &failed.OpID})
	require.NoError(t, err)
	assert.Equal(t, "earlier test log", log.Text)
	failures, err := settled.GetBaselineTestFailures(user, &genhighbay.GetBaselineTestFailuresPayload{OpID: failed.OpID})
	require.NoError(t, err)
	require.Len(t, failures.Failures, 1)
	files, err := settled.GetBaselineTestSource(user, &genhighbay.GetBaselineTestSourcePayload{
		OpID: failed.OpID, Package: "example.com/shop", Test: "TestShop",
	})
	require.NoError(t, err)
	require.Len(t, files.Files, 1)
	assert.Equal(t, source, files.Files[0].Text)
	updated, err := settled.cards.loadAdoption()
	require.NoError(t, err)
	assert.Equal(t, current, updated.BaselineTarget)
	assert.False(t, updated.Rerun)
	assert.Nil(t, updated.Dependencies, "the earlier target's result is dropped and no Start authorizes a new check")
	savedBrief, found, err := settled.cards.loadBrief(brief.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, brief, savedBrief)
	savedRepair, found, err := settled.cards.loadTestRepair()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, repair, savedRepair)
	assert.NotContains(t, team.Service.(*teamServiceFixture).calls, "wake:"+brief.ChangeID)
	var runs int
	for _, command := range commands.recorded() {
		if command.Args[0] == "test" {
			runs++
		}
	}
	assert.Equal(t, 1, runs)
}
