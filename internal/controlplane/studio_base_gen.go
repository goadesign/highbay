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
				"update_dependencies on a Studio slice copy may only add runtime dependencies and cannot remove existing requirement %s %s (which may be used by sibling services)",
				r.Mod.Path, r.Mod.Version,
			))
		}
		if semver.IsValid(r.Mod.Version) && semver.IsValid(got) && semver.Compare(got, r.Mod.Version) < 0 {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"update_dependencies on a Studio slice copy cannot downgrade existing requirement %s from %s to %s",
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
				"update_dependencies on a Studio slice copy cannot alter existing replace directive for %s",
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
	workspace := c.currentWorkspaceDir()
	c.baseGenMu.Lock()
	defer c.baseGenMu.Unlock()

	timeout := layoutReadTimeout
	if c.checkTimeout > 0 {
		timeout = max(timeout, c.checkTimeout+time.Minute)
	}
	work, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return c.resumePendingBaseGeneration(work, workspace)
}

// resumePendingBaseGeneration replays a saved transition before new dependency
// work begins. The caller holds baseGenMu and binds the workspace.
func (c *ControlPlane) resumePendingBaseGeneration(ctx context.Context, workspace string) error {
	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	if err == nil && found && saved.StudioBuild && saved.PendingBaseGen != nil {
		found, err = c.activeBuildFound(saved, found)
	}
	c.mu.RUnlock()
	if err != nil || !found || !saved.StudioBuild || saved.PendingBaseGen == nil {
		return err
	}
	repo, prefix, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		return err
	}
	_, _, err = c.completePendingBaseGeneration(ctx, workspace, repo, prefix, saved, -1, "")
	return err
}

