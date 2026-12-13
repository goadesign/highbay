// This file resolves Story references and builds the branch and example cues
// used when the user steps through a causal flow in Studio.
package designeval

import (
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"goa.design/goa-ai/codegen/naming"
)

// studioValue turns an absent binding into an empty lookup key.
func studioValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// bindStory associates Areas and steps with the evaluated contracts. Each Cue
// names the affected view keys rather than a generated route or filename.
func (c *studioCompiler) bindStory() {
	byContainer := make(map[string]*genhighbay.StudioServiceContract)
	for _, service := range c.out.ServiceContracts {
		if service.ContainerKey != nil {
			byContainer[*service.ContainerKey] = service
		}
	}
	areaKeys := make(map[string]bool, len(c.out.Areas))
	usedAreas := make(map[string]bool, len(c.out.Areas))
	for _, flow := range c.out.Flows {
		for _, step := range flow.Steps {
			if step.AreaKey != nil {
				usedAreas[*step.AreaKey] = true
			}
		}
	}
	for _, area := range c.out.Areas {
		if areaKeys[area.Key] {
			c.diagnostic("unresolved_key", area.Key, fmt.Sprintf("Area key %q is used by more than one Story. Give each Area its own key.", area.Key))
			delete(c.out.Bindings.AreaContainers, area.Key)
			continue
		}
		areaKeys[area.Key] = true
		key := studioValue(area.ContainerKey)
		if !c.out.Bindings.Containers[key] {
			if key != "" && !usedAreas[area.Key] {
				c.diagnostic("unresolved_key", area.Key,
					fmt.Sprintf("Area %q names Model Container %q, which has not been declared.", area.Key, key))
			}
			continue
		}
		c.out.Bindings.AreaContainers[area.Key] = key
		if service := byContainer[key]; service != nil {
			service.AreaKeys = append(service.AreaKeys, area.Key)
			for _, name := range area.OwnedState {
				if !slices.Contains(service.OwnedState, name) {
					service.OwnedState = append(service.OwnedState, name)
				}
			}
		}
	}
	flowKeys := make(map[string]*genhighbay.StudioFlow, len(c.out.Flows))
	decisionKeys := make(map[string]bool)
	for _, flow := range c.out.Flows {
		if _, exists := flowKeys[flow.Key]; exists {
			c.diagnostic("unresolved_key", flow.Key, fmt.Sprintf("Flow key %q is used by more than one Story. Give each Flow its own key.", flow.Key))
			flowKeys[flow.Key] = nil
			continue
		}
		flowKeys[flow.Key] = flow
		for _, decision := range flow.Decisions {
			if decisionKeys[decision.Key] {
				c.diagnostic("unresolved_key", decision.Key, fmt.Sprintf("Decision key %q is used by more than one Flow. Give each Decision its own key.", decision.Key))
				continue
			}
			decisionKeys[decision.Key] = true
			c.out.Decisions = append(c.out.Decisions, decision)
		}
		c.compileFlow(flow, byContainer)
	}
	for i := range c.out.Stories {
		for j := range c.out.Stories[i].Flows {
			flow := &c.out.Stories[i].Flows[j]
			if detail := flowKeys[flow.Key]; detail != nil {
				for _, example := range detail.Examples {
					flow.ExampleIDs = append(flow.ExampleIDs, example.Key)
				}
				for _, decision := range detail.Decisions {
					flow.DecisionKeys = append(flow.DecisionKeys, decision.Key)
				}
			}
		}
	}
}

