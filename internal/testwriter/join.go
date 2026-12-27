// This file reads a working copy's facts (its checked-out branch or detached
// state, any Git operation in progress in its administrative folder, and its
// uncommitted paths) and joins a working copy to a build's own branch when its
// worker first reads the build's assignment.
package testwriter

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/shquote"
)

type (
	// CopyFacts describes a working copy's state as Highbay shows it in a join
	// refusal or a worker tool refusal: its branch or detached HEAD, any Git
	// operation in progress in its administrative folder, and the uncommitted
	// or untracked paths in its working tree.
	CopyFacts struct {
		// Branch is the checked-out branch's name when Detached is false,
		// formatted via CleanName (plain when printable, or "a name that is not
		// shown" when unprintable); empty when Detached is true.
		Branch string
		// Detached reports that the working copy's HEAD is not a symbolic ref.
		Detached bool
		// Operation is the Git operation in progress in the working copy's
		// administrative folder: "none", "merge", "rebase", "am",
		// "cherry_pick", or "revert". A bisect is "none".
		Operation string
		// IndexLock is the absolute path of index.lock in the working copy's
		// administrative folder when the index is locked, or empty otherwise.
		IndexLock string
		// Step tells the worker how to recover from an index lock or
		// a concurrent change while advancing the tests branch.
		Step string
		// Uncommitted lists up to the first five uncommitted or untracked
		// paths in byte order, relative to the copy's root, each formatted via
		// CleanName. It is an empty slice when UncommittedCount is 0.
		Uncommitted []string
		// UncommittedCount is the total number of uncommitted or untracked
		// paths in the working copy.
		UncommittedCount int
		// ConflictPaths are repository paths blocked by a switch or replay.
		ConflictPaths []string
		// IncompleteSwitch reports that the files and index cannot safely
		// be treated as ordinary leftovers or an installed destination.
		IncompleteSwitch bool
		// StagedOnly lists, in Git's order, the paths whose staged entries
		// a reset or branch switch would discard. Highbay left them intact.
		StagedOnly []string
	}

	// CopyPathChange is one affected repository-relative path from Git status.
	CopyPathChange struct {
		// Path preserves Git's original bytes, including whitespace and invalid UTF-8.
		Path string
		// Index is the first Git porcelain status column.
		Index byte
		// Worktree is the second Git porcelain status column.
		Worktree byte
	}

	// JoinOutcome is the result of WorkingCopy.Join.
	JoinOutcome int

	// joinHooks holds optional test seams for interrupting or modifying the
	// working copy at intermediate steps of WorkingCopy.join.
	joinHooks struct {
		// afterPrivateIndex runs after the private index has been populated
		// and written as a tree, before commitTree updates the copy's index.
		afterPrivateIndex func() error
		// afterCopyIndex runs after commitTree updates the copy's own index
		// with read-tree and before update-ref advances the branch ref.
		afterCopyIndex func() error
		// beforeSwitch runs after any leftover commit on the earlier build
		// branch and immediately before git switch -c creates the new build's
		// branch. It can interrupt the join's write context.
		beforeSwitch func(context.CancelFunc) error
	}
)

const (
	// AlreadyJoined means the build's branch for this role already exists and
	// the copy is on it with no Git operation in progress.
	AlreadyJoined JoinOutcome = iota + 1
	// Joined means the build's branch did not exist and Join created and
	// switched the copy onto it at the build's base.
	Joined
	// Refused means the copy could not join and its current facts tell the
	// worker what to resolve before retrying.
	Refused
	// ChangedDuringJoin means the branch tip or working files changed
	// during the join, so the copy did not switch to the requested branch.
	ChangedDuringJoin

	// copyWriteTimeout bounds the non-cancellable context used for
	// copy-changing git commands so a caller cancellation mid-write does not
	// SIGKILL git and leave index.lock or a half-unpacked working tree behind.
	copyWriteTimeout = 2 * time.Minute
)

// UnshownName is the saved label when a path cannot be displayed safely.
const UnshownName = "a name that is not shown"

// testsGeneratedPaths are individual files that preparation replaces outside
// gen/. The mixed gen/ directory belongs in the normal Tester snapshot.
var testsGeneratedPaths = []string{
	"eval/AGENTS_QUICKSTART.md",
	"eval/" + genpublish.PendingManifestPath,
	"eval/" + designeval.StoryTestsPath,
}

