// Package expr defines domain Stories evaluated by Goa's DSL engine. It has
// no dependency on an architecture, a test generator, or the Highbay runtime.
package expr

import (
	"fmt"
	"regexp"

	"goa.design/goa/v3/eval"
)

type (
	// RootExpr contains the Stories loaded by a Go design package.
	RootExpr struct {
		// Stories preserves declaration order.
		Stories []*StoryExpr
	}

	// StoryExpr describes a business capability, its participating roles,
	// optional domain Areas, and causal Flows.
	StoryExpr struct {
		eval.DSLFunc
		// Name is the human-facing Story title.
		Name string
		// Description explains the Story's business purpose.
		Description string
		// Actors preserves actor declaration order within its scope.
		Actors []*ActorExpr
		// Areas preserves domain-area declaration order within its scope.
		Areas []*AreaExpr
		// Flows preserves flow declaration order within its scope.
		Flows []*FlowExpr
	}

	// ActorExpr names a domain role, without prescribing its implementation.
	ActorExpr struct {
		eval.DSLFunc
		// Key is the Story-scoped actor identifier.
		Key string
		// Title is the human-facing actor label.
		Title string
		// Description explains the actor's role.
		Description string
	}

	// FlowExpr describes a directed causal path (plus optional alternate Branches)
	// through a Story. Incomplete paths are valid drafts; Complete derives whether
	// the path is ready for Agreement and scenario testing.
	FlowExpr struct {
		eval.DSLFunc
		// Key is the Story-scoped flow identifier.
		Key string
		// Title is the human-facing flow title.
		Title string
		// Description explains the flow's scenario.
		Description string
		// Story owns the actor, area, and flow key scopes.
		Story *StoryExpr
		// Steps preserves the declared order of trunk steps.
		Steps []*StepExpr
		// Branches preserves named alternate branches in declaration order.
		Branches []*BranchExpr
		// Examples preserves concrete step-through and test cases in declaration order.
		Examples []*ExampleExpr
		// Decisions are flow-level architectural/domain decisions in declaration order.
		Decisions []*DecisionExpr
	}

	// StepKind identifies a step's causal role in its flow.
	StepKind string

	// StepExpr describes one trigger, domain fact, or reaction.
	// Key remains unchanged when Summary or declaration order changes.
	StepExpr struct {
		eval.DSLFunc
		// Key is the Flow-scoped stable step identifier.
		Key string
		// ActorKey names the Story Actor that starts a Trigger or performs
		// a step that declares ByActor.
		ActorKey string
		// Summary is the plain-English timeline sentence.
		Summary string
		// Description provides optional longer context.
		Description string
		// Assumptions records behavior defaults on this step in declaration order.
		Assumptions []string
		// Kind identifies a Trigger, Happens, or Reaction.
		Kind StepKind
		// IsOutcome marks a Happens or Reaction step as an observable Flow outcome.
		IsOutcome bool
		// AreaKey optionally assigns this step to a Story Area key.
		AreaKey string
		// AfterKeys lists explicit causal predecessor step keys in declaration order.
		AfterKeys []string
		// WhenKey records the triggering event step key for a Reaction step.
		WhenKey string
		// SeesText describes the UI or view state observed by the actor on a Trigger step.
		SeesText string
		// ChapterTitle groups adjacent timeline steps under a human-readable phase heading.
		ChapterTitle string
		// AgentKey names the Goa-AI Agent that performs the step when agent-driven.
		AgentKey string
		// ToolIDs lists the agent tool IDs declared by UsesTool in declaration order.
		ToolIDs []string
		// RequiresConfirmation records whether a person must confirm the step.
		RequiresConfirmation bool
		// Calls lists cross-layer service method or MCP tool invocations in declaration order.
		Calls []*CallRefExpr
		// Publications lists Pulse stream topic publications in declaration order.
		Publications []*StreamTopicRefExpr
		// Dispatches lists Pulse worker-pool job dispatches in declaration order.
		Dispatches []*PoolJobRefExpr
		// Processes records the Pulse worker-pool job handled by a Reaction step when applicable.
		Processes *PoolJobRefExpr
		// Decisions share the owning flow's decision key scope.
		Decisions []*DecisionExpr
	}
)

const (
	// TriggerKind marks an initiating actor action.
	TriggerKind StepKind = "trigger"
	// HappensKind marks a domain fact or state transition.
	HappensKind StepKind = "happens"
	// ReactionKind marks an automated policy or Goa-AI agent reaction.
	ReactionKind StepKind = "reaction"
)

