// This file owns publication and restart recovery for initialization of an
// existing workspace directory.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/renameat"
)

// workspaceEntry records the identity of one generated entry across a move.
// Every entry shares the device of the staged and bound directories.
type workspaceEntry struct {
	// Name is a single component used in both the stage and the workspace.
	Name string `json:"name"`
	// Ino is the staged file or directory inode.
	Ino uint64 `json:"ino"`
	// Type is the file type from lstat, independent of access permissions.
	Type uint32 `json:"type"`
}

const (
	// inPlaceTxFile names the temporary per-transaction marker file moved into
	// the workspace before any starter entry and unlinked BEFORE workspace.json
	// is finalized (once `.git/highbay-workspace-id` is already durably in the
	// workspace). It bridges pre-`.git` in-place recovery across inode reuse
	// without ever remaining in a finalized Git working tree.
	inPlaceTxFile = ".highbay-init-tx"
)

var (
	// inPlaceReservedNames supplement the project markers shared with child
	// initialization. In-place publication reserves root Git and Go workspace
	// metadata and the top-level names used by either starter.
	inPlaceReservedNames = []string{
		".git", ".gitignore", "go.sum", "go.work", "go.work.sum", "AGENTS_QUICKSTART.md",
		"diagram", "docs", "services",
	}
)

