package controlplane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	goahttp "goa.design/goa/v3/http"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genpromptsserver "github.com/goadesign/highbay/internal/targetprompt/gen/http/prompts/server"
	genprompts "github.com/goadesign/highbay/internal/targetprompt/gen/prompts"
)

// interruptedTarget is a target that accepts a draft after interrupt ran, as
// one does whose app is stopped while it applies the text.
type interruptedTarget struct {
	*fakeTarget
	// interrupt runs before the text is accepted.
	interrupt func()
}

// OverridePrompt accepts the text once interrupt has returned.
func (target *interruptedTarget) OverridePrompt(
	ctx context.Context, p *genprompts.OverridePromptPayload,
) (*genprompts.OverridePromptResult, error) {
	target.interrupt()
	return target.fakeTarget.OverridePrompt(ctx, p)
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
			// read returns the app and its wording as the page would list it.
			read := func() (*genhighbay.RunningLiveTarget, []*genhighbay.PromptVersion) {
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
			reword("intake", "shared.system", "Route by amount.")
			_, listed := read()
			for _, later := range []struct{ service, text string }{
				{service: "triage", text: "Explain each step."},
				{service: "intake", text: "Route by amount and region."},
			} {
				reword(later.service, "shared.system", later.text)
				before, current := read()
				assert.Equal(t, "prompt_wording_changed", goaErrorName(tc.act(cp, listed)))
				after, _ := read()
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
			target := &interruptedTarget{fakeTarget: &fakeTarget{key: lt.key}, interrupt: unbind}
			mux := goahttp.NewMuxer()
			genpromptsserver.Mount(mux, genpromptsserver.New(
				genprompts.NewEndpoints(target), mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))
			app := httptest.NewServer(http.Handler(mux))
			t.Cleanup(app.Close)
			lt.client, err = newPromptsClient(app.URL)
			require.NoError(t, err)
			if tc.waiting {
				unbind()
			}
			_, err = cp.draftLive(builder, lt, "", fakePromptID, "Answer in French.")
			assert.Equal(t, "live_target_ended", goaErrorName(err))
			assert.Equal(t, tc.reached, target.last)
			assert.Empty(t, lt.drafts, "a refused draft is not listed as the app's wording")
		})
	}
}
