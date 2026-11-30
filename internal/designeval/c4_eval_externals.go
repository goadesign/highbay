// This file links an external C4 target to the Tester-owned Goa service that
// implements its scenario-local fake. Candidate services keep their own clients.
package designeval

import (
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/codegen/generator"
)

type (
	// c4EvalExternal selects one generated fake contract and listener for a target.
	c4EvalExternal struct {
		Key, Field, FieldType string   // Model identity and scenario input
		Import, Alias         string   // generated service package for a typed fake
		Wire, WireAlias       string   // linked server package
		Init, Register, Proto string   // transport constructors and gRPC registration
		Endpoints, Mount      string   // exact Goa endpoint and HTTP mount declarations
		HandlerArgs           string   // default handlers in the linked constructor signature
		HTTP, GRPC            bool     // which server the topology owns
		outputs               []string // planned paths kept from the eval module's Goa sources
	}

	// c4EvalExternalBinding gives a candidate its fake's address in its environment.
	c4EvalExternalBinding struct {
		Env, Field string // published environment name and generated fake field
	}
)

// planC4EvalExternals resolves only outbound C4 dependencies. An external
// actor that calls the system does not need a fake server in the evaluator.
func planC4EvalExternals(plan *generator.Plan, g *c4Generation) (map[string]c4EvalExternal, error) {
	used := make(map[string]string)
	for _, id := range slices.Sorted(maps.Keys(g.clients)) {
		client := g.clients[id]
		if client.Kind != "external" {
			continue
		}
		current := used[client.Target]
		if current != "" && client.Transport != "" && current != client.Transport {
			return nil, fmt.Errorf("external %q needs a single loopback transport across its C4 clients", client.Target)
		}
		if current == "" {
			used[client.Target] = client.Transport
		}
	}
	result := make(map[string]c4EvalExternal, len(used))
	genpkg := plan.Generation().GenPkg()
	services := plan.Service(g.root).Services()
	names := codegen.NewNameScope()
	names.Unique("Model")
	packages := c4SharedTypePackages(plan)
	for i, key := range slices.Sorted(maps.Keys(used)) {
		item := c4EvalExternal{Key: key, Field: names.Unique(codegen.Goify(key, true))}
		transport := used[key]
		fake := g.services[key]
		if fake == nil {
			// A new build can generate its evaluator before the Tester adds
			// typed fake designs. The loopback listener still owns the port.
			switch transport {
			case "", "http":
				item.HTTP, item.FieldType = true, "http.Handler"
			case "grpc":
				item.GRPC, item.FieldType = true, "func(grpc.ServiceRegistrar)"
			default:
				return nil, fmt.Errorf("external fake %q needs an HTTP or gRPC transport, got %q", key, transport)
			}
			result[key] = item
			continue
		}
		for _, candidate := range g.targets {
			if candidate == fake {
				return nil, fmt.Errorf("external fake %q resolves to a candidate service instead of an eval service", key)
			}
		}
		owner := services.Services[fake.Name]
		if len(owner.ServerInterceptors) != 0 {
			return nil, fmt.Errorf("external fake %q requires server interceptors", key)
		}
		item.Endpoints = owner.NewEndpointsDeclaration.Name()
		item.Import = path.Join(genpkg, owner.PathName)
		item.Alias = fmt.Sprintf("genexternal%d", i)
		item.FieldType = item.Alias + ".Service"
		item.WireAlias = fmt.Sprintf("genexternalserver%d", i)
		item.outputs = []string{path.Join(codegen.Gendir, owner.PathName) + "/"}
		shared, err := c4ServiceSharedPackages(fake, packages)
		if err != nil {
			return nil, err
		}
		for _, pkg := range shared {
			item.outputs = append(item.outputs, pkg+"/")
		}
		http := g.root.API.HTTP.Service(key)
		grpc := g.root.API.GRPC.Service(key)
		if transport == "" {
			switch {
			case http != nil && grpc == nil:
				transport = "http"
			case grpc != nil && http == nil:
				transport = "grpc"
			default:
				return nil, fmt.Errorf("external %q must identify one HTTP or gRPC transport", key)
			}
		}
		switch transport {
		case "http":
			gen, _ := plan.HTTP(g.root)
			if http == nil || gen == nil {
				return nil, fmt.Errorf("external fake %q must mount HTTP methods", key)
			}
			wire, ok := gen.Service(http)
			if !ok {
				return nil, fmt.Errorf("Goa did not link the HTTP test server for %q", key)
			}
			if err := validateC4HTTPComposition(wire); err != nil {
				return nil, fmt.Errorf("external fake %q: %w", key, err)
			}
			for _, endpoint := range wire.Endpoints {
				if endpoint.MultipartRequestDecoder != nil {
					return nil, fmt.Errorf("external fake %q requires a multipart decoder", key)
				}
			}
			item.HTTP, item.Init, item.Mount = true, wire.ServerInitDeclaration.Name(), wire.MountServerDeclaration.Name()
			item.Wire = path.Join(genpkg, "http", owner.PathName, "server")
			item.outputs = append(item.outputs, path.Join(codegen.Gendir, "http", owner.PathName)+"/")
		case "grpc":
			gen, _ := plan.GRPC(g.root)
			if grpc == nil || gen == nil {
				return nil, fmt.Errorf("external fake %q must mount gRPC methods", key)
			}
			wire, ok := gen.ServiceData(grpc)
			if !ok {
				return nil, fmt.Errorf("Goa did not link the gRPC test server for %q", key)
			}
			item.GRPC, item.Init, item.Register = true, wire.ServerInitDeclaration.Name(), wire.RegisterFunction
			item.HandlerArgs = grpcServerArguments(wire.HasUnaryEndpoint(), wire.HasStreamingEndpoint())
			item.Wire = path.Join(genpkg, "grpc", owner.PathName, "server")
			item.Proto = path.Join(genpkg, "grpc", owner.PathName, "pb")
			item.outputs = append(item.outputs, path.Join(codegen.Gendir, "grpc", owner.PathName)+"/")
		default:
			return nil, fmt.Errorf("external fake %q needs an HTTP or gRPC transport, got %q", key, transport)
		}
		result[key] = item
	}
	return result, nil
}

// needsExternalProtobuf selects the native compiler only for a gRPC fake the
// suite will keep. gRPC services from the pinned base already have bindings.
func needsExternalProtobuf(g *c4Generation) bool {
	if g == nil {
		return false
	}
	for _, client := range g.clients {
		if client.Kind == "external" && g.root.API.GRPC.Service(client.Target) != nil &&
			(client.Transport == "grpc" || client.Transport == "" && g.root.API.HTTP.Service(client.Target) == nil) {
			return true
		}
	}
	return false
}

// retainC4EvalExternals keeps the typed server packages owned by this suite.
func retainC4EvalExternals(files []*codegen.File, fakes map[string]c4EvalExternal) []*codegen.File {
	return slices.DeleteFunc(files, func(file *codegen.File) bool {
		name := filepath.ToSlash(file.Path)
		if strings.HasPrefix(name, "gen/evals/") {
			return false
		}
		for _, fake := range fakes {
			if slices.ContainsFunc(fake.outputs, func(root string) bool { return strings.HasPrefix(name, root) }) {
				return false
			}
		}
		return true
	})
}
