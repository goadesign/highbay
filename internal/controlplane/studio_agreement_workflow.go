// This file selects the service inputs the Agreement gate needs from a saved Story.
package controlplane

import (
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// serviceFlowInputs identifies other Story declarations hosted by a service.
// The Agreement gate uses the proposal's declarations to test coverage in
// both the proposed and baseline Flows.
type serviceFlowInputs struct {
	Areas   map[string]bool `json:"areas,omitempty"`
	Agents  map[string]bool `json:"agents,omitempty"`
	Streams map[string]bool `json:"streams,omitempty"`
	Pools   map[string]bool `json:"pools,omitempty"`
}

// flowWorkflowOf selects the proposed Story and the references required to
// check coverage. It leaves detailed service declarations with the evaluator.
func flowWorkflowOf(eval *designeval.SystemEvaluation) *evaluationWorkflow {
	workflow := workflowOf(eval)
	if workflow == nil {
		return nil
	}
	workflow.ServiceFlows = make(map[string]serviceFlowInputs, len(eval.ServiceContracts))
	for _, contract := range eval.ServiceContracts {
		if contract != nil {
			workflow.ServiceFlows[contract.ServiceKey] = serviceFlowInputsOf(contract)
		}
	}
	return workflow
}

// serviceFlowInputsOf selects the identifiers that can link a Flow step to a service.
func serviceFlowInputsOf(contract *genhighbay.StudioServiceContract) serviceFlowInputs {
	input := serviceFlowInputs{
		Areas: make(map[string]bool), Agents: make(map[string]bool),
		Streams: make(map[string]bool), Pools: make(map[string]bool),
	}
	for _, area := range contract.AreaKeys {
		input.Areas[area] = true
	}
	for _, agent := range contract.Agents {
		if agent != nil && agent.AgentID != "" {
			input.Agents[agent.AgentID] = true
			if _, short, ok := strings.Cut(agent.AgentID, "."); ok && short != "" {
				input.Agents[short] = true
			}
		}
	}
	for _, event := range contract.Publishes {
		if event != nil {
			input.Streams[event.StreamKey+"\x00"+event.Topic] = true
		}
	}
	for _, event := range contract.Subscribes {
		if event != nil {
			input.Streams[event.StreamKey+"\x00"+event.Topic] = true
		}
	}
	for _, job := range contract.Dispatches {
		if job != nil {
			input.Pools[job.PoolKey+"\x00"+job.JobType] = true
		}
	}
	for _, job := range contract.Processes {
		if job != nil {
			input.Pools[job.PoolKey+"\x00"+job.JobType] = true
		}
	}
	return input
}
