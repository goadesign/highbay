// This file runs git for the working copy: the commands that read and write
// it, the private snapshot Check builds from, and the commit Record makes.
// Every command on the copy names, through WorkingCopy.git or the arguments
// WorkingCopy.repo returns, the administrative folder the project's
// repository keeps for the copy.
package testwriter

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/gitenv"
)

type (
	// capBuffer keeps the first limit bytes written to it and counts the
	// rest, never failing a write, so a command's output is drained to the
	// end.
	capBuffer struct {
		// buf holds the kept bytes.
		buf bytes.Buffer
		// limit is the most bytes buf keeps.
		limit int
		// dropped counts the bytes written past limit.
		dropped int
	}

	// changedPath is one path a working copy's snapshot adds, changes or
	// deletes compared with the copy's base.
	changedPath struct {
		// path is relative to the copy's root, slash-separated.
		path string
		// added reports that the base has no file at path, so undoing the
		// change means deleting it; otherwise the base's file is restored.
		added bool
	}

	// indexEntry is one entry of a working copy's index as git ls-files -s
	// -v -z lists it, without its object ID, which no reader needs.
	indexEntry struct {
		// tag is the ls-files -v letter: H for an entry Git compares with
		// its file, S for skip-worktree, M for a conflict, and a lowercase
		// letter for an entry marked assume-unchanged.
		tag byte
		// mode is the entry's octal mode, such as 100644, or 160000 for a
		// submodule.
		mode string
		// stage is "0", or "1" to "3" for a side of a conflict.
		stage string
		// path is relative to the copy's root, slash-separated, with Git's
		// bytes unchanged.
		path string
	}

	// heldIndex is how Git reads the copy's index in heldStagedPaths: env
	// names the index file and files are the open files the command
	// inherits. close releases them.
	heldIndex struct {
		// env sets GIT_INDEX_FILE.
		env []string
		// files is the index opened through the registration folder, as
		// descriptor 3, or nothing when the copy has no index file.
		files []*os.File
		// empty is the private folder whose missing "index" Git reads for a
		// copy with no index file, or "" when files holds the index.
		empty string
	}

	// IndexLockError reports that updating the working copy's index failed
	// because Git could not create index.lock at Path.
	IndexLockError struct {
		// Path is the absolute path of index.lock in the working copy's git folder.
		Path string
		// Err is the underlying git read-tree failure.
		Err error
	}

	// stagedOnlyError names staged entries that a reset or replacement
	// of the working copy's index would discard.
	stagedOnlyError struct {
		paths []string
	}
)

const (
	// maxGitStdout bounds the standard output git may print for one command
	// git reads whole; a listing that grows with the project goes through
	// gitEntries instead.
	maxGitStdout = 1 << 20
	// maxGitStderr bounds the standard error kept for an error message.
	maxGitStderr = 4 << 10
)

// errHeadMoved means a concurrent Git update changed the commit during
// index preparation. The private index was never installed.
var errHeadMoved = errors.New("the working copy's checked-out commit changed while preparing its index")

