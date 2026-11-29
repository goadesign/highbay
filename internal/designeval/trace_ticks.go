// This file compiles causal Story flows into per-step TraceTick simulation cues
// for Studio's "Step through" scrubber and verifies Decision Option structural
// deltas on the revision transition (R_before -> R_after) that applies an answer.
package designeval

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

type (
	// TraceFlowSpec is the causal flow input compiled into step-through TraceTicks.
	TraceFlowSpec struct {
		// Key is the Story-scoped flow identifier.
		Key string
		// Steps lists trunk steps in declaration order.
		Steps []TraceStepSpec
		// Branches lists named alternate causal paths in declaration order.
		Branches []TraceBranchSpec
	}

	// TraceBranchSpec describes one alternate branch inside a TraceFlowSpec.
	TraceBranchSpec struct {
		// Label is the branch identifier within the owning Flow.
		Label string
		// Steps lists the causal steps declared inside this branch in declaration order.
		Steps []TraceStepSpec
	}

	// TraceStepSpec describes one causal or legacy v1 step for tick compilation.
	TraceStepSpec struct {
		// Key is the Flow-scoped step key.
		Key string
		// Kind is "start", "step", "outcome", "trigger", "happens", or "reaction".
		Kind string
		// IsOutcome marks a Happens or Reaction step as an observable Flow outcome.
		IsOutcome bool
		// AreaKey is the optional Story Area key assigned to this step.
		AreaKey string
		// AfterKeys lists explicit causal predecessor step keys.
		AfterKeys []string
		// Calls lists cross-layer service/MCP calls invoked by this step.
		Calls []TraceCallRef
		// Publications lists Pulse stream publications emitted by this step.
		Publications []TraceStreamRef
		// Dispatches lists Pulse pool job dispatches queued by this step.
		Dispatches []TracePoolRef
		// Processes names the Pulse pool job handled by this step when applicable.
		Processes *TracePoolRef
	}

	// TraceCallRef names a Goa service method or MCP tool invoked by a step.
	TraceCallRef struct {
		// ServiceKey names the target Goa Service / C4 Container key.
		ServiceKey string
		// OperationKey names the invoked method or MCP tool.
		OperationKey string
	}

	// TraceStreamRef names a Pulse stream topic published by a step.
	TraceStreamRef struct {
		// StreamKey names the Pulse Stream key.
		StreamKey string
		// Topic names the published event topic.
		Topic string
	}

	// TracePoolRef names a Pulse worker-pool job dispatched or processed by a step.
	TracePoolRef struct {
		// PoolKey names the Pulse Pool key.
		PoolKey string
		// JobKey names the job type key.
		JobKey string
	}

	// TraceExampleSpec supplies concrete payload values overlaid onto TraceStepCues.
	TraceExampleSpec struct {
		// Key is the Example identifier.
		Key string
		// Input is shown on initiating Start/Trigger steps unless StepValues overrides it.
		Input string
		// StepValues maps explicit step keys to intermediate payload summaries.
		StepValues map[string]string
		// Expect is shown on Outcome steps unless StepValues overrides it.
		Expect string
	}

	// CrossLayerBindings supplies resolved C4 containers, edges, and operations
	// when architecture layers coexist with Story declarations.
	CrossLayerBindings struct {
		// AreaContainers maps Story Area keys to C4 Container keys.
		AreaContainers map[string]string
		// Containers holds the set of declared C4 Container keys.
		Containers map[string]bool
		// EdgeKeys maps canonical binding keys (see CallEdgeLookupKey, StreamEdgeLookupKey,
		// PoolEdgeLookupKey) to C4 relationship keys/IDs.
		EdgeKeys map[string]string
		// Operations holds declared "service.op", "stream.topic", and "pool.job" contracts.
		Operations map[string]bool
	}

	// TraceTick groups all causal steps executing at the same topological tick
	// along either the trunk path (BranchID == "") or a named alternate branch.
	TraceTick struct {
		// TickIndex is the 0-based causal rank within this trunk or branch path.
		TickIndex int `json:"tick_index"`
		// BranchID is "" for the trunk path or the Branch label for an alternate path.
		BranchID string `json:"branch_id,omitempty"`
		// Steps lists each step firing in this tick with its own C4 and contract cues.
		Steps []TraceStepCue `json:"steps"`
	}

	// TraceStepCue carries the per-step visual and contract cues for one step in a TraceTick.
	TraceStepCue struct {
		// StepKey is the Flow-scoped step key.
		StepKey string `json:"step_key"`
		// AreaKey is the optional Story Area key.
		AreaKey string `json:"area_key,omitempty"`
		// ContainerKey is the resolved C4 Container key when bound.
		ContainerKey string `json:"container_key,omitempty"`
		// C4EdgeKey is the resolved C4 relationship key/ID traversed by this step when bound.
		C4EdgeKey string `json:"c4_edge_key,omitempty"`
		// ContractRef summarizes the primary method, tool, stream topic, or pool job exercised.
		ContractRef string `json:"contract_ref,omitempty"`
		// ValueSummary carries the concrete Example Input, StepValue, or Expect string at this step.
		ValueSummary string `json:"value_summary,omitempty"`
		// Unbound is true when the step has no resolved C4 Container or references an undeclared contract.
		Unbound bool `json:"unbound,omitempty"`
	}

	// StructuralSnapshot captures the evaluated structural facts compared across
	// a revision transition R_before -> R_after when verifying a Decision Option.
	StructuralSnapshot struct {
		// Containers maps C4 Container key to its kind and canonical summary/content digest.
		Containers map[string]ContainerSnap
		// Calls maps CallSnapKey(caller, target, operation) to its transport ("grpc", "http", "mcp").
		Calls map[string]string
		// Streams holds "streamKey|topic" entries present in the evaluated design.
		Streams map[string]bool
		// Confirmations holds step keys gated by RequiresConfirmation.
		Confirmations map[string]bool
		// AreaContainers maps Story Area keys to their assigned C4 Container keys.
		AreaContainers map[string]string
	}

	// ContainerSnap records a C4 Container's kind and structural fingerprint.
	ContainerSnap struct {
		// Kind is "service", "agent", "mcp", "store", or "external".
		Kind string
		// Fingerprint is a deterministic digest over the container's declared state/contracts.
		Fingerprint string
	}

	// OptionExpectation describes the chosen Decision Option's declared structural changes.
	OptionExpectation struct {
		// OptionLabel is the human-facing option label selected by the user.
		OptionLabel string
		// Draft is true when the chosen option was declared via DraftOption without deltas.
		Draft bool
		// NoStructuralChange is true when Option explicitly declared NoStructuralChange().
		NoStructuralChange bool
		// Deltas lists the atomic structural assertions declared on the Option.
		Deltas []OptionDeltaSpec
	}

	// OptionDeltaSpec mirrors story/expr.OptionDeltaExpr on the host evaluator side.
	OptionDeltaSpec struct {
		// Kind is "adds_container", "changes_container", "removes_container",
		// "adds_call", "changes_call", "removes_call", "adds_stream",
		// "adds_confirmation", or "moves_area".
		Kind string
		// TargetKey is the primary container, area, stream, or step key.
		TargetKey string
		// SecondaryKey is the callee/target container or stream topic.
		SecondaryKey string
		// ContainerKind is the expected container kind for adds_container.
		ContainerKind string
		// Transport is the expected transport for adds_call and changes_call.
		Transport string
		// Operation is the method/tool key for call deltas.
		Operation string
	}

	// OptionDiagnostic reports a mismatch between a Decision Option's previewed
	// deltas and the actual evaluated structural transition R_before -> R_after.
	OptionDiagnostic struct {
		// Code is always CodeOptionMismatch ("option_mismatch").
		Code string `json:"code"`
		// DecisionKey is the Flow-scoped Decision identifier.
		DecisionKey string `json:"decision_key"`
		// TargetKey names the mismatched container, call, stream, area, or step key.
		TargetKey string `json:"target_key"`
		// Message explains the concrete mismatch between the previewed option and applied draft.
		Message string `json:"message"`
	}

	// VerifiedDecisionTransition records an answered Decision whose Option deltas
	// passed verification on a specific revision transition, enabling supersession
	// tracking if a subsequent Decision answer or gesture modifies those keys.
	VerifiedDecisionTransition struct {
		// DecisionKey is the answered Decision's stable key.
		DecisionKey string
		// Expectation holds the chosen Option's verified structural assertions.
		Expectation OptionExpectation
		// Before is the StructuralSnapshot prior to applying this answer.
		Before StructuralSnapshot
		// After is the StructuralSnapshot immediately after applying this answer.
		After StructuralSnapshot
	}
)

