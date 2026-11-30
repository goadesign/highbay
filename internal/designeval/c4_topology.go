// This file selects the candidate commands and process bindings from the
// evaluated Model and service roots. Composition and the independent suite
// use the same selections when they render their code.
package designeval

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	agentexpr "goa.design/goa-ai/expr/agent"
	mcpexpr "goa.design/goa-ai/expr/mcp"
	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/expr"
	"goa.design/model/mdl"
)

type (
	// c4Topology keeps the compiled selections shared by application and
	// evaluator generation. It writes the selected values into Go source.
	c4Topology struct {
		services []*c4ServiceTopology // services in candidate key order
		entry    string               // candidate key presented as the live entry point
		pulse    bool                 // a stream or pool is declared in the system
		temporal bool                 // at least one candidate owns a Goa-AI agent
	}

	// c4ServiceTopology identifies one candidate and its authored transports.
	c4ServiceTopology struct {
		key     string            // exact service key used by verification artifacts
		service *expr.ServiceExpr // authored service generates the endpoint package
		http    bool              // exposes application HTTP endpoints alongside health
		grpc    bool              // needs a second listener for generated gRPC
		jsonrpc bool              // mounts authored JSON-RPC endpoints over HTTP
		mcp     bool              // mounts the Goa-AI MCP adapter on its HTTP socket
		agent   bool              // owns a Goa-AI agent and starts a Temporal worker
		clients []*studioClient   // outgoing dependencies with stable package names
	}
)

// buildC4Topology selects the service-backed containers from the agreed
// Model, including the transports and agents of each service. Display-only
// containers and tester-authored external services never become candidates.
func buildC4Topology(g *c4Generation, model *mdl.Model) (*c4Topology, error) {
	topology := &c4Topology{pulse: len(g.resources) > 0}
	byService := make(map[string]*c4ServiceTopology, len(g.targets))
	for _, service := range g.targets {
		item := &c4ServiceTopology{
			key: service.Name, service: service,
			http:    g.root.API.HTTP.Service(service.Name) != nil,
			grpc:    g.root.API.GRPC.Service(service.Name) != nil,
			jsonrpc: g.root.API.JSONRPC.Service(service.Name) != nil,
			mcp:     mcpexpr.Root.GetMCP(service) != nil,
		}
		byService[item.key] = item
	}
	for _, agent := range agentexpr.Root.Agents {
		if item := byService[agent.Service.Name]; item != nil {
			item.agent = true
			topology.temporal = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(g.clients)) {
		client := g.clients[id]
		item := byService[client.Caller]
		if item == nil {
			return nil, fmt.Errorf("client %q has no service-backed caller", id)
		}
		item.clients = append(item.clients, client)
	}
	for _, key := range slices.Sorted(maps.Keys(byService)) {
		topology.services = append(topology.services, byService[key])
	}
	if len(topology.services) == 0 {
		return topology, nil
	}
	topology.entry = topology.services[0].key
	for _, item := range topology.services {
		if item.http {
			topology.entry = item.key
			break
		}
	}
	// An HTTP service reached by a person or external system is the entry.
	// Select the first key when the model describes multiple public entries.
	byModelID := make(map[string]*c4ServiceTopology, len(g.targets))
	for _, node := range indexModel(model) {
		if item := byService[node.service]; item != nil {
			byModelID[node.id] = item
		}
	}
	var public string
	selectEntry := func(relationships []*mdl.Relationship) {
		for _, relation := range relationships {
			if entry := byModelID[relation.DestinationID]; entry != nil && entry.http &&
				(relation.Transport == "" || relation.Transport == "http") &&
				(public == "" || entry.key < public) {
				public = entry.key
			}
		}
	}
	for _, person := range model.People {
		selectEntry(person.Relationships)
	}
	for _, system := range model.Systems {
		if system.Location == mdl.LocationExternal {
			selectEntry(system.Relationships)
		}
	}
	if public != "" {
		topology.entry = public
	}
	return topology, nil
}

// topologyEnvName forms the stable environment suffix used by the generated
// launcher and service command. The launcher derives values from their ports.
func topologyEnvName(key string) string { return strings.ToUpper(codegen.SnakeCase(key)) }
