// This file implements the canonical 4-layer System Studio Agreement gate and
// StudioAgreementReadiness computation shared by GetStudioSnapshot and
// ConfirmIntent, including Day-2 multi-service Flow/Example coverage checks and
// one-time committed baseline evaluation at ProposeChange.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
)

// studioBaselineState classifies the design a proposal is compared against
// for Agreement. The state is fixed when the baseline is built and stored on
// the value; consumers never infer it from missing fields.
type studioBaselineState int

const (
	// baselineNone means no committed design exists (a new project): every
	// proposed service counts as affected.
	baselineNone studioBaselineState = iota
	// baselineEvaluated means the committed design evaluated successfully
	// (with or without complete Flows): evaluated services are compared.
	baselineEvaluated
	// baselineAuthored means the committed design's authored sources were
	// saved but its evaluation failed: changed authored files are compared
	// service by service.
	baselineAuthored
)

// baselineStateOf fixes the state of a baseline built from an evaluation and
// a saved authored design commit: an evaluation wins, then saved sources.
func baselineStateOf(evaluation *designeval.SystemEvaluation, designCommit string) studioBaselineState {
	switch {
	case evaluation != nil:
		return baselineEvaluated
	case designCommit != "":
		return baselineAuthored
	default:
		return baselineNone
	}
}

// studioBaseline is the design a proposal is compared against for Agreement.
type studioBaseline struct {
	// state classifies the baseline for service comparison (see
	// studioBaselineState); fixed at construction by baselineStateOf.
	state studioBaselineState
	// comparedWith identifies the baseline kind shown with the comparison.
	comparedWith string
	// projectCommit identifies the project baseline when it has a commit.
	projectCommit string
	// evaluation and designCommit supply the baseline's facts and authored files.
	evaluation   *designeval.SystemEvaluation
	designCommit string
	// recoversDroppedAgreement allows the same agreement to keep its identity
	// after a fresh evaluation against the project following a drop.
	recoversDroppedAgreement bool
}

// validateStudioAgreementGate enforces the 4-layer System Studio Agreement
// rules before ConfirmIntent adopts or confirms base: zero evaluation errors or
// diagnostics on declared Services, Containers, Docs, and finished Flows,
// new or updated evidence for changed service contracts and existing finished
// Flow evidence for specification-only changes, every
// Decision on finished Flows confirmed (or superseded by a later confirmed
// Decision), every non-stale landed Skeptic needs_decision finding dismissed or
// addressed by a confirmed Decision, and Skeptic review either finished or
// explicitly waived while pending/running.
func validateStudioAgreementGate(
	base storedRevision,
	decisions revisionDecisionAssessment,
	baseline studioBaseline,
	serviceChanges []designeval.ServiceChange,
	opState, opDiag string,
	waiveSkeptic bool,
) (string, error) {
	if base.systemEval == nil {
		if opState == storyRefreshStateFailed {
			msg := "system design evaluation failed; fix the design compilation errors and run refresh_story before confirming Agreement"
			if opDiag != "" {
				msg = fmt.Sprintf("system design evaluation failed: %s", opDiag)
			}
			return "", errors.New(msg)
		}
		if opState == storyRefreshStateRunning {
			return "", errors.New("system design evaluation is currently running; wait for it to finish before confirming Agreement")
		}
		if waiveSkeptic {
			return "", errors.New("waive_skeptic applies only to System Studio revisions with a pending or running Skeptic review")
		}
		return base.skepticStatus, nil
	}

	defaultStatus := skepticStatusDidNotRun
	if isCompleteStudioDraft(base.systemEval) {
		defaultStatus = skepticStatusPending
	}
	status := cmp.Or(base.skepticStatus, defaultStatus)
	switch status {
	case skepticStatusReviewed, skepticStatusSameModelFamily, skepticStatusDidNotRun,
		skepticStatusWaivedWhileRunning, skepticStatusPending, skepticStatusRunning:
	default:
		return "", fmt.Errorf("unknown skeptic_status %q", status)
	}

	refreshState, allDiagnostics := effectiveProposalRefreshState(
		base.systemEval,
		base.designCommit != "",
		opState,
		opDiag,
	)
	affected := affectedServiceKeys(baseline, base.systemEval, serviceChanges)
	allDiagnostics = studioPersonDiagnostics(allDiagnostics, affected, unfinishedFlowKeysOf(base.systemEval))
	readiness := computeStudioAgreementReadiness(
		base,
		decisions,
		baseline.evaluation,
		serviceChanges,
		refreshState,
		allDiagnostics,
		status,
		nil,
	)
	switch readiness.State {
	case "blocked":
		return "", errors.New(readiness.Blockers[0].Message)
	case "skeptic_running":
		if !waiveSkeptic {
			return "", errors.New(readiness.Blockers[0].Message)
		}
		return skepticStatusWaivedWhileRunning, nil
	case "ready":
		if waiveSkeptic && status != skepticStatusWaivedWhileRunning {
			return "", fmt.Errorf("Skeptic review already finished (%s); waive_skeptic applies only while Skeptic review is pending or running", status)
		}
		return status, nil
	default:
		return "", fmt.Errorf("unexpected StudioAgreementReadiness state %q", readiness.State)
	}
}

