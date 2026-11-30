// This file collects the target's evaluated Goa and MCP transport contracts
// for the Studio rows and C4 relationship checks.
package designeval

// studioGoaSource compiles only for Studio evaluation, against the same Goa
// expressions as the generated files and existing agent tool catalog.
const studioGoaSource = `package main

import (
	"slices"
	"strings"

	mcpexpr "goa.design/goa-ai/expr/mcp"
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
		HTTPClientUnsupported bool
	}
)

func snapshotStudioServices(api *goaexpr.APIExpr) []studioService {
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
					if method.IsStreaming() && !endpoint.UsesSSE() {
						view.Methods[len(view.Methods)-1].HTTPClientUnsupported = true
					}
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
`
