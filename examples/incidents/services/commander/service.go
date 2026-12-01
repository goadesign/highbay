// Package commander implements the Incident Commander internal gRPC service and
// wires the durable Incident Commander Goa-AI agent. It reads correlation
// bundles from correlator over gRPC, reads bounded error spans from intake over
// MCP with injected responder identity, and gates canary rollbacks behind
// Goa-AI Confirmation before invoking the external Deploy Controller.
package commander

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	gencommander "github.com/goadesign/highbay/examples/incidents/gen/commander"
	genagent "github.com/goadesign/highbay/examples/incidents/gen/commander/agents/incident_commander"
	genmitigations "github.com/goadesign/highbay/examples/incidents/gen/commander/agents/incident_commander/commander_mitigations"
	genagentspecs "github.com/goadesign/highbay/examples/incidents/gen/commander/agents/incident_commander/specs"
	correlatorclient "github.com/goadesign/highbay/examples/incidents/services/commander/clients/correlator"
	"github.com/goadesign/highbay/examples/incidents/services/commander/clients/deployctrl"
	incidentevents "github.com/goadesign/highbay/examples/incidents/services/commander/clients/incident_events"
	intakeclient "github.com/goadesign/highbay/examples/incidents/services/commander/clients/intake"
	"goa.design/goa-ai/runtime/agent"
	"goa.design/goa-ai/runtime/agent/api"
	"goa.design/goa-ai/runtime/agent/model"
	"goa.design/goa-ai/runtime/agent/planner"
	"goa.design/goa-ai/runtime/agent/run"
	"goa.design/goa-ai/runtime/agent/runtime"
	"goa.design/goa-ai/runtime/agent/tools"
)

type (
	// Service implements the generated commander gRPC service and hosts the
	// durable Incident Commander agent registration.
	Service struct {
		// deps holds the generated runtime and C4 client dependencies.
		deps Dependencies
		// agent starts and continues durable Incident Commander workflows.
		agent runtime.AgentClient

		// mu guards seq and runs.
		mu sync.Mutex
		// seq allocates unique run identifiers within this service process.
		seq int
		// runs tracks the latest triage and confirmation state per incident ID.
		runs map[string]*triageRun
	}

	// triageRun holds the correlation summary, pending confirmation token, and
	// latest mitigation outcome for one incident.
	triageRun struct {
		// runID is the suspended Goa-AI run ID awaiting confirmation.
		runID string
		// responderID is the authenticated responder who started triage.
		responderID string
		// confirmationID is the pending Goa-AI confirmation identifier.
		confirmationID string
		// suspectRelease is the canary release proposed for rollback.
		suspectRelease *string
		// changedFlag is the fallback feature flag key from correlation.
		changedFlag *string
		// status is the current mitigation state.
		status string
		// confirming prevents concurrent confirm_mitigation calls on one incident.
		confirming bool
		// executedOutcome records the result produced by ExecuteCanaryRollback.
		executedOutcome *gencommander.MitigationOutcome
	}

	// readErrorSpansArgs decodes the model-supplied arguments to read_error_spans.
	readErrorSpansArgs struct {
		// IncidentID identifies the incident whose error spans are requested.
		IncidentID string `json:"incident_id"`
		// Cursor is the optional pagination offset from a prior page.
		Cursor *string `json:"cursor,omitempty"`
	}

	// rollbackConfirmationPayload decodes the suspect_release field recorded on a
	// suspended execute_canary_rollback confirmation checkpoint.
	rollbackConfirmationPayload struct {
		// SuspectRelease is the canary release proposed by the agent.
		SuspectRelease string `json:"suspect_release"`
	}
)

const (
	// defaultModelID is the runtime model client name registered by cmd/commander.
	defaultModelID = "default"
	// responderLabel is the run label injected into tool payloads as responder_id.
	responderLabel = "responder_id"
	// readErrorSpansToolID identifies intake's bounded MCP telemetry tool.
	readErrorSpansToolID tools.Ident = "intake-telemetry.read_error_spans"

	// statusAwaitingConfirmation marks a triage run paused at human confirmation.
	statusAwaitingConfirmation = "awaiting_confirmation"
	// statusRolledBack marks a confirmed canary rollback executed via deployctrl.
	statusRolledBack = "rolled_back"
	// statusFlagPinned marks a rejected rollback mitigated by pinning the feature flag.
	statusFlagPinned = "flag_pinned"
	// statusRejected marks a triage run that ended without rollback or flag pin.
	statusRejected = "rejected"
)