// prepareInPlaceRecord snapshots the staged names and identities, writes the
// temporary pre-`.git` marker file carrying wf.Token into stageFD, and checks
// again for collisions before accepting publication.
func (c *ControlPlane) prepareInPlaceRecord(
	ctx context.Context, workspaceFD, stageFD int, liveVolID string, wf workspaceFile,
) (workspaceFile, error) {
	workspace := c.initialWorkspaceRoot
	if err := verifyInPlaceDirs(workspaceFD, stageFD, workspace, filepath.Join(wf.StageDir, wf.Staging)); err != nil {
		return workspaceFile{}, err
	}
	if err := checkWorkspaceUninitialized(ctx, workspaceFD, workspace, "."); err != nil {
		return workspaceFile{}, err
	}
	entries, err := readDirEntriesFD(stageFD, wf.Staging, -1)
	if err != nil {
		return workspaceFile{}, err
	}
	wf.InPlace = true
	wf.WSDev, wf.WSIno = c.initialWorkspaceDev, c.initialWorkspaceIno
	wf.StageDev, wf.StageIno = wf.Dev, wf.Ino
	wf.Dev, wf.Ino = 0, 0
	var git workspaceEntry
	for _, entry := range entries {
		name := entry.Name()
		var st unix.Stat_t
		// Stat the destination even for unrelated entries, so a case-folded
		// alias on a case-insensitive volume is treated as a collision.
		err := unix.Fstatat(workspaceFD, name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err == nil {
			return workspaceFile{}, genhighbay.MakeConflict(fmt.Errorf(
				"workspace %s already contains generated entry %q", workspace, name,
			))
		}
		if !errors.Is(err, unix.ENOENT) {
			return workspaceFile{}, fmt.Errorf("check publication destination %q: %w", name, err)
		}
		if err := unix.Fstatat(stageFD, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return workspaceFile{}, fmt.Errorf("stat staged entry %q: %w", name, err)
		}
		if uint64(st.Dev) != wf.StageDev {
			return workspaceFile{}, fmt.Errorf("staged entry %q is on another filesystem", name)
		}
		item := workspaceEntry{Name: name, Ino: st.Ino, Type: uint32(st.Mode) & unix.S_IFMT}
		if name == ".git" {
			git = item
		} else {
			wf.Entries = append(wf.Entries, item)
		}
	}
	slices.SortFunc(wf.Entries, func(a, b workspaceEntry) int { return strings.Compare(a.Name, b.Name) })
	wf.Entries = append(wf.Entries, git)
	txIno, err := createInPlaceTxFile(stageFD, wf.StageDev, wf.Token)
	if err != nil {
		return workspaceFile{}, err
	}
	wf.TxIno = txIno
	if err := c.validateInPlaceWorkspaceRecord(wf, liveVolID); err != nil {
		return workspaceFile{}, err
	}
	return wf, nil
}

// restoreInPlaceWorkspace verifies durable workspace identity for finalized
// in-place records (`.git/highbay-workspace-id` == wf.Token), and for pending
// in-place WALs distinguishes:
//   - unstarted (`.highbay-init-tx` and all entries still in staging -> durable
//     abort before removing staging),
//   - in progress before marker removal (`.highbay-init-tx` verified in
//     workspaceFD -> resume),
//   - post-marker-removal before finalization (`stageFD` already gone and
//     `.git/highbay-workspace-id` verified in workspaceFD -> finalize),
//   - replaced/tampered (fail closed with ErrWorkspaceReplaced, preserving
//     staging and workspace.json).
func (c *ControlPlane) restoreInPlaceWorkspace(
	wf workspaceFile, liveVolID string, workspaceFD, stageParentFD int,
) (err error) {
	liveDev := c.initialWorkspaceDev
	recPath := filepath.Join(c.cards.dir, workspaceRecordFile)
	if wf.ExistingStarter != nil {
		ctx, cancel := context.WithTimeout(context.Background(), layoutReadTimeout)
		defer cancel()
		return c.finishExistingStarter(ctx, wf, workspaceFD)
	}
	if wf.Staging == "" {
		present, markerErr := workspaceGitIDPresent(workspaceFD, liveDev, wf.Token)
		if markerErr != nil {
			return fmt.Errorf("%w: %w", ErrWorkspaceReplaced, markerErr)
		}
		if !present {
			return workspaceReplacedError(c.initialWorkspaceRoot, recPath)
		}
		return nil
	}
	stagePath := filepath.Join(wf.StageDir, wf.Staging)
	stageFD := -1
	if stageParentFD >= 0 {
		fd, openErr := unix.Openat(stageParentFD, wf.Staging, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if openErr != nil && !errors.Is(openErr, unix.ENOENT) {
			return fmt.Errorf("open in-place staging directory %q: %w", wf.Staging, openErr)
		}
		if openErr == nil {
			stageFD = fd
		}
	}
	stageClosed := false
	if stageFD >= 0 {
		defer func() {
			if !stageClosed {
				err = errors.Join(err, unix.Close(stageFD))
			}
		}()
		var st unix.Stat_t
		if err := unix.Fstat(stageFD, &st); err != nil {
			return fmt.Errorf("stat in-place staging directory: %w", err)
		}
		if uint64(st.Dev) != liveDev || st.Ino != wf.StageIno {
			return fmt.Errorf("in-place staging directory %s was replaced", stagePath)
		}
		if err := verifyInPlaceDirs(workspaceFD, stageFD, c.initialWorkspaceRoot, stagePath); err != nil {
			return err
		}
	}

	txInStage, err := inPlaceTxPresent(stageFD, liveDev, wf.TxIno, wf.Token)
	if err != nil {
		return err
	}
	txInWorkspace, err := inPlaceTxPresent(workspaceFD, liveDev, wf.TxIno, wf.Token)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrWorkspaceReplaced, err)
	}
	gitIDInWorkspace, err := workspaceGitIDPresent(workspaceFD, liveDev, wf.Token)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrWorkspaceReplaced, err)
	}
	switch {
	case txInStage && !txInWorkspace && !gitIDInWorkspace:
		// Publication never entered workspaceFD (no workspace binding exists
		// yet, matching a pre-init folder): verify staging still holds every
		// manifest entry, its `.git/highbay-workspace-id` token, and nothing
		// unexpected; durably remove workspace.json FIRST, then remove our
		// owned staging directory without writing to workspaceFD.
		allStaged, err := allInPlaceEntriesStaged(stageFD, liveDev, wf.Entries)
		if err != nil {
			return err
		}
		if !allStaged {
			return fmt.Errorf("in-place staging directory %s is missing manifest entries while transaction marker is still staged", stagePath)
		}
		gitIDInStage, err := workspaceGitIDPresent(stageFD, liveDev, wf.Token)
		if err != nil {
			return err
		}
		if !gitIDInStage {
			return fmt.Errorf("in-place staging directory %s is missing .git/%s", stagePath, workspaceGitIDFile)
		}
		if err := checkInPlaceStageNames(stageFD, stagePath, wf.Entries, true); err != nil {
			return err
		}
		if err := c.removeWorkspaceRecord(); err != nil {
			return err
		}
		stageClosed = true
		if err := removeOwnedStagingDir(stageParentFD, stageFD, wf.StageDir, wf.Staging, liveDev, wf.StageIno); err != nil {
			recordWorkspaceCleanupFailure("highbay.controlplane.cleanup_aborted_in_place_staging", err)
		}
		return nil

	case !txInStage && txInWorkspace:
		// Workspace holds the exact 128-bit random marker for this transaction:
		// safe to resume publication even on filesystems that reuse inodes.
		return c.finishInPlaceWorkspace(wf, liveVolID, workspaceFD, stageParentFD, stageFD)

	case !txInStage && !txInWorkspace && gitIDInWorkspace && stageFD < 0:
		// Empty staging and `.highbay-init-tx` were already removed after `.git`
		// landed in workspaceFD with our verified `.git/highbay-workspace-id`,
		// and only finalized workspace.json remained.
		return c.finishInPlaceWorkspace(wf, liveVolID, workspaceFD, stageParentFD, stageFD)

	case !txInStage && !txInWorkspace:
		// Neither `.highbay-init-tx` nor finalized `.git/highbay-workspace-id`
		// proves workspaceFD belongs to this transaction (for example, Linux
		// ext4 reused directory inodes after deletion/recreation). Preserve
		// staging and workspace.json and fail closed.
		return fmt.Errorf(
			"%w: pending in-place transaction marker %q is missing from %s (recorded in %s)",
			ErrWorkspaceReplaced,
			inPlaceTxFile,
			c.initialWorkspaceRoot,
			recPath,
		)

	default:
		return fmt.Errorf("in-place transaction marker %q exists in an inconsistent state", inPlaceTxFile)
	}
}

