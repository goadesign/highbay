package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhttpclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
)

// TestWorkspaceReportsOutsideServiceDesignPackages verifies the HTTP workspace
// read on an existing Go module before and after it acquires off-layout Goa designs.
func TestWorkspaceReportsOutsideServiceDesignPackages(t *testing.T) {
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":  "module example.com/shop\n\ngo 1.27\n",
		"go.sum":  "",
		"main.go": "package main\n\nfunc main() {}\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "go.sum", "main.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Go module")

	team := testTeamBinding()
	owner := Principal{ID: team.Owner, Kind: CallerUser}
	cp := newControlPlane(t, Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
	})
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return owner, nil
	}))
	defer server.Close()
	transport := genhttpclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		server.Client(), goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{GetWorkspaceEndpoint: transport.GetWorkspace()}
	ctx := WithPrincipal(t.Context(), owner)
	plain, err := client.GetWorkspace(ctx)
	require.NoError(t, err)
	require.NotNil(t, plain.Adoption)
	assert.Nil(t, plain.Adoption.Repository.OutsideServiceDesignPackages)
	assertWorkspaceBaselineOutcome(t, cp, client, ctx)

	writeWorkspaceFiles(t, repo, map[string]string{
		"legacy/pricing/design.go": "package pricing\nimport . \"goa.design/goa/v3/dsl\"\n" +
			"var _ = Service(\"pricing\", func() {})\n",
		"design/design.go": "package design\nimport . \"goa.design/goa/v3/dsl\"\n" +
			"var _ = Service(\"orders\", func() {})\n",
	})
	adoptionTestGit(t, repo, "add", "design/design.go", "legacy/pricing/design.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Goa designs")

	current, err := client.GetWorkspace(ctx)
	require.NoError(t, err)
	require.NotNil(t, current.Adoption)
	observed := current.Adoption.Repository
	assert.Equal(t, "goa_off_path", observed.Class)
	assert.NotEqual(t, plain.Adoption.Repository.Commit, observed.Commit)
	assert.Equal(t, &genhighbay.OutsideServiceDesignPackages{Count: 2, ExampleDir: "design"},
		observed.OutsideServiceDesignPackages)
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), current.Adoption.NextAction)
}

// assertWorkspaceBaselineOutcome checks that the workspace returns the saved
// check, including the reason the check could not finish.
func assertWorkspaceBaselineOutcome(
	t *testing.T, cp *ControlPlane, client *genhighbay.Client, ctx context.Context,
) {
	t.Helper()
	cp.workspaceMu.RLock()
	_, target, err := cp.inspectAdoption(ctx)
	cp.workspaceMu.RUnlock()
	require.NoError(t, err)
	reason := genhighbay.BaselineFailureReason("time_limit")
	baseline := &genhighbay.BaselineCheck{
		OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module,
		State: "interrupted", FailureReason: &reason, Message: new("original test diagnostic"),
	}
	cp.mu.Lock()
	err = cp.cards.saveAdoption(savedAdoption{BaselineTarget: target, Baseline: baseline})
	cp.mu.Unlock()
	require.NoError(t, err)
	current, err := client.GetWorkspace(ctx)
	require.NoError(t, err)
	require.NotNil(t, current.Adoption.Baseline)
	assert.Equal(t, baseline, current.Adoption.Baseline)
	require.NotNil(t, current.WaitingAgreementDetails)
	assert.Equal(t, []*genhighbay.BuildAgreement{}, current.WaitingAgreementDetails.ApprovalBlockers)
}

// TestSaveAdoptionSaysWhetherItsRenamePublished fails a repository setup save
// on each side of the rename that publishes it, as this host's folder
// permissions do: a folder the owner cannot write refuses the staging file,
// and a folder the owner cannot list refuses only the flush that opens it.
// Only a failure after the rename counts as published, and only as the
// save's own result, not joined with another error.
func TestSaveAdoptionSaysWhetherItsRenamePublished(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		mode      os.FileMode
		published bool
	}{
		{name: "before the rename", mode: 0o500},
		{name: "after the rename", mode: 0o300, published: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &cardStore{dir: t.TempDir(), syncAdoptionDir: syncDir}
			earlier, next := savedAdoption{}, savedAdoption{Rerun: true}
			require.NoError(t, store.saveAdoption(earlier))
			require.NoError(t, os.Chmod(store.dir, tc.mode))
			err := store.saveAdoption(next)
			require.NoError(t, os.Chmod(store.dir, 0o700))
			assert.ErrorIs(t, err, fs.ErrPermission)
			assert.Equal(t, tc.published, savePublished(err))
			assert.False(t, savePublished(errors.Join(err, errors.New("a later step failed"))))
			want := earlier
			if tc.published {
				want = next
			}
			wantRaw, err := json.Marshal(want)
			require.NoError(t, err)
			raw, err := os.ReadFile(filepath.Join(store.dir, adoptionFile))
			require.NoError(t, err)
			assert.JSONEq(t, string(wantRaw), string(raw), "every later read returns the published record")
		})
	}
}

// failAdoptionFlushes makes the flush after each repository setup save that
// publishes a record matching when fail, as a disk that refuses it would,
// until the returned function restores it. Call restore once the server's
// background checks are done.
func failAdoptionFlushes(t *testing.T, cp *ControlPlane, when func(savedAdoption) bool) (restore func()) {
	t.Helper()
	cp.mu.Lock()
	cp.cards.syncAdoptionDir = func(dir string) error {
		if saved, err := cp.cards.loadAdoption(); err != nil || when(saved) {
			return errors.Join(syscall.EIO, err)
		}
		return syncDir(dir)
	}
	cp.mu.Unlock()
	restore = sync.OnceFunc(func() {
		cp.mu.Lock()
		cp.cards.syncAdoptionDir = syncDir
		cp.mu.Unlock()
	})
	t.Cleanup(restore)
	return restore
}

// everyAdoption matches every saved repository setup.
func everyAdoption(savedAdoption) bool { return true }

// TestLoadAdoptionRefusesAnImpossibleFailureReason keeps invalid saved
// outcomes from reaching callers that consume the closed result.
func TestLoadAdoptionRefusesAnImpossibleFailureReason(t *testing.T) {
	store := &cardStore{dir: t.TempDir(), syncAdoptionDir: syncDir}
	opID := newOperationID()
	require.NoError(t, store.saveAdoption(savedAdoption{
		Baseline: &genhighbay.BaselineCheck{
			OpID: opID, State: "passed", FailureReason: new(genhighbay.BaselineFailureReason("time_limit")),
		},
	}))
	_, err := store.loadAdoption()
	require.ErrorContains(t, err, "saved baseline operation "+opID+" has an invalid failure reason")
}

