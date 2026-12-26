// This file checks whether the working files can serve a worker's assignment.
package testwriter

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// SliceJoinCollisions records a checkout and the reasons its assigned
// branch switch would need owner recovery.
type SliceJoinCollisions struct {
	Head             string
	Destination      string
	Paths            []string
	IncompleteSwitch bool
	StagedOnly       []string
}

// IgnoredAdvanceCollision reports that moving a working copy from Head to
// Result would replace ignored files. The copy and index have not changed.
// Only the owner can open a fresh list of the paths for this update.
type IgnoredAdvanceCollision struct {
	Head      string
	Result    string
	Folder    WorkingCopyFolder
	PathCount int
}

// WorkingCopyFolder identifies the directory that held an observed checkout.
// It lets a saved review refuse a different folder opened at the same path.
type WorkingCopyFolder struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

// Error tells the worker where to ask for recovery without exposing ignored
// files or their path labels.
func (e *IgnoredAdvanceCollision) Error() string {
	return "Ignored files block the update to your working copy. The project owner can review them in Needs you on Build."
}

// assignmentCheckoutError keeps Git and filesystem details available to
// Go callers. Only message leaves the copy through errors and telemetry.
type assignmentCheckoutError struct {
	message string
	cause   error
}

// assignedPath records the name and mode the destination commit tracks.
type assignedPath struct {
	name string
	mode string
}

// SliceJoinConflicts reads the ignored files that block switching.
// An existing branch supplies its current tip. Otherwise base is the commit
// the switch will use to create it. The exact commit pair binds a listing.
func (w WorkingCopy) SliceJoinConflicts(ctx context.Context, branch, base string) (SliceJoinCollisions, error) {
	head, err := w.Head(ctx)
	if err != nil {
		return SliceJoinCollisions{}, err
	}
	destination, _, err := w.joinDestination(ctx, branch, base)
	if err != nil {
		return SliceJoinCollisions{}, err
	}
	paths, err := w.ignoredJoinConflicts(ctx, head, destination)
	if err != nil {
		return SliceJoinCollisions{}, err
	}
	return SliceJoinCollisions{Head: head, Destination: destination, Paths: paths}, nil
}

// IgnoredAdvancePaths lists the exact ignored obstructions for a recorded
// update. A false current result means the recorded checkout or the replayed
// commit is gone. The caller already inspected the Git operation and index lock.
func (w WorkingCopy) IgnoredAdvancePaths(
	ctx context.Context, head, result string, folder WorkingCopyFolder,
) (paths []string, current bool, err error) {
	observed, err := folderIdentity(w.dir)
	if err != nil || observed != folder {
		return nil, false, err
	}
	tip, err := w.Head(ctx)
	if err != nil || tip != head {
		return nil, false, err
	}
	if _, found, err := w.lookupCommit(ctx, result); err != nil || !found {
		return nil, false, err
	}
	paths, err = w.ignoredJoinConflicts(ctx, head, result)
	return paths, true, err
}

// InspectSliceJoin observes both name collisions and earlier-checkout
// recovery. A names listing uses SliceJoinConflicts to avoid the latter probe.
func (w WorkingCopy) InspectSliceJoin(
	ctx context.Context, number int, branch, base string, facts CopyFacts,
) (SliceJoinCollisions, error) {
	result, err := w.SliceJoinConflicts(ctx, branch, base)
	if err != nil {
		return SliceJoinCollisions{}, err
	}
	// Avoid probing file contents against the destination index while
	// an ignored path that index would track is present.
	if len(result.Paths) == 0 && facts.UncommittedCount > 0 && isEarlierBuilderBranch(facts.Branch, facts.Detached, number) {
		state, err := w.inspectBuilderCheckout(ctx, result.Head, result.Destination)
		if err != nil {
			return SliceJoinCollisions{}, err
		}
		result.IncompleteSwitch, result.StagedOnly = state.incomplete, state.stagedOnly
	}
	return result, nil
}

