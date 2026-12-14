// This file emits the candidate service command and the dependency fields
// its business factory can use. Client and server imports come from Goa's plan.
package designeval

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/importguard"

	mcpexpr "goa.design/goa-ai/expr/mcp"
	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/codegen/generator"
	httpcodegen "goa.design/goa/v3/http/codegen"
)

type (
	// c4ServiceCommand is the prepared input to the generated application main.
	c4ServiceCommand struct {
		Key, Package                  string                // authored service identity and module package
		GRPC, HasEndpoints            bool                  // selected listeners and owned generated endpoints
		Agent                         bool                  // setup prepared Goa-AI runtime and live prompts
		Mount, Init, Prepare, Workers string                // generated transport and client wiring statements
		Dependencies                  []c4ServiceDependency // constructor inputs and handler registrations
		imports                       map[string]string     // main imports keyed by local name
		dependencyImports             map[string]string     // imports used by the Dependencies declaration
	}

	// c4ServiceDependency declares a dependency implemented by a selected client.
	c4ServiceDependency struct {
		Name, Type string // Go field declaration visible to the business factory
	}
)

// c4ServiceCommandSource owns the listeners, cleanup and shutdown order at
// the generated entry point. Only the selected transports render into main.
const c4ServiceCommandSource = `func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run assembles the service before accepting traffic, then owns its shutdown.
func run(ctx context.Context) (retErr error) {
	// Claim every socket before starting workers or opening application state.
	httpListener, err := service.Listen(os.Getenv("HIGHBAY_HTTP_LISTENER_FD"), os.Getenv("HIGHBAY_HTTP_ADDR"))
	if err != nil { return fmt.Errorf("listen for HTTP: %w", err) }
	defer func() {
		if err := httpListener.Close(); !errors.Is(err, net.ErrClosed) { retErr = errors.Join(retErr, err) }
	}()
	{{- if .GRPC }}
	grpcListener, err := service.Listen(os.Getenv("HIGHBAY_GRPC_LISTENER_FD"), os.Getenv("HIGHBAY_GRPC_ADDR"))
	if err != nil { return fmt.Errorf("listen for gRPC: %w", err) }
	defer func() {
		if err := grpcListener.Close(); !errors.Is(err, net.ErrClosed) { retErr = errors.Join(retErr, err) }
	}()
	{{- end }}

	var deps implementation.Dependencies
	var release func() error
	var stopWorkers, closeDependencies []func() error
	defer func() {
		// Serving and stream readers stop before this defer. Workers drain
		// while the application's state and downstream clients are usable.
		for i := len(stopWorkers)-1; i >= 0; i-- { retErr = errors.Join(retErr, stopWorkers[i]()) }
		if release != nil { retErr = errors.Join(retErr, release()) }
		for i := len(closeDependencies)-1; i >= 0; i-- { retErr = errors.Join(retErr, closeDependencies[i]()) }
	}()
	config, err := clue.NewConfig(ctx, {{ printf "%q" .Key }}, "", nil, nil)
	if err != nil { return err }
	clue.ConfigureOpenTelemetry(ctx, config)
	{{ .Init }}
	{{ if .HasEndpoints }}app{{ else }}_{{ end }}, releaser, err := implementation.New(ctx, deps)
	if err != nil { return err }
	release = releaser
	{{ .Prepare }}
	{{- if .Agent }}
	if err := deps.Runtime.Seal(ctx); err != nil { return err }
	{{- end }}

	mux := goahttp.NewMuxer()
	mux.Handle("GET", "/livez", health.Handler(health.NewChecker()))
	mux.Handle("GET", "/readyz", health.Handler(health.NewChecker()))
	{{ .Mount }}
	{{- if .Agent }}
	targetprompt.Mount(mux, os.Getenv("HIGHBAY_LIVE_TARGET_KEY"), deps.Runtime.PromptRegistry)
	{{- end }}
	httpServer := &http.Server{Handler: otelhttp.NewHandler(mux, {{ printf "%q" .Key }}), ReadHeaderTimeout: 10*time.Second}

	group, serving := errgroup.WithContext(ctx)
	group.Go(func() error {
		if err := httpServer.Serve(httpListener); !errors.Is(err, http.ErrServerClosed) { return err }
		return nil
	})
	{{- if .GRPC }}
	group.Go(func() error {
		if err := grpcServer.Serve(grpcListener); !errors.Is(err, grpc.ErrServerStopped) { return err }
		return nil
	})
	{{- end }}
	{{ .Workers }}
	group.Go(func() error {
		<-serving.Done()
		// Exceed net/http's 5-to-6-second StateNew idle threshold with scheduler headroom.
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		{{- if .GRPC }}
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			grpcServer.GracefulStop()
		}()
		{{- end }}
		var err error
		if shutdownErr := httpServer.Shutdown(stop); shutdownErr != nil {
			err = errors.Join(fmt.Errorf("drain HTTP requests: %w", shutdownErr), httpServer.Close())
		}
		{{- if .GRPC }}
		select {
		case <-drained:
		case <-stop.Done():
			grpcServer.Stop()
			err = errors.Join(err, fmt.Errorf("drain gRPC requests: %w", stop.Err()))
		}
		{{- end }}
		return err
	})
	return group.Wait()
}
`

