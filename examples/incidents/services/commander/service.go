// Package commander implements the single-replica Incident Commander internal
// gRPC service and wires the durable Incident Commander Goa-AI agent. All
// workflow runs, confirmation suspensions, authorization events, and tool
// outcomes live in Goa-AI's runtime run store (wired per process by
// cmd/commander), while downstream Deploy Controller calls carry payload-strict
// Idempotency-Key headers so retries converge without duplicate side effects.
package commander

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	gencommander "github.com/goadesign/highbay/examples/incidents/gen/commander"
	genagent "github.com/goadesign/highbay/examples/incidents/gen/commander/agents/incident_commander"
	genmitigations "github.com/goadesign/highbay/examples/incidents/gen/commander/agents/incident_commander/commander_mitigations"
	genagentspecs "github.com/goadesign/highbay/examples/incidents/gen/commander/agents/incident_commander/specs"
	genmitigationsspecs "github.com/goadesign/highbay/examples/incidents/gen/commander/toolsets/commander_mitigations"
	correlatorclient "github.com/goadesign/highbay/examples/incidents/services/commander/clients/correlator"
	"github.com/goadesign/highbay/examples/incidents/services/commander/clients/deployctrl"
	incidentevents "github.com/goadesign/highbay/examples/incidents/services/commander/clients/incident_events"
	intakeclient "github.com/goadesign/highbay/examples/incidents/services/commander/clients/intake"
	"goa.design/goa-ai/runtime/agent"
	"goa.design/goa-ai/runtime/agent/api"
	"goa.design/goa-ai/runtime/agent/hooks"
	"goa.design/goa-ai/runtime/agent/model"
	"goa.design/goa-ai/runtime/agent/planner"
	"goa.design/goa-ai/runtime/agent/run"
	"goa.design/goa-ai/runtime/agent/runtime"
	"goa.design/goa-ai/runtime/agent/session"
	"goa.design/goa-ai/runtime/agent/tools"
	mcpruntime "goa.design/goa-ai/runtime/mcp"
	goa "goa.design/goa/v3/pkg"
)

type (
	// Service implements the generated commander gRPC service and hosts the
	// durable Incident Commander agent registration for a single commander replica.
	Service struct {
		// deps holds the generated runtime and C4 client dependencies.
		deps Dependencies
		// agent starts and continues durable Incident Commander workflows.
		agent runtime.AgentClient

		// mu guards inflight.
		mu sync.Mutex
		// inflight holds incident IDs with an active in-progress RPC; entries are
		// removed as soon as the RPC returns so the map stays empty when idle.
		inflight map[string]struct{}
	}

	// rollbackConfirmationPayload decodes the suspect_release field recorded on a
	// suspended execute_canary_rollback confirmation checkpoint or tool call.
	rollbackConfirmationPayload struct {
		// ResponderID is the injected responder label when present on scheduled payloads.
		ResponderID string `json:"responder_id,omitempty"`
		// IncidentID is the incident targeted by the pending rollback tool call.
		IncidentID string `json:"incident_id"`
		// SuspectRelease is the canary release proposed by the agent.
		SuspectRelease string `json:"suspect_release"`
	}

	// telemetryLogResult reports whether read_error_spans failed internally
	// without ever succeeding during a completed triage run.
	telemetryLogResult struct {
		// failedErr is non-nil when read_error_spans recorded only FailureInternal results.
		failedErr error
	}

	// rollbackLogResult reports the tool outcome recorded for execute_canary_rollback
	// inside a confirmation continuation run.
	rollbackLogResult struct {
		// outcome holds the decoded MitigationOutcome when the tool call succeeded.
		outcome *gencommander.MitigationOutcome
		// toolErr holds the recorded tool failure when the tool call failed.
		toolErr error
	}
)