// copyStatusArgs lists each working-copy change separately, including both
// ends of a rename and submodule edits hidden by the project's Git settings.
var copyStatusArgs = []string{"status", "--porcelain", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=none"}

// errInvalidStatusEntry means git status --porcelain -z printed an entry
// without its two status columns, a space and a path.
var errInvalidStatusEntry = errors.New("Git returned an invalid working copy status entry")

// gitFlags prevent optional read-side index refreshes and turn off what git
// would otherwise run on the repository's or the
// working copy's say: hooks (a repository's core.hooksPath may name a folder
// of the working copy, which its author writes) and the file system monitor.
// They also make git ignore replace refs, which the copy's author can add to
// the repository the copy shares with the project: with them, a commit could
// stand for another one, and a base compared with the copy could show the
// author's own changes as already there.
var gitFlags = []string{"--no-optional-locks", "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}

// Error names the first path whose staged entries would be dropped.
func (e *stagedOnlyError) Error() string {
	return "replacing the working copy's index would discard staged work for " + ShownStagedPaths(e.paths)
}

// Error returns the underlying failure's text.
func (e *IndexLockError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the underlying failure.
func (e *IndexLockError) Unwrap() error {
	return e.Err
}

// Write keeps what fits in the limit and counts the rest.
func (c *capBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), max(c.limit-c.buf.Len(), 0))
	c.buf.Write(p[:keep])
	c.dropped += len(p) - keep
	return len(p), nil
}

// git runs one git command from dir with gitFlags and gitEnv plus env, with no
// standard input, and returns its standard output without the final newline.
// A failed command's error wraps its *exec.ExitError and quotes the start of
// its standard error.
func git(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd, stderr := gitCommand(ctx, dir, env, args)
	stdout := &capBuffer{limit: maxGitStdout}
	cmd.Stdout = stdout
	if err := cmd.Run(); err != nil {
		failed := gitFailed(args, err, stderr)
		if stdout.dropped > 0 {
			return "", failed
		}
		return strings.TrimSuffix(stdout.buf.String(), "\n"), failed
	}
	if stdout.dropped > 0 {
		return "", fmt.Errorf("git %s printed more than %d bytes", strings.Join(args, " "), maxGitStdout)
	}
	return strings.TrimSuffix(stdout.buf.String(), "\n"), nil
}

// gitEntries runs one git command as git does, for a -z listing that grows
// with the project or its staged changes: it passes each NUL-terminated
// entry to visit as git prints it, so no part of the listing is kept but
// what visit keeps, and maxGitStdout does not apply. env is added to git's
// environment as git() adds it. An error from visit stops git and is
// returned as is. A failed command's error is git's, as git reports it; a
// listing whose last entry has no NUL is an error.
func gitEntries(ctx context.Context, dir string, env []string, visit func(string) error, args ...string) error {
	return gitEntriesWithFiles(ctx, dir, env, nil, visit, args...)
}

// gitEntriesWithFiles is gitEntries for a command that also inherits files,
// the first as file descriptor 3, as exec.Cmd's ExtraFiles passes them.
func gitEntriesWithFiles(
	ctx context.Context, dir string, env []string, files []*os.File, visit func(string) error, args ...string,
) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	cmd, stderr := gitCommand(ctx, dir, env, args)
	cmd.ExtraFiles = files
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return gitFailed(args, err, stderr)
	}
	out := bufio.NewReader(pipe)
	var entry string
	var read, visited error
	for read == nil && visited == nil {
		entry, read = out.ReadString(0)
		if read == nil {
			visited = visit(entry[:len(entry)-1])
		}
	}
	if visited != nil || !errors.Is(read, io.EOF) {
		// git may still be printing: stop it so Wait can return.
		stop()
	}
	waited := cmd.Wait()
	switch {
	case visited != nil:
		return visited
	case !errors.Is(read, io.EOF):
		return fmt.Errorf("read git %s: %w", strings.Join(args, " "), read)
	case waited != nil:
		return gitFailed(args, waited, stderr)
	case entry != "":
		return fmt.Errorf("git %s ended its listing inside an entry", strings.Join(args, " "))
	}
	return nil
}

// listIndex passes each entry of the index that repo names to visit, in
// Git's path order, running git ls-files -s -v -z from dir; visit's error
// stops the listing. An entry without the documented fields is an error.
func listIndex(ctx context.Context, dir string, repo []string, visit func(indexEntry) error) error {
	args := append(slices.Clone(repo), "ls-files", "-s", "-v", "-z")
	return gitEntries(ctx, dir, nil, func(raw string) error {
		// The tag, mode, object and stage come before the first tab, and
		// the path after it.
		fields, path, found := strings.Cut(raw, "\t")
		parts := strings.Split(fields, " ")
		if !found || len(parts) != 4 || len(parts[0]) != 1 {
			return errors.New("git ls-files -s -v -z listed an index entry without its documented fields")
		}
		return visit(indexEntry{tag: parts[0][0], mode: parts[1], stage: parts[3], path: path})
	}, args...)
}

// parseStatusEntry reads one entry of git status --porcelain -z: the index's
// and the files' status columns, a space, then the path with Git's bytes.
// Every reader of the copy's status parses its entries here. Without
// --no-renames, a rename's second path would be an entry of its own, so
// every status command here passes it.
func parseStatusEntry(entry string) (CopyPathChange, error) {
	if len(entry) < 4 || entry[2] != ' ' {
		return CopyPathChange{}, errInvalidStatusEntry
	}
	return CopyPathChange{Path: entry[3:], Index: entry[0], Worktree: entry[1]}, nil
}

// gitCommand prepares one git command from dir with gitFlags and gitEnv plus
// env, keeping the start of its standard error. It has no standard input
// unless the caller sets cmd.Stdin.
func gitCommand(ctx context.Context, dir string, env, args []string) (*exec.Cmd, *capBuffer) {
	full := append(append([]string{"-C", dir}, gitFlags...), args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(gitEnv(), env...)
	stderr := &capBuffer{limit: maxGitStderr}
	cmd.Stderr = stderr
	return cmd, stderr
}

// gitFailed describes the git command args that failed with err, quoting
// the start of its standard error, which an *exec.ExitError also carries.
func gitFailed(args []string, err error, stderr *capBuffer) error {
	if exit, ok := err.(*exec.ExitError); ok {
		exit.Stderr = stderr.buf.Bytes()
	}
	return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.buf.String()))
}

