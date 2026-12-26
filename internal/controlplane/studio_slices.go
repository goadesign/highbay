// This file owns per-slot Builder copy turns, caller-to-slice resolution,
// clean-tree slice rebases across base_generation updates, and slice-scoped
// Builder assignment reads and readiness checks.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/testwriter"
)

// resolveBuilderSlot maps a Builder principal's CallerID to its assigned copy
// slot on saved. Single-slot builds accept an empty CallerID in direct Go tests.
func resolveBuilderSlot(saved buildFile, callerID string) (int, bool) {
	if len(saved.WorkerSlots) == 1 && (callerID == "" || saved.WorkerSlots[0].Handle == callerID) {
		return saved.WorkerSlots[0].Slot, true
	}
	for _, ws := range saved.WorkerSlots {
		if ws.Handle != "" && ws.Handle == callerID {
			return ws.Slot, true
		}
	}
	return 0, false
}

// isWorkingSliceState reports whether state represents an assigned slice still
// being implemented or repaired on a Builder worker slot ("active" or "needs_changes").
func isWorkingSliceState(state string) bool {
	return state == "active" || state == "needs_changes"
}

// claimQueuedSliceForSlot assigns the first "queued" slice in target.Slices to
// (slot, handle), setting State to "needs_changes" when findings are already
// recorded on the slice and "active" otherwise.
// It returns the claimed service_key (empty when no slice is queued) and the
// base commit OID for that slice's branch.
func claimQueuedSliceForSlot(target *buildFile, slot int, handle, repairNotice string) (string, string) {
	baseCommit := target.BaseCommits[target.BaseGeneration]
	for i := range target.Slices {
		if target.Slices[i].State != "queued" {
			continue
		}
		if target.Slices[i].FindingCount > 0 {
			target.Slices[i].State = "needs_changes"
		} else {
			target.Slices[i].State = "active"
		}
		target.Slices[i].WorkerSlot = slot
		target.Slices[i].WorkerHandle = handle
		if target.Slices[i].PendingBaseGen == nil {
			target.Slices[i].BaseGeneration = target.BaseGeneration
		} else if bc := target.BaseCommits[target.Slices[i].BaseGeneration]; bc != "" {
			baseCommit = bc
		}
		target.Slices[i].Read = false
		target.Slices[i].RepairNoticeKind = repairNotice
		return target.Slices[i].ServiceKey, baseCommit
	}
	return "", baseCommit
}

// activeSliceIndexForSlot returns the index in saved.Slices currently assigned
// for work on slot ("active" or "needs_changes"), or -1 when that worker slot
// has finished all queued work.
func activeSliceIndexForSlot(saved buildFile, slot int) int {
	for i := range saved.Slices {
		if isWorkingSliceState(saved.Slices[i].State) && saved.Slices[i].WorkerSlot == slot {
			return i
		}
	}
	return -1
}

// lastCheckedSliceIndexForSlot returns the most recent checked slice index on
// slot (or the last slice overall) when a slot is waiting for sibling slices or
// test acceptance before verify_change.
func lastCheckedSliceIndexForSlot(saved buildFile, slot int) int {
	last := -1
	for i := range saved.Slices {
		if saved.Slices[i].State == "checked" && saved.Slices[i].WorkerSlot == slot {
			last = i
		}
	}
	if last >= 0 {
		return last
	}
	if len(saved.Slices) > 0 {
		return len(saved.Slices) - 1
	}
	return -1
}

// builderDisplaySlice finds the active service or the last checked one shown
// for a worker between slices. The display fallback may select the last
// service overall, so callers that require ownership also check WorkerSlot.
func builderDisplaySlice(build buildFile, slot int) *sliceAssignment {
	index := activeSliceIndexForSlot(build, slot)
	if index < 0 {
		index = lastCheckedSliceIndexForSlot(build, slot)
	}
	if index < 0 {
		return nil
	}
	return &build.Slices[index]
}

// checkedBranchSource identifies where a checked slice's editing work came from.
// A direct check already records that commit and base with its verdict.
func (sl sliceAssignment) checkedBranchSource() checkedSliceSource {
	if sl.SourceBranch != nil {
		return *sl.SourceBranch
	}
	return checkedSliceSource{Commit: sl.SliceCommit, BaseGeneration: sl.BaseGeneration}
}

