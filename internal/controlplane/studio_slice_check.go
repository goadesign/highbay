// This file owns Studio slice check snapshotting (exporting clean immutable
// commits before running check_project so concurrent edits cannot race the
// tested tree), slice ownership verification, verified slice proof recording,
// automatic queued-slice assignment, and Git-tree candidate assembly onto
// highbay/build-<n>.
package controlplane

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/verify/candidate"
)

type (
	// studioSliceCheckSnapshot captures the pre-check slice copy state so a
	// sealable clean check runs against Highbay's private immutable export of
	// commit rather than a live Builder working copy that could change mid-check.
	studioSliceCheckSnapshot struct {
		// clean reports that the slice copy was clean on sliceBranch before the
		// check helper started.
		clean bool
		// commit is the sliceBranch commit inspected before the check started.
		commit string
		// baseGen and baseCommit record the base generation tested.
		baseGen    int
		baseCommit string
		// prefix is the repository-relative module directory prefix.
		prefix string
		// importInventory holds immutable gen/highbay_imports.json bytes from baseCommit.
		importInventory []byte
		// baseGoMod holds immutable go.mod bytes from baseCommit so check_project
		// never runs package type-checking against a tampered working-tree go.mod.
		baseGoMod []byte
		// baseModules names nested modules already present in the base generation.
		baseModules []string
		// replacementPackages are changed package directories resolved by the
		// root Go module and checked in the same immutable snapshot.
		replacementPackages []importguard.ReplacementPackage
		// pathRefusal names an edit the slice cannot make.
		pathRefusal string
		// stageDir and treeDir hold the private exported commit tree when clean.
		stageDir string
		treeDir  string
	}
)

// maxSliceFailureMessageBytes bounds the saved summary returned on assignment reads.
const maxSliceFailureMessageBytes = 512

// sliceTestTargets returns the Go package patterns check_project and additive
// Studio update_dependencies operate on inside modRoot when SliceServiceKey is
// set, excluding sibling services under services/<other>/, authored DSL
// packages, and the Tester's eval/ module.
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

