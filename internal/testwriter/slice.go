// This file joins per-service Builder slot working copies onto slice branches,
// transplants slice commits across immutable base generations without touching
// dirty working trees, checks slice path ownership, and assembles checked slice
// commits into a single candidate commit on highbay/build-<n>.
package testwriter

import (
	"context"
	"errors"
	"fmt"
	"go/build"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
)

type (
	// SliceRebaseOutcome reports the result of rebasing an active Builder slice
	// working copy from an earlier base generation onto a newer base generation.
	SliceRebaseOutcome int
)

const (
	// SliceRebased means the working copy had no uncommitted changes or active
	// Git operation and its slice branch was cleanly moved onto the new base.
	SliceRebased SliceRebaseOutcome = iota + 1
	// SliceRebaseDirty means the working copy had uncommitted edits, untracked
	// files, a detached HEAD, another checked-out branch, an active Git
	// operation, or an index lock; the working copy was left untouched.
	SliceRebaseDirty
	// SliceRebaseConflict means replaying the slice branch's commits onto the
	// new base encountered a merge conflict in Git's object store; neither the
	// working copy nor the branch ref was modified.
	SliceRebaseConflict
)

var (
	// ErrSliceReplayInterrupted means Git stopped or reached the deadline
	// while replaying commits, before this rebase updated the working copy.
	ErrSliceReplayInterrupted = errors.New("Git stopped during slice replay")

	// packageSourceNames classifies a file name the way go/build lists a
	// package's files, for every platform and build tag (UseAllFiles). Its
	// opener hands go/build an empty file, so the rule depends on the name
	// alone and never on a file's contents or presence.
	packageSourceNames = build.Context{
		UseAllFiles: true,
		OpenFile: func(string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("")), nil
		},
	}
)

// TransplantOntoBase replays the commits between oldBase and tipCommit onto
// newBase purely in Git's object store, returning the resulting commit ID on
// top of newBase without touching any working tree or branch ref. When Git
// reports a content conflict (merge-tree exit 1), the paths are returned and err is
// nil so callers can report explicit recovery steps while leaving all files
// untouched.
func TransplantOntoBase(
	ctx context.Context, project, oldBase, newBase, tipCommit string,
) (newTip string, conflictPaths []string, err error) {
	return transplantOntoBase(ctx, project, oldBase, newBase, tipCommit, generatedReplay{})
}

// TransplantServiceOntoBase carries a Studio Builder's commits and takes
// reproducible generated files from the new base when they conflict.
func TransplantServiceOntoBase(
	ctx context.Context, project, prefix, serviceDir, oldBase, newBase, tipCommit string,
) (string, []string, error) {
	return transplantOntoBase(ctx, project, oldBase, newBase, tipCommit, generatedReplay{
		prefix: path.Clean(prefix), serviceDir: serviceDir,
	})
}

// transplantOntoBase replays each commit, or the branch's final tree when
// it contains merge commits, with the selected generation ownership.
func transplantOntoBase(
	ctx context.Context, project, oldBase, newBase, tipCommit string, generated generatedReplay,
) (string, []string, error) {
	oldB, err := requireCommit(ctx, project, oldBase)
	if err != nil {
		return "", nil, err
	}
	newB, err := requireCommit(ctx, project, newBase)
	if err != nil {
		return "", nil, err
	}
	tip, err := requireCommit(ctx, project, tipCommit)
	if err != nil {
		return "", nil, err
	}
	descends, err := isAncestor(ctx, project, oldB, tip)
	if err != nil {
		return "", nil, fmt.Errorf("check ancestry of slice %s from base %s: %w", tip, oldB, err)
	}
	if !descends {
		return "", nil, fmt.Errorf("slice commit %s does not descend from base %s", tip, oldB)
	}
	if tip == oldB || oldB == newB {
		if oldB == newB {
			return tip, nil, nil
		}
		return newB, nil, nil
	}
	merges, err := readGit(ctx, project, "rev-list", "--merges", oldB+".."+tip)
	if err != nil {
		return "", nil, fmt.Errorf("inspect merge commits on slice %s: %w", tip, err)
	}
	commits := []string{tip}
	if merges == "" {
		revs, err := readGit(ctx, project, "rev-list", "--reverse", oldB+".."+tip)
		if err != nil {
			return "", nil, fmt.Errorf("list commits on slice %s: %w", tip, err)
		}
		commits = strings.Fields(revs)
	}
	cur := newB
	prevParent := oldB
	for _, c := range commits {
		mergedTree, paths, mErr := mergeTreeOnto(ctx, project, prevParent, cur, c)
		if mErr == nil && len(paths) > 0 && (generated.tester || generated.serviceDir != "") {
			mergedTree, paths, mErr = generated.resolve(ctx, project, newB, c, mergedTree, paths)
		}
		if mErr != nil || len(paths) > 0 {
			return "", paths, mErr
		}
		msg, mErr := readCommitMessage(ctx, project, c)
		if mErr != nil {
			return "", nil, mErr
		}
		nextCommit, cErr := git(ctx, project, nil, "commit-tree", "--no-gpg-sign", mergedTree, "-p", cur, "-m", msg)
		if cErr != nil {
			return "", nil, fmt.Errorf("write transplanted slice commit: %w", cErr)
		}
		cur = nextCommit
		prevParent = c
	}
	return cur, nil, nil
}

