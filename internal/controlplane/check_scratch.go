// This file picks where a native check runs and recovers its private files.
package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/abspath"
)

// checkScratchRecord identifies a directory created before staging. The
// owner derives its parent and name independently when it cleans the check.
type checkScratchRecord struct {
	// Device is the device shared by the parent and the new directory.
	Device uint64 `json:"device"`
	// VolumeID lets a verified APFS volume survive a changed device number.
	VolumeID string `json:"volume_id,omitempty"`
	// ParentInode identifies the independently resolved parent.
	ParentInode uint64 `json:"parent_inode"`
	// Inode identifies the directory created exclusively for this check.
	Inode uint64 `json:"inode"`
}

const (
	// checkScratchFile keeps ownership of scratch beside the durable lock.
	checkScratchFile = "execution.json"
	// checkScratchOwner binds the abbreviated directory name to the full ID.
	checkScratchOwner = ".operation"
	// checkTempPathBudget is the approximate byte budget of the former
	// short link. It leaves room for a test's subdirectory and socket names.
	checkTempPathBudget = 35
)

// prepareScratch selects a short physical path under the system temporary
// folder on the data volume. A check that runs from its operation directory
// can still use the short socket path supplied by start.
func (op *checkOperation) prepareScratch(lock *os.File, grant string) error {
	parent, err := shortCheckSystemRoot(grant)
	if err != nil {
		return err
	}
	dir := filepath.Join(parent, checkScratchLeaf(op.id))
	if len(filepath.Join(dir, "tmp")) > checkTempPathBudget || strings.ContainsAny(dir, " \t\n\r") {
		return nil
	}
	fd, err := unix.Open(parent, openDirFlags, 0)
	if err != nil {
		return err
	}
	var data unix.Stat_t
	if err := unix.Fstat(int(lock.Fd()), &data); err != nil {
		return errors.Join(err, unix.Close(fd))
	}
	if err := syncDir(filepath.Dir(op.dir)); err != nil {
		return errors.Join(fmt.Errorf("save the check operation directory: %w", err), unix.Close(fd))
	}
	scratch, err := claimCheckScratch(int(lock.Fd()), fd, uint64(data.Dev), op.id)
	if err := errors.Join(err, unix.Close(fd)); err != nil {
		return fmt.Errorf("prepare check execution files: %w", err)
	}
	if scratch {
		op.scratchDir = dir
	}
	return nil
}

// checkScratchLeaf is derived from the operation ID to fit Unix socket paths.
// A collision is reported by mkdir, which never claims an existing name.
func checkScratchLeaf(id string) string {
	return ".hb-" + id[:12]
}

// claimCheckScratch refuses a different volume or noexec mount without
// writing there. Once allocated, the receipt becomes durable before anyone
// is given this directory to copy source into.
func claimCheckScratch(
	operationFD, parentFD int, dataDev uint64, id string,
) (bool, error) {
	var parent unix.Stat_t
	if err := unix.Fstat(parentFD, &parent); err != nil {
		return false, err
	}
	if uint64(parent.Dev) != dataDev {
		return false, nil
	}
	executable, err := checkMountExecutable(parentFD)
	if err != nil || !executable {
		return false, err
	}
	volumeID, err := volumeIDForFD(parentFD)
	if err != nil {
		return false, err
	}
	leaf := checkScratchLeaf(id)
	if err := unix.Mkdirat(parentFD, leaf, 0o700); err != nil {
		return false, err
	}
	fd, err := unix.Openat(parentFD, leaf, openDirFlags, 0)
	if err != nil {
		return false, err
	}
	defer unix.Close(fd)
	var dir unix.Stat_t
	if err := unix.Fstat(fd, &dir); err != nil {
		return false, err
	}
	if !ownedCheckScratch(dir) {
		return false, errors.New("new check execution directory is not private")
	}
	if _, err := writeAtomic(fd, checkScratchOwner, []byte(id), true); err != nil {
		return false, errors.Join(err, unix.Unlinkat(fd, checkScratchOwner, 0),
			unix.Unlinkat(parentFD, leaf, unix.AT_REMOVEDIR))
	}
	if err := unix.Fsync(parentFD); err != nil {
		return false, err
	}
	record := checkScratchRecord{
		Device: uint64(parent.Dev), VolumeID: volumeID, ParentInode: parent.Ino, Inode: dir.Ino,
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return false, err
	}
	recorded, err := writeAtomic(operationFD, checkScratchFile, raw, true)
	if err != nil && !recorded {
		return false, errors.Join(err, unix.Unlinkat(fd, checkScratchOwner, 0),
			unix.Unlinkat(parentFD, leaf, unix.AT_REMOVEDIR))
	}
	return err == nil, err
}

// ownedCheckScratch checks the entry without following links.
func ownedCheckScratch(st unix.Stat_t) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Mode&0o777 == 0o700 &&
		st.Uid == uint32(os.Geteuid())
}

