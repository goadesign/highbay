// Package dsl declares domain Stories as ordinary Go source. Goa evaluates
// the declarations into the portable values in story/expr.
package dsl

import (
	"slices"
	"strings"

	"github.com/goadesign/highbay/story/expr"
	"goa.design/goa/v3/eval"
)

// Story declares a named business capability at the design's top level.
// Its function declares Actors, Areas, Flows, and an optional Description.
func Story(name string, fn func()) *expr.StoryExpr {
	if eval.Current() != eval.Top {
		eval.ReportError("invalid use of Story: must appear at the top level")
		return nil
	}
	story := &expr.StoryExpr{Name: name, DSLFunc: fn}
	expr.Root.Stories = append(expr.Root.Stories, story)
	return story
}

// Actor declares a business role in a Story. Key is its stable identity;
// title is editable wording. The optional function accepts Description.
func Actor(key, title string, fn ...func()) *expr.ActorExpr {
	story, ok := eval.Current().(*expr.StoryExpr)
	if !ok {
		eval.ReportError("invalid use of Actor: must appear in Story")
		return nil
	}
	actor := &expr.ActorExpr{Key: key, Title: title, DSLFunc: optionalDSL(fn)}
	story.Actors = append(story.Actors, actor)
	return actor
}

// Flow declares a directed causal business path in a Story. Its function
// accepts Trigger, Happens, Reaction, Branch, Example, Decision, StartsWith,
// Step, Outcome, Question, and Description. Unfinished flows are valid drafts
// and remain visible alongside finished flows.
func Flow(key, title string, fn func()) *expr.FlowExpr {
	story, ok := eval.Current().(*expr.StoryExpr)
	if !ok {
		eval.ReportError("invalid use of Flow: must appear in Story")
		return nil
	}
	flow := &expr.FlowExpr{Key: key, Title: title, Story: story, DSLFunc: fn}
	story.Flows = append(story.Flows, flow)
	return flow
}

// StartsWith declares a flow's single starting step. ActorKey names an Actor
// in the same Story. The optional function accepts Description, Assumption,
// Question, and Decision.
func StartsWith(key, actorKey, summary string, fn ...func()) *expr.StepExpr {
	return appendFlowStep(expr.Start, key, actorKey, summary, fn)
}

// Step declares an intermediate business action in a Flow. Its stable key
// survives summary and order edits. The optional function accepts Description,
// Assumption, Question, and Decision. ActorKey names an Actor in the same Story.
func Step(key, actorKey, summary string, fn ...func()) *expr.StepExpr {
	return appendFlowStep(expr.Action, key, actorKey, summary, fn)
}

// Outcome declares an observable result in a Flow. A finished flow requires
// at least one outcome. The optional function accepts Description, Assumption,
// Question, and Decision. ActorKey names an Actor in the same Story.
func Outcome(key, actorKey, summary string, fn ...func()) *expr.StepExpr {
	return appendFlowStep(expr.Outcome, key, actorKey, summary, fn)
}

// Assumption records a behavior default on its owning step. Each declaration
// keeps its exact text and its place in the step's list.
func Assumption(text string) {
	step, ok := eval.Current().(*expr.StepExpr)
	if !ok {
		eval.ReportError("invalid use of Assumption: must appear in a Flow step")
		return
	}
	if strings.TrimSpace(text) == "" {
		eval.ReportError("Assumption text must not be blank")
		return
	}
	if slices.Contains(step.Assumptions, text) {
		eval.ReportError("duplicate Assumption on this step")
		return
	}
	step.Assumptions = append(step.Assumptions, text)
}

// Question declares an unresolved legacy question in a Flow or any of its steps.
// Keys are unique across all questions and decisions in that flow. The optional
// function accepts suggested Options and Description.
func Question(key, prompt string, fn ...func()) *expr.QuestionExpr {
	question := &expr.QuestionExpr{Key: key, Prompt: prompt}
	switch current := eval.Current().(type) {
	case *expr.FlowExpr:
		current.Questions = append(current.Questions, question)
	case *expr.StepExpr:
		current.Questions = append(current.Questions, question)
	default:
		eval.ReportError("invalid use of Question: must appear in Flow or a step")
		return nil
	}
	question.DSLFunc = optionalDSL(fn)
	return question
}

// Option adds a distinct, nonempty suggested choice inside Question or Decision.
// Inside Decision, the nested function can state what the person authorizes
// with Commitment and declare structural deltas or NoStructuralChange.
func Option(label string, fn ...func()) *expr.OptionExpr {
	switch current := eval.Current().(type) {
	case *expr.QuestionExpr:
		if len(fn) > 0 {
			eval.ReportError("too many arguments: Option in Question does not accept a nested DSL function; use Decision for structural option deltas")
			return nil
		}
		current.Options = append(current.Options, label)
		return nil
	case *expr.DecisionExpr:
		opt := &expr.OptionExpr{
			Decision: current,
			Label:    label,
			DSLFunc:  optionalDSL(fn),
		}
		current.Options = append(current.Options, opt)
		return opt
	default:
		eval.ReportError("invalid use of Option: must appear in Question or Decision")
		return nil
	}
}

// Commitment states what a person authorizes by choosing this Decision Option.
// Story preserves the nonblank text exactly so designs can compare the promise
// across changes to its implementation.
func Commitment(text string) {
	option, ok := eval.Current().(*expr.OptionExpr)
	if !ok {
		eval.ReportError("invalid use of Commitment: must appear in a Decision Option")
		return
	}
	if strings.TrimSpace(text) == "" {
		eval.ReportError("Commitment text must not be blank")
		return
	}
	if option.Commitment != "" {
		eval.ReportError("Commitment may only be declared once per Option")
		return
	}
	option.Commitment = text
}

// Description adds explanatory text inside Story, Actor, Area, Flow, Branch,
// Example, any step, Question, Decision, or Decision Option.
func Description(text string) {
	switch current := eval.Current().(type) {
	case *expr.StoryExpr:
		current.Description = text
	case *expr.ActorExpr:
		current.Description = text
	case *expr.AreaExpr:
		current.Description = text
	case *expr.FlowExpr:
		current.Description = text
	case *expr.BranchExpr:
		current.Description = text
	case *expr.ExampleExpr:
		current.Description = text
	case *expr.StepExpr:
		current.Description = text
	case *expr.QuestionExpr:
		current.Description = text
	case *expr.DecisionExpr:
		current.Description = text
	case *expr.OptionExpr:
		current.Description = text
	default:
		eval.ReportError("invalid use of Description: must appear in a Story declaration")
	}
}

// appendFlowStep appends a step expression to the enclosing Flow or Branch in declaration order.
func appendFlowStep(kind expr.StepKind, key, actorKey, summary string, fn []func()) *expr.StepExpr {
	s := &expr.StepExpr{
		Key:      key,
		ActorKey: actorKey,
		Summary:  summary,
		Kind:     kind,
		DSLFunc:  optionalDSL(fn),
	}
	switch current := eval.Current().(type) {
	case *expr.FlowExpr:
		current.Steps = append(current.Steps, s)
	case *expr.BranchExpr:
		current.Steps = append(current.Steps, s)
	default:
		eval.ReportError("invalid use of %s: must appear in Flow or Branch", kind)
		return nil
	}
	return s
}

// optionalDSL permits zero or one customization function, as documented by
// declarations with optional nested DSL.
func optionalDSL(fn []func()) eval.DSLFunc {
	if len(fn) > 1 {
		eval.ReportError("too many arguments: expected at most one nested DSL function")
		return nil
	}
	if len(fn) == 0 {
		return nil
	}
	return fn[0]
}
