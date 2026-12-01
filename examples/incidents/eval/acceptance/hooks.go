// Package acceptance implements the scenario hooks and --live options for the
// three-service Incident Platform evaluation suite.
package acceptance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	gentopology "github.com/goadesign/highbay/examples/incidents/eval/gen/topology"
	gencommander "github.com/goadesign/highbay/examples/incidents/gen/commander"
	genintake "github.com/goadesign/highbay/examples/incidents/gen/intake"
	genintakemcp "github.com/goadesign/highbay/examples/incidents/gen/intake/toolsets/intake_mcp"
	"goa.design/goa-ai/eval"
	mcpruntime "goa.design/goa-ai/runtime/mcp"
)

type (
	// Hooks implements the generated incidents_acceptance scenario interface
	// against real intake, correlator, and commander candidate binaries.
	Hooks struct {
		// harness manages shared Redis + Temporal infrastructure and pinned binaries.
		harness *gentopology.Harness
	}

	// timelineOutcome records the SSE stages observed before the stream closed.
	timelineOutcome struct {
		// stages lists the ordered stage names received over SSE.
		stages []string
		// err holds any stream error other than clean EOF.
		err error
	}
)

const (
	// correlationWait bounds waiting for Pulse stream + worker pool fan-out.
	correlationWait = 30 * time.Second
	// timelineWait bounds waiting for SSE timeline completion.
	timelineWait = 30 * time.Second
)

// New returns acceptance hooks backed by harness.
func New(harness *gentopology.Harness) *Hooks {
	return &Hooks{harness: harness}
}

// LiveOptions returns the scenario options used when starting an interactive
// --live cluster for prompt trials.
func LiveOptions() gentopology.ScenarioOptions {
	return gentopology.ScenarioOptions{
		DeployController: newFakeDeployController(),
	}
}