// dirHasGoFiles reports whether dir contains Go source covered by a recursive
// package pattern issued from the root module.
func dirHasGoFiles(dir string) bool {
	found := false
	walkErr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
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

// createStudioCandidateCommit merges all verified slice commits onto
// saved.BaseCommits[saved.BaseGeneration] inside the Git object store without
// updating any branch reference, so c.mu need not be held during tree merges.
func createStudioCandidateCommit(ctx context.Context, repo string, saved buildFile) (string, error) {
	baseCommit := saved.BaseCommits[saved.BaseGeneration]
	sliceCommits := make(map[string]string, len(saved.Slices))
	for _, sl := range saved.Slices {
		sliceCommits[sl.ServiceKey] = sl.SliceCommit
	}
	msg := fmt.Sprintf("Assemble verified Studio slices for change %s (base g%d)", saved.ChangeID, saved.BaseGeneration)
	return testwriter.CreateCandidateCommit(ctx, repo, baseCommit, sliceCommits, msg)
}

// publishStudioCandidateRef atomically updates refs/heads/highbay/build-<n> to
// candidateOID while c.mu is held.
func publishStudioCandidateRef(ctx context.Context, repo string, saved buildFile, candidateOID string) error {
	targetBranch := testwriter.BuilderRole.Branch(saved.Number)
	expectedOld := saved.AssembledCommit
	if expectedOld == "" {
		if tipOut, err := runGitRead(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+targetBranch+"^{commit}"); err == nil {
			expectedOld = strings.TrimSpace(string(tipOut))
		}
	}
	return testwriter.PublishBranchRef(ctx, repo, targetBranch, candidateOID, expectedOld)
}

// assembleStudioCandidate merges all verified slice commits onto
// saved.BaseCommits[saved.BaseGeneration] and updates refs/heads/highbay/build-<n>.
func assembleStudioCandidate(ctx context.Context, repo string, saved buildFile) (string, error) {
	candidateOID, err := createStudioCandidateCommit(ctx, repo, saved)
	if err != nil {
		return "", err
	}
	if err := publishStudioCandidateRef(ctx, repo, saved, candidateOID); err != nil {
		return "", err
	}
	return candidateOID, nil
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

// studioImportGuardEnv constructs the offline, read-only Go environment for
// running importguard.CheckService inside a check helper. It pins GOOS=linux
// so host-side package loading matches the Linux download/test containers. When
// the download container populated modCacheDir, GOMODCACHE points to it with
// GOENV=off; otherwise host GOMODCACHE is retained offline (GOPROXY=off) so
// mocked-container unit tests resolve cached modules without network access.
func studioImportGuardEnv(modCacheDir, goCacheDir string) []string {
	useModCache := false
	if modCacheDir != "" {
		if info, err := os.Stat(filepath.Join(modCacheDir, "cache", "download")); err == nil && info.IsDir() {
			useModCache = true
		}
	}
	base := os.Environ()
	env := make([]string, 0, len(base)+10)
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch key {
		case "GOPROXY", "CGO_ENABLED", "GOCACHE", "GOTELEMETRY", "GOWORK", "GOFLAGS", "GOTOOLCHAIN", "GOPACKAGESDRIVER", "GOOS", "GOARCH", "GO111MODULE", "GOEXPERIMENT", "GOENV":
			continue
		case "GOMODCACHE":
			if useModCache {
				continue
			}
		}
		env = append(env, entry)
	}
	env = append(env,
		"GOOS=linux",
		"GO111MODULE=on",
		"GOEXPERIMENT=",
		"GOPROXY=off",
		"CGO_ENABLED=0",
		"GOCACHE="+goCacheDir,
		"GOTELEMETRY=off",
	)
	if useModCache {
		env = append(env, "GOENV=off", "GOMODCACHE="+modCacheDir)
	}
	return env
}

// scrubCheckGuardText removes check-helper scratch roots (including symlink-
// resolved variants such as macOS /private/var) and any remaining host absolute
// paths from importguard diagnostics before writing them to captured output.
func scrubCheckGuardText(text, modRoot, opDir string) string {
	clean := text
	for _, root := range []string{modRoot, opDir} {
		if root == "" {
			continue
		}
		clean = strings.ReplaceAll(clean, root+string(filepath.Separator), "")
		clean = strings.ReplaceAll(clean, root, ".")
		if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != "" && resolved != root {
			clean = strings.ReplaceAll(clean, resolved+string(filepath.Separator), "")
			clean = strings.ReplaceAll(clean, resolved, ".")
		}
	}
	return testwriter.WithoutAbsolutePaths(clean)
}

// formatImportGuardFinding formats one importguard.Finding for captured check
// output without leaking host paths.
func formatImportGuardFinding(f importguard.Finding) string {
	loc := f.Package
	if f.File != "" {
		loc = f.File
	}
	if f.Symbol != "" {
		loc += " (" + f.Symbol + ")"
	}
	return fmt.Sprintf("%s: %s", loc, f.Message)
}

// readStudioBaseCheckInputs reads immutable gen/highbay_imports.json and go.mod
// from baseCommit and verifies that serviceKey is declared in the inventory.
func readStudioBaseCheckInputs(
	ctx context.Context, repo, prefix, baseCommit, serviceKey string,
) (invBytes, goModBytes []byte, baseModules []string, err error) {
	if baseCommit == "" {
		return nil, nil, nil, errors.New("Studio build is missing base commit")
	}
	cleanPrefix := strings.Trim(filepath.ToSlash(prefix), "/")
	invPath := path.Join(cleanPrefix, importguard.InventoryPath)
	invBytes, hasInv, err := readGitBlob(ctx, repo, baseCommit, invPath)
	if err != nil {
		return nil, nil, nil, err
	}
	if !hasInv {
		return nil, nil, nil, fmt.Errorf("Studio base commit %s is missing %s", baseCommit[:min(12, len(baseCommit))], importguard.InventoryPath)
	}
	inv, err := importguard.ParseInventory(invBytes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse Studio base %s: %w", importguard.InventoryPath, err)
	}
	if _, ok := inv[serviceKey]; !ok {
		return nil, nil, nil, fmt.Errorf("Studio base %s does not declare service %q", importguard.InventoryPath, serviceKey)
	}
	goModPath := path.Join(cleanPrefix, "go.mod")
	goModBytes, hasGoMod, err := readGitBlob(ctx, repo, baseCommit, goModPath)
	if err != nil {
		return nil, nil, nil, err
	}
	if !hasGoMod {
		return nil, nil, nil, fmt.Errorf("Studio base commit %s is missing go.mod", baseCommit[:min(12, len(baseCommit))])
	}
	files, err := lsCommittedTreeEntries(ctx, repo, baseCommit, cleanPrefix)
	if err != nil {
		return nil, nil, nil, err
	}
	return invBytes, goModBytes, nestedModuleDirs(files), nil
}

// prepareStudioSliceCheckSnapshot inspects ready's slice working copy before
// launching check_project. It reads immutable gen/highbay_imports.json and
// go.mod from baseCommit so check_project enforces package boundaries and
// external client mocks against the agreed base generation in both working-tree
// and clean-commit modes. When the working copy is clean on sliceBranch, it
// exports that exact immutable commit into a private scratch directory under
// c.cards.dir so the check helper tests only the commit that can be sealed.
func (c *ControlPlane) prepareStudioSliceCheckSnapshot(
	ctx context.Context, ready builderReadyCopy,
) (*studioSliceCheckSnapshot, error) {
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	_, prefix, err := resolveStarterRepo(work, c.activeWorkspaceDir)
	if err != nil {
		return nil, err
	}
	role := testwriter.BuilderSlotRole(ready.slot)
	wc, hasCopy, err := testwriter.OpenCopy(work, c.activeWorkspaceDir, role)
	if err != nil {
		return nil, err
	}
	if !hasCopy {
		return nil, errors.New("Studio slice working copy is missing")
	}
	facts, err := wc.Facts(work)
	if err != nil {
		return nil, err
	}
	svc := ready.sliceServiceKey
	sliceBranch := testwriter.SliceBranch(ready.build.file.Number, svc)
	baseGen := ready.build.file.BaseGeneration
	baseCommit := ready.build.file.BaseCommits[baseGen]
	invBytes, goModBytes, baseModules, err := readStudioBaseCheckInputs(work, ready.repo, prefix, baseCommit, svc)
	if err != nil {
		return nil, err
	}
	tipBytes, err := runGitRead(work, ready.repo, "rev-parse", "--verify", "refs/heads/"+sliceBranch+"^{commit}")
	if err != nil {
		return nil, err
	}
	headCommit := strings.TrimSpace(string(tipBytes))
	changed, _, _, err := testwriter.CheckSliceOwnedPaths(work, ready.repo, prefix, baseCommit, headCommit, svc)
	if err != nil {
		return nil, err
	}
	if facts.UncommittedCount > 0 {
		dirty, _, err := testwriter.CheckSliceWorkingTreePaths(work, ready.repo, ready.copyRoot, prefix, baseCommit, svc)
		if err != nil {
			return nil, err
		}
		changed = append(changed, dirty...)
	}
	packages, refusal, err := studioNestedChanges(goModBytes, baseModules, changed)
	if err != nil {
		return nil, err
	}
	if refusal == "" && len(designeval.ReadOnlyDesignPackages(ready.build.file.DesignDeps, svc)) > 0 {
		refusal, err = c.designPackageSliceRefusal(work, ready, prefix, baseCommit, headCommit,
			facts.UncommittedCount != 0, changed)
		if err != nil {
			return nil, err
		}
	}
	snap := &studioSliceCheckSnapshot{
		commit:              headCommit,
		baseGen:             baseGen,
		baseCommit:          baseCommit,
		prefix:              prefix,
		importInventory:     invBytes,
		baseGoMod:           goModBytes,
		baseModules:         baseModules,
		replacementPackages: packages,
		pathRefusal:         refusal,
	}
	if facts.UncommittedCount != 0 || facts.Detached || facts.Branch != sliceBranch || facts.Operation != "none" {
		return snap, nil
	}
	stageDir, err := os.MkdirTemp(c.cards.dir, "studio-check-*")
	if err != nil {
		return nil, err
	}
	treeDir := filepath.Join(stageDir, "tree")
	if err := os.MkdirAll(treeDir, 0o700); err != nil {
		return nil, errors.Join(err, os.RemoveAll(stageDir))
	}
	if err := exportCommitToDir(work, ready.repo, headCommit, filepath.Join(stageDir, "check.index"), treeDir); err != nil {
		return nil, errors.Join(err, os.RemoveAll(stageDir))
	}
	snap.clean = true
	snap.stageDir = stageDir
	snap.treeDir = treeDir
	return snap, nil
}

// designPackageSliceRefusal compares changed paths to the exact Go and embed
// inputs read by the agreed design. Clean checks inspect the immutable slice
// commit. Dirty checks inspect the module the Builder is asking to check.
func (c *ControlPlane) designPackageSliceRefusal(
	ctx context.Context, ready builderReadyCopy, prefix, baseCommit, headCommit string,
	dirty bool, changed []string,
) (_ string, retErr error) {
	base := gitread.NewModuleSource(ctx, ready.repo, prefix, baseCommit)
	defer func() { retErr = errors.Join(retErr, base.Close()) }()
	var candidate designeval.ModuleSource
	if dirty {
		root, err := os.OpenRoot(ready.folder)
		if err != nil {
			return "", err
		}
		defer func() { retErr = errors.Join(retErr, root.Close()) }()
		candidate = designeval.SourceFromRoot(root)
	} else {
		source := gitread.NewModuleSource(ctx, ready.repo, prefix, headCommit)
		defer func() { retErr = errors.Join(retErr, source.Close()) }()
		candidate = source
	}
	return c.changedSliceDesignPackage(ctx, base, candidate, ready.build.file.DesignDeps, ready.sliceServiceKey, changed)
}

// changedSliceDesignPackage applies the same edit rule to an active check and
// to checked work transferred onto another agreed build base.
func (c *ControlPlane) changedSliceDesignPackage(
	ctx context.Context, base, candidate designeval.ModuleSource, deps map[string]string, service string, changed []string,
) (string, error) {
	edit, err := designeval.ChangedDesignPackage(ctx, c.cards.dir, base, candidate,
		deps, service, changed)
	if err != nil || edit == nil {
		return "", err
	}
	return fmt.Sprintf(
		"%s: %s is read-only because the agreed design imports it. Report this to the Architect as a Design update.",
		edit.File, edit.Package,
	), nil
}

// recordStudioSliceCheck enforces slice path ownership on committed and
// uncommitted files, records verified slice proofs only for clean immutable
// commits tested via snap that still match sliceBranch, assigns any next queued
// slice to the calling worker slot without overwriting an existing reopened
// branch, and assembles highbay/build-<n> once all slices pass.
func (c *ControlPlane) recordStudioSliceCheck(
	ctx context.Context,
	ready builderReadyCopy,
	snap *studioSliceCheckSnapshot,
	opID string,
	check *genhighbay.ProjectCheckCompleted,
) error {
	if check == nil {
		return nil
	}
	if !ready.build.file.StudioBuild || ready.sliceServiceKey == "" {
		c.recordBuilderCheck(ctx, ready.build.file.StartedAt, check)
		return nil
	}
	if snap == nil {
		return nil
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	role := testwriter.BuilderSlotRole(ready.slot)
	wc, hasCopy, err := testwriter.OpenCopy(work, c.activeWorkspaceDir, role)
	if err != nil {
		return err
	}
	if !hasCopy {
		return nil
	}
	postFacts, err := wc.Facts(work)
	if err != nil {
		return err
	}
	svc := ready.sliceServiceKey
	sliceBranch := testwriter.SliceBranch(ready.build.file.Number, svc)
	baseGen := snap.baseGen
	baseCommit := snap.baseCommit
	prefix := snap.prefix

	tipBytes, err := runGitRead(work, ready.repo, "rev-parse", "--verify", "refs/heads/"+sliceBranch+"^{commit}")
	if err != nil {
		return err
	}
	postHead := strings.TrimSpace(string(tipBytes))
	checkedCommit := snap.commit

	descends, err := buildCommitInHistory(work, ready.repo, baseCommit, checkedCommit)
	if err != nil {
		return err
	}
	if !descends {
		check.Passed = false
		check.Message = fmt.Sprintf(
			"Slice %s branch %s (%s) does not descend from %s (%s). Rebase onto %s and run check_project again.\n%s",
			svc, sliceBranch, checkedCommit[:12], testwriter.BaseBranch(ready.build.file.Number, baseGen), baseCommit[:12],
			testwriter.BaseBranch(ready.build.file.Number, baseGen), check.Message,
		)
		return c.saveFailedSliceCheck(ready.build.file.AttemptID, ready.slot, svc, 1, check.Message)
	}

	_, disallowedCommitted, treeDigest, err := testwriter.CheckSliceOwnedPaths(
		work, ready.repo, prefix, baseCommit, checkedCommit, svc,
	)
	if err != nil {
		return err
	}
	var disallowedDirty []string
	if !snap.clean || postFacts.UncommittedCount > 0 {
		_, disallowedDirty, err = testwriter.CheckSliceWorkingTreePaths(
			work, ready.repo, ready.copyRoot, prefix, baseCommit, svc,
		)
		if err != nil {
			return err
		}
	}
	allDisallowed := append(slices.Clone(disallowedCommitted), disallowedDirty...)
	slices.Sort(allDisallowed)
	allDisallowed = slices.Compact(allDisallowed)
	if len(allDisallowed) > 0 {
		check.Passed = false
		check.Message = fmt.Sprintf(
			"Slice ownership check failed for service %q. The checked work must contain only allowed changes under services/%s/. Preserve the existing work and submit an in-scope commit based on %s. Disallowed modified paths: %s.",
			svc, svc,
			testwriter.BaseBranch(ready.build.file.Number, baseGen),
			strings.Join(allDisallowed, ", "),
		)
		return c.saveFailedSliceCheck(ready.build.file.AttemptID, ready.slot, svc, len(allDisallowed), check.Message)
	}

	if !check.Passed {
		return c.saveFailedSliceCheck(ready.build.file.AttemptID, ready.slot, svc, 1, check.Message)
	}

	// Working-tree checks that began with uncommitted files never seal a proof,
	// even if files were committed while the check ran. Record the passing
	// verdict and keep open carry findings until a clean check seals the slice.
	if !snap.clean {
		check.NextActions = []genhighbay.BuilderNextAction{"check_project"}
		if saveErr := c.recordUnsealedPassingSliceCheck(ready.build.file.AttemptID, ready.slot, svc); saveErr != nil {
			return saveErr
		}
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Working-tree check passed for slice %s, but uncommitted files were present when check_project started. Commit your changes under services/%s/ on %s and call check_project again on a clean tree so Highbay verifies and seals the immutable commit.",
			svc, svc, sliceBranch,
		)
		return nil
	}
	// Refuse sealing if the slice branch moved or became dirty while the
	// immutable pre-check export was being tested.
	if postHead != checkedCommit || postFacts.UncommittedCount > 0 || postFacts.Detached || postFacts.Branch != sliceBranch {
		check.NextActions = []genhighbay.BuilderNextAction{"check_project"}
		if saveErr := c.recordUnsealedPassingSliceCheck(ready.build.file.AttemptID, ready.slot, svc); saveErr != nil {
			return saveErr
		}
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Slice %s checked immutable commit %s, but %s changed while check_project ran (now %s, %d uncommitted). Call check_project again on a clean tree to verify and seal the latest commit.",
			svc, checkedCommit[:12], sliceBranch, postHead[:12], postFacts.UncommittedCount,
		)
		return nil
	}

	proof := computeSliceProofDigest(ready.build.file.AttemptID, baseGen, svc, checkedCommit, treeDigest, opID)
	now := time.Now().UTC()
	passedTrue := true
	applyCheckedSlice := func(sl *sliceAssignment) {
		sl.State = "checked"
		sl.BaseGeneration = baseGen
		sl.PendingBaseGen = nil
		sl.SliceCommit = checkedCommit
		sl.TreeDigest = treeDigest
		sl.ProofDigest = proof
		sl.FindingCount = 0
		sl.Findings = nil
		sl.LatestCheckFailure = nil
		sl.RepairNoticeKind = ""
		sl.LastCheckPassed = &passedTrue
		sl.LastCheckAt = &now
	}
	ensureQueuedSliceBranchLocked := func(claimed, baseCommit string, buildNum int) error {
		nextBranch := testwriter.SliceBranch(buildNum, claimed)
		if !copyBranchExists(work, ready.repo, nextBranch) {
			zeroOID := strings.Repeat("0", len(baseCommit))
			if _, refErr := runGitWrite(work, ready.repo, "update-ref", "refs/heads/"+nextBranch, baseCommit, zeroOID); refErr != nil {
				if !copyBranchExists(work, ready.repo, nextBranch) {
					return refErr
				}
			}
		}
		return nil
	}

	c.mu.Lock()
	saved, found, loadErr := c.cards.loadOpenBuild()
	if loadErr != nil {
		c.mu.Unlock()
		return loadErr
	}
	active, activeErr := c.activeBuildFound(saved, found)
	if activeErr != nil {
		c.mu.Unlock()
		return activeErr
	}
	if !active || saved.AttemptID != ready.build.file.AttemptID {
		c.mu.Unlock()
		return nil
	}
	if saved.BaseGeneration != baseGen || saved.PendingBaseGen != nil {
		saveErr := c.advanceSlicePendingBaseGenLocked(&saved, ready.slot, svc, check)
		c.mu.Unlock()
		return saveErr
	}

	idx := activeSliceIndexForSlot(saved, ready.slot)
	if idx < 0 || saved.Slices[idx].ServiceKey != svc {
		c.mu.Unlock()
		return nil
	}
	workerHandle := saved.Slices[idx].WorkerHandle
	applyCheckedSlice(&saved.Slices[idx])

	nextClaimed, nextBaseCommit := claimQueuedSliceForSlot(&saved, ready.slot, workerHandle, "")
	if nextClaimed != "" {
		if refErr := ensureQueuedSliceBranchLocked(nextClaimed, nextBaseCommit, saved.Number); refErr != nil {
			c.mu.Unlock()
			return refErr
		}
		if saveErr := c.cards.saveOpenBuild(saved); saveErr != nil {
			c.mu.Unlock()
			return saveErr
		}
		c.mu.Unlock()
		check.NextActions = []genhighbay.BuilderNextAction{"get_builder_assignment"}
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Verified slice %s at %s. Assigned next queued slice %q on %s — call get_builder_assignment to switch your working copy.",
			svc, checkedCommit[:12], nextClaimed, testwriter.SliceBranch(saved.Number, nextClaimed),
		)
		return nil
	}

	needAssemble := allSlicesCheckedAt(saved)
	if !needAssemble {
		if saveErr := c.cards.saveOpenBuild(saved); saveErr != nil {
			c.mu.Unlock()
			return saveErr
		}
		c.mu.Unlock()
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Verified slice %s at %s; waiting for sibling slices to finish before assembling %s.",
			svc, checkedCommit[:12], testwriter.BuilderRole.Branch(saved.Number),
		)
		return nil
	}
	c.mu.Unlock()

	// Build the merged candidate commit object outside c.mu so heavy Git tree
	// merges do not block sibling readers or touch refs if DropBuild runs, then
	// publish refs/heads/highbay/build-<n> and save build.json atomically under c.mu.
	assembled, asmErr := createStudioCandidateCommit(work, ready.repo, saved)
	if asmErr != nil {
		return fmt.Errorf("assemble Studio candidate after slice %s passed (call check_project again): %w", svc, asmErr)
	}
	return c.commitStudioCandidateAssembly(
		work, ready, saved, svc, workerHandle, baseGen, checkedCommit, assembled,
		applyCheckedSlice, ensureQueuedSliceBranchLocked, check,
	)
}

