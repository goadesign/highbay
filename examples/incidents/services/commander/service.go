// Package commander implements the stateless Incident Commander internal gRPC
// service and wires the durable Incident Commander Goa-AI agent. All workflow,
// suspension, authorization, and tool-outcome state lives in Goa-AI's durable
// run store rather than process-local maps so multiple commander replicas share
// one source of truth.
package commander

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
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
	"goa.design/goa-ai/runtime/agent/engine"
	"goa.design/goa-ai/runtime/agent/hooks"
	"goa.design/goa-ai/runtime/agent/model"
	"goa.design/goa-ai/runtime/agent/planner"
	"goa.design/goa-ai/runtime/agent/run"
	"goa.design/goa-ai/runtime/agent/runtime"
	"goa.design/goa-ai/runtime/agent/session"
	"goa.design/goa-ai/runtime/agent/storage"
	"goa.design/goa-ai/runtime/agent/tools"
	mcpruntime "goa.design/goa-ai/runtime/mcp"
	goa "goa.design/goa/v3/pkg"
)

type (
	// Service implements the generated commander gRPC service and hosts the
	// durable Incident Commander agent registration without process-local run state.
	Service struct {
		// deps holds the generated runtime and C4 client dependencies.
		deps Dependencies
		// agent starts and continues durable Incident Commander workflows.
		agent runtime.AgentClient
	}

	// rollbackConfirmationPayload decodes the suspect_release field recorded on a
	// suspended execute_canary_rollback confirmation checkpoint.
	rollbackConfirmationPayload struct {
		// IncidentID is the incident targeted by the pending rollback tool call.
		IncidentID string `json:"incident_id"`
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

	svc := &Service{deps: deps}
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

// TriageIncident loads the ready correlation bundle from correlator and runs the
// durable Incident Commander agent once per incident under a server-owned context.
// When the agent proposes execute_canary_rollback, TriageIncident verifies that
// the proposed release matches correlator's suspect_release before exposing
// status="awaiting_confirmation"; mismatched proposals cancel the suspension,
// publish no_mitigation, and return an error so the incident never stalls.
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

	execCtx, cancelExec := context.WithTimeout(context.WithoutCancel(ctx), workflowWaitTimeout)
	defer cancelExec()

	runID := triageRunID(p.IncidentID)
	if _, snapErr := s.deps.Runtime.GetRunSnapshot(execCtx, runID); snapErr == nil {
		return nil, fmt.Errorf("triage has already run or is active for incident %s", p.IncidentID)
	} else if !errors.Is(snapErr, session.ErrRunNotFound) {
		return nil, fmt.Errorf("inspect existing triage state for %s: %w", p.IncidentID, snapErr)
	}

	promptText := buildTriagePrompt(bundle)
	messages := []*model.Message{
		{
			Role:  model.ConversationRoleUser,
			Parts: []model.Part{model.TextPart{Text: promptText}},
		},
	}
	if _, err := s.agent.OneShotRun(execCtx, messages,
		runtime.WithRunID(runID),
		runtime.WithLabels(map[string]string{responderLabel: p.ResponderID}),
	); err != nil {
		return nil, fmt.Errorf("run incident-commander triage for %s: %w", p.IncidentID, err)
	}

	snap, err := s.deps.Runtime.GetRunSnapshot(execCtx, runID)
	if err != nil {
		return nil, fmt.Errorf("snapshot triage run %s: %w", runID, err)
	}
	switch snap.Status {
	case run.StatusSuspended:
		suspension, err := s.deps.Runtime.LoadRunSuspension(execCtx, runID)
		if err != nil {
			return nil, fmt.Errorf("load confirmation suspension for %s: %w", runID, err)
		}
		if len(suspension.Pending) != 1 || suspension.Pending[0].Kind != api.PendingInputKindConfirmation || suspension.Pending[0].Confirmation == nil {
			return nil, s.rejectSuspendedProposal(execCtx, p.IncidentID, runID, "",
				fmt.Errorf("triage run %s suspended for unexpected input", runID))
		}
		pending := suspension.Pending[0].Confirmation
		release, err := extractPendingRelease(p.IncidentID, pending.Payload)
		if err != nil {
			return nil, s.rejectSuspendedProposal(execCtx, p.IncidentID, runID, pending.ID,
				fmt.Errorf("invalid confirmation payload for %s: %w", runID, err))
		}
		if bundle.SuspectRelease == nil || *bundle.SuspectRelease == "" || *bundle.SuspectRelease != release {
			return nil, s.rejectSuspendedProposal(execCtx, p.IncidentID, runID, pending.ID, fmt.Errorf(
				"refusing rollback proposal for %s: proposed release %q does not match correlated suspect release",
				p.IncidentID, release,
			))
		}
		return &gencommander.MitigationOutcome{
			IncidentID: p.IncidentID,
			Status:     statusAwaitingConfirmation,
			Release:    &release,
		}, nil

	case run.StatusCompleted:
		if err := s.publishTerminalEvent(execCtx, p.IncidentID, "no_mitigation", statusNoActionNeeded); err != nil {
			return nil, err
		}
		return &gencommander.MitigationOutcome{
			IncidentID: p.IncidentID,
			Status:     statusNoActionNeeded,
		}, nil

	default:
		return nil, fmt.Errorf("triage run %s ended with status %s", runID, snap.Status)
	}
}

// ConfirmMitigation delivers the confirming engineer's approval or rejection to
// the durable suspended triage run under a server-owned timeout. Approval
// resumes the workflow so Goa-AI records a ToolAuthorizationEvent with the
// confirming engineer's ResponderID and executes execute_canary_rollback;
// rejection resumes with the denied result and pins the correlated feature flag
// via the external Deploy Controller. Only ConfirmMitigation publishes the
// terminal mitigation.completed event once the continuation settles.
func (s *Service) ConfirmMitigation(ctx context.Context, p *gencommander.ConfirmMitigationPayload) (*gencommander.MitigationOutcome, error) {
	execCtx, cancelExec := context.WithTimeout(context.WithoutCancel(ctx), workflowWaitTimeout)
	defer cancelExec()

	predecessorRunID := triageRunID(p.IncidentID)
	suspension, err := s.deps.Runtime.LoadRunSuspension(execCtx, predecessorRunID)
	if err != nil {
		if errors.Is(err, session.ErrRunNotFound) ||
			errors.Is(err, session.ErrRunSuspensionNotFound) ||
			errors.Is(err, runtime.ErrRunSuspensionNotReady) {
			return nil, gencommander.MakeNotFound(fmt.Errorf("no confirmation is pending for incident %s", p.IncidentID))
		}
		return nil, fmt.Errorf("load durable suspension for %s: %w", p.IncidentID, err)
	}
	if len(suspension.Pending) != 1 || suspension.Pending[0].Kind != api.PendingInputKindConfirmation || suspension.Pending[0].Confirmation == nil {
		return nil, gencommander.MakeNotFound(fmt.Errorf("no confirmation suspension is active for incident %s", p.IncidentID))
	}
	confirmationID := suspension.Pending[0].Confirmation.ID
	nextRunID := confirmRunID(p.IncidentID)
	if _, snapErr := s.deps.Runtime.GetRunSnapshot(execCtx, nextRunID); snapErr == nil {
		return nil, gencommander.MakeNotFound(fmt.Errorf("confirmation for incident %s was already processed", p.IncidentID))
	} else if !errors.Is(snapErr, session.ErrRunNotFound) {
		return nil, fmt.Errorf("inspect confirmation run state for %s: %w", p.IncidentID, snapErr)
	}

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
		if errors.Is(err, runtime.ErrContinuationRejected) ||
			errors.Is(err, session.ErrRunSuspensionNotFound) ||
			errors.Is(err, storage.ErrSeedConflict) {
			return nil, gencommander.MakeNotFound(fmt.Errorf("confirmation for incident %s was already processed", p.IncidentID))
		}
		return nil, fmt.Errorf("prepare confirmation continuation for %s: %w", p.IncidentID, err)
	}
	handle, err := s.agent.StartPrepared(execCtx, prepared)
	if err != nil {
		if errors.Is(err, engine.ErrWorkflowCompleted) {
			return nil, gencommander.MakeNotFound(fmt.Errorf("confirmation for incident %s was already processed", p.IncidentID))
		}
		return nil, fmt.Errorf("start confirmation continuation for %s: %w", p.IncidentID, err)
	}
	if _, err := handle.Wait(execCtx); err != nil {
		if errors.Is(err, engine.ErrWorkflowCompleted) {
			return nil, gencommander.MakeNotFound(fmt.Errorf("confirmation for incident %s was already processed", p.IncidentID))
		}
		return nil, fmt.Errorf("wait for confirmation continuation %s: %w", nextRunID, err)
	}
	snap, err := s.deps.Runtime.GetRunSnapshot(execCtx, nextRunID)
	if err != nil {
		return nil, fmt.Errorf("snapshot confirmation run %s: %w", nextRunID, err)
	}
	if snap.Status != run.StatusCompleted {
		return nil, fmt.Errorf("confirmation run %s ended with status %s", nextRunID, snap.Status)
	}

	if p.Approved {
		outcome, err := s.rollbackOutcomeFromRunLog(execCtx, nextRunID)
		if err != nil {
			return nil, err
		}
		if outcome == nil {
			return nil, fmt.Errorf("approved rollback for %s completed without executing deploy controller", p.IncidentID)
		}
		if err := s.publishTerminalEvent(execCtx, p.IncidentID, "canary_rollback", statusRolledBack); err != nil {
			return nil, err
		}
		return outcome, nil
	}

	corrCtx, cancelCorr := context.WithTimeout(execCtx, ioTimeout)
	bundle, err := s.deps.Correlator.GetCorrelation(corrCtx, &correlatorclient.GetCorrelationPayload{
		IncidentID: p.IncidentID,
	})
	cancelCorr()
	if err != nil {
		return nil, fmt.Errorf("load correlation bundle on rejected rollback for %s: %w", p.IncidentID, err)
	}

	status := statusNoActionNeeded
	action := "no_mitigation"
	var release *string
	if bundle.ChangedFlag != nil && *bundle.ChangedFlag != "" {
		pinCtx, cancelPin := context.WithTimeout(execCtx, ioTimeout)
		pinRes, pinErr := s.deps.Deployctrl.PinFeatureFlag(pinCtx, deployctrl.FlagPinRequest{
			IncidentID:  p.IncidentID,
			ResponderID: p.ResponderID,
			FlagKey:     *bundle.ChangedFlag,
		})
		cancelPin()
		if pinErr != nil {
			return nil, fmt.Errorf("pin feature flag after rejected rollback for %s: %w", p.IncidentID, pinErr)
		}
		if pinRes.Status != statusFlagPinned || strings.TrimSpace(pinRes.FlagKey) == "" {
			return nil, fmt.Errorf(
				"deploy controller returned invalid flag-pin outcome for %s (status=%q, flag_key=%q)",
				p.IncidentID, pinRes.Status, pinRes.FlagKey,
			)
		}
		pinnedFlag := pinRes.FlagKey
		status = statusFlagPinned
		action = "flag_kill_switch"
		release = &pinnedFlag
	}
	if err := s.publishTerminalEvent(execCtx, p.IncidentID, action, status); err != nil {
		return nil, err
	}
	return &gencommander.MitigationOutcome{
		IncidentID: p.IncidentID,
		Status:     status,
		Release:    release,
	}, nil
}

