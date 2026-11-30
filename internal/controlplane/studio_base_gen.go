// This file owns durable base_generation advancement (highbay/base-<n>-g<k+1>)
// during Studio update_dependencies calls, startup recovery of interrupted
// PendingBaseGen transitions, ContractFilesClosure and DesignDeps invariance
// checks, and checked-slice transplantation onto updated base generations.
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

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// transplantedSliceOutcome records the result of transplanting and re-checking
	// a previously verified slice onto highbay/base-<n>-g<k+1>.
	transplantedSliceOutcome struct {
		// passed reports whether both Git transplant and slice go test succeeded.
		passed bool
		// branchUpdated reports whether refs/heads/highbay/build-<n>-<svc> (and
		// any checked-out worktree on it) was cleanly moved onto nextBaseCommit.
		branchUpdated bool
		// sliceCommit is the transplanted commit on highbay/build-<n>-<svc>.
		sliceCommit string
		// treeDigest is the Git tree OID of sliceCommit.
		treeDigest string
		// proofDigest binds the transplanted slice check to the new base generation.
		proofDigest string
		// finding describes why transplant or re-check failed when passed is false.
		finding string
	}
)

// applyCommittedBaseGeneration transitions saved from PendingBaseGen to nextGen.
// rebasedCallerSlot is the calling Builder slot when its working copy cleanly
// rebased onto nextGen, or -1 when the caller stayed on prevGen (e.g. dirty
// working tree, rebase conflict, or startup recovery).
func applyCommittedBaseGeneration(
	saved *buildFile,
	prevGen, nextGen int,
	nextBaseCommit, newGoMod string,
	rebasedCallerSlot int,
	transplanted map[string]transplantedSliceOutcome,
) {
	if saved.BaseCommits == nil {
		saved.BaseCommits = make(map[int]string)
	}
	saved.BaseGeneration = nextGen
	saved.BaseCommits[nextGen] = nextBaseCommit
	if newGoMod != "" {
		saved.GoMod = newGoMod
	}
	saved.PendingBaseGen = nil
	saved.AssembledCommit = ""
	now := time.Now().UTC()

	for i := range saved.Slices {
		sl := &saved.Slices[i]
		switch sl.State {
		case "queued":
			if sl.PendingBaseGen != nil {
				target := nextGen
				sl.PendingBaseGen = &target
			} else {
				sl.BaseGeneration = nextGen
				sl.PendingBaseGen = nil
			}
		case "active":
			if rebasedCallerSlot >= 0 && sl.WorkerSlot == rebasedCallerSlot {
				sl.BaseGeneration = nextGen
				sl.PendingBaseGen = nil
			} else {
				target := nextGen
				sl.PendingBaseGen = &target
				sl.Read = false
			}
		case "checked":
			outcome, ok := transplanted[sl.ServiceKey]
			if ok && outcome.passed {
				sl.BaseGeneration = nextGen
				sl.PendingBaseGen = nil
				sl.SliceCommit = outcome.sliceCommit
				sl.TreeDigest = outcome.treeDigest
				sl.ProofDigest = outcome.proofDigest
				sl.Findings = nil
				sl.FindingCount = 0
				sl.LastCheckAt = &now
			} else {
				sl.State = "queued"
				sl.WorkerSlot = -1
				sl.WorkerHandle = ""
				if ok && outcome.branchUpdated {
					sl.BaseGeneration = nextGen
					sl.PendingBaseGen = nil
				} else {
					sl.BaseGeneration = prevGen
					target := nextGen
					sl.PendingBaseGen = &target
				}
				sl.SliceCommit = ""
				sl.TreeDigest = ""
				sl.ProofDigest = ""
				sl.Read = false
				passed := false
				sl.LastCheckPassed = &passed
				sl.LastCheckAt = &now
				if outcome.finding != "" {
					sl.Findings = []string{outcome.finding}
					sl.FindingCount = 1
				}
			}
		}
	}
	assignIdleBuilderSlotsToQueuedSlices(saved)
}

// assignIdleBuilderSlotsToQueuedSlices assigns any idle registered WorkerSlot to
// the next queued slice in declaration order, preserving PendingBaseGen on
// reopened slices that still require rebase onto saved.BaseGeneration.
func assignIdleBuilderSlotsToQueuedSlices(saved *buildFile) {
	busySlots := make(map[int]bool, len(saved.WorkerSlots))
	for _, sl := range saved.Slices {
		if sl.State == "active" && sl.WorkerSlot >= 0 {
			busySlots[sl.WorkerSlot] = true
		}
	}
	for _, ws := range saved.WorkerSlots {
		if busySlots[ws.Slot] {
			continue
		}
		for i := range saved.Slices {
			if saved.Slices[i].State == "queued" {
				saved.Slices[i].State = "active"
				saved.Slices[i].WorkerSlot = ws.Slot
				saved.Slices[i].WorkerHandle = ws.Handle
				if saved.Slices[i].PendingBaseGen == nil {
					saved.Slices[i].BaseGeneration = saved.BaseGeneration
				}
				saved.Slices[i].Read = false
				busySlots[ws.Slot] = true
				break
			}
		}
	}
}