// builderSlotCopyFolder resolves repo, module folder, and copy root for a
// numbered Studio Builder copy slot (0 -> .highbay-build, 1..4 -> .highbay-build-1..4).
func builderSlotCopyFolder(
	ctx context.Context, workspace string, slot int,
) (repo, folder, copyRoot string, err error) {
	if workspace == "" {
		return "", "", "", errors.New("no builder working folder is bound")
	}
	repo, prefix, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		return "", "", "", err
	}
	role := testwriter.BuilderSlotRole(slot)
	copyRoot = filepath.Join(workspace, role.Folder)
	folder = filepath.Join(copyRoot, filepath.FromSlash(prefix))
	return repo, folder, copyRoot, nil
}

// rebaseActiveSliceCopy brings the Builder's actual branch onto the current
// base. A checked result may have advanced farther than its editing branch.
func (c *ControlPlane) rebaseActiveSliceCopy(
	ctx context.Context,
	wc testwriter.WorkingCopy,
	role testwriter.Role,
	saved buildFile,
	sl sliceAssignment,
	operation string,
) error {
	targetGen := saved.BaseGeneration
	targetBase := saved.BaseCommits[targetGen]
	sliceBranch := testwriter.SliceBranch(saved.Number, sl.ServiceKey)
	repo, prefix, err := resolveStarterRepo(ctx, c.activeWorkspaceDir)
	if err != nil {
		return err
	}
	location, err := readStudioServiceLocation(ctx, repo, prefix, targetBase, sl.ServiceKey)
	if err != nil {
		return err
	}
	priorBases := make([]string, 0, len(saved.BaseCommits)-1)
	for _, generation := range slices.Backward(slices.Sorted(maps.Keys(saved.BaseCommits))) {
		if generation < targetGen {
			priorBases = append(priorBases, saved.BaseCommits[generation])
		}
	}
	outcome, _, facts, err := wc.RebaseSliceOntoBase(
		ctx, role, sliceBranch, targetBase, location.Implementation, priorBases, c.copyJournal(saved, sl.WorkerSlot),
	)
	if err != nil {
		const nextAfterReview = "After the owner resolves the hold, call get_builder_assignment."
		if errors.Is(err, testwriter.ErrCopyAdvanceInterrupted) {
			return genhighbay.MakeWorkingCopyBusy(fmt.Errorf("%w. %s", testwriter.ErrCopyAdvanceInterrupted, nextAfterReview))
		}
		if errors.Is(err, testwriter.ErrCopyAdvanceObsolete) {
			return builderAssignmentChanged()
		}
		var collision *testwriter.IgnoredAdvanceCollision
		if errors.As(err, &collision) {
			review := ignoredAdvanceReview(role, sliceBranch, targetBase, collision)
			recorded, saveErr := c.startBuilderCopyReview(ctx, saved, sl.WorkerSlot, review)
			if saveErr != nil {
				return saveErr
			}
			if !recorded {
				return builderAssignmentChanged()
			}
			return genhighbay.MakeWorkingCopyBusy(fmt.Errorf("%w %s", collision, nextAfterReview))
		}
		return err
	}
	baseBranch := testwriter.BaseBranch(saved.Number, targetGen)
	switch outcome {
	case testwriter.SliceRebaseDirty:
		uncommitted := slices.Clone(facts.Uncommitted)
		if uncommitted == nil {
			uncommitted = []string{}
		}
		branch := sliceBranch
		msg := fmt.Sprintf(
			"Changes on %s prevent moving the Builder's copy to %s (%s). Highbay kept the copy. Commit your allowed handwritten changes under %s/ and keep other changes separate, then call %s when the copy is clean.",
			sliceBranch, baseBranch, targetBase, location.Implementation, operation,
		)
		if facts.Operation != "none" {
			msg = fmt.Sprintf("Git is using the Builder's copy on %s. Highbay kept the copy. When the Git operation ends, call %s again.", sliceBranch, operation)
		} else if facts.IndexLock != "" {
			msg = fmt.Sprintf("The Builder's copy on %s has a Git index lock. Highbay kept the copy. Ask the project owner to check the lock, then call %s again.", sliceBranch, operation)
		}
		return &genhighbay.CopyOffBranch{
			Name:             "copy_off_branch",
			Message:          msg,
			Branch:           &branch,
			BuildBranch:      &branch,
			Operation:        facts.Operation,
			Uncommitted:      uncommitted,
			UncommittedCount: facts.UncommittedCount,
		}
	case testwriter.SliceRebaseConflict:
		if err := c.saveSliceConflicts(saved, sl.ServiceKey, targetGen, facts.ConflictPaths); err != nil {
			return err
		}
		visible := facts.ConflictPaths[:min(5, len(facts.ConflictPaths))]
		shown := make([]string, 0, len(visible))
		for _, path := range visible {
			shown = append(shown, testwriter.ShownName(path))
		}
		paths := strings.Join(shown, ", ")
		if more := len(facts.ConflictPaths) - len(shown); more > 0 {
			paths += fmt.Sprintf(" and %d more", more)
		}
		branch := sliceBranch
		msg := fmt.Sprintf(
			"Rebasing %s onto base %s (%s) conflicts in %s. Highbay kept the copy. Rebase your assigned branch onto that base, resolve conflicts within your handwritten files under %s/, then call %s again.",
			sliceBranch, baseBranch, targetBase, paths, location.Implementation, operation,
		)
		return &genhighbay.CopyOffBranch{
			Name:             "copy_off_branch",
			Message:          msg,
			Branch:           &branch,
			BuildBranch:      &branch,
			Operation:        facts.Operation,
			Uncommitted:      []string{},
			UncommittedCount: 0,
		}
	default:
		return nil
	}
}