// CheckSliceOwnedPaths compares commit against baseCommit in project and
// returns the sorted repository-relative paths (adjusted by repoPrefix when the
// module lives in a repository subfolder) that violate slice ownership for
// the service location recorded in the build base. Builders edit the
// implementation, while authored design, composition and generated files
// stay under their existing owners.
func CheckSliceOwnedPaths(
	ctx context.Context, project, repoPrefix, baseCommit, commit string,
	location importguard.ServiceLocation,
) (changed, disallowed []string, treeDigest string, err error) {
	b, err := requireCommit(ctx, project, baseCommit)
	if err != nil {
		return nil, nil, "", err
	}
	c, err := requireCommit(ctx, project, commit)
	if err != nil {
		return nil, nil, "", err
	}
	treeDigest, err = readGit(ctx, project, "rev-parse", "--verify", c+"^{tree}")
	if err != nil {
		return nil, nil, "", err
	}
	out, err := readGit(ctx, project, "diff-tree", "-r", "-z", "--raw", "--no-renames", "--ignore-submodules=none", b, c)
	if err != nil {
		return nil, nil, "", fmt.Errorf("diff slice commit %s against base %s: %w", c, b, err)
	}
	if out == "" {
		return nil, nil, treeDigest, nil
	}
	parts := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	cleanPrefix := path.Clean(repoPrefix)
	outputs, err := sliceBaseOutputs(ctx, project, cleanPrefix, b)
	if err != nil {
		return nil, nil, "", err
	}
	for i := 0; i+1 < len(parts); i += 2 {
		meta := strings.TrimPrefix(parts[i], ":")
		fields := strings.Fields(meta)
		if len(fields) < 5 {
			return nil, nil, "", fmt.Errorf("unexpected git diff-tree entry %q", parts[i])
		}
		dstMode := fields[1]
		repoRel := parts[i+1]
		if repoRel == "" {
			continue
		}
		modRel, inPrefix := stripRepoPrefix(repoRel, cleanPrefix)
		if !inPrefix {
			changed = append(changed, repoRel)
			disallowed = append(disallowed, repoRel)
			continue
		}
		changed = append(changed, modRel)
		if dstMode != "000000" && dstMode != "100644" && dstMode != "100755" {
			disallowed = append(disallowed, modRel)
			continue
		}
		allowed, aErr := isSlicePathAllowedInCommit(ctx, project, c, cleanPrefix, modRel, location, outputs)
		if aErr != nil {
			return nil, nil, "", aErr
		}
		if !allowed {
			disallowed = append(disallowed, modRel)
		}
	}
	slices.Sort(changed)
	changed = slices.Compact(changed)
	slices.Sort(disallowed)
	disallowed = slices.Compact(disallowed)
	return changed, disallowed, treeDigest, nil
}