const (
	// CodeOptionMismatch identifies a mismatch between a chosen Decision Option's
	// declared deltas and the evaluated transition R_before -> R_after.
	CodeOptionMismatch = "option_mismatch"
)

// CallEdgeLookupKey formats the canonical CrossLayerBindings.EdgeKeys key for a service/MCP call.
func CallEdgeLookupKey(callerContainer, targetService, operation string) string {
	return fmt.Sprintf("call:%s->%s:%s", callerContainer, targetService, operation)
}

// StreamEdgeLookupKey formats the canonical CrossLayerBindings.EdgeKeys key for a Pulse stream publication.
func StreamEdgeLookupKey(containerKey, streamKey, topic string) string {
	return fmt.Sprintf("pub:%s->%s:%s", containerKey, streamKey, topic)
}

// PoolEdgeLookupKey formats the canonical CrossLayerBindings.EdgeKeys key for a Pulse pool dispatch or worker.
func PoolEdgeLookupKey(direction, containerKey, poolKey, jobKey string) string {
	return fmt.Sprintf("%s:%s->%s:%s", direction, containerKey, poolKey, jobKey)
}

// CallSnapKey formats the canonical StructuralSnapshot.Calls key.
func CallSnapKey(callerKey, targetKey, operation string) string {
	return callerKey + "|" + targetKey + "|" + operation
}