// effectiveProposalRefreshState merges a saved revision's SystemEvaluation
// outcome and diagnostics with any in-progress or failed workspace refresh_story
// operation so GetStudioSnapshot and ConfirmIntent evaluate identical state.
func effectiveProposalRefreshState(
	eval *designeval.SystemEvaluation,
	hasEvaluatedDesign bool,
	opState, opDiag string,
) (refreshState string, allDiagnostics []*genhighbay.StudioDesignDiagnostic) {
	refreshState = storyRefreshStateNone
	if eval != nil {
		refreshState = cmp.Or(eval.Outcome, storyRefreshStateSucceeded)
		allDiagnostics = slices.Clone(eval.Diagnostics)
	} else if hasEvaluatedDesign {
		refreshState = storyRefreshStateSucceeded
	}
	switch opState {
	case storyRefreshStateRunning:
		refreshState = storyRefreshStateRunning
	case storyRefreshStateFailed:
		refreshState = storyRefreshStateFailed
		if opDiag != "" {
			allDiagnostics = append(allDiagnostics, &genhighbay.StudioDesignDiagnostic{
				Code:    "compile_error",
				Message: opDiag,
			})
		}
	}
	return refreshState, allDiagnostics
}

// computeStudioAgreementReadiness computes the canonical StudioAgreementReadiness
// for a proposed revision, ordering blockers by priority: unfinished Design
// updates, user choices (decision, review_note), evaluation state (evaluation_failed,
// evaluation_running, evaluation_not_run), then team obligations (defect, diagnostic,
// missing_specification, missing_flow_or_example), and skeptic_running last
// only when no other blocker exists.
func computeStudioAgreementReadiness(
	base storedRevision,
	assessment revisionDecisionAssessment,
	baselineEval *designeval.SystemEvaluation,
	serviceChanges []designeval.ServiceChange,
	refreshState string,
	allDiagnostics []*genhighbay.StudioDesignDiagnostic,
	skepticStatus string,
	updateBlocker *genhighbay.StudioAgreementBlocker,
) *genhighbay.StudioAgreementReadiness {
	blockers := []*genhighbay.StudioAgreementBlocker{}
	if updateBlocker != nil {
		blockers = append(blockers, updateBlocker)
	}
	answersByKey := assessment.answers

	// 1. User decisions on finished Flows.
	var decisions []*genhighbay.StudioDecision
	if base.systemEval != nil {
		decisions = base.systemEval.Decisions
	}
	for _, dec := range decisions {
		if dec == nil || !assessment.blocks(dec) {
			continue
		}
		decKey := dec.Key
		ans := answersByKey[decKey]
		var msg string
		previous, deferred := assessment.standing[decKey].AsDecideInPredecessor()
		_, changed := assessment.standing[decKey].AsChangedCommitment()
		switch {
		case deferred:
			msg = fmt.Sprintf("decide %q in %s before confirming Agreement here", dec.Prompt, previous.Summary)
		case changed || ans != nil && ans.Status == decisionStatusOptionsUpdated:
			msg = fmt.Sprintf("decision %q no longer offers the commitment you accepted; choose again before Agreement", dec.Key)
		case ans == nil:
			msg = fmt.Sprintf("decision %q (%s) has no recorded answer; choose an option before confirming Agreement", dec.Key, dec.Prompt)
		case ans.Status == decisionStatusSuperseded:
			msg = fmt.Sprintf("decision %q has an implementation change (%s) that needs verification before Agreement", dec.Key, cmp.Or(derefStr(ans.SupersededBy), "updated draft"))
		case ans.Status == decisionStatusDraft:
			msg = fmt.Sprintf("decision %q selected exploratory draft option %q; ask your Architect to model its concrete contract/C4 effect and revise the change before confirming Agreement", dec.Key, ans.Answer)
		default:
			msg = fmt.Sprintf("decision %q answer %q is still waiting on the Architect (%s); revise and verify the draft before confirming Agreement", dec.Key, ans.Answer, ans.Status)
		}
		blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
			Kind:      "decision",
			TargetKey: &decKey,
			Message:   msg,
		})
	}
	for _, removal := range assessment.removals {
		message := fmt.Sprintf("the draft removed %q; confirm removal or keep the earlier choice before Agreement", removal.Prompt)
		if source, deferred := removal.Assessment.Standing.AsDecideInPredecessor(); deferred {
			message = fmt.Sprintf("review the removal of %q in %s before confirming Agreement here", removal.Prompt, source.Summary)
		}
		blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
			Kind: "decision", TargetKey: &removal.DecisionKey,
			Message: message,
		})
	}

	// 2. Keep unresolved user choices separate from repairs the team owes.
	findings := cloneSkepticFindings(base.skepticFindings)
	if base.systemEval != nil {
		linkSkepticFindingsToDecisions(findings, base.systemEval.Decisions)
	}
	for _, f := range unresolvedDecisionFindings(findings, answersByKey) {
		fid := f.ID
		blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
			Kind:      "review_note",
			TargetKey: &fid,
			Message: fmt.Sprintf(
				"Skeptic finding %q (%s) requires a decision before Agreement. Ask the Architect to link a Decision, then answer it.",
				f.ID, f.Title,
			),
		})
	}

	// 3 & 4. Evaluation failed or not yet completed.
	evalFailed := refreshState == storyRefreshStateFailed ||
		(base.systemEval != nil && base.systemEval.Outcome == designeval.OutcomeFailed)
	evalNotRun := !evalFailed &&
		(refreshState == storyRefreshStateNone || refreshState == storyRefreshStateRunning)
	switch {
	case evalFailed:
		msg := "system design evaluation failed; fix the design compilation errors and run refresh_story before confirming Agreement"
		for _, d := range allDiagnostics {
			if d != nil && d.Code == "compile_error" && d.Message != "" {
				msg = fmt.Sprintf("system design evaluation failed: %s", d.Message)
				break
			}
		}
		blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
			Kind:    "evaluation_failed",
			Message: msg,
		})
	case evalNotRun:
		kind := "evaluation_not_run"
		msg := "system design has not been evaluated yet; run refresh_story before confirming Agreement"
		if refreshState == storyRefreshStateRunning {
			kind = "evaluation_running"
			msg = "system design evaluation is currently running; wait for it to finish before confirming Agreement"
		}
		blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
			Kind:    kind,
			Message: msg,
		})
	}

	// A review waiver only applies to pending review. A filed defect requires a passed recheck.
	for _, finding := range findings {
		if openDefect(finding) {
			blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
				Kind:      "defect",
				TargetKey: &finding.ID,
				Message:   fmt.Sprintf("The Architect must repair %q and the Skeptic must pass its recheck before Agreement.", finding.Title),
			})
		}
	}

	// 5 & 6. Person-visible system design diagnostics and missing service
	// specifications. Callers pass diagnostics already filtered by
	// studioPersonDiagnostics, which owns the unfinished-Flow exemption.
	if base.systemEval != nil && !evalFailed && !evalNotRun {
		var diagBlockers, nameBlockers, specBlockers []*genhighbay.StudioDesignDiagnostic
		for _, d := range allDiagnostics {
			if d == nil || d.Code == "compile_error" {
				continue
			}
			switch d.Code {
			case "missing_service_doc":
				specBlockers = append(specBlockers, d)
			case "client_package_name":
				nameBlockers = append(nameBlockers, d)
			default:
				diagBlockers = append(diagBlockers, d)
			}
		}
		for _, d := range diagBlockers {
			var target *string
			if d.TargetKey != nil {
				t := *d.TargetKey
				target = &t
			}
			// The person reads who acts, not the diagnostic code or raw
			// message: those stay with the Architect's evaluation. A service
			// the diagnostic targets is named when the design knows it.
			message := "The Architect is fixing a design check before Agreement."
			serviceName := ""
			for _, service := range base.systemEval.ServiceContracts {
				if service.ServiceKey == derefStr(target) {
					serviceName = service.Title
					break
				}
			}
			switch {
			case d.Code == "service_location":
				message = fmt.Sprintf("The Architect needs to confirm where %s runs before Agreement.", cmp.Or(serviceName, "this service"))
			case serviceName != "":
				message = fmt.Sprintf("The Architect is fixing a design check for %s before Agreement.", serviceName)
			}
			blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
				Kind: "diagnostic", TargetKey: target, Message: message,
			})
		}
		for _, d := range nameBlockers {
			var target *string
			if d.TargetKey != nil {
				t := *d.TargetKey
				target = &t
			}
			// The predicate already rewrote this message for the person from
			// the diagnostic's structured fields.
			blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
				Kind:      "diagnostic",
				TargetKey: target,
				Message:   d.Message,
			})
		}
		for _, d := range specBlockers {
			var target *string
			if d.TargetKey != nil {
				t := *d.TargetKey
				target = &t
			}
			blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
				Kind:      "missing_specification",
				TargetKey: target,
				Message:   d.Message,
			})
		}

		// 7. Finished Flow / Day-2 service Example requirement.
		if err := checkStudioFlowOrExampleChange(baselineEval, base.systemEval, serviceChanges); err != nil {
			blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
				Kind:    "missing_flow_or_example",
				Message: err.Error(),
			})
		}
	}

	if len(blockers) > 0 {
		return &genhighbay.StudioAgreementReadiness{
			State:    "blocked",
			Blockers: blockers,
		}
	}

	// 8. Skeptic review running (only when nothing else blocks Agreement).
	if base.systemEval != nil && (skepticStatus == skepticStatusPending || skepticStatus == skepticStatusRunning) {
		return &genhighbay.StudioAgreementReadiness{
			State: "skeptic_running",
			Blockers: []*genhighbay.StudioAgreementBlocker{
				{
					Kind:    "skeptic_running",
					Message: "Skeptic review is still pending or running; wait for submit_design_review or set waive_skeptic=true (Agree without review)",
				},
			},
		}
	}

	return &genhighbay.StudioAgreementReadiness{
		State:    "ready",
		Blockers: []*genhighbay.StudioAgreementBlocker{},
	}
}