// stageOnBranch reads the commit branch points at in the working copy, and
// records the copy's files, as `git add --all` would commit them on top of
// that tip, in the private index file index. It then writes those files under
// dst, which must not exist. It returns the tip and, in Git's order, each path
// whose entry the copy's own index stages against it, which Record requires
// to be staged still (heldStagedPaths).
//
// From the first read of the copy's branch to the last read of its files, it
// holds the copy's index lock (reserveIndex). A Git command that would write
// the index, such as a branch switch, fails meanwhile on Git's lock error
// before it changes a file. A switch that wrote its index and files before
// the lock was taken but has not yet moved HEAD leaves the paths it changed
// staged against the tip. Record refuses when returning to the branch puts
// any of them back at the tip's version. A working file another program
// writes while the files are read is recorded like any editor save. The
// copy's own index and files are only read.
//
// A copy that is not on branch, is detached or has a Git operation in
// progress is an *AuthorError holding the working-copy finding, which names
// an index lock another command holds. On its branch, such a lock is an
// *IndexLockError. Neither stages anything.
func stageOnBranch(
	ctx context.Context, wc WorkingCopy, branch, index, dst string,
) (tip string, staged []string, err error) {
	env := []string{"GIT_INDEX_FILE=" + index}
	err = reserveIndex(wc, func() error {
		rawBranch, facts, err := wc.readFacts(ctx)
		if err != nil {
			return err
		}
		if facts.Detached || rawBranch != branch || facts.Operation != "none" {
			// The lock the finding would name is this call's own.
			facts.IndexLock = ""
			return &AuthorError{Finding: workingCopyFinding(branch, facts)}
		}
		if tip, err = wc.requireCommit(ctx, "refs/heads/"+branch); err != nil {
			return err
		}
		if staged, err = heldIndexChanges(ctx, wc, tip); err != nil {
			return err
		}
		if _, err := wc.git(ctx, wc.dir, env, "read-tree", tip); err != nil {
			return fmt.Errorf("snapshot the working copy: %w", err)
		}
		if _, err := wc.git(ctx, wc.dir, env, "add", "--all"); err != nil {
			return fmt.Errorf("snapshot the working copy: %w", err)
		}
		return nil
	})
	if busy := (*IndexLockError)(nil); errors.As(err, &busy) {
		// A copy that also left its branch gets the author's finding, which
		// names the lock another command holds.
		rawBranch, facts, factsErr := wc.readFacts(ctx)
		if factsErr == nil && (facts.Detached || rawBranch != branch || facts.Operation != "none") {
			return "", nil, &AuthorError{Finding: workingCopyFinding(branch, facts)}
		}
		return "", nil, errors.Join(err, factsErr)
	}
	if err != nil {
		return "", nil, err
	}
	prefix := "--prefix=" + dst + string(filepath.Separator)
	if _, err := wc.git(ctx, wc.dir, env, "checkout-index", "--all", prefix); err != nil {
		return "", nil, fmt.Errorf("write the working copy's snapshot: %w", err)
	}
	return tip, staged, nil
}

// changedSince returns the paths, relative to the copy's root and in git's
// order, that the snapshot recorded in the private index file index adds,
// changes or deletes compared with the commit base, each with whether the
// base lacks it. Renames are not detected, so a moved file is one path
// deleted and one added.
func changedSince(ctx context.Context, wc WorkingCopy, index, base string) ([]changedPath, error) {
	tree, err := wc.git(ctx, wc.dir, []string{"GIT_INDEX_FILE=" + index}, "write-tree")
	if err != nil {
		return nil, fmt.Errorf("record the working copy's files: %w", err)
	}
	out, err := wc.git(ctx, wc.dir, nil, "diff-tree", "-r", "-z", "--name-status", "--no-renames",
		"--ignore-submodules=none", base, tree)
	if err != nil {
		return nil, fmt.Errorf("compare the working copy with its base: %w", err)
	}
	if out == "" {
		return nil, nil
	}
	// Each change is a status letter and a path, both ended by a NUL.
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("compare the working copy with its base: git printed %d fields, not status and path pairs", len(fields))
	}
	paths := make([]changedPath, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		paths = append(paths, changedPath{path: fields[i+1], added: fields[i] == "A"})
	}
	return paths, nil
}

// writeTree records every file under src, the snapshot stageOnBranch wrote and
// the check then changed and compiled, in the private index, and writes that
// index as a tree into the working copy's repository. It returns the tree's
// ID. Ignore rules do not apply here: a file the author's ignore file names,
// such as the regenerated gen/ folder, was compiled, so it is recorded too.
// (Files those rules kept out of the copy's snapshot never reached src.)
func writeTree(ctx context.Context, wc WorkingCopy, index, src string) (string, error) {
	env := []string{"GIT_INDEX_FILE=" + index}
	if _, err := wc.git(ctx, src, env, "add", "--all", "--force"); err != nil {
		return "", fmt.Errorf("record the checked files: %w", err)
	}
	tree, err := wc.git(ctx, src, env, "write-tree")
	if err != nil {
		return "", fmt.Errorf("record the checked files: %w", err)
	}
	return tree, nil
}

