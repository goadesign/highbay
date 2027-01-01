// This file routes Studio verification failures to the Builder slices and
// worker slots that owe repair, using only Builder-safe Report.ForBuilders()
// diagnostics plus agreed Story flow and C4/Pulse transitive service ownership,
// and reopens checked slices while preserving each Builder worktree's branch.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	suitecmd "github.com/goadesign/highbay/verify/suite"
)

// builderRepairMaterial binds the Builder's findings to the exact run that
// reopened its assignment. A checked or unrelated slice has no findings.
type builderRepairMaterial struct {
	// runID also lets the marking read detect a new repair while Git is running.
	runID string
	// findings contains the bounded, Builder-safe reasons for this slice.
	findings []*genhighbay.VerificationFailure
}

// readBuilderRepairMaterial reads only the recorded repair run. The saved
// target and existing repair routing decide which Builder can use its findings.
func (c *ControlPlane) readBuilderRepairMaterial(held heldBuild, slot int) (builderRepairMaterial, error) {
	material := builderRepairMaterial{runID: held.file.LastRepairedRunID}
	work := held.file.builderWork(slot)
	if material.runID == "" || work == nil {
		return material, nil
	}
	req, state, err := verifyrun.Read(c.runsDir, material.runID)
	if err != nil {
		return builderRepairMaterial{}, errors.New("the saved Builder repair run could not be read")
	}
	story := req.StoryContext
	if req.RunID != material.runID || req.Owner != held.record.owner || req.ChangeID != work.ChangeID ||
		!held.file.isPublishedRepairTarget(story.TargetID) || story.BuildNumber != held.file.Number ||
		!story.BuildStartedAt.Equal(work.StartedAt) || req.Plan.RequestRevision != held.file.RequestRevision ||
		req.AcceptedAt.Before(work.StartedAt) {
		return builderRepairMaterial{}, errors.New("the saved verification run does not belong to this Builder repair")
	}
	if state.Kind != verifyrun.StateNotCompleted && (state.Kind != verifyrun.StateCompleted || state.Report.Passed) {
		return builderRepairMaterial{}, errors.New("the Builder repair requires a finished verification that did not pass")
	}
	design, err := c.buildDesign(held.file, held.record)
	if err != nil {
		return builderRepairMaterial{}, err
	}
	run := verifyrun.Run{Request: req, State: state}
	_, services, _ := studioFailedRepairTargets(held.file, design, run)
	if slices.Contains(services, work.ServiceKey) {
		material.findings, err = verificationFailureReasons(held.file, run)
		if err != nil {
			return builderRepairMaterial{}, errors.New("the saved Builder repair findings could not be read")
		}
	}
	return material, nil
}

// buildDesign returns the design saved with the version build was started from,
// which decides which service owns a failed flow. The design of a newer
// agreement doesn't describe the code this build's Builders wrote. The result
// is nil when the build's version was saved without an evaluated design. The
// Story alone can't say which services a failed flow belongs to, so only the
// service paths that failed checks name can then narrow a repair. record is the
// build's change. Saved designs never change, so a caller needs no lock beyond
// the one it read record under.
func (c *ControlPlane) buildDesign(build buildFile, record storedChangeCard) (*designeval.SystemEvaluation, error) {
	revision, err := buildRevision(build, record)
	if err != nil {
		return nil, err
	}
	if err := c.cards.readBoundEvaluation(&revision.systemEval, &revision.evaluation); err != nil {
		return nil, fmt.Errorf("read the design of the open build of change %q: %w", build.ChangeID, err)
	}
	return revision.systemEval, nil
}

// isPublishedRepairTarget checks whether a failed run's target is still in
// this repair's published history. Advancing dependencies keeps the repair
// open. Replacing the build inputs clears the repair run at publication.
func (build buildFile) isPublishedRepairTarget(targetID string) bool {
	if len(build.Targets) == 0 {
		return targetID == ""
	}
	for _, published := range slices.Backward(build.Targets) {
		if published.ID == targetID {
			return true
		}
		if published.Cause != buildTargetDependencies {
			return false
		}
	}
	return false
}