// commitStudioCandidateAssembly re-acquires c.mu after createStudioCandidateCommit
// finishes, re-verifies that the build is still active on the same AttemptID and
// BaseGeneration with unchanged checked sibling commits, and only then publishes
// refs/heads/highbay/build-<n> and saves build.json.
func (c *ControlPlane) commitStudioCandidateAssembly(
	work context.Context,
	ready builderReadyCopy,
	saved buildFile,
	svc, workerHandle string,
	baseGen int,
	checkedCommit, assembled string,
	applyCheckedSlice func(*sliceAssignment),
	ensureQueuedSliceBranchLocked func(string, string, int) error,
	check *genhighbay.ProjectCheckCompleted,
) error {
	now := time.Now().UTC()
	passedTrue := true

	c.mu.Lock()
	latest, latFound, latErr := c.cards.loadOpenBuild()
	if latErr != nil {
		c.mu.Unlock()
		return latErr
	}
	latActive, latActErr := c.activeBuildFound(latest, latFound)
	if latActErr != nil {
		c.mu.Unlock()
		return latActErr
	}
	if !latActive || latest.AttemptID != saved.AttemptID {
		c.mu.Unlock()
		return nil
	}
	if latest.BaseGeneration != baseGen || latest.PendingBaseGen != nil {
		saveErr := c.advanceSlicePendingBaseGenLocked(&latest, ready.slot, svc, check)
		c.mu.Unlock()
		return saveErr
	}
	latIdx := activeSliceIndexForSlot(latest, ready.slot)
	if latIdx < 0 || latest.Slices[latIdx].ServiceKey != svc {
		c.mu.Unlock()
		return nil
	}
	applyCheckedSlice(&latest.Slices[latIdx])
	latClaimed, latBaseCommit := claimQueuedSliceForSlot(&latest, ready.slot, workerHandle, "")
	if latClaimed != "" {
		if refErr := ensureQueuedSliceBranchLocked(latClaimed, latBaseCommit, latest.Number); refErr != nil {
			c.mu.Unlock()
			return refErr
		}
		if saveErr := c.cards.saveOpenBuild(latest); saveErr != nil {
			c.mu.Unlock()
			return saveErr
		}
		c.mu.Unlock()
		check.NextActions = []genhighbay.BuilderNextAction{"get_builder_assignment"}
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Verified slice %s at %s. Assigned next queued slice %q on %s — call get_builder_assignment to switch your working copy.",
			svc, checkedCommit[:12], latClaimed, testwriter.SliceBranch(latest.Number, latClaimed),
		)
		return nil
	}
	if !allSlicesCheckedAt(latest) {
		if saveErr := c.cards.saveOpenBuild(latest); saveErr != nil {
			c.mu.Unlock()
			return saveErr
		}
		c.mu.Unlock()
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Verified slice %s at %s; waiting for sibling slices to finish before assembling %s.",
			svc, checkedCommit[:12], testwriter.BuilderRole.Branch(latest.Number),
		)
		return nil
	}
	if !sameCheckedSliceCommits(latest, saved) {
		c.mu.Unlock()
		return fmt.Errorf("checked sibling slice commits changed while assembling candidate after slice %s passed; call check_project again", svc)
	}
	if pubErr := publishStudioCandidateRef(work, ready.repo, latest, assembled); pubErr != nil {
		c.mu.Unlock()
		return fmt.Errorf("assemble Studio candidate after slice %s passed (call check_project again): %w", svc, pubErr)
	}
	latest.AssembledCommit = assembled
	latest.AutoVerifyFailure = nil
	latest.Builder.LastCheckPassed = &passedTrue
	latest.Builder.LastCheckAt = &now
	autoVerify := readyForAutoVerification(latest, c.storedEvaluator())
	if saveErr := c.cards.saveOpenBuild(latest); saveErr != nil {
		c.mu.Unlock()
		return saveErr
	}
	c.mu.Unlock()

	if autoVerify {
		c.scheduleAutoVerification()
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Verified slice %s at %s and assembled candidate commit %s on %s. Highbay will start verification now and will tell you in Project channel if it needs a repair.",
			svc, checkedCommit[:12], assembled[:12], testwriter.BuilderRole.Branch(latest.Number),
		)
	} else {
		check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
			" Verified slice %s at %s and assembled candidate commit %s on %s. Highbay will start verification once the Tester's tests are accepted and will tell you in Project channel if it needs a repair.",
			svc, checkedCommit[:12], assembled[:12], testwriter.BuilderRole.Branch(latest.Number),
		)
	}
	return nil
}