// commitTree records an accepted tree only on the exact tip the caller
// checked, refusing with *BranchMovedError when ref reads at another commit.
// Its index reservation spans the expected-tip reference CAS; the real index
// is published only after that CAS succeeds. Under that reservation it
// refuses, recording nothing, when a path in checkedStaged, staged against
// the tip when the files were read (stageOnBranch), is no longer staged, and
// when the index stages an entry that matches neither the checked tip nor
// tree. When the tip already holds tree, nothing moves the branch, so a last
// read confirms the tip before it is returned. Join retains its separate
// commitTreeWithHook ordering and crash-recovery boundary below.
func commitTree(
	ctx context.Context, wc WorkingCopy, ref, tree, checkedTip, message string,
	checkedStaged []string,
) (commit string, err error) {
	branch := strings.TrimPrefix(ref, "refs/heads/")
	if err := confirmBranchTip(ctx, wc, ref, checkedTip); err != nil {
		return "", err
	}
	headTree, err := wc.git(ctx, wc.dir, nil, "rev-parse", "--verify", checkedTip+"^{tree}")
	if err != nil {
		return "", err
	}
	if headTree == tree {
		rawBranch, facts, err := wc.readFacts(ctx)
		if err != nil {
			return "", err
		}
		if facts.Detached || rawBranch != branch || facts.Operation != "none" {
			return "", &AuthorError{Finding: workingCopyFinding(branch, facts)}
		}
		if err := confirmBranchTip(ctx, wc, ref, checkedTip); err != nil {
			return "", err
		}
		return checkedTip, nil
	}
	created, err := wc.git(ctx, wc.dir, nil, "commit-tree", "--no-gpg-sign", tree, "-p", checkedTip, "-m", message)
	if err != nil {
		return "", fmt.Errorf("commit the working copy's changes: %w", err)
	}

	// Prepare the replacement index privately while holding the ordinary Git
	// index lock. A rejected reference CAS must never alter the real index.
	err = reserveIndex(wc, func() error {
		// Ordinary Git switches need this same index lock. Revalidate after
		// reserving it so a switch completed during commit-tree cannot make us
		// publish an index for a different checked-out branch.
		rawBranch, facts, err := wc.readFacts(ctx)
		if err != nil {
			return err
		}
		if facts.Detached || rawBranch != branch || facts.Operation != "none" {
			// This call removes its own reservation before the finding is
			// returned; it must not tell the author to clear our index lock.
			facts.IndexLock = ""
			return &AuthorError{Finding: workingCopyFinding(branch, facts)}
		}
		// A commit in the copy since the first read needed this lock, so it
		// has finished: the index now matches that commit, and comparing it
		// with checkedTip would call its entries staged work.
		if err := confirmBranchTip(ctx, wc, ref, checkedTip); err != nil {
			return err
		}
		staged, stagedOnly, err := heldStagedPaths(ctx, wc, checkedTip, tree)
		if err != nil {
			return err
		}
		if unstaged := notIn(checkedStaged, staged); len(unstaged) > 0 {
			return &AuthorError{Finding: Finding{Kind: FindingWorkingCopy, Message: fmt.Sprintf(
				"Git's index in your working copy no longer stages %s, which it staged when Highbay read your files, as after a switch to another branch and back. Highbay recorded nothing. Report again so Highbay checks the files your working copy holds now.",
				ShownStagedPaths(unstaged))}}
		}
		if len(stagedOnly) > 0 {
			return &AuthorError{Finding: Finding{Kind: FindingWorkingCopy, Message: fmt.Sprintf(
				"Git's index in your working copy stages entries for %s that match neither the last commit on %s nor the files Highbay is about to record, and recording replaces the index. Highbay recorded nothing. Inspect the staged versions and save any you need, reconcile them with your files, and report again.",
				ShownStagedPaths(stagedOnly), ShownBranch(branch))}}
		}
		return publishIndex(ctx, wc, false, []string{"read-tree", created}, func() error {
			if _, err := wc.git(ctx, wc.dir, nil, "update-ref", ref, created, checkedTip); err != nil {
				// A refused compare-and-swap is a move only when the branch
				// then reads at another commit; any other failure keeps its
				// cause.
				var moved *BranchMovedError
				if errors.As(confirmBranchTip(ctx, wc, ref, checkedTip), &moved) {
					return moved
				}
				return fmt.Errorf("move %s to the new commit: %w", branch, err)
			}
			commit = created
			return nil
		})
	})
	if commit != "" && err != nil {
		err = fmt.Errorf("recorded tests as commit %s on %s, but could not finish updating the working copy's index: %w", commit, ShownBranch(branch), err)
	}
	return commit, err
}