// TestAdoptionBaselineFollowsTheInspectedCommit exercises both Discover
// mutations, concurrent branch advancement, brief recovery, and the actual
// check helper and native Go command boundary.
func TestAdoptionBaselineFollowsTheInspectedCommit(t *testing.T) {
	t.Parallel()

	daemon := newFakeCheckGo(t)

	repo := realTempDir(t)
	node := filepath.Join(repo, "backend")
	require.NoError(t, os.Mkdir(node, 0o700))
	const mod = "module example.com/backend\n\ngo 1.27\n"
	require.NoError(t, os.WriteFile(filepath.Join(node, "go.mod"), []byte(mod), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(node, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(repo, "sibling"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "sibling", "go.mod"), []byte("module example.com/sibling\n"), 0o600))
	const shopFile = "services/shop/design/shop.go"
	const existing = "package design\nimport _ \"example.com/backend/shared\"\n"
	writeWorkspaceFiles(t, node, map[string]string{
		"gen/highbay_imports.json": shopInventoryFixture,
		shopFile:                   existing,
		"shared/state.go":          "package shared\nvar Enabled bool\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "backend/go.mod", "backend/main.go", "sibling/go.mod",
		"backend/gen/highbay_imports.json", "backend/"+shopFile, "backend/shared/state.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing modules")

	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "guide", Kind: CallerGuide})
	var inspections atomic.Int32
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: node, Team: team,
		ObserveWorkspace: func(ctx context.Context, dir string) (WorkspaceObservation, error) {
			inspections.Add(1)
			return ObserveLocalWorkspace(ctx, dir)
		},
		CheckHelper: daemon.checkHelper(t), CheckTimeout: time.Minute,
	}
	cp := newControlPlane(t, opts)
	cp.changesWait, cp.changesPoll = 150*time.Millisecond, 25*time.Millisecond
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return Principal{ID: team.Owner, Kind: CallerUser}, nil
	}))
	defer server.Close()
	transport := genhttpclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		currentPageTestClient{server.Client()}, goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{
		GetWorkspaceEndpoint:     transport.GetWorkspace(),
		RunBaselineCheckEndpoint: transport.RunBaselineCheck(),
		SubmitBriefEndpoint:      transport.SubmitBrief(),
		WaitForChangesEndpoint:   transport.WaitForChanges(),
	}
	start, err := client.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, start.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), start.Adoption.NextAction)
	assert.Equal(t, []string{"."}, start.Adoption.Repository.MainPackages)
	base := *start.Adoption.Repository.Commit
	_, err = cp.RunBaselineCheck(guide, &genhighbay.RunBaselineCheckPayload{Commit: base})
	require.ErrorContains(t, err, "only the project owner")

	entered, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	var first atomic.Bool
	daemon.setBeforeRun(func(ctx context.Context, command string) {
		if command != "test" || !first.CompareAndSwap(false, true) {
			return
		}
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	request, cancel := context.WithCancel(user)
	started, err := client.RunBaselineCheck(request, &genhighbay.RunBaselineCheckPayload{Commit: base})
	cancel()
	require.NoError(t, err)
	require.Equal(t, "running", started.State)
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatal("the detached check did not start")
	}
	brief, err := client.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "d55e73ba-5a23-49d6-a8a2-e03b0564a135", Brief: "Add a status endpoint.",
		Attachments: []*genhighbay.TeamMessageAttachment{
			{Name: "example.txt", MediaType: "text/plain", Data: []byte("example")},
		},
	})
	require.NoError(t, err)
	input := &genhighbay.SendBriefToArchitectPayload{ChangeID: brief.ChangeID}
	require.ErrorContains(t, cp.SendBriefToArchitect(user, input), "finish repository setup")
	_, err = cp.UpdateDraft(guide)
	assertRefusalSays(t, err, "unprocessable", "design has not started on this commit")
	_, err = cp.RefreshStory(guide)
	assertRefusalSays(t, err, "unprocessable", "design has not started on this commit")
	running, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, genhighbay.WorkspaceNextAction("wait_for_baseline"), running.Adoption.NextAction)
	beforeWait := inspections.Load()
	idle, err := client.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: running.Version})
	require.NoError(t, err)
	assert.Equal(t, running.Version, idle.Version)
	assert.Equal(t, beforeWait, inspections.Load(), "an idle browser wait does not parse sources")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance selected branch")
	advanced, err := client.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: running.Version})
	require.NoError(t, err)
	assert.NotEqual(t, running.Version, advanced.Version)
	assert.Equal(t, beforeWait, inspections.Load(), "a Git commit wakes the browser without parsing")
	waiting, err := client.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, waiting.Adoption.Repository.Commit)
	current := *waiting.Adoption.Repository.Commit
	assert.NotEqual(t, base, current)
	assert.EqualValues(t, "wait_for_repository_check", waiting.Adoption.NextAction)
	assert.Nil(t, waiting.Adoption.UnconfirmedCheck)
	require.NotNil(t, waiting.Adoption.RepositoryCheckWait)
	earlier, found := waiting.Adoption.RepositoryCheckWait.Reason.AsEarlierCheck()
	require.True(t, found)
	assert.Equal(t, &genhighbay.EarlierRepositoryCheck{
		Check: "baseline", Commit: base, ModulePath: started.ModulePath,
	}, earlier)
	assert.False(t, waiting.Adoption.RepositoryCheckWait.AcceptsRequests)
	setup := briefSetupAction(waiting.Adoption, nil)
	require.NotNil(t, setup)
	assert.Equal(t, "highbay", setup.Actor)
	_, err = client.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: current})
	assertRefusalSays(t, err, "conflict", "wait for the repository check shown in Discover")
	beforeWait = inspections.Load()
	releaseOnce()
	cp.work.wait(checkWork)

	changed, err := client.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: advanced.Version})
	require.NoError(t, err)
	assert.NotEqual(t, advanced.Version, changed.Version)
	assert.Equal(t, beforeWait, inspections.Load(), "a changed baseline wakes the browser without parsing")
	after, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, "passed", after.Adoption.Baseline.State)
	assert.Equal(t, base, after.Adoption.Baseline.Commit)
	assert.NotEqual(t, base, *after.Adoption.Repository.Commit)
	assert.Nil(t, after.Adoption.ServiceImports, "the previous commit cannot grant permission")
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), after.Adoption.NextAction, "the previous commit's pass does not count")
	require.ErrorContains(t, cp.SendBriefToArchitect(user, input), "finish repository setup")
	assert.Equal(t, current, *after.Adoption.Repository.Commit)
	architect, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), architect.Adoption.NextAction)
	assert.Equal(t, "example.txt", architect.Attachments[0].Name)
	saved, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Nil(t, saved.ArchitectReadAt)
	calls := daemon.recorded()
	require.Len(t, calls, 3)
	for _, call := range calls {
		assert.True(t, slices.Contains(call.Env, "GOWORK=off"), call.Env)
	}
	assert.Equal(t, []string{"telemetry", "off"}, calls[0].Args)
	assert.Equal(t, []string{"mod", "download"}, calls[1].Args)
	assert.NoDirExists(t, calls[1].Dir, "the manifest staging directory is disposable")
	assert.NotEqual(t, calls[1].source(), calls[1].Dir, "download reads a private manifest")
	assert.Equal(t, calls[2].source(), calls[2].Dir)
	assert.Contains(t, calls[2].Env, "GOPROXY=off")
	assert.Contains(t, calls[2].Args, "./...")

	require.NoError(t, cp.Close())
	reopened := newControlPlane(t, opts)
	resumed, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, after.Adoption, resumed.Adoption)
	output, err := reopened.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{OpID: &started.OpID})
	require.NoError(t, err)
	assert.Contains(t, output.Text, "go test")
	recovered, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, saved, recovered)

	draftInput := filepath.Join(node, "go.sum")
	require.NoError(t, os.WriteFile(draftInput, nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(node, "notes.md"), nil, 0o600))
	latest, err := reopened.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: current})
	require.NoError(t, err)
	assert.NotEqual(t, started.OpID, latest.OpID)
	reopened.work.wait(checkWork)
	blocked, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, "passed", blocked.Adoption.Baseline.State)
	assert.Equal(t, genhighbay.WorkspaceNextAction("resolve_findings"), blocked.Adoption.NextAction)
	assert.Condition(t, func() bool {
		return slices.ContainsFunc(blocked.Adoption.Repository.Findings, func(f *genhighbay.RepositoryFinding) bool {
			return f.Severity == "blocker" && strings.Contains(f.Detail, "go.sum")
		})
	})
	require.ErrorContains(t, reopened.SendBriefToArchitect(user, input), "finish repository setup")
	require.NoError(t, os.Remove(draftInput))
	review, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), review.Adoption.NextAction)
	require.NotNil(t, review.Adoption.ServiceImports)
	require.Len(t, review.Adoption.ServiceImports.Groups, 1)
	assert.Equal(t, shopFile, review.Adoption.ServiceImports.Groups[0].File)
	assert.Contains(t, review.Adoption.ServiceImports.Groups[0].Detail, "example.com/backend/shared")
	require.ErrorContains(t, reopened.SendBriefToArchitect(user, input), "finish repository setup")
	choice := &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
		ChangeID: brief.ChangeID, Commit: current,
		Service: genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}),
	}
	_, err = reopened.StartSavedRepositoryBrief(user, choice)
	require.ErrorContains(t, err, "review the existing service imports")
	choice.Strategy = new(genhighbay.RepositoryStrategy("leave_as_is"))
	accepted, err := reopened.StartSavedRepositoryBrief(user, choice)
	require.NoError(t, err)
	assert.Equal(t, brief.Attachments, accepted.Attachments)
	require.NotNil(t, accepted.Delivery)
	assert.Equal(t, new(review.Adoption.ServiceImports.Total), accepted.Delivery.KeptServiceImports)
	reopened.work.wait(checkWork)
	fixture := team.Service.(*teamServiceFixture)
	fixture.mu.Lock()
	wakes := slicesCount(fixture.calls, "wake:"+brief.ChangeID)
	fixture.mu.Unlock()
	assert.Equal(t, 1, wakes)

	// Another tab must not replace the decision for this same checked commit.
	another := &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "ae122284-039d-4a4e-ab01-8a30d386c318", Commit: current,
		Brief: "Add an inventory report.", Service: choice.Service,
		Strategy: new(genhighbay.RepositoryStrategy("migrate_first")),
	}
	_, err = reopened.StartRepositoryBrief(user, another)
	require.ErrorContains(t, err, "already reviewed")
	another.Strategy = nil
	followup, err := reopened.StartRepositoryBrief(user, another)
	require.NoError(t, err)
	require.NotNil(t, followup.Delivery)
	assert.Nil(t, followup.Delivery.KeptServiceImports)
	reopened.work.wait(checkWork)
	require.NoError(t, reopened.Close())
	resumedPlane := newControlPlane(t, opts)
	original, err := resumedPlane.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, original.Delivery)
	assert.Equal(t, current, original.Delivery.Commit)
	assert.Equal(t, new(1), original.Delivery.KeptServiceImports)
	known, err := resumedPlane.approvedServiceImports(user, repo, "backend", string(current))
	require.NoError(t, err)
	require.Len(t, known, 1)
	assert.Equal(t, "example.com/backend/shared", known[0].Imported)
	// Refresh uses the same saved decision as Build. A second file cannot
	// inherit the original service design's permission after a restart.
	locations := map[string]importguard.ServiceLocation{"shop": importguard.HighbayServiceLocation("shop")}
	draft := map[string]string{shopFile: existing + "// Edited\n"}
	imports, err := resumedPlane.checkStoryDesignImports(user, repo, "backend", string(current), "design", draft, mod, locations, nil)
	require.NoError(t, err)
	assert.Empty(t, imports.diagnostic)
	assert.Empty(t, imports.details)
	const added = "services/shop/design/added.go"
	draft[added] = existing
	imports, err = resumedPlane.checkStoryDesignImports(user, repo, "backend", string(current), "design", draft, mod, locations, nil)
	require.NoError(t, err)
	assert.Contains(t, imports.diagnostic, added)
	assert.NotContains(t, imports.diagnostic, shopFile)
	assert.Empty(t, imports.details)
	known, err = resumedPlane.approvedServiceImports(user, repo, "backend", string(base))
	require.NoError(t, err)
	assert.Empty(t, known, "an older branch cannot inherit a later decision")
	writeWorkspaceFiles(t, node, map[string]string{shopFile: "package design\n"})
	adoptionTestGit(t, repo, "commit", "-m", "Remove the direct import", "--", "backend/"+shopFile)
	clean := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	known, err = resumedPlane.approvedServiceImports(user, repo, "backend", clean)
	require.NoError(t, err)
	assert.Empty(t, known, "a removed import must stay removed")

	// Restoring the reviewed bytes does not bring the approval back.
	const reviewedShop = existing
	reviewedBlob := adoptionTestGit(t, repo, "rev-parse", string(current)+":backend/"+shopFile)
	writeWorkspaceFiles(t, node, map[string]string{shopFile: reviewedShop})
	adoptionTestGit(t, repo, "commit", "-m", "Restore the direct import", "--", "backend/"+shopFile)
	restored := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	require.Equal(t, reviewedBlob, adoptionTestGit(t, repo, "rev-parse", restored+":backend/"+shopFile))
	known, err = resumedPlane.approvedServiceImports(user, repo, "backend", restored)
	require.NoError(t, err)
	assert.Empty(t, known, "a restored import is new even with the reviewed bytes")

	// A side branch that removed and restored the import ends the approval
	// once merged, even though the merge leaves the reviewed bytes in place.
	unrelated := func(branch, name string) {
		adoptionTestGit(t, repo, "switch", "-c", branch, string(current))
		writeWorkspaceFiles(t, node, map[string]string{name: "notes\n"})
		adoptionTestGit(t, repo, "add", "backend/"+name)
		adoptionTestGit(t, repo, "commit", "-m", "Add "+name)
	}
	adoptionTestGit(t, repo, "switch", "-c", "side", string(current))
	writeWorkspaceFiles(t, node, map[string]string{shopFile: "package design\n"})
	adoptionTestGit(t, repo, "commit", "-m", "Remove on a side branch", "--", "backend/"+shopFile)
	writeWorkspaceFiles(t, node, map[string]string{shopFile: reviewedShop})
	adoptionTestGit(t, repo, "commit", "-m", "Restore on a side branch", "--", "backend/"+shopFile)
	unrelated("mainline", "docs/mainline.md")
	adoptionTestGit(t, repo, "merge", "--no-ff", "-m", "Merge the side branch", "side")
	merged := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	require.Equal(t, reviewedBlob, adoptionTestGit(t, repo, "rev-parse", merged+":backend/"+shopFile))
	known, err = resumedPlane.approvedServiceImports(user, repo, "backend", merged)
	require.NoError(t, err)
	assert.Empty(t, known, "a removal on a merged side branch ends the approval")

	// A merge with no removal on either line keeps the reviewed occurrence.
	unrelated("quiet-side", "docs/side.md")
	unrelated("quiet-main", "docs/main.md")
	adoptionTestGit(t, repo, "merge", "--no-ff", "-m", "Merge the quiet side", "quiet-side")
	quiet := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	known, err = resumedPlane.approvedServiceImports(user, repo, "backend", quiet)
	require.NoError(t, err)
	require.Len(t, known, 1)
	assert.Equal(t, "example.com/backend/shared", known[0].Imported)

	// Continuing after a drawing review moves the request's delivery to the
	// merged commit. The earlier check still allows its surviving occurrence.
	_, continuedTarget, err := resumedPlane.inspectAdoption(user)
	require.NoError(t, err)
	err = func() error {
		resumedPlane.mu.Lock()
		defer resumedPlane.mu.Unlock()
		moved, found, err := resumedPlane.cards.loadBrief(brief.ChangeID)
		require.NoError(t, err)
		require.True(t, found)
		moved.Delivery.Commit, moved.Delivery.DesignTarget = genhighbay.RepositoryCommit(quiet), &continuedTarget
		return resumedPlane.cards.replaceBriefManifest(moved)
	}()
	require.NoError(t, err)
	known, err = resumedPlane.approvedServiceImports(user, repo, "backend", quiet)
	require.NoError(t, err)
	require.Len(t, known, 1)
	assert.Equal(t, "example.com/backend/shared", known[0].Imported)

	// A version whose header does not parse cannot prove the import survived
	// it. The valid file after it gets the strict check, not an error.
	adoptionTestGit(t, repo, "switch", "-c", "broken-header", string(current))
	writeWorkspaceFiles(t, node, map[string]string{shopFile: existing + "import (\n"})
	adoptionTestGit(t, repo, "commit", "-m", "Break the import header", "--", "backend/"+shopFile)
	writeWorkspaceFiles(t, node, map[string]string{shopFile: reviewedShop})
	adoptionTestGit(t, repo, "commit", "-m", "Repair the import header", "--", "backend/"+shopFile)
	repaired := adoptionTestGit(t, repo, "rev-parse", "HEAD")
	known, err = resumedPlane.approvedServiceImports(user, repo, "backend", repaired)
	require.NoError(t, err)
	assert.Empty(t, known, "an occurrence a broken version cannot show is not kept")

	// Missing evidence grants no exceptions instead of failing every check.
	reviewedAdoption, err := resumedPlane.cards.loadAdoption()
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(resumedPlane.checkWorkDir, reviewedAdoption.Baseline.OpID, serviceImportsFile)))
	known, err = resumedPlane.approvedServiceImports(user, repo, "backend", string(current))
	require.NoError(t, err)
	assert.Empty(t, known)
}

