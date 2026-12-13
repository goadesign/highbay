// This file derives directed Studio service dependency topology and conclusive
// per-Story scenario service closures from an agreed 4-layer SystemEvaluation
// so public verification failures attribute cleanly to owning Builder slices.
package controlplane

import (
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

type (
	// studioServiceTopology holds the resolved service, container, Pulse, and
	// directed dependency maps derived from an agreed 4-layer SystemEvaluation.
	studioServiceTopology struct {
		// serviceKeys records declared Goa service keys.
		serviceKeys map[string]bool
		// containerToService maps C4 Container keys to their owning Goa ServiceKey.
		containerToService map[string]string
		// streamSubscribers maps "<stream>\x00<topic>" to subscribing ServiceKeys.
		streamSubscribers map[string][]string
		// poolProcessors maps "<pool>\x00<job>" to processing ServiceKeys.
		poolProcessors map[string][]string
		// serviceDeps maps each caller ServiceKey to its direct downstream ServiceKeys.
		serviceDeps map[string]map[string]bool
	}
)

// buildStudioServiceTopology derives service, container, Pulse consumer, and
// directed service-to-service dependency maps from eval.ServiceContracts.
func buildStudioServiceTopology(eval *designeval.SystemEvaluation) studioServiceTopology {
	topo := studioServiceTopology{
		serviceKeys:        make(map[string]bool, len(eval.ServiceContracts)),
		containerToService: make(map[string]string, len(eval.ServiceContracts)),
		streamSubscribers:  make(map[string][]string),
		poolProcessors:     make(map[string][]string),
		serviceDeps:        make(map[string]map[string]bool, len(eval.ServiceContracts)),
	}
	for _, sc := range eval.ServiceContracts {
		if sc == nil || sc.ServiceKey == "" {
			continue
		}
		topo.serviceKeys[sc.ServiceKey] = true
		if sc.ContainerKey != nil && *sc.ContainerKey != "" {
			topo.containerToService[*sc.ContainerKey] = sc.ServiceKey
		}
		for _, sub := range sc.Subscribes {
			if sub == nil {
				continue
			}
			key := sub.StreamKey + "\x00" + sub.Topic
			topo.streamSubscribers[key] = append(topo.streamSubscribers[key], sc.ServiceKey)
		}
		for _, proc := range sc.Processes {
			if proc == nil {
				continue
			}
			key := proc.PoolKey + "\x00" + proc.JobType
			topo.poolProcessors[key] = append(topo.poolProcessors[key], sc.ServiceKey)
		}
	}
	addDep := func(from, to string) {
		if from == "" || to == "" || from == to {
			return
		}
		if topo.serviceDeps[from] == nil {
			topo.serviceDeps[from] = make(map[string]bool)
		}
		topo.serviceDeps[from][to] = true
	}
	for _, sc := range eval.ServiceContracts {
		if sc == nil || sc.ServiceKey == "" {
			continue
		}
		for _, cli := range sc.Clients {
			if cli == nil || cli.TargetKey == "" {
				continue
			}
			// Pulse and external clients are resolved through Pulse streams/pools
			// or external contracts, never aliased into the container namespace.
			if cli.Kind == "pulse_stream" || cli.Kind == "pulse_pool" || cli.Kind == "external" {
				continue
			}
			if target := topo.containerToService[cli.TargetKey]; target != "" {
				addDep(sc.ServiceKey, target)
			} else if topo.serviceKeys[cli.TargetKey] {
				addDep(sc.ServiceKey, cli.TargetKey)
			}
		}
		for _, pub := range sc.Publishes {
			if pub == nil {
				continue
			}
			for _, subSvc := range topo.streamSubscribers[pub.StreamKey+"\x00"+pub.Topic] {
				addDep(sc.ServiceKey, subSvc)
			}
		}
		for _, disp := range sc.Dispatches {
			if disp == nil {
				continue
			}
			for _, procSvc := range topo.poolProcessors[disp.PoolKey+"\x00"+disp.JobType] {
				addDep(sc.ServiceKey, procSvc)
			}
		}
	}
	return topo
}

// expandTransitiveSliceServices returns the full transitive closure of seeds
// over serviceDeps intersected with active sliceServices.
func expandTransitiveSliceServices(
	seeds map[string]bool,
	serviceDeps map[string]map[string]bool,
	sliceServices map[string]bool,
) map[string]bool {
	visited := make(map[string]bool, len(seeds))
	queue := make([]string, 0, len(seeds))
	for svc := range seeds {
		visited[svc] = true
		queue = append(queue, svc)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for dep := range serviceDeps[cur] {
			if !visited[dep] {
				visited[dep] = true
				queue = append(queue, dep)
			}
		}
	}
	out := make(map[string]bool, len(visited))
	for svc := range visited {
		if sliceServices[svc] {
			out[svc] = true
		}
	}
	return out
}

// studioScenarioServices maps each generated Story scenario identifier to the
// conclusive transitive closure of active build slice services reachable from
// its owning Story flow (via step Areas, ServiceKey or ContainerKey Calls,
// C4 client dependencies on ServiceContracts, and Pulse stream/pool hops).
// Flows with duplicate keys, empty steps, unresolved calls or pool jobs,
// unbound non-actor steps, or zero reachable slice services are omitted so
// unattributed failures safely fall back to waking every slice.
func studioScenarioServices(
	saved buildFile,
	record storedChangeCard,
	sliceServices map[string]bool,
	topo *studioServiceTopology,
) map[string]map[string]bool {
	if topo == nil || record.systemEval == nil {
		return nil
	}
	scenarios, _, err := designeval.StoryScenarios(saved.Stories)
	if err != nil || len(scenarios) == 0 {
		return nil
	}
	eval := record.systemEval
	flowsByKey := make(map[string]*genhighbay.StudioFlow, len(eval.Flows))
	duplicateFlow := make(map[string]bool)
	for _, flow := range eval.Flows {
		if flow == nil || flow.Key == "" {
			continue
		}
		if _, exists := flowsByKey[flow.Key]; exists {
			duplicateFlow[flow.Key] = true
			continue
		}
		flowsByKey[flow.Key] = flow
	}

	out := make(map[string]map[string]bool, len(scenarios))
	for _, sc := range scenarios {
		if duplicateFlow[sc.Key] {
			continue
		}
		flow := flowsByKey[sc.Key]
		if flow == nil {
			continue
		}
		svcs := studioFlowServices(flow, eval, topo, sliceServices)
		if len(svcs) > 0 {
			out[sc.Scenario] = svcs
		}
	}
	return out
}

// studioFlowServices derives the services a Flow invokes or reaches through
// downstream calls. An unresolved step cannot establish service scope.
func studioFlowServices(
	flow *genhighbay.StudioFlow,
	eval *designeval.SystemEvaluation,
	topo *studioServiceTopology,
	services map[string]bool,
) map[string]bool {
	seeds := make(map[string]bool)
	for _, step := range flow.Steps {
		if !resolveStudioStepSeeds(step, eval, topo, services, seeds) {
			return nil
		}
	}
	return expandTransitiveSliceServices(seeds, topo.serviceDeps, services)
}

// resolveStudioStepSeeds records every service key owned or reached by one
// Story flow step into seeds. It returns false when any declared Area, Call,
// Publish, Dispatch, Process, or non-actor step fails to resolve so the caller
// falls back to waking all slices.
func resolveStudioStepSeeds(
	step *genhighbay.StudioFlowStep,
	eval *designeval.SystemEvaluation,
	topo *studioServiceTopology,
	sliceServices map[string]bool,
	seeds map[string]bool,
) bool {
	if step == nil {
		return false
	}
	stepBound := false
	if step.AreaKey != nil && *step.AreaKey != "" {
		containerKey := eval.Bindings.AreaContainers[*step.AreaKey]
		if !resolveStudioTargetKey(containerKey, true, eval, topo, sliceServices, seeds) {
			return false
		}
		stepBound = true
	}
	for _, call := range step.Calls {
		if call == nil || !resolveStudioTargetKey(call.ServiceKey, false, eval, topo, sliceServices, seeds) {
			return false
		}
		stepBound = true
	}
	for _, pub := range step.Publishes {
		if pub == nil || pub.StreamKey == "" || pub.Topic == "" {
			return false
		}
		if subs := topo.streamSubscribers[pub.StreamKey+"\x00"+pub.Topic]; len(subs) > 0 {
			stepBound = true
			for _, subSvc := range subs {
				seeds[subSvc] = true
			}
		}
	}
	for _, disp := range step.Dispatches {
		if disp == nil || !resolveStudioPoolStep(topo, disp.PoolKey, disp.JobType, seeds) {
			return false
		}
		stepBound = true
	}
	for _, proc := range step.Processes {
		if proc == nil || !resolveStudioPoolStep(topo, proc.PoolKey, proc.JobType, seeds) {
			return false
		}
		stepBound = true
	}
	if !stepBound {
		return (step.Kind == "trigger" || step.Kind == "start") && step.ActorKey != nil && *step.ActorKey != ""
	}
	return true
}

// resolveStudioTargetKey resolves one container or service key into seeds when
// it maps to a Goa service or active slice, accepting known non-service C4
// containers and returning false for empty or unknown keys.
func resolveStudioTargetKey(
	key string,
	preferContainer bool,
	eval *designeval.SystemEvaluation,
	topo *studioServiceTopology,
	sliceServices map[string]bool,
	seeds map[string]bool,
) bool {
	if key == "" {
		return false
	}
	if preferContainer {
		if svc := topo.containerToService[key]; svc != "" {
			seeds[svc] = true
			return true
		}
		if topo.serviceKeys[key] || sliceServices[key] {
			seeds[key] = true
			return true
		}
	} else {
		if topo.serviceKeys[key] {
			seeds[key] = true
			return true
		}
		if svc := topo.containerToService[key]; svc != "" {
			seeds[svc] = true
			return true
		}
		if sliceServices[key] {
			seeds[key] = true
			return true
		}
	}
	return eval.Bindings.Containers[key]
}

// resolveStudioPoolStep resolves a Pulse worker-pool step reference into its
// processing ServiceKeys in seeds. It returns false when poolKey/jobType is
// empty or no ServiceContract processes that pool job so the caller fails closed.
func resolveStudioPoolStep(
	topo *studioServiceTopology, poolKey, jobType string, seeds map[string]bool,
) bool {
	if poolKey == "" || jobType == "" {
		return false
	}
	procs := topo.poolProcessors[poolKey+"\x00"+jobType]
	if len(procs) == 0 {
		return false
	}
	for _, procSvc := range procs {
		seeds[procSvc] = true
	}
	return true
}