// isExemptUnfinishedFlowDiagnostic reports whether d is an unbound Story draft
// note scoped via flow_key to an unfinished Flow (exempt from blocking
// Agreement on finished Flows without colliding with service/C4 target_keys).
func isExemptUnfinishedFlowDiagnostic(
	d *genhighbay.StudioDesignDiagnostic,
	unfinishedFlows map[string]bool,
) bool {
	if d.Code != "unresolved_key" && d.Code != "missing_c4_edge" {
		return false
	}
	return d.FlowKey != nil && unfinishedFlows[*d.FlowKey]
}

// hasNonExemptStudioDiagnostics reports whether sysEval carries any diagnostic
// other than unfinished-flow unresolved_key or missing_c4_edge notes.
func hasNonExemptStudioDiagnostics(sysEval *designeval.SystemEvaluation) bool {
	if sysEval == nil || len(sysEval.Diagnostics) == 0 {
		return false
	}
	unfinishedFlows := uniqueUnfinishedFlowKeys(sysEval.Flows)
	for _, d := range sysEval.Diagnostics {
		if d != nil && !isExemptUnfinishedFlowDiagnostic(d, unfinishedFlows) {
			return true
		}
	}
	return false
}

// isDecisionResolvedForAgreement reports whether ans satisfies Agreement:
// either confirmed directly or superseded by a later Decision that is itself
// resolved for Agreement (without cycles).
func isDecisionResolvedForAgreement(
	ans *genhighbay.DecisionAnswerState,
	answersByKey map[string]*genhighbay.DecisionAnswerState,
) bool {
	seen := map[string]bool{}
	for cur := ans; cur != nil; {
		if seen[cur.DecisionKey] {
			return false
		}
		seen[cur.DecisionKey] = true
		switch cur.Status {
		case decisionStatusConfirmed:
			return cur.Commitment != nil
		case decisionStatusSuperseded:
			if cur.SupersededBy == nil || *cur.SupersededBy == "" || *cur.SupersededBy == "intervening_edit" {
				return false
			}
			cur = answersByKey[*cur.SupersededBy]
		default:
			return false
		}
	}
	return false
}

