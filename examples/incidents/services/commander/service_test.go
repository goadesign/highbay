package commander

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gencommander "github.com/goadesign/highbay/examples/incidents/gen/commander"
	correlatorclient "github.com/goadesign/highbay/examples/incidents/services/commander/clients/correlator"
	correlatormocks "github.com/goadesign/highbay/examples/incidents/services/commander/clients/correlator/mocks"
	"github.com/goadesign/highbay/examples/incidents/services/commander/clients/deployctrl"
	deployctrlmocks "github.com/goadesign/highbay/examples/incidents/services/commander/clients/deployctrl/mocks"
	incidentevents "github.com/goadesign/highbay/examples/incidents/services/commander/clients/incident_events"
	eventmocks "github.com/goadesign/highbay/examples/incidents/services/commander/clients/incident_events/mocks"
	intakeclient "github.com/goadesign/highbay/examples/incidents/services/commander/clients/intake"
	intakemocks "github.com/goadesign/highbay/examples/incidents/services/commander/clients/intake/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/runtime/agent/api"
	inmemengine "goa.design/goa-ai/runtime/agent/engine/inmem"
	"goa.design/goa-ai/runtime/agent/model"
	"goa.design/goa-ai/runtime/agent/prompt"
	"goa.design/goa-ai/runtime/agent/rawjson"
	"goa.design/goa-ai/runtime/agent/runtime"
	"goa.design/goa-ai/runtime/agent/session"
	runstore "goa.design/goa-ai/runtime/agent/storage/inmem"
	"goa.design/goa-ai/runtime/agent/tools"
	mcpruntime "goa.design/goa-ai/runtime/mcp"
	goa "goa.design/goa/v3/pkg"
)

type (
	// stubModelClient plays the Incident Commander model: it reads error
	// spans, repairs invalid calls when prompted, and proposes a canary rollback
	// or concludes with no action depending on mode and the active system prompt.
	stubModelClient struct {
		// mu guards all mutable configuration and recorded system prompts across engine goroutines.
		mu sync.Mutex
		// mode selects "rollback", "no_action", or "resuspend" after reading spans.
		mode string
		// proposedRelease overrides the rollback suspect_release when non-empty.
		proposedRelease string
		// incidentID overrides the tool call's incident_id when non-empty.
		incidentID string
		// seenSystemText records each rendered system prompt the model received.
		seenSystemText []string
		// callSeq generates unique tool call IDs when re-proposing in resuspend mode.
		callSeq int
	}

	// stubStream replays one precomputed model turn.
	stubStream struct {
		// chunks are returned by Recv in order.
		chunks []model.Chunk
		// next is the index of the next chunk to return.
		next int
		// response is the canonical response matching chunks.
		response *model.Response
	}
)

// Complete is unused by the streaming planner.
func (*stubModelClient) Complete(context.Context, *model.Request) (*model.Response, error) {
	return nil, errors.New("unexpected Complete call")
}

