// This file reads a deleted working copy's registration and writes Highbay's
// private folder from it, for the restoration in copy_restoration.go. It
// finds the copy's path and registration, checks the registration's locks,
// HEAD and index, and keeps the index's verified entries. It then writes the
// staged files into the private folder without replacing anything there and
// compares every entry of the folder with the index. The registration's
// index and the repository's objects are only read. The same reads of a
// registration's locks, HEAD, index and staged changes serve the review of
// a present copy's staged changes in copy_current_staged.go.
package testwriter

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/abspath"
)

type (
	// copyRegistration is what Highbay read about one copy's registration:
	// the deleted copy a restoration copies, or the present copy whose staged
	// changes the owner reviews.
	copyRegistration struct {
		// dir is the copy's path, <project>/<role.Folder>, and folder is its
		// name, role.Folder.
		dir, folder string
		// role is the copy's role, named in refusals.
		role Role
		// project is the project folder holding dir.
		project string
		// common is the repository's common Git folder, links resolved,
		// where private folders are made.
		common string
		// registration is the registration folder that names dir, once found.
		registration string
		// format is the repository's object format, sha1 or sha256.
		format string
		// index is the checksum that ends the registration's index, staged
		// lists the index's entries, and source is the state a restoration
		// copies, all set once the index is verified.
		index  []byte
		staged []stagedEntry
		source CopySource
	}

	// stagedEntry is one entry of a verified index.
	stagedEntry struct {
		// path is relative to the copy's root, slash-separated.
		path string
		// mode is Git's octal mode, such as 100644 or 160000.
		mode string
	}

	// absentPaths reads as the staged paths that a private folder lacks,
	// each ending in a NUL, as git checkout-index --stdin -z reads them. It
	// checks each path only when Git asks for more, so no second list of
	// the index's paths is kept.
	absentPaths struct {
		// stage is the private folder.
		stage string
		// staged holds the verified index's entries not yet checked.
		staged []stagedEntry
		// pending holds the rest of the last absent path read.
		pending []byte
	}
)

var (
	// errUnknownEntry stops a walk of a private folder at an entry that is
	// not a staged path, a folder holding one, or .git.
	errUnknownEntry = errors.New("the private copy holds an entry that is not staged")
	// errUncomparedEntry stops the index listing at an entry Git's file
	// comparison would not check: conflicted, assume-unchanged or
	// skip-worktree.
	errUncomparedEntry = errors.New("the working copy's index holds an entry Git does not compare with its file")
)