// confirmBranchTip reads ref, a full refs/heads/<branch> name, in wc. It
// returns nil when ref points at checkedTip, a *BranchMovedError naming the
// commit it points at instead, and the read's own error when Git cannot read
// it, so a failed read is never reported as a move.
func confirmBranchTip(ctx context.Context, wc WorkingCopy, ref, checkedTip string) error {
	head, err := wc.git(ctx, wc.dir, nil, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return err
	}
	if head != checkedTip {
		return &BranchMovedError{Branch: strings.TrimPrefix(ref, "refs/heads/"), From: checkedTip, To: head}
	}
	return nil
}

// reserveIndex holds the copy's ordinary Git index lock while fn runs, so no
// Git command changes the index between fn's checks and its replacement. The
// lock is made and removed in one handle on the registration folder
// (registrationFolder), the one a pinned copy holds. A lock another actor
// replaced while fn ran is left intact.
func reserveIndex(wc WorkingCopy, fn func() error) (err error) {
	lockPath := filepath.Join(wc.gitDir, "index.lock")
	admin, _, done, err := wc.registrationFolder()
	if err != nil {
		return fmt.Errorf("lock the working copy's index: %w", err)
	}
	defer func() { err = errors.Join(err, done()) }()
	adminFD := int(admin.Fd())
	flags := unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Openat(adminFD, "index.lock", flags, 0o600)
	if err != nil {
		wrapped := fmt.Errorf("lock the working copy's index: %w", &os.PathError{Op: "open", Path: lockPath, Err: err})
		if errors.Is(err, unix.EEXIST) {
			return &IndexLockError{Path: lockPath, Err: wrapped}
		}
		return wrapped
	}
	lock := os.NewFile(uintptr(fd), lockPath)
	defer func() {
		var owned, current unix.Stat_t
		ownedErr := unix.Fstat(fd, &owned)
		currentErr := unix.Fstatat(adminFD, "index.lock", &current, unix.AT_SYMLINK_NOFOLLOW)
		var removeErr error
		switch {
		case errors.Is(currentErr, unix.ENOENT):
		case ownedErr != nil:
			removeErr = ownedErr
		case currentErr != nil:
			removeErr = currentErr
		case owned.Dev == current.Dev && owned.Ino == current.Ino:
			removeErr = unix.Unlinkat(adminFD, "index.lock", 0)
		default:
			removeErr = errors.New("the working copy's index lock was replaced; it was left intact")
		}
		err = errors.Join(err, lock.Close(), removeErr)
	}()
	return fn()
}

// publishIndex runs one command on a private index and moves that index
// over the copy's own after beforeRename succeeds. With fromCurrent the private
// index starts as a copy of the current one, as a command that compares with
// the existing entries or working files needs; otherwise it starts empty. The
// private index's folder, the copy of the current index and the final move
// go through one handle on the registration folder (registrationFolder);
// Git writes the private index by its path. The caller holds the index lock
// through reserveIndex.
func publishIndex(
	ctx context.Context, wc WorkingCopy, fromCurrent bool, args []string, beforeRename func() error,
) (err error) {
	admin, _, done, err := wc.registrationFolder()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, done()) }()
	adminFD := int(admin.Fd())
	name := "highbay-index-" + strings.ToLower(rand.Text())
	if err := unix.Mkdirat(adminFD, name, 0o700); err != nil {
		return fmt.Errorf("create the working copy's private index: %w", err)
	}
	tmpFD, err := unix.Openat(adminFD, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.Join(
			fmt.Errorf("open the working copy's private index: %w", err),
			unix.Unlinkat(adminFD, name, unix.AT_REMOVEDIR),
		)
	}
	tmp := os.NewFile(uintptr(tmpFD), name)
	defer func() { err = errors.Join(err, removePrivateIndex(adminFD, tmp)) }()
	if fromCurrent {
		if err := copyIndexInto(adminFD, tmpFD); err != nil {
			return err
		}
	}
	index := filepath.Join(wc.gitDir, name, "index")
	if _, err := wc.git(ctx, wc.dir, []string{"GIT_INDEX_FILE=" + index}, args...); err != nil {
		return fmt.Errorf("prepare the working copy's index: %w", err)
	}
	if err := beforeRename(); err != nil {
		return err
	}
	if err := unix.Renameat(tmpFD, "index", adminFD, "index"); err != nil {
		return &os.LinkError{Op: "rename", Old: index, New: filepath.Join(wc.gitDir, "index"), Err: err}
	}
	return nil
}