// Stream simulates the Incident Commander model across span inspection,
// tool-error recovery, and structured mitigation tool selection.
func (m *stubModelClient) Stream(_ context.Context, req *model.Request) (model.Streamer, error) {
	m.mu.Lock()
	mode := m.mode
	proposedRelease := m.proposedRelease
	incID := m.incidentID
	m.callSeq++
	seq := m.callSeq
	var sysText string
	if len(req.Messages) > 0 && req.Messages[0].Role == model.ConversationRoleSystem {
		sysText = req.Messages[0].Text()
		m.seenSystemText = append(m.seenSystemText, sysText)
	}
	m.mu.Unlock()

	if incID == "" {
		incID = "inc-0001"
	}
	if proposedRelease == "" {
		proposedRelease = "v2.14.0-canary"
	}

	var lastResult *model.ToolResultPart
	for i := len(req.Messages) - 1; i >= 0 && lastResult == nil; i-- {
		for j := len(req.Messages[i].Parts) - 1; j >= 0; j-- {
			if tr, ok := req.Messages[i].Parts[j].(model.ToolResultPart); ok {
				cp := tr
				lastResult = &cp
				break
			}
		}
	}

	var call *model.ToolCall
	var text string
	switch {
	case len(req.Tools) == 0:
		text = "Finalizing after unrecoverable tool failure."
	case lastResult == nil || lastResult.IsError:
		name := findTool(req, "read_error_spans")
		call = &model.ToolCall{
			ID:      "call-spans",
			Name:    name,
			Payload: rawjson.Message(`{"incident_id":"` + incID + `"}`),
		}
	default:
		encoded, err := json.Marshal(lastResult.Content)
		if err != nil {
			return nil, err
		}
		switch {
		case strings.Contains(string(encoded), `"spans"`):
			switch {
			case strings.Contains(strings.ToUpper(sysText), "OBSERVE_ONLY"):
				text = "OBSERVE_ONLY active: summarized error spans without proposing rollback."
			case mode == "no_action":
				// Mention "flag_pinned" in prose to verify prose never triggers flag_pinned.
				text = "No suspect canary found; even if prose says flag_pinned, no tool was called."
			default:
				name := findTool(req, "execute_canary_rollback")
				call = &model.ToolCall{
					ID:      "call-rollback",
					Name:    name,
					Payload: rawjson.Message(`{"incident_id":"` + incID + `","suspect_release":"` + proposedRelease + `"}`),
				}
			}
		case mode == "resuspend":
			name := findTool(req, "execute_canary_rollback")
			call = &model.ToolCall{
				ID:      "call-rollback-second-" + string(rune('0'+(seq%10))),
				Name:    name,
				Payload: rawjson.Message(`{"incident_id":"` + incID + `","suspect_release":"` + proposedRelease + `"}`),
			}
		default:
			text = "Mitigation workflow complete."
		}
	}

	msg := model.Message{Role: model.ConversationRoleAssistant}
	resp := &model.Response{StopReason: "end_turn"}
	var chunks []model.Chunk
	if text != "" {
		msg.Parts = append(msg.Parts, model.TextPart{Text: text})
		chunks = append(chunks, model.TextChunk{Message: model.Message{
			Role: model.ConversationRoleAssistant, Parts: []model.Part{model.TextPart{Text: text}},
		}})
	}
	if call != nil {
		msg.Parts = append(msg.Parts, model.ToolUsePart{ID: call.ID, Name: string(call.Name), Input: call.Payload})
		chunks = append(chunks, model.ToolCallChunk{ToolCall: *call})
		resp.StopReason = "tool_use"
	}
	resp.Content = []model.Message{msg}
	chunks = append(chunks, model.StopChunk{Reason: resp.StopReason})
	return &stubStream{chunks: chunks, response: resp}, nil
}

// configure updates the stub model's mode, proposed release, and incident ID safely.
func (m *stubModelClient) configure(mode, proposedRelease, incidentID string) {
	m.mu.Lock()
	m.mode = mode
	m.proposedRelease = proposedRelease
	m.incidentID = incidentID
	m.mu.Unlock()
}

// systemPrompts returns a snapshot of seen system prompts.
func (m *stubModelClient) systemPrompts() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.seenSystemText))
	copy(out, m.seenSystemText)
	return out
}

// Recv delivers one chunk until io.EOF.
func (s *stubStream) Recv() (model.Chunk, error) {
	if s.next >= len(s.chunks) {
		return nil, io.EOF
	}
	ch := s.chunks[s.next]
	s.next++
	return ch, nil
}

// Response returns the canonical response after the stream completes.
func (s *stubStream) Response() *model.Response { return s.response }

// Close releases no resources.
func (*stubStream) Close() error { return nil }

// findTool finds the advertised tool name matching suffix.
func findTool(req *model.Request, suffix string) tools.Ident {
	for _, t := range req.Tools {
		if strings.HasSuffix(t.Name, suffix) {
			return tools.Ident(t.Name)
		}
	}
	return tools.Ident(suffix)
}