// UnconfirmedSliceFiles identifies paths added by the assigned tip
// that the earlier commit did not track. While the copy is off the assigned
// branch, file readers withhold paths whose index entries already match the
// assigned tip or whose indexed names still match a Git ignore rule.
func (w WorkingCopy) UnconfirmedSliceFiles(
	ctx context.Context, head, branch, base string,
) ([]string, error) {
	destination, _, err := w.joinDestination(ctx, branch, base)
	if err != nil || head == destination {
		return nil, err
	}
	incoming, err := w.incomingSwitchPaths(ctx, head, destination, "A")
	if err != nil || len(incoming) == 0 {
		return nil, err
	}
	different, err := indexChanges(ctx, w, destination)
	if err != nil {
		return nil, err
	}
	changed := make(map[string]bool)
	for name := range strings.SplitSeq(strings.TrimSuffix(different, "\x00"), "\x00") {
		changed[name] = true
	}
	var unconfirmed, uncertain []string
	for _, path := range incoming {
		if changed[path.name] {
			uncertain = append(uncertain, path.name)
		} else {
			unconfirmed = append(unconfirmed, path.name)
		}
	}
	ignored, err := w.listIgnoredSwitchPaths(ctx, "--cached", uncertain)
	if err != nil {
		return nil, err
	}
	// A Git pathspec can also match indexed children of an added file.
	// Withhold only the names that the incoming tree would track.
	for _, name := range ignored {
		if _, found := slices.BinarySearch(uncertain, name); found {
			unconfirmed = append(unconfirmed, name)
		}
	}
	slices.Sort(unconfirmed)
	return slices.Compact(unconfirmed), nil
}

// SliceReviewFacts reports the earlier checkout's own changed files. An
// incoming file already placed in the index belongs in neither the ordinary
// review labels nor the worker refusal until the parent checkout changes.
func (w WorkingCopy) SliceReviewFacts(
	ctx context.Context, head, branch, base string, facts CopyFacts,
) (CopyFacts, error) {
	if facts.UncommittedCount == 0 {
		return facts, nil
	}
	hidden, err := w.UnconfirmedSliceFiles(ctx, head, branch, base)
	var changes []CopyPathChange
	if err == nil {
		if len(hidden) == 0 {
			return facts, nil
		}
		changes, err = w.ChangedPaths(ctx)
	}
	if err != nil {
		return CopyFacts{}, &assignmentCheckoutError{
			message: "Git could not check which working files belong to the earlier branch. Check the working copy and try again.",
			cause:   err,
		}
	}
	visible := slices.DeleteFunc(changes, func(change CopyPathChange) bool {
		_, withheld := slices.BinarySearch(hidden, change.Path)
		return withheld
	})
	facts.Uncommitted, facts.UncommittedCount = uncommittedEvidence(visible)
	var staged []string
	for _, name := range facts.StagedOnly {
		if _, withheld := slices.BinarySearch(hidden, name); !withheld {
			staged = append(staged, name)
		}
	}
	facts.StagedOnly = staged
	return facts, nil
}

// Error is suitable for an error returned outside the working copy.
func (e *assignmentCheckoutError) Error() string { return e.message }

// Unwrap preserves errors.Is, errors.As and the underlying Git exit code.
func (e *assignmentCheckoutError) Unwrap() error { return e.cause }

// assignmentSwitchFailed describes a checkout failure that the file or
// index recovery did not explain.
func assignmentSwitchFailed(err error) error {
	return &assignmentCheckoutError{
		message: "Git could not switch the working folder to the assigned branch. Check its Git status, then read the assignment again.",
		cause:   err,
	}
}

// finishAssignmentJoin refuses delivery when a populated submodule's
// checkout differs from the commit recorded by the assigned parent. A
// staged gitlink alone does not establish what the worker will read on disk.
func (w WorkingCopy) finishAssignmentJoin(
	ctx context.Context, joined JoinOutcome, facts CopyFacts,
) (JoinOutcome, CopyFacts, error) {
	if facts.UncommittedCount == 0 {
		return joined, facts, nil
	}
	changed, err := w.git(ctx, w.dir, nil, "diff-index", "--raw", "-z", "--no-renames",
		"--ignore-submodules=dirty", "--diff-filter=M", "HEAD", "--")
	var modes map[string]string
	if err == nil {
		modes, err = parseDiffTreeTargets(changed)
	}
	if err == nil {
		var modules []string
		for name, mode := range modes {
			if mode == "160000" {
				modules = append(modules, name)
			}
		}
		if len(modules) == 0 {
			return joined, facts, nil
		}
		// Compare actual submodule commits with HEAD. The raw comparison
		// also reports an index mismatch when the on-disk commit is correct.
		args := []string{"--literal-pathspecs", "diff", "--numstat", "-z", "--no-ext-diff", "--no-textconv",
			"--no-renames", "--ignore-submodules=dirty", "--submodule=short", "HEAD", "--"}
		var revisions string
		revisions, err = w.git(ctx, w.dir, nil, append(args, modules...)...)
		if err == nil {
			if revisions == "" {
				return joined, facts, nil
			}
			facts.Step = "Preserve any local submodule work, " +
				"check out the submodule commits recorded by the parent branch, then read the assignment again."
			return Refused, facts, nil
		}
	}
	return 0, CopyFacts{}, &assignmentCheckoutError{
		message: "Git could not check the submodule commits in the assigned branch. Check the working folder, then try again.",
		cause:   err,
	}
}

