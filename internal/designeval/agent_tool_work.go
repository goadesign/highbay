// This file reads tool destinations from the target's evaluated Goa-AI plan.
package designeval

import (
	"fmt"
	"slices"

	agentir "goa.design/goa-ai/codegen/ir"
	agentexpr "goa.design/goa-ai/expr/agent"
	"goa.design/goa/v3/codegen/generator"
	"goa.design/goa/v3/expr"
)

type (
	// agentToolPlan keeps the compiler's registrations until the tool catalogs
	// are available. Agent packages are also used when inspecting workers.
	agentToolPlan struct {
		routes   map[string]map[string]*agentir.ToolsetRef
		packages map[string][]string
	}

	// declaredToolWork is the target process's wire encoding of the ToolWork
	// choice. The branches use the generated service field names that the
	// union's Go JSON decoder reads. HTTP field names are mapped later.
	declaredToolWork struct {
		Kind  string `json:"type"`
		Value any    `json:"value"`
	}

	// agentToolOwner is the exact agent identity selected by Goa-AI.
	agentToolOwner struct {
		AgentID string
		Name    string
	}

	// boundToolMethod identifies a resolved Goa method.
	boundToolMethod struct {
		ServiceKey string
		Method     string
	}

	// localMCPProvider identifies an MCP server declared in the evaluated design.
	localMCPProvider struct {
		ServiceKey string
	}

	// externalToolProvider names a server or registry in another design.
	externalToolProvider struct {
		Provider string `json:",omitempty"`
	}
)

// collectAgentToolPlan records the selected routes before generated catalogs
// are read. The catalog identifies the agent and route by those exact keys.
func collectAgentToolPlan(root *expr.RootExpr) *agentToolPlan {
	target := &agentToolPlan{
		routes:   make(map[string]map[string]*agentir.ToolsetRef),
		packages: make(map[string][]string),
	}
	generator.RegisterPluginLast("highbay_agent_tools", "gen", func() generator.Plugin {
		return generator.Plugin{Plan: func(plan *generator.Plan) error {
			if len(agentexpr.Root.Agents) == 0 {
				return nil
			}
			design, err := agentir.Build(plan.Generation(), plan.Service(root))
			if err != nil {
				return fmt.Errorf("read agent tool routes: %w", err)
			}
			for _, service := range design.Services {
				for _, agent := range service.Agents {
					target.packages[service.Name] = append(target.packages[service.Name], agent.ImportPath)
					routes := make(map[string]*agentir.ToolsetRef)
					for _, ref := range slices.Concat(agent.UsedToolsets, agent.ExportedToolsets) {
						routes[ref.QualifiedName] = ref
					}
					target.routes[agent.ID] = routes
				}
			}
			return nil
		}}
	})
	return target
}

// workFor classifies one catalog entry using only the route Goa-AI selected.
// A missing route means the catalog and its generator plan disagree.
func (plan *agentToolPlan) workFor(agentID, route, name string) (declaredToolWork, error) {
	ref := plan.routes[agentID][route]
	if ref == nil {
		return declaredToolWork{}, fmt.Errorf("agent %q has no planned route %q for tool %q", agentID, route, name)
	}
	if export := ref.SourceExport; export != nil {
		return declaredToolWork{"agent", agentToolOwner{AgentID: export.Agent.ID, Name: export.Agent.Name}}, nil
	}
	if provider := ref.Provider; provider != nil {
		switch provider.Kind {
		case agentexpr.ProviderMCP:
			if mcp := provider.MCP; mcp.Source == agentexpr.MCPSourceGoa {
				return declaredToolWork{"mcp", localMCPProvider{ServiceKey: mcp.ServiceName}}, nil
			}
			return declaredToolWork{"outside_design", externalToolProvider{Provider: provider.MCP.ServiceName}}, nil
		case agentexpr.ProviderRegistry:
			return declaredToolWork{"outside_design", externalToolProvider{Provider: provider.Registry.RegistryName}}, nil
		}
	}
	for _, tool := range ref.Definition.Expr.Tools {
		if tool.Name != name {
			continue
		}
		if method := tool.Method; method != nil {
			return declaredToolWork{"method", boundToolMethod{ServiceKey: method.Service.Name, Method: method.Name}}, nil
		}
		return declaredToolWork{"unspecified", struct{}{}}, nil
	}
	return declaredToolWork{}, fmt.Errorf("agent %q route %q does not declare catalog tool %q", agentID, route, name)
}
