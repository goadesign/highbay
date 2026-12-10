// Package expr defines domain Stories evaluated by Goa's DSL engine. It has
// no dependency on an architecture, a test generator, or the Highbay runtime.
package expr

import (
	"fmt"
	"regexp"
	"strings"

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
		// Questions are legacy flow-level open questions in declaration order.
		Questions []*QuestionExpr
		// Decisions are flow-level architectural/domain decisions in declaration order.
		Decisions []*DecisionExpr
	}

	// StepKind identifies a step's causal role in its flow.
	StepKind string

	// StepExpr describes one trigger, domain fact, automated/agent reaction,
	// intermediate action, or observable business outcome.
	// Key remains unchanged when Summary or declaration order changes.
	StepExpr struct {
		eval.DSLFunc
		// Key is the Flow-scoped stable step identifier.
		Key string
		// ActorKey names a Story Actor when required (StartsWith, Step, Outcome, Trigger).
		ActorKey string
		// Summary is the plain-English timeline sentence.
		Summary string
		// Description provides optional longer context.
		Description string
		// Assumptions records behavior defaults on this step in declaration order.
		Assumptions []string
		// Kind identifies whether this step is a start/trigger, action/happens/reaction, or outcome.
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
		// AgentKey names the Goa-AI Agent executing a Reaction step when agent-driven.
		AgentKey string
		// RequiresConfirmation marks a Reaction or action step as gated by human confirmation.
		RequiresConfirmation bool
		// Calls lists cross-layer service method or MCP tool invocations in declaration order.
		Calls []*CallRefExpr
		// Publications lists Pulse stream topic publications in declaration order.
		Publications []*StreamTopicRefExpr
		// Dispatches lists Pulse worker-pool job dispatches in declaration order.
		Dispatches []*PoolJobRefExpr
		// Processes records the Pulse worker-pool job handled by a Reaction step when applicable.
		Processes *PoolJobRefExpr
		// Questions share the owning flow's question/decision key scope.
		Questions []*QuestionExpr
		// Decisions share the owning flow's question/decision key scope.
		Decisions []*DecisionExpr
	}

	// QuestionExpr records an unresolved decision attached to a flow or step.
	// Options are suggestions, not answers; the question remains open until
	// its declaration is removed when the Story is refined.
	QuestionExpr struct {
		eval.DSLFunc
		// Key is the Flow-scoped question identifier.
		Key string
		// Prompt is the human-facing question text.
		Prompt string
		// Description provides additional context for the question.
		Description string
		// Options lists suggested answer labels in declaration order.
		Options []string
	}
)