// c4ServiceDependenciesSource defines the generated input to implementation.New.
const c4ServiceDependenciesSource = `// Dependencies holds the clients and registrations selected by this service's design.
type Dependencies struct {
	{{- if .Agent }}
	// Runtime accepts the service's planners, toolsets, and prompt specifications before it is sealed.
	Runtime *runtime.Runtime
	{{- end }}
	{{- range .Dependencies }}
	// {{ .Name }} is wired from a declared C4 relationship.
	{{ .Name }} {{ .Type }}
	{{- end }}
}
`

// renderHighbayProject generates contracts and the composition of services
// whose commands belong to Highbay.
func (g *c4Generation) renderHighbayProject(
	plan *generator.Plan, files []*codegen.File,
) ([]*codegen.File, error) {
	files, err := g.renderContracts(plan, files)
	if err != nil {
		return nil, err
	}
	topology, err := buildC4Topology(g, g.model)
	if err != nil {
		return nil, err
	}
	commands, err := g.serviceCommandFiles(plan, topology)
	if err != nil {
		return nil, err
	}
	return append(files, commands...), nil
}

// serviceCommandFiles selects Go declarations from the linked Goa transports
// and emits the composition root and the owning business package's input type.
func (g *c4Generation) serviceCommandFiles(plan *generator.Plan, topology *c4Topology) ([]*codegen.File, error) {
	var files []*codegen.File
	for _, node := range topology.services {
		if g.locations[node.key].Composition != importguard.HighbayComposition {
			continue
		}
		command, err := g.planServiceCommand(plan, node)
		if err != nil {
			return nil, fmt.Errorf("compose service %q: %w", node.key, err)
		}
		dir := path.Join("services", node.key)
		files = append(files,
			&codegen.File{
				Path: path.Join(dir, "cmd", node.key, "main.go"),
				SectionTemplates: []*codegen.SectionTemplate{
					codegen.Header(node.key+" service command", "main", serviceCommandImports(command.imports)),
					{Name: "command", Source: c4ServiceCommandSource, Data: command},
				},
			},
			&codegen.File{
				Path: path.Join(dir, "dependencies_gen.go"),
				SectionTemplates: []*codegen.SectionTemplate{
					codegen.Header(node.key+" dependencies", command.Package, serviceCommandImports(command.dependencyImports)),
					{Name: "dependencies", Source: c4ServiceDependenciesSource, Data: command},
				},
			},
		)
	}
	return files, nil
}