// New registers the Incident Commander agent, its system prompt specification,
// and its toolset executors with deps.Runtime, then returns the gRPC service.
func New(ctx context.Context, deps Dependencies) (gencommander.Service, func() error, error) {
	if deps.Runtime == nil {
		return nil, nil, errors.New("commander requires an agent runtime")
	}
	if deps.Correlator == nil {
		return nil, nil, errors.New("commander requires a correlator client")
	}
	if deps.Deployctrl == nil {
		return nil, nil, errors.New("commander requires a deployctrl client")
	}
	if deps.IncidentEventsPublisher == nil {
		return nil, nil, errors.New("commander requires an incident_events publisher")
	}
	if deps.Intake == nil {
		return nil, nil, errors.New("commander requires an intake MCP client")
	}
	readSpansSpec, ok := genagentspecs.Spec(readErrorSpansToolID)
	if !ok {
		return nil, nil, fmt.Errorf("commander agent specs missing %q", readErrorSpansToolID)
	}

	svc := &Service{
		deps: deps,
		runs: make(map[string]*triageRun),
	}
	if err := genagent.RegisterIncidentCommanderAgent(ctx, deps.Runtime, genagent.IncidentCommanderAgentConfig{
		Planner: newPlanner(defaultModelID),
	}); err != nil {
		return nil, nil, fmt.Errorf("register incident-commander agent: %w", err)
	}

	mitigationsExec := genmitigations.NewIncidentCommanderCommanderMitigationsExec(
		genmitigations.WithExecuteCanaryRollback(func(ctx context.Context, args any) (any, error) {
			return svc.ExecuteCanaryRollback(ctx, args.(*gencommander.ExecuteCanaryRollbackPayload))
		}),
	)
	intakeExec := newIntakeTelemetryExecutor(deps.Intake, readSpansSpec)
	if err := genagent.RegisterUsedToolsets(ctx, deps.Runtime,
		genagent.WithCommanderMitigationsExecutor(mitigationsExec),
		genagent.WithIntakeTelemetryExecutor(intakeExec),
	); err != nil {
		return nil, nil, fmt.Errorf("register incident-commander toolsets: %w", err)
	}
	svc.agent = genagent.NewClient(deps.Runtime)
	return svc, func() error { return nil }, nil
}

// TriageIncident fetches the ready correlation bundle from correlator and runs
// the durable Incident Commander agent. When the agent proposes a canary
// rollback, Goa-AI pauses at Confirmation and TriageIncident returns
// status="awaiting_confirmation" without calling the Deploy Controller.
func (s *Service) TriageIncident(ctx context.Context, p *gencommander.TriageIncidentPayload) (*gencommander.MitigationOutcome, error) {
	bundle, err := s.deps.Correlator.GetCorrelation(ctx, &correlatorclient.GetCorrelationPayload{
		IncidentID: p.IncidentID,
	})
	if err != nil {
		var notFound *correlatorclient.NotFoundError
		if errors.As(err, &notFound) {
			return nil, gencommander.MakeNotFound(fmt.Errorf("incident %s has no correlation bundle", p.IncidentID))
		}
		return nil, fmt.Errorf("load correlation bundle for %s: %w", p.IncidentID, err)
	}
	if !bundle.Ready {
		return nil, fmt.Errorf("correlation bundle for incident %s is not ready yet", p.IncidentID)
	}

	runID := s.nextRunID("triage", p.IncidentID)
	promptText := buildTriagePrompt(bundle)
	messages := []*model.Message{
		{
			Role:  model.ConversationRoleUser,
			Parts: []model.Part{model.TextPart{Text: promptText}},
		},
	}
	if _, err := s.agent.OneShotRun(ctx, messages,
		runtime.WithRunID(runID),
		runtime.WithLabels(map[string]string{responderLabel: p.ResponderID}),
	); err != nil {
		return nil, fmt.Errorf("run incident-commander triage for %s: %w", p.IncidentID, err)
	}

	snap, err := s.deps.Runtime.GetRunSnapshot(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("snapshot triage run %s: %w", runID, err)
	}
	switch snap.Status {
	case run.StatusSuspended:
		suspension, err := s.deps.Runtime.LoadRunSuspension(ctx, runID)
		if err != nil {
			return nil, fmt.Errorf("load confirmation suspension for %s: %w", runID, err)
		}
		if len(suspension.Pending) != 1 || suspension.Pending[0].Kind != api.PendingInputKindConfirmation || suspension.Pending[0].Confirmation == nil {
			return nil, fmt.Errorf("triage run %s suspended for unexpected input", runID)
		}
		pending := suspension.Pending[0].Confirmation
		release := extractPendingRelease(pending.Payload, bundle.SuspectRelease)

		s.mu.Lock()
		s.runs[p.IncidentID] = &triageRun{
			runID:          runID,
			responderID:    p.ResponderID,
			confirmationID: pending.ID,
			suspectRelease: cloneString(release),
			changedFlag:    cloneString(bundle.ChangedFlag),
			status:         statusAwaitingConfirmation,
		}
		s.mu.Unlock()

		return &gencommander.MitigationOutcome{
			IncidentID: p.IncidentID,
			Status:     statusAwaitingConfirmation,
			Release:    release,
		}, nil

	case run.StatusCompleted:
		outcome := completedTriageOutcome(bundle, snap.LastAssistantMessage)
		s.mu.Lock()
		s.runs[p.IncidentID] = &triageRun{
			runID:          runID,
			responderID:    p.ResponderID,
			suspectRelease: cloneString(bundle.SuspectRelease),
			changedFlag:    cloneString(bundle.ChangedFlag),
			status:         outcome.Status,
		}
		s.mu.Unlock()
		if outcome.Status == statusFlagPinned {
			if _, err := s.deps.IncidentEventsPublisher.PublishMitigationCompleted(ctx, &incidentevents.MitigationCompletedEvent{
				IncidentID: p.IncidentID,
				Action:     "pin_feature_flag",
				Status:     statusFlagPinned,
			}); err != nil {
				return nil, fmt.Errorf("publish flag-pin mitigation for %s: %w", p.IncidentID, err)
			}
		}
		return outcome, nil

	default:
		return nil, fmt.Errorf("triage run %s ended with status %s", runID, snap.Status)
	}
}