// ExecuteCanaryRollback verifies that p.SuspectRelease matches the authoritative
// correlation bundle from correlator before invoking the external Deploy
// Controller. Terminal event publication belongs exclusively to ConfirmMitigation.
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
		return nil, fmt.Errorf(
			"refusing canary rollback for %s: proposed release %q does not match correlated suspect release",
			p.IncidentID, p.SuspectRelease,
		)
	}

	result, err := s.deps.Deployctrl.ExecuteCanaryRollback(ioCtx, deployctrl.RollbackRequest{
		IncidentID:     p.IncidentID,
		ResponderID:    p.ResponderID,
		SuspectRelease: p.SuspectRelease,
	})
	if err != nil {
		return nil, fmt.Errorf("execute canary rollback for %s: %w", p.IncidentID, err)
	}
	if result.Status != statusRolledBack || strings.TrimSpace(result.Release) == "" {
		return nil, fmt.Errorf(
			"deploy controller returned invalid rollback outcome for %s (status=%q, release=%q)",
			p.IncidentID, result.Status, result.Release,
		)
	}
	release := result.Release
	return &gencommander.MitigationOutcome{
		IncidentID: p.IncidentID,
		Status:     statusRolledBack,
		Release:    &release,
	}, nil
}

// authorizeConfirmedRollback overrides p.ResponderID with the confirming
// engineer's ApprovedBy identity recorded in Goa-AI's durable run event log,
// ensuring cross-replica attribution never falls back to the triager.
func (s *Service) authorizeConfirmedRollback() genmitigations.ToolInterceptor {
	return genmitigations.ToolInterceptorFunc(func(ctx context.Context, payload any, meta *runtime.ToolCallMeta) error {
		p, ok := payload.(*gencommander.ExecuteCanaryRollbackPayload)
		if !ok {
			return fmt.Errorf("unexpected rollback payload type %T", payload)
		}
		if meta == nil || meta.ToolCallID == "" {
			return errors.New("rollback tool execution requires non-empty tool_call_id metadata")
		}
		approver, err := s.approvedResponderFromRunLog(ctx, confirmRunID(p.IncidentID), meta.ToolCallID)
		if err != nil {
			return err
		}
		p.ResponderID = approver
		return nil
	})
}

