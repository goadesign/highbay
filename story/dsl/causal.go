// This file declares the causal domain discovery DSL functions: Areas,
// Triggers, Happens, Reactions, Branches, Examples, Decisions, and Option
// structural deltas.
package dsl

import (
	"slices"
	"strings"

	"github.com/goadesign/highbay/story/expr"
	"goa.design/goa/v3/eval"
)

// Area declares a named domain responsibility group inside a Story. Its
// optional function accepts InContainer, OwnsState, and Description.
func Area(key, title string, fn ...func()) *expr.AreaExpr {
	story, ok := eval.Current().(*expr.StoryExpr)
	if !ok {
		eval.ReportError("invalid use of Area: must appear in Story")
		return nil
	}
	area := &expr.AreaExpr{
		Story:   story,
		Key:     key,
		Title:   title,
		DSLFunc: optionalDSL(fn),
	}
	story.Areas = append(story.Areas, area)
	return area
}

// InContainer maps the enclosing Area to a deployable C4 Container key.
// Optional during early Story discovery before service boundaries harden.
func InContainer(containerKey string) {
	area, ok := eval.Current().(*expr.AreaExpr)
	if !ok {
		eval.ReportError("invalid use of InContainer: must appear in Area")
		return
	}
	area.ContainerKey = containerKey
}

// OwnsState records durable tables, streams, or state stores owned by the enclosing Area.
func OwnsState(names ...string) {
	area, ok := eval.Current().(*expr.AreaExpr)
	if !ok {
		eval.ReportError("invalid use of OwnsState: must appear in Area")
		return
	}
	if len(names) == 0 {
		eval.ReportError("invalid use of OwnsState: must specify at least one state name")
		return
	}
	area.OwnedState = append(area.OwnedState, names...)
}

// Trigger declares the initiating actor action of a causal Flow. ActorKey names
// an Actor in the same Story. Inside fn, call Sees, InArea, Calls, Chapter,
// Assumption, Decision, and Description.
func Trigger(key, actorKey, summary string, fn ...func()) *expr.StepExpr {
	return appendFlowStep(expr.TriggerKind, key, actorKey, summary, fn)
}

// Happens declares a domain fact or state transition in a Flow or Branch.
// Inside fn, call After, InArea, Chapter, ByActor, Calls, Publishes, Dispatches,
// AsOutcome, Assumption, Decision, and Description.
func Happens(key, summary string, fn ...func()) *expr.StepExpr {
	return appendFlowStep(expr.HappensKind, key, "", summary, fn)
}

// Reaction declares the response to a preceding step in a Flow or Branch.
// Inside fn, ByActor or ByAgent can name the responder, and UsesTool can list
// tools used by an agent. Other declarations include When, After, InArea, Calls,
// Processes, Publishes, Dispatches, RequiresConfirmation, AsOutcome, Assumption,
// Decision, and Description.
func Reaction(key, summary string, fn ...func()) *expr.StepExpr {
	return appendFlowStep(expr.ReactionKind, key, "", summary, fn)
}

// Branch declares a named alternate causal path inside a Flow (for example an
// error, rejection, or escalation branch). Steps inside fn reference the trunk
// divergence step via After(...) or When(...).
func Branch(label string, fn func()) *expr.BranchExpr {
	flow, ok := eval.Current().(*expr.FlowExpr)
	if !ok {
		eval.ReportError("invalid use of Branch: must appear in Flow")
		return nil
	}
	if fn == nil {
		eval.ReportError("invalid use of Branch %q: nested function must not be nil", label)
		return nil
	}
	branch := &expr.BranchExpr{
		Flow:    flow,
		Label:   label,
		DSLFunc: fn,
	}
	flow.Branches = append(flow.Branches, branch)
	return branch
}

// After declares causal predecessor step keys that must occur before the enclosing step.
func After(stepKeys ...string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of After: must appear in a Flow step")
		return
	}
	if len(stepKeys) == 0 {
		eval.ReportError("invalid use of After: must specify at least one predecessor step key")
		return
	}
	for _, k := range stepKeys {
		if !slices.Contains(step.AfterKeys, k) {
			step.AfterKeys = append(step.AfterKeys, k)
		}
	}
}

