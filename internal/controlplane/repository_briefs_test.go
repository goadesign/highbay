package controlplane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
)

// repositoryBriefTeam lets a test act while the Architect notification is in flight.
type repositoryBriefTeam struct {
	*teamServiceFixture
	started chan string
	release <-chan struct{}
}

// WakeArchitect exposes the in-flight change to the test before returning a delivery result.
func (f *repositoryBriefTeam) WakeArchitect(
	ctx context.Context, changeID string, adoption *genhighbay.WorkspaceAdoption,
) error {
	select {
	case f.started <- changeID:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-f.release:
		return f.teamServiceFixture.WakeArchitect(ctx, changeID, adoption)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestRepositoryBriefCompletesAfterBrowserDisconnect checks one HTTP acceptance,
// exact baseline reuse, and one Architect notification per queued request.
func TestRepositoryBriefCompletesAfterBrowserDisconnect(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	repo := realTempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/service\n\ngo 1.27\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600))
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Go service")

	checkStarted, releaseCheck := make(chan struct{}), make(chan struct{})
	unblockCheck := sync.OnceFunc(func() { close(releaseCheck) })
	var announceCheck sync.Once
	daemon.setBeforeCall(func(ctx context.Context, verb string) {
		if verb != "create" {
			return
		}
		announceCheck.Do(func() { close(checkStarted) })
		select {
		case <-releaseCheck:
		case <-ctx.Done():
		}
	})
	team := testTeamBinding()
	releaseWake := make(chan struct{})
	unblockWake := sync.OnceFunc(func() { close(releaseWake) })
	fixture := &repositoryBriefTeam{
		teamServiceFixture: team.Service.(*teamServiceFixture),
		started:            make(chan string, 8), release: releaseWake,
	}
	team.Service = fixture
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		Checker: candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
	}
	cp := newControlPlane(t, opts)
	defer unblockCheck()
	defer unblockWake()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return Principal{ID: team.Owner, Kind: CallerUser}, nil
	}))
	defer server.Close()
	transport := genhighbayhttp.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		server.Client(), goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{
		StartRepositoryBriefEndpoint: transport.StartRepositoryBrief(),
		ReadSubmittedBriefEndpoint:   transport.ReadSubmittedBrief(),
		SendBriefToArchitectEndpoint: transport.SendBriefToArchitect(),
		GetWorkspaceEndpoint:         transport.GetWorkspace(),
	}
	start, err := client.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, start.Adoption)
	require.NotNil(t, start.Adoption.Repository.Commit)
	commit := *start.Adoption.Repository.Commit
	_, err = cp.ConfigureWorkspaceAdoption(user, &genhighbay.AdoptionChoice{
		Commit: commit, Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
	})
	require.NoError(t, err)
	unsent, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "f9b87caf-a561-4d87-ae8b-881ecd819368",
		Brief:         "Save these ideas for later.", Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)

	firstRequest := &genhighbay.StartRepositoryBriefPayload{
		SubmissionKey: "8b57c810-eb70-4e7f-b7de-fd1af1cb6161",
		Commit:        commit, Brief: "Add a health page.",
		Attachments: []*genhighbay.TeamMessageAttachment{
			{Name: "example.txt", MediaType: "text/plain", Data: []byte("green means healthy")},
		},
	}
	browser, cancel := context.WithCancel(user)
	first, err := client.StartRepositoryBrief(browser, firstRequest)
	cancel()
	require.NoError(t, err)
	require.NotNil(t, first.Delivery)
	assert.Equal(t, "queued", first.Delivery.State)
	select {
	case <-checkStarted:
	case <-time.After(15 * time.Second):
		t.Fatal("the baseline did not start after accepting the request")
	}
	second, err := client.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		SubmissionKey: "ff4123ca-c7f7-4fb2-868d-1b1865d14e78", Commit: commit,
		Brief: "Add a maintenance page.", Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	replay, err := client.StartRepositoryBrief(user, firstRequest)
	require.NoError(t, err)
	assert.Equal(t, first, replay)
	unblockCheck()
	var inFlight string
	select {
	case inFlight = <-fixture.started:
	case <-time.After(15 * time.Second):
		t.Fatal("the baseline passed without notifying the Architect")
	}
	require.Contains(t, []string{first.ChangeID, second.ChangeID}, inFlight)
	sending, err := client.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: inFlight})
	require.NoError(t, err)
	require.Equal(t, "sending", sending.Delivery.State)
	require.NoError(t, client.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{ChangeID: inFlight}))
	unblockWake()
	cp.checkOps.Wait()

	for _, accepted := range []*genhighbay.SubmittedBrief{first, second} {
		id := accepted.ChangeID
		got, err := client.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: id})
		require.NoError(t, err)
		assert.Equal(t, &genhighbay.BriefDelivery{Commit: commit, State: "sent"}, got.Delivery)
		assert.Equal(t, accepted.Attachments, got.Attachments)
		assert.Nil(t, got.ArchitectReadAt)
		require.NoError(t, client.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{ChangeID: id}))
	}
	workspace, err := client.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, "passed", workspace.Adoption.Baseline.State)
	assert.Len(t, daemon.createdContainers(), 2, "one baseline checks the shared commit")
	fixture.mu.Lock()
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+first.ChangeID))
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+second.ChangeID))
	assert.Zero(t, slicesCount(fixture.calls, "wake:"+unsent.ChangeID))
	fixture.mu.Unlock()

	// A check that passes after the branch advances cannot release a queued
	// request against either the tested commit or the newly observed one.
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Select a new baseline")
	advanced, err := client.GetWorkspace(user)
	require.NoError(t, err)
	newCommit := *advanced.Adoption.Repository.Commit
	_, err = cp.ConfigureWorkspaceAdoption(user, &genhighbay.AdoptionChoice{
		Commit: newCommit, Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
	})
	require.NoError(t, err)
	laterCheck, releaseLaterCheck := make(chan struct{}), make(chan struct{})
	unblockLaterCheck := sync.OnceFunc(func() { close(releaseLaterCheck) })
	defer unblockLaterCheck()
	var announceLater sync.Once
	daemon.setBeforeCall(func(ctx context.Context, verb string) {
		if verb == "create" {
			announceLater.Do(func() { close(laterCheck) })
			select {
			case <-releaseLaterCheck:
			case <-ctx.Done():
			}
		}
	})
	staleRequest := &genhighbay.StartRepositoryBriefPayload{
		SubmissionKey: "05092c37-c07c-4fa0-8946-b823b9d1189f", Commit: newCommit,
		Brief: "Archive retired maintenance windows.", Attachments: []*genhighbay.TeamMessageAttachment{},
	}
	stale, err := client.StartRepositoryBrief(user, staleRequest)
	require.NoError(t, err)
	select {
	case <-laterCheck:
	case <-time.After(15 * time.Second):
		t.Fatal("the newly selected baseline did not start")
	}
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance while checking")
	unblockLaterCheck()
	cp.checkOps.Wait()
	replay, err = client.StartRepositoryBrief(user, staleRequest)
	require.NoError(t, err)
	assert.Equal(t, stale, replay)
	fixture.mu.Lock()
	assert.Zero(t, slicesCount(fixture.calls, "wake:"+stale.ChangeID))
	fixture.mu.Unlock()

	require.NoError(t, cp.Close())
	reopened := newControlPlane(t, opts)
	saved, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: first.ChangeID})
	require.NoError(t, err)
	require.Equal(t, "sent", saved.Delivery.State)
}