// copyIndexInto copies the index in the registration folder adminFD into a
// new file named index in the private folder tmpFD, reading and writing
// neither through a link.
func copyIndexInto(adminFD, tmpFD int) error {
	from, err := unix.Openat(adminFD, "index", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("read the working copy's index: %w", err)
	}
	src := os.NewFile(uintptr(from), "index")
	to, err := unix.Openat(tmpFD, "index", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return errors.Join(fmt.Errorf("copy the working copy's index: %w", err), src.Close())
	}
	dst := os.NewFile(uintptr(to), "index")
	_, err = io.Copy(dst, src)
	if err := errors.Join(err, dst.Close(), src.Close()); err != nil {
		return fmt.Errorf("copy the working copy's index: %w", err)
	}
	return nil
}

// removePrivateIndex removes the private index folder tmp, inside the
// registration folder adminFD, with the files Git left in it, and closes it.
func removePrivateIndex(adminFD int, tmp *os.File) error {
	names, err := tmp.Readdirnames(-1)
	for _, name := range names {
		err = errors.Join(err, unix.Unlinkat(int(tmp.Fd()), name, 0))
	}
	err = errors.Join(err, tmp.Close())
	if err != nil {
		return fmt.Errorf("remove the working copy's private index: %w", err)
	}
	if err := unix.Unlinkat(adminFD, tmp.Name(), unix.AT_REMOVEDIR); err != nil {
		return fmt.Errorf("remove the working copy's private index: %w", err)
	}
	return nil
}

// checkIndexHead verifies the commit used to prepare an index just before
// publication. A ref-only Git update does not take the index lock.
func checkIndexHead(ctx context.Context, wc WorkingCopy, expected string) error {
	current, err := wc.requireCommit(ctx, "HEAD")
	if err != nil {
		return err
	}
	if current != expected {
		return errHeadMoved
	}
	return nil
}

// replaceIndex prepares an index for treeish. It protects entries staged
// only in the original index and publishes only while HEAD is still pinned.
func replaceIndex(ctx context.Context, wc WorkingCopy, head, treeish string) error {
	return reserveIndex(wc, func() error {
		staged, err := stagedOnlyPaths(ctx, wc, head, treeish)
		if err != nil {
			return err
		}
		if len(staged) > 0 {
			return &stagedOnlyError{paths: staged}
		}
		return publishIndex(ctx, wc, false, []string{"read-tree", treeish}, func() error {
			return checkIndexHead(ctx, wc, head)
		})
	})
}

// resetFilesToHead restores the named index entries under the index lock.
// Git removes staged children of any path it resets. Restoring a tracked
// file also removes a staged file in place of its parent directory, which
// a diff limited to the restored paths would miss.
func resetFilesToHead(
	ctx context.Context, wc WorkingCopy, head string, files []string, inHead map[string]bool,
) error {
	return reserveIndex(wc, func() error {
		changed, err := indexChanges(ctx, wc, head)
		if err != nil {
			return err
		}
		var conflicts []string
		for _, name := range changed {
			for _, file := range files {
				if strings.HasPrefix(name, file+"/") || inHead[file] && strings.HasPrefix(file, name+"/") {
					conflicts = append(conflicts, name)
					break
				}
			}
		}
		if len(conflicts) > 0 {
			return &stagedOnlyError{paths: slices.Compact(conflicts)}
		}
		args := append([]string{"--literal-pathspecs", "reset", "--quiet", head, "--"}, files...)
		return publishIndex(ctx, wc, true, args, func() error {
			return checkIndexHead(ctx, wc, head)
		})
	})
}

// stagedOnlyPaths lists, in Git's order, each path whose entry in the copy's
// own index matches neither HEAD nor treeish, the tree about to replace the
// index; an unmerged path matches neither. Replacing the index would drop those
// entries, so the caller, holding the index lock, refuses instead. Rename
// detection is off, so a staged rename keeps both of its paths. Working files
// are not consulted: they can change at any time. For a pinned copy, a
// folder put at the registration's path and still there after the last
// listing fails the pin's Check, so no path read from it is returned.
func stagedOnlyPaths(ctx context.Context, wc WorkingCopy, head, treeish string, objectEnv ...string) ([]string, error) {
	fromHead, err := indexChanges(ctx, wc, head)
	if err != nil || len(fromHead) == 0 {
		return nil, err
	}
	fromTree, err := indexChanges(ctx, wc, treeish, objectEnv...)
	if err != nil {
		return nil, err
	}
	// The pin was confirmed before each listing; confirm it after the last
	// one, whose paths the caller's finding names.
	if err := wc.checkPin(wc.dir); err != nil {
		return nil, err
	}
	return inBoth(fromHead, fromTree), nil
}

// heldIndexChanges lists, in Git's order, each path whose entry the copy's
// index changes from treeish: its content, its mode, its addition or its
// deletion. It reads the index as heldStagedPaths does, and its caller holds
// the index lock.
func heldIndexChanges(ctx context.Context, wc WorkingCopy, treeish string) (_ []string, err error) {
	held, err := openHeldIndex(wc)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, held.close()) }()
	return held.changes(ctx, wc, treeish)
}

