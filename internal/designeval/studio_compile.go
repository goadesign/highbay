// This file assembles Studio's evaluated service, Story, Pulse and Model rows.
// The compiler returns unresolved cross-references with the portion that evaluated.
package designeval

import (
	"crypto/sha256"
	"fmt"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"goa.design/goa-ai/codegen/naming"
)

type (
	// studioCompiler resolves declarations for one evaluated snapshot. Lookup
	// indexes are discarded once the typed Studio result has been assembled.
	studioCompiler struct {
		// out owns all the result rows published to Studio.
		out *SystemEvaluation
		// services indexes the service contract rows by their authored Goa name.
		services map[string]*genhighbay.StudioServiceContractItem
		// methods selects the exposure mounted for a named callable operation.
		methods map[studioMethodKey]evaluatedMethod
		// clients assigns a single transport and target to each service import path.
		clients map[string]studioClient
		// streams and pools resolve Pulse declarations in separate namespaces.
		streams map[string]*genhighbay.StudioPulseStreamItem
		pools   map[string]*genhighbay.StudioPulsePoolItem
	}

	// studioMethodKey names one callable exposure rather than the underlying
	// method, since one method may have both HTTP and gRPC endpoints.
	studioMethodKey struct {
		// service owns the name and operation identifies the remote callable.
		service, operation, transport string
	}

	// studioClient retains the declared transport while assigning package paths.
	studioClient struct {
		// transport identifies the executable protocol, even for an external client.
		transport string
		// item is the same row stored in the service's Studio contract.
		item *genhighbay.StudioClientPackageItem
	}
)

// compileStudio connects the compiler output to one Studio result. It reads
// Markdown through designdoc after building the inventory used by its anchors.
func compileStudio(out *SystemEvaluation, design evaluatedDesign, authored map[string]string) error {
	c := studioCompiler{
		out:      out,
		services: make(map[string]*genhighbay.StudioServiceContractItem, len(design.Services)),
		methods:  make(map[studioMethodKey]evaluatedMethod),
		clients:  make(map[string]studioClient),
		streams:  make(map[string]*genhighbay.StudioPulseStreamItem, len(out.PulseStreams)),
		pools:    make(map[string]*genhighbay.StudioPulsePoolItem, len(out.PulsePools)),
	}
	out.Bindings = CrossLayerBindings{
		AreaContainers:    map[string]string{},
		ServiceContainers: map[string]string{},
		Containers:        map[string]bool{},
		EdgeKeys:          map[string][]string{},
		Operations:        map[string]bool{},
	}
	out.Structural = StructuralSnapshot{
		Containers:     map[string]ContainerSnap{},
		Calls:          map[string]CallSnap{},
		Streams:        map[string]bool{},
		Confirmations:  map[string]bool{},
		AreaContainers: out.Bindings.AreaContainers,
	}
	c.readServices(design.Services)
	c.readPulse(design.StoryLayer)
	if err := c.bindModel(design.ModelJSON); err != nil {
		return err
	}
	c.bindStory()
	if err := c.finishContainerSnapshots(design.Services); err != nil {
		return err
	}
	c.bindDocs(authored)
	if len(out.Diagnostics) > 0 {
		out.Outcome = OutcomeSucceededWithDiagnostics
	}
	return nil
}

// optionalStudioText leaves genuinely unassigned fields absent on the wire.
func optionalStudioText(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// fingerprint binds one evaluated declaration without using a formatted
// Studio summary as a substitute for its contract.
func fingerprint(value string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
}

// readServices indexes evaluated methods and attaches the existing compiled
// agent/tool catalog to the service that owns each agent.
func (c *studioCompiler) readServices(services []evaluatedService) {
	for _, service := range services {
		item := &genhighbay.StudioServiceContractItem{
			ServiceKey: service.ServiceKey, Title: service.Title, Description: service.Description,
			Transports: service.Transports, AreaKeys: []string{}, OwnedState: []string{},
			Methods: []*genhighbay.StudioMethodSummaryItem{}, Agents: []*genhighbay.AgentPolicyItem{},
			AgentTools: []*genhighbay.ToolContractItem{}, Clients: []*genhighbay.StudioClientPackageItem{},
			Publishes: []*genhighbay.StudioFlowStreamEventItem{}, Subscribes: []*genhighbay.StudioFlowStreamEventItem{},
			Dispatches: []*genhighbay.StudioFlowPoolJobItem{}, Processes: []*genhighbay.StudioFlowPoolJobItem{},
		}
		for _, method := range service.Methods {
			transport, _, _ := strings.Cut(method.Kind, "_")
			key := studioMethodKey{service.ServiceKey, method.Name, transport}
			if method.Kind != "mcp_resource" {
				c.methods[key] = method
				c.out.Bindings.Operations[contractOperationKey("call", service.ServiceKey, method.Name)] = true
			}
			item.Methods = append(item.Methods, &method.StudioMethodSummaryItem)
		}
		for _, agent := range c.out.AgentPolicies {
			name, owns := strings.CutPrefix(agent.AgentID, "agent:"+service.ServiceKey+".")
			if !owns {
				continue
			}
			item.Agents = append(item.Agents, agent)
			catalogID := naming.Identifier(service.ServiceKey, name)
			for _, tool := range c.out.Tools {
				if strings.HasPrefix(tool.ID, catalogID+"/") {
					item.AgentTools = append(item.AgentTools, tool)
				}
			}
		}
		c.services[service.ServiceKey] = item
		c.out.ServiceContracts = append(c.out.ServiceContracts, item)
	}
}

// diagnostic records a resolvable cross-layer problem without discarding
// the pieces the Studio can already display.
func (c *studioCompiler) diagnostic(code, target, message string) *genhighbay.StudioDesignDiagnosticItem {
	item := &genhighbay.StudioDesignDiagnosticItem{
		Code: code, TargetKey: optionalStudioText(target), Message: message,
	}
	c.out.Diagnostics = append(c.out.Diagnostics, item)
	return item
}
