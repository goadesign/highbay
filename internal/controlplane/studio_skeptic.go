// This file implements Skeptic finding carry-forward, target_key change
// detection across 4-layer SystemEvaluations, and model-family diversity checks
// for System Studio.
package controlplane

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// mergeSubmittedSkepticFindings merges newly submitted Skeptic findings onto
// existing findings, validating target_key against beforeTargets when available,
// preserving dismissed_reason and stable finding_NN IDs when (target_key, title)
// matches an earlier finding, and computing stale_target on A -> B carry-forward.
func mergeSubmittedSkepticFindings(
	existing []*genhighbay.SkepticFindingItem,
	submitted []*genhighbay.SkepticFindingInput,
	reviewedRevision string,
	beforeTargets, afterTargets map[string]string,
	hasBeforeTargets, isExactLatest bool,
) ([]*genhighbay.SkepticFindingItem, error) {
	if hasBeforeTargets {
		for i, in := range submitted {
			if _, ok := beforeTargets[in.TargetKey]; !ok {
				return nil, fmt.Errorf(
					"findings[%d].target_key %q does not match any Flow, Step, Area, Service, Container, Decision, Stream, Pool, or C4 Relationship in reviewed_revision %q",
					i, in.TargetKey, reviewedRevision,
				)
			}
		}
	}

	out := make([]*genhighbay.SkepticFindingItem, 0, len(existing)+len(submitted))
	byKeyTitle := make(map[[2]string]*genhighbay.SkepticFindingItem, len(existing))
	for _, old := range existing {
		if old == nil {
			continue
		}
		cloned := cloneSingleSkepticFinding(old)
		out = append(out, cloned)
		byKeyTitle[[2]string{cloned.TargetKey, cloned.Title}] = cloned
	}

	nextNum := nextSkepticFindingNumber(out)
	for _, in := range submitted {
		stale := false
		if !isExactLatest {
			beforeFP, okBefore := beforeTargets[in.TargetKey]
			afterFP, okAfter := afterTargets[in.TargetKey]
			stale = !hasBeforeTargets || !okBefore || !okAfter || beforeFP == "" || beforeFP != afterFP
		}
		key := [2]string{in.TargetKey, in.Title}
		if match, ok := byKeyTitle[key]; ok {
			match.Status = in.Status
			match.SkepticView = in.SkepticView
			match.ReviewedRevision = reviewedRevision
			match.StaleTarget = stale
			continue
		}
		id := fmt.Sprintf("finding_%02d", nextNum)
		nextNum++
		item := &genhighbay.SkepticFindingItem{
			ID:               id,
			TargetKey:        in.TargetKey,
			Status:           in.Status,
			Title:            in.Title,
			SkepticView:      in.SkepticView,
			ReviewedRevision: reviewedRevision,
			StaleTarget:      stale,
		}
		out = append(out, item)
		byKeyTitle[key] = item
	}
	return out, nil
}

// nextSkepticFindingNumber returns 1 plus the highest numeric suffix among
// finding_NN identifiers in findings.
func nextSkepticFindingNumber(findings []*genhighbay.SkepticFindingItem) int {
	maxNum := 0
	for _, f := range findings {
		if f == nil {
			continue
		}
		if numStr, ok := strings.CutPrefix(f.ID, "finding_"); ok {
			if n, err := strconv.Atoi(numStr); err == nil && n > maxNum {
				maxNum = n
			}
		}
	}
	return maxNum + 1
}

// linkSkepticFindingsToDecisions sets AddressedByDecisionKey on each finding
// referenced by a StudioDecisionItem.AddressesFindingID.
func linkSkepticFindingsToDecisions(
	findings []*genhighbay.SkepticFindingItem,
	decisions []*genhighbay.StudioDecisionItem,
) {
	byFindingID := make(map[string]string, len(decisions))
	for _, dec := range decisions {
		if dec != nil && dec.AddressesFindingID != nil && *dec.AddressesFindingID != "" {
			if _, exists := byFindingID[*dec.AddressesFindingID]; !exists {
				byFindingID[*dec.AddressesFindingID] = dec.Key
			}
		}
	}
	for _, f := range findings {
		if f == nil {
			continue
		}
		if decKey, ok := byFindingID[f.ID]; ok {
			k := decKey
			f.AddressedByDecisionKey = &k
		} else {
			f.AddressedByDecisionKey = nil
		}
	}
}

