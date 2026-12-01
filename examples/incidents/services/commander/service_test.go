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
	"goa.design/goa-ai/runtime/agent/run"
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
		// failStreamOnce forces the next Stream call to fail so the workflow ends in StatusFailed.
		failStreamOnce bool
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
	if m.failStreamOnce {
		m.failStreamOnce = false
		m.mu.Unlock()
		return nil, errors.New("model provider transient 503")
	}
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

// armStreamFailure configures the next Stream call to fail once.
func (m *stubModelClient) armStreamFailure() {
	m.mu.Lock()
	m.failStreamOnce = true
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
	deploy deployctrl.Client,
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
	deploy deployctrl.Client,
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
// non-blocking conflict on concurrent in-flight operations, zero retained
// inflight entries when idle, idempotent convergence on repeated identical
// ConfirmMitigation calls, and conflict refusal on opposite decisions or post-decision re-triage.
func TestTriageConfirmRollbackConvergenceAndDecisionConflict(t *testing.T) {
	rel := "v2.14.0-canary"
	flag := "checkout_fast_retry_v2"
	spansEntered := make(chan struct{}, 1)
	releaseSpans := make(chan struct{})
	var (
		mu        sync.Mutex
		blockOnce = true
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
			shouldBlock := blockOnce
			blockOnce = false
			mu.Unlock()
			if shouldBlock {
				spansEntered <- struct{}{}
				<-releaseSpans
			}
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

	// Start call 1 and verify concurrent call 2 on the same incident returns conflict immediately.
	type triageRes struct {
		out *gencommander.MitigationOutcome
		err error
	}
	triageDone := make(chan triageRes, 1)
	go func() {
		out, tErr := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
			IncidentID:  "inc-0001",
			ResponderID: "oncall-alice",
		})
		triageDone <- triageRes{out: out, err: tErr}
	}()
	<-spansEntered
	_, busyErr := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID:  "inc-0001",
		ResponderID: "oncall-alice",
	})
	var se *goa.ServiceError
	require.ErrorAs(t, busyErr, &se)
	assert.Equal(t, "conflict", se.Name, "concurrent operation on same incident must return conflict")
	close(releaseSpans)

	first := <-triageDone
	require.NoError(t, first.err)
	triage := first.out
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

	impl := svc.(*Service)
	impl.mu.Lock()
	assert.Empty(t, impl.inflight, "inflight map must release entry when RPC finishes")
	impl.mu.Unlock()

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