// CleanName returns name unchanged when printable, or "a name that is not
// shown" when it contains a line break, control character, or invalid UTF-8.
func CleanName(name string) string {
	if !printableName(name) {
		return UnshownName
	}
	return name
}

// ShownName formats a branch or file name chosen by an agent for inclusion as a
// shell word in a refusal message: one POSIX shell word via shquote.Quote when
// printable, or "a name that is not shown" when it contains a line break,
// control character, or invalid UTF-8.
func ShownName(name string) string {
	if !printableName(name) {
		return "a name that is not shown"
	}
	return shquote.Quote(name)
}

// ShownStagedPaths formats a nonempty list of staged paths for a refusal.
// The worker sees one safely quoted name and the number of other paths.
func ShownStagedPaths(paths []string) string {
	switch len(paths) {
	case 1:
		return ShownName(paths[0])
	case 2:
		return ShownName(paths[0]) + " and 1 other path"
	default:
		return fmt.Sprintf("%s and %d other paths", ShownName(paths[0]), len(paths)-1)
	}
}

// ShownBranch formats a checked-out branch name for prose in a refusal message
// or finding: raw when it is a Highbay build branch, "a name that is not shown"
// when unprintable, and shell-quoted via shquote.Quote when it was chosen by an
// agent.
func ShownBranch(branch string) string {
	if !printableName(branch) || branch == "a name that is not shown" {
		return "a name that is not shown"
	}
	if _, _, ok := ParseBuildBranch(branch); ok {
		return branch
	}
	return shquote.Quote(branch)
}

// IndexLockStep formats a coding agent's next step when its working copy's
// index.lock is present at lockPath: wait for any program changing the index
// to finish and call tool again, and leave a lock that stays to the person.
// Such a program may be a Git command, another tool or Highbay itself, which
// holds the lock between its own git commands, so neither a missing git
// process nor a lock file that no program has open shows it was abandoned.
// A lock that was abandoned looks the same, so the step says only that one
// of them may be changing the index.
func IndexLockStep(tool, lockPath string) string {
	shown := lockPath
	if !printableName(lockPath) {
		shown = ShownName(lockPath)
	}
	return fmt.Sprintf(
		"Your working folder's Git index is locked (index.lock): %s. A Git command, another tool or "+
			"Highbay itself may be changing the index. Wait for it to finish, then call %s again. If the "+
			"lock stays, tell the person that %s stays locked, and wait for them.",
		shown,
		tool,
		shown,
	)
}

// Facts reads the working copy's checked-out branch or detached state, any Git
// operation in progress in its administrative folder, and the first five
// uncommitted or untracked paths with their total count.
func (w WorkingCopy) Facts(ctx context.Context) (CopyFacts, error) {
	_, facts, err := w.readFacts(ctx)
	return facts, err
}

// Head returns the checked-out commit using the registered Git directory.
// An unopened copy or a HEAD that does not resolve to a commit is an error.
func (w WorkingCopy) Head(ctx context.Context) (string, error) {
	if err := w.opened(); err != nil {
		return "", err
	}
	return w.requireCommit(ctx, "HEAD")
}