// allTargetFingerprints computes deterministic SHA-256 JSON digests for every
// addressable Flow, Step, Area, Service, Container, Decision, Stream, Pool, and
// C4 Relationship key inside sysEval.
func allTargetFingerprints(sysEval *designeval.SystemEvaluation) map[string]string {
	if sysEval == nil {
		return nil
	}
	out := make(map[string]string)
	for _, area := range sysEval.Areas {
		if area != nil && area.Key != "" {
			out[area.Key] = jsonFingerprint(area)
		}
	}
	for _, flow := range sysEval.Flows {
		if flow == nil || flow.Key == "" {
			continue
		}
		out[flow.Key] = jsonFingerprint(flow)
		for _, step := range flow.Steps {
			if step == nil || step.Key == "" {
				continue
			}
			fp := jsonFingerprint(step)
			if _, exists := out[step.Key]; !exists {
				out[step.Key] = fp
			}
			out[flow.Key+"."+step.Key] = fp
		}
	}
	for _, sc := range sysEval.ServiceContracts {
		if sc == nil {
			continue
		}
		fp := jsonFingerprint(sc)
		if sc.ServiceKey != "" {
			out[sc.ServiceKey] = fp
		}
		if sc.ContainerKey != nil && *sc.ContainerKey != "" {
			out[*sc.ContainerKey] = fp
		}
	}
	for key, cSnap := range sysEval.Structural.Containers {
		if key != "" {
			if _, exists := out[key]; !exists {
				out[key] = jsonFingerprint(cSnap)
			}
		}
	}
	for _, dec := range sysEval.Decisions {
		if dec != nil && dec.Key != "" {
			out[dec.Key] = jsonFingerprint(dec)
		}
	}
	for _, stream := range sysEval.PulseStreams {
		if stream != nil && stream.Key != "" {
			out[stream.Key] = jsonFingerprint(stream)
		}
	}
	for _, pool := range sysEval.PulsePools {
		if pool != nil && pool.Key != "" {
			out[pool.Key] = jsonFingerprint(pool)
		}
	}
	edgeLookups := make(map[string][]string)
	for lookupKey, edgeKeys := range sysEval.Bindings.EdgeKeys {
		for _, edgeKey := range edgeKeys {
			if edgeKey != "" {
				edgeLookups[edgeKey] = append(edgeLookups[edgeKey], lookupKey)
			}
		}
	}
	for edgeKey, lookups := range edgeLookups {
		slices.Sort(lookups)
		out[edgeKey] = jsonFingerprint(lookups)
	}
	return out
}

// targetKeyChangedOrRemoved reports whether targetKey was modified or removed
// between before and after during A -> B carry-forward.
func targetKeyChangedOrRemoved(before, after *designeval.SystemEvaluation, targetKey string) bool {
	if before == nil || after == nil {
		return true
	}
	beforeMap := allTargetFingerprints(before)
	afterMap := allTargetFingerprints(after)
	beforeFP, okBefore := beforeMap[targetKey]
	afterFP, okAfter := afterMap[targetKey]
	return !okBefore || !okAfter || beforeFP == "" || beforeFP != afterFP
}

// cloneRevisionTargets deep-copies a nested revision -> target_key -> digest map.
func cloneRevisionTargets(in map[string]map[string]string) map[string]map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]map[string]string, len(in))
	for rev, targets := range in {
		out[rev] = maps.Clone(targets)
	}
	return out
}