// compileFlow validates the step references and passes the causal structure
// to the same trace compiler used for Option transitions and Studio cues.
func (c *studioCompiler) compileFlow(
	flow *genhighbay.StudioFlow, byContainer map[string]*genhighbay.StudioServiceContract,
) {
	trace := TraceFlowSpec{Key: flow.Key}
	byStep := make(map[string]TraceStepSpec, len(flow.Steps))
	for _, step := range flow.Steps {
		item := c.compileStep(flow.Key, step, byContainer)
		byStep[step.Key] = item
		if step.BranchLabel == nil {
			trace.Steps = append(trace.Steps, item)
		}
	}
	for _, branch := range flow.Branches {
		item := TraceBranchSpec{Label: branch.Label, Steps: make([]TraceStepSpec, 0, len(branch.StepKeys))}
		for _, key := range branch.StepKeys {
			item.Steps = append(item.Steps, byStep[key])
		}
		trace.Branches = append(trace.Branches, item)
	}
	c.addTrace(trace, nil)
	for _, example := range flow.Examples {
		c.addTrace(trace, &TraceExampleSpec{
			Key: example.Key, Input: example.Input, Expect: example.Expect, StepValues: example.StepValues,
		})
	}
}

// compileStep resolves a local or remote call, stream publication, and queued
// job in their own namespaces, with guidance for any missing edge.
func (c *studioCompiler) compileStep(
	flow string, step *genhighbay.StudioFlowStep,
	byContainer map[string]*genhighbay.StudioServiceContract,
) TraceStepSpec {
	areaKey := studioValue(step.AreaKey)
	item := TraceStepSpec{
		Key: step.Key, Kind: step.Kind, IsOutcome: step.IsOutcome, AreaKey: areaKey,
		ActorKey: studioValue(step.ActorKey), AfterKeys: step.After,
	}
	container := c.out.Bindings.AreaContainers[areaKey]
	if container == "" {
		message := fmt.Sprintf("Assign step %q in flow %q to an Area with a declared Model Container.", step.Key, flow)
		if areaKey != "" {
			message = fmt.Sprintf("Step %q in flow %q needs a declared Model Container for Area %q.", step.Key, flow, areaKey)
		}
		c.flowDiagnostic("unresolved_key", flow, message)
	}
	for _, call := range step.Calls {
		item.Calls = append(item.Calls, TraceCallRef{ServiceKey: call.ServiceKey, OperationKey: call.Operation})
		target := c.out.Bindings.resolveServiceContainer(call.ServiceKey)
		binding := ""
		if container != "" && target != "" && target != container {
			binding = CallEdgeLookupKey(container, target, call.Operation)
			if item.InitiatesFlow() && item.ActorKey != "" {
				actorBinding := CallEdgeLookupKey(item.ActorKey, target, call.Operation)
				if len(c.out.Bindings.EdgeKeys[actorBinding]) > 0 {
					binding = actorBinding
				}
			}
		}
		c.checkStepBinding(flow, step.Key, "call", call.ServiceKey, call.Operation, binding)
	}
	for _, event := range step.Publishes {
		item.Publications = append(item.Publications, TraceStreamRef{StreamKey: event.StreamKey, Topic: event.Topic})
		binding := ""
		if container != "" {
			binding = StreamEdgeLookupKey(container, event.StreamKey, event.Topic)
		}
		c.checkStepBinding(flow, step.Key, "event", event.StreamKey, event.Topic, binding)
	}
	for _, job := range step.Dispatches {
		item.Dispatches = append(item.Dispatches, TracePoolRef{PoolKey: job.PoolKey, JobKey: job.JobType})
		binding := ""
		if container != "" {
			binding = PoolEdgeLookupKey(pulseDispatchAction, container, job.PoolKey, job.JobType)
		}
		c.checkStepBinding(flow, step.Key, "job", job.PoolKey, job.JobType, binding)
	}
	for _, job := range step.Processes {
		item.Processes = &TracePoolRef{PoolKey: job.PoolKey, JobKey: job.JobType}
		binding := ""
		if container != "" {
			binding = PoolEdgeLookupKey(pulseProcessAction, container, job.PoolKey, job.JobType)
		}
		c.checkStepBinding(flow, step.Key, "job", job.PoolKey, job.JobType, binding)
	}
	if step.RequiresConfirmation {
		c.out.Structural.Confirmations[ConfirmationSnapKey(flow, step.Key)] = true
	}
	if step.ByAgent != nil {
		c.checkStepAgent(flow, step, byContainer[container])
	}
	return item
}