// CheckSliceWorkingTreePaths inspects every staged, unstaged, and untracked
// path in copyRoot (without CopyFacts's 5-entry display cap) and returns the
// sorted changed paths and the subset that violates slice ownership or adds
// a non-regular file type relative to baseCommit for the assigned service.
func CheckSliceWorkingTreePaths(
	ctx context.Context, project, copyRoot, repoPrefix, baseCommit string,
	location importguard.ServiceLocation,
) (changed, disallowed []string, err error) {
	b, err := requireCommit(ctx, project, baseCommit)
	if err != nil {
		return nil, nil, err
	}
	out, err := readGit(ctx, copyRoot, copyStatusArgs...)
	if err != nil {
		return nil, nil, fmt.Errorf("inspect working tree status: %w", err)
	}
	if out == "" {
		return nil, nil, nil
	}
	cleanPrefix := path.Clean(repoPrefix)
	outputs, err := sliceBaseOutputs(ctx, project, cleanPrefix, b)
	if err != nil {
		return nil, nil, err
	}
	for entry := range strings.SplitSeq(out, "\x00") {
		if len(entry) < 4 {
			continue
		}
		repoRel := entry[3:]
		modRel, inPrefix := stripRepoPrefix(repoRel, cleanPrefix)
		if !inPrefix {
			changed = append(changed, repoRel)
			disallowed = append(disallowed, repoRel)
			continue
		}
		changed = append(changed, modRel)
		diskPath := filepath.Join(copyRoot, filepath.FromSlash(repoRel))
		info, statErr := os.Lstat(diskPath)
		if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			return nil, nil, fmt.Errorf("stat working tree path %s: %w", repoRel, statErr)
		}
		if statErr == nil && !info.Mode().IsRegular() {
			disallowed = append(disallowed, modRel)
			continue
		}
		allowed, aErr := isSlicePathAllowedInWorktree(copyRoot, cleanPrefix, modRel, location, outputs)
		if aErr != nil {
			return nil, nil, aErr
		}
		if !allowed {
			disallowed = append(disallowed, modRel)
		}
	}
	slices.Sort(changed)
	slices.Sort(disallowed)
	return slices.Compact(changed), slices.Compact(disallowed), nil
}

// SliceHighbayGeneratedFiles lists the generated files a Builder must leave
// alone in its assigned directories. It reads the same immutable base record
// as the slice checks and returns sorted paths relative to the module.
func SliceHighbayGeneratedFiles(
	ctx context.Context, repo, repoPrefix, baseCommit string,
	location importguard.ServiceLocation,
) ([]string, error) {
	outputs, err := sliceBaseOutputs(ctx, repo, repoPrefix, baseCommit)
	if err != nil {
		return nil, err
	}
	files := append([]string{}, sliceHighbayCompositionFiles(location)...)
	for rel := range outputs {
		if isSliceWriteScope(location, rel) {
			files = append(files, rel)
		}
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}

// IsSliceWritablePath reports whether the assignment admits a change to rel
// using the generated output paths from its immutable build base.
func IsSliceWritablePath(location importguard.ServiceLocation, rel string, outputs map[string]string) bool {
	_, generated := outputs[rel]
	return !generated && isSliceWriteScope(location, rel) &&
		!slices.Contains(sliceHighbayCompositionFiles(location), rel)
}

// isSliceWriteScope identifies paths in the assigned implementation or exact
// project command package that the Builder could edit before file ownership
// is checked. The contract, design, and module files have separate owners.
func isSliceWriteScope(location importguard.ServiceLocation, rel string) bool {
	if strings.HasPrefix(rel, "gen/") || rel == "gen" {
		return false
	}
	sub, owned := strings.CutPrefix(rel, location.Implementation+"/")
	if !owned && !ProjectCommandFile(location, rel) {
		return false
	}
	if owned && (sub == "" || strings.HasPrefix(sub, "design/") || sub == "design") {
		return false
	}
	base := path.Base(rel)
	if base == "go.mod" || base == "go.sum" ||
		base == "go.work" || base == "go.work.sum" {
		return false
	}
	return true
}

// ProjectCommandFile reports whether rel sits directly in the command
// package a project-owned service location names. A command at the module
// root shares its folder with files such as README.md, AGENTS.md and
// Dockerfile, which say how agents and people work in the repository and
// belong to no service. There only the files Go builds into the package
// count: Go sources and tests for every platform, cgo and assembly sources,
// and .syso objects. go/build classifies the name; packageSourceNames reads
// no file, so a committed, uncommitted or deleted file gets the same answer
// on every machine.
func ProjectCommandFile(location importguard.ServiceLocation, rel string) bool {
	if location.Composition != importguard.ProjectComposition || path.Dir(rel) != location.Command {
		return false
	}
	if location.Command != "." {
		return true
	}
	source, err := packageSourceNames.MatchFile(".", rel)
	return err == nil && source
}

// sliceHighbayCompositionFiles names the entrypoint and dependencies that
// Highbay owns when the pinned service location assigns it composition.
func sliceHighbayCompositionFiles(location importguard.ServiceLocation) []string {
	if location.Composition != importguard.HighbayComposition {
		return nil
	}
	return []string{
		path.Join(location.Command, "main.go"),
		path.Join(location.Implementation, "dependencies_gen.go"),
	}
}

// sliceBaseOutputs reads the generation record from the base the assignment
// owns. A working copy cannot change the record used to check its own edits.
func sliceBaseOutputs(
	ctx context.Context, repo, prefix, commit string,
) (_ map[string]string, retErr error) {
	source := gitread.NewModuleSource(ctx, repo, prefix, commit)
	defer func() { retErr = errors.Join(retErr, source.Close()) }()
	file, err := source.OpenFile(genpublish.ManifestPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, file.Close()) }()
	return genpublish.ReadManifest(file)
}

