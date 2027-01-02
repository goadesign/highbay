// This file owns the control plane's bound filesystem workspace, inode-verified
// startup recovery (`<cards_dir>/workspace.json`), `os.Root` design/module
// snapshot readers, and workspace-separation checks.
package controlplane

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
)

type (
	// workspaceFile is the persisted JSON schema of `<cards_dir>/workspace.json`.
	// The presence of StageDir and Staging identifies a pending publication.
	// A finalized record retains the identity of the bound project directory.
	workspaceFile struct {
		// Dir is the direct child directory name, or "." for in-place init.
		Dir string `json:"dir"`
		// StageDir is the protected operator staging parent directory holding
		// Staging while initialization is in flight.
		StageDir string `json:"stage_dir,omitempty"`
		// Staging is the `.highbay-init-*` directory name inside StageDir while
		// initialization is in flight.
		Staging string `json:"staging,omitempty"`
		// VolumeID is the verified persistent OS volume UUID ("apfs:<32-hex>"
		// on Darwin APFS), or empty when the filesystem has no verified durable
		// volume ID (such as Linux) and strict st_dev matching applies.
		VolumeID string `json:"volume_id,omitempty"`
		// Token is the 128-bit random hex workspace identity written to
		// `.git/highbay-workspace-id` (and to temporary `.highbay-init-tx`
		// during pending in-place moves) so recovery and finalized startup
		// reject recreated directories even when the OS reuses inodes.
		Token string `json:"token"`
		// Dev is the device ID of the staged/published child project root.
		Dev uint64 `json:"dev,omitempty"`
		// Ino is the inode of the staged/published child project root.
		Ino uint64 `json:"ino,omitempty"`
		// InPlace identifies initialization of the initial workspace root.
		InPlace bool `json:"in_place,omitempty"`
		// WSDev and WSIno identify that workspace before and after publication.
		WSDev uint64 `json:"ws_dev,omitempty"`
		WSIno uint64 `json:"ws_ino,omitempty"`
		// StageDev and StageIno identify the container for the staged entries.
		StageDev uint64 `json:"stage_dev,omitempty"`
		StageIno uint64 `json:"stage_ino,omitempty"`
		// TxIno is the inode of the temporary `.highbay-init-tx` marker during
		// a pending in-place WAL. Zero on finalized and child records.
		TxIno uint64 `json:"tx_ino,omitempty"`
		// Entries records each generated root entry in publication order.
		Entries []workspaceEntry `json:"entries,omitempty"`
		// ExistingStarter holds a pending publication into a repository with
		// no commits or only committed documentation. Finalized records use
		// the same identity marker as other starters.
		ExistingStarter *existingStarter `json:"existing_starter,omitempty"`
	}
)

const (
	// workspaceRecordFile names the write-ahead and bound-workspace record inside
	// the control plane's cards directory.
	workspaceRecordFile = "workspace.json"
	// workspaceStagingWriteFile names the temporary file written before atomic
	// rename over workspaceRecordFile.
	workspaceStagingWriteFile = "workspace.json.tmp"
	// workspaceGitIDFile names the durable workspace identity marker stored
	// inside `<project>/.git/highbay-workspace-id` so it survives across the
	// entire finalized lifetime without polluting the Git working tree.
	workspaceGitIDFile = "highbay-workspace-id"
)

var (
	// ErrWorkspaceReplaced reports that a workspace directory recorded in
	// workspace.json no longer matches its recorded volume, directory inode,
	// or durable workspace identity marker, or no longer exists. Callers that
	// own the private project state folder (such as highbay serve) match this
	// error with errors.Is to append the non-destructive state-folder recovery
	// step.
	ErrWorkspaceReplaced = errors.New("workspace directory was replaced")

	// commitIDPattern matches a full 40- or 64-character lowercase hex Git commit ID.
	commitIDPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

	// volumeIDPattern matches verified durable OS volume IDs persisted in
	// workspace.json (currently Darwin APFS ATTR_VOL_UUID).
	volumeIDPattern = regexp.MustCompile(`^apfs:[0-9a-f]{32}$`)

	// workspaceTokenPattern matches a 128-bit lowercase hex workspace identity token.
	workspaceTokenPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// validVolumeID reports whether id is empty (filesystem without a verified
// durable volume identifier) or a canonical durable volume ID string.
func validVolumeID(id string) bool {
	return id == "" || volumeIDPattern.MatchString(id)
}

// generateWorkspaceToken returns a fresh 128-bit crypto/rand lowercase hex
// workspace identity token.
func generateWorkspaceToken() (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("generate workspace identity token: %w", err)
	}
	return hex.EncodeToString(nonce[:]), nil
}