// uniqueUnfinishedFlowKeys returns the set of Flow keys that appear once in
// flows and have Complete == false (explicitly unfinished draft flows).
func uniqueUnfinishedFlowKeys(flows []*genhighbay.StudioFlow) map[string]bool {
	counts := make(map[string]int, len(flows))
	incomplete := make(map[string]bool, len(flows))
	for _, f := range flows {
		if f == nil || f.Key == "" {
			continue
		}
		counts[f.Key]++
		if !f.Complete {
			incomplete[f.Key] = true
		}
	}
	out := make(map[string]bool)
	for key, count := range counts {
		if count == 1 && incomplete[key] {
			out[key] = true
		}
	}
	return out
}

// checkStudioFlowOrExampleChange requires a finished Flow and evidence for each
// affected service. A specification-only change may reuse a finished baseline
// Flow that already exercises the service.
func checkStudioFlowOrExampleChange(
	baselineEval, afterEval *designeval.SystemEvaluation,
	serviceChanges []designeval.ServiceChange,
) error {
	if len(afterEval.ServiceContracts) == 0 {
		return fmt.Errorf("at least one Goa service contract must be declared before confirming Agreement")
	}
	completeAfter := make(map[string]*genhighbay.StudioFlow)
	for _, f := range afterEval.Flows {
		if f != nil && f.Complete {
			completeAfter[f.Key] = f
		}
	}
	if len(completeAfter) == 0 {
		return fmt.Errorf("at least one Studio Flow must reach a complete outcome before confirming Agreement")
	}
	if !hasCompleteStudioFlow(baselineEval) {
		return nil
	}

	completeBefore := make(map[string]*genhighbay.StudioFlow)
	for _, f := range baselineEval.Flows {
		if f != nil && f.Complete {
			completeBefore[f.Key] = f
		}
	}

	if len(serviceChanges) == 0 {
		for key, afterFlow := range completeAfter {
			beforeFlow, existed := completeBefore[key]
			if !existed || !sameFinishedFlowStructure(beforeFlow, afterFlow) || !sameFlowExamples(beforeFlow.Examples, afterFlow.Examples) {
				return nil
			}
		}
		return fmt.Errorf("system design modifies no finished Flow, Flow Example, or service contract relative to the base design; add or update a finished Flow or Example before confirming Agreement")
	}

	afterContracts := make(map[string]*genhighbay.StudioServiceContract, len(afterEval.ServiceContracts))
	for _, sc := range afterEval.ServiceContracts {
		if sc != nil {
			afterContracts[sc.ServiceKey] = sc
		}
	}
	for _, change := range serviceChanges {
		svc := change.ServiceKey
		sc := afterContracts[svc]
		if change.SpecificationOnly && slices.ContainsFunc(baselineEval.Flows, func(flow *genhighbay.StudioFlow) bool {
			return flow != nil && flow.Complete && flowTouchesService(flow, svc, sc)
		}) {
			continue
		}
		if flowStructureChangedTouchingService(completeBefore, completeAfter, svc, sc) {
			continue
		}
		if hasChangedExampleTouchingService(completeBefore, completeAfter, svc, sc) {
			continue
		}
		return fmt.Errorf(
			"Day-2 change modifies service %q without updating any Flow structure; add or update an Example on a finished Flow exercising %q before confirming Agreement",
			svc, svc,
		)
	}
	return nil
}