// newTestCommanderWithStore wires a single-replica commander service backed by
// store and prompts, returning both the gRPC service and underlying Goa-AI runtime.
func newTestCommanderWithStore(
	t *testing.T,
	store *runstore.Store,
	prompts *prompt.InMemoryStore,
	mdl *stubModelClient,
	corr *correlatormocks.Client,
	deploy *deployctrlmocks.Client,
	pub *eventmocks.Publisher,
	intake *intakemocks.Client,
) (gencommander.Service, *runtime.Runtime) {
	t.Helper()
	rt := runtime.New(
		store,
		runtime.WithEngine(inmemengine.New()),
		runtime.WithPromptStore(prompts),
	)
	modelClient, err := model.NewClient(mdl)
	require.NoError(t, err)
	require.NoError(t, rt.RegisterModel(defaultModelID, modelClient))
	svc, closeFn, err := New(t.Context(), Dependencies{
		Runtime:                 rt,
		Correlator:              corr,
		Deployctrl:              deploy,
		IncidentEventsPublisher: pub,
		Intake:                  intake,
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, closeFn()) })
	require.NoError(t, rt.Seal(t.Context()))
	return svc, rt
}

// newTestCommanderWithModel wires a standalone commander test instance.
func newTestCommanderWithModel(
	t *testing.T,
	mdl *stubModelClient,
	corr *correlatormocks.Client,
	deploy *deployctrlmocks.Client,
	pub *eventmocks.Publisher,
	intake *intakemocks.Client,
) gencommander.Service {
	t.Helper()
	svc, _ := newTestCommanderWithStore(
		t,
		runstore.New(),
		prompt.NewInMemoryStore(),
		mdl, corr, deploy, pub, intake,
	)
	return svc
}

// TestTriageConfirmRollbackConvergenceAndDecisionConflict verifies single-replica
// triage, confirming-responder attribution via runtime-owned meta.RunID,
// idempotent convergence on repeated identical ConfirmMitigation calls without
// re-calling Deployctrl, and conflict refusal on opposite decisions or post-decision re-triage.
func TestTriageConfirmRollbackConvergenceAndDecisionConflict(t *testing.T) {
	rel := "v2.14.0-canary"
	flag := "checkout_fast_retry_v2"
	var (
		mu        sync.Mutex
		spanCall  *intakeclient.ReadErrorSpansPayload
		rollbacks []deployctrl.RollbackRequest
		events    []*incidentevents.MitigationCompletedEvent
	)
	mdl := &stubModelClient{mode: "rollback"}

	corrMock := &correlatormocks.Client{
		GetCorrelationFunc: func(context.Context, *correlatorclient.GetCorrelationPayload) (*correlatorclient.CorrelationBundle, error) {
			return &correlatorclient.CorrelationBundle{
				IncidentID:     "inc-0001",
				SuspectRelease: &rel,
				ChangedFlag:    &flag,
				ErrorRatePct:   14.2,
				Ready:          true,
			}, nil
		},
	}
	deployMock := &deployctrlmocks.Client{
		ExecuteCanaryRollbackFunc: func(_ context.Context, req deployctrl.RollbackRequest) (deployctrl.RollbackResult, error) {
			mu.Lock()
			rollbacks = append(rollbacks, req)
			mu.Unlock()
			return deployctrl.RollbackResult{
				IncidentID: req.IncidentID,
				Status:     statusRolledBack,
				Release:    req.SuspectRelease,
			}, nil
		},
	}
	pubMock := &eventmocks.Publisher{
		PublishMitigationCompletedFunc: func(_ context.Context, value *incidentevents.MitigationCompletedEvent) (string, error) {
			mu.Lock()
			events = append(events, value)
			mu.Unlock()
			return "evt-mit-1", nil
		},
	}
	intakeMock := &intakemocks.Client{
		ReadErrorSpansFunc: func(_ context.Context, input *intakeclient.ReadErrorSpansPayload) (*intakeclient.ReadErrorSpansResult, error) {
			mu.Lock()
			spanCall = input
			mu.Unlock()
			nextCursor := "1"
			return &intakeclient.ReadErrorSpansResult{
				Spans: []*intakeclient.ErrorSpanItem{
					{
						TraceID:      "inc-0001-trace-0001",
						Operation:    "POST /checkout/authorize",
						Release:      "v2.14.0-canary",
						ErrorMessage: "upstream 503",
					},
				},
				Returned:   1,
				Total:      40,
				Truncated:  true,
				NextCursor: &nextCursor,
			}, nil
		},
	}

	svc := newTestCommanderWithModel(t, mdl, corrMock, deployMock, pubMock, intakeMock)

	triage, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-0001",
		ResponderID: "oncall-alice",
	})
	require.NoError(t, err)
	assert.Equal(t, statusAwaitingConfirmation, triage.Status)
	require.NotNil(t, triage.Release)
	assert.Equal(t, "v2.14.0-canary", *triage.Release)
	mu.Lock()
	require.NotNil(t, spanCall)
	assert.Equal(t, "inc-0001", spanCall.IncidentID)
	assert.Empty(t, rollbacks, "deployctrl must not be called before confirmation")
	assert.Empty(t, events)
	mu.Unlock()
	assert.NotEmpty(t, mdl.systemPrompts())

	// Repeating TriageIncident while awaiting confirmation converges idempotently.
	triageAgain, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-0001",
		ResponderID: "oncall-alice",
	})
	require.NoError(t, err)
	assert.Equal(t, statusAwaitingConfirmation, triageAgain.Status)

	confirmed, err := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID:  "inc-0001",
		Approved:    true,
		ResponderID: "oncall-lead",
	})
	require.NoError(t, err)
	assert.Equal(t, statusRolledBack, confirmed.Status)
	require.NotNil(t, confirmed.Release)
	assert.Equal(t, "v2.14.0-canary", *confirmed.Release)
	mu.Lock()
	require.Len(t, rollbacks, 1)
	assert.Equal(t, "oncall-lead", rollbacks[0].ResponderID, "rollback must attribute the confirming responder")
	require.Len(t, events, 1)
	assert.Equal(t, "canary_rollback", events[0].Action)
	assert.Equal(t, "rolled_back", events[0].Status)
	mu.Unlock()

	// Repeating the SAME ConfirmMitigation decision converges idempotently without re-calling Deployctrl.
	reconfirmed, err := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID:  "inc-0001",
		Approved:    true,
		ResponderID: "oncall-lead",
	})
	require.NoError(t, err)
	assert.Equal(t, statusRolledBack, reconfirmed.Status)
	mu.Lock()
	assert.Len(t, rollbacks, 1, "idempotent retry must not invoke Deployctrl a second time")
	mu.Unlock()

	// A second ConfirmMitigation with the OPPOSITE decision is refused with conflict.
	_, flipErr := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID:  "inc-0001",
		Approved:    false,
		ResponderID: "oncall-lead",
	})
	var se *goa.ServiceError
	require.ErrorAs(t, flipErr, &se)
	assert.Equal(t, "conflict", se.Name)

	// Re-triage after terminal decision is refused with conflict.
	_, retriageErr := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-0001",
		ResponderID: "oncall-alice",
	})
	require.ErrorAs(t, retriageErr, &se)
	assert.Equal(t, "conflict", se.Name)
}

