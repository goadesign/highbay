// This file assigns one C4 contract to each generated client import path.
// The standalone generator uses the same rules as the Studio preview.
package designeval

import (
	"fmt"
	"go/token"
	"slices"

	"goa.design/goa/v3/codegen"
	"goa.design/model/mdl"
)

// rpcClientContract resolves a service-owned relationship to its client
// contract. An external system without typed calls still needs its own
// builder-owned client. Transport-free visual calls belong to non-services.
func rpcClientContract(edge *mdl.Relationship, to studioNode, pulse bool) (kind, pkg string, err error) {
	override, explicit := edge.Properties["clientPackage"]
	key := modelKey(edge.Key, edge.ID)
	if explicit && override == "" {
		return "", "", fmt.Errorf("Prop(\"clientPackage\", ...) on relationship %q needs a Go package name", key)
	}
	if len(edge.Calls) == 0 {
		if to.kind == "external" && !pulse {
			return "external", to.key, nil
		}
		if !explicit || pulse {
			return "", "", nil
		}
	}
	if (edge.Transport != "http" && edge.Transport != "grpc" && edge.Transport != "mcp") || len(edge.Calls) == 0 {
		return "", "", fmt.Errorf(
			"Client relationship %q needs Transport(\"http\", \"grpc\", or \"mcp\") and Calls naming its operations",
			key,
		)
	}
	if to.kind == "external" {
		return "external", to.key, nil
	}
	return edge.Transport, to.service, nil
}

type (
	// studioClients coalesces relationships by the owning service and package.
	studioClients map[string]*studioClient

	// studioClient records the resource and operations that share one package.
	studioClient struct {
		// Caller and Package identify the directory under services/.
		Caller, Package string
		// Target identifies the Model element or Pulse resource.
		Target string
		// Kind selects the RPC, external, stream, or pool renderer.
		Kind string
		// Transport distinguishes external systems reached with different protocols.
		Transport string
		// Actions keeps distinct Pulse directions for an operation on one resource.
		Actions map[string][]string
	}
)

// add coalesces operations for one caller path. It reports package-name
// collisions before any files are rendered.
func (clients studioClients) add(
	caller, target, kind, protocol, override, defaultPackage, action string, ops []string,
) (string, error) {
	pkg := override
	if pkg == "" {
		pkg = codegen.SnakeCase(defaultPackage)
	}
	id := caller + "." + pkg
	if pkg == "_" || !token.IsIdentifier(pkg) {
		return id, fmt.Errorf(
			"Use Prop(\"clientPackage\", \"package_name\") to give the client from %q to %q a Go package name",
			caller, target,
		)
	}
	client := clients[id]
	if client == nil {
		client = &studioClient{
			Caller: caller, Package: pkg, Target: target, Kind: kind, Transport: protocol,
			Actions: make(map[string][]string),
		}
		clients[id] = client
	} else if client.Target != target || client.Kind != kind || client.Transport != protocol {
		return id, fmt.Errorf(
			"Client package %q in %q names distinct targets or transports. Give each its own clientPackage",
			pkg, caller,
		)
	}
	for _, op := range ops {
		if !slices.Contains(client.Actions[action], op) {
			client.Actions[action] = append(client.Actions[action], op)
		}
	}
	return id, nil
}
