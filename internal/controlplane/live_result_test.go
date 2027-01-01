package controlplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	genpromptsserver "github.com/goadesign/highbay/internal/targetprompt/gen/http/prompts/server"
	genprompts "github.com/goadesign/highbay/internal/targetprompt/gen/prompts"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/goadesign/highbay/verify/suite"
)

type (
	// interruptedTarget is a target whose answers a test can hold up or lose.
	interruptedTarget struct {
		*fakeTarget
		// interrupt, when set, runs once the target has received a text and before
		// it uses it.
		interrupt func()
		// answers is false while the connection ends before the target's answer,
		// which it gives after it used the text.
		answers bool
	}

	// savedCheck is a finished check to record for a test.
	savedCheck struct {
		// owner started the check.
		owner string
		// plan is what the check ran.
		plan verify.Plan
		// passed is the verdict of its report, or nil when it has none.
		passed *bool
		// reports, when set, edits the commits its report names, which are
		// otherwise those of plan.
		reports func(*verify.Plan)
	}
)

// OverridePrompt uses the text once interrupt has returned.
func (target *interruptedTarget) OverridePrompt(
	ctx context.Context, p *genprompts.OverridePromptPayload,
) (*genprompts.OverridePromptResult, error) {
	if target.interrupt != nil {
		target.interrupt()
	}
	return target.fakeTarget.OverridePrompt(ctx, p)
}

// serve makes lt's drafts go to target instead of to the app it runs.
func (target *interruptedTarget) serve(t *testing.T, lt *liveTarget) {
	t.Helper()
	mux := goahttp.NewMuxer()
	genpromptsserver.Mount(mux, genpromptsserver.New(
		genprompts.NewEndpoints(target), mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if target.answers {
			mux.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(httptest.NewRecorder(), r)
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(app.Close)
	client, err := newPromptsClient(app.URL)
	require.NoError(t, err)
	lt.client = client
}

// listedPrompts returns the running app and the wording the page would list,
// which is what it sends back when the user agrees to lose it.
func listedPrompts(t *testing.T, cp *ControlPlane) (*genhighbay.RunningLiveTarget, []*genhighbay.PromptVersion) {
	t.Helper()
	app, ok := cp.liveTargetState().AsRunning()
	require.True(t, ok, "the app still runs")
	var listed []*genhighbay.PromptVersion
	for _, prompt := range app.Prompts {
		listed = append(listed, &genhighbay.PromptVersion{
			ServiceKey: prompt.ServiceKey, PromptID: prompt.PromptID, Version: prompt.Version,
		})
	}
	return app, listed
}

// saveResultCheck records check. Every check has the same build target, whose
// Story also requires a test that the suite doesn't have. It returns the run
// ID, which is what the page sends to start that result.
func saveResultCheck(t *testing.T, cp *ControlPlane, check savedCheck) string {
	t.Helper()
	runID, err := newStudioAttemptID()
	require.NoError(t, err)
	plan := check.plan
	plan.ReportDir, plan.RequestRevision = t.TempDir(), strings.Repeat("c", 64)
	plan.WorkDir = filepath.Join(cp.runsDir, runID, "work")
	request := verifyrun.Request{
		RunID: runID, Owner: check.owner, ChangeID: liveTestChangeID, AcceptedAt: time.Now().UTC(),
		Timeout: time.Minute, Plan: plan,
		StoryContext: verifyrun.StoryContext{
			State: verifyrun.StoryRecorded, TargetID: strings.Repeat("1", 32), BuildNumber: 1, BuildStartedAt: time.Now().UTC(),
			Stories: []designeval.StorySummary{{
				Name: "Shop", Flows: []designeval.StoryFlow{{Key: "untested-return", Title: "Return an order", Complete: true}},
			}},
		},
	}
	if check.passed == nil {
		dir := filepath.Join(cp.runsDir, runID)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		saved, err := json.Marshal(request)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "request.json"), saved, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600))
		return runID
	}
	named := plan
	if check.reports != nil {
		check.reports(&named)
	}
	report := assembleReport(t, named.RequestRevision, named.CandidateCommit, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: named.SuiteCommit, Environment: "sim",
		Artifacts: map[string]string{"shop": strings.Repeat("d", 64)},
	}, *check.passed)
	writeStudioRunOnDisk(t, cp.runsDir, plan.ReportDir, verifyrun.Run{
		Request: request, State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: report},
	})
	return runID
}

