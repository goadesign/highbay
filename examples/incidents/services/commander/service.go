// Package commander implements the Incident Commander internal gRPC service and
// wires the durable Incident Commander Goa-AI agent. It reads correlation
// bundles from correlator over gRPC, reads bounded error spans from intake over
// MCP, executes feature-flag kill switches and human-confirmed canary rollbacks
// via the external Deploy Controller with injected responder identity, and
// publishes terminal mitigation.completed events on incident_events.
package commander

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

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
		// runs tracks the latest triage and pending confirmation state per incident ID.
		runs map[string]*triageRun
	}

	// triageRun holds the correlation summary, pending confirmation token, and
	// structured tool execution outcome for one serialized incident workflow.
	triageRun struct {
		// runID is the suspended Goa-AI run ID awaiting confirmation.
		runID string
		// confirmationID is the pending Goa-AI confirmation identifier.
		confirmationID string
		// suspectRelease is the canary release proposed for rollback.
		suspectRelease *string
		// changedFlag is the fallback feature flag key from correlation.
		changedFlag *string
		// status is the current mitigation state.
		status string
		// busy serializes active TriageIncident or ConfirmMitigation calls on one incident.
		busy bool
		// confirmResponder records the engineer who approved a pending confirmation.
		confirmResponder string
		// executedOutcome records the structured MitigationOutcome produced by a tool call.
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
	// responderLabel is the run label injected into commander tool payloads as responder_id.
	responderLabel = "responder_id"
	// readErrorSpansToolID identifies intake's bounded MCP telemetry tool.
	readErrorSpansToolID tools.Ident = "intake-telemetry.read_error_spans"

	// statusAwaitingConfirmation marks a triage run paused at human confirmation.
	statusAwaitingConfirmation = "awaiting_confirmation"
	// statusRolledBack marks a confirmed canary rollback executed via deployctrl.
	statusRolledBack = "rolled_back"
	// statusFlagPinned marks an incident mitigated by pinning off the changed feature flag.
	statusFlagPinned = "flag_pinned"
	// statusNoActionNeeded marks a triage run completed with no rollback or flag pin.
	statusNoActionNeeded = "no_action_needed"

	// ioTimeout bounds each outbound gRPC, HTTP, or Pulse stream call.
	ioTimeout = 10 * time.Second
	// confirmTimeout bounds detached server-owned completion of ConfirmMitigation.
	confirmTimeout = 30 * time.Second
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
		genmitigations.WithPinFeatureFlag(func(ctx context.Context, args any) (any, error) {
			return svc.PinFeatureFlag(ctx, args.(*gencommander.PinFeatureFlagPayload))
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
	corrCtx, cancelCorr := context.WithTimeout(ctx, ioTimeout)
	bundle, err := s.deps.Correlator.GetCorrelation(corrCtx, &correlatorclient.GetCorrelationPayload{
		IncidentID: p.IncidentID,
	})
	cancelCorr()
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

	s.mu.Lock()
	if existing, ok := s.runs[p.IncidentID]; ok && (existing.busy || existing.status == statusAwaitingConfirmation) {
		s.mu.Unlock()
		return nil, fmt.Errorf("triage is already active or awaiting confirmation for incident %s", p.IncidentID)
	}
	s.seq++
	runID := fmt.Sprintf("triage-%s-%d", p.IncidentID, s.seq)
	rec := &triageRun{
		runID:       runID,
		changedFlag: cloneString(bundle.ChangedFlag),
		busy:        true,
	}
	s.runs[p.IncidentID] = rec
	s.mu.Unlock()

	releaseBusy := func(deleteRun bool) {
		s.mu.Lock()
		rec.busy = false
		if deleteRun && s.runs[p.IncidentID] == rec {
			delete(s.runs, p.IncidentID)
		}
		s.mu.Unlock()
	}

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
		releaseBusy(true)
		return nil, fmt.Errorf("run incident-commander triage for %s: %w", p.IncidentID, err)
	}

	snap, err := s.deps.Runtime.GetRunSnapshot(ctx, runID)
	if err != nil {
		releaseBusy(true)
		return nil, fmt.Errorf("snapshot triage run %s: %w", runID, err)
	}
	switch snap.Status {
	case run.StatusSuspended:
		suspension, err := s.deps.Runtime.LoadRunSuspension(ctx, runID)
		if err != nil {
			releaseBusy(true)
			return nil, fmt.Errorf("load confirmation suspension for %s: %w", runID, err)
		}
		if len(suspension.Pending) != 1 || suspension.Pending[0].Kind != api.PendingInputKindConfirmation || suspension.Pending[0].Confirmation == nil {
			releaseBusy(true)
			return nil, fmt.Errorf("triage run %s suspended for unexpected input", runID)
		}
		pending := suspension.Pending[0].Confirmation
		release, err := extractPendingRelease(pending.Payload)
		if err != nil {
			releaseBusy(true)
			return nil, fmt.Errorf("decode confirmation payload for %s: %w", runID, err)
		}

		s.mu.Lock()
		rec.confirmationID = pending.ID
		rec.suspectRelease = &release
		rec.status = statusAwaitingConfirmation
		rec.busy = false
		s.mu.Unlock()

		return &gencommander.MitigationOutcome{
			IncidentID: p.IncidentID,
			Status:     statusAwaitingConfirmation,
			Release:    &release,
		}, nil

	case run.StatusCompleted:
		s.mu.Lock()
		executed := rec.executedOutcome
		s.mu.Unlock()

		if executed != nil {
			s.mu.Lock()
			rec.status = executed.Status
			rec.busy = false
			s.mu.Unlock()
			return executed, nil
		}

		pubCtx, cancelPub := context.WithTimeout(context.WithoutCancel(ctx), ioTimeout)
		_, pubErr := s.deps.IncidentEventsPublisher.PublishMitigationCompleted(pubCtx, &incidentevents.MitigationCompletedEvent{
			IncidentID: p.IncidentID,
			Action:     "no_mitigation",
			Status:     statusNoActionNeeded,
		})
		cancelPub()
		if pubErr != nil {
			releaseBusy(true)
			return nil, fmt.Errorf("publish no_mitigation completion for %s: %w", p.IncidentID, pubErr)
		}

		s.mu.Lock()
		rec.status = statusNoActionNeeded
		rec.busy = false
		s.mu.Unlock()
		return &gencommander.MitigationOutcome{
			IncidentID: p.IncidentID,
			Status:     statusNoActionNeeded,
		}, nil

	default:
		releaseBusy(true)
		return nil, fmt.Errorf("triage run %s ended with status %s", runID, snap.Status)
	}
}

// ConfirmMitigation delivers the confirming engineer's approval or rejection to
// a suspended triage run under a detached server-owned timeout. Approval
// resumes the workflow so Goa-AI executes execute_canary_rollback; rejection
// resumes with the denied result and pins the changed feature flag via the
// external Deploy Controller without executing a canary rollback.
func (s *Service) ConfirmMitigation(ctx context.Context, p *gencommander.ConfirmMitigationPayload) (*gencommander.MitigationOutcome, error) {
	s.mu.Lock()
	rec, ok := s.runs[p.IncidentID]
	if !ok || rec.status != statusAwaitingConfirmation || rec.busy {
		s.mu.Unlock()
		return nil, gencommander.MakeNotFound(fmt.Errorf("no confirmation is pending for incident %s", p.IncidentID))
	}
	rec.busy = true
	rec.executedOutcome = nil
	rec.confirmResponder = p.ResponderID
	s.seq++
	nextRunID := fmt.Sprintf("confirm-%s-%d", p.IncidentID, s.seq)
	predecessorRunID := rec.runID
	changedFlag := cloneString(rec.changedFlag)
	s.mu.Unlock()

	releaseBusy := func() {
		s.mu.Lock()
		rec.confirmResponder = ""
		rec.busy = false
		s.mu.Unlock()
	}

	execCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), confirmTimeout)
	defer cancel()

	suspension, err := s.deps.Runtime.LoadRunSuspension(execCtx, predecessorRunID)
	if err != nil {
		releaseBusy()
		return nil, fmt.Errorf("load durable suspension for %s: %w", p.IncidentID, err)
	}
	if len(suspension.Pending) != 1 || suspension.Pending[0].Kind != api.PendingInputKindConfirmation || suspension.Pending[0].Confirmation == nil {
		releaseBusy()
		return nil, gencommander.MakeNotFound(fmt.Errorf("no confirmation suspension is active for incident %s", p.IncidentID))
	}
	confirmationID := suspension.Pending[0].Confirmation.ID

	prepared, err := s.agent.PrepareOneShotContinuation(
		execCtx,
		predecessorRunID,
		nextRunID,
		"turn-"+nextRunID,
		&api.PendingInputResponse{
			Confirmation: &api.ConfirmationDecision{
				ID:          confirmationID,
				Approved:    p.Approved,
				RequestedBy: p.ResponderID,
			},
		},
		runtime.WorkflowOptions{},
	)
	if err != nil {
		releaseBusy()
		return nil, fmt.Errorf("prepare confirmation continuation for %s: %w", p.IncidentID, err)
	}
	handle, err := s.agent.StartPrepared(execCtx, prepared)
	if err != nil {
		releaseBusy()
		return nil, fmt.Errorf("start confirmation continuation for %s: %w", p.IncidentID, err)
	}
	if _, err := handle.Wait(execCtx); err != nil {
		releaseBusy()
		return nil, fmt.Errorf("wait for confirmation continuation %s: %w", nextRunID, err)
	}
	snap, err := s.deps.Runtime.GetRunSnapshot(execCtx, nextRunID)
	if err != nil {
		releaseBusy()
		return nil, fmt.Errorf("snapshot confirmation run %s: %w", nextRunID, err)
	}
	if snap.Status != run.StatusCompleted {
		releaseBusy()
		return nil, fmt.Errorf("confirmation run %s ended with status %s", nextRunID, snap.Status)
	}

	if p.Approved {
		s.mu.Lock()
		executed := rec.executedOutcome
		if executed != nil {
			rec.status = executed.Status
		}
		rec.confirmResponder = ""
		rec.busy = false
		s.mu.Unlock()
		if executed == nil {
			return nil, fmt.Errorf("approved rollback for %s completed without executing deploy controller", p.IncidentID)
		}
		return executed, nil
	}

	status := statusNoActionNeeded
	action := "no_mitigation"
	var release *string
	if changedFlag != nil && *changedFlag != "" {
		pinRes, err := s.deps.Deployctrl.PinFeatureFlag(execCtx, deployctrl.FlagPinRequest{
			IncidentID:  p.IncidentID,
			ResponderID: p.ResponderID,
			FlagKey:     *changedFlag,
		})
		if err != nil {
			releaseBusy()
			return nil, fmt.Errorf("pin feature flag after rejected rollback for %s: %w", p.IncidentID, err)
		}
		pinnedFlag := pinRes.FlagKey
		if pinnedFlag == "" {
			pinnedFlag = *changedFlag
		}
		status = statusFlagPinned
		action = "flag_kill_switch"
		release = &pinnedFlag
	}
	if _, err := s.deps.IncidentEventsPublisher.PublishMitigationCompleted(execCtx, &incidentevents.MitigationCompletedEvent{
		IncidentID: p.IncidentID,
		Action:     action,
		Status:     status,
	}); err != nil {
		releaseBusy()
		return nil, fmt.Errorf("publish mitigation.completed for %s: %w", p.IncidentID, err)
	}

	s.mu.Lock()
	rec.status = status
	rec.confirmResponder = ""
	rec.busy = false
	s.mu.Unlock()

	return &gencommander.MitigationOutcome{
		IncidentID: p.IncidentID,
		Status:     status,
		Release:    release,
	}, nil
}