// Join joins the working copy to role's branch for build n at base when the
// worker first reads the build's assignment.
//
//   - When role.Branch(n) already exists in the repository: if the copy is on
//     that branch and no Git operation is in progress, Join returns
//     AlreadyJoined with the copy's current facts and changes nothing;
//     otherwise it returns Refused with the copy's current facts.
//   - When role.Branch(n) does not yet exist: if a Git operation is in
//     progress, Join returns Refused. If the copy is on an earlier build
//     branch of the same role (k < n), Join refuses when the files and index
//     could reflect an incomplete switch. Otherwise, to preserve ordinary
//     earlier work, Join restores the fixed Tester side files, snapshots
//     remaining work in a private index, and commits the tree on the earlier
//     build branch. It updates the copy's index, advances the branch ref with
//     a commit titled "Left uncommitted when change <changeID> started", and
//     switches to role.Branch(n) at base. When the copy's
//     index stages an entry that matches neither HEAD nor the tree Join
//     would install, Join returns Refused with CopyFacts.StagedOnly before
//     replacing that entry or moving any branch. If on any other branch
//     or detached HEAD, Join switches it to role.Branch(n) at base when
//     UncommittedCount == 0 and returns Refused otherwise.
//   - If the earlier branch moves during index preparation, Join discards
//     the prepared index and returns ChangedDuringJoin.
//   - If Git would overwrite an ignored file in a Tester copy,
//     Join returns Refused with CopyFacts.ConflictPaths, including when the
//     file appears after the initial check. If other uncommitted work appears
//     and Git refuses to create the branch, Join returns ChangedDuringJoin
//     with the updated facts.
//   - Join leaves nested repositories untouched. If a populated submodule
//     is at a different commit from the assigned branch, Join returns
//     Refused with a recovery step after switching the parent.
func (w WorkingCopy) Join(ctx context.Context, role Role, n int,
	base, changeID string) (JoinOutcome, CopyFacts, error) {
	return w.join(ctx, role, n, base, changeID, joinHooks{})
}

// join implements Join with optional test seams for interrupting or racing
// intermediate steps.
func (w WorkingCopy) join(ctx context.Context, role Role, n int, base, changeID string,
	hooks joinHooks) (JoinOutcome, CopyFacts, error) {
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
	ownBranch := role.Branch(n)
	_, exists, err := w.lookupCommit(ctx, "refs/heads/"+ownBranch)
	if err != nil {
		return 0, CopyFacts{}, err
	}
	rawBranch, facts, err := w.readFacts(ctx)
	if err != nil {
		return 0, CopyFacts{}, err
	}
	if exists {
		if !facts.Detached && rawBranch == ownBranch && facts.Operation == "none" {
			return w.finishAssignmentJoin(ctx, AlreadyJoined, facts)
		}
		if facts.IndexLock != "" {
			facts.Step = indexLockStep(role, facts.IndexLock)
		}
		return Refused, facts, nil
	}
	if facts.Operation != "none" {
		if facts.IndexLock != "" {
			facts.Step = indexLockStep(role, facts.IndexLock)
		}
		return Refused, facts, nil
	}
	parsedRole, k, isBuildBranch := ParseBuildBranch(rawBranch)
	onEarlier := !facts.Detached && isBuildBranch && parsedRole == role && k < n
	if !onEarlier {
		if facts.UncommittedCount > 0 {
			if facts.IndexLock != "" {
				facts.Step = indexLockStep(role, facts.IndexLock)
			}
			return Refused, facts, nil
		}
	}
	if facts.IndexLock != "" {
		facts.Step = indexLockStep(role, facts.IndexLock)
		return Refused, facts, nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyWriteTimeout)
	defer cancel()
	if role == TestsRole {
		blocked, err := w.ignoredJoinConflicts(writeCtx, "HEAD", baseCommit)
		if err != nil {
			return 0, CopyFacts{}, err
		}
		if len(blocked) > 0 {
			facts.ConflictPaths = blocked
			return Refused, facts, nil
		}
	}
	if onEarlier {
		if err := w.prepareEarlierBranch(writeCtx, role, rawBranch, baseCommit, changeID, &facts, hooks); err != nil {
			return w.handleJoinWriteError(writeCtx, role, err)
		}
	}
	if facts.IncompleteSwitch || len(facts.StagedOnly) > 0 {
		return Refused, facts, nil
	}
	if hooks.beforeSwitch != nil {
		if err := hooks.beforeSwitch(cancel); err != nil {
			return 0, CopyFacts{}, err
		}
	}
	switchArgs := []string{"switch", "--quiet", "--no-recurse-submodules"}
	if role == TestsRole {
		switchArgs = append(switchArgs, "--no-overwrite-ignore")
	}
	switchArgs = append(switchArgs, "-c", ownBranch, baseCommit)
	if _, err := w.git(writeCtx, w.dir, nil, switchArgs...); err != nil {
		if writeCtx.Err() == nil && exitCode(err) == 1 {
			_, branchNowExists, lErr := w.lookupCommit(writeCtx, "refs/heads/"+ownBranch)
			afterFacts, fErr := w.Facts(writeCtx)
			if lErr == nil && !branchNowExists && fErr == nil && afterFacts.IndexLock == "" {
				if role == TestsRole {
					blocked, readErr := w.ignoredJoinConflicts(writeCtx, "HEAD", baseCommit)
					if readErr != nil {
						return 0, CopyFacts{}, assignmentSwitchFailed(errors.Join(err, readErr))
					}
					if len(blocked) > 0 {
						afterFacts.ConflictPaths = blocked
						return Refused, afterFacts, nil
					}
				}
				if afterFacts.UncommittedCount > 0 {
					return ChangedDuringJoin, afterFacts, nil
				}
			}
		}
		return w.handleJoinWriteError(writeCtx, role, assignmentSwitchFailed(err))
	}
	joinedFacts, err := w.Facts(writeCtx)
	if err != nil {
		return 0, CopyFacts{}, err
	}
	return w.finishAssignmentJoin(writeCtx, Joined, joinedFacts)
}

