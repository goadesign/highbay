// This file resolves Model keys, service owners, and callable C4 edges.
// Model owns the display document. Highbay owns which edges run code.
package designeval

import (
	"encoding/json"
	"fmt"
	"go/token"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"goa.design/goa/v3/codegen"
	"goa.design/model/mdl"
)

// studioNode is the Model identity and display information needed for a
// binding. Container and external-system nodes can be targets of clients.
type studioNode struct {
	// id is Model's endpoint identity and key is its stable viewer identity.
	id, key string
	// name is the displayed title of the Model element.
	name string
	// service names the Goa owner when this is a service-backed container.
	service string
	// kind describes a structural container. Visual actors and system groups have no kind.
	kind string
	// relationships lists the edges Model declares on this source element.
	relationships []*mdl.Relationship
}

// modelKey uses Model's stable authored key with its own ID as the fallback.
func modelKey(key, id string) string {
	if key != "" {
		return key
	}
	return id
}

// bindModel resolves exact Goa service names to Model containers before
// inspecting relationships, so ambiguous or absent owners are diagnosable.
func (c *studioCompiler) bindModel(raw json.RawMessage) error {
	var nodes []studioNode
	if len(raw) > 0 {
		var design mdl.Design
		if err := json.Unmarshal(raw, &design); err != nil {
			return fmt.Errorf("decode evaluated Model design: %w", err)
		}
		nodes = c.indexModel(design.Model)
	}
	owners := make(map[string][]studioNode)
	byID := make(map[string]studioNode, len(nodes))
	for _, node := range nodes {
		// Relationships use Model's resolved ID, which remains distinct from
		// the exposed view key for a renamed element.
		byID[node.id] = node
		if node.service != "" {
			owners[node.service] = append(owners[node.service], node)
		}
	}
	for _, item := range c.out.ServiceContracts {
		matches := owners[item.ServiceKey]
		if len(matches) != 1 {
			msg := fmt.Sprintf("Bind Goa service %q to one Model Container by passing the service to Container().", item.ServiceKey)
			if len(matches) > 1 {
				msg = fmt.Sprintf("Goa service %q is referenced by %d Model containers. Select one owning container.", item.ServiceKey, len(matches))
			}
			c.diagnostic("unresolved_key", item.ServiceKey, msg)
			continue
		}
		node := matches[0]
		c.out.Bindings.ServiceContainers[item.ServiceKey] = node.key
		item.ContainerKey, item.Title = &node.key, node.name
		for _, method := range item.Methods {
			if method.Kind != "mcp_resource" {
				c.out.Bindings.Operations[contractOperationKey("call", node.key, method.Name)] = true
			}
		}
	}
	for _, node := range nodes {
		for _, edge := range node.relationships {
			target, found := byID[edge.DestinationID]
			if found {
				c.bindRelation(node, target, edge)
			}
		}
	}
	return nil
}

// indexModel keeps each Model ID for relationship resolution and records its
// public key for the twin. Display-only elements still resolve as endpoints.
func (c *studioCompiler) indexModel(model *mdl.Model) []studioNode {
	var nodes []studioNode
	for _, actor := range model.People {
		nodes = append(nodes, studioNode{
			id: actor.ID, key: modelKey(actor.Key, actor.ID), name: actor.Name, relationships: actor.Relationships,
		})
	}
	for _, system := range model.Systems {
		key := modelKey(system.Key, system.ID)
		kind := ""
		if system.Location == mdl.LocationExternal {
			kind = "external"
			c.recordContainer(key, kind, system.Name, system.Description, "")
		}
		nodes = append(nodes, studioNode{
			id: system.ID, key: key, name: system.Name, kind: kind, relationships: system.Relationships,
		})
		for _, container := range system.Containers {
			key := modelKey(container.Key, container.ID)
			kind := "store"
			if container.ServiceName != "" {
				kind = "service"
			}
			c.recordContainer(key, kind, container.Name, container.Description, container.Technology)
			nodes = append(nodes, studioNode{
				id: container.ID, key: key, name: container.Name,
				kind: kind, service: container.ServiceName, relationships: container.Relationships,
			})
		}
	}
	return nodes
}

// recordContainer stores the identity used by Areas and the facts compared
// when an architect previews a structural change to a container.
func (c *studioCompiler) recordContainer(key, kind, name, description, technology string) {
	c.out.Bindings.Containers[key] = true
	c.out.Structural.Containers[key] = ContainerSnap{
		Kind: kind, Fingerprint: fingerprint(fmt.Sprintf("%q %q %q", name, description, technology)),
	}
}