// CreateCandidateCommit merges the verified sliceCommits (keyed by service_key)
// onto baseCommit in deterministic service_key order using Git object-store
// tree merges and writes a single candidate commit object descending from
// baseCommit with message, without touching any Git branch reference.
func CreateCandidateCommit(
	ctx context.Context,
	project, baseCommit string,
	sliceCommits map[string]string,
	message string,
) (string, error) {
	baseID, err := requireCommit(ctx, project, baseCommit)
	if err != nil {
		return "", err
	}
	cur := baseID
	for _, svc := range slices.Sorted(maps.Keys(sliceCommits)) {
		sliceID, sErr := requireCommit(ctx, project, sliceCommits[svc])
		if sErr != nil {
			return "", sErr
		}
		if sliceID == baseID {
			continue
		}
		mergedTree, conflict, mErr := mergeTreeOnto(ctx, project, baseID, cur, sliceID)
		if mErr != nil {
			return "", mErr
		}
		if len(conflict) > 0 {
			return "", fmt.Errorf("slice %s (%s) conflicts with another slice when assembling candidate on %s", svc, sliceID, baseID)
		}
		next, cErr := git(ctx, project, nil, "commit-tree", "--no-gpg-sign", mergedTree, "-p", baseID, "-m", "stage "+svc)
		if cErr != nil {
			return "", fmt.Errorf("stage slice %s tree: %w", svc, cErr)
		}
		cur = next
	}
	finalTree, err := readGit(ctx, project, "rev-parse", "--verify", cur+"^{tree}")
	if err != nil {
		return "", err
	}
	candidate, err := git(ctx, project, nil, "commit-tree", "--no-gpg-sign", finalTree, "-p", baseID, "-m", message)
	if err != nil {
		return "", fmt.Errorf("create assembled candidate commit: %w", err)
	}
	return candidate, nil
}

// PublishBranchRef atomically updates refs/heads/<targetBranch> to commitOID
// from expectedOldOID (or from the all-zero OID when expectedOldOID is empty).
func PublishBranchRef(
	ctx context.Context,
	project, targetBranch, commitOID, expectedOldOID string,
) error {
	ref := "refs/heads/" + targetBranch
	args := []string{"update-ref", ref, commitOID}
	if expectedOldOID != "" {
		args = append(args, expectedOldOID)
	} else {
		args = append(args, strings.Repeat("0", len(commitOID)))
	}
	if _, err := git(ctx, project, nil, args...); err != nil {
		return fmt.Errorf("update %s to assembled candidate %s: %w", targetBranch, commitOID, err)
	}
	return nil
}

// AssembleCandidateCommit merges the verified sliceCommits (keyed by
// service_key) onto baseCommit in deterministic service_key order using Git
// object-store tree merges, creates a single candidate commit descending from
// baseCommit with message, and updates refs/heads/<targetBranch> from
// expectedOldOID (empty when refs/heads/<targetBranch> must not yet exist).
func AssembleCandidateCommit(
	ctx context.Context,
	project, baseCommit string,
	sliceCommits map[string]string,
	targetBranch, expectedOldOID, message string,
) (string, error) {
	candidate, err := CreateCandidateCommit(ctx, project, baseCommit, sliceCommits, message)
	if err != nil {
		return "", err
	}
	if err := PublishBranchRef(ctx, project, targetBranch, candidate, expectedOldOID); err != nil {
		return "", err
	}
	return candidate, nil
}