// When declares the triggering predecessor step key for a Reaction step and
// records it in the step's causal predecessors.
func When(stepKey string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of When: must appear in a Flow step")
		return
	}
	step.WhenKey = stepKey
	if !slices.Contains(step.AfterKeys, stepKey) {
		step.AfterKeys = append(step.AfterKeys, stepKey)
	}
}

// Sees describes the UI surface, projection, or notification observed by the
// actor when initiating a Trigger.
func Sees(viewSummary string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of Sees: must appear in Trigger")
		return
	}
	step.SeesText = viewSummary
}

// InArea assigns the enclosing step to a domain Area key declared in the Story.
func InArea(areaKey string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of InArea: must appear in a Flow step")
		return
	}
	step.AreaKey = areaKey
}

// Chapter tags the enclosing step with a human-readable phase heading for
// chapter overviews on large Flows.
func Chapter(title string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of Chapter: must appear in a Flow step")
		return
	}
	step.ChapterTitle = title
}

// ByActor names the Actor in the same Story who performs a Happens or Reaction
// step. Use Calls for operations that actor invokes. Use the Trigger argument
// to name the actor who starts a flow. Declare at most one actor per step.
func ByActor(actorKey string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok || step.InitiatesFlow() {
		eval.ReportError("invalid use of ByActor: must appear in Happens or Reaction")
		return
	}
	if step.ActorKey != "" {
		eval.ReportError("ByActor already names %q. Keep one ByActor declaration on this step", step.ActorKey)
		return
	}
	if actorKey == "" {
		eval.ReportError("ByActor requires the key of an Actor declared in the Story")
		return
	}
	step.ActorKey = actorKey
}

// ByAgent names the Goa-AI Agent performing the enclosing step. Declare at
// most one agent per step.
func ByAgent(agentKey string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of ByAgent: must appear in a Flow step")
		return
	}
	if step.AgentKey != "" {
		eval.ReportError("ByAgent already names %q. Keep one ByAgent declaration on this step", step.AgentKey)
		return
	}
	if agentKey == "" {
		eval.ReportError("ByAgent requires the key of a Goa-AI Agent")
		return
	}
	step.AgentKey = agentKey
}

// UsesTool records an exact ID from the ByAgent agent's tool list, for example
// "catalog.lookup_sku". Declare each tool once per step.
func UsesTool(toolID string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of UsesTool: must appear in a Flow step")
		return
	}
	if strings.TrimSpace(toolID) == "" {
		eval.ReportError("UsesTool requires a tool ID. Got %q", toolID)
		return
	}
	if slices.Contains(step.ToolIDs, toolID) {
		eval.ReportError("UsesTool already lists %q. Declare each tool once per step", toolID)
		return
	}
	step.ToolIDs = append(step.ToolIDs, toolID)
}

// RequiresConfirmation marks the enclosing step as gated by an explicit human
// confirmation pause before execution continues.
func RequiresConfirmation() {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of RequiresConfirmation: must appear in a Flow step")
		return
	}
	step.RequiresConfirmation = true
}

// AsOutcome marks a Happens or Reaction step as an observable end outcome of
// the enclosing Flow or Branch.
func AsOutcome() {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of AsOutcome: must appear in a Flow step")
		return
	}
	step.IsOutcome = true
}

// Calls binds the enclosing step to a Goa service method or MCP tool by string
// keys, resolved by designeval when architecture layers are present.
func Calls(serviceKey, operationKey string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of Calls: must appear in a Flow step")
		return
	}
	step.Calls = append(step.Calls, &expr.CallRefExpr{
		ServiceKey:   serviceKey,
		OperationKey: operationKey,
	})
}

// Publishes binds the enclosing step to a Pulse Stream topic by string keys.
func Publishes(streamKey, topic string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of Publishes: must appear in a Flow step")
		return
	}
	step.Publications = append(step.Publications, &expr.StreamTopicRefExpr{
		StreamKey: streamKey,
		Topic:     topic,
	})
}

// Dispatches binds the enclosing step to a Pulse Worker Pool job dispatch by string keys.
func Dispatches(poolKey, jobKey string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of Dispatches: must appear in a Flow step")
		return
	}
	step.Dispatches = append(step.Dispatches, &expr.PoolJobRefExpr{
		PoolKey: poolKey,
		JobKey:  jobKey,
	})
}