// StreamSnapKey formats the canonical StructuralSnapshot.Streams key.
func StreamSnapKey(streamKey, topic string) string {
	return streamKey + "|" + topic
}

// CompileTraceTicks compiles a causal or legacy v1 Flow into deterministic
// topological TraceTicks for the trunk path (BranchID == "") and every declared
// alternate Branch, overlaying optional Example values onto step cues.
func CompileTraceTicks(
	flow TraceFlowSpec,
	bindings CrossLayerBindings,
	example *TraceExampleSpec,
) ([]TraceTick, error) {
	if len(flow.Steps) == 0 && len(flow.Branches) == 0 {
		return nil, nil
	}
	trunkSteps := normalizeLegacySequentialDeps(flow.Steps, flow.Branches)
	ticks, err := compilePathTicks("", trunkSteps, bindings, example)
	if err != nil {
		return nil, fmt.Errorf("flow %q trunk: %w", flow.Key, err)
	}

	trunkByKey := make(map[string]TraceStepSpec, len(trunkSteps))
	for _, s := range trunkSteps {
		trunkByKey[s.Key] = s
	}

	for _, branch := range flow.Branches {
		if len(branch.Steps) == 0 {
			continue
		}
		pathSteps := collectBranchPathSteps(trunkSteps, trunkByKey, branch.Steps)
		branchTicks, err := compilePathTicks(branch.Label, pathSteps, bindings, example)
		if err != nil {
			return nil, fmt.Errorf("flow %q branch %q: %w", flow.Key, branch.Label, err)
		}
		ticks = append(ticks, branchTicks...)
	}
	return ticks, nil
}