// planServiceCommand assembles the selected generated names and service inputs.
func (g *c4Generation) planServiceCommand(plan *generator.Plan, node *c4ServiceTopology) (*c4ServiceCommand, error) {
	genpkg := plan.Generation().GenPkg()
	module := path.Dir(genpkg)
	service := plan.Service(g.root).Services().Services[node.key]
	command := &c4ServiceCommand{
		Key: node.key, Package: service.PkgName, GRPC: node.grpc, Agent: node.agent,
		HasEndpoints: node.http || node.grpc || node.jsonrpc || node.mcp,
		imports: map[string]string{
			"context": "context", "errors": "errors", "fmt": "fmt", "net": "net", "http": "net/http", "os": "os",
			"signal": "os/signal", "syscall": "syscall", "time": "time",
			"clue": "goa.design/clue/clue", "health": "goa.design/clue/health", "goahttp": "goa.design/goa/v3/http",
			"service": "github.com/goadesign/highbay/verify/service", "errgroup": "golang.org/x/sync/errgroup",
			"otelhttp":       "go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp",
			"implementation": path.Join(module, "services", node.key),
		},
		dependencyImports: make(map[string]string),
	}
	var mounts strings.Builder
	if command.HasEndpoints {
		command.imports["genservice"] = path.Join(genpkg, service.PathName)
		if len(service.ServerInterceptors) != 0 {
			return nil, fmt.Errorf("the generated service command does not supply server interceptors")
		}
		fmt.Fprintf(&mounts, "endpoints := genservice.%s(app)\n", service.NewEndpointsDeclaration.Name())
	}
	if node.http {
		http, _ := plan.HTTP(g.root)
		wire, ok := http.Service(g.root.API.HTTP.Service(node.key))
		if !ok {
			return nil, fmt.Errorf("Goa did not link the HTTP server")
		}
		if err := validateC4HTTPComposition(wire); err != nil {
			return nil, err
		}
		command.imports["genhttp"] = path.Join(genpkg, "http", service.PathName, "server")
		var multipart strings.Builder
		for _, endpoint := range wire.Endpoints {
			if decoder := endpoint.MultipartRequestDecoder; decoder != nil {
				fmt.Fprintf(&multipart, ", implementation.Decode%s", codegen.Goify(decoder.MethodName, true))
			}
		}
		fmt.Fprintf(&mounts, "genhttp.%s(mux, genhttp.%s(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil%s))\n",
			wire.MountServerDeclaration.Name(), wire.ServerInitDeclaration.Name(), multipart.String())
	}
	if node.grpc {
		grpc, _ := plan.GRPC(g.root)
		wire, ok := grpc.ServiceData(g.root.API.GRPC.Service(node.key))
		if !ok {
			return nil, fmt.Errorf("Goa did not link the gRPC server")
		}
		command.imports["grpc"] = "google.golang.org/grpc"
		command.imports["otelgrpc"] = "go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
		command.imports["gengrpc"] = path.Join(genpkg, "grpc", service.PathName, "server")
		command.imports["genpb"] = path.Join(genpkg, "grpc", service.PathName, "pb")
		mounts.WriteString("grpcServer := grpc.NewServer(grpc.StatsHandler(otelgrpc.NewServerHandler()))\n")
		fmt.Fprintf(&mounts, "genpb.%s(grpcServer, gengrpc.%s(endpoints%s))\n",
			wire.RegisterFunction, wire.ServerInitDeclaration.Name(),
			grpcServerArguments(wire.HasUnaryEndpoint(), wire.HasStreamingEndpoint()))
	}
	if node.jsonrpc {
		jsonrpc, _ := plan.JSONRPC(g.root)
		wire, ok := jsonrpc.Service(g.root.API.JSONRPC.Service(node.key))
		if !ok {
			return nil, fmt.Errorf("Goa did not link the JSON-RPC server")
		}
		if len(wire.ConstructorDependencies) != 0 {
			return nil, fmt.Errorf("the generated service command does not supply custom JSON-RPC constructor dependencies")
		}
		command.imports["genrpc"] = path.Join(genpkg, "jsonrpc", service.PathName, "server")
		fmt.Fprintf(&mounts, "genrpc.%s(mux, genrpc.%s(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil))\n",
			wire.MountServerDeclaration.Name(), wire.ServerInitDeclaration.Name())
	}
	if node.mcp {
		if mcpexpr.Root.GetMCP(node.service).DynamicTools {
			return nil, fmt.Errorf("the generated service command does not supply a dynamic MCP tool catalog")
		}
		protocol := "mcp_" + node.key
		mcp := plan.Service(g.root).Services().Services[protocol]
		jsonrpc, _ := plan.JSONRPC(g.root)
		wire, ok := jsonrpc.Service(g.root.API.JSONRPC.Service(protocol))
		if !ok {
			return nil, fmt.Errorf("Goa-AI did not link the MCP server")
		}
		if len(wire.ConstructorDependencies) != 0 {
			return nil, fmt.Errorf("the generated service command does not supply custom JSON-RPC constructor dependencies")
		}
		command.imports["genmcp"] = path.Join(genpkg, mcp.PathName)
		command.imports["genmcpserver"] = path.Join(genpkg, "jsonrpc", mcp.PathName, "server")
		fmt.Fprintf(&mounts, "mcpEndpoints := genmcp.%s(genmcp.NewMCPAdapter(endpoints, nil))\ngenmcpserver.%s(mux, genmcpserver.%s(mcpEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil))\n",
			mcp.NewEndpointsDeclaration.Name(), wire.MountServerDeclaration.Name(), wire.ServerInitDeclaration.Name())
	}
	command.Mount = mounts.String()
	if err := g.planServiceDependencies(plan, node, command); err != nil {
		return nil, err
	}
	return command, nil
}