// advanceSlicePendingBaseGenLocked marks the active slice on slot as awaiting a
// rebase onto target's latest BaseGeneration while c.mu is held, and appends
// the rebase instruction to check.Message.
func (c *ControlPlane) advanceSlicePendingBaseGenLocked(
	target *buildFile,
	slot int,
	svc string,
	check *genhighbay.ProjectCheckCompleted,
) error {
	nextGen := target.BaseGeneration
	if target.PendingBaseGen != nil {
		nextGen = target.PendingBaseGen.Generation
	}
	if idx := activeSliceIndexForSlot(*target, slot); idx >= 0 && target.Slices[idx].ServiceKey == svc {
		target.Slices[idx].PendingBaseGen = &nextGen
		target.Slices[idx].Read = false
		if err := c.cards.saveOpenBuild(*target); err != nil {
			return err
		}
	}
	baseBranch := testwriter.BaseBranch(target.Number, nextGen)
	check.NextActions = []genhighbay.BuilderNextAction{"check_project"}
	check.Message = strings.TrimSpace(check.Message) + fmt.Sprintf(
		" Studio base generation is advancing to %s while check_project ran; call check_project again to rebase and verify against %s.",
		baseBranch, baseBranch,
	)
	return nil
}

// recordUnsealedPassingSliceCheck clears the latest local failure and records
// the passing working-tree verdict. Carry findings still require a clean check.
func (c *ControlPlane) recordUnsealedPassingSliceCheck(attemptID string, slot int, svc string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return err
	}
	active, actErr := c.activeBuildFound(saved, found)
	if actErr != nil || !active || saved.AttemptID != attemptID {
		return actErr
	}
	idx := activeSliceIndexForSlot(saved, slot)
	if idx < 0 || saved.Slices[idx].ServiceKey != svc {
		return nil
	}
	now := time.Now().UTC()
	passedTrue := true
	sl := &saved.Slices[idx]
	sl.LatestCheckFailure = nil
	if sl.FindingCount == 0 {
		sl.State = "active"
	}
	sl.LastCheckPassed = &passedTrue
	sl.LastCheckAt = &now
	return c.cards.saveOpenBuild(saved)
}

