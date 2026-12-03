// This file retires private state for workspaces confirmed missing for seven days.
package project

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/renameat"
	"github.com/goadesign/highbay/internal/verifyrun"
)

const (
	// MissingProjectTTL is the time an absent workspace's private state is kept
	// after a sweep first confirms it is missing.
	MissingProjectTTL = 7 * 24 * time.Hour

	// missingSinceFile records the first observed absence without changing
	// project.json, which older binaries continue to read and write.
	missingSinceFile = "missing_since"
	// retiredProjectPrefix names state moved out of project discovery after its
	// expiration checks. A later sweep can finish a removal interrupted there.
	retiredProjectPrefix = ".removed-project-"
)

// SweepRemovedProjects observes workspace absence and removes expired private
// state under root. It keeps running projects and state whose availability
// cannot be established. liveProjects identifies active local Herdr projects.
// It reports paths retired in this sweep and any
// inspection or removal failures, and continues across healthy siblings.
func SweepRemovedProjects(
	ctx context.Context, root string, now time.Time, liveProjects map[string]bool,
) (removed []string, err error) {
	if err := privateDirectory(root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, stateFolderError(root, err)
	}
	opened, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open project state root: %w", err)
	}
	defer func() { err = errors.Join(err, opened.Close()) }()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	states, errs := InspectProjects(root)
	if err := finishRetiredRemovals(ctx, opened); err != nil {
		errs = append(errs, err)
	}
	for _, state := range states {
		if liveProjects[state.Record.ID] {
			continue
		}
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		removedState, err := sweepRemovedProject(ctx, opened, state, now)
		if removedState {
			removed = append(removed, state.Record.Directory)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("clean up state for %s: %w", state.Record.Directory, err))
		}
	}
	return removed, errors.Join(errs...)
}