// JoinSlice joins a Builder slot working copy w onto SliceBranch(n, serviceKey)
// ("highbay/build-<n>-<serviceKey>") at base. Unlike single-branch Join, a
// clean working copy may switch between sibling slice branches of the same
// build n as a worker pulls queued slices or repairs a reopened slice, while
// uncommitted leftovers on an earlier build (< n) are still preserved on that
// earlier branch before switching. A switch that would replace an ignored
// file returns Refused with its path before preparing leftovers. Git only
// switches the parent. A populated submodule at the wrong commit blocks
// assignment delivery until its owner reconciles it with the parent.
func (w WorkingCopy) JoinSlice(
	ctx context.Context, role Role, n int, serviceKey, base, changeID string,
) (JoinOutcome, CopyFacts, error) {
	if err := w.opened(); err != nil {
		return 0, CopyFacts{}, err
	}
	if n < 1 {
		return 0, CopyFacts{}, fmt.Errorf("build number %d must be at least 1", n)
	}
	ownBranch := SliceBranch(n, serviceKey)
	destination, exists, err := w.joinDestination(ctx, ownBranch, base)
	if err != nil {
		return 0, CopyFacts{}, err
	}
	rawBranch, facts, err := w.readFacts(ctx)
	if err != nil {
		return 0, CopyFacts{}, err
	}
	if exists && !facts.Detached && rawBranch == ownBranch && facts.Operation == "none" && facts.IndexLock == "" {
		return w.finishAssignmentJoin(ctx, AlreadyJoined, facts)
	}
	if facts.Operation != "none" || facts.IndexLock != "" {
		if facts.IndexLock != "" {
			facts.Step = indexLockStep(role, facts.IndexLock)
		}
		return Refused, facts, nil
	}
	conflicts, err := w.ignoredJoinConflicts(ctx, "HEAD", destination)
	if err != nil {
		return 0, CopyFacts{}, err
	}
	if len(conflicts) > 0 {
		facts.ConflictPaths = conflicts
		return Refused, facts, nil
	}
	if facts.UncommittedBlocksSliceJoin(n) {
		return Refused, facts, nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyWriteTimeout)
	defer cancel()
	if isEarlierBuilderBranch(rawBranch, facts.Detached, n) {
		if err := w.prepareEarlierBranch(writeCtx, role, rawBranch, destination, changeID, &facts, joinHooks{}); err != nil {
			return w.handleJoinWriteError(writeCtx, role, err)
		}
	}
	if facts.IncompleteSwitch || len(facts.StagedOnly) > 0 {
		return Refused, facts, nil
	}
	switchArgs := []string{"switch", "--quiet", "--no-overwrite-ignore", "--no-recurse-submodules"}
	if exists {
		switchArgs = append(switchArgs, ownBranch)
	} else {
		switchArgs = append(switchArgs, "-c", ownBranch, destination)
	}
	if _, err := w.git(writeCtx, w.dir, nil, switchArgs...); err != nil {
		if writeCtx.Err() == nil && exitCode(err) == 1 {
			return w.inspectSliceJoinRefusal(writeCtx, role, n, ownBranch, base, err)
		}
		return w.handleJoinWriteError(writeCtx, role, assignmentSwitchFailed(err))
	}
	joinedFacts, err := w.Facts(writeCtx)
	if err != nil {
		return 0, CopyFacts{}, err
	}
	return w.finishAssignmentJoin(writeCtx, Joined, joinedFacts)
}

// UncommittedBlocksSliceJoin reports whether ordinary work on a foreign
// checkout needs manual preservation. An earlier numbered Builder branch
// can keep its own leftovers as part of the handoff.
func (facts CopyFacts) UncommittedBlocksSliceJoin(number int) bool {
	return facts.UncommittedCount > 0 && !isEarlierBuilderBranch(facts.Branch, facts.Detached, number)
}