// VerifyOptionTransition checks whether the structural transition from before
// to after satisfies every assertion in expectation for decisionKey.
func VerifyOptionTransition(
	decisionKey string,
	expectation OptionExpectation,
	before, after StructuralSnapshot,
) []OptionDiagnostic {
	if expectation.Draft {
		return []OptionDiagnostic{{
			Code:        CodeOptionMismatch,
			DecisionKey: decisionKey,
			TargetKey:   decisionKey,
			Message:     fmt.Sprintf("decision %q selected exploratory draft option %q; replace DraftOption with Option deltas or NoStructuralChange() before Agreement", decisionKey, expectation.OptionLabel),
		}}
	}
	if expectation.NoStructuralChange {
		if diff := firstUnexpectedStructuralDiff(before, after); diff != "" {
			return []OptionDiagnostic{{
				Code:        CodeOptionMismatch,
				DecisionKey: decisionKey,
				TargetKey:   decisionKey,
				Message:     fmt.Sprintf("decision %q option %q declared NoStructuralChange(), but %s", decisionKey, expectation.OptionLabel, diff),
			}}
		}
		return nil
	}

	var diags []OptionDiagnostic
	for _, d := range expectation.Deltas {
		if msg := checkSingleOptionDelta(d, before, after); msg != "" {
			diags = append(diags, OptionDiagnostic{
				Code:        CodeOptionMismatch,
				DecisionKey: decisionKey,
				TargetKey:   d.TargetKey,
				Message:     fmt.Sprintf("decision %q option %q: %s", decisionKey, expectation.OptionLabel, msg),
			})
		}
	}
	return diags
}

// FindSupersededDecisions inspects chronologically ordered verified Decision
// transitions against current. When a later Decision transition (or subsequent
// manual edit) modifies an element established by an earlier verified Decision,
// FindSupersededDecisions maps earlierDecisionKey -> supersedingKey so Studio
// displays "Superseded by <key>" instead of deadlocking Agreement (Plan §1.3).
func FindSupersededDecisions(
	history []VerifiedDecisionTransition,
	current StructuralSnapshot,
) map[string]string {
	superseded := make(map[string]string)
	for i, item := range history {
		if item.Expectation.Draft || item.Expectation.NoStructuralChange {
			continue
		}
		if stillHoldsInSnapshot(item.Expectation.Deltas, item.Before, current) {
			continue
		}
		superseder := "subsequent_edit"
		for j := i + 1; j < len(history); j++ {
			if !stillHoldsInSnapshot(item.Expectation.Deltas, item.Before, history[j].After) {
				superseder = history[j].DecisionKey
				break
			}
		}
		superseded[item.DecisionKey] = superseder
	}
	return superseded
}

// normalizeLegacySequentialDeps chains v1 StartsWith -> Step -> Outcome flows
// sequentially when zero explicit AfterKeys exist anywhere in the flow.
func normalizeLegacySequentialDeps(trunk []TraceStepSpec, branches []TraceBranchSpec) []TraceStepSpec {
	if len(branches) > 0 {
		return trunk
	}
	for _, s := range trunk {
		if len(s.AfterKeys) > 0 || (s.Kind != "start" && s.Kind != "step" && s.Kind != "outcome") {
			return trunk
		}
	}
	out := slices.Clone(trunk)
	for i := 1; i < len(out); i++ {
		out[i].AfterKeys = []string{out[i-1].Key}
	}
	return out
}

// collectBranchPathSteps returns the ancestor closure in trunk needed by
// branchSteps followed by branchSteps in declaration order.
func collectBranchPathSteps(
	trunk []TraceStepSpec,
	trunkByKey map[string]TraceStepSpec,
	branchSteps []TraceStepSpec,
) []TraceStepSpec {
	neededTrunk := make(map[string]bool)
	var markAncestors func(k string)
	markAncestors = func(k string) {
		if neededTrunk[k] {
			return
		}
		ts, ok := trunkByKey[k]
		if !ok {
			return
		}
		neededTrunk[k] = true
		for _, pred := range ts.AfterKeys {
			markAncestors(pred)
		}
	}
	for _, bs := range branchSteps {
		for _, pred := range bs.AfterKeys {
			markAncestors(pred)
		}
	}
	var path []TraceStepSpec
	for _, ts := range trunk {
		if neededTrunk[ts.Key] {
			path = append(path, ts)
		}
	}
	path = append(path, branchSteps...)
	return path
}