// ExecuteCanaryRollback verifies that p.SuspectRelease matches the authoritative
// correlation bundle from correlator before invoking the external Deploy
// Controller and broadcasting mitigation.completed on incident_events.
func (s *Service) ExecuteCanaryRollback(ctx context.Context, p *gencommander.ExecuteCanaryRollbackPayload) (*gencommander.MitigationOutcome, error) {
	ioCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ioTimeout)
	defer cancel()

	bundle, err := s.deps.Correlator.GetCorrelation(ioCtx, &correlatorclient.GetCorrelationPayload{
		IncidentID: p.IncidentID,
	})
	if err != nil {
		return nil, fmt.Errorf("verify correlation before rollback for %s: %w", p.IncidentID, err)
	}
	if !bundle.Ready || bundle.SuspectRelease == nil || *bundle.SuspectRelease == "" || *bundle.SuspectRelease != p.SuspectRelease {
		return nil, fmt.Errorf("refusing canary rollback for %s: proposed release %q does not match correlated suspect release", p.IncidentID, p.SuspectRelease)
	}

	responder := s.effectiveResponder(p.IncidentID, p.ResponderID)
	result, err := s.deps.Deployctrl.ExecuteCanaryRollback(ioCtx, deployctrl.RollbackRequest{
		IncidentID:     p.IncidentID,
		ResponderID:    responder,
		SuspectRelease: p.SuspectRelease,
	})
	if err != nil {
		return nil, fmt.Errorf("execute canary rollback for %s: %w", p.IncidentID, err)
	}
	release := result.Release
	if release == "" {
		release = p.SuspectRelease
	}
	if _, err := s.deps.IncidentEventsPublisher.PublishMitigationCompleted(ioCtx, &incidentevents.MitigationCompletedEvent{
		IncidentID: p.IncidentID,
		Action:     "canary_rollback",
		Status:     statusRolledBack,
	}); err != nil {
		return nil, fmt.Errorf("publish rollback mitigation.completed for %s: %w", p.IncidentID, err)
	}
	outcome := &gencommander.MitigationOutcome{
		IncidentID: p.IncidentID,
		Status:     statusRolledBack,
		Release:    &release,
	}
	s.recordExecutedOutcome(p.IncidentID, outcome)
	return outcome, nil
}

