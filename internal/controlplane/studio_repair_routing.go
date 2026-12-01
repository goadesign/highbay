// This file routes Studio verification failures to the Builder slices and
// worker slots that owe repair, using only Builder-safe Report.ForBuilders()
// diagnostics plus agreed Story flow service ownership, and reopens checked
// slices while preserving each Builder worktree's checked-out branch.
package controlplane

import (
	"context"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// studioFailedRepairTargets classifies a failed current verification run of an
// assembled Studio build using ONLY run.State.Kind, verify.Report.ForBuilders(),
// and agreed Story flow service ownership (never raw holdout scenario names,
// evidence, or operator diagnostics). It returns the fixed wakeup notice kind,
// the service keys to reopen for repair, and the registered Builder slots to
// wake. Holdout-only failures always reopen every slice and wake every Builder
// slot identically so zero holdout detail or failing service leaks. Public
// failures narrow only when EVERY failed public scenario attributes cleanly;
// any unattributed failed public scenario falls back to reopening every slice
// and waking every Builder slot.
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

// matchPublicFailureTargets attributes EVERY failed non-holdout scenario in
// report independently: first by explicit services/<svc>/ path references in
// that scenario's public diagnostics, then by conclusive Story flow service
// ownership when record carries the matching 4-layer SystemEvaluation. If ANY
// failed public scenario cannot be attributed to at least one slice service, it
// returns (nil, nil) so the caller reopens and wakes every slice and slot.
func matchPublicFailureTargets(
	saved buildFile, record storedChangeCard, report verify.BuilderReport,
) ([]string, []savedBuilderWorkerSlot) {
	scenarioServices := studioScenarioServices(saved, record)
	matchedServices := make(map[string]bool)

	for _, s := range report.Scenarios {
		if s.Outcome == verify.OutcomePassed || s.Holdout {
			continue
		}
		scenarioMatched := matchScenarioServicePaths(saved.Slices, s)
		if len(scenarioMatched) == 0 {
			scenarioMatched = scenarioServices[s.ID]
		}
		if len(scenarioMatched) == 0 {
			// At least one failed public scenario has neither path evidence nor
			// conclusive Story flow ownership; fall back to waking every slice.
			return nil, nil
		}
		for svc := range scenarioMatched {
			matchedServices[svc] = true
		}
	}
	if len(matchedServices) == 0 {
		return nil, nil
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

// matchScenarioServicePaths extracts slice service keys explicitly referenced
// via services/<svc>/ paths in one failed non-holdout scenario's public text.
func matchScenarioServicePaths(slices []sliceAssignment, s verify.BuilderScenario) map[string]bool {
	matched := make(map[string]bool)
	scanText := func(text string) {
		if text == "" {
			return
		}
		for _, sl := range slices {
			if sl.ServiceKey != "" && strings.Contains(text, "services/"+sl.ServiceKey+"/") {
				matched[sl.ServiceKey] = true
			}
		}
	}
	scanText(s.ID)
	scanText(s.Error)
	for _, chk := range s.Checks {
		if chk.Passed {
			continue
		}
		scanText(chk.Name)
		scanText(chk.Diagnostic)
	}
	return matched
}

// studioScenarioServices maps each generated Story scenario identifier to the
// conclusive set of active build slice services participating in its owning
// Story flow. Flows with duplicate keys, empty steps, unbound non-actor steps,
// or no slice service participation are omitted so unattributed failures safely
// fall back to waking every slice.
func studioScenarioServices(saved buildFile, record storedChangeCard) map[string]map[string]bool {
	if record.systemEval == nil || record.card == nil || record.card.RequestRevision != saved.RequestRevision {
		return nil
	}
	scenarios, _, err := designeval.StoryScenarios(saved.Stories)
	if err != nil || len(scenarios) == 0 {
		return nil
	}
	sliceServices := make(map[string]bool, len(saved.Slices))
	for _, sl := range saved.Slices {
		if sl.ServiceKey != "" {
			sliceServices[sl.ServiceKey] = true
		}
	}
	if len(sliceServices) == 0 {
		return nil
	}

	eval := record.systemEval
	containerToService := make(map[string]string, len(eval.ServiceContracts))
	streamSubscribers := make(map[string][]string)
	poolProcessors := make(map[string][]string)
	for _, sc := range eval.ServiceContracts {
		if sc.ServiceKey == "" {
			continue
		}
		if sc.ContainerKey != nil && *sc.ContainerKey != "" {
			containerToService[*sc.ContainerKey] = sc.ServiceKey
		}
		if _, exists := containerToService[sc.ServiceKey]; !exists {
			containerToService[sc.ServiceKey] = sc.ServiceKey
		}
		for _, sub := range sc.Subscribes {
			key := sub.StreamKey + "\x00" + sub.Topic
			streamSubscribers[key] = append(streamSubscribers[key], sc.ServiceKey)
		}
		for _, proc := range sc.Processes {
			key := proc.PoolKey + "\x00" + proc.JobType
			poolProcessors[key] = append(poolProcessors[key], sc.ServiceKey)
		}
	}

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
		svcs := make(map[string]bool)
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
				if svc := containerToService[containerKey]; sliceServices[svc] {
					svcs[svc] = true
				}
			}
			for _, call := range step.Calls {
				if call == nil || call.ServiceKey == "" {
					continue
				}
				stepBound = true
				if sliceServices[call.ServiceKey] {
					svcs[call.ServiceKey] = true
				}
			}
			for _, pub := range step.Publishes {
				if pub == nil {
					continue
				}
				stepBound = true
				for _, subSvc := range streamSubscribers[pub.StreamKey+"\x00"+pub.Topic] {
					if sliceServices[subSvc] {
						svcs[subSvc] = true
					}
				}
			}
			for _, disp := range step.Dispatches {
				if disp == nil {
					continue
				}
				stepBound = true
				for _, procSvc := range poolProcessors[disp.PoolKey+"\x00"+disp.JobType] {
					if sliceServices[procSvc] {
						svcs[procSvc] = true
					}
				}
			}
			for _, proc := range step.Processes {
				if proc == nil {
					continue
				}
				stepBound = true
				for _, procSvc := range poolProcessors[proc.PoolKey+"\x00"+proc.JobType] {
					if sliceServices[procSvc] {
						svcs[procSvc] = true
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
		if conclusive && len(svcs) > 0 {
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
// assembled Studio build and returns the newest failed run ONLY when no
// current run is still running and no current run has passed (preserving
// "a later failed run never erases a pass"), and that run has not already
// reopened slices.
func (c *ControlPlane) latestCurrentStudioFailedRun(
	saved buildFile, record storedChangeCard, owner string,
) (*verifyrun.Run, error) {
	if !saved.StudioBuild || saved.TestWriterOnly || saved.AssembledCommit == "" || !allSlicesCheckedAt(saved) || c.runsDir == "" {
		return nil, nil
	}
	runs, err := verifyrun.List(c.runsDir, owner, saved.ChangeID)
	if err != nil {
		return nil, err
	}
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
func (c *ControlPlane) slotHasUnrepairedStudioFailure(
	saved buildFile, record storedChangeCard, owner string, slot int,
) (bool, error) {
	failed, err := c.latestCurrentStudioFailedRun(saved, record, owner)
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
// to generate fresh wakeups.
func (c *ControlPlane) maybeReopenStudioSlicesForRepair(
	ctx context.Context, principal Principal, changeID string,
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
	failed, err := c.latestCurrentStudioFailedRun(owned.file, rec, principal.ID)
	if err != nil || failed == nil {
		return err
	}
	// Query real Git worktrees BEFORE taking c.mu.Lock so even when
	// update_dependencies equalized LastCheckAt across transplanted slices, we
	// pin each slot's actually checked-out branch to that slot.
	checkedOutBySlot := checkedOutSliceServicesBySlot(ctx, c.activeWorkspaceDir, owned.file.Number)

	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found || saved.ChangeID != changeID || !saved.StudioBuild || saved.TestWriterOnly {
		return err
	}
	lockedRec, lockedFound, err := c.cards.load(saved.ChangeID)
	if err != nil || !lockedFound {
		return err
	}
	// Re-verify under c.mu.Lock so a concurrent run started or passed in the gap
	// cannot be overwritten by an earlier failure.
	failed, err = c.latestCurrentStudioFailedRun(saved, lockedRec, principal.ID)
	if err != nil || failed == nil {
		return err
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
