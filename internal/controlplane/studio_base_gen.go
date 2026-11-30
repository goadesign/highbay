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
	"path/filepath"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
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
func applyCommittedBaseGeneration(
	saved *buildFile,
	nextGen int,
	nextBaseCommit, newGoMod string,
	callerSlot int,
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
			sl.BaseGeneration = nextGen
			sl.PendingBaseGen = nil
		case "active":
			if sl.WorkerSlot == callerSlot {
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
				sl.SliceCommit = outcome.sliceCommit
				sl.TreeDigest = outcome.treeDigest
				sl.ProofDigest = outcome.proofDigest
				sl.LastCheckAt = &now
			} else {
				sl.State = "queued"
				sl.WorkerSlot = -1
				sl.WorkerHandle = ""
				sl.BaseGeneration = nextGen
				sl.PendingBaseGen = nil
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
// the next queued slice in declaration order.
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
				saved.Slices[i].BaseGeneration = saved.BaseGeneration
				saved.Slices[i].PendingBaseGen = nil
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

// sliceTestTargets returns the Go package patterns check_project tests inside modRoot
// when SliceServiceKey is set on a Studio slice build, excluding sibling services
// under services/<other>/, authored DSL packages, and the Tester's eval/ module.
func sliceTestTargets(modRoot, sliceServiceKey string) []string {
	if sliceServiceKey == "" {
		return []string{"./..."}
	}
	targets := []string{"./services/" + sliceServiceKey + "/..."}
	entries, err := os.ReadDir(modRoot)
	if err != nil {
		return targets
	}
	hasRootGo := false
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			if strings.HasSuffix(name, ".go") {
				hasRootGo = true
			}
			continue
		}
		if strings.HasPrefix(name, ".") {
			continue
		}
		switch name {
		case "services", "eval", "design", "diagram", "docs", "skills", "ui":
			continue
		default:
			if dirHasGoFiles(filepath.Join(modRoot, name)) {
				targets = append(targets, "./"+name+"/...")
			}
		}
	}
	if hasRootGo {
		targets = append([]string{"."}, targets...)
	}
	return targets
}

// dirHasGoFiles reports whether dir or any non-hidden descendant directory
// contains at least one .go source file.
func dirHasGoFiles(dir string) bool {
	found := false
	walkErr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && p != dir && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".go") {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	if walkErr != nil {
		otel.Handle(walkErr)
	}
	return found
}

// reconcilePendingBaseGeneration finishes an interrupted g<k> -> g<k+1> transition
// recorded in PendingBaseGen on startup before worker supervision starts.
func (c *ControlPlane) reconcilePendingBaseGeneration(ctx context.Context) error {
	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	c.mu.RUnlock()
	if err != nil || !found || !saved.StudioBuild || saved.PendingBaseGen == nil {
		return err
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	workspace, _, _ := c.currentWorkspaceTarget()
	repo, prefix, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return err
	}
	pending := *saved.PendingBaseGen
	prevCommit := saved.BaseCommits[saved.BaseGeneration]
	nextCommit, err := c.commitManifestBaseGeneration(
		work, repo, prefix, prevCommit, saved.Number, pending.Generation, pending.GoMod, pending.GoSum,
	)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current, curFound, err := c.cards.loadOpenBuild()
	if err != nil || !curFound || current.AttemptID != saved.AttemptID || current.PendingBaseGen == nil ||
		current.PendingBaseGen.Generation != pending.Generation {
		return err
	}
	applyCommittedBaseGeneration(&current, pending.Generation, nextCommit, pending.GoMod, -1, nil)
	return c.cards.saveOpenBuild(current)
}