// readContractClosureFromDir reads all ContractFilesClosure files under modDir.
func readContractClosureFromDir(modDir string) (map[string]string, error) {
	closure := make(map[string]string)
	err := filepath.WalkDir(modDir, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && full != modDir {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rErr := filepath.Rel(modDir, full)
		if rErr != nil {
			return rErr
		}
		slashRel := filepath.ToSlash(rel)
		if !designeval.IsContractClosurePath(slashRel) {
			return nil
		}
		raw, rErr := os.ReadFile(full)
		if rErr != nil {
			return rErr
		}
		closure[slashRel] = string(raw)
		return nil
	})
	return closure, err
}

// restoreCopyManifestsFromCommit restores go.mod and go.sum in folder to their
// exact contents in commit.
func restoreCopyManifestsFromCommit(ctx context.Context, repo, prefix, commit, folder string) error {
	for _, name := range []string{"go.mod", "go.sum"} {
		target := filepath.Join(folder, name)
		raw, err := runGitRead(ctx, repo, "cat-file", "blob", commit+":"+prefix+name)
		if err != nil {
			if rmErr := os.Remove(target); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
				return rmErr
			}
			continue
		}
		if writeErr := os.WriteFile(target, raw, 0o600); writeErr != nil {
			return writeErr
		}
	}
	return nil
}

// verifyPreservedGoModRequirements ensures an additive Studio slice
// update_dependencies transition never drops or downgrades existing module
// requirements or replaces present at prevBaseCommit (for example, runtime
// libraries added earlier by sibling service slices).
func verifyPreservedGoModRequirements(prevGoMod []byte, nextGoMod string) error {
	prevFile, err := modfile.ParseLax("go.mod", prevGoMod, nil)
	if err != nil {
		return fmt.Errorf("parse previous base go.mod: %w", err)
	}
	nextFile, err := modfile.ParseLax("go.mod", []byte(nextGoMod), nil)
	if err != nil {
		return genhighbay.MakeUnprocessable(fmt.Errorf("parse updated go.mod: %w", err))
	}
	nextReq := make(map[string]string, len(nextFile.Require))
	for _, r := range nextFile.Require {
		if existing, ok := nextReq[r.Mod.Path]; !ok || semver.Compare(r.Mod.Version, existing) > 0 {
			nextReq[r.Mod.Path] = r.Mod.Version
		}
	}
	for _, r := range prevFile.Require {
		got, ok := nextReq[r.Mod.Path]
		if !ok {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"update_dependencies on a Studio slice copy may only add runtime dependencies and cannot remove existing requirement %s %s (which may be used by sibling services); restored previous go.mod and go.sum",
				r.Mod.Path, r.Mod.Version,
			))
		}
		if semver.IsValid(r.Mod.Version) && semver.IsValid(got) && semver.Compare(got, r.Mod.Version) < 0 {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"update_dependencies on a Studio slice copy cannot downgrade existing requirement %s from %s to %s; restored previous go.mod and go.sum",
				r.Mod.Path, r.Mod.Version, got,
			))
		}
	}
	nextReplace := make(map[string]string, len(nextFile.Replace))
	for _, rep := range nextFile.Replace {
		key := rep.Old.Path + "@" + rep.Old.Version
		nextReplace[key] = rep.New.Path + "@" + rep.New.Version
	}
	for _, rep := range prevFile.Replace {
		key := rep.Old.Path + "@" + rep.Old.Version
		want := rep.New.Path + "@" + rep.New.Version
		if nextReplace[key] != want {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"update_dependencies on a Studio slice copy cannot alter existing replace directive for %s; restored previous go.mod and go.sum",
				rep.Old.Path,
			))
		}
	}
	return nil
}