// sameCheckedSliceCommits reports whether latest and expected carry identical
// checked slice commits across all slices in the build.
func sameCheckedSliceCommits(latest, expected buildFile) bool {
	if len(latest.Slices) != len(expected.Slices) {
		return false
	}
	for i := range latest.Slices {
		if latest.Slices[i].ServiceKey != expected.Slices[i].ServiceKey ||
			latest.Slices[i].SliceCommit != expected.Slices[i].SliceCommit {
			return false
		}
	}
	return true
}

// saveFailedSliceCheck records a failed check_project verdict and finding text
// on the active slice, transitioning it to needs_changes on the same worker slot.
func (c *ControlPlane) saveFailedSliceCheck(attemptID string, slot int, svc string, findingCount int, finding string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return err
	}
	active, actErr := c.activeBuildFound(saved, found)
	if actErr != nil || !active || saved.AttemptID != attemptID {
		return actErr
	}
	now := time.Now().UTC()
	passedFalse := false
	saved.Builder.LastCheckPassed = &passedFalse
	saved.Builder.LastCheckAt = &now
	if idx := activeSliceIndexForSlot(saved, slot); idx >= 0 && saved.Slices[idx].ServiceKey == svc {
		sl := &saved.Slices[idx]
		// Git paths can contain invalid text bytes. Replace them before clipping
		// so the decoded JSON message still fits the saved byte budget.
		message := strings.ToValidUTF8(finding, "\uFFFD")
		message = clipText(strings.TrimSpace(message), maxSliceFailureMessageBytes)
		sl.State = "needs_changes"
		sl.LatestCheckFailure = &sliceCheckFailure{
			Count:   max(1, findingCount),
			Message: cmp.Or(message, "check_project failed. Call read_check_output for details."),
		}
		sl.LastCheckPassed = &passedFalse
		sl.LastCheckAt = &now
	}
	return c.cards.saveOpenBuild(saved)
}