// committedPlan returns the plan of a check whose candidate, base design and
// tests are all the project's current commit, run by the operator's evaluator.
func committedPlan(t *testing.T, cp *ControlPlane) verify.Plan {
	t.Helper()
	repo := cp.currentWorkspaceDir()
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	return verify.Plan{
		Tests: verify.TestsEvaluator, CandidateRepo: repo, CandidateCommit: commit, BaseCommit: commit,
		SuiteRepo: repo, SuiteCommit: commit,
	}
}

// TestUserStartAndStopKeepUnreviewedWording lets a Builder add and then reword
// a prompt after the page read the running app. Until the user's request lists
// exactly what the app has now, starting another result and stopping the app
// both leave the app and all its wording in place.
func TestUserStartAndStopKeepUnreviewedWording(t *testing.T) {
	t.Parallel()
	user, builder := asCaller("alice@example.com", CallerUser), asCaller("alice@example.com", CallerBuilder)
	for _, tc := range []struct {
		name string
		act  func(*ControlPlane, []*genhighbay.PromptVersion) error
		// want is the live target's state once the user's request is accepted.
		want genhighbay.LiveTargetLifecycleKind
	}{
		{name: "start another result", want: genhighbay.LiveTargetLifecycleKindRunning,
			act: func(cp *ControlPlane, reviewed []*genhighbay.PromptVersion) error {
				next := saveResultCheck(t, cp, savedCheck{owner: "alice@example.com", plan: committedPlan(t, cp), passed: new(true)})
				_, err := cp.StartResult(user, &genhighbay.StartResultPayload{RunID: next, DiscardPrompts: reviewed})
				return err
			}},
		{name: "stop the app", want: genhighbay.LiveTargetLifecycleKindNone,
			act: func(cp *ControlPlane, reviewed []*genhighbay.PromptVersion) error {
				_, err := cp.StopResult(user, &genhighbay.StopResultPayload{AppID: readRunning(t, cp).AppID, DiscardPrompts: reviewed})
				return err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cp, _ := newLiveControlPlane(t, "multi-service")
			first := saveResultCheck(t, cp, savedCheck{owner: "alice@example.com", plan: committedPlan(t, cp), passed: new(true)})
			started, err := cp.StartResult(user, &genhighbay.StartResultPayload{RunID: first})
			require.NoError(t, err)
			reword := func(service, prompt, text string) {
				_, err := cp.DraftOverride(builder, &genhighbay.DraftOverridePayload{
					ServiceKey: &service, PromptID: prompt, NewContent: text,
				})
				require.NoError(t, err)
			}
			reword("intake", "shared.system", "Route by amount.")
			_, listed := listedPrompts(t, cp)
			for _, later := range []struct{ service, text string }{
				{service: "triage", text: "Explain each step."},
				{service: "intake", text: "Route by amount and region."},
			} {
				reword(later.service, "shared.system", later.text)
				before, current := listedPrompts(t, cp)
				assert.Equal(t, "prompt_wording_changed", goaErrorName(tc.act(cp, listed)))
				after, _ := listedPrompts(t, cp)
				assert.Equal(t, before, after, "the refusal changed the app or its wording")
				assert.Equal(t, started.URL, after.URL)
				assert.Len(t, after.Prompts, 2)
				listed = current
			}
			require.NoError(t, tc.act(cp, listed), "the user agreed to lose exactly this wording")
			assert.Equal(t, tc.want, cp.liveTargetState().Kind())
		})
	}
}