// TestIntentAndDamagedCardsLeaveRepositorySetupAvailable checks that an old
// request and an unreadable sibling neither complete nor hide first-use setup.
// A request proposed while the folder held no project needs the person's
// Start once the folder holds one.
func TestIntentAndDamagedCardsLeaveRepositorySetupAvailable(t *testing.T) {
	t.Parallel()
	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "guide", Kind: CallerGuide})
	dir := realTempDir(t)
	cp := newControlPlane(t, Options{WorkspaceDir: dir, Team: team, ObserveWorkspace: ObserveLocalWorkspace})
	intent := mustPropose(t, cp, guide, "original-request", "Add a service", refundAnalysis("Add a service"))
	require.NoError(t, os.WriteFile(cp.cards.path("damaged"), []byte("{"), 0o600))

	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.27\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600))
	adoptionTestGit(t, dir, "init", "--initial-branch=main")
	adoptionTestGit(t, dir, "add", "go.mod", "main.go")
	adoptionTestGit(t, dir, "commit", "-m", "Existing Go app")

	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	require.Len(t, view.Unreadable, 1)
	assert.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), view.Adoption.NextAction)
	assert.Contains(t, view.Designing, &genhighbay.WorkspaceChange{
		ChangeID: intent.ChangeID, Summary: intent.Summary, State: "proposal",
		RequestRevision: new(intent.RequestRevision), Actions: &genhighbay.BriefActions{Start: true, Notice: "none"},
	}, "the proposal drafted in the empty folder needs the person's Start on the existing app's commit")
	_, err = cp.UpdateDraft(guide)
	assertRefusalSays(t, err, "unprocessable", "design has not started on this commit: its project checks have not passed")
}