// indexLockStep formats the recovery instruction when a working copy's
// index.lock is present at lockPath.
func indexLockStep(role Role, lockPath string) string {
	tool := "get_builder_assignment"
	if role == TestsRole {
		tool = "get_test_writer_assignment"
	}
	return IndexLockStep(tool, lockPath)
}

// handleJoinWriteError handles an error from a copy-changing git command in
// join. A *stagedOnlyError becomes Refused with CopyFacts.StagedOnly and
// leaves those entries intact. If writeCtx did not time out and index.lock is
// present (held by another process that acquired the lock during join), it
// returns Refused with the lock's recovery step. Highbay never deletes
// index.lock; if a timeout kills a copy-changing git command while it holds
// index.lock, the next Join refuses with the lock's recovery step.
func (w WorkingCopy) handleJoinWriteError(writeCtx context.Context, role Role,
	err error) (JoinOutcome, CopyFacts, error) {
	if writeCtx.Err() != nil {
		return 0, CopyFacts{}, err
	}
	if errors.Is(err, errHeadMoved) {
		facts, readErr := w.Facts(writeCtx)
		return ChangedDuringJoin, facts, readErr
	}
	if staged := (*stagedOnlyError)(nil); errors.As(err, &staged) {
		_, afterFacts, fErr := w.readFacts(writeCtx)
		if fErr != nil {
			return 0, CopyFacts{}, errors.Join(err, fErr)
		}
		afterFacts.StagedOnly = staged.paths
		return Refused, afterFacts, nil
	}
	lockPath := filepath.Join(w.gitDir, "index.lock")
	if _, lErr := os.Lstat(lockPath); lErr == nil {
		_, afterFacts, fErr := w.readFacts(writeCtx)
		if fErr == nil {
			afterFacts.IndexLock = lockPath
			afterFacts.Step = indexLockStep(role, lockPath)
			return Refused, afterFacts, nil
		}
	}
	return 0, CopyFacts{}, err
}

// readFacts returns the raw branch name (empty when detached) and the
// formatted CopyFacts of w.
func (w WorkingCopy) readFacts(ctx context.Context) (string, CopyFacts, error) {
	branch, facts, _, err := w.readFactsAndChanges(ctx)
	return branch, facts, err
}

// readFactsAndChanges reads what readFacts reads and also returns the copy's
// whole status, sorted by path, so a reader that needs every change reads
// status once. For a pinned copy, a folder put at either path and still
// there when status ends fails the pin's Check, so no fact read from it is
// returned.
func (w WorkingCopy) readFactsAndChanges(ctx context.Context) (string, CopyFacts, []CopyPathChange, error) {
	if err := w.opened(); err != nil {
		return "", CopyFacts{}, nil, err
	}
	var rawBranch string
	var facts CopyFacts
	head, err := w.git(ctx, w.dir, nil, "symbolic-ref", "--quiet", "HEAD")
	switch {
	case err == nil:
		rawBranch = strings.TrimPrefix(head, "refs/heads/")
		facts.Branch = CleanName(rawBranch)
	case exitCode(err) == 1:
		facts.Detached = true
	default:
		return "", CopyFacts{}, nil, err
	}
	op, err := w.readOperation()
	if err != nil {
		return "", CopyFacts{}, nil, err
	}
	facts.Operation = op
	lockPath := filepath.Join(w.gitDir, "index.lock")
	if _, err := os.Lstat(lockPath); err == nil {
		facts.IndexLock = lockPath
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", CopyFacts{}, nil, fmt.Errorf("inspect index.lock in the working copy's git folder: %w", err)
	}
	changes, err := w.ChangedPaths(ctx)
	if err != nil {
		return "", CopyFacts{}, nil, err
	}
	// Status's own confirmation covers the reads before it; confirm after
	// status too, since findings quote its uncommitted files.
	if err := w.checkPin(w.dir); err != nil {
		return "", CopyFacts{}, nil, err
	}
	facts.Uncommitted, facts.UncommittedCount = uncommittedEvidence(changes)
	return rawBranch, facts, changes, nil
}