// TestDraftIsRefusedOnceItsTargetIsUnbound covers a draft that loses to a stop
// or a start: one still waiting for an earlier draft never reaches the app,
// and one the app answers afterwards is not reported as accepted.
func TestDraftIsRefusedOnceItsTargetIsUnbound(t *testing.T) {
	t.Parallel()
	builder := asCaller("alice@example.com", CallerBuilder)
	for _, tc := range []struct {
		name string
		// waiting unbinds the target before the draft's turn instead of while
		// the app applies it.
		waiting bool
		// reached is the text the app received.
		reached string
	}{
		{name: "while it waits for its turn", waiting: true},
		{name: "while the app applies it", reached: "Answer in French."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cp, _ := newLiveControlPlane(t, "serve")
			_, err := cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{
				ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40),
			})
			require.NoError(t, err)
			lt := boundTargetForTest(cp)
			unbind := func() { assert.NoError(t, cp.unbindLocked(discardAnyDraft)) }
			target := &interruptedTarget{fakeTarget: &fakeTarget{key: lt.key}, interrupt: unbind, answers: true}
			target.serve(t, lt)
			if tc.waiting {
				unbind()
			}
			_, _, err = cp.draftLive(builder, lt, "", fakePromptID, "Answer in French.")
			assert.Equal(t, "live_target_ended", goaErrorName(err))
			assert.Equal(t, tc.reached, target.last)
			for _, draft := range lt.drafts {
				assert.False(t, draft.confirmed, "an app that was stopped confirmed its draft")
			}
		})
	}
}

// TestUserSeesWordingTheAppNeverConfirmed sends wording whose answer is late,
// and then lost after the app used it. The user's stop is refused until their
// list names that wording, and then it stops an app that still doesn't answer.
func TestUserSeesWordingTheAppNeverConfirmed(t *testing.T) {
	t.Parallel()
	user, builder := asCaller("alice@example.com", CallerUser), asCaller("alice@example.com", CallerBuilder)
	const first, second, broken = "Answer in French.", "Answer in Spanish.", "Hello {{ .Name"
	cp, _ := newLiveControlPlane(t, "serve")
	_, err := cp.StartResult(user, &genhighbay.StartResultPayload{
		RunID: saveResultCheck(t, cp, savedCheck{owner: "alice@example.com", plan: committedPlan(t, cp), passed: new(true)}),
	})
	require.NoError(t, err)
	app := readRunning(t, cp).AppID
	lt := boundTargetForTest(cp)
	target := &interruptedTarget{fakeTarget: &fakeTarget{key: lt.key}, answers: true}
	target.serve(t, lt)
	stop := func(reviewed []*genhighbay.PromptVersion) error {
		_, err := cp.StopResult(user, &genhighbay.StopResultPayload{AppID: app, DiscardPrompts: reviewed})
		return err
	}

	_, err = draft(builder, cp, fakePromptID, first)
	require.NoError(t, err)
	_, shown := listedPrompts(t, cp)

	target.interrupt = func() {
		app, _ := listedPrompts(t, cp)
		if assert.Len(t, app.Prompts, 1) {
			assert.Equal(t, textVersion(second), app.Prompts[0].Version, "the app has received this wording")
			assert.False(t, app.Prompts[0].Confirmed)
		}
		assert.Equal(t, "prompt_wording_changed", goaErrorName(stop(shown)), "the page has not shown this wording")
	}
	target.answers = false
	_, err = draft(builder, cp, fakePromptID, second)
	assert.Equal(t, "update_not_confirmed", goaErrorName(err))
	target.mu.Lock()
	used := target.last
	target.mu.Unlock()
	require.Equal(t, second, used)
	target.interrupt = nil
	assert.Equal(t, "prompt_wording_changed", goaErrorName(stop(shown)))
	lost, listed := listedPrompts(t, cp)
	require.Len(t, lost.Prompts, 1)
	assert.Equal(t, textVersion(second), lost.Prompts[0].Version)
	assert.False(t, lost.Prompts[0].Confirmed)

	// The app refuses a broken text, so the wording in question stays.
	target.answers = true
	_, err = draft(builder, cp, fakePromptID, broken)
	assert.Equal(t, "invalid_prompt", goaErrorName(err))
	after, _ := listedPrompts(t, cp)
	assert.Equal(t, lost, after)

	// Sending it again settles it. Only that fact changes, so the page's
	// waiting read has to answer for it.
	unsettled := cp.liveTargetVersion()
	_, err = draft(builder, cp, fakePromptID, second)
	require.NoError(t, err)
	settled, _ := listedPrompts(t, cp)
	require.Len(t, settled.Prompts, 1)
	assert.True(t, settled.Prompts[0].Confirmed)
	assert.Equal(t, lost.Prompts[0].SentAt, settled.Prompts[0].SentAt)
	assert.NotEqual(t, unsettled, cp.liveTargetVersion())

	target.answers = false
	_, err = draft(builder, cp, fakePromptID, second)
	assert.Equal(t, "update_not_confirmed", goaErrorName(err))
	again, _ := listedPrompts(t, cp)
	assert.Equal(t, settled, again, "the app uses this text whether or not the second one arrived")

	_, err = draft(builder, cp, fakePromptID, first)
	assert.Equal(t, "update_not_confirmed", goaErrorName(err))
	assert.Equal(t, "prompt_wording_changed", goaErrorName(stop(listed)))
	_, listed = listedPrompts(t, cp)
	require.NoError(t, stop(listed), "the user can stop an app that doesn't answer")
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindNone, cp.liveTargetState().Kind())
}

