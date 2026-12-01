// This file routes Studio verification failures to the Builder slices and
// worker slots that owe repair, using only Builder-safe Report.ForBuilders()
// diagnostics plus agreed Story flow and C4/Pulse transitive service ownership,
// and reopens checked slices while preserving each Builder worktree's branch.
package controlplane

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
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

// studioFailedRepairTargets classifies a failed current verification run of an
// assembled Studio build using ONLY run.State.Kind, verify.Report.ForBuilders(),
// and agreed Story flow / C4 transitive service ownership (never raw holdout
// scenario names, evidence, or operator diagnostics). It returns the fixed
// wakeup notice kind, the service keys to reopen for repair, and the registered
// Builder slots to wake. Holdout-only failures always reopen every slice and
// wake every Builder slot identically so zero holdout detail or failing service
// leaks. Public failures narrow only when EVERY failed public scenario and
// independent check attributes cleanly; any non-assertion outcome (not_run or
// harness_error) or unattributed failure falls back to every slice and slot.
func studioFailedRepairTargets(
	saved buildFile, record storedChangeCard, run verifyrun.Run,
) (noticeKind string, targetServices []string, targetSlots []savedBuilderWorkerSlot) {
	noticeKind = NoticeVerificationRepair
	allServices := make([]string, 0, len(saved.Slices))
	for _, sl := range saved.Slices {
		if sl.ServiceKey != "" {
			allServices = append(allServices, sl.ServiceKey)
		}
	}
	targetServices = allServices
	targetSlots = saved.WorkerSlots

	if run.State.Kind == verifyrun.StateCompleted {
		builderView := run.State.Report.ForBuilders()
		var nonPassedHoldout, nonPassedPublic int
		for _, s := range builderView.Scenarios {
			if s.Outcome == verify.OutcomePassed {
				continue
			}
			if s.Holdout {
				nonPassedHoldout++
			} else {
				nonPassedPublic++
			}
		}
		// ForBuilders sets SuiteFailed whenever SuiteExit != 0 (including normal
		// ExitFailed == 1 scenario failures), so holdout-only detection checks
		// whether every non-passed scenario visible in BuilderReport is a holdout.
		if nonPassedHoldout > 0 && nonPassedPublic == 0 {
			noticeKind = NoticeVerificationHoldout
		} else if nonPassedPublic > 0 {
			if matchedSvcs, matchedSlots := matchPublicFailureTargets(saved, record, builderView); len(matchedSvcs) > 0 && len(matchedSlots) > 0 {
				targetServices = matchedSvcs
				targetSlots = matchedSlots
			}
		}
	}
	return noticeKind, targetServices, targetSlots
}

// studioRepairGeneration computes the stable unread-assignment generation for
// one Studio verification repair wakeup so pre-reopen and post-reopen reads
// emit the exact same generation digest and avoid duplicate sibling pings.
func studioRepairGeneration(saved buildFile, runID, noticeKind string, slot int) (string, error) {
	return assignmentGeneration(struct {
		BuildNumber    int
		AttemptID      string
		BaseGeneration int
		RunID          string
		NoticeKind     string
		Slot           int
	}{
		BuildNumber:    saved.Number,
		AttemptID:      saved.AttemptID,
		BaseGeneration: saved.BaseGeneration,
		RunID:          runID,
		NoticeKind:     noticeKind,
		Slot:           slot,
	})
}

// studioVerificationRepairUnread derives Builder wakeup generations for a
// failed current verification run of an assembled Studio build.
func studioVerificationRepairUnread(
	saved buildFile, record storedChangeCard, run verifyrun.Run,
) ([]AssignmentGeneration, error) {
	if !saved.StudioBuild || saved.TestWriterOnly || len(saved.WorkerSlots) == 0 || saved.AssembledCommit == "" {
		return nil, nil
	}
	noticeKind, _, targetSlots := studioFailedRepairTargets(saved, record, run)

	out := make([]AssignmentGeneration, 0, len(targetSlots))
	for _, ws := range targetSlots {
		if ws.Handle == "" {
			continue
		}
		gen, err := studioRepairGeneration(saved, run.Request.RunID, noticeKind, ws.Slot)
		if err != nil {
			return nil, err
		}
		out = append(out, AssignmentGeneration{
			Role:       "builder",
			Handle:     ws.Handle,
			Generation: gen,
			NoticeKind: noticeKind,
		})
	}
	return out, nil
}

