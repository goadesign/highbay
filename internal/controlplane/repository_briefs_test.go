package controlplane

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
)

// repositoryBriefTeam lets a test act while the Architect notification is in flight.
type repositoryBriefTeam struct {
	*teamServiceFixture
	started chan ArchitectNotice
	release <-chan struct{}
}

// WakeArchitect exposes the in-flight change to the test before returning a delivery result.
func (f *repositoryBriefTeam) WakeArchitect(ctx context.Context, notice ArchitectNotice) error {
	select {
	case f.started <- notice:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-f.release:
		return f.teamServiceFixture.WakeArchitect(ctx, notice)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// failingFirstNotice fails the first Architect notification it is asked to
// send, as an interrupted team call would, and passes later ones through.
type failingFirstNotice struct {
	*teamServiceFixture
	failed atomic.Pointer[string]
}

// WakeArchitect records which change's notification failed.
func (f *failingFirstNotice) WakeArchitect(ctx context.Context, notice ArchitectNotice) error {
	if f.failed.CompareAndSwap(nil, &notice.Task.ChangeID) {
		return errors.New("the team call was interrupted")
	}
	return f.teamServiceFixture.WakeArchitect(ctx, notice)
}

// choiceSaveHook runs during as a request's model choices are saved: after
// admission accepted the request and before the request itself is written.
type choiceSaveHook struct {
	*teamServiceFixture
	during func()
}

// PrepareAgentModels wraps the fixture's save with during.
func (f *choiceSaveHook) PrepareAgentModels(
	ctx context.Context, models map[string]*genhighbay.RoleAgentModel,
) (func() error, error) {
	save, err := f.teamServiceFixture.PrepareAgentModels(ctx, models)
	if err != nil {
		return nil, err
	}
	return func() error {
		f.during()
		return save()
	}, nil
}

// TestRepositoryBriefSavesWithoutCheckRunner keeps the owner's words and files
// readable until a baseline passes, even when the owner replaces the checkout.
// A Start authorizes only the folder it was saved on: after the folder is
// replaced at the same path and commit, the request waits for the owner's
// Start there, which saves the new folder and delivers the request.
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
		Progress:      "start",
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
		ImportScan:     noServiceBoundaries,
		Baseline: &genhighbay.BaselineCheck{
			OpID: newOperationID(), Commit: commit, ModulePath: target.Module, State: "passed",
		},
	}))
	cp.notifyQueuedBriefs(t.Context(), commit)
	waiting, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: saved.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, waiting.Delivery)
	assert.EqualValues(t, "queued", waiting.Delivery.State, "the Start on the earlier folder authorizes nothing here")
	assert.Equal(t, "start", offeredActions(waiting.Actions))
	assert.Equal(t, "Add a readiness endpoint.", waiting.Brief)

	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start", ChangeID: saved.ChangeID, Commit: commit,
		Service:  genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	ready, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: saved.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, ready.Delivery)
	assert.EqualValues(t, "sent", ready.Delivery.State)
	stored, found, err := cp.cards.loadBrief(saved.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, stored.Delivery.DesignTarget)
	assert.True(t, cp.startedOn(stored.Delivery, target), "the Start saved the replacement folder")
}