// saveSliceConflicts retains Git's conflicting paths while this slice still
// needs to join the same base generation.
func (c *ControlPlane) saveSliceConflicts(saved buildFile, service string, generation int, conflicts []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, found, err := c.cards.loadOpenBuild()
	if err != nil || !found || current.AttemptID != saved.AttemptID || current.BaseGeneration != generation {
		return err
	}
	for i := range current.Slices {
		if slice := &current.Slices[i]; slice.ServiceKey == service {
			slice.ConflictPaths = conflicts
			return c.cards.saveOpenBuild(current)
		}
	}
	return nil
}

// saveSliceBase records where Git moved a slice, even when the original
// caller has left. It neither marks the assignment read nor clears its
// repair notice. A replacement build or slice never inherits these facts.
func (c *ControlPlane) saveSliceBase(
	expected buildFile, slot int, service string, generation int,
) (buildFile, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return buildFile{}, err
	}
	if state.Current == nil || !sameBuilderTarget(*state.Current, expected) {
		return buildFile{}, builderAssignmentChanged()
	}
	current := state.Current
	active, err := c.activeBuildFound(*current, true)
	if err != nil {
		return buildFile{}, err
	}
	index := activeSliceIndexForSlot(*current, slot)
	if !active || index < 0 || current.Slices[index].ServiceKey != service ||
		current.BaseGeneration != generation {
		return buildFile{}, builderAssignmentChanged()
	}
	slice := &current.Slices[index]
	if slice.BaseGeneration < generation {
		slice.BaseGeneration = generation
		slice.PendingBaseGen = nil
		slice.ConflictPaths = nil
		if err := c.cards.saveProjectBuilds(state); err != nil {
			return buildFile{}, err
		}
	}
	return *current, nil
}

// allSlicesCheckedAt reports whether every slice in saved is "checked" at
// saved.BaseGeneration.
func allSlicesCheckedAt(saved buildFile) bool {
	if len(saved.Slices) == 0 {
		return false
	}
	for _, sl := range saved.Slices {
		if sl.State != "checked" || sl.BaseGeneration != saved.BaseGeneration || sl.SliceCommit == "" {
			return false
		}
	}
	return true
}

// allActiveSlicesRead reports whether every currently assigned working slice has been read.
func allActiveSlicesRead(saved buildFile) bool {
	for _, sl := range saved.Slices {
		if isWorkingSliceState(sl.State) && !sl.Read {
			return false
		}
	}
	return true
}

// openFindingCount counts carry findings alongside the latest local failure.
func (sl sliceAssignment) openFindingCount() int {
	if failure := sl.LatestCheckFailure; failure != nil {
		return sl.FindingCount + failure.Count
	}
	return sl.FindingCount
}