// matchPublicFailureTargets attributes EVERY non-passed public scenario in
// report independently:
//   - OutcomeNotRun and OutcomeHarnessError always return (nil, nil) because a
//     crashing sibling service or failed artifact check can prevent unrelated
//     scenarios from running with path-free diagnostics.
//   - Known Story scenarios always include their full transitive service
//     membership unioned with any explicit services/<svc>/ path references so
//     caller paths never mask downstream Story participants and unpathed checks
//     stay covered by the owning flow's service closure.
//   - Unknown/non-Story scenarios (or inconclusive Story flows) narrow ONLY
//     when EVERY independent failed check and non-empty scenario error names at
//     least one slice via services/<svc>/; any unattributed check or error
//     returns (nil, nil) so the caller reopens and wakes every slice and slot.
//   - Whenever record carries the matching 4-layer SystemEvaluation, all
//     attributed services expand transitively across C4/Pulse serviceDeps so a
//     caller path on a non-Story scenario never strands a broken downstream slice.
func matchPublicFailureTargets(
	saved buildFile, record storedChangeCard, report verify.BuilderReport,
) ([]string, []savedBuilderWorkerSlot) {
	sliceServices := make(map[string]bool, len(saved.Slices))
	for _, sl := range saved.Slices {
		if sl.ServiceKey != "" {
			sliceServices[sl.ServiceKey] = true
		}
	}
	if len(sliceServices) == 0 {
		return nil, nil
	}

	var topo *studioServiceTopology
	if record.systemEval != nil && record.card != nil && record.card.RequestRevision == saved.RequestRevision {
		t := buildStudioServiceTopology(record.systemEval)
		topo = &t
	}
	scenarioServices := studioScenarioServices(saved, record, sliceServices, topo)
	matchedServices := make(map[string]bool)

	for _, s := range report.Scenarios {
		if s.Outcome == verify.OutcomePassed || s.Holdout {
			continue
		}
		if s.Outcome != verify.OutcomeFailed {
			return nil, nil
		}
		if flowSvcs := scenarioServices[s.ID]; len(flowSvcs) > 0 {
			for svc := range flowSvcs {
				matchedServices[svc] = true
			}
			for svc := range matchScenarioServicePaths(saved.Slices, s) {
				matchedServices[svc] = true
			}
			continue
		}
		attributed, ok := attributeUnmappedScenarioChecks(saved.Slices, s)
		if !ok {
			return nil, nil
		}
		for svc := range attributed {
			matchedServices[svc] = true
		}
	}
	if len(matchedServices) == 0 {
		return nil, nil
	}
	if topo != nil {
		matchedServices = expandTransitiveSliceServices(matchedServices, topo.serviceDeps, sliceServices)
	}

	validSlot := make(map[int]bool, len(saved.WorkerSlots))
	for _, ws := range saved.WorkerSlots {
		validSlot[ws.Slot] = true
	}
	matchedSlots := make(map[int]bool)
	var svcs []string
	allSlotsNeeded := false
	for _, sl := range saved.Slices {
		if !matchedServices[sl.ServiceKey] {
			continue
		}
		svcs = append(svcs, sl.ServiceKey)
		if validSlot[sl.WorkerSlot] {
			matchedSlots[sl.WorkerSlot] = true
		} else {
			allSlotsNeeded = true
		}
	}
	if len(svcs) == 0 {
		return nil, nil
	}
	if allSlotsNeeded || len(matchedSlots) == 0 {
		return svcs, saved.WorkerSlots
	}
	var slots []savedBuilderWorkerSlot
	for _, ws := range saved.WorkerSlots {
		if matchedSlots[ws.Slot] {
			slots = append(slots, ws)
		}
	}
	return svcs, slots
}

// attributeUnmappedScenarioChecks verifies that EVERY independent failure item
// in an unmapped public scenario (its non-empty Error, every failed check, or
// its ID when neither is present) names at least one slice service via
// services/<svc>/. It returns (nil, false) if any independent failure lacks
// explicit attribution.
func attributeUnmappedScenarioChecks(
	slices []sliceAssignment, s verify.BuilderScenario,
) (map[string]bool, bool) {
	out := make(map[string]bool)
	sawItem := false
	if s.Error != "" {
		sawItem = true
		matched := scanSliceServicePaths(slices, s.Error)
		if len(matched) == 0 {
			return nil, false
		}
		for svc := range matched {
			out[svc] = true
		}
	}
	for _, chk := range s.Checks {
		if chk.Passed {
			continue
		}
		sawItem = true
		matched := scanSliceServicePaths(slices, chk.Name, chk.Diagnostic)
		if len(matched) == 0 {
			return nil, false
		}
		for svc := range matched {
			out[svc] = true
		}
	}
	if !sawItem {
		matched := scanSliceServicePaths(slices, s.ID)
		if len(matched) == 0 {
			return nil, false
		}
		for svc := range matched {
			out[svc] = true
		}
	}
	return out, len(out) > 0
}

