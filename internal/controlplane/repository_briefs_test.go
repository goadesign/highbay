package controlplane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/testmodule"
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

// TestRepositoryBriefSavesWithoutCheckRunner keeps the owner's words and files
// readable until a baseline passes, even when the owner replaces the checkout.
func TestRepositoryBriefSavesWithoutCheckRunner(t *testing.T) {
	parent := realTempDir(t)
	repo := filepath.Join(parent, "checkout")
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":  "module example.com/service\n\ngo 1.27\n",
		"main.go": "package main\nfunc main() {}\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Go service")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
	}
	cp := newControlPlane(t, opts)

	saved, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		SubmissionKey: "03bef682-f061-4806-95e9-741bf76d9bcc", Commit: commit,
		Brief: "Add a readiness endpoint.", Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
		Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
		Attachments: []*genhighbay.TeamMessageAttachment{
			{Name: "sample.txt", MediaType: "text/plain", Data: []byte("Ready only after startup.")},
		},
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	reopened, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: saved.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, "Add a readiness endpoint.", reopened.Brief)
	require.Len(t, reopened.Attachments, 1)
	assert.Equal(t, "sample.txt", reopened.Attachments[0].Name)
	require.NotNil(t, reopened.Delivery)
	assert.Equal(t, commit, reopened.Delivery.Commit)
	assert.EqualValues(t, "queued", reopened.Delivery.State)

	// Keep the same commit and path but give the checkout a new inode.
	require.NoError(t, cp.Close())
	original := filepath.Join(parent, "original")
	require.NoError(t, os.Rename(repo, original))
	adoptionTestGit(t, parent, "clone", "--quiet", "--no-local", "--", original, repo)
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	_, target, err := cp.inspectAdoption(t.Context())
	require.NoError(t, err)
	require.Equal(t, commit, target.Commit)
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{
		BaselineTarget: target,
		ImportScan:     noServiceDesign,
		Baseline: &genhighbay.BaselineCheck{
			OpID: newOperationID(), Commit: commit, ModulePath: target.Module, State: "passed",
		},
	}))
	assert.True(t, cp.notifyQueuedBriefs(t.Context(), commit))
	ready, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: saved.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, ready.Delivery)
	assert.EqualValues(t, "sent", ready.Delivery.State)
}