// skepticTriggerChanged reports whether transitioning from before to after
// altered service boundaries, security/Confirmation rules, or Flow structure
// (Plan §3.1 trigger 2).
func skepticTriggerChanged(before, after *designeval.SystemEvaluation) bool {
	if before == nil || after == nil {
		return before != after
	}
	if !reflect.DeepEqual(before.Structural, after.Structural) {
		return true
	}
	if len(before.Flows) != len(after.Flows) {
		return true
	}
	for i := range before.Flows {
		bf, af := before.Flows[i], after.Flows[i]
		if bf == nil || af == nil {
			if bf != af {
				return true
			}
			continue
		}
		if bf.Key != af.Key || bf.Complete != af.Complete ||
			len(bf.Steps) != len(af.Steps) || len(bf.Branches) != len(af.Branches) {
			return true
		}
		for j := range bf.Steps {
			bs, as := bf.Steps[j], af.Steps[j]
			if bs.Key != as.Key || bs.Kind != as.Kind ||
				bs.RequiresConfirmation != as.RequiresConfirmation ||
				!slices.Equal(bs.After, as.After) ||
				derefStr(bs.AreaKey) != derefStr(as.AreaKey) ||
				derefStr(bs.ByAgent) != derefStr(as.ByAgent) {
				return true
			}
		}
	}
	return false
}

// cloneSkepticFindings deep-copies a slice of SkepticFindingItem pointers.
func cloneSkepticFindings(in []*genhighbay.SkepticFindingItem) []*genhighbay.SkepticFindingItem {
	if len(in) == 0 {
		return nil
	}
	out := make([]*genhighbay.SkepticFindingItem, 0, len(in))
	for _, item := range in {
		if item != nil {
			out = append(out, cloneSingleSkepticFinding(item))
		}
	}
	return out
}

// cloneSingleSkepticFinding deep-copies one SkepticFindingItem.
func cloneSingleSkepticFinding(in *genhighbay.SkepticFindingItem) *genhighbay.SkepticFindingItem {
	cp := *in
	if in.AddressedByDecisionKey != nil {
		s := *in.AddressedByDecisionKey
		cp.AddressedByDecisionKey = &s
	}
	if in.DismissedReason != nil {
		s := *in.DismissedReason
		cp.DismissedReason = &s
	}
	return &cp
}

// isCompleteStudioDraft reports whether sysEval represents a complete 4-layer
// Studio draft eligible to trigger an independent Skeptic pass (succeeded with
// zero diagnostics and, when Flows exist, at least one complete Flow).
func isCompleteStudioDraft(sysEval *designeval.SystemEvaluation) bool {
	if sysEval == nil || sysEval.Outcome != designeval.OutcomeSucceeded || len(sysEval.Diagnostics) > 0 {
		return false
	}
	if len(sysEval.Flows) == 0 {
		return true
	}
	for _, flow := range sysEval.Flows {
		if flow != nil && flow.Complete {
			return true
		}
	}
	return false
}