// preflightStudioSliceRoot checks the copied Studio module snapshot before any
// download container, Test Writer eval/ filter, or host package loader runs.
// It verifies that root go.mod is present as a regular file byte-equal to the
// Studio base generation's go.mod, refuses newly introduced Go modules, refuses
// go.work/go.work.sum workspace files, and validates every symbolic link under
// modRoot via importguard.CheckSymlinks so pre-existing relative in-root
// fixture or dotfile links continue to work while out-of-root links, loops,
// and symlinked Go inputs cannot poison containers or leak host files.
func (op *checkOperation) preflightStudioSliceRoot(
	ctx context.Context,
) (_ moduleOutcome, _ bool, retErr error) {
	if err := ctx.Err(); err != nil {
		return moduleOutcome{}, false, fmt.Errorf("check exceeded check timeout (%s) or was canceled before Studio preflight: %w", op.checkTimeout, err)
	}
	modRoot := filepath.Join(op.path("src"), filepath.FromSlash(op.moduleGrantRel(".")))
	fail := func(msg string) (moduleOutcome, bool, error) {
		fmt.Fprintf(op.out, "==> importguard .: checking Studio slice root invariants for service %s\n", op.sliceServiceKey)
		start := op.out.size()
		fmt.Fprintln(op.out, scrubCheckGuardText(msg, modRoot, op.dir))
		end := op.out.size()
		fmt.Fprintln(op.out, "<== importguard .: exit 1")
		return moduleOutcome{dir: ".", step: "importguard", exitCode: 1, start: start, end: end}, false, nil
	}
	if !slices.Contains(op.copy.modules, ".") {
		return fail("go.mod: missing at Studio module root. Restore go.mod from the Studio base generation before checking again.")
	}
	for _, mod := range op.copy.modules {
		if mod != "." && mod != scaffold.SuiteDir && !slices.Contains(op.studioBaseModules, mod) {
			return fail(fmt.Sprintf("%s/go.mod: new nested Go modules are not allowed inside a Studio build. Remove %s/go.mod and manage dependencies in root go.mod via update_dependencies.", mod, mod))
		}
	}
	if op.studioPathRefusal != "" {
		return fail(op.studioPathRefusal)
	}
	root, err := os.OpenRoot(modRoot)
	if err != nil {
		return moduleOutcome{}, false, fmt.Errorf("open copied Studio module for preflight: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()

	info, err := root.Lstat("go.mod")
	if err != nil || !info.Mode().IsRegular() {
		return fail("go.mod: differs from the Studio base generation. Revert direct go.mod edits or use update_dependencies before checking again.")
	}
	actualGoMod, err := root.ReadFile("go.mod")
	if err != nil || !bytes.Equal(actualGoMod, op.studioBaseGoMod) {
		return fail("go.mod: differs from the Studio base generation. Revert direct go.mod edits or use update_dependencies before checking again.")
	}

	if err := importguard.CheckSymlinks(ctx, root); err != nil {
		if ctx.Err() != nil {
			return moduleOutcome{}, false, fmt.Errorf("check exceeded check timeout (%s) or was canceled during Studio preflight: %w", op.checkTimeout, err)
		}
		return fail(fmt.Sprintf("%s. Remove or replace the symbolic link before checking again.", err.Error()))
	}

	var goWorkPath string
	walkErr := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}
		if entry.IsDir() && strings.EqualFold(entry.Name(), ".git") {
			return fs.SkipDir
		}
		if !entry.IsDir() && (strings.EqualFold(entry.Name(), "go.work") || strings.EqualFold(entry.Name(), "go.work.sum")) {
			goWorkPath = name
			return fs.SkipAll
		}
		return nil
	})
	if walkErr != nil {
		if ctx.Err() != nil {
			return moduleOutcome{}, false, fmt.Errorf("check exceeded check timeout (%s) or was canceled during Studio preflight: %w", op.checkTimeout, walkErr)
		}
		return moduleOutcome{}, false, fmt.Errorf("inspect copied Studio snapshot for go.work: %w", walkErr)
	}
	if goWorkPath != "" {
		return fail(fmt.Sprintf("%s: Go workspace files are not allowed inside a Studio build. Remove %s before checking again.", goWorkPath, goWorkPath))
	}
	return moduleOutcome{}, true, nil
}