// TestInitOnCommittedDocumentation preserves the branch, Git metadata, and
// documentation when either publication phase is interrupted.
func TestInitOnCommittedDocumentation(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"after_wal", "after_existing_fast_forward"} {
		t.Run(point, func(t *testing.T) {
			opts := inPlaceInitOptions(t)
			opts.ObserveWorkspace = ObserveLocalWorkspace
			opts.InitRunner = runInitWithRealGit
			root := opts.WorkspaceDir
			require.NoError(t, os.Mkdir(filepath.Join(root, "docs"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "notes.md"), []byte("Notes"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("Original"), 0o600))
			adoptionTestGit(t, root, "init", "--initial-branch=source")
			adoptionTestGit(t, root, "add", "docs/notes.md", "README.md")
			adoptionTestGit(t, root, "commit", "-m", "Documentation")
			original := adoptionTestGit(t, root, "rev-parse", "HEAD")
			cp := newControlPlane(t, opts)
			require.NoError(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("Dirty"), 0o600))
			user := WithPrincipal(t.Context(), Principal{ID: opts.Team.Owner, Kind: CallerUser})
			view, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.NotNil(t, view.Adoption)
			assert.Equal(t, genhighbay.WorkspaceNextAction("resolve_findings"), view.Adoption.NextAction)
			assert.Condition(t, func() bool {
				return slices.ContainsFunc(view.Adoption.Repository.Findings, func(f *genhighbay.RepositoryFinding) bool {
					return f.Severity == "blocker" && strings.Contains(f.Detail, "before initializing")
				})
			})
			_, err = initInPlaceForTest(cp)
			require.ErrorContains(t, err, "commit only documentation changes")
			assert.NoFileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
			require.NoError(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("Original"), 0o600))
			cp.initStepHook = func(step string) {
				if step == point {
					panic(point)
				}
			}
			require.PanicsWithValue(t, point, func() {
				_, err := initInPlaceForTest(cp)
				assert.NoError(t, err)
			})
			pending, present, err := cp.readWorkspaceRecord()
			require.NoError(t, err)
			require.True(t, present)
			require.NotNil(t, pending.ExistingStarter)
			require.NoError(t, cp.Close())
			require.NoError(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("Staged notes"), 0o600))
			adoptionTestGit(t, root, "add", "README.md")
			staged := adoptionTestGit(t, root, "ls-files", "--stage")
			err = reopenStarterErr(t, opts)
			require.ErrorContains(t, err, "without making a commit")
			assert.ErrorContains(t, err, "Restart Highbay to finish the pending setup")
			assert.Equal(t, staged, adoptionTestGit(t, root, "ls-files", "--stage"))
			require.NoError(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("Original"), 0o600))
			adoptionTestGit(t, root, "add", "README.md")
			if point == "after_wal" {
				tree := adoptionTestGit(t, root, "rev-parse", "HEAD^{tree}")
				other := adoptionTestGit(t, root, "commit-tree", tree, "-p", original, "-m", "Another commit")
				adoptionTestGit(t, root, "merge", "--no-ff", "--no-commit", other)
				require.Empty(t, adoptionTestGit(t, root, "status", "--porcelain"))
				err = reopenStarterErr(t, opts)
				require.ErrorContains(t, err, "Git operation is in progress")
				assert.ErrorContains(t, err, "Preserve any work it holds")
				assert.ErrorContains(t, err, "only if the branch and its commit stay unchanged")
				assert.Equal(t, other, adoptionTestGit(t, root, "rev-parse", "MERGE_HEAD"))
				assert.Equal(t, original, adoptionTestGit(t, root, "rev-parse", "HEAD"))
				assert.FileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
				adoptionTestGit(t, root, "merge", "--abort")
			}
			reopened := newControlPlane(t, opts)
			final, present, err := reopened.readWorkspaceRecord()
			require.NoError(t, err)
			require.True(t, present)
			assert.Nil(t, final.ExistingStarter)
			assert.Equal(t, "source", adoptionTestGit(t, root, "branch", "--show-current"))
			assert.Equal(t, pending.ExistingStarter.Commit, adoptionTestGit(t, root, "rev-parse", "HEAD"))
			assert.Equal(t, original, adoptionTestGit(t, root, "rev-parse", "HEAD^"))
			assert.Equal(t, "Original", adoptionTestGit(t, root, "show", "HEAD:README.md"))
			assert.Equal(t, "Notes", adoptionTestGit(t, root, "show", "HEAD:docs/notes.md"))
			assert.Empty(t, adoptionTestGit(t, root, "status", "--porcelain"))
			assert.FileExists(t, filepath.Join(root, "go.mod"))
		})
	}
}

