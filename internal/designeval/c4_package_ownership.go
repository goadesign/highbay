// This file determines service package ownership from an evaluated Goa plan.
package designeval

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/codegen/generator"
	"goa.design/goa/v3/expr"
	"goa.design/model/mdl"
	"golang.org/x/mod/module"

	"github.com/goadesign/highbay/internal/importguard"
)

// c4PackageGraph links one evaluated Goa design to its authored C4 clients.
type c4PackageGraph struct {
	// root owns the authored service contract and mounted transports.
	root *expr.RootExpr
	// clients lists the caller-owned client packages from Model.
	clients studioClients
	// targets maps Model client-facing keys to the exact Goa service declarations.
	targets map[string]*expr.ServiceExpr
	// services lists the Goa services before protocol plugins add services.
	services map[string]*expr.ServiceExpr
	// selections identifies project packages nominated in the Model.
	selections map[string]ProjectServiceSelection
}

// c4PulseResource holds one declared channel and its domain payloads.
type c4PulseResource struct {
	// operations names the event topics or accepted jobs.
	operations map[string]*expr.AttributeExpr
	// unbounded and maxLen select stream retention.
	unbounded bool
	maxLen    int
	// maxQueued and recoveryGrace are the worker pool admission and recovery settings.
	maxQueued     int
	recoveryGrace time.Duration
}

// resolveC4Packages links the authored Model endpoints and client packages
// for both the generated inventory and the proposal ownership review.
func resolveC4Packages(
	root *expr.RootExpr, model *mdl.Model, resources map[string]c4PulseResource,
) (*c4PackageGraph, error) {
	g := &c4PackageGraph{
		root: root, clients: make(studioClients),
		targets:    make(map[string]*expr.ServiceExpr),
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
			if err := g.bindEdge(from, to, edge, resources); err != nil {
				return nil, fmt.Errorf("client relationship %q: %w", modelKey(edge.Key, edge.ID), err)
			}
		}
	}
	return g, nil
}

// bindEdge resolves service calls, external clients and typed resource uses.
func (g *c4PackageGraph) bindEdge(
	from, to studioNode, edge *mdl.Relationship, resources map[string]c4PulseResource,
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
		declared, exists := resources[use.kind+"/"+use.key]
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

// planServicePackageOwnership sends each service's generated root, clients,
// and explicit shared type placements from the Goa plan to record. A generator's
// copy of a method type grants no import rights. Locations do not affect these facts.
func (g *c4PackageGraph) planServicePackageOwnership(
	plan *generator.Plan, record func(key string, packages importguard.ServicePackageOwnership),
) error {
	serviceData := plan.Service(g.root).Services()
	privateRoots := map[string]bool{"grpc": true, "http": true, "jsonrpc": true}
	for _, service := range serviceData.Services {
		privateRoots[service.PathName] = true
	}
	packages := c4SharedTypePackages(plan)
	for name, service := range g.services {
		root := path.Join("gen", serviceData.Services[name].PathName)
		allowed, err := c4ServiceSharedPackages(service, packages)
		if err != nil {
			return err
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
		record(name, importguard.ServicePackageOwnership{
			ServicePackage:  root,
			Generated:       append([]string{}, allowed...),
			Clients:         clients,
			ExternalClients: external,
		})
	}
	return nil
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

// c4MethodAttributes is the exact set of method values exposed to clients.
func c4MethodAttributes(method *expr.MethodExpr) []*expr.AttributeExpr {
	attributes := []*expr.AttributeExpr{method.Payload, method.Result, method.StreamingPayload, method.StreamingResult}
	for _, declared := range method.Errors {
		attributes = append(attributes, declared.AttributeExpr)
	}
	return attributes
}

// c4HasType identifies method sections that have a runtime Go argument or result.
func c4HasType(att *expr.AttributeExpr) bool {
	return att != nil && att.Type != nil && att.Type != expr.Empty
}