// isDecisionResolvedForAgreement reports whether ans satisfies Agreement:
// either confirmed directly or superseded by a later Decision that is itself
// resolved for Agreement (without cycles).
func isDecisionResolvedForAgreement(
	ans *genhighbay.DecisionAnswerStateItem,
	answersByKey map[string]*genhighbay.DecisionAnswerStateItem,
) bool {
	seen := map[string]bool{}
	for cur := ans; cur != nil; {
		if seen[cur.DecisionKey] {
			return false
		}
		seen[cur.DecisionKey] = true
		switch cur.Status {
		case decisionStatusConfirmed:
			return true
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
func uniqueUnfinishedFlowKeys(flows []*genhighbay.StudioFlowItem) map[string]bool {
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

// checkStudioFlowOrExampleChange enforces Plan §1.3 Rule 2: every agreed
// 4-layer Studio revision must declare at least one complete Flow, and when
// revising an existing 4-layer baseline must either add/modify a complete Flow
// or add/modify an Example on an existing complete Flow exercising each changed service.
func checkStudioFlowOrExampleChange(
	baselineEval *designeval.SystemEvaluation,
	baselineAuthored map[string]string,
	afterEval *designeval.SystemEvaluation,
	afterDesignSource string,
) error {
	completeAfter := make(map[string]*genhighbay.StudioFlowItem)
	for _, f := range afterEval.Flows {
		if f != nil && f.Complete {
			completeAfter[f.Key] = f
		}
	}
	if len(completeAfter) == 0 {
		return fmt.Errorf("at least one Studio Flow must reach a complete outcome before confirming Agreement")
	}
	if baselineEval == nil || (len(baselineEval.Flows) == 0 && len(baselineEval.ServiceContracts) == 0) {
		return nil
	}

	completeBefore := make(map[string]*genhighbay.StudioFlowItem)
	for _, f := range baselineEval.Flows {
		if f != nil && f.Complete {
			completeBefore[f.Key] = f
		}
	}

	for key, afterFlow := range completeAfter {
		beforeFlow, existed := completeBefore[key]
		if !existed || !sameFinishedFlowStructure(beforeFlow, afterFlow) {
			return nil
		}
	}

	var afterAuthored map[string]string
	if afterDesignSource != "" {
		var decoded map[string]string
		if err := json.Unmarshal([]byte(afterDesignSource), &decoded); err == nil {
			afterAuthored = decoded
		}
	}
	changedServices := designeval.AffectedServices(baselineEval, afterEval, baselineAuthored, afterAuthored)
	if len(changedServices) == 0 {
		for key, afterFlow := range completeAfter {
			beforeFlow := completeBefore[key]
			if beforeFlow == nil || !sameFlowExamples(beforeFlow.Examples, afterFlow.Examples) {
				return nil
			}
		}
		return fmt.Errorf("4-layer system design modifies no finished Flow, Flow Example, or service contract relative to the base design; add or update a finished Flow or Example before confirming Agreement")
	}

	afterContracts := make(map[string]*genhighbay.StudioServiceContractItem, len(afterEval.ServiceContracts))
	for _, sc := range afterEval.ServiceContracts {
		if sc != nil {
			afterContracts[sc.ServiceKey] = sc
		}
	}
	for _, svc := range changedServices {
		sc := afterContracts[svc]
		if !hasChangedExampleTouchingService(completeBefore, completeAfter, svc, sc) {
			return fmt.Errorf(
				"Day-2 change modifies service %q without updating any Flow structure; add or update an Example on a finished Flow exercising %q before confirming Agreement",
				svc, svc,
			)
		}
	}
	return nil
}

// sameFinishedFlowStructure compares two complete StudioFlowItems ignoring Examples.
func sameFinishedFlowStructure(a, b *genhighbay.StudioFlowItem) bool {
	if a == nil || b == nil {
		return a == b
	}
	cpA := *a
	cpB := *b
	cpA.Examples = nil
	cpB.Examples = nil
	return jsonFingerprint(cpA) == jsonFingerprint(cpB)
}

// sameFlowExamples reports whether two StudioFlowExampleItem slices are identical.
func sameFlowExamples(a, b []*genhighbay.StudioFlowExampleItem) bool {
	return jsonFingerprint(a) == jsonFingerprint(b)
}

// hasChangedExampleTouchingService reports whether at least one complete Flow
// touching svc (via AreaKeys or step Calls) has a new or modified Example.
func hasChangedExampleTouchingService(
	beforeFlows, afterFlows map[string]*genhighbay.StudioFlowItem,
	svc string,
	sc *genhighbay.StudioServiceContractItem,
) bool {
	areas := map[string]bool{}
	if sc != nil {
		for _, a := range sc.AreaKeys {
			areas[a] = true
		}
	}
	for key, afterFlow := range afterFlows {
		touches := false
		for _, st := range afterFlow.Steps {
			if st == nil {
				continue
			}
			if st.AreaKey != nil && areas[*st.AreaKey] {
				touches = true
				break
			}
			for _, call := range st.Calls {
				if call != nil && call.ServiceKey == svc {
					touches = true
					break
				}
			}
			if touches {
				break
			}
		}
		if !touches {
			continue
		}
		beforeFlow := beforeFlows[key]
		if beforeFlow == nil || !sameFlowExamples(beforeFlow.Examples, afterFlow.Examples) {
			return true
		}
	}
	return false
}

// validateStudioAgreementGate enforces the 4-layer System Studio Agreement
// rules before ConfirmIntent adopts or confirms base: zero evaluation errors or
// diagnostics on declared Services, Containers, Docs, and finished Flows,
// at least one new/modified finished Flow (or a new/modified Example on an
// existing finished Flow exercising each changed Day-2 service), every
// Decision on finished Flows confirmed (or superseded by a later confirmed
// Decision), every non-stale landed Skeptic needs_decision finding dismissed or
// addressed by a confirmed Decision, and Skeptic review either finished or
// explicitly waived while pending/running.
func validateStudioAgreementGate(
	base storedRevision,
	baselineEval *designeval.SystemEvaluation,
	baselineAuthored map[string]string,
	waiveSkeptic bool,
) (string, error) {
	if base.systemEval == nil {
		if waiveSkeptic {
			return "", errors.New("waive_skeptic applies only to 4-layer System Studio revisions with a pending or running Skeptic review")
		}
		return base.skepticStatus, nil
	}

	status := cmp.Or(base.skepticStatus, skepticStatusPending)
	switch status {
	case skepticStatusReviewed, skepticStatusSameModelFamily, skepticStatusDidNotRun,
		skepticStatusWaivedWhileRunning, skepticStatusPending, skepticStatusRunning:
	default:
		return "", fmt.Errorf("unknown skeptic_status %q", status)
	}

	readiness := computeStudioAgreementReadiness(
		base,
		baselineEval,
		baselineAuthored,
		cmp.Or(base.systemEval.Outcome, storyRefreshStateSucceeded),
		base.systemEval.Diagnostics,
		status,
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

// computeStudioAgreementReadiness computes the canonical StudioAgreementReadiness
// for a proposed revision, ordering blockers by priority: user choices first
// (decision, review_note), then evaluation state (evaluation_failed,
// evaluation_not_run), then team obligations (diagnostic, missing_specification,
// missing_flow_or_example), and skeptic_running last only when no other blocker exists.
func computeStudioAgreementReadiness(
	base storedRevision,
	baselineEval *designeval.SystemEvaluation,
	baselineAuthored map[string]string,
	refreshState string,
	allDiagnostics []*genhighbay.StudioDesignDiagnosticItem,
	skepticStatus string,
) *genhighbay.StudioAgreementReadiness {
	blockers := []*genhighbay.StudioAgreementBlockerItem{}
	var unfinishedFlows map[string]bool
	if base.systemEval != nil {
		unfinishedFlows = uniqueUnfinishedFlowKeys(base.systemEval.Flows)
	}

	answersByKey := make(map[string]*genhighbay.DecisionAnswerStateItem, len(base.decisionAnswers))
	for _, ans := range base.decisionAnswers {
		if ans != nil {
			answersByKey[ans.DecisionKey] = ans
		}
	}

	// 1. User decisions on finished Flows.
	if base.systemEval != nil {
		for _, dec := range base.systemEval.Decisions {
			if dec == nil || (dec.FlowKey != "" && unfinishedFlows[dec.FlowKey]) {
				continue
			}
			decKey := dec.Key
			ans := answersByKey[decKey]
			if ans == nil {
				blockers = append(blockers, &genhighbay.StudioAgreementBlockerItem{
					Kind:      "decision",
					TargetKey: &decKey,
					Message:   fmt.Sprintf("decision %q (%s) has no recorded answer; choose an option before confirming Agreement", dec.Key, dec.Prompt),
				})
				continue
			}
			if isDecisionResolvedForAgreement(ans, answersByKey) {
				continue
			}
			var msg string
			switch ans.Status {
			case decisionStatusSuperseded:
				msg = fmt.Sprintf("decision %q was superseded (%s) and must be reconfirmed before confirming Agreement", dec.Key, cmp.Or(derefStr(ans.SupersededBy), "updated draft"))
			case decisionStatusOptionsUpdated:
				msg = fmt.Sprintf("decision %q options changed since your answer was recorded; reconfirm your choice before confirming Agreement", dec.Key)
			case decisionStatusDraft:
				msg = fmt.Sprintf("decision %q selected exploratory draft option %q; ask your Architect to model its concrete contract/C4 effect and revise the change before confirming Agreement", dec.Key, ans.Answer)
			default:
				msg = fmt.Sprintf("decision %q answer %q is still waiting on the Architect (%s); revise and verify the draft before confirming Agreement", dec.Key, ans.Answer, ans.Status)
			}
			blockers = append(blockers, &genhighbay.StudioAgreementBlockerItem{
				Kind:      "decision",
				TargetKey: &decKey,
				Message:   msg,
			})
		}
	}

	// 2. Landed non-stale Skeptic needs_decision review notes (never waived by waive_skeptic).
	findings := cloneSkepticFindings(base.skepticFindings)
	if base.systemEval != nil {
		linkSkepticFindingsToDecisions(findings, base.systemEval.Decisions)
	}
	for _, f := range findings {
		if f == nil || f.Status != "needs_decision" || f.StaleTarget {
			continue
		}
		if f.DismissedReason != nil && strings.TrimSpace(*f.DismissedReason) != "" {
			continue
		}
		if f.AddressedByDecisionKey != nil && isDecisionResolvedForAgreement(answersByKey[*f.AddressedByDecisionKey], answersByKey) {
			continue
		}
		fid := f.ID
		blockers = append(blockers, &genhighbay.StudioAgreementBlockerItem{
			Kind:      "review_note",
			TargetKey: &fid,
			Message: fmt.Sprintf(
				"Skeptic finding %q (%s) requires resolution: answer its linked Decision or dismiss it with a reason before confirming Agreement (Agree without review never waives landed findings)",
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
		msg := "4-layer system design evaluation failed; fix the design compilation errors and run refresh_story before confirming Agreement"
		for _, d := range allDiagnostics {
			if d != nil && d.Code == "compile_error" && d.Message != "" {
				msg = fmt.Sprintf("4-layer system design evaluation failed: %s", d.Message)
				break
			}
		}
		blockers = append(blockers, &genhighbay.StudioAgreementBlockerItem{
			Kind:    "evaluation_failed",
			Message: msg,
		})
	case evalNotRun:
		msg := "4-layer system design has not been evaluated yet; run refresh_story before confirming Agreement"
		if refreshState == storyRefreshStateRunning {
			msg = "4-layer system design evaluation is currently running; wait for it to finish before confirming Agreement"
		}
		blockers = append(blockers, &genhighbay.StudioAgreementBlockerItem{
			Kind:    "evaluation_not_run",
			Message: msg,
		})
	}

	// 5 & 6. Non-exempt 4-layer diagnostics and missing service specifications.
	if base.systemEval != nil && !evalFailed && !evalNotRun {
		var diagBlockers, specBlockers []*genhighbay.StudioDesignDiagnosticItem
		for _, d := range allDiagnostics {
			if d == nil || d.Code == "compile_error" || isExemptUnfinishedFlowDiagnostic(d, unfinishedFlows) {
				continue
			}
			if d.Code == "missing_service_doc" {
				specBlockers = append(specBlockers, d)
			} else {
				diagBlockers = append(diagBlockers, d)
			}
		}
		for _, d := range diagBlockers {
			var target *string
			if d.TargetKey != nil {
				t := *d.TargetKey
				target = &t
			}
			blockers = append(blockers, &genhighbay.StudioAgreementBlockerItem{
				Kind:      "diagnostic",
				TargetKey: target,
				Message: fmt.Sprintf(
					"4-layer system design still has unresolved diagnostic [%s]: %s; ask your Architect to resolve it and revise the change before confirming Agreement",
					d.Code, d.Message,
				),
			})
		}
		for _, d := range specBlockers {
			var target *string
			if d.TargetKey != nil {
				t := *d.TargetKey
				target = &t
			}
			blockers = append(blockers, &genhighbay.StudioAgreementBlockerItem{
				Kind:      "missing_specification",
				TargetKey: target,
				Message:   d.Message,
			})
		}

		// 7. Finished Flow / Day-2 service Example requirement.
		if err := checkStudioFlowOrExampleChange(baselineEval, baselineAuthored, base.systemEval, base.designSource); err != nil {
			blockers = append(blockers, &genhighbay.StudioAgreementBlockerItem{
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
			Blockers: []*genhighbay.StudioAgreementBlockerItem{
				{
					Kind:    "skeptic_running",
					Message: "Skeptic review is still pending or running; wait for submit_design_review or set waive_skeptic=true (Agree without review)",
				},
			},
		}
	}

	return &genhighbay.StudioAgreementReadiness{
		State:    "ready",
		Blockers: []*genhighbay.StudioAgreementBlockerItem{},
	}
}

// isExemptUnfinishedFlowDiagnostic reports whether d is an unbound Story draft
// note scoped via flow_key to an unfinished Flow (exempt from blocking
// Agreement on finished Flows without colliding with service/C4 target_keys).
func isExemptUnfinishedFlowDiagnostic(
	d *genhighbay.StudioDesignDiagnosticItem,
	unfinishedFlows map[string]bool,
) bool {
	if d.Code != "unresolved_key" && d.Code != "missing_c4_edge" {
		return false
	}
	return d.FlowKey != nil && unfinishedFlows[*d.FlowKey]
}

// skepticReviewedStatus returns "same_model_family" when guide and skeptic use
// the same coding-agent client family (or only one client family is installed),
// and "reviewed" otherwise.
func (c *ControlPlane) skepticReviewedStatus(ctx context.Context, owner string) string {
	if c.team.Service == nil || c.team.Owner != owner {
		return skepticStatusReviewed
	}
	snap, err := c.team.Service.ReadTeam(ctx)
	if err == nil && snap != nil {
		var guideClient, skepticClient string
		if ch := snap.SavedChoices["guide"]; ch != nil {
			guideClient = ch.Client
		}
		if ch := snap.SavedChoices["skeptic"]; ch != nil {
			skepticClient = ch.Client
		}
		for _, role := range snap.Roles {
			if role == nil || role.Choice == nil {
				continue
			}
			if role.Role == "guide" && guideClient == "" {
				guideClient = role.Choice.Client
			}
			if role.Role == "skeptic" && skepticClient == "" {
				skepticClient = role.Choice.Client
			}
		}
		if guideClient != "" && skepticClient != "" {
			if guideClient == skepticClient {
				return skepticStatusSameModelFamily
			}
			return skepticStatusReviewed
		}
	}
	if opts, optErr := c.team.Service.ListAgentOptions(ctx); optErr == nil && len(opts) > 0 {
		families := make(map[string]bool, len(opts))
		for _, o := range opts {
			if o != nil && o.Client != "" {
				families[o.Client] = true
			}
		}
		if len(families) == 1 {
			return skepticStatusSameModelFamily
		}
	}
	return skepticStatusReviewed
}

// triggerSkepticIfReady ensures the project's read-only Skeptic role is started
// whenever changeID holds a complete 4-layer Studio draft awaiting Skeptic
// review. When the Skeptic session cannot start (for example no supported
// coding agent is installed or client policy blocks launch), the revision's
// skeptic_status transitions to "did_not_run" so the caller's proposal/revision
// succeeds and Agreement remains unblocked with a truthful warning.
func (c *ControlPlane) triggerSkepticIfReady(ctx context.Context, owner, changeID string) (*genhighbay.ChangeCardResult, bool) {
	if c.team.Service == nil || c.team.Owner != owner {
		return nil, false
	}
	c.mu.RLock()
	record, exists, err := c.cards.load(changeID)
	c.mu.RUnlock()
	if err != nil || !exists || record.owner != owner {
		return nil, false
	}
	latest := record.latest()
	if latest.skepticStatus != skepticStatusPending || !isCompleteStudioDraft(latest.systemEval) {
		return nil, false
	}
	targetRev := latest.card.RequestRevision

	if err := c.team.Service.EnsureSkeptic(ctx); err == nil {
		return nil, false
	}

	c.mu.Lock()
	current, exists, err := c.cards.load(changeID)
	if err != nil || !exists || current.owner != owner {
		c.mu.Unlock()
		return nil, false
	}
	curLatest := current.latest()
	if curLatest.card.RequestRevision != targetRev || curLatest.skepticStatus != skepticStatusPending {
		c.mu.Unlock()
		return nil, false
	}
	didNotRun := skepticStatusDidNotRun
	if current.proposed != nil {
		current.proposed.skepticStatus = didNotRun
		current.proposed.card.SkepticStatus = &didNotRun
	} else {
		current.skepticStatus = didNotRun
		current.card.SkepticStatus = &didNotRun
	}
	if err := c.cards.save(current); err != nil {
		c.mu.Unlock()
		return nil, false
	}
	c.mu.Unlock()
	res, err := c.changeResult(ctx, current)
	if err != nil {
		return nil, false
	}
	return res, true
}

// resolveAgreementBaseline evaluates the 4-layer baseline design at
// base.madeFrom.Start.ProjectCommit outside c.mu when confirming an initial
// Studio revision against an existing repository commit. Proposal adoptions
// beside an already-confirmed revision compare directly against record.systemEval
// under c.mu inside confirmLocked.
func (c *ControlPlane) resolveAgreementBaseline(
	ctx context.Context,
	owner, changeID, requestRevision string,
) (string, *designeval.SystemEvaluation, map[string]string, error) {
	c.mu.RLock()
	record, ok, err := c.cards.load(changeID)
	c.mu.RUnlock()
	if err != nil || !ok || record.owner != owner {
		return "", nil, nil, nil
	}
	if record.proposed != nil || record.card.Status == StatusConfirmed || record.card.RequestRevision != requestRevision {
		return "", nil, nil, nil
	}
	if record.systemEval == nil || record.madeFrom == nil || record.madeFrom.Start.ProjectCommit == "" {
		return "", nil, nil, nil
	}

	wsDir, _, _ := c.currentWorkspaceTarget()
	repo, prefix, _, commitErr := currentProjectCommit(ctx, wsDir)
	if commitErr != nil || repo == "" {
		return "", nil, nil, nil
	}
	commit := record.madeFrom.Start.ProjectCommit
	authored, err := committedDesignAt(ctx, wsDir, repo, prefix, commit)
	if err != nil || !isFourLayerSystemSnapshot(authored) {
		return "", nil, nil, nil
	}
	goModBytes, hasMod, err := readGitBlob(ctx, repo, commit, prefix+"go.mod")
	if err != nil || !hasMod {
		return "", nil, nil, nil
	}
	manifests := map[string]string{"go.mod": string(goModBytes)}
	if goSumBytes, hasSum, sumErr := readGitBlob(ctx, repo, commit, prefix+"go.sum"); sumErr == nil && hasSum {
		manifests["go.sum"] = string(goSumBytes)
	}
	eval, err := c.evaluator.EvaluateSystem(ctx, authored, manifests)
	if err != nil {
		return "", nil, nil, err
	}
	return commit, eval, authored, nil
}