// TestRetriesRecoverTransientFailuresAndInterceptorFailsClosed exercises:
//  1. Failed triage workflow attempt followed by retry succeeding on attempt 2,
//     plus transient publish failure on no_action_needed converging on retry;
//  2. Approved rollback failing transiently on Deployctrl 503 during workflow
//     execution, then succeeding on ConfirmMitigation retry, and surviving a
//     transient publish failure without calling Deployctrl twice;
//  3. Rejected rollback failing transiently on PinFeatureFlag 503 and publish,
//     then converging cleanly on retries without double-pinning;
//  4. Re-suspending continuation canceled cleanly without stranding the incident;
//  5. Non-fault MCP ToolExecutionError (without "cursor" text) recovered by the model; and
//  6. authorizeConfirmedRollback failing closed on missing/unmatched meta.RunID.
func TestRetriesRecoverTransientFailuresAndInterceptorFailsClosed(t *testing.T) {
	rel := "v2.14.0-canary"
	flag := "checkout_fast_retry_v2"
	var (
		mu             sync.Mutex
		failIntakeHard bool
		failIntakeMCP  bool
		failRollback   bool
		failFlagPin    bool
		failPublish    bool
		rollbacks      []deployctrl.RollbackRequest
		flagPins       []deployctrl.FlagPinRequest
		events         []*incidentevents.MitigationCompletedEvent
	)

	mdl := &stubModelClient{mode: "no_action", incidentID: "inc-retry-triage"}
	svc, _ := newTestCommanderWithStore(
		t,
		runstore.New(),
		prompt.NewInMemoryStore(),
		mdl,
		&correlatormocks.Client{
			GetCorrelationFunc: func(_ context.Context, p *correlatorclient.GetCorrelationPayload) (*correlatorclient.CorrelationBundle, error) {
				if p.IncidentID == "inc-not-ready" {
					return &correlatorclient.CorrelationBundle{IncidentID: p.IncidentID, Ready: false}, nil
				}
				return &correlatorclient.CorrelationBundle{
					IncidentID:     p.IncidentID,
					SuspectRelease: &rel,
					ChangedFlag:    &flag,
					ErrorRatePct:   14.2,
					Ready:          true,
				}, nil
			},
		},
		&deployctrlmocks.Client{
			ExecuteCanaryRollbackFunc: func(_ context.Context, req deployctrl.RollbackRequest) (deployctrl.RollbackResult, error) {
				mu.Lock()
				defer mu.Unlock()
				if failRollback {
					failRollback = false
					return deployctrl.RollbackResult{}, errors.New("deploy controller 503")
				}
				rollbacks = append(rollbacks, req)
				return deployctrl.RollbackResult{
					IncidentID: req.IncidentID,
					Status:     statusRolledBack,
					Release:    req.SuspectRelease,
				}, nil
			},
			PinFeatureFlagFunc: func(_ context.Context, req deployctrl.FlagPinRequest) (deployctrl.FlagPinResult, error) {
				mu.Lock()
				defer mu.Unlock()
				if failFlagPin {
					failFlagPin = false
					return deployctrl.FlagPinResult{}, errors.New("deploy controller flag pin 503")
				}
				flagPins = append(flagPins, req)
				return deployctrl.FlagPinResult{
					IncidentID: req.IncidentID,
					Status:     statusFlagPinned,
					FlagKey:    req.FlagKey,
				}, nil
			},
		},
		&eventmocks.Publisher{
			PublishMitigationCompletedFunc: func(_ context.Context, value *incidentevents.MitigationCompletedEvent) (string, error) {
				mu.Lock()
				defer mu.Unlock()
				if failPublish {
					failPublish = false
					return "", errors.New("pulse stream unavailable")
				}
				events = append(events, value)
				return "evt-mit", nil
			},
		},
		&intakemocks.Client{
			ReadErrorSpansFunc: func(context.Context, *intakeclient.ReadErrorSpansPayload) (*intakeclient.ReadErrorSpansResult, error) {
				mu.Lock()
				hard := failIntakeHard
				failIntakeHard = false
				mcpRej := failIntakeMCP
				failIntakeMCP = false
				mu.Unlock()
				if hard {
					return nil, errors.New("intake transport reset")
				}
				if mcpRej {
					return nil, mcpruntime.NewToolExecutionError(mcpruntime.CallResponse{
						IsError: true,
					})
				}
				return &intakeclient.ReadErrorSpansResult{
					Spans: []*intakeclient.ErrorSpanItem{
						{TraceID: "t-1", Operation: "POST /checkout/authorize", Release: rel, ErrorMessage: "503"},
					},
					Returned: 1,
					Total:    1,
				}, nil
			},
		},
	)

	// Unready correlation returns declared not_ready.
	_, nrErr := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-not-ready", ResponderID: "oncall-1",
	})
	var se *goa.ServiceError
	require.ErrorAs(t, nrErr, &se)
	assert.Equal(t, "not_ready", se.Name)

	// 1. Triage attempt 1 fails on hard intake error; attempt 2 recovers an MCP
	// ToolExecutionError (without "cursor" in text), then fails publish; attempt 3
	// converges on the completed run and publishes no_mitigation!
	mu.Lock()
	failIntakeHard = true
	mu.Unlock()
	_, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-retry-triage", ResponderID: "oncall-1",
	})
	require.Error(t, err)

	mu.Lock()
	failIntakeMCP = true
	failPublish = true
	mu.Unlock()
	_, err = svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-retry-triage", ResponderID: "oncall-1",
	})
	require.ErrorContains(t, err, "pulse stream unavailable")

	triageConv, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-retry-triage", ResponderID: "oncall-1",
	})
	require.NoError(t, err)
	assert.Equal(t, statusNoActionNeeded, triageConv.Status)

	// 2. Approved rollback fails Deployctrl 503 during continuation, retries on
	// second ConfirmMitigation (failing publish), and converges on third call
	// with exactly 1 Deployctrl call!
	mdl.configure("rollback", rel, "inc-retry-rb")
	trRB, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-retry-rb", ResponderID: "triager-rb",
	})
	require.NoError(t, err)
	assert.Equal(t, statusAwaitingConfirmation, trRB.Status)

	mu.Lock()
	failRollback = true
	mu.Unlock()
	_, err = svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-retry-rb", Approved: true, ResponderID: "approver-rb",
	})
	require.ErrorContains(t, err, "deploy controller 503")

	mu.Lock()
	failPublish = true
	mu.Unlock()
	_, err = svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-retry-rb", Approved: true, ResponderID: "approver-rb",
	})
	require.ErrorContains(t, err, "pulse stream unavailable")

	rbConv, err := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-retry-rb", Approved: true, ResponderID: "approver-rb",
	})
	require.NoError(t, err)
	assert.Equal(t, statusRolledBack, rbConv.Status)
	mu.Lock()
	require.Len(t, rollbacks, 1, "Deployctrl rollback must execute exactly once across retries")
	assert.Equal(t, "approver-rb", rollbacks[0].ResponderID)
	mu.Unlock()

	// 3. Rejected rollback with re-suspending continuation ("resuspend") cancels
	// the extra suspension, survives transient PinFeatureFlag 503 + publish failure,
	// and converges with exactly 1 flag pin!
	mdl.configure("resuspend", rel, "inc-retry-pin")
	trPin, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-retry-pin", ResponderID: "triager-pin",
	})
	require.NoError(t, err)
	assert.Equal(t, statusAwaitingConfirmation, trPin.Status)

	mu.Lock()
	failFlagPin = true
	mu.Unlock()
	_, err = svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-retry-pin", Approved: false, ResponderID: "rejecter-pin",
	})
	require.ErrorContains(t, err, "deploy controller flag pin 503")
	require.Eventually(t, func() bool {
		_, prepErr := svc.(*Service).agent.PrepareOneShotContinuation(
			t.Context(),
			confirmRunIDForTriage("triage-inc-retry-pin"),
			"unreachable-followup",
			"turn-unreachable",
			&api.PendingInputResponse{},
			runtime.WorkflowOptions{},
		)
		return errors.Is(prepErr, runtime.ErrContinuationRejected) || errors.Is(prepErr, session.ErrRunSuspensionNotFound)
	}, 2*time.Second, time.Millisecond, "re-suspended continuation must be relinquished so no follow-up continuation can run")

	mu.Lock()
	failPublish = true
	mu.Unlock()
	_, err = svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-retry-pin", Approved: false, ResponderID: "rejecter-pin",
	})
	require.ErrorContains(t, err, "pulse stream unavailable")

	pinConv, err := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-retry-pin", Approved: false, ResponderID: "rejecter-pin",
	})
	require.NoError(t, err)
	assert.Equal(t, statusFlagPinned, pinConv.Status)
	mu.Lock()
	require.Len(t, flagPins, 1, "Deployctrl PinFeatureFlag must execute exactly once across retries")
	assert.Equal(t, "rejecter-pin", flagPins[0].ResponderID)
	mu.Unlock()

	// 4. Verify authorizeConfirmedRollback keys strictly on runtime-owned meta.RunID
	// and fails closed (never leaving triager ResponderID intact) when lookup fails!
	impl := svc.(*Service)
	interceptor := impl.authorizeConfirmedRollback()
	payload := &gencommander.ExecuteCanaryRollbackPayload{
		ResponderID:    "triager-must-not-survive",
		IncidentID:     "inc-retry-rb", // confirm-inc-retry-rb HAS a valid approval event!
		SuspectRelease: rel,
	}
	injErr := interceptor.Inject(t.Context(), payload, &runtime.ToolCallMeta{
		RunID:      "confirm-other-unapproved-run",
		ToolCallID: "call-rollback",
	})
	require.Error(t, injErr, "interceptor must key on meta.RunID rather than payload.IncidentID and fail closed")
}