// TestRepositoryBriefAdmitsItsBaselineFromOneInspection checks who may start a
// saved request's baseline and how often each start reads the checkout. The
// step that finds the request admits the baseline from its own inspection, a
// restart reads HEAD before inspecting, nothing starts without a request, a
// checkout that moves after that inspection is refused, a repeated submission
// answers without reading the checkout, and a restart reads only HEAD when
// every saved request waits on another commit.
func TestRepositoryBriefAdmitsItsBaselineFromOneInspection(t *testing.T) {
	const passing = `{"Action":"pass","Package":"example.com/service"}` + "\n"
	newRepo := func(t *testing.T) (string, genhighbay.RepositoryCommit) {
		repo := realTempDir(t)
		writeWorkspaceFiles(t, repo, map[string]string{
			"go.mod":  "module example.com/service\n\ngo 1.27\n",
			"main.go": "package main\nfunc main() {}\n",
		})
		adoptionTestGit(t, repo, "init", "--initial-branch=main")
		adoptionTestGit(t, repo, "add", "go.mod", "main.go")
		adoptionTestGit(t, repo, "commit", "-m", "Existing Go service")
		return repo, genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	}
	request := func(commit genhighbay.RepositoryCommit) *genhighbay.StartRepositoryBriefPayload {
		return &genhighbay.StartRepositoryBriefPayload{
			Progress:      "start",
			SubmissionKey: "5d0a7c1e-3f4b-4a8e-9c2d-6b1e0f7a8c93", Commit: commit,
			Brief: "Add a readiness endpoint.", Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
			Service:     genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
			Attachments: []*genhighbay.TeamMessageAttachment{},
		}
	}
	// counted inspects the checkout like the server and counts each reading.
	// after runs once that reading is taken, before the server uses it, with
	// the context the reading was made in.
	counted := func(
		inspections *atomic.Int32, after func(context.Context, int32),
	) func(context.Context, string) (WorkspaceObservation, error) {
		return func(ctx context.Context, dir string) (WorkspaceObservation, error) {
			view, err := ObserveLocalWorkspace(ctx, dir)
			if n := inspections.Add(1); after != nil {
				after(ctx, n)
			}
			return view, err
		}
	}
	// serverStep reports a reading the server made for its own step, outside
	// any request the person sent: the step after a finished check.
	serverStep := func(ctx context.Context) bool {
		_, person := PrincipalFromContext(ctx)
		return !person
	}
	team := testTeamBinding()
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	delivery := func(t *testing.T, cp *ControlPlane, changeID string) *genhighbay.BriefDelivery {
		t.Helper()
		got, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: changeID})
		require.NoError(t, err)
		require.NotNil(t, got.Delivery)
		return got.Delivery
	}
	baseline := func(t *testing.T, cp *ControlPlane) *genhighbay.BaselineCheck {
		t.Helper()
		saved, err := cp.cards.loadAdoption()
		require.NoError(t, err)
		return saved.Baseline
	}
	// holdGoTests returns a controlled Go that keeps every go test running
	// until release. Register release with t.Cleanup after the control plane,
	// so it runs before Close waits.
	holdGoTests := func(t *testing.T) (goTests *fakeCheckGo, release func()) {
		held := make(chan struct{})
		goTests = newFakeCheckGo(t)
		goTests.setOnRun(func(command *checkGoCommand) (string, string, int) {
			if command.Args[0] != "test" {
				return "", "", 0
			}
			<-held
			return passing, "", 0
		})
		return goTests, sync.OnceFunc(func() { close(held) })
	}
	// goaRepo commits a Goa design whose dependency check passes on the fake Go.
	goaRepo := func(t *testing.T) (string, genhighbay.RepositoryCommit) {
		repo := realTempDir(t)
		writeWorkspaceFiles(t, repo, testmodule.Module(t, "example.com/shop", "", map[string]string{
			"design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = API("shop", func() {})
var _ = Service("shop", func() {})
`,
			"gen/highbay_imports.json": shopInventoryFixture,
			"services/shop/shop.go":    "package shop\n",
		}))
		require.NoError(t, initCommittedFixtureGit(repo))
		return repo, genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	}
	goaRequest := func(commit genhighbay.RepositoryCommit) *genhighbay.StartRepositoryBriefPayload {
		return &genhighbay.StartRepositoryBriefPayload{
			Progress:      "start",
			SubmissionKey: "0f3e6c52-7a1d-4c8b-b5e2-9d4a1f6c3e87", Commit: commit,
			Brief: "Add an order lookup.", Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
			Attachments: []*genhighbay.TeamMessageAttachment{},
		}
	}
	// within bounds a wait for a step the server runs in the background.
	within := func(t *testing.T, done <-chan struct{}, step string) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(time.Minute):
			require.FailNow(t, "timed out waiting for "+step)
		}
	}

	t.Run("a new request answers with its baseline already running", func(t *testing.T) {
		goTests, release := holdGoTests(t)
		repo, commit := newRepo(t)
		var inspections atomic.Int32
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: counted(&inspections, nil),
			CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
		})
		t.Cleanup(release)
		before := inspections.Load()
		saved, err := cp.StartRepositoryBrief(user, request(commit))
		require.NoError(t, err)
		assert.EqualValues(t, 1, inspections.Load()-before,
			"the submit admits its baseline and answers from the same reading")
		assert.Equal(t, "none", offeredActions(saved.Actions), "the response offers no step while its baseline runs")
		reading, err := cp.readWorkspaceAdoption(user)
		adoption := reading.adoption
		require.NoError(t, err)
		assert.EqualValues(t, "wait_for_baseline", adoption.NextAction)
		release()
		cp.work.wait(checkWork)
		served := inspections.Load() - before
		require.NotNil(t, baseline(t, cp))
		assert.Equal(t, "passed", baseline(t, cp).State)
		assert.EqualValues(t, "sent", delivery(t, cp, saved.ChangeID).State)
		assert.EqualValues(t, 3, served,
			"the submit, the read above and the step after the pass each read the checkout once")
	})

	t.Run("a failed notice for one queued request still sends the other", func(t *testing.T) {
		goTests, release := holdGoTests(t)
		repo, commit := newRepo(t)
		notices := &failingFirstNotice{teamServiceFixture: testTeamBinding().Service.(*teamServiceFixture)}
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: &TeamBinding{Owner: team.Owner, Service: notices},
			ObserveWorkspace: ObserveLocalWorkspace, CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
		})
		t.Cleanup(release)
		first, err := cp.StartRepositoryBrief(user, request(commit))
		require.NoError(t, err)
		other := request(commit)
		other.SubmissionKey = "c4a1f2d9-8b6e-4f37-a05c-2e9d7b13f640"
		other.Brief = "Add a maintenance page."
		other.Service = genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{})
		second, err := cp.StartRepositoryBrief(user, other)
		require.NoError(t, err)
		release()
		cp.work.wait(checkWork)
		failed := notices.failed.Load()
		require.NotNil(t, failed, "the step after the pass notifies the Architect")
		require.Contains(t, []string{first.ChangeID, second.ChangeID}, *failed)
		for _, id := range []string{first.ChangeID, second.ChangeID} {
			want := "sent"
			if id == *failed {
				want = "retry"
			}
			assert.EqualValues(t, want, delivery(t, cp, id).State,
				"a failed notice waits for Retry and the other request is still sent")
		}
	})

	t.Run("a browser that leaves while its request is saved still gets the baseline", func(t *testing.T) {
		goTests := startFakeGoTests(t, passing, 0)
		repo, commit := newRepo(t)
		browser, leave := context.WithCancel(user)
		defer leave()
		choices := &choiceSaveHook{teamServiceFixture: testTeamBinding().Service.(*teamServiceFixture), during: leave}
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: &TeamBinding{Owner: team.Owner, Service: choices},
			ObserveWorkspace: ObserveLocalWorkspace, CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
		})
		submission := request(commit)
		submission.ArchitectChoice = &genhighbay.RoleAgentModel{Client: "codex", Program: "/bin/codex"}
		submission.Service = genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "missing"})
		_, err := cp.StartRepositoryBrief(browser, submission)
		require.ErrorContains(t, err, "select a main package")
		require.NoError(t, browser.Err(), "a refused request never reaches its save")
		cp.work.wait(checkWork)
		assert.Nil(t, baseline(t, cp), "a refused request starts no check")

		submission.Service = request(commit).Service
		saved, err := cp.StartRepositoryBrief(browser, submission)
		require.NoError(t, err)
		require.Error(t, browser.Err(), "the browser left while its request was saved")
		cp.work.wait(checkWork)
		require.NotNil(t, baseline(t, cp), "the saved request's baseline starts without its browser")
		assert.Equal(t, "passed", baseline(t, cp).State)
		assert.EqualValues(t, "sent", delivery(t, cp, saved.ChangeID).State)
	})

	t.Run("a checkout that moves while the request is saved starts no check", func(t *testing.T) {
		goTests := startFakeGoTests(t, passing, 0)
		repo, commit := newRepo(t)
		browser, leave := context.WithCancel(user)
		defer leave()
		choices := &choiceSaveHook{teamServiceFixture: testTeamBinding().Service.(*teamServiceFixture), during: func() {
			adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Move on")
			leave()
		}}
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: &TeamBinding{Owner: team.Owner, Service: choices},
			ObserveWorkspace: ObserveLocalWorkspace, CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
		})
		submission := request(commit)
		submission.ArchitectChoice = &genhighbay.RoleAgentModel{Client: "codex", Program: "/bin/codex"}
		saved, err := cp.StartRepositoryBrief(browser, submission)
		require.NoError(t, err)
		cp.work.wait(checkWork)
		assert.Nil(t, baseline(t, cp), "no baseline starts on a checkout that moved after admission")
		assert.Equal(t, &genhighbay.BriefDelivery{
			Commit: commit, State: "queued", Service: submission.Service, Strategy: submission.Strategy,
		}, delivery(t, cp, saved.ChangeID), "the request waits on the commit it was saved for")
	})

	t.Run("a dependency check's follow-up delivers a request saved while it held the slot", func(t *testing.T) {
		goTests := startFakeGoTests(t, passing, 0)
		repo, commit := goaRepo(t)
		var inspections atomic.Int32
		following, resume := make(chan struct{}), make(chan struct{})
		// Only the step after the dependency pass is held: it is the first
		// reading the server makes for its own step once the request is saved.
		var armed, held atomic.Bool
		holdFollowUp := func(ctx context.Context, _ int32) {
			if !armed.Load() || !serverStep(ctx) || !held.CompareAndSwap(false, true) {
				return
			}
			close(following)
			select {
			case <-resume:
			case <-time.After(time.Minute):
			}
		}
		notices := testTeamBinding().Service.(*teamServiceFixture)
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: &TeamBinding{Owner: team.Owner, Service: notices},
			ObserveWorkspace: counted(&inspections, holdFollowUp), CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
		})
		resumeFollowUp := sync.OnceFunc(func() { close(resume) })
		t.Cleanup(resumeFollowUp)
		// The baseline for this commit has passed and its dependency result is
		// gone, as when the module floor changes after Test this commit: the
		// next request checks dependencies, and that check's follow-up step
		// sends the requests without starting another baseline.
		_, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
		require.NoError(t, err)
		cp.work.wait(checkWork)
		cp.mu.Lock()
		saved, err := cp.cards.loadAdoption()
		if err == nil {
			saved.Dependencies = nil
			err = cp.cards.saveAdoption(saved)
		}
		cp.mu.Unlock()
		require.NoError(t, err)
		reading, err := cp.readWorkspaceAdoption(user)
		ready := reading.adoption
		require.NoError(t, err)
		require.EqualValues(t, "check_design_dependencies", ready.NextAction)

		armed.Store(true)
		first, err := cp.StartRepositoryBrief(user, goaRequest(commit))
		require.NoError(t, err)
		within(t, following, "the step after the dependency check")
		late := goaRequest(commit)
		late.SubmissionKey = "7b2e9d40-1c6a-4f85-b3e7-0a9d5c2f8e16"
		late.Brief = "Add an order history."
		second, err := cp.StartRepositoryBrief(user, late)
		require.NoError(t, err)
		// The second request's own step runs while the slot is still held.
		require.Eventually(t, func() bool {
			cp.work.mu.Lock()
			defer cp.work.mu.Unlock()
			return cp.work.batches[checkWork].running == 1
		}, time.Minute, 10*time.Millisecond, "only the held follow-up is left running")
		resumeFollowUp()
		cp.work.wait(checkWork)
		for _, id := range []string{first.ChangeID, second.ChangeID} {
			assert.EqualValues(t, "sent", delivery(t, cp, id).State, "every request saved before the release is delivered")
			notices.mu.Lock()
			assert.Equal(t, 1, slicesCount(notices.calls, "wake:"+id))
			notices.mu.Unlock()
		}
	})

	t.Run("a submission that finds a concurrent save answers with current readiness", func(t *testing.T) {
		repo, commit := newRepo(t)
		var cp *ControlPlane
		var raced atomic.Bool
		var concurrent *genhighbay.SubmittedBrief
		// After this submission reads the checkout and before it takes the
		// card lock, a concurrent one saves the same request and HEAD moves.
		race := func(context.Context, int32) {
			if !raced.CompareAndSwap(false, true) {
				return
			}
			var err error
			concurrent, err = cp.StartRepositoryBrief(user, request(commit))
			require.NoError(t, err)
			adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Move on")
		}
		var inspections atomic.Int32
		cp = newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: counted(&inspections, race),
		})
		saved, err := cp.StartRepositoryBrief(user, request(commit))
		require.NoError(t, err)
		require.NotNil(t, concurrent)
		assert.Equal(t, concurrent.ChangeID, saved.ChangeID)
		assert.Equal(t, "none", offeredActions(concurrent.Actions), "the concurrent save answers from its own reading")
		assert.Equal(t, "start+plan", offeredActions(saved.Actions), "the later answer offers the request on the moved checkout")
	})

	t.Run("a request saved before a restart starts its baseline after one inspection", func(t *testing.T) {
		repo, commit := newRepo(t)
		cards := t.TempDir()
		first := newControlPlane(t, Options{
			CardsDir: cards, WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		})
		saved, err := first.StartRepositoryBrief(user, request(commit))
		require.NoError(t, err)
		first.work.wait(checkWork)
		require.Nil(t, baseline(t, first), "a server without a check runner only saves the request")
		require.NoError(t, first.Close())

		goTests := startFakeGoTests(t, passing, 0)
		var inspections atomic.Int32
		cp := newControlPlane(t, Options{
			CardsDir: cards, WorkspaceDir: repo, Team: team, ObserveWorkspace: counted(&inspections, nil),
			CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
		})
		cp.work.wait(checkWork)
		served := inspections.Load()
		require.NotNil(t, baseline(t, cp))
		assert.Equal(t, "passed", baseline(t, cp).State)
		assert.EqualValues(t, "sent", delivery(t, cp, saved.ChangeID).State)
		assert.EqualValues(t, 2, served,
			"after a restart only the step that starts the baseline and the step after it passes read the checkout")
	})

	t.Run("nothing starts a baseline without a request for the commit", func(t *testing.T) {
		goTests := startFakeGoTests(t, passing, 0)
		repo, commit := newRepo(t)
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
			CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
		})
		cp.advanceRepositoryBriefs(user, commit, "")
		cp.work.wait(checkWork)
		assert.Nil(t, baseline(t, cp), "a check finishing after its request moved cannot start a baseline")
	})

	// The person's Test this commit and Check commit run the tests alone. A
	// saved result starts no dependency check on a Goa commit: Discover offers
	// that step, whether or not the commit holds a service inventory, and a
	// Start on an earlier commit authorizes nothing on this one. Findings the
	// inventory already shows open their review at once; reopening keeps it,
	// and only its Start checks dependencies, before the Architect hears.
	t.Run("tests the person runs start no dependency check", func(t *testing.T) {
		const failing = `{"Action":"start","Package":"example.com/shop"}
{"Action":"fail","Package":"example.com/shop","Test":"TestShop"}
{"Action":"fail","Package":"example.com/shop"}
`
		for _, tc := range []struct {
			name, output  string
			exit          int
			withoutImport bool
			findings      bool
			earlierStart  bool
			want          genhighbay.WorkspaceNextAction
		}{
			{name: "a pass", output: passing, want: "check_design_dependencies"},
			{name: "a pass without a service inventory", output: passing, withoutImport: true,
				want: "check_design_dependencies"},
			{name: "a pass whose inventory shows findings", output: passing, findings: true,
				want: "review_service_imports"},
			{name: "a failure", output: failing, exit: 1, want: "fix_tests"},
			{name: "a pass after a Start on an earlier commit", output: passing, earlierStart: true,
				want: "check_design_dependencies"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				repo, commit := goaRepo(t)
				goTests := startFakeGoTests(t, passing, 0)
				opts := Options{
					CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
					CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
				}
				cp := newControlPlane(t, opts)
				if tc.earlierStart {
					_, err := cp.StartRepositoryBrief(user, goaRequest(commit))
					require.NoError(t, err)
					cp.work.wait(checkWork)
					adoptionTestGit(t, repo, "commit", "--quiet", "--allow-empty", "-m", "Move on")
				}
				if tc.withoutImport {
					adoptionTestGit(t, repo, "rm", "--quiet", "gen/highbay_imports.json")
					adoptionTestGit(t, repo, "commit", "--quiet", "-m", "Remove the service inventory")
				}
				if tc.findings {
					writeWorkspaceFiles(t, repo, map[string]string{
						"services/shop/shop.go": "package shop\nimport _ \"example.com/shop/shared\"\n",
						"shared/state.go":       "package shared\nvar Enabled bool\n",
					})
					adoptionTestGit(t, repo, "add", "services/shop/shop.go", "shared/state.go")
					adoptionTestGit(t, repo, "commit", "--quiet", "-m", "Import shared state")
				}
				commit = genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
				goTests.setOnRun(func(command *checkGoCommand) (string, string, int) {
					if command.Args[0] != "test" {
						return "", "", 0
					}
					return tc.output, "", tc.exit
				})
				_, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
				require.NoError(t, err)
				cp.work.wait(checkWork)
				recorded, err := cp.cards.loadAdoption()
				require.NoError(t, err)
				assert.Nil(t, recorded.Dependencies, "the tests authorize no dependency check")
				reading, err := cp.readWorkspaceAdoption(user)
				require.NoError(t, err)
				assert.EqualValues(t, tc.want, reading.adoption.NextAction)
				if !tc.findings {
					return
				}
				require.NoError(t, cp.Close())
				cp = newControlPlane(t, opts)
				cp.work.wait(checkWork)
				view, err := cp.GetWorkspace(user)
				require.NoError(t, err)
				require.EqualValues(t, "review_service_imports", view.Adoption.NextAction)
				require.NotNil(t, view.Adoption.ServiceImports)
				reopened, err := cp.cards.loadAdoption()
				require.NoError(t, err)
				assert.Nil(t, reopened.Dependencies, "reopening the review claims no check")
				start := goaRequest(commit)
				start.Strategy = new(genhighbay.RepositoryStrategy("leave_as_is"))
				start.ImportCheckOpID = &view.Adoption.Baseline.OpID
				started, err := cp.StartRepositoryBrief(user, start)
				require.NoError(t, err)
				cp.work.wait(checkWork)
				checked, err := cp.cards.loadAdoption()
				require.NoError(t, err)
				require.NotNil(t, checked.Dependencies, "the review's Start checks dependencies")
				assert.Equal(t, "passed", checked.Dependencies.State)
				assert.Equal(t, commit, checked.Dependencies.Target.Commit)
				assert.Contains(t, team.Service.(*teamServiceFixture).calls, "wake:"+started.ChangeID)
			})
		}
	})

	t.Run("a checkout that moves after the step's inspection is refused", func(t *testing.T) {
		repo, commit := newRepo(t)
		cards := t.TempDir()
		first := newControlPlane(t, Options{
			CardsDir: cards, WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		})
		saved, err := first.StartRepositoryBrief(user, request(commit))
		require.NoError(t, err)
		first.work.wait(checkWork)
		require.NoError(t, first.Close())

		goTests := startFakeGoTests(t, passing, 0)
		var inspections atomic.Int32
		var moveErr error
		// The person commits right after the restart's step reads the checkout.
		moveAfterStep := func(_ context.Context, n int32) {
			if n != 1 {
				return
			}
			move := exec.Command("git", "-C", repo, "-c", "user.name=Highbay Test", "-c", "user.email=test@example.com",
				"commit", "--quiet", "--allow-empty", "-m", "Move on")
			moveErr = move.Run()
		}
		cp := newControlPlane(t, Options{
			CardsDir: cards, WorkspaceDir: repo, Team: team,
			ObserveWorkspace: counted(&inspections, moveAfterStep),
			CheckHelper:      goTests.checkHelper(t), CheckTimeout: time.Minute,
		})
		cp.work.wait(checkWork)
		require.NoError(t, moveErr)
		assert.Nil(t, baseline(t, cp), "a baseline never starts on a commit the checkout has left")
		assert.EqualValues(t, "queued", delivery(t, cp, saved.ChangeID).State)
	})

	t.Run("a passed dependency check stays the shown step until its baseline starts", func(t *testing.T) {
		goTests, release := holdGoTests(t)
		repo, commit := goaRepo(t)
		var inspections atomic.Int32
		following, resume := make(chan struct{}), make(chan struct{})
		// The step after the dependency pass is the server's first reading of
		// its own. Holding it is bounded, so a reading that reaches this point
		// unexpectedly fails the waits below instead of hanging the test.
		var held atomic.Bool
		holdFollowUp := func(ctx context.Context, _ int32) {
			if !serverStep(ctx) || !held.CompareAndSwap(false, true) {
				return
			}
			close(following)
			select {
			case <-resume:
			case <-time.After(time.Minute):
			}
		}
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: counted(&inspections, holdFollowUp),
			CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
		})
		resumeFollowUp := sync.OnceFunc(func() { close(resume) })
		t.Cleanup(release)
		t.Cleanup(resumeFollowUp)
		saved, err := cp.StartRepositoryBrief(user, goaRequest(commit))
		require.NoError(t, err)
		within(t, following, "the step after the dependency check")
		reading, err := cp.readWorkspaceAdoption(user)
		adoption := reading.adoption
		require.NoError(t, err)
		assert.EqualValues(t, "checking_design_dependencies", adoption.NextAction,
			"Discover offers no baseline while the passed check's follow-up reads the checkout")
		recorded, err := cp.cards.loadAdoption()
		require.NoError(t, err)
		require.NotNil(t, recorded.Dependencies)
		assert.Equal(t, "passed", recorded.Dependencies.State, "the passed result is saved before the follow-up reads")
		resumeFollowUp()
		release()
		cp.work.wait(checkWork)
		require.NotNil(t, baseline(t, cp))
		assert.Equal(t, "passed", baseline(t, cp).State)
		assert.EqualValues(t, "sent", delivery(t, cp, saved.ChangeID).State)
	})

	t.Run("a follow-up that cannot read the checkout keeps the dependency result and offers the baseline", func(t *testing.T) {
		goTests := startFakeGoTests(t, passing, 0)
		repo, commit := goaRepo(t)
		// The step after the dependency pass is the server's first reading of its own.
		var failed atomic.Bool
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team,
			ObserveWorkspace: func(ctx context.Context, dir string) (WorkspaceObservation, error) {
				if serverStep(ctx) && failed.CompareAndSwap(false, true) {
					return WorkspaceObservation{}, errors.New("the checkout could not be read")
				}
				return ObserveLocalWorkspace(ctx, dir)
			},
			CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
		})
		saved, err := cp.StartRepositoryBrief(user, goaRequest(commit))
		require.NoError(t, err)
		cp.work.wait(checkWork)
		reading, err := cp.readWorkspaceAdoption(user)
		adoption := reading.adoption
		require.NoError(t, err)
		require.NotNil(t, adoption.Repository.Commit)
		assert.EqualValues(t, "run_baseline", adoption.NextAction, "Test this commit is the stopped step")
		assert.Nil(t, baseline(t, cp))
		recorded, err := cp.cards.loadAdoption()
		require.NoError(t, err)
		require.NotNil(t, recorded.Dependencies)
		assert.Equal(t, "passed", recorded.Dependencies.State)
		// The request reached the Architect while its dependency check ran, and
		// the stopped follow-up leaves its checks authorized.
		assert.EqualValues(t, "sent", delivery(t, cp, saved.ChangeID).State)
		resume := func() string {
			t.Helper()
			stored, found, err := cp.cards.loadBrief(saved.ChangeID)
			require.NoError(t, err)
			require.True(t, found)
			return stored.Delivery.Resume
		}
		assert.Equal(t, "checking", resume())

		_, err = cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
		require.NoError(t, err)
		cp.work.wait(checkWork)
		require.NotNil(t, baseline(t, cp))
		assert.Equal(t, "passed", baseline(t, cp).State)
		assert.EqualValues(t, "sent", delivery(t, cp, saved.ChangeID).State)
		assert.Empty(t, resume(), "the owner's test settles the request's checks, owing no follow-up")
	})

	t.Run("a passed dependency check whose save is not flushed admits its baseline", func(t *testing.T) {
		goTests := startFakeGoTests(t, passing, 0)
		repo, commit := goaRepo(t)
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
			CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
		})
		// From the pass on, every save is published but not flushed, so the
		// baseline it admits runs no tests.
		restore := failAdoptionFlushes(t, cp, func(saved savedAdoption) bool {
			return saved.Dependencies != nil && saved.Dependencies.State == "passed"
		})
		_, err := cp.StartRepositoryBrief(user, goaRequest(commit))
		require.NoError(t, err)
		cp.work.wait(checkWork)
		restore()
		recorded, err := cp.cards.loadAdoption()
		require.NoError(t, err)
		require.NotNil(t, recorded.Dependencies)
		assert.Equal(t, "passed", recorded.Dependencies.State)
		require.NotNil(t, recorded.Baseline, "the pass admitted its baseline")
		reading, err := cp.readWorkspaceAdoption(user)
		adoption := reading.adoption
		require.NoError(t, err)
		assert.EqualValues(t, "run_baseline", adoption.NextAction)
		assert.Equal(t, "interrupted", adoption.Baseline.State)

		_, err = cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
		require.NoError(t, err)
		cp.work.wait(checkWork)
		assert.Equal(t, "passed", baseline(t, cp).State)
	})

	t.Run("passes whose saves fail until storage recovers settle their request once", func(t *testing.T) {
		goTests := startFakeGoTests(t, passing, 0)
		repo, commit := goaRepo(t)
		notices := testTeamBinding().Service.(*teamServiceFixture)
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: &TeamBinding{Owner: team.Owner, Service: notices},
			ObserveWorkspace: ObserveLocalWorkspace, CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
			checkRecoveryRetry: 10 * time.Millisecond,
		})
		// Once each check saves that it started, a folder where the save
		// stages its file refuses the next save: the check's result.
		staging := filepath.Join(cp.cards.dir, adoptionStaging)
		var dependenciesArmed, baselineArmed atomic.Bool
		cp.mu.Lock()
		cp.cards.syncAdoptionDir = func(dir string) error {
			saved, err := cp.cards.loadAdoption()
			if err != nil {
				return err
			}
			checking := saved.Dependencies != nil && saved.Dependencies.State == "checking" &&
				dependenciesArmed.CompareAndSwap(false, true)
			running := saved.Baseline != nil && saved.Baseline.State == "running" &&
				baselineArmed.CompareAndSwap(false, true)
			if checking || running {
				if err := os.Mkdir(staging, 0o700); err != nil {
					return err
				}
			}
			return syncDir(dir)
		}
		cp.mu.Unlock()
		saved, err := cp.StartRepositoryBrief(user, goaRequest(commit))
		require.NoError(t, err)
		wakes := func() int {
			notices.mu.Lock()
			defer notices.mu.Unlock()
			return slicesCount(notices.calls, "wake:"+saved.ChangeID)
		}
		resume := func() string {
			t.Helper()
			stored, found, err := cp.cards.loadBrief(saved.ChangeID)
			require.NoError(t, err)
			require.True(t, found)
			return stored.Delivery.Resume
		}
		// awaitUnsaved waits for a check other than settled to report its
		// unsaved result, and returns that check's operation.
		awaitUnsaved := func(t *testing.T, settled string) string {
			t.Helper()
			var op string
			require.Eventually(t, func() bool {
				reading, err := cp.readWorkspaceAdoption(user)
				adoption := reading.adoption
				if err != nil || adoption.RunningCheck == nil || adoption.RunningCheck.OpID == settled {
					return false
				}
				_, unsaved := adoption.RunningCheck.Progress.AsUnsaved()
				op = adoption.RunningCheck.OpID
				return unsaved
			}, time.Minute, 10*time.Millisecond, "the check's result waits for storage")
			return op
		}

		dependencies := awaitUnsaved(t, "")
		assert.Nil(t, baseline(t, cp), "an unsaved dependency pass starts no baseline")
		assert.Equal(t, "checking", resume())
		require.NoError(t, os.Remove(staging))

		tests := awaitUnsaved(t, dependencies)
		require.NotNil(t, baseline(t, cp), "the saved dependency pass started the baseline")
		assert.Equal(t, tests, baseline(t, cp).OpID)
		assert.Equal(t, "checking", resume(), "an unsaved baseline pass settles nothing")
		require.NoError(t, os.Remove(staging))

		cp.work.wait(checkWork)
		recorded, err := cp.cards.loadAdoption()
		require.NoError(t, err)
		require.NotNil(t, recorded.Dependencies)
		assert.Equal(t, dependencies, recorded.Dependencies.OpID)
		assert.Equal(t, "passed", recorded.Dependencies.State)
		assert.Equal(t, tests, baseline(t, cp).OpID, "the dependency pass started one baseline")
		assert.Equal(t, "passed", baseline(t, cp).State)
		assert.EqualValues(t, "sent", delivery(t, cp, saved.ChangeID).State)
		assert.Empty(t, resume(), "the saved pass settles the request's checks")
		assert.Equal(t, 1, wakes(), "the Architect hears of the request once")
	})

	t.Run("a repeated submission is accepted while the checkout cannot be read", func(t *testing.T) {
		repo, commit := newRepo(t)
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		})
		first, err := cp.StartRepositoryBrief(user, request(commit))
		require.NoError(t, err)
		cp.work.wait(checkWork)
		require.NoError(t, os.Rename(repo, repo+"-moved"))
		replay, err := cp.StartRepositoryBrief(user, request(commit))
		require.NoError(t, err, "the saved request answers even though the checkout is gone")
		assert.Equal(t, first, replay)
		changed := request(commit)
		changed.Brief = "Add a liveness endpoint."
		_, err = cp.StartRepositoryBrief(user, changed)
		assertRefusalSays(t, err, "conflict", "this submission key already saved different input")
	})

	t.Run("a repeated submission answers with the readiness at the time of the replay", func(t *testing.T) {
		repo, commit := newRepo(t)
		var inspections atomic.Int32
		cp := newControlPlane(t, Options{
			CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: counted(&inspections, nil),
		})
		first, err := cp.StartRepositoryBrief(user, request(commit))
		require.NoError(t, err)
		cp.work.wait(checkWork)
		require.Equal(t, "none", offeredActions(first.Actions), "a server without a check runner only saves the request")
		adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Move on")
		before := inspections.Load()
		replay, err := cp.StartRepositoryBrief(user, request(commit))
		require.NoError(t, err)
		assert.Equal(t, first.ChangeID, replay.ChangeID)
		assert.Equal(t, "start+plan", offeredActions(replay.Actions), "the replay offers to start or plan the request on the new commit")
		assert.EqualValues(t, 1, inspections.Load()-before, "the replay reads the checkout once, for its reply")
	})

	t.Run("a restart reads only HEAD when requests wait on other commits", func(t *testing.T) {
		repo, commit := newRepo(t)
		cards := t.TempDir()
		first := newControlPlane(t, Options{
			CardsDir: cards, WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		})
		_, err := first.StartRepositoryBrief(user, request(commit))
		require.NoError(t, err)
		first.work.wait(checkWork)
		require.NoError(t, first.Close())
		adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Move on")

		var inspections atomic.Int32
		cp := newControlPlane(t, Options{
			CardsDir: cards, WorkspaceDir: repo, Team: team, ObserveWorkspace: counted(&inspections, nil),
		})
		cp.work.wait(checkWork)
		assert.Zero(t, inspections.Load(), "a request on another commit waits without an inspection")
	})
}

// TestRepositoryBriefReportsDesignManifestBlocker checks that a saved request
// or migration can show the manifest fix after the dependency check settles.
func TestRepositoryBriefReportsDesignManifestBlocker(t *testing.T) {
	const goMod = "module example.com/orders\n\ngo 1.27\n\nrequire goa.design/goa/v3 v3.37.1\n"
	const unreadableGoMod = goMod + "fixture_only_unknown_directive\n"
	const parseDetail = "Highbay couldn’t read line 6. Commit a fix, then check again."

	for _, tc := range []struct {
		name      string
		manifests map[string]string
		strategy  genhighbay.RepositoryStrategy
		detail    string
		file      string
	}{
		{
			name:      "Missing checksum file",
			manifests: map[string]string{"go.mod": goMod},
			strategy:  "adopt_with_request",
			detail:    "Commit go.mod and go.sum",
		},
		{
			name:      "Request with unreadable manifest",
			manifests: map[string]string{"go.mod": unreadableGoMod, "go.sum": ""},
			strategy:  "adopt_with_request",
			detail:    parseDetail,
			file:      "app/go.mod",
		},
		{
			name:      "Migration with unreadable manifest",
			manifests: map[string]string{"go.mod": unreadableGoMod, "go.sum": ""},
			strategy:  "migrate_first",
			detail:    parseDetail,
			file:      "app/go.mod",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := realTempDir(t)
			workspace := filepath.Join(repo, "app")
			writeWorkspaceFiles(t, workspace, tc.manifests)
			writeWorkspaceFiles(t, workspace, map[string]string{
				"design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var _ = API("orders", func() {})
var _ = Service("orders", func() {})
`,
			})
			require.NoError(t, initCommittedFixtureGit(repo))
			commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
			if tc.file != "" {
				writeWorkspaceFiles(t, workspace, map[string]string{"go.mod": goMod})
			}
			team := testTeamBinding()
			user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
			var invocations atomic.Int32
			helper := testCheckHelper(t)
			opts := Options{
				CardsDir: t.TempDir(), WorkspaceDir: workspace, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
				CheckHelper: func() *exec.Cmd {
					invocations.Add(1)
					return helper()
				},
				CheckTimeout: time.Minute,
			}
			cp := newControlPlane(t, opts)
			saved, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
				Progress:      "start",
				SubmissionKey: "91fd7b28-c86b-4b8e-9fff-5b8746fa8792", Commit: commit,
				Brief: "Add a receipt for each order.", Strategy: &tc.strategy,
				Attachments: []*genhighbay.TeamMessageAttachment{},
			})
			require.NoError(t, err)
			cp.work.wait(checkWork)
			require.NoError(t, cp.Close())
			reopened := newControlPlane(t, opts)

			overview, err := reopened.GetWorkspace(user)
			require.NoError(t, err)
			require.NoError(t, genhighbay.ValidateWorkspaceOverviewValue(overview))
			require.NotNil(t, overview.Adoption)
			assert.EqualValues(t, "resolve_findings", overview.Adoption.NextAction)
			assert.Nil(t, overview.Adoption.DependencyCheck)
			findings := overview.Adoption.Repository.Findings
			index := slices.IndexFunc(findings, func(finding *genhighbay.RepositoryFinding) bool {
				return finding.Code == "dependency_resolution"
			})
			require.NotEqual(t, -1, index)
			finding := findings[index]
			assert.Contains(t, finding.Detail, tc.detail)
			assert.NotContains(t, finding.Detail, "fixture_only_unknown_directive")
			assert.NotContains(t, finding.Detail, workspace)
			if tc.strategy == "migrate_first" {
				require.NotNil(t, overview.Migration)
				assert.EqualValues(t, "waiting_for_baseline", overview.Migration.State)
				require.NotNil(t, overview.Migration.FeatureChangeID)
				assert.Equal(t, saved.ChangeID, *overview.Migration.FeatureChangeID)
			}
			brief, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{
				ChangeID: saved.ChangeID,
			})
			require.NoError(t, err)
			assert.Equal(t, saved.Brief, brief.Brief)
			assert.Equal(t, saved.ChangeID, brief.ChangeID)
			if tc.file == "" {
				return
			}
			retry := &genhighbay.StartSavedRepositoryBriefPayload{Progress: "start", ChangeID: saved.ChangeID, Commit: commit}
			if tc.strategy != "migrate_first" {
				retry.Strategy = &tc.strategy
			}
			_, err = reopened.StartSavedRepositoryBrief(user, retry)
			require.NoError(t, err)
			reopened.work.wait(checkWork)
			assert.EqualValues(t, 1, invocations.Load(), "starting again cannot change the committed manifest")

			files, ok := finding.Files.AsListed()
			require.True(t, ok)
			manifestPath := genhighbay.RepositoryFindingFilePath(tc.file)
			require.Len(t, files.Preview, 1)
			assert.Equal(t, manifestPath, files.Preview[0].Path)
			readManifest := &genhighbay.GetRepositoryFindingFilePayload{Selection: files.Selection, Path: manifestPath}
			file, err := reopened.GetRepositoryFindingFile(user, readManifest)
			require.NoError(t, err)
			version, ok := file.Version.AsCommitted()
			require.True(t, ok)
			assert.Equal(t, commit, version)
			text, ok := file.Content.AsText()
			require.True(t, ok)
			assert.Equal(t, unreadableGoMod, string(text))
			_, err = reopened.GetRepositoryFindingFile(user, &genhighbay.GetRepositoryFindingFilePayload{
				Selection: files.Selection, Path: "app/design/design.go",
			})
			assertRefused(t, err, "not_found")

			adoptionTestGit(t, repo, "add", "--", tc.file)
			adoptionTestGit(t, repo, "commit", "--quiet", "-m", "Fix the project manifest")
			corrected := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
			current, err := reopened.GetWorkspace(user)
			require.NoError(t, err)
			require.NotNil(t, current.Adoption)
			require.NotNil(t, current.Adoption.Repository.Commit)
			assert.Equal(t, corrected, *current.Adoption.Repository.Commit)
			assert.EqualValues(t, "run_baseline", current.Adoption.NextAction)
			_, err = reopened.GetRepositoryFindingFile(user, readManifest)
			assertRefused(t, err, "conflict")
		})
	}
}