// finishInPlaceWorkspace rolls forward a durable record. Once the record has
// been written, errors leave it and all remaining entries for startup
// recovery. A missing staging directory is valid when every move is complete.
// Recovery checks live entries against c.initialWorkspaceDev rather than the
// persisted device IDs in wf, because operating systems such as macOS APFS
// can reassign st_dev across reboots while keeping inodes and same-volume
// locality intact.
func (c *ControlPlane) finishInPlaceWorkspace(
	wf workspaceFile, liveVolID string, workspaceFD, stageParentFD, stageFD int,
) error {
	stagePath := filepath.Join(wf.StageDir, wf.Staging)
	liveDev := c.initialWorkspaceDev
	if stageFD >= 0 {
		var st unix.Stat_t
		if err := unix.Fstat(stageFD, &st); err != nil {
			return fmt.Errorf("stat in-place staging directory: %w", err)
		}
		if uint64(st.Dev) != liveDev || st.Ino != wf.StageIno {
			return fmt.Errorf("in-place staging directory %s was replaced", stagePath)
		}
	}
	workspace := c.initialWorkspaceRoot
	if err := verifyInPlaceDirs(workspaceFD, stageFD, workspace, stagePath); err != nil {
		return err
	}
	txInStage, err := inPlaceTxPresent(stageFD, liveDev, wf.TxIno, wf.Token)
	if err != nil {
		return err
	}
	txInWorkspace, err := inPlaceTxPresent(workspaceFD, liveDev, wf.TxIno, wf.Token)
	if err != nil {
		return err
	}
	if !txInStage && !txInWorkspace {
		// Recovery after `.highbay-init-tx` was already unlinked and staging
		// was removed: every starter entry and `.git/highbay-workspace-id`
		// must verify in workspaceFD before writing finalized workspace.json.
		if stageFD >= 0 {
			return fmt.Errorf("in-place transaction marker %q is missing while staging %s still exists", inPlaceTxFile, stagePath)
		}
		if err := checkInPlaceWorkspaceNames(workspaceFD, workspace, wf.Entries, false); err != nil {
			return err
		}
		if err := verifyInPlaceEntries(workspaceFD, liveDev, wf.Entries); err != nil {
			return err
		}
		if ok, err := workspaceGitIDPresent(workspaceFD, liveDev, wf.Token); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("in-place workspace %s is missing .git/%s", workspace, workspaceGitIDFile)
		}
		// Ensure the earlier `.highbay-init-tx` unlink is durable on disk
		// before writing finalized workspace.json so a crash cannot resurrect
		// the marker beside a finalized record.
		if err := unix.Fsync(workspaceFD); err != nil {
			return fmt.Errorf("sync in-place workspace before finalization: %w", err)
		}
		return c.writeWorkspaceRecord(workspaceFile{
			Dir:      wf.Dir,
			VolumeID: liveVolID,
			Token:    wf.Token,
			InPlace:  true,
			WSDev:    liveDev,
			WSIno:    wf.WSIno,
		})
	}
	if txInStage && txInWorkspace {
		return fmt.Errorf("in-place transaction marker %q exists in both staging and workspace", inPlaceTxFile)
	}
	if txInStage {
		if err := checkInPlaceWorkspaceNames(workspaceFD, workspace, wf.Entries, false); err != nil {
			return err
		}
		if err := checkInPlaceStageNames(stageFD, stagePath, wf.Entries, true); err != nil {
			return err
		}
		// Move the random transaction marker into workspaceFD before any
		// starter entry so partial recovery can prove this directory is the
		// exact transaction incarnation even if the OS reuses inodes.
		if err := renameat.NoReplace(stageFD, inPlaceTxFile, workspaceFD, inPlaceTxFile); err != nil {
			return fmt.Errorf("publish in-place transaction marker %q: %w", inPlaceTxFile, err)
		}
		if err := errors.Join(unix.Fsync(workspaceFD), unix.Fsync(stageFD)); err != nil {
			return fmt.Errorf("sync in-place transaction marker %q: %w", inPlaceTxFile, err)
		}
	}
	if err := checkInPlaceWorkspaceNames(workspaceFD, workspace, wf.Entries, true); err != nil {
		return err
	}
	if stageFD >= 0 {
		if err := checkInPlaceStageNames(stageFD, stagePath, wf.Entries, false); err != nil {
			return err
		}
	}

	// Verify the exact staged/published partition for every manifest entry
	// before moving any file so a missing or foreign entry fails closed
	// without partial publication.
	for _, entry := range wf.Entries {
		staged, err := inPlaceEntryPresent(stageFD, liveDev, entry)
		if err != nil {
			return err
		}
		published, err := inPlaceEntryPresent(workspaceFD, liveDev, entry)
		if err != nil {
			return err
		}
		if staged == published {
			return fmt.Errorf("in-place entry %q must exist in exactly one of staging and the workspace", entry.Name)
		}
	}

	// A replay of an already published Git directory must find the complete
	// starter and durable `.git/highbay-workspace-id` before moving anything
	// else. When `.git` is still staged, verify its marker in staging first so
	// a tampered or missing marker fails closed before any entry moves.
	git := wf.Entries[len(wf.Entries)-1]
	gitPublished, err := inPlaceEntryPresent(workspaceFD, liveDev, git)
	if err != nil {
		return err
	}
	if gitPublished {
		if err := verifyInPlaceEntries(workspaceFD, liveDev, wf.Entries); err != nil {
			return err
		}
		if ok, err := workspaceGitIDPresent(workspaceFD, liveDev, wf.Token); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("in-place workspace %s is missing .git/%s", workspace, workspaceGitIDFile)
		}
	} else if ok, err := workspaceGitIDPresent(stageFD, liveDev, wf.Token); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("in-place staging directory %s is missing .git/%s", stagePath, workspaceGitIDFile)
	}
	for i, entry := range wf.Entries {
		if err := verifyInPlaceDirs(workspaceFD, stageFD, workspace, stagePath); err != nil {
			return err
		}
		staged, err := inPlaceEntryPresent(stageFD, liveDev, entry)
		if err != nil {
			return err
		}
		published, err := inPlaceEntryPresent(workspaceFD, liveDev, entry)
		if err != nil {
			return err
		}
		if staged == published {
			return fmt.Errorf("in-place entry %q must exist in exactly one of staging and the workspace", entry.Name)
		}
		if published {
			continue
		}
		if entry.Name == ".git" {
			// Make all preceding moves durable before exposing the Git
			// repository that makes this folder discoverable as a project.
			if err := checkInPlaceWorkspaceNames(workspaceFD, workspace, wf.Entries, true); err != nil {
				return err
			}
			if err := checkInPlaceStageNames(stageFD, stagePath, wf.Entries[i:], false); err != nil {
				return err
			}
			if err := verifyInPlaceEntries(workspaceFD, liveDev, wf.Entries[:i]); err != nil {
				return err
			}
			if err := errors.Join(unix.Fsync(workspaceFD), unix.Fsync(stageFD)); err != nil {
				return fmt.Errorf("sync in-place entries before publishing .git: %w", err)
			}
		}
		if err := renameat.NoReplace(stageFD, entry.Name, workspaceFD, entry.Name); err != nil {
			return fmt.Errorf("publish in-place entry %q: %w", entry.Name, err)
		}
		if c.initStepHook != nil {
			c.initStepHook("after_in_place_move")
		}
	}
	if err := errors.Join(unix.Fsync(workspaceFD), syncInPlaceDir(stageFD)); err != nil {
		return fmt.Errorf("sync published in-place workspace: %w", err)
	}
	if c.initStepHook != nil {
		c.initStepHook("after_rename")
	}
	if err := verifyInPlaceDirs(workspaceFD, stageFD, workspace, stagePath); err != nil {
		return err
	}
	if err := checkInPlaceWorkspaceNames(workspaceFD, workspace, wf.Entries, true); err != nil {
		return err
	}
	if err := verifyInPlaceEntries(workspaceFD, liveDev, wf.Entries); err != nil {
		return err
	}
	if ok, err := workspaceGitIDPresent(workspaceFD, liveDev, wf.Token); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("in-place workspace %s is missing .git/%s after publication", workspace, workspaceGitIDFile)
	}

	// Remove only the verified empty staging directory. An unexpected
	// remaining entry makes removal fail instead of deleting that entry.
	if stageFD >= 0 {
		if err := unix.Unlinkat(stageParentFD, wf.Staging, unix.AT_REMOVEDIR); err != nil {
			return fmt.Errorf("remove empty in-place staging directory: %w", err)
		}
	}
	if err := syncInPlaceDir(stageParentFD); err != nil {
		return fmt.Errorf("sync in-place staging parent: %w", err)
	}
	if c.initStepHook != nil {
		c.initStepHook("after_in_place_stage_removal")
	}
	// Now that `.git/highbay-workspace-id` is durably verified in workspaceFD
	// and staging is gone, remove temporary `.highbay-init-tx` BEFORE writing
	// finalized workspace.json so a finalized workspace can never retain an
	// untracked working-tree marker file.
	if err := unlinkInPlaceTxFile(workspaceFD, liveDev, wf.TxIno, wf.Token); err != nil {
		return err
	}
	if c.initStepHook != nil {
		c.initStepHook("after_in_place_tx_unlink")
	}
	return c.writeWorkspaceRecord(workspaceFile{
		Dir:      wf.Dir,
		VolumeID: liveVolID,
		Token:    wf.Token,
		InPlace:  true,
		WSDev:    liveDev,
		WSIno:    wf.WSIno,
	})
}