// finishStudioDependencyUpdate validates and commits highbay/base-<n>-g<k+1>
// when update_dependencies modified root go.mod or go.sum in a Studio slice copy.
func (c *ControlPlane) finishStudioDependencyUpdate(
	ctx context.Context,
	ready builderReadyCopy,
	res *genhighbay.UpdateDependenciesResult,
) error {
	if !ready.build.file.StudioBuild || res == nil || len(res.FilesWritten) == 0 {
		return nil
	}
	c.baseGenMu.Lock()
	defer c.baseGenMu.Unlock()

	c.mu.RLock()
	saved, found, err := c.cards.loadOpenBuild()
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	if !found || saved.AttemptID != ready.build.file.AttemptID {
		return nil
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
	_, prefix, err := resolveStarterRepo(ctx, c.activeWorkspaceDir)
	if err != nil {
		return err
	}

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
	if !curFound || current.AttemptID != saved.AttemptID || current.BaseGeneration != prevGen {
		c.mu.Unlock()
		return genhighbay.MakeConflict(errors.New(
			"Another base_generation transition completed concurrently; call update_dependencies again.",
		))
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

	nextBaseCommit, err := c.commitManifestBaseGeneration(
		ctx, ready.repo, prefix, prevBaseCommit, saved.Number, nextGen,
		newManifests["go.mod"], newManifests["go.sum"],
	)
	if err != nil {
		return err
	}

	// Restore go.mod/go.sum in caller's worktree to prevBaseCommit so caller's
	// slice branch rebases cleanly onto nextBaseCommit without uncommitted manifest diffs.
	if err := restoreCopyManifestsFromCommit(ctx, ready.repo, prefix, prevBaseCommit, ready.folder); err != nil {
		return err
	}
	callerSlot := ready.slot
	if ready.sliceServiceKey != "" {
		role := testwriter.BuilderSlotRole(callerSlot)
		sliceBranch := testwriter.SliceBranch(saved.Number, ready.sliceServiceKey)
		wc, hasCopy, openErr := testwriter.OpenCopy(ctx, c.activeWorkspaceDir, role)
		if openErr == nil && hasCopy {
			_, _, _, rebaseErr := wc.RebaseSliceOntoBase(ctx, role, sliceBranch, prevBaseCommit, nextBaseCommit)
			if rebaseErr != nil {
				return rebaseErr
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
			ctx, ready.repo, prefix, saved.Number, current.AttemptID, nextGen, prevBaseCommit, nextBaseCommit, sl,
		)
		transplanted[sl.ServiceKey] = outcome
	}

	c.mu.Lock()
	latest, latFound, err := c.cards.loadOpenBuild()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	if !latFound || latest.AttemptID != saved.AttemptID {
		c.mu.Unlock()
		return nil
	}
	applyCommittedBaseGeneration(&latest, nextGen, nextBaseCommit, newManifests["go.mod"], callerSlot, transplanted)
	if allSlicesCheckedAt(latest) {
		assembled, asmErr := assembleStudioCandidate(ctx, ready.repo, latest)
		if asmErr == nil {
			latest.AssembledCommit = assembled
		}
	}
	saveErr := c.cards.saveOpenBuild(latest)
	c.mu.Unlock()
	if saveErr != nil {
		return saveErr
	}
	res.Message = strings.TrimSpace(res.Message) + fmt.Sprintf(
		" Advanced Studio base generation to %s (%s).",
		testwriter.BaseBranch(saved.Number, nextGen), nextBaseCommit[:12],
	)
	return nil
}

// transplantAndRecheckSlice transplants sl.SliceCommit onto nextBaseCommit and
// compiles/tests ./services/<svc>/... against the new root manifests.
func (c *ControlPlane) transplantAndRecheckSlice(
	ctx context.Context,
	repo, prefix string,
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
	if _, err := runGitWrite(ctx, repo, "update-ref", "refs/heads/"+sliceBranch, newCommit); err != nil {
		return transplantedSliceOutcome{passed: false, finding: err.Error()}
	}
	_, disallowed, treeDigest, err := testwriter.CheckSliceOwnedPaths(ctx, repo, prefix, nextBaseCommit, newCommit, sl.ServiceKey)
	if err != nil || len(disallowed) > 0 {
		return transplantedSliceOutcome{passed: false, finding: "Transplanted slice violated owned path rules."}
	}
	if err := c.verifyExportedSliceTest(ctx, repo, prefix, newCommit, sl.ServiceKey); err != nil {
		return transplantedSliceOutcome{
			passed:  false,
			finding: fmt.Sprintf("Slice %s failed go test under base_generation g%d: %v", sl.ServiceKey, nextGen, err),
		}
	}
	return transplantedSliceOutcome{
		passed:      true,
		sliceCommit: newCommit,
		treeDigest:  treeDigest,
		proofDigest: computeSliceProofDigest(attemptID, nextGen, sl.ServiceKey, newCommit, treeDigest, "transplant"),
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
	op.grantFD, err = unix.Openat(unix.AT_FDCWD, treeDir, openDirFlags, 0)
	if err != nil {
		return fmt.Errorf("open exported slice tree: %w", err)
	}
	rel := strings.Trim(filepath.ToSlash(prefix), "/")
	if rel == "" {
		rel = "."
	}
	op.workspaceRel = rel
	op.workspaceFD, err = openDirAt(op.grantFD, op.workspaceRel)
	if err != nil {
		return fmt.Errorf("open exported slice module: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(op.workspaceFD, &st); err != nil {
		return err
	}
	op.workspaceID = fileID{dev: uint64(st.Dev), ino: st.Ino}
	op.grantRoot, err = abspath.FDPath(op.grantFD)
	if err != nil {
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
	if len(saved.DesignDeps) > 0 && !maps.Equal(evalAfter.DesignDeps, saved.DesignDeps) {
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

// commitManifestBaseGeneration creates refs/heads/highbay/base-<n>-g<gen> as a
// child of prevBaseCommit updating only root go.mod and go.sum.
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
	commit, err := runGitWithIndex(ctx, repo, indexPath, nil, "commit-tree", "--no-gpg-sign", treeOID, "-p", prevBaseCommit, "-m", "Advance Studio build base "+baseBranch)
	if err != nil {
		return "", err
	}
	if _, err := runGitWrite(ctx, repo, "update-ref", "refs/heads/"+baseBranch, commit); err != nil {
		return "", err
	}
	return commit, nil
}

// triggerTestWriterOnlyVerification starts verification directly against
// highbay/base-<n>-g0 once a |S| == 0 Tester-only build's tests are accepted.
func (c *ControlPlane) triggerTestWriterOnlyVerification(ctx context.Context, saved buildFile) {
	if _, none := c.verifier.(noVerification); none {
		return
	}
	c.mu.RLock()
	record, found, err := c.cards.load(saved.ChangeID)
	c.mu.RUnlock()
	if err != nil || !found || record.owner == "" {
		return
	}
	verifyCtx := WithPrincipal(ctx, Principal{ID: record.owner, Kind: CallerBuilder})
	if _, vErr := c.VerifyChange(verifyCtx, &genhighbay.VerifyChangePayload{
		ChangeID:        saved.ChangeID,
		RequestRevision: saved.RequestRevision,
		CandidateCommit: saved.AssembledCommit,
	}); vErr != nil {
		trace.SpanFromContext(ctx).RecordError(vErr)
	}
}