// sameFinishedFlowStructure compares two complete StudioFlowItems ignoring Examples.
func sameFinishedFlowStructure(a, b *genhighbay.StudioFlow) bool {
	if a == nil || b == nil {
		return a == b
	}
	cpA := *a
	cpB := *b
	cpA.Examples = nil
	cpB.Examples = nil
	return jsonFingerprint(cpA) == jsonFingerprint(cpB)
}

// sameFlowExamples reports whether two StudioFlowExample slices are identical.
func sameFlowExamples(a, b []*genhighbay.StudioFlowExample) bool {
	return jsonFingerprint(a) == jsonFingerprint(b)
}

// flowStructureChangedTouchingService reports whether any newly added or
// structurally modified complete Flow exercises svc.
func flowStructureChangedTouchingService(
	beforeFlows, afterFlows map[string]*genhighbay.StudioFlow,
	svc string,
	sc *genhighbay.StudioServiceContract,
) bool {
	for key, afterFlow := range afterFlows {
		if !flowTouchesService(afterFlow, svc, sc) {
			continue
		}
		beforeFlow, existed := beforeFlows[key]
		if !existed || !sameFinishedFlowStructure(beforeFlow, afterFlow) {
			return true
		}
	}
	return false
}

// hasChangedExampleTouchingService reports whether at least one complete Flow
// exercising svc has a new or modified Example.
func hasChangedExampleTouchingService(
	beforeFlows, afterFlows map[string]*genhighbay.StudioFlow,
	svc string,
	sc *genhighbay.StudioServiceContract,
) bool {
	for key, afterFlow := range afterFlows {
		if !flowTouchesService(afterFlow, svc, sc) {
			continue
		}
		beforeFlow := beforeFlows[key]
		if beforeFlow == nil || !sameFlowExamples(beforeFlow.Examples, afterFlow.Examples) {
			return true
		}
	}
	return false
}