// studioSliceProgressItems renders saved.Slices for StartedBuild.Slices.
func studioSliceProgressItems(saved buildFile) []*genhighbay.BuilderSliceProgress {
	if len(saved.Slices) == 0 {
		return nil
	}
	items := make([]*genhighbay.BuilderSliceProgress, len(saved.Slices))
	published := make(map[string]genhighbay.BuildTargetID, len(saved.Targets))
	for _, target := range saved.Targets {
		published[target.BaseCommit] = genhighbay.BuildTargetID(target.ID)
	}
	rechecking := ""
	if len(saved.PendingTargets) > 0 && saved.TargetSetup.State == "preparing" {
		rechecking = saved.PendingTargets[0].RecheckingService
	}
	for i, sl := range saved.Slices {
		branch := testwriter.SliceBranch(saved.Number, sl.ServiceKey)
		item := &genhighbay.BuilderSliceProgress{
			ServiceKey:      sl.ServiceKey,
			State:           sl.State,
			Branch:          &branch,
			BaseGeneration:  sl.BaseGeneration,
			FindingCount:    sl.openFindingCount(),
			LastCheckPassed: sl.LastCheckPassed,
			ConflictPaths:   append([]string{}, sl.ConflictPaths...),
		}
		if target, exists := published[saved.BaseCommits[sl.BaseGeneration]]; exists {
			item.AdoptedTargetID = &target
		}
		switch {
		case sl.ServiceKey == rechecking:
			state := "rechecking"
			item.UpdateState = &state
		case sl.PendingBaseGen != nil:
			state := "waiting"
			item.UpdateState = &state
		case len(saved.Targets) > 1 && sl.BaseGeneration == saved.BaseGeneration && isWorkingSliceState(sl.State):
			state := "updating"
			item.UpdateState = &state
		}
		if sl.WorkerHandle != "" {
			wh := sl.WorkerHandle
			item.WorkerHandle = &wh
		}
		if sl.SliceCommit != "" {
			sc := sl.SliceCommit
			item.SliceCommit = &sc
		}
		if sl.LastCheckAt != nil {
			at := sl.LastCheckAt.UTC().Format(time.RFC3339Nano)
			item.LastCheckAt = &at
		}
		items[i] = item
	}
	return items
}

// studioBranchTips appends existing highbay/base-<n>-g* and highbay/build-<n>-*
// refs for build number onto tips so DropBuild records all Studio build branches.
func studioBranchTips(ctx context.Context, repo string, number int, tips map[string]string) error {
	out, err := runGitRead(ctx, repo, "for-each-ref", "--format=%(objectname) %(refname:lstrip=2)", "refs/heads/highbay/")
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil
		}
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		oid, name, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		if n, _, isBase := testwriter.ParseBaseBranch(name); isBase && n == number {
			tips[name] = oid
			continue
		}
		if n, _, isSlice := testwriter.ParseSliceBranch(name); isSlice && n == number {
			tips[name] = oid
		}
	}
	return nil
}

// acquireAllBuilderSlotTurns reserves builderCopyTurn (slot 0) and parallel
// builderSlotTurns[1..4] without blocking so first-target setup never races active
// Studio slice operation.
func (c *ControlPlane) acquireAllBuilderSlotTurns() (func(), bool) {
	acquired := make([]int, 0, testwriter.MaxParallelBuilders+1)
	release := func() {
		for i := len(acquired) - 1; i >= 0; i-- {
			<-c.builderSlotTurns[acquired[i]]
		}
	}
	for slot := 0; slot <= testwriter.MaxParallelBuilders; slot++ {
		ch := c.builderSlotTurns[slot]
		if ch == nil {
			continue
		}
		select {
		case ch <- struct{}{}:
			acquired = append(acquired, slot)
		default:
			release()
			return nil, false
		}
	}
	return release, true
}

// builderCheckIdentity identifies the exact Builder slot, build generation, and
// service slice for server-owned check_project reattachment.
type builderCheckIdentity struct {
	slot       int
	buildStart time.Time
	baseGen    int
	serviceKey string
}

// resolveBuilderCallerSlot resolves the calling Builder's slot (0 on single-worker
// builds, 1..4 on parallel builds) and open build
// identity without taking a copy turn.
func (c *ControlPlane) resolveBuilderCallerSlot(principal Principal) (builderCheckIdentity, error) {
	id := builderCheckIdentity{}
	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	c.mu.RUnlock()
	if err != nil {
		return builderCheckIdentity{}, err
	}
	if !found {
		return id, nil
	}
	if !saved.targetSetupAcceptsWork() {
		return builderCheckIdentity{}, preparingBuildWork()
	}
	id.buildStart = saved.StartedAt
	id.baseGen = saved.BaseGeneration
	if !saved.TestWriterOnly {
		resolved, ok := resolveBuilderSlot(saved, principal.CallerID)
		if !ok {
			return builderCheckIdentity{}, genhighbay.MakeForbidden(errors.New(
				"caller is not a registered Builder worker for the open Studio build",
			))
		}
		id.slot = resolved
		if idx := activeSliceIndexForSlot(saved, resolved); idx >= 0 {
			id.serviceKey = saved.Slices[idx].ServiceKey
		} else if idx := lastCheckedSliceIndexForSlot(saved, resolved); idx >= 0 {
			id.serviceKey = saved.Slices[idx].ServiceKey
		}
	}
	return id, nil
}

