// This file assembles Studio's evaluated service, Story, Pulse and Model rows.
// The compiler returns unresolved cross-references with the portion that evaluated.
package designeval

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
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
		services map[string]*genhighbay.StudioServiceContract
		// methods selects the exposure mounted for a named callable operation.
		methods map[studioMethodKey]*evaluatedMethod
		// clients assigns a single transport and target to each service import path.
		clients studioClients
		// systemNames maps each Model element key to its display name, for
		// client package naming diagnostics.
		systemNames map[string]string
		// invalidClientPackages coalesces per-target naming failures: a
		// derived or overridden package name that is not a Go identifier.
		invalidClientPackages map[string]*clientPackageFailure
		// clientPackageCollisions coalesces per colliding package name,
		// collecting every system that derives it.
		clientPackageCollisions map[string]*clientPackageFailure
		// streams and pools resolve Pulse declarations in separate namespaces.
		streams map[string]*genhighbay.StudioPulseStream
		pools   map[string]*genhighbay.StudioPulsePool
	}

	// studioMethodKey names one callable exposure rather than the underlying
	// method, since one method may have both HTTP and gRPC endpoints.
	studioMethodKey struct {
		// service owns the name and operation identifies the remote callable.
		service, operation, transport string
	}
)

// compileStudio connects the compiler output to one Studio result. It reads
// Markdown through designdoc after building the inventory used by its anchors.
func compileStudio(out *SystemEvaluation, design evaluatedDesign) error {
	c := studioCompiler{
		out:                     out,
		services:                make(map[string]*genhighbay.StudioServiceContract, len(design.Services)),
		methods:                 make(map[studioMethodKey]*evaluatedMethod),
		clients:                 make(studioClients),
		systemNames:             make(map[string]string),
		invalidClientPackages:   make(map[string]*clientPackageFailure),
		clientPackageCollisions: make(map[string]*clientPackageFailure),
		streams:                 make(map[string]*genhighbay.StudioPulseStream, len(out.PulseStreams)),
		pools:                   make(map[string]*genhighbay.StudioPulsePool, len(out.PulsePools)),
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
	for _, subject := range slices.Sorted(maps.Keys(design.ModelDiagnostics)) {
		c.diagnostic("unresolved_key", subject, design.ModelDiagnostics[subject])
	}
	if err := c.bindModel(design.ModelJSON, design.ModelDiagnostics); err != nil {
		return err
	}
	c.emitClientPackageDiagnostics()
	c.recordClientPackages()
	c.bindStory(design.StoryLayer.Flows)
	if err := c.finishContainerSnapshots(design.Services); err != nil {
		return err
	}
	c.bindDocs()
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
		item := &genhighbay.StudioServiceContract{
			ServiceKey: service.ServiceKey, Title: service.Title, Description: service.Description,
			Transports: service.Transports, AreaKeys: []string{}, OwnedState: []string{},
			Methods: []*genhighbay.StudioMethod{}, Types: service.Types, Agents: []*genhighbay.AgentPolicy{},
			AgentTools: []*genhighbay.ToolContract{}, Clients: []*genhighbay.StudioClientPackage{},
			Publishes: []*genhighbay.StudioFlowStreamEvent{}, Subscribes: []*genhighbay.StudioFlowStreamEvent{},
			Dispatches: []*genhighbay.StudioFlowPoolJob{}, Processes: []*genhighbay.StudioFlowPoolJob{},
		}
		for _, method := range service.Methods {
			method.Callers = []*genhighbay.StudioMethodCaller{}
			transport, _, _ := strings.Cut(method.Kind, "_")
			key := studioMethodKey{service.ServiceKey, method.Name, transport}
			if method.Kind != "mcp_resource" {
				c.methods[key] = &method
				c.out.Bindings.Operations[contractOperationKey("call", service.ServiceKey, method.Name)] = true
			}
			item.Methods = append(item.Methods, &method.StudioMethod)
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
func (c *studioCompiler) diagnostic(code, target, message string) *genhighbay.StudioDesignDiagnostic {
	item := &genhighbay.StudioDesignDiagnostic{
		Code: code, TargetKey: optionalStudioText(target), Message: message,
	}
	c.out.Diagnostics = append(c.out.Diagnostics, item)
	return item
}

// clientPackageFailure coalesces naming failures that share one cause:
// every caller of one badly named system, or every system deriving one
// colliding package name. The compiler publishes one diagnostic per entry.
type clientPackageFailure struct {
	// targets holds the Model keys involved, sorted.
	targets []string
	// pkg is the attempted package name, empty for an empty Prop override.
	pkg string
	// callers holds each service key whose relationship hit the failure.
	callers map[string]bool
}

// addTarget records one more Model key in the failure's system set, sorted.
func (f *clientPackageFailure) addTarget(target string) {
	if !slices.Contains(f.targets, target) {
		f.targets = append(f.targets, target)
		slices.Sort(f.targets)
	}
}

// recordClientPackageFailure coalesces one naming failure so evaluation
// emits a single diagnostic per system (or per colliding package group)
// instead of one per calling relationship. It reports false for a failure
// the registry does not own — one target used with two transports — whose
// caller emits it directly via emitClientPackageFailure.
func (c *studioCompiler) recordClientPackageFailure(failure *clientPackageNameError) bool {
	if failure.collision {
		if failure.target == failure.other {
			return false
		}
		entry := c.clientPackageCollisions[failure.pkg]
		if entry == nil {
			entry = &clientPackageFailure{pkg: failure.pkg, callers: make(map[string]bool)}
			c.clientPackageCollisions[failure.pkg] = entry
		}
		entry.addTarget(failure.target)
		entry.addTarget(failure.other)
		entry.callers[failure.caller] = true
		return true
	}
	entry := c.invalidClientPackages[failure.target]
	if entry == nil {
		entry = &clientPackageFailure{
			targets: []string{failure.target}, pkg: failure.pkg, callers: make(map[string]bool),
		}
		c.invalidClientPackages[failure.target] = entry
	}
	entry.callers[failure.caller] = true
	return true
}

// emitClientPackageFailure publishes one naming failure the registry does
// not own (one target used with two transports or kinds) directly, with the
// same structured fields, so no naming failure falls back to a
// per-relationship diagnostic carrying raw design-DSL instructions.
func (c *studioCompiler) emitClientPackageFailure(failure *clientPackageNameError) {
	targets := []string{failure.target}
	if failure.other != "" && failure.other != failure.target {
		targets = append(targets, failure.other)
	}
	naming := &genhighbay.ClientPackageNaming{
		SystemNames:     c.clientPackageSystemNames(targets),
		CallingServices: []string{failure.caller},
	}
	if failure.pkg != "" {
		naming.AttemptedPackage = &failure.pkg
	}
	diagnostic := c.diagnostic("client_package_name", failure.target, failure.message+".")
	diagnostic.ClientPackage = naming
}

// emitClientPackageDiagnostics publishes one client_package_name diagnostic
// per coalesced failure. Each diagnostic carries the system display names,
// calling services, and attempted package so every audience renders its own
// text from structured fields.
func (c *studioCompiler) emitClientPackageDiagnostics() {
	for _, target := range slices.Sorted(maps.Keys(c.invalidClientPackages)) {
		entry := c.invalidClientPackages[target]
		names := c.clientPackageSystemNames(entry.targets)
		callers := slices.Sorted(maps.Keys(entry.callers))
		var message string
		if entry.pkg == "" {
			message = fmt.Sprintf(
				"Prop(\"clientPackage\", \"...\") on the relationship from %s to %s needs a Go package name.",
				quotedNames(callers), quotedNames(names),
			)
		} else {
			message = fmt.Sprintf(
				"Use Prop(\"clientPackage\", \"package_name\") to give the client from %s to %s a valid Go package name: %q is not a valid Go identifier.",
				quotedNames(callers), quotedNames(names), entry.pkg,
			)
		}
		naming := &genhighbay.ClientPackageNaming{
			SystemNames: names, CallingServices: callers,
		}
		if entry.pkg != "" {
			naming.AttemptedPackage = &entry.pkg
		}
		diagnostic := c.diagnostic("client_package_name", target, message)
		diagnostic.ClientPackage = naming
	}
	for _, pkg := range slices.Sorted(maps.Keys(c.clientPackageCollisions)) {
		entry := c.clientPackageCollisions[pkg]
		names := c.clientPackageSystemNames(entry.targets)
		callers := slices.Sorted(maps.Keys(entry.callers))
		message := fmt.Sprintf(
			"Client package %q names %s (called by %s). Rename one system or set Prop(\"clientPackage\", \"...\") on one relationship.",
			entry.pkg, quotedNames(names), quotedNames(callers),
		)
		naming := &genhighbay.ClientPackageNaming{
			SystemNames: names, CallingServices: callers, AttemptedPackage: &entry.pkg,
		}
		diagnostic := c.diagnostic("client_package_name", entry.targets[0], message)
		diagnostic.ClientPackage = naming
	}
}

// clientPackageSystemNames resolves Model keys to display names, sorted so
// people and tests read a stable list.
func (c *studioCompiler) clientPackageSystemNames(targets []string) []string {
	names := make([]string, 0, len(targets))
	for _, target := range targets {
		names = append(names, c.systemNames[target])
	}
	slices.Sort(names)
	return names
}

// quotedNames renders values as a quoted, comma-separated list for messages.
func quotedNames(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = fmt.Sprintf("%q", value)
	}
	return strings.Join(quoted, ", ")
}