// readOperation inspects w.gitDir to report any Git operation in progress in
// the working copy. A bisect is reported as "none".
func (w WorkingCopy) readOperation() (string, error) {
	has := func(rel string) (bool, error) {
		_, err := os.Lstat(filepath.Join(w.gitDir, rel))
		if err == nil {
			return true, nil
		}
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("inspect %s in the working copy's git folder: %w", rel, err)
	}
	if ok, err := has("rebase-apply"); err != nil || ok {
		if err != nil {
			return "", err
		}
		applying, err := has(filepath.Join("rebase-apply", "applying"))
		if err != nil {
			return "", err
		}
		if applying {
			return "am", nil
		}
		return "rebase", nil
	}
	if ok, err := has("rebase-merge"); err != nil || ok {
		return "rebase", err
	}
	if ok, err := has("CHERRY_PICK_HEAD"); err != nil || ok {
		return "cherry_pick", err
	}
	if ok, err := has("REVERT_HEAD"); err != nil || ok {
		return "revert", err
	}
	if ok, err := has("sequencer"); err != nil || ok {
		if err != nil {
			return "", err
		}
		todo, err := os.ReadFile(filepath.Join(w.gitDir, "sequencer", "todo"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("read sequencer/todo in the working copy's git folder: %w", err)
		}
		for _, line := range strings.Split(string(todo), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if strings.HasPrefix(trimmed, "revert ") || trimmed == "revert" {
				return "revert", nil
			}
			break
		}
		return "cherry_pick", nil
	}
	if ok, err := has("MERGE_HEAD"); err != nil || ok {
		return "merge", err
	}
	return "none", nil
}

// uncommittedEvidence formats the first paths and counts the whole observed
// change list, after the caller has selected the files its reader can see.
func uncommittedEvidence(changes []CopyPathChange) ([]string, int) {
	shown := make([]string, 0, min(len(changes), maxWorkFiles))
	for _, change := range changes[:min(len(changes), maxWorkFiles)] {
		shown = append(shown, CleanName(change.Path))
	}
	return shown, len(changes)
}

// ChangedPaths reads status from the registered copy's Git index and tree,
// sorted by path. A rename appears as a deletion and an addition. The list
// grows with the copy's changes, so it is read as git prints it.
func (w WorkingCopy) ChangedPaths(ctx context.Context) ([]CopyPathChange, error) {
	return w.changedPaths(ctx, nil)
}

// changedPaths reads status from the real index or a supplied private index.
func (w WorkingCopy) changedPaths(ctx context.Context, env []string) ([]CopyPathChange, error) {
	var changes []CopyPathChange
	err := w.gitEntries(ctx, w.dir, env, func(entry string) error {
		change, err := parseStatusEntry(entry)
		if err == nil {
			changes = append(changes, change)
		}
		return err
	}, copyStatusArgs...)
	switch {
	case errors.Is(err, errInvalidStatusEntry):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("read the working copy's status: %w", err)
	}
	slices.SortFunc(changes, func(a, b CopyPathChange) int { return cmp.Compare(a.Path, b.Path) })
	return slices.Compact(changes), nil
}

// prepareEarlierBranch leaves an incomplete switch for owner recovery. It
// skips leftover work when the destination is already fully installed, leaving
// the guarded Git switch to update HEAD. Otherwise it preserves earlier work.
func (w WorkingCopy) prepareEarlierBranch(
	ctx context.Context, role Role, branch, base, changeID string, facts *CopyFacts, hooks joinHooks,
) error {
	head, err := w.requireCommit(ctx, "refs/heads/"+branch)
	if err != nil {
		return err
	}
	if facts.UncommittedCount > 0 {
		inspectCheckout := w.inspectBuilderCheckout
		if role == TestsRole {
			// The ordinary Tester write protects staged project work while
			// restoring its fixed generated files under the index lock.
			inspectCheckout = w.inspectStoppedCheckout
		}
		switchState, err := inspectCheckout(ctx, head, base)
		if err != nil {
			return err
		}
		facts.IncompleteSwitch, facts.StagedOnly = switchState.incomplete, switchState.stagedOnly
		if switchState.skipsLeftovers() {
			return nil
		}
	}
	if role == TestsRole {
		if err := w.restoreTestsGenerated(ctx, head); err != nil {
			return err
		}
	}
	headTree, err := w.git(ctx, w.dir, nil, "rev-parse", "--verify", head+"^{tree}")
	if err != nil {
		return err
	}
	return w.commitLeftoversOnEarlier(ctx, branch, head, headTree, changeID, hooks)
}

// ignoredTesterFiles includes ignored files in conflict checks without
// adding them to the earlier branch or the Tester's next commit.
func (w WorkingCopy) ignoredTesterFiles(ctx context.Context, prefix string) ([]string, error) {
	gen := filepath.ToSlash(filepath.Join(prefix, "eval", "gen"))
	raw, err := w.git(ctx, w.dir, nil, "--literal-pathspecs", "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--", gen)
	if err != nil || raw == "" {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00"), nil
}

// restoreTestsGenerated restores only individual side files so unmerged entries on them
// never enter a leftover commit. It never follows a symbolic link in a leading
// path component out of the working copy. A side file that HEAD holds as a
// folder is project content and stays as it is. The side files' index entries
// are reset in one step under the index lock. A staged parent or child
// that would be lost stops the reset with a *stagedOnlyError.
func (w WorkingCopy) restoreTestsGenerated(ctx context.Context, head string) error {
	relProject, err := filepath.Rel(w.dir, w.project)
	if err != nil {
		return err
	}
	var files []string
	inHead := make(map[string]bool)
	for _, sub := range testsGeneratedPaths {
		p := filepath.ToSlash(filepath.Join(relProject, sub))
		out, err := w.git(ctx, w.dir, nil, "--literal-pathspecs", "ls-tree", head, "--", p)
		if err != nil {
			return fmt.Errorf("inspect %s in HEAD of the test writer's working copy: %w", p, err)
		}
		if meta, _, _ := strings.Cut(out, "\t"); len(strings.Fields(meta)) > 1 && strings.Fields(meta)[1] == "tree" {
			continue
		}
		inHead[p] = out != ""
		files = append(files, p)
	}
	if len(files) == 0 {
		// An empty pathspec would reset the whole index.
		return nil
	}
	if err := resetFilesToHead(ctx, w, head, files, inHead); err != nil {
		return err
	}
	for _, p := range files {
		allExist, hasNonDir, err := realParentDirs(w.dir, p)
		if err != nil {
			return err
		}
		if hasNonDir {
			// A leading component of p (such as eval or eval/design) is a
			// symbolic link or regular file, not a real folder: never follow
			// links out of the copy.
			continue
		}
		if allExist {
			target := filepath.Join(w.dir, filepath.FromSlash(p))
			if err := os.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove %s in the test writer's working copy: %w", p, err)
			}
		}
		if inHead[p] {
			if _, err := w.git(ctx, w.dir, nil, "--literal-pathspecs", "restore",
				"--no-recurse-submodules", "--source="+head, "--worktree", "--", p); err != nil {
				return fmt.Errorf("restore %s in the test writer's working copy: %w", p, err)
			}
		}
	}
	return nil
}

// realParentDirs inspects every parent component of slashPath under root using
// os.Lstat (without following symbolic links). It reports whether all parent
// components currently exist as real directories (allExist) and whether any
// existing parent component is not a directory, such as a symbolic link or
// regular file (hasNonDir).
func realParentDirs(root, slashPath string) (allExist, hasNonDir bool, err error) {
	cur := root
	parts := strings.Split(slashPath, "/")
	allExist = true
	for _, part := range parts[:len(parts)-1] {
		cur = filepath.Join(cur, part)
		info, lErr := os.Lstat(cur)
		if errors.Is(lErr, fs.ErrNotExist) {
			allExist = false
			continue
		}
		if lErr != nil {
			return false, false, fmt.Errorf("inspect %s in the test writer's working copy: %w", cur, lErr)
		}
		if !info.IsDir() {
			return false, true, nil
		}
	}
	return allExist, false, nil
}

// commitLeftoversOnEarlier snapshots any uncommitted or untracked files of w in
// a private index and commits them on rawBranch before Join switches the copy
// to the new build's branch.
func (w WorkingCopy) commitLeftoversOnEarlier(
	ctx context.Context, rawBranch, head, headTree, changeID string, hooks joinHooks,
) error {
	indexTree, indexErr := w.git(ctx, w.dir, nil, "write-tree")
	if indexErr != nil && exitCode(indexErr) < 0 {
		return indexErr
	}
	tree, err := w.snapshotTree(ctx, headTree, hooks.afterPrivateIndex)
	if err != nil {
		return err
	}
	if tree == headTree {
		if indexErr != nil || indexTree != headTree {
			// The working tree matches HEAD while the copy's index holds a
			// staged or unmerged entry; align the copy's index with HEAD so
			// git switch -c succeeds, unless that drops a staged version.
			return replaceIndex(ctx, w, head, head)
		}
		return checkIndexHead(ctx, w, head)
	}
	message := "Left uncommitted when change " + changeID + " started"
	_, err = commitTreeWithHook(ctx, w, "refs/heads/"+rawBranch, head, tree, message, hooks.afterCopyIndex)
	return err
}

// snapshotTree records w's working tree (as git add --all over headTree would
// stage it) in a temporary private index inside w.gitDir and returns the
// resulting tree object ID.
func (w WorkingCopy) snapshotTree(
	ctx context.Context, headTree string, afterPrivateIndex func() error,
) (tree string, err error) {
	tmp, err := os.MkdirTemp(w.gitDir, "highbay-join-*")
	if err != nil {
		return "", fmt.Errorf("create a temporary folder for the join snapshot: %w", err)
	}
	defer func() {
		err = errors.Join(err, os.RemoveAll(tmp))
	}()
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}
	tree, err = w.stageSnapshotTree(ctx, headTree, env)
	if err != nil {
		return "", err
	}
	if afterPrivateIndex != nil {
		if err := afterPrivateIndex(); err != nil {
			return "", err
		}
	}
	return tree, nil
}

