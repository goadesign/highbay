// This file collects the target's evaluated Goa and MCP transport contracts
// for the Studio rows and C4 relationship checks.
package designeval

// studioGoaSource compiles only for Studio evaluation, against the same Goa
// expressions as the generated files and existing agent tool catalog.
const studioGoaSource = `package main

import (
	"crypto/sha256"
	"fmt"
	"path"
	"slices"
	"strings"

	mcpexpr "goa.design/goa-ai/expr/mcp"
	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/codegen/generator"
	goaexpr "goa.design/goa/v3/expr"
)

type (
	studioService struct {
		ServiceKey, Title string
		Description *string
		Transports []string
		Methods []studioMethod
		MethodKeys []string
	}
	studioMethod struct {
		Name, Kind, DocSymbol string
		Description, PayloadSummary, ResultSummary *string
		Errors []string
		GoaMethod string
		HTTPClientBlocker string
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
				attachedMCP := goaexpr.Root.Services[len(authoredStudioServiceExprs):]
				mcpIdx := 0
				studioServicePkgs = make(map[string]studioServicePkg, len(authoredStudioServiceExprs))
				for _, svc := range authoredStudioServiceExprs {
					svcImp, _, err := servicePlan.ServicePackageImports(svc)
					if err != nil {
						return fmt.Errorf("resolve Studio service package for %q: %w", svc.Name, err)
					}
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

func snapshotStudioServices(api *goaexpr.APIExpr) []studioService {
	authoredStudioServiceExprs = slices.Clone(goaexpr.Root.Services)
	studioServicePkgs = nil
	services := make([]studioService, 0, len(goaexpr.Root.Services))
	for _, service := range goaexpr.Root.Services {
		name := service.Name
		view := studioService{
			ServiceKey: name, Title: name, Description: studioText(service.Description),
			Transports: []string{}, Methods: []studioMethod{},
		}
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
					}
					view.addTransport("http")
					view.addMethod(method, method.Name, method.Description, kind)
					view.Methods[len(view.Methods)-1].HTTPClientBlocker = c4HTTPClientBlocker(endpoint)
				}
			}
			if grpc != nil && grpc.Endpoint(method.Name) != nil {
				kind := "grpc"
				if method.IsStreaming() {
					kind = "grpc_stream"
				}
				view.addTransport("grpc")
				view.addMethod(method, method.Name, method.Description, kind)
			}
		}
		if mcp := mcpexpr.Root.GetMCP(service); mcp != nil {
			view.addTransport("mcp")
			for _, tool := range mcp.Tools {
				view.addMethod(tool.Method, tool.Name, tool.Description, "mcp_tool")
			}
			for _, resource := range mcp.Resources {
				view.addMethod(resource.Method, resource.Name, resource.Description, "mcp_resource")
			}
		}
		services = append(services, view)
	}
	return services
}

func (service *studioService) addTransport(name string) {
	if !slices.Contains(service.Transports, name) {
		service.Transports = append(service.Transports, name)
	}
}

func (service *studioService) addMethod(method *goaexpr.MethodExpr, name, description, kind string) {
	item := studioMethod{
		Name: name, Kind: kind, DocSymbol: "@method:" + service.ServiceKey + "." + name,
		Description: studioText(description), Errors: []string{},
	}
	if method != nil {
		item.GoaMethod = method.Name
		item.PayloadSummary = studioAttributeSummary(method.Payload)
		result := method.Result
		if method.IsResultStreaming() {
			result = method.StreamingResult
		}
		item.ResultSummary = studioAttributeSummary(result)
		for _, declared := range method.Errors {
			item.Errors = append(item.Errors, declared.Name)
		}
	}
	service.Methods = append(service.Methods, item)
}

func studioAttributeSummary(attribute *goaexpr.AttributeExpr) *string {
	if attribute == nil || attribute.Type == nil || attribute.Type == goaexpr.Empty {
		return nil
	}
	if object := goaexpr.AsObject(attribute.Type); object != nil {
		fields := make([]string, 0, len(*object))
		for _, field := range *object {
			fields = append(fields, field.Name)
		}
		return studioText(strings.Join(fields, ", "))
	}
	return studioText(attribute.Type.Name())
}

func studioText(value string) *string {
	if value == "" {
		return nil
	}
	return &value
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
