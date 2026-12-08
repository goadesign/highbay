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
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhttpclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
)

// TestAdoptionBaselineFollowsTheInspectedCommit exercises both Discover
// mutations, concurrent branch advancement, brief recovery, and the actual
// child-helper and container command boundary.
func TestAdoptionBaselineFollowsTheInspectedCommit(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	repo := realTempDir(t)
	node := filepath.Join(repo, "backend")
	require.NoError(t, os.Mkdir(node, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(node, "go.mod"), []byte("module example.com/backend\n\ngo 1.27\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(node, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(repo, "sibling"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "sibling", "go.mod"), []byte("module example.com/sibling\n"), 0o600))
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "backend/go.mod", "backend/main.go", "sibling/go.mod")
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
		Checker: candidate.NewContainerRunner(), CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
	}
	cp := newControlPlane(t, opts)
	cp.changesWait, cp.changesPoll = 150*time.Millisecond, 25*time.Millisecond
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return Principal{ID: team.Owner, Kind: CallerUser}, nil
	}))
	defer server.Close()
	transport := genhttpclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		server.Client(), goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{
		GetWorkspaceEndpoint:               transport.GetWorkspace(),
		ConfigureWorkspaceAdoptionEndpoint: transport.ConfigureWorkspaceAdoption(),
		RunBaselineCheckEndpoint:           transport.RunBaselineCheck(),
		SubmitBriefEndpoint:                transport.SubmitBrief(),
		WaitForChangesEndpoint:             transport.WaitForChanges(),
	}
	start, err := client.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, start.Adoption)
	assert.Equal(t, "choose_service", start.Adoption.Next)
	assert.Equal(t, []string{"."}, start.Adoption.Repository.MainPackages)
	base := *start.Adoption.Repository.Commit
	_, err = cp.RunBaselineCheck(guide, &genhighbay.RunBaselineCheckPayload{Commit: base})
	require.ErrorContains(t, err, "only the project owner")
	_, err = cp.ConfigureWorkspaceAdoption(user, &genhighbay.AdoptionChoice{
		Commit: base, Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "missing"}),
	})
	require.ErrorContains(t, err, "select a main package")
	configured, err := client.ConfigureWorkspaceAdoption(user, &genhighbay.AdoptionChoice{
		Commit: base, Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
	})
	require.NoError(t, err)
	assert.Equal(t, "run_baseline", configured.Next)

	entered, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce()
	var first atomic.Bool
	daemon.setBeforeCall(func(ctx context.Context, verb string) {
		if verb != "create" || !first.CompareAndSwap(false, true) {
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
	require.ErrorContains(t, err, "finish repository setup")
	_, err = cp.RefreshStory(guide)
	require.ErrorContains(t, err, "finish repository setup")
	running, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, "wait_for_baseline", running.Adoption.Next)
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
	releaseOnce()
	cp.checkOps.Wait()

	changed, err := client.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: advanced.Version})
	require.NoError(t, err)
	assert.NotEqual(t, advanced.Version, changed.Version)
	assert.Equal(t, beforeWait, inspections.Load(), "a changed baseline wakes the browser without parsing")
	after, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, "passed", after.Adoption.Baseline.State)
	assert.Equal(t, base, after.Adoption.Baseline.Commit)
	assert.NotEqual(t, base, *after.Adoption.Repository.Commit)
	assert.Equal(t, "choose_service", after.Adoption.Next)
	require.ErrorContains(t, cp.SendBriefToArchitect(user, input), "finish repository setup")
	_, err = cp.ConfigureWorkspaceAdoption(user, &genhighbay.AdoptionChoice{
		Commit: base, Service: genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}),
	})
	require.ErrorContains(t, err, "workspace commit changed")
	current := *after.Adoption.Repository.Commit
	reconfirmed, err := cp.ConfigureWorkspaceAdoption(user, &genhighbay.AdoptionChoice{
		Commit: current, Service: genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}),
	})
	require.NoError(t, err)
	assert.Equal(t, "run_baseline", reconfirmed.Next, "the previous commit's pass does not count after reconfirming the service")
	architect, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, "run_baseline", architect.Adoption.Next)
	assert.Equal(t, "example.txt", architect.Attachments[0].Name)
	saved, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Nil(t, saved.ArchitectReadAt)
	calls := daemon.createdContainers()
	require.Len(t, calls, 2)
	for _, call := range calls {
		assert.True(t, slices.Contains(call.Env, "GOWORK=off"), call.Env)
	}
	assert.Equal(t, "none", calls[1].Network)
	assert.Contains(t, calls[1].Args, "./...")

	require.NoError(t, cp.Close())
	reopened := newControlPlane(t, opts)
	resumed, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, reconfirmed, resumed.Adoption)
	recovered, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, saved, recovered)

	draftInput := filepath.Join(node, "go.sum")
	require.NoError(t, os.WriteFile(draftInput, nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(node, "notes.md"), nil, 0o600))
	latest, err := reopened.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: current})
	require.NoError(t, err)
	assert.NotEqual(t, started.OpID, latest.OpID)
	reopened.checkOps.Wait()
	blocked, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, "passed", blocked.Adoption.Baseline.State)
	assert.Equal(t, "resolve_findings", blocked.Adoption.Next)
	assert.Condition(t, func() bool {
		return slices.ContainsFunc(blocked.Adoption.Repository.Findings, func(f *genhighbay.RepositoryFinding) bool {
			return f.Severity == "blocker" && strings.Contains(f.Detail, "go.sum")
		})
	})
	require.ErrorContains(t, reopened.SendBriefToArchitect(user, input), "finish repository setup")
	require.NoError(t, os.Remove(draftInput))
	require.NoError(t, reopened.SendBriefToArchitect(user, input))
	fixture := team.Service.(*teamServiceFixture)
	fixture.mu.Lock()
	wakes := slicesCount(fixture.calls, "wake:"+brief.ChangeID)
	fixture.mu.Unlock()
	assert.Equal(t, 1, wakes)
}

