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

// clientPackageNameError reports a relationship whose client package name
// cannot be used. Its message keeps the standalone generator's text; the
// Studio compiler coalesces these failures per system before publishing.
type clientPackageNameError struct {
	// pkg is the attempted package name, empty for an empty Prop override.
	pkg string
	// caller is the service key that declared the relationship.
	caller string
	// target is the Model key of the relationship destination.
	target string
	// other is the destination that already owns pkg in the caller. It is
	// set only on a collision, where it differs from target unless one
	// target was used with two transports.
	other string
	// collision marks two destinations deriving one package name in a caller.
	collision bool
	// message is the standalone generator's explanation of the failure.
	message string
}

// Error returns the standalone generator's explanation of the naming failure.
func (e *clientPackageNameError) Error() string { return e.message }

// rpcClientContract resolves a service-owned relationship to its client
// contract. An external system without typed calls still needs its own
// builder-owned client. Transport-free visual calls belong to non-services.
func rpcClientContract(edge *mdl.Relationship, to studioNode, pulse bool) (kind, pkg string, err error) {
	override, explicit := edge.Properties["clientPackage"]
	key := modelKey(edge.Key, edge.ID)
	if explicit && override == "" {
		return "", "", &clientPackageNameError{
			target:  to.key,
			message: fmt.Sprintf("Prop(\"clientPackage\", ...) on relationship %q needs a Go package name", key),
		}
	}
	// An external system with no declared Key() takes its client package name
	// from its display name. Adopted repositories rarely declare keys, and
	// the generated Model ID (for example "1421poi") is not a usable name.
	defaultPackage := to.key
	if to.kind == "external" && !to.keyDeclared {
		defaultPackage = to.name
	}
	if len(edge.Calls) == 0 {
		if to.kind == "external" && !pulse {
			return "external", defaultPackage, nil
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
		return "external", defaultPackage, nil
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
		return id, &clientPackageNameError{
			pkg: pkg, caller: caller, target: target,
			message: fmt.Sprintf(
				"Use Prop(\"clientPackage\", \"package_name\") to give the client from %q to %q a Go package name",
				caller, target,
			),
		}
	}
	client := clients[id]
	if client == nil {
		client = &studioClient{
			Caller: caller, Package: pkg, Target: target, Kind: kind, Transport: protocol,
			Actions: make(map[string][]string),
		}
		clients[id] = client
	} else if client.Target != target || client.Kind != kind || client.Transport != protocol {
		return id, &clientPackageNameError{
			pkg: pkg, caller: caller, target: target, other: client.Target, collision: true,
			message: fmt.Sprintf(
				"Client package %q in %q names distinct targets or transports. Give each its own clientPackage",
				pkg, caller,
			),
		}
	}
	for _, op := range ops {
		if !slices.Contains(client.Actions[action], op) {
			client.Actions[action] = append(client.Actions[action], op)
		}
	}
	return id, nil
}