// validateInPlaceWorkspaceRecord validates the schema and the binding to the
// workspace volume and inode observed on the live open workspace descriptor. A
// finalized record drops the manifest so normal project edits need not preserve
// starter entry identities. On filesystems with a durable volume ID (such as
// Darwin APFS), exact volume ID equality survives st_dev reassignment across
// reboots while rejecting any different volume that happens to share an inode;
// on other filesystems strict st_dev equality applies.
func (c *ControlPlane) validateInPlaceWorkspaceRecord(wf workspaceFile, liveVolID string) error {
	if wf.Dir != "." || wf.Dev != 0 || wf.Ino != 0 {
		return errors.New("in-place workspace.json has child publication fields")
	}
	if wf.WSDev == 0 || wf.WSIno == 0 {
		return errors.New("in-place workspace.json is missing non-zero workspace identity")
	}
	if !validVolumeID(wf.VolumeID) {
		return errors.New("workspace.json has an invalid volume_id")
	}
	if !workspaceTokenPattern.MatchString(wf.Token) {
		return errors.New("workspace.json is missing a valid workspace token")
	}
	recPath := filepath.Join(c.cards.dir, workspaceRecordFile)
	if wf.WSIno != c.initialWorkspaceIno {
		return workspaceReplacedError(c.initialWorkspaceRoot, recPath)
	}
	if !samePersistedVolume(wf.WSDev, wf.VolumeID, c.initialWorkspaceDev, liveVolID) {
		return workspaceVolumeMismatchError(c.initialWorkspaceRoot, recPath)
	}
	if p := wf.ExistingStarter; p != nil {
		if wf.Staging != "" || p.GitIno == 0 || !strings.HasPrefix(p.Branch, "refs/heads/") ||
			(p.Base != "" && !commitIDPattern.MatchString(p.Base)) ||
			!commitIDPattern.MatchString(p.Commit) || p.Base == p.Commit {
			return errors.New("workspace.json has invalid existing Git publication fields")
		}
	}
	if wf.Staging == "" {
		if wf.StageDev != 0 || wf.StageIno != 0 || wf.TxIno != 0 || len(wf.Entries) != 0 {
			return errors.New("finalized in-place workspace.json has pending publication fields")
		}
		return nil
	}
	if wf.StageDev != wf.WSDev || wf.StageIno == 0 || wf.StageIno == wf.WSIno {
		return errors.New("in-place workspace.json has an invalid staging identity")
	}
	if wf.TxIno == 0 || wf.TxIno == wf.WSIno || wf.TxIno == wf.StageIno {
		return errors.New("in-place workspace.json is missing valid transaction marker identity")
	}
	seen := make(map[string]bool, len(wf.Entries))
	for i, entry := range wf.Entries {
		name := entry.Name
		if name == "" || name == "." || name == ".." || name == inPlaceTxFile ||
			strings.ContainsAny(name, "/\\\x00") || seen[name] ||
			entry.Ino == 0 || entry.Ino == wf.TxIno || (entry.Type != unix.S_IFDIR && entry.Type != unix.S_IFREG) {
			return fmt.Errorf("invalid in-place manifest entry %q in workspace.json", name)
		}
		if name == ".git" && (i != len(wf.Entries)-1 || entry.Type != unix.S_IFDIR) {
			return errors.New("in-place manifest must publish a .git directory last")
		}
		seen[name] = true
	}
	if !seen[".git"] {
		return errors.New("in-place manifest is missing its staged .git directory")
	}
	return nil
}

