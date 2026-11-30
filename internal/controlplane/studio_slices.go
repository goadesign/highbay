// This file owns per-slot Builder copy turns, caller-to-slice resolution,
// clean-tree slice rebases across base_generation updates, slice-scoped
// check_project ownership enforcement, automatic queued-slice pull, and
// Git-tree candidate assembly onto highbay/build-<n>.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/verify/candidate"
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
	if len(saved.WorkerSlots) == 1 {
		return saved.WorkerSlots[0].Slot, true
	}
	return 0, false
}

// activeSliceIndexForSlot returns the index in saved.Slices currently active on
// slot, or -1 when that worker slot has finished all queued work.
func activeSliceIndexForSlot(saved buildFile, slot int) int {
	for i := range saved.Slices {
		if saved.Slices[i].State == "active" && saved.Slices[i].WorkerSlot == slot {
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

// rebaseActiveSliceCopy rebases an active slice branch from oldBase onto
// targetBase only when the working copy is clean and conflict-free, leaving
// dirty or conflicting worktrees untouched with explicit Git recovery steps.
func rebaseActiveSliceCopy(
	ctx context.Context,
	wc testwriter.WorkingCopy,
	role testwriter.Role,
	saved buildFile,
	sl sliceAssignment,
	targetGen int,
	oldBase, targetBase, operation string,
) error {
	sliceBranch := testwriter.SliceBranch(saved.Number, sl.ServiceKey)
	outcome, _, facts, err := wc.RebaseSliceOntoBase(ctx, role, sliceBranch, oldBase, targetBase)
	if err != nil {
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
			"Studio base generation advanced to %s, and your working copy on %s has %d uncommitted file(s) (%s). Highbay left your working copy untouched. Commit your changes under services/%s/ on %s (or discard unintended edits outside services/%s/), then call %s again so Highbay rebases %s onto %s.",
			baseBranch, sliceBranch, facts.UncommittedCount, strings.Join(uncommitted, ", "),
			sl.ServiceKey, sliceBranch, sl.ServiceKey, operation, sliceBranch, baseBranch,
		)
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
		branch := sliceBranch
		msg := fmt.Sprintf(
			"Studio base generation advanced to %s, and rebasing %s onto %s reported a merge conflict. Highbay left your working copy untouched. Run `git rebase %s` in your working folder, resolve conflicts keeping only changes under services/%s/, finish the rebase, and call %s again.",
			baseBranch, sliceBranch, baseBranch, baseBranch, sl.ServiceKey, operation,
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

// disallowedWorkingTreePaths checks uncommitted paths reported by CopyFacts
// against IsSliceWritablePath so Builders catch disallowed edits before committing.
func disallowedWorkingTreePaths(uncommitted []string, prefix, serviceKey string) []string {
	cleanPrefix := strings.Trim(filepath.ToSlash(prefix), "/")
	if cleanPrefix == "." {
		cleanPrefix = ""
	}
	var bad []string
	for _, raw := range uncommitted {
		rel := strings.TrimPrefix(filepath.ToSlash(raw), "./")
		if cleanPrefix != "" {
			after, ok := strings.CutPrefix(rel, cleanPrefix+"/")
			if !ok {
				bad = append(bad, rel)
				continue
			}
			rel = after
		}
		if !testwriter.IsSliceWritablePath(serviceKey, rel) &&
			!(strings.HasPrefix(rel, "services/"+serviceKey+"/clients/") && strings.HasSuffix(rel, "/mocks/mock_gen.go")) {
			bad = append(bad, rel)
		}
	}
	return bad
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

// allActiveSlicesRead reports whether every currently active slice has been read.
func allActiveSlicesRead(saved buildFile) bool {
	for _, sl := range saved.Slices {
		if sl.State == "active" && !sl.Read {
			return false
		}
	}
	return true
}

// assembleStudioCandidate merges all verified slice commits onto
// saved.BaseCommits[saved.BaseGeneration] and updates refs/heads/highbay/build-<n>.
func assembleStudioCandidate(ctx context.Context, repo string, saved buildFile) (string, error) {
	baseCommit := saved.BaseCommits[saved.BaseGeneration]
	sliceCommits := make(map[string]string, len(saved.Slices))
	for _, sl := range saved.Slices {
		sliceCommits[sl.ServiceKey] = sl.SliceCommit
	}
	targetBranch := testwriter.BuilderRole.Branch(saved.Number)
	expectedOld := saved.AssembledCommit
	if expectedOld == "" {
		if tipOut, err := runGitRead(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+targetBranch+"^{commit}"); err == nil {
			expectedOld = strings.TrimSpace(string(tipOut))
		}
	}
	msg := fmt.Sprintf("Assemble verified Studio slices for change %s (base g%d)", saved.ChangeID, saved.BaseGeneration)
	return testwriter.AssembleCandidateCommit(ctx, repo, baseCommit, sliceCommits, targetBranch, expectedOld, msg)
}

// computeSliceProofDigest computes the SHA-256 hex digest binding a checked
// slice proof to (attemptID, baseGen, serviceKey, sliceCommit, treeDigest, opID).
func computeSliceProofDigest(attemptID string, baseGen int, serviceKey, sliceCommit, treeDigest, opID string) string {
	raw, err := json.Marshal(struct {
		AttemptID      string `json:"attempt_id"`
		BaseGeneration int    `json:"base_generation"`
		ServiceKey     string `json:"service_key"`
		SliceCommit    string `json:"slice_commit"`
		TreeDigest     string `json:"tree_digest"`
		OpID           string `json:"op_id"`
	}{
		AttemptID:      attemptID,
		BaseGeneration: baseGen,
		ServiceKey:     serviceKey,
		SliceCommit:    sliceCommit,
		TreeDigest:     treeDigest,
		OpID:           opID,
	})
	if err != nil {
		otel.Handle(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// studioSliceProgressItems renders saved.Slices for StartedBuild.Slices.
func studioSliceProgressItems(saved buildFile) []*genhighbay.BuilderSliceProgressItem {
	if !saved.StudioBuild || len(saved.Slices) == 0 {
		return nil
	}
	items := make([]*genhighbay.BuilderSliceProgressItem, len(saved.Slices))
	for i, sl := range saved.Slices {
		branch := testwriter.SliceBranch(saved.Number, sl.ServiceKey)
		item := &genhighbay.BuilderSliceProgressItem{
			ServiceKey:      sl.ServiceKey,
			State:           sl.State,
			Branch:          &branch,
			BaseGeneration:  sl.BaseGeneration,
			FindingCount:    sl.FindingCount,
			LastCheckPassed: sl.LastCheckPassed,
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

// verifierBuilderSlot returns the canonical Builder slot (saved.WorkerSlots[0].Slot)
// responsible for calling verify_change once all slices are checked and assembled.
func verifierBuilderSlot(saved buildFile) int {
	if len(saved.WorkerSlots) > 0 {
		return saved.WorkerSlots[0].Slot
	}
	return 0
}

// studioSlotHasWork reports whether a numbered Studio Builder worker slot still
// owes slice implementation or final candidate verification.
func studioSlotHasWork(saved buildFile, slot int, builderWork bool) bool {
	if !builderWork || saved.TestWriterOnly {
		return false
	}
	if activeSliceIndexForSlot(saved, slot) >= 0 {
		return true
	}
	return slot == verifierBuilderSlot(saved)
}

// studioBuilderAssignmentForSlot renders BuilderAssignment for a specific Studio
// Builder worker slot.
func studioBuilderAssignmentForSlot(
	held heldBuild, slot int, folder string, goworkOff bool,
) *genhighbay.BuilderAssignment {
	res := builderAssignmentResult(held, folder, goworkOff)
	baseGen := held.file.BaseGeneration
	res.BaseGeneration = &baseGen
	if held.file.AssembledCommit != "" {
		asm := held.file.AssembledCommit
		res.AssembledCommit = &asm
	}
	activeIdx := activeSliceIndexForSlot(held.file, slot)
	idx := activeIdx
	if idx < 0 {
		idx = lastCheckedSliceIndexForSlot(held.file, slot)
	}
	if idx >= 0 {
		sl := held.file.Slices[idx]
		svc := sl.ServiceKey
		branch := testwriter.SliceBranch(held.file.Number, svc)
		res.ServiceKey = &svc
		res.SliceBranch = &branch
		if activeIdx >= 0 {
			res.Read = sl.Read && sl.PendingBaseGen == nil
		} else if slot == verifierBuilderSlot(held.file) {
			res.Read = held.file.Builder.Read
		} else {
			res.Read = sl.Read
		}
	}
	return res
}

// sliceCopyOffBranchRefusal formats CopyOffBranch for a service-slice branch.
func sliceCopyOffBranchRefusal(
	role testwriter.Role,
	changeID, ownBranch string,
	joined bool,
	facts testwriter.CopyFacts,
	operation string,
) *genhighbay.CopyOffBranch {
	refusal := copyOffBranchRefusal(role, changeID, 1, joined, facts, operation)
	oldDefault := role.Branch(1)
	refusal.Message = strings.ReplaceAll(refusal.Message, oldDefault, ownBranch)
	if joined {
		b := ownBranch
		refusal.BuildBranch = &b
	}
	return refusal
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
// builderSlotTurns[1..4] without blocking so StartBuild never races any active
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

// acquireBuilderCallerTurn resolves the calling Builder's slot (0 on pre-Studio
// and 1-worker Studio builds, 1..4 on parallel Studio builds) and takes only
// that slot's non-blocking copy turn.
func (c *ControlPlane) acquireBuilderCallerTurn(principal Principal, busyMsg string) (int, func(), error) {
	slot := 0
	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	c.mu.RUnlock()
	if err != nil {
		return 0, nil, err
	}
	if found && saved.StudioBuild && !saved.TestWriterOnly {
		resolved, ok := resolveBuilderSlot(saved, principal.CallerID)
		if !ok {
			return 0, nil, genhighbay.MakeForbidden(errors.New(
				"caller is not a registered Builder worker for the open Studio build",
			))
		}
		slot = resolved
	}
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
	changeID string,
) (*genhighbay.BuilderAssignment, error) {
	slot, releaseTurn, err := c.acquireBuilderCallerTurn(
		principal,
		"Highbay is starting a build or checking your working folder; call get_builder_assignment again.",
	)
	if err != nil {
		return nil, recordBuildError(span, err, "acquire builder slot turn")
	}
	defer releaseTurn()

	c.mu.RLock()
	owned, err := c.workerOwnedBuild(principal, changeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, recordBuildError(span, err, "load build")
	}
	if owned.file.TestWriterOnly {
		return nil, recordBuildError(span, genhighbay.MakeNotFound(errors.New(
			"this Studio build updates Flows or Examples only and has no Builder slice assignment",
		)), "check Studio build roles")
	}

	sliceIdx := activeSliceIndexForSlot(owned.file, slot)
	waitingOnly := false
	if sliceIdx < 0 {
		sliceIdx = lastCheckedSliceIndexForSlot(owned.file, slot)
		waitingOnly = true
	}
	if sliceIdx < 0 {
		return nil, recordBuildError(span, genhighbay.MakeNotFound(errors.New(
			"no slice is assigned to this Builder worker",
		)), "resolve slice")
	}
	sl := owned.file.Slices[sliceIdx]
	role := testwriter.BuilderSlotRole(slot)

	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, folder, copyRoot, err := builderSlotCopyFolder(work, c.activeWorkspaceDir, slot)
	if err != nil {
		return nil, recordBuildError(span, err, "read builder slot folder")
	}
	wc, hasCopy, err := testwriter.OpenCopy(work, c.activeWorkspaceDir, role)
	if err != nil {
		return nil, recordBuildError(span, err, "open builder slot copy")
	}
	if !hasCopy && c.buildCopyFactory == nil {
		return nil, recordBuildError(span, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
			"The builder's folder %s is missing: ask the user to build this change again on the views page.",
			shquote.Quote(folder),
		)), "open builder slot copy")
	}

	rebasedGen := sl.BaseGeneration
	if hasCopy && !waitingOnly {
		targetGen := owned.file.BaseGeneration
		targetBase := owned.file.BaseCommits[targetGen]
		sliceBranch := testwriter.SliceBranch(owned.file.Number, sl.ServiceKey)

		// If the copy is already on sliceBranch and PendingBaseGen is set, rebase
		// cleanly onto targetBase before joining.
		factsBefore, factsErr := wc.Facts(work)
		if factsErr != nil {
			return nil, recordBuildError(span, factsErr, "inspect slice copy")
		}
		if !factsBefore.Detached && factsBefore.Branch == sliceBranch && sl.PendingBaseGen != nil && sl.BaseGeneration < targetGen {
			oldBase := owned.file.BaseCommits[sl.BaseGeneration]
			if rebaseErr := rebaseActiveSliceCopy(work, wc, role, owned.file, sl, targetGen, oldBase, targetBase, "get_builder_assignment"); rebaseErr != nil {
				return nil, recordBuildError(span, rebaseErr, "rebase slice onto updated base")
			}
			rebasedGen = targetGen
		} else {
			baseForJoin := owned.file.BaseCommits[sl.BaseGeneration]
			if baseForJoin == "" {
				baseForJoin = targetBase
			}
			outcome, facts, joinErr := wc.JoinSlice(
				work, role, owned.file.Number, sl.ServiceKey, baseForJoin, owned.file.ChangeID,
			)
			if joinErr != nil {
				return nil, recordBuildError(span, joinErr, "join slice copy")
			}
			switch outcome {
			case testwriter.ChangedDuringJoin:
				return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(fmt.Errorf(
					"Files in your working folder changed while Highbay moved it to slice %s (%s); nothing was lost. Call get_builder_assignment again.",
					sl.ServiceKey, sliceBranch,
				)), "join slice copy")
			case testwriter.Refused:
				joined := copyBranchExists(work, repo, sliceBranch)
				return nil, recordBuildError(span, sliceCopyOffBranchRefusal(
					role, owned.file.ChangeID, sliceBranch, joined, facts, "get_builder_assignment",
				), "join slice copy")
			}
			if sl.PendingBaseGen != nil && sl.BaseGeneration < targetGen {
				oldBase := owned.file.BaseCommits[sl.BaseGeneration]
				if rebaseErr := rebaseActiveSliceCopy(work, wc, role, owned.file, sl, targetGen, oldBase, targetBase, "get_builder_assignment"); rebaseErr != nil {
					return nil, recordBuildError(span, rebaseErr, "rebase slice onto updated base")
				}
				rebasedGen = targetGen
			}
		}
		if info, statErr := os.Stat(folder); errors.Is(statErr, fs.ErrNotExist) || (statErr == nil && !info.IsDir()) {
			return nil, recordBuildError(span, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
				"The builder's folder %s is missing: ask the user to build this change again on the views page.",
				shquote.Quote(folder),
			)), "check builder slot folder")
		}
	}

	folder, goworkOff, err := builderWorkingFolder(folder, copyRoot)
	if err != nil {
		return nil, recordBuildError(span, err, "read builder working folder")
	}

	c.mu.Lock()
	held, err := c.workerOwnedBuild(principal, changeID)
	if err != nil {
		c.mu.Unlock()
		return nil, recordBuildError(span, err, "load build")
	}
	if held.file.AttemptID != owned.file.AttemptID {
		c.mu.Unlock()
		return nil, recordBuildError(span, genhighbay.MakeWorkingCopyBusy(errors.New(
			"Highbay started a new build in your working folder; call get_builder_assignment again.",
		)), "load build")
	}
	curIdx := activeSliceIndexForSlot(held.file, slot)
	changed := false
	if curIdx >= 0 && held.file.Slices[curIdx].ServiceKey == sl.ServiceKey {
		curSlice := &held.file.Slices[curIdx]
		if !curSlice.Read {
			curSlice.Read = true
			changed = true
		}
		if rebasedGen > curSlice.BaseGeneration {
			curSlice.BaseGeneration = rebasedGen
			curSlice.PendingBaseGen = nil
			changed = true
		}
	} else if waitingOnly && slot == verifierBuilderSlot(held.file) && !held.file.Builder.Read {
		held.file.Builder.Read = true
		changed = true
	}
	if !held.file.Builder.Read && !waitingOnly && allActiveSlicesRead(held.file) {
		held.file.Builder.Read = true
		changed = true
	}
	if changed {
		if err := c.cards.saveOpenBuild(held.file); err != nil {
			c.mu.Unlock()
			return nil, recordBuildError(span, err, "save build")
		}
		span.AddEvent("slice assignment read")
	}
	c.mu.Unlock()

	return studioBuilderAssignmentForSlot(held, slot, folder, goworkOff), nil
}

// builderCopyReadyForSlot validates that the caller's Studio slice copy (or
// pre-Studio .highbay-build when !saved.StudioBuild) is ready on its branch,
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
	if err == nil && found && !saved.StudioBuild {
		c.mu.RUnlock()
		return c.builderCopyReady(ctx, workspace, operation)
	}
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
		return builderReadyCopy{}, genhighbay.MakeConflict(errors.New(
			"All slices assigned to your Builder slot are already verified; call wait_for_builder_assignment until sibling slices and tests finish, then run verify_change.",
		))
	}
	sl := saved.Slices[sliceIdx]
	if !sl.Read && sl.PendingBaseGen == nil {
		return builderReadyCopy{}, genhighbay.MakeAssignmentUnread(fmt.Errorf(
			"Slice %s on change %s has not been read yet: call get_builder_assignment for %s before %s.",
			sl.ServiceKey, saved.ChangeID, saved.ChangeID, operation,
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
		if !copyBranchExists(work, repo, sliceBranch) {
			return builderReadyCopy{}, genhighbay.MakeAssignmentUnread(fmt.Errorf(
				"Slice %s on change %s started after your last read: call get_builder_assignment for %s.",
				sl.ServiceKey, saved.ChangeID, saved.ChangeID,
			))
		}
		if info, statErr := os.Stat(folder); errors.Is(statErr, fs.ErrNotExist) || (statErr == nil && !info.IsDir()) {
			return builderReadyCopy{}, genhighbay.MakeWorkingFolderMissing(fmt.Errorf(
				"The builder's folder %s is missing: ask the user to build this change again on the views page.",
				shquote.Quote(folder),
			))
		}
		facts, factsErr := wc.Facts(work)
		if factsErr != nil {
			return builderReadyCopy{}, factsErr
		}
		if facts.Detached || facts.Branch != sliceBranch || facts.Operation != "none" || facts.IndexLock != "" {
			return builderReadyCopy{}, sliceCopyOffBranchRefusal(
				role, saved.ChangeID, sliceBranch, true, facts, operation,
			)
		}
		// Advance onto latest base_generation cleanly if PendingBaseGen is set.
		if sl.PendingBaseGen != nil || sl.BaseGeneration < saved.BaseGeneration {
			targetGen := saved.BaseGeneration
			oldBase := saved.BaseCommits[sl.BaseGeneration]
			targetBase := saved.BaseCommits[targetGen]
			if rebaseErr := rebaseActiveSliceCopy(work, wc, role, saved, sl, targetGen, oldBase, targetBase, operation); rebaseErr != nil {
				return builderReadyCopy{}, rebaseErr
			}
			c.mu.Lock()
			cur, curFound, loadErr := c.cards.loadOpenBuild()
			if loadErr == nil && curFound && cur.AttemptID == saved.AttemptID {
				if idx := activeSliceIndexForSlot(cur, slot); idx >= 0 && cur.Slices[idx].ServiceKey == sl.ServiceKey {
					cur.Slices[idx].BaseGeneration = targetGen
					cur.Slices[idx].PendingBaseGen = nil
					cur.Slices[idx].Read = true
					if saveErr := c.cards.saveOpenBuild(cur); saveErr == nil {
						held.file = cur
					}
				}
			}
			c.mu.Unlock()
		}
	}

	goWork, err := candidate.GoWork(copyRoot, folder)
	if err != nil {
		return builderReadyCopy{}, genhighbay.MakeUnprocessable(fmt.Errorf("read builder Go workspace: %w", err))
	}
	return builderReadyCopy{
		build:           held,
		repo:            repo,
		copyRoot:        copyRoot,
		folder:          folder,
		goWork:          goWork,
		slot:            slot,
		sliceServiceKey: sl.ServiceKey,
	}, nil
}

// recordStudioSliceCheck enforces slice path ownership on committed and
// uncommitted files, records verified slice proofs on clean commits descending
// from highbay/base-<n>-g<k>, assigns any next queued slice to the calling
// worker slot, and assembles highbay/build-<n> once all slices pass.
func (c *ControlPlane) recordStudioSliceCheck(
	ctx context.Context,
	ready builderReadyCopy,
	check *genhighbay.CheckProjectResult,
) {
	if !ready.build.file.StudioBuild || ready.sliceServiceKey == "" || check == nil {
		c.recordBuilderCheck(ctx, ready.build.file.StartedAt, check != nil && check.Passed)
		return
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	_, prefix, err := resolveStarterRepo(work, c.activeWorkspaceDir)
	if err != nil {
		return
	}
	role := testwriter.BuilderSlotRole(ready.slot)
	wc, hasCopy, err := testwriter.OpenCopy(work, c.activeWorkspaceDir, role)
	if err != nil || !hasCopy {
		return
	}
	facts, err := wc.Facts(work)
	if err != nil {
		return
	}
	svc := ready.sliceServiceKey
	sliceBranch := testwriter.SliceBranch(ready.build.file.Number, svc)
	baseGen := ready.build.file.BaseGeneration
	baseCommit := ready.build.file.BaseCommits[baseGen]

	tipBytes, err := runGitRead(work, ready.repo, "rev-parse", "--verify", "refs/heads/"+sliceBranch+"^{commit}")
	if err != nil {
		return
	}
	headCommit := strings.TrimSpace(string(tipBytes))
	descends, err := buildCommitInHistory(work, ready.repo, baseCommit, headCommit)
	if err != nil || !descends {
		check.Passed = false
		check.Message = fmt.Sprintf(
			"Slice %s branch %s (%s) does not descend from %s (%s). Rebase onto %s and run check_project again.\n%s",
			svc, sliceBranch, headCommit[:12], testwriter.BaseBranch(ready.build.file.Number, baseGen), baseCommit[:12],
			testwriter.BaseBranch(ready.build.file.Number, baseGen), check.Message,
		)
		c.saveFailedSliceCheck(ready.build.file.AttemptID, ready.slot, svc, 1)
		return
	}

	_, disallowedCommitted, treeDigest, err := testwriter.CheckSliceOwnedPaths(
		work, ready.repo, prefix, baseCommit, headCommit, svc,
	)
	if err != nil {
		return
	}
	disallowedDirty := disallowedWorkingTreePaths(facts.Uncommitted, prefix, svc)
	allDisallowed := slices.Compact(append(slices.Clone(disallowedCommitted), disallowedDirty...))
	slices.Sort(allDisallowed)
	allDisallowed = slices.Compact(allDisallowed)
	if len(allDisallowed) > 0 {
		check.Passed = false
		check.Message = fmt.Sprintf(
			"Slice ownership check failed for service %q: Builder slice %s may modify only handwritten files under services/%s/ (excluding services/%s/design/, services/%s/cmd/%s/main.go, and *_gen.go). Disallowed modified path(s): %s. Revert those paths to %s and run check_project again.",
			svc, sliceBranch, svc, svc, svc, svc, strings.Join(allDisallowed, ", "),
			testwriter.BaseBranch(ready.build.file.Number, baseGen),
		)
		c.saveFailedSliceCheck(ready.build.file.AttemptID, ready.slot, svc, len(allDisallowed))
		return
	}

	if !check.Passed {
		c.saveFailedSliceCheck(ready.build.file.AttemptID, ready.slot, svc, 1)
		return
	}

	// Fast working-tree iteration check passed, but uncommitted files remain:
	// tell the Builder to commit on sliceBranch and call check_project to seal the proof.
	if facts.UncommittedCount > 0 || facts.Detached || facts.Branch != sliceBranch {
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Working-tree check passed for slice %s, but %d uncommitted file(s) remain on %s. Commit your changes under services/%s/ on %s and call check_project again so Highbay records the verified slice commit.",
			svc, facts.UncommittedCount, sliceBranch, svc, sliceBranch,
		)
		return
	}

	proof := computeSliceProofDigest(ready.build.file.AttemptID, baseGen, svc, headCommit, treeDigest, check.OpID)
	now := time.Now().UTC()

	c.mu.Lock()
	saved, found, loadErr := c.cards.loadOpenBuild()
	if loadErr != nil || !found || saved.AttemptID != ready.build.file.AttemptID {
		c.mu.Unlock()
		return
	}
	if saved.BaseGeneration != baseGen {
		idx := activeSliceIndexForSlot(saved, ready.slot)
		if idx >= 0 && saved.Slices[idx].ServiceKey == svc {
			target := saved.BaseGeneration
			saved.Slices[idx].PendingBaseGen = &target
			saved.Slices[idx].Read = false
			if saveErr := c.cards.saveOpenBuild(saved); saveErr != nil {
				otel.Handle(saveErr)
			}
		}
		c.mu.Unlock()
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Studio base generation advanced to %s while check_project ran; call check_project again to rebase and verify against %s.",
			testwriter.BaseBranch(saved.Number, saved.BaseGeneration),
			testwriter.BaseBranch(saved.Number, saved.BaseGeneration),
		)
		return
	}

	idx := activeSliceIndexForSlot(saved, ready.slot)
	if idx < 0 || saved.Slices[idx].ServiceKey != svc {
		c.mu.Unlock()
		return
	}
	passedTrue := true
	saved.Slices[idx].State = "checked"
	saved.Slices[idx].BaseGeneration = baseGen
	saved.Slices[idx].PendingBaseGen = nil
	saved.Slices[idx].SliceCommit = headCommit
	saved.Slices[idx].TreeDigest = treeDigest
	saved.Slices[idx].ProofDigest = proof
	saved.Slices[idx].FindingCount = 0
	saved.Slices[idx].Findings = nil
	saved.Slices[idx].LastCheckPassed = &passedTrue
	saved.Slices[idx].LastCheckAt = &now

	nextClaimed := ""
	workerHandle := saved.Slices[idx].WorkerHandle
	for q := range saved.Slices {
		if saved.Slices[q].State == "queued" {
			saved.Slices[q].State = "active"
			saved.Slices[q].WorkerSlot = ready.slot
			saved.Slices[q].WorkerHandle = workerHandle
			saved.Slices[q].BaseGeneration = saved.BaseGeneration
			saved.Slices[q].PendingBaseGen = nil
			saved.Slices[q].Read = false
			nextClaimed = saved.Slices[q].ServiceKey
			break
		}
	}
	needAssemble := allSlicesCheckedAt(saved)
	if saveErr := c.cards.saveOpenBuild(saved); saveErr != nil {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	if nextClaimed != "" {
		nextBranch := testwriter.SliceBranch(saved.Number, nextClaimed)
		if _, refErr := runGitWrite(work, ready.repo, "update-ref", "refs/heads/"+nextBranch, saved.BaseCommits[saved.BaseGeneration]); refErr != nil {
			otel.Handle(refErr)
		}
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Verified slice %s at %s. Assigned next queued slice %q on %s — call get_builder_assignment to switch your working copy.",
			svc, headCommit[:12], nextClaimed, nextBranch,
		)
		return
	}

	if needAssemble {
		assembled, asmErr := assembleStudioCandidate(work, ready.repo, saved)
		if asmErr != nil {
			check.Passed = false
			check.Message = fmt.Sprintf("Slice %s passed, but assembling candidate commit failed: %v", svc, asmErr)
			return
		}
		c.mu.Lock()
		latest, latFound, latErr := c.cards.loadOpenBuild()
		if latErr == nil && latFound && latest.AttemptID == saved.AttemptID && latest.BaseGeneration == baseGen && allSlicesCheckedAt(latest) {
			latest.AssembledCommit = assembled
			latest.Builder.LastCheckPassed = &passedTrue
			latest.Builder.LastCheckAt = &now
			if ready.slot != verifierBuilderSlot(latest) {
				latest.Builder.Read = false
			}
			if saveErr := c.cards.saveOpenBuild(latest); saveErr != nil {
				otel.Handle(saveErr)
			}
		}
		c.mu.Unlock()
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Verified slice %s at %s and assembled candidate commit %s on %s.",
			svc, headCommit[:12], assembled[:12], testwriter.BuilderRole.Branch(saved.Number),
		)
	} else {
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Verified slice %s at %s; waiting for sibling slices to finish before assembling %s.",
			svc, headCommit[:12], testwriter.BuilderRole.Branch(saved.Number),
		)
	}
}

// saveFailedSliceCheck records a failed check_project verdict on the active slice.
func (c *ControlPlane) saveFailedSliceCheck(attemptID string, slot int, svc string, findingCount int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found || saved.AttemptID != attemptID {
		return
	}
	now := time.Now().UTC()
	passedFalse := false
	saved.Builder.LastCheckPassed = &passedFalse
	saved.Builder.LastCheckAt = &now
	if idx := activeSliceIndexForSlot(saved, slot); idx >= 0 && saved.Slices[idx].ServiceKey == svc {
		saved.Slices[idx].FindingCount = max(1, findingCount)
		saved.Slices[idx].LastCheckPassed = &passedFalse
		saved.Slices[idx].LastCheckAt = &now
	}
	if saveErr := c.cards.saveOpenBuild(saved); saveErr != nil {
		otel.Handle(saveErr)
	}
}
