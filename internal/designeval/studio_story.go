// This file resolves Story references and builds the branch and example cues
// used when the user steps through a causal flow in Studio.
package designeval

import (
	"fmt"
	"maps"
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
func (c *studioCompiler) bindStory(flows []*genhighbay.StudioFlow) {
	byContainer := make(map[string]*genhighbay.StudioServiceContract)
	for _, service := range c.out.ServiceContracts {
		if service.ContainerKey != nil {
			byContainer[*service.ContainerKey] = service
		}
	}
	areaKeys := make(map[string]bool, len(c.out.Areas))
	usedAreas := make(map[string]bool, len(c.out.Areas))
	for _, flow := range flows {
		c.out.Flows = append(c.out.Flows, flow)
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
	for _, flow := range flows {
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
		c.stepDiagnostic("unresolved_key", flow, step.Key, message)
	}
	for _, call := range step.Calls {
		item.Calls = append(item.Calls, TraceCallRef{ServiceKey: call.ServiceKey, OperationKey: call.Operation})
		if !c.checkStepBinding(flow, step.Key, "call", call.ServiceKey, call.Operation, "") {
			continue
		}
		target := c.out.Bindings.resolveServiceContainer(call.ServiceKey)
		if target == "" {
			continue // Model validation reports the missing service container.
		}
		actorEdges, _, missing := c.out.Bindings.stepCallEdges(item, container, target, call.Operation)
		if missing {
			ref := call.ServiceKey + "." + call.Operation
			message := fmt.Sprintf("Step %q in flow %q needs a Model relationship for %q.", step.Key, flow, ref)
			if item.ActorKey != "" && !item.InitiatesFlow() {
				message = fmt.Sprintf("Step %q in flow %q says actor %q calls %q. Add a Model relationship from %q to container %q for %q.",
					step.Key, flow, item.ActorKey, ref, item.ActorKey, target, call.Operation)
			}
			c.stepDiagnostic("missing_c4_edge", flow, step.Key, message)
		}
		if service := byContainer[target]; service != nil && len(actorEdges) > 0 {
			method := c.methods[studioMethodKey{service.ServiceKey, call.Operation, "mcp"}]
			if method != nil && slices.ContainsFunc(method.Callers, func(caller *genhighbay.StudioMethodCaller) bool {
				return caller.CallerKey == item.ActorKey && caller.ServiceKey == nil &&
					slices.Contains(actorEdges, caller.RelationshipKey)
			}) {
				call.McpTool = new(method.ExposureKey)
			}
		}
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

// checkStepBinding reports unresolved operations. When an edge key is given,
// it also requires that relationship for the step to be bound.
func (c *studioCompiler) checkStepBinding(flow, step, kind, owner, operation, edge string) bool {
	ref := owner + "." + operation
	if !c.out.Bindings.Operations[contractOperationKey(kind, owner, operation)] {
		c.stepDiagnostic("unresolved_key", flow, step, fmt.Sprintf("Step %q in flow %q refers to undeclared %s %q.", step, flow, kind, ref))
		return false
	}
	if edge != "" && len(c.out.Bindings.EdgeKeys[edge]) == 0 {
		c.stepDiagnostic("missing_c4_edge", flow, step, fmt.Sprintf("Step %q in flow %q needs a Model relationship for %q.", step, flow, ref))
		return false
	}
	return true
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
			id := naming.Identifier(service.ServiceKey, authoredName)
			step.AgentID = &id
			c.checkStepTools(flow, step, step.UsesTools, service, id)
			return
		}
	}
	c.stepDiagnostic("unresolved_key", flow, step.Key,
		fmt.Sprintf("Step %q in flow %q refers to agent %q. Declare the agent in the service that owns the Area.", step.Key, flow, name))
}

// checkStepTools checks the exact catalog IDs that the selected agent can
// call. Approval describes a pause at the one tool declared for the step.
func (c *studioCompiler) checkStepTools(
	flow string, step *genhighbay.StudioFlowStep, tools []string,
	service *genhighbay.StudioServiceContract, catalogID string,
) {
	if len(tools) == 0 && !step.RequiresConfirmation {
		return
	}
	selected := make(map[string]*genhighbay.ToolContract)
	var approvalTools []string
	for _, tool := range service.AgentTools {
		if id, owns := strings.CutPrefix(tool.ID, catalogID+"/"); owns {
			selected[id] = tool
			if tool.RequiresConfirmation {
				approvalTools = append(approvalTools, fmt.Sprintf("UsesTool(%q)", id))
			}
		}
	}
	subject := fmt.Sprintf("Step %q in flow %q", step.Key, flow)
	name := *step.ByAgent
	slices.Sort(approvalTools)
	var declaredApprovalTools []string
	for _, id := range tools {
		tool := selected[id]
		if tool != nil && tool.RequiresConfirmation {
			declaredApprovalTools = append(declaredApprovalTools, fmt.Sprintf("UsesTool(%q)", id))
		}
		var message string
		switch {
		case tool == nil:
			message = c.unknownStepTool(subject, name, id, service.ServiceKey, selected)
		case tool.RequiresConfirmation && !step.RequiresConfirmation:
			message = fmt.Sprintf("%s uses tool %q, which asks for approval. Add RequiresConfirmation() to this step.", subject, id)
			if len(tools) > 1 {
				message = fmt.Sprintf("%s uses tool %q, which asks for approval, alongside other tools. Move %q to its own step with RequiresConfirmation().", subject, id, id)
			}
		case !tool.RequiresConfirmation && step.RequiresConfirmation && len(tools) == 1:
			message = fmt.Sprintf("%s requires approval, but tool %q does not ask for it", subject, id)
			if len(approvalTools) == 0 {
				message += fmt.Sprintf(" and agent %q has no tool with Confirmation(). Add Confirmation() to %q or remove RequiresConfirmation().", name, id)
			} else {
				message += fmt.Sprintf(". Use a tool of agent %q that asks for approval (%s), add Confirmation() to %q, or remove RequiresConfirmation().",
					name, strings.Join(approvalTools, ", "), id)
			}
		}
		if message != "" {
			c.stepDiagnostic("unresolved_key", flow, step.Key, message)
		}
	}
	if step.RequiresConfirmation && len(tools) != 1 {
		message := approvalStepToolCount(subject, name, len(tools), approvalTools, declaredApprovalTools)
		c.stepDiagnostic("unresolved_key", flow, step.Key, message)
	}
}

// approvalStepToolCount explains how to name one approval tool when the step
// names none or several, using the tools the chosen agent actually can call.
func approvalStepToolCount(subject, name string, count int, available, declared []string) string {
	if count > 1 {
		message := fmt.Sprintf("%s requires approval, so it can name only one tool with UsesTool(...) (it names %d).", subject, count)
		switch len(declared) {
		case 0:
			message += " None of the tools on this step asks for approval."
			if len(available) > 0 {
				message += fmt.Sprintf(" Choose one approval tool (%s) or add Confirmation() to the tool that should ask.", strings.Join(available, ", "))
			} else {
				message += " Add Confirmation() to the tool that should ask."
			}
			return message + " Keep only that tool on this step, or remove RequiresConfirmation() if this step needs no approval."
		case 1:
			return message + fmt.Sprintf(" Keep only %s on this step and move the other calls to separate steps.", declared[0])
		default:
			return message + fmt.Sprintf(" Put each of %s on its own step with RequiresConfirmation().", strings.Join(declared, ", "))
		}
	}
	message := subject + " requires approval, so it must name one tool with UsesTool(...)"
	switch len(available) {
	case 0:
		return message + fmt.Sprintf(", but agent %q has no tool with Confirmation(). Add Confirmation() to the tool and name it with UsesTool(...).", name)
	case 1:
		return message + fmt.Sprintf(". Agent %q has one tool that asks for approval. Declare it with %s.", name, available[0])
	default:
		return message + fmt.Sprintf(". Declare one of the tools of agent %q that ask for approval using %s.", name, strings.Join(available, ", "))
	}
}

// unknownStepTool explains whether a different agent can call the ID or the
// design supplies no such tool to any agent.
func (c *studioCompiler) unknownStepTool(
	subject, name, id, currentService string, selected map[string]*genhighbay.ToolContract,
) string {
	base := fmt.Sprintf("%s uses tool %q, which", subject, id)
	choices, otherService := c.agentsWithTool(id, currentService)
	if len(choices) == 0 {
		base += " no agent in this design can call."
		if len(selected) == 0 {
			return base + fmt.Sprintf(" Agent %q has no tools. Remove UsesTool(...) from this step or give the agent a tool to use.", name)
		}
		choices := make([]string, 0, len(selected))
		for _, key := range slices.Sorted(maps.Keys(selected)) {
			choices = append(choices, fmt.Sprintf("UsesTool(%q)", key))
		}
		return base + fmt.Sprintf(" Use one of the tools agent %q can call (%s).", name, strings.Join(choices, ", "))
	}
	base += fmt.Sprintf(" agent %q cannot call. Use %s, or choose a tool %q can call.",
		name, strings.Join(choices, " or "), name)
	if otherService {
		base += " If you choose an agent in another service, also use InArea(...) to assign the step to an Area owned by that service."
	}
	return base
}

// agentsWithTool names valid ByAgent expressions for the exact tool ID and
// states which service owns each agent.
func (c *studioCompiler) agentsWithTool(id, currentService string) ([]string, bool) {
	var agents []string
	var otherService bool
	for _, service := range c.out.ServiceContracts {
		for _, agent := range service.Agents {
			name := strings.TrimPrefix(agent.AgentID, "agent:"+service.ServiceKey+".")
			qualifiedID := naming.Identifier(service.ServiceKey, name) + "/" + id
			if slices.ContainsFunc(service.AgentTools, func(tool *genhighbay.ToolContract) bool {
				return tool.ID == qualifiedID
			}) {
				agents = append(agents, fmt.Sprintf("ByAgent(%q) in service %q", name, service.ServiceKey))
				otherService = otherService || service.ServiceKey != currentService
			}
		}
	}
	slices.Sort(agents)
	return agents, otherService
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
func (c *studioCompiler) flowDiagnostic(code, flowKey, message string) *genhighbay.StudioDesignDiagnostic {
	issue := c.diagnostic(code, flowKey, message)
	issue.FlowKey = &flowKey
	return issue
}

// stepDiagnostic also identifies the specific step so the caller can show the
// issue beside that step without matching the wording of the message.
func (c *studioCompiler) stepDiagnostic(code, flowKey, stepKey, message string) {
	c.flowDiagnostic(code, flowKey, message).StepKey = &stepKey
}
