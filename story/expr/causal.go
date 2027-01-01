// This file defines the causal domain discovery expressions (Areas, Branches,
// Examples, Decisions, Option structural deltas, and cross-layer contract
// references) added for multi-service Studio workflows while keeping story/expr
// free of architecture or runtime dependencies.
package expr

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"goa.design/goa/v3/eval"
)

type (
	// ExampleKind distinguishes deterministic assertions from model-judged evaluations.
	ExampleKind string

	// DeltaKind identifies the structural mutation previewed and checked for a Decision Option.
	DeltaKind string

	// AreaExpr groups domain rules, vocabulary, and owned state inside a Story,
	// optionally mapped to a deployable C4 Container key once boundaries settle.
	AreaExpr struct {
		eval.DSLFunc
		// Story is the owning Story expression.
		Story *StoryExpr
		// Key is the Story-scoped stable identifier of the Area.
		Key string
		// Title is the human-facing Area name.
		Title string
		// Description explains the domain responsibilities of this Area.
		Description string
		// ContainerKey optionally binds this Area to a C4 Container key (for example "orders").
		ContainerKey string
		// OwnedState lists durable tables, streams, or state stores owned by this Area.
		OwnedState []string
	}

	// BranchExpr describes a named alternate path diverging from a trunk step in a Flow.
	BranchExpr struct {
		eval.DSLFunc
		// Flow is the owning Flow expression.
		Flow *FlowExpr
		// Label is the branch identifier within the Flow (for example "insufficient-inventory").
		Label string
		// Description explains when this branch triggers and what differs from the trunk path.
		Description string
		// Steps lists the causal steps declared inside this branch in declaration order.
		Steps []*StepExpr
	}

	// CallRefExpr records a string-keyed cross-layer service method or MCP tool invocation on a StepExpr.
	CallRefExpr struct {
		// ServiceKey names the target Goa Service or C4 Container key.
		ServiceKey string
		// OperationKey names the invoked Goa method or MCP tool key.
		OperationKey string
	}

	// StreamTopicRefExpr records a string-keyed Pulse stream publication on a StepExpr.
	StreamTopicRefExpr struct {
		// StreamKey names the Pulse Stream key declared in story/pulse.
		StreamKey string
		// Topic names the published event topic (for example "order.placed").
		Topic string
	}

	// PoolJobRefExpr records a string-keyed Pulse worker-pool dispatch or handler on a StepExpr.
	PoolJobRefExpr struct {
		// PoolKey names the Pulse Pool key declared in story/pulse.
		PoolKey string
		// JobKey names the dispatched or processed job kind (for example "issue_refund").
		JobKey string
	}

	// ExampleExpr defines concrete sample data for stepping through and testing a Flow.
	ExampleExpr struct {
		eval.DSLFunc
		// Flow is the owning Flow expression.
		Flow *FlowExpr
		// Key is the Flow-scoped stable identifier of the Example.
		Key string
		// Title is the human-facing summary of the scenario case.
		Title string
		// Description explains the edge case or business invariant exercised.
		Description string
		// Input holds the sample input payload shown on the Flow's Trigger.
		Input string
		// StepValues holds optional intermediate payload values keyed by StepKey in declaration order.
		StepValues []StepValueExpr
		// Expect holds the expected result shown on steps marked with AsOutcome.
		Expect string
		// Kind selects "deterministic" (default) or "model_judged" verification.
		Kind ExampleKind
	}

	// StepValueExpr binds a sample intermediate value to a specific step inside an ExampleExpr.
	StepValueExpr struct {
		// StepKey names a step declared in the owning Flow.
		StepKey string
		// Value describes the concrete data observed at StepKey for this Example.
		Value string
	}

	// DecisionExpr records an unresolved architectural or domain decision with
	// machine-checkable Option deltas. Skeptic perspectives are never authored in
	// Story source; they come strictly from server-owned skeptic_findings records.
	DecisionExpr struct {
		eval.DSLFunc
		// Key is the stable identifier shared across a Flow's Decisions.
		Key string
		// Prompt is the human-facing decision question.
		Prompt string
		// Description provides additional domain context for the SME.
		Description string
		// ArchitectView states the Architect's concise framing or trade-off rationale.
		ArchitectView string
		// AddressesFindingID links this Decision to a server-owned Skeptic finding ID when applicable.
		AddressesFindingID string
		// Options lists the proposed choices in declaration order.
		Options []*OptionExpr
	}

	// OptionExpr describes one choice on a DecisionExpr and its declared structural changes.
	OptionExpr struct {
		eval.DSLFunc
		// Decision is the owning Decision expression.
		Decision *DecisionExpr
		// Label is the distinct human-facing choice text.
		Label string
		// Commitment records exactly what a person authorizes by choosing this option.
		Commitment string
		// Description explains trade-offs of choosing this option.
		Description string
		// Draft marks an early exploratory option whose structural deltas are not finalized yet.
		Draft bool
		// NoChange explicitly states that selecting this option makes zero C4/Area/Confirmation changes.
		NoChange bool
		// Deltas lists the declared structural mutations in declaration order.
		Deltas []OptionDeltaExpr
	}

	// OptionDeltaExpr describes one atomic structural addition, modification, or removal
	// previewed in Studio and verified by designeval on the revision transition that applies an answer.
	OptionDeltaExpr struct {
		// Kind identifies the delta operation (for example DeltaAddsContainer or DeltaMovesArea).
		Kind DeltaKind
		// TargetKey is the primary container, area, stream, or step key affected.
		TargetKey string
		// SecondaryKey holds the target container (Calls/MovesArea) or topic (AddsStream).
		SecondaryKey string
		// ContainerKind holds "service", "agent", "mcp", "store", or "external" for AddsContainer.
		ContainerKind string
		// Transport holds "grpc", "http", or "mcp" for AddsCall and ChangesCall.
		Transport string
		// Operation holds the method/tool name for Call deltas or change summary for ChangesContainer.
		Operation string
	}
)