// TestRepositoryBriefReportsMissingDesignManifest verifies the workspace can
// show the recovery action after saving an existing Goa repository request.
func TestRepositoryBriefReportsMissingDesignManifest(t *testing.T) {
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod": "module example.com/orders\n\ngo 1.27\n\nrequire goa.design/goa/v3 v3.37.1\n",
		"design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = API("orders", func() {})
var _ = Service("orders", func() {})
`,
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	cp := newControlPlane(t, Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
	})
	saved, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		SubmissionKey: "91fd7b28-c86b-4b8e-9fff-5b8746fa8792", Commit: commit,
		Brief: "Add a receipt for each order.", Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
		Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)

	overview, err := cp.GetWorkspace(user, nil)
	require.NoError(t, err)
	require.NoError(t, genhighbay.ValidateWorkspaceOverviewValue(overview))
	require.NotNil(t, overview.Adoption)
	assert.EqualValues(t, "resolve_findings", overview.Adoption.NextAction)
	assert.True(t, slices.ContainsFunc(overview.Adoption.Repository.Findings, func(finding *genhighbay.RepositoryFinding) bool {
		return finding.Code == "dependency_resolution" && strings.Contains(finding.Detail, "Commit go.mod and go.sum")
	}))
	reopened, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: saved.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, saved.Brief, reopened.Brief)
}

// TestRepositoryBriefRecoversAfterCheckoutChange checks that a dependency
// check cannot deliver a request for another commit or strand an accepted one.
func TestRepositoryBriefRecoversAfterCheckoutChange(t *testing.T) {
	for _, tc := range []struct {
		name             string
		startOnNewCommit bool
	}{
		{name: "resume the original request after returning"},
		{name: "save a request on the new commit while checking", startOnNewCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			startFakeGoTests(t, `{"Action":"pass","Package":"example.com/shop/design"}`+"\n", 0)
			repo := realTempDir(t)
			files := testmodule.Module(t, "example.com/shop", "", map[string]string{
				"design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = API("shop", func() {})
var _ = Service("shop", func() {})
`,
				"gen/highbay_imports.json": shopInventoryFixture,
				"services/shop/shop.go":    "package shop\n",
			})
			writeWorkspaceFiles(t, repo, files)
			require.NoError(t, initCommittedFixtureGit(repo))
			team := testTeamBinding()
			user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
			cp := newControlPlane(t, Options{
				WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
				CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
			})
			insp, original, err := cp.inspectAdoption(user)
			require.NoError(t, err)
			baseline := saveServiceImportCheck(t, cp, original, nil)

			// Leave the operation live until the person commits a change.
			pending := adoptionDependencies{
				Target: original, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "checking",
			}
			adoption, err := cp.cards.loadAdoption()
			require.NoError(t, err)
			adoption.Dependencies = &pending
			require.NoError(t, cp.cards.saveAdoption(adoption))
			cp.activeAdoptionBaseline = pending.OpID
			first := &genhighbay.StartRepositoryBriefPayload{
				SubmissionKey: "1ba14067-0aae-49c8-8265-ec0d7da86e09",
				Brief:         "Add an order lookup.", Commit: original.Commit,
				Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
				Attachments: []*genhighbay.TeamMessageAttachment{
					{Name: "example.txt", MediaType: "text/plain", Data: []byte("Use the public order number.")},
				},
			}
			saved, err := cp.StartRepositoryBrief(user, first)
			require.NoError(t, err)
			cp.work.wait(checkWork)
			adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance while checking dependencies")
			current := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
			expectedCommit, expectedID := original.Commit, saved.ChangeID
			if tc.startOnNewCommit {
				next := *first
				next.Commit, next.SubmissionKey = current, "97ab95da-05fd-4c7d-a739-16701d8d15ea"
				second, err := cp.StartRepositoryBrief(user, &next)
				require.NoError(t, err, "a busy check on another commit must not block saving the request")
				assert.EqualValues(t, "queued", second.Delivery.State)
				expectedCommit, expectedID = current, second.ChangeID
				cp.work.wait(checkWork)
			}
			require.ErrorContains(t, cp.finishAdoptionDependencyCheck(user, insp, pending), "workspace commit changed")
			cp.work.wait(checkWork)

			if !tc.startOnNewCommit {
				adoptionTestGit(t, repo, "switch", "--detach", string(original.Commit))
				reopened, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: saved.ChangeID})
				require.NoError(t, err)
				require.EqualValues(t, "start", reopened.Action)
				_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
					ChangeID: saved.ChangeID, Commit: original.Commit, Strategy: first.Strategy,
				})
				require.NoError(t, err)
				cp.work.wait(checkWork)
			}
			reopened, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: expectedID})
			require.NoError(t, err)
			require.NotNil(t, reopened.Delivery)
			assert.EqualValues(t, "sent", reopened.Delivery.State)
			assert.Equal(t, expectedCommit, reopened.Delivery.Commit)
			assert.Equal(t, first.Brief, reopened.Brief)
			require.Len(t, reopened.Attachments, 1)
			assert.Equal(t, first.Attachments[0].Name, reopened.Attachments[0].Name)
			latest, err := cp.cards.loadAdoption()
			require.NoError(t, err)
			require.NotNil(t, latest.Dependencies)
			assert.Equal(t, "passed", latest.Dependencies.State)
			assert.Equal(t, expectedCommit, latest.Dependencies.Target.Commit)
			assert.NotEqual(t, pending.OpID, latest.Dependencies.OpID)
			require.NotNil(t, latest.Baseline)
			if tc.startOnNewCommit {
				assert.Equal(t, current, latest.Baseline.Commit)
				assert.NotEqual(t, baseline, latest.Baseline.OpID)
				firstAgain, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: saved.ChangeID})
				require.NoError(t, err)
				assert.EqualValues(t, "queued", firstAgain.Delivery.State)
			} else {
				assert.Equal(t, baseline, latest.Baseline.OpID)
			}
			fixture := team.Service.(*teamServiceFixture)
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+expectedID))
		})
	}
}