// RebaseSliceOntoBase moves w's checked-out sliceBranch from oldBase onto
// newBase when w has no active Git operation or index lock. Builder copies
// must be clean; Tester copies preserve disjoint uncommitted authored files
// under eval/ in place via Git's two-tree merge while refreshing generated test
// outputs. Commit replay runs in Git's object store first, so a disallowed dirty
// path, overlapping base edit, or content conflict leaves w's authored files,
// index, and branch ref completely untouched.
func (w WorkingCopy) RebaseSliceOntoBase(
	ctx context.Context, role Role, sliceBranch, oldBase, newBase, serviceDir string,
) (SliceRebaseOutcome, string, CopyFacts, error) {
	if err := w.opened(); err != nil {
		return 0, "", CopyFacts{}, err
	}
	rawBranch, facts, err := w.readFacts(ctx)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	if facts.IndexLock != "" {
		facts.Step = indexLockStep(role, facts.IndexLock)
	}
	if facts.Detached || rawBranch != sliceBranch || facts.Operation != "none" ||
		facts.IndexLock != "" || (facts.UncommittedCount > 0 && role != TestsRole) {
		return SliceRebaseDirty, "", facts, nil
	}
	oldHead, err := w.requireCommit(ctx, "refs/heads/"+sliceBranch)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	projectRel, err := filepath.Rel(w.dir, w.project)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	cleanPrefix := filepath.ToSlash(projectRel)
	var testerAuthored []string
	// Even a clean Git status can hide an ignored file the target would overwrite.
	if role == TestsRole {
		var hasDisallowed bool
		testerAuthored, _, hasDisallowed, err = w.classifyTesterUncommitted(ctx, cleanPrefix)
		if err != nil {
			return 0, "", CopyFacts{}, err
		}
		if hasDisallowed {
			return SliceRebaseDirty, "", facts, nil
		}
	}
	alreadyOnNew, err := isAncestor(ctx, w.dir, newBase, oldHead)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	if alreadyOnNew {
		return SliceRebased, oldHead, facts, nil
	}
	generated := generatedReplay{prefix: cleanPrefix, serviceDir: serviceDir, tester: role == TestsRole}
	newTip, conflict, err := transplantOntoBase(ctx, w.dir, oldBase, newBase, oldHead, generated)
	if err != nil {
		// CommandContext can report a killed process without its context
		// error. Keep both and distinguish the stopped replay from a caller
		// that already canceled the read.
		var exit *exec.ExitError
		switch cause := ctx.Err(); {
		case cause == context.DeadlineExceeded:
			err = fmt.Errorf("%w: %w: %w", ErrSliceReplayInterrupted, cause, err)
		case cause != nil:
			err = errors.Join(err, cause)
		case errors.As(err, &exit) && exit.ExitCode() == -1:
			err = fmt.Errorf("%w: %w", ErrSliceReplayInterrupted, err)
		}
		return 0, "", CopyFacts{}, err
	}
	if len(conflict) > 0 {
		facts.ConflictPaths = conflict
		return SliceRebaseConflict, "", facts, nil
	}
	if len(testerAuthored) > 0 {
		return w.rebaseTesterWithAuthoredWork(ctx, cleanPrefix, sliceBranch, oldHead, newTip, testerAuthored)
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyWriteTimeout)
	defer cancel()
	if facts.UncommittedCount > 0 {
		preparedOnly, current, err := w.restorePreparedTests(writeCtx, sliceBranch, oldHead)
		if err != nil {
			return 0, "", CopyFacts{}, err
		}
		if !preparedOnly {
			return SliceRebaseDirty, "", current, nil
		}
	}
	advanced, facts, err := w.advanceCleanSliceToCommit(writeCtx, role, sliceBranch, oldHead, newTip)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	if !advanced {
		return SliceRebaseDirty, "", facts, nil
	}
	return SliceRebased, newTip, facts, nil
}

// restorePreparedTests clears Highbay's test generation outputs before a base
// advance. Any authored path, changed ref, index lock or ongoing Git operation
// leaves the copy untouched. The assignment read generates against the new base.
func (w WorkingCopy) restorePreparedTests(ctx context.Context, branch, head string) (bool, CopyFacts, error) {
	raw, facts, err := w.readFacts(ctx)
	if err != nil || raw != branch || facts.Operation != "none" || facts.IndexLock != "" {
		return false, facts, err
	}
	current, err := w.requireCommit(ctx, "HEAD")
	if err != nil || current != head {
		return false, facts, err
	}
	projectRel, err := filepath.Rel(w.dir, w.project)
	if err != nil {
		return false, facts, err
	}
	changes, err := w.ChangedPaths(ctx)
	if err != nil {
		return false, facts, err
	}
	moduleDir := filepath.ToSlash(projectRel)
	for _, change := range changes {
		local, inProject := stripRepoPrefix(change.Path, moduleDir)
		if !inProject || change.Path != path.Join(moduleDir, local) || !isTestOutput(local) {
			return false, facts, nil
		}
	}
	return w.restoreTesterForCarry(ctx, head)
}

// AdvanceCleanSliceToCommit moves w's checked-out sliceBranch and working tree
// from oldHead to an already-computed commit newTip purely when w is clean on
// sliceBranch at oldHead. Returns advanced == false without touching w when w
// is dirty, off-branch, locked, or moved away from oldHead.
func (w WorkingCopy) AdvanceCleanSliceToCommit(
	ctx context.Context, role Role, sliceBranch, oldHead, newTip string,
) (bool, error) {
	if err := w.opened(); err != nil {
		return false, err
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyWriteTimeout)
	defer cancel()
	advanced, _, err := w.advanceCleanSliceToCommit(writeCtx, role, sliceBranch, oldHead, newTip)
	return advanced, err
}

