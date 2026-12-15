// This file collects the target's evaluated Goa and MCP transport contracts
// for the Studio rows and C4 relationship checks.
package designeval

import _ "embed"

// studioContractSource is compiled into the target evaluator as well as Highbay.
//
//go:embed studio_contract.go
var studioContractSource string

// workerAgentPackagesSource is also compiled into the Studio target program.
//
//go:embed c4_agent_packages.go
var workerAgentPackagesSource string

// studioGoaSource compiles only for Studio evaluation, against the same Goa
// expressions as the generated files and existing agent tool catalog.
const studioGoaSource = `package main

import (
	"crypto/sha256"
	"fmt"
	"path"
	"slices"
	"strings"

	codegenmcp "goa.design/goa-ai/codegen/mcp"
	mcpexpr "goa.design/goa-ai/expr/mcp"
	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/codegen/generator"
	goaexpr "goa.design/goa/v3/expr"
)

type (
	studioService struct {
		ServiceKey, Title string
		ContractImport string
		AgentImports []string
		Description *string
		Transports []string
		Methods []studioMethod
		Types []*studioNamedValue
		MethodKeys []string
		contract *studioContract
	}
	studioMethod struct {
		Name, Kind, ExposureKey, DocSymbol string
		Description *string
		Payload, Result, StreamingPayload, StreamingResult *studioValueShape
		Errors []studioErrorValue
		Access []studioAccess
		Wire *studioWire
		GoaMethod string
		HTTPClientBlocker string
		tool *mcpexpr.ToolExpr
	}
	studioServicePkg struct {
		pkg        string
		mcpPkg     string
		hasHTTP    bool
		hasGRPC    bool
		hasJSONRPC bool
	}
)

var (
	authoredStudioServiceExprs []*goaexpr.ServiceExpr
	authoredStudioServices     []studioService
	studioServicePkgs          map[string]studioServicePkg
)

func init() {
	generator.RegisterPluginLast("highbay_studio_packages", "gen", func() generator.Plugin {
		return generator.Plugin{
			Plan: func(plan *generator.Plan) error {
				if len(authoredStudioServiceExprs) == 0 {
					return nil
				}
				servicePlan := plan.Service(goaexpr.Root)
				agentImports, err := workerAgentPackages(plan, goaexpr.Root, authoredStudioServiceExprs)
				if err != nil {
					return err
				}
				attachedMCP := goaexpr.Root.Services[len(authoredStudioServiceExprs):]
				mcpIdx := 0
				studioServicePkgs = make(map[string]studioServicePkg, len(authoredStudioServiceExprs))
				for i, svc := range authoredStudioServiceExprs {
					svcImp, _, err := servicePlan.ServicePackageImports(svc)
					if err != nil {
						return fmt.Errorf("resolve Studio service package for %q: %w", svc.Name, err)
					}
					authoredStudioServices[i].ContractImport = svcImp.Path
					authoredStudioServices[i].AgentImports = agentImports[svc.Name]
					var mcpPkg string
					if mcpexpr.Root.GetMCP(svc) != nil {
						if mcpIdx >= len(attachedMCP) {
							return fmt.Errorf("missing prepared MCP service for %q", svc.Name)
						}
						mcpImp, _, err := servicePlan.ServicePackageImports(attachedMCP[mcpIdx])
						if err != nil {
							return fmt.Errorf("resolve Studio MCP service package for %q: %w", svc.Name, err)
						}
						mcpPkg = path.Base(mcpImp.Path)
						if err := preparedStudioMCP(&authoredStudioServices[i], attachedMCP[mcpIdx]); err != nil {
							return err
						}
						mcpIdx++
					}
					api := goaexpr.Root.API
					studioServicePkgs[svc.Name] = studioServicePkg{
						pkg:        path.Base(svcImp.Path),
						mcpPkg:     mcpPkg,
						hasHTTP:    api != nil && api.HTTP.Service(svc.Name) != nil,
						hasGRPC:    api != nil && api.GRPC.Service(svc.Name) != nil,
						hasJSONRPC: api != nil && api.JSONRPC.Service(svc.Name) != nil,
					}
				}
				return nil
			},
			Generate: func(_ *generator.Plan, files []*codegen.File) ([]*codegen.File, error) {
				return files, nil
			},
		}
	})
}

func snapshotStudioServices(api *goaexpr.APIExpr) ([]studioService, error) {
	authoredStudioServiceExprs = slices.Clone(goaexpr.Root.Services)
	studioServicePkgs = nil
	services := make([]studioService, 0, len(goaexpr.Root.Services))
	for _, service := range goaexpr.Root.Services {
		name := service.Name
		view := studioService{
			ServiceKey: name, Title: name, Description: studioText(service.Description),
			Transports: []string{}, Methods: []studioMethod{},
		}
		contract := &studioContract{named: make(map[string]*studioNamedValue)}
		view.contract = contract
		http := api.HTTP.Service(name)
		grpc := api.GRPC.Service(name)
		for _, method := range service.Methods {
			view.MethodKeys = append(view.MethodKeys, method.Name)
			if http != nil {
				if endpoint := http.Endpoint(method.Name); endpoint != nil {
					kind := "http"
					if endpoint.UsesSSE() {
						kind = "http_sse"
						view.addTransport("sse")
					} else if endpoint.UsesWebSocket() {
						kind = "http_websocket"
					}
					view.addTransport("http")
					item := contract.method(name, method, method.Name, method.Description, kind, endpoint.Requirements)
					item.Wire = contract.httpWire(endpoint)
					for _, declared := range endpoint.HTTPErrors {
						contract.addError(&item, method.Error(declared.Name))
					}
					item.HTTPClientBlocker = c4HTTPClientBlocker(endpoint)
					view.Methods = append(view.Methods, item)
				}
			}
			if grpc != nil {
				if endpoint := grpc.Endpoint(method.Name); endpoint != nil {
					kind := "grpc"
					if method.IsStreaming() {
						kind = "grpc_stream"
					}
					view.addTransport("grpc")
					item := contract.method(name, method, method.Name, method.Description, kind, endpoint.Requirements)
					item.Wire = contract.grpcWire(endpoint)
					for _, declared := range endpoint.GRPCErrors {
						contract.addError(&item, method.Error(declared.Name))
					}
					view.Methods = append(view.Methods, item)
				}
			}
		}
		if mcp := mcpexpr.Root.GetMCP(service); mcp != nil {
			view.addTransport("mcp")
			for _, tool := range mcp.Tools {
				item := contract.method(name, tool.Method, tool.Name, tool.Description, "mcp_tool", tool.Method.Requirements)
				item.tool = tool
				item.Wire.ProtocolMethod = studioText("tools/call")
				view.Methods = append(view.Methods, item)
			}
			for _, resource := range mcp.Resources {
				item := contract.method(name, resource.Method, resource.Name, resource.Description, "mcp_resource", resource.Method.Requirements)
				item.Wire.ProtocolMethod = studioText("resources/read")
				item.Wire.ResourceURI, item.Wire.ResourceMimeType = studioText(resource.URI), studioText(resource.MimeType)
				view.Methods = append(view.Methods, item)
			}
		}
		if contract.err != nil {
			return nil, fmt.Errorf("read Studio contract for %q: %w", name, contract.err)
		}
		view.Types = contract.types()
		services = append(services, view)
	}
	authoredStudioServices = services
	return services, nil
}

// preparedStudioMCP reads MCP tool arguments and results after Goa-AI removes
// route-bound values and credentials from the public tool arguments.
func preparedStudioMCP(view *studioService, service *goaexpr.ServiceExpr) error {
	transport := goaexpr.Root.API.JSONRPC.Service(service.Name)
	for i := range view.Methods {
		item := &view.Methods[i]
		if item.Wire.ProtocolMethod == nil {
			continue
		}
		endpoint := transport.Endpoint(*item.Wire.ProtocolMethod)
		if endpoint == nil {
			return fmt.Errorf("resolve Studio MCP method %q for %q", *item.Wire.ProtocolMethod, view.ServiceKey)
		}
		for _, route := range endpoint.Routes {
			for _, fullPath := range route.FullPaths() {
				item.Wire.Routes = append(item.Wire.Routes, studioRoute{Verb: route.Method, Path: fullPath})
			}
		}
		if item.tool != nil {
			shape, err := codegenmcp.ToolContract(item.tool)
			if err != nil {
				return err
			}
			item.Wire.Request = view.contract.value(shape.Arguments)
			if result := view.contract.value(shape.StructuredResult); result != nil {
				item.Wire.Responses = []studioWireResponse{{Fields: []studioWireField{}, Body: result}}
			}
		}
	}
	view.Types = view.contract.types()
	if view.contract.err != nil {
		return fmt.Errorf("read Studio MCP contract for %q: %w", view.ServiceKey, view.contract.err)
	}
	return nil
}

func (service *studioService) addTransport(name string) {
	if !slices.Contains(service.Transports, name) {
		service.Transports = append(service.Transports, name)
	}
}

func (c *studioContract) method(
	service string, method *goaexpr.MethodExpr, name, description, kind string, requirements []*goaexpr.SecurityExpr,
) studioMethod {
	item := studioMethod{
		Name: name, Kind: kind, ExposureKey: kind + "/" + name, DocSymbol: "@method:" + service + "." + name,
		Description: studioText(description), Errors: []studioErrorValue{},
		Access: studioAccessRequirements(requirements),
		Wire: &studioWire{RequestFields: []studioWireField{}, Responses: []studioWireResponse{}},
		GoaMethod: method.Name,
		Payload: c.value(method.Payload), Result: c.value(method.Result),
		StreamingPayload: c.value(method.StreamingPayload), StreamingResult: c.value(method.StreamingResult),
	}
	for _, declared := range method.Errors {
		c.addError(&item, declared)
	}
	return item
}

func (c *studioContract) addError(item *studioMethod, declared *goaexpr.ErrorExpr) {
	for _, existing := range item.Errors {
		if existing.Name == declared.Name {
			return
		}
	}
	item.Errors = append(item.Errors, studioErrorValue{
		Name: declared.Name, Description: studioText(declared.Description), Value: c.value(declared.AttributeExpr),
	})
}

func recordStudioServiceGenerated(out *output) {
	for _, svc := range out.Services {
		for _, m := range svc.Methods {
			if m.Name != "" && m.GoaMethod != "" && m.Name != m.GoaMethod {
				if out.Declarations == nil {
					out.Declarations = make(map[string]string)
				}
				out.Declarations["MCPMethodTarget:"+svc.ServiceKey+"/"+m.Name] = m.GoaMethod
			}
		}
	}
	if len(studioServicePkgs) == 0 || len(out.Declarations) == 0 {
		return
	}
	genKeys := make([]string, 0, len(out.Declarations))
	for k, v := range out.Declarations {
		if v != "" && strings.HasPrefix(k, "Generated:") {
			genKeys = append(genKeys, k)
		}
	}
	slices.Sort(genKeys)
	for svcName, info := range studioServicePkgs {
		var lines []string
		for _, k := range genKeys {
			rel := strings.TrimPrefix(k, "Generated:")
			if ownsGeneratedServicePath(rel, info) {
				lines = append(lines, rel+"="+out.Declarations[k])
			}
		}
		if len(lines) > 0 {
			sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
			out.Declarations["ServiceGenerated:"+svcName] = fmt.Sprintf("%x", sum)
		}
	}
}

func ownsGeneratedServicePath(rel string, info studioServicePkg) bool {
	if rest, ok := strings.CutPrefix(rel, "gen/"+info.pkg+"/"); ok {
		if (!strings.Contains(rest, "/") && strings.HasSuffix(rest, ".go")) ||
			strings.HasPrefix(rest, "views/") ||
			strings.HasPrefix(rest, "toolsets/") ||
			strings.HasPrefix(rest, "agents/") ||
			strings.HasPrefix(rest, "prompts/") ||
			strings.HasPrefix(rest, "completions/") ||
			strings.HasPrefix(rest, "registry/") {
			return true
		}
	}
	if info.hasHTTP {
		if (strings.HasPrefix(rel, "gen/http/"+info.pkg+"/server/") && rel != "gen/http/"+info.pkg+"/server/cli.go") ||
			strings.HasPrefix(rel, "gen/http/"+info.pkg+"/client/") {
			return true
		}
	}
	if info.hasGRPC {
		if rest, ok := strings.CutPrefix(rel, "gen/grpc/"+info.pkg+"/"); ok {
			if (strings.HasPrefix(rest, "server/") && rest != "server/cli.go") ||
				strings.HasPrefix(rest, "client/") ||
				strings.HasSuffix(rest, ".proto") {
				return true
			}
		}
	}
	if info.hasJSONRPC {
		if (strings.HasPrefix(rel, "gen/jsonrpc/"+info.pkg+"/server/") && rel != "gen/jsonrpc/"+info.pkg+"/server/cli.go") ||
			strings.HasPrefix(rel, "gen/jsonrpc/"+info.pkg+"/client/") {
			return true
		}
	}
	if info.mcpPkg != "" {
		if rest, ok := strings.CutPrefix(rel, "gen/"+info.mcpPkg+"/"); ok {
			if (!strings.Contains(rest, "/") && strings.HasSuffix(rest, ".go")) ||
				strings.HasPrefix(rest, "internal/") ||
				strings.HasPrefix(rest, "views/") {
				return true
			}
		}
		if (strings.HasPrefix(rel, "gen/jsonrpc/"+info.mcpPkg+"/server/") && rel != "gen/jsonrpc/"+info.mcpPkg+"/server/cli.go") ||
			strings.HasPrefix(rel, "gen/jsonrpc/"+info.mcpPkg+"/client/") {
			return true
		}
	}
	return false
}
`
