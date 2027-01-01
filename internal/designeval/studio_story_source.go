// This file reads the Story and Pulse declarations with the target's selected
// Story module. It reads the evaluated expressions without exposing
// DSL functions or backreferences across the compiler process boundary.
package designeval

// studioStorySource writes the evaluated Story and Pulse records using the
// field names of the Studio Go result types. The host owns cross-layer checks.
const studioStorySource = `package main

import (
	"fmt"
	"strings"

	storyexpr "github.com/goadesign/highbay/story/expr"
	"github.com/goadesign/highbay/story/pulse"
	goaexpr "goa.design/goa/v3/expr"
)

type (
	studioStoryLayer struct {
		Areas []studioArea
		Flows []studioFlow
		PulseStreams []studioStream
		PulsePools []studioPool
	}
	studioArea struct {
		Key, Title, Story string
		Description, ContainerKey *string
		OwnedState []string
	}
	studioFlow struct {
		Key, Title, Story string
		Description *string
		Complete bool
		Steps []studioStep
		Branches []studioBranch
		Examples []studioExample
		Decisions []studioDecision
		ToolsByStep map[string][]string
	}
	studioStep struct {
		Key, Kind, Summary string
		ActorKey, AreaKey, Chapter, Description, Sees, When, ByAgent, BranchLabel *string
		RequiresConfirmation, IsOutcome bool
		After []string
		Assumptions []string
		Calls []studioCall
		Publishes []studioEvent
		Dispatches, Processes []studioJob
	}
	studioBranch struct {
		Label string
		StepKeys []string
	}
	studioCall struct { ServiceKey, Operation string }
	studioEvent struct { StreamKey, Topic string }
	studioJob struct { PoolKey, JobType string }
	studioExample struct {
		Key, Title, Input, Expect, VerificationKind string
		StepValues map[string]string
	}
	studioDecision struct {
		Key, FlowKey, Prompt string
		StepKey, ArchitectView, AddressesFindingID *string
		Options []studioOption
	}
	studioOption struct {
		Label string
		Summary *string
		Commitment *string
		Draft, NoStructuralChange bool
		Deltas []studioDelta
	}
	studioDelta struct {
		Op, Target string
		Detail, Operation, Transport, ContainerKind, Summary *string
	}
	studioStream struct {
		Key string
		Description *string
		MaxLen int
		Unbounded bool
		Topics map[string]studioPulsePayload
		Types []*studioNamedValue
	}
	studioPool struct {
		Key string
		Description, RecoveryGrace *string
		MaxQueuedJobs int
		Jobs map[string]studioPulsePayload
		Types []*studioNamedValue
	}
	studioPulsePayload struct {
		TypeName string
		TypeKey, Description *string
	}
)

func snapshotStoryLayer() (studioStoryLayer, error) {
	layer := studioStoryLayer{}
	for _, story := range storyexpr.Root.Stories {
		storyName := strings.TrimSpace(story.Name)
		if storyName == "" {
			return layer, fmt.Errorf("Story name must not be empty")
		}
		for _, area := range story.Areas {
			layer.Areas = append(layer.Areas, studioArea{
				Key: area.Key, Title: area.Title, Story: storyName, Description: studioText(area.Description),
				ContainerKey: studioText(area.ContainerKey), OwnedState: append([]string{}, area.OwnedState...),
			})
		}
		for _, flow := range story.Flows {
			item, err := snapshotStudioFlow(storyName, flow)
			if err != nil {
				return layer, err
			}
			layer.Flows = append(layer.Flows, item)
		}
	}
	for _, stream := range pulse.Root.Streams {
		contract := studioContract{named: make(map[string]*studioNamedValue)}
		item := studioStream{
			Key: stream.Key, Description: studioText(stream.Description), MaxLen: stream.MaxLen,
			Unbounded: stream.Retention == pulse.RetentionUnbounded, Topics: map[string]studioPulsePayload{},
		}
		for _, event := range stream.Events {
			item.Topics[event.Topic] = contract.pulsePayload(event.PayloadType, event.PayloadTypeName, event.Description)
		}
		if contract.err != nil {
			return layer, fmt.Errorf("read Pulse stream %q: %w", stream.Key, contract.err)
		}
		item.Types = contract.types()
		layer.PulseStreams = append(layer.PulseStreams, item)
	}
	for _, pool := range pulse.Root.Pools {
		contract := studioContract{named: make(map[string]*studioNamedValue)}
		item := studioPool{
			Key: pool.Key, Description: studioText(pool.Description), MaxQueuedJobs: pool.MaxQueuedJobs,
			RecoveryGrace: studioText(pool.RecoveryGrace), Jobs: map[string]studioPulsePayload{},
		}
		for _, job := range pool.Jobs {
			item.Jobs[job.Key] = contract.pulsePayload(job.PayloadType, job.PayloadTypeName, job.Description)
		}
		if contract.err != nil {
			return layer, fmt.Errorf("read Pulse worker pool %q: %w", pool.Key, contract.err)
		}
		item.Types = contract.types()
		layer.PulsePools = append(layer.PulsePools, item)
	}
	return layer, nil
}

func (c *studioContract) pulsePayload(typ goaexpr.UserType, name, description string) studioPulsePayload {
	payload := studioPulsePayload{TypeName: name, Description: studioText(description)}
	if typ == nil {
		typ = goaexpr.Root.UserType(name)
	}
	if typ != nil {
		payload.TypeKey = c.typeReference(typ)
	}
	return payload
}

func snapshotStudioFlow(storyName string, flow *storyexpr.FlowExpr) (studioFlow, error) {
	item := studioFlow{
		Key: flow.Key, Title: flow.Title, Story: storyName, Description: studioText(flow.Description), Complete: flow.Complete(),
		Steps: []studioStep{}, Branches: []studioBranch{}, Examples: []studioExample{}, Decisions: []studioDecision{},
		ToolsByStep: make(map[string][]string),
	}
	for _, decision := range flow.Decisions {
		item.Decisions = append(item.Decisions, snapshotStudioDecision(flow.Key, "", decision))
	}
	for _, step := range flow.Steps {
		if err := item.addStep(step, ""); err != nil {
			return item, err
		}
	}
	for _, branch := range flow.Branches {
		keys := make([]string, 0, len(branch.Steps))
		for _, step := range branch.Steps {
			keys = append(keys, step.Key)
			if err := item.addStep(step, branch.Label); err != nil {
				return item, err
			}
		}
		item.Branches = append(item.Branches, studioBranch{Label: branch.Label, StepKeys: keys})
	}
	for _, example := range flow.Examples {
		values := make(map[string]string, len(example.StepValues))
		for _, value := range example.StepValues {
			values[value.StepKey] = value.Value
		}
		item.Examples = append(item.Examples, studioExample{
			Key: example.Key, Title: example.Title, Input: example.Input, Expect: example.Expect,
			StepValues: values, VerificationKind: string(example.Kind),
		})
	}
	return item, nil
}

func (flow *studioFlow) addStep(step *storyexpr.StepExpr, branch string) error {
	switch step.Kind {
	case storyexpr.TriggerKind, storyexpr.HappensKind, storyexpr.ReactionKind:
	default:
		return fmt.Errorf("flow %q uses retired Story step kind %q at %q. Use Trigger, Happens, or Reaction and declare the connections and outcome", flow.Key, step.Kind, step.Key)
	}
	item := studioStep{
		Key: step.Key, Kind: string(step.Kind), Summary: step.Summary, ActorKey: studioText(step.ActorKey),
		AreaKey: studioText(step.AreaKey), Chapter: studioText(step.ChapterTitle),
		Description: studioText(step.Description), Sees: studioText(step.SeesText),
		When: studioText(step.WhenKey), ByAgent: studioText(step.AgentKey), BranchLabel: studioText(branch),
		RequiresConfirmation: step.RequiresConfirmation, IsOutcome: step.ResolvesOutcome(),
		Assumptions: append([]string{}, step.Assumptions...),
		After: append([]string{}, step.AfterKeys...), Calls: []studioCall{}, Publishes: []studioEvent{},
		Dispatches: []studioJob{}, Processes: []studioJob{},
	}
	if len(step.ToolIDs) != 0 {
		flow.ToolsByStep[step.Key] = step.ToolIDs
	}
	for _, call := range step.Calls {
		item.Calls = append(item.Calls, studioCall{ServiceKey: call.ServiceKey, Operation: call.OperationKey})
	}
	for _, publication := range step.Publications {
		item.Publishes = append(item.Publishes, studioEvent{StreamKey: publication.StreamKey, Topic: publication.Topic})
	}
	for _, job := range step.Dispatches {
		item.Dispatches = append(item.Dispatches, studioJob{PoolKey: job.PoolKey, JobType: job.JobKey})
	}
	if job := step.Processes; job != nil {
		item.Processes = append(item.Processes, studioJob{PoolKey: job.PoolKey, JobType: job.JobKey})
	}
	flow.Steps = append(flow.Steps, item)
	for _, decision := range step.Decisions {
		flow.Decisions = append(flow.Decisions, snapshotStudioDecision(flow.Key, step.Key, decision))
	}
	return nil
}

func snapshotStudioDecision(flow, step string, decision *storyexpr.DecisionExpr) studioDecision {
	item := studioDecision{
		Key: decision.Key, FlowKey: flow, StepKey: studioText(step), Prompt: decision.Prompt,
		ArchitectView: studioText(decision.ArchitectView), AddressesFindingID: studioText(decision.AddressesFindingID),
		Options: make([]studioOption, 0, len(decision.Options)),
	}
	for _, option := range decision.Options {
		view := studioOption{
			Label: option.Label, Summary: studioText(option.Description), Draft: option.Draft,
			Commitment: studioText(option.Commitment),
			NoStructuralChange: option.NoChange, Deltas: make([]studioDelta, 0, len(option.Deltas)),
		}
		for _, delta := range option.Deltas {
			display := studioDelta{
				Op: string(delta.Kind), Target: delta.TargetKey, Detail: studioText(delta.SecondaryKey),
				Operation: studioText(delta.Operation), Transport: studioText(delta.Transport),
				ContainerKind: studioText(delta.ContainerKind),
			}
			if display.Op == "changes_container" {
				display.Summary, display.Operation = display.Operation, nil
			}
			view.Deltas = append(view.Deltas, display)
		}
		item.Options = append(item.Options, view)
	}
	return item
}

`
