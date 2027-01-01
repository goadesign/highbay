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
	"github.com/goadesign/highbay/internal/importguard"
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
	// repairsArchitecture allows the authorized drawing repair to reuse its
	// unchanged finished Flow. A normal agreement still needs a change.
	repairsArchitecture bool
	// refreshPreservesRequest identifies a proposal on newly selected project
	// source that keeps the Agreement's request and commitments.
	refreshPreservesRequest bool
	// refreshesProjectSource allows Flow reuse after the comparison also
	// verifies that the authored inputs and evaluated behavior are unchanged.
	refreshesProjectSource bool
	// changesFrom retains the prior Agreement for Studio and waived reviews
	// when the committed project supplies the Agreement coverage comparison.
	changesFrom *studioBaseline
	// repairBlocker names the evidence a separate repair must fix.
	repairBlocker *genhighbay.StudioAgreementBlocker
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
		if baseline.repairBlocker != nil {
			return "", errors.New(baseline.repairBlocker.Message)
		}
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
		base, workflow, decisions, baseline, serviceChanges, refreshState, allDiagnostics, nil,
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
	baseline studioBaseline, serviceChanges []designeval.ServiceChange, refreshState string,
	allDiagnostics []*genhighbay.StudioDesignDiagnostic,
	additionalBlockers ...*genhighbay.StudioAgreementBlocker,
) *genhighbay.StudioAgreementReadiness {
	blockers := []*genhighbay.StudioAgreementBlocker{}
	for _, blocker := range additionalBlockers {
		if blocker != nil {
			blockers = append(blockers, blocker)
		}
	}
	if baseline.repairBlocker != nil {
		blockers = append(blockers, baseline.repairBlocker)
	}
	if blocker := base.architectureReview.blocker(); blocker != nil {
		blockers = append(blockers, blocker)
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
		canReuseFinishedFlow := baseline.repairsArchitecture || baseline.refreshesProjectSource
		if err := checkStudioFlowEvidence(baseline.workflow, workflow, serviceChanges, canReuseFinishedFlow); err != nil {
			blockers = append(blockers, &genhighbay.StudioAgreementBlocker{
				Kind:    "missing_flow_or_example",
				Message: err.Error(),
			})
		}
	}

	readiness := &genhighbay.StudioAgreementReadiness{State: "ready", Blockers: blockers}
	if len(blockers) > 0 {
		readiness.State = "blocked"
	}

	// The owner can accept the architecture and waive the current review in
	// one confirmation. Any other blocker must be resolved first.
	if reviewOwed && (len(blockers) == 0 || len(blockers) == 1 && blockers[0].Kind == "architecture_choice") {
		if len(blockers) == 0 {
			readiness.State = "skeptic_running"
		}
		if base.skepticPass.ReviewID != "" {
			readiness.ReviewID = new(genhighbay.ReviewID(base.skepticPass.ReviewID))
		}
		readiness.Blockers = append(readiness.Blockers, &genhighbay.StudioAgreementBlocker{
			Kind:    "skeptic_running",
			Message: "The current proposal still needs a Skeptic review. Wait for the review or choose Agree without the Skeptic’s review when it is offered.",
		})
	}
	return readiness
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
// affected service. A verified repair or project source refresh can reuse
// existing evidence. A changed service still needs its own coverage.
func checkStudioFlowEvidence(
	before, after *evaluationWorkflow, serviceChanges []designeval.ServiceChange, canReuseFinishedFlow bool,
) error {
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
		if canReuseFinishedFlow {
			return nil
		}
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

// drawingReviewIDs finds the owner's separate drawing reviews from the saved
// choices that created them, including reviews that have since closed.
func drawingReviewIDs(records []storedChangeCard, owner string) map[string]struct{} {
	var ids map[string]struct{}
	for _, record := range records {
		if record.owner != owner || len(record.architectureRepairs) == 0 {
			continue
		}
		if ids == nil {
			ids = make(map[string]struct{})
		}
		for _, repair := range record.architectureRepairs {
			ids[repair.ChangeID] = struct{}{}
		}
	}
	return ids
}

// isActiveWorkspaceProposal reports whether changeID is owner's active target
// of .highbay-draft in records. When 4-layer Studio cards carry monotonic
// draftSeq values (assigned exclusively on ProposeChange and ReviseChange, never
// updated by Skeptic reviews, Decision answers, or layout saves), only the
// unconfirmed proposal holding the maximum draftSeq across all of owner's cards
// receives workspace refresh_story diagnostics.
func isActiveWorkspaceProposal(
	records []storedChangeCard, owner, changeID string, repairs map[string]struct{},
) bool {
	active, sequence := activeWorkspaceProposal(records, owner, repairs)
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
func activeWorkspaceProposal(
	records []storedChangeCard, owner string, repairs map[string]struct{},
) (changeRevision, uint64) {
	var active *storedChangeCard
	var activeSequence, maxSequence uint64
	for i := range records {
		rec := &records[i]
		if rec.owner != owner {
			continue
		}
		if _, separateSource := repairs[rec.card.ChangeID]; separateSource {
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

// nextDraftSeqLocked numbers the next Studio publication on record, or a review
// that starts when the person changes a Decision within the same publication.
// The number is above every number the change still holds, so a saved version
// never shares one with a later draft, even while another change is unreadable.
// It returns an error when the card store cannot be read. Callers hold c.mu.
func (c *ControlPlane) nextDraftSeqLocked(record storedChangeCard) (uint64, error) {
	if c.lastDraftSeq == 0 {
		records, _, err := c.cards.scan()
		if err != nil {
			return 0, fmt.Errorf("read the saved draft numbers: %w", err)
		}
		for _, saved := range records {
			c.lastDraftSeq = max(c.lastDraftSeq, saved.highestDraftSeq())
		}
	}
	c.lastDraftSeq = max(c.lastDraftSeq, record.highestDraftSeq()) + 1
	return c.lastDraftSeq, nil
}

// highestDraftSeq returns the highest draft or review number the change holds,
// including those of versions that left its current slots.
func (record storedChangeCard) highestDraftSeq() uint64 {
	highest := max(record.draftSeq, record.skepticPass.DraftSeq, record.earlyAgreementReview.DraftSeq)
	if record.proposed != nil {
		highest = max(highest, record.proposed.draftSeq, record.proposed.skepticPass.DraftSeq)
	}
	for _, waived := range record.waivedReviewHistory {
		highest = max(highest, waived.DraftSeq)
	}
	for _, past := range record.designHistory {
		highest = max(highest, past.Revision.DraftSeq, past.Revision.SkepticPass.DraftSeq)
	}
	return highest
}

// activeProposalOpState returns the bound workspace's Story refresh operation
// state and diagnostic when changeID is owner's active open proposal.
func (c *ControlPlane) activeProposalOpState(
	owner, changeID, wsDir string,
	wsDev, wsIno uint64,
) (string, *genhighbay.StudioDesignDiagnostic) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.activeProposalOpStateLocked(owner, changeID, wsDir, wsDev, wsIno)
}

// activeProposalOpStateLocked is activeProposalOpState while the caller holds c.mu.
func (c *ControlPlane) activeProposalOpStateLocked(
	owner, changeID, wsDir string,
	wsDev, wsIno uint64,
) (string, *genhighbay.StudioDesignDiagnostic) {
	records, _, err := c.cards.scan()
	if err != nil {
		return "", nil
	}
	return c.proposalOpState(records, owner, changeID, wsDir, wsDev, wsIno)
}

// proposalOpState selects the evaluation for the source of the saved proposal.
// An ordinary proposal receives the shared draft's state only while active.
func (c *ControlPlane) proposalOpState(
	records []storedChangeCard, owner, changeID, wsDir string,
	wsDev, wsIno uint64,
) (string, *genhighbay.StudioDesignDiagnostic) {
	key := storyRefreshKey{owner: owner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}
	repairs := drawingReviewIDs(records, owner)
	if _, separateSource := repairs[changeID]; separateSource {
		key.source = drawingReviewRefreshTarget(changeID)
	} else if !isActiveWorkspaceProposal(records, owner, changeID, repairs) {
		return "", nil
	}
	return c.storyOpStateAt(key)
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

// agreementServiceChanges compares authored and evaluated inputs, then adds
// authorized migration repairs. It also checks whether a project refresh can
// reuse the existing Agreement's finished Flow from the same changed files.
func (c *ControlPlane) agreementServiceChanges(
	ctx context.Context, baseline *studioBaseline, proposal storedRevision, workflow *evaluationWorkflow,
) ([]designeval.ServiceChange, error) {
	changes, authoredChanged, err := c.authoredAgreementServiceChanges(ctx, *baseline, proposal, workflow)
	if err != nil || workflow == nil || baseline.state != baselineEvaluated {
		return changes, err
	}
	if baseline.refreshPreservesRequest && len(changes) == 0 && !authoredChanged {
		baseline.refreshesProjectSource, err = c.cards.sameRefreshedAgreementDesign(*baseline, proposal)
		if err != nil {
			return nil, err
		}
	}
	if !baseline.migrationAtStartingCommit {
		return changes, nil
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

// authoredAgreementServiceChanges compares the saved inputs without reading the
// live checkout. It reports changed authored files, including Suite scenarios
// that do not themselves assign work to a service.
func (c *ControlPlane) authoredAgreementServiceChanges(
	ctx context.Context, baseline studioBaseline, proposal storedRevision, workflow *evaluationWorkflow,
) ([]designeval.ServiceChange, bool, error) {
	if workflow == nil || baseline.state == baselineNone {
		return nil, false, nil
	}
	paths, err := c.cards.changedDesignCommitPaths(ctx, baseline.designCommit, proposal.designCommit)
	if err != nil {
		return nil, false, err
	}
	paths = slices.DeleteFunc(paths, isModuleManifest)
	authoredChanged := len(paths) > 0
	paths = slices.DeleteFunc(paths, isDraftSuitePath)
	if baseline.state == baselineAuthored {
		return designeval.AuthoredServiceChanges(workflow.Services.Keys(), paths), authoredChanged, nil
	}
	return designeval.CompareServiceInputs(baseline.workflow.Services, workflow.Services, paths), authoredChanged, nil
}

// evaluateProjectCommitBaseline evaluates the committed 4-layer system design
// at commit once during ProposeChange. It propagates actual Git, workspace, or
// context errors, and Go commands that may still run. It keeps the committed
// authored design when evaluation fails, so recovery can distinguish a new
// system from one that needs repair.
func (c *ControlPlane) evaluateProjectCommitBaseline(
	ctx context.Context,
	commit string, reviewArchitecture bool,
) (*designeval.SystemEvaluation, preparedDesignCommit, *importguard.ServiceSourceLayout, error) {
	if commit == "" {
		return nil, preparedDesignCommit{}, nil, nil
	}
	wsDir, _, _ := c.currentWorkspaceTarget()
	if wsDir == "" {
		return nil, preparedDesignCommit{}, nil, nil
	}
	repo, prefix, _, err := currentProjectCommit(ctx, wsDir)
	if err != nil {
		return nil, preparedDesignCommit{}, nil, err
	}
	if repo == "" {
		return nil, preparedDesignCommit{}, nil, nil
	}
	authored, entryDir, err := committedDesignAt(ctx, wsDir, repo, prefix, commit)
	if err != nil {
		return nil, preparedDesignCommit{}, nil, err
	}
	if len(authored) == 0 {
		if reviewArchitecture {
			return nil, preparedDesignCommit{}, &importguard.ServiceSourceLayout{
				EntryDir: entryDir, Inventory: importguard.Inventory{},
			}, nil
		}
		return nil, preparedDesignCommit{}, nil, nil
	}
	goModBytes, hasMod, err := readGitBlob(ctx, repo, commit, prefix+"go.mod")
	if err != nil {
		return nil, preparedDesignCommit{}, nil, err
	}
	goSumBytes, hasSum, err := readGitBlob(ctx, repo, commit, prefix+"go.sum")
	if err != nil {
		return nil, preparedDesignCommit{}, nil, err
	}
	manifests := make(map[string]string, 2)
	if hasMod {
		manifests["go.mod"] = string(goModBytes)
	}
	if hasSum {
		manifests["go.sum"] = string(goSumBytes)
	}
	var eval *designeval.SystemEvaluation
	var layout *importguard.ServiceSourceLayout
	if hasMod && hasSum {
		snapshot := designeval.SystemSnapshot{
			Authored: authored, Manifests: manifests, EntryDir: entryDir,
		}
		var plan designeval.ServicePackagePlan
		if reviewArchitecture {
			eval, plan, err = c.evaluateSystemPackagePlanAt(ctx, repo, prefix, commit, "", snapshot)
		} else {
			eval, err = c.evaluateSystemAt(ctx, repo, prefix, commit, "", snapshot)
		}
		if err != nil {
			if failure := baselineEvaluationFailure(ctx, err); failure != nil {
				return nil, preparedDesignCommit{}, nil, failure
			}
			eval = nil
		} else if reviewArchitecture {
			layout, err = c.originalSourceLayout(ctx, repo, prefix, commit, entryDir, eval, plan)
			if err != nil {
				return nil, preparedDesignCommit{}, nil, err
			}
		}
	}
	maps.Copy(authored, manifests)
	source := gitread.NewModuleSource(ctx, repo, prefix, commit)
	names, err := designeval.EmbeddedDesignPaths(ctx, authored, source, entryDir)
	var prepared preparedDesignCommit
	if err == nil {
		prepared, err = c.cards.prepareDesignTree(ctx, authored, entryDir, embeddedDesignInputs{names: names, source: source})
	}
	return eval, prepared, layout, errors.Join(err, source.Close())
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