// Read copies into p what fits of the next absent path. A path the folder
// holds, as a file, a link or a folder, is skipped; one that cannot be
// checked stops the listing with that error.
func (a *absentPaths) Read(p []byte) (int, error) {
	for len(a.pending) == 0 {
		if len(a.staged) == 0 {
			return 0, io.EOF
		}
		entry := a.staged[0]
		a.staged = a.staged[1:]
		_, err := os.Lstat(filepath.Join(a.stage, filepath.FromSlash(entry.path)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			a.pending = append(append(a.pending, entry.path...), 0)
		case err != nil:
			return 0, err
		}
	}
	n := copy(p, a.pending)
	a.pending = a.pending[n:]
	return n, nil
}

// inspectMissingCopy reads what InspectMissingCopy reports and, when the copy
// can be restored, the registration and its verified index.
func inspectMissingCopy(ctx context.Context, projectDir string,
	role Role) (MissingCopyObservation, copyRegistration, error) {
	c, err := locateMissingCopy(ctx, projectDir, role)
	if err != nil {
		return MissingCopyObservation{}, c, err
	}
	if _, err := os.Lstat(c.dir); err == nil {
		return MissingCopyObservation{State: MissingCopyPresent}, c, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return MissingCopyObservation{}, c, fmt.Errorf("inspect %s: %w", c.dir, err)
	}
	registration, err := registeredCopy(ctx, c.project, c.dir, role)
	switch {
	case errors.Is(err, ErrFolderInUse):
		return MissingCopyObservation{State: MissingCopyRegistrationGone}, c, nil
	case err != nil:
		return MissingCopyObservation{}, c, err
	}
	folder, id, err := currentRegistration(registration)
	if err != nil {
		return MissingCopyObservation{}, c, fmt.Errorf("identify the working copy's registration: %w", err)
	}
	c.registration = registration
	observed := MissingCopyObservation{Registration: folder, RegistrationID: id}
	if observed.State, err = c.inspectRegistration(ctx); err != nil {
		return MissingCopyObservation{}, c, err
	}
	if observed.State == MissingCopyRecreatable {
		observed.Source = c.source
	}
	return observed, c, nil
}

// locateMissingCopy resolves the project folder, the role's copy path in it,
// <project>/<role.Folder>, as OpenCopy does, and the repository's common Git
// folder with its links resolved.
func locateMissingCopy(ctx context.Context, projectDir string, role Role) (copyRegistration, error) {
	project, _, err := resolveProject(ctx, projectDir)
	if err != nil {
		return copyRegistration{}, err
	}
	common, err := git(ctx, project, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return copyRegistration{}, err
	}
	if common, err = abspath.Eval(common); err != nil {
		return copyRegistration{}, fmt.Errorf("resolve the repository's Git folder: %w", err)
	}
	return copyRegistration{
		dir: filepath.Join(project, role.Folder), folder: role.Folder, role: role, project: project, common: common,
	}, nil
}

// parseStagedChange reads one change git diff-index --raw -z prints: meta,
// ":<before mode> <after mode> <before ID> <after ID> <status>", then its
// path. A side whose mode is all zeros does not have the path.
func parseStagedChange(meta, path string) (StagedCopyChange, error) {
	fields := strings.Split(strings.TrimPrefix(meta, ":"), " ")
	if !strings.HasPrefix(meta, ":") || len(fields) != 5 || path == "" {
		return StagedCopyChange{}, errors.New("git diff-index listed a staged change without its documented fields")
	}
	change := StagedCopyChange{Path: path}
	if strings.Trim(fields[0], "0") != "" {
		change.BeforeMode, change.BeforeOID = fields[0], fields[2]
	}
	if strings.Trim(fields[1], "0") != "" {
		change.AfterMode, change.AfterOID = fields[1], fields[3]
	}
	return change, nil
}

// privateFolderError describes a failed action on the private folder without
// its path, which only CopyRecreationObservation.PrivateFolder carries. It
// keeps a file operation's error number and a git command's exit status or
// cancellation; a git command's arguments and output would name the folder.
func privateFolderError(action string, err error) error {
	if err == nil {
		return nil
	}
	var pathErr *fs.PathError
	var exit *exec.ExitError
	switch {
	case errors.As(err, &pathErr):
		err = fmt.Errorf("%s: %w", pathErr.Op, pathErr.Err)
	case errors.Is(err, context.Canceled):
		err = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		err = context.DeadlineExceeded
	case errors.As(err, &exit):
		err = exit
	default:
		var errno unix.Errno
		switch {
		case errors.As(err, &errno):
			err = errno
		case errors.Is(err, ErrFolderInUse):
			err = ErrFolderInUse
		default:
			return fmt.Errorf("%s Highbay's private copy of the deleted working copy: git failed", action)
		}
	}
	return fmt.Errorf("%s Highbay's private copy of the deleted working copy: %w", action, err)
}

// indexChecksum returns the checksum that ends a Git index file when the
// file starts with Git's index signature and the checksum, computed with
// the repository's object format, matches the rest. A zero checksum, which
// index.skipHash writes, cannot be verified.
func indexChecksum(raw []byte, format string) ([]byte, bool) {
	var sum hash.Hash
	switch format {
	case "sha1":
		sum = sha1.New()
	case "sha256":
		sum = sha256.New()
	default:
		return nil, false
	}
	size := sum.Size()
	if len(raw) < 12+size || string(raw[:4]) != "DIRC" {
		return nil, false
	}
	body, trailer := raw[:len(raw)-size], raw[len(raw)-size:]
	if !slices.ContainsFunc(trailer, func(b byte) bool { return b != 0 }) {
		return nil, false
	}
	sum.Write(body)
	return trailer, bytes.Equal(sum.Sum(nil), trailer)
}

// inspectRegistration checks the found registration's location and locks,
// then its HEAD and index, reading only those and the repository's objects,
// and sets c.source when the copy can be restored.
func (c *copyRegistration) inspectRegistration(ctx context.Context) (MissingCopyState, error) {
	// The private folder is made in the common Git folder and renamed to the
	// copy's path, so both must be on the project folder's file system.
	project, err := folderIdentity(c.project)
	if err != nil {
		return 0, fmt.Errorf("identify the project folder: %w", err)
	}
	common, err := folderIdentity(c.common)
	if err != nil {
		return 0, fmt.Errorf("identify the repository's Git folder: %w", err)
	}
	if common.Device != project.Device {
		return MissingCopyUnsupportedLocation, nil
	}
	locked, indexLocked, err := c.locks()
	switch {
	case err != nil:
		return 0, err
	case locked:
		return MissingCopyRegistrationLocked, nil
	case indexLocked:
		return MissingCopyIndexLocked, nil
	}
	readable, err := c.readSource(ctx)
	switch {
	case err != nil:
		return 0, err
	case !readable:
		return MissingCopyStagedStateUnavailable, nil
	}
	return MissingCopyRecreatable, nil
}

// locks reports the registration's locks: locked when git worktree lock
// holds it, and indexLocked while Git writes its index (index.lock).
func (c *copyRegistration) locks() (locked, indexLocked bool, err error) {
	present := func(name string) (bool, error) {
		_, err := os.Lstat(filepath.Join(c.registration, name))
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, fs.ErrNotExist):
			return false, nil
		}
		return false, fmt.Errorf("inspect %s in the working copy's registration: %w", name, err)
	}
	if locked, err = present("locked"); err != nil {
		return false, false, err
	}
	indexLocked, err = present("index.lock")
	return locked, indexLocked, err
}