// acquireBuilderCallerTurn resolves the calling Builder's slot (0 on single-worker
// builds, 1..4 on parallel builds) and takes only
// that slot's non-blocking copy turn.
func (c *ControlPlane) acquireBuilderCallerTurn(principal Principal, busyMsg string) (int, func(), error) {
	id, err := c.resolveBuilderCallerSlot(principal)
	if err != nil {
		return 0, nil, err
	}
	slot := id.slot
	turnCh := c.builderSlotTurns[slot]
	if turnCh == nil {
		turnCh = c.builderCopyTurn
	}
	select {
	case turnCh <- struct{}{}:
		return slot, func() { <-turnCh }, nil
	default:
		return 0, nil, genhighbay.MakeWorkingCopyBusy(errors.New(busyMsg))
	}
}

// getStudioBuilderAssignment joins the calling Builder's slot copy to its
// assigned slice branch (highbay/build-<n>-<svc>), performs a clean-tree rebase
// if base_generation advanced while active, marks the slice read, and returns
// the slice-scoped BuilderAssignment.
func (c *ControlPlane) getStudioBuilderAssignment(
	ctx context.Context,
	span trace.Span,
	principal Principal,
	expected buildFile,
) (builderAssignmentRead, error) {
	changeID := expected.ChangeID
	slot, releaseTurn, err := c.acquireBuilderCallerTurn(
		principal,
		"Highbay is starting a build or checking your working folder; call get_builder_assignment again.",
	)
	if err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "acquire builder slot turn")
	}
	defer releaseTurn()

	c.mu.RLock()
	owned, err := c.workerOwnedBuild(principal, changeID)
	c.mu.RUnlock()
	if err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "load build")
	}
	if !sameBuilderTarget(owned.file, expected) {
		return builderAssignmentRead{}, recordBuildError(span, builderAssignmentChanged(), "load build")
	}
	if capturedSlot, assigned := resolveBuilderSlot(owned.file, principal.CallerID); !assigned || capturedSlot != slot {
		return builderAssignmentRead{}, recordBuildError(span, builderAssignmentChanged(), "resolve Builder slot")
	}
	sliceIdx := activeSliceIndexForSlot(owned.file, slot)
	if sliceIdx < 0 {
		if err := c.reopenStudioSlicesForRepair(ctx, principal, owned, c.activeWorkspaceDir); err != nil {
			return builderAssignmentRead{}, recordBuildError(span, err, "reopen failed slices for repair")
		}
		c.mu.RLock()
		owned, err = c.workerOwnedBuild(principal, changeID)
		c.mu.RUnlock()
		if err != nil {
			return builderAssignmentRead{}, recordBuildError(span, err, "load build")
		}
		sliceIdx = activeSliceIndexForSlot(owned.file, slot)
		if !sameBuilderTarget(owned.file, expected) || sliceIdx < 0 {
			return builderAssignmentRead{}, recordBuildError(span, builderAssignmentChanged(), "resolve repaired slice")
		}
	}
	sl := owned.file.Slices[sliceIdx]
	role := testwriter.BuilderSlotRole(slot)
	if err := c.requireWorkingCopyAvailable(slot); err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "check Builder copy ownership")
	}
	if refusal := owned.file.builderCopyReviewRefusal(slot); refusal != nil {
		return builderAssignmentRead{}, recordBuildError(span, refusal, "await working copy review")
	}
	repair, err := c.readBuilderRepairMaterial(owned, slot)
	if err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "read Builder repair")
	}

	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, folder, copyRoot, err := builderSlotCopyFolder(work, c.activeWorkspaceDir, slot)
	if err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "read builder slot folder")
	}
	wc, hasCopy, err := testwriter.OpenCopy(work, c.activeWorkspaceDir, role)
	if err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "open builder slot copy")
	}
	if !hasCopy && c.buildCopyFactory == nil {
		return builderAssignmentRead{}, recordBuildError(span, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
			"The builder's folder %s is missing: ask the user to build this change again on the views page.",
			shquote.Quote(folder),
		)), "open builder slot copy")
	}

	rebasedGen := sl.BaseGeneration
	if hasCopy {
		targetGen := owned.file.BaseGeneration
		destination, _ := owned.file.builderCopyDestination(slot)
		sliceBranch := destination.branch

		// Join only when needed before carrying the editing branch.
		factsBefore, factsErr := wc.Facts(work)
		if factsErr != nil {
			return builderAssignmentRead{}, recordBuildError(span, factsErr, "inspect slice copy")
		}
		if sl.PendingBaseGen == nil || factsBefore.Detached || factsBefore.Branch != sliceBranch {
			outcome, facts, joinErr := wc.JoinSlice(
				work, role, owned.file.Number, sl.ServiceKey, destination.joinBase, owned.file.ChangeID,
			)
			if joinErr != nil {
				return builderAssignmentRead{}, recordBuildError(span, joinErr, "join slice copy")
			}
			switch outcome {
			case testwriter.ChangedDuringJoin:
				return builderAssignmentRead{}, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(fmt.Errorf(
					"Your working folder or branch changed while Highbay was switching to slice %s (%s). Call get_builder_assignment again.",
					sl.ServiceKey, sliceBranch,
				)), "join slice copy")
			case testwriter.Refused:
				joined := sl.Read || (!facts.Detached && facts.Branch == sliceBranch)
				refusal := c.refuseBuilderCheckout(work, owned.file, slot, wc, joined, facts, "get_builder_assignment")
				return builderAssignmentRead{}, recordBuildError(span, refusal, "join slice copy")
			}
		}
		if sl.PendingBaseGen != nil {
			if rebaseErr := c.rebaseActiveSliceCopy(work, wc, role, owned.file, sl, "get_builder_assignment"); rebaseErr != nil {
				return builderAssignmentRead{}, recordBuildError(span, rebaseErr, "rebase slice onto updated base")
			}
			rebasedGen = targetGen
		}
		if info, statErr := os.Stat(folder); errors.Is(statErr, fs.ErrNotExist) || (statErr == nil && !info.IsDir()) {
			return builderAssignmentRead{}, recordBuildError(span, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
				"The builder's folder %s is missing: ask the user to build this change again on the views page.",
				shquote.Quote(folder),
			)), "check builder slot folder")
		}
		if err := validateBuilderFolder(folder, copyRoot); err != nil {
			return builderAssignmentRead{}, recordBuildError(span, err, "check builder slot folder")
		}
	}

	if rebasedGen > sl.BaseGeneration {
		if _, err := c.saveSliceBase(owned.file, slot, sl.ServiceKey, rebasedGen); err != nil {
			return builderAssignmentRead{}, recordBuildError(span, err, "save slice base")
		}
	}

	prefix, err := filepath.Rel(copyRoot, folder)
	if err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "resolve the Builder module")
	}
	baseCommit := owned.file.BaseCommits[rebasedGen]
	location, err := readStudioServiceLocation(work, repo, prefix, baseCommit, sl.ServiceKey)
	if err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "read Builder service location")
	}
	generatedFiles, err := testwriter.SliceHighbayGeneratedFiles(work, repo, prefix, baseCommit, location)
	if err != nil {
		return builderAssignmentRead{}, recordBuildError(span, err, "read Builder generated files")
	}

	c.mu.Lock()
	held, state, err := c.loadWorkerBuild(principal, changeID)
	if err != nil {
		c.mu.Unlock()
		return builderAssignmentRead{}, recordBuildError(span, err, "load build")
	}
	if held.file.AttemptID != owned.file.AttemptID {
		c.mu.Unlock()
		return builderAssignmentRead{}, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(errors.New(
			"Highbay started a new build in your working folder; call get_builder_assignment again.",
		)), "load build")
	}
	curIdx := activeSliceIndexForSlot(held.file, slot)
	if held.file.LastRepairedRunID != repair.runID || !sameBuilderTarget(held.file, owned.file) ||
		curIdx < 0 || held.file.Slices[curIdx].ServiceKey != sl.ServiceKey {
		c.mu.Unlock()
		return builderAssignmentRead{}, recordBuildError(span, builderAssignmentChanged(), "load build")
	}
	agreements, err := c.builderAgreements(held, sl.ServiceKey)
	if err != nil {
		c.mu.Unlock()
		return builderAssignmentRead{}, recordBuildError(span, err, "read Builder agreements")
	}
	curSlice := &held.file.Slices[curIdx]
	state.Current = &held.file
	changed, err := c.commitAssignmentDelivery(ctx, state, studioBuilderDelivery{
		build: &held.file, before: owned.file, index: curIdx, slot: slot,
	})
	if err != nil {
		c.mu.Unlock()
		if ctx.Err() != nil {
			return builderAssignmentRead{}, err
		}
		return builderAssignmentRead{}, recordBuildError(span, err, "save build")
	}
	if changed {
		span.AddEvent("slice assignment read")
	}
	c.mu.Unlock()
	c.clearUnconsumedCheck(slot)

	assignment := &genhighbay.BuilderAssignment{
		ChangeID:              held.file.ChangeID,
		RequestRevision:       held.file.RequestRevision,
		InForce:               held.inForce,
		Read:                  curSlice.Read && curSlice.PendingBaseGen == nil,
		WrittenTests:          writtenTests(held),
		WorkingFolder:         folder,
		Branch:                testwriter.SliceBranch(held.file.Number, sl.ServiceKey),
		BaseCommit:            baseCommit,
		Answers:               nonNilSlice(held.file.Answers),
		Examples:              nonNilSlice(held.file.Examples),
		PreservedBehaviors:    nonNilSlice(held.file.PreservedBehaviors),
		HighbayGeneratedFiles: generatedFiles,
		ReadOnlyPackages:      designeval.ReadOnlyDesignPackages(held.file.DesignDeps, location.Implementation),
		Agreements:            agreements,
		ServiceKey:            &sl.ServiceKey,
		ImplementationDir:     &location.Implementation,
		BaseGeneration:        &curSlice.BaseGeneration,
		Findings:              slices.Clone(curSlice.Findings),
	}
	if location.Composition == importguard.ProjectComposition {
		assignment.WritableCommandDir = &location.Command
	}
	for _, finding := range repair.findings {
		assignment.Findings = append(assignment.Findings, finding.Reason)
	}
	if failure := curSlice.LatestCheckFailure; failure != nil {
		assignment.Findings = append(assignment.Findings, failure.Message)
	}
	return builderAssignmentRead{
		assignment: assignment,
		repair:     sl.State == "needs_changes" || len(assignment.Findings) > 0,
	}, nil
}

