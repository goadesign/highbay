// This file links C4 client packages against the target module's Goa plan.
package designeval

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/importguard"
	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/codegen/generator"
	"goa.design/goa/v3/expr"
	"goa.design/model/mdl"
)

type (
	// c4Generation retains the declarations used by one Goa run.
	c4Generation struct {
		// root owns the selected service contract and generated transport.
		root *expr.RootExpr
		// module is the target Go import prefix selected by Goa.
		module string
		// clients lists the caller-owned client packages from Model.
		clients studioClients
		// targets maps Model's client-facing keys to exact Goa service names.
		targets map[string]*expr.ServiceExpr
		// services lists authored service names before protocol plugins add services.
		services map[string]*expr.ServiceExpr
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

// newC4Generation resolves the Model endpoints from the evaluated design.
// The compiler and generator share relationship shapes, package coalescing,
// and resource selection. Goa owns concrete callable types and functions.
func newC4Generation(
	root *expr.RootExpr, model *mdl.Model, resources map[string]c4PulseResource,
) (*c4Generation, error) {
	g := &c4Generation{
		root: root, clients: make(studioClients),
		targets:   make(map[string]*expr.ServiceExpr),
		resources: resources,
		services:  make(map[string]*expr.ServiceExpr),
	}
	for _, service := range root.Services {
		g.services[service.Name] = service
	}
	nodes := indexModel(model)
	byID := make(map[string]studioNode, len(nodes))
	owners := make(map[string]string)
	for _, node := range nodes {
		byID[node.id] = node
		if svc := g.services[node.service]; svc != nil {
			if existing, exists := owners[node.service]; exists {
				return nil, fmt.Errorf("Goa service %q has multiple Model containers %q and %q", svc.Name, existing, node.key)
			}
			owners[node.service] = node.key
			g.targets[node.key] = svc
		}
	}
	for _, from := range nodes {
		if g.services[from.service] == nil {
			continue
		}
		for _, edge := range from.relationships {
			to, ok := byID[edge.DestinationID]
			if !ok {
				continue
			}
			if err := g.bindEdge(from, to, edge); err != nil {
				return nil, fmt.Errorf("client relationship %q: %w", modelKey(edge.Key, edge.ID), err)
			}
		}
	}
	return g, nil
}

// bindEdge resolves service calls, external clients and typed resource uses.
func (g *c4Generation) bindEdge(
	from, to studioNode, edge *mdl.Relationship,
) error {
	uses := pulseUses(edge)
	kind, defaultPackage, err := rpcClientContract(edge, to, len(uses) > 0)
	if err != nil {
		return err
	}
	override := edge.Properties["clientPackage"]
	if kind != "" {
		if kind != "external" && g.targets[to.key] == nil {
			return fmt.Errorf("the destination %q has no Goa service", to.key)
		}
		if _, err := g.clients.add(from.service, to.key, kind, edge.Transport, override, defaultPackage, "call", edge.Calls); err != nil {
			return err
		}
	}
	for _, use := range uses {
		declared, exists := g.resources[use.kind+"/"+use.key]
		if !exists {
			return fmt.Errorf("undeclared Pulse resource %q", use.key)
		}
		ops, missing := resolvePulseOperations(use.operations, declared.operations)
		if len(missing) > 0 {
			return fmt.Errorf("Pulse resource %q does not declare %q", use.key, missing)
		}
		if len(ops) > 0 {
			if _, err := g.clients.add(from.service, use.key, use.kind, use.kind, override, use.key, use.action, ops); err != nil {
				return err
			}
		}
	}
	return nil
}

// plan reserves copies of the selected client types and exact package imports.
func (g *c4Generation) plan(plan *generator.Plan) error {
	g.module = path.Dir(plan.Generation().GenPkg())
	for _, id := range slices.Sorted(maps.Keys(g.clients)) {
		client := g.clients[id]
		switch client.Kind {
		case "http", "grpc":
			rpc, err := planC4RPC(plan, g.root, g.targets[client.Target], client)
			if err != nil {
				return fmt.Errorf("plan client %s: %w", id, err)
			}
			g.rpc = append(g.rpc, rpc)
		case "pulse_stream", "pulse_pool":
			pulse, err := planC4Pulse(plan.Generation(), client, g.resources[client.Kind+"/"+client.Target])
			if err != nil {
				return fmt.Errorf("plan client %s: %w", id, err)
			}
			g.pulse = append(g.pulse, pulse)
		case "mcp":
			binding, err := planC4MCP(plan.Generation(), g.root, g.targets[client.Target], client)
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

// render adds linked client files and their read-only package inventory.
func (g *c4Generation) render(plan *generator.Plan, files []*codegen.File) ([]*codegen.File, error) {
	inventory, err := g.inventory(plan, files)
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
	files = append(files, c4Source(importguard.InventoryPath, inventory))
	return files, nil
}

// inventory selects ordinary service, owned tool and agent, and referenced
// shared type packages using the same generation that emitted the files.
func (g *c4Generation) inventory(plan *generator.Plan, files []*codegen.File) (string, error) {
	generation := plan.Generation()
	module := path.Dir(generation.GenPkg()) + "/"
	serviceData := plan.Service(g.root).Services()
	packages := make(map[expr.UserType][]string)
	for original, declared := range generation.UserTypes() {
		if strings.HasPrefix(declared.PackagePath(), generation.GenPkg()+"/") {
			packages[original] = append(packages[original], strings.TrimPrefix(declared.PackagePath(), module))
		}
	}

	inventory := make(importguard.Inventory, len(g.services))
	for name, service := range g.services {
		root := path.Join("gen", serviceData.Services[name].PathName)
		allowed := map[string]bool{root: true}
		for _, file := range files {
			if file == nil {
				continue
			}
			dir := path.Dir(file.Path)
			for _, section := range []string{"agents", "agent", "toolsets", "views"} {
				owner := path.Join(root, section)
				if strings.HasSuffix(file.Path, ".go") && (dir == owner || strings.HasPrefix(dir, owner+"/")) {
					allowed[dir] = true
				}
			}
		}
		visit := func(a *expr.AttributeExpr) error {
			if typ, ok := a.Type.(expr.UserType); ok {
				for _, pkg := range packages[typ.Origin()] {
					if pkg == root || !g.isServicePackage(pkg, serviceData.Services[name].PathName) {
						allowed[pkg] = true
					}
				}
			}
			return nil
		}
		for _, method := range service.Methods {
			for _, attribute := range c4MethodAttributes(method) {
				if c4HasType(attribute) {
					if err := codegen.Walk(attribute, visit); err != nil {
						return "", err
					}
				}
			}
		}
		clients := []string{}
		var external []string
		for _, client := range g.clients {
			if client.Caller == name {
				clients = append(clients, client.Package)
				if client.Kind == "external" {
					external = append(external, client.Package)
				}
			}
		}
		slices.Sort(clients)
		slices.Sort(external)
		inventory[name] = importguard.Service{Generated: slices.Sorted(maps.Keys(allowed)), Clients: clients, ExternalClients: external}
	}
	payload, err := json.MarshalIndent(inventory, "", "  ")
	return string(payload) + "\n", err
}

// isServicePackage identifies ordinary service roots that cannot be shared.
func (g *c4Generation) isServicePackage(pkg, except string) bool {
	for name := range g.services {
		key := codegen.SnakeCase(name)
		if key != except && pkg == path.Join("gen", key) {
			return true
		}
	}
	return false
}
