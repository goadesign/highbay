// This file proves that an owner's rerun targets one displayed failure and
// preserves the evidence and requests attached to earlier operations.
package controlplane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhttpclient "github.com/goadesign/highbay/gen/http/highbay/client"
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
		CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
	}
	cp := newControlPlane(t, opts)
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) { return owner, nil }))
	t.Cleanup(server.Close)
	transport := genhttpclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		server.Client(), goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{RerunBaselineCheckEndpoint: transport.RerunBaselineCheck()}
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
		SubmissionKey: "e1319d08-e98e-4476-b6b6-857c04cbfffb", Brief: "Add a status endpoint.",
		Attachments: []*genhighbay.TeamMessageAttachment{}, Commit: commit, Service: service,
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
	})
	require.NoError(t, err)
	require.Equal(t, "queued", queued.Delivery.State)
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
	checking, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, checking.Adoption)
	assert.Equal(t, rerun, checking.Adoption.Baseline)
	assert.Equal(t, failed, checking.Adoption.PreviousBaseline)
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
	assert.Equal(t, 1, strings.Count(strings.Join(fixture.calls, "\n"), "wake:"+queued.ChangeID))
	var testRuns int
	for _, command := range goCommands.recorded() {
		if command.Args[0] == "test" {
			testRuns++
		}
	}
	assert.Equal(t, 1, testRuns)
}