// syncOrUpdateSliceBranch moves refs/heads/<sliceBranch> from oldCommit to
// newCommit without corrupting any checked-out worktree currently holding
// sliceBranch. Returns true when refs/heads/<sliceBranch> points to newCommit
// and any worktree checked out on it has been cleanly updated; returns false
// without modifying dirty or busy worktrees.
func syncOrUpdateSliceBranch(
	ctx context.Context, workspace, repo, sliceBranch, oldCommit, newCommit string,
) (bool, error) {
	wtPath, checkedOut, err := worktreeHoldingBranch(ctx, repo, sliceBranch)
	if err != nil {
		return false, err
	}
	if checkedOut {
		role, found := builderRoleForWorktree(workspace, wtPath)
		if !found {
			return false, nil
		}
		wc, hasCopy, openErr := testwriter.OpenCopy(ctx, workspace, role)
		if openErr != nil || !hasCopy {
			return false, openErr
		}
		return wc.AdvanceCleanSliceToCommit(ctx, role, sliceBranch, oldCommit, newCommit)
	}
	if _, err := runGitWrite(ctx, repo, "update-ref", "refs/heads/"+sliceBranch, newCommit, oldCommit); err != nil {
		tipBytes, revErr := runGitRead(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+sliceBranch+"^{commit}")
		if revErr == nil && strings.TrimSpace(string(tipBytes)) == newCommit {
			return true, nil
		}
		return false, err
	}
	return true, nil
}

// worktreeHoldingBranch returns the worktree path currently checked out on
// refs/heads/<branch>, or ("", false, nil) when no worktree holds it.
func worktreeHoldingBranch(ctx context.Context, repo, branch string) (string, bool, error) {
	out, err := runGitRead(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false, err
	}
	wantRef := "refs/heads/" + branch
	curPath := ""
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			curPath = ""
		case strings.HasPrefix(line, "worktree "):
			curPath = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		case strings.HasPrefix(line, "branch "):
			if strings.TrimSpace(strings.TrimPrefix(line, "branch ")) == wantRef && curPath != "" {
				return curPath, true, nil
			}
		}
	}
	return "", false, nil
}

// builderRoleForWorktree matches a Git worktree directory path against the
// project's Builder slot copy directories (.highbay-build and .highbay-build-1..4).
func builderRoleForWorktree(workspace, wtPath string) (testwriter.Role, bool) {
	resolvedWT, err := filepath.EvalSymlinks(wtPath)
	if err != nil {
		resolvedWT = filepath.Clean(wtPath)
	}
	for slot := 0; slot <= testwriter.MaxParallelBuilders; slot++ {
		role := testwriter.BuilderSlotRole(slot)
		candidate := filepath.Join(workspace, role.Folder)
		resolvedCand, cErr := filepath.EvalSymlinks(candidate)
		if cErr != nil {
			resolvedCand = filepath.Clean(candidate)
		}
		if resolvedCand == resolvedWT {
			return role, true
		}
	}
	return testwriter.Role{}, false
}

// reconcilePendingBaseGeneration finishes an interrupted g<k> -> g<k+1> transition
// recorded in PendingBaseGen on startup after checkWorkDir is initialized and
// before worker supervision starts.
func (c *ControlPlane) reconcilePendingBaseGeneration(ctx context.Context) error {
	c.baseGenMu.Lock()
	defer c.baseGenMu.Unlock()

	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	c.mu.RUnlock()
	if err != nil || !found || !saved.StudioBuild || saved.PendingBaseGen == nil {
		return err
	}
	timeout := layoutReadTimeout
	if c.checkTimeout > 0 {
		timeout = max(timeout, c.checkTimeout+time.Minute)
	}
	work, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	workspace, _, _ := c.currentWorkspaceTarget()
	repo, prefix, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return err
	}
	_, _, err = c.completePendingBaseGeneration(work, workspace, repo, prefix, saved, -1, "", "")
	return err
}