// checkInPlaceWorkspaceNames leaves unrelated entries and symlinks alone
// and rejects project markers. During recovery the manifest may name
// starter entries already moved, whose identity is checked before any move.
// When allowTxFile is true, the transaction marker `.highbay-init-tx` is
// permitted because its inode and token are verified separately.
func checkInPlaceWorkspaceNames(workspaceFD int, workspace string, manifest []workspaceEntry, allowTxFile bool) error {
	// Look up literal markers through the bound directory so case aliases
	// are refused on volumes that treat them as the same entry.
	for _, name := range slices.Concat(projectMarkerNames, inPlaceReservedNames) {
		if slices.ContainsFunc(manifest, func(e workspaceEntry) bool { return e.Name == name }) {
			continue
		}
		var st unix.Stat_t
		err := unix.Fstatat(workspaceFD, name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err == nil {
			return genhighbay.MakeConflict(fmt.Errorf(
				"directory %s already contains project entry %q; in-place initialization would conflict", workspace, name,
			))
		}
		if !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("check in-place workspace %s for %q: %w", workspace, name, err)
		}
	}
	entries, err := readDirEntriesFD(workspaceFD, workspace, -1)
	if err != nil {
		return fmt.Errorf("read in-place workspace %s: %w", workspace, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if allowTxFile && name == inPlaceTxFile {
			continue
		}
		if slices.ContainsFunc(manifest, func(e workspaceEntry) bool { return e.Name == name }) {
			continue
		}
		folded := strings.ToLower(name)
		if strings.HasPrefix(folded, ".highbay") || strings.HasSuffix(folded, ".go") {
			return genhighbay.MakeConflict(fmt.Errorf("directory %s already contains project entry %q; in-place initialization would conflict", workspace, name))
		}
	}
	return nil
}

// checkInPlaceStageNames rejects entries outside the prepared manifest (plus
// `.highbay-init-tx` when allowTxFile is true). Reading one entry beyond the
// allowed count suffices to detect any unexpected extra entry.
func checkInPlaceStageNames(dirFD int, dir string, manifest []workspaceEntry, allowTxFile bool) error {
	limit := len(manifest) + 1
	if allowTxFile {
		limit++
	}
	entries, err := readDirEntriesFD(dirFD, dir, limit)
	if err != nil {
		return fmt.Errorf("read in-place directory %s: %w", dir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if allowTxFile && name == inPlaceTxFile {
			continue
		}
		if slices.ContainsFunc(manifest, func(e workspaceEntry) bool { return e.Name == name }) {
			continue
		}
		return genhighbay.MakeConflict(fmt.Errorf("directory %s already contains %q; in-place initialization would conflict", dir, name))
	}
	return nil
}

// createInPlaceTxFile creates a regular 0600 `.highbay-init-tx` file inside
// stageFD containing token, fsyncs both the file and stageFD, and returns its
// inode number.
func createInPlaceTxFile(stageFD int, expectedDev uint64, token string) (uint64, error) {
	fd, err := unix.Openat(stageFD, inPlaceTxFile, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return 0, fmt.Errorf("create in-place transaction marker %q: %w", inPlaceTxFile, err)
	}
	f := os.NewFile(uintptr(fd), inPlaceTxFile)
	_, writeErr := io.WriteString(f, token)
	var syncErr error
	if writeErr == nil {
		syncErr = f.Sync()
	}
	var st unix.Stat_t
	var statErr error
	if writeErr == nil && syncErr == nil {
		statErr = unix.Fstat(int(f.Fd()), &st)
	}
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, statErr, closeErr); err != nil {
		return 0, fmt.Errorf("write in-place transaction marker %q: %w", inPlaceTxFile, err)
	}
	if uint64(st.Dev) != expectedDev || st.Ino == 0 {
		return 0, fmt.Errorf("in-place transaction marker %q is on another filesystem", inPlaceTxFile)
	}
	if err := unix.Fsync(stageFD); err != nil {
		return 0, fmt.Errorf("sync staging after creating %q: %w", inPlaceTxFile, err)
	}
	return st.Ino, nil
}

// inPlaceTxPresent reports whether dirFD contains a regular non-symlink
// `.highbay-init-tx` file matching (dev, txIno) whose exact contents equal
// txToken. Absence returns (false, nil); any symlink, wrong inode/type, or
// content mismatch returns an error.
func inPlaceTxPresent(dirFD int, dev, txIno uint64, txToken string) (bool, error) {
	if dirFD < 0 {
		return false, nil
	}
	fd, err := unix.Openat(dirFD, inPlaceTxFile, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if errors.Is(err, unix.ELOOP) {
		return false, fmt.Errorf("in-place transaction marker %q no longer matches its recorded identity", inPlaceTxFile)
	}
	if err != nil {
		return false, fmt.Errorf("open in-place transaction marker %q: %w", inPlaceTxFile, err)
	}
	f := os.NewFile(uintptr(fd), inPlaceTxFile)
	var st unix.Stat_t
	statErr := unix.Fstat(int(f.Fd()), &st)
	var raw []byte
	var readErr error
	if statErr == nil && st.Mode&unix.S_IFMT == unix.S_IFREG &&
		uint64(st.Dev) == dev && st.Ino == txIno && st.Size == int64(len(txToken)) {
		raw, readErr = io.ReadAll(io.LimitReader(f, int64(len(txToken))+1))
	}
	closeErr := f.Close()
	if err := errors.Join(statErr, readErr, closeErr); err != nil {
		return false, fmt.Errorf("read in-place transaction marker %q: %w", inPlaceTxFile, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || uint64(st.Dev) != dev ||
		st.Ino != txIno || string(raw) != txToken {
		return false, fmt.Errorf("in-place transaction marker %q no longer matches its recorded identity", inPlaceTxFile)
	}
	return true, nil
}

// unlinkInPlaceTxFile verifies `.highbay-init-tx` inside workspaceFD still
// matches (dev, txIno, txToken) before unlinking it and fsyncing workspaceFD.
func unlinkInPlaceTxFile(workspaceFD int, dev, txIno uint64, txToken string) error {
	present, err := inPlaceTxPresent(workspaceFD, dev, txIno, txToken)
	if err != nil || !present {
		return err
	}
	if err := unix.Unlinkat(workspaceFD, inPlaceTxFile, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("remove in-place transaction marker %q: %w", inPlaceTxFile, err)
	}
	return unix.Fsync(workspaceFD)
}

// inPlaceEntryPresent treats a missing name as absent and refuses any other
// entry that does not match the manifest identity without following symlinks.
func inPlaceEntryPresent(fd int, dev uint64, entry workspaceEntry) (bool, error) {
	if fd < 0 {
		return false, nil
	}
	var st unix.Stat_t
	err := unix.Fstatat(fd, entry.Name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat in-place entry %q: %w", entry.Name, err)
	}
	if uint64(st.Dev) != dev || st.Ino != entry.Ino || uint32(st.Mode)&unix.S_IFMT != entry.Type {
		return false, fmt.Errorf("in-place entry %q no longer matches its recorded identity", entry.Name)
	}
	return true, nil
}

// allInPlaceEntriesStaged reports whether every manifest entry still exists in
// stageFD with its exact recorded device, inode, and file type. Any mismatched
// entry at a manifest name returns an error.
func allInPlaceEntriesStaged(stageFD int, dev uint64, entries []workspaceEntry) (bool, error) {
	for _, entry := range entries {
		staged, err := inPlaceEntryPresent(stageFD, dev, entry)
		if err != nil {
			return false, err
		}
		if !staged {
			return false, nil
		}
	}
	return true, nil
}

// verifyInPlaceEntries ensures the published entries still match the
// manifest, including those already present at the start of replay.
func verifyInPlaceEntries(workspaceFD int, dev uint64, entries []workspaceEntry) error {
	for _, entry := range entries {
		found, err := inPlaceEntryPresent(workspaceFD, dev, entry)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("in-place workspace is missing published entry %q", entry.Name)
		}
	}
	return nil
}

// verifyInPlaceDirs refuses to publish to or from a renamed or replaced
// directory. FDPath checks the path against its open descriptor identity.
func verifyInPlaceDirs(workspaceFD, stageFD int, workspace, stage string) error {
	if path, err := abspath.FDPath(workspaceFD); err != nil || path != workspace {
		return fmt.Errorf("in-place workspace directory %s was moved or replaced", workspace)
	}
	if stageFD >= 0 {
		if path, err := abspath.FDPath(stageFD); err != nil || path != stage {
			return fmt.Errorf("in-place staging directory %s was moved or replaced", stage)
		}
	}
	return nil
}

// syncInPlaceDir syncs a directory when it is still present during recovery.
func syncInPlaceDir(fd int) error {
	if fd < 0 {
		return nil
	}
	return unix.Fsync(fd)
}