// compilePathTicks computes causal topological ranks for steps and groups equal
// ranks into ordered TraceTicks while preserving step declaration order within each tick.
func compilePathTicks(
	branchID string,
	steps []TraceStepSpec,
	bindings CrossLayerBindings,
	example *TraceExampleSpec,
) ([]TraceTick, error) {
	byKey := make(map[string]TraceStepSpec, len(steps))
	for _, s := range steps {
		byKey[s.Key] = s
	}

	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(steps))
	ranks := make(map[string]int, len(steps))

	var computeRank func(k string) (int, error)
	computeRank = func(k string) (int, error) {
		switch state[k] {
		case visited:
			return ranks[k], nil
		case visiting:
			return 0, fmt.Errorf("causal cycle detected at step %q", k)
		}
		step, ok := byKey[k]
		if !ok {
			return 0, fmt.Errorf("unknown predecessor step %q", k)
		}
		state[k] = visiting
		rank := 0
		for _, pred := range step.AfterKeys {
			predRank, err := computeRank(pred)
			if err != nil {
				return 0, err
			}
			rank = max(rank, predRank+1)
		}
		state[k] = visited
		ranks[k] = rank
		return rank, nil
	}

	maxRank := -1
	for _, s := range steps {
		r, err := computeRank(s.Key)
		if err != nil {
			return nil, err
		}
		maxRank = max(maxRank, r)
	}
	if maxRank < 0 {
		return nil, nil
	}

	buckets := make([][]TraceStepCue, maxRank+1)
	for _, s := range steps {
		r := ranks[s.Key]
		buckets[r] = append(buckets[r], buildStepCue(s, bindings, example))
	}

	ticks := make([]TraceTick, 0, len(buckets))
	tickIdx := 0
	for _, cues := range buckets {
		if len(cues) == 0 {
			continue
		}
		ticks = append(ticks, TraceTick{
			TickIndex: tickIdx,
			BranchID:  branchID,
			Steps:     cues,
		})
		tickIdx++
	}
	return ticks, nil
}