// TestIntentAndDamagedCardsLeaveRepositorySetupAvailable checks that an old
// request and an unreadable sibling neither complete nor hide first-use setup.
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
	assert.Equal(t, "choose_service", view.Adoption.Next)
	assert.Contains(t, view.Designing, &genhighbay.WorkspaceChange{
		ChangeID: intent.ChangeID, Summary: intent.Summary, State: "proposal",
	})
	_, err = cp.UpdateDraft(guide)
	require.ErrorContains(t, err, "finish repository setup")
}

// TestInitOnCommittedDocumentation preserves the branch, Git metadata, and
// documentation when either publication phase is interrupted.
func TestInitOnCommittedDocumentation(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"after_wal", "after_existing_fast_forward"} {
		t.Run(point, func(t *testing.T) {
			opts := inPlaceInitOptions(t)
			opts.ObserveWorkspace = ObserveLocalWorkspace
			opts.InitRunner = func(ctx context.Context, dir, logPath string, args ...string) error {
				if args[0] != "git" {
					return fakeInitRunner(ctx, dir, logPath, args...)
				}
				out, err := inPlaceTestGit(ctx, dir, args[1:]...).CombinedOutput()
				if err != nil {
					return err
				}
				return os.WriteFile(logPath, out, 0o600)
			}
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
			assert.Equal(t, "resolve_findings", view.Adoption.Next)
			assert.Condition(t, func() bool {
				return slices.ContainsFunc(view.Adoption.Repository.Findings, func(f *genhighbay.RepositoryFinding) bool {
					return f.Severity == "blocker" && strings.Contains(f.Detail, "before initializing")
				})
			})
			_, err = initInPlaceForTest(cp)
			require.ErrorContains(t, err, "commit the working tree changes")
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

// adoptionTestGit runs fixture Git with the test's fixed identity and signing.
func adoptionTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := inPlaceTestGit(t.Context(), dir, args...).CombinedOutput()
	require.NoError(t, err, "%s", out)
	return strings.TrimSpace(string(out))
}