const (
	// ExampleDeterministic asserts exact deterministic outputs in E2E scenarios.
	ExampleDeterministic ExampleKind = "deterministic"
	// ExampleModelJudged uses rubric-based Goa-AI evaluation for open-ended model outputs.
	ExampleModelJudged ExampleKind = "model_judged"

	// DeltaAddsContainer declares that an option introduces a new C4 Container.
	DeltaAddsContainer DeltaKind = "adds_container"
	// DeltaChangesContainer declares that an option modifies an existing C4 Container's role/state.
	DeltaChangesContainer DeltaKind = "changes_container"
	// DeltaRemovesContainer declares that an option deletes an existing C4 Container.
	DeltaRemovesContainer DeltaKind = "removes_container"
	// DeltaAddsCall declares that an option adds a cross-container gRPC, HTTP, or MCP invocation.
	DeltaAddsCall DeltaKind = "adds_call"
	// DeltaChangesCall declares that an option modifies an existing cross-container invocation.
	DeltaChangesCall DeltaKind = "changes_call"
	// DeltaRemovesCall declares that an option deletes an existing cross-container invocation.
	DeltaRemovesCall DeltaKind = "removes_call"
	// DeltaAddsStream declares that an option adds a Pulse stream event publication/subscription.
	DeltaAddsStream DeltaKind = "adds_stream"
	// DeltaAddsConfirmation declares that an option gates a step behind human Confirmation.
	DeltaAddsConfirmation DeltaKind = "adds_confirmation"
	// DeltaMovesArea declares that an option reassigns an Area to a different C4 Container.
	DeltaMovesArea DeltaKind = "moves_area"
)

