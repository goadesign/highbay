// This file links C4 client packages against the target module's Goa plan.
package designeval

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"

	"github.com/goadesign/highbay/internal/importguard"
	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/codegen/generator"
	"goa.design/goa/v3/expr"
	"goa.design/model/mdl"
)

type (
	// c4Generation retains the declarations used by one Goa run.
	c4Generation struct {
		// c4PackageGraph shares authored ownership with proposal evaluation.
		*c4PackageGraph
		// model identifies the authored topology before Goa adds protocol services.
		model *mdl.Model
		// locations binds clients and service commands to the pinned layout.
		locations map[string]importguard.ServiceLocation
		// rpc contains the RPC render plans in deterministic order.
		rpc []*c4RPC
		// resources supplies event and job types for the local Pulse package.
		resources map[string]c4PulseResource
		// pulse retains the stream and worker-pool render plans.
		pulse []*c4Pulse
		// mcp retains the agent-tool render plans.
		mcp []*c4MCP
	}
)

// newC4Generation selects the authored package graph and retains the inputs
// needed to plan and render the generated clients and service programs.
func newC4Generation(
	root *expr.RootExpr, model *mdl.Model, resources map[string]c4PulseResource,
) (*c4Generation, error) {
	packages, err := resolveC4Packages(root, model, resources)
	if err != nil {
		return nil, err
	}
	return &c4Generation{c4PackageGraph: packages, model: model, resources: resources}, nil
}

// planHighbayProject uses Highbay's own layout and reserves client types.
func (g *c4Generation) planHighbayProject(plan *generator.Plan) error {
	g.locations = make(map[string]importguard.ServiceLocation, len(g.services))
	for key := range g.services {
		g.locations[key] = importguard.HighbayServiceLocation(key)
	}
	return g.planClients(plan)
}

// planClients reserves the selected client types and their package imports.
func (g *c4Generation) planClients(plan *generator.Plan) error {
	for _, id := range slices.Sorted(maps.Keys(g.clients)) {
		client := g.clients[id]
		dir := g.clientDirectory(client)
		switch client.Kind {
		case "http", "grpc":
			rpc, err := planC4RPC(plan, g.root, g.targets[client.Target], client, dir)
			if err != nil {
				return fmt.Errorf("plan client %s: %w", id, err)
			}
			g.rpc = append(g.rpc, rpc)
		case "pulse_stream", "pulse_pool":
			pulse, err := planC4Pulse(plan.Generation(), client, g.resources[client.Kind+"/"+client.Target], dir)
			if err != nil {
				return fmt.Errorf("plan client %s: %w", id, err)
			}
			g.pulse = append(g.pulse, pulse)
		case "mcp":
			binding, err := planC4MCP(plan.Generation(), g.root, g.targets[client.Target], client, dir)
			if err != nil {
				return fmt.Errorf("plan client %s: %w", id, err)
			}
			g.mcp = append(g.mcp, binding)
		case "external":
			// Existing external interfaces are read after the wire packages render.
		default:
			return fmt.Errorf("client renderer for %q is unavailable", client.Kind)
		}
	}
	return nil
}

// clientDirectory places an output beneath the caller's approved package root.
func (g *c4Generation) clientDirectory(client *studioClient) string {
	return path.Join(g.locations[client.Caller].Implementation, "clients", client.Package)
}

// renderContracts adds linked clients and their read-only package inventory.
// Applications that own their composition use these contracts without a
// generated service command.
func (g *c4Generation) renderContracts(
	plan *generator.Plan, files []*codegen.File,
) ([]*codegen.File, error) {
	inventory, err := g.inventory(plan)
	if err != nil {
		return nil, err
	}
	for _, rpc := range g.rpc {
		output, err := rpc.render(plan)
		if err != nil {
			return nil, err
		}
		files = append(files, output...)
	}
	for _, pulse := range g.pulse {
		output, err := pulse.render()
		if err != nil {
			return nil, err
		}
		files = append(files, output...)
	}
	for _, mcp := range g.mcp {
		output, err := mcp.render(plan)
		if err != nil {
			return nil, err
		}
		files = append(files, output...)
	}
	return append(files, c4Source(importguard.InventoryPath, inventory)), nil
}

// inventory writes each service's planned imports and resolved location for
// source checks. The caller has already resolved and validated the locations.
func (g *c4Generation) inventory(plan *generator.Plan) (string, error) {
	inventory := make(importguard.Inventory, len(g.services))
	err := g.planServicePackageOwnership(plan, func(key string, packages importguard.ServicePackageOwnership) {
		inventory[key] = importguard.Service{
			ServiceLocation:         g.locations[key],
			ServicePackageOwnership: packages,
		}
	})
	if err != nil {
		return "", err
	}
	payload, err := json.MarshalIndent(inventory, "", "  ")
	return string(payload) + "\n", err
}