// readSource reads the registration's HEAD and index, and sets c.source when
// HEAD names a commit and inspectIndex can check every entry of the index;
// otherwise it reports false. It reads only those and the repository's
// objects.
func (c *copyRegistration) readSource(ctx context.Context) (bool, error) {
	branch, head, found, err := c.readHead(ctx)
	if err != nil || !found {
		return false, err
	}
	if verified, err := c.inspectIndex(ctx); err != nil || !verified {
		return false, err
	}
	_, err = c.query(ctx, "diff-index", "--cached", "--quiet", head, "--")
	edits := exitCode(err) == 1
	if err != nil && !edits {
		return false, err
	}
	c.source = CopySource{Branch: branch, Head: head, Index: hex.EncodeToString(c.index), StagedEdits: edits}
	return true, nil
}

// listStagedChanges passes visit each change git diff-index --cached lists
// between head and the registration's index, in Git's path order, until
// visit returns false. It writes nothing; the caller checks that the index
// is the one it means before and after.
func (c copyRegistration) listStagedChanges(ctx context.Context, head string,
	visit func(StagedCopyChange) bool) error {
	// With -z, each change prints its modes, IDs and status, then its path.
	var meta string
	err := gitEntries(ctx, c.registration, nil, func(entry string) error {
		if meta == "" {
			meta = entry
			return nil
		}
		change, err := parseStagedChange(meta, entry)
		meta = ""
		switch {
		case err != nil:
			return err
		case !visit(change):
			return errStopVisit
		}
		return nil
	}, append(c.repo(), "diff-index", "--cached", "--raw", "-z", "--no-renames", head, "--")...)
	switch {
	case errors.Is(err, errStopVisit):
	case err != nil:
		return err
	case meta != "":
		return errors.New("git diff-index ended its listing inside a change")
	}
	return nil
}