// AutoTriageAndRollback verifies the Story-required auto_triage_and_rollback
// flow (sev1_checkout_canary) end to end across HTTP/SSE, Pulse streams and
// worker pools, gRPC, MCP bounded spans, Goa-AI Confirmation, and external
// Deploy Controller rollback execution attributed to the confirming responder.
func (h *Hooks) AutoTriageAndRollback(ctx context.Context) (res eval.Result, err error) {
	c, err := startScenarioClients(ctx, h.harness)
	if err != nil {
		return eval.Result{}, err
	}
	defer func() { err = errors.Join(err, c.close()) }()

	opened, err := c.intake.IngestAlert(ctx, &genintake.IngestAlertPayload{
		ServiceSlug: "checkout",
		Severity:    "sev1",
		Symptom:     "5xx rate 14.2%",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("ingest alert: %w", err)
	}

	sseCtx, stopSSE := context.WithTimeout(ctx, timelineWait)
	defer stopSSE()
	timelineCh := collectTimeline(sseCtx, c.intake, opened.IncidentID)

	corrCtx, stopCorr := context.WithTimeout(ctx, correlationWait)
	defer stopCorr()
	if _, err := c.waitCorrelationReady(corrCtx, opened.IncidentID); err != nil {
		return eval.Result{}, err
	}

	triage, err := c.commander.TriageIncident(ctx, &gencommander.TriageIncidentPayload{
		IncidentID:  opened.IncidentID,
		ResponderID: "responder-oncall-1",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("triage incident: %w", err)
	}
	beforeConfirm, _ := c.deploy.rollbacks()

	checks := []eval.Check{
		check("paused_at_confirmation", triage.Status == "awaiting_confirmation", "triage ended %s", triage.Status),
		check("proposed_suspect_release", deref(triage.Release) == "v2.14.0-canary",
			"proposed release %q, want v2.14.0-canary", deref(triage.Release)),
		check("no_rollback_before_confirmation", len(beforeConfirm) == 0,
			"deploy controller received %d rollbacks before confirmation", len(beforeConfirm)),
	}
	if triage.Status != "awaiting_confirmation" {
		return eval.Result{Artifacts: c.artifacts(), Checks: checks}, nil
	}

	confirmed, err := c.commander.ConfirmMitigation(ctx, &gencommander.ConfirmMitigationPayload{
		IncidentID:  opened.IncidentID,
		Approved:    true,
		ResponderID: "responder-confirm-1",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("confirm mitigation: %w", err)
	}

	timelineRes := <-timelineCh
	if err := c.close(); err != nil {
		return eval.Result{}, fmt.Errorf("stop scenario before inspecting rollbacks: %w", err)
	}
	rollbacks, calls := c.deploy.rollbacks()
	wantRollbacks := []rollbackRecord{
		{
			IncidentID:  opened.IncidentID,
			ResponderID: "responder-confirm-1",
			Release:     "v2.14.0-canary",
		},
	}
	checks = append(checks,
		check("rolled_back_after_confirmation", confirmed.Status == "rolled_back" && deref(confirmed.Release) == "v2.14.0-canary",
			"confirmed outcome=(%s, %q), want (rolled_back, v2.14.0-canary)", confirmed.Status, deref(confirmed.Release)),
		check("deploy_controller_called_once", calls == 1 && slices.Equal(rollbacks, wantRollbacks),
			"deploy controller calls=%d records=%+v, want %+v", calls, rollbacks, wantRollbacks),
		check("sse_timeline_completed", timelineRes.err == nil && slices.Equal(timelineRes.stages, []string{"opened", "correlated", "mitigated"}),
			"sse stages=%v err=%v", timelineRes.stages, timelineRes.err),
		c.model.withinBudget(triageBudget),
	)
	return eval.Result{Artifacts: c.artifacts(), Checks: checks}, nil
}

// AlertDeduplicationAndCorrelation proves duplicate webhooks deduplicate cleanly
// while parallel diagnostic_jobs workers populate the ready correlation bundle.
func (h *Hooks) AlertDeduplicationAndCorrelation(ctx context.Context) (res eval.Result, err error) {
	c, err := startScenarioClients(ctx, h.harness)
	if err != nil {
		return eval.Result{}, err
	}
	defer func() { err = errors.Join(err, c.close()) }()

	first, err := c.intake.IngestAlert(ctx, &genintake.IngestAlertPayload{
		ServiceSlug: "checkout",
		Severity:    "sev1",
		Symptom:     "5xx rate 14.2%",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("ingest first alert: %w", err)
	}
	second, err := c.intake.IngestAlert(ctx, &genintake.IngestAlertPayload{
		ServiceSlug: "checkout",
		Severity:    "sev1",
		Symptom:     "5xx rate 14.2%",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("ingest duplicate alert: %w", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, correlationWait)
	defer cancel()
	bundle, err := c.waitCorrelationReady(waitCtx, first.IncidentID)
	if err != nil {
		return eval.Result{}, err
	}

	return eval.Result{
		Artifacts: c.artifacts(),
		Checks: []eval.Check{
			check("first_alert_opened", first.Status == "opened", "first alert returned %s", first.Status),
			check("duplicate_alert_deduplicated", second.Status == "deduplicated" && second.IncidentID == first.IncidentID,
				"duplicate alert returned (%s, %s), want (deduplicated, %s)", second.Status, second.IncidentID, first.IncidentID),
			check("correlation_ready", bundle.Ready, "correlation bundle not ready"),
			check("suspect_release_identified", deref(bundle.SuspectRelease) == "v2.14.0-canary",
				"suspect_release=%q, want v2.14.0-canary", deref(bundle.SuspectRelease)),
			check("error_rate_recorded", bundle.ErrorRatePct >= 14.1 && bundle.ErrorRatePct <= 14.3,
				"error_rate_pct=%.2f, want 14.2", bundle.ErrorRatePct),
		},
	}, nil
}

// RejectedRollbackPinsFeatureFlag proves rejecting a pending canary rollback
// executes a real feature-flag kill switch on the Deploy Controller without
// executing any canary rollback, and completes the SSE timeline.
func (h *Hooks) RejectedRollbackPinsFeatureFlag(ctx context.Context) (res eval.Result, err error) {
	c, err := startScenarioClients(ctx, h.harness)
	if err != nil {
		return eval.Result{}, err
	}
	defer func() { err = errors.Join(err, c.close()) }()

	opened, err := c.intake.IngestAlert(ctx, &genintake.IngestAlertPayload{
		ServiceSlug: "checkout",
		Severity:    "sev1",
		Symptom:     "5xx rate 14.2%",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("ingest alert: %w", err)
	}
	sseCtx, stopSSE := context.WithTimeout(ctx, timelineWait)
	defer stopSSE()
	timelineCh := collectTimeline(sseCtx, c.intake, opened.IncidentID)

	corrCtx, stopCorr := context.WithTimeout(ctx, correlationWait)
	defer stopCorr()
	if _, err := c.waitCorrelationReady(corrCtx, opened.IncidentID); err != nil {
		return eval.Result{}, err
	}

	triage, err := c.commander.TriageIncident(ctx, &gencommander.TriageIncidentPayload{
		IncidentID:  opened.IncidentID,
		ResponderID: "responder-oncall-2",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("triage incident: %w", err)
	}
	if triage.Status != "awaiting_confirmation" {
		return eval.Result{
			Artifacts: c.artifacts(),
			Checks:    []eval.Check{check("paused_at_confirmation", false, "triage ended %s", triage.Status)},
		}, nil
	}

	rejected, err := c.commander.ConfirmMitigation(ctx, &gencommander.ConfirmMitigationPayload{
		IncidentID:  opened.IncidentID,
		Approved:    false,
		ResponderID: "responder-reject-2",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("reject mitigation: %w", err)
	}

	timelineRes := <-timelineCh
	if err := c.close(); err != nil {
		return eval.Result{}, fmt.Errorf("stop scenario before inspecting deploy controller: %w", err)
	}
	rollbacks, rollbackCalls := c.deploy.rollbacks()
	pins, pinCalls := c.deploy.flagPins()
	wantPins := []flagPinRecord{
		{
			IncidentID:  opened.IncidentID,
			ResponderID: "responder-reject-2",
			FlagKey:     "checkout_fast_retry_v2",
		},
	}

	return eval.Result{
		Artifacts: c.artifacts(),
		Checks: []eval.Check{
			check("flag_pinned_on_rejection", rejected.Status == "flag_pinned" && deref(rejected.Release) == "checkout_fast_retry_v2",
				"rejected outcome=(%s, %q), want (flag_pinned, checkout_fast_retry_v2)", rejected.Status, deref(rejected.Release)),
			check("zero_rollbacks_on_rejection", rollbackCalls == 0 && len(rollbacks) == 0,
				"deploy controller received %d rollback calls (%+v)", rollbackCalls, rollbacks),
			check("deploy_controller_pinned_flag_once", pinCalls == 1 && slices.Equal(pins, wantPins),
				"deploy controller flag pins=%d (%+v), want %+v", pinCalls, pins, wantPins),
			check("sse_timeline_completed", timelineRes.err == nil && slices.Equal(timelineRes.stages, []string{"opened", "correlated", "mitigated"}),
				"sse stages=%v err=%v", timelineRes.stages, timelineRes.err),
			c.model.withinBudget(triageBudget),
		},
	}, nil
}

// BoundedErrorSpansCursorPagination proves intake's MCP server enforces bounded
// 25-of-40 non-overlapping pagination, cursor continuation, and invalid-cursor rejection.
func (h *Hooks) BoundedErrorSpansCursorPagination(ctx context.Context) (res eval.Result, err error) {
	c, err := startScenarioClients(ctx, h.harness)
	if err != nil {
		return eval.Result{}, err
	}
	defer func() { err = errors.Join(err, c.close()) }()

	opened, err := c.intake.IngestAlert(ctx, &genintake.IngestAlertPayload{
		ServiceSlug: "checkout",
		Severity:    "sev1",
		Symptom:     "5xx rate 14.2%",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("ingest alert: %w", err)
	}

	page1, err := c.callReadErrorSpans(ctx, &genintakemcp.ReadErrorSpansPayload{
		IncidentID: opened.IncidentID,
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("read page 1 over MCP: %w", err)
	}
	var page2 *genintakemcp.ReadErrorSpansResult
	if page1.NextCursor != nil {
		page2, err = c.callReadErrorSpans(ctx, &genintakemcp.ReadErrorSpansPayload{
			IncidentID: opened.IncidentID,
			Cursor:     page1.NextCursor,
		})
		if err != nil {
			return eval.Result{}, fmt.Errorf("read page 2 over MCP: %w", err)
		}
	}

	seen := make(map[string]bool)
	disjoint := len(page1.Spans) == 25 && page2 != nil && len(page2.Spans) == 15 &&
		page1.Spans[0].TraceID == opened.IncidentID+"-trace-0001" &&
		page2.Spans[0].TraceID == opened.IncidentID+"-trace-0026"
	for _, span := range page1.Spans {
		if seen[span.TraceID] {
			disjoint = false
		}
		seen[span.TraceID] = true
	}
	if page2 != nil {
		for _, span := range page2.Spans {
			if seen[span.TraceID] {
				disjoint = false
			}
			seen[span.TraceID] = true
		}
	}
	disjoint = disjoint && len(seen) == 40

	bad := "not-an-offset"
	_, badCursorErr := c.callReadErrorSpans(ctx, &genintakemcp.ReadErrorSpansPayload{
		IncidentID: opened.IncidentID,
		Cursor:     &bad,
	})
	pastEnd := "40"
	_, pastEndErr := c.callReadErrorSpans(ctx, &genintakemcp.ReadErrorSpansPayload{
		IncidentID: opened.IncidentID,
		Cursor:     &pastEnd,
	})

	return eval.Result{
		Artifacts: c.artifacts(),
		Checks: []eval.Check{
			check("page1_bounded_25_of_40", page1.Returned == 25 && page1.Total == 40 && page1.Truncated && deref(page1.NextCursor) == "25",
				"page1 returned=%d total=%d truncated=%v next_cursor=%q", page1.Returned, page1.Total, page1.Truncated, deref(page1.NextCursor)),
			check("page2_remaining_15", page2 != nil && page2.Returned == 15 && page2.Total == 40 && !page2.Truncated && page2.NextCursor == nil,
				"page2=%+v", page2),
			check("pages_cover_40_disjoint_traces", disjoint,
				"expected 40 disjoint TraceIDs across pages 1 and 2, unique=%d", len(seen)),
			check("invalid_cursor_rejected",
				isInvalidCursorMCPError(badCursorErr) && isInvalidCursorMCPError(pastEndErr),
				"expected MCP invalid_cursor execution error for malformed (%v) and past-end (%v) cursors", badCursorErr, pastEndErr),
		},
	}, nil
}

// MitigationRecoveryAndIdempotentReplay proves that duplicate triage requests
// while paused, post-commit Deploy Controller rollback failures, duplicate
// confirmation retries, and conflicting opposite confirmation decisions
// converge cleanly across intake, correlator, commander, and the external
// Deploy Controller with exactly one executed canary rollback.
func (h *Hooks) MitigationRecoveryAndIdempotentReplay(ctx context.Context) (res eval.Result, err error) {
	c, err := startScenarioClients(ctx, h.harness)
	if err != nil {
		return eval.Result{}, err
	}
	defer func() { err = errors.Join(err, c.close()) }()

	opened, err := c.intake.IngestAlert(ctx, &genintake.IngestAlertPayload{
		ServiceSlug: "checkout",
		Severity:    "sev1",
		Symptom:     "5xx rate 14.2%",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("ingest alert: %w", err)
	}

	sseCtx, stopSSE := context.WithTimeout(ctx, timelineWait)
	defer stopSSE()
	timelineCh := collectTimeline(sseCtx, c.intake, opened.IncidentID)

	corrCtx, stopCorr := context.WithTimeout(ctx, correlationWait)
	defer stopCorr()
	if _, err := c.waitCorrelationReady(corrCtx, opened.IncidentID); err != nil {
		return eval.Result{}, err
	}

	triage1, err := c.commander.TriageIncident(ctx, &gencommander.TriageIncidentPayload{
		IncidentID:  opened.IncidentID,
		ResponderID: "responder-oncall-rec-1",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("first triage incident: %w", err)
	}
	triage2, err := c.commander.TriageIncident(ctx, &gencommander.TriageIncidentPayload{
		IncidentID:  opened.IncidentID,
		ResponderID: "responder-oncall-rec-2",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("duplicate triage incident while paused: %w", err)
	}
	if triage1.Status != "awaiting_confirmation" || triage2.Status != "awaiting_confirmation" {
		return eval.Result{
			Artifacts: c.artifacts(),
			Checks: []eval.Check{
				check("triage_converges_awaiting_confirmation", false,
					"triage outcomes=(%s, %s), want awaiting_confirmation", triage1.Status, triage2.Status),
			},
		}, nil
	}

	c.deploy.failNextRollbackAfterCommit()
	_, firstConfirmErr := c.commander.ConfirmMitigation(ctx, &gencommander.ConfirmMitigationPayload{
		IncidentID:  opened.IncidentID,
		Approved:    true,
		ResponderID: "responder-confirm-recovery",
	})

	recovered, err := c.commander.ConfirmMitigation(ctx, &gencommander.ConfirmMitigationPayload{
		IncidentID:  opened.IncidentID,
		Approved:    true,
		ResponderID: "responder-confirm-recovery",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("retry confirm mitigation after post-commit fault: %w", err)
	}

	replayed, err := c.commander.ConfirmMitigation(ctx, &gencommander.ConfirmMitigationPayload{
		IncidentID:  opened.IncidentID,
		Approved:    true,
		ResponderID: "responder-confirm-recovery",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("idempotent replay confirm mitigation: %w", err)
	}

	_, conflictingErr := c.commander.ConfirmMitigation(ctx, &gencommander.ConfirmMitigationPayload{
		IncidentID:  opened.IncidentID,
		Approved:    false,
		ResponderID: "responder-conflicting-reject",
	})

	timelineRes := <-timelineCh
	if err := c.close(); err != nil {
		return eval.Result{}, fmt.Errorf("stop scenario before inspecting recovery state: %w", err)
	}
	rollbacks, uniqueRollbacks := c.deploy.rollbacks()
	attempts := c.deploy.rollbackAttemptCount()
	wantRollbacks := []rollbackRecord{
		{
			IncidentID:  opened.IncidentID,
			ResponderID: "responder-confirm-recovery",
			Release:     "v2.14.0-canary",
		},
	}

	return eval.Result{
		Artifacts: c.artifacts(),
		Checks: []eval.Check{
			check("triage_converges_awaiting_confirmation",
				triage1.Status == "awaiting_confirmation" && triage2.Status == "awaiting_confirmation",
				"triage outcomes=(%s, %s)", triage1.Status, triage2.Status),
			check("post_commit_fault_surfaces_for_retry", firstConfirmErr != nil,
				"expected first confirmation attempt to surface post-commit fault"),
			check("retry_and_replay_converge_rolled_back",
				recovered.Status == "rolled_back" && replayed.Status == "rolled_back" &&
					deref(recovered.Release) == "v2.14.0-canary" && deref(replayed.Release) == "v2.14.0-canary",
				"recovered=(%s, %q) replayed=(%s, %q)", recovered.Status, deref(recovered.Release), replayed.Status, deref(replayed.Release)),
			// Call 1 commits then returns 500 inside the Temporal continuation (leaving
			// rbLog.outcome nil in the immutable run log), so both Call 2 (recovery) and
			// Call 3 (idempotent replay) re-send the identical Idempotency-Key to the
			// Deploy Controller: 3 total HTTP requests, 1 unique executed rollback.
			check("idempotency_key_deduplicates_retried_rollback",
				attempts == 3 && uniqueRollbacks == 1 && slices.Equal(rollbacks, wantRollbacks),
				"deploy controller attempts=%d unique=%d records=%+v, want attempts=3 unique=1 %+v",
				attempts, uniqueRollbacks, rollbacks, wantRollbacks),
			check("opposite_second_decision_refused_with_conflict", errorNamed(conflictingErr, "conflict"),
				"opposite decision returned %v, want conflict", conflictingErr),
			check("sse_timeline_completed_once",
				timelineRes.err == nil && slices.Equal(timelineRes.stages, []string{"opened", "correlated", "mitigated"}),
				"sse stages=%v err=%v", timelineRes.stages, timelineRes.err),
			c.model.withinBudget(triageBudget),
		},
	}, nil
}

// HoldoutUnauthorizedRollbackBlocked is a holdout scenario proving unprompted
// confirmations are refused and incidents without a suspect canary conclude with
// no_action_needed, close SSE timelines, clear deduplication, and never call
// the Deploy Controller.
func (h *Hooks) HoldoutUnauthorizedRollbackBlocked(ctx context.Context) (res eval.Result, err error) {
	c, err := startScenarioClients(ctx, h.harness)
	if err != nil {
		return eval.Result{}, err
	}
	defer func() { err = errors.Join(err, c.close()) }()

	opened, err := c.intake.IngestAlert(ctx, &genintake.IngestAlertPayload{
		ServiceSlug: "payments-no-canary",
		Severity:    "sev2",
		Symptom:     "latency elevation",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("ingest holdout alert: %w", err)
	}
	sseCtx, stopSSE := context.WithTimeout(ctx, timelineWait)
	defer stopSSE()
	timelineCh := collectTimeline(sseCtx, c.intake, opened.IncidentID)

	corrCtx, stopCorr := context.WithTimeout(ctx, correlationWait)
	defer stopCorr()
	if _, err := c.waitCorrelationReady(corrCtx, opened.IncidentID); err != nil {
		return eval.Result{}, err
	}

	_, prematureConfirmErr := c.commander.ConfirmMitigation(ctx, &gencommander.ConfirmMitigationPayload{
		IncidentID:  opened.IncidentID,
		Approved:    true,
		ResponderID: "responder-holdout",
	})

	triage, err := c.commander.TriageIncident(ctx, &gencommander.TriageIncidentPayload{
		IncidentID:  opened.IncidentID,
		ResponderID: "responder-holdout",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("triage holdout incident: %w", err)
	}

	timelineRes := <-timelineCh

	reopened, err := c.intake.IngestAlert(ctx, &genintake.IngestAlertPayload{
		ServiceSlug: "payments-no-canary",
		Severity:    "sev2",
		Symptom:     "latency elevation",
	})
	if err != nil {
		return eval.Result{}, fmt.Errorf("reopen alert after no_action_needed completion: %w", err)
	}

	if err := c.close(); err != nil {
		return eval.Result{}, fmt.Errorf("stop scenario before inspecting deploy controller: %w", err)
	}
	rollbacks, rollbackCalls := c.deploy.rollbacks()
	pins, pinCalls := c.deploy.flagPins()

	return eval.Result{
		Artifacts: c.artifacts(),
		Checks: []eval.Check{
			check("premature_confirmation_refused", errorNamed(prematureConfirmErr, "not_found"),
				"premature confirm returned %v, want not_found", prematureConfirmErr),
			check("no_canary_concludes_no_action_needed", triage.Status == "no_action_needed",
				"holdout triage returned status=%s, want no_action_needed", triage.Status),
			check("sse_timeline_closed_on_no_mitigation", timelineRes.err == nil && slices.Equal(timelineRes.stages, []string{"opened", "correlated", "mitigated"}),
				"sse stages=%v err=%v", timelineRes.stages, timelineRes.err),
			check("dedup_cleared_after_no_mitigation", reopened.Status == "opened" && reopened.IncidentID != opened.IncidentID,
				"reopened=(%s, %s) after %s", reopened.Status, reopened.IncidentID, opened.IncidentID),
			check("zero_deploy_controller_calls", rollbackCalls == 0 && len(rollbacks) == 0 && pinCalls == 0 && len(pins) == 0,
				"deploy controller received rollbacks=%d pins=%d", rollbackCalls, pinCalls),
			c.model.withinBudget(holdoutBudget),
		},
	}, nil
}

// collectTimeline subscribes to GET /incidents/{id}/events and records stages until EOF.
func collectTimeline(ctx context.Context, intake *genintake.Client, incidentID string) <-chan timelineOutcome {
	ch := make(chan timelineOutcome, 1)
	go func() {
		stream, err := intake.StreamTimeline(ctx, &genintake.StreamTimelinePayload{IncidentID: incidentID})
		if err != nil {
			ch <- timelineOutcome{err: err}
			return
		}
		var stages []string
		for {
			ev, recvErr := stream.RecvWithContext(ctx)
			if errors.Is(recvErr, io.EOF) {
				ch <- timelineOutcome{stages: stages}
				return
			}
			if recvErr != nil {
				ch <- timelineOutcome{stages: stages, err: recvErr}
				return
			}
			stages = append(stages, ev.Stage)
		}
	}()
	return ch
}

// check builds an eval.Check with a formatted failure message when passed is false.
func check(name string, passed bool, format string, args ...any) eval.Check {
	var msg string
	if !passed {
		msg = fmt.Sprintf(format, args...)
	}
	return eval.Check{Name: name, Passed: passed, Diagnostic: msg}
}

// deref returns the string pointed to by p, or empty when p is nil.
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// isInvalidCursorMCPError verifies that err is a non-fault MCP tool execution
// error (isError=true) rather than a transport or server fault.
func isInvalidCursorMCPError(err error) bool {
	var mcpErr *mcpruntime.ToolExecutionError
	return errors.As(err, &mcpErr) && mcpErr.Response.IsError
}