// matchScenarioServicePaths extracts every slice service key referenced via
// services/<svc>/ paths anywhere in one failed non-holdout scenario's public
// text.
func matchScenarioServicePaths(slices []sliceAssignment, s verify.BuilderScenario) map[string]bool {
	matched := scanSliceServicePaths(slices, s.ID, s.Error)
	for _, chk := range s.Checks {
		if chk.Passed {
			continue
		}
		for svc := range scanSliceServicePaths(slices, chk.Name, chk.Diagnostic) {
			matched[svc] = true
		}
	}
	return matched
}

// scanSliceServicePaths extracts slice service keys explicitly referenced via
// services/<svc>/ across texts.
func scanSliceServicePaths(slices []sliceAssignment, texts ...string) map[string]bool {
	matched := make(map[string]bool)
	for _, text := range texts {
		if text == "" {
			continue
		}
		for _, sl := range slices {
			if sl.ServiceKey != "" && strings.Contains(text, "services/"+sl.ServiceKey+"/") {
				matched[sl.ServiceKey] = true
			}
		}
	}
	return matched
}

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
// Flows with duplicate keys, empty steps, unresolved calls, unbound non-actor
// steps, or zero reachable slice services are omitted so unattributed failures
// safely fall back to waking every slice.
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
	flowsByKey := make(map[string]*genhighbay.StudioFlowItem, len(eval.Flows))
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
		if flow == nil || len(flow.Steps) == 0 {
			continue
		}
		seeds := make(map[string]bool)
		conclusive := true
		for _, step := range flow.Steps {
			if step == nil {
				conclusive = false
				break
			}
			stepBound := false
			if step.AreaKey != nil && *step.AreaKey != "" {
				containerKey := eval.Bindings.AreaContainers[*step.AreaKey]
				if containerKey == "" {
					conclusive = false
					break
				}
				stepBound = true
				if svc := topo.containerToService[containerKey]; svc != "" {
					seeds[svc] = true
				} else if topo.serviceKeys[containerKey] {
					seeds[containerKey] = true
				}
			}
			for _, call := range step.Calls {
				if call == nil || call.ServiceKey == "" {
					conclusive = false
					break
				}
				switch {
				case topo.serviceKeys[call.ServiceKey]:
					seeds[call.ServiceKey] = true
					stepBound = true
				case topo.containerToService[call.ServiceKey] != "":
					seeds[topo.containerToService[call.ServiceKey]] = true
					stepBound = true
				case sliceServices[call.ServiceKey]:
					seeds[call.ServiceKey] = true
					stepBound = true
				case eval.Bindings.Containers[call.ServiceKey]:
					stepBound = true
				default:
					// An unresolved call target makes the flow inconclusive even
					// if the step already has a bound Area.
					conclusive = false
				}
				if !conclusive {
					break
				}
			}
			if !conclusive {
				break
			}
			for _, pub := range step.Publishes {
				if pub == nil {
					continue
				}
				if subs := topo.streamSubscribers[pub.StreamKey+"\x00"+pub.Topic]; len(subs) > 0 {
					stepBound = true
					for _, subSvc := range subs {
						seeds[subSvc] = true
					}
				}
			}
			for _, disp := range step.Dispatches {
				if disp == nil {
					continue
				}
				if procs := topo.poolProcessors[disp.PoolKey+"\x00"+disp.JobType]; len(procs) > 0 {
					stepBound = true
					for _, procSvc := range procs {
						seeds[procSvc] = true
					}
				}
			}
			for _, proc := range step.Processes {
				if proc == nil {
					continue
				}
				if procs := topo.poolProcessors[proc.PoolKey+"\x00"+proc.JobType]; len(procs) > 0 {
					stepBound = true
					for _, procSvc := range procs {
						seeds[procSvc] = true
					}
				}
			}
			if !stepBound {
				// External actor initiation steps without an Area carry no
				// service ownership; any other unbound step makes the flow
				// inconclusive so repair safely wakes all slices.
				if (step.Kind == "trigger" || step.Kind == "start") && step.ActorKey != nil && *step.ActorKey != "" {
					continue
				}
				conclusive = false
				break
			}
		}
		if !conclusive || len(seeds) == 0 {
			continue
		}
		svcs := expandTransitiveSliceServices(seeds, topo.serviceDeps, sliceServices)
		if len(svcs) > 0 {
			out[sc.Scenario] = svcs
		}
	}
	return out
}