// TestRepositoryBriefRecoversAfterCheckoutChange checks that a dependency
// check that finishes after the checkout moved saves its result for the
// commit it checked and delivers no request for another commit. Back on that
// commit, a request the Architect received needs nothing more, and one whose
// Architect was told to wait continues with one follow-up and no new check.
func TestRepositoryBriefRecoversAfterCheckoutChange(t *testing.T) {
	for _, tc := range []struct {
		name             string
		startOnNewCommit bool
		toldToWait       bool
	}{
		{name: "a request the Architect received needs nothing more on return"},
		{name: "save a request on the new commit while checking", startOnNewCommit: true},
		{name: "an owed follow-up continues on return", toldToWait: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			goTests := startFakeGoTests(t, `{"Action":"pass","Package":"example.com/shop/design"}`+"\n", 0)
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
				CheckHelper: goTests.checkHelper(t), CheckTimeout: time.Minute,
			})
			insp, original, err := cp.inspectAdoption(user)
			require.NoError(t, err)
			baseline := saveServiceImportCheck(t, cp, original, nil)

			// Leave the operation live until the person commits a change.
			pending := adoptionDependencies{
				Target: original, Policy: cp.moduleFloorPolicy, OpID: newOperationID(),
				StartedAt: dependencyCheckStart, State: "checking",
			}
			adoption, err := cp.cards.loadAdoption()
			require.NoError(t, err)
			adoption.Dependencies = &pending
			require.NoError(t, cp.cards.saveAdoption(adoption))
			cp.activeAdoptionBaseline = pending.OpID
			first := &genhighbay.StartRepositoryBriefPayload{
				Progress:      "start",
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
			if tc.toldToWait {
				guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "guide", Kind: CallerGuide})
				_, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: saved.ChangeID})
				require.NoError(t, err)
				recorded, err := cp.RecordBriefOutcomes(guide, healthOutcomes(saved.ChangeID))
				require.NoError(t, err)
				require.Equal(t, genhighbay.BriefNextActionKindWaitForChecks, recorded.NextAction.Action.Kind())
			}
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
			require.NoError(t, cp.finishAdoptionDependencyCheck(user, insp, pending))
			cp.work.wait(checkWork)

			if !tc.startOnNewCommit {
				adoptionTestGit(t, repo, "switch", "--detach", string(original.Commit))
				reopened, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: saved.ChangeID})
				require.NoError(t, err)
				if !tc.toldToWait {
					require.Equal(t, "none", offeredActions(reopened.Actions), "the Architect's next read reports the passed checks")
				} else {
					require.Equal(t, "continue", offeredActions(reopened.Actions))
					require.NoError(t, cp.ContinueRepositoryDesign(user, &genhighbay.ContinueRepositoryDesignPayload{
						ChangeID: saved.ChangeID, Commit: original.Commit,
					}))
				}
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
			if tc.startOnNewCommit {
				assert.NotEqual(t, pending.OpID, latest.Dependencies.OpID, "the new commit runs its own check")
			} else {
				assert.Equal(t, pending.OpID, latest.Dependencies.OpID, "the saved result serves the return")
			}
			require.NotNil(t, latest.Baseline)
			if tc.startOnNewCommit {
				assert.Equal(t, current, latest.Baseline.Commit)
				assert.NotEqual(t, baseline, latest.Baseline.OpID)
				// The original request heard about its own check before the
				// commit moved; the check refused afterwards sends nothing more.
				firstAgain, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: saved.ChangeID})
				require.NoError(t, err)
				assert.EqualValues(t, "sent", firstAgain.Delivery.State)
				assert.Equal(t, "start+plan", offeredActions(firstAgain.Actions), "the person starts or plans it again on the current commit")
				fixture := team.Service.(*teamServiceFixture)
				fixture.mu.Lock()
				assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+saved.ChangeID))
				fixture.mu.Unlock()
			} else {
				assert.Equal(t, baseline, latest.Baseline.OpID)
			}
			fixture := team.Service.(*teamServiceFixture)
			calls := fixture.recorded()
			assert.Equal(t, 1, slicesCount(calls, "wake:"+expectedID))
			followups := 0
			if tc.toldToWait {
				followups = 1
			}
			assert.Equal(t, followups, slicesCount(calls, "wake-brief-ready:"+expectedID))
		})
	}
}