const (
	// defaultModelID is the runtime model client name registered by cmd/commander.
	defaultModelID = "default"
	// responderLabel is the run label injected into commander tool payloads as responder_id.
	responderLabel = "responder_id"
	// readErrorSpansToolID identifies intake's bounded MCP telemetry tool.
	readErrorSpansToolID tools.Ident = "intake-telemetry.read_error_spans"
	// executeRollbackToolID identifies commander's confirmed canary-rollback tool.
	executeRollbackToolID tools.Ident = "commander-mitigations.execute_canary_rollback"

	// statusAwaitingConfirmation marks a triage run paused at human confirmation.
	statusAwaitingConfirmation = "awaiting_confirmation"
	// statusRolledBack marks a confirmed canary rollback executed via deployctrl.
	statusRolledBack = "rolled_back"
	// statusFlagPinned marks an incident mitigated by pinning off the changed feature flag.
	statusFlagPinned = "flag_pinned"
	// statusNoActionNeeded marks a triage run completed with no rollback or flag pin.
	statusNoActionNeeded = "no_action_needed"

	// releaseGuardCancelReason marks a suspended triage run canceled by commander's release check.
	releaseGuardCancelReason = "rejected invalid or mismatched rollback proposal"
	// singleConfirmationCancelReason cancels any continuation that attempts a second suspension.
	singleConfirmationCancelReason = "single confirmation per incident"
	// maxTriageAttempts bounds fresh triage workflow starts after failed runs.
	maxTriageAttempts = 8

	// ioTimeout bounds each outbound gRPC, HTTP, or Pulse stream call.
	ioTimeout = 10 * time.Second
	// workflowWaitTimeout bounds server-owned triage and confirmation workflow waits
	// strictly above the agent's 2-minute TimeBudget.
	workflowWaitTimeout = 2*time.Minute + 30*time.Second
	// runEventPageSize bounds each ListRunEvents page read when inspecting run logs.
	runEventPageSize = 100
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
		deps:     deps,
		inflight: make(map[string]struct{}),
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
		genmitigations.WithInterceptors(svc.authorizeConfirmedRollback()),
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

// TriageIncident loads the ready correlation bundle from correlator and starts
// or converges durable AI triage for the incident under a server-owned context.
// Failed triage runs advance to a fresh attempt; completed or awaiting-confirmation
// runs converge idempotently (re-publishing no_mitigation if an earlier publish
// failed); mismatched rollback proposals cancel the suspension, publish
// no_mitigation, and return invalid_proposal; and concurrent or already-decided
// calls return conflict.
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
		return nil, gencommander.MakeNotReady(fmt.Errorf("correlation bundle for incident %s is not ready yet", p.IncidentID))
	}

	release, err := s.tryAcquireIncident(p.IncidentID)
	if err != nil {
		return nil, err
	}
	defer release()

	execCtx, cancelExec := context.WithTimeout(context.WithoutCancel(ctx), workflowWaitTimeout)
	defer cancelExec()

	var lastAttemptErr error
	for attempt := 1; attempt <= maxTriageAttempts; attempt++ {
		runID := triageAttemptRunID(p.IncidentID, attempt)
		justRan := false
		snap, snapErr := s.deps.Runtime.GetRunSnapshot(execCtx, runID)
		if errors.Is(snapErr, session.ErrRunNotFound) {
			justRan = true
			messages := []*model.Message{
				{
					Role:  model.ConversationRoleUser,
					Parts: []model.Part{model.TextPart{Text: buildTriagePrompt(bundle)}},
				},
			}
			if _, runErr := s.agent.OneShotRun(execCtx, messages,
				runtime.WithRunID(runID),
				runtime.WithLabels(map[string]string{responderLabel: p.ResponderID}),
			); runErr != nil {
				return nil, fmt.Errorf("run incident-commander triage for %s: %w", p.IncidentID, runErr)
			}
			snap, snapErr = s.deps.Runtime.GetRunSnapshot(execCtx, runID)
		}
		if snapErr != nil {
			return nil, fmt.Errorf("inspect triage run %s: %w", runID, snapErr)
		}
		if snap.Status == run.StatusFailed {
			lastAttemptErr = fmt.Errorf("triage run %s ended with status failed", runID)
			if justRan {
				return nil, lastAttemptErr
			}
			continue
		}
		if snap.Status == run.StatusCompleted {
			telRes, logErr := s.triageTelemetryFailureFromRunLog(execCtx, runID)
			if logErr != nil {
				return nil, logErr
			}
			if telRes.failedErr != nil {
				lastAttemptErr = telRes.failedErr
				if justRan {
					return nil, telRes.failedErr
				}
				continue
			}
		}
		return s.triageRunOutcome(execCtx, p.IncidentID, runID, snap.Status, bundle)
	}
	if lastAttemptErr != nil {
		return nil, lastAttemptErr
	}
	return nil, fmt.Errorf("triage for incident %s exceeded %d failed attempts", p.IncidentID, maxTriageAttempts)
}