// flowTouchesService reports whether any step in flow exercises svc via its
// hosted Areas, synchronous RPC/MCP Calls, Goa-AI Agents, Pulse streams, or
// Pulse worker pools.
func flowTouchesService(
	flow *genhighbay.StudioFlow,
	svc string,
	sc *genhighbay.StudioServiceContract,
) bool {
	if flow == nil {
		return false
	}
	areas := map[string]bool{}
	agents := map[string]bool{}
	streams := map[string]bool{}
	pools := map[string]bool{}
	if sc != nil {
		for _, a := range sc.AreaKeys {
			areas[a] = true
		}
		for _, ag := range sc.Agents {
			if ag != nil && ag.AgentID != "" {
				agents[ag.AgentID] = true
				if _, short, ok := strings.Cut(ag.AgentID, "."); ok && short != "" {
					agents[short] = true
				}
			}
		}
		for _, ev := range sc.Publishes {
			if ev != nil {
				streams[ev.StreamKey+"\x00"+ev.Topic] = true
			}
		}
		for _, ev := range sc.Subscribes {
			if ev != nil {
				streams[ev.StreamKey+"\x00"+ev.Topic] = true
			}
		}
		for _, job := range sc.Dispatches {
			if job != nil {
				pools[job.PoolKey+"\x00"+job.JobType] = true
			}
		}
		for _, job := range sc.Processes {
			if job != nil {
				pools[job.PoolKey+"\x00"+job.JobType] = true
			}
		}
	}
	for _, st := range flow.Steps {
		if st == nil {
			continue
		}
		if st.AreaKey != nil && areas[*st.AreaKey] {
			return true
		}
		if st.ByAgent != nil && agents[*st.ByAgent] {
			return true
		}
		for _, call := range st.Calls {
			if call != nil && call.ServiceKey == svc {
				return true
			}
		}
		for _, pub := range st.Publishes {
			if pub != nil && streams[pub.StreamKey+"\x00"+pub.Topic] {
				return true
			}
		}
		for _, disp := range st.Dispatches {
			if disp != nil && pools[disp.PoolKey+"\x00"+disp.JobType] {
				return true
			}
		}
		for _, proc := range st.Processes {
			if proc != nil && pools[proc.PoolKey+"\x00"+proc.JobType] {
				return true
			}
		}
	}
	return false
}

// isActiveWorkspaceProposal reports whether changeID is owner's active target
// of .highbay-draft in records. When 4-layer Studio cards carry monotonic
// draftSeq values (assigned exclusively on ProposeChange and ReviseChange, never
// updated by Skeptic reviews, Decision answers, or layout saves), only the
// unconfirmed proposal holding the maximum draftSeq across all of owner's cards
// receives workspace refresh_story diagnostics.
func isActiveWorkspaceProposal(records []storedChangeCard, owner, changeID string) bool {
	active, sequence := activeWorkspaceProposal(records, owner)
	if sequence == 0 {
		return active == "" || active == changeID
	}
	return active == changeID || !slices.ContainsFunc(records, func(rec storedChangeCard) bool {
		return rec.owner == owner && rec.card.ChangeID == changeID
	})
}

// activeWorkspaceProposal selects the saved open proposal using the latest
// drafting sequence, or the most recently saved proposal if it predates sequences.
func activeWorkspaceProposal(records []storedChangeCard, owner string) (string, uint64) {
	var active *storedChangeCard
	var activeSequence, maxSequence uint64
	for i := range records {
		rec := &records[i]
		if rec.owner != owner {
			continue
		}
		maxSequence = max(maxSequence, rec.draftSeq)
		sequence := rec.draftSeq
		if rec.proposed != nil {
			sequence = rec.proposed.draftSeq
			maxSequence = max(maxSequence, sequence)
		} else if rec.card.Status == StatusConfirmed {
			continue
		}
		if active == nil || sequence > activeSequence || (sequence == 0 && activeSequence == 0 && rec.savedAt.After(active.savedAt)) {
			active, activeSequence = rec, sequence
		}
	}
	if active == nil || activeSequence != maxSequence {
		return "", maxSequence
	}
	return active.card.ChangeID, maxSequence
}

// nextDraftSeqLocked returns the next monotonic Architect draft sequence number
// for a 4-layer Studio proposal or revision. Callers hold c.mu.
func (c *ControlPlane) nextDraftSeqLocked() uint64 {
	if c.lastDraftSeq == 0 {
		if records, err := c.cards.all(); err == nil {
			for _, rec := range records {
				c.lastDraftSeq = max(c.lastDraftSeq, rec.draftSeq)
				if rec.proposed != nil {
					c.lastDraftSeq = max(c.lastDraftSeq, rec.proposed.draftSeq)
				}
			}
		}
	}
	c.lastDraftSeq++
	return c.lastDraftSeq
}

// activeProposalOpState returns the bound workspace's Story refresh operation
// state and diagnostic when changeID is owner's active open proposal.
func (c *ControlPlane) activeProposalOpState(
	owner, changeID, wsDir string,
	wsDev, wsIno uint64,
) (state, diagnostic string) {
	c.mu.RLock()
	records, err := c.cards.all()
	c.mu.RUnlock()
	if err == nil && !isActiveWorkspaceProposal(records, owner, changeID) {
		return "", ""
	}
	return c.storyOpStateAt(owner, wsDir, wsDev, wsIno)
}

// activeProposalOpStateLocked is activeProposalOpState while the caller holds c.mu.
func (c *ControlPlane) activeProposalOpStateLocked(
	owner, changeID, wsDir string,
	wsDev, wsIno uint64,
) (state, diagnostic string) {
	records, err := c.cards.all()
	if err == nil && !isActiveWorkspaceProposal(records, owner, changeID) {
		return "", ""
	}
	return c.storyOpStateAt(owner, wsDir, wsDev, wsIno)
}