var (
	// dotRefKeyPattern accepts hierarchical topic, method, and finding keys such as "order.placed".
	dotRefKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]*$`)
	// allowedContainerKinds enumerates valid C4 container kinds for AddsContainer.
	allowedContainerKinds = []string{"service", "agent", "mcp", "store", "external"}
	// allowedCallTransports enumerates valid C4 call transports for AddsCall and ChangesCall.
	allowedCallTransports = []string{"grpc", "http", "mcp"}
)

// EvalName identifies an Area in Goa diagnostics.
func (a *AreaExpr) EvalName() string {
	return fmt.Sprintf("area %q in %s", a.Key, a.Story.EvalName())
}

// Validate checks optional ContainerKey syntax and non-empty OwnedState entries.
func (a *AreaExpr) Validate() error {
	var verr eval.ValidationErrors
	if a.ContainerKey != "" && !keyPattern.MatchString(a.ContainerKey) {
		verr.Add(a, "invalid container key %q: must match %s", a.ContainerKey, keyPattern.String())
	}
	for _, state := range a.OwnedState {
		if strings.TrimSpace(state) == "" {
			verr.Add(a, "owned state name must not be empty")
		}
	}
	return &verr
}

// EvalName identifies a Flow branch in Goa diagnostics.
func (b *BranchExpr) EvalName() string {
	return fmt.Sprintf("branch %q in %s", b.Label, b.Flow.EvalName())
}

// EvalName identifies a Flow example in Goa diagnostics.
func (e *ExampleExpr) EvalName() string {
	return fmt.Sprintf("example %q in %s", e.Key, e.Flow.EvalName())
}

// Prepare defaults an unset ExampleKind to ExampleDeterministic.
func (e *ExampleExpr) Prepare() {
	if e.Kind == "" {
		e.Kind = ExampleDeterministic
	}
}

// Validate checks Example kind, non-empty Input/Expect when provided, and StepValue step references.
func (e *ExampleExpr) Validate() error {
	var verr eval.ValidationErrors
	if e.Kind != ExampleDeterministic && e.Kind != ExampleModelJudged {
		verr.Add(e, "invalid example kind %q: must be %q or %q", e.Kind, ExampleDeterministic, ExampleModelJudged)
	}
	if strings.TrimSpace(e.Title) == "" {
		verr.Add(e, "example title must not be empty")
	}
	declaredSteps := e.Flow.declaredStepSet()
	seenSteps := make(map[string]struct{}, len(e.StepValues))
	for _, sv := range e.StepValues {
		if _, ok := declaredSteps[sv.StepKey]; !ok {
			verr.Add(e, "step_value references unknown step %q in %s", sv.StepKey, e.Flow.EvalName())
		}
		if _, dup := seenSteps[sv.StepKey]; dup {
			verr.Add(e, "duplicate step_value for step %q", sv.StepKey)
		}
		seenSteps[sv.StepKey] = struct{}{}
		if strings.TrimSpace(sv.Value) == "" {
			verr.Add(e, "step_value for step %q must not be empty", sv.StepKey)
		}
	}
	return &verr
}

// EvalName identifies a Decision in Goa diagnostics.
func (d *DecisionExpr) EvalName() string {
	return fmt.Sprintf("decision %q", d.Key)
}

// Validate checks the prompt, optional finding ID, and unique option labels
// and commitments within this decision.
func (d *DecisionExpr) Validate() error {
	var verr eval.ValidationErrors
	if strings.TrimSpace(d.Prompt) == "" {
		verr.Add(d, "decision prompt must not be empty")
	}
	if d.AddressesFindingID != "" && !dotRefKeyPattern.MatchString(d.AddressesFindingID) {
		verr.Add(d, "invalid finding ID %q", d.AddressesFindingID)
	}
	labels := make(map[string]struct{}, len(d.Options))
	commitments := make(map[string]string, len(d.Options))
	for _, opt := range d.Options {
		if strings.TrimSpace(opt.Label) == "" {
			verr.Add(d, "decision option label must not be empty")
			continue
		}
		if _, dup := labels[opt.Label]; dup {
			verr.Add(d, "duplicate decision option %q", opt.Label)
		}
		labels[opt.Label] = struct{}{}
		if opt.Commitment != "" {
			if label, exists := commitments[opt.Commitment]; exists {
				verr.Add(opt, "options %q and %q must declare distinct commitment text", label, opt.Label)
			} else {
				commitments[opt.Commitment] = opt.Label
			}
		}
		validateOption(&verr, opt)
	}
	return &verr
}

// EvalName identifies a Decision Option in Goa diagnostics.
func (o *OptionExpr) EvalName() string {
	return fmt.Sprintf("option %q in %s", o.Label, o.Decision.EvalName())
}

// validateOption checks commitments and structural choices on finalized
// options, including the keys referenced by their deltas.
func validateOption(verr *eval.ValidationErrors, opt *OptionExpr) {
	if opt.Draft {
		if opt.Commitment != "" {
			verr.Add(opt, "draft option %q cannot declare a commitment; use Option(...) instead", opt.Label)
		}
		if opt.NoChange || len(opt.Deltas) > 0 {
			verr.Add(opt, "draft option %q cannot declare structural deltas; use Option(...) instead", opt.Label)
		}
		return
	}
	if opt.NoChange && len(opt.Deltas) > 0 {
		verr.Add(opt, "option %q cannot combine NoStructuralChange() with structural deltas", opt.Label)
		return
	}
	if !opt.NoChange && len(opt.Deltas) == 0 {
		verr.Add(opt, "option %q must declare at least one structural delta or NoStructuralChange(); use DraftOption(%q) while exploring", opt.Label, opt.Label)
		return
	}
	for _, d := range opt.Deltas {
		validateOptionDelta(verr, opt, d)
	}
}

// validateOptionDelta checks key syntax and enum constraints for one OptionDeltaExpr.
func validateOptionDelta(verr *eval.ValidationErrors, opt *OptionExpr, d OptionDeltaExpr) {
	if !keyPattern.MatchString(d.TargetKey) {
		verr.Add(opt, "%s invalid key %q: must match %s", d.Kind, d.TargetKey, keyPattern.String())
	}
	switch d.Kind {
	case DeltaAddsContainer:
		if !slices.Contains(allowedContainerKinds, d.ContainerKind) {
			verr.Add(opt, "AddsContainer(%q, %q): kind must be one of %v", d.TargetKey, d.ContainerKind, allowedContainerKinds)
		}
	case DeltaChangesContainer:
		if strings.TrimSpace(d.Operation) == "" {
			verr.Add(opt, "ChangesContainer(%q): change summary must not be empty", d.TargetKey)
		}
	case DeltaRemovesContainer, DeltaAddsConfirmation:
		// TargetKey validated above.
	case DeltaAddsCall, DeltaChangesCall:
		if !keyPattern.MatchString(d.SecondaryKey) {
			verr.Add(opt, "%s invalid target key %q: must match %s", d.Kind, d.SecondaryKey, keyPattern.String())
		}
		if !slices.Contains(allowedCallTransports, d.Transport) {
			verr.Add(opt, "%s invalid transport %q: must be one of %v", d.Kind, d.Transport, allowedCallTransports)
		}
		if !dotRefKeyPattern.MatchString(d.Operation) {
			verr.Add(opt, "%s invalid operation %q", d.Kind, d.Operation)
		}
	case DeltaRemovesCall:
		if !keyPattern.MatchString(d.SecondaryKey) {
			verr.Add(opt, "RemovesCall invalid target key %q: must match %s", d.SecondaryKey, keyPattern.String())
		}
		if !dotRefKeyPattern.MatchString(d.Operation) {
			verr.Add(opt, "RemovesCall invalid operation %q", d.Operation)
		}
	case DeltaAddsStream:
		if !dotRefKeyPattern.MatchString(d.SecondaryKey) {
			verr.Add(opt, "AddsStream invalid topic %q", d.SecondaryKey)
		}
	case DeltaMovesArea:
		if !keyPattern.MatchString(d.SecondaryKey) {
			verr.Add(opt, "MovesArea invalid target container key %q: must match %s", d.SecondaryKey, keyPattern.String())
		}
	}
}

// validateStepCausalBindings checks a step's Area, actor and agent declarations,
// and the syntax of its cross-layer references.
func validateStepCausalBindings(
	verr *eval.ValidationErrors,
	step *StepExpr,
	story *StoryExpr,
	areas map[string]struct{},
) {
	if step.AreaKey != "" {
		if !keyPattern.MatchString(step.AreaKey) {
			verr.Add(step, "invalid area key %q: must match %s", step.AreaKey, keyPattern.String())
		} else if _, ok := areas[step.AreaKey]; !ok {
			verr.Add(step, "area %q is not declared in %s", step.AreaKey, story.EvalName())
		}
	}
	if step.AgentKey != "" && !keyPattern.MatchString(step.AgentKey) {
		verr.Add(step, "invalid agent key %q: must match %s", step.AgentKey, keyPattern.String())
	}
	if !step.InitiatesFlow() && step.ActorKey != "" && step.AgentKey != "" {
		verr.Add(step, "ByActor and ByAgent cannot appear on the same step")
	}
	if len(step.ToolIDs) > 0 && step.AgentKey == "" {
		verr.Add(step, "UsesTool requires ByAgent on the same step")
	}
	if step.InitiatesFlow() && step.IsOutcome {
		verr.Add(step, "AsOutcome() is not valid on %s %q; declare a separate outcome step", step.Kind, step.Key)
	}
	if step.SeesText != "" && !step.InitiatesFlow() {
		verr.Add(step, "Sees(...) is only valid on a Trigger")
	}
	for _, call := range step.Calls {
		if !keyPattern.MatchString(call.ServiceKey) {
			verr.Add(step, "Calls invalid service key %q: must match %s", call.ServiceKey, keyPattern.String())
		}
		if !dotRefKeyPattern.MatchString(call.OperationKey) {
			verr.Add(step, "Calls invalid operation key %q", call.OperationKey)
		}
	}
	for _, pub := range step.Publications {
		if !keyPattern.MatchString(pub.StreamKey) {
			verr.Add(step, "Publishes invalid stream key %q: must match %s", pub.StreamKey, keyPattern.String())
		}
		if !dotRefKeyPattern.MatchString(pub.Topic) {
			verr.Add(step, "Publishes invalid topic %q", pub.Topic)
		}
	}
	for _, disp := range step.Dispatches {
		if !keyPattern.MatchString(disp.PoolKey) {
			verr.Add(step, "Dispatches invalid pool key %q: must match %s", disp.PoolKey, keyPattern.String())
		}
		if !dotRefKeyPattern.MatchString(disp.JobKey) {
			verr.Add(step, "Dispatches invalid job key %q", disp.JobKey)
		}
	}
	if step.Processes != nil {
		if !keyPattern.MatchString(step.Processes.PoolKey) {
			verr.Add(step, "Processes invalid pool key %q: must match %s", step.Processes.PoolKey, keyPattern.String())
		}
		if !dotRefKeyPattern.MatchString(step.Processes.JobKey) {
			verr.Add(step, "Processes invalid job key %q", step.Processes.JobKey)
		}
	}
}

// validateCausalDAG verifies that every After/When predecessor exists in the
// allowed scope (trunk steps for trunk; trunk + same-branch steps for a branch)
// and that the directed causal graph contains zero cycles.
func validateCausalDAG(verr *eval.ValidationErrors, f *FlowExpr, trunkSet map[string]*StepExpr) {
	checkGraph := func(scopeSteps []*StepExpr, allowed map[string]*StepExpr) {
		adj := make(map[string][]string, len(allowed))
		for _, step := range scopeSteps {
			for _, pred := range step.AfterKeys {
				if pred == step.Key {
					verr.Add(step, "step %q cannot depend on itself", step.Key)
					continue
				}
				if _, ok := allowed[pred]; !ok {
					verr.Add(step, "step %q depends on unknown or out-of-scope step %q in %s", step.Key, pred, f.EvalName())
					continue
				}
				adj[pred] = append(adj[pred], step.Key)
			}
		}
		const (
			unvisited = 0
			visiting  = 1
			visited   = 2
		)
		state := make(map[string]int, len(allowed))
		var dfs func(k string) bool
		dfs = func(k string) bool {
			state[k] = visiting
			for _, next := range adj[k] {
				if state[next] == visiting {
					return true
				}
				if state[next] == unvisited && dfs(next) {
					return true
				}
			}
			state[k] = visited
			return false
		}
		for _, step := range scopeSteps {
			if state[step.Key] == unvisited && dfs(step.Key) {
				verr.Add(f, "causal cycle detected involving step %q in %s", step.Key, f.EvalName())
				return
			}
		}
	}

	checkGraph(f.Steps, trunkSet)
	for _, branch := range f.Branches {
		allowed := make(map[string]*StepExpr, len(trunkSet)+len(branch.Steps))
		for k, v := range trunkSet {
			allowed[k] = v
		}
		combined := make([]*StepExpr, 0, len(f.Steps)+len(branch.Steps))
		combined = append(combined, f.Steps...)
		for _, bs := range branch.Steps {
			allowed[bs.Key] = bs
			combined = append(combined, bs)
		}
		checkGraph(combined, allowed)
	}
}