// heldStagedPaths lists, for Record's check, whose caller holds the index
// lock, the paths whose entries the copy's index stages against head, and
// among them those staged in a version that matches neither head nor
// treeish (stagedOnlyPaths). It opens the copy's index once, without
// following a link, through the registration folder that registrationFolder
// gives, the one a pinned copy holds, and both listings read that open file
// as their index: the entries judged are the held registration's, whatever
// is put at its path meanwhile. A split index's shared part is read by its
// name, which holds its hash, from the registration folder's path: Git
// refuses a file there whose recorded hash is not the one the open index
// names, though it does not hash the file's bytes again. A copy with no index
// file lists as an empty index, as Git reads a missing one, so every
// committed path counts as staged-only. An index that is not a regular file
// is an error.
func heldStagedPaths(
	ctx context.Context, wc WorkingCopy, head, treeish string,
) (staged, stagedOnly []string, err error) {
	held, err := openHeldIndex(wc)
	if err != nil {
		return nil, nil, err
	}
	defer func() { err = errors.Join(err, held.close()) }()
	staged, err = held.changes(ctx, wc, head)
	if err != nil || len(staged) == 0 {
		return staged, nil, err
	}
	fromTree, err := held.changes(ctx, wc, treeish)
	if err != nil {
		return nil, nil, err
	}
	return staged, inBoth(staged, fromTree), nil
}

// openHeldIndex opens the copy's index for heldStagedPaths: the file, as
// descriptor 3, or, when there is no index file, the path of a missing file
// in a new private folder, which Git reads as an empty index. The caller
// closes the result.
func openHeldIndex(wc WorkingCopy) (_ heldIndex, err error) {
	admin, _, done, err := wc.registrationFolder()
	if err != nil {
		return heldIndex{}, err
	}
	defer func() { err = errors.Join(err, done()) }()
	indexPath := filepath.Join(wc.gitDir, "index")
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	fd, err := unix.Openat(int(admin.Fd()), "index", flags, 0)
	if errors.Is(err, unix.ENOENT) {
		empty, err := os.MkdirTemp("", "highbay-no-index-")
		if err != nil {
			return heldIndex{}, err
		}
		return heldIndex{env: []string{"GIT_INDEX_FILE=" + filepath.Join(empty, "index")}, empty: empty}, nil
	}
	if err != nil {
		return heldIndex{}, fmt.Errorf("open the working copy's index: %w", &os.PathError{Op: "open", Path: indexPath, Err: err})
	}
	index := os.NewFile(uintptr(fd), indexPath)
	info, err := index.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("the working copy's index %s is not a regular file", indexPath)
	}
	if err != nil {
		return heldIndex{}, errors.Join(err, index.Close())
	}
	return heldIndex{env: []string{"GIT_INDEX_FILE=/dev/fd/3"}, files: []*os.File{index}}, nil
}

// inBoth lists, in fromHead's order and once each, the paths fromHead and
// fromTree both hold: the index's entries that match neither end.
func inBoth(fromHead, fromTree []string) []string {
	differs := make(map[string]bool, len(fromTree))
	for _, name := range fromTree {
		differs[name] = true
	}
	var paths []string
	for _, name := range fromHead {
		if differs[name] && (len(paths) == 0 || paths[len(paths)-1] != name) {
			paths = append(paths, name)
		}
	}
	return paths
}

// notIn lists, in want's order and once each, the paths of want that have
// does not hold: the paths the index staged when the check read the copy's
// files and no longer stages.
func notIn(want, have []string) []string {
	held := make(map[string]bool, len(have))
	for _, name := range have {
		held[name] = true
	}
	var paths []string
	for _, name := range want {
		if !held[name] && (len(paths) == 0 || paths[len(paths)-1] != name) {
			paths = append(paths, name)
		}
	}
	return paths
}

// indexChanges lists, in Git's path order, the paths the index changes from
// treeish. Both ends of a rename and submodule revisions hidden by
// .gitmodules must count before replacing the index or resetting any of its
// entries. The list grows with the staged changes, so it is read as git
// prints it.
func indexChanges(ctx context.Context, wc WorkingCopy, treeish string, objectEnv ...string) ([]string, error) {
	var paths []string
	err := wc.gitEntries(ctx, wc.dir, objectEnv, func(name string) error {
		paths = append(paths, name)
		return nil
	}, indexChangesArgs(treeish)...)
	return paths, err
}

// indexChangesArgs is the listing indexChanges and heldIndex.changes run:
// the paths the index changes from treeish, renames as both their paths and
// submodule revisions whatever .gitmodules says.
func indexChangesArgs(treeish string) []string {
	return []string{"diff-index", "--cached", "--no-renames", "--ignore-submodules=none", "--name-only", "-z", treeish, "--"}
}

