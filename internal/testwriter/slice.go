// This file joins per-service Builder slot working copies onto slice branches,
// transplants slice commits across immutable base generations without touching
// dirty working trees, checks slice path ownership, and assembles checked slice
// commits into a single candidate commit on highbay/build-<n>.
package testwriter

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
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

// TransplantOntoBase replays the commits between oldBase and tipCommit onto
// newBase purely in Git's object store, returning the resulting commit ID on
// top of newBase without touching any working tree or branch ref. When Git
// reports a content conflict (merge-tree exit 1), conflict is true and err is
// nil so callers can report explicit recovery steps while leaving all files
// untouched.
func TransplantOntoBase(
	ctx context.Context, project, oldBase, newBase, tipCommit string,
) (newTip string, conflict bool, err error) {
	oldB, err := requireCommit(ctx, project, oldBase)
	if err != nil {
		return "", false, err
	}
	newB, err := requireCommit(ctx, project, newBase)
	if err != nil {
		return "", false, err
	}
	tip, err := requireCommit(ctx, project, tipCommit)
	if err != nil {
		return "", false, err
	}
	if tip == oldB || oldB == newB {
		if oldB == newB {
			return tip, false, nil
		}
		return newB, false, nil
	}
	merges, err := readGit(ctx, project, "rev-list", "--merges", oldB+".."+tip)
	if err != nil {
		return "", false, fmt.Errorf("inspect merge commits on slice %s: %w", tip, err)
	}
	if merges != "" {
		return transplantNetTree(ctx, project, oldB, newB, tip)
	}
	revOut, err := readGit(ctx, project, "rev-list", "--reverse", oldB+".."+tip)
	if err != nil {
		return "", false, fmt.Errorf("list commits on slice %s: %w", tip, err)
	}
	if revOut == "" {
		return newB, false, nil
	}
	cur := newB
	prevParent := oldB
	for _, c := range strings.Split(revOut, "\n") {
		if c == "" {
			continue
		}
		mergedTree, hasConflict, mErr := mergeTreeOnto(ctx, project, prevParent, cur, c)
		if mErr != nil || hasConflict {
			return "", hasConflict, mErr
		}
		msg, mErr := readCommitMessage(ctx, project, c)
		if mErr != nil {
			return "", false, mErr
		}
		nextCommit, cErr := git(ctx, project, nil, "commit-tree", "--no-gpg-sign", mergedTree, "-p", cur, "-m", msg)
		if cErr != nil {
			return "", false, fmt.Errorf("write transplanted slice commit: %w", cErr)
		}
		cur = nextCommit
		prevParent = c
	}
	return cur, false, nil
}

// CheckSliceOwnedPaths compares commit against baseCommit in project and
// returns the sorted repository-relative paths (adjusted by repoPrefix when the
// module lives in a repository subfolder) that violate slice ownership for
// serviceKey. A Builder slice for serviceKey may add, edit, or delete only
// handwritten files under services/<serviceKey>/ outside services/<serviceKey>/design/,
// services/<serviceKey>/cmd/<serviceKey>/main.go, and any *_gen.go file.
func CheckSliceOwnedPaths(
	ctx context.Context, project, repoPrefix, baseCommit, commit, serviceKey string,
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
	out, err := readGit(ctx, project, "diff-tree", "-r", "-z", "--name-only", "--no-renames", b, c)
	if err != nil {
		return nil, nil, "", fmt.Errorf("diff slice commit %s against base %s: %w", c, b, err)
	}
	if out == "" {
		return nil, nil, treeDigest, nil
	}
	rawPaths := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	slices.Sort(rawPaths)
	rawPaths = slices.Compact(rawPaths)
	cleanPrefix := strings.Trim(path.Clean(strings.ReplaceAll(repoPrefix, "\\", "/")), "/")
	if cleanPrefix == "." {
		cleanPrefix = ""
	}
	for _, repoRel := range rawPaths {
		if repoRel == "" {
			continue
		}
		modRel := repoRel
		if cleanPrefix != "" {
			after, ok := strings.CutPrefix(repoRel, cleanPrefix+"/")
			if !ok {
				changed = append(changed, repoRel)
				disallowed = append(disallowed, repoRel)
				continue
			}
			modRel = after
		}
		changed = append(changed, modRel)
		if !IsSliceWritablePath(serviceKey, modRel) && !isExternalClientMockInCommit(ctx, project, c, cleanPrefix, serviceKey, modRel) {
			disallowed = append(disallowed, modRel)
		}
	}
	return changed, disallowed, treeDigest, nil
}