// TestRepositoryBriefCompletesAfterBrowserDisconnect checks one HTTP acceptance,
// exact baseline reuse, and one Architect notification per queued request.
func TestRepositoryBriefCompletesAfterBrowserDisconnect(t *testing.T) {
	goCommands := newFakeCheckGo(t)
	repo := realTempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/service\n\ngo 1.27\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600))
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Go service")

	checkStarted, releaseCheck := make(chan struct{}), make(chan struct{})
	unblockCheck := sync.OnceFunc(func() { close(releaseCheck) })
	var announceCheck sync.Once
	goCommands.setBeforeRun(func(ctx context.Context, command string) {
		if command != "test" {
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
		CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
	}
	cp := newControlPlane(t, opts)
	defer unblockCheck()
	defer unblockWake()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "guide", Kind: CallerGuide})
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return Principal{ID: team.Owner, Kind: CallerUser}, nil
	}))
	defer server.Close()
	transport := genhighbayhttp.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		server.Client(), goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{
		StartRepositoryBriefEndpoint:      transport.StartRepositoryBrief(),
		StartSavedRepositoryBriefEndpoint: transport.StartSavedRepositoryBrief(),
		ReadSubmittedBriefEndpoint:        transport.ReadSubmittedBrief(),
		SendBriefToArchitectEndpoint:      transport.SendBriefToArchitect(),
		GetWorkspaceEndpoint:              transport.GetWorkspace(),
	}
	start, err := client.GetWorkspace(user, &genhighbay.GetWorkspacePayload{})
	require.NoError(t, err)
	require.NotNil(t, start.Adoption)
	require.NotNil(t, start.Adoption.Repository.Commit)
	commit := *start.Adoption.Repository.Commit
	existing := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."})
	newService := genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{})
	unsent, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "f9b87caf-a561-4d87-ae8b-881ecd819368",
		Brief:         "Save these ideas for later.", Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)

	firstRequest := &genhighbay.StartRepositoryBriefPayload{
		Strategy:      new(genhighbay.RepositoryStrategy("adopt_with_request")),
		SubmissionKey: "8b57c810-eb70-4e7f-b7de-fd1af1cb6161",
		Commit:        commit, Brief: "Add a health page.",
		Attachments: []*genhighbay.TeamMessageAttachment{
			{Name: "example.txt", MediaType: "text/plain", Data: []byte("green means healthy")},
		},
	}
	_, err = client.StartRepositoryBrief(user, firstRequest)
	require.ErrorContains(t, err, "choose the service")
	firstRequest.Service = genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "missing"})
	_, err = client.StartRepositoryBrief(user, firstRequest)
	require.ErrorContains(t, err, "select a main package")
	firstRequest.Service = existing
	browser, cancel := context.WithCancel(user)
	first, err := client.StartRepositoryBrief(browser, firstRequest)
	cancel()
	require.NoError(t, err)
	require.NotNil(t, first.Delivery)
	assert.Equal(t, "queued", first.Delivery.State)
	assert.Equal(t, genhighbay.BriefAction("none"), first.Action)
	select {
	case <-checkStarted:
	case <-time.After(15 * time.Second):
		t.Fatal("the baseline did not start after accepting the request")
	}
	second, err := client.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Strategy:      new(genhighbay.RepositoryStrategy("adopt_with_request")),
		SubmissionKey: "ff4123ca-c7f7-4fb2-868d-1b1865d14e78", Commit: commit,
		Brief: "Add a maintenance page.", Attachments: []*genhighbay.TeamMessageAttachment{},
		Service: newService,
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
	work, err := cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{Kind: ArchitectBrief, ChangeID: inFlight}, work,
		"a cold launch must see the request during its initial delivery")
	claimed, err := cp.claimRepositoryBrief(inFlight, commit, false)
	require.NoError(t, err)
	require.False(t, claimed, "an observer of a queued request cannot post after another sender claims it")
	require.NoError(t, client.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{ChangeID: inFlight}))
	unblockWake()
	cp.work.wait(checkWork)

	for _, accepted := range []*genhighbay.SubmittedBrief{first, second} {
		id := accepted.ChangeID
		got, err := client.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: id})
		require.NoError(t, err)
		assert.Equal(t, &genhighbay.BriefDelivery{
			Commit: commit, State: "sent", Service: accepted.Delivery.Service, Strategy: firstRequest.Strategy,
		}, got.Delivery)
		assert.Equal(t, accepted.Attachments, got.Attachments)
		assert.Nil(t, got.ArchitectReadAt)
		claimed, err := cp.claimRepositoryBrief(id, commit, true)
		require.NoError(t, err)
		require.False(t, claimed, "a caller cannot claim a request already sent")
		require.NoError(t, client.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{ChangeID: id}))
		scope, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: id})
		require.NoError(t, err)
		assert.Equal(t, &genhighbay.RepositoryScope{Commit: commit, Service: accepted.Delivery.Service, Strategy: firstRequest.Strategy}, scope.RepositoryScope)
	}
	workspace, err := client.GetWorkspace(user, &genhighbay.GetWorkspacePayload{})
	require.NoError(t, err)
	assert.Equal(t, "passed", workspace.Adoption.Baseline.State)
	assert.Len(t, goCommands.recorded(), 3, "one baseline checks the shared commit")
	fixture.mu.Lock()
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+first.ChangeID))
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+second.ChangeID))
	assert.Zero(t, slicesCount(fixture.calls, "wake:"+unsent.ChangeID))
	fixture.mu.Unlock()

	// A passing baseline alone cannot accept a proposal begun in an attached session.
	attached, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Show active incidents."})
	require.NoError(t, err)
	opened, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: attached.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, "Show active incidents.", opened.Brief)
	assert.Nil(t, opened.RepositoryScope)
	_, err = cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID: attached.ChangeID, Analysis: refundAnalysis(opened.Brief),
	})
	require.ErrorContains(t, err, "choose the service")
	pending, err := client.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: attached.ChangeID})
	require.NoError(t, err)
	assert.Nil(t, pending.ArchitectReadAt)
	assert.Equal(t, genhighbay.BriefAction("start"), pending.Action)
	scoped, err := client.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
		ChangeID: attached.ChangeID, Commit: commit, Service: existing,
	})
	require.NoError(t, err)
	assert.Equal(t, pending.ChangeID, scoped.ChangeID)
	assert.Equal(t, pending.Brief, scoped.Brief)
	cp.work.wait(checkWork)

	// A check that passes after the branch advances cannot release a queued
	// request against either the tested commit or the newly observed one.
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Select a new baseline")
	advanced, err := client.GetWorkspace(user, &genhighbay.GetWorkspacePayload{})
	require.NoError(t, err)
	newCommit := *advanced.Adoption.Repository.Commit
	laterCheck, releaseLaterCheck := make(chan struct{}), make(chan struct{})
	unblockLaterCheck := sync.OnceFunc(func() { close(releaseLaterCheck) })
	defer unblockLaterCheck()
	var announceLater sync.Once
	goCommands.setBeforeRun(func(ctx context.Context, command string) {
		if command == "test" {
			announceLater.Do(func() { close(laterCheck) })
			select {
			case <-releaseLaterCheck:
			case <-ctx.Done():
			}
		}
	})
	staleRequest := &genhighbay.StartRepositoryBriefPayload{
		Strategy:      new(genhighbay.RepositoryStrategy("adopt_with_request")),
		SubmissionKey: "05092c37-c07c-4fa0-8946-b823b9d1189f", Commit: newCommit,
		Brief: "Archive retired maintenance windows.", Attachments: []*genhighbay.TeamMessageAttachment{},
		Service: existing,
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
	cp.work.wait(checkWork)
	replay, err = client.StartRepositoryBrief(user, staleRequest)
	require.NoError(t, err)
	assert.Equal(t, stale.ChangeID, replay.ChangeID)
	assert.Equal(t, stale.Delivery, replay.Delivery)
	assert.Equal(t, genhighbay.BriefAction("start"), replay.Action)
	work, err = cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{}, work, "an earlier request bound to an old commit cannot take the next launch")

	advanced, err = client.GetWorkspace(user, &genhighbay.GetWorkspacePayload{})
	require.NoError(t, err)
	current := *advanced.Adoption.Repository.Commit
	next, err := client.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Strategy:      new(genhighbay.RepositoryStrategy("adopt_with_request")),
		SubmissionKey: "3ed9332e-88b6-4638-9963-7f7c3c952526", Commit: current, Service: newService,
		Brief: "Show recently resolved incidents.", Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	fixture.mu.Lock()
	assert.Zero(t, slicesCount(fixture.calls, "wake:"+stale.ChangeID))
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+next.ChangeID))
	fixture.mu.Unlock()

	before, found, err := cp.lookupOwnedBrief(team.Owner, stale.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	_, err = client.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
		ChangeID: stale.ChangeID, Commit: current, Service: newService,
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	replay, err = client.StartRepositoryBrief(user, staleRequest)
	require.NoError(t, err)
	assert.Equal(t, stale.ChangeID, replay.ChangeID)
	assert.Equal(t, stale.Brief, replay.Brief)
	assert.Equal(t, &genhighbay.BriefDelivery{Commit: current, Service: newService, State: "sent", Strategy: firstRequest.Strategy}, replay.Delivery)
	after, found, err := cp.lookupOwnedBrief(team.Owner, stale.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	cp.mu.Lock()
	assert.ErrorContains(t, cp.checkProposalBrief(before, nil, nil, nil), "repository scope")
	assert.ErrorContains(t, cp.checkProposalBrief(after, &madeFromSnapshot{
		ProjectCommit: string(newCommit),
	}, nil, nil), "older repository commit")
	cp.mu.Unlock()

	restarted, err := client.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
		ChangeID: first.ChangeID, Commit: current, Service: newService,
	})
	require.NoError(t, err)
	assert.Equal(t, first.Attachments, restarted.Attachments)
	assert.Nil(t, restarted.ArchitectReadAt, "the Architect has not read the request at the newly authorized scope")
	cp.work.wait(checkWork)

	// Recover the durable state left if the process stops after claiming a post.
	cp.mu.Lock()
	crashed, found, err := cp.cards.loadBrief(unsent.ChangeID)
	if err == nil && found {
		crashed.Delivery = queuedRepositoryDelivery(current, existing)
		crashed.Delivery.Strategy = firstRequest.Strategy
		crashed.Delivery.State = "sending"
		err = cp.cards.replaceBriefManifest(crashed)
	}
	cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, found)
	require.NoError(t, cp.Close())
	reopened := newControlPlane(t, opts)
	reopened.work.wait(checkWork)
	saved, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: unsent.ChangeID})
	require.NoError(t, err)
	require.Equal(t, "retry", saved.Delivery.State)
	require.Equal(t, genhighbay.BriefAction("retry"), saved.Action)
	fixture.mu.Lock()
	assert.Zero(t, slicesCount(fixture.calls, "wake:"+unsent.ChangeID))
	fixture.mu.Unlock()
}