// builderCopyReadyForSlot validates that the calling Builder's copy is ready on its slice branch,
// performing a clean-tree rebase onto the latest base_generation when needed.
func (c *ControlPlane) builderCopyReadyForSlot(
	ctx context.Context, workspace, operation string, slot int,
) (builderReadyCopy, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return builderReadyCopy{}, errors.New("authenticated principal is required")
	}
	if workspace == "" {
		workspace, _, _ = c.currentWorkspaceTarget()
	}

	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		c.mu.RUnlock()
		return builderReadyCopy{}, err
	}
	if !found || !c.usableBuild(saved) {
		c.mu.RUnlock()
		return builderReadyCopy{}, genhighbay.MakeNoBuild(errors.New("No build is open: the user starts builds on the views page."))
	}
	record, cardFound, err := c.cards.load(saved.ChangeID)
	if err != nil {
		c.mu.RUnlock()
		return builderReadyCopy{}, err
	}
	if !cardFound {
		c.mu.RUnlock()
		return builderReadyCopy{}, genhighbay.MakeNoBuild(errors.New("No build is open: the user starts builds on the views page."))
	}
	if record.owner != principal.ID {
		c.mu.RUnlock()
		return builderReadyCopy{}, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, saved.ChangeID))
	}
	provenance, hasProvenance, err := c.cards.loadMadeFrom()
	if err != nil {
		c.mu.RUnlock()
		return builderReadyCopy{}, err
	}
	if hasProvenance && buildDropped(provenance, saved) {
		c.mu.RUnlock()
		return builderReadyCopy{}, genhighbay.MakeNoBuild(fmt.Errorf(
			"The user dropped change %s: stop work on it; make no more edits or commits for it. The user starts builds on the views page.",
			saved.ChangeID,
		))
	}
	held := heldBuild{file: saved, record: record, inForce: buildInForce(saved, record), storedEvaluator: c.storedEvaluator()}
	c.mu.RUnlock()

	if saved.TestWriterOnly {
		return builderReadyCopy{}, genhighbay.MakeNoBuild(errors.New("This Studio build updates Flows or Examples only and has no Builder slice to check."))
	}
	sliceIdx := activeSliceIndexForSlot(saved, slot)
	if sliceIdx < 0 {
		if needsRepair, rErr := c.slotHasUnrepairedStudioFailure(ctx, saved, record, principal.ID, slot); rErr != nil {
			return builderReadyCopy{}, rErr
		} else if needsRepair {
			return builderReadyCopy{}, genhighbay.MakeAssignmentUnread(errors.New(
				"Verification failed for the assembled candidate; call get_builder_assignment to reopen your service slice for repair.",
			))
		}
		return builderReadyCopy{}, genhighbay.MakeConflict(errors.New(
			"All slices assigned to your Builder slot are already verified. Highbay runs verification once all slices and tests are ready and will tell you in Project channel if it needs a repair.",
		))
	}
	sl := saved.Slices[sliceIdx]
	if err := c.requireWorkingCopyAvailable(slot); err != nil {
		return builderReadyCopy{}, err
	}
	if refusal := saved.builderCopyReviewRefusal(slot); refusal != nil {
		return builderReadyCopy{}, refusal
	}
	if !sl.Read {
		return builderReadyCopy{}, genhighbay.MakeAssignmentUnread(fmt.Errorf(
			"You have not read slice %s on change %s. Call get_builder_assignment without arguments before %s.",
			sl.ServiceKey, saved.ChangeID, operation,
		))
	}

	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	role := testwriter.BuilderSlotRole(slot)
	repo, folder, copyRoot, err := builderSlotCopyFolder(work, workspace, slot)
	if err != nil {
		return builderReadyCopy{}, err
	}
	wc, hasCopy, err := testwriter.OpenCopy(work, workspace, role)
	if err != nil {
		return builderReadyCopy{}, err
	}
	if !hasCopy && c.buildCopyFactory == nil {
		return builderReadyCopy{}, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
			"The builder's folder %s is missing: ask the user to build this change again on the views page.",
			shquote.Quote(folder),
		))
	}
	sliceBranch := testwriter.SliceBranch(saved.Number, sl.ServiceKey)
	if hasCopy {
		exists, err := copyBranchExists(work, repo, sliceBranch)
		if err != nil {
			return builderReadyCopy{}, err
		}
		if !exists {
			return builderReadyCopy{}, genhighbay.MakeAssignmentUnread(fmt.Errorf(
				"Slice %s on change %s started after your last read. Call get_builder_assignment without arguments.",
				sl.ServiceKey, saved.ChangeID,
			))
		}
		if info, statErr := os.Stat(folder); errors.Is(statErr, fs.ErrNotExist) || (statErr == nil && !info.IsDir()) {
			return builderReadyCopy{}, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
				"The builder's folder %s is missing: ask the user to build this change again on the views page.",
				shquote.Quote(folder),
			))
		}
		if err := validateBuilderFolder(folder, copyRoot); err != nil {
			return builderReadyCopy{}, genhighbay.MakeUnprocessable(err)
		}
		facts, factsErr := wc.Facts(work)
		if factsErr != nil {
			return builderReadyCopy{}, factsErr
		}
		if facts.Detached || facts.Branch != sliceBranch || facts.Operation != "none" || facts.IndexLock != "" {
			return builderReadyCopy{}, c.refuseBuilderCheckout(work, saved, slot, wc, true, facts, operation)
		}
		// Advance onto latest base_generation cleanly if PendingBaseGen is set.
		if sl.PendingBaseGen != nil || sl.BaseGeneration < saved.BaseGeneration {
			if rebaseErr := c.rebaseActiveSliceCopy(work, wc, role, saved, sl, operation); rebaseErr != nil {
				return builderReadyCopy{}, rebaseErr
			}
			updated, err := c.saveSliceBase(saved, slot, sl.ServiceKey, saved.BaseGeneration)
			if err != nil {
				return builderReadyCopy{}, err
			}
			held.file = updated
		}
	}

	return builderReadyCopy{
		build:           held,
		repo:            repo,
		copyRoot:        copyRoot,
		folder:          folder,
		slot:            slot,
		sliceServiceKey: sl.ServiceKey,
	}, nil
}