// ConfirmMitigation delivers the on-call engineer's approval or rejection to a
// suspended triage run. Approval resumes the workflow so Goa-AI executes
// execute_canary_rollback; rejection resumes with the denied result and pins
// the changed feature flag without calling the Deploy Controller.
func (s *Service) ConfirmMitigation(ctx context.Context, p *gencommander.ConfirmMitigationPayload) (*gencommander.MitigationOutcome, error) {
	s.mu.Lock()
	rec, ok := s.runs[p.IncidentID]
	if !ok || rec.status != statusAwaitingConfirmation || rec.confirming {
		s.mu.Unlock()
		return nil, gencommander.MakeNotFound(fmt.Errorf("no confirmation is pending for incident %s", p.IncidentID))
	}
	rec.confirming = true
	rec.executedOutcome = nil
	predecessorRunID := rec.runID
	confirmationID := rec.confirmationID
	responderID := rec.responderID
	changedFlag := cloneString(rec.changedFlag)
	s.mu.Unlock()

	releaseConfirming := func() {
		s.mu.Lock()
		rec.confirming = false
		s.mu.Unlock()
	}

	nextRunID := s.nextRunID("confirm", p.IncidentID)
	prepared, err := s.agent.PrepareOneShotContinuation(
		ctx,
		predecessorRunID,
		nextRunID,
		"turn-"+nextRunID,
		&api.PendingInputResponse{
			Confirmation: &api.ConfirmationDecision{
				ID:          confirmationID,
				Approved:    p.Approved,
				RequestedBy: responderID,
			},
		},
		runtime.WorkflowOptions{},
	)
	if err != nil {
		releaseConfirming()
		return nil, fmt.Errorf("prepare confirmation continuation for %s: %w", p.IncidentID, err)
	}
	handle, err := s.agent.StartPrepared(ctx, prepared)
	if err != nil {
		releaseConfirming()
		return nil, fmt.Errorf("start confirmation continuation for %s: %w", p.IncidentID, err)
	}
	if _, err := handle.Wait(ctx); err != nil {
		releaseConfirming()
		return nil, fmt.Errorf("wait for confirmation continuation %s: %w", nextRunID, err)
	}
	snap, err := s.deps.Runtime.GetRunSnapshot(ctx, nextRunID)
	if err != nil {
		releaseConfirming()
		return nil, fmt.Errorf("snapshot confirmation run %s: %w", nextRunID, err)
	}
	if snap.Status != run.StatusCompleted {
		releaseConfirming()
		return nil, fmt.Errorf("confirmation run %s ended with status %s", nextRunID, snap.Status)
	}

	if p.Approved {
		s.mu.Lock()
		executed := rec.executedOutcome
		if executed != nil {
			rec.status = executed.Status
		}
		rec.confirming = false
		s.mu.Unlock()
		if executed == nil {
			return nil, fmt.Errorf("approved rollback for %s completed without executing deploy controller", p.IncidentID)
		}
		return executed, nil
	}

	status := statusRejected
	action := "rollback_rejected"
	var release *string
	if changedFlag != nil && *changedFlag != "" {
		status = statusFlagPinned
		action = "pin_feature_flag"
		release = changedFlag
	}
	if _, err := s.deps.IncidentEventsPublisher.PublishMitigationCompleted(ctx, &incidentevents.MitigationCompletedEvent{
		IncidentID: p.IncidentID,
		Action:     action,
		Status:     status,
	}); err != nil {
		releaseConfirming()
		return nil, fmt.Errorf("publish mitigation.completed for %s: %w", p.IncidentID, err)
	}

	s.mu.Lock()
	rec.status = status
	rec.confirming = false
	s.mu.Unlock()

	return &gencommander.MitigationOutcome{
		IncidentID: p.IncidentID,
		Status:     status,
		Release:    release,
	}, nil
}