// TestSavedRepositoryBriefActions checks the admission and proposal decisions
// together, including a read request that must be restarted on a newer commit.
func TestSavedRepositoryBriefActions(t *testing.T) {
	const current genhighbay.RepositoryCommit = "1111111111111111111111111111111111111111"
	const previous genhighbay.RepositoryCommit = "2222222222222222222222222222222222222222"
	existing := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."})
	cp := newControlPlane(t, Options{})
	for _, tc := range []struct {
		name, state, next string
		commit            genhighbay.RepositoryCommit
		read              bool
		action            genhighbay.BriefAction
		refusal           string
	}{
		{name: "no scope", next: "send_request", action: "start", refusal: "choose the service"},
		{name: "stale queued", state: "queued", next: "send_request", commit: previous, action: "start", refusal: "commit changed"},
		{name: "stale sending", state: "sending", next: "send_request", commit: previous, action: "none", refusal: "commit changed"},
		{name: "stale sent", state: "sent", next: "send_request", commit: previous, action: "start", refusal: "commit changed"},
		{name: "stale read", state: "sent", next: "send_request", commit: previous, read: true, action: "start", refusal: "commit changed"},
		{name: "stale queued with known failure", state: "queued", next: "fix_tests", commit: previous, action: "none", refusal: "Discover"},
		{name: "stale read with known failure", state: "sent", next: "fix_tests", commit: previous, read: true, action: "none", refusal: "Discover"},
		{name: "review queued imports", state: "queued", next: "review_service_imports", commit: current, action: "start", refusal: "Discover"},
		{name: "review before retry", state: "retry", next: "review_service_imports", commit: current, action: "start", refusal: "Discover"},
		{name: "review before first proposal", state: "sent", read: true, next: "review_service_imports", commit: current, action: "start", refusal: "Discover"},
		{name: "wait for in-flight notification", state: "sending", next: "review_service_imports", commit: current, action: "none", refusal: "Discover"},
		{name: "current queued", state: "queued", next: "send_request", commit: current, action: "none"},
		{name: "current sending", state: "sending", next: "send_request", commit: current, action: "none"},
		{name: "current sent", state: "sent", next: "send_request", commit: current, action: "none"},
		{name: "current retry", state: "retry", next: "send_request", commit: current, action: "retry"},
		{name: "opened after uncertain delivery", state: "retry", next: "send_request", commit: current, read: true, action: "none"},
		{name: "workspace blocker", state: "retry", next: "resolve_findings", commit: previous, action: "none", refusal: "commit changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var brief briefRecord
			if tc.commit != "" {
				brief.Delivery = queuedRepositoryDelivery(tc.commit, existing)
				brief.Delivery.State = tc.state
			}
			adoption := &genhighbay.WorkspaceAdoption{
				NextAction: genhighbay.WorkspaceNextAction(tc.next),
				Repository: &genhighbay.RepositoryInspection{
					Commit: new(current), Findings: []*genhighbay.RepositoryFinding{{Code: "no_serving_entrypoint"}},
				},
			}
			assert.Equal(t, tc.action, cp.briefNextAction(brief.Delivery.result(), tc.read, adoption, nil))
			err := requireBriefAdoption(brief, adoption)
			if tc.refusal == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.refusal)
			}
		})
	}
}