// TestUserStartsWhatTheCheckRan starts a result whose build has moved on: a
// newer agreement waits, the user has since approved another service startup,
// and then the build ends. The app runs the commit, tests and startup of that
// result's own check. The build's later result, which checked the same commit
// and tests with the other startup, stays apart from it.
func TestUserStartsWhatTheCheckRan(t *testing.T) {
	t.Parallel()
	const owner = "alice@example.com"
	user := asCaller(owner, CallerUser)
	self, err := os.Executable()
	require.NoError(t, err)
	root := realTempDir(t)
	repo := newLayoutRepo(t, filepath.Join(root, "repo"))
	tests := commitLiveModelRequirement(t, repo, designeval.SuiteModelGatewayNone, "")
	cp := newBuildControlPlane(t, Options{
		BuildCacheDir: testmodule.CompilerCache(t),
		WorkspaceDir:  repo.workspace,
		RunsDir:       filepath.Join(root, "runs"),
		WrittenTestRuns: &WrittenTestRuns{
			ReportDir: filepath.Join(root, "reports"),
			Command:   []string{"/bin/sh", "-c", "exit 0", "sh"},
			Timeout:   time.Minute,
		},
		Live: &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=serve")},
	})
	card := buildableChange(t, cp, "chg")
	build := saveAssignedBuildFixture(t, cp, card)
	acceptTests(t, cp, "chg", tests)
	plan, _, err := cp.livePlan(user, Principal{ID: owner, Kind: CallerUser}, "chg", repo.candidate, livePlanKey{})
	require.NoError(t, err)
	startup := func(id string) verify.ServiceStartup {
		return verify.ServiceStartup{
			ID: strings.Repeat(id, 32), SourceCommit: repo.candidate,
			SourceBlobs: map[string]string{"shop.env": strings.Repeat(id, 40)},
			Commands:    map[string]string{"shop": "cmd/shop"},
			Launch: suite.LaunchSetup{Services: map[string]suite.ServiceLaunch{"shop": {
				Listeners: []suite.ListenerKind{suite.HTTPListener},
				Readiness: suite.LaunchReadiness{Listener: suite.HTTPListener, Probe: suite.ProbeTCP},
				Sources:   []suite.StartupCitation{{File: "shop.env", Section: "development"}},
			}}},
		}
	}
	later := plan
	plan.Startup, later.Startup = new(startup("1")), new(startup("2"))
	first := saveResultCheck(t, cp, savedCheck{owner: owner, plan: plan, passed: new(true)})
	second := saveResultCheck(t, cp, savedCheck{owner: owner, plan: later, passed: new(true)})
	// appOf returns the identity the page reads with the result of runID.
	appOf := func(runID string) genhighbay.LiveAppID {
		review, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: runID})
		require.NoError(t, err)
		return review.AppID
	}

	build.RequestRevision = strings.Repeat("0", len(build.RequestRevision))
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})
	require.NoError(t, cp.cards.saveServiceStartup(serviceStartupRecord{Approved: &startupApproval{
		startupProposal: startupProposal{TargetID: build.Targets[0].ID, Setup: startup("2")}, ApprovedAt: time.Now().UTC(),
	}}))
	start := func(runID string) error {
		_, err := cp.StartResult(user, &genhighbay.StartResultPayload{RunID: runID})
		return err
	}
	stop := func(runID string) error {
		_, err := cp.StopResult(user, &genhighbay.StopResultPayload{AppID: appOf(runID)})
		return err
	}
	require.NoError(t, start(first))
	running := readRunning(t, cp)
	assert.Equal(t, repo.candidate, running.CandidateCommit)
	assert.Equal(t, appOf(first), running.AppID)
	dirs, err := verifyrun.LeftoverLiveDirs(cp.liveRoot)
	require.NoError(t, err)
	require.Len(t, dirs, 1)
	var live verifyrun.LiveRequest
	readJSONFile(t, filepath.Join(dirs[0], "live.json"), &live)
	live.Plan.WorkDir, live.Plan.ReportDir, live.Plan.RequestRevision = plan.WorkDir, plan.ReportDir, plan.RequestRevision
	assert.Equal(t, plan, live.Plan, "the app runs exactly what the check ran")

	err = stop(second)
	assert.Equal(t, "conflict", goaErrorName(err), "the later result of this commit doesn't run")
	assert.EqualError(t, err, msgOtherResultRuns)
	assert.Equal(t, running, readRunning(t, cp))
	saveProjectTargetFixture(t, cp, projectBuilds{})
	require.NoError(t, start(second), "the build has ended")
	running = readRunning(t, cp)
	assert.Equal(t, appOf(second), running.AppID)

	if resp, err := http.Post(running.URL+"/exit", "text/plain", nil); err == nil {
		resp.Body.Close()
	}
	require.Eventually(t, func() bool { return cp.liveTargetState().Kind() == genhighbay.LiveTargetLifecycleKindEnded },
		30*time.Second, 20*time.Millisecond)
	for _, notice := range []struct {
		clears string
		want   genhighbay.LiveTargetLifecycleKind
	}{
		{clears: first, want: genhighbay.LiveTargetLifecycleKindEnded},
		{clears: second, want: genhighbay.LiveTargetLifecycleKindNone},
	} {
		require.NoError(t, stop(notice.clears))
		assert.Equal(t, notice.want, cp.liveTargetState().Kind())
	}
}