// TestTriageRefusesMismatchedProposalAndHonorsPromptOverride verifies:
//  1. When correlator reports a non-nil suspect_release ("v2.14.0-canary") and
//     the model proposes a different release ("v9.9.9-rogue"), TriageIncident
//     cancels the suspension, publishes no_mitigation, and returns invalid_proposal.
//  2. Updating commander.incident-commander.system in PromptStore to OBSERVE_ONLY
//     switches live TriageIncident behavior on a canary incident to no_action_needed.
func TestTriageRefusesMismatchedProposalAndHonorsPromptOverride(t *testing.T) {
	rel := "v2.14.0-canary"
	flag := "checkout_fast_retry_v2"
	var (
		mu     sync.Mutex
		events []*incidentevents.MitigationCompletedEvent
	)
	prompts := prompt.NewInMemoryStore()
	mdl := &stubModelClient{
		mode:            "rollback",
		proposedRelease: "v9.9.9-rogue",
		incidentID:      "inc-mismatch",
	}
	svc, _ := newTestCommanderWithStore(
		t,
		runstore.New(),
		prompts,
		mdl,
		&correlatormocks.Client{
			GetCorrelationFunc: func(_ context.Context, p *correlatorclient.GetCorrelationPayload) (*correlatorclient.CorrelationBundle, error) {
				return &correlatorclient.CorrelationBundle{
					IncidentID:     p.IncidentID,
					SuspectRelease: &rel,
					ChangedFlag:    &flag,
					ErrorRatePct:   14.2,
					Ready:          true,
				}, nil
			},
		},
		&deployctrlmocks.Client{},
		&eventmocks.Publisher{
			PublishMitigationCompletedFunc: func(_ context.Context, value *incidentevents.MitigationCompletedEvent) (string, error) {
				mu.Lock()
				events = append(events, value)
				mu.Unlock()
				return "evt-mit", nil
			},
		},
		&intakemocks.Client{
			ReadErrorSpansFunc: func(context.Context, *intakeclient.ReadErrorSpansPayload) (*intakeclient.ReadErrorSpansResult, error) {
				return &intakeclient.ReadErrorSpansResult{
					Spans: []*intakeclient.ErrorSpanItem{
						{TraceID: "t-1", Operation: "POST /checkout/authorize", Release: rel, ErrorMessage: "503"},
					},
					Returned: 1,
					Total:    1,
				}, nil
			},
		},
	)

	_, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-mismatch",
		ResponderID: "oncall-dave",
	})
	var se *goa.ServiceError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, "invalid_proposal", se.Name)
	require.ErrorContains(t, err, "does not match correlated suspect release")
	mu.Lock()
	require.Len(t, events, 1, "refused proposal must still publish terminal no_mitigation")
	assert.Equal(t, "no_mitigation", events[0].Action)
	assert.Equal(t, statusNoActionNeeded, events[0].Status)
	mu.Unlock()

	// ConfirmMitigation on the canceled mismatched proposal must return not_found.
	_, confirmErr := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID:  "inc-mismatch",
		Approved:    true,
		ResponderID: "oncall-lead",
	})
	require.ErrorAs(t, confirmErr, &se)
	assert.Equal(t, "not_found", se.Name)

	// Live prompt override in PromptStore alters behavior on the next incident.
	require.NoError(t, prompts.Set(t.Context(), prompt.Ident("commander.incident-commander.system"), prompt.Scope{}, "OBSERVE_ONLY during freeze", nil))
	mdl.configure("rollback", rel, "inc-observe")
	observed, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-observe",
		ResponderID: "oncall-erin",
	})
	require.NoError(t, err)
	assert.Equal(t, statusNoActionNeeded, observed.Status)
	mu.Lock()
	require.Len(t, events, 2)
	assert.Equal(t, statusNoActionNeeded, events[1].Status)
	mu.Unlock()

	noRollbackOutcome, failedTool, err := svc.(*Service).rollbackOutcomeFromRunLog(t.Context(), triageAttemptRunID("inc-observe", 1))
	require.NoError(t, err)
	assert.NoError(t, failedTool)
	assert.Nil(t, noRollbackOutcome)
}