// studioFailedRepairTargets classifies a failed current verification run of an
// assembled Studio build using ONLY run.State.Kind, verify.Report.ForBuilders(),
// and the Story flow / C4 transitive service ownership in design, which
// buildDesign returned for the same build (never raw holdout scenario names,
// evidence, or operator diagnostics). It returns the fixed
// wakeup notice kind, the service keys to reopen for repair, and the registered
// Builder slots to wake. Holdout-only failures always reopen every slice and
// wake every Builder slot identically so zero holdout detail or failing service
// leaks. Public failures narrow only when EVERY failed public scenario and
// independent check attributes cleanly; any non-assertion outcome (not_run or
// harness_error) or unattributed failure falls back to every slice and slot.
func studioFailedRepairTargets(
	saved buildFile, design *designeval.SystemEvaluation, run verifyrun.Run,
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
		suiteClean := run.State.Report.SuiteError == "" &&
			(run.State.Report.SuiteExit == suitecmd.ExitPassed || run.State.Report.SuiteExit == suitecmd.ExitFailed)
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
		// ExitFailed == 1 scenario failures), so holdout-only classification and
		// public failure narrowing require no suite-level error or abnormal exit.
		if suiteClean && nonPassedHoldout > 0 && nonPassedPublic == 0 {
			noticeKind = NoticeVerificationHoldout
		} else if suiteClean && nonPassedPublic > 0 {
			locations := run.Request.StoryContext.ServiceLocations
			if matchedSvcs, matchedSlots := matchPublicFailureTargets(saved, design, builderView, locations); len(matchedSvcs) > 0 && len(matchedSlots) > 0 {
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
	saved buildFile, design *designeval.SystemEvaluation, run verifyrun.Run,
) ([]AssignmentGeneration, error) {
	if saved.TestWriterOnly || len(saved.WorkerSlots) == 0 || saved.AssembledCommit == "" {
		return nil, nil
	}
	noticeKind, _, targetSlots := studioFailedRepairTargets(saved, design, run)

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
			Delivery:   AssignmentUnreadWork,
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
//     membership unioned with any explicit service path references so
//     caller paths never mask downstream Story participants and unpathed checks
//     stay covered by the owning flow's service closure.
//   - Unknown/non-Story scenarios (or inconclusive Story flows) narrow ONLY
//     when EVERY independent failed check and non-empty scenario error names at
//     least one slice at a recorded path. An unattributed check or error
//     returns (nil, nil) so the caller reopens and wakes every slice and slot.
//   - With a design, all attributed services expand transitively across
//     C4/Pulse serviceDeps so a caller path on a non-Story scenario never
//     strands a broken downstream slice.
func matchPublicFailureTargets(
	saved buildFile, design *designeval.SystemEvaluation, report verify.BuilderReport,
	locations map[string]importguard.ServiceLocation,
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
	var scenarioServices map[string]map[string]bool
	if design != nil {
		t := buildStudioServiceTopology(design)
		topo = &t
		scenarioServices = studioScenarioServices(saved, design, sliceServices, topo)
	}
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
			for svc := range matchScenarioServicePaths(saved.Slices, locations, s) {
				matchedServices[svc] = true
			}
			continue
		}
		attributed, ok := attributeUnmappedScenarioChecks(saved.Slices, locations, s)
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
// its ID when neither is present) names at least one slice by its saved
// paths. It returns (nil, false) if any independent failure lacks
// explicit attribution.
func attributeUnmappedScenarioChecks(
	slices []sliceAssignment, locations map[string]importguard.ServiceLocation, s verify.BuilderScenario,
) (map[string]bool, bool) {
	out := make(map[string]bool)
	sawItem := false
	if s.Error != "" {
		sawItem = true
		matched := scanSliceServicePaths(slices, locations, s.Error)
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
		matched := scanSliceServicePaths(slices, locations, chk.Name, chk.Diagnostic)
		if len(matched) == 0 {
			return nil, false
		}
		for svc := range matched {
			out[svc] = true
		}
	}
	if !sawItem {
		matched := scanSliceServicePaths(slices, locations, s.ID)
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
// its recorded paths in the text of one failed public scenario.
func matchScenarioServicePaths(
	slices []sliceAssignment, locations map[string]importguard.ServiceLocation, s verify.BuilderScenario,
) map[string]bool {
	matched := scanSliceServicePaths(slices, locations, s.ID, s.Error)
	for _, chk := range s.Checks {
		if chk.Passed {
			continue
		}
		for svc := range scanSliceServicePaths(slices, locations, chk.Name, chk.Diagnostic) {
			matched[svc] = true
		}
	}
	return matched
}

// scanSliceServicePaths extracts slice service keys explicitly referenced via
// the implementation or command recorded when the run was accepted.
func scanSliceServicePaths(
	slices []sliceAssignment, locations map[string]importguard.ServiceLocation, texts ...string,
) map[string]bool {
	matched := make(map[string]bool)
	for _, text := range texts {
		if text == "" {
			continue
		}
		for _, sl := range slices {
			location, found := locations[sl.ServiceKey]
			if found && (containsServicePath(text, location.Implementation) ||
				containsServicePath(text, location.Command)) {
				matched[sl.ServiceKey] = true
			}
		}
	}
	return matched
}

// containsServicePath matches a recorded directory at a path boundary,
// so a diagnostic about external_services/orders does not match services/orders.
func containsServicePath(text, dir string) bool {
	if dir == "" || dir == "." {
		return false
	}
	needle := dir + "/"
	for offset := 0; offset < len(text); {
		idx := strings.Index(text[offset:], needle)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		if pos == 0 || !isPathIdentByte(text[pos-1]) {
			return true
		}
		offset = pos + 1
	}
	return false
}

// isPathIdentByte reports whether b belongs to an identifier token that should
// not immediately precede a recorded service directory.
func isPathIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') || b == '_' || b == '-'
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

// readStudioVerificationRuns loads durable verification runs for changeID,
// recording any runsDir read failure on an OpenTelemetry span and returning a
// path-free error so Builder MCP callers never learn private evaluator paths.
func (c *ControlPlane) readStudioVerificationRuns(
	ctx context.Context, owner, changeID string,
) ([]verifyrun.Run, []verifyrun.DamagedRun, error) {
	if c.runsDir == "" {
		return nil, nil, nil
	}
	runs, damaged, err := verifyrun.List(c.runsDir, owner, changeID)
	if err != nil {
		_, span := c.tracer("highbay/controlplane").Start(
			ctx,
			"highbay.controlplane.read_studio_failed_runs",
			trace.WithAttributes(attribute.String("highbay.change_id", changeID)),
		)
		span.RecordError(err)
		span.SetStatus(codes.Error, "read Studio verification runs")
		span.End()
		return nil, nil, errBuildRunsUnreadable
	}
	// Callers judge the newest target's latest result from the damaged
	// records; a damaged run is never selected for repair below.
	c.recordDamagedRuns(ctx, "highbay.controlplane.read_studio_failed_runs", changeID, damaged)
	return runs, damaged, nil
}

// selectUnrepairedStudioFailedRun inspects runs for an assembled Studio build
// and returns the newest failed current run if it has not reopened slices.
// A running run or a pass with full Story coverage prevents reopening. A
// passing but incomplete report prevents reopening older failures when it is
// the latest result eligible for repair. Callers hold c.mu (read or write).
func (c *ControlPlane) selectUnrepairedStudioFailedRun(
	runs []verifyrun.Run, saved buildFile, record storedChangeCard,
) *verifyrun.Run {
	var newestFailed *verifyrun.Run
	for _, run := range runs {
		if run.Request.Plan.RequestRevision != saved.RequestRevision ||
			run.Request.AcceptedAt.Before(saved.StartedAt) ||
			!c.verificationInputsCurrent(record, saved, true, run.Request) {
			continue
		}
		switch run.State.Kind {
		case verifyrun.StateRunning:
			return nil
		case verifyrun.StateCompleted:
			missing, err := run.MissingStoryTests()
			if err != nil {
				return nil
			}
			if run.State.Report.Passed {
				if newestFailed == nil || len(missing) == 0 {
					return nil
				}
				continue
			}
			if newestFailed == nil {
				failed := run
				newestFailed = &failed
			}
		case verifyrun.StateNotCompleted:
			if run.State.Result.Startup != nil {
				continue
			}
			if newestFailed == nil {
				failed := run
				newestFailed = &failed
			}
		}
	}
	if newestFailed == nil || newestFailed.Request.RunID == saved.LastRepairedRunID {
		return nil
	}
	return newestFailed
}

// latestCurrentStudioFailedRun scans all current verification runs for an
// assembled Studio build without holding c.mu during disk I/O, and returns the
// newest unrepaired failed run when the saved evidence calls for Builder work.
// Callers must NOT hold c.mu.
func (c *ControlPlane) latestCurrentStudioFailedRun(
	ctx context.Context, saved buildFile, record storedChangeCard, owner string,
) (*verifyrun.Run, error) {
	if saved.TestWriterOnly || saved.AssembledCommit == "" || !allSlicesCheckedAt(saved) || c.runsDir == "" {
		return nil, nil
	}
	runs, damaged, err := c.readStudioVerificationRuns(ctx, owner, saved.ChangeID)
	if err != nil {
		return nil, err
	}
	if targetLatestUnknown(runs, damaged, saved) {
		// The newest target's latest result is unknown: selecting an
		// older failed run for repair would act on stale evidence.
		return nil, errBuildRunsUnreadable
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.selectUnrepairedStudioFailedRun(runs, saved, record), nil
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
	return c.studioSlotNeedsRepair(saved, record, *failed, slot)
}

// studioSlotNeedsRepair reports whether the same scoped recipients used for
// the verification-repair notice include this Builder's slot.
func (c *ControlPlane) studioSlotNeedsRepair(
	saved buildFile, record storedChangeCard, failed verifyrun.Run, slot int,
) (bool, error) {
	design, err := c.buildDesign(saved, record)
	if err != nil {
		return false, err
	}
	_, _, targets := studioFailedRepairTargets(saved, design, failed)
	return slices.ContainsFunc(targets, func(worker savedBuilderWorkerSlot) bool { return worker.Slot == slot }), nil
}

// reopenStudioSlicesForRepair transitions failing (or all, on holdout-only
// or unattributed public failure) checked Studio slices back to active/queued
// and clears AssembledCommit when a Builder reads its assignment after a failed
// current verification run, preserving every slice's existing branch commits
// and recording RepairNoticeKind on active reopened slices so sibling Builders
// still receive the exact repair/holdout notice while queued slices stay free
// to generate fresh wakeups. The caller supplies workspace while holding
// c.workspaceMu.RLock() (so this helper never recursively reacquires
// c.workspaceMu), and all Git / verifyrun.List disk I/O runs outside c.mu.Lock.
func (c *ControlPlane) reopenStudioSlicesForRepair(
	ctx context.Context, principal Principal, owned heldBuild, workspace string,
) error {
	changeID := owned.file.ChangeID
	rec := owned.record
	if owned.file.TestWriterOnly || owned.file.AssembledCommit == "" || !allSlicesCheckedAt(owned.file) {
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
	if c.studioRepairBeforeLock != nil {
		c.studioRepairBeforeLock()
	}

	c.studioRunMu.Lock()
	defer c.studioRunMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	// Re-scan runs under studioRunMu (outside c.mu.Lock) so concurrent
	// control-plane readers/writers are never blocked during disk I/O while
	// still linearizing cleanly against VerifyChange and late-finishing passes.
	runs, damaged, err := c.readStudioVerificationRuns(ctx, principal.ID, changeID)
	if err != nil {
		return err
	}
	if targetLatestUnknown(runs, damaged, owned.file) {
		return errBuildRunsUnreadable
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found || saved.ChangeID != changeID || saved.TestWriterOnly {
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
	// unlocked I/O ran, and verify the latest scanned runs still require repair.
	if saved.Number != owned.file.Number || !sameBuilderTarget(saved, owned.file) ||
		saved.BaseGeneration != owned.file.BaseGeneration ||
		saved.AssembledCommit != owned.file.AssembledCommit ||
		!allSlicesCheckedAt(saved) {
		return nil
	}
	lockedRec, lockedFound, err := c.cards.load(saved.ChangeID)
	if err != nil || !lockedFound {
		return err
	}
	failed = c.selectUnrepairedStudioFailedRun(runs, saved, lockedRec)
	if failed == nil {
		return nil
	}
	design, err := c.buildDesign(saved, lockedRec)
	if err != nil {
		return err
	}
	noticeKind, targetServices, _ := studioFailedRepairTargets(saved, design, *failed)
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
		sl.BaseGeneration = sl.checkedBranchSource().BaseGeneration
		sl.PendingBaseGen = nil
		if sl.BaseGeneration < saved.BaseGeneration {
			sl.PendingBaseGen = new(saved.BaseGeneration)
		}
		sl.SliceCommit = ""
		sl.SourceBranch = nil
		sl.TreeDigest = ""
		sl.ProofDigest = ""
		sl.FindingCount = 0
		sl.Findings = nil
		sl.LastCheckPassed = nil
		sl.LastCheckAt = nil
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
		if claimed, _ := claimQueuedSliceForSlot(&saved, ws.Slot, ws.Handle, noticeKind); claimed != "" {
			slotBusy[ws.Slot] = true
		}
	}
	saved.AssembledCommit = ""
	saved.AutoVerifyFailure = nil
	saved.LastRepairedRunID = failed.Request.RunID
	return c.cards.saveOpenBuild(saved)
}