// writeWorkspaceGitID writes token to `<dir>/.git/highbay-workspace-id`
// through dirFD without following symlinks and fsyncs both the file and `.git`.
func writeWorkspaceGitID(dirFD int, expectedDev uint64, token string) error {
	gitFD, err := unix.Openat(dirFD, ".git", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open staged .git directory for workspace marker: %w", err)
	}
	var gitStat unix.Stat_t
	if err := unix.Fstat(gitFD, &gitStat); err != nil {
		return errors.Join(fmt.Errorf("stat staged .git directory: %w", err), unix.Close(gitFD))
	}
	if uint64(gitStat.Dev) != expectedDev {
		return errors.Join(errors.New("staged .git directory is on another filesystem"), unix.Close(gitFD))
	}
	fileFD, err := unix.Openat(gitFD, workspaceGitIDFile, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return errors.Join(fmt.Errorf("create .git/%s: %w", workspaceGitIDFile, err), unix.Close(gitFD))
	}
	f := os.NewFile(uintptr(fileFD), workspaceGitIDFile)
	_, writeErr := io.WriteString(f, token)
	var syncErr, statErr error
	var st unix.Stat_t
	if writeErr == nil {
		syncErr = f.Sync()
	}
	if writeErr == nil && syncErr == nil {
		statErr = unix.Fstat(int(f.Fd()), &st)
	}
	closeFileErr := f.Close()
	if err := errors.Join(writeErr, syncErr, statErr, closeFileErr); err != nil {
		return errors.Join(fmt.Errorf("write .git/%s: %w", workspaceGitIDFile, err), unix.Close(gitFD))
	}
	if uint64(st.Dev) != expectedDev || st.Ino == 0 {
		return errors.Join(fmt.Errorf(".git/%s is on another filesystem", workspaceGitIDFile), unix.Close(gitFD))
	}
	return errors.Join(unix.Fsync(gitFD), unix.Close(gitFD))
}