// stageSnapshotTree applies the same snapshot rules for leftover commits
// and a private comparison of staged versions.
func (w WorkingCopy) stageSnapshotTree(ctx context.Context, headTree string, env []string) (string, error) {
	if _, err := w.git(ctx, w.dir, env, "read-tree", headTree); err != nil {
		return "", fmt.Errorf("snapshot the working copy: %w", err)
	}
	if _, err := w.git(ctx, w.dir, env, "add", "--all"); err != nil {
		return "", fmt.Errorf("snapshot the working copy: %w", err)
	}
	tree, err := w.git(ctx, w.dir, env, "write-tree")
	if err != nil {
		return "", fmt.Errorf("snapshot the working copy: %w", err)
	}
	return tree, nil
}

// requireCommit returns the full object name of commit in w's repository,
// reading through w.gitDir so the copy's own .git is never read.
func (w WorkingCopy) requireCommit(ctx context.Context, commit string) (string, error) {
	id, found, err := w.lookupCommit(ctx, commit)
	if err == nil && !found {
		err = fmt.Errorf("%s is not a commit git can read in the project's repository", commit)
	}
	return id, err
}

// lookupCommit returns the full object name of the commit name resolves to in
// w's repository, reading through w.gitDir so the copy's own .git is never
// read, and false when git finds no commit it can read there.
func (w WorkingCopy) lookupCommit(ctx context.Context, name string) (string, bool, error) {
	id, err := w.git(ctx, w.dir, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", name+"^{commit}")
	switch {
	case err == nil:
		return id, true, nil
	case exitCode(err) == 1:
		return "", false, nil
	default:
		return "", false, fmt.Errorf("resolve commit %s: %w", name, err)
	}
}
