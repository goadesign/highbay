package controlplane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	goahttp "goa.design/goa/v3/http"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genpromptsserver "github.com/goadesign/highbay/internal/targetprompt/gen/http/prompts/server"
	genprompts "github.com/goadesign/highbay/internal/targetprompt/gen/prompts"
)

// interruptedTarget is a target whose answers a test can hold up or lose.
type interruptedTarget struct {
	*fakeTarget
	// interrupt, when set, runs once the target has received a text and before
	// it uses it.
	interrupt func()
	// answers is false while the connection ends before the target's answer,
	// which it gives after it used the text.
	answers bool
}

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

// saveCurrentCandidate makes commit the one the open build of the live test's
// change assembled last. A newer agreement of that change waits, so the build
// isn't the one whose contracts a start of the newest agreement compiles.
func saveCurrentCandidate(t *testing.T, cp *ControlPlane, user context.Context, commit string) {
	t.Helper()
	card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: liveTestChangeID})
	require.NoError(t, err)
	build := fixtureOpenBuild(t, cp, card, buildRolesBuilderOnly)
	build.RequestRevision = strings.Repeat("0", len(card.RequestRevision))
	build.AssembledCommit = commit
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})
}

// TestUserStartAndStopKeepUnreviewedWording lets a Builder add and then reword
// a prompt after the page read the running app. Until the user's request lists
// exactly what the app has now, starting another result and stopping the app
// both leave the app and all its wording in place.
func TestUserStartAndStopKeepUnreviewedWording(t *testing.T) {
	t.Parallel()
	user, builder := asCaller("alice@example.com", CallerUser), asCaller("alice@example.com", CallerBuilder)
	running, next := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tc := range []struct {
		name string
		act  func(*ControlPlane, []*genhighbay.PromptVersion) error
		// want is the live target's state once the user's request is accepted.
		want genhighbay.LiveTargetLifecycleKind
	}{
		{name: "start another result", want: genhighbay.LiveTargetLifecycleKindRunning,
			act: func(cp *ControlPlane, reviewed []*genhighbay.PromptVersion) error {
				_, err := cp.StartResult(user, &genhighbay.StartResultPayload{
					ChangeID: liveTestChangeID, CandidateCommit: next, DiscardPrompts: reviewed,
				})
				return err
			}},
		{name: "stop the app", want: genhighbay.LiveTargetLifecycleKindNone,
			act: func(cp *ControlPlane, reviewed []*genhighbay.PromptVersion) error {
				_, err := cp.StopResult(user, &genhighbay.StopResultPayload{CandidateCommit: running, DiscardPrompts: reviewed})
				return err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cp, _ := newLiveControlPlane(t, "multi-service")
			saveCurrentCandidate(t, cp, user, next)
			started, err := cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{
				ChangeID: liveTestChangeID, CandidateCommit: running,
			})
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
			_, err = cp.draftLive(builder, lt, "", fakePromptID, "Answer in French.")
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
	commit := strings.Repeat("a", 40)
	const first, second, broken = "Answer in French.", "Answer in Spanish.", "Hello {{ .Name"
	cp, _ := newLiveControlPlane(t, "serve")
	_, err := cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: commit})
	require.NoError(t, err)
	lt := boundTargetForTest(cp)
	target := &interruptedTarget{fakeTarget: &fakeTarget{key: lt.key}, answers: true}
	target.serve(t, lt)
	stop := func(reviewed []*genhighbay.PromptVersion) error {
		_, err := cp.StopResult(user, &genhighbay.StopResultPayload{CandidateCommit: commit, DiscardPrompts: reviewed})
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

// TestUserStartsOnlyTheCurrentResult sends the start that an older tab of the
// page sends: for a commit the build has moved on from, for one it moves on
// from while that start is under way, and for a build that has ended. None of
// them stops the running app.
func TestUserStartsOnlyTheCurrentResult(t *testing.T) {
	t.Parallel()
	user, builder := asCaller("alice@example.com", CallerUser), asCaller("alice@example.com", CallerBuilder)
	running, current, next := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	cp, _ := newLiveControlPlane(t, "serve")
	hold := &spanHold{name: "controlplane.start_live_target", started: make(chan struct{}), release: make(chan struct{})}
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(hold))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	cp.traceProvider = provider
	saveCurrentCandidate(t, cp, user, current)
	_, err := cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{ChangeID: liveTestChangeID, CandidateCommit: running})
	require.NoError(t, err, "a Builder starts a commit that isn't assembled")
	before := cp.liveTargetState()
	start := func(commit string) error {
		_, err := cp.StartResult(user, &genhighbay.StartResultPayload{
			ChangeID: liveTestChangeID, CandidateCommit: commit, DiscardPrompts: []*genhighbay.PromptVersion{},
		})
		return err
	}
	refused := func(err error, message string) {
		t.Helper()
		assert.Equal(t, "conflict", goaErrorName(err))
		assert.EqualError(t, err, message)
		assert.Equal(t, before, cp.liveTargetState(), "the refusal changed the running app")
	}
	refused(start(running), msgResultEarlier)

	hold.armed.Store(true)
	done := hold.run(t, func() error { return start(current) })
	saveCurrentCandidate(t, cp, user, next)
	hold.releaseOnce()
	refused(awaitHeld(t, done), msgResultEarlier)

	saveProjectTargetFixture(t, cp, projectBuilds{})
	refused(start(next), msgResultEnded)
	saveCurrentCandidate(t, cp, user, next)
	require.NoError(t, start(next))
	assert.Equal(t, next, readRunning(t, cp).CandidateCommit)
}
