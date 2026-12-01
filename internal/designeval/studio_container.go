// This file combines Model container facts, Story state ownership, and
// evaluated Goa/Pulse declarations for structural Decision checks.
package designeval

import (
	"encoding/json"
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// studioContainerFacts holds only the inputs hashed for one structural
// snapshot. It is built after Areas and transport contracts are resolved.
type studioContainerFacts struct {
	// Model is the fingerprint of the container's authored C4 attributes.
	Model string
	// AreaState is the state declared by each Area hosted in the container.
	AreaState map[string][]string
	// Service includes contract rows, agent policies and selected tools.
	Service *genhighbay.StudioServiceContractItem
	// Declarations holds the exact service, method, and Pulse payload schemas.
	Declarations map[string]string
	// Streams and Pools describe the stream retention and worker pool policies.
	Streams map[string]*genhighbay.StudioPulseStreamItem
	Pools   map[string]*genhighbay.StudioPulsePoolItem
}

// finishContainerSnapshots fingerprints the contracts that actually run
// inside each C4 container. Layout and Markdown do not participate.
func (c *studioCompiler) finishContainerSnapshots(services []evaluatedService) error {
	facts := make(map[string]*studioContainerFacts, len(c.out.Structural.Containers))
	for key, node := range c.out.Structural.Containers {
		facts[key] = &studioContainerFacts{Model: node.Fingerprint}
	}
	for _, area := range c.out.Areas {
		key := c.out.Bindings.AreaContainers[area.Key]
		if entry := facts[key]; entry != nil {
			if entry.AreaState == nil {
				entry.AreaState = make(map[string][]string)
			}
			entry.AreaState[area.Key] = area.OwnedState
		}
	}
	for _, declared := range services {
		key := c.out.Bindings.ServiceContainers[declared.ServiceKey]
		entry := facts[key]
		if entry == nil {
			continue
		}
		service := c.services[declared.ServiceKey]
		entry.Service = service
		entry.Declarations = make(map[string]string, len(declared.MethodKeys)+2)
		prefix := "Service:" + service.ServiceKey
		entry.Declarations[prefix] = c.out.Declarations[prefix]
		if genDecl := c.out.Declarations["ServiceGenerated:"+service.ServiceKey]; genDecl != "" {
			entry.Declarations["ServiceGenerated:"+service.ServiceKey] = genDecl
		}
		for _, name := range declared.MethodKeys {
			decl := prefix + "/Method:" + name
			entry.Declarations[decl] = c.out.Declarations[decl]
		}
		c.addContainerPulseFacts(entry, service)
	}
	for key, node := range c.out.Structural.Containers {
		entry := facts[key]
		if entry.Service != nil {
			node.HasAgent = len(entry.Service.Agents) > 0
			node.HasMCP = slices.Contains(entry.Service.Transports, "mcp")
		}
		data, err := json.Marshal(entry)
		if err != nil {
			return fmt.Errorf("fingerprint C4 container %q: %w", key, err)
		}
		node.Fingerprint = fingerprint(string(data))
		c.out.Structural.Containers[key] = node
	}
	return nil
}

// addContainerPulseFacts includes the contracts of the topics and jobs that
// the service declares it produces or consumes.
func (c *studioCompiler) addContainerPulseFacts(
	entry *studioContainerFacts, service *genhighbay.StudioServiceContractItem,
) {
	for _, events := range [][]*genhighbay.StudioFlowStreamEventItem{service.Publishes, service.Subscribes} {
		for _, event := range events {
			if entry.Streams == nil {
				entry.Streams = make(map[string]*genhighbay.StudioPulseStreamItem)
			}
			stream := c.streams[event.StreamKey]
			entry.Streams[event.StreamKey] = stream
			decl := "Type:" + stream.Topics[event.Topic]
			entry.Declarations[decl] = c.out.Declarations[decl]
		}
	}
	for _, jobs := range [][]*genhighbay.StudioFlowPoolJobItem{service.Dispatches, service.Processes} {
		for _, job := range jobs {
			if entry.Pools == nil {
				entry.Pools = make(map[string]*genhighbay.StudioPulsePoolItem)
			}
			pool := c.pools[job.PoolKey]
			entry.Pools[job.PoolKey] = pool
			decl := "Type:" + pool.Jobs[job.JobType]
			entry.Declarations[decl] = c.out.Declarations[decl]
		}
	}
}