// buildStepCue resolves container, C4 edge, contract reference, unbound status,
// and Example payload summary for a single step.
func buildStepCue(
	step TraceStepSpec,
	bindings CrossLayerBindings,
	example *TraceExampleSpec,
) TraceStepCue {
	containerKey := bindings.AreaContainers[step.AreaKey]
	unbound := containerKey == "" || !bindings.Containers[containerKey]

	var (
		edgeKey      string
		contractRefs []string
	)
	for _, call := range step.Calls {
		ref := call.ServiceKey + "." + call.OperationKey
		contractRefs = append(contractRefs, ref)
		if !bindings.Operations[ref] {
			unbound = true
		}
		if edgeKey == "" && containerKey != "" {
			if callerContainer := containerKey; callerContainer != call.ServiceKey {
				if k, ok := bindings.EdgeKeys[CallEdgeLookupKey(callerContainer, call.ServiceKey, call.OperationKey)]; ok {
					edgeKey = k
				} else {
					unbound = true
				}
			}
		} else if edgeKey == "" && step.InitiatesFlow() {
			// External actor Trigger calling an ingress service directly.
			if k, ok := bindings.EdgeKeys[CallEdgeLookupKey(step.AreaKey, call.ServiceKey, call.OperationKey)]; ok {
				edgeKey = k
			}
		}
	}
	for _, pub := range step.Publications {
		ref := pub.StreamKey + "." + pub.Topic
		contractRefs = append(contractRefs, ref)
		if !bindings.Operations[ref] {
			unbound = true
		}
		if edgeKey == "" && containerKey != "" {
			if k, ok := bindings.EdgeKeys[StreamEdgeLookupKey(containerKey, pub.StreamKey, pub.Topic)]; ok {
				edgeKey = k
			} else {
				unbound = true
			}
		}
	}
	for _, disp := range step.Dispatches {
		ref := disp.PoolKey + "." + disp.JobKey
		contractRefs = append(contractRefs, ref)
		if !bindings.Operations[ref] {
			unbound = true
		}
		if edgeKey == "" && containerKey != "" {
			if k, ok := bindings.EdgeKeys[PoolEdgeLookupKey("disp", containerKey, disp.PoolKey, disp.JobKey)]; ok {
				edgeKey = k
			} else {
				unbound = true
			}
		}
	}
	if step.Processes != nil {
		ref := step.Processes.PoolKey + "." + step.Processes.JobKey
		contractRefs = append(contractRefs, ref)
		if !bindings.Operations[ref] {
			unbound = true
		}
		if edgeKey == "" && containerKey != "" {
			if k, ok := bindings.EdgeKeys[PoolEdgeLookupKey("proc", containerKey, step.Processes.PoolKey, step.Processes.JobKey)]; ok {
				edgeKey = k
			} else {
				unbound = true
			}
		}
	}

	var valueSummary string
	if example != nil {
		if v, ok := example.StepValues[step.Key]; ok {
			valueSummary = v
		} else if step.InitiatesFlow() {
			valueSummary = example.Input
		} else if step.ResolvesOutcome() {
			valueSummary = example.Expect
		}
	}

	return TraceStepCue{
		StepKey:      step.Key,
		AreaKey:      step.AreaKey,
		ContainerKey: containerKey,
		C4EdgeKey:    edgeKey,
		ContractRef:  strings.Join(contractRefs, ", "),
		ValueSummary: valueSummary,
		Unbound:      unbound,
	}
}

// InitiatesFlow reports whether step is a Start or Trigger step.
func (s TraceStepSpec) InitiatesFlow() bool {
	return s.Kind == "start" || s.Kind == "trigger"
}

// ResolvesOutcome reports whether step is an Outcome or marked IsOutcome.
func (s TraceStepSpec) ResolvesOutcome() bool {
	return s.Kind == "outcome" || s.IsOutcome
}

// firstUnexpectedStructuralDiff returns a description of the first structural
// difference between before and after when NoStructuralChange was promised.
func firstUnexpectedStructuralDiff(before, after StructuralSnapshot) string {
	if !maps.Equal(before.Containers, after.Containers) {
		return "C4 containers changed"
	}
	if !maps.Equal(before.Calls, after.Calls) {
		return "cross-container calls changed"
	}
	if !maps.Equal(before.Streams, after.Streams) {
		return "Pulse stream topics changed"
	}
	if !maps.Equal(before.Confirmations, after.Confirmations) {
		return "step confirmation gates changed"
	}
	if !maps.Equal(before.AreaContainers, after.AreaContainers) {
		return "Area container assignments changed"
	}
	return ""
}