// stripRepoPrefix returns the exact module-relative name for a path Git
// listed. A backslash within either name is a filename byte.
func stripRepoPrefix(repoRel, moduleDir string) (string, bool) {
	if moduleDir == "" || moduleDir == "." {
		return repoRel, true
	}
	return strings.CutPrefix(repoRel, moduleDir+"/")
}

// clientPackageSubpath returns the client package name and subpath inside
// the selected implementation’s clients/ directory when modRel names a client file.
func clientPackageSubpath(serviceDir, modRel string) (pkg, rest string, ok bool) {
	prefix := serviceDir + "/clients/"
	after, found := strings.CutPrefix(modRel, prefix)
	if !found {
		return "", "", false
	}
	pkg, rest, hasRest := strings.Cut(after, "/")
	if !hasRest || pkg == "" || rest == "" {
		return "", "", false
	}
	return pkg, rest, true
}

// isInternalClientDir reports whether the build base records a generated
// client implementation in the directory.
func isInternalClientDir(outputs map[string]string, serviceDir, pkg string) bool {
	dirRel := path.Join(serviceDir, "clients", pkg)
	for _, name := range []string{"client_gen.go", "stream_gen.go", "pool_gen.go"} {
		if _, generated := outputs[path.Join(dirRel, name)]; generated {
			return true
		}
	}
	return false
}

// isSlicePathAllowedInCommit checks slice path ownership for one committed path
// against baseCommit and commit, permitting external client mocks only when the
// client directory is not an internal generated client and contains client.go.
func isSlicePathAllowedInCommit(
	ctx context.Context, project, commit, cleanPrefix, modRel string,
	location importguard.ServiceLocation, outputs map[string]string,
) (bool, error) {
	if pkg, rest, isClient := clientPackageSubpath(location.Implementation, modRel); isClient {
		if isInternalClientDir(outputs, location.Implementation, pkg) {
			return false, nil
		}
		if rest == "mocks/mock_gen.go" {
			clientRel := path.Join(cleanPrefix, location.Implementation, "clients", pkg, "client.go")
			out, err := readGit(ctx, project, "--literal-pathspecs", "ls-tree", "--name-only", "-z", commit, "--", clientRel)
			if err != nil {
				return false, fmt.Errorf("check external client %s in commit %s: %w", clientRel, commit, err)
			}
			return out == clientRel+"\x00", nil
		}
	}
	return IsSliceWritablePath(location, modRel, outputs), nil
}

// isSlicePathAllowedInWorktree checks slice path ownership for one dirty working
// tree path against baseCommit and copyRoot.
func isSlicePathAllowedInWorktree(
	copyRoot, cleanPrefix, modRel string, location importguard.ServiceLocation, outputs map[string]string,
) (bool, error) {
	if pkg, rest, isClient := clientPackageSubpath(location.Implementation, modRel); isClient {
		if isInternalClientDir(outputs, location.Implementation, pkg) {
			return false, nil
		}
		if rest == "mocks/mock_gen.go" {
			clientRel := path.Join(cleanPrefix, location.Implementation, "clients", pkg, "client.go")
			info, statErr := os.Lstat(filepath.Join(copyRoot, filepath.FromSlash(clientRel)))
			if statErr != nil {
				if errors.Is(statErr, fs.ErrNotExist) {
					return false, nil
				}
				return false, statErr
			}
			return info.Mode().IsRegular(), nil
		}
	}
	return IsSliceWritablePath(location, modRel, outputs), nil
}

// isEarlierBuilderBranch reports whether rawBranch is an earlier numbered
// Highbay builder or slice branch (< n).
func isEarlierBuilderBranch(rawBranch string, detached bool, n int) bool {
	if detached {
		return false
	}
	if parsedRole, k, ok := ParseBuildBranch(rawBranch); ok && IsBuilderFolder(parsedRole.Folder) && k < n {
		return true
	}
	if k, _, ok := ParseSliceBranch(rawBranch); ok && k < n {
		return true
	}
	return false
}

// mergeTreeOnto runs 3-way object-store merge of commit onto onto using base
// as the merge base, returning the merged tree OID or the conflicting paths.
func mergeTreeOnto(
	ctx context.Context, project, base, onto, commit string,
) (tree string, conflictPaths []string, err error) {
	out, err := git(ctx, project, nil, "merge-tree", "--write-tree", "--name-only", "-z", "--merge-base="+base, onto, commit)
	tree, rest, _ := strings.Cut(out, "\x00")
	switch {
	case err == nil:
		return strings.TrimSpace(tree), nil, nil
	case exitCode(err) == 1:
		paths, _, _ := strings.Cut(rest, "\x00\x00")
		if tree != "" && paths != "" {
			return strings.TrimSpace(tree), strings.Split(paths, "\x00"), nil
		}
		return "", nil, fmt.Errorf("read conflicting paths from merge-tree: %w", err)
	default:
		return "", nil, fmt.Errorf("merge-tree %s onto %s (base %s): %w", commit, onto, base, err)
	}
}

