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
		for _, topic := range slices.Sorted(maps.Keys(stream.Topics)) {
			c.out.Bindings.Operations[contractOperationKey("event", stream.Key, topic)] = true
			c.out.Structural.Streams[StreamSnapKey(stream.Key, topic)] = true
			c.checkPulsePayload(stream.Key+"."+topic, stream.Topics[topic])
		}
	}
	for _, pool := range layer.PulsePools {
		c.pools[pool.Key] = pool
		for _, job := range slices.Sorted(maps.Keys(pool.Jobs)) {
			c.out.Bindings.Operations[contractOperationKey("job", pool.Key, job)] = true
			c.checkPulsePayload(pool.Key+"."+job, pool.Jobs[job])
		}
	}
}

// checkPulsePayload reports a declared type that the evaluated draft cannot resolve yet.
func (c *studioCompiler) checkPulsePayload(key string, payload *genhighbay.StudioPulsePayload) {
	if payload.TypeKey == nil {
		c.diagnostic("unresolved_key", key,
			fmt.Sprintf("Pulse contract %q refers to Goa type %q, which has not been declared.", key, payload.TypeName))
	}
}

// bindPulseRelation resolves Model's typed Pulse relationships and records
// each operation in its owning service's summary and Story trace.
func (c *studioCompiler) bindPulseRelation(from studioNode, edge *mdl.Relationship, edgeKey string) bool {
	owner := c.services[from.service]
	if owner == nil {
		return false
	}
	uses := pulseUses(edge)
	override := edge.Properties["clientPackage"]
	for _, use := range uses {
		var declared map[string]*genhighbay.StudioPulsePayload
		var resource string
		if use.kind == "pulse_stream" {
			resource = "Pulse stream"
			if stream := c.streams[use.key]; stream != nil {
				declared = stream.Topics
			}
		} else {
			resource = "worker pool"
			if pool := c.pools[use.key]; pool != nil {
				declared = pool.Jobs
			}
		}
		if declared == nil {
			c.diagnostic("unresolved_key", edgeKey,
				fmt.Sprintf("Model relationship %q names undeclared %s %q.", edgeKey, resource, use.key))
			continue
		}
		ops, missing := resolvePulseOperations(use.operations, declared)
		for _, name := range missing {
			c.diagnostic("unresolved_key", edgeKey,
				fmt.Sprintf("Model relationship %q refers to %q, which is not declared on Pulse contract %q.", edgeKey, name, use.key))
		}
		for _, op := range ops {
			c.recordPulseAction(owner, from.key, edgeKey, use, op)
		}
		if len(ops) > 0 {
			c.addClient(from.service, use.key, use.kind, use.kind, override, use.key, use.action, ops)
		}
	}
	if len(owner.Publishes)+len(owner.Subscribes)+len(owner.Dispatches)+len(owner.Processes) > 0 &&
		!slices.Contains(owner.Transports, "pulse") {
		owner.Transports = append(owner.Transports, "pulse")
	}
	return len(uses) > 0
}

// recordPulseAction attaches the typed operation to its Model edge and owner.
func (c *studioCompiler) recordPulseAction(
	owner *genhighbay.StudioServiceContractItem, from, edge string, use studioPulseUse, op string,
) {
	switch use.action {
	case pulsePublishAction:
		c.addEdge(StreamEdgeLookupKey(from, use.key, op), edge)
		owner.Publishes = append(owner.Publishes, &genhighbay.StudioFlowStreamEventItem{StreamKey: use.key, Topic: op})
	case pulseSubscribeAction:
		owner.Subscribes = append(owner.Subscribes, &genhighbay.StudioFlowStreamEventItem{StreamKey: use.key, Topic: op})
	case pulseDispatchAction:
		c.addEdge(PoolEdgeLookupKey(use.action, from, use.key, op), edge)
		owner.Dispatches = append(owner.Dispatches, &genhighbay.StudioFlowPoolJobItem{PoolKey: use.key, JobType: op})
	case pulseProcessAction:
		c.addEdge(PoolEdgeLookupKey(use.action, from, use.key, op), edge)
		owner.Processes = append(owner.Processes, &genhighbay.StudioFlowPoolJobItem{PoolKey: use.key, JobType: op})
	}
}