// PinFeatureFlag verifies that p.FlagKey matches the correlated changed_flag
// before pinning the feature flag off in the external Deploy Controller and
// broadcasting mitigation.completed on incident_events.
func (s *Service) PinFeatureFlag(ctx context.Context, p *gencommander.PinFeatureFlagPayload) (*gencommander.MitigationOutcome, error) {
	ioCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ioTimeout)
	defer cancel()

	bundle, err := s.deps.Correlator.GetCorrelation(ioCtx, &correlatorclient.GetCorrelationPayload{
		IncidentID: p.IncidentID,
	})
	if err != nil {
		return nil, fmt.Errorf("verify correlation before flag pin for %s: %w", p.IncidentID, err)
	}
	if !bundle.Ready || bundle.ChangedFlag == nil || *bundle.ChangedFlag == "" || *bundle.ChangedFlag != p.FlagKey {
		return nil, fmt.Errorf("refusing feature-flag pin for %s: proposed flag %q does not match correlated changed_flag", p.IncidentID, p.FlagKey)
	}

	responder := s.effectiveResponder(p.IncidentID, p.ResponderID)
	result, err := s.deps.Deployctrl.PinFeatureFlag(ioCtx, deployctrl.FlagPinRequest{
		IncidentID:  p.IncidentID,
		ResponderID: responder,
		FlagKey:     p.FlagKey,
	})
	if err != nil {
		return nil, fmt.Errorf("pin feature flag for %s: %w", p.IncidentID, err)
	}
	flagKey := result.FlagKey
	if flagKey == "" {
		flagKey = p.FlagKey
	}
	if _, err := s.deps.IncidentEventsPublisher.PublishMitigationCompleted(ioCtx, &incidentevents.MitigationCompletedEvent{
		IncidentID: p.IncidentID,
		Action:     "flag_kill_switch",
		Status:     statusFlagPinned,
	}); err != nil {
		return nil, fmt.Errorf("publish flag-pin mitigation.completed for %s: %w", p.IncidentID, err)
	}
	outcome := &gencommander.MitigationOutcome{
		IncidentID: p.IncidentID,
		Status:     statusFlagPinned,
		Release:    &flagKey,
	}
	s.recordExecutedOutcome(p.IncidentID, outcome)
	return outcome, nil
}