// hasCompleteStudioFlow reports whether eval succeeded cleanly enough to carry
// at least one complete Studio Flow representing an agreed product baseline.
func hasCompleteStudioFlow(eval *designeval.SystemEvaluation) bool {
	if eval == nil || eval.Outcome == designeval.OutcomeFailed {
		return false
	}
	for _, flow := range eval.Flows {
		if flow != nil && flow.Complete {
			return true
		}
	}
	return false
}

// unresolvedDecisionFindings returns non-stale needs_decision Skeptic findings
// that have not yet been linked to a resolved Decision answer.
func unresolvedDecisionFindings(
	findings []*genhighbay.SkepticFinding,
	answersByKey map[string]*genhighbay.DecisionAnswerState,
) []*genhighbay.SkepticFinding {
	var unresolved []*genhighbay.SkepticFinding
	for _, f := range findings {
		if f == nil || f.Kind != "needs_decision" || f.StaleTarget {
			continue
		}
		if f.AddressedByDecisionKey != nil && isDecisionResolvedForAgreement(answersByKey[*f.AddressedByDecisionKey], answersByKey) {
			continue
		}
		unresolved = append(unresolved, f)
	}
	return unresolved
}

// studioComparisonBaseline selects the comparison mode ("none", "base_commit",
// or "confirmed_revision"), optional 40-hex base commit SHA, and baseline
// SystemEvaluation and design commit for targetRev under c.mu so GetStudioSnapshot
// and ConfirmIntent evaluate Agreement and StudioChanges against one baseline.
func (c *ControlPlane) studioComparisonBaseline(
	ctx context.Context,
	record storedChangeCard,
	targetRev storedRevision,
	adopting bool,
) (studioBaseline, error) {
	if adopting && record.systemEval != nil {
		// Recovery compares an unchanged agreed design with the commit the new
		// draft came from. Without a usable baseline, it still compares against
		// the confirmed revision in force.
		usableBaseline := targetRev.baselineDesignCommit == "" ||
			(targetRev.baselineEval != nil && targetRev.baselineEval.Outcome != designeval.OutcomeFailed)
		if targetRev.madeFrom != nil && targetRev.madeFrom.Start.Dropped != nil &&
			targetRev.baselineCommit != "" && usableBaseline &&
			maps.Equal(record.designDeps, targetRev.designDeps) {
			provenance, _, err := c.cards.loadMadeFrom()
			if err != nil {
				return studioBaseline{}, err
			}
			if draftedBeforeDrop(record, provenance) && targetRev.madeFrom.Start.Write == provenance.Start.Write {
				// A refreshed checksum file does not change the authored design,
				// its module requirements, or the separately checked design graph.
				paths, err := c.cards.changedDesignCommitPaths(ctx, record.designCommit, targetRev.designCommit)
				if err != nil {
					return studioBaseline{}, err
				}
				if len(paths) == 0 || len(paths) == 1 && paths[0] == "go.sum" {
					baseline := studioBaseline{
						state:        baselineStateOf(targetRev.baselineEval, targetRev.baselineDesignCommit),
						comparedWith: "none", evaluation: targetRev.baselineEval,
						designCommit: targetRev.baselineDesignCommit, recoversDroppedAgreement: true,
					}
					if hasCompleteStudioFlow(targetRev.baselineEval) && commitIDPattern.MatchString(targetRev.baselineCommit) {
						baseline.comparedWith, baseline.projectCommit = "base_commit", targetRev.baselineCommit
					}
					return baseline, nil
				}
			}
		}
		return studioBaseline{
			state:        baselineStateOf(record.systemEval, record.designCommit),
			comparedWith: "confirmed_revision", evaluation: record.systemEval, designCommit: record.designCommit,
		}, nil
	}

	eval := targetRev.baselineEval
	src := targetRev.baselineDesignCommit
	commit := targetRev.baselineCommit
	if eval == nil && targetRev.madeFrom == nil && record.baselineEval != nil {
		eval = record.baselineEval
		src = record.baselineDesignCommit
		commit = record.baselineCommit
	}
	if commit == "" && eval != nil {
		if targetRev.madeFrom != nil && targetRev.madeFrom.projectCommit() != "" {
			commit = targetRev.madeFrom.projectCommit()
		} else if targetRev.madeFrom == nil && record.madeFrom != nil && record.madeFrom.projectCommit() != "" {
			commit = record.madeFrom.projectCommit()
		}
	}
	// An evaluated baseline keeps its service contracts even when it has no
	// complete Flow: service comparison must not wait for the first Flow,
	// whose rule belongs to checkStudioFlowOrExampleChange. With no
	// evaluation, saved authored sources (when present) are the baseline.
	state := baselineStateOf(eval, src)
	// comparedWith follows Flow completeness, as the first-walkthrough
	// presentation settled earlier: a baseline with no complete Flow
	// presents the proposal as a first walkthrough ("none", no changes),
	// while its evaluated services still drive the affected comparison.
	if hasCompleteStudioFlow(eval) && commitIDPattern.MatchString(commit) {
		return studioBaseline{state: state, comparedWith: "base_commit", projectCommit: commit, evaluation: eval, designCommit: src}, nil
	}
	return studioBaseline{state: state, comparedWith: "none", evaluation: eval, designCommit: src}, nil
}