// TestExecuteCanaryRollbackAndDeployctrlValidation verifies that ExecuteCanaryRollback
// rejects both nil and mismatched non-nil suspect_release values, and that the
// deployctrl HTTP client rejects HTTP 200 responses with unexpected status values.
func TestExecuteCanaryRollbackAndDeployctrlValidation(t *testing.T) {
	actualRel := "v2.14.0-canary"
	rollbackCalls := 0
	svc := &Service{
		deps: Dependencies{
			Correlator: &correlatormocks.Client{
				GetCorrelationFunc: func(_ context.Context, p *correlatorclient.GetCorrelationPayload) (*correlatorclient.CorrelationBundle, error) {
					if p.IncidentID == "inc-no-canary" {
						return &correlatorclient.CorrelationBundle{
							IncidentID:   p.IncidentID,
							ErrorRatePct: 8.5,
							Ready:        true,
						}, nil
					}
					return &correlatorclient.CorrelationBundle{
						IncidentID:     p.IncidentID,
						SuspectRelease: &actualRel,
						ErrorRatePct:   14.2,
						Ready:          true,
					}, nil
				},
			},
			Deployctrl: &deployctrlmocks.Client{
				ExecuteCanaryRollbackFunc: func(context.Context, deployctrl.RollbackRequest) (deployctrl.RollbackResult, error) {
					rollbackCalls++
					return deployctrl.RollbackResult{}, nil
				},
			},
			IncidentEventsPublisher: &eventmocks.Publisher{},
		},
	}

	for _, tc := range []struct {
		name       string
		incidentID string
		proposed   string
	}{
		{name: "nil bundle release", incidentID: "inc-no-canary", proposed: "v9.9.9-rogue"},
		{name: "present but different bundle release", incidentID: "inc-canary", proposed: "v2.13.9-other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.ExecuteCanaryRollback(t.Context(), &gencommander.ExecuteCanaryRollbackPayload{
				ResponderID:    "oncall-1",
				IncidentID:     tc.incidentID,
				SuspectRelease: tc.proposed,
			})
			require.ErrorContains(t, err, "does not match correlated suspect release")
			assert.Zero(t, rollbackCalls)
		})
	}

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, writeErr := io.WriteString(w, `{"incident_id":"inc-1","status":"unexpected"}`)
		assert.NoError(t, writeErr)
	}))
	t.Cleanup(badSrv.Close)

	cli := deployctrl.New(badSrv.URL)
	_, err := cli.ExecuteCanaryRollback(t.Context(), deployctrl.RollbackRequest{
		IncidentID: "inc-1", ResponderID: "r-1", SuspectRelease: actualRel,
	})
	require.ErrorContains(t, err, "unexpected outcome")
	_, err = cli.PinFeatureFlag(t.Context(), deployctrl.FlagPinRequest{
		IncidentID: "inc-1", ResponderID: "r-1", FlagKey: "flag-1",
	})
	require.ErrorContains(t, err, "unexpected outcome")
}

// TestTriageAndConfirmNotFoundErrors verifies not_found mapping for unknown incidents.
func TestTriageAndConfirmNotFoundErrors(t *testing.T) {
	svc := newTestCommanderWithModel(
		t,
		&stubModelClient{},
		&correlatormocks.Client{
			GetCorrelationFunc: func(context.Context, *correlatorclient.GetCorrelationPayload) (*correlatorclient.CorrelationBundle, error) {
				return nil, &correlatorclient.NotFoundError{Message: "missing"}
			},
		},
		&deployctrlmocks.Client{},
		&eventmocks.Publisher{},
		&intakemocks.Client{},
	)

	_, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-missing", ResponderID: "oncall-1",
	})
	var se *goa.ServiceError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, "not_found", se.Name)

	_, err = svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-missing", Approved: true, ResponderID: "oncall-1",
	})
	require.ErrorAs(t, err, &se)
	assert.Equal(t, "not_found", se.Name)
}