var (
	// Root is registered with Goa at package initialization. Like Goa's own
	// DSL roots, it belongs to one process-wide, non-concurrent evaluation.
	Root = new(RootExpr)
	// keyPattern accepts raw stable keys without rewriting their spelling.
	keyPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[-_][a-z0-9]+)*$`)
)

func init() {
	if err := eval.Register(Root); err != nil {
		panic(err)
	}
}

// EvalName identifies the portable Story root in Goa diagnostics.
func (*RootExpr) EvalName() string {
	return "Stories"
}

// DependsOn returns no roots: a Story requires no architecture declarations.
func (*RootExpr) DependsOn() []eval.Root {
	return nil
}

// Packages identifies the syntax and expression packages for diagnostics.
func (*RootExpr) Packages() []string {
	return []string{"github.com/goadesign/highbay/story/dsl", "github.com/goadesign/highbay/story/expr"}
}

// WalkSets exposes parents before children in every Goa evaluation phase.
func (r *RootExpr) WalkSets(walk eval.SetWalker) {
	walk(eval.ToExpressionSet(r.Stories))
	for _, story := range r.Stories {
		walk(eval.ToExpressionSet(story.Actors))
		walk(eval.ToExpressionSet(story.Areas))
		walk(eval.ToExpressionSet(story.Flows))
		for _, flow := range story.Flows {
			walk(eval.ToExpressionSet(flow.Steps))
			walk(eval.ToExpressionSet(flow.Branches))
			for _, branch := range flow.Branches {
				walk(eval.ToExpressionSet(branch.Steps))
			}
			walk(eval.ToExpressionSet(flow.Examples))
			walk(eval.ToExpressionSet(flow.Decisions))
			walkStepChildren(walk, flow.Steps)
			for _, branch := range flow.Branches {
				walkStepChildren(walk, branch.Steps)
			}
			for _, d := range flow.Decisions {
				walk(eval.ToExpressionSet(d.Options))
			}
		}
	}
}

// EvalName identifies a Story in Goa diagnostics.
func (s *StoryExpr) EvalName() string {
	return fmt.Sprintf("Story %q", s.Name)
}

// Validate checks the raw keys owned by the Story, independently of future
// evaluator names or generated Go symbols.
func (s *StoryExpr) Validate() error {
	var verr eval.ValidationErrors
	actors := make(map[string]struct{}, len(s.Actors))
	for _, actor := range s.Actors {
		validateKey(&verr, actor, actor.Key, actors)
	}
	areas := make(map[string]struct{}, len(s.Areas))
	for _, area := range s.Areas {
		validateKey(&verr, area, area.Key, areas)
	}
	flows := make(map[string]struct{}, len(s.Flows))
	for _, flow := range s.Flows {
		validateKey(&verr, flow, flow.Key, flows)
	}
	return &verr
}

// EvalName identifies an actor without interpreting its domain meaning.
func (a *ActorExpr) EvalName() string {
	return fmt.Sprintf("actor %q", a.Key)
}

// EvalName identifies a flow and its owning Story.
func (f *FlowExpr) EvalName() string {
	return fmt.Sprintf("flow %q in %s", f.Key, f.Story.EvalName())
}

// Complete reports whether one trunk Trigger reaches every step by After or
// When and the trunk and each named branch have an outcome. Highbay separately
// checks the answers to DeclaredDecisions when the person agrees to the design.
func (f *FlowExpr) Complete() bool {
	var (
		triggerKey string
		triggers   int
		outcome    bool
	)
	for _, step := range f.Steps {
		if step.InitiatesFlow() {
			triggers++
			triggerKey = step.Key
		} else {
			outcome = outcome || step.ResolvesOutcome()
		}
	}
	if triggers != 1 || !outcome || !allStepsReachableFrom(triggerKey, f.Steps, f.Steps) {
		return false
	}
	for _, branch := range f.Branches {
		branchOutcome := false
		for _, step := range branch.Steps {
			branchOutcome = branchOutcome || step.ResolvesOutcome()
		}
		if !branchOutcome {
			return false
		}
		combined := make([]*StepExpr, 0, len(f.Steps)+len(branch.Steps))
		combined = append(combined, f.Steps...)
		combined = append(combined, branch.Steps...)
		if !allStepsReachableFrom(triggerKey, combined, branch.Steps) {
			return false
		}
	}
	return true
}

// DeclaredDecisions returns all flow-level and step-level Decision declarations
// across trunk and branches in deterministic declaration order so the Change
// Card Agreement gate can verify every Decision has a recorded answer.
func (f *FlowExpr) DeclaredDecisions() []*DecisionExpr {
	var out []*DecisionExpr
	out = append(out, f.Decisions...)
	for _, step := range f.Steps {
		out = append(out, step.Decisions...)
	}
	for _, branch := range f.Branches {
		for _, step := range branch.Steps {
			out = append(out, step.Decisions...)
		}
	}
	return out
}

// Validate checks step, branch, example, and decision keys, actor and area
// references, the single-trigger rule, and causal cycles. Drafts can omit the
// trigger or outcomes and declare decisions awaiting answers.
func (f *FlowExpr) Validate() error {
	var verr eval.ValidationErrors
	actors := make(map[string]struct{}, len(f.Story.Actors))
	for _, actor := range f.Story.Actors {
		actors[actor.Key] = struct{}{}
	}
	areas := make(map[string]struct{}, len(f.Story.Areas))
	for _, area := range f.Story.Areas {
		areas[area.Key] = struct{}{}
	}
	steps := make(map[string]struct{}, len(f.Steps))
	trunkSet := make(map[string]*StepExpr, len(f.Steps))
	decisionKeys := make(map[string]struct{})
	triggers := 0

	validateStep := func(step *StepExpr, inBranch bool) {
		validateKey(&verr, step, step.Key, steps)
		if step.InitiatesFlow() || step.ActorKey != "" {
			if _, ok := actors[step.ActorKey]; !ok {
				verr.Add(step, "actor %q is not declared in %s", step.ActorKey, f.Story.EvalName())
			}
		}
		if step.InitiatesFlow() {
			if inBranch {
				verr.Add(step, "%s %q is not allowed inside a branch; reference the trunk divergence step with After(...) or When(...)", step.Kind, step.Key)
			} else {
				triggers++
				if triggers > 1 {
					verr.Add(step, "flow %q has more than one starting step", f.Key)
				}
			}
		}
		validateStepCausalBindings(&verr, step, f.Story, areas)
		for _, decision := range step.Decisions {
			validateKey(&verr, decision, decision.Key, decisionKeys)
		}
	}

	for _, step := range f.Steps {
		trunkSet[step.Key] = step
		validateStep(step, false)
	}
	branches := make(map[string]struct{}, len(f.Branches))
	for _, branch := range f.Branches {
		validateKey(&verr, branch, branch.Label, branches)
		for _, step := range branch.Steps {
			validateStep(step, true)
		}
	}
	examples := make(map[string]struct{}, len(f.Examples))
	for _, ex := range f.Examples {
		validateKey(&verr, ex, ex.Key, examples)
	}
	for _, decision := range f.Decisions {
		validateKey(&verr, decision, decision.Key, decisionKeys)
	}
	validateCausalDAG(&verr, f, trunkSet)
	return &verr
}

// EvalName identifies a step by its preserved domain key.
func (s *StepExpr) EvalName() string {
	return fmt.Sprintf("%s %q", s.Kind, s.Key)
}

// InitiatesFlow reports whether this step is the Flow's Trigger.
func (s *StepExpr) InitiatesFlow() bool {
	return s.Kind == TriggerKind
}

// ResolvesOutcome reports whether this step produces an observable Flow outcome.
func (s *StepExpr) ResolvesOutcome() bool {
	return s.IsOutcome
}

// walkStepChildren walks decisions and options attached to steps.
func walkStepChildren(walk eval.SetWalker, steps []*StepExpr) {
	for _, step := range steps {
		walk(eval.ToExpressionSet(step.Decisions))
		for _, d := range step.Decisions {
			walk(eval.ToExpressionSet(d.Options))
		}
	}
}

// validateKey enforces spelling and uniqueness in one domain-owned scope.
func validateKey(
	verr *eval.ValidationErrors,
	expression eval.Expression,
	key string,
	seen map[string]struct{},
) {
	if !keyPattern.MatchString(key) {
		verr.Add(expression, "invalid key %q: must match %s", key, keyPattern.String())
	}
	if _, ok := seen[key]; ok {
		verr.Add(expression, "duplicate key %q", key)
	}
	seen[key] = struct{}{}
}

// declaredStepSet returns the set of all step keys declared in the trunk and branches of f.
func (f *FlowExpr) declaredStepSet() map[string]struct{} {
	set := make(map[string]struct{}, len(f.Steps))
	for _, s := range f.Steps {
		set[s.Key] = struct{}{}
	}
	for _, b := range f.Branches {
		for _, s := range b.Steps {
			set[s.Key] = struct{}{}
		}
	}
	return set
}

// allStepsReachableFrom reports whether every step in required is reachable
// from startKey along directed AfterKeys edges within graphSteps.
func allStepsReachableFrom(startKey string, graphSteps, required []*StepExpr) bool {
	adj := make(map[string][]string, len(graphSteps))
	for _, s := range graphSteps {
		for _, pred := range s.AfterKeys {
			adj[pred] = append(adj[pred], s.Key)
		}
	}
	reachable := map[string]bool{startKey: true}
	queue := []string{startKey}
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		for _, next := range adj[curr] {
			if !reachable[next] {
				reachable[next] = true
				queue = append(queue, next)
			}
		}
	}
	for _, req := range required {
		if !reachable[req.Key] {
			return false
		}
	}
	return true
}
