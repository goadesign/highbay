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
	// spans, then proposes a canary rollback or concludes with no action
	// depending on mode and the active system prompt.
	stubModelClient struct {
		// mode selects "rollback" or "no_action" after reading spans.
		mode string
		// proposedRelease overrides the rollback suspect_release when non-empty.
		proposedRelease string
		// incidentID overrides the tool call's incident_id when non-empty.
		incidentID string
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
	var sysText string
	if len(req.Messages) > 0 && req.Messages[0].Role == model.ConversationRoleSystem {
		sysText = req.Messages[0].Text()
		m.mu.Lock()
		m.seenSystemText = append(m.seenSystemText, sysText)
		m.mu.Unlock()
	}
	incID := m.incidentID
	if incID == "" {
		incID = "inc-0001"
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
			Payload: rawjson.Message(`{"incident_id":"` + incID + `"}`),
		}
	default:
		encoded, err := json.Marshal(lastResult.Content)
		if err != nil {
			return nil, err
		}
		if strings.Contains(string(encoded), `"spans"`) {
			switch {
			case strings.Contains(strings.ToUpper(sysText), "OBSERVE_ONLY"):
				text = "OBSERVE_ONLY active: summarized error spans without proposing rollback."
			case m.mode == "no_action":
				// Mention "flag_pinned" in prose to verify prose never triggers flag_pinned.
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
					Payload: rawjson.Message(`{"incident_id":"` + incID + `","suspect_release":"` + rel + `"}`),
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

// newTestCommanderWithStore wires a commander service backed by store and
// prompts so tests can exercise both single-instance and multi-replica flows.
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

// TestTriageAndConfirmRollbackAcrossReplicas verifies that TriageIncident on one
// stateless commander replica can be confirmed on a second replica sharing only
// Goa-AI's durable run store, attributing the rollback to the confirming
// engineer, publishing one mitigation.completed event, and refusing duplicate
// confirmations or post-completion re-triage.
func TestTriageAndConfirmRollbackAcrossReplicas(t *testing.T) {
	rel := "v2.14.0-canary"
	flag := "checkout_fast_retry_v2"
	var (
		spanCall  *intakeclient.ReadErrorSpansPayload
		rollbacks []deployctrl.RollbackRequest
		events    []*incidentevents.MitigationCompletedEvent
	)
	sharedStore := runstore.New()
	prompts := prompt.NewInMemoryStore()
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
			rollbacks = append(rollbacks, req)
			return deployctrl.RollbackResult{
				IncidentID: req.IncidentID,
				Status:     statusRolledBack,
				Release:    req.SuspectRelease,
			}, nil
		},
	}
	pubMock := &eventmocks.Publisher{
		PublishMitigationCompletedFunc: func(_ context.Context, value *incidentevents.MitigationCompletedEvent) (string, error) {
			events = append(events, value)
			return "evt-mit-1", nil
		},
	}
	intakeMock := &intakemocks.Client{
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
	}

	replicaA, _ := newTestCommanderWithStore(t, sharedStore, prompts, mdl, corrMock, deployMock, pubMock, intakeMock)
	replicaB, _ := newTestCommanderWithStore(t, sharedStore, prompts, mdl, corrMock, deployMock, pubMock, intakeMock)

	triage, err := replicaA.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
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

	// Confirm on replicaB (zero shared in-process Service state with replicaA).
	confirmed, err := replicaB.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID:  "inc-0001",
		Approved:    true,
		ResponderID: "oncall-lead",
	})
	require.NoError(t, err)
	assert.Equal(t, statusRolledBack, confirmed.Status)
	require.NotNil(t, confirmed.Release)
	assert.Equal(t, "v2.14.0-canary", *confirmed.Release)
	require.Len(t, rollbacks, 1)
	assert.Equal(t, "oncall-lead", rollbacks[0].ResponderID, "rollback must attribute the confirming responder across replicas")
	require.Len(t, events, 1)
	assert.Equal(t, "canary_rollback", events[0].Action)
	assert.Equal(t, "rolled_back", events[0].Status)

	// Duplicate ConfirmMitigation after completion must return not_found.
	_, dupErr := replicaA.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID:  "inc-0001",
		Approved:    true,
		ResponderID: "oncall-lead",
	})
	var se *goa.ServiceError
	require.ErrorAs(t, dupErr, &se)
	assert.Equal(t, "not_found", se.Name)

	// Re-triage after terminal completion must be refused so one incident cannot roll back twice.
	_, retriageErr := replicaB.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-0001",
		ResponderID: "oncall-alice",
	})
	require.ErrorContains(t, retriageErr, "already run")
	assert.Len(t, rollbacks, 1)
	assert.Len(t, events, 1)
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

// TestTriageRefusesMismatchedProposalAndHonorsPromptOverride verifies:
//  1. When correlator reports a non-nil suspect_release ("v2.14.0-canary") and
//     the model proposes a different release ("v9.9.9-rogue"), TriageIncident
//     refuses immediately, cancels the suspension, and publishes no_mitigation.
//  2. Updating commander.incident-commander.system in PromptStore to OBSERVE_ONLY
//     switches live TriageIncident behavior on a canary incident to no_action_needed.
func TestTriageRefusesMismatchedProposalAndHonorsPromptOverride(t *testing.T) {
	rel := "v2.14.0-canary"
	flag := "checkout_fast_retry_v2"
	var events []*incidentevents.MitigationCompletedEvent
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
				events = append(events, value)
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
	require.ErrorContains(t, err, "does not match correlated suspect release")
	require.Len(t, events, 1, "refused proposal must still publish terminal no_mitigation")
	assert.Equal(t, "no_mitigation", events[0].Action)
	assert.Equal(t, statusNoActionNeeded, events[0].Status)

	// ConfirmMitigation on the canceled mismatched proposal must return not_found.
	_, confirmErr := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID:  "inc-mismatch",
		Approved:    true,
		ResponderID: "oncall-lead",
	})
	var se *goa.ServiceError
	require.ErrorAs(t, confirmErr, &se)
	assert.Equal(t, "not_found", se.Name)

	// Live prompt override in PromptStore alters behavior on the next incident.
	require.NoError(t, prompts.Set(t.Context(), prompt.Ident("commander.incident-commander.system"), prompt.Scope{}, "OBSERVE_ONLY during freeze", nil))
	mdl.proposedRelease = rel
	mdl.incidentID = "inc-observe"
	observed, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-observe",
		ResponderID: "oncall-erin",
	})
	require.NoError(t, err)
	assert.Equal(t, statusNoActionNeeded, observed.Status)
	require.Len(t, events, 2)
	assert.Equal(t, statusNoActionNeeded, events[1].Status)

	// Verify rollbackOutcomeFromRunLog returns (nil, nil) on a completed run with no rollback execution.
	noRollbackOutcome, err := svc.(*Service).rollbackOutcomeFromRunLog(t.Context(), triageRunID("inc-observe"))
	require.NoError(t, err)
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
