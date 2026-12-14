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
	"golang.org/x/mod/module"
)

type (
	// c4Generation retains the declarations used by one Goa run.
	c4Generation struct {
		// root owns the selected service contract and generated transport.
		root *expr.RootExpr
		// model identifies the authored topology before Goa adds protocol services.
		model *mdl.Model
		// clients lists the caller-owned client packages from Model.
		clients studioClients
		// targets maps Model's client-facing keys to exact Goa service names.
		targets map[string]*expr.ServiceExpr
		// services lists authored service names before protocol plugins add services.
		services map[string]*expr.ServiceExpr
		// locations binds clients and service commands to the pinned layout.
		locations map[string]importguard.ServiceLocation
		// selections identifies project packages nominated in the Model.
		selections map[string]ProjectServiceSelection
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
		root: root, model: model, clients: make(studioClients),
		targets:    make(map[string]*expr.ServiceExpr),
		resources:  resources,
		services:   make(map[string]*expr.ServiceExpr),
		selections: make(map[string]ProjectServiceSelection),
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
			if strings.ContainsRune(svc.Name, '/') || module.CheckImportPath("services/"+svc.Name) != nil {
				return nil, fmt.Errorf("Goa service %q needs a name that can be used as one Go package directory", svc.Name)
			}
			if existing, exists := owners[node.service]; exists {
				return nil, fmt.Errorf("Goa service %q has multiple Model containers %q and %q", svc.Name, existing, node.key)
			}
			owners[node.service] = node.key
			g.targets[node.key] = svc
			if node.servicePackages != (ProjectServiceSelection{}) {
				g.selections[node.service] = node.servicePackages
			}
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

// inventory records each service's own package tree and explicit shared type
// placements. A generator's copy of a method type grants no import rights.
func (g *c4Generation) inventory(plan *generator.Plan) (string, error) {
	serviceData := plan.Service(g.root).Services()
	privateRoots := map[string]bool{"grpc": true, "http": true, "jsonrpc": true}
	for _, service := range serviceData.Services {
		privateRoots[service.PathName] = true
	}
	packages := c4SharedTypePackages(plan)
	inventory := make(importguard.Inventory, len(g.services))
	for name, service := range g.services {
		root := path.Join("gen", serviceData.Services[name].PathName)
		allowed, err := c4ServiceSharedPackages(service, packages)
		if err != nil {
			return "", err
		}
		allowed = slices.DeleteFunc(allowed, func(pkg string) bool {
			prefix, _, _ := strings.Cut(strings.TrimPrefix(pkg, "gen/"), "/")
			return privateRoots[prefix] || strings.HasPrefix(prefix, "mcp_")
		})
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
		inventory[name] = importguard.Service{
			ServiceLocation: g.locations[name], ServicePackage: root, Generated: append([]string{}, allowed...),
			Clients: clients, ExternalClients: external,
		}
	}
	payload, err := json.MarshalIndent(inventory, "", "  ")
	return string(payload) + "\n", err
}

// c4SharedTypePackages links explicitly placed user types to their generated packages.
func c4SharedTypePackages(plan *generator.Plan) map[expr.UserType][]string {
	generation := plan.Generation()
	packages := make(map[expr.UserType][]string)
	for original, declared := range generation.UserTypes() {
		if _, explicit := original.Attribute().Meta.Last("struct:pkg:path"); !explicit {
			continue
		}
		if relative, ok := strings.CutPrefix(declared.PackagePath(), generation.GenPkg()+"/"); ok {
			packages[original] = append(packages[original], "gen/"+relative)
		}
	}

	return packages
}

// c4ServiceSharedPackages returns the shared packages needed by the methods
// of one service, including the types reached through nested fields.
func c4ServiceSharedPackages(
	service *expr.ServiceExpr, packages map[expr.UserType][]string,
) ([]string, error) {
	allowed := make(map[string]bool)
	visit := func(a *expr.AttributeExpr) error {
		if typ, ok := a.Type.(expr.UserType); ok {
			for _, pkg := range packages[typ.Origin()] {
				allowed[pkg] = true
			}
		}
		return nil
	}
	for _, method := range service.Methods {
		for _, attribute := range c4MethodAttributes(method) {
			if c4HasType(attribute) {
				if err := codegen.Walk(attribute, visit); err != nil {
					return nil, err
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(allowed)), nil
}