// ExecuteCanaryRollback invokes the external Deploy Controller after human
// confirmation and broadcasts mitigation.completed on incident_events.
func (s *Service) ExecuteCanaryRollback(ctx context.Context, p *gencommander.ExecuteCanaryRollbackPayload) (*gencommander.MitigationOutcome, error) {
	result, err := s.deps.Deployctrl.ExecuteCanaryRollback(ctx, deployctrl.RollbackRequest{
		IncidentID:     p.IncidentID,
		ResponderID:    p.ResponderID,
		SuspectRelease: p.SuspectRelease,
	})
	if err != nil {
		return nil, fmt.Errorf("execute canary rollback for %s: %w", p.IncidentID, err)
	}
	status := result.Status
	if status == "" {
		status = statusRolledBack
	}
	release := result.Release
	if release == "" {
		release = p.SuspectRelease
	}
	if _, err := s.deps.IncidentEventsPublisher.PublishMitigationCompleted(ctx, &incidentevents.MitigationCompletedEvent{
		IncidentID: p.IncidentID,
		Action:     "canary_rollback",
		Status:     status,
	}); err != nil {
		return nil, fmt.Errorf("publish rollback mitigation.completed for %s: %w", p.IncidentID, err)
	}
	outcome := &gencommander.MitigationOutcome{
		IncidentID: p.IncidentID,
		Status:     status,
		Release:    &release,
	}
	s.mu.Lock()
	if rec, ok := s.runs[p.IncidentID]; ok {
		rec.executedOutcome = outcome
	}
	s.mu.Unlock()
	return outcome, nil
}

// nextRunID allocates a unique workflow run identifier for this process.
func (s *Service) nextRunID(prefix, incidentID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	return fmt.Sprintf("%s-%s-%d", prefix, incidentID, s.seq)
}

