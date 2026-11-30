// This file is the only Studio adapter for Pulse metadata on Model relationships.
package designeval

import (
	"fmt"
	"maps"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"goa.design/model/mdl"
)

// readPulse records the typed stream and worker-pool contracts, reporting any
// draft payload type names that do not yet resolve against Goa.
func (c *studioCompiler) readPulse(layer evaluatedStoryLayer) {
	for _, stream := range layer.PulseStreams {
		c.streams[stream.Key] = stream
		for topic := range stream.Topics {
			c.out.Bindings.Operations[contractOperationKey("event", stream.Key, topic)] = true
			c.out.Structural.Streams[StreamSnapKey(stream.Key, topic)] = true
		}
	}
	for _, pool := range layer.PulsePools {
		c.pools[pool.Key] = pool
		for job := range pool.Jobs {
			c.out.Bindings.Operations[contractOperationKey("job", pool.Key, job)] = true
		}
	}
	for _, payload := range layer.UnresolvedPayloads {
		c.diagnostic("unresolved_key", payload.Key,
			fmt.Sprintf("Pulse contract %q refers to Goa type %q, which has not been declared.", payload.Key, payload.Type))
	}
}

// bindPulseRelation expands a stream or pool declaration onto the referenced
// contracts and saves the resulting client inventory under its owning service.
func (c *studioCompiler) bindPulseRelation(from studioNode, edge *mdl.Relationship, edgeKey string) bool {
	owner := c.services[from.service]
	if owner == nil {
		return false
	}
	override := edge.Properties["clientPackage"]
	for _, links := range []struct {
		published bool
		bindings  []*mdl.StreamTopics
	}{{true, edge.Publishes}, {false, edge.Subscribes}} {
		for _, link := range links.bindings {
			stream := c.streams[link.Stream]
			if stream == nil {
				c.diagnostic("unresolved_key", edgeKey,
					fmt.Sprintf("Model relationship %q names undeclared Pulse stream %q.", edgeKey, link.Stream))
				continue
			}
			topics := c.pulseOperations(edgeKey, stream.Key, link.Topics, stream.Topics)
			for _, topic := range topics {
				item := &genhighbay.StudioFlowStreamEventItem{StreamKey: stream.Key, Topic: topic}
				if links.published {
					c.addEdge(StreamEdgeLookupKey(from.key, stream.Key, topic), edgeKey)
					owner.Publishes = append(owner.Publishes, item)
				} else {
					owner.Subscribes = append(owner.Subscribes, item)
				}
			}
			if len(topics) > 0 {
				c.addClient(from.service, stream.Key, "pulse_stream", "pulse_stream", override, stream.Key, topics)
			}
		}
	}
	for _, links := range []struct {
		verb     string
		bindings []*mdl.PoolJobs
	}{{"disp", edge.Dispatches}, {"proc", edge.Processes}} {
		for _, link := range links.bindings {
			pool := c.pools[link.Pool]
			if pool == nil {
				c.diagnostic("unresolved_key", edgeKey,
					fmt.Sprintf("Model relationship %q names undeclared worker pool %q.", edgeKey, link.Pool))
				continue
			}
			jobs := c.pulseOperations(edgeKey, pool.Key, link.Jobs, pool.Jobs)
			for _, job := range jobs {
				c.addEdge(PoolEdgeLookupKey(links.verb, from.key, pool.Key, job), edgeKey)
				item := &genhighbay.StudioFlowPoolJobItem{PoolKey: pool.Key, JobType: job}
				if links.verb == "disp" {
					owner.Dispatches = append(owner.Dispatches, item)
				} else {
					owner.Processes = append(owner.Processes, item)
				}
			}
			if len(jobs) > 0 {
				c.addClient(from.service, pool.Key, "pulse_pool", "pulse_pool", override, pool.Key, jobs)
			}
		}
	}
	if len(owner.Publishes)+len(owner.Subscribes)+len(owner.Dispatches)+len(owner.Processes) > 0 &&
		!slices.Contains(owner.Transports, "pulse") {
		owner.Transports = append(owner.Transports, "pulse")
	}
	return len(edge.Publishes)+len(edge.Subscribes)+len(edge.Dispatches)+len(edge.Processes) > 0
}

// pulseOperations applies the Model contract that an empty topic or job list
// covers every declaration and reports each miss in an explicit list.
func (c *studioCompiler) pulseOperations(edge, key string, selected []string, declared map[string]string) []string {
	if len(selected) == 0 {
		return slices.Sorted(maps.Keys(declared))
	}
	var found []string
	for _, name := range selected {
		if _, ok := declared[name]; ok {
			found = append(found, name)
		} else {
			c.diagnostic("unresolved_key", edge,
				fmt.Sprintf("Model relationship %q refers to %q, which is not declared on Pulse contract %q.", edge, name, key))
		}
	}
	return found
}