// checkStudioSliceInputs validates the modules needed on the verifier's host,
// then checks the agreed package boundaries in the same read-only snapshot.
func (op *checkOperation) checkStudioSliceInputs(ctx context.Context, modRoot string, targets []string) (moduleOutcome, bool, error) {
	args := append([]string{"list", "-mod=readonly", "-deps", "-test", `-f={{""}}`}, targets...)
	if f, ok, err := op.resolveStudioHostDeps(ctx, "download", true, args); err != nil || !ok {
		return f, ok, err
	}
	return op.checkStudioImportGuard(ctx, modRoot)
}

// resolveStudioHostDeps checks or resolves imports using the same Go target as
// candidate verification. Both operations keep their existing module mode.
func (op *checkOperation) resolveStudioHostDeps(ctx context.Context, step string, readOnly bool, args []string) (moduleOutcome, bool, error) {
	env := append(slices.Clone(op.goProxyEnv), candidate.HostBuildTargetEnv()...)
	return op.runGo(ctx, ".", step, "bridge", readOnly, env, args...)
}

// checkStudioImportGuard checks import boundaries, client signatures and
// external mocks on the private snapshot. Preflight already checked that the
// snapshot uses the base go.mod and that its symbolic links stay within it.
func (op *checkOperation) checkStudioImportGuard(
	ctx context.Context, modRoot string,
) (moduleOutcome, bool, error) {
	if err := ctx.Err(); err != nil {
		return moduleOutcome{}, false, fmt.Errorf("check exceeded check timeout (%s) or was canceled before importguard of .: %w", op.checkTimeout, err)
	}
	fmt.Fprintf(op.out, "==> importguard .: checking Studio package boundaries and external client mocks for service %s\n", op.sliceServiceKey)
	start := op.out.size()

	inv, err := importguard.ParseInventory(op.studioImportInventory)
	if err != nil {
		return moduleOutcome{}, false, fmt.Errorf("parse Studio import inventory in check helper: %w", err)
	}
	guardCache := op.path("guard-gocache")
	if err := os.MkdirAll(guardCache, 0o700); err != nil {
		return moduleOutcome{}, false, fmt.Errorf("create importguard build cache: %w", err)
	}
	findings, err := importguard.CheckService(ctx, modRoot, studioImportGuardEnv(op.moduleCacheDir, guardCache),
		inv, op.sliceServiceKey, op.studioReplacementPackages)
	if err != nil {
		if ctx.Err() != nil {
			return moduleOutcome{}, false, fmt.Errorf("check exceeded check timeout (%s) or was canceled during importguard of .: %w", op.checkTimeout, err)
		}
		fmt.Fprintln(op.out, scrubCheckGuardText(err.Error(), modRoot, op.dir))
		end := op.out.size()
		fmt.Fprintln(op.out, "<== importguard .: exit 1")
		return moduleOutcome{dir: ".", step: "importguard", exitCode: 1, start: start, end: end}, false, nil
	}
	if len(findings) > 0 {
		for _, f := range findings {
			fmt.Fprintln(op.out, scrubCheckGuardText(formatImportGuardFinding(f), modRoot, op.dir))
		}
		end := op.out.size()
		fmt.Fprintln(op.out, "<== importguard .: exit 1")
		return moduleOutcome{dir: ".", step: "importguard", exitCode: 1, start: start, end: end}, false, nil
	}
	fmt.Fprintln(op.out, "<== importguard .: exit 0")
	return moduleOutcome{}, true, nil
}