// TestRetriesIdempotencyRunIDCollisionAndInterceptor exercises:
//  1. Model Stream failure setting attempt 1 to run.StatusFailed, then retry
//     advancing to triage/2/<id> without colliding with incident "<id>-2";
//  2. Ambiguous Deploy Controller HTTP failure (side effect applied on server,
//     HTTP 503 returned to client) deduplicated via Idempotency-Key across both
//     approved rollback and rejected flag-pin retries so each executes ONCE;
//  3. Re-suspending continuation relinquished via CancelRun (verified by passing
//     its real confirmation ID to PrepareOneShotContinuation);
//  4. Non-fault MCP ToolExecutionError (without "cursor" text) recovered by the model; and
//  5. authorizeConfirmedRollback failing closed on unmatched meta.RunID.
func TestRetriesIdempotencyRunIDCollisionAndInterceptor(t *testing.T) {
	rel := "v2.14.0-canary"
	flag := "checkout_fast_retry_v2"

	// Stand up an HTTP Deploy Controller that deduplicates by Idempotency-Key and
	// can inject an ambiguous failure AFTER applying the side effect!
	var (
		dcMu               sync.Mutex
		failAfterApplyOnce bool
		seenKeys           = make(map[string]bool)
		appliedRollbacks   []deployctrl.RollbackRequest
		appliedFlagPins    []deployctrl.FlagPinRequest
		failIntakeHard     bool
		failIntakeMCP      bool
		failPublish        bool
		events             []*incidentevents.MitigationCompletedEvent
	)
	dcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idemKey := r.Header.Get("Idempotency-Key")
		if idemKey == "" {
			http.Error(w, "missing Idempotency-Key header", http.StatusBadRequest)
			return
		}
		raw, rErr := io.ReadAll(r.Body)
		assert.NoError(t, rErr)

		dcMu.Lock()
		alreadyApplied := seenKeys[idemKey]
		seenKeys[idemKey] = true
		injectPostApplyErr := failAfterApplyOnce
		failAfterApplyOnce = false

		switch r.URL.Path {
		case "/rollbacks":
			var req deployctrl.RollbackRequest
			assert.NoError(t, json.Unmarshal(raw, &req))
			if !alreadyApplied {
				appliedRollbacks = append(appliedRollbacks, req)
			}
			dcMu.Unlock()
			if injectPostApplyErr {
				http.Error(w, "gateway timeout after applying rollback", http.StatusGatewayTimeout)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, wErr := io.WriteString(w, `{"incident_id":"`+req.IncidentID+`","status":"rolled_back","release":"`+req.SuspectRelease+`"}`)
			assert.NoError(t, wErr)
		case "/flags/pin":
			var req deployctrl.FlagPinRequest
			assert.NoError(t, json.Unmarshal(raw, &req))
			if !alreadyApplied {
				appliedFlagPins = append(appliedFlagPins, req)
			}
			dcMu.Unlock()
			if injectPostApplyErr {
				http.Error(w, "gateway timeout after pinning flag", http.StatusGatewayTimeout)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, wErr := io.WriteString(w, `{"incident_id":"`+req.IncidentID+`","status":"flag_pinned","flag_key":"`+req.FlagKey+`"}`)
			assert.NoError(t, wErr)
		default:
			dcMu.Unlock()
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(dcSrv.Close)

	mdl := &stubModelClient{mode: "rollback", proposedRelease: rel, incidentID: "inc-0001"}
	svc, rt := newTestCommanderWithStore(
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
		deployctrl.New(dcSrv.URL),
		&eventmocks.Publisher{
			PublishMitigationCompletedFunc: func(_ context.Context, value *incidentevents.MitigationCompletedEvent) (string, error) {
				dcMu.Lock()
				defer dcMu.Unlock()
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
				dcMu.Lock()
				hard := failIntakeHard
				failIntakeHard = false
				mcpRej := failIntakeMCP
				failIntakeMCP = false
				dcMu.Unlock()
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

	// 1. Model Stream failure sets triage/1/inc-0001 to run.StatusFailed; retry
	// advances to triage/2/inc-0001 without colliding with incident "inc-0001-2"!
	mdl.armStreamFailure()
	_, streamFailErr := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-0001", ResponderID: "triager-1",
	})
	require.Error(t, streamFailErr)
	snap1, err := rt.GetRunSnapshot(t.Context(), triageAttemptRunID("inc-0001", 1))
	require.NoError(t, err)
	assert.Equal(t, run.StatusFailed, snap1.Status, "attempt 1 must genuinely end in run.StatusFailed")

	trAttempt2, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-0001", ResponderID: "triager-1",
	})
	require.NoError(t, err)
	assert.Equal(t, statusAwaitingConfirmation, trAttempt2.Status)

	// ConfirmMitigation on "inc-0001-2" must NOT bind to "inc-0001" attempt 2!
	_, wrongIncErr := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-0001-2", Approved: true, ResponderID: "attacker",
	})
	require.ErrorAs(t, wrongIncErr, &se)
	assert.Equal(t, "not_found", se.Name)

	// 2. Ambiguous Deploy Controller failure on approved rollback: server applies
	// rollback on call 1 then returns 504; retry deduplicates via Idempotency-Key
	// so appliedRollbacks has length 1!
	dcMu.Lock()
	failAfterApplyOnce = true
	dcMu.Unlock()
	_, err = svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-0001", Approved: true, ResponderID: "approver-1",
	})
	require.ErrorContains(t, err, "504")

	dcMu.Lock()
	failPublish = true
	dcMu.Unlock()
	_, err = svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-0001", Approved: true, ResponderID: "approver-1",
	})
	require.ErrorContains(t, err, "pulse stream unavailable")

	rbConv, err := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-0001", Approved: true, ResponderID: "approver-1",
	})
	require.NoError(t, err)
	assert.Equal(t, statusRolledBack, rbConv.Status)
	dcMu.Lock()
	require.Len(t, appliedRollbacks, 1, "Idempotency-Key must prevent applying rollback twice after post-apply timeout")
	assert.Equal(t, "approver-1", appliedRollbacks[0].ResponderID)
	dcMu.Unlock()

	// 3. Telemetry internal error + MCP ToolExecutionError recovery + publish retry on no_action_needed.
	mdl.configure("no_action", rel, "inc-no-act")
	dcMu.Lock()
	failIntakeHard = true
	dcMu.Unlock()
	_, err = svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-no-act", ResponderID: "oncall-2",
	})
	require.ErrorContains(t, err, "intake transport reset")

	dcMu.Lock()
	failIntakeMCP = true
	failPublish = true
	dcMu.Unlock()
	_, err = svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-no-act", ResponderID: "oncall-2",
	})
	require.ErrorContains(t, err, "pulse stream unavailable")

	noActConv, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-no-act", ResponderID: "oncall-2",
	})
	require.NoError(t, err)
	assert.Equal(t, statusNoActionNeeded, noActConv.Status)

	// 4. Rejected rollback with re-suspending continuation ("resuspend"): verify
	// CancelRun transitions the re-suspended continuation to StatusCanceled, and
	// verify ambiguous PinFeatureFlag post-apply timeout executes only 1 pin!
	mdl.configure("resuspend", rel, "inc-retry-pin")
	trPin, err := svc.TriageIncident(t.Context(), &gencommander.TriageIncidentPayload{
		IncidentID: "inc-retry-pin", ResponderID: "triager-pin",
	})
	require.NoError(t, err)
	assert.Equal(t, statusAwaitingConfirmation, trPin.Status)

	dcMu.Lock()
	failAfterApplyOnce = true
	dcMu.Unlock()
	_, err = svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-retry-pin", Approved: false, ResponderID: "rejecter-pin",
	})
	require.ErrorContains(t, err, "504")

	confirmRunID := confirmRunIDForTriage(triageAttemptRunID("inc-retry-pin", 1))
	meta, err := rt.Store.LoadRun(t.Context(), confirmRunID)
	require.NoError(t, err)
	closed, ok := meta.SuspensionResolution.(session.RelinquishedSuspension)
	require.True(t, ok, "CancelRun must relinquish the re-suspended continuation")
	assert.Equal(t, singleConfirmationCancelReason, closed.Reason)

	pinConv, err := svc.ConfirmMitigation(t.Context(), &gencommander.ConfirmMitigationPayload{
		IncidentID: "inc-retry-pin", Approved: false, ResponderID: "rejecter-pin",
	})
	require.NoError(t, err)
	assert.Equal(t, statusFlagPinned, pinConv.Status)
	dcMu.Lock()
	require.Len(t, appliedFlagPins, 1, "Idempotency-Key must prevent applying flag pin twice after post-apply timeout")
	assert.Equal(t, "rejecter-pin", appliedFlagPins[0].ResponderID)
	dcMu.Unlock()

	// 5. Verify authorizeConfirmedRollback keys strictly on runtime-owned meta.RunID
	// and fails closed when lookup fails.
	interceptor := svc.(*Service).authorizeConfirmedRollback()
	injErr := interceptor.Inject(t.Context(), &gencommander.ExecuteCanaryRollbackPayload{
		ResponderID:    "triager-must-not-survive",
		IncidentID:     "inc-0001",
		SuspectRelease: rel,
	}, &runtime.ToolCallMeta{
		RunID:      "confirm/99/unapproved",
		ToolCallID: "call-rollback",
	})
	require.Error(t, injErr)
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

	rbLog, err := svc.(*Service).rollbackOutcomeFromRunLog(t.Context(), triageAttemptRunID("inc-observe", 1))
	require.NoError(t, err)
	assert.NoError(t, rbLog.toolErr)
	assert.Nil(t, rbLog.outcome)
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