// Processes binds the enclosing Reaction step to handling a Pulse Worker Pool job.
func Processes(poolKey, jobKey string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of Processes: must appear in a Flow step")
		return
	}
	if step.Processes != nil {
		eval.ReportError("step %q cannot call Processes more than once", step.Key)
		return
	}
	step.Processes = &expr.PoolJobRefExpr{
		PoolKey: poolKey,
		JobKey:  jobKey,
	}
}

// Example declares concrete sample data on a Flow for Studio step-through
// simulation and required E2E scenario generation.
func Example(key, title string, fn func()) *expr.ExampleExpr {
	flow, ok := eval.Current().(*expr.FlowExpr)
	if !ok {
		eval.ReportError("invalid use of Example: must appear in Flow")
		return nil
	}
	if fn == nil {
		eval.ReportError("invalid use of Example %q: nested function must not be nil", key)
		return nil
	}
	ex := &expr.ExampleExpr{
		Flow:    flow,
		Key:     key,
		Title:   title,
		DSLFunc: fn,
	}
	flow.Examples = append(flow.Examples, ex)
	return ex
}

// Input sets the sample payload shown at the Flow's Trigger inside Example.
func Input(payload string) {
	ex, ok := eval.Current().(*expr.ExampleExpr)
	if !ok {
		eval.ReportError("invalid use of Input: must appear in Example")
		return
	}
	ex.Input = payload
}

// StepValue attaches a concrete intermediate payload summary to stepKey inside Example.
func StepValue(stepKey, value string) {
	ex, ok := eval.Current().(*expr.ExampleExpr)
	if !ok {
		eval.ReportError("invalid use of StepValue: must appear in Example")
		return
	}
	ex.StepValues = append(ex.StepValues, expr.StepValueExpr{
		StepKey: stepKey,
		Value:   value,
	})
}

// Expect sets the expected observable outcome summary inside Example.
func Expect(expectation string) {
	ex, ok := eval.Current().(*expr.ExampleExpr)
	if !ok {
		eval.ReportError("invalid use of Expect: must appear in Example")
		return
	}
	ex.Expect = expectation
}

// Kind selects "deterministic" or "model_judged" verification inside Example.
func Kind(kind string) {
	ex, ok := eval.Current().(*expr.ExampleExpr)
	if !ok {
		eval.ReportError("invalid use of Kind: must appear in Example")
		return
	}
	ex.Kind = expr.ExampleKind(kind)
}

// Decision declares an unresolved domain or architectural choice attached to a
// Flow or Step. Inside fn, call ArchitectView, AddressesFinding, Option (with
// structural deltas or NoStructuralChange), DraftOption, and Description.
func Decision(key, prompt string, fn ...func()) *expr.DecisionExpr {
	d := &expr.DecisionExpr{
		Key:     key,
		Prompt:  prompt,
		DSLFunc: optionalDSL(fn),
	}
	switch current := eval.Current().(type) {
	case *expr.FlowExpr:
		current.Decisions = append(current.Decisions, d)
	case *expr.StepExpr:
		current.Decisions = append(current.Decisions, d)
	default:
		eval.ReportError("invalid use of Decision: must appear in Flow or a step")
		return nil
	}
	return d
}

// ArchitectView records the Architect's concise rationale on the enclosing Decision.
func ArchitectView(rationale string) {
	d, ok := eval.Current().(*expr.DecisionExpr)
	if !ok {
		eval.ReportError("invalid use of ArchitectView: must appear in Decision")
		return
	}
	d.ArchitectView = rationale
}

// AddressesFinding links the enclosing Decision to a server-owned Skeptic finding ID.
func AddressesFinding(findingID string) {
	d, ok := eval.Current().(*expr.DecisionExpr)
	if !ok {
		eval.ReportError("invalid use of AddressesFinding: must appear in Decision")
		return
	}
	d.AddressesFindingID = findingID
}

// DraftOption adds an exploratory choice inside Decision before structural deltas are modeled.
func DraftOption(label string) *expr.OptionExpr {
	d, ok := eval.Current().(*expr.DecisionExpr)
	if !ok {
		eval.ReportError("invalid use of DraftOption: must appear in Decision")
		return nil
	}
	opt := &expr.OptionExpr{
		Decision: d,
		Label:    label,
		Draft:    true,
	}
	d.Options = append(d.Options, opt)
	return opt
}