// checkStepBinding distinguishes a missing contract from an existing contract
// with no authored relationship for the step's caller.
func (c *studioCompiler) checkStepBinding(flow, step, kind, owner, operation, edge string) {
	ref := owner + "." + operation
	if !c.out.Bindings.Operations[contractOperationKey(kind, owner, operation)] {
		c.flowDiagnostic("unresolved_key", flow, fmt.Sprintf("Step %q in flow %q refers to undeclared %s %q.", step, flow, kind, ref))
	} else if edge != "" && len(c.out.Bindings.EdgeKeys[edge]) == 0 {
		c.flowDiagnostic("missing_c4_edge", flow, fmt.Sprintf("Step %q in flow %q needs a Model relationship for %q.", step, flow, ref))
	}
}

// checkStepAgent binds the named agent inside the Area's service. Agent
// Confirmation in Story is checked against the selected tool declarations.
func (c *studioCompiler) checkStepAgent(
	flow string, step *genhighbay.StudioFlowStep, service *genhighbay.StudioServiceContract,
) {
	name := *step.ByAgent
	if service != nil {
		for _, agent := range service.Agents {
			authoredName := strings.TrimPrefix(agent.AgentID, "agent:"+service.ServiceKey+".")
			if name != authoredName && name != service.ServiceKey+"."+authoredName {
				continue
			}
			catalogID := naming.Identifier(service.ServiceKey, authoredName)
			if step.RequiresConfirmation && !slices.ContainsFunc(service.AgentTools, func(tool *genhighbay.ToolContract) bool {
				return tool.RequiresConfirmation && strings.HasPrefix(tool.ID, catalogID+"/")
			}) {
				c.flowDiagnostic("unresolved_key", flow,
					fmt.Sprintf("Step %q in flow %q requires confirmation, but agent %q selects no tool with Confirmation().", step.Key, flow, name))
			}
			return
		}
	}
	c.flowDiagnostic("unresolved_key", flow,
		fmt.Sprintf("Step %q in flow %q refers to agent %q. Declare the agent in the service that owns the Area.", step.Key, flow, name))
}

// addTrace publishes decoded cues for a plain flow or one concrete example.
func (c *studioCompiler) addTrace(flow TraceFlowSpec, example *TraceExampleSpec) {
	ticks, err := CompileTraceTicks(flow, c.out.Bindings, example)
	if err != nil {
		c.flowDiagnostic("unresolved_key", flow.Key, err.Error())
		return
	}
	var exampleKey *string
	if example != nil {
		exampleKey = &example.Key
	}
	for _, tick := range ticks {
		item := &genhighbay.TraceTick{
			FlowKey: flow.Key, BranchLabel: optionalStudioText(tick.BranchID), ExampleKey: exampleKey,
			TickIndex: tick.TickIndex, Steps: make([]*genhighbay.TraceStepCue, 0, len(tick.Steps)),
		}
		for _, step := range tick.Steps {
			item.Steps = append(item.Steps, &genhighbay.TraceStepCue{
				StepKey: step.StepKey, AreaKey: optionalStudioText(step.AreaKey),
				ContainerKey: optionalStudioText(step.ContainerKey), C4EdgeKeys: append([]string{}, step.C4EdgeKeys...),
				ContractRef: optionalStudioText(step.ContractRef), ValueSummary: optionalStudioText(step.ValueSummary),
				Unbound: step.Unbound,
			})
		}
		c.out.TraceTicks = append(c.out.TraceTicks, item)
	}
}

// flowDiagnostic identifies the enclosing Flow explicitly so an unfinished
// draft cannot hide a service or Model error with a coincidentally equal key.
func (c *studioCompiler) flowDiagnostic(code, flowKey, message string) {
	c.diagnostic(code, flowKey, message).FlowKey = &flowKey
}