// newIntakeTelemetryExecutor executes intake-telemetry.read_error_spans over
// the generated intake MCP client while injecting responder_id from run labels
// and decoding the result through the agent's generated Result codec.
func newIntakeTelemetryExecutor(client intakeclient.Client, spec tools.ToolSpec) runtime.ToolCallExecutor {
	return runtime.ToolCallExecutorFunc(func(ctx context.Context, _ *runtime.ToolCallMeta, call *runtime.ToolCall) (*runtime.ToolExecutionResult, error) {
		if call == nil {
			return runtime.Executed(internalToolFailure("", errors.New("tool request is nil"))), nil
		}
		if call.Name != readErrorSpansToolID {
			return runtime.Executed(internalToolFailure(call.Name, fmt.Errorf("unknown tool %q", call.Name))), nil
		}
		responderID := strings.TrimSpace(call.Labels[responderLabel])
		if responderID == "" {
			return runtime.Executed(internalToolFailure(call.Name, errors.New("missing injected responder_id run label"))), nil
		}
		var args readErrorSpansArgs
		if err := json.Unmarshal(call.Payload, &args); err != nil {
			return runtime.Executed(invalidToolFailure(call.Name, fmt.Errorf("decode read_error_spans payload: %w", err))), nil
		}
		if strings.TrimSpace(args.IncidentID) == "" {
			return runtime.Executed(invalidToolFailure(call.Name, errors.New("incident_id is required"))), nil
		}
		page, err := client.ReadErrorSpans(ctx, &intakeclient.ReadErrorSpansPayload{
			ResponderID: responderID,
			IncidentID:  args.IncidentID,
			Cursor:      args.Cursor,
		})
		if err != nil {
			return runtime.Executed(internalToolFailure(call.Name, err)), nil
		}
		raw, err := json.Marshal(page)
		if err != nil {
			return runtime.Executed(internalToolFailure(call.Name, fmt.Errorf("encode read_error_spans result: %w", err))), nil
		}
		decoded, err := spec.Result.Codec.FromJSON(raw)
		if err != nil {
			return runtime.Executed(internalToolFailure(call.Name, fmt.Errorf("validate read_error_spans result: %w", err))), nil
		}
		total := page.Total
		return runtime.Executed(&planner.ToolResult{
			Name:   call.Name,
			Result: decoded,
			Bounds: &agent.Bounds{
				Returned:   page.Returned,
				Total:      &total,
				Truncated:  page.Truncated,
				NextCursor: page.NextCursor,
			},
		}), nil
	})
}

// buildTriagePrompt summarizes the correlation bundle for the agent's initial turn.
func buildTriagePrompt(bundle *correlatorclient.CorrelationBundle) string {
	suspect := "none"
	if bundle.SuspectRelease != nil && *bundle.SuspectRelease != "" {
		suspect = *bundle.SuspectRelease
	}
	flag := "none"
	if bundle.ChangedFlag != nil && *bundle.ChangedFlag != "" {
		flag = *bundle.ChangedFlag
	}
	return fmt.Sprintf(
		"Investigate incident %s. Correlation bundle: suspect_release=%s changed_flag=%s error_rate_pct=%.1f. "+
			"Inspect bounded error spans with read_error_spans before proposing any mitigation.",
		bundle.IncidentID, suspect, flag, bundle.ErrorRatePct,
	)
}

// extractPendingRelease reads the suspect release proposed on the suspended
// confirmation payload, falling back to the correlation bundle's release.
func extractPendingRelease(raw []byte, fallback *string) *string {
	if len(raw) > 0 {
		var payload rollbackConfirmationPayload
		if err := json.Unmarshal(raw, &payload); err == nil && payload.SuspectRelease != "" {
			rel := payload.SuspectRelease
			return &rel
		}
	}
	return cloneString(fallback)
}

// completedTriageOutcome maps a non-suspended completion into a MitigationOutcome.
func completedTriageOutcome(bundle *correlatorclient.CorrelationBundle, reply string) *gencommander.MitigationOutcome {
	lower := strings.ToLower(reply)
	if strings.Contains(lower, statusFlagPinned) && bundle.ChangedFlag != nil && *bundle.ChangedFlag != "" {
		return &gencommander.MitigationOutcome{
			IncidentID: bundle.IncidentID,
			Status:     statusFlagPinned,
			Release:    cloneString(bundle.ChangedFlag),
		}
	}
	return &gencommander.MitigationOutcome{
		IncidentID: bundle.IncidentID,
		Status:     statusRejected,
		Release:    cloneString(bundle.ChangedFlag),
	}
}

// internalToolFailure returns a non-recoverable tool failure for runtime errors.
func internalToolFailure(name tools.Ident, err error) *planner.ToolResult {
	return &planner.ToolResult{
		Name: name,
		Failure: &planner.ToolFailure{
			Kind:  planner.FailureInternal,
			Error: planner.ToolErrorFromError(err),
			Recovery: planner.RecoveryDirective{
				Action: planner.RecoveryFinish,
			},
		},
	}
}

// invalidToolFailure returns a validation tool failure prompting argument repair.
func invalidToolFailure(name tools.Ident, err error) *planner.ToolResult {
	return &planner.ToolResult{
		Name: name,
		Failure: &planner.ToolFailure{
			Kind:  planner.FailureInvalidCall,
			Error: planner.ToolErrorFromError(err),
			Recovery: planner.RecoveryDirective{
				Action: planner.RecoveryCorrectCall,
			},
		},
	}
}

// cloneString returns an independent copy of an optional string pointer.
func cloneString(v *string) *string {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}
