package commander

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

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
	inmemengine "goa.design/goa-ai/runtime/agent/engine/inmem"
	"goa.design/goa-ai/runtime/agent/model"
	"goa.design/goa-ai/runtime/agent/prompt"
	"goa.design/goa-ai/runtime/agent/rawjson"
	"goa.design/goa-ai/runtime/agent/runtime"
	runstore "goa.design/goa-ai/runtime/agent/storage/inmem"
	"goa.design/goa-ai/runtime/agent/tools"
	goa "goa.design/goa/v3/pkg"
)

type (
	// stubModelClient plays the Incident Commander model: it reads error
	// spans, then proposes a canary rollback, pins a flag, or concludes with
	// no action depending on mode.
	stubModelClient struct {
		// mode selects "rollback", "pin_flag", or "no_action" after reading spans.
		mode string
		// proposedRelease overrides the rollback suspect_release when non-empty.
		proposedRelease string
		// mu guards seenSystemText across planner activities.
		mu sync.Mutex
		// seenSystemText records each rendered system prompt the model received.
		seenSystemText []string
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

// Stream simulates the Incident Commander model across span inspection and
// structured mitigation tool selection.
func (m *stubModelClient) Stream(_ context.Context, req *model.Request) (model.Streamer, error) {
	if len(req.Messages) > 0 && req.Messages[0].Role == model.ConversationRoleSystem {
		m.mu.Lock()
		m.seenSystemText = append(m.seenSystemText, req.Messages[0].Text())
		m.mu.Unlock()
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
	case lastResult == nil:
		name := findTool(req, "read_error_spans")
		call = &model.ToolCall{
			ID:      "call-spans",
			Name:    name,
			Payload: rawjson.Message(`{"incident_id":"inc-0001"}`),
		}
	default:
		encoded, err := json.Marshal(lastResult.Content)
		if err != nil {
			return nil, err
		}
		if strings.Contains(string(encoded), `"spans"`) {
			switch m.mode {
			case "pin_flag":
				name := findTool(req, "pin_feature_flag")
				call = &model.ToolCall{
					ID:      "call-pin-flag",
					Name:    name,
					Payload: rawjson.Message(`{"incident_id":"inc-0001","flag_key":"checkout_fast_retry_v2"}`),
				}
			case "no_action":
				// Mention "flag_pinned" in prose to verify prose never triggers flag_pinned!
				text = "No suspect canary found; even if prose says flag_pinned, no tool was called."
			default:
				rel := m.proposedRelease
				if rel == "" {
					rel = "v2.14.0-canary"
				}
				name := findTool(req, "execute_canary_rollback")
				call = &model.ToolCall{
					ID:      "call-rollback",
					Name:    name,
					Payload: rawjson.Message(`{"incident_id":"inc-0001","suspect_release":"` + rel + `"}`),
				}
			}
		} else {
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

// newTestCommanderWithModel wires the commander service with an in-memory Goa-AI
// runtime, caller-configured stubModelClient, and C4 client mocks.
func newTestCommanderWithModel(
	t *testing.T,
	mdl *stubModelClient,
	corr *correlatormocks.Client,
	deploy *deployctrlmocks.Client,
	pub *eventmocks.Publisher,
	intake *intakemocks.Client,
) gencommander.Service {
	t.Helper()
	rt := runtime.New(
		runstore.New(),
		runtime.WithEngine(inmemengine.New()),
		runtime.WithPromptStore(prompt.NewInMemoryStore()),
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
	return svc
}

// TestTriageAndConfirmRollbackFlow verifies the full durable Goa-AI confirmation
// lifecycle: execute_canary_rollback suspends before calling Deployctrl, and
// approving ConfirmMitigation attributes the rollback to the confirming engineer
// and publishes mitigation.completed.
func TestTriageAndConfirmRollbackFlow(t *testing.T) {
	rel := "v2.14.0-canary"
	flag := "checkout_fast_retry_v2"
	var (
		spanCall  *intakeclient.ReadErrorSpansPayload
		rollbacks []deployctrl.RollbackRequest
		events    []*incidentevents.MitigationCompletedEvent
	)
	mdl := &stubModelClient{mode: "rollback"}
	svc := newTestCommanderWithModel(
		t,
		mdl,
		&correlatormocks.Client{
			GetCorrelationFunc: func(context.Context, *correlatorclient.GetCorrelationPayload) (*correlatorclient.CorrelationBundle, error) {
				return &correlatorclient.CorrelationBundle{
					IncidentID:     "inc-0001",
					SuspectRelease: &rel,
					ChangedFlag:    &flag,
					ErrorRatePct:   14.2,
					Ready:          true,
				}, nil
			},
		},
		&deployctrlmocks.Client{
			ExecuteCanaryRollbackFunc: func(_ context.Context, req deployctrl.RollbackRequest) (deployctrl.RollbackResult, error) {
				rollbacks = append(rollbacks, req)
				return deployctrl.RollbackResult{
					IncidentID: req.IncidentID,
					Status:     statusRolledBack,
					Release:    req.SuspectRelease,
				}, nil
			},
		},
		&eventmocks.Publisher{
			PublishMitigationCompletedFunc: func(_ context.Context, value *incidentevents.MitigationCompletedEvent) (string, error) {
				events = append(events, value)
				return "evt-mit-1", nil
			},
		},
		&intakemocks.Client{
			ReadErrorSpansFunc: func(_ context.Context, input *intakeclient.ReadErrorSpansPayload) (*intakeclient.ReadErrorSpansResult, error) {
				spanCall = input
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
		},
	)

	triage, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-0001",
		ResponderID: "oncall-alice",
	})
	require.NoError(t, err)
	assert.Equal(t, statusAwaitingConfirmation, triage.Status)
	require.NotNil(t, triage.Release)
	assert.Equal(t, "v2.14.0-canary", *triage.Release)
	require.NotNil(t, spanCall)
	assert.Equal(t, "inc-0001", spanCall.IncidentID)
	assert.Empty(t, rollbacks, "deployctrl must not be called before confirmation")
	assert.Empty(t, events)
	assert.NotEmpty(t, mdl.seenSystemText)

	confirmed, err := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID:  "inc-0001",
		Approved:    true,
		ResponderID: "oncall-lead",
	})
	require.NoError(t, err)
	assert.Equal(t, statusRolledBack, confirmed.Status)
	require.NotNil(t, confirmed.Release)
	assert.Equal(t, "v2.14.0-canary", *confirmed.Release)
	require.Len(t, rollbacks, 1)
	assert.Equal(t, "oncall-lead", rollbacks[0].ResponderID, "rollback must attribute the confirming responder")
	require.Len(t, events, 1)
	assert.Equal(t, "canary_rollback", events[0].Action)
	assert.Equal(t, "rolled_back", events[0].Status)
}

// TestRejectConfirmationPinsFeatureFlagViaDeployctrl verifies that rejecting a
// pending rollback never executes a canary rollback, invokes PinFeatureFlag on
// Deployctrl with the rejecting responder's identity, and publishes flag_pinned.
func TestRejectConfirmationPinsFeatureFlagViaDeployctrl(t *testing.T) {
	rel := "v2.14.0-canary"
	flag := "checkout_fast_retry_v2"
	rollbackCalls := 0
	var flagPins []deployctrl.FlagPinRequest
	var events []*incidentevents.MitigationCompletedEvent
	svc := newTestCommanderWithModel(
		t,
		&stubModelClient{mode: "rollback"},
		&correlatormocks.Client{
			GetCorrelationFunc: func(context.Context, *correlatorclient.GetCorrelationPayload) (*correlatorclient.CorrelationBundle, error) {
				return &correlatorclient.CorrelationBundle{
					IncidentID:     "inc-0001",
					SuspectRelease: &rel,
					ChangedFlag:    &flag,
					ErrorRatePct:   14.2,
					Ready:          true,
				}, nil
			},
		},
		&deployctrlmocks.Client{
			ExecuteCanaryRollbackFunc: func(context.Context, deployctrl.RollbackRequest) (deployctrl.RollbackResult, error) {
				rollbackCalls++
				return deployctrl.RollbackResult{}, nil
			},
			PinFeatureFlagFunc: func(_ context.Context, req deployctrl.FlagPinRequest) (deployctrl.FlagPinResult, error) {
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
				events = append(events, value)
				return "evt-mit-2", nil
			},
		},
		&intakemocks.Client{
			ReadErrorSpansFunc: func(context.Context, *intakeclient.ReadErrorSpansPayload) (*intakeclient.ReadErrorSpansResult, error) {
				return &intakeclient.ReadErrorSpansResult{
					Spans: []*intakeclient.ErrorSpanItem{
						{
							TraceID:      "inc-0001-trace-0001",
							Operation:    "POST /checkout/authorize",
							Release:      "v2.14.0-canary",
							ErrorMessage: "upstream 503",
						},
					},
					Returned:  1,
					Total:     1,
					Truncated: false,
				}, nil
			},
		},
	)

	triage, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-0001",
		ResponderID: "oncall-bob",
	})
	require.NoError(t, err)
	assert.Equal(t, statusAwaitingConfirmation, triage.Status)

	rejected, err := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID:  "inc-0001",
		Approved:    false,
		ResponderID: "oncall-carol",
	})
	require.NoError(t, err)
	assert.Equal(t, statusFlagPinned, rejected.Status)
	require.NotNil(t, rejected.Release)
	assert.Equal(t, flag, *rejected.Release)
	assert.Zero(t, rollbackCalls, "rejected confirmation must never execute canary rollback")
	require.Len(t, flagPins, 1)
	assert.Equal(t, "oncall-carol", flagPins[0].ResponderID)
	assert.Equal(t, flag, flagPins[0].FlagKey)
	require.Len(t, events, 1)
	assert.Equal(t, "flag_kill_switch", events[0].Action)
	assert.Equal(t, statusFlagPinned, events[0].Status)
}

