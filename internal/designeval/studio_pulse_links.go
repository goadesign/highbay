// This file translates Model relationship metadata into Pulse operations for
// both the Studio preview and its Go client generator.
package designeval

import (
	"maps"
	"slices"

	"goa.design/model/mdl"
)

// studioPulseUse names one direction on a typed stream or worker pool.
type studioPulseUse struct {
	// kind selects a stream or pool and action selects its direction.
	kind, action string
	// key identifies the declared Pulse resource.
	key string
	// operations selects topics or job types, or all when no names are listed.
	operations []string
}

// C4 generators and the Studio trace bind each Pulse action with this key.
const (
	pulsePublishAction   = "publish"
	pulseSubscribeAction = "subscribe"
	pulseDispatchAction  = "disp"
	pulseProcessAction   = "proc"
)

// pulseUses separates Model's four relationship verbs from the interpreters
// that bind those verbs to typed topics and jobs.
func pulseUses(edge *mdl.Relationship) []studioPulseUse {
	var uses []studioPulseUse
	for _, event := range edge.Publishes {
		uses = append(uses, studioPulseUse{"pulse_stream", pulsePublishAction, event.Stream, event.Topics})
	}
	for _, event := range edge.Subscribes {
		uses = append(uses, studioPulseUse{"pulse_stream", pulseSubscribeAction, event.Stream, event.Topics})
	}
	for _, job := range edge.Dispatches {
		uses = append(uses, studioPulseUse{"pulse_pool", pulseDispatchAction, job.Pool, job.Jobs})
	}
	for _, job := range edge.Processes {
		uses = append(uses, studioPulseUse{"pulse_pool", pulseProcessAction, job.Pool, job.Jobs})
	}
	return uses
}

// resolvePulseOperations applies Model's rule that an empty selection covers
// every declaration. An explicit list reports each absent name.
func resolvePulseOperations[V any](selected []string, declared map[string]V) (found, missing []string) {
	if len(selected) == 0 {
		return slices.Sorted(maps.Keys(declared)), nil
	}
	for _, name := range selected {
		if _, ok := declared[name]; ok {
			found = append(found, name)
		} else {
			missing = append(missing, name)
		}
	}
	return found, missing
}