// studioAgreementBaseline selects the design to compare against for Agreement.
// The caller holds c.mu, so the card and any Drop come from the same state.
func (c *ControlPlane) studioAgreementBaseline(
	ctx context.Context, record storedChangeCard, base storedRevision, adopting bool,
) (studioBaseline, error) {
	if !adopting && record.card.Status == StatusConfirmed {
		return studioBaseline{}, nil
	}
	return c.studioComparisonBaseline(ctx, record, base, adopting)
}

// agreementServiceChanges reads only the names of authored files that changed
// between the two immutable designs. Agreement needs no compiler or file
// contents. The comparison follows the baseline state: evaluated services
// are diffed contract by contract whatever their Flow state, saved authored
// sources are attributed file by file, and a new project needs no diff
// (every proposed service is affected).
func (c *ControlPlane) agreementServiceChanges(
	ctx context.Context, baseline studioBaseline, proposal storedRevision,
) ([]designeval.ServiceChange, error) {
	if proposal.systemEval == nil || baseline.state == baselineNone {
		return nil, nil
	}
	paths, err := c.cards.changedDesignPaths(ctx, baseline.designCommit, proposal.designCommit)
	if err != nil {
		return nil, err
	}
	if baseline.state == baselineAuthored {
		services := make([]string, 0, len(proposal.systemEval.ServiceContracts))
		for _, contract := range proposal.systemEval.ServiceContracts {
			services = append(services, contract.ServiceKey)
		}
		return designeval.AuthoredServiceChanges(services, paths), nil
	}
	return designeval.ChangedServices(baseline.evaluation, proposal.systemEval, paths), nil
}

// evaluateProjectCommitBaseline evaluates the committed 4-layer system design
// at commit once during ProposeChange. It propagates actual Git, workspace, or
// context errors. It keeps the committed authored design when evaluation fails,
// so recovery can distinguish a new system from one that needs repair.
func (c *ControlPlane) evaluateProjectCommitBaseline(
	ctx context.Context,
	commit string,
) (*designeval.SystemEvaluation, preparedDesignCommit, error) {
	if commit == "" {
		return nil, preparedDesignCommit{}, nil
	}
	wsDir, _, _ := c.currentWorkspaceTarget()
	if wsDir == "" {
		return nil, preparedDesignCommit{}, nil
	}
	repo, prefix, _, err := currentProjectCommit(ctx, wsDir)
	if err != nil {
		return nil, preparedDesignCommit{}, err
	}
	if repo == "" {
		return nil, preparedDesignCommit{}, nil
	}
	authored, err := committedDesignAt(ctx, wsDir, repo, prefix, commit)
	if err != nil {
		return nil, preparedDesignCommit{}, err
	}
	if len(authored) == 0 {
		return nil, preparedDesignCommit{}, nil
	}
	goModBytes, hasMod, err := readGitBlob(ctx, repo, commit, prefix+"go.mod")
	if err != nil {
		return nil, preparedDesignCommit{}, err
	}
	goSumBytes, hasSum, err := readGitBlob(ctx, repo, commit, prefix+"go.sum")
	if err != nil {
		return nil, preparedDesignCommit{}, err
	}
	manifests := make(map[string]string, 2)
	if hasMod {
		manifests["go.mod"] = string(goModBytes)
	}
	if hasSum {
		manifests["go.sum"] = string(goSumBytes)
	}
	var eval *designeval.SystemEvaluation
	if hasMod && hasSum {
		eval, err = c.evaluateSystemAt(ctx, repo, prefix, commit, "", authored, manifests)
		if err != nil {
			if ctx.Err() != nil {
				return nil, preparedDesignCommit{}, ctx.Err()
			}
			eval = nil
		}
	}
	maps.Copy(authored, manifests)
	source := gitread.NewModuleSource(ctx, repo, prefix, commit)
	names, err := designeval.EmbeddedDesignPaths(ctx, authored, source)
	var prepared preparedDesignCommit
	if err == nil {
		prepared, err = c.cards.prepareDesignTree(ctx, authored, embeddedDesignInputs{names: names, source: source})
	}
	return eval, prepared, errors.Join(err, source.Close())
}