// ConfirmMitigation delivers or converges the confirming engineer's approval or
// rejection on the incident's suspended triage run under a server-owned timeout.
// Retries with the same decision converge idempotently via Deploy Controller
// Idempotency-Key headers, while a second call with the opposite decision or an
// already-active operation on the incident is refused with conflict.
func (s *Service) ConfirmMitigation(ctx context.Context, p *gencommander.ConfirmMitigationPayload) (*gencommander.MitigationOutcome, error) {
	release, err := s.tryAcquireIncident(p.IncidentID)
	if err != nil {
		return nil, err
	}
	defer release()

	execCtx, cancelExec := context.WithTimeout(context.WithoutCancel(ctx), workflowWaitTimeout)
	defer cancelExec()

	corrCtx, cancelCorr := context.WithTimeout(execCtx, ioTimeout)
	bundle, corrErr := s.deps.Correlator.GetCorrelation(corrCtx, &correlatorclient.GetCorrelationPayload{
		IncidentID: p.IncidentID,
	})
	cancelCorr()
	if corrErr != nil {
		var notFound *correlatorclient.NotFoundError
		if errors.As(corrErr, &notFound) {
			return nil, gencommander.MakeNotFound(fmt.Errorf("no confirmation is pending for incident %s", p.IncidentID))
		}
		return nil, fmt.Errorf("load correlation bundle for confirmation on %s: %w", p.IncidentID, corrErr)
	}

	predecessorRunID, pendingRelease, found, err := s.findConfirmationTriageRun(execCtx, p.IncidentID, bundle)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, gencommander.MakeNotFound(fmt.Errorf("no confirmation is pending for incident %s", p.IncidentID))
	}

	nextRunID := confirmRunIDForTriage(predecessorRunID)
	justRanContinuation := false
	snap, snapErr := s.deps.Runtime.GetRunSnapshot(execCtx, nextRunID)
	if errors.Is(snapErr, session.ErrRunNotFound) {
		justRanContinuation = true
		suspension, suspErr := s.deps.Runtime.LoadRunSuspension(execCtx, predecessorRunID)
		if suspErr != nil {
			if errors.Is(suspErr, session.ErrRunNotFound) ||
				errors.Is(suspErr, session.ErrRunSuspensionNotFound) ||
				errors.Is(suspErr, runtime.ErrRunSuspensionNotReady) {
				return nil, gencommander.MakeNotFound(fmt.Errorf("no confirmation is pending for incident %s", p.IncidentID))
			}
			return nil, fmt.Errorf("load durable suspension for %s: %w", p.IncidentID, suspErr)
		}
		if len(suspension.Pending) != 1 || suspension.Pending[0].Kind != api.PendingInputKindConfirmation || suspension.Pending[0].Confirmation == nil {
			return nil, gencommander.MakeNotFound(fmt.Errorf("no confirmation suspension is active for incident %s", p.IncidentID))
		}
		pending := suspension.Pending[0].Confirmation
		rel, relErr := extractPendingRelease(p.IncidentID, pending.Payload)
		if relErr != nil {
			return nil, gencommander.MakeInvalidProposal(relErr)
		}
		pendingRelease = rel
		prepared, prepErr := s.agent.PrepareOneShotContinuation(
			execCtx,
			predecessorRunID,
			nextRunID,
			"turn-"+nextRunID,
			&api.PendingInputResponse{
				Confirmation: &api.ConfirmationDecision{
					ID:          pending.ID,
					Approved:    p.Approved,
					RequestedBy: p.ResponderID,
				},
			},
			runtime.WorkflowOptions{},
		)
		if prepErr != nil {
			if errors.Is(prepErr, runtime.ErrContinuationRejected) ||
				errors.Is(prepErr, session.ErrRunSuspensionNotFound) {
				return nil, gencommander.MakeNotFound(fmt.Errorf("no confirmation is pending for incident %s", p.IncidentID))
			}
			return nil, fmt.Errorf("prepare confirmation continuation for %s: %w", p.IncidentID, prepErr)
		}
		handle, startErr := s.agent.StartPrepared(execCtx, prepared)
		if startErr != nil {
			if errors.Is(startErr, session.ErrRunConflict) {
				return nil, gencommander.MakeNotFound(fmt.Errorf("no confirmation is pending for incident %s", p.IncidentID))
			}
			return nil, fmt.Errorf("start confirmation continuation for %s: %w", p.IncidentID, startErr)
		}
		if _, waitErr := handle.Wait(execCtx); waitErr != nil {
			return nil, fmt.Errorf("wait for confirmation continuation %s: %w", nextRunID, waitErr)
		}
		snap, snapErr = s.deps.Runtime.GetRunSnapshot(execCtx, nextRunID)
	}
	if snapErr != nil {
		return nil, fmt.Errorf("snapshot confirmation run %s: %w", nextRunID, snapErr)
	}
	if snap.Status == run.StatusSuspended {
		if cancelErr := s.deps.Runtime.CancelRun(execCtx, runtime.CancelRequest{
			RunID:  nextRunID,
			Reason: singleConfirmationCancelReason,
		}); cancelErr != nil {
			return nil, fmt.Errorf("cancel re-suspended confirmation run %s: %w", nextRunID, cancelErr)
		}
	}

	recordedApproved, approvedBy, err := s.decisionFromRunLog(execCtx, nextRunID)
	if err != nil {
		return nil, err
	}
	if recordedApproved != p.Approved {
		return nil, gencommander.MakeConflict(fmt.Errorf(
			"incident %s was already decided with approved=%t",
			p.IncidentID, recordedApproved,
		))
	}

	if p.Approved {
		rbLog, logErr := s.rollbackOutcomeFromRunLog(execCtx, nextRunID)
		if logErr != nil {
			return nil, logErr
		}
		outcome := rbLog.outcome
		if outcome == nil {
			if justRanContinuation && rbLog.toolErr != nil {
				return nil, rbLog.toolErr
			}
			outcome, err = s.ExecuteCanaryRollback(execCtx, &gencommander.ExecuteCanaryRollbackPayload{
				ResponderID:    approvedBy,
				IncidentID:     p.IncidentID,
				SuspectRelease: pendingRelease,
			})
			if err != nil {
				var se *goa.ServiceError
				if errors.As(err, &se) && se.GoaErrorName() == "invalid_proposal" {
					pubErr := s.publishTerminalEvent(execCtx, p.IncidentID, "no_mitigation", statusNoActionNeeded)
					if pubErr != nil {
						return nil, errors.Join(err, pubErr)
					}
				}
				return nil, err
			}
		}
		if err := s.publishTerminalEvent(execCtx, p.IncidentID, "canary_rollback", statusRolledBack); err != nil {
			return nil, err
		}
		return outcome, nil
	}

	status := statusNoActionNeeded
	action := "no_mitigation"
	var releasePtr *string
	if bundle.ChangedFlag != nil && *bundle.ChangedFlag != "" {
		pinCtx, cancelPin := context.WithTimeout(execCtx, ioTimeout)
		pinRes, pinErr := s.deps.Deployctrl.PinFeatureFlag(pinCtx, deployctrl.FlagPinRequest{
			IncidentID:  p.IncidentID,
			ResponderID: approvedBy,
			FlagKey:     *bundle.ChangedFlag,
		})
		cancelPin()
		if pinErr != nil {
			return nil, fmt.Errorf("pin feature flag after rejected rollback for %s: %w", p.IncidentID, pinErr)
		}
		pinnedFlag := pinRes.FlagKey
		status = statusFlagPinned
		action = "flag_kill_switch"
		releasePtr = &pinnedFlag
	}
	if err := s.publishTerminalEvent(execCtx, p.IncidentID, action, status); err != nil {
		return nil, err
	}
	return &gencommander.MitigationOutcome{
		IncidentID: p.IncidentID,
		Status:     status,
		Release:    releasePtr,
	}, nil
}