// checkedOutSliceServicesBySlot queries `git worktree list --porcelain` for
// the bound repository and maps each Builder slot (0..MaxParallelBuilders) to
// the slice service key currently checked out in its worktree for buildNumber.
// Returns nil when no workspace or Git repository is present.
func checkedOutSliceServicesBySlot(ctx context.Context, workspace string, buildNumber int) map[int]string {
	if workspace == "" {
		return nil
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, _, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return nil
	}
	out, err := runGitRead(work, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil
	}
	slotPaths := make(map[string]int, testwriter.MaxParallelBuilders+1)
	for slot := 0; slot <= testwriter.MaxParallelBuilders; slot++ {
		cand := filepath.Join(workspace, testwriter.BuilderSlotRole(slot).Folder)
		resolved, rErr := abspath.EvalMissing(cand)
		if rErr != nil {
			resolved = filepath.Clean(cand)
		}
		slotPaths[resolved] = slot
	}
	checkedOut := make(map[int]string)
	var curPath string
	for _, entry := range strings.Split(string(out), "\x00") {
		switch {
		case entry == "":
			curPath = ""
		case strings.HasPrefix(entry, "worktree "):
			wtPath, _ := strings.CutPrefix(entry, "worktree ")
			resolved, rErr := abspath.EvalMissing(wtPath)
			if rErr != nil {
				resolved = filepath.Clean(wtPath)
			}
			curPath = resolved
		case strings.HasPrefix(entry, "branch refs/heads/") && curPath != "":
			branchName, _ := strings.CutPrefix(entry, "branch refs/heads/")
			n, svc, ok := testwriter.ParseSliceBranch(branchName)
			if !ok || n != buildNumber {
				continue
			}
			if slot, match := slotPaths[curPath]; match {
				checkedOut[slot] = svc
			}
		}
	}
	return checkedOut
}