const (
	// Start marks a legacy v1 step that initiates a flow.
	Start StepKind = "start"
	// Action marks a legacy v1 intermediate business action.
	Action StepKind = "step"
	// Outcome marks a legacy v1 observable result of the flow.
	Outcome StepKind = "outcome"
	// TriggerKind marks a causal v2 initiating actor action.
	TriggerKind StepKind = "trigger"
	// HappensKind marks a causal v2 domain fact or state transition.
	HappensKind StepKind = "happens"
	// ReactionKind marks a causal v2 automated policy or Goa-AI agent reaction.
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
			walk(eval.ToExpressionSet(flow.Questions))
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
	if strings.TrimSpace(s.Name) == "" {
		verr.Add(s, "Story name must not be empty")
	}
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

// Complete reports whether the flow is structurally complete: it has a trunk
// start/trigger, at least one trunk outcome, every declared branch is non-empty
// with at least one outcome, all causal v2 steps and branch roots are reachable
// from the trunk start/trigger via After/When links, and no legacy v1 Questions
// remain open. Declared v2 Decisions do not hide a structurally complete flow
// from the finished set: Change Card Agreement joins DeclaredDecisions() with
// server-owned answers, Option transition verdicts, and Skeptic finding links.
func (f *FlowExpr) Complete() bool {
	if len(f.Questions) > 0 {
		return false
	}
	var (
		startKey string
		starts   int
		outcome  bool
	)
	for _, step := range f.Steps {
		if len(step.Questions) > 0 {
			return false
		}
		if step.InitiatesFlow() {
			starts++
			startKey = step.Key
		}
		outcome = outcome || (step.ResolvesOutcome() && !step.InitiatesFlow())
	}
	if starts != 1 || !outcome {
		return false
	}
	for _, branch := range f.Branches {
		if len(branch.Steps) == 0 {
			return false
		}
		branchOutcome := false
		for _, step := range branch.Steps {
			if len(step.Questions) > 0 {
				return false
			}
			branchOutcome = branchOutcome || step.ResolvesOutcome()
		}
		if !branchOutcome {
			return false
		}
	}
	if f.isCausalFlow() {
		if !allStepsReachableFrom(startKey, f.Steps, f.Steps) {
			return false
		}
		for _, branch := range f.Branches {
			combined := make([]*StepExpr, 0, len(f.Steps)+len(branch.Steps))
			combined = append(combined, f.Steps...)
			combined = append(combined, branch.Steps...)
			if !allStepsReachableFrom(startKey, combined, branch.Steps) {
				return false
			}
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

// Validate checks step, branch, example, question, and decision keys, actor/area
// references, the single start/trigger invariant, and causal DAG acyclicity.
// Missing starts, missing outcomes, and open questions/decisions are unfinished
// content, not validation errors.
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
	openItems := make(map[string]struct{})
	starts := 0

	validateStep := func(step *StepExpr, inBranch bool) {
		validateKey(&verr, step, step.Key, steps)
		if step.requiresActor() {
			if _, ok := actors[step.ActorKey]; !ok {
				verr.Add(step, "actor %q is not declared in %s", step.ActorKey, f.Story.EvalName())
			}
		}
		if step.InitiatesFlow() {
			if inBranch {
				verr.Add(step, "%s %q is not allowed inside a branch; reference the trunk divergence step with After(...) or When(...)", step.Kind, step.Key)
			} else {
				starts++
				if starts > 1 {
					verr.Add(step, "flow %q has more than one starting step", f.Key)
				}
			}
		}
		validateStepCausalBindings(&verr, step, f.Story, areas)
		for _, question := range step.Questions {
			validateKey(&verr, question, question.Key, openItems)
		}
		for _, decision := range step.Decisions {
			validateKey(&verr, decision, decision.Key, openItems)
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
	for _, question := range f.Questions {
		validateKey(&verr, question, question.Key, openItems)
	}
	for _, decision := range f.Decisions {
		validateKey(&verr, decision, decision.Key, openItems)
	}
	validateCausalDAG(&verr, f, trunkSet)
	return &verr
}

// EvalName identifies a step by its preserved domain key.
func (s *StepExpr) EvalName() string {
	return fmt.Sprintf("%s %q", s.Kind, s.Key)
}

// InitiatesFlow reports whether this step starts a Flow (StartsWith or Trigger).
func (s *StepExpr) InitiatesFlow() bool {
	return s.Kind == Start || s.Kind == TriggerKind
}

// ResolvesOutcome reports whether this step produces an observable Flow outcome.
func (s *StepExpr) ResolvesOutcome() bool {
	return s.Kind == Outcome || s.IsOutcome
}

// EvalName identifies an unresolved question by its preserved key.
func (q *QuestionExpr) EvalName() string {
	return fmt.Sprintf("question %q", q.Key)
}

// Validate rejects empty and repeated option labels. A question may have no
// suggested options while its author is still exploring the decision.
func (q *QuestionExpr) Validate() error {
	var verr eval.ValidationErrors
	options := make(map[string]struct{}, len(q.Options))
	for _, option := range q.Options {
		if strings.TrimSpace(option) == "" {
			verr.Add(q, "question option must not be empty")
		}
		if _, ok := options[option]; ok {
			verr.Add(q, "duplicate question option %q", option)
		}
		options[option] = struct{}{}
	}
	return &verr
}

// walkStepChildren walks questions, decisions, and decision options attached to steps.
func walkStepChildren(walk eval.SetWalker, steps []*StepExpr) {
	for _, step := range steps {
		walk(eval.ToExpressionSet(step.Questions))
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

// requiresActor reports whether this StepKind requires a declared Story ActorKey.
// Happens and Reaction omit ActorKey so domain events and automated policies
// can be drafted before system boundaries exist.
func (s *StepExpr) requiresActor() bool {
	return s.Kind == Start || s.Kind == Action || s.Kind == Outcome || s.Kind == TriggerKind
}

// isCausalFlow reports whether f uses v2 causal steps, explicit After/When edges, or Branches.
func (f *FlowExpr) isCausalFlow() bool {
	if len(f.Branches) > 0 {
		return true
	}
	for _, step := range f.Steps {
		if step.Kind == TriggerKind || step.Kind == HappensKind || step.Kind == ReactionKind || len(step.AfterKeys) > 0 {
			return true
		}
	}
	return false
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
