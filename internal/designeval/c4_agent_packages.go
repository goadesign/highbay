// This file derives the exact generated packages a project worker can import
// to run a declared agent. Both target programs use the same generator plan.
package designeval

import (
	"fmt"

	agentir "goa.design/goa-ai/codegen/ir"
	agentexpr "goa.design/goa-ai/expr/agent"
	"goa.design/goa/v3/codegen/generator"
	"goa.design/goa/v3/expr"
)

// workerAgentPackages returns the generated agent roots of authored Goa
// services with no methods. Services synthesized by other plugins and
// services with their own Goa methods retain the ordinary contract rule.
func workerAgentPackages(
	plan *generator.Plan, root *expr.RootExpr, authored []*expr.ServiceExpr,
) (map[string][]string, error) {
	workers := make(map[string]struct{})
	for _, service := range authored {
		if len(service.Methods) == 0 {
			workers[service.Name] = struct{}{}
		}
	}
	var declared bool
	for _, agent := range agentexpr.Root.Agents {
		if _, found := workers[agent.Service.Name]; found {
			declared = true
			break
		}
	}
	if !declared {
		return nil, nil
	}
	design, err := agentir.Build(plan.Generation(), plan.Service(root))
	if err != nil {
		return nil, fmt.Errorf("read generated agent packages: %w", err)
	}
	packages := make(map[string][]string)
	for _, service := range design.Services {
		if _, found := workers[service.Name]; found {
			for _, agent := range service.Agents {
				packages[service.Name] = append(packages[service.Name], agent.ImportPath)
			}
		}
	}
	return packages, nil
}
