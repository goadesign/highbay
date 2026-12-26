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
func baselineStateOf(workflow *evaluationWorkflow, designCommit string) studioBaselineState {
	switch {
	case workflow != nil:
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
	binding      evaluationBinding
	workflow     *evaluationWorkflow
	designCommit string
	// migration holds the saved specification requirements for this migration.
	migration studioMigrationScope
	// migrationAtStartingCommit allows looking up repair authority when this
	// comparison uses the original project commit chosen for the migration.
	migrationAtStartingCommit bool
	// recoversDroppedAgreement allows the same agreement to keep its identity
	// after a fresh evaluation against the project following a drop.
	recoversDroppedAgreement bool
}

// validateStudioAgreementGate enforces the 4-layer System Studio Agreement
// rules before ConfirmIntent adopts or confirms base: zero evaluation errors or
// diagnostics on declared Services, Containers, Docs, and finished Flows,
// new or updated evidence for changed service contracts and existing finished
// Flow evidence for specification or import repairs without contract changes, every
// Decision on finished Flows confirmed (or superseded by a later confirmed
// Decision), every non-stale landed Skeptic needs_decision finding dismissed or
// addressed by a confirmed Decision, and Skeptic review either finished or
// explicitly waived while pending/running.
func validateStudioAgreementGate(
	base storedRevision,
	workflow *evaluationWorkflow,
	decisions revisionDecisionAssessment,
	baseline studioBaseline,
	serviceChanges []designeval.ServiceChange,
	opState string,
	opDiag *genhighbay.StudioDesignDiagnostic,
	waiveSkeptic bool,
) (string, error) {
	if workflow == nil {
		if opState == storyRefreshStateFailed {
			msg := "system design evaluation failed. Resolve the problem and run refresh_story before confirming Agreement"
			if opDiag != nil {
				msg = fmt.Sprintf("system design evaluation failed: %s", opDiag.Message)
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
	if base.reviewableForSkeptic() {
		defaultStatus = skepticStatusPending
	}
	status := cmp.Or(base.skepticStatus, defaultStatus)
	switch status {
	case skepticStatusReviewed, skepticStatusSameModelFamily, skepticStatusDidNotRun,
		skepticStatusWaivedWhileRunning, skepticStatusPending, skepticStatusRunning:
	default:
		return "", fmt.Errorf("unknown skeptic_status %q", status)
	}

	refreshState, allDiagnostics := effectiveWorkflowRefreshState(workflow, base.designCommit != "", opState, opDiag)
	allDiagnostics = agreementDesignDiagnostics(baseline, workflow, serviceChanges, allDiagnostics)
	readiness := computeAgreementFromWorkflow(
		base, workflow, decisions, baseline.workflow, serviceChanges, refreshState, allDiagnostics, nil,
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

// effectiveWorkflowRefreshState merges the saved evaluation outcome and
// diagnostics with the workspace's current refresh for that proposal.
func effectiveWorkflowRefreshState(
	workflow *evaluationWorkflow, hasEvaluatedDesign bool, opState string, opDiag *genhighbay.StudioDesignDiagnostic,
) (refreshState string, allDiagnostics []*genhighbay.StudioDesignDiagnostic) {
	refreshState = storyRefreshStateNone
	if workflow != nil {
		refreshState = cmp.Or(workflow.Outcome, storyRefreshStateSucceeded)
		allDiagnostics = slices.Clone(workflow.Diagnostics)
	} else if hasEvaluatedDesign {
		refreshState = storyRefreshStateSucceeded
	}
	switch opState {
	case storyRefreshStateRunning:
		refreshState = storyRefreshStateRunning
	case storyRefreshStateFailed:
		refreshState = storyRefreshStateFailed
		if opDiag != nil {
			allDiagnostics = slices.Insert(allDiagnostics, 0, opDiag)
		}
	}
	return refreshState, allDiagnostics
}

// computeAgreementFromWorkflow applies the Agreement gate to the selected
// revisions. It orders blockers by unfinished updates, the person's choices,
// evaluation state and team obligations. Pending Skeptic review comes last.
func computeAgreementFromWorkflow(
	base storedRevision, workflow *evaluationWorkflow, assessment revisionDecisionAssessment,
	baseline *evaluationWorkflow, serviceChanges []designeval.ServiceChange, refreshState string,
	allDiagnostics []*genhighbay.StudioDesignDiagnostic,
	updateBlocker *genhighbay.StudioAgreementBlocker,
) *genhighbay.StudioAgreementReadiness {
	blockers := []*genhighbay.StudioAgreementBlocker{}
	if updateBlocker != nil {
		blockers = append(blockers, updateBlocker)
	}
	answersByKey := assessment.answers

	// 1. User decisions on finished Flows.
	var decisions []*genhighbay.StudioDecision
	if workflow != nil {
		decisions = workflow.Decisions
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
	if workflow != nil {
		linkSkepticFindingsToDecisions(findings, workflow.Decisions)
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
		(workflow != nil && workflow.Outcome == designeval.OutcomeFailed)
	evalNotRun := !evalFailed &&
		(refreshState == storyRefreshStateNone || refreshState == storyRefreshStateRunning)
	switch {
	case evalFailed:
		msg := "system design evaluation failed. Resolve the problem and run refresh_story before confirming Agreement"
		for _, d := range allDiagnostics {
			if d != nil && (d.Code == "compile_error" || d.Code == studioRefreshError) && d.Message != "" {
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

	// A filed defect requires a passed recheck. Name the role that can act
	// on it now, including when a recheck is already assigned.
	reviewOwed := workflow != nil && base.owesSkepticReview()
	for _, finding := range findings {
		if openDefect(finding) {
			message := fmt.Sprintf("The Architect needs to fix %q in a revised proposal. The Skeptic then rechecks it before Agreement.", finding.Title)
			if reviewOwed && base.skepticPass.ReviewID != "" {
				message = fmt.Sprintf("The Skeptic needs to recheck %q on this proposal before Agreement.", finding.Title)
			}
			blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
				Kind:      "defect",
				TargetKey: &finding.ID,
				Message:   message,
			})
		}
	}

	// 5 & 6. Person-visible system design diagnostics and missing service
	// specifications. Callers pass diagnostics already filtered by
	// studioPersonDiagnostics, which owns the unfinished-Flow exemption.
	if workflow != nil && !evalFailed && !evalNotRun {
		var diagBlockers, nameBlockers, specBlockers []*genhighbay.StudioDesignDiagnostic
		for _, d := range allDiagnostics {
			if d == nil || d.Code == "compile_error" || d.Code == studioRefreshError {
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
			// The blocker carries the evaluator's message unchanged: the
			// same snapshot reaches model readers (the Skeptic), and the
			// browser UI writes the person's sentence from the
			// diagnostic's typed fields.
			blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
				Kind: "diagnostic", TargetKey: target, Message: d.Message,
			})
		}
		for _, d := range nameBlockers {
			var target *string
			if d.TargetKey != nil {
				t := *d.TargetKey
				target = &t
			}
			// The blocker's message stays the evaluator's text; the UI
			// writes the person's sentence from client_package.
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
		if err := checkStudioFlowEvidence(baseline, workflow, serviceChanges); err != nil {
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

	// 8. The current review is owed (only when nothing else blocks Agreement).
	if reviewOwed {
		var reviewID *genhighbay.ReviewID
		if base.skepticPass.ReviewID != "" {
			reviewID = new(genhighbay.ReviewID(base.skepticPass.ReviewID))
		}
		return &genhighbay.StudioAgreementReadiness{
			State: "skeptic_running", ReviewID: reviewID,
			Blockers: []*genhighbay.StudioAgreementBlocker{
				{
					Kind:    "skeptic_running",
					Message: "The current proposal still needs a Skeptic review. Wait for the review or choose Agree without review when it is offered.",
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

// checkStudioFlowEvidence requires a finished Flow and evidence for each
// affected service. An unchanged contract may reuse a finished Flow that
// exercises the service for a specification or import repair.
func checkStudioFlowEvidence(before, after *evaluationWorkflow, serviceChanges []designeval.ServiceChange) error {
	if len(after.ServiceFlows) == 0 {
		return fmt.Errorf("at least one Goa service contract must be declared before confirming Agreement")
	}
	completeAfter := make(map[string]*genhighbay.StudioFlow)
	for _, f := range after.Flows {
		if f != nil && f.Complete {
			completeAfter[f.Key] = f
		}
	}
	if len(completeAfter) == 0 {
		return fmt.Errorf("at least one Studio Flow must reach a complete outcome before confirming Agreement")
	}
	if !workflowHasCompleteFlow(before) {
		return nil
	}

	completeBefore := make(map[string]*genhighbay.StudioFlow)
	for _, f := range before.Flows {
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

	for _, change := range serviceChanges {
		svc := change.ServiceKey
		// Baseline Flows are evaluated against the proposal's service declaration.
		if change.CanReuseFlow && slices.ContainsFunc(before.Flows, func(flow *genhighbay.StudioFlow) bool {
			return flow != nil && flow.Complete && after.flowTouchesService(flow, svc)
		}) {
			continue
		}
		if workflowChangedFlow(completeBefore, completeAfter, after, svc) {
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

// workflowChangedFlow reports whether a complete Flow exercising the service
// was added or changed in structure or Examples.
func workflowChangedFlow(
	beforeFlows, afterFlows map[string]*genhighbay.StudioFlow,
	after *evaluationWorkflow, service string,
) bool {
	for key, afterFlow := range afterFlows {
		if !after.flowTouchesService(afterFlow, service) {
			continue
		}
		beforeFlow := beforeFlows[key]
		if beforeFlow == nil || !sameFinishedFlowStructure(beforeFlow, afterFlow) || !sameFlowExamples(beforeFlow.Examples, afterFlow.Examples) {
			return true
		}
	}
	return false
}

// flowTouchesService reports whether a step exercises a service through its
// hosted Areas, RPC/MCP Calls, Goa-AI Agents, Pulse streams or worker pools.
func (workflow *evaluationWorkflow) flowTouchesService(flow *genhighbay.StudioFlow, service string) bool {
	input := workflow.ServiceFlows[service]
	for _, st := range flow.Steps {
		if st == nil {
			continue
		}
		if st.AreaKey != nil && input.Areas[*st.AreaKey] {
			return true
		}
		if st.ByAgent != nil && input.Agents[*st.ByAgent] {
			return true
		}
		for _, call := range st.Calls {
			if call != nil && call.ServiceKey == service {
				return true
			}
		}
		for _, pub := range st.Publishes {
			if pub != nil && input.Streams[pub.StreamKey+"\x00"+pub.Topic] {
				return true
			}
		}
		for _, disp := range st.Dispatches {
			if disp != nil && input.Pools[disp.PoolKey+"\x00"+disp.JobType] {
				return true
			}
		}
		for _, proc := range st.Processes {
			if proc != nil && input.Pools[proc.PoolKey+"\x00"+proc.JobType] {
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
		return active.ChangeID == "" || active.ChangeID == changeID
	}
	return active.ChangeID == changeID || !slices.ContainsFunc(records, func(rec storedChangeCard) bool {
		return rec.owner == owner && rec.card.ChangeID == changeID
	})
}

// activeWorkspaceProposal selects the open proposal with the latest draft
// sequence. Before the first evaluation assigns a sequence, the most recently
// saved intent receives workspace refresh activity.
func activeWorkspaceProposal(records []storedChangeCard, owner string) (changeRevision, uint64) {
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
		if active == nil || sequence > activeSequence ||
			(sequence == 0 && activeSequence == 0 && rec.savedAt.After(active.savedAt)) {
			active, activeSequence = rec, sequence
		}
	}
	if active == nil || activeSequence != maxSequence {
		return changeRevision{}, maxSequence
	}
	return changeRevision{ChangeID: active.card.ChangeID, RequestRevision: active.latest().card.RequestRevision}, maxSequence
}

// nextDraftSeqLocked orders Studio publications and reviews that start when
// the person changes a Decision within the same publication. Callers hold c.mu.
func (c *ControlPlane) nextDraftSeqLocked() uint64 {
	if c.lastDraftSeq == 0 {
		if records, _, err := c.cards.scan(); err == nil {
			for _, rec := range records {
				c.lastDraftSeq = max(c.lastDraftSeq, rec.draftSeq, rec.skepticPass.DraftSeq, rec.earlyAgreementReview.DraftSeq)
				if rec.proposed != nil {
					c.lastDraftSeq = max(c.lastDraftSeq, rec.proposed.draftSeq, rec.proposed.skepticPass.DraftSeq)
				}
				for _, waived := range rec.waivedReviewHistory {
					c.lastDraftSeq = max(c.lastDraftSeq, waived.DraftSeq)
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
) (string, *genhighbay.StudioDesignDiagnostic) {
	c.mu.RLock()
	records, err := c.cards.all()
	c.mu.RUnlock()
	if err == nil && !isActiveWorkspaceProposal(records, owner, changeID) {
		return "", nil
	}
	return c.storyOpStateAt(owner, wsDir, wsDev, wsIno)
}

// activeProposalOpStateLocked is activeProposalOpState while the caller holds c.mu.
func (c *ControlPlane) activeProposalOpStateLocked(
	owner, changeID, wsDir string,
	wsDev, wsIno uint64,
) (string, *genhighbay.StudioDesignDiagnostic) {
	records, err := c.cards.all()
	if err == nil && !isActiveWorkspaceProposal(records, owner, changeID) {
		return "", nil
	}
	return c.storyOpStateAt(owner, wsDir, wsDev, wsIno)
}

// workflowHasCompleteFlow identifies a usable baseline without its detailed evaluation.
func workflowHasCompleteFlow(workflow *evaluationWorkflow) bool {
	if workflow == nil || workflow.Outcome == designeval.OutcomeFailed {
		return false
	}
	for _, flow := range workflow.Flows {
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
	migration, err := c.migrationSpecificationScope(targetRev)
	if err != nil {
		return studioBaseline{}, err
	}
	if adopting && record.evaluation.hasEvaluation(record.systemEval) {
		// Recovery compares an unchanged agreed design with the commit the new
		// draft came from. Without a usable baseline, it still compares against
		// the confirmed revision in force.
		if targetRev.madeFrom != nil && targetRev.madeFrom.Start.Dropped != nil &&
			targetRev.baselineCommit != "" &&
			maps.Equal(record.designDeps, targetRev.designDeps) {
			workflow, err := c.cards.agreementWorkflow(targetRev.baselineEval, targetRev.baselineEvaluation)
			if err != nil {
				return studioBaseline{}, err
			}
			usableBaseline := targetRev.baselineDesignCommit == "" ||
				(workflow != nil && workflow.Outcome != designeval.OutcomeFailed)
			if usableBaseline {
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
						baseline := projectComparisonBaseline(targetRev.baselineEval, targetRev.baselineEvaluation, workflow,
							targetRev.baselineDesignCommit, targetRev.baselineCommit, migration)
						baseline.recoversDroppedAgreement = true
						return baseline, nil
					}
				}
			}
		}
		workflow, err := c.cards.agreementWorkflow(record.systemEval, record.evaluation)
		if err != nil {
			return studioBaseline{}, err
		}
		return studioBaseline{
			state:        baselineStateOf(workflow, record.designCommit),
			comparedWith: "confirmed_revision", evaluation: record.systemEval, binding: record.evaluation,
			workflow: workflow, designCommit: record.designCommit, migration: migration,
		}, nil
	}

	eval := targetRev.baselineEval
	binding := targetRev.baselineEvaluation
	src := targetRev.baselineDesignCommit
	commit := targetRev.baselineCommit
	if !binding.hasEvaluation(eval) && targetRev.madeFrom == nil &&
		record.baselineEvaluation.hasEvaluation(record.baselineEval) {
		eval = record.baselineEval
		binding = record.baselineEvaluation
		src = record.baselineDesignCommit
		commit = record.baselineCommit
	}
	workflow, err := c.cards.agreementWorkflow(eval, binding)
	if err != nil {
		return studioBaseline{}, err
	}
	if commit == "" && workflow != nil {
		if targetRev.madeFrom != nil && targetRev.madeFrom.projectCommit() != "" {
			commit = targetRev.madeFrom.projectCommit()
		} else if targetRev.madeFrom == nil && record.madeFrom != nil && record.madeFrom.projectCommit() != "" {
			commit = record.madeFrom.projectCommit()
		}
	}
	return projectComparisonBaseline(eval, binding, workflow, src, commit, migration), nil
}

// projectComparisonBaseline records whether the comparison starts at the
// migration's original commit. The live checkout is checked before granting
// work for the migration.
func projectComparisonBaseline(
	eval *designeval.SystemEvaluation, binding evaluationBinding, workflow *evaluationWorkflow,
	src, commit string, migration studioMigrationScope,
) studioBaseline {
	// Compare services even before the first finished Flow. The walkthrough
	// only shows changes once a complete baseline Flow exists.
	baseline := studioBaseline{
		state: baselineStateOf(workflow, src), comparedWith: "none", evaluation: eval,
		binding: binding, workflow: workflow, designCommit: src, migration: migration,
		migrationAtStartingCommit: migration.binding != nil && string(migration.binding.Target.Commit) == commit,
	}
	if workflowHasCompleteFlow(workflow) && commitIDPattern.MatchString(commit) {
		baseline.comparedWith, baseline.projectCommit = "base_commit", commit
	}
	return baseline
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

// agreementServiceChanges combines migration repairs with authored changes.
// The comparison follows the baseline state: evaluated services
// are diffed contract by contract whatever their Flow state, saved authored
// sources are attributed file by file, and a new project needs no diff
// (every proposed service is affected).
func (c *ControlPlane) agreementServiceChanges(
	ctx context.Context, baseline studioBaseline, proposal storedRevision, workflow *evaluationWorkflow,
) ([]designeval.ServiceChange, error) {
	changes, err := c.authoredAgreementServiceChanges(ctx, baseline, proposal, workflow)
	if err != nil || workflow == nil || baseline.state != baselineEvaluated || !baseline.migrationAtStartingCommit {
		return changes, err
	}
	allowed, err := baseline.migration.permitsAgreementRepairs(ctx)
	if err != nil || !allowed {
		return changes, err
	}
	for _, service := range baseline.migration.services {
		// A contract change still needs fresh evidence even when its service
		// is also repairing an import.
		if !slices.ContainsFunc(changes, func(change designeval.ServiceChange) bool {
			return change.ServiceKey == service
		}) {
			changes = append(changes, designeval.ServiceChange{ServiceKey: service, CanReuseFlow: true})
		}
	}
	return changes, nil
}

// authoredAgreementServiceChanges compares the saved design inputs. It needs
// no live checkout authority because it grants no work for import repairs.
func (c *ControlPlane) authoredAgreementServiceChanges(
	ctx context.Context, baseline studioBaseline, proposal storedRevision, workflow *evaluationWorkflow,
) ([]designeval.ServiceChange, error) {
	if workflow == nil || baseline.state == baselineNone {
		return nil, nil
	}
	paths, err := c.cards.changedDesignPaths(ctx, baseline.designCommit, proposal.designCommit)
	if err != nil {
		return nil, err
	}
	if baseline.state == baselineAuthored {
		return designeval.AuthoredServiceChanges(workflow.Services.Keys(), paths), nil
	}
	return designeval.CompareServiceInputs(baseline.workflow.Services, workflow.Services, paths), nil
}

// evaluateProjectCommitBaseline evaluates the committed 4-layer system design
// at commit once during ProposeChange. It propagates actual Git, workspace, or
// context errors, and Go commands that may still run. It keeps the committed
// authored design when evaluation fails, so recovery can distinguish a new
// system from one that needs repair.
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
	authored, entryDir, err := committedDesignAt(ctx, wsDir, repo, prefix, commit)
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
		eval, err = c.evaluateSystemAt(ctx, repo, prefix, commit, "", designeval.SystemSnapshot{
			Authored: authored, Manifests: manifests, EntryDir: entryDir,
		})
		if err != nil {
			if failure := baselineEvaluationFailure(ctx, err); failure != nil {
				return nil, preparedDesignCommit{}, failure
			}
			eval = nil
		}
	}
	maps.Copy(authored, manifests)
	source := gitread.NewModuleSource(ctx, repo, prefix, commit)
	names, err := designeval.EmbeddedDesignPaths(ctx, authored, source, entryDir)
	var prepared preparedDesignCommit
	if err == nil {
		prepared, err = c.cards.prepareDesignTree(ctx, authored, entryDir, embeddedDesignInputs{names: names, source: source})
	}
	return eval, prepared, errors.Join(err, source.Close())
}

// baselineEvaluationFailure is the error a failed evaluation of the committed
// baseline design ends ProposeChange or ReviseChange with, or nil when the
// committed design itself failed and the call goes on without its evaluation.
// Go commands that may still run end the call, a cancellation included, so
// it never saves a change that reads the committed design as needing repair.
func baselineEvaluationFailure(ctx context.Context, err error) error {
	if goCommandsMayRun(err) {
		return err
	}
	return ctx.Err()
}