// finishStudioDependencyUpdate validates the helper's proposed root manifests
// and records them in the shared base before moving any clean Builder copy.
// The caller holds baseGenMu from readiness through this step so each proposal
// extends the same base generation from which it was resolved.
func (c *ControlPlane) finishStudioDependencyUpdate(
	ctx context.Context,
	ready builderReadyCopy,
	res *genhighbay.UpdateDependenciesResult,
	newManifests map[string]string,
) error {
	if !ready.build.file.StudioBuild || ready.sliceServiceKey == "" {
		return errors.New("the check helper proposed Studio base manifests outside a Studio slice")
	}

	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	if !found || saved.AttemptID != ready.build.file.AttemptID {
		return genhighbay.MakeConflict(errors.New("The build changed while update_dependencies ran. Read the current assignment before retrying."))
	}
	_, prefix, err := resolveStarterRepo(ctx, c.activeWorkspaceDir)
	if err != nil {
		return err
	}
	if saved.BaseGeneration != ready.build.file.BaseGeneration || saved.PendingBaseGen != nil {
		return genhighbay.MakeConflict(errors.New(
			"The shared Studio base changed while update_dependencies ran. Read the current assignment before retrying.",
		))
	}

	prevGen := saved.BaseGeneration
	prevBaseCommit := saved.BaseCommits[prevGen]

	// Verify that DesignDeps and ContractFilesClosure remain byte-for-byte invariant.
	changed, err := c.verifyBaseManifestInvariants(ctx, ready.repo, prefix, prevBaseCommit, saved, newManifests)
	if err != nil {
		return err
	}
	if len(changed) == 0 {
		status := " The shared Studio base already contains these manifests."
		res.Message = strings.TrimSpace(clipText(res.Message, maxCheckMessageBytes-len(status))) + status
		return nil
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
		return genhighbay.MakeConflict(errors.New(
			"Another base_generation transition completed concurrently; call update_dependencies again.",
		))
	}
	active, activeErr := c.activeBuildFound(current, curFound)
	if activeErr != nil || !active {
		c.mu.Unlock()
		if activeErr != nil {
			return activeErr
		}
		return genhighbay.MakeNoBuild(errors.New("The user dropped this Studio build. Stop work on the dropped build."))
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return err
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

	// Recording the transition accepts it. Finish under the server's time
	// limit and retain the record for recovery if the server stops.
	work, cancel := c.checkDeadline(context.WithoutCancel(ctx))
	defer cancel()
	nextBaseCommit, callerRebased, err := c.completePendingBaseGeneration(
		work, c.activeWorkspaceDir, ready.repo, prefix, current, ready.slot, ready.sliceServiceKey,
	)
	if err != nil {
		return err
	}
	nextBranch := testwriter.BaseBranch(saved.Number, nextGen)
	var status string
	if callerRebased {
		res.FilesWritten = append(res.FilesWritten, changed...)
		slices.Sort(res.FilesWritten)
		status = fmt.Sprintf(
			" Advanced Studio base generation to %s (%s) and updated %s in your working copy.",
			nextBranch, nextBaseCommit[:12], strings.Join(changed, ", "),
		)
	} else {
		status = fmt.Sprintf(
			" Advanced Studio base generation to %s (%s), but your working copy could not rebase automatically. Review git status, commit your intended changes under services/%s/, and set aside any other edits before calling check_project or get_builder_assignment again.",
			nextBranch, nextBaseCommit[:12], ready.sliceServiceKey,
		)
	}
	res.Message = strings.TrimSpace(clipText(res.Message, maxCheckMessageBytes-len(status))) + status
	return nil
}

// completePendingBaseGeneration publishes the saved base, computes updated
// proofs for checked slices, then installs the results. A canceled proof
// pass leaves the saved transition available to replay.
func (c *ControlPlane) completePendingBaseGeneration(
	ctx context.Context,
	workspace, repo, prefix string,
	current buildFile,
	callerSlot int,
	callerSliceServiceKey string,
) (nextBaseCommit string, callerRebased bool, err error) {
	pending := *current.PendingBaseGen
	prevGen := current.BaseGeneration
	prevBaseCommit := current.BaseCommits[prevGen]
	nextGen := pending.Generation

	nextBaseCommit, err = c.publishPendingStudioBase(ctx, repo, prefix, current.AttemptID, nextGen)
	if err != nil {
		return "", false, err
	}

	// Resolve and test each transplant before taking the state lock for Git
	// publication. The user can drop the build during these checks.
	transplanted := make(map[string]transplantedSliceOutcome)
	for _, sl := range current.Slices {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		if sl.State == "checked" {
			transplanted[sl.ServiceKey] = c.transplantAndRecheckSlice(
				ctx, repo, prefix, nextGen, prevBaseCommit, nextBaseCommit, sl,
			)
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	latest, err := c.currentPendingStudioBase(current.AttemptID, nextGen)
	if err != nil {
		return "", false, err
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	if err := work.Err(); err != nil {
		return "", false, err
	}

	rebasedCallerSlot := -1
	if callerSlot >= 0 && callerSliceServiceKey != "" {
		role := testwriter.BuilderSlotRole(callerSlot)
		sliceBranch := testwriter.SliceBranch(current.Number, callerSliceServiceKey)
		wc, hasCopy, openErr := testwriter.OpenCopy(work, workspace, role)
		if openErr != nil {
			return "", false, openErr
		}
		if hasCopy {
			outcome, _, _, rebaseErr := wc.RebaseSliceOntoBase(work, role, sliceBranch, prevBaseCommit, nextBaseCommit)
			if rebaseErr != nil {
				return "", false, rebaseErr
			}
			if outcome == testwriter.SliceRebased {
				rebasedCallerSlot = callerSlot
				callerRebased = true
			}
		}
	}
	for _, sl := range latest.Slices {
		if err := work.Err(); err != nil {
			return "", false, err
		}
		if outcome := transplanted[sl.ServiceKey]; sl.State == "checked" && outcome.sliceCommit != "" {
			branch := testwriter.SliceBranch(latest.Number, sl.ServiceKey)
			transplanted[sl.ServiceKey] = publishTransplantedStudioSlice(
				work, workspace, repo, nextBaseCommit, branch, latest.AttemptID, nextGen, sl, outcome,
			)
		}
	}
	if err := work.Err(); err != nil {
		return "", false, err
	}
	applyCommittedBaseGeneration(&latest, prevGen, nextGen, nextBaseCommit, pending.GoMod, rebasedCallerSlot, transplanted)
	if allSlicesCheckedAt(latest) {
		assembled, asmErr := assembleStudioCandidate(work, repo, latest)
		if asmErr != nil {
			return "", false, fmt.Errorf("assemble Studio candidate after advancing to g%d: %w", nextGen, asmErr)
		}
		latest.AssembledCommit = assembled
	}
	if err := c.cards.saveOpenBuild(latest); err != nil {
		return "", false, err
	}
	return nextBaseCommit, callerRebased, nil
}

// publishPendingStudioBase serializes the immutable ref write with DropBuild,
// which records the refs that exist when the build is dropped.
func (c *ControlPlane) publishPendingStudioBase(
	ctx context.Context, repo, prefix, attemptID string, nextGen int,
) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.currentPendingStudioBase(attemptID, nextGen)
	if err != nil {
		return "", err
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	pending := saved.PendingBaseGen
	base, err := c.commitManifestBaseGeneration(
		work, repo, prefix, saved.CurrentBaseCommit(), saved.Number, nextGen, pending.GoMod, pending.GoSum,
	)
	if err == nil {
		return base, nil
	}
	// Git can publish the ref before an error or cancellation reaches us.
	// Only a successful exact ref listing can establish that it is absent.
	ref := "refs/heads/" + testwriter.BaseBranch(saved.Number, nextGen)
	names, readErr := runGitRead(work, repo, "for-each-ref", "--format=%(refname)", ref)
	if readErr == nil && !slices.Contains(strings.Split(string(names), "\n"), ref) {
		saved.PendingBaseGen = nil
		err = errors.Join(err, c.cards.saveOpenBuild(saved))
	}
	return "", err
}

// currentPendingStudioBase verifies the transition against the current build
// and its drop provenance. The caller holds c.mu until Git and the record
// changes it intends to make have finished.
func (c *ControlPlane) currentPendingStudioBase(attemptID string, nextGen int) (buildFile, error) {
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return buildFile{}, err
	}
	if !found || saved.AttemptID != attemptID || saved.PendingBaseGen == nil ||
		saved.PendingBaseGen.Generation != nextGen {
		return buildFile{}, genhighbay.MakeConflict(errors.New("The shared Studio base changed. Read the current assignment before retrying."))
	}
	active, err := c.activeBuildFound(saved, found)
	if err != nil {
		return buildFile{}, err
	}
	if !active {
		return buildFile{}, genhighbay.MakeNoBuild(errors.New("The user dropped this Studio build. Stop work on the dropped build."))
	}
	return saved, nil
}

// transplantAndRecheckSlice transplants sl.SliceCommit onto nextBaseCommit,
// verifies ownership and tests on the immutable commit object. Branches and
// worktrees stay available to the user while these checks run.
func (c *ControlPlane) transplantAndRecheckSlice(
	ctx context.Context,
	repo, prefix string,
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
	_, disallowed, treeDigest, err := testwriter.CheckSliceOwnedPaths(ctx, repo, prefix, nextBaseCommit, newCommit, sl.ServiceKey)
	if err != nil || len(disallowed) > 0 {
		return transplantedSliceOutcome{finding: "Transplanted slice violated owned path rules."}
	}
	outcome := transplantedSliceOutcome{sliceCommit: newCommit, treeDigest: treeDigest}
	if err := c.verifyExportedSliceTest(ctx, repo, prefix, newCommit, sl.ServiceKey); err != nil {
		outcome.finding = fmt.Sprintf("Slice %s failed go test under base_generation g%d: %v", sl.ServiceKey, nextGen, err)
		return outcome
	}
	outcome.passed = true
	return outcome
}

// publishTransplantedStudioSlice installs a checked proposal. A replay may
// find an earlier checkout of the same validated tree with a different commit
// timestamp. Its proof binds the commit actually on the branch.
func publishTransplantedStudioSlice(
	ctx context.Context,
	workspace, repo, nextBase, branch, attemptID string,
	nextGen int,
	slice sliceAssignment,
	outcome transplantedSliceOutcome,
) transplantedSliceOutcome {
	updated, syncErr := syncOrUpdateSliceBranch(ctx, workspace, repo, branch, slice.SliceCommit, outcome.sliceCommit)
	if !updated {
		ref := "refs/heads/" + branch
		raw, readErr := runGitRead(ctx, repo, "show", "--no-patch", "--format=%H%n%T", "--end-of-options", ref)
		fields := strings.Fields(string(raw))
		if readErr == nil && len(fields) == 2 && fields[1] == outcome.treeDigest {
			var ancestorErr error
			updated, ancestorErr = buildCommitInHistory(ctx, repo, nextBase, fields[0])
			if updated {
				outcome.sliceCommit = fields[0]
				syncErr = nil
			} else {
				syncErr = errors.Join(syncErr, ancestorErr)
			}
		} else {
			syncErr = errors.Join(syncErr, readErr)
		}
	}
	if syncErr != nil {
		otel.Handle(syncErr)
	}
	outcome.branchUpdated = updated
	if !updated {
		outcome.passed = false
		if outcome.finding == "" {
			outcome.finding = "The checked slice could not move to the new base. Preserve your edits and check it again."
		}
	}
	if outcome.passed {
		outcome.proofDigest = computeSliceProofDigest(
			attemptID, nextGen, slice.ServiceKey, outcome.sliceCommit, outcome.treeDigest, "transplant",
		)
	}
	return outcome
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

// verifyBaseManifestInvariants identifies changed root manifests and checks
// that they preserve the agreed design dependencies and generated contracts.
func (c *ControlPlane) verifyBaseManifestInvariants(
	ctx context.Context,
	repo, prefix, prevBaseCommit string,
	saved buildFile,
	newManifests map[string]string,
) ([]string, error) {
	agreedDesign, err := decodeDesignSource(saved.DesignSource)
	if err != nil {
		return nil, err
	}
	evalAfter, err := c.evaluator.EvaluateSystem(ctx, agreedDesign, newManifests)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
			"updated dependencies failed 4-layer design evaluation: %w", err,
		))
	}
	if evalAfter.Outcome == designeval.OutcomeFailed {
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"updated dependencies introduced 4-layer design compile errors",
		))
	}
	if !maps.Equal(evalAfter.DesignDeps, saved.DesignDeps) {
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"update_dependencies may add runtime libraries only and cannot alter design/framework module versions (DesignDeps changed). Ask the Architect to revise the Change Card if design dependencies must change",
		))
	}

	stageDir, err := os.MkdirTemp(c.cards.dir, "studio-closure-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		if rmErr := os.RemoveAll(stageDir); rmErr != nil {
			otel.Handle(rmErr)
		}
	}()
	treeDir := filepath.Join(stageDir, "tree")
	if err := os.MkdirAll(treeDir, 0o700); err != nil {
		return nil, err
	}
	if err := exportCommitToDir(ctx, repo, prevBaseCommit, filepath.Join(stageDir, "closure.index"), treeDir); err != nil {
		return nil, err
	}
	modDir := filepath.Join(treeDir, filepath.FromSlash(prefix))
	var changed []string
	for _, name := range []string{"go.mod", "go.sum"} {
		before, beforeOK, err := readNoFollow(modDir, name)
		if err != nil {
			return nil, fmt.Errorf("read previous base %s: %w", name, err)
		}
		after, afterOK := newManifests[name]
		if name == "go.mod" {
			if !beforeOK {
				return nil, errors.New("the previous Studio base has no go.mod")
			}
			if err := verifyPreservedGoModRequirements(before, after); err != nil {
				return nil, err
			}
		}
		if beforeOK != afterOK || string(before) != after {
			changed = append(changed, name)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	prevClosure, err := readContractClosureFromDir(modDir)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"), []byte(newManifests["go.mod"]), 0o600); err != nil {
		return nil, err
	}
	if sum, ok := newManifests["go.sum"]; ok {
		if err := os.WriteFile(filepath.Join(modDir, "go.sum"), []byte(sum), 0o600); err != nil {
			return nil, err
		}
	} else if rmErr := os.Remove(filepath.Join(modDir, "go.sum")); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return nil, rmErr
	}
	modRoot, err := os.OpenRoot(modDir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := modRoot.Close(); closeErr != nil {
			otel.Handle(closeErr)
		}
	}()
	snapFiles, err := designeval.ReadModuleSnapshotFromRoot(modDir, modRoot)
	if err != nil {
		return nil, err
	}
	generated, err := c.evaluator.Generate(ctx, snapFiles)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("regenerate contracts under updated manifests: %w", err))
	}
	if _, err := genpublish.Publish(ctx, modRoot, generated); err != nil {
		return nil, err
	}
	nextClosure, err := readContractClosureFromDir(modDir)
	if err != nil {
		return nil, err
	}
	if !maps.Equal(prevClosure, nextClosure) {
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"updated dependencies altered generated ContractFilesClosure bytes",
		))
	}
	return changed, nil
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