// planServiceDependencies selects each caller's constructors and wraps its
// authored handlers in the lifetime owned by the generated process.
func (g *c4Generation) planServiceDependencies(plan *generator.Plan, node *c4ServiceTopology, c *c4ServiceCommand) error {
	module := path.Dir(plan.Generation().GenPkg())
	names := codegen.NewNameScope()
	var init, prepare, workers strings.Builder
	if node.agent {
		names.Unique("Runtime")
		c.dependencyImports["runtime"] = "goa.design/goa-ai/runtime/agent/runtime"
		c.imports["runtime"] = c.dependencyImports["runtime"]
		c.imports["runstore"] = "goa.design/goa-ai/runtime/agent/storage/inmem"
		c.imports["prompt"] = "goa.design/goa-ai/runtime/agent/prompt"
		c.imports["temporalengine"] = "goa.design/goa-ai/runtime/agent/engine/temporal"
		c.imports["temporalclient"] = "go.temporal.io/sdk/client"
		c.imports["gateway"] = "goa.design/goa-ai/features/model/gateway"
		c.imports["targetprompt"] = "github.com/goadesign/highbay/verify/targetprompt"
		c.imports["grpc"] = "google.golang.org/grpc"
		c.imports["insecure"] = "google.golang.org/grpc/credentials/insecure"
		fmt.Fprintf(&init, `temporalAddress, namespace := os.Getenv("HIGHBAY_TEMPORAL_ADDR"), os.Getenv("HIGHBAY_TEMPORAL_NAMESPACE")
modelAddress := os.Getenv("HIGHBAY_MODEL_GATEWAY")
if temporalAddress == "" || namespace == "" || modelAddress == "" {
	return errors.New("agent runtime requires HIGHBAY_TEMPORAL_ADDR, HIGHBAY_TEMPORAL_NAMESPACE, and HIGHBAY_MODEL_GATEWAY")
}
engine, err := temporalengine.NewWorker(temporalengine.Options{
	ClientOptions: &temporalclient.Options{HostPort: temporalAddress, Namespace: namespace},
	WorkerOptions: temporalengine.WorkerOptions{TaskQueue: %q},
})
if err != nil { return err }
stopWorkers = append(stopWorkers, engine.Close)
connection, err := grpc.NewClient(modelAddress, grpc.WithTransportCredentials(insecure.NewCredentials()))
if err != nil { return err }
closeDependencies = append(closeDependencies, connection.Close)
modelClient, err := gateway.NewGRPCClient(connection)
if err != nil { return err }
deps.Runtime = runtime.New(runstore.New(), runtime.WithEngine(engine), runtime.WithPromptStore(prompt.NewInMemoryStore()))
if err := deps.Runtime.RegisterModel("default", modelClient); err != nil { return err }
`, node.key)
	}
	var pulse, pool bool
	for i, client := range node.clients {
		alias := fmt.Sprintf("client%d", i)
		clientImport := path.Join(module, "services", node.key, "clients", client.Package)
		c.imports[alias], c.dependencyImports[alias] = clientImport, clientImport
		field := func(suffix, typ string) string {
			name := names.Unique(codegen.Goify(client.Package+suffix, true))
			c.Dependencies = append(c.Dependencies, c4ServiceDependency{Name: name, Type: typ})
			return "deps." + name
		}
		switch client.Kind {
		case "http":
			addr := "HIGHBAY_SERVICE_" + topologyEnvName(g.targets[client.Target].Name) + "_HTTP_ADDR"
			fmt.Fprintf(&init, "%s = %s.New(\"http\", os.Getenv(%q), http.DefaultClient)\n", field("", alias+".Client"), alias, addr)
		case "grpc":
			c.imports["grpc"] = "google.golang.org/grpc"
			c.imports["insecure"] = "google.golang.org/grpc/credentials/insecure"
			addr := "HIGHBAY_SERVICE_" + topologyEnvName(g.targets[client.Target].Name) + "_GRPC_ADDR"
			fmt.Fprintf(&init, "dependency%d, release%d, err := %s.New(os.Getenv(%q), grpc.WithTransportCredentials(insecure.NewCredentials()))\n", i, i, alias, addr)
			fmt.Fprintf(&init, "if err != nil { return err }; closeDependencies = append(closeDependencies, release%d.Close)\n%s = dependency%d\n",
				i, field("", alias+".Client"), i)
		case "mcp":
			c.imports["mcpruntime"] = "goa.design/goa-ai/runtime/mcp"
			target := g.targets[client.Target].Name
			var args strings.Builder
			for _, binding := range g.mcp {
				if binding.client == client {
					for _, param := range binding.routeFields {
						fmt.Fprintf(&args, ", os.Getenv(%q)", c4MCPRouteEnvironment(target, param))
					}
					break
				}
			}
			fmt.Fprintf(&init, "%s, err = %s.New(\"http\", os.Getenv(%q), http.DefaultClient, mcpruntime.ClientInfo{Name:%q, Version:\"1.0.0\"}, mcpruntime.InputSupport{}%s)\nif err != nil { return err }\n",
				field("", alias+".Client"), alias, "HIGHBAY_SERVICE_"+topologyEnvName(target)+"_HTTP_ADDR", node.key, args.String())
		case "external":
			addr := "HIGHBAY_EXT_" + topologyEnvName(client.Target) + "_ADDR"
			fmt.Fprintf(&init, "%s = %s.New(os.Getenv(%q))\n", field("", alias+".Client"), alias, addr)
		case "pulse_stream":
			pulse = true
			if len(client.Actions[pulsePublishAction]) != 0 {
				fmt.Fprintf(&init, "%s, err = %s.NewPublisher(redisClient, pulseNamespace)\nif err != nil { return err }\n",
					field("Publisher", alias+".Publisher"), alias)
			}
			if len(client.Actions[pulseSubscribeAction]) != 0 {
				fmt.Fprintf(&init, "var reader%d %s.Handler\n%s = func(handler %s.Handler) { reader%d = handler }\n",
					i, alias, field("RegisterReader", "func("+alias+".Handler)"), alias, i)
				fmt.Fprintf(&prepare, "if reader%d == nil { return errors.New(%q) }\n", i, "the service must register a reader for "+client.Target)
				fmt.Fprintf(&workers, "group.Go(func() error { err := %s.RunReader(serving, redisClient, pulseNamespace, reader%d); if errors.Is(err, context.Canceled) && serving.Err() != nil { return nil }; return err })\n", alias, i)
			}
		case "pulse_pool":
			pulse = true
			if len(client.Actions[pulseDispatchAction]) != 0 {
				pool = true
				fmt.Fprintf(&init, "dispatcher%d, closePool%d, err := %s.NewDispatcher(ctx, redisClient, pulseNamespace)\nif err != nil { return err }; closeDependencies = append(closeDependencies, pulseCleanup(closePool%d))\n%s = dispatcher%d\n",
					i, i, alias, i, field("Dispatcher", alias+".Dispatcher"), i)
			}
			if len(client.Actions[pulseProcessAction]) != 0 {
				pool = true
				fmt.Fprintf(&init, "var worker%d %s.JobHandler\n%s = func(handler %s.JobHandler) { worker%d = handler }\n",
					i, alias, field("RegisterWorker", "func("+alias+".JobHandler)"), alias, i)
				fmt.Fprintf(&prepare, "if worker%d == nil { return errors.New(%q) }\n", i, "the service must register a worker for "+client.Target)
				fmt.Fprintf(&prepare, "stopWorker%d, err := %s.StartWorker(ctx, redisClient, pulseNamespace, worker%d)\nif err != nil { return err }; stopWorkers = append(stopWorkers, pulseCleanup(stopWorker%d))\n", i, alias, i, i)
			}
		}
	}
	var pulseInit string
	if pulse {
		c.imports["redis"] = "github.com/redis/go-redis/v9"
		pulseInit = `redisAddress, pulseNamespace := os.Getenv("HIGHBAY_PULSE_ADDR"), os.Getenv("HIGHBAY_PULSE_NAMESPACE")
if redisAddress == "" || pulseNamespace == "" { return errors.New("Pulse requires HIGHBAY_PULSE_ADDR and HIGHBAY_PULSE_NAMESPACE") }
redisClient := redis.NewClient(&redis.Options{Addr: redisAddress, Password: os.Getenv("HIGHBAY_PULSE_PASSWORD"), Protocol: 2})
closeDependencies = append(closeDependencies, redisClient.Close)
`
	}
	if pool {
		pulseInit += fmt.Sprintf(`pulseCleanup := func(release func(context.Context) error) func() error {
	return func() error {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), %d*time.Second)
		defer cancel()
		return release(stop)
	}
}
`, c4PulseCloseGraceSeconds)
	}
	c.Init, c.Prepare, c.Workers = pulseInit+init.String(), prepare.String(), workers.String()
	return nil
}