// joinDestination selects the exact tree a switch will request.
func (w WorkingCopy) joinDestination(ctx context.Context, branch, base string) (string, bool, error) {
	tip, exists, err := w.lookupCommit(ctx, "refs/heads/"+branch)
	if err != nil || exists {
		return tip, exists, err
	}
	commit, err := w.requireCommit(ctx, base)
	return commit, false, err
}

// inspectSliceJoinRefusal rereads a live checkout when Git refused to write.
// A newly introduced ignored collision blocks the owner review just like one
// seen before the switch. Index-lock and cancellation errors keep their
// existing recovery instructions.
func (w WorkingCopy) inspectSliceJoinRefusal(
	ctx context.Context, role Role, number int, branch, base string, writeErr error,
) (JoinOutcome, CopyFacts, error) {
	facts, err := w.Facts(ctx)
	if err != nil {
		return 0, CopyFacts{}, assignmentSwitchFailed(errors.Join(writeErr, err))
	}
	if facts.IndexLock != "" {
		facts.Step = indexLockStep(role, facts.IndexLock)
		return Refused, facts, nil
	}
	if facts.Operation != "none" {
		return Refused, facts, nil
	}
	collisions, err := w.InspectSliceJoin(ctx, number, branch, base, facts)
	if err != nil {
		return 0, CopyFacts{}, assignmentSwitchFailed(errors.Join(writeErr, err))
	}
	facts.ConflictPaths = collisions.Paths
	facts.IncompleteSwitch, facts.StagedOnly = collisions.IncompleteSwitch, collisions.StagedOnly
	if facts.IncompleteSwitch || len(facts.StagedOnly) > 0 || len(facts.ConflictPaths) > 0 {
		return Refused, facts, nil
	}
	if facts.UncommittedCount > 0 {
		return ChangedDuringJoin, facts, nil
	}
	return 0, CopyFacts{}, assignmentSwitchFailed(writeErr)
}

// refuseIgnoredAdvance checks the exact checkout change before any cleanup,
// index refresh, or file-writing merge for this update.
func (w WorkingCopy) refuseIgnoredAdvance(ctx context.Context, head, result string) error {
	paths, err := w.ignoredJoinConflicts(ctx, head, result)
	if err != nil || len(paths) == 0 {
		return err
	}
	folder, err := folderIdentity(w.dir)
	if err != nil {
		return err
	}
	return &IgnoredAdvanceCollision{Head: head, Result: result, Folder: folder, PathCount: len(paths)}
}