// workspaceGitIDPresent reports whether dirFD contains a real `.git` directory
// on expectedDev holding a regular non-symlink `highbay-workspace-id` file
// whose exact contents equal token. Missing `.git` or marker returns
// (false, nil); symlink, device mismatch, or token mismatch returns an error.
func workspaceGitIDPresent(dirFD int, expectedDev uint64, token string) (bool, error) {
	if dirFD < 0 {
		return false, nil
	}
	gitFD, err := unix.Openat(dirFD, ".git", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return false, errors.New(".git is not a real directory")
	}
	if err != nil {
		return false, fmt.Errorf("open .git directory: %w", err)
	}
	var gitStat unix.Stat_t
	if err := unix.Fstat(gitFD, &gitStat); err != nil {
		return false, errors.Join(fmt.Errorf("stat .git directory: %w", err), unix.Close(gitFD))
	}
	if uint64(gitStat.Dev) != expectedDev {
		return false, errors.Join(errors.New(".git directory crossed filesystem boundary"), unix.Close(gitFD))
	}
	fileFD, err := unix.Openat(gitFD, workspaceGitIDFile, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	closeGitErr := unix.Close(gitFD)
	if errors.Is(err, unix.ENOENT) {
		return false, closeGitErr
	}
	if errors.Is(err, unix.ELOOP) {
		return false, errors.Join(fmt.Errorf(".git/%s is a symbolic link", workspaceGitIDFile), closeGitErr)
	}
	if err != nil {
		return false, errors.Join(fmt.Errorf("open .git/%s: %w", workspaceGitIDFile, err), closeGitErr)
	}
	f := os.NewFile(uintptr(fileFD), workspaceGitIDFile)
	var st unix.Stat_t
	statErr := unix.Fstat(int(f.Fd()), &st)
	var raw []byte
	var readErr error
	if statErr == nil && st.Mode&unix.S_IFMT == unix.S_IFREG &&
		uint64(st.Dev) == expectedDev && st.Size == int64(len(token)) {
		raw, readErr = io.ReadAll(io.LimitReader(f, int64(len(token))+1))
	}
	closeFileErr := f.Close()
	if err := errors.Join(statErr, readErr, closeFileErr, closeGitErr); err != nil {
		return false, fmt.Errorf("read .git/%s: %w", workspaceGitIDFile, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || uint64(st.Dev) != expectedDev || string(raw) != token {
		return false, fmt.Errorf(".git/%s does not match the recorded workspace token", workspaceGitIDFile)
	}
	return true, nil
}

// workspaceChildGitIDPresent opens child directory `(parentFD, name)` without
// following symlinks, verifies its `(dev, ino)` matches `(expectedDev,
// expectedIno)`, and verifies its `.git/highbay-workspace-id` matches token.
func workspaceChildGitIDPresent(
	parentFD int,
	name string,
	expectedDev, expectedIno uint64,
	token string,
) (bool, error) {
	childFD, err := unix.Openat(parentFD, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open child workspace %q: %w", name, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(childFD, &st); err != nil {
		return false, errors.Join(fmt.Errorf("stat child workspace %q: %w", name, err), unix.Close(childFD))
	}
	if uint64(st.Dev) != expectedDev || st.Ino != expectedIno {
		return false, unix.Close(childFD)
	}
	present, markerErr := workspaceGitIDPresent(childFD, expectedDev, token)
	return present, errors.Join(markerErr, unix.Close(childFD))
}

// samePersistedVolume reports whether a persisted (recordedDev, recordedVolID)
// identifies the same volume as the live directory's (liveDev, liveVolID).
// When either side carries a durable volume ID (such as Darwin APFS), exact
// volume ID equality is required so OS-reassigned st_dev across reboots
// succeeds while any different volume fails closed; otherwise strict st_dev
// equality applies.
func samePersistedVolume(recordedDev uint64, recordedVolID string, liveDev uint64, liveVolID string) bool {
	if recordedVolID != "" || liveVolID != "" {
		return recordedVolID == liveVolID
	}
	return recordedDev == liveDev
}

// workspaceReplacedError returns a plain-English ErrWorkspaceReplaced error for
// a directory whose inode no longer matches workspace.json.
func workspaceReplacedError(dir, recPath string) error {
	return fmt.Errorf(
		"%w: %s no longer matches the directory Highbay initialized (recorded in %s)",
		ErrWorkspaceReplaced,
		dir,
		recPath,
	)
}

// workspaceVolumeMismatchError returns a plain-English ErrWorkspaceReplaced
// error when the directory's filesystem volume no longer matches workspace.json.
func workspaceVolumeMismatchError(dir, recPath string) error {
	return fmt.Errorf(
		"%w: %s is on a different filesystem volume than the directory Highbay initialized (recorded in %s)",
		ErrWorkspaceReplaced,
		dir,
		recPath,
	)
}

// openWorkspaceRootAndStat resolves dir to a physical non-symlink directory,
// opens an os.Root handle to verify its open-descriptor identity, and returns
// its cleaned physical path, device ID, inode number, and durable OS volume ID
// (empty when the underlying filesystem reports none).
func openWorkspaceRootAndStat(dir string) (string, uint64, uint64, string, error) {
	if dir == "" {
		return "", 0, 0, "", errors.New("WorkspaceDir is required")
	}
	lstatInfo, err := os.Lstat(dir)
	if err != nil {
		return "", 0, 0, "", fmt.Errorf("stat workspace %s: %w", dir, err)
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 {
		return "", 0, 0, "", fmt.Errorf("workspace %s must not be a symbolic link", dir)
	}
	if !lstatInfo.IsDir() {
		return "", 0, 0, "", fmt.Errorf("workspace %s is not a directory", dir)
	}
	// The stored spelling is the one the kernel reports for the open
	// workspace later, so expected-path checks compare like with like.
	cleanDir, err := abspath.Stored(dir)
	if err != nil {
		return "", 0, 0, "", fmt.Errorf("resolve workspace %s: %w", dir, err)
	}
	root, err := os.OpenRoot(cleanDir)
	if err != nil {
		return "", 0, 0, "", fmt.Errorf("open workspace %s: %w", cleanDir, err)
	}
	dev, ino, volumeID, err := statWorkspaceRoot(root)
	if err := errors.Join(err, root.Close()); err != nil {
		return "", 0, 0, "", err
	}
	return cleanDir, dev, ino, volumeID, nil
}

// statWorkspaceRoot reads device, inode and durable volume from one opened
// directory. It leaves the caller's root open for work bound to that identity.
func statWorkspaceRoot(root *os.Root) (dev, ino uint64, volumeID string, err error) {
	dir, err := root.Open(".")
	if err != nil {
		return 0, 0, "", fmt.Errorf("open workspace %s: %w", root.Name(), err)
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	rootInfo, err := dir.Stat()
	if err != nil {
		return 0, 0, "", fmt.Errorf("stat opened workspace %s: %w", root.Name(), err)
	}
	st, ok := rootInfo.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0, "", fmt.Errorf("workspace %s did not report unix stat identity", root.Name())
	}
	if uint64(st.Dev) == 0 || st.Ino == 0 {
		return 0, 0, "", fmt.Errorf("workspace %s reported zero device/inode identity", root.Name())
	}
	volumeID, err = volumeIDForFD(int(dir.Fd()))
	if err != nil {
		return 0, 0, "", fmt.Errorf("read workspace volume %s: %w", root.Name(), err)
	}
	return uint64(st.Dev), st.Ino, volumeID, nil
}

// currentWorkspaceDir returns the currently bound workspace directory path.
func (c *ControlPlane) currentWorkspaceDir() string {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	return c.activeWorkspaceDir
}

// currentWorkspaceTarget returns the currently bound workspace directory path
// alongside its expected `(dev, ino)` directory identity.
func (c *ControlPlane) currentWorkspaceTarget() (string, uint64, uint64) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	return c.activeWorkspaceDir, c.boundWorkspaceDev, c.boundWorkspaceIno
}

// restoreWorkspace recovers or binds `<cards_dir>/workspace.json` at control
// plane startup using inode-verified target and staging directory checks.
func (c *ControlPlane) restoreWorkspace() (err error) {
	wf, ok, err := c.readWorkspaceRecord()
	if err != nil || !ok {
		return err
	}
	if (wf.Staging != "") != (wf.StageDir != "") {
		return errors.New("workspace.json must set stage_dir and staging together")
	}
	if !validVolumeID(wf.VolumeID) {
		return errors.New("workspace.json has an invalid volume_id")
	}
	if !workspaceTokenPattern.MatchString(wf.Token) {
		return errors.New("workspace.json is missing a valid workspace token")
	}
	if !wf.InPlace {
		if err := validateInitDirName(wf.Dir); err != nil {
			return fmt.Errorf("invalid dir %q in workspace.json: %w", wf.Dir, err)
		}
		if wf.Dev == 0 || wf.Ino == 0 {
			return errors.New("workspace.json is missing non-zero dev/ino identity")
		}
		if wf.WSDev != 0 || wf.WSIno != 0 || wf.StageDev != 0 || wf.StageIno != 0 ||
			wf.TxIno != 0 || len(wf.Entries) != 0 || wf.ExistingStarter != nil {
			return errors.New("child workspace.json has in-place publication fields")
		}
	}
	if wf.Staging != "" {
		if strings.ContainsAny(wf.Staging, `/\`) || wf.Staging == "." || wf.Staging == ".." {
			return fmt.Errorf("invalid staging name %q in workspace.json", wf.Staging)
		}
		if !filepath.IsAbs(wf.StageDir) || wf.StageDir != filepath.Clean(wf.StageDir) {
			return fmt.Errorf("invalid stage_dir %q in workspace.json", wf.StageDir)
		}
		for _, root := range c.protectedDirs {
			inside, err := abspath.Within(root, wf.StageDir)
			if err != nil {
				return err
			}
			if inside {
				return fmt.Errorf("stage_dir %s in workspace.json must be outside workspace %s", wf.StageDir, root)
			}
		}
	}

	workspaceFD, liveVolID, err := openVerifiedDirFD(
		c.initialWorkspaceRoot,
		c.initialWorkspaceDev,
		c.initialWorkspaceIno,
		c.initialWorkspaceVolumeID,
	)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := unix.Close(workspaceFD); closeErr != nil {
			if err != nil {
				err = errors.Join(err, closeErr)
			} else {
				recordWorkspaceCleanupFailure("highbay.controlplane.cleanup_restored_workspace_descriptors", closeErr)
			}
		}
	}()

	if wf.InPlace {
		if err := c.validateInPlaceWorkspaceRecord(wf, liveVolID); err != nil {
			return err
		}
	}

	stageParentFD := -1
	if wf.Staging != "" {
		fd, openErr := unix.Open(wf.StageDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if openErr != nil && !errors.Is(openErr, unix.ENOENT) {
			return fmt.Errorf("open stage_dir %s from workspace.json: %w", wf.StageDir, openErr)
		}
		if openErr == nil {
			stageParentFD = fd
			defer func() {
				if closeErr := unix.Close(stageParentFD); closeErr != nil {
					if err != nil {
						err = errors.Join(err, closeErr)
					} else {
						recordWorkspaceCleanupFailure("highbay.controlplane.cleanup_restored_workspace_descriptors", closeErr)
					}
				}
			}()
		}
	}

	if wf.InPlace {
		return c.restoreInPlaceWorkspace(wf, liveVolID, workspaceFD, stageParentFD)
	}

	targetPath := filepath.Join(c.initialWorkspaceRoot, wf.Dir)
	recPath := filepath.Join(c.cards.dir, workspaceRecordFile)
	liveDev := c.initialWorkspaceDev
	volumeMatches := samePersistedVolume(wf.Dev, wf.VolumeID, liveDev, liveVolID)
	var targetStat unix.Stat_t
	targetErr := unix.Fstatat(workspaceFD, wf.Dir, &targetStat, unix.AT_SYMLINK_NOFOLLOW)
	switch {
	case targetErr == nil:
		isDir := targetStat.Mode&unix.S_IFMT == unix.S_IFDIR
		// Require durable volume identity (or strict st_dev on filesystems
		// without one), live same-volume locality with parent, matching inode,
		// AND exact `.git/highbay-workspace-id` token match so even inode reuse
		// after folder deletion/recreation on Linux ext4 fails closed.
		if isDir && volumeMatches && uint64(targetStat.Dev) == liveDev && targetStat.Ino == wf.Ino {
			markerMatches, markerErr := workspaceChildGitIDPresent(workspaceFD, wf.Dir, liveDev, wf.Ino, wf.Token)
			if markerErr == nil && markerMatches {
				if wf.Staging != "" {
					if err := unix.Fsync(workspaceFD); err != nil {
						return fmt.Errorf("sync restored workspace %s: %w", c.initialWorkspaceRoot, err)
					}
				}
				c.activeWorkspaceDir = targetPath
				c.boundWorkspaceDev = liveDev
				c.boundWorkspaceIno = wf.Ino
				if wf.Staging != "" {
					// Durably finalize workspace.json first, then clean up any
					// stray owned staging entry if still present.
					cleanErr := c.writeWorkspaceRecord(workspaceFile{
						Dir:      wf.Dir,
						VolumeID: liveVolID,
						Token:    wf.Token,
						Dev:      liveDev,
						Ino:      wf.Ino,
					})
					if stageParentFD >= 0 {
						if err := removeOwnedStagingDir(stageParentFD, -1, wf.StageDir, wf.Staging, liveDev, wf.Ino); err != nil {
							var foreignErr foreignStagingError
							if !errors.As(err, &foreignErr) {
								cleanErr = errors.Join(cleanErr, err)
							}
						}
					}
					if cleanErr != nil {
						recordWorkspaceCleanupFailure("highbay.controlplane.finalize_restored_workspace", cleanErr)
					}
				}
				return nil
			}
			// Target shares (volume/dev, ino) but lacks our `.git/highbay-workspace-id`
			// token (for example, Linux ext4 inode reuse on a recreated directory).
			if wf.Staging == "" {
				return workspaceReplacedError(targetPath, recPath)
			}
		}
		// Target directory exists, but its volume, inode, or workspace marker does not match wf.
		if wf.Staging != "" {
			if !volumeMatches {
				return workspaceVolumeMismatchError(targetPath, recPath)
			}
			// Only abort when our verified staging directory (including its
			// `.git/highbay-workspace-id` token) is still present in
			// stageParentFD, proving atomic rename never published it.
			// Otherwise the rename may have succeeded before target was
			// replaced, so preserve workspace.json and fail closed.
			ownedStage, err := ownedStagingDirPresent(stageParentFD, wf.StageDir, wf.Staging, liveDev, wf.Ino, wf.Token)
			if err != nil {
				return err
			}
			if !ownedStage {
				return workspaceReplacedError(targetPath, recPath)
			}
			// Make abort durable before recursively deleting staging so a
			// crash mid-cleanup cannot leave an ambiguous WAL behind.
			if err := c.removeWorkspaceRecord(); err != nil {
				return err
			}
			if err := removeOwnedStagingDir(stageParentFD, -1, wf.StageDir, wf.Staging, liveDev, wf.Ino); err != nil {
				var foreignErr foreignStagingError
				if !errors.As(err, &foreignErr) {
					recordWorkspaceCleanupFailure("highbay.controlplane.cleanup_aborted_staging", err)
				}
			}
			return nil
		}
		if isDir && uint64(targetStat.Dev) == liveDev && targetStat.Ino == wf.Ino && !volumeMatches {
			return workspaceVolumeMismatchError(targetPath, recPath)
		}
		// Previously published target directory was replaced with a different directory.
		return workspaceReplacedError(targetPath, recPath)

	case errors.Is(targetErr, unix.ENOENT):
		if wf.Staging == "" {
			// Previously published workspace directory was deleted.
			return fmt.Errorf(
				"%w: %s does not exist (recorded in %s)",
				ErrWorkspaceReplaced,
				targetPath,
				recPath,
			)
		}
		if !volumeMatches {
			return workspaceVolumeMismatchError(c.initialWorkspaceRoot, recPath)
		}
		// Child publication is a single atomic rename. Only when our verified
		// staging directory (with its `.git/highbay-workspace-id` token) is
		// still present in stageParentFD do we have proof that publication
		// never happened; abort durably before removing staging rather than
		// rolling forward into a directory whose inode could have been reused
		// after recreation. If both target and staging are absent or foreign,
		// publication may have succeeded before the child directory was moved
		// aside, so preserve workspace.json and fail closed.
		ownedStage, err := ownedStagingDirPresent(stageParentFD, wf.StageDir, wf.Staging, liveDev, wf.Ino, wf.Token)
		if err != nil {
			return err
		}
		if !ownedStage {
			return fmt.Errorf(
				"%w: %s does not exist and pending staging directory %s is missing or replaced (recorded in %s)",
				ErrWorkspaceReplaced,
				targetPath,
				filepath.Join(wf.StageDir, wf.Staging),
				recPath,
			)
		}
		if err := c.removeWorkspaceRecord(); err != nil {
			return err
		}
		if err := removeOwnedStagingDir(stageParentFD, -1, wf.StageDir, wf.Staging, liveDev, wf.Ino); err != nil {
			var foreignErr foreignStagingError
			if !errors.As(err, &foreignErr) {
				recordWorkspaceCleanupFailure("highbay.controlplane.cleanup_aborted_staging", err)
			}
		}
		return nil

	default:
		return fmt.Errorf("stat workspace target %s: %w", targetPath, targetErr)
	}
}

// readWorkspaceRecord reads and decodes `<cards_dir>/workspace.json`.
func (c *ControlPlane) readWorkspaceRecord() (workspaceFile, bool, error) {
	if c.cards == nil || c.cards.files.Closed() {
		return workspaceFile{}, false, records.ErrClosed
	}
	recPath := filepath.Join(c.cards.dir, workspaceRecordFile)
	raw, err := records.ReadRegularFile(recPath)
	if errors.Is(err, fs.ErrNotExist) {
		return workspaceFile{}, false, nil
	}
	if err != nil {
		return workspaceFile{}, false, fmt.Errorf("read workspace.json: %w", err)
	}
	var wf *workspaceFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&wf); err != nil {
		return workspaceFile{}, false, fmt.Errorf("decode workspace.json: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return workspaceFile{}, false, errors.New("decode workspace.json: trailing data")
	}
	if wf == nil {
		return workspaceFile{}, false, errors.New("decode workspace.json: the record is null")
	}
	return *wf, true, nil
}

// writeWorkspaceRecord atomically writes and syncs wf to `<cards_dir>/workspace.json`.
func (c *ControlPlane) writeWorkspaceRecord(wf workspaceFile) error {
	if c.cards == nil || c.cards.files.Closed() {
		return records.ErrClosed
	}
	raw, err := json.Marshal(wf)
	if err != nil {
		return fmt.Errorf("encode workspace.json: %w", err)
	}
	tmpPath := filepath.Join(c.cards.dir, workspaceStagingWriteFile)
	recPath := filepath.Join(c.cards.dir, workspaceRecordFile)
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err == nil {
		_, err = f.Write(raw)
		if err == nil {
			err = f.Sync()
		}
		err = errors.Join(err, f.Close())
	}
	if err == nil {
		err = os.Rename(tmpPath, recPath)
	}
	if err != nil {
		if rmErr := os.Remove(tmpPath); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			err = errors.Join(err, rmErr)
		}
		return fmt.Errorf("write workspace.json: %w", err)
	}
	return syncDir(c.cards.dir)
}

// removeWorkspaceRecord removes `<cards_dir>/workspace.json` and any temporary
// staging record file if present, then syncs the cards directory.
func (c *ControlPlane) removeWorkspaceRecord() error {
	if c.cards == nil || c.cards.files.Closed() {
		return records.ErrClosed
	}
	var err error
	for _, name := range []string{workspaceRecordFile, workspaceStagingWriteFile} {
		recPath := filepath.Join(c.cards.dir, name)
		if rmErr := os.Remove(recPath); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("remove %s: %w", name, rmErr))
		}
	}
	if err != nil {
		return err
	}
	return syncDir(c.cards.dir)
}

// openModuleRootWithIdentity opens dir as an `*os.Root` handle via
// `designeval.OpenModuleRoot` and verifies on the opened handle itself
// (`root.Stat(".")`) that its `(dev, ino)` matches `(expectedDev, expectedIno)`.
func openModuleRootWithIdentity(dir string, expectedDev, expectedIno uint64) (string, *os.Root, error) {
	if expectedDev == 0 || expectedIno == 0 {
		return "", nil, genhighbay.MakeUnprocessable(fmt.Errorf("bound workspace directory %s has no recorded device/inode identity", dir))
	}
	cleanDir, root, err := designeval.OpenModuleRoot(dir)
	if err != nil {
		return "", nil, genhighbay.MakeUnprocessable(fmt.Errorf("bound workspace directory %s was replaced or removed after startup: %w", dir, err))
	}
	rootInfo, err := root.Stat(".")
	if err != nil {
		return "", nil, errors.Join(
			genhighbay.MakeUnprocessable(fmt.Errorf("bound workspace directory %s was replaced or removed after startup: %w", dir, err)),
			root.Close(),
		)
	}
	st, ok := rootInfo.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return "", nil, errors.Join(
			fmt.Errorf("bound workspace directory %s did not report a device/inode identity", dir),
			root.Close(),
		)
	}
	if uint64(st.Dev) != expectedDev || st.Ino != expectedIno {
		if err := root.Close(); err != nil {
			return "", nil, err
		}
		refusal := genhighbay.MakeUnprocessable(ErrWorkspaceReplaced)
		refusal.Message = fmt.Sprintf("bound workspace directory %s was replaced or removed after startup", dir)
		return "", nil, refusal
	}
	return cleanDir, root, nil
}

// encodeDesignSource encodes the agreed authored files for the Test Writer's
// assignment, with unescaped HTML characters and no trailing newline.
func encodeDesignSource(designFiles map[string]string) (string, error) {
	if len(designFiles) == 0 {
		return "", nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(designFiles); err != nil {
		return "", fmt.Errorf("encode design source: %w", err)
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// normalizeAndValidateStartupPaths resolves configured operator storage paths
// to physical paths via abspath.EvalMissing, builds the control plane's
// verifier, and validates separation from wsRoot and its enclosing Git
// working tree before any directory is created. The runs directory it returns
// is opts.RunsDir, or the stored evaluator's when opts.RunsDir is empty.
func normalizeAndValidateStartupPaths(
	opts Options,
	wsRoot string,
	withTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc),
) (string, string, verifier, []string, error) {
	var runsDir string
	if opts.RunsDir != "" {
		physRuns, err := abspath.EvalMissing(opts.RunsDir)
		if err != nil {
			return "", "", nil, nil, fmt.Errorf("resolve runs directory %s: %w", opts.RunsDir, err)
		}
		runsDir = physRuns
	}
	var initStageDir string
	if opts.InitStageDir != "" {
		physStage, err := abspath.EvalMissing(opts.InitStageDir)
		if err != nil {
			return "", "", nil, nil, fmt.Errorf("resolve init stage directory %s: %w", opts.InitStageDir, err)
		}
		initStageDir = physStage
	}
	verif, err := newVerifier(opts, runsDir)
	if err != nil {
		return "", "", nil, nil, err
	}
	if stored, ok := verif.(storedVerification); ok && runsDir == "" {
		runsDir = stored.cfg.RunsDir
	}
	gitCtx, cancel := withTimeout(contextBackgroundForCleanup(), verify.WorkspaceGitTimeout)
	protectedDirs, err := verify.WorkspaceBoundaryRoots(gitCtx, wsRoot)
	cancel()
	if err != nil {
		return "", "", nil, nil, fmt.Errorf("%w; check that Git can read the workspace, then start Highbay again", err)
	}
	if err := validateStartupSeparation(opts.CardsDir, runsDir, initStageDir, opts.BuildCacheDir, verifierRuns(verif), protectedDirs...); err != nil {
		return "", "", nil, nil, err
	}
	return runsDir, initStageDir, verif, protectedDirs, nil
}

// normalizeVerificationConfig returns a shallow copy of cfg with RunsDir and
// Plan.ReportDir resolved to physical paths via abspath.EvalMissing.
func normalizeVerificationConfig(cfg *VerificationConfig) (*VerificationConfig, error) {
	if cfg == nil {
		return nil, nil
	}
	out := *cfg
	if out.RunsDir != "" {
		physRuns, err := abspath.EvalMissing(out.RunsDir)
		if err != nil {
			return nil, fmt.Errorf("resolve verification runs_dir %s: %w", out.RunsDir, err)
		}
		out.RunsDir = physRuns
	}
	if out.Plan.ReportDir != "" {
		physReports, err := abspath.EvalMissing(out.Plan.ReportDir)
		if err != nil {
			return nil, fmt.Errorf("resolve verification report_dir %s: %w", out.Plan.ReportDir, err)
		}
		out.Plan.ReportDir = physReports
	}
	return &out, nil
}

// validateStartupSeparation verifies that cardsDir, runsDir, initStageDir,
// buildCacheDir and verCfg lie strictly outside protectedDirs (the bound workspace and its
// enclosing Git working tree root).
func validateStartupSeparation(
	cardsDir, runsDir, initStageDir, buildCacheDir string,
	verCfg *VerificationConfig,
	protectedDirs ...string,
) error {
	if err := validateCardsWorkspaceSeparation(cardsDir, protectedDirs...); err != nil {
		return err
	}
	if err := validateRunsDirWorkspaceSeparation(runsDir, protectedDirs...); err != nil {
		return err
	}
	if err := validateInitStageWorkspaceSeparation(initStageDir, protectedDirs...); err != nil {
		return err
	}
	if buildCacheDir != "" {
		for _, ws := range protectedDirs {
			inside, err := abspath.Within(ws, buildCacheDir)
			if err != nil {
				return err
			}
			if inside {
				return fmt.Errorf("build cache directory %s must be outside workspace %s", buildCacheDir, ws)
			}
		}
	}
	return validateVerificationWorkspaceSeparation(verCfg, protectedDirs...)
}

// validateCardsWorkspaceSeparation verifies that cardsDir does not lie inside
// any protected workspace or enclosing Git working tree root.
func validateCardsWorkspaceSeparation(cardsDir string, protectedDirs ...string) error {
	if cardsDir == "" {
		return nil
	}
	physCards, err := abspath.EvalMissing(cardsDir)
	if err != nil {
		return fmt.Errorf("resolve cards directory %s: %w", cardsDir, err)
	}
	for _, ws := range protectedDirs {
		if ws == "" {
			continue
		}
		inside, err := abspath.Within(ws, physCards)
		if err != nil {
			return err
		}
		if inside {
			return fmt.Errorf(
				"cards directory %s must be outside the workspace (%s) so builder agents cannot modify authoritative Change Cards or workspace state",
				physCards,
				ws,
			)
		}
	}
	return nil
}

// validateRunsDirWorkspaceSeparation verifies that runsDir does not lie inside
// any protected workspace or enclosing Git working tree root.
func validateRunsDirWorkspaceSeparation(runsDir string, protectedDirs ...string) error {
	if runsDir == "" {
		return nil
	}
	physRuns, err := abspath.EvalMissing(runsDir)
	if err != nil {
		return fmt.Errorf("resolve runs directory %s: %w", runsDir, err)
	}
	for _, ws := range protectedDirs {
		if ws == "" {
			continue
		}
		inside, err := abspath.Within(ws, physRuns)
		if err != nil {
			return err
		}
		if inside {
			return fmt.Errorf(
				"verification runs directory %s must be outside the workspace (%s) so builder agents cannot modify verification state",
				physRuns,
				ws,
			)
		}
	}
	return nil
}

// validateInitStageWorkspaceSeparation verifies that initStageDir does not lie
// inside any protected workspace or enclosing Git working tree root.
func validateInitStageWorkspaceSeparation(initStageDir string, protectedDirs ...string) error {
	if initStageDir == "" {
		return nil
	}
	physStage, err := abspath.EvalMissing(initStageDir)
	if err != nil {
		return fmt.Errorf("resolve init stage directory %s: %w", initStageDir, err)
	}
	for _, ws := range protectedDirs {
		if ws == "" {
			continue
		}
		inside, err := abspath.Within(ws, physStage)
		if err != nil {
			return err
		}
		if inside {
			return fmt.Errorf(
				"init stage directory %s must be outside workspace %s",
				physStage,
				ws,
			)
		}
	}
	return nil
}

// validateVerificationWorkspaceSeparation verifies that a static or resolved
// VerificationConfig's RunsDir and Plan.ReportDir do not lie inside any
// protected workspace or enclosing Git working tree root.
func validateVerificationWorkspaceSeparation(cfg *VerificationConfig, protectedDirs ...string) error {
	if cfg == nil {
		return nil
	}
	if err := validateRunsDirWorkspaceSeparation(cfg.RunsDir, protectedDirs...); err != nil {
		return err
	}
	if cfg.Plan.ReportDir == "" {
		return nil
	}
	physReports, err := abspath.EvalMissing(cfg.Plan.ReportDir)
	if err != nil {
		return fmt.Errorf("resolve verification report_dir %s: %w", cfg.Plan.ReportDir, err)
	}
	for _, ws := range protectedDirs {
		if ws == "" {
			continue
		}
		inside, err := abspath.Within(ws, physReports)
		if err != nil {
			return err
		}
		if inside {
			return fmt.Errorf(
				"verification report_dir %s must be outside the workspace (%s) so builder agents cannot read or modify evaluator reports",
				physReports,
				ws,
			)
		}
	}
	return nil
}

// recordWorkspaceCleanupFailure records a post-durability cleanup failure on a
// dedicated OpenTelemetry span without failing the already-completed operation.
func recordWorkspaceCleanupFailure(spanName string, err error) {
	if err == nil {
		return
	}
	_, span := otel.Tracer("highbay/controlplane").Start(
		contextBackgroundForCleanup(),
		spanName,
	)
	span.RecordError(err)
	span.SetStatus(codes.Error, "workspace post-publication cleanup failed")
	span.End()
}