// RetireIfReplacedEmpty atomically retires s's private project state when the
// workspace folder was deleted and recreated as an empty directory, allowing a
// fresh project to start cleanly at the same path. The caller must hold lock
// (acquired via StartLock). It leaves state untouched and returns false whenever
// project.json is absent or damaged, the workspace has any entry, a server or
// detached verification/check/live operation is active, an init_project WAL is
// pending, or the saved state is not stale for the current directory inode.
// When it returns true, s.Dir has been retired and s.Record is reset to only
// Directory, so the caller must close lock and re-acquire StartLock before
// calling Initialize.
func (s *State) RetireIfReplacedEmpty(ctx context.Context, lock *Lock) (retired bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var current Record
	if err := readJSON(filepath.Join(s.Dir, "project.json"), &current); err != nil {
		// Absent or damaged project.json is left for Initialize to create or report.
		return false, nil
	}
	if err := validateRecord(current, s.Record.Directory); err != nil {
		return false, nil
	}
	liveIno, empty, err := emptyWorkspaceIno(current.Directory)
	if err != nil || !empty {
		return false, nil
	}
	runsDir := filepath.Join(s.Dir, "runs")
	stale, err := controlplane.WorkspaceStateStaleForEmptyDir(s.CardsDir(), runsDir, liveIno)
	if err != nil || !stale {
		return false, err
	}
	rootDir := filepath.Dir(s.Dir)
	if err := privateDirectory(rootDir); err != nil {
		return false, stateFolderError(rootDir, err)
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return false, fmt.Errorf("open project state root: %w", err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()

	idle, err := controlplane.WithIdleCardStore(s.CardsDir(), func() error {
		inUse, err := verifyrun.RunsInUse(runsDir)
		if err != nil || inUse {
			return err
		}
		inUse, err = controlplane.CheckOperationsInUse(s.CardsDir())
		if err != nil || inUse {
			return err
		}
		leftovers, err := verifyrun.LeftoverLiveDirs(controlplane.LiveRoot(s.CardsDir()))
		if err != nil || len(leftovers) > 0 {
			return err
		}
		// Recheck emptiness and staleness under both locks before moving state.
		recheckedIno, stillEmpty, err := emptyWorkspaceIno(current.Directory)
		if err != nil || !stillEmpty {
			return nil
		}
		stillStale, err := controlplane.WorkspaceStateStaleForEmptyDir(s.CardsDir(), runsDir, recheckedIno)
		if err != nil || !stillStale {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		moved, err := retireReplacedProjectState(root, &State{Dir: s.Dir, Record: current}, lock)
		retired = moved
		return err
	})
	if err != nil || !idle || !retired {
		return false, err
	}
	s.mu.Lock()
	s.Record = Record{Directory: current.Directory}
	s.mu.Unlock()
	return true, nil
}

// sweepRemovedProject reloads the record under the start lock and excludes the
// project server while checking and retiring its state.
func sweepRemovedProject(
	ctx context.Context, root *os.Root, state *State, now time.Time,
) (removed bool, err error) {
	lock, err := state.tryStartLock()
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || lock == nil {
		return false, err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()

	var current Record
	if err := readJSON(filepath.Join(state.Dir, "project.json"), &current); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := validateRecord(current, state.Record.Directory); err != nil {
		return false, err
	}
	if current.ID != state.Record.ID {
		// Another operation replaced the record discovered by this sweep.
		return false, nil
	}

	present, missing, err := observeWorkspace(current.Directory)
	if err != nil || (!present && !missing) {
		return false, err
	}
	if present {
		_, err := os.Lstat(filepath.Join(state.Dir, missingSinceFile))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}

	_, err = controlplane.WithIdleCardStore(state.CardsDir(), func() error {
		removed, err = checkProjectAbsence(ctx, root, state, now, lock)
		return err
	})
	return removed, err
}

// checkProjectAbsence records a verified absence or removes an expired
// project after checking for detached verification and leftover live targets.
func checkProjectAbsence(
	ctx context.Context, root *os.Root, state *State, now time.Time, lock *Lock,
) (bool, error) {
	marker := filepath.Join(state.Dir, missingSinceFile)
	present, missing, err := observeWorkspace(state.Record.Directory)
	if err != nil {
		return false, err
	}
	if present {
		return false, clearProjectAbsence(marker)
	}
	if !missing {
		return false, nil
	}

	raw, err := readPrivate(marker)
	if errors.Is(err, os.ErrNotExist) {
		return false, writePrivate(marker, []byte(now.UTC().Format(time.RFC3339Nano)))
	}
	if err != nil {
		return false, err
	}
	since, err := time.Parse(time.RFC3339Nano, string(raw))
	if err != nil {
		return false, fmt.Errorf("invalid project absence time in %s", marker)
	}
	if now.Sub(since) < MissingProjectTTL {
		return false, nil
	}

	inUse, err := verifyrun.RunsInUse(filepath.Join(state.Dir, "runs"))
	if err != nil || inUse {
		return false, err
	}
	inUse, err = controlplane.CheckOperationsInUse(state.CardsDir())
	if err != nil || inUse {
		return false, err
	}
	leftovers, err := verifyrun.LeftoverLiveDirs(controlplane.LiveRoot(state.CardsDir()))
	if err != nil || len(leftovers) > 0 {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	// Recheck the target after the operation checks and immediately before
	// moving private state out of the path future launches will use.
	present, missing, err = observeWorkspace(state.Record.Directory)
	if err != nil {
		return false, err
	}
	if present {
		return false, clearProjectAbsence(marker)
	}
	if !missing {
		return false, nil
	}
	return retireProjectState(root, state, lock)
}

// clearProjectAbsence resets the waiting period when the workspace reappears.
func clearProjectAbsence(marker string) error {
	err := os.Remove(marker)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// observeWorkspace distinguishes a present workspace, a missing workspace,
// and an uncertain result caused by an unavailable or inaccessible volume.
func observeWorkspace(directory string) (present, missing bool, err error) {
	_, err = os.Lstat(directory)
	switch {
	case err == nil:
		return true, false, nil
	case errors.Is(err, os.ErrPermission):
		return false, false, nil
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return false, !workspaceMountUnavailable(directory, mountDevice), nil
	default:
		return false, false, fmt.Errorf("check workspace: %w", err)
	}
}

// workspaceMountUnavailable checks conventional external-volume locations.
// A directory on the root's own device can be the empty local mountpoint.
func workspaceMountUnavailable(directory string, device func(string) (uint64, error)) bool {
	for _, root := range []string{"/Volumes", "/mnt", "/media", "/run/media"} {
		rest, below := strings.CutPrefix(directory, root+"/")
		if !below {
			continue
		}
		rootDevice, err := device(root)
		if err != nil {
			return true
		}

		mounted := false
		prefix := root
		for _, component := range strings.Split(rest, "/") {
			prefix = filepath.Join(prefix, component)
			dev, err := device(prefix)
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				return !mounted
			}
			if err != nil {
				return true
			}
			mounted = mounted || dev != rootDevice
		}
		return !mounted
	}
	return false
}

// mountDevice returns the device of a directory the current account can read and traverse.
func mountDevice(path string) (uint64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		return 0, syscall.ENOTDIR
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("mount device is unavailable")
	}
	if err := unix.Faccessat(unix.AT_FDCWD, path, unix.R_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
		return 0, err
	}
	return uint64(stat.Dev), nil
}

// emptyWorkspaceIno opens directory without following symlinks and returns its
// inode and empty=true only when directory resolves to the exact physical path
// and currently contains zero entries.
func emptyWorkspaceIno(directory string) (ino uint64, empty bool, err error) {
	fd, err := unix.Open(directory, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, false, err
	}
	dir := os.NewFile(uintptr(fd), directory)
	defer func() { err = errors.Join(err, dir.Close()) }()
	if gotPath, pathErr := abspath.FDPath(fd); pathErr != nil || gotPath != directory {
		return 0, false, nil
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, false, err
	}
	if st.Ino == 0 {
		return 0, false, nil
	}
	entries, err := dir.ReadDir(1)
	if errors.Is(err, io.EOF) || (err == nil && len(entries) == 0) {
		return st.Ino, true, nil
	}
	if err != nil {
		return 0, false, err
	}
	return 0, false, nil
}

// retireReplacedProjectState stamps the absence marker required by
// removeRetiredProject and retires state out of discovery. If moving state
// fails before rename, any newly created marker is removed.
func retireReplacedProjectState(root *os.Root, state *State, lock *Lock) (bool, error) {
	marker := filepath.Join(state.Dir, missingSinceFile)
	_, statErr := os.Lstat(marker)
	wroteMarker := errors.Is(statErr, os.ErrNotExist)
	if err := writePrivate(marker, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
		return false, err
	}
	moved, _, err := retireProjectStateUnit(root, state, lock)
	if !moved && wroteMarker {
		err = errors.Join(err, clearProjectAbsence(marker))
	}
	if err != nil {
		return false, err
	}
	return moved, nil
}

// retireProjectState moves the checked state as a unit before removing it.
// The start lock protects the old inode until this operation returns.
func retireProjectState(root *os.Root, state *State, lock *Lock) (bool, error) {
	_, removed, err := retireProjectStateUnit(root, state, lock)
	return removed, err
}

// retireProjectStateUnit atomically renames state.Dir into its retired slot
// under lock and removes its contents, reporting both whether the directory was
// moved out of discovery and whether deletion finished.
func retireProjectStateUnit(root *os.Root, state *State, lock *Lock) (moved, removed bool, err error) {
	name := filepath.Base(state.Dir)
	held, err := lock.file.Stat()
	if err != nil {
		return false, false, err
	}
	current, err := root.Lstat(filepath.Join(name, "start.lock"))
	if err != nil {
		return false, false, err
	}
	if !os.SameFile(held, current) {
		return false, false, fmt.Errorf("project start lock changed before removing state")
	}

	parent, err := root.Open(".")
	if err != nil {
		return false, false, err
	}
	defer func() { err = errors.Join(err, parent.Close()) }()
	retired := retiredProjectPrefix + state.Record.ID
	fd := int(parent.Fd())
	if err := renameat.NoReplace(fd, name, fd, retired); err != nil {
		return false, false, fmt.Errorf("retire project state: %w", err)
	}
	removed, err = removeRetiredProject(root, retired)
	return true, removed, err
}

// finishRetiredRemovals retries deletion only for directories already moved
// out of discovery by a successful retirement.
func finishRetiredRemovals(ctx context.Context, root *os.Root) error {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		id, ok := strings.CutPrefix(entry.Name(), retiredProjectPrefix)
		if !ok || len(id) != 64 {
			continue
		}
		if _, err := hex.DecodeString(id); err != nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		_, err := removeRetiredProject(root, entry.Name())
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// removeRetiredProject serializes removal and keeps the absence marker until
// every other entry is gone, so a later sweep can verify interrupted work.
func removeRetiredProject(root *os.Root, name string) (done bool, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("remove retired project state %s: %w", name, err)
		}
	}()
	published, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !ownedDirectory(published) || published.Mode().Perm() != 0o700 {
		return false, errNotPrivateFolder
	}
	retired, err := root.OpenRoot(name)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, retired.Close()) }()
	dir, err := retired.Open(".")
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	info, err := dir.Stat()
	if err != nil {
		return false, err
	}
	if !os.SameFile(info, published) {
		return false, errors.New("retired directory changed before removal")
	}
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return false, nil
		}
		return false, err
	}

	if err := checkRetiredAbsenceMarker(int(dir.Fd())); errors.Is(err, os.ErrNotExist) {
		// An interrupted removal can leave an empty directory after removing
		// its marker. A nonempty directory still requires the marker.
		removeErr := root.Remove(name)
		if removeErr == nil || errors.Is(removeErr, os.ErrNotExist) {
			return true, nil
		}
		return false, fmt.Errorf("missing private absence marker: %w", errors.Join(err, removeErr))
	} else if err != nil {
		return false, err
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.Name() == missingSinceFile {
			continue
		}
		if entry.IsDir() {
			if err := makeRetiredTreeWritable(retired, entry.Name()); err != nil {
				return false, err
			}
		}
		if err := retired.RemoveAll(entry.Name()); err != nil {
			return false, err
		}
	}
	if id, ok := strings.CutPrefix(name, retiredProjectPrefix); ok && len(id) == 64 {
		if err := removeProjectAttachments(root, projectAttachmentsPrefix+id); err != nil {
			return false, err
		}
		if err := removeProjectAttachments(root, projectSkepticPrefix+id); err != nil {
			return false, err
		}
	}
	if err := retired.Remove(missingSinceFile); err != nil {
		return false, err
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, nil
}