// finishStudioDependencyUpdate validates and commits highbay/base-<n>-g<k+1>
// when update_dependencies modified root go.mod or go.sum in a Studio slice copy.
// Callers (runCheckHelper) hold c.baseGenMu across readiness, go mod tidy, and
// this publication step so concurrent slot dependency updates never overwrite
// each other.
func (c *ControlPlane) finishStudioDependencyUpdate(
	ctx context.Context,
	ready builderReadyCopy,
	res *genhighbay.UpdateDependenciesResult,
) error {
	if !ready.build.file.StudioBuild || res == nil ||
		(!slices.Contains(res.FilesWritten, "go.mod") && !slices.Contains(res.FilesWritten, "go.sum")) {
		return nil
	}

	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	if !found || saved.AttemptID != ready.build.file.AttemptID {
		return nil
	}
	_, prefix, err := resolveStarterRepo(ctx, c.activeWorkspaceDir)
	if err != nil {
		return err
	}
	// If an earlier live transition left PendingBaseGen on disk, reconcile it
	// cleanly and ask the caller to retry against the recovered generation.
	if saved.PendingBaseGen != nil {
		if _, _, recErr := c.completePendingBaseGeneration(ctx, c.activeWorkspaceDir, ready.repo, prefix, saved, -1, "", ""); recErr != nil {
			return recErr
		}
		restoreErr := restoreCopyManifestsFromCommit(ctx, ready.repo, prefix, ready.build.file.CurrentBaseCommit(), ready.folder)
		return errors.Join(genhighbay.MakeConflict(errors.New(
			"An interrupted base_generation update was recovered; call update_dependencies again against the latest base generation.",
		)), restoreErr)
	}

	startGen := ready.build.file.BaseGeneration
	if saved.BaseGeneration != startGen {
		restoreErr := restoreCopyManifestsFromCommit(ctx, ready.repo, prefix, ready.build.file.BaseCommits[startGen], ready.folder)
		return errors.Join(genhighbay.MakeConflict(errors.New(
			"Another base_generation transition completed while update_dependencies ran; call update_dependencies again against the latest go.mod.",
		)), restoreErr)
	}

	newGoModBytes, err := os.ReadFile(filepath.Join(ready.folder, "go.mod"))
	if err != nil {
		return fmt.Errorf("read updated go.mod: %w", err)
	}
	newGoSumBytes, err := os.ReadFile(filepath.Join(ready.folder, "go.sum"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read updated go.sum: %w", err)
	}
	newManifests := map[string]string{"go.mod": string(newGoModBytes)}
	if len(newGoSumBytes) > 0 {
		newManifests["go.sum"] = string(newGoSumBytes)
	}

	prevGen := saved.BaseGeneration
	prevBaseCommit := saved.BaseCommits[prevGen]

	// Verify that DesignDeps and ContractFilesClosure remain byte-for-byte invariant.
	if err := c.verifyBaseManifestInvariants(ctx, ready.repo, prefix, prevBaseCommit, saved, newManifests); err != nil {
		restoreErr := restoreCopyManifestsFromCommit(ctx, ready.repo, prefix, prevBaseCommit, ready.folder)
		return errors.Join(err, restoreErr)
	}

	nextGen := prevGen + 1
	c.mu.Lock()
	current, curFound, loadErr := c.cards.loadOpenBuild()
	if loadErr != nil {
		c.mu.Unlock()
		return loadErr
	}
	if !curFound || current.AttemptID != saved.AttemptID || current.BaseGeneration != prevGen || current.PendingBaseGen != nil {
		c.mu.Unlock()
		restoreErr := restoreCopyManifestsFromCommit(ctx, ready.repo, prefix, prevBaseCommit, ready.folder)
		return errors.Join(genhighbay.MakeConflict(errors.New(
			"Another base_generation transition completed concurrently; call update_dependencies again.",
		)), restoreErr)
	}
	current.PendingBaseGen = &pendingBaseGeneration{
		Generation: nextGen,
		GoMod:      newManifests["go.mod"],
		GoSum:      newManifests["go.sum"],
	}
	if saveErr := c.cards.saveOpenBuild(current); saveErr != nil {
		c.mu.Unlock()
		return saveErr
	}
	c.mu.Unlock()

	nextBaseCommit, callerRebased, err := c.completePendingBaseGeneration(
		ctx, c.activeWorkspaceDir, ready.repo, prefix, current, ready.slot, ready.sliceServiceKey, ready.folder,
	)
	if err != nil {
		return err
	}
	nextBranch := testwriter.BaseBranch(saved.Number, nextGen)
	if callerRebased {
		res.Message = strings.TrimSpace(res.Message) + fmt.Sprintf(
			" Advanced Studio base generation to %s (%s).",
			nextBranch, nextBaseCommit[:12],
		)
	} else {
		res.Message = strings.TrimSpace(res.Message) + fmt.Sprintf(
			" Advanced Studio base generation to %s (%s), but your working copy could not rebase automatically because uncommitted edits or rebase conflicts remain. Commit your changes under services/%s/ and call check_project or get_builder_assignment so Highbay rebases your slice onto %s.",
			nextBranch, nextBaseCommit[:12], ready.sliceServiceKey, nextBranch,
		)
	}
	return nil
}

// completePendingBaseGeneration finishes current.PendingBaseGen idempotently:
// it creates (or verifies an existing identical) immutable highbay/base-<n>-g<k+1>
// ref, optionally rebases callerSlot when clean, transplants and re-checks all
// previously checked slices inside the containerized check helper, commits the
// build state transition, and re-assembles highbay/build-<n> outside c.mu when
// every slice remains checked.
func (c *ControlPlane) completePendingBaseGeneration(
	ctx context.Context,
	workspace, repo, prefix string,
	current buildFile,
	callerSlot int,
	callerSliceServiceKey, callerFolder string,
) (nextBaseCommit string, callerRebased bool, err error) {
	pending := *current.PendingBaseGen
	prevGen := current.BaseGeneration
	prevBaseCommit := current.BaseCommits[prevGen]
	nextGen := pending.Generation

	nextBaseCommit, err = c.commitManifestBaseGeneration(
		ctx, repo, prefix, prevBaseCommit, current.Number, nextGen, pending.GoMod, pending.GoSum,
	)
	if err != nil {
		// If the immutable g<k+1> ref was never created, clear PendingBaseGen so
		// future dependency updates are not left blocked by a failed commit.
		if !copyBranchExists(ctx, repo, testwriter.BaseBranch(current.Number, nextGen)) {
			c.clearPendingBaseGeneration(current.AttemptID, nextGen)
		}
		return "", false, err
	}

	rebasedCallerSlot := -1
	if callerSlot >= 0 && callerSliceServiceKey != "" {
		// Restore go.mod/go.sum in caller's worktree to prevBaseCommit so a clean
		// slice branch rebases onto nextBaseCommit without uncommitted manifest diffs.
		if err := restoreCopyManifestsFromCommit(ctx, repo, prefix, prevBaseCommit, callerFolder); err != nil {
			return "", false, err
		}
		role := testwriter.BuilderSlotRole(callerSlot)
		sliceBranch := testwriter.SliceBranch(current.Number, callerSliceServiceKey)
		wc, hasCopy, openErr := testwriter.OpenCopy(ctx, workspace, role)
		if openErr != nil {
			return "", false, openErr
		}
		if hasCopy {
			outcome, _, _, rebaseErr := wc.RebaseSliceOntoBase(ctx, role, sliceBranch, prevBaseCommit, nextBaseCommit)
			if rebaseErr != nil {
				return "", false, rebaseErr
			}
			if outcome == testwriter.SliceRebased {
				rebasedCallerSlot = callerSlot
				callerRebased = true
			}
		}
	}

	// Transplant already-"checked" slices onto nextBaseCommit and re-verify their slice builds.
	transplanted := make(map[string]transplantedSliceOutcome)
	for _, sl := range current.Slices {
		if sl.State != "checked" {
			continue
		}
		outcome := c.transplantAndRecheckSlice(
			ctx, workspace, repo, prefix, current.Number, current.AttemptID, nextGen, prevBaseCommit, nextBaseCommit, sl,
		)
		transplanted[sl.ServiceKey] = outcome
	}

	c.mu.Lock()
	latest, latFound, loadErr := c.cards.loadOpenBuild()
	if loadErr != nil {
		c.mu.Unlock()
		return "", false, loadErr
	}
	if !latFound || latest.AttemptID != current.AttemptID ||
		latest.PendingBaseGen == nil || latest.PendingBaseGen.Generation != nextGen {
		c.mu.Unlock()
		return nextBaseCommit, callerRebased, nil
	}
	applyCommittedBaseGeneration(&latest, prevGen, nextGen, nextBaseCommit, pending.GoMod, rebasedCallerSlot, transplanted)
	needAssemble := allSlicesCheckedAt(latest)
	saveErr := c.cards.saveOpenBuild(latest)
	c.mu.Unlock()
	if saveErr != nil {
		return "", false, saveErr
	}

	if needAssemble {
		assembled, asmErr := assembleStudioCandidate(ctx, repo, latest)
		if asmErr != nil {
			return "", false, fmt.Errorf("assemble Studio candidate after advancing to g%d: %w", nextGen, asmErr)
		}
		c.mu.Lock()
		reloaded, relFound, relErr := c.cards.loadOpenBuild()
		if relErr != nil {
			c.mu.Unlock()
			return "", false, relErr
		}
		if relFound && reloaded.AttemptID == current.AttemptID && reloaded.BaseGeneration == nextGen && reloaded.PendingBaseGen == nil && allSlicesCheckedAt(reloaded) {
			reloaded.AssembledCommit = assembled
			if err := c.cards.saveOpenBuild(reloaded); err != nil {
				c.mu.Unlock()
				return "", false, err
			}
		}
		c.mu.Unlock()
	}
	return nextBaseCommit, callerRebased, nil
}

// clearPendingBaseGeneration clears an uncommitted PendingBaseGen record when
// commitManifestBaseGeneration failed before creating the g<k+1> ref.
func (c *ControlPlane) clearPendingBaseGeneration(attemptID string, nextGen int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found || saved.AttemptID != attemptID ||
		saved.PendingBaseGen == nil || saved.PendingBaseGen.Generation != nextGen {
		return
	}
	saved.PendingBaseGen = nil
	if saveErr := c.cards.saveOpenBuild(saved); saveErr != nil {
		otel.Handle(saveErr)
	}
}

// transplantAndRecheckSlice transplants sl.SliceCommit onto nextBaseCommit,
// verifies slice ownership and containerized go test on the immutable commit
// object, and updates refs/heads/highbay/build-<n>-<svc> without corrupting any
// checked-out worktree.
func (c *ControlPlane) transplantAndRecheckSlice(
	ctx context.Context,
	workspace, repo, prefix string,
	buildNumber int,
	attemptID string,
	nextGen int,
	prevBaseCommit, nextBaseCommit string,
	sl sliceAssignment,
) transplantedSliceOutcome {
	newCommit, conflict, err := testwriter.TransplantOntoBase(ctx, repo, prevBaseCommit, nextBaseCommit, sl.SliceCommit)
	if err != nil || conflict {
		msg := "Transplant onto updated base_generation conflicted; rebase and re-run check_project."
		if err != nil {
			msg = fmt.Sprintf("Transplant onto updated base_generation failed: %v", err)
		}
		return transplantedSliceOutcome{passed: false, finding: msg}
	}
	sliceBranch := testwriter.SliceBranch(buildNumber, sl.ServiceKey)
	_, disallowed, treeDigest, err := testwriter.CheckSliceOwnedPaths(ctx, repo, prefix, nextBaseCommit, newCommit, sl.ServiceKey)
	if err != nil || len(disallowed) > 0 {
		updated, syncErr := syncOrUpdateSliceBranch(ctx, workspace, repo, sliceBranch, sl.SliceCommit, newCommit)
		if syncErr != nil {
			otel.Handle(syncErr)
		}
		return transplantedSliceOutcome{
			passed:        false,
			branchUpdated: updated,
			finding:       "Transplanted slice violated owned path rules.",
		}
	}
	if err := c.verifyExportedSliceTest(ctx, repo, prefix, newCommit, sl.ServiceKey); err != nil {
		updated, syncErr := syncOrUpdateSliceBranch(ctx, workspace, repo, sliceBranch, sl.SliceCommit, newCommit)
		if syncErr != nil {
			otel.Handle(syncErr)
		}
		return transplantedSliceOutcome{
			passed:        false,
			branchUpdated: updated,
			finding:       fmt.Sprintf("Slice %s failed go test under base_generation g%d: %v", sl.ServiceKey, nextGen, err),
		}
	}
	updated, syncErr := syncOrUpdateSliceBranch(ctx, workspace, repo, sliceBranch, sl.SliceCommit, newCommit)
	if syncErr != nil {
		otel.Handle(syncErr)
	}
	return transplantedSliceOutcome{
		passed:        true,
		branchUpdated: updated,
		sliceCommit:   newCommit,
		treeDigest:    treeDigest,
		proofDigest:   computeSliceProofDigest(attemptID, nextGen, sl.ServiceKey, newCommit, treeDigest, "transplant"),
	}
}

// verifyExportedSliceTest exports sliceCommit into a scratch tree and runs the
// containerized check helper scoped to serviceKey so transplanted checked
// slices never execute agent-written tests outside Highbay's check boundary.
func (c *ControlPlane) verifyExportedSliceTest(
	ctx context.Context, repo, prefix, sliceCommit, serviceKey string,
) (retErr error) {
	if c.checker == nil || c.checkWorkDir == "" {
		return errors.New("check_project is not configured on this server")
	}
	stageDir, err := os.MkdirTemp(c.cards.dir, "studio-recheck-*")
	if err != nil {
		return err
	}
	defer func() {
		if rmErr := os.RemoveAll(stageDir); rmErr != nil {
			otel.Handle(rmErr)
		}
	}()
	treeDir := filepath.Join(stageDir, "tree")
	if err := os.MkdirAll(treeDir, 0o700); err != nil {
		return err
	}
	if err := exportCommitToDir(ctx, repo, sliceCommit, filepath.Join(stageDir, "recheck.index"), treeDir); err != nil {
		return err
	}

	op := &checkOperation{id: newOperationID(), grantFD: -1, workspaceFD: -1}
	defer func() { retErr = errors.Join(retErr, op.closeLive()) }()
	if err := op.openExportedSliceTree(treeDir, prefix); err != nil {
		return err
	}

	op.dir = filepath.Join(c.checkWorkDir, op.id)
	lock, err := lockNewOperationDir(op.dir)
	if err != nil {
		return err
	}
	spec := checkHelperSpec{
		Tool:            checkToolProject,
		OpID:            op.id,
		Dir:             op.dir,
		GrantRoot:       op.grantRoot,
		WorkspaceRel:    op.workspaceRel,
		WorkspaceDev:    op.workspaceID.dev,
		WorkspaceIno:    op.workspaceID.ino,
		GoProxyEnv:      c.goProxyEnv,
		ModuleCacheDir:  c.checkModuleCacheDir,
		CheckTimeout:    c.checkTimeout,
		StoredEvaluator: c.storedEvaluator(),
		SliceServiceKey: serviceKey,
		TraceContext:    map[string]string{},
	}
	propagation.TraceContext{}.Inject(ctx, propagation.MapCarrier(spec.TraceContext))
	result, err := c.startCheckHelper(ctx, spec, lock, op)
	if err != nil {
		return err
	}
	if result.Check == nil || !result.Check.Passed {
		msg := "slice check failed"
		if result.Check != nil && result.Check.Message != "" {
			msg = clipText(strings.TrimSpace(result.Check.Message), 512)
		}
		return errors.New(msg)
	}
	return nil
}

// verifyBaseManifestInvariants checks that updating root {go.mod, go.sum}
// preserves the agreed DesignDeps and ContractFilesClosure byte-for-byte.
func (c *ControlPlane) verifyBaseManifestInvariants(
	ctx context.Context,
	repo, prefix, prevBaseCommit string,
	saved buildFile,
	newManifests map[string]string,
) error {
	agreedDesign, err := decodeDesignSource(saved.DesignSource)
	if err != nil {
		return err
	}
	evalAfter, err := c.evaluator.EvaluateSystem(ctx, agreedDesign, newManifests)
	if err != nil {
		return genhighbay.MakeUnprocessable(fmt.Errorf(
			"updated dependencies failed 4-layer design evaluation: %w", err,
		))
	}
	if evalAfter.Outcome == designeval.OutcomeFailed {
		return genhighbay.MakeUnprocessable(errors.New(
			"updated dependencies introduced 4-layer design compile errors; restored previous go.mod and go.sum",
		))
	}
	if !maps.Equal(evalAfter.DesignDeps, saved.DesignDeps) {
		return genhighbay.MakeUnprocessable(errors.New(
			"update_dependencies may add runtime libraries only and cannot alter design/framework module versions (DesignDeps changed); restored previous go.mod and go.sum. Ask the Architect to revise the Change Card if design dependencies must change",
		))
	}

	stageDir, err := os.MkdirTemp(c.cards.dir, "studio-closure-*")
	if err != nil {
		return err
	}
	defer func() {
		if rmErr := os.RemoveAll(stageDir); rmErr != nil {
			otel.Handle(rmErr)
		}
	}()
	treeDir := filepath.Join(stageDir, "tree")
	if err := os.MkdirAll(treeDir, 0o700); err != nil {
		return err
	}
	if err := exportCommitToDir(ctx, repo, prevBaseCommit, filepath.Join(stageDir, "closure.index"), treeDir); err != nil {
		return err
	}
	modDir := filepath.Join(treeDir, filepath.FromSlash(prefix))
	prevGoModBytes, err := os.ReadFile(filepath.Join(modDir, "go.mod"))
	if err != nil {
		return fmt.Errorf("read previous base go.mod: %w", err)
	}
	if err := verifyPreservedGoModRequirements(prevGoModBytes, newManifests["go.mod"]); err != nil {
		return err
	}
	prevClosure, err := readContractClosureFromDir(modDir)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"), []byte(newManifests["go.mod"]), 0o600); err != nil {
		return err
	}
	if sum, ok := newManifests["go.sum"]; ok {
		if err := os.WriteFile(filepath.Join(modDir, "go.sum"), []byte(sum), 0o600); err != nil {
			return err
		}
	} else if rmErr := os.Remove(filepath.Join(modDir, "go.sum")); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return rmErr
	}
	modRoot, err := os.OpenRoot(modDir)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := modRoot.Close(); closeErr != nil {
			otel.Handle(closeErr)
		}
	}()
	snapFiles, err := designeval.ReadModuleSnapshotFromRoot(modDir, modRoot)
	if err != nil {
		return err
	}
	generated, err := c.evaluator.Generate(ctx, snapFiles)
	if err != nil {
		return genhighbay.MakeUnprocessable(fmt.Errorf("regenerate contracts under updated manifests: %w", err))
	}
	if _, err := genpublish.Publish(ctx, modRoot, generated); err != nil {
		return err
	}
	nextClosure, err := readContractClosureFromDir(modDir)
	if err != nil {
		return err
	}
	if !maps.Equal(prevClosure, nextClosure) {
		return genhighbay.MakeUnprocessable(errors.New(
			"updated dependencies altered generated ContractFilesClosure bytes; restored previous go.mod and go.sum",
		))
	}
	return nil
}