// effectiveResponder returns the confirming engineer's responder ID during a
// ConfirmMitigation continuation, or injectedResponder otherwise.
func (s *Service) effectiveResponder(incidentID, injectedResponder string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runs != nil {
		if rec, ok := s.runs[incidentID]; ok && rec.confirmResponder != "" {
			return rec.confirmResponder
		}
	}
	return injectedResponder
}

// recordExecutedOutcome saves a structured tool outcome on the active incident run.
func (s *Service) recordExecutedOutcome(incidentID string, outcome *gencommander.MitigationOutcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runs != nil {
		if rec, ok := s.runs[incidentID]; ok {
			rec.executedOutcome = outcome
		}
	}
}

// newIntakeTelemetryExecutor executes intake-telemetry.read_error_spans over
// the generated intake MCP client and decodes the result through the agent's
// generated Result codec.
func newIntakeTelemetryExecutor(client intakeclient.Client, spec tools.ToolSpec) runtime.ToolCallExecutor {
	return runtime.ToolCallExecutorFunc(func(ctx context.Context, _ *runtime.ToolCallMeta, call *runtime.ToolCall) (*runtime.ToolExecutionResult, error) {
		if call == nil {
			return runtime.Executed(internalToolFailure("", errors.New("tool request is nil"))), nil
		}
		if call.Name != readErrorSpansToolID {
			return runtime.Executed(internalToolFailure(call.Name, fmt.Errorf("unknown tool %q", call.Name))), nil
		}
		var args readErrorSpansArgs
		if err := json.Unmarshal(call.Payload, &args); err != nil {
			return runtime.Executed(invalidToolFailure(call.Name, fmt.Errorf("decode read_error_spans payload: %w", err))), nil
		}
		if strings.TrimSpace(args.IncidentID) == "" {
			return runtime.Executed(invalidToolFailure(call.Name, errors.New("incident_id is required"))), nil
		}
		ioCtx, cancel := context.WithTimeout(ctx, ioTimeout)
		page, err := client.ReadErrorSpans(ioCtx, &intakeclient.ReadErrorSpansPayload{
			IncidentID: args.IncidentID,
			Cursor:     args.Cursor,
		})
		cancel()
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

// extractPendingRelease decodes and validates the suspect_release field recorded
// on a suspended execute_canary_rollback confirmation checkpoint.
func extractPendingRelease(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("confirmation payload is empty")
	}
	var payload rollbackConfirmationPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", fmt.Errorf("unmarshal confirmation payload: %w", err)
	}
	rel := strings.TrimSpace(payload.SuspectRelease)
	if rel == "" {
		return "", errors.New("confirmation payload is missing suspect_release")
	}
	return rel, nil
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