// removeRecordedCheckScratch removes only a matching owned directory. The
// caller holds the operation lock and has confirmed no process can use it.
func removeRecordedCheckScratch(dir string, operationFD int) (retErr error) {
	raw, found, err := readAtNoFollow(operationFD, checkScratchFile)
	if err != nil || !found {
		return err
	}
	var record checkScratchRecord
	if err := decodeObject(raw, &record); err != nil {
		return err
	}
	id := filepath.Base(dir)
	if !opIDPattern.MatchString(id) {
		return fmt.Errorf("invalid check operation ID %q", id)
	}
	parent, err := abspath.Eval(tempLinkRoot)
	if err != nil {
		return fmt.Errorf("locate the system temporary directory for recovery: %w", err)
	}
	parentFD, err := unix.Open(parent, openDirFlags, 0)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(parentFD)) }()
	var st unix.Stat_t
	if err := unix.Fstat(parentFD, &st); err != nil {
		return err
	}
	liveDevice := uint64(st.Dev)
	liveVolume, err := volumeIDForFD(parentFD)
	if err != nil {
		return err
	}
	if st.Ino != record.ParentInode || !samePersistedVolume(record.Device, record.VolumeID, liveDevice, liveVolume) {
		return fmt.Errorf("the check execution parent %s has changed; inspect the original volume before retrying cleanup", parent)
	}
	leaf := checkScratchLeaf(id)
	fd, err := unix.Openat(parentFD, leaf, openDirFlags, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()
	if err := verifyCheckScratch(fd, liveDevice, record.Inode); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Join(parent, leaf))
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	rootFile, err := root.Open(".")
	if err != nil {
		return err
	}
	if err := errors.Join(verifyCheckScratch(int(rootFile.Fd()), liveDevice, record.Inode), rootFile.Close()); err != nil {
		return err
	}
	owner, found, err := readAtNoFollow(fd, checkScratchOwner)
	if err != nil {
		return err
	}
	// If cleanup was interrupted after unlinking the owner, only an empty
	// directory with the recorded identity remains safe to remove.
	if !found {
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return err
		}
		if len(entries) != 0 {
			return errors.New("the check execution directory lost its owner record")
		}
	} else if string(owner) != id {
		return errors.New("the check execution directory belongs to another operation")
	}
	// Go can leave read-only temporary directories. Restore their write
	// permission within the held root before removing its contents.
	if err := fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() && path != "." {
			return root.Chmod(path, 0o700)
		}
		return err
	}); err != nil {
		return err
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == checkScratchOwner {
			continue
		}
		if err := root.RemoveAll(entry.Name()); err != nil {
			return err
		}
	}
	if err := unix.Fstatat(parentFD, leaf, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if uint64(st.Dev) != liveDevice || st.Ino != record.Inode || !ownedCheckScratch(st) {
		return errors.New("the check execution directory was replaced during cleanup")
	}
	return removeOwnedCheckScratch(parentFD, fd, leaf, id)
}

// removeOwnedCheckScratch removes leaf, the emptied directory fd holds, once
// the caller verified it as the check's own except for its owner record.
// The record must go first, because only an empty directory can be removed.
// If the removal then fails, as when a late writer added a file, the record
// is written back through fd, so a later attempt still verifies the
// directory as this operation's instead of refusing it as one that lost its
// owner.
func removeOwnedCheckScratch(parentFD, fd int, leaf, id string) error {
	if err := unix.Unlinkat(fd, checkScratchOwner, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := unix.Unlinkat(parentFD, leaf, unix.AT_REMOVEDIR); err != nil {
		_, restoreErr := writeAtomic(fd, checkScratchOwner, []byte(id), true)
		return errors.Join(err, restoreErr)
	}
	return nil
}

// verifyCheckExecution checks the inherited handle before the helper can run.
// Without a receipt, the lock and execution handles must name the same folder.
func verifyCheckExecution(operationFD, scratchFD int, operationID string) error {
	raw, found, err := readAtNoFollow(operationFD, checkScratchFile)
	if err != nil {
		return err
	}
	if !found {
		var operation, scratch unix.Stat_t
		if err := errors.Join(unix.Fstat(operationFD, &operation), unix.Fstat(scratchFD, &scratch)); err != nil {
			return err
		}
		if operation.Dev != scratch.Dev || operation.Ino != scratch.Ino {
			return errors.New("the check helper has no receipt for its execution directory")
		}
		return nil
	}
	var record checkScratchRecord
	if err := decodeObject(raw, &record); err != nil {
		return err
	}
	if err := verifyCheckScratch(scratchFD, record.Device, record.Inode); err != nil {
		return err
	}
	owner, found, err := readAtNoFollow(scratchFD, checkScratchOwner)
	if err != nil {
		return err
	}
	if !found || string(owner) != operationID {
		return errors.New("the check execution directory belongs to another operation")
	}
	return nil
}

// verifyCheckScratch compares an open directory with the receipt.
func verifyCheckScratch(fd int, device, inode uint64) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if uint64(st.Dev) != device || st.Ino != inode || !ownedCheckScratch(st) {
		return errors.New("the check execution directory no longer matches its receipt")
	}
	return nil
}
