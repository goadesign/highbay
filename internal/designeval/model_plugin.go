// This file reads the evaluated Goa Model plugin configuration in the design
// program. Model's serialized containers carry the resolved service owners.
package designeval

// modelPluginSource contributes only for a design using the legacy plugin.
// Goa runs the plugin's own validation separately when it generates sources.
const modelPluginSource = `package main

import (
	"fmt"
	"slices"

	{{DIAGRAM_IMPORTS}}
	goaexpr "goa.design/goa/v3/expr"
	"goa.design/model/mdl"
	pluginexpr "goa.design/plugins/v3/model/expr"
)

// bindPluginModel resolves the plugin's explicit or formatted display names
// inside its selected system. Only a unique, compatible binding may add an
// owner to the same Model document that Studio and client generation use.
func bindPluginModel(design *mdl.Design) map[string]string {
	cfg := pluginexpr.Root
	diagramPackages := []string{ {{DIAGRAM_PACKAGES}} }
	if !slices.Contains(diagramPackages, cfg.ModelPkgPath) {
		return map[string]string{"diagram": fmt.Sprintf(
			"The Goa Model plugin names package %q. Highbay can bind services to a model in an importable package under diagram/.",
			cfg.ModelPkgPath,
		)}
	}
	if design == nil {
		return map[string]string{"diagram": fmt.Sprintf(
			"Model package %q did not register a C4 design.",
			cfg.ModelPkgPath,
		)}
	}

	// Model validates unique container names within each software system.
	containers := make(map[string]*mdl.Container)
	native := make(map[string][]*mdl.Container)
	for _, system := range design.Model.Systems {
		for _, container := range system.Containers {
			if system.Name == cfg.SystemName {
				containers[container.Name] = container
			}
			if container.ServiceName != "" {
				native[container.ServiceName] = append(native[container.ServiceName], container)
			}
		}
	}
	format := cfg.ContainerNameFormat
	if format == "" {
		format = pluginexpr.DefaultFormat
	}
	proposed := make(map[*mdl.Container][]string)
	diagnostics := make(map[string]string)
	for _, service := range goaexpr.Root.Services {
		name, explicit := cfg.ServiceContainer[service.Name]
		if explicit && name == "" {
			continue // ModelNone excludes the service from plugin binding.
		}
		if !explicit {
			name = fmt.Sprintf(format, service.Name)
		}
		container := containers[name]
		if container == nil {
			diagnostics[service.Name] = fmt.Sprintf(
				"The Goa Model plugin binds service %q to container %q in system %q. That container is missing from the evaluated diagram.",
				service.Name, name, cfg.SystemName,
			)
			continue
		}
		proposed[container] = append(proposed[container], service.Name)
	}
	for container, services := range proposed {
		for _, service := range services {
			owners := native[service]
			switch {
			case len(services) > 1:
				diagnostics[service] = fmt.Sprintf(
					"The Goa Model plugin assigns container %q in system %q to multiple services %q. Give each service its own container.",
					container.Name, cfg.SystemName, services,
				)
			case len(owners) > 0 && (len(owners) != 1 || owners[0] != container):
				diagnostics[service] = fmt.Sprintf(
					"The Goa Model plugin assigns service %q to %q in system %q. The diagram assigns that service to a different container. Choose one binding.",
					service, container.Name, cfg.SystemName,
				)
			case container.ServiceName != "" && container.ServiceName != service:
				diagnostics[service] = fmt.Sprintf(
					"The Goa Model plugin assigns %q to container %q in system %q, which already belongs to %q.",
					service, container.Name, cfg.SystemName, container.ServiceName,
				)
			default:
				container.ServiceName = service
			}
		}
	}
	return diagnostics
}
`