// commitTreeWithHook commits tree onto ref (a full refs/heads/<branch> name)
// in wc, updating wc's index first when wc has ref checked out, calling
// afterCopyIndex if non-nil, and then updating ref with compare-and-swap on
// its previous head commit. The index update runs under the index lock and
// refuses with a *stagedOnlyError, before ref moves, when the index stages an
// entry that matches neither HEAD nor the new commit.
func commitTreeWithHook(
	ctx context.Context, wc WorkingCopy, ref, head, tree, message string, afterCopyIndex func() error,
) (string, error) {
	branch := strings.TrimPrefix(ref, "refs/heads/")
	commit, err := wc.git(ctx, wc.dir, nil, "commit-tree", "--no-gpg-sign", tree, "-p", head, "-m", message)
	if err != nil {
		return "", fmt.Errorf("commit the working copy's changes: %w", err)
	}
	checkedOut, err := wc.git(ctx, wc.dir, nil, "symbolic-ref", "--quiet", "HEAD")
	if err != nil && exitCode(err) != 1 {
		return "", err
	}
	if checkedOut == ref {
		if err := replaceIndex(ctx, wc, head, commit); err != nil {
			return "", err
		}
	}
	if afterCopyIndex != nil {
		if err := afterCopyIndex(); err != nil {
			return "", err
		}
	}
	if _, err := wc.git(ctx, wc.dir, nil, "update-ref", ref, commit, head); err != nil {
		return "", fmt.Errorf("move %s to the new commit: %w", branch, err)
	}
	return commit, nil
}

// gitEnv is the server's environment without the variables that would make
// git act on another repository, work tree, index or object store than the
// one named on its command line (gitenv.WithoutRedirects), with terminal
// prompts off, with grafts off (GIT_GRAFT_FILE=/dev/null) so an info/grafts
// file in the repository cannot rewrite commit parents, and with LC_ALL=C so
// Git's diagnostic messages are in English: the inherited GIT_TERMINAL_PROMPT,
// GIT_GRAFT_FILE, LC_ALL and LANGUAGE are dropped and replaced. The user's
// identity and configuration-file settings stay, though commitTree never signs.
func gitEnv() []string {
	return gitEnvFrom(os.Environ())
}

// gitEnvFrom builds gitEnv from environ.
func gitEnvFrom(environ []string) []string {
	return append(
		gitenv.WithoutRedirects(environ, "GIT_TERMINAL_PROMPT", "GIT_GRAFT_FILE", "LC_ALL", "LANGUAGE"),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_GRAFT_FILE=/dev/null",
		"LC_ALL=C",
	)
}

// git runs one git command on the working copy's repository, with worktree
// (the copy, or a snapshot of it) as the work tree: --git-dir names the
// administrative folder found from the project's side, so git never reads the
// copy's own .git, whose configuration the copy's author could write. A
// pinned copy's own folder first passes the pin's Check.
func (w WorkingCopy) git(ctx context.Context, worktree string, env []string, args ...string) (string, error) {
	if err := w.checkPin(worktree); err != nil {
		return "", err
	}
	return git(ctx, worktree, env, append(w.repo(worktree), args...)...)
}

// gitEntries streams one -z listing of the working copy through gitEntries,
// naming the copy's repository and worktree as w.git does, with the same pin
// check.
func (w WorkingCopy) gitEntries(
	ctx context.Context, worktree string, env []string, visit func(string) error, args ...string,
) error {
	if err := w.checkPin(worktree); err != nil {
		return err
	}
	return gitEntries(ctx, worktree, env, visit, append(w.repo(worktree), args...)...)
}

// repo returns the arguments that make git run on the working copy's
// repository with worktree as the work tree, as w.git does; a reader that
// streams its listing through gitEntries without a WorkingCopy passes them
// first.
func (w WorkingCopy) repo(worktree string) []string {
	return []string{"--git-dir=" + w.gitDir, "--work-tree=" + worktree}
}

// changes lists, in Git's order, the paths whose entries the held index
// changes from treeish, after confirming the copy's pin.
func (h heldIndex) changes(ctx context.Context, wc WorkingCopy, treeish string) ([]string, error) {
	if err := wc.checkPin(wc.dir); err != nil {
		return nil, err
	}
	var paths []string
	err := gitEntriesWithFiles(ctx, wc.dir, h.env, h.files, func(name string) error {
		paths = append(paths, name)
		return nil
	}, append(wc.repo(wc.dir), indexChangesArgs(treeish)...)...)
	return paths, err
}

// close closes the held index file, or removes the private folder that
// stood for a missing one.
func (h heldIndex) close() error {
	var err error
	for _, file := range h.files {
		err = errors.Join(err, file.Close())
	}
	if h.empty != "" {
		err = errors.Join(err, os.Remove(h.empty))
	}
	return err
}
