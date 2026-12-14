// This file resolves Model keys, service owners, and callable C4 edges.
// Model owns the display document. Highbay owns which edges run code.
package designeval

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"goa.design/model/mdl"
)

// bindModel resolves exact Goa service names to Model containers before
// inspecting relationships, so ambiguous or absent owners are diagnosable.
func (c *studioCompiler) bindModel(raw json.RawMessage, diagnostics map[string]string) error {
	var design mdl.Design
	var nodes []studioNode
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &design); err != nil {
			return fmt.Errorf("decode evaluated Model design: %w", err)
		}
		nodes = indexModel(design.Model)
	}
	owners := make(map[string][]studioNode)
	byID := make(map[string]studioNode, len(nodes))
	for _, node := range nodes {
		// Relationships use Model's resolved ID, which remains distinct from
		// the exposed view key for a renamed element.
		byID[node.id] = node
		c.systemNames[node.key] = node.name
		if node.kind != "" {
			c.recordContainer(node.key, node.kind, node.name, node.description, node.technology)
		}
		if node.service != "" {
			owners[node.service] = append(owners[node.service], node)
		}
	}
	c.checkC4Notation(design.Views, nodes, byID)
	for _, item := range c.out.ServiceContracts {
		matches := owners[item.ServiceKey]
		if len(matches) != 1 {
			if len(matches) == 0 && diagnostics[item.ServiceKey] != "" {
				continue
			}
			msg := fmt.Sprintf("Bind Goa service %q to one Model Container by passing the service to Container().", item.ServiceKey)
			if len(matches) > 1 {
				msg = fmt.Sprintf("Goa service %q is referenced by %d Model containers. Select one owning container.", item.ServiceKey, len(matches))
			}
			c.diagnostic("unresolved_key", item.ServiceKey, msg)
			continue
		}
		node := matches[0]
		c.out.Bindings.ServiceContainers[item.ServiceKey] = node.key
		if node.servicePackages != (ProjectServiceSelection{}) {
			if c.out.ServiceSelections == nil {
				c.out.ServiceSelections = make(map[string]ProjectServiceSelection)
			}
			c.out.ServiceSelections[item.ServiceKey] = node.servicePackages
		}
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
	transport := relation.Transport
	pulse := c.bindPulseRelation(from, relation, edgeKey)
	var kind, defaultPackage string
	if c.services[from.service] != nil {
		var err error
		kind, defaultPackage, err = rpcClientContract(relation, target, pulse)
		if err != nil {
			// An empty clientPackage Prop is a naming failure the compiler
			// coalesces per target system, not a per-relationship error.
			var failure *clientPackageNameError
			if errors.As(err, &failure) {
				failure.caller = from.service
				if !c.recordClientPackageFailure(failure) {
					c.emitClientPackageFailure(failure)
				}
				return
			}
			c.diagnostic("missing_c4_edge", edgeKey, err.Error()+".")
			return
		}
	}
	var operations []string
	for _, operation := range relation.Calls {
		if c.bindCall(from, target, transport, operation, edgeKey) {
			operations = append(operations, operation)
		}
	}
	if kind != "" && (len(operations) > 0 || len(relation.Calls) == 0) {
		c.addClient(from.service, target.key, kind, transport, relation.Properties["clientPackage"], defaultPackage, "call", operations)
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
		if from.kind == "" && transport == "" &&
			c.out.Bindings.Operations[contractOperationKey("call", target.service, operation)] {
			break
		}
		method, ok := c.methods[studioMethodKey{target.service, operation, transport}]
		if !ok {
			c.diagnostic("unresolved_key", edgeKey,
				fmt.Sprintf("Model relationship %q calls %s.%s, which is not mounted over %q.", edgeKey, target.service, operation, transport))
			return false
		}
		if from.service != "" && method.HTTPClientBlocker != "" {
			c.diagnostic("missing_c4_edge", edgeKey,
				fmt.Sprintf("HTTP client relationship %q calls %s.%s, which %s.", edgeKey, target.service, operation, method.HTTPClientBlocker))
			return false
		}
		if from.kind != "" && !slices.ContainsFunc(method.Callers, func(caller *genhighbay.StudioMethodCaller) bool {
			return caller.RelationshipKey == edgeKey && caller.CallerKey == from.key
		}) {
			method.Callers = append(method.Callers, &genhighbay.StudioMethodCaller{
				CallerKey: from.key, ServiceKey: optionalStudioText(from.service), RelationshipKey: edgeKey,
			})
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

// addClient coalesces package naming failures per system and turns any
// other conflicting package declaration into a Studio diagnostic.
func (c *studioCompiler) addClient(
	caller, target, kind, transport, override, defaultPackage, action string, ops []string,
) {
	id, err := c.clients.add(caller, target, kind, transport, override, defaultPackage, action, ops)
	if err == nil {
		return
	}
	var failure *clientPackageNameError
	if errors.As(err, &failure) {
		if !c.recordClientPackageFailure(failure) {
			c.emitClientPackageFailure(failure)
		}
		return
	}
	c.diagnostic("unresolved_key", id, err.Error()+".")
}

// recordClientPackages publishes each client once, with its callable operations
// across the different directions of a Pulse contract.
func (c *studioCompiler) recordClientPackages() {
	for _, id := range slices.Sorted(maps.Keys(c.clients)) {
		client := c.clients[id]
		operations := make(map[string]struct{})
		for _, names := range client.Actions {
			for _, name := range names {
				operations[name] = struct{}{}
			}
		}
		owner := c.services[client.Caller]
		owner.Clients = append(owner.Clients, &genhighbay.StudioClientPackage{
			CallerService: client.Caller, PackageName: client.Package, TargetKey: client.Target,
			Kind: client.Kind, Operations: append([]string{}, slices.Sorted(maps.Keys(operations))...),
			DocSymbol: "@client:" + id,
		})
	}
}

// addEdge accumulates all authored relationships that satisfy a Story binding.
func (c *studioCompiler) addEdge(binding, edgeKey string) {
	edges := c.out.Bindings.EdgeKeys[binding]
	if !slices.Contains(edges, edgeKey) {
		c.out.Bindings.EdgeKeys[binding] = append(edges, edgeKey)
	}
}