// IsSliceWritablePath reports whether slash-separated module-relative path rel
// may be created, modified, or deleted by the Builder slice for serviceKey.
func IsSliceWritablePath(serviceKey, rel string) bool {
	prefix := "services/" + serviceKey + "/"
	if !strings.HasPrefix(rel, prefix) {
		return false
	}
	sub := strings.TrimPrefix(rel, prefix)
	if sub == "" || strings.HasPrefix(sub, "design/") || sub == "design" {
		return false
	}
	if sub == "cmd/"+serviceKey+"/main.go" {
		return false
	}
	if strings.HasSuffix(path.Base(sub), "_gen.go") {
		return false
	}
	return true
}

// AssembleCandidateCommit merges the verified sliceCommits (keyed by
// service_key) onto baseCommit in deterministic service_key order using Git
// object-store tree merges, creates a single candidate commit descending from
// baseCommit with message, and updates refs/heads/<targetBranch> from
// expectedOldOID (empty when refs/heads/<targetBranch> must not yet exist or
// when unconditionally updating from its current observed tip).
func AssembleCandidateCommit(
	ctx context.Context,
	project, baseCommit string,
	sliceCommits map[string]string,
	targetBranch, expectedOldOID, message string,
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
		if conflict {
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
	ref := "refs/heads/" + targetBranch
	args := []string{"update-ref", ref, candidate}
	if expectedOldOID != "" {
		args = append(args, expectedOldOID)
	} else {
		args = append(args, strings.Repeat("0", len(candidate)))
	}
	if _, err := git(ctx, project, nil, args...); err != nil {
		return "", fmt.Errorf("update %s to assembled candidate %s: %w", targetBranch, candidate, err)
	}
	return candidate, nil
}

// JoinSlice joins a Builder slot working copy w onto SliceBranch(n, serviceKey)
// ("highbay/build-<n>-<serviceKey>") at base. Unlike single-branch Join, a
// clean working copy may switch between sibling slice branches of the same
// build n as a worker pulls queued slices or repairs a reopened slice, while
// uncommitted leftovers on an earlier build (< n) are still preserved on that
// earlier branch before switching.
func (w WorkingCopy) JoinSlice(
	ctx context.Context, role Role, n int, serviceKey, base, changeID string,
) (JoinOutcome, CopyFacts, error) {
	if err := w.opened(); err != nil {
		return 0, CopyFacts{}, err
	}
	if n < 1 {
		return 0, CopyFacts{}, fmt.Errorf("build number %d must be at least 1", n)
	}
	baseCommit, err := w.requireCommit(ctx, base)
	if err != nil {
		return 0, CopyFacts{}, err
	}
	ownBranch := SliceBranch(n, serviceKey)
	_, exists, err := w.lookupCommit(ctx, "refs/heads/"+ownBranch)
	if err != nil {
		return 0, CopyFacts{}, err
	}
	rawBranch, facts, err := w.readFacts(ctx)
	if err != nil {
		return 0, CopyFacts{}, err
	}
	if exists && !facts.Detached && rawBranch == ownBranch && facts.Operation == "none" {
		return AlreadyJoined, facts, nil
	}
	if facts.Operation != "none" || facts.IndexLock != "" {
		if facts.IndexLock != "" {
			facts.Step = indexLockStep(role, facts.IndexLock)
		}
		return Refused, facts, nil
	}
	onEarlier := isEarlierBuilderBranch(rawBranch, facts.Detached, n)
	if !onEarlier && facts.UncommittedCount > 0 {
		return Refused, facts, nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyWriteTimeout)
	defer cancel()
	if onEarlier {
		stopped, sErr := w.recoverStoppedSwitch(writeCtx, baseCommit)
		if sErr != nil {
			return w.handleJoinWriteError(writeCtx, role, sErr)
		}
		if !stopped {
			if cErr := w.commitLeftoversOnEarlier(writeCtx, rawBranch, changeID, joinHooks{}); cErr != nil {
				return w.handleJoinWriteError(writeCtx, role, cErr)
			}
		}
	}
	var switchArgs []string
	if exists {
		switchArgs = []string{"switch", "--quiet", ownBranch}
	} else {
		switchArgs = []string{"switch", "--quiet", "-c", ownBranch, baseCommit}
	}
	if _, err := w.git(writeCtx, w.dir, nil, switchArgs...); err != nil {
		if writeCtx.Err() == nil && exitCode(err) == 1 {
			afterFacts, fErr := w.Facts(writeCtx)
			if fErr == nil && afterFacts.IndexLock == "" {
				if afterFacts.UncommittedCount > 0 {
					return ChangedDuringJoin, afterFacts, nil
				}
				return Refused, afterFacts, nil
			}
		}
		return w.handleJoinWriteError(writeCtx, role, fmt.Errorf("switch the working copy to %s: %w", ownBranch, err))
	}
	joinedFacts, err := w.Facts(writeCtx)
	if err != nil {
		return 0, CopyFacts{}, err
	}
	return Joined, joinedFacts, nil
}

// RebaseSliceOntoBase moves w's checked-out sliceBranch from oldBase onto
// newBase when w has zero uncommitted or untracked files and no Git operation
// or index lock. Commit replay runs in Git's object store first, so a dirty
// working tree or a content conflict leaves w's files, index, and branch ref
// completely untouched.
func (w WorkingCopy) RebaseSliceOntoBase(
	ctx context.Context, role Role, sliceBranch, oldBase, newBase string,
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
		facts.IndexLock != "" || facts.UncommittedCount > 0 {
		return SliceRebaseDirty, "", facts, nil
	}
	oldHead, err := w.requireCommit(ctx, "refs/heads/"+sliceBranch)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	alreadyOnNew, err := isAncestor(ctx, w.dir, newBase, oldHead)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	if alreadyOnNew {
		return SliceRebased, oldHead, facts, nil
	}
	newTip, conflict, err := TransplantOntoBase(ctx, w.dir, oldBase, newBase, oldHead)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	if conflict {
		return SliceRebaseConflict, "", facts, nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyWriteTimeout)
	defer cancel()
	recheckBranch, recheckFacts, err := w.readFacts(writeCtx)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	if recheckFacts.Detached || recheckBranch != sliceBranch || recheckFacts.Operation != "none" ||
		recheckFacts.IndexLock != "" || recheckFacts.UncommittedCount > 0 {
		if recheckFacts.IndexLock != "" {
			recheckFacts.Step = indexLockStep(role, recheckFacts.IndexLock)
		}
		return SliceRebaseDirty, "", recheckFacts, nil
	}
	if _, err := w.git(writeCtx, w.dir, nil, "read-tree", "-u", "--reset", newTip); err != nil {
		return 0, "", CopyFacts{}, fmt.Errorf("update slice working tree to %s: %w", newTip, err)
	}
	if _, err := w.git(writeCtx, w.dir, nil, "update-ref", "refs/heads/"+sliceBranch, newTip, oldHead); err != nil {
		return 0, "", CopyFacts{}, fmt.Errorf("advance %s to %s: %w", sliceBranch, newTip, err)
	}
	updatedFacts, err := w.Facts(writeCtx)
	if err != nil {
		return 0, "", CopyFacts{}, err
	}
	return SliceRebased, newTip, updatedFacts, nil
}

// isExternalClientMockInCommit permits services/<svc>/clients/<ext>/mocks/mock_gen.go
// in a slice commit only when handwritten services/<svc>/clients/<ext>/client.go
// exists in that commit (an External C4 client whose mock generate_code updates).
func isExternalClientMockInCommit(ctx context.Context, project, commit, cleanPrefix, serviceKey, modRel string) bool {
	prefix := "services/" + serviceKey + "/clients/"
	if !strings.HasPrefix(modRel, prefix) || !strings.HasSuffix(modRel, "/mocks/mock_gen.go") {
		return false
	}
	pkg := strings.TrimSuffix(strings.TrimPrefix(modRel, prefix), "/mocks/mock_gen.go")
	if pkg == "" || strings.Contains(pkg, "/") {
		return false
	}
	clientRel := prefix + pkg + "/client.go"
	if cleanPrefix != "" {
		clientRel = cleanPrefix + "/" + clientRel
	}
	_, err := readGit(ctx, project, "cat-file", "-e", commit+":"+clientRel)
	return err == nil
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

// transplantNetTree merges the net tree of tip relative to oldB onto newB as a
// single commit when oldB..tip contains merge commits.
func transplantNetTree(
	ctx context.Context, project, oldB, newB, tip string,
) (string, bool, error) {
	mergedTree, conflict, err := mergeTreeOnto(ctx, project, oldB, newB, tip)
	if err != nil || conflict {
		return "", conflict, err
	}
	msg, err := readCommitMessage(ctx, project, tip)
	if err != nil {
		return "", false, err
	}
	commit, err := git(ctx, project, nil, "commit-tree", "--no-gpg-sign", mergedTree, "-p", newB, "-m", msg)
	if err != nil {
		return "", false, fmt.Errorf("write transplanted slice commit: %w", err)
	}
	return commit, false, nil
}

// mergeTreeOnto runs 3-way object-store merge of commit onto onto using base
// as the merge base, returning the merged tree OID or conflict == true on exit 1.
func mergeTreeOnto(
	ctx context.Context, project, base, onto, commit string,
) (tree string, conflict bool, err error) {
	out, err := git(ctx, project, nil, "merge-tree", "--write-tree", "--merge-base="+base, onto, commit)
	switch {
	case err == nil:
		line, _, _ := strings.Cut(out, "\n")
		return strings.TrimSpace(line), false, nil
	case exitCode(err) == 1:
		return "", true, nil
	default:
		return "", false, fmt.Errorf("merge-tree %s onto %s (base %s): %w", commit, onto, base, err)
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