// readCommitMessage reads the raw commit message of commit.
func readCommitMessage(ctx context.Context, project, commit string) (string, error) {
	msg, err := readGit(ctx, project, "log", "-1", "--format=%B", commit)
	if err != nil {
		return "", fmt.Errorf("read message of commit %s: %w", commit, err)
	}
	if msg == "" {
		return "slice commit", nil
	}
	return msg, nil
}

// advanceCleanSliceToCommit moves a clean slice worktree from oldHead to
// newTip, then updates its branch only if it still points to oldHead.
func (w WorkingCopy) advanceCleanSliceToCommit(
	writeCtx context.Context, role Role, sliceBranch, oldHead, newTip string,
) (bool, CopyFacts, error) {
	recheckBranch, recheckFacts, err := w.readFacts(writeCtx)
	if err != nil {
		return false, CopyFacts{}, err
	}
	if recheckFacts.Detached || recheckBranch != sliceBranch || recheckFacts.Operation != "none" ||
		recheckFacts.IndexLock != "" || recheckFacts.UncommittedCount > 0 {
		if recheckFacts.IndexLock != "" {
			recheckFacts.Step = indexLockStep(role, recheckFacts.IndexLock)
		}
		return false, recheckFacts, nil
	}
	recheckHead, err := w.requireCommit(writeCtx, "refs/heads/"+sliceBranch)
	if err != nil {
		return false, CopyFacts{}, err
	}
	if recheckHead != oldHead {
		return false, recheckFacts, nil
	}
	// Refresh index stat metadata so files rewritten with identical bytes
	// are recognized as up to date by read-tree.
	if _, err := w.git(writeCtx, w.dir, nil, "update-index", "-q", "--refresh"); err != nil {
		return false, CopyFacts{}, fmt.Errorf("refresh slice index before update: %w", err)
	}
	if _, err := w.git(writeCtx, w.dir, nil, "read-tree", "-m", "-u", oldHead, newTip); err != nil {
		return false, CopyFacts{}, fmt.Errorf("update slice working tree to %s: %w", newTip, err)
	}
	if _, err := w.git(writeCtx, w.dir, nil, "update-ref", "refs/heads/"+sliceBranch, newTip, oldHead); err != nil {
		return w.recoverSliceAdvance(writeCtx, sliceBranch, oldHead, newTip, err)
	}
	updatedFacts, err := w.Facts(writeCtx)
	if err != nil {
		return false, CopyFacts{}, err
	}
	return true, updatedFacts, nil
}

// recoverSliceAdvance checks whether the ref update landed. When it did
// not, a two-tree merge can undo the installed files without clearing
// concurrent edits. A changed checkout or index requires the Builder to
// inspect the worktree before retrying.
func (w WorkingCopy) recoverSliceAdvance(
	ctx context.Context, sliceBranch, oldHead, newTip string, updateErr error,
) (bool, CopyFacts, error) {
	failure := fmt.Errorf("advance %s to %s: %w", sliceBranch, newTip, updateErr)
	inspect := errors.New("inspect git status and git diff --cached in your working copy before retrying")
	branch, facts, err := w.readFacts(ctx)
	if err != nil {
		return false, CopyFacts{}, errors.Join(failure, inspect, err)
	}
	ref, err := w.requireCommit(ctx, "refs/heads/"+sliceBranch)
	if err != nil {
		return false, facts, errors.Join(failure, inspect, err)
	}
	if branch == sliceBranch && ref == newTip {
		return true, facts, nil
	}
	if branch != sliceBranch || ref != oldHead || facts.Operation != "none" || facts.IndexLock != "" {
		return false, facts, errors.Join(failure, inspect)
	}
	if _, err := w.git(ctx, w.dir, nil, "diff", "--quiet", "--cached", "--no-ext-diff",
		"--ignore-submodules=none", newTip, "--"); err != nil {
		return false, facts, errors.Join(failure, inspect, err)
	}
	if _, err := w.git(ctx, w.dir, nil, "read-tree", "-m", "-u", newTip, oldHead); err != nil {
		return false, facts, errors.Join(failure, inspect, err)
	}
	return false, facts, failure
}