// removeProjectAttachments deletes a retired project's private conversation
// attachment directory under root before removing the retirement marker.
func removeProjectAttachments(root *os.Root, attachmentsName string) error {
	info, err := root.Lstat(attachmentsName)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !ownedDirectory(info) || info.Mode().Perm() != 0o700 {
		return errNotPrivateFolder
	}
	if err := makeRetiredTreeWritable(root, attachmentsName); err != nil {
		return err
	}
	return root.RemoveAll(attachmentsName)
}

// checkRetiredAbsenceMarker validates the exact private file under the held directory.
func checkRetiredAbsenceMarker(dirFD int) (err error) {
	fd, err := unix.Openat(dirFD, missingSinceFile,
		unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), missingSinceFile)
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return errors.New("invalid private absence marker")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 128))
	if err != nil {
		return err
	}
	if _, err := time.Parse(time.RFC3339Nano, string(raw)); err != nil {
		return errors.New("invalid project absence time")
	}
	return nil
}

// makeRetiredTreeWritable restores owner access to real directories under
// retired. Go dependency caches and pinned artifacts make these read-only.
func makeRetiredTreeWritable(retired *os.Root, name string) (err error) {
	info, err := retired.Lstat(name)
	if err != nil {
		return err
	}
	if !ownedDirectory(info) {
		return fmt.Errorf("retired project directory %s is not owned by this account", name)
	}
	flags := os.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW
	dir, err := retired.OpenFile(name, flags, 0)
	if errors.Is(err, os.ErrPermission) {
		// A mode such as 0000 prevents obtaining a readable descriptor.
		// The path is an owned directory in this detached state tree.
		if err := retired.Chmod(name, 0o700); err != nil {
			return err
		}
		dir, err = retired.OpenFile(name, flags, 0)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	current, err := dir.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("retired project directory %s changed before removal", name)
	}
	if current.Mode().Perm() != 0o700 {
		if err := dir.Chmod(0o700); err != nil {
			return err
		}
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if err := makeRetiredTreeWritable(retired, filepath.Join(name, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// clearObservedAbsence resets an older observation when a launcher or server
// sees the workspace under the start or card-store lock.
func (s *State) clearObservedAbsence() error {
	present, _, err := observeWorkspace(s.Record.Directory)
	if err != nil || !present {
		return err
	}
	return clearProjectAbsence(filepath.Join(s.Dir, missingSinceFile))
}