// TestInitOnUnbornRepository checks the first commit and the saved workspace
// after an ordinary start or a restart partway through publishing the starter.
func TestInitOnUnbornRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		point string
		notes bool
	}{
		{name: "empty"},
		{name: "notes", notes: true},
		{name: "after record", point: "after_wal", notes: true},
		{name: "after ref", point: "after_unborn_ref", notes: true},
		{name: "partial checkout", point: "after_unborn_index", notes: true},
		{name: "after checkout", point: "after_existing_fast_forward", notes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := inPlaceInitOptions(t)
			opts.ObserveWorkspace = ObserveLocalWorkspace
			opts.InitRunner = runInitWithRealGit
			root := opts.WorkspaceDir
			adoptionTestGit(t, root, "init", "--initial-branch=source")
			adoptionTestGit(t, root, "remote", "add", "kept", "https://example.invalid/workspace.git")
			if tc.notes {
				require.NoError(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("My project\n"), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(root, "prompt.txt"), []byte("My notes\n"), 0o600))
			}
			hook := filepath.Join(root, ".git", "hooks", "reference-transaction")
			require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\nexit 98\n"), 0o700))
			cp := newControlPlane(t, opts)
			user := WithPrincipal(t.Context(), Principal{ID: opts.Team.Owner, Kind: CallerUser})
			view, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.NotNil(t, view.Adoption)
			assert.Equal(t, genhighbay.WorkspaceNextAction("write_request"), view.Adoption.NextAction)
			assert.Empty(t, view.Adoption.Repository.Findings)
			if tc.point == "" {
				project, err := initInPlaceForTest(cp)
				require.NoError(t, err)
				require.NotNil(t, project)
			} else {
				cp.initStepHook = func(step string) {
					if step == tc.point {
						if step == "after_unborn_index" {
							adoptionTestGit(t, root, "checkout-index", "--", "go.mod")
						}
						panic(step)
					}
				}
				require.PanicsWithValue(t, tc.point, func() {
					_, err := initInPlaceForTest(cp)
					assert.NoError(t, err)
				})
				pending, present, err := cp.readWorkspaceRecord()
				require.NoError(t, err)
				require.True(t, present)
				require.NotNil(t, pending.ExistingStarter)
				assert.Empty(t, pending.ExistingStarter.Base)
				if tc.point == "after_unborn_ref" {
					assert.Equal(t, pending.ExistingStarter.Commit, adoptionTestGit(t, root, "rev-parse", "HEAD"))
					assert.NoFileExists(t, filepath.Join(root, "go.mod"))
				} else if tc.point == "after_unborn_index" {
					assert.FileExists(t, filepath.Join(root, "go.mod"))
					assert.NoFileExists(t, filepath.Join(root, "go.sum"))
				}
				require.NoError(t, cp.Close())
				if tc.point == "after_wal" {
					collision := filepath.Join(root, "go.mod")
					require.NoError(t, os.WriteFile(collision, []byte("module example.com/preserved\n"), 0o600))
					err := reopenStarterErr(t, opts)
					require.ErrorContains(t, err, `The starter would replace "go.mod".`)
					assert.ErrorContains(t, err, "Restart Highbay to finish the pending setup")
					assert.NoFileExists(t, filepath.Join(root, ".git", "refs", "heads", "source"))
					assert.FileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
					words, err := os.ReadFile(collision)
					require.NoError(t, err)
					assert.Equal(t, "module example.com/preserved\n", string(words))
					require.NoError(t, os.Rename(collision, filepath.Join(t.TempDir(), "go.mod")))
				}
				if tc.point == "after_unborn_ref" {
					attrPath := writeInertStarterAttributes(t, root)
					assertStarterAttrConflict(
						t, reopenStarterErr(t, opts),
						"Pending starter checkout stopped after updating the branch.",
						"Restart Highbay to finish the pending setup",
					)
					require.NoError(t, os.Remove(attrPath))
				}
				cp = newControlPlane(t, opts)
				assert.Equal(t, pending.ExistingStarter.Commit, adoptionTestGit(t, root, "rev-parse", "HEAD"))
			}
			final, present, err := cp.readWorkspaceRecord()
			require.NoError(t, err)
			require.True(t, present)
			assert.Nil(t, final.ExistingStarter)
			assert.Equal(t, "source", adoptionTestGit(t, root, "branch", "--show-current"))
			assert.Equal(t, "1", adoptionTestGit(t, root, "rev-list", "--count", "HEAD"))
			assert.Equal(t, "https://example.invalid/workspace.git", adoptionTestGit(t, root, "remote", "get-url", "kept"))
			assert.FileExists(t, hook)
			assert.FileExists(t, filepath.Join(root, "go.mod"))
			assert.Empty(t, adoptionTestGit(t, root, "status", "--porcelain", "--untracked-files=no"))
			if tc.notes {
				readme, err := os.ReadFile(filepath.Join(root, "README.md"))
				require.NoError(t, err)
				assert.Equal(t, "My project\n", string(readme))
				prompt, err := os.ReadFile(filepath.Join(root, "prompt.txt"))
				require.NoError(t, err)
				assert.Equal(t, "My notes\n", string(prompt))
				assert.ElementsMatch(t, []string{"?? README.md", "?? prompt.txt"},
					strings.Split(adoptionTestGit(t, root, "status", "--porcelain"), "\n"))
			}
		})
	}
}