// TestRepositoryBriefCompletesAfterBrowserDisconnect checks one HTTP acceptance,
// exact baseline reuse, and one Architect notification per request: the
// notice sent while the request's baseline runs is its only one through the
// pass, and a pass on a commit the branch left behind sends nothing more.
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
		started:            make(chan ArchitectNotice, 8), release: releaseWake,
	}
	team.Service = fixture
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: goCommands.checkHelper(t), CheckTimeout: time.Minute,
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
		currentPageTestClient{server.Client()}, goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{
		StartRepositoryBriefEndpoint:      transport.StartRepositoryBrief(),
		StartSavedRepositoryBriefEndpoint: transport.StartSavedRepositoryBrief(),
		ReadSubmittedBriefEndpoint:        transport.ReadSubmittedBrief(),
		SendBriefToArchitectEndpoint:      transport.SendBriefToArchitect(),
		GetWorkspaceEndpoint:              transport.GetWorkspace(),
	}
	start, err := client.GetWorkspace(user)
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
		Progress:      "start",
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
	assert.Equal(t, "none", offeredActions(first.Actions))
	select {
	case <-checkStarted:
	case <-time.After(15 * time.Second):
		t.Fatal("the baseline did not start after accepting the request")
	}
	var inFlight string
	select {
	case notice := <-fixture.started:
		inFlight = notice.Task.ChangeID
	case <-time.After(15 * time.Second):
		t.Fatal("the Architect was not told about the request while its baseline ran")
	}
	require.Equal(t, first.ChangeID, inFlight)
	second, err := client.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		Strategy:      new(genhighbay.RepositoryStrategy("adopt_with_request")),
		SubmissionKey: "ff4123ca-c7f7-4fb2-868d-1b1865d14e78", Commit: commit,
		Brief: "Add a maintenance page.", Attachments: []*genhighbay.TeamMessageAttachment{},
		Service: newService,
	})
	require.NoError(t, err)
	// The second request's own step reads the checkout, finds the baseline
	// running for it, and then tells the Architect, so its notice also comes
	// before the baseline is released.
	select {
	case told := <-fixture.started:
		require.Equal(t, second.ChangeID, told.Task.ChangeID)
	case <-time.After(15 * time.Second):
		t.Fatal("the second request did not reach the Architect while the shared baseline ran")
	}
	replay, err := client.StartRepositoryBrief(user, firstRequest)
	require.NoError(t, err)
	inFlightReply, inFlightDelivery := *first, *first.Delivery
	inFlightDelivery.State = "sending"
	inFlightReply.Delivery = &inFlightDelivery
	assert.Equal(t, &inFlightReply, replay, "a replay shows the notice in flight")
	unblockCheck()
	require.Eventually(t, func() bool {
		saved, err := cp.cards.loadAdoption()
		return err == nil && saved.Baseline != nil && saved.Baseline.State == "passed"
	}, 15*time.Second, 10*time.Millisecond, "the baseline passed while the notice was in flight")
	sending, err := client.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: inFlight})
	require.NoError(t, err)
	require.Equal(t, "sending", sending.Delivery.State)
	newer, err := client.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: second.ChangeID})
	require.NoError(t, err)
	require.Equal(t, "sending", newer.Delivery.State)
	work, err := cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{Kind: ArchitectBrief, ChangeID: inFlight}, work,
		"a cold launch reads the older of two requests in their initial delivery")
	claimed, err := cp.claimRepositoryBrief(t.Context(), inFlight, commit, false)
	require.NoError(t, err)
	require.Zero(t, claimed, "an observer of a queued request cannot post after another sender claims it")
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
		claimed, err := cp.claimRepositoryBrief(t.Context(), id, commit, true)
		require.NoError(t, err)
		require.Zero(t, claimed, "a caller cannot claim a request already sent")
		require.NoError(t, client.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{ChangeID: id}))
		scope, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: id})
		require.NoError(t, err)
		assert.Equal(t, &genhighbay.RepositoryScope{Commit: commit, Service: accepted.Delivery.Service, Strategy: firstRequest.Strategy}, scope.RepositoryScope)
	}
	workspace, err := client.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, "passed", workspace.Adoption.Baseline.State)
	assert.Len(t, goCommands.recorded(), 3, "one baseline checks the shared commit")
	fixture.mu.Lock()
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+first.ChangeID))
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+second.ChangeID))
	assert.Zero(t, slicesCount(fixture.calls, "wake:"+unsent.ChangeID))
	fixture.mu.Unlock()

	// A passing baseline alone cannot accept a proposal begun in an attached session.
	attached, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Show active incidents."}))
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
	assert.Equal(t, "start+plan", offeredActions(pending.Actions))
	scoped, err := client.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
		ChangeID: attached.ChangeID, Commit: commit, Service: existing,
	})
	require.NoError(t, err)
	assert.Equal(t, pending.ChangeID, scoped.ChangeID)
	assert.Equal(t, pending.Brief, scoped.Brief)
	cp.work.wait(checkWork)

	// A request told while its own baseline runs gets nothing more from a pass
	// after the branch advances, against either the tested commit or the
	// newly observed one.
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Select a new baseline")
	advanced, err := client.GetWorkspace(user)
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
		Progress:      "start",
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
	require.Eventually(t, func() bool {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		return slicesCount(fixture.calls, "wake:"+stale.ChangeID) == 1
	}, 15*time.Second, 10*time.Millisecond, "the request reaches the Architect while its own baseline runs")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Advance while checking")
	unblockLaterCheck()
	cp.work.wait(checkWork)
	replay, err = client.StartRepositoryBrief(user, staleRequest)
	require.NoError(t, err)
	told := *stale.Delivery
	told.State = "sent"
	assert.Equal(t, stale.ChangeID, replay.ChangeID)
	assert.Equal(t, &told, replay.Delivery)
	assert.Equal(t, "start+plan", offeredActions(replay.Actions), "the moved checkout can start or plan the request again")
	work, err = cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{}, work, "an earlier request bound to an old commit cannot take the next launch")

	advanced, err = client.GetWorkspace(user)
	require.NoError(t, err)
	current := *advanced.Adoption.Repository.Commit
	next, err := client.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		Strategy:      new(genhighbay.RepositoryStrategy("adopt_with_request")),
		SubmissionKey: "3ed9332e-88b6-4638-9963-7f7c3c952526", Commit: current, Service: newService,
		Brief: "Show recently resolved incidents.", Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	fixture.mu.Lock()
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+stale.ChangeID), "the outdated pass sends nothing more")
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+next.ChangeID))
	fixture.mu.Unlock()

	before, found, err := cp.lookupOwnedBrief(team.Owner, stale.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	_, err = client.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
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
	// The current revision passes, so each refusal comes from the scope check.
	assert.ErrorContains(t, cp.checkProposalBrief(t.Context(), before, refreshedSnapshot{}, nil, after.revision()), "repository scope")
	assert.ErrorContains(t, cp.checkProposalBrief(t.Context(), after, refreshedSnapshot{madeFrom: &madeFromSnapshot{
		ProjectCommit: string(newCommit),
	}}, nil, after.revision()), "older repository commit")
	cp.mu.Unlock()

	restarted, err := client.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start",
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
		ChangeID: first.ChangeID, Commit: current, Service: newService,
	})
	require.NoError(t, err)
	assert.Equal(t, first.Attachments, restarted.Attachments)
	assert.Nil(t, restarted.ArchitectReadAt, "the Architect has not read the request at the newly authorized scope")
	cp.work.wait(checkWork)

	// Recover the durable state left if the process stops after claiming one
	// post while another request is still queued behind it. A request saved
	// before Highbay kept the folder of every Go Start is kept too, and
	// waits for the owner's Start.
	behind, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "e6c1b8f4-2d93-4a57-8f0e-9b3a6d1c7e25",
		Brief:         "Show planned maintenance.", Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	unbound, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "0b7d5e2a-6c41-4f8e-9a3d-2e5f7c1b8d64",
		Brief:         "Show the release notes.", Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
	_, checkout, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	// seed saves changeID as started on folder, or with no folder when nil.
	seed := func(changeID, state string, folder *adoptionTarget) {
		t.Helper()
		cp.mu.Lock()
		defer cp.mu.Unlock()
		brief, found, err := cp.cards.loadBrief(changeID)
		require.NoError(t, err)
		require.True(t, found)
		brief.Delivery = queuedRepositoryDelivery(current, existing)
		brief.Delivery.Strategy = firstRequest.Strategy
		brief.Delivery.State = state
		brief.Delivery.DesignTarget = folder
		require.NoError(t, cp.cards.replaceBriefManifest(brief))
	}
	seed(unsent.ChangeID, "sending", &checkout)
	seed(behind.ChangeID, "queued", &checkout)
	seed(unbound.ChangeID, "queued", nil)
	require.NoError(t, cp.Close())
	reopened := newControlPlane(t, opts)
	reopened.work.wait(checkWork)
	saved, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: unsent.ChangeID})
	require.NoError(t, err)
	require.Equal(t, "retry", saved.Delivery.State)
	require.Equal(t, "retry", offeredActions(saved.Actions))
	waited, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: behind.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, "sent", waited.Delivery.State, "a request still queued at the stop is delivered after the restart")
	kept, err := reopened.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: unbound.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, "Show the release notes.", kept.Brief)
	assert.Equal(t, "queued", kept.Delivery.State, "a Start without a folder authorizes no checks after the restart")
	assert.Equal(t, "start", offeredActions(kept.Actions))
	fixture.mu.Lock()
	assert.Zero(t, slicesCount(fixture.calls, "wake:"+unsent.ChangeID))
	assert.Equal(t, 1, slicesCount(fixture.calls, "wake:"+behind.ChangeID))
	assert.Zero(t, slicesCount(fixture.calls, "wake:"+unbound.ChangeID))
	fixture.mu.Unlock()
}