// bindRelation connects declared calls to mounted Goa/MCP methods and collects
// Client packages from service-owned relationships only.
func (c *studioCompiler) bindRelation(from, target studioNode, relation *mdl.Relationship) {
	edgeKey := modelKey(relation.Key, relation.ID)
	pkg, override := relation.Properties["clientPackage"]
	transport := relation.Transport
	pulse := c.bindPulseRelation(from, relation, edgeKey)
	if c.services[from.service] != nil && override && pkg == "" {
		c.diagnostic("unresolved_key", edgeKey, fmt.Sprintf("Prop(\"clientPackage\", ...) on relationship %q needs a Go package name.", edgeKey))
	}
	if c.services[from.service] != nil && (len(relation.Calls) > 0 || (override && !pulse)) &&
		(!slices.Contains([]string{"http", "grpc", "mcp"}, transport) || len(relation.Calls) == 0) {
		c.diagnostic("missing_c4_edge", edgeKey,
			fmt.Sprintf("Client relationship %q needs Transport(\"http\", \"grpc\", or \"mcp\") and Calls naming its operations.", edgeKey))
	} else {
		var operations []string
		for _, operation := range relation.Calls {
			if c.bindCall(from, target, transport, operation, edgeKey) {
				operations = append(operations, operation)
			}
		}
		if c.services[from.service] != nil && len(operations) > 0 {
			kind := transport
			if target.kind == "external" {
				kind = "external"
			}
			defaultPackage := target.service
			if defaultPackage == "" {
				defaultPackage = target.key
			}
			c.addClient(from.service, target.key, kind, transport, pkg, defaultPackage, operations)
		}
	}
}

// bindCall validates one declared operation against its selected transport,
// records the trace edge, and binds the operation's structural fingerprint.
func (c *studioCompiler) bindCall(from, target studioNode, transport, operation, edgeKey string) bool {
	var sig string
	switch {
	case target.kind == "external":
		sig = fingerprint(operation)
		c.out.Bindings.Operations[contractOperationKey("call", target.key, operation)] = true
	case target.service != "":
		// An actor's visual relationship can name an operation without
		// declaring the protocol used to generate an executable client.
		if from.kind == "" && c.out.Bindings.Operations[contractOperationKey("call", target.service, operation)] {
			break
		}
		method, ok := c.methods[studioMethodKey{target.service, operation, transport}]
		if !ok {
			c.diagnostic("unresolved_key", edgeKey,
				fmt.Sprintf("Model relationship %q calls %s.%s, which is not mounted over %q.", edgeKey, target.service, operation, transport))
			return false
		}
		sig = fingerprint(c.out.Declarations["Service:"+target.service+"/Method:"+method.GoaMethod])
		c.out.Bindings.Operations[contractOperationKey("call", target.key, operation)] = true
	default:
		c.diagnostic("unresolved_key", edgeKey,
			fmt.Sprintf("Model relationship %q calls %q on %q, which has no Goa service or external system contract.", edgeKey, operation, target.key))
		return false
	}
	c.addEdge(CallEdgeLookupKey(from.key, target.key, operation), edgeKey)
	if from.kind == "" {
		return true
	}
	key := CallSnapKey(from.key, target.key, operation)
	call := c.out.Structural.Calls[key]
	switch transport {
	case "http":
		call.HTTP = sig
	case "grpc":
		call.GRPC = sig
	case "mcp":
		call.MCP = sig
	}
	if call != (CallSnap{}) {
		c.out.Structural.Calls[key] = call
	}
	return true
}

// addClient coalesces edges addressed to the same client package and rejects
// declarations that would give two different clients the same import path.
func (c *studioCompiler) addClient(caller, target, kind, transport, override, defaultPackage string, ops []string) {
	pkg := override
	if pkg == "" {
		pkg = codegen.SnakeCase(defaultPackage)
	}
	if pkg == "_" || !token.IsIdentifier(pkg) || token.IsKeyword(pkg) {
		c.diagnostic("unresolved_key", caller+"."+pkg,
			fmt.Sprintf("Use Prop(\"clientPackage\", \"package_name\") to give the client from %q to %q a Go package name.", caller, target))
		return
	}
	identity := caller + "." + pkg
	client, exists := c.clients[identity]
	if !exists {
		client = studioClient{transport: transport, item: &genhighbay.StudioClientPackageItem{
			CallerService: caller, PackageName: pkg, TargetKey: target, Kind: kind,
			Operations: []string{}, DocSymbol: "@client:" + identity,
		}}
		c.clients[identity] = client
		c.services[caller].Clients = append(c.services[caller].Clients, client.item)
	} else if client.item.TargetKey != target || client.item.Kind != kind || client.transport != transport {
		c.diagnostic("unresolved_key", identity,
			fmt.Sprintf("Client package %q in %q names distinct targets or transports. Give each its own clientPackage.", pkg, caller))
		return
	}
	for _, operation := range ops {
		if !slices.Contains(client.item.Operations, operation) {
			client.item.Operations = append(client.item.Operations, operation)
		}
	}
}

// addEdge accumulates all authored relationships that satisfy a Story binding.
func (c *studioCompiler) addEdge(binding, edgeKey string) {
	edges := c.out.Bindings.EdgeKeys[binding]
	if !slices.Contains(edges, edgeKey) {
		c.out.Bindings.EdgeKeys[binding] = append(edges, edgeKey)
	}
}