// TestUnbornRepositoryStarterCollision checks that an untracked file on a
// starter path is named and left alone before the first commit is published.
func TestUnbornRepositoryStarterCollision(t *testing.T) {
	t.Parallel()
	opts := inPlaceInitOptions(t)
	opts.ObserveWorkspace = ObserveLocalWorkspace
	opts.InitRunner = runInitWithRealGit
	root := opts.WorkspaceDir
	adoptionTestGit(t, root, "init", "--initial-branch=source")
	collision := filepath.Join(root, ".gitignore")
	require.NoError(t, os.WriteFile(collision, []byte("My ignore rules\n"), 0o600))
	second := filepath.Join(root, "docs", "design", "index.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(second), 0o700))
	require.NoError(t, os.WriteFile(second, []byte("My project instructions\n"), 0o600))
	cp := newControlPlane(t, opts)
	_, err := initInPlaceForTest(cp)
	require.EqualError(t, err, `The starter would replace ".gitignore", "docs/design/index.md". Move or rename the existing paths. Run init_project again when ready.`)
	assert.True(t, isConflictError(err))
	assert.NoFileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
	assert.NoFileExists(t, filepath.Join(root, ".git", "refs", "heads", "source"))
	assert.Empty(t, adoptionTestGit(t, root, "ls-files"))
	words, err := os.ReadFile(collision)
	require.NoError(t, err)
	assert.Equal(t, "My ignore rules\n", string(words))
	words, err = os.ReadFile(second)
	require.NoError(t, err)
	assert.Equal(t, "My project instructions\n", string(words))
}

// TestUnbornRepositoryStagingBlocksInitialization keeps the person's index
// and shows the same recovery instruction in Discover and init_project.
func TestUnbornRepositoryStagingBlocksInitialization(t *testing.T) {
	t.Parallel()
	opts := inPlaceInitOptions(t)
	opts.ObserveWorkspace = ObserveLocalWorkspace
	opts.InitRunner = runInitWithRealGit
	root := opts.WorkspaceDir
	adoptionTestGit(t, root, "init", "--initial-branch=source")
	require.NoError(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("Ready to commit\n"), 0o600))
	adoptionTestGit(t, root, "add", "README.md")
	staged := adoptionTestGit(t, root, "ls-files", "--stage")
	cp := newControlPlane(t, opts)
	cp.changesWait, cp.changesPoll = 400*time.Millisecond, 20*time.Millisecond
	user := WithPrincipal(t.Context(), Principal{ID: opts.Team.Owner, Kind: CallerUser})
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("resolve_findings"), view.Adoption.NextAction)
	require.Len(t, view.Adoption.Repository.Findings, 1)
	finding := view.Adoption.Repository.Findings[0]
	assert.Equal(t, "blocker", finding.Severity)
	assert.Contains(t, finding.Detail, "Unstage files you want to keep")
	assert.Contains(t, finding.Detail, "commit only documentation")
	_, err = initInPlaceForTest(cp)
	require.ErrorContains(t, err, finding.Detail)
	assert.Equal(t, staged, adoptionTestGit(t, root, "ls-files", "--stage"))
	assert.NoFileExists(t, filepath.Join(root, ".git", "refs", "heads", "source"))
	assert.NoFileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))

	// Unstaging changes readiness without changing a single working file.
	unstage := func(name, version string) {
		t.Helper()
		adoptionTestGit(t, root, "rm", "--cached", "--", name)
		changed, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: version})
		require.NoError(t, err)
		assert.NotEqual(t, version, changed.Version)
		ready, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.Equal(t, changed.Version, ready.Version)
		assert.Equal(t, genhighbay.WorkspaceNextAction("write_request"), ready.Adoption.NextAction)
	}
	unstage("README.md", view.Version)
	// A working .gitmodules can hide the only staged entry from Git diffs.
	writeTree(t, root, map[string]string{".gitmodules": "[submodule \"lib\"]\n path = lib\n ignore = all\n"})
	adoptionTestGit(t, root, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",lib")
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption)
	assert.Equal(t, genhighbay.WorkspaceNextAction("resolve_findings"), view.Adoption.NextAction)
	_, err = initInPlaceForTest(cp)
	assert.ErrorContains(t, err, finding.Detail)
	unstage("lib", view.Version)
}

// TestUnbornRepositoryKeepsTheUsersFirstCommit checks recovery when someone
// commits on the selected branch while starter publication is interrupted.
func TestUnbornRepositoryKeepsTheUsersFirstCommit(t *testing.T) {
	t.Parallel()
	opts := inPlaceInitOptions(t)
	opts.ObserveWorkspace = ObserveLocalWorkspace
	opts.InitRunner = runInitWithRealGit
	root := opts.WorkspaceDir
	adoptionTestGit(t, root, "init", "--initial-branch=source")
	cp := newControlPlane(t, opts)
	cp.initStepHook = func(step string) {
		if step == "after_wal" {
			panic(step)
		}
	}
	require.PanicsWithValue(t, "after_wal", func() {
		_, err := initInPlaceForTest(cp)
		assert.NoError(t, err)
	})
	require.NoError(t, cp.Close())
	require.NoError(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("First user commit\n"), 0o600))
	adoptionTestGit(t, root, "add", "README.md")
	adoptionTestGit(t, root, "commit", "-m", "First user commit")
	committed := adoptionTestGit(t, root, "rev-parse", "HEAD")
	reopened, err := newControlPlaneFixture(opts)
	if reopened != nil {
		t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	}
	require.ErrorContains(t, err, "Git branch changed")
	assert.Equal(t, committed, adoptionTestGit(t, root, "rev-parse", "HEAD"))
	assert.Equal(t, "First user commit", adoptionTestGit(t, root, "show", "HEAD:README.md"))
	assert.Empty(t, adoptionTestGit(t, root, "status", "--porcelain"))
	assert.NoFileExists(t, filepath.Join(root, "go.mod"))
	assert.FileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
}

// TestUnbornRepositoryRefusesConcurrentGitWork puts another Git action
// between the publisher's validation and each write that could replace it.
func TestUnbornRepositoryRefusesConcurrentGitWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		point  string
		commit bool
		want   string
	}{
		{
			name: "another first commit", point: "before_unborn_ref", commit: true,
			want: "the Git branch changed while publishing the starter",
		},
		{
			name: "newly staged files", point: "after_unborn_ref",
			want: "the staged files changed during starter publication",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := inPlaceInitOptions(t)
			opts.ObserveWorkspace = ObserveLocalWorkspace
			opts.InitRunner = runInitWithRealGit
			root := opts.WorkspaceDir
			adoptionTestGit(t, root, "init", "--initial-branch=source")
			cp := newControlPlane(t, opts)
			note := filepath.Join(root, "README.md")
			var wantTip, wantIndex string
			cp.initStepHook = func(step string) {
				if step != tc.point {
					return
				}
				require.NoError(t, os.WriteFile(note, []byte("The user's notes\n"), 0o600))
				adoptionTestGit(t, root, "add", "README.md")
				if tc.commit {
					adoptionTestGit(t, root, "commit", "-m", "First user commit")
				}
				wantTip = adoptionTestGit(t, root, "rev-parse", "HEAD")
				wantIndex = adoptionTestGit(t, root, "ls-files", "--stage")
			}
			_, err := initInPlaceForTest(cp)
			assert.ErrorContains(t, err, tc.want)
			assert.True(t, isConflictError(err))
			require.NotEmpty(t, wantTip)
			assert.Equal(t, wantTip, adoptionTestGit(t, root, "rev-parse", "HEAD"))
			assert.Equal(t, wantIndex, adoptionTestGit(t, root, "ls-files", "--stage"))
			words, err := os.ReadFile(note)
			require.NoError(t, err)
			assert.Equal(t, "The user's notes\n", string(words))
			assert.NoFileExists(t, filepath.Join(root, "go.mod"))
			assert.FileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
		})
	}
}

