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
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// transplantedSliceOutcome records the result of transplanting and re-checking
	// a previously verified slice onto highbay/base-<n>-g<k+1>.
	transplantedSliceOutcome struct {
		// passed reports whether both Git transplant and slice go test succeeded.
		passed bool
		// sliceCommit is the transplanted commit prepared for the current base.
		sliceCommit string
		// treeDigest is the Git tree OID of sliceCommit.
		treeDigest string
		// proofDigest binds the transplanted slice check to the new base generation.
		proofDigest string
		// finding describes why transplant or re-check failed when passed is false.
		finding string
		// conflictPaths records the files Git could not carry into the new base.
		conflictPaths []string
	}
)

// applyCommittedBaseGeneration publishes the common base before any editing
// copy adopts it. Active assignments keep their old editing base until then.
func applyCommittedBaseGeneration(
	saved *buildFile,
	nextGen int,
	nextBaseCommit string,
	transplanted map[string]transplantedSliceOutcome,
	queuedEditingBases map[string]int,
) {
	if saved.BaseCommits == nil {
		saved.BaseCommits = make(map[int]string)
	}
	saved.BaseGeneration = nextGen
	saved.BaseCommits[nextGen] = nextBaseCommit
	saved.PendingBaseGen = nil
	saved.AssembledCommit = ""
	saved.AutoVerifyFailure = nil
	now := time.Now().UTC()

	for i := range saved.Slices {
		sl := &saved.Slices[i]
		sl.ConflictPaths = nil
		switch sl.State {
		case "queued":
			editingBase, hasBranch := queuedEditingBases[sl.ServiceKey]
			if hasBranch {
				sl.BaseGeneration = editingBase
			}
			if hasBranch || sl.PendingBaseGen != nil {
				sl.awaitNewBase(nextGen)
			} else {
				sl.BaseGeneration = nextGen
			}
		case "active", "needs_changes":
			sl.awaitNewBase(nextGen)
		case "checked":
			outcome, ok := transplanted[sl.ServiceKey]
			if ok && outcome.passed {
				source := sl.checkedBranchSource()
				sl.BaseGeneration = nextGen
				sl.PendingBaseGen = nil
				sl.SliceCommit = outcome.sliceCommit
				sl.SourceBranch = nil
				if source.Commit != sl.SliceCommit {
					sl.SourceBranch = &source
				}
				sl.TreeDigest = outcome.treeDigest
				sl.ProofDigest = outcome.proofDigest
				sl.Findings = nil
				sl.FindingCount = 0
				sl.LastCheckAt = &now
			} else {
				sl.State = "queued"
				sl.WorkerSlot = -1
				sl.WorkerHandle = ""
				sl.BaseGeneration = sl.checkedBranchSource().BaseGeneration
				sl.awaitNewBase(nextGen)
				sl.SliceCommit = ""
				sl.SourceBranch = nil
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
				sl.ConflictPaths = outcome.conflictPaths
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
		if isWorkingSliceState(sl.State) && sl.WorkerSlot >= 0 {
			busySlots[sl.WorkerSlot] = true
		}
	}
	for _, ws := range saved.WorkerSlots {
		if busySlots[ws.Slot] {
			continue
		}
		if claimed, _ := claimQueuedSliceForSlot(saved, ws.Slot, ws.Handle, ""); claimed != "" {
			busySlots[ws.Slot] = true
		}
	}
}

// readContractClosureFromDir reads all ContractFilesClosure files under modDir.
func readContractClosureFromDir(modDir, entryDir string) (map[string]string, error) {
	closure := make(map[string]string)
	err := filepath.WalkDir(modDir, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && full != modDir {
				return filepath.SkipDir
			}
			if full != modDir {
				if _, err := os.Lstat(filepath.Join(full, "go.mod")); err == nil {
					return filepath.SkipDir
				} else if !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
			return nil
		}
		rel, rErr := filepath.Rel(modDir, full)
		if rErr != nil {
			return rErr
		}
		slashRel := filepath.ToSlash(rel)
		if !designeval.IsContractClosurePath(slashRel, entryDir) {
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

// reconcilePendingBaseGeneration finishes an interrupted g<k> -> g<k+1> transition
// recorded in PendingBaseGen on startup after checkWorkDir is initialized and
// before worker supervision starts.
func (c *ControlPlane) reconcilePendingBaseGeneration(ctx context.Context) error {
	workspace := c.currentWorkspaceDir()
	c.baseGenMu.Lock()
	defer c.baseGenMu.Unlock()
	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	c.mu.RUnlock()
	if err != nil || !found || saved.PendingBaseGen == nil || saved.TargetSetup.State == "stopped" {
		return err
	}

	timeout := layoutReadTimeout
	if c.checkTimeout > 0 {
		timeout = max(timeout, c.checkTimeout+time.Minute)
	}
	work, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err = c.resumePendingBaseGeneration(work, workspace)
	if err == nil {
		return nil
	}
	c.mu.RLock()
	saved, found, savedErr := c.cards.loadOpenBuild()
	c.mu.RUnlock()
	if savedErr == nil && found && saved.PendingBaseGen != nil && saved.PendingBaseGen.Target != nil && saved.TargetSetup.State == "stopped" {
		return nil
	}
	return errors.Join(err, savedErr)
}

// resumePendingBaseGeneration replays a saved transition before new dependency
// work begins. The caller holds baseGenMu and binds the workspace.
func (c *ControlPlane) resumePendingBaseGeneration(ctx context.Context, workspace string) error {
	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	if err == nil && found && saved.PendingBaseGen != nil {
		found, err = c.activeBuildFound(saved, found)
	}
	c.mu.RUnlock()
	if err != nil || !found || saved.PendingBaseGen == nil {
		return err
	}
	if !saved.canPreparePendingSetup() {
		return genhighbay.MakeConflict(errors.New("The Build setup is stopped. The project owner must review it before dependency updates can continue."))
	}
	repo, prefix, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		if target := saved.PendingBaseGen.Target; target != nil {
			err = errors.Join(err, c.stopDependencyTarget(target.ID, "prepare_base", err))
		}
		return err
	}
	_, err = c.completePendingBaseGeneration(ctx, repo, prefix, saved)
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
	if ready.sliceServiceKey == "" {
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
	if saved.BaseGeneration != ready.build.file.BaseGeneration || saved.PendingBaseGen != nil || len(saved.PendingTargets) != 0 {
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
	if !curFound || current.AttemptID != saved.AttemptID || current.BaseGeneration != prevGen ||
		current.PendingBaseGen != nil || len(current.PendingTargets) != 0 {
		c.mu.Unlock()
		return genhighbay.MakeConflict(errors.New(
			"Another base_generation transition completed concurrently; call update_dependencies again.",
		))
	}
	if current.Paused {
		c.mu.Unlock()
		return pausedBuildWork()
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
	if target := current.newestAcceptedTarget(); target != nil {
		id, err := newStudioAttemptID()
		if err != nil {
			c.mu.Unlock()
			return err
		}
		dependencyTarget := *target
		dependencyTarget.ID, dependencyTarget.Cause = id, buildTargetDependencies
		current.PendingBaseGen.Target = &dependencyTarget
		current.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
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
	published, err := c.completePendingBaseGeneration(work, ready.repo, prefix, current)
	if err != nil && published.Number == 0 {
		return err
	}
	nextBranch := testwriter.BaseBranch(saved.Number, nextGen)
	nextBaseCommit := published.CurrentBaseCommit()
	status := fmt.Sprintf(" Advanced Studio base generation to %s (%s).", nextBranch, nextBaseCommit[:12])
	if err != nil {
		recordBuildError(trace.SpanFromContext(ctx), err, "make dependency target durable")
		status += " A storage error prevented Highbay from confirming the saved base is durable. Call get_builder_assignment to read the current assignment."
	} else {
		status += c.adoptDependencyBase(work, ready, published, changed, res)
	}
	res.Message = strings.TrimSpace(clipText(res.Message, maxCheckMessageBytes-len(status))) + status
	return nil
}

// adoptDependencyBase uses the ordinary Builder update for the requesting
// copy after publication. A refusal here cannot unpublish the shared base.
func (c *ControlPlane) adoptDependencyBase(
	ctx context.Context, ready builderReadyCopy, published buildFile, changed []string, res *genhighbay.UpdateDependenciesResult,
) string {
	const assignmentRead = "get_builder_assignment"
	const reread = " Call " + assignmentRead + " to read the current assignment."
	index := activeSliceIndexForSlot(published, ready.slot)
	if index < 0 || published.Slices[index].ServiceKey != ready.sliceServiceKey {
		return reread
	}
	role := testwriter.BuilderSlotRole(ready.slot)
	copy, found, err := testwriter.OpenCopy(ctx, c.activeWorkspaceDir, role)
	if err != nil || !found {
		if err != nil && !errors.Is(err, testwriter.ErrFolderInUse) {
			recordBuildError(trace.SpanFromContext(ctx), err, "open the Builder working copy")
		}
		return reread
	}
	slice := published.Slices[index]
	if err := c.rebaseActiveSliceCopy(ctx, copy, role, published, slice, assignmentRead); err != nil {
		switch refusal := requestErrorOwner(err).(type) {
		case *genhighbay.CopyOffBranch:
			return " " + refusal.Message
		case *goa.ServiceError:
			if refusal.Name == "working_copy_busy" {
				return " " + refusal.Message
			}
		}
		recordBuildError(trace.SpanFromContext(ctx), err, "adopt the published dependency base")
		return reread
	}
	res.FilesWritten = append(res.FilesWritten, changed...)
	slices.Sort(res.FilesWritten)
	if _, err := c.saveSliceBase(published, ready.slot, slice.ServiceKey, published.BaseGeneration); err != nil {
		recordBuildError(trace.SpanFromContext(ctx), err, "save the Builder's new editing base")
		return fmt.Sprintf(" Updated %s in your working copy.%s", strings.Join(changed, ", "), reread)
	}
	return fmt.Sprintf(" Updated %s in your working copy.", strings.Join(changed, ", "))
}

// completePendingBaseGeneration publishes the saved base, computes updated
// proofs for checked slices, then installs the results. A canceled proof
// pass leaves the saved transition available to replay.
func (c *ControlPlane) completePendingBaseGeneration(
	ctx context.Context,
	repo, prefix string,
	current buildFile,
) (publishedBuild buildFile, err error) {
	pending := *current.PendingBaseGen
	prevGen := current.BaseGeneration
	prevBaseCommit := current.BaseCommits[prevGen]
	nextGen := pending.Generation
	step := "prepare_base"
	defer func() {
		if err == nil || publishedBuild.Number > 0 || pending.Target == nil {
			return
		}
		// Go commands that may still run outrank a shutdown: the saved stop
		// keeps the next server from replaying the recheck beside them, and
		// its reason names no folder.
		span := trace.SpanFromContext(ctx)
		fault, stopped := unconfirmedStopFault(span, err, "Build setup")
		if stopped {
			err = fault
		} else if c.serverCtx.Err() != nil {
			return
		}
		saveErr := c.stopDependencyTarget(pending.Target.ID, step, err)
		if stopped {
			if saveErr != nil {
				span.RecordError(saveErr)
			}
			return
		}
		err = errors.Join(err, saveErr)
	}()

	nextBaseCommit, err := c.publishPendingStudioBase(ctx, repo, prefix, current.AttemptID, nextGen)
	if err != nil {
		return buildFile{}, err
	}
	step = "carry_work"

	// Resolve and test each transplant before taking the state lock for Git
	// publication. The user can drop the build during these checks.
	transplanted := make(map[string]transplantedSliceOutcome)
	next := current.sliceCheckTarget()
	next.BaseCommit = nextBaseCommit
	if pending.Target != nil {
		next.buildTarget = *pending.Target
	}
	for _, sl := range current.Slices {
		if err := ctx.Err(); err != nil {
			return buildFile{}, err
		}
		if sl.State == "checked" {
			outcome, stopped := c.transplantAndRecheckSlice(
				ctx, repo, prefix, next, nextGen, prevBaseCommit, sl, current.DesignDeps,
			)
			if stopped != nil {
				return buildFile{}, stopped
			}
			transplanted[sl.ServiceKey] = outcome
		}
	}

	c.mu.Lock()
	locked := true
	defer func() {
		if locked {
			c.mu.Unlock()
		}
	}()
	latest, err := c.currentPendingStudioBase(current.AttemptID, nextGen)
	if err != nil {
		return buildFile{}, err
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	if err := work.Err(); err != nil {
		return buildFile{}, err
	}
	queuedBases, err := queuedEditingBaseGenerations(work, repo, latest, latest.Slices)
	if err != nil {
		return buildFile{}, err
	}

	for _, sl := range latest.Slices {
		if err := work.Err(); err != nil {
			return buildFile{}, err
		}
		if outcome := transplanted[sl.ServiceKey]; sl.State == "checked" && outcome.passed {
			outcome, err = retainTransplantedStudioSlice(work, repo, latest, nextGen, nextBaseCommit, sl, outcome)
			if err != nil {
				return buildFile{}, err
			}
			transplanted[sl.ServiceKey] = outcome
		}
	}
	if err := work.Err(); err != nil {
		return buildFile{}, err
	}
	applyCommittedBaseGeneration(&latest, nextGen, nextBaseCommit, transplanted, queuedBases)
	if pending.Target != nil {
		published := publishedBuildTarget{
			buildTarget: *pending.Target, BaseCommit: nextBaseCommit,
			UsesExistingSuite: latest.existingSuiteCommit() != "",
		}
		latest.Targets = append(latest.Targets, published)
		latest.TestWriter, latest.ReportNumber = testWriterAssignment{State: testsAssigned}, 0
		latest.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
		if len(latest.PendingTargets) == 0 {
			latest.TargetSetup = buildTargetSetup{State: "ready"}
		}
	}
	if allSlicesCheckedAt(latest) {
		assembled, asmErr := assembleStudioCandidate(work, repo, latest)
		if asmErr != nil {
			return buildFile{}, fmt.Errorf("assemble Studio candidate after advancing to g%d: %w", nextGen, asmErr)
		}
		latest.AssembledCommit = assembled
		latest.AutoVerifyFailure = nil
	}
	saveErr := c.cards.saveOpenBuild(latest)
	if !savePublished(saveErr) {
		return buildFile{}, saveErr
	}
	c.clearAllUnconsumedChecks()
	autoVerify := readyForAutoVerification(latest, c.storedEvaluator())
	locked = false
	c.mu.Unlock()
	if autoVerify && saveErr == nil {
		c.scheduleAutoVerification()
	}
	return latest, saveErr
}

// stopDependencyTarget keeps the accepted manifests and records where their
// preparation stopped, even if another agreement was accepted meanwhile.
func (c *ControlPlane) stopDependencyTarget(id, step string, failure error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found || saved.PendingBaseGen == nil || saved.PendingBaseGen.Target == nil ||
		saved.PendingBaseGen.Target.ID != id {
		return err
	}
	saved.TargetSetup = buildTargetSetup{
		State: "stopped", Step: step, Reason: stoppedBuildReason(failure),
	}
	return c.cards.saveOpenBuild(saved)
}

// verifyExportedSliceTest exports sliceCommit into a scratch tree and runs the
// native check helper scoped to serviceKey with the new target's import
// inventory, go.mod and assignments. A previous check cannot waive a new issue.
func (c *ControlPlane) verifyExportedSliceTest(
	ctx context.Context, repo, prefix string, next buildTargetTransition, sliceCommit, serviceKey string,
	changed []string,
) (retErr error) {
	if c.checkHelper == nil || c.checkWorkDir == "" {
		return errors.New("check_project is not configured on this server")
	}
	invBytes, goModBytes, baseModules, _, err := readStudioBaseCheckInputs(ctx, repo, prefix, next.BaseCommit, serviceKey)
	if err != nil {
		return err
	}
	entryDir, err := draftEntryAt(ctx, repo, prefix, next.BaseCommit)
	if err != nil {
		return err
	}
	knownImports, err := c.sliceServiceImports(ctx, repo, prefix, next, serviceKey)
	if err != nil {
		return err
	}
	replacementPackages, refusal, err := studioNestedChanges(goModBytes, baseModules, changed)
	if err != nil {
		return err
	}
	if refusal != "" {
		return errors.New(refusal)
	}
	op := &checkOperation{id: newOperationID(), grantFD: -1, workspaceFD: -1}
	op.dir = filepath.Join(c.checkWorkDir, op.id)
	lock, err := lockNewOperationDir(op.dir)
	if err != nil {
		return err
	}
	defer func() {
		retErr = errors.Join(retErr, op.closeLive())
		if lock != nil {
			retErr = errors.Join(retErr, discardUnstartedCheck(lock))
		}
	}()
	if err := op.prepareScratch(lock, ""); err != nil {
		return err
	}
	source := op.workPath("src")
	if err := os.Mkdir(source, 0o700); err != nil {
		return err
	}
	if err := exportCommitToDir(ctx, repo, sliceCommit, source); err != nil {
		return err
	}
	if err := op.openExportedSliceTree(source, prefix); err != nil {
		return err
	}

	spec := checkHelperSpec{
		Tool:                      checkToolProject,
		OpID:                      op.id,
		Dir:                       op.dir,
		GrantRoot:                 op.grantRoot,
		WorkspaceRel:              op.workspaceRel,
		WorkspaceDev:              op.workspaceID.dev,
		WorkspaceIno:              op.workspaceID.ino,
		CheckTimeout:              c.checkTimeout,
		StoredEvaluator:           c.storedEvaluator(),
		SliceServiceKey:           serviceKey,
		StudioImportInventory:     invBytes,
		StudioBaseGoMod:           goModBytes,
		StudioEntryDir:            entryDir,
		StudioBaseModules:         baseModules,
		StudioReplacementPackages: replacementPackages,
		StudioKnownImports:        knownImports,
		TraceContext:              map[string]string{},
	}
	propagation.TraceContext{}.Inject(ctx, propagation.MapCarrier(spec.TraceContext))
	helperLock := lock
	lock = nil
	result, err := c.startCheckHelper(ctx, spec, helperLock, op)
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
	agreedDesign, entryDir, err := c.cards.readAuthoredDesignInputs(ctx, saved.DesignCommit)
	if err != nil {
		return nil, err
	}
	evalAfter, err := c.evaluateSystemAt(ctx, repo, prefix, prevBaseCommit, "", designeval.SystemSnapshot{
		Authored: agreedDesign, Manifests: newManifests, EntryDir: entryDir,
	})
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
			"updated dependencies failed system design evaluation: %w", err,
		))
	}
	if evalAfter.Outcome == designeval.OutcomeFailed {
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"updated dependencies introduced system design compile errors",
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
	if err := exportCommitToDir(ctx, repo, prevBaseCommit, treeDir); err != nil {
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
	prevClosure, err := readContractClosureFromDir(modDir, entryDir)
	if err != nil {
		return nil, err
	}
	inventory, err := importguard.ParseInventory([]byte(prevClosure[importguard.InventoryPath]))
	if err != nil {
		return nil, fmt.Errorf("read service locations from the previous Build base: %w", err)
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
	snapFiles, err := designeval.ReadModuleSnapshotFromRoot(ctx, modDir, modRoot)
	if err != nil {
		return nil, err
	}
	snapshot := designeval.ModuleSnapshot{Files: snapFiles, Source: designeval.SourceFromRoot(modRoot)}
	generated, err := c.evaluator.GenerateSavedProject(ctx, snapshot, entryDir, inventory)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("regenerate contracts under updated manifests: %w", err))
	}
	if _, err := genpublish.Publish(ctx, modRoot, generated); err != nil {
		return nil, err
	}
	nextClosure, err := readContractClosureFromDir(modDir, entryDir)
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

// readyForAutoVerification reports whether a Studio build has both an
// assembled candidate and accepted/configured tests so the server can start
// verification directly without waiting on a Builder turn.
func readyForAutoVerification(saved buildFile, storedEvaluator bool) bool {
	if saved.Paused || saved.AssembledCommit == "" {
		return false
	}
	if saved.TargetSetup.State != "ready" {
		return false
	}
	if !saved.TestWriterOnly && !allSlicesCheckedAt(saved) {
		return false
	}
	return storedEvaluator || saved.existingSuiteCommit() != "" || saved.TestWriter.State == testsAccepted
}

// scheduleAutoVerification runs level-triggered verification reconciliation on
// the server lifetime under checkWork so Close waits for it and no caller holds
// working-copy turns across verification start.
func (c *ControlPlane) scheduleAutoVerification() {
	if c.verifier == nil {
		return
	}
	if _, none := c.verifier.(noVerification); none {
		return
	}
	if c.serverCtx == nil || c.serverCtx.Err() != nil {
		return
	}
	c.work.start(checkWork, func() {
		c.reconcileAutoVerification(c.serverCtx)
	})
}

// reconcileAutoVerification is the single level-triggered owner that starts
// verification against the saved open build whenever its assembled candidate
// and tests are ready and no verification run for those exact inputs exists
// yet. Callers invoke it after releasing c.mu, reportMu, and workingCopyTurn.
func (c *ControlPlane) reconcileAutoVerification(ctx context.Context) {
	if c.verifier == nil {
		return
	}
	if _, none := c.verifier.(noVerification); none {
		return
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.reconcile_auto_verification")
	defer span.End()

	backoffs := []time.Duration{0, 100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond}
	var current buildFile
	var lastErr error
	for _, wait := range backoffs {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				span.RecordError(ctx.Err())
				span.SetStatus(codes.Error, "canceled before automatic verification started")
				return
			case <-timer.C:
			}
		}
		c.mu.RLock()
		loaded, hasCurrent, curErr := c.cards.loadOpenBuild()
		if curErr == nil && hasCurrent {
			hasCurrent, curErr = c.activeBuildFound(loaded, hasCurrent)
		}
		var record storedChangeCard
		var found bool
		var recErr error
		var alreadyExists bool
		var missingTestsRunID string
		var existsErr error
		if curErr == nil && hasCurrent {
			record, found, recErr = c.cards.load(loaded.ChangeID)
		}
		if curErr == nil && recErr == nil && hasCurrent && found && record.owner != "" &&
			c.usableBuild(loaded) && readyForAutoVerification(loaded, c.storedEvaluator()) &&
			(loaded.AutoVerifyFailure == nil || loaded.AutoVerifyFailure.AssembledCommit != loaded.AssembledCommit) {
			principal := Principal{ID: record.owner, Kind: CallerUser}
			alreadyExists, missingTestsRunID, existsErr = c.currentVerificationRunsLocked(principal, loaded)
		}
		c.mu.RUnlock()
		if curErr != nil || recErr != nil || existsErr != nil {
			loadErr := errors.Join(curErr, recErr, existsErr)
			span.RecordError(loadErr)
			span.SetStatus(codes.Error, "load build for automatic verification")
			return
		}
		if !hasCurrent || !found || record.owner == "" || !c.usableBuild(loaded) {
			return
		}
		if !readyForAutoVerification(loaded, c.storedEvaluator()) {
			return
		}
		if loaded.AutoVerifyFailure != nil && loaded.AutoVerifyFailure.AssembledCommit == loaded.AssembledCommit {
			return
		}
		if missingTestsRunID != "" {
			principal := Principal{ID: record.owner, Kind: CallerUser}
			if err := c.prepareMissingStoryTests(ctx, principal, loaded, missingTestsRunID); err != nil {
				span.RecordError(err)
				span.SetStatus(codes.Error, "prepare missing Story tests")
			}
			return
		}
		if alreadyExists {
			return
		}
		current = loaded
		span.SetAttributes(attribute.String("highbay.change_id", current.ChangeID))
		principal := Principal{ID: record.owner, Kind: CallerUser}
		if _, _, vErr := c.acceptVerificationRunWithDedupe(ctx, principal, current, current.AssembledCommit, span, true); vErr == nil {
			return
		} else {
			if errors.Is(vErr, errStartupReviewNeeded) {
				return
			}
			lastErr = vErr
			var refusal *goa.ServiceError
			if errors.As(vErr, &refusal) && (refusal.Name == "conflict" || refusal.Name == "working_copy_busy") {
				continue
			}
			break
		}
	}
	if lastErr == nil || current.AssembledCommit == "" || ctx.Err() != nil || (c.serverCtx != nil && c.serverCtx.Err() != nil) {
		return
	}
	span.RecordError(lastErr)
	span.SetStatus(codes.Error, "start automatic verification")
	reason := boundedBuildReason(testwriter.WithoutAbsolutePaths(lastErr.Error()))
	failedAt := time.Now().UTC()
	c.mu.Lock()
	if latest, ok, loadErr := c.cards.loadOpenBuild(); loadErr == nil && ok &&
		latest.ChangeID == current.ChangeID && latest.StartedAt.Equal(current.StartedAt) &&
		latest.AssembledCommit == current.AssembledCommit && sameAcceptedTarget(latest, current) {
		latest.AutoVerifyFailure = &autoVerifyFailure{
			AssembledCommit: current.AssembledCommit,
			Reason:          reason,
			FailedAt:        failedAt,
		}
		if saveErr := c.cards.saveOpenBuild(latest); saveErr != nil {
			span.RecordError(saveErr)
		}
	}
	c.mu.Unlock()
}