// commitManifestBaseGeneration idempotently creates immutable
// refs/heads/highbay/base-<n>-g<gen> as a child of prevBaseCommit updating only
// root go.mod and go.sum. If the ref already exists with the same parent and
// tree (for example after a crash during PendingBaseGen), it returns that
// existing commit without overwriting the ref.
func (c *ControlPlane) commitManifestBaseGeneration(
	ctx context.Context,
	repo, prefix, prevBaseCommit string,
	buildNumber, gen int,
	goMod, goSum string,
) (string, error) {
	tmpDir, err := os.MkdirTemp(c.cards.dir, "studio-manifest-idx-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if rmErr := os.RemoveAll(tmpDir); rmErr != nil {
			otel.Handle(rmErr)
		}
	}()
	indexPath := filepath.Join(tmpDir, "index")
	if _, err := runGitWithIndex(ctx, repo, indexPath, nil, "read-tree", prevBaseCommit); err != nil {
		return "", err
	}
	modBlob, err := runGitWithIndex(ctx, repo, indexPath, []byte(goMod), "hash-object", "-w", "--stdin")
	if err != nil {
		return "", err
	}
	modPath := prefix + "go.mod"
	if _, err := runGitWithIndex(ctx, repo, indexPath, nil, "update-index", "--add", "--cacheinfo", "100644,"+modBlob+","+modPath); err != nil {
		return "", err
	}
	sumPath := prefix + "go.sum"
	if goSum != "" {
		sumBlob, sErr := runGitWithIndex(ctx, repo, indexPath, []byte(goSum), "hash-object", "-w", "--stdin")
		if sErr != nil {
			return "", sErr
		}
		if _, err := runGitWithIndex(ctx, repo, indexPath, nil, "update-index", "--add", "--cacheinfo", "100644,"+sumBlob+","+sumPath); err != nil {
			return "", err
		}
	} else {
		if _, err := runGitWithIndex(ctx, repo, indexPath, nil, "update-index", "--force-remove", "--", sumPath); err != nil {
			return "", err
		}
	}
	treeOID, err := runGitWithIndex(ctx, repo, indexPath, nil, "write-tree")
	if err != nil {
		return "", err
	}
	baseBranch := testwriter.BaseBranch(buildNumber, gen)
	if existingBytes, revErr := runGitRead(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+baseBranch+"^{commit}"); revErr == nil {
		existing := strings.TrimSpace(string(existingBytes))
		parentBytes, pErr := runGitRead(ctx, repo, "rev-parse", "--verify", existing+"^1")
		existingTreeBytes, tErr := runGitRead(ctx, repo, "rev-parse", "--verify", existing+"^{tree}")
		if pErr == nil && tErr == nil &&
			strings.TrimSpace(string(parentBytes)) == prevBaseCommit &&
			strings.TrimSpace(string(existingTreeBytes)) == treeOID {
			return existing, nil
		}
		return "", fmt.Errorf("immutable base ref %s already exists at %s with different parent or tree", baseBranch, existing)
	} else {
		var exit *exec.ExitError
		if !errors.As(revErr, &exit) || exit.ExitCode() != 1 {
			return "", revErr
		}
	}
	commit, err := runGitWithIndex(ctx, repo, indexPath, nil, "commit-tree", "--no-gpg-sign", treeOID, "-p", prevBaseCommit, "-m", "Advance Studio build base "+baseBranch)
	if err != nil {
		return "", err
	}
	zeroOID := strings.Repeat("0", len(commit))
	if _, err := runGitWrite(ctx, repo, "update-ref", "refs/heads/"+baseBranch, commit, zeroOID); err != nil {
		return "", err
	}
	return commit, nil
}