// TestInitOnExistingRepoGitAttributes locks existing-repo starter refusal,
// direct HTTP conflict mapping, retry vs restart recovery, and external-edit
// checks when inert local Git attribute rules block checkout.
func TestInitOnExistingRepoGitAttributes(t *testing.T) {
	t.Parallel()
	newStarterRepo := func(t *testing.T, committed bool) (Options, string) {
		t.Helper()
		opts := inPlaceInitOptions(t)
		opts.ObserveWorkspace = ObserveLocalWorkspace
		opts.InitRunner = runInitWithRealGit
		root := opts.WorkspaceDir
		adoptionTestGit(t, root, "init", "--initial-branch=source")
		if !committed {
			return opts, ""
		}
		require.NoError(t, os.Mkdir(filepath.Join(root, "docs"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "notes.md"), []byte("Notes"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("Original"), 0o600))
		adoptionTestGit(t, root, "add", "docs/notes.md", "README.md")
		adoptionTestGit(t, root, "commit", "-m", "Documentation")
		return opts, adoptionTestGit(t, root, "rev-parse", "HEAD")
	}
	postInitHTTP := func(t *testing.T, cp *ControlPlane, ownerID string) (int, goahttp.ErrorResponse) {
		t.Helper()
		handler := NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
			return Principal{ID: ownerID, CallerID: "guide", Kind: CallerGuide}, nil
		})
		req := httptest.NewRequest(http.MethodPost, "/workspace/init",
			strings.NewReader(`{"dir":".","module_path":"example.com/shop"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var resp goahttp.ErrorResponse
		if rec.Code != http.StatusOK {
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp), "body=%s", rec.Body.String())
			t.Logf("POST /workspace/init -> HTTP %d (%s): %s", rec.Code, resp.Name, resp.Message)
		}
		return rec.Code, resp
	}

	for _, tc := range []struct {
		name              string
		committed         bool
		viaHTTP           bool
		untracked         bool
		duringPreparation bool
	}{
		{name: "initial/unborn"},
		{name: "initial/committed_http", committed: true, viaHTTP: true},
		{name: "initial/untracked_attributes", untracked: true},
		{name: "attributes_added_during_preparation", duringPreparation: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts, original := newStarterRepo(t, tc.committed)
			root := opts.WorkspaceDir
			var attrPath string
			if tc.untracked {
				attrPath = filepath.Join(root, ".gitattributes")
				require.NoError(t, os.WriteFile(attrPath, []byte("docs/** linguist-documentation\n"), 0o600))
			} else if !tc.duringPreparation {
				attrPath = writeInertStarterAttributes(t, root)
			}
			var preparationCommands int
			opts.InitRunner = func(ctx context.Context, dir, logPath string, args ...string) error {
				preparationCommands++
				if attrPath == "" {
					attrPath = writeInertStarterAttributes(t, root)
				}
				return runInitWithRealGit(ctx, dir, logPath, args...)
			}
			cp := newControlPlane(t, opts)
			if tc.viaHTTP {
				code, resp := postInitHTTP(t, cp, opts.Team.Owner)
				assert.Equal(t, http.StatusConflict, code)
				assert.Equal(t, "conflict", resp.Name)
				assert.Contains(t, resp.Message, "info/attributes")
				assert.Contains(t, resp.Message, "Starter setup stopped before updating the branch.")
				assert.Contains(t, resp.Message, "Run init_project again when ready.")
				assert.NotContains(t, resp.Message, "and retry")
			} else if tc.untracked {
				_, err := initInPlaceForTest(cp)
				require.True(t, isConflictError(err), "expected a starter conflict, got %v", err)
				assert.ErrorContains(t, err, `untracked attributes file ".gitattributes"`)
				assert.ErrorContains(t, err, "Move it out of the working tree.")
				assert.ErrorContains(t, err, "Run init_project again when ready.")
			} else {
				_, err := initInPlaceForTest(cp)
				assertStarterAttrConflict(
					t, err,
					"Starter setup stopped before updating the branch.",
					"Run init_project again when ready.",
				)
			}
			if tc.duringPreparation {
				assert.Positive(t, preparationCommands)
			} else {
				assert.Zero(t, preparationCommands)
			}
			assert.NoFileExists(t, filepath.Join(opts.CardsDir, workspaceRecordFile))
			assert.NoFileExists(t, filepath.Join(root, "go.mod"))
			if tc.committed {
				assert.Equal(t, original, adoptionTestGit(t, root, "rev-parse", "HEAD"))
			} else {
				assert.NoFileExists(t, filepath.Join(root, ".git", "refs", "heads", "source"))
				assert.Empty(t, adoptionTestGit(t, root, "ls-files", "--stage"))
			}
			require.NoError(t, cp.Close())
			reopened := newControlPlane(t, opts)
			require.NoError(t, os.Remove(attrPath))
			if tc.viaHTTP {
				code, _ := postInitHTTP(t, reopened, opts.Team.Owner)
				assert.Equal(t, http.StatusOK, code)
			} else {
				_, err := initInPlaceForTest(reopened)
				require.NoError(t, err)
			}
			assert.FileExists(t, filepath.Join(root, "go.mod"))
			if tc.committed {
				assert.Equal(t, original, adoptionTestGit(t, root, "rev-parse", "HEAD^"))
				assert.Equal(t, "Notes", adoptionTestGit(t, root, "show", "HEAD:docs/notes.md"))
			}
		})
	}

	for _, tc := range []struct {
		name           string
		committed      bool
		externalCommit bool
	}{
		{name: "late_after_wal/unborn"},
		{name: "late_after_wal/committed", committed: true},
		{name: "late_after_wal/committed_external_commit", committed: true, externalCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts, original := newStarterRepo(t, tc.committed)
			root := opts.WorkspaceDir
			cp := newControlPlane(t, opts)
			var attrPath string
			cp.initStepHook = func(step string) {
				if step == "after_wal" {
					attrPath = writeInertStarterAttributes(t, root)
				}
			}
			if tc.committed && !tc.externalCommit {
				code, resp := postInitHTTP(t, cp, opts.Team.Owner)
				require.NotEmpty(t, attrPath)
				assert.Equal(t, http.StatusConflict, code)
				assert.Equal(t, "conflict", resp.Name)
				assert.Contains(t, resp.Message, "info/attributes")
				assert.Contains(t, resp.Message, "Pending starter setup stopped before updating the branch.")
				assert.Contains(t, resp.Message, "Restart Highbay to finish the pending setup")
				assert.NotContains(t, resp.Message, "and retry")
			} else {
				_, err := initInPlaceForTest(cp)
				require.NotEmpty(t, attrPath)
				assertStarterAttrConflict(
					t, err,
					"Pending starter setup stopped before updating the branch.",
					"Restart Highbay to finish the pending setup",
				)
			}
			assert.NoFileExists(t, filepath.Join(root, "go.mod"))
			if tc.committed && !tc.externalCommit {
				assert.Equal(t, original, adoptionTestGit(t, root, "rev-parse", "HEAD"))
				code, resp := postInitHTTP(t, cp, opts.Team.Owner)
				assert.Equal(t, http.StatusConflict, code)
				assert.Equal(t, "conflict", resp.Name)
				assert.Contains(t, resp.Message, "pending starter setup")
				assert.Contains(t, resp.Message, "only if the branch and its commit stay unchanged")
				assert.Contains(t, resp.Message, "inspect the branch before continuing")
			}
			require.NoError(t, cp.Close())
			assertStarterAttrConflict(
				t, reopenStarterErr(t, opts),
				"Pending starter setup stopped before updating the branch.",
				"Restart Highbay to finish the pending setup",
			)
			require.NoError(t, os.Remove(attrPath))
			if tc.externalCommit {
				require.NoError(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("User update"), 0o600))
				adoptionTestGit(t, root, "add", "README.md")
				adoptionTestGit(t, root, "commit", "-m", "User update")
				userCommit := adoptionTestGit(t, root, "rev-parse", "HEAD")
				var svc *goa.ServiceError
				require.ErrorAs(t, reopenStarterErr(t, opts), &svc)
				assert.Equal(t, "conflict", svc.GoaErrorName())
				assert.Contains(t, svc.Message, "Git branch changed")
				assert.Equal(t, userCommit, adoptionTestGit(t, root, "rev-parse", "HEAD"))
				assert.Equal(t, "User update", adoptionTestGit(t, root, "show", "HEAD:README.md"))
				assert.NoFileExists(t, filepath.Join(root, "go.mod"))
				return
			}
			recovered := newControlPlane(t, opts)
			final, present, err := recovered.readWorkspaceRecord()
			require.NoError(t, err)
			require.True(t, present)
			assert.Nil(t, final.ExistingStarter)
			assert.FileExists(t, filepath.Join(root, "go.mod"))
			if tc.committed {
				assert.Equal(t, original, adoptionTestGit(t, root, "rev-parse", "HEAD^"))
			}
		})
	}

	t.Run("preserves_non_attribute_errors", func(t *testing.T) {
		t.Parallel()
		other := errors.New("boom")
		assert.Same(t, other, starterAttributeConflict(other, "ignored", "ignored"))
		conflict := genhighbay.MakeConflict(errors.New("existing conflict"))
		assert.Equal(t, conflict, starterAttributeConflict(conflict, "ignored", "ignored"))
		mapped := starterAttributeConflict(
			genhighbay.MakeMergeConflict(errors.New("shared refusal naming info/attributes.")),
			"Starter setup stopped before updating the branch.",
			"Run init_project again when ready.",
		)
		assertStarterAttrConflict(
			t, mapped,
			"Starter setup stopped before updating the branch.",
			"Run init_project again when ready.",
		)
	})
}

// writeInertStarterAttributes writes an inert local Git attributes file inside
// root/.git/info/attributes and returns its path.
func writeInertStarterAttributes(t *testing.T, root string) string {
	t.Helper()
	attrPath := filepath.Join(root, ".git", "info", "attributes")
	require.NoError(t, os.MkdirAll(filepath.Dir(attrPath), 0o700))
	require.NoError(t, os.WriteFile(attrPath, []byte("# inert test attribute rule\n*.md text\n"), 0o600))
	return attrPath
}

// reopenStarterErr reopens opts once and registers cleanup if startup succeeds.
func reopenStarterErr(t *testing.T, opts Options) error {
	t.Helper()
	reopened, err := newControlPlaneFixture(opts)
	if reopened != nil {
		t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	}
	return err
}

// assertStarterAttrConflict unwraps a direct or startup-joined conflict error
// and checks that it preserves the attribute source alongside branch state and
// the matching retry or restart recovery action.
func assertStarterAttrConflict(t *testing.T, err error, branchState, nextAction string) {
	t.Helper()
	var svc *goa.ServiceError
	require.ErrorAs(t, err, &svc, "expected conflict ServiceError, got: %v", err)
	assert.Equal(t, "conflict", svc.GoaErrorName())
	assert.Contains(t, svc.Message, "info/attributes")
	assert.Contains(t, svc.Message, branchState)
	assert.Contains(t, svc.Message, nextAction)
	assert.NotContains(t, svc.Message, "and retry")
}

// runInitWithRealGit exercises starter staging and publication with actual
// Git objects while the fixture supplies its build and dependency responses.
func runInitWithRealGit(ctx context.Context, dir, logPath string, args ...string) error {
	if args[0] != "git" {
		return fakeInitRunner(ctx, dir, logPath, args...)
	}
	out, err := inPlaceTestGit(ctx, dir, args[1:]...).CombinedOutput()
	if err != nil {
		return err
	}
	return os.WriteFile(logPath, out, 0o600)
}

// TestBriefSetupActionDerivesOneStepPerResult proves each brief setup action
// from the derivation result alone: who acts, which variant, and its exact
// commit facts. The unborn-root case is B54's git-init folder with no
// commits: it classifies as new, so the workspace step and the brief step
// agree on initialize_project.
func TestBriefSetupActionDerivesOneStepPerResult(t *testing.T) {
	current := genhighbay.RepositoryCommit("1111111111111111111111111111111111111111")
	previous := genhighbay.RepositoryCommit("2222222222222222222222222222222222222222")
	existing := genhighbay.NewAdoptionServiceExisting(
		&genhighbay.ExistingService{PackageDir: "cmd/app"})
	noEntrypoint := []*genhighbay.RepositoryFinding{{Code: "no_serving_entrypoint"}}

	adoption := func(next genhighbay.WorkspaceNextAction, commit *genhighbay.RepositoryCommit,
		findings []*genhighbay.RepositoryFinding,
	) *genhighbay.WorkspaceAdoption {
		return &genhighbay.WorkspaceAdoption{
			NextAction: next,
			Repository: &genhighbay.RepositoryInspection{
				Class: "go", Source: "committed_tree", Commit: commit,
				MainPackages: []string{"cmd/app"}, Findings: findings,
			},
		}
	}
	scope := func(commit genhighbay.RepositoryCommit,
		service genhighbay.AdoptionService,
	) *genhighbay.RepositoryScope {
		return &genhighbay.RepositoryScope{Commit: commit, Service: service}
	}

	tests := []struct {
		name     string
		adoption *genhighbay.WorkspaceAdoption
		scope    *genhighbay.RepositoryScope
		actor    string
		kind     genhighbay.BriefNextActionKind
	}{
		{name: "restart names both commits",
			adoption: adoption("send_request", &current, nil),
			scope:    scope(previous, existing), actor: "person",
			kind: genhighbay.BriefNextActionKindRestartForCurrentCommit},
		{name: "restart precedes an unfinished workspace step",
			adoption: adoption("resolve_findings", &current, nil),
			scope:    scope(previous, existing), actor: "person",
			kind: genhighbay.BriefNextActionKindRestartForCurrentCommit},
		{name: "known failure takes precedence over restarting at a new commit",
			adoption: adoption("fix_tests", &current, nil),
			scope:    scope(previous, existing), actor: "person",
			kind: genhighbay.BriefNextActionKindWorkspace},
		{name: "missing service chooses a service",
			adoption: adoption("send_request", &current, noEntrypoint),
			scope:    scope(current, genhighbay.AdoptionService{}), actor: "person",
			kind: genhighbay.BriefNextActionKindChooseService},
		{name: "saved service suppresses choose-service and continues",
			adoption: adoption("send_request", &current, noEntrypoint),
			scope:    scope(current, existing), actor: "architect",
			kind: genhighbay.BriefNextActionKindContinueDesign},
		{name: "missing service waits for the workspace step",
			adoption: adoption("run_baseline", &current, noEntrypoint),
			scope:    scope(current, genhighbay.AdoptionService{}), actor: "person",
			kind: genhighbay.BriefNextActionKindWorkspace},
		{name: "unfinished workspace step passes through",
			adoption: adoption("run_baseline", &current, nil),
			scope:    scope(current, existing), actor: "person",
			kind: genhighbay.BriefNextActionKindWorkspace},
		{name: "unborn root initializes the project",
			adoption: &genhighbay.WorkspaceAdoption{
				NextAction: "write_request",
				Repository: &genhighbay.RepositoryInspection{
					Class: "new", Source: "working_tree",
					MainPackages: []string{}, Findings: []*genhighbay.RepositoryFinding{},
				},
			},
			scope: nil, actor: "architect",
			kind: genhighbay.BriefNextActionKindInitializeProject},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			outcome := briefSetupAction(tc.adoption, tc.scope)
			require.NotNil(t, outcome)
			assert.Equal(t, tc.actor, outcome.Actor)
			assert.Equal(t, tc.kind, outcome.Action.Kind())
			switch tc.kind {
			case genhighbay.BriefNextActionKindRestartForCurrentCommit:
				restart, ok := outcome.Action.AsRestartForCurrentCommit()
				require.True(t, ok)
				assert.Equal(t, previous, restart.SavedCommit)
				assert.Equal(t, current, restart.Commit)
			case genhighbay.BriefNextActionKindChooseService:
				choose, ok := outcome.Action.AsChooseService()
				require.True(t, ok)
				assert.Equal(t, current, choose.Commit)
			case genhighbay.BriefNextActionKindContinueDesign:
				cont, ok := outcome.Action.AsContinueDesign()
				require.True(t, ok)
				assert.Equal(t, current, cont.Commit)
			case genhighbay.BriefNextActionKindWorkspace:
				workspace, ok := outcome.Action.AsWorkspace()
				require.True(t, ok)
				assert.Equal(t, tc.adoption.NextAction, workspace.Action)
			}
		})
	}
	assert.Nil(t, briefSetupAction(nil, scope(current, existing)),
		"no adoption facts means no setup step")
}

// adoptionTestGit runs fixture Git with the test's fixed identity and signing.
func adoptionTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := inPlaceTestGit(t.Context(), dir, args...).CombinedOutput()
	require.NoError(t, err, "%s", out)
	return strings.TrimSpace(string(out))
}