// readHead returns the local branch the registration's HEAD names, "" when
// it names none, and the commit it names; found is false when HEAD names no
// commit.
func (c *copyRegistration) readHead(ctx context.Context) (string, string, bool, error) {
	var branch string
	ref, err := c.query(ctx, "symbolic-ref", "--quiet", "HEAD")
	switch {
	case exitCode(err) == 1:
	case err != nil:
		return "", "", false, err
	default:
		branch, _ = strings.CutPrefix(ref, "refs/heads/")
		if branch == ref {
			branch = ""
		}
	}
	head, err := c.query(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", "HEAD^{commit}")
	switch {
	case exitCode(err) == 1:
		return branch, "", false, nil
	case err != nil:
		return "", "", false, err
	}
	return branch, head, true, nil
}

// sameSource reports whether the registration's HEAD and index are still
// c.source's, reading them again by path.
func (c *copyRegistration) sameSource(ctx context.Context) (bool, error) {
	branch, head, found, err := c.readHead(ctx)
	if err != nil || !found || branch != c.source.Branch || head != c.source.Head {
		return false, err
	}
	raw, err := os.ReadFile(filepath.Join(c.registration, "index"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the working copy's index: %w", err)
	}
	checksum, verified := indexChecksum(raw, c.format)
	return verified && hex.EncodeToString(checksum) == c.source.Index, nil
}

// inspectIndex verifies the registration's index and reads its entries. It
// reports false for an index Git's file comparison cannot fully check: a
// missing one, one without a matching checksum, or one with an entry that
// is conflicted, marked assume-unchanged or skip-worktree, or only marked to
// be added.
func (c *copyRegistration) inspectIndex(ctx context.Context) (bool, error) {
	raw, err := os.ReadFile(filepath.Join(c.registration, "index"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the working copy's index: %w", err)
	}
	format, err := c.query(ctx, "rev-parse", "--show-object-format")
	if err != nil {
		return false, err
	}
	checksum, verified := indexChecksum(raw, format)
	if !verified {
		return false, nil
	}
	// Every entry is kept for the folder's comparison. H marks an entry Git
	// compares with its file, at stage 0 when not conflicted.
	var staged []stagedEntry
	err = listIndex(ctx, c.registration, c.repo(), func(entry indexEntry) error {
		if entry.tag != 'H' || entry.stage != "0" {
			return errUncomparedEntry
		}
		staged = append(staged, stagedEntry{path: entry.path, mode: entry.mode})
		return nil
	})
	if errors.Is(err, errUncomparedEntry) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A path only marked to be added (git add -N) has no staged content, yet
	// it is listed as an ordinary entry of an empty file. Diffed against
	// HEAD, it shows only when such paths count as in the index: as added,
	// or as modified instead of deleted for a committed path. Both listings
	// grow with the staged changes, so only their digests are compared.
	added := func(ita string) ([]byte, error) {
		digest := sha256.New()
		err := gitEntries(ctx, c.registration, nil, func(entry string) error {
			_, err := digest.Write([]byte(entry + "\x00"))
			return err
		}, append(c.repo(), "diff-index", "--cached", "--name-status", "-z", "--no-renames",
			"--diff-filter=AD", ita, "HEAD", "--")...)
		return digest.Sum(nil), err
	}
	withMarked, err := added("--ita-visible-in-index")
	if err != nil {
		return false, err
	}
	withoutMarked, err := added("--ita-invisible-in-index")
	if err != nil {
		return false, err
	}
	if !bytes.Equal(withMarked, withoutMarked) {
		return false, nil
	}
	c.format, c.index, c.staged = format, checksum, staged
	return true, nil
}

// writeMissing writes the .git file and each staged file that the private
// folder stage lacks. It replaces nothing: the .git file is only created,
// and Git writes only the staged paths absent from the folder, so anything
// that appears meanwhile stays as it is and the comparison refuses it.
func (c copyRegistration) writeMissing(ctx context.Context, stage string) error {
	pointer, err := c.pointer()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(stage, ".git"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	switch {
	case errors.Is(err, fs.ErrExist):
		// Something put a .git file there; the comparison checks it.
	case err != nil:
		return privateFolderError("create the .git file of", err)
	default:
		_, err = f.WriteString(pointer)
		if err := errors.Join(err, f.Close()); err != nil {
			return privateFolderError("write the .git file of", err)
		}
	}
	return c.checkout(ctx, stage, &absentPaths{stage: stage, staged: c.staged})
}

// checkout writes the staged files that paths names, each ending in a NUL,
// into the private folder stage. Without --force, git checkout-index writes
// no path where something exists: a path that appeared after the caller
// found it absent fails the call and stays as it is. Without -u, the index
// is only read.
func (c copyRegistration) checkout(ctx context.Context, stage string, paths io.Reader) error {
	wc := WorkingCopy{dir: c.dir, gitDir: c.registration}
	args := append(wc.repo(stage), "checkout-index", "--stdin", "-z")
	cmd, stderr := gitCommand(ctx, stage, nil, args)
	cmd.Stdin = paths
	if err := cmd.Run(); err != nil {
		return privateFolderError("write the staged files into", gitFailed(args, err, stderr))
	}
	return nil
}

// verifyStage compares every entry of the private folder stage with the
// verified index. The folder matches when .git names the registration, every
// other entry is a staged path or a folder holding staged paths, and Git
// finds each staged file there with its staged content, mode and type. Any
// difference is ErrCopyRecreationChanged. It writes nothing: git status
// reads the registration's index without refreshing it.
func (c copyRegistration) verifyStage(ctx context.Context, stage string) error {
	pointer, err := c.pointer()
	if err != nil {
		return err
	}
	gitFile := filepath.Join(stage, ".git")
	info, err := os.Lstat(gitFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ErrCopyRecreationChanged
	case err != nil:
		return privateFolderError("inspect the .git file of", err)
	case !info.Mode().IsRegular() || info.Size() != int64(len(pointer)):
		return ErrCopyRecreationChanged
	}
	raw, err := os.ReadFile(gitFile)
	if err != nil {
		return privateFolderError("read the .git file of", err)
	}
	if string(raw) != pointer {
		return ErrCopyRecreationChanged
	}

	// Walk every entry: git status reports neither empty folders nor
	// entries that are not files, folders or links.
	modes := make(map[string]string, len(c.staged))
	folders := map[string]bool{}
	for _, entry := range c.staged {
		modes[entry.path] = entry.mode
		for dir := path.Dir(entry.path); dir != "."; dir = path.Dir(dir) {
			folders[dir] = true
		}
	}
	err = filepath.WalkDir(stage, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(stage, name)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		mode, staged := modes[rel]
		switch {
		case rel == ".":
		case rel == ".git" && d.Type().IsRegular():
		case d.IsDir() && (folders[rel] || mode == "160000"):
		case (d.Type().IsRegular() || d.Type() == fs.ModeSymlink) && staged && mode != "160000":
		default:
			return errUnknownEntry
		}
		return nil
	})
	if errors.Is(err, errUnknownEntry) {
		return ErrCopyRecreationChanged
	}
	if err != nil {
		return privateFolderError("read", err)
	}

	// Compare each staged file's content, mode and type. These settings apply
	// to this read only: modes count, and a file is reread unless all of its
	// metadata matches the index, which recorded the deleted copy's files.
	// Status lists staged changes too, so it grows with them and is read as
	// git prints it.
	wc := WorkingCopy{dir: c.dir, gitDir: c.registration}
	err = gitEntries(ctx, stage, nil, func(entry string) error {
		// Only the files' status compares the folder with the index.
		change, err := parseStatusEntry(entry)
		if err == nil && change.Worktree != ' ' {
			err = ErrCopyRecreationChanged
		}
		return err
	}, append(wc.repo(stage),
		"-c", "core.fileMode=true", "-c", "core.checkStat=default", "-c", "core.trustctime=true",
		"status", "--porcelain", "-z", "--no-renames", "--untracked-files=no", "--ignore-submodules=none")...)
	if errors.Is(err, ErrCopyRecreationChanged) {
		return err
	}
	if err != nil {
		return privateFolderError("compare the staged files with", err)
	}
	return nil
}

// pointer returns the .git file text Git writes for the copy at c.dir: the
// registration's path, relative to the copy when the registration records
// the copy by a relative path.
func (c copyRegistration) pointer() (string, error) {
	recorded, err := os.ReadFile(filepath.Join(c.registration, "gitdir"))
	if err != nil {
		return "", fmt.Errorf("read the working copy's registration: %w", err)
	}
	registration, err := abspath.Eval(c.registration)
	if err != nil {
		return "", fmt.Errorf("resolve the working copy's registration: %w", err)
	}
	if !filepath.IsAbs(strings.TrimSpace(string(recorded))) {
		if registration, err = filepath.Rel(c.dir, registration); err != nil {
			return "", fmt.Errorf("relate the working copy to its registration: %w", err)
		}
	}
	return "gitdir: " + registration + "\n", nil
}

// query runs a git command that reads only the registration's HEAD, index
// and objects, never a working copy's files: the copy is gone.
func (c copyRegistration) query(ctx context.Context, args ...string) (string, error) {
	return git(ctx, c.registration, nil, append(c.repo(), args...)...)
}

// repo returns the arguments that make git run on the registration alone,
// as query does, for a listing read through gitEntries.
func (c copyRegistration) repo() []string {
	return []string{"--git-dir=" + c.registration}
}