// TestUserCannotStartWhatTheCheckDoesNotProve tries the results that have
// nothing to run. Each refusal says why, and leaves the running app and its
// changed wording in place.
func TestUserCannotStartWhatTheCheckDoesNotProve(t *testing.T) {
	t.Parallel()
	const owner = "alice@example.com"
	user, gone := asCaller(owner, CallerUser), strings.Repeat("b", 40)
	cp, _ := newLiveControlPlane(t, "serve")
	plan := committedPlan(t, cp)
	// another is a second commit that the repository holds.
	another := productionBuildGit(t, plan.CandidateRepo, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "Another version")
	_, err := cp.StartResult(user, &genhighbay.StartResultPayload{
		RunID: saveResultCheck(t, cp, savedCheck{owner: owner, plan: plan, passed: new(true)}),
	})
	require.NoError(t, err)
	_, err = draft(asCaller(owner, CallerBuilder), cp, fakePromptID, "Answer in French.")
	require.NoError(t, err)
	before, wording := listedPrompts(t, cp)
	for _, tc := range []struct {
		name string
		// owner started the check, or the user when empty.
		owner string
		// change edits what the check ran.
		change func(*verify.Plan)
		// passed is the check's verdict, or nil when it has no report.
		passed *bool
		// reports edits the commits that its report names.
		reports func(*verify.Plan)
		// refusal and message are what the user's page receives.
		refusal, message string
	}{
		{name: "the check failed", passed: new(false), refusal: "conflict", message: msgResultNotPassed},
		{name: "the check has no report", refusal: "conflict", message: msgResultNotPassed},
		{name: "another owner's check", owner: "bob@example.com", passed: new(true), refusal: "forbidden"},
		{name: "the report is about other code", reports: func(p *verify.Plan) { p.CandidateCommit = another }, passed: new(true),
			refusal: "conflict", message: msgResultUnproved},
		{name: "the report is about other tests", reports: func(p *verify.Plan) { p.SuiteCommit = another }, passed: new(true),
			refusal: "conflict", message: msgResultUnproved},
		{name: "the commit is a name that can move", change: func(p *verify.Plan) { p.CandidateCommit = "HEAD" }, passed: new(true),
			refusal: "conflict", message: msgResultUnproved},
		{name: "the tests' commit isn't recorded", change: func(p *verify.Plan) { p.SuiteCommit = "" }, passed: new(true),
			refusal: "conflict", message: msgResultUnproved},
		{name: "a build's base design isn't recorded", change: func(p *verify.Plan) {
			p.Tests, p.BaseCommit = verify.TestsWritten, ""
		}, passed: new(true), refusal: "conflict", message: msgResultUnproved},
		{name: "who wrote the tests isn't recorded", change: func(p *verify.Plan) { p.Tests = "" }, passed: new(true),
			refusal: "conflict", message: msgResultUnproved},
		{name: "the commit is gone", change: func(p *verify.Plan) { p.CandidateCommit = gone }, passed: new(true),
			refusal: "conflict", message: msgResultCommitMissing},
		{name: "the base design's commit is gone", change: func(p *verify.Plan) { p.BaseCommit = gone }, passed: new(true),
			refusal: "conflict", message: msgResultCommitMissing},
		{name: "the tests' commit is gone", change: func(p *verify.Plan) { p.SuiteCommit = gone }, passed: new(true),
			refusal: "conflict", message: msgResultCommitMissing},
		{name: "the repository can't be read", change: func(p *verify.Plan) { p.SuiteRepo = t.TempDir() }, passed: new(true),
			refusal: "live_target_unavailable", message: msgResultUnread},
	} {
		ran, by := plan, owner
		if tc.change != nil {
			tc.change(&ran)
		}
		if tc.owner != "" {
			by = tc.owner
		}
		_, err := cp.StartResult(user, &genhighbay.StartResultPayload{
			RunID:          saveResultCheck(t, cp, savedCheck{owner: by, plan: ran, passed: tc.passed, reports: tc.reports}),
			DiscardPrompts: wording,
		})
		assert.Equal(t, tc.refusal, goaErrorName(err), tc.name)
		if tc.message != "" {
			assert.EqualError(t, err, tc.message, tc.name)
		}
		after, _ := listedPrompts(t, cp)
		assert.Equal(t, before, after, "%s: the refusal changed the running app", tc.name)
	}
	_, err = cp.StartResult(user, &genhighbay.StartResultPayload{RunID: strings.Repeat("0", 32), DiscardPrompts: wording})
	assert.Equal(t, "not_found", goaErrorName(err))
}

// TestAStartNamesItsApp follows a start that is under way and then fails. The
// page tells this result from another at the same commit by the app that both
// states name.
func TestAStartNamesItsApp(t *testing.T) {
	t.Parallel()
	cp, _ := newLiveControlPlane(t, "serve")
	app := genhighbay.LiveAppID(strings.Repeat("1", 64))
	lt := &liveTarget{commit: strings.Repeat("a", 40), appID: app, launchedAt: time.Now()}
	cp.show(lt, livePhaseStarting)
	starting, ok := cp.liveTargetState().AsStarting()
	require.True(t, ok)
	assert.Equal(t, app, starting.AppID)
	cp.show(nil, livePhaseNone)
	require.Error(t, cp.failedStart(lt, verifyrun.LiveStepBuild, "The services didn't build."))
	failed, ok := cp.liveTargetState().AsStartFailed()
	require.True(t, ok)
	assert.Equal(t, app, failed.AppID)
}