// TestSavedRepositoryBriefActions checks the actions and proposal decisions
// together, including a read request that must be restarted on a newer commit,
// a request whose Start does not name the checkout the page reads, and where
// Plan is offered beside Start, alone, or not at all.
func TestSavedRepositoryBriefActions(t *testing.T) {
	const current genhighbay.RepositoryCommit = "1111111111111111111111111111111111111111"
	const previous genhighbay.RepositoryCommit = "2222222222222222222222222222222222222222"
	existing := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."})
	cp := newControlPlane(t, Options{})
	checkout := adoptionTarget{
		Directory: cp.initialWorkspaceRoot, Device: cp.initialWorkspaceDev, Inode: cp.initialWorkspaceIno,
		VolumeID: cp.initialWorkspaceVolumeID, Class: repoclass.ClassGo, Commit: current, Module: "example.com/service",
	}
	for _, tc := range []struct {
		name, state, next, resume string
		commit                    genhighbay.RepositoryCommit
		read, answered            bool
		// planning marks a request the person only let the Architect plan.
		planning bool
		// failed makes the latest baseline of the current commit fail its tests.
		failed bool
		// held has a migration hold the project.
		held    bool
		actions string
		refusal string
		// stopping names the checkout's check the owner is stopping.
		stopping string
		// started is where the request's Start was saved: "" on the page's
		// checkout, "nowhere" before Highbay saved every Go request's folder,
		// or "replaced" on an earlier folder at the same path.
		started string
		// uncommitted reads a checkout with no commit, such as a branch with
		// no commit yet.
		uncommitted bool
		// established reads the project once its first use ended, which has
		// no checkout reading.
		established bool
	}{
		{name: "no scope", next: "send_request", actions: "start+plan", refusal: "choose the service"},
		{name: "stale queued", state: "queued", next: "send_request", commit: previous, actions: "start+plan", refusal: "commit changed"},
		{name: "stale sending", state: "sending", next: "send_request", commit: previous, actions: "none", refusal: "commit changed"},
		{name: "commit changed while follow-up sends", state: "sent", resume: "sending", next: "send_request", commit: previous, read: true, answered: true, actions: "none", refusal: "commit changed"},
		{name: "stale sent", state: "sent", next: "send_request", commit: previous, actions: "start+plan", refusal: "commit changed"},
		{name: "stale read", state: "sent", next: "send_request", commit: previous, read: true, actions: "start+plan", refusal: "commit changed"},
		{name: "stale queued with known failure", state: "queued", next: "fix_tests", commit: previous, actions: "none", refusal: "Discover"},
		{name: "stale read with known failure", state: "sent", next: "fix_tests", commit: previous, read: true, actions: "none", refusal: "Discover"},
		{name: "review queued imports", state: "queued", next: "review_service_imports", commit: current, actions: "start", refusal: "Discover"},
		{name: "review before retry", state: "retry", next: "review_service_imports", commit: current, actions: "start", refusal: "Discover"},
		{name: "review before first proposal", state: "sent", read: true, next: "review_service_imports", commit: current, actions: "start", refusal: "Discover"},
		{name: "wait for in-flight notification", state: "sending", next: "review_service_imports", commit: current, actions: "none", refusal: "Discover"},
		{name: "current queued", state: "queued", next: "send_request", commit: current, actions: "continue"},
		{name: "current sending", state: "sending", next: "send_request", commit: current, actions: "none"},
		{name: "current sent", state: "sent", next: "send_request", commit: current, actions: "none"},
		{name: "current retry", state: "retry", next: "send_request", commit: current, actions: "retry"},
		{name: "opened after uncertain delivery", state: "retry", next: "send_request", commit: current, read: true, actions: "none"},
		{name: "earlier outcomes before a new scope's uncertain delivery", state: "retry", next: "send_request", commit: current, answered: true, actions: "retry"},
		{name: "uncertain delivery while checks run", state: "retry", next: "wait_for_baseline", commit: current, actions: "retry", refusal: "Discover"},
		{name: "uncertain delivery while imports are checked", state: "retry", next: "checking_service_imports", commit: current, actions: "retry", refusal: "Discover"},
		{name: "stale queued while the dependency check stops", state: "queued", next: "checking_design_dependencies", stopping: stoppedDependencies, commit: previous, actions: "none", refusal: "commit changed"},
		{name: "stale queued while the tests stop", state: "queued", next: "wait_for_baseline", stopping: stoppedBaseline, commit: previous, actions: "none", refusal: "commit changed"},
		{name: "no scope while the dependency check stops", next: "checking_design_dependencies", stopping: stoppedDependencies, actions: "none", refusal: "Discover"},
		{name: "uncertain delivery while the tests stop", state: "retry", next: "wait_for_baseline", stopping: stoppedBaseline, commit: current, actions: "retry", refusal: "Discover"},
		{name: "follow-up owed while checks run", state: "sent", resume: "owed", next: "wait_for_baseline", commit: current, read: true, answered: true, actions: "none", refusal: "Discover"},
		{name: "follow-up owed when ready", state: "sent", resume: "owed", next: "send_request", commit: current, read: true, answered: true, actions: "continue"},
		{name: "follow-up sending", state: "sent", resume: "sending", next: "send_request", commit: current, read: true, answered: true, actions: "none"},
		{name: "uncertain follow-up", state: "sent", resume: "retry", next: "send_request", commit: current, read: true, answered: true, actions: "retry"},
		{name: "uncertain follow-up while checks rerun", state: "sent", resume: "retry", next: "wait_for_baseline", commit: current, read: true, answered: true, actions: "none", refusal: "Discover"},
		{name: "workspace blocker", state: "retry", next: "resolve_findings", commit: previous, actions: "none", refusal: "commit changed"},
		{name: "earlier check unconfirmed", state: "queued", next: "confirm_check_stopped", commit: current, actions: "none", refusal: "Discover"},
		{name: "earlier check unconfirmed after the commit changed", state: "sent", next: "confirm_check_stopped", commit: previous, actions: "none", refusal: "finish repository setup in Discover"},
		{name: "read request started before its folder was saved", state: "sent", next: "send_request", commit: current, read: true, started: "nowhere", actions: "start"},
		{name: "queued request started before its folder was saved", state: "queued", next: "send_request", commit: current, started: "nowhere", actions: "start"},
		{name: "request started on a folder since replaced", state: "sent", next: "send_request", commit: current, started: "replaced", actions: "start"},
		{name: "replaced folder while the notice sends", state: "sending", next: "send_request", commit: current, started: "replaced", actions: "none"},
		{name: "no scope before the tests run", next: "run_baseline", actions: "start+plan", refusal: "Discover"},
		{name: "no scope while the tests run", next: "wait_for_baseline", actions: "start+plan", refusal: "Discover"},
		{name: "no scope while the tests fail", next: "fix_tests", failed: true, actions: "plan", refusal: "Discover"},
		{name: "no scope while the dependency check is due", next: "check_design_dependencies", actions: "start+plan", refusal: "Discover"},
		{name: "no scope while the owner retries the dependency check", next: "retry_design_dependencies", actions: "start", refusal: "Discover"},
		{name: "no scope while the owner retries the import check", next: "retry_service_imports", actions: "start", refusal: "Discover"},
		{name: "no scope during the import review", next: "review_service_imports", actions: "start+plan", refusal: "Discover"},
		{name: "queued start while the tests run", state: "queued", next: "wait_for_baseline", commit: current, actions: "none", refusal: "Discover"},
		{name: "queued start while the tests fail", state: "queued", next: "fix_tests", failed: true, commit: current, actions: "plan", refusal: "Discover"},
		{name: "plan while the tests run", planning: true, state: "sent", next: "wait_for_baseline", commit: current, actions: "start", refusal: "Discover"},
		{name: "uncertain plan notice while the tests run", planning: true, state: "retry", next: "wait_for_baseline", commit: current, actions: "start+retry", refusal: "Discover"},
		{name: "uncertain plan notice while the tests fail", planning: true, state: "retry", next: "fix_tests", failed: true, commit: current, actions: "retry", refusal: "Discover"},
		{name: "plan once the tests pass", planning: true, state: "sent", next: "send_request", commit: current, actions: "start"},
		{name: "uncertain plan notice once the tests pass", planning: true, state: "retry", next: "send_request", commit: current, actions: "start+retry"},
		{name: "uncertain plan notice at the dependency check", planning: true, state: "retry", next: "check_design_dependencies", commit: current, actions: "start+retry", refusal: "Discover"},
		{name: "uncertain plan notice while the owner retries the import check", planning: true, state: "retry", next: "retry_service_imports", commit: current, actions: "start+retry", refusal: "Discover"},
		{name: "uncertain plan notice during the import review", planning: true, state: "retry", next: "review_service_imports", commit: current, actions: "start+retry", refusal: "Discover"},
		{name: "uncertain plan notice on an earlier commit at the dependency check", planning: true, state: "retry", next: "check_design_dependencies", commit: previous, actions: "start+plan", refusal: "commit changed"},
		{name: "uncertain plan notice on an earlier commit while the owner retries the import check", planning: true, state: "retry", next: "retry_service_imports", commit: previous, actions: "start", refusal: "commit changed"},
		{name: "uncertain plan notice on an earlier commit during the import review", planning: true, state: "retry", next: "review_service_imports", commit: previous, actions: "start+plan", refusal: "commit changed"},
		{name: "uncertain plan notice on a commit without a Go module", planning: true, state: "retry", next: "write_request", commit: previous, actions: "none", refusal: "commit changed"},
		{name: "uncertain start notice on a commit without a Go module", state: "retry", next: "write_request", commit: previous, actions: "none", refusal: "commit changed"},
		{name: "uncertain plan notice on a branch with no commit", planning: true, state: "retry", next: "write_request", commit: previous, uncommitted: true, actions: "none"},
		{name: "unconfirmed request in a new project", next: "write_request", uncommitted: true, actions: "retry"},
		{name: "uncertain plan notice once first use ended", planning: true, state: "retry", commit: previous, established: true, actions: "start"},
		{name: "uncertain start notice once first use ended", state: "retry", commit: previous, established: true, actions: "retry"},
		{name: "plan on an earlier commit once the tests pass", planning: true, state: "sent", next: "send_request", commit: previous, actions: "start+plan", refusal: "commit changed"},
		{name: "uncertain plan notice while it sends", planning: true, state: "retry", resume: "sending", next: "send_request", commit: current, actions: "none"},
		{name: "no scope while the tests fail beside a held migration", next: "fix_tests", failed: true, held: true, actions: "plan", refusal: "Discover"},
		{name: "no scope while the tests run beside a held migration", next: "wait_for_baseline", held: true, actions: "start", refusal: "Discover"},
		{name: "no scope once the tests pass beside a held migration", next: "send_request", held: true, actions: "start", refusal: "choose the service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var brief briefRecord
			if tc.commit != "" {
				brief.Delivery = queuedRepositoryDelivery(tc.commit, existing)
				brief.Delivery.State, brief.Delivery.Resume = tc.state, tc.resume
				started := checkout
				started.Commit = tc.commit
				switch tc.started {
				case "":
					brief.Delivery.DesignTarget = &started
				case "replaced":
					started.Inode++
					brief.Delivery.DesignTarget = &started
				}
				if tc.planning {
					brief.Delivery.Planning, brief.Delivery.DesignTarget = true, nil
				}
			}
			if tc.read {
				brief.ArchitectReadAt = new(time.Now().UTC())
			}
			if tc.answered {
				brief.Outcomes = &genhighbay.BriefOutcomes{Revision: 1}
			}
			adoption := &genhighbay.WorkspaceAdoption{
				NextAction: genhighbay.WorkspaceNextAction(tc.next),
				Repository: &genhighbay.RepositoryInspection{
					Commit: new(current), Findings: []*genhighbay.RepositoryFinding{{Code: "no_serving_entrypoint"}},
				},
			}
			switch tc.stopping {
			case stoppedDependencies:
				adoption.DependencyCheck = &genhighbay.DependencyCheck{OpID: newOperationID(), Commit: current, State: "stopping"}
			case stoppedBaseline:
				adoption.Baseline = &genhighbay.BaselineCheck{OpID: newOperationID(), Commit: current, State: "stopping"}
			}
			if tc.failed {
				adoption.Baseline = &genhighbay.BaselineCheck{OpID: newOperationID(), Commit: current, State: "tests_failed"}
			}
			if tc.uncommitted {
				adoption.Repository.Commit = nil
			}
			reading := adoptionReading{adoption: adoption, checkout: checkout}
			if tc.established {
				reading = adoptionReading{established: true}
			}
			if tc.held {
				reading.migration = migrationAuthorization{
					changeID: "held-migration", binding: &repositoryMigration{}, standalone: &standaloneMigration{},
				}
			}
			assert.Equal(t, tc.actions, offeredActions(cp.briefActions(brief, reading, nil)))
			err := requireBriefAdoption(brief, reading.adoption)
			if tc.refusal == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.refusal)
			}
		})
	}
	// After the first merge, a feature held for its migration reads the
	// checks it waits for on the migration's card (state) and offers the
	// action Discover's reading of the same checks offered in first use.
	held := briefRecord{Delivery: queuedRepositoryDelivery(current, existing)}
	held.Delivery.Strategy = new(genhighbay.RepositoryStrategy("migrate_first"))
	for _, tc := range []struct {
		next    genhighbay.WorkspaceNextAction
		state   string
		actions string
	}{
		{"check_design_dependencies", "waiting_for_baseline", "start"},
		{"retry_design_dependencies", "waiting_for_baseline", "start"},
		{"prepare_service_imports", "waiting_for_baseline", "start"},
		{"run_baseline", "waiting_for_baseline", "none"}, {"fix_tests", "waiting_for_baseline", "none"},
		{"send_request", "restart", "start"}, {"send_request", "ready", "start"},
	} {
		checks := &genhighbay.WorkspaceAdoption{
			NextAction: tc.next, Repository: &genhighbay.RepositoryInspection{Commit: new(current)},
		}
		card := &genhighbay.RepositoryMigration{State: tc.state}
		firstUse := cp.briefActions(held, adoptionReading{adoption: checks, checkout: checkout}, card)
		recovering := &genhighbay.RepositoryMigration{State: tc.state, Recovery: checks}
		landed := cp.briefActions(held, adoptionReading{established: true, checkout: checkout}, recovering)
		assert.Equal(t, [2]string{tc.actions, tc.actions}, [2]string{offeredActions(firstUse), offeredActions(landed)},
			"held feature at %s on %s", tc.next, tc.state)
	}
}

// offeredActions names what actions offer, as the tests compare it: "start",
// "plan" and a notice to send, in that order and joined by "+", or "none"
// when nothing is offered.
func offeredActions(actions *genhighbay.BriefActions) string {
	if actions == nil {
		return "absent"
	}
	var offered []string
	if actions.Start {
		offered = append(offered, "start")
	}
	if actions.Plan {
		offered = append(offered, "plan")
	}
	if actions.Notice != "none" {
		offered = append(offered, string(actions.Notice))
	}
	if len(offered) == 0 {
		return "none"
	}
	return strings.Join(offered, "+")
}