// validateC4HTTPComposition checks constructor inputs the generated HTTP
// command cannot derive from service dependencies or inherited sockets.
func validateC4HTTPComposition(wire *httpcodegen.ServiceData) error {
	if len(wire.ConstructorDependencies) != 0 {
		return fmt.Errorf("the generated service command does not supply custom HTTP server constructor dependencies")
	}
	if len(wire.FileServers) != 0 {
		return fmt.Errorf("the generated service command does not supply HTTP file servers")
	}
	for _, endpoint := range wire.Endpoints {
		if endpoint.ServerWebSocket != nil {
			return fmt.Errorf("method %q uses a WebSocket, which the generated service command cannot configure", endpoint.Method.Name)
		}
	}
	return nil
}

// grpcServerArguments supplies default Goa handlers only for endpoint kinds
// declared by the service. The linked constructor omits unused kinds.
func grpcServerArguments(unary, streaming bool) string {
	var arguments string
	if unary {
		arguments += ", nil"
	}
	if streaming {
		arguments += ", nil"
	}
	return arguments
}

// serviceCommandImports gives each generated import a stable local name.
func serviceCommandImports(packages map[string]string) []*codegen.ImportSpec {
	var imports []*codegen.ImportSpec
	for _, alias := range slices.Sorted(maps.Keys(packages)) {
		value := packages[alias]
		if path.Base(value) == alias {
			imports = append(imports, codegen.SimpleImport(value))
		} else {
			imports = append(imports, codegen.NewImport(alias, value))
		}
	}
	return imports
}