// triggerTestWriterOnlyVerification starts verification directly against
// highbay/base-<n>-g0 once a |S| == 0 Tester-only build's tests are accepted.
// Callers invoke it after releasing reportMu and workingCopyTurn.
func (c *ControlPlane) triggerTestWriterOnlyVerification(ctx context.Context, saved buildFile) {
	if _, none := c.verifier.(noVerification); none {
		return
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.trigger_test_writer_only_verification")
	defer span.End()

	c.mu.RLock()
	record, found, err := c.cards.load(saved.ChangeID)
	c.mu.RUnlock()
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "load change card for TestWriterOnly verification")
		return
	}
	if !found || record.owner == "" {
		return
	}
	verifyCtx := WithPrincipal(ctx, Principal{ID: record.owner, Kind: CallerBuilder})
	payload := &genhighbay.VerifyChangePayload{
		ChangeID:        saved.ChangeID,
		RequestRevision: saved.RequestRevision,
		CandidateCommit: saved.AssembledCommit,
	}
	backoffs := []time.Duration{0, 100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond}
	var lastErr error
	for _, wait := range backoffs {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				span.RecordError(ctx.Err())
				span.SetStatus(codes.Error, "canceled before TestWriterOnly verification started")
				return
			case <-timer.C:
			}
		}
		if _, vErr := c.VerifyChange(verifyCtx, payload); vErr == nil {
			return
		} else {
			lastErr = vErr
			var refusal *goa.ServiceError
			if errors.As(vErr, &refusal) && (refusal.Name == "conflict" || refusal.Name == "working_copy_busy") {
				continue
			}
			break
		}
	}
	if lastErr != nil {
		span.RecordError(lastErr)
		span.SetStatus(codes.Error, "start TestWriterOnly verification")
	}
}