// ExecuteCanaryRollback verifies that p.SuspectRelease matches the authoritative
// correlation bundle from correlator before invoking the external Deploy
// Controller with an Idempotency-Key. Terminal event publication belongs
// exclusively to ConfirmMitigation.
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
		return nil, gencommander.MakeInvalidProposal(fmt.Errorf(
			"refusing canary rollback for %s: proposed release %q does not match correlated suspect release",
			p.IncidentID, p.SuspectRelease,
		))
	}

	result, err := s.deps.Deployctrl.ExecuteCanaryRollback(ioCtx, deployctrl.RollbackRequest{
		IncidentID:     p.IncidentID,
		ResponderID:    p.ResponderID,
		SuspectRelease: p.SuspectRelease,
	})
	if err != nil {
		return nil, fmt.Errorf("execute canary rollback for %s: %w", p.IncidentID, err)
	}
	release := result.Release
	return &gencommander.MitigationOutcome{
		IncidentID: p.IncidentID,
		Status:     statusRolledBack,
		Release:    &release,
	}, nil
}

// newIntakeTelemetryExecutor executes intake-telemetry.read_error_spans over
// the generated intake MCP client, validating payloads and results with the
// generated tool codecs and mapping all non-fault MCP tool execution errors to
// recoverable calls.
func newIntakeTelemetryExecutor(client intakeclient.Client, spec tools.ToolSpec) runtime.ToolCallExecutor {
	return runtime.ToolCallExecutorFunc(func(ctx context.Context, _ *runtime.ToolCallMeta, call *runtime.ToolCall) (*runtime.ToolExecutionResult, error) {
		if call == nil {
			return runtime.Executed(internalToolFailure("", errors.New("tool request is nil"))), nil
		}
		if call.Name != readErrorSpansToolID {
			return runtime.Executed(internalToolFailure(call.Name, fmt.Errorf("unknown tool %q", call.Name))), nil
		}
		if _, err := spec.Payload.Codec.FromJSON(call.Payload); err != nil {
			return runtime.Executed(invalidToolFailure(call.Name, fmt.Errorf("validate read_error_spans payload: %w", err))), nil
		}
		// C4 import isolation keeps gen/intake private to intake; unmarshal the
		// schema-validated JSON into commander's generated intake client payload.
		var args intakeclient.ReadErrorSpansPayload
		if err := json.Unmarshal(call.Payload, &args); err != nil {
			return runtime.Executed(invalidToolFailure(call.Name, fmt.Errorf("decode read_error_spans payload: %w", err))), nil
		}
		ioCtx, cancel := context.WithTimeout(ctx, ioTimeout)
		page, err := client.ReadErrorSpans(ioCtx, &args)
		cancel()
		if err != nil {
			var svcErr *goa.ServiceError
			var mcpErr *mcpruntime.ToolExecutionError
			if (errors.As(err, &svcErr) && !svcErr.Fault) || errors.As(err, &mcpErr) {
				return runtime.Executed(invalidToolFailure(call.Name, err)), nil
			}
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

// triageAttemptRunID derives an unambiguous Goa-AI run identifier encoding both
// the positive attempt number and exact incidentID ("triage/<attempt>/<incidentID>").
func triageAttemptRunID(incidentID string, attempt int) string {
	return "triage/" + strconv.Itoa(max(1, attempt)) + "/" + incidentID
}

// confirmRunIDForTriage derives the deterministic continuation run identifier
// paired with a suspended triage run ID ("confirm/<attempt>/<incidentID>").
func confirmRunIDForTriage(triageRunID string) string {
	if strings.HasPrefix(triageRunID, "confirm/") {
		return triageRunID
	}
	return "confirm/" + strings.TrimPrefix(triageRunID, "triage/")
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

// extractPendingRelease strictly decodes and validates the confirmation or tool
// payload recorded for execute_canary_rollback, enforcing exact incident_id match.
func extractPendingRelease(expectedIncidentID string, raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("confirmation payload is empty")
	}
	var payload rollbackConfirmationPayload
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		return "", fmt.Errorf("unmarshal confirmation payload: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return "", errors.New("confirmation payload contains trailing JSON tokens")
	}
	if payload.IncidentID != expectedIncidentID {
		return "", fmt.Errorf("confirmation incident_id %q does not match %q", payload.IncidentID, expectedIncidentID)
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

// tryAcquireIncident marks incidentID active without blocking, returning
// conflict when another RPC is already operating on incidentID and removing the
// entry on release so idle memory stays zero.
func (s *Service) tryAcquireIncident(incidentID string) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.inflight[incidentID]; busy {
		return nil, gencommander.MakeConflict(fmt.Errorf("incident %s already has an operation in progress", incidentID))
	}
	s.inflight[incidentID] = struct{}{}
	return func() {
		s.mu.Lock()
		delete(s.inflight, incidentID)
		s.mu.Unlock()
	}, nil
}

// triageRunOutcome converges an existing or newly completed triage run into its
// MitigationOutcome or declared error.
func (s *Service) triageRunOutcome(
	ctx context.Context,
	incidentID, runID string,
	status run.Status,
	bundle *correlatorclient.CorrelationBundle,
) (*gencommander.MitigationOutcome, error) {
	switch status {
	case run.StatusSuspended:
		nextRunID := confirmRunIDForTriage(runID)
		if _, confErr := s.deps.Runtime.GetRunSnapshot(ctx, nextRunID); confErr == nil {
			return nil, gencommander.MakeConflict(fmt.Errorf("incident %s has already been decided", incidentID))
		} else if !errors.Is(confErr, session.ErrRunNotFound) {
			return nil, fmt.Errorf("inspect confirmation state for %s: %w", incidentID, confErr)
		}
		if meta, mErr := s.deps.Runtime.Store.LoadRun(ctx, runID); mErr == nil {
			if _, closed := meta.SuspensionResolution.(session.RelinquishedSuspension); closed {
				if err := s.publishTerminalEvent(ctx, incidentID, "no_mitigation", statusNoActionNeeded); err != nil {
					return nil, err
				}
				return nil, gencommander.MakeInvalidProposal(fmt.Errorf(
					"triage run %s was canceled after an invalid rollback proposal",
					runID,
				))
			}
		}
		suspension, err := s.deps.Runtime.LoadRunSuspension(ctx, runID)
		if err != nil {
			return nil, fmt.Errorf("load confirmation suspension for %s: %w", runID, err)
		}
		if len(suspension.Pending) != 1 || suspension.Pending[0].Kind != api.PendingInputKindConfirmation || suspension.Pending[0].Confirmation == nil {
			msg := fmt.Sprintf("triage run %s suspended for unexpected input", runID)
			return nil, s.cancelSuspendedProposal(ctx, incidentID, runID, msg)
		}
		pending := suspension.Pending[0].Confirmation
		release, err := extractPendingRelease(incidentID, pending.Payload)
		if err != nil {
			msg := fmt.Sprintf("invalid confirmation payload for %s: %v", runID, err)
			return nil, s.cancelSuspendedProposal(ctx, incidentID, runID, msg)
		}
		if bundle.SuspectRelease == nil || *bundle.SuspectRelease == "" || *bundle.SuspectRelease != release {
			msg := fmt.Sprintf(
				"refusing rollback proposal for %s: proposed release %q does not match correlated suspect release",
				incidentID, release,
			)
			return nil, s.cancelSuspendedProposal(ctx, incidentID, runID, msg)
		}
		return &gencommander.MitigationOutcome{
			IncidentID: incidentID,
			Status:     statusAwaitingConfirmation,
			Release:    &release,
		}, nil

	case run.StatusCompleted:
		if err := s.publishTerminalEvent(ctx, incidentID, "no_mitigation", statusNoActionNeeded); err != nil {
			return nil, err
		}
		return &gencommander.MitigationOutcome{
			IncidentID: incidentID,
			Status:     statusNoActionNeeded,
		}, nil

	case run.StatusCanceled:
		if err := s.publishTerminalEvent(ctx, incidentID, "no_mitigation", statusNoActionNeeded); err != nil {
			return nil, err
		}
		return nil, gencommander.MakeInvalidProposal(fmt.Errorf(
			"triage run %s was canceled after an invalid rollback proposal",
			runID,
		))

	case run.StatusPending, run.StatusRunning:
		return nil, gencommander.MakeConflict(fmt.Errorf("triage run %s is still running", runID))

	default:
		return nil, fmt.Errorf("triage run %s ended with status %s", runID, status)
	}
}

// triageTelemetryFailureFromRunLog checks whether read_error_spans failed with
// an internal transport or server error without ever succeeding in runID, so
// TriageIncident never concludes no_action_needed when telemetry is unreachable.
func (s *Service) triageTelemetryFailureFromRunLog(ctx context.Context, runID string) (telemetryLogResult, error) {
	cursor := ""
	sawSuccess := false
	var internalErr error
	for {
		page, err := s.deps.Runtime.ListRunEvents(ctx, runID, cursor, runEventPageSize)
		if err != nil {
			return telemetryLogResult{}, fmt.Errorf("read triage run events for %s: %w", runID, err)
		}
		for _, rec := range page.Events {
			if rec == nil || rec.Type != hooks.ToolResultReceived {
				continue
			}
			ev, err := hooks.DecodeRunlogEvent(rec)
			if err != nil {
				return telemetryLogResult{}, fmt.Errorf("decode triage tool result in %s: %w", runID, err)
			}
			tr, ok := ev.(*hooks.ToolResultReceivedEvent)
			if !ok || tr.ToolName != readErrorSpansToolID {
				continue
			}
			if tr.Failure == nil {
				sawSuccess = true
				continue
			}
			if tr.Failure.Kind == planner.FailureInternal {
				msg := "read_error_spans failed"
				if tr.Failure.Error != nil && tr.Failure.Error.Message != "" {
					msg = tr.Failure.Error.Message
				}
				internalErr = fmt.Errorf("telemetry read failed in %s: %s", runID, msg)
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if !sawSuccess && internalErr != nil {
		return telemetryLogResult{failedErr: internalErr}, nil
	}
	return telemetryLogResult{}, nil
}

// findConfirmationTriageRun locates the suspended triage run for incidentID
// that holds a valid in-bounds confirmation proposal (either still awaiting
// confirmation or already continued into confirm/<attempt>/<incidentID>).
func (s *Service) findConfirmationTriageRun(
	ctx context.Context,
	incidentID string,
	bundle *correlatorclient.CorrelationBundle,
) (string, string, bool, error) {
	for attempt := 1; attempt <= maxTriageAttempts; attempt++ {
		runID := triageAttemptRunID(incidentID, attempt)
		snap, err := s.deps.Runtime.GetRunSnapshot(ctx, runID)
		if errors.Is(err, session.ErrRunNotFound) {
			return "", "", false, nil
		}
		if err != nil {
			return "", "", false, fmt.Errorf("inspect triage run %s: %w", runID, err)
		}
		if snap.Status == run.StatusFailed {
			continue
		}
		if snap.Status == run.StatusCompleted {
			telRes, logErr := s.triageTelemetryFailureFromRunLog(ctx, runID)
			if logErr != nil {
				return "", "", false, logErr
			}
			if telRes.failedErr != nil {
				continue
			}
			return "", "", false, nil
		}
		if snap.Status == run.StatusSuspended {
			if meta, mErr := s.deps.Runtime.Store.LoadRun(ctx, runID); mErr == nil {
				if _, closed := meta.SuspensionResolution.(session.RelinquishedSuspension); closed {
					return "", "", false, nil
				}
			}
			suspension, suspErr := s.deps.Runtime.LoadRunSuspension(ctx, runID)
			if suspErr != nil || len(suspension.Pending) != 1 || suspension.Pending[0].Confirmation == nil {
				return "", "", false, nil
			}
			rel, relErr := extractPendingRelease(incidentID, suspension.Pending[0].Confirmation.Payload)
			if relErr != nil {
				return "", "", false, nil
			}
			// If already continued into nextRunID, converge on it even if bundle later changed.
			nextRunID := confirmRunIDForTriage(runID)
			if _, confErr := s.deps.Runtime.GetRunSnapshot(ctx, nextRunID); confErr == nil {
				return runID, rel, true, nil
			}
			// Reject proposals that triage canceled via the release guard.
			if !bundle.Ready || bundle.SuspectRelease == nil || *bundle.SuspectRelease == "" || *bundle.SuspectRelease != rel {
				return "", "", false, nil
			}
			return runID, rel, true, nil
		}
		return "", "", false, nil
	}
	return "", "", false, nil
}

// authorizeConfirmedRollback overrides p.ResponderID with the confirming
// engineer's ApprovedBy identity recorded in Goa-AI's run event log for the
// runtime-owned meta.RunID and meta.ToolCallID.
func (s *Service) authorizeConfirmedRollback() genmitigations.ToolInterceptor {
	return genmitigations.ToolInterceptorFunc(func(ctx context.Context, payload any, meta *runtime.ToolCallMeta) error {
		p, ok := payload.(*gencommander.ExecuteCanaryRollbackPayload)
		if !ok {
			return fmt.Errorf("unexpected rollback payload type %T", payload)
		}
		if meta == nil || meta.RunID == "" || meta.ToolCallID == "" {
			return errors.New("rollback tool execution requires non-empty run_id and tool_call_id metadata")
		}
		approver, err := s.approvedResponderFromRunLog(ctx, confirmRunIDForTriage(meta.RunID), meta.ToolCallID)
		if err != nil {
			return err
		}
		p.ResponderID = approver
		return nil
	})
}

// approvedResponderFromRunLog reads Goa-AI's run event log for runID and returns
// the ApprovedBy identity from the ToolAuthorizationEvent matching toolCallID.
func (s *Service) approvedResponderFromRunLog(ctx context.Context, runID, toolCallID string) (string, error) {
	cursor := ""
	for {
		page, err := s.deps.Runtime.ListRunEvents(ctx, runID, cursor, runEventPageSize)
		if err != nil {
			return "", fmt.Errorf("read run events for %s: %w", runID, err)
		}
		for _, rec := range page.Events {
			if rec == nil || rec.Type != hooks.ToolAuthorization {
				continue
			}
			ev, err := hooks.DecodeRunlogEvent(rec)
			if err != nil {
				return "", fmt.Errorf("decode tool authorization event in %s: %w", runID, err)
			}
			auth, ok := ev.(*hooks.ToolAuthorizationEvent)
			if !ok || auth.ToolCallID != toolCallID {
				continue
			}
			if !auth.Approved || strings.TrimSpace(auth.ApprovedBy) == "" {
				return "", fmt.Errorf("tool call %s in run %s lacks an approved responder", toolCallID, runID)
			}
			return auth.ApprovedBy, nil
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return "", fmt.Errorf("no ToolAuthorizationEvent found for tool call %s in run %s", toolCallID, runID)
}

// decisionFromRunLog reads the recorded human confirmation decision (Approved
// and ApprovedBy) from continuation runID's event log.
func (s *Service) decisionFromRunLog(ctx context.Context, runID string) (bool, string, error) {
	cursor := ""
	for {
		page, err := s.deps.Runtime.ListRunEvents(ctx, runID, cursor, runEventPageSize)
		if err != nil {
			return false, "", fmt.Errorf("read confirmation events for %s: %w", runID, err)
		}
		for _, rec := range page.Events {
			if rec == nil || rec.Type != hooks.ToolAuthorization {
				continue
			}
			ev, err := hooks.DecodeRunlogEvent(rec)
			if err != nil {
				return false, "", fmt.Errorf("decode confirmation event in %s: %w", runID, err)
			}
			auth, ok := ev.(*hooks.ToolAuthorizationEvent)
			if !ok {
				continue
			}
			if strings.TrimSpace(auth.ApprovedBy) == "" {
				return false, "", fmt.Errorf("confirmation event in %s lacks approved_by responder", runID)
			}
			return auth.Approved, auth.ApprovedBy, nil
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return false, "", fmt.Errorf("no ToolAuthorizationEvent recorded in confirmation run %s", runID)
}

// rollbackOutcomeFromRunLog extracts the structured MitigationOutcome or tool
// failure produced by execute_canary_rollback from runID's event log.
func (s *Service) rollbackOutcomeFromRunLog(ctx context.Context, runID string) (rollbackLogResult, error) {
	codec := genmitigationsspecs.ExecuteCanaryRollbackResultCodec()
	cursor := ""
	for {
		page, err := s.deps.Runtime.ListRunEvents(ctx, runID, cursor, runEventPageSize)
		if err != nil {
			return rollbackLogResult{}, fmt.Errorf("read confirmation run events for %s: %w", runID, err)
		}
		for _, rec := range page.Events {
			if rec == nil || rec.Type != hooks.ToolResultReceived {
				continue
			}
			ev, err := hooks.DecodeRunlogEvent(rec)
			if err != nil {
				return rollbackLogResult{}, fmt.Errorf("decode tool result event in %s: %w", runID, err)
			}
			tr, ok := ev.(*hooks.ToolResultReceivedEvent)
			if !ok || tr.ToolName != executeRollbackToolID {
				continue
			}
			if tr.Failure != nil {
				msg := "tool failure"
				if tr.Failure.Error != nil && tr.Failure.Error.Message != "" {
					msg = tr.Failure.Error.Message
				}
				return rollbackLogResult{
					toolErr: fmt.Errorf("execute_canary_rollback failed in %s: %s", runID, msg),
				}, nil
			}
			decoded, err := codec.FromJSON(tr.ResultJSON)
			if err != nil {
				return rollbackLogResult{}, fmt.Errorf("decode execute_canary_rollback result in %s: %w", runID, err)
			}
			return rollbackLogResult{
				outcome: &gencommander.MitigationOutcome{
					IncidentID: decoded.IncidentID,
					Status:     decoded.Status,
					Release:    decoded.Release,
				},
			}, nil
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return rollbackLogResult{}, nil
}

// cancelSuspendedProposal cancels an invalid suspended triage run without
// invoking another model turn, publishes no_mitigation, and returns
// MakeInvalidProposal.
func (s *Service) cancelSuspendedProposal(ctx context.Context, incidentID, runID, message string) error {
	cancelErr := s.deps.Runtime.CancelRun(ctx, runtime.CancelRequest{
		RunID:  runID,
		Reason: releaseGuardCancelReason,
	})
	pubErr := s.publishTerminalEvent(ctx, incidentID, "no_mitigation", statusNoActionNeeded)
	if joined := errors.Join(cancelErr, pubErr); joined != nil {
		return fmt.Errorf("%s: %w", message, joined)
	}
	return gencommander.MakeInvalidProposal(errors.New(message))
}

// publishTerminalEvent emits one mitigation.completed event under a bounded timeout.
func (s *Service) publishTerminalEvent(ctx context.Context, incidentID, action, status string) error {
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ioTimeout)
	defer cancel()
	if _, err := s.deps.IncidentEventsPublisher.PublishMitigationCompleted(pubCtx, &incidentevents.MitigationCompletedEvent{
		IncidentID: incidentID,
		Action:     action,
		Status:     status,
	}); err != nil {
		return fmt.Errorf("publish mitigation.completed (%s) for %s: %w", status, incidentID, err)
	}
	return nil
}
