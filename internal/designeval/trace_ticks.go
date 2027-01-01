// This file compiles causal Story flows into per-step TraceTick simulation cues
// for Studio's "Step through" scrubber and verifies Decision Option structural
// deltas on the revision transition (R_before -> R_after) that applies an answer.
package designeval

import (
	"fmt"
	"maps"
	"net/url"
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

	// TraceStepSpec describes one causal or legacy step for tick compilation.
	TraceStepSpec struct {
		// Key is the Flow-scoped step key.
		Key string
		// ActorKey identifies who starts the flow or performs a later step.
		ActorKey string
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
		// ServiceKey names the target Goa Service or C4 Container key.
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

	// CrossLayerBindings supplies resolved C4 containers, service-to-container
	// mappings, edges, and operations when architecture layers coexist with Story.
	CrossLayerBindings struct {
		// AreaContainers maps Story Area keys to C4 Container keys.
		AreaContainers map[string]string
		// ServiceContainers maps Goa Service names to their owning C4 Container keys
		// when a Container overrides Key(...) independently of ServiceName; falls back
		// to ServiceName when ServiceName itself is a declared key in Containers.
		ServiceContainers map[string]string
		// Containers holds the set of declared C4 Container keys.
		Containers map[string]bool
		// EdgeKeys maps canonical binding keys (see CallEdgeLookupKey, StreamEdgeLookupKey,
		// PoolEdgeLookupKey) to C4 relationship keys/IDs.
		EdgeKeys map[string][]string
		// Operations holds namespaced service calls, stream topics, and pool jobs.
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
		// C4EdgeKeys lists all resolved C4 relationship keys/IDs traversed by this step in order.
		C4EdgeKeys []string `json:"c4_edge_keys,omitempty"`
		// ContractRef summarizes the methods, tools, stream topics, or pool jobs exercised.
		ContractRef string `json:"contract_ref,omitempty"`
		// ValueSummary carries the concrete Example Input, StepValue, or Expect string at this step.
		ValueSummary string `json:"value_summary,omitempty"`
		// Unbound is true when the step has no resolved C4 Container or any declared contract/edge is missing.
		Unbound bool `json:"unbound,omitempty"`
	}

	// StructuralSnapshot captures the evaluated structural facts compared across
	// a revision transition R_before -> R_after when verifying a Decision Option.
	StructuralSnapshot struct {
		// Containers maps C4 Container key to its kind and canonical summary/content digest.
		Containers map[string]ContainerSnap
		// Calls maps CallSnapKey(callerContainer, targetContainer, operation) to its transport and signature fingerprint.
		Calls map[string]CallSnap
		// Streams holds "streamKey|topic" entries present in the evaluated design.
		Streams map[string]bool
		// Confirmations holds Flow-scoped steps gated by RequiresConfirmation.
		Confirmations map[string]bool
		// AreaContainers maps Story Area keys to their assigned C4 Container keys.
		AreaContainers map[string]string
	}

	// ContainerSnap records a C4 Container's kind and structural fingerprint.
	ContainerSnap struct {
		// Kind is "service", "agent", "mcp", "store", or "external".
		Kind string
		// HasAgent means the container's Goa service owns a Goa-AI agent.
		HasAgent bool
		// HasMCP means the container's Goa service exposes an MCP server.
		HasMCP bool
		// Fingerprint is a deterministic digest over the container's declared state/contracts.
		Fingerprint string
	}

	// CallSnap fingerprints an operation separately for each mounted transport.
	CallSnap struct {
		// HTTP identifies the evaluated HTTP contract, when mounted.
		HTTP string
		// GRPC identifies the evaluated gRPC contract, when mounted.
		GRPC string
		// MCP identifies the evaluated MCP tool contract, when mounted.
		MCP string
	}

	// OptionExpectation describes the chosen Decision Option's declared structural changes.
	OptionExpectation struct {
		// FlowKey scopes step references to the Flow declaring this Decision.
		FlowKey string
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
	// tracking if a subsequent Decision answer or manual edit modifies those keys.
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
	// callSnapSeparator delimits the encoded caller, target, and operation.
	callSnapSeparator = "|"

	// CodeOptionMismatch identifies a mismatch between a chosen Decision Option's
	// declared deltas and the evaluated transition R_before -> R_after.
	CodeOptionMismatch = "option_mismatch"
)

// CallEdgeLookupKey formats the canonical CrossLayerBindings.EdgeKeys key for a
// cross-container call between callerContainer and targetContainer.
func CallEdgeLookupKey(callerContainer, targetContainer, operation string) string {
	return fmt.Sprintf("call:%s->%s:%s", url.QueryEscape(callerContainer), url.QueryEscape(targetContainer), operation)
}

// StreamEdgeLookupKey formats the canonical CrossLayerBindings.EdgeKeys key for a Pulse stream publication.
func StreamEdgeLookupKey(containerKey, streamKey, topic string) string {
	return fmt.Sprintf("pub:%s->%s:%s", url.QueryEscape(containerKey), url.QueryEscape(streamKey), topic)
}

// PoolEdgeLookupKey formats the canonical CrossLayerBindings.EdgeKeys key for a Pulse pool dispatch or worker.
func PoolEdgeLookupKey(direction, containerKey, poolKey, jobKey string) string {
	return fmt.Sprintf("%s:%s->%s:%s", direction, url.QueryEscape(containerKey), url.QueryEscape(poolKey), jobKey)
}

// CallSnapKey formats the canonical StructuralSnapshot.Calls key.
func CallSnapKey(callerKey, targetKey, operation string) string {
	return url.QueryEscape(callerKey) + callSnapSeparator + url.QueryEscape(targetKey) + callSnapSeparator + operation
}

// StreamSnapKey formats the canonical StructuralSnapshot.Streams key.
func StreamSnapKey(streamKey, topic string) string {
	return url.QueryEscape(streamKey) + "|" + topic
}

// ConfirmationSnapKey distinguishes steps with the same key in different Flows.
func ConfirmationSnapKey(flowKey, stepKey string) string {
	return flowKey + "/" + stepKey
}

// CompileTraceTicks compiles a causal or legacy Flow into deterministic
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
// to after performs every actual state transition promised in expectation for
// decisionKey, rejecting pre-existing no-ops when an addition, change, removal,
// or move was promised.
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
		if msg := checkTransitionDelta(expectation.FlowKey, d, before, after); msg != "" {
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
// transitions against current. When an earlier Decision's verified post-state
// no longer holds in current, FindSupersededDecisions attributes supersession
// to the first subsequent Decision whose Before still satisfied the post-state
// and whose After broke it, or to "intervening_edit" when broken between decisions.
func FindSupersededDecisions(
	history []VerifiedDecisionTransition,
	current StructuralSnapshot,
) map[string]string {
	superseded := make(map[string]string)
	for i, item := range history {
		if item.Expectation.Draft || item.Expectation.NoStructuralChange {
			continue
		}
		if allPostStatesHold(item, current) {
			continue
		}
		superseder := "intervening_edit"
		for j := i + 1; j < len(history); j++ {
			if !allPostStatesHold(item, history[j].Before) {
				// Already broken before history[j] was applied -> intervening manual edit.
				break
			}
			if !allPostStatesHold(item, history[j].After) {
				superseder = history[j].DecisionKey
				break
			}
		}
		superseded[item.DecisionKey] = superseder
	}
	return superseded
}

// contractOperationKey keeps method, stream topic, and job names in distinct namespaces.
func contractOperationKey(kind, owner, name string) string {
	return kind + ":" + url.QueryEscape(owner) + ":" + url.QueryEscape(name)
}

// normalizeLegacySequentialDeps chains temporary pre-cutover StartsWith -> Step -> Outcome
// flows sequentially when zero explicit AfterKeys exist anywhere in the flow.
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

// buildStepCue resolves container, all traversed C4 edges, contract references,
// unbound status, and Example payload summary for a single step—checking every
// declared Calls, Publications, Dispatches, and Processes binding independently.
func buildStepCue(
	step TraceStepSpec,
	bindings CrossLayerBindings,
	example *TraceExampleSpec,
) TraceStepCue {
	containerKey := bindings.AreaContainers[step.AreaKey]
	unbound := containerKey == "" || !bindings.Containers[containerKey]

	var (
		edgeKeys     []string
		contractRefs []string
	)
	appendEdges := func(keys []string) {
		for _, k := range keys {
			if k != "" && !slices.Contains(edgeKeys, k) {
				edgeKeys = append(edgeKeys, k)
			}
		}
	}

	for _, call := range step.Calls {
		ref := call.ServiceKey + "." + call.OperationKey
		contractRefs = append(contractRefs, ref)
		if !bindings.Operations[contractOperationKey("call", call.ServiceKey, call.OperationKey)] {
			unbound = true
		}
		targetContainer := bindings.resolveServiceContainer(call.ServiceKey)
		if targetContainer == "" {
			unbound = true
			continue
		}
		actorEdges, areaEdges, missing := bindings.stepCallEdges(step, containerKey, targetContainer, call.OperationKey)
		appendEdges(actorEdges)
		appendEdges(areaEdges)
		unbound = unbound || missing
	}

	for _, pub := range step.Publications {
		ref := pub.StreamKey + "." + pub.Topic
		contractRefs = append(contractRefs, ref)
		if !bindings.Operations[contractOperationKey("event", pub.StreamKey, pub.Topic)] {
			unbound = true
		}
		if containerKey != "" {
			if k, ok := bindings.EdgeKeys[StreamEdgeLookupKey(containerKey, pub.StreamKey, pub.Topic)]; ok {
				appendEdges(k)
			} else {
				unbound = true
			}
		}
	}

	for _, disp := range step.Dispatches {
		ref := disp.PoolKey + "." + disp.JobKey
		contractRefs = append(contractRefs, ref)
		if !bindings.Operations[contractOperationKey("job", disp.PoolKey, disp.JobKey)] {
			unbound = true
		}
		if containerKey != "" {
			if k, ok := bindings.EdgeKeys[PoolEdgeLookupKey(pulseDispatchAction, containerKey, disp.PoolKey, disp.JobKey)]; ok {
				appendEdges(k)
			} else {
				unbound = true
			}
		}
	}

	if step.Processes != nil {
		ref := step.Processes.PoolKey + "." + step.Processes.JobKey
		contractRefs = append(contractRefs, ref)
		if !bindings.Operations[contractOperationKey("job", step.Processes.PoolKey, step.Processes.JobKey)] {
			unbound = true
		}
		if containerKey != "" {
			if k, ok := bindings.EdgeKeys[PoolEdgeLookupKey(pulseProcessAction, containerKey, step.Processes.PoolKey, step.Processes.JobKey)]; ok {
				appendEdges(k)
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
		C4EdgeKeys:   edgeKeys,
		ContractRef:  strings.Join(contractRefs, ", "),
		ValueSummary: valueSummary,
		Unbound:      unbound,
	}
}

// stepCallEdges returns the Model relationships that a step traverses and
// reports when a required relationship is missing. A trigger can show both
// its actor's relationship and its hosting service's relationship. When an
// actor performs a later step, the actor needs its own relationship.
func (b CrossLayerBindings) stepCallEdges(
	step TraceStepSpec, areaContainer, targetContainer, operation string,
) (actorEdges, areaEdges []string, missing bool) {
	if step.ActorKey != "" {
		actorEdges = b.EdgeKeys[CallEdgeLookupKey(step.ActorKey, targetContainer, operation)]
		if !step.InitiatesFlow() {
			return actorEdges, nil, len(actorEdges) == 0
		}
	}
	if areaContainer == "" || areaContainer == targetContainer {
		return actorEdges, nil, false
	}
	areaEdges = b.EdgeKeys[CallEdgeLookupKey(areaContainer, targetContainer, operation)]
	return actorEdges, areaEdges, len(actorEdges)+len(areaEdges) == 0
}

// resolveServiceContainer maps a Goa Service key to its owning C4 Container key,
// honoring explicit ServiceContainers mappings before direct Container key match.
func (b CrossLayerBindings) resolveServiceContainer(serviceKey string) string {
	if c, ok := b.ServiceContainers[serviceKey]; ok && b.Containers[c] {
		return c
	}
	if b.Containers[serviceKey] {
		return serviceKey
	}
	return ""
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

// checkTransitionDelta verifies that before -> after genuinely performed the
// transition promised by d, rejecting no-op transitions where the requested end
// state already existed in before.
func checkTransitionDelta(flowKey string, d OptionDeltaSpec, before, after StructuralSnapshot) string {
	switch d.Kind {
	case "adds_container":
		if _, existed := before.Containers[d.TargetKey]; existed {
			return fmt.Sprintf("AddsContainer(%q) expected a new container, but %q already existed", d.TargetKey, d.TargetKey)
		}
		got, ok := after.Containers[d.TargetKey]
		if !ok {
			return fmt.Sprintf("AddsContainer(%q, %q) was not applied: container %q is absent", d.TargetKey, d.ContainerKind, d.TargetKey)
		}
		if d.ContainerKind != "" && !got.hasKind(d.ContainerKind) {
			return fmt.Sprintf("AddsContainer(%q) expected kind %q, got %q", d.TargetKey, d.ContainerKind, got.Kind)
		}
	case "changes_container":
		prev, existed := before.Containers[d.TargetKey]
		curr, ok := after.Containers[d.TargetKey]
		if !existed || !ok {
			return fmt.Sprintf("ChangesContainer(%q) requires container %q to exist before and after", d.TargetKey, d.TargetKey)
		}
		if prev == curr {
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
		if before.Calls[ck].hasTransport(d.Transport) {
			return fmt.Sprintf("AddsCall(%q -> %q, %q) expected a new call, but call already existed", d.TargetKey, d.SecondaryKey, d.Operation)
		}
		if !after.Calls[ck].hasTransport(d.Transport) {
			return fmt.Sprintf("AddsCall(%q -> %q, %q, %q) was not applied", d.TargetKey, d.SecondaryKey, d.Transport, d.Operation)
		}
	case "changes_call":
		ck := CallSnapKey(d.TargetKey, d.SecondaryKey, d.Operation)
		prev, existed := before.Calls[ck]
		if !existed {
			return fmt.Sprintf("ChangesCall(%q -> %q, %q) requires call to exist prior to transition", d.TargetKey, d.SecondaryKey, d.Operation)
		}
		curr, ok := after.Calls[ck]
		if !ok {
			return fmt.Sprintf("ChangesCall(%q -> %q, %q) removed the call instead of updating it", d.TargetKey, d.SecondaryKey, d.Operation)
		}
		if !curr.hasTransport(d.Transport) {
			return fmt.Sprintf("ChangesCall(%q -> %q, %q) expected transport %q", d.TargetKey, d.SecondaryKey, d.Operation, d.Transport)
		}
		if prev.sameTransport(curr, d.Transport) {
			return fmt.Sprintf("ChangesCall(%q -> %q, %q) declared a change, but transport and schema were unchanged", d.TargetKey, d.SecondaryKey, d.Operation)
		}
	case "removes_call":
		ck := CallSnapKey(d.TargetKey, d.SecondaryKey, d.Operation)
		if _, existed := before.Calls[ck]; !existed {
			return fmt.Sprintf("RemovesCall(%q -> %q, %q) expected call to exist prior to transition", d.TargetKey, d.SecondaryKey, d.Operation)
		}
		if _, stillPresent := after.Calls[ck]; stillPresent {
			return fmt.Sprintf("RemovesCall(%q -> %q, %q) was not applied: call still exists", d.TargetKey, d.SecondaryKey, d.Operation)
		}
	case "adds_stream":
		sk := StreamSnapKey(d.TargetKey, d.SecondaryKey)
		if before.Streams[sk] {
			return fmt.Sprintf("AddsStream(%q, %q) expected a new stream topic, but it already existed", d.TargetKey, d.SecondaryKey)
		}
		if !after.Streams[sk] {
			return fmt.Sprintf("AddsStream(%q, %q) was not applied", d.TargetKey, d.SecondaryKey)
		}
	case "adds_confirmation":
		key := ConfirmationSnapKey(flowKey, d.TargetKey)
		if before.Confirmations[key] {
			return fmt.Sprintf("AddsConfirmation(%q) expected step %q to gain confirmation, but it was already confirmed", d.TargetKey, d.TargetKey)
		}
		if !after.Confirmations[key] {
			return fmt.Sprintf("AddsConfirmation(%q) was not applied: step %q lacks RequiresConfirmation()", d.TargetKey, d.TargetKey)
		}
	case "moves_area":
		prevContainer := before.AreaContainers[d.TargetKey]
		gotContainer := after.AreaContainers[d.TargetKey]
		if prevContainer == d.SecondaryKey {
			return fmt.Sprintf("MovesArea(%q, %q) expected area %q to move, but it was already in %q", d.TargetKey, d.SecondaryKey, d.TargetKey, prevContainer)
		}
		if gotContainer != d.SecondaryKey {
			return fmt.Sprintf("MovesArea(%q, %q) was not applied: area %q is in %q", d.TargetKey, d.SecondaryKey, d.TargetKey, gotContainer)
		}
	default:
		return fmt.Sprintf("unknown option delta kind %q", d.Kind)
	}
	return ""
}

// allPostStatesHold reports whether every end-state established in item.After
// still holds in snap (independent of pre-transition preconditions in item.Before).
func allPostStatesHold(item VerifiedDecisionTransition, snap StructuralSnapshot) bool {
	for _, d := range item.Expectation.Deltas {
		if !postStateHolds(item.Expectation.FlowKey, d, item.After, snap) {
			return false
		}
	}
	return true
}

// postStateHolds checks only whether the post-transition state established in
// verifiedAfter remains intact in snap.
func postStateHolds(flowKey string, d OptionDeltaSpec, verifiedAfter, snap StructuralSnapshot) bool {
	switch d.Kind {
	case "adds_container":
		got, ok := snap.Containers[d.TargetKey]
		return ok && (d.ContainerKind == "" || got.hasKind(d.ContainerKind))
	case "changes_container":
		got, ok := snap.Containers[d.TargetKey]
		return ok && got == verifiedAfter.Containers[d.TargetKey]
	case "removes_container":
		_, ok := snap.Containers[d.TargetKey]
		return !ok
	case "adds_call":
		ck := CallSnapKey(d.TargetKey, d.SecondaryKey, d.Operation)
		return snap.Calls[ck].hasTransport(d.Transport)
	case "changes_call":
		ck := CallSnapKey(d.TargetKey, d.SecondaryKey, d.Operation)
		got, ok := snap.Calls[ck]
		return ok && got.sameTransport(verifiedAfter.Calls[ck], d.Transport)
	case "removes_call":
		ck := CallSnapKey(d.TargetKey, d.SecondaryKey, d.Operation)
		_, ok := snap.Calls[ck]
		return !ok
	case "adds_stream":
		return snap.Streams[StreamSnapKey(d.TargetKey, d.SecondaryKey)]
	case "adds_confirmation":
		return snap.Confirmations[ConfirmationSnapKey(flowKey, d.TargetKey)]
	case "moves_area":
		return snap.AreaContainers[d.TargetKey] == d.SecondaryKey
	default:
		return false
	}
}

// hasKind checks both the Model container kind and the capabilities declared
// by the Goa service a container hosts.
func (container ContainerSnap) hasKind(kind string) bool {
	return container.Kind == kind || (kind == "agent" && container.HasAgent) || (kind == "mcp" && container.HasMCP)
}

// hasTransport checks the transport named by an option. An unqualified
// option applies to the logical call across all its mounted transports.
func (call CallSnap) hasTransport(transport string) bool {
	if transport == "" {
		return call != (CallSnap{})
	}
	return call.fingerprintFor(transport) != ""
}

// sameTransport reports whether the portion named by an option changed.
func (call CallSnap) sameTransport(other CallSnap, transport string) bool {
	if transport == "" {
		return call == other
	}
	return call.fingerprintFor(transport) == other.fingerprintFor(transport)
}

// fingerprintFor reads the evaluated signature for one supported transport.
func (call CallSnap) fingerprintFor(transport string) string {
	switch transport {
	case "grpc":
		return call.GRPC
	case "http":
		return call.HTTP
	case "mcp":
		return call.MCP
	default:
		return ""
	}
}