// checkSingleOptionDelta checks one OptionDeltaSpec across before -> after,
// returning "" on match or a concrete mismatch description.
func checkSingleOptionDelta(d OptionDeltaSpec, before, after StructuralSnapshot) string {
	switch d.Kind {
	case "adds_container":
		if _, existed := before.Containers[d.TargetKey]; existed {
			return fmt.Sprintf("AddsContainer(%q) expected a new container, but %q already existed", d.TargetKey, d.TargetKey)
		}
		got, ok := after.Containers[d.TargetKey]
		if !ok {
			return fmt.Sprintf("AddsContainer(%q, %q) was not applied: container %q is absent", d.TargetKey, d.ContainerKind, d.TargetKey)
		}
		if d.ContainerKind != "" && got.Kind != d.ContainerKind {
			return fmt.Sprintf("AddsContainer(%q) expected kind %q, got %q", d.TargetKey, d.ContainerKind, got.Kind)
		}
	case "changes_container":
		prev, existed := before.Containers[d.TargetKey]
		curr, ok := after.Containers[d.TargetKey]
		if !existed || !ok {
			return fmt.Sprintf("ChangesContainer(%q) requires container %q to exist before and after", d.TargetKey, d.TargetKey)
		}
		if prev.Fingerprint == curr.Fingerprint {
			return fmt.Sprintf("ChangesContainer(%q) declared a change, but container %q was unchanged", d.TargetKey, d.TargetKey)
		}
	case "removes_container":
		if _, existed := before.Containers[d.TargetKey]; !existed {
			return fmt.Sprintf("RemovesContainer(%q) expected container %q to exist prior to transition", d.TargetKey, d.TargetKey)
		}
		if _, stillPresent := after.Containers[d.TargetKey]; stillPresent {
			return fmt.Sprintf("RemovesContainer(%q) was not applied: container %q still exists", d.TargetKey, d.TargetKey)
		}
	case "adds_call":
		ck := CallSnapKey(d.TargetKey, d.SecondaryKey, d.Operation)
		gotTransport, ok := after.Calls[ck]
		if !ok {
			return fmt.Sprintf("AddsCall(%q -> %q, %q, %q) was not applied", d.TargetKey, d.SecondaryKey, d.Transport, d.Operation)
		}
		if d.Transport != "" && gotTransport != d.Transport {
			return fmt.Sprintf("AddsCall(%q -> %q, %q) expected transport %q, got %q", d.TargetKey, d.SecondaryKey, d.Operation, d.Transport, gotTransport)
		}
	case "changes_call":
		ck := CallSnapKey(d.TargetKey, d.SecondaryKey, d.Operation)
		if _, existed := before.Calls[ck]; !existed {
			return fmt.Sprintf("ChangesCall(%q -> %q, %q) requires call to exist prior to transition", d.TargetKey, d.SecondaryKey, d.Operation)
		}
		gotTransport, ok := after.Calls[ck]
		if !ok {
			return fmt.Sprintf("ChangesCall(%q -> %q, %q) removed the call instead of updating it", d.TargetKey, d.SecondaryKey, d.Operation)
		}
		if d.Transport != "" && gotTransport != d.Transport {
			return fmt.Sprintf("ChangesCall(%q -> %q, %q) expected transport %q, got %q", d.TargetKey, d.SecondaryKey, d.Operation, d.Transport, gotTransport)
		}
	case "removes_call":
		ck := CallSnapKey(d.TargetKey, d.SecondaryKey, d.Operation)
		if _, stillPresent := after.Calls[ck]; stillPresent {
			return fmt.Sprintf("RemovesCall(%q -> %q, %q) was not applied: call still exists", d.TargetKey, d.SecondaryKey, d.Operation)
		}
	case "adds_stream":
		sk := StreamSnapKey(d.TargetKey, d.SecondaryKey)
		if !after.Streams[sk] {
			return fmt.Sprintf("AddsStream(%q, %q) was not applied", d.TargetKey, d.SecondaryKey)
		}
	case "adds_confirmation":
		if !after.Confirmations[d.TargetKey] {
			return fmt.Sprintf("AddsConfirmation(%q) was not applied: step %q lacks RequiresConfirmation()", d.TargetKey, d.TargetKey)
		}
	case "moves_area":
		gotContainer := after.AreaContainers[d.TargetKey]
		if gotContainer != d.SecondaryKey {
			return fmt.Sprintf("MovesArea(%q, %q) was not applied: area %q is in %q", d.TargetKey, d.SecondaryKey, d.TargetKey, gotContainer)
		}
	default:
		return fmt.Sprintf("unknown option delta kind %q", d.Kind)
	}
	return ""
}

// stillHoldsInSnapshot reports whether the post-transition end states asserted
// by deltas remain present in snap.
func stillHoldsInSnapshot(deltas []OptionDeltaSpec, before, snap StructuralSnapshot) bool {
	for _, d := range deltas {
		if checkSingleOptionDelta(d, before, snap) != "" {
			return false
		}
	}
	return true
}