// approvedResponderFromRunLog reads Goa-AI's durable run event log for runID and
// returns the ApprovedBy identity from the ToolAuthorizationEvent for toolCallID.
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
	return "", fmt.Errorf("no durable ToolAuthorizationEvent found for tool call %s in run %s", toolCallID, runID)
}

// rollbackOutcomeFromRunLog extracts the structured MitigationOutcome produced
// by execute_canary_rollback from nextRunID's durable run event log.
func (s *Service) rollbackOutcomeFromRunLog(ctx context.Context, runID string) (*gencommander.MitigationOutcome, error) {
	codec := genmitigationsspecs.ExecuteCanaryRollbackResultCodec()
	cursor := ""
	for {
		page, err := s.deps.Runtime.ListRunEvents(ctx, runID, cursor, runEventPageSize)
		if err != nil {
			return nil, fmt.Errorf("read confirmation run events for %s: %w", runID, err)
		}
		for _, rec := range page.Events {
			if rec == nil || rec.Type != hooks.ToolResultReceived {
				continue
			}
			ev, err := hooks.DecodeRunlogEvent(rec)
			if err != nil {
				return nil, fmt.Errorf("decode tool result event in %s: %w", runID, err)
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
				return nil, fmt.Errorf("execute_canary_rollback failed in %s: %s", runID, msg)
			}
			decoded, err := codec.FromJSON(tr.ResultJSON)
			if err != nil {
				return nil, fmt.Errorf("decode execute_canary_rollback result in %s: %w", runID, err)
			}
			return &gencommander.MitigationOutcome{
				IncidentID: decoded.IncidentID,
				Status:     decoded.Status,
				Release:    decoded.Release,
			}, nil
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return nil, nil
}

// rejectSuspendedProposal synchronously closes an invalid suspended triage run
// (denying its pending confirmation when confirmationID is present, or
// requesting cancellation otherwise) and publishes a terminal no_mitigation
// event so intake closes the incident timeline cleanly.
func (s *Service) rejectSuspendedProposal(ctx context.Context, incidentID, runID, confirmationID string, cause error) error {
	var closeErr error
	if confirmationID != "" {
		nextID := confirmRunID(incidentID)
		prepared, prepErr := s.agent.PrepareOneShotContinuation(
			ctx,
			runID,
			nextID,
			"turn-"+nextID,
			&api.PendingInputResponse{
				Confirmation: &api.ConfirmationDecision{
					ID:          confirmationID,
					Approved:    false,
					RequestedBy: "commander-release-guard",
				},
			},
			runtime.WorkflowOptions{},
		)
		if prepErr != nil {
			closeErr = prepErr
		} else if handle, startErr := s.agent.StartPrepared(ctx, prepared); startErr != nil {
			closeErr = startErr
		} else {
			_, closeErr = handle.Wait(ctx)
		}
	} else {
		closeErr = s.deps.Runtime.CancelRun(ctx, runtime.CancelRequest{
			RunID:  runID,
			Reason: "rejected invalid suspension",
		})
	}
	pubErr := s.publishTerminalEvent(ctx, incidentID, "no_mitigation", statusNoActionNeeded)
	return errors.Join(cause, closeErr, pubErr)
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

// newIntakeTelemetryExecutor executes intake-telemetry.read_error_spans over
// the generated intake MCP client, validating payloads and results with the
// generated tool codecs and mapping cursor validation errors to recoverable calls.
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
		var args intakeclient.ReadErrorSpansPayload
		if err := json.Unmarshal(call.Payload, &args); err != nil {
			return runtime.Executed(invalidToolFailure(call.Name, fmt.Errorf("decode read_error_spans payload: %w", err))), nil
		}
		if strings.TrimSpace(args.IncidentID) == "" {
			return runtime.Executed(invalidToolFailure(call.Name, errors.New("incident_id is required"))), nil
		}
		ioCtx, cancel := context.WithTimeout(ctx, ioTimeout)
		page, err := client.ReadErrorSpans(ioCtx, &args)
		cancel()
		if err != nil {
			var svcErr *goa.ServiceError
			var mcpErr *mcpruntime.ToolExecutionError
			if (errors.As(err, &svcErr) && svcErr.GoaErrorName() == "invalid_cursor") ||
				(errors.As(err, &mcpErr) && strings.Contains(mcpErr.Error(), "cursor")) {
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

// triageRunID derives the deterministic Goa-AI run identifier for an incident's initial triage.
func triageRunID(incidentID string) string {
	return "triage-" + incidentID
}

// confirmRunID derives the deterministic Goa-AI continuation run identifier for an incident's confirmation.
func confirmRunID(incidentID string) string {
	return "confirm-" + incidentID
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

// extractPendingRelease strictly decodes and validates the confirmation payload
// recorded on a suspended execute_canary_rollback checkpoint.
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
	if payload.IncidentID != "" && payload.IncidentID != expectedIncidentID {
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