// latestCurrentStudioFailedRun scans all current verification runs for an
// assembled Studio build without holding c.mu during disk I/O, and returns the
// newest failed run ONLY when no current run is still running and no current
// run has passed (preserving "a later failed run never erases a pass"), and
// that run has not already reopened slices. Any runsDir read failure is
// recorded on an OpenTelemetry span and returned without filesystem paths so
// Builder MCP callers never learn private evaluator directories. Callers must
// NOT hold c.mu.
func (c *ControlPlane) latestCurrentStudioFailedRun(
	ctx context.Context, saved buildFile, record storedChangeCard, owner string,
) (*verifyrun.Run, error) {
	if !saved.StudioBuild || saved.TestWriterOnly || saved.AssembledCommit == "" || !allSlicesCheckedAt(saved) || c.runsDir == "" {
		return nil, nil
	}
	runs, err := verifyrun.List(c.runsDir, owner, saved.ChangeID)
	if err != nil {
		_, span := c.tracer("highbay/controlplane").Start(
			ctx,
			"highbay.controlplane.read_studio_failed_runs",
			trace.WithAttributes(attribute.String("highbay.change_id", saved.ChangeID)),
		)
		span.RecordError(err)
		span.SetStatus(codes.Error, "read Studio verification runs")
		span.End()
		return nil, errors.New("saved verification records could not be read")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var newestFailed *verifyrun.Run
	for _, run := range runs {
		if run.Request.Plan.RequestRevision != saved.RequestRevision ||
			run.Request.AcceptedAt.Before(saved.StartedAt) ||
			!c.verificationInputsCurrent(record, saved, true, run.Request) {
			continue
		}
		switch run.State.Kind {
		case verifyrun.StateRunning:
			return nil, nil
		case verifyrun.StateCompleted:
			if run.State.Report.Passed {
				return nil, nil
			}
			if newestFailed == nil {
				failed := run
				newestFailed = &failed
			}
		case verifyrun.StateNotCompleted:
			if newestFailed == nil {
				failed := run
				newestFailed = &failed
			}
		}
	}
	if newestFailed == nil || newestFailed.Request.RunID == saved.LastRepairedRunID {
		return nil, nil
	}
	return newestFailed, nil
}

// slotHasUnrepairedStudioFailure reports whether slot is targeted for repair
// by an unrepaired current failed verification run of an assembled Studio build.
// Callers must NOT hold c.mu.
func (c *ControlPlane) slotHasUnrepairedStudioFailure(
	ctx context.Context, saved buildFile, record storedChangeCard, owner string, slot int,
) (bool, error) {
	failed, err := c.latestCurrentStudioFailedRun(ctx, saved, record, owner)
	if err != nil || failed == nil {
		return false, err
	}
	_, _, targetSlots := studioFailedRepairTargets(saved, record, *failed)
	for _, ws := range targetSlots {
		if ws.Slot == slot {
			return true, nil
		}
	}
	return false, nil
}

// maybeReopenStudioSlicesForRepair transitions failing (or all, on holdout-only
// or unattributed public failure) checked Studio slices back to active/queued
// and clears AssembledCommit when a Builder reads its assignment after a failed
// current verification run, preserving every slice's existing branch commits
// and recording RepairNoticeKind on active reopened slices so sibling Builders
// still receive the exact repair/holdout notice while queued slices stay free
// to generate fresh wakeups. The caller supplies workspace while holding
// c.workspaceMu.RLock() (so this helper never recursively reacquires
// c.workspaceMu), and all Git / verifyrun.List disk I/O runs outside c.mu.Lock.
func (c *ControlPlane) maybeReopenStudioSlicesForRepair(
	ctx context.Context, principal Principal, changeID, workspace string,
) error {
	c.mu.RLock()
	owned, err := c.workerOwnedBuild(principal, changeID)
	var rec storedChangeCard
	var recFound bool
	if err == nil {
		rec, recFound, err = c.cards.load(owned.file.ChangeID)
	}
	c.mu.RUnlock()
	if err != nil || !recFound {
		return nil
	}
	if !owned.file.StudioBuild || owned.file.TestWriterOnly || owned.file.AssembledCommit == "" || !allSlicesCheckedAt(owned.file) {
		return nil
	}
	// Query real Git worktrees and verification runs outside c.mu so disk I/O
	// never blocks concurrent readers/writers, reading worktree state first and
	// verification runs right before the short lock-and-compare save.
	checkedOutBySlot := checkedOutSliceServicesBySlot(ctx, workspace, owned.file.Number)
	failed, err := c.latestCurrentStudioFailedRun(ctx, owned.file, rec, principal.ID)
	if err != nil || failed == nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found || saved.ChangeID != changeID || !saved.StudioBuild || saved.TestWriterOnly {
		return err
	}
	// Never mutate build.json for an already-dropped or unusable build.
	active, activeErr := c.activeBuildFound(saved, found)
	if activeErr != nil {
		return activeErr
	}
	if !active || !c.usableBuild(saved) {
		return nil
	}
	// Confirm the open build did not move, reopen, or change generation while
	// unlocked I/O ran, and verify the observed failed run is still current.
	if saved.Number != owned.file.Number ||
		!saved.StartedAt.Equal(owned.file.StartedAt) ||
		saved.AttemptID != owned.file.AttemptID ||
		saved.BaseGeneration != owned.file.BaseGeneration ||
		saved.AssembledCommit != owned.file.AssembledCommit ||
		saved.LastRepairedRunID == failed.Request.RunID ||
		!allSlicesCheckedAt(saved) {
		return nil
	}
	lockedRec, lockedFound, err := c.cards.load(saved.ChangeID)
	if err != nil || !lockedFound {
		return err
	}
	if !c.verificationInputsCurrent(lockedRec, saved, active, failed.Request) {
		return nil
	}
	noticeKind, targetServices, _ := studioFailedRepairTargets(saved, lockedRec, *failed)
	if len(targetServices) == 0 {
		return nil
	}
	reopenSet := make(map[string]bool, len(targetServices))
	for _, svc := range targetServices {
		reopenSet[svc] = true
	}
	// Identify each slot's currently checked-out slice BEFORE clearing
	// LastCheckAt: prefer authoritative Git worktree state from checkedOutBySlot,
	// falling back to most recently checked slice only when no worktree exists
	// on disk (such as synthetic unit tests).
	slotBusy := make(map[int]bool, len(saved.WorkerSlots))
	slotHandle := make(map[int]string, len(saved.WorkerSlots))
	currentCheckedIdx := make(map[int]int, len(saved.WorkerSlots))
	sliceIdxByService := make(map[string]int, len(saved.Slices))
	for i := range saved.Slices {
		sliceIdxByService[saved.Slices[i].ServiceKey] = i
	}
	for _, ws := range saved.WorkerSlots {
		slotHandle[ws.Slot] = ws.Handle
		currentCheckedIdx[ws.Slot] = -1
		if svc, ok := checkedOutBySlot[ws.Slot]; ok {
			if idx, exists := sliceIdxByService[svc]; exists {
				currentCheckedIdx[ws.Slot] = idx
			}
		}
	}
	for i := range saved.Slices {
		sl := saved.Slices[i]
		if sl.State != "checked" {
			continue
		}
		if _, valid := slotHandle[sl.WorkerSlot]; !valid {
			continue
		}
		if _, fromGit := checkedOutBySlot[sl.WorkerSlot]; fromGit {
			continue
		}
		cur := currentCheckedIdx[sl.WorkerSlot]
		if cur < 0 {
			currentCheckedIdx[sl.WorkerSlot] = i
			continue
		}
		prev := saved.Slices[cur]
		switch {
		case sl.LastCheckAt != nil && prev.LastCheckAt == nil:
			currentCheckedIdx[sl.WorkerSlot] = i
		case sl.LastCheckAt != nil && prev.LastCheckAt != nil && !sl.LastCheckAt.Before(*prev.LastCheckAt):
			currentCheckedIdx[sl.WorkerSlot] = i
		case sl.LastCheckAt == nil && prev.LastCheckAt == nil:
			currentCheckedIdx[sl.WorkerSlot] = i
		}
	}

	reopenSlice := func(sl *sliceAssignment, state string, slot int, handle, repairKind string) {
		sl.SliceCommit = ""
		sl.TreeDigest = ""
		sl.ProofDigest = ""
		sl.PendingBaseGen = nil
		sl.LastCheckPassed = nil
		sl.LastCheckAt = nil
		sl.BaseGeneration = saved.BaseGeneration
		sl.Read = false
		sl.RepairNoticeKind = repairKind
		sl.State = state
		sl.WorkerSlot = slot
		sl.WorkerHandle = handle
	}

	reopened := make([]bool, len(saved.Slices))
	// Pass 1: if a slot's currently checked-out slice is in reopenSet, keep it
	// assigned to that exact slot first so its worktree branch stays exclusive.
	for _, ws := range saved.WorkerSlots {
		idx := currentCheckedIdx[ws.Slot]
		if idx < 0 || !reopenSet[saved.Slices[idx].ServiceKey] {
			continue
		}
		reopenSlice(&saved.Slices[idx], "active", ws.Slot, ws.Handle, noticeKind)
		reopened[idx] = true
		slotBusy[ws.Slot] = true
	}
	// Pass 2: reopen remaining targeted slices, preferring their prior slot when
	// idle and otherwise placing them in "queued" with empty RepairNoticeKind so
	// claiming a queued slice later generates a fresh per-service wakeup digest.
	for i := range saved.Slices {
		if reopened[i] || !reopenSet[saved.Slices[i].ServiceKey] {
			continue
		}
		prevSlot := saved.Slices[i].WorkerSlot
		if h, valid := slotHandle[prevSlot]; valid && !slotBusy[prevSlot] {
			reopenSlice(&saved.Slices[i], "active", prevSlot, h, noticeKind)
			slotBusy[prevSlot] = true
		} else {
			reopenSlice(&saved.Slices[i], "queued", -1, "", "")
		}
		reopened[i] = true
	}
	// Pass 3: assign any remaining idle slots to still-queued reopened slices.
	for _, ws := range saved.WorkerSlots {
		if slotBusy[ws.Slot] {
			continue
		}
		for i := range saved.Slices {
			if saved.Slices[i].State == "queued" {
				saved.Slices[i].State = "active"
				saved.Slices[i].WorkerSlot = ws.Slot
				saved.Slices[i].WorkerHandle = ws.Handle
				saved.Slices[i].RepairNoticeKind = noticeKind
				slotBusy[ws.Slot] = true
				break
			}
		}
	}
	saved.AssembledCommit = ""
	saved.LastRepairedRunID = failed.Request.RunID
	return c.cards.saveOpenBuild(saved)
}