// folderIdentity identifies the directory at path without following a
// symbolic link there, such as one replacing a registered checkout. Anything
// other than a directory is ErrFolderInUse.
func folderIdentity(path string) (WorkingCopyFolder, error) {
	var info unix.Stat_t
	if err := unix.Lstat(path, &info); err != nil {
		return WorkingCopyFolder{}, err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFDIR {
		return WorkingCopyFolder{}, ErrFolderInUse
	}
	return WorkingCopyFolder{Device: uint64(info.Dev), Inode: uint64(info.Ino)}, nil
}

// ignoredJoinConflicts asks Git about ignored entries only where the
// destination lays down a file or changes its kind. A deletion alone
// leaves ignored neighbors in place.
func (w WorkingCopy) ignoredJoinConflicts(ctx context.Context, head, destination string) ([]string, error) {
	incoming, err := w.incomingSwitchPaths(ctx, head, destination, "AMT")
	if err != nil || len(incoming) == 0 {
		return nil, err
	}
	var scopes []string
	fd, err := unix.Open(w.dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == nil {
		dir := os.NewFile(uintptr(fd), w.dir)
		err = errors.Join(collectSwitchScopes(ctx, dir, "", incoming, &scopes), dir.Close())
	}
	if err != nil {
		return nil, &assignmentCheckoutError{
			message: "Highbay could not inspect the local files the branch switch would replace. Check the working folder, then try again.",
			cause:   err,
		}
	}
	ignored, err := w.listIgnoredSwitchPaths(ctx, "--others", scopes)
	slices.Sort(ignored)
	return slices.Compact(ignored), err
}

// incomingSwitchPaths reads the destination-side paths selected by filter.
// Sorting keeps every directory's descendants together for the scope walk.
func (w WorkingCopy) incomingSwitchPaths(
	ctx context.Context, head, destination, filter string,
) ([]assignedPath, error) {
	out, err := w.git(ctx, w.dir, nil, "diff-tree", "-r", "-z", "--no-commit-id",
		"--no-renames", "--ignore-submodules=none", "--diff-filter="+filter, head, destination, "--")
	var modes map[string]string
	if err == nil {
		modes, err = parseDiffTreeTargets(out)
	}
	if err != nil {
		return nil, &assignmentCheckoutError{
			message: "Git could not compare the current and assigned commits. Check the working folder, then try again.",
			cause:   err,
		}
	}
	paths := make([]assignedPath, 0, len(modes))
	for name, mode := range modes {
		paths = append(paths, assignedPath{name: name, mode: mode})
	}
	slices.SortFunc(paths, func(a, b assignedPath) int { return cmp.Compare(a.name, b.name) })
	return paths, nil
}

// listIgnoredSwitchPaths lets Git apply its current exclude rules within
// literal scopes. An argument list which exceeds the OS limit is split,
// leaving the same paths covered without asking Git to scan the whole copy.
func (w WorkingCopy) listIgnoredSwitchPaths(
	ctx context.Context, selection string, scopes []string,
) ([]string, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	args := []string{"--literal-pathspecs", "ls-files", "-z", selection, "--ignored", "--exclude-standard", "--"}
	out, err := w.git(ctx, w.dir, nil, append(args, scopes...)...)
	if errors.Is(err, unix.E2BIG) && len(scopes) > 1 {
		mid := len(scopes) / 2
		left, err := w.listIgnoredSwitchPaths(ctx, selection, scopes[:mid])
		if err != nil {
			return nil, err
		}
		right, err := w.listIgnoredSwitchPaths(ctx, selection, scopes[mid:])
		return append(left, right...), err
	}
	if err != nil {
		return nil, &assignmentCheckoutError{
			message: "Git could not check which local files are ignored. Check the working folder, then try again.",
			cause:   err,
		}
	}
	if out == "" {
		return nil, nil
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00"), nil
}

// collectSwitchScopes finds existing entries Git may replace. It reads
// only parents of incoming paths and stops at an incoming leaf or a local
// non-directory ancestor. The open directory stays pinned while probing
// its entries, and a symlink is always a file to preserve.
func collectSwitchScopes(
	ctx context.Context, dir *os.File, prefix string, incoming []assignedPath, scopes *[]string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fd := int(dir.Fd())
	var entries []string
	for len(incoming) > 0 {
		name, _, hasChildren := strings.Cut(incoming[0].name, "/")
		end := 1
		for end < len(incoming) && strings.HasPrefix(incoming[end].name, name+"/") {
			end++
		}
		group := incoming[:end]
		incoming = incoming[end:]
		var info unix.Stat_t
		if err := unix.Fstatat(fd, name, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return err
		}
		isDir := info.Mode&unix.S_IFMT == unix.S_IFDIR
		if !hasChildren && isDir && group[0].mode == "160000" {
			// A gitlink records a submodule commit in the parent
			// index and leaves an existing submodule directory in place.
			continue
		}
		if entries == nil {
			var err error
			entries, err = dir.Readdirnames(-1)
			if err != nil {
				return err
			}
			slices.Sort(entries)
		}
		diskName, err := switchScopeName(fd, name, info, entries)
		if err != nil {
			return err
		}
		relative := path.Join(prefix, diskName)
		if !hasChildren || !isDir {
			*scopes = append(*scopes, relative)
			continue
		}
		next, err := unix.Openat(fd, diskName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		child := os.NewFile(uintptr(next), diskName)
		for i := range group {
			group[i].name = group[i].name[len(name)+1:]
		}
		if err := errors.Join(collectSwitchScopes(ctx, child, relative, group, scopes), child.Close()); err != nil {
			return err
		}
	}
	return nil
}

// switchScopeName uses the spelling from the directory. If the filesystem
// found a file under a different spelling, compare directory-entry identity
// without assuming how the volume treats case or Unicode. If multiple names
// refer to that inode and none is an exact match, the name is ambiguous.
func switchScopeName(fd int, name string, info unix.Stat_t, entries []string) (string, error) {
	if _, exact := slices.BinarySearch(entries, name); exact {
		return name, nil
	}
	var match string
	for _, entry := range entries {
		var candidate unix.Stat_t
		err := unix.Fstatat(fd, entry, &candidate, unix.AT_SYMLINK_NOFOLLOW)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return "", err
		}
		if candidate.Ino == info.Ino && candidate.Dev == info.Dev {
			if match != "" {
				return "", errors.New("more than one directory entry matches an incoming name")
			}
			match = entry
		}
	}
	if match == "" {
		return "", errors.New("a working file moved while checking the switch")
	}
	return match, nil
}