// TestStructuredPinFeatureFlagAndNoActionOutcomes verifies that pin_feature_flag
// injects responder_id and executes Deployctrl.PinFeatureFlag, while a triage
// run with no tool execution publishes no_mitigation/no_action_needed regardless
// of assistant prose.
func TestStructuredPinFeatureFlagAndNoActionOutcomes(t *testing.T) {
	flag := "checkout_fast_retry_v2"
	var flagPins []deployctrl.FlagPinRequest
	var events []*incidentevents.MitigationCompletedEvent
	mdl := &stubModelClient{mode: "pin_flag"}
	svc := newTestCommanderWithModel(
		t,
		mdl,
		&correlatormocks.Client{
			GetCorrelationFunc: func(context.Context, *correlatorclient.GetCorrelationPayload) (*correlatorclient.CorrelationBundle, error) {
				return &correlatorclient.CorrelationBundle{
					IncidentID:   "inc-0001",
					ChangedFlag:  &flag,
					ErrorRatePct: 8.5,
					Ready:        true,
				}, nil
			},
		},
		&deployctrlmocks.Client{
			PinFeatureFlagFunc: func(_ context.Context, req deployctrl.FlagPinRequest) (deployctrl.FlagPinResult, error) {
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
				events = append(events, value)
				return "evt-mit", nil
			},
		},
		&intakemocks.Client{
			ReadErrorSpansFunc: func(context.Context, *intakeclient.ReadErrorSpansPayload) (*intakeclient.ReadErrorSpansResult, error) {
				return &intakeclient.ReadErrorSpansResult{
					Spans: []*intakeclient.ErrorSpanItem{
						{TraceID: "t-1", Operation: "POST /pay", Release: "v1.9.0-stable", ErrorMessage: "503"},
					},
					Returned: 1,
					Total:    1,
				}, nil
			},
		},
	)

	pinned, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-0001",
		ResponderID: "oncall-dave",
	})
	require.NoError(t, err)
	assert.Equal(t, statusFlagPinned, pinned.Status)
	require.Len(t, flagPins, 1)
	assert.Equal(t, "oncall-dave", flagPins[0].ResponderID, "Inject must supply responder_id to pin_feature_flag")
	require.Len(t, events, 1)
	assert.Equal(t, "flag_kill_switch", events[0].Action)

	// Switch stub to no_action (whose prose mentions "flag_pinned") on a new incident:
	// structured outcome must be no_action_needed, never flag_pinned!
	mdl.mode = "no_action"
	noAct, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-0002",
		ResponderID: "oncall-erin",
	})
	require.NoError(t, err)
	assert.Equal(t, statusNoActionNeeded, noAct.Status)
	assert.Len(t, flagPins, 1, "prose mentioning flag_pinned must not invoke deployctrl")
	require.Len(t, events, 2)
	assert.Equal(t, "no_mitigation", events[1].Action)
	assert.Equal(t, statusNoActionNeeded, events[1].Status)
}

// TestExecuteCanaryRollbackRefusesUnmatchedSuspectRelease verifies that Go code
// blocks any rollback whose proposed release does not match correlator's
// authoritative suspect_release before touching Deployctrl.
func TestExecuteCanaryRollbackRefusesUnmatchedSuspectRelease(t *testing.T) {
	rollbackCalls := 0
	svc := &Service{
		deps: Dependencies{
			Correlator: &correlatormocks.Client{
				GetCorrelationFunc: func(context.Context, *correlatorclient.GetCorrelationPayload) (*correlatorclient.CorrelationBundle, error) {
					return &correlatorclient.CorrelationBundle{
						IncidentID:     "inc-no-canary",
						SuspectRelease: nil,
						ErrorRatePct:   8.5,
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

	_, err := svc.ExecuteCanaryRollback(t.Context(), &gencommander.ExecuteCanaryRollbackPayload{
		ResponderID:    "oncall-1",
		IncidentID:     "inc-no-canary",
		SuspectRelease: "v9.9.9-rogue",
	})
	require.ErrorContains(t, err, "does not match correlated suspect release")
	assert.Zero(t, rollbackCalls)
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
