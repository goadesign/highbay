// This file counts finished flows for the actions shown in Studio and to the Skeptic.
package controlplane

import (
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// mcpToolExposure identifies one mounted action, including when two services
// export operations with the same name.
type mcpToolExposure struct {
	service string
	key     string
}

// studioToolUsage reads the evaluated Story once. Unfinished flows keep their
// action links but make no claim that a finished flow uses the action.
func studioToolUsage(snapshot *genhighbay.StudioSnapshot) []*genhighbay.StudioToolUsage {
	usage := []*genhighbay.StudioToolUsage{}
	agentTools := make(map[string]*genhighbay.StudioToolUsage)
	mcpTools := make(map[mcpToolExposure]*genhighbay.StudioToolUsage)
	services := make(map[string]string)
	for _, service := range snapshot.ServiceContracts {
		services[service.ServiceKey] = service.ServiceKey
		if service.ContainerKey != nil {
			services[*service.ContainerKey] = service.ServiceKey
		}
		for _, tool := range service.AgentTools {
			row := &genhighbay.StudioToolUsage{
				ServiceKey: service.ServiceKey,
				Tool:       genhighbay.NewStudioToolReferenceAgent(genhighbay.StudioToolReferenceBranchAgent(tool.ID)),
				FlowKeys:   []string{},
			}
			agentTools[tool.ID] = row
			usage = append(usage, row)
		}
		for _, method := range service.Methods {
			if method.Kind != "mcp_tool" {
				continue
			}
			row := &genhighbay.StudioToolUsage{
				ServiceKey: service.ServiceKey,
				Tool:       genhighbay.NewStudioToolReferenceMcp(genhighbay.StudioToolReferenceBranchMcp(method.ExposureKey)),
				FlowKeys:   []string{},
			}
			mcpTools[mcpToolExposure{service.ServiceKey, method.ExposureKey}] = row
			usage = append(usage, row)
		}
	}
	for _, flow := range snapshot.Flows {
		if !flow.Complete {
			continue
		}
		for _, step := range flow.Steps {
			if step.AgentID != nil {
				for _, toolID := range step.UsesTools {
					addToolFlow(agentTools[*step.AgentID+"/"+toolID], flow.Key)
				}
			}
			for _, call := range step.Calls {
				if call.McpTool != nil {
					addToolFlow(mcpTools[mcpToolExposure{services[call.ServiceKey], *call.McpTool}], flow.Key)
				}
			}
		}
	}
	return usage
}

// addToolFlow keeps one entry per finished flow, even when multiple steps use
// the same action. An invalid tool ID has a step diagnostic and no tool row.
func addToolFlow(row *genhighbay.StudioToolUsage, flow string) {
	if row != nil && !slices.Contains(row.FlowKeys, flow) {
		row.FlowKeys = append(row.FlowKeys, flow)
	}
}