// AddsContainer declares that the enclosing Decision Option introduces a new C4
// Container of kind ("service", "agent", "mcp", "store", or "external").
func AddsContainer(key, kind string) {
	appendOptionDelta("AddsContainer", expr.OptionDeltaExpr{
		Kind:          expr.DeltaAddsContainer,
		TargetKey:     key,
		ContainerKind: kind,
	})
}

// ChangesContainer declares that the enclosing Decision Option modifies an existing C4 Container.
func ChangesContainer(key, summary string) {
	appendOptionDelta("ChangesContainer", expr.OptionDeltaExpr{
		Kind:      expr.DeltaChangesContainer,
		TargetKey: key,
		Operation: summary,
	})
}

// RemovesContainer declares that the enclosing Decision Option removes an existing C4 Container.
func RemovesContainer(key string) {
	appendOptionDelta("RemovesContainer", expr.OptionDeltaExpr{
		Kind:      expr.DeltaRemovesContainer,
		TargetKey: key,
	})
}

// AddsCall declares that the enclosing Decision Option adds a cross-container
// invocation over transport ("grpc", "http", or "mcp").
func AddsCall(callerKey, targetKey, transport, operation string) {
	appendOptionDelta("AddsCall", expr.OptionDeltaExpr{
		Kind:         expr.DeltaAddsCall,
		TargetKey:    callerKey,
		SecondaryKey: targetKey,
		Transport:    transport,
		Operation:    operation,
	})
}

// ChangesCall declares that the enclosing Decision Option modifies an existing
// cross-container invocation.
func ChangesCall(callerKey, targetKey, transport, operation string) {
	appendOptionDelta("ChangesCall", expr.OptionDeltaExpr{
		Kind:         expr.DeltaChangesCall,
		TargetKey:    callerKey,
		SecondaryKey: targetKey,
		Transport:    transport,
		Operation:    operation,
	})
}

// RemovesCall declares that the enclosing Decision Option deletes an existing
// cross-container invocation.
func RemovesCall(callerKey, targetKey, operation string) {
	appendOptionDelta("RemovesCall", expr.OptionDeltaExpr{
		Kind:         expr.DeltaRemovesCall,
		TargetKey:    callerKey,
		SecondaryKey: targetKey,
		Operation:    operation,
	})
}

// AddsStream declares that the enclosing Decision Option introduces a Pulse
// stream event publication/subscription.
func AddsStream(streamKey, topic string) {
	appendOptionDelta("AddsStream", expr.OptionDeltaExpr{
		Kind:         expr.DeltaAddsStream,
		TargetKey:    streamKey,
		SecondaryKey: topic,
	})
}

// AddsConfirmation declares that the enclosing Decision Option gates stepKey
// behind human Confirmation.
func AddsConfirmation(stepKey string) {
	appendOptionDelta("AddsConfirmation", expr.OptionDeltaExpr{
		Kind:      expr.DeltaAddsConfirmation,
		TargetKey: stepKey,
	})
}

// MovesArea declares that the enclosing Decision Option reassigns areaKey to targetContainerKey.
func MovesArea(areaKey, targetContainerKey string) {
	appendOptionDelta("MovesArea", expr.OptionDeltaExpr{
		Kind:         expr.DeltaMovesArea,
		TargetKey:    areaKey,
		SecondaryKey: targetContainerKey,
	})
}

// NoStructuralChange explicitly marks the enclosing Decision Option as making
// zero C4 container, call, stream, confirmation, or area-assignment changes.
func NoStructuralChange() {
	opt, ok := eval.Current().(*expr.OptionExpr)
	if !ok {
		eval.ReportError("invalid use of NoStructuralChange: must appear in Decision Option")
		return
	}
	opt.NoChange = true
}

// appendOptionDelta attaches delta to the enclosing Decision Option.
func appendOptionDelta(caller string, delta expr.OptionDeltaExpr) {
	opt, ok := eval.Current().(*expr.OptionExpr)
	if !ok {
		eval.ReportError("invalid use of %s: must appear in Decision Option", caller)
		return
	}
	opt.Deltas = append(opt.Deltas, delta)
}
