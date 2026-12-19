// This file picks where a native check runs and recovers its private files.
package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/abspath"
)

// checkScratchRecord identifies a directory created before staging. The
// owner derives its parent and name independently when it cleans the check.
type checkScratchRecord struct {
	// Location chooses the account home or the system temporary folder.
	Location string `json:"location"`
	// Device is the device shared by the parent and the new directory.
	Device uint64 `json:"device"`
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

// prepareScratch selects a short physical path on the data volume. If
// neither parent can provide it, the check can still run from its own data
// directory. The fallback keeps the existing socket support in start.
func (op *checkOperation) prepareScratch(lock *os.File, grant string) error {
	if grant != "" {
		if _, err := shortCheckSystemRoot(grant); err != nil {
			return err
		}
	}
	var data unix.Stat_t
	if err := unix.Fstat(int(lock.Fd()), &data); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(op.dir)); err != nil {
		return fmt.Errorf("save the check operation directory: %w", err)
	}
	for _, location := range []string{"system", "home"} {
		parent, err := checkScratchParent(location)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		leaf := checkScratchLeaf(op.id)
		dir := filepath.Join(parent, leaf)
		if len(filepath.Join(dir, "tmp")) > checkTempPathBudget || strings.ContainsAny(dir, " \t\n\r") {
			continue
		}
		if grant != "" {
			inside, err := abspath.Within(grant, dir)
			if err != nil {
				return err
			}
			if inside {
				continue
			}
		}
		fd, err := unix.Open(parent, openDirFlags, 0)
		if err != nil {
			return err
		}
		scratch, createErr := claimCheckScratch(int(lock.Fd()), fd, uint64(data.Dev), location, op.id)
		closeErr := unix.Close(fd)
		if err := errors.Join(createErr, closeErr); err != nil {
			return fmt.Errorf("prepare check execution files: %w", err)
		}
		if scratch {
			op.scratchDir = dir
			return nil
		}
	}
	return nil
}

// checkScratchParent uses paths the project and its evidence cannot choose.
// Resolving links here makes the path passed to native commands physical.
func checkScratchParent(location string) (string, error) {
	switch location {
	case "home":
		account, err := user.Current()
		if err != nil {
			return "", fmt.Errorf("look up the check operator's home: %w", err)
		}
		return abspath.Eval(account.HomeDir)
	case "system":
		return abspath.Eval(tempLinkRoot)
	default:
		return "", fmt.Errorf("unknown check execution location %q", location)
	}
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
	operationFD, parentFD int, dataDev uint64, location, id string,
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
		Location: location, Device: uint64(parent.Dev), ParentInode: parent.Ino, Inode: dir.Ino,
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
	parent, err := checkScratchParent(record.Location)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	parentFD, err := unix.Open(parent, openDirFlags, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(parentFD)) }()
	var st unix.Stat_t
	leaf := checkScratchLeaf(id)
	err = unix.Fstatat(parentFD, leaf, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := unix.Fstat(parentFD, &st); err != nil {
		return err
	}
	if uint64(st.Dev) != record.Device || st.Ino != record.ParentInode {
		return fmt.Errorf("the check execution parent %s has changed; inspect the original volume before retrying cleanup", parent)
	}
	fd, err := unix.Openat(parentFD, leaf, openDirFlags, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()
	if err := verifyCheckScratch(fd, record); err != nil {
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
	if err := errors.Join(verifyCheckScratch(int(rootFile.Fd()), record), rootFile.Close()); err != nil {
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
	if uint64(st.Dev) != record.Device || st.Ino != record.Inode || !ownedCheckScratch(st) {
		return errors.New("the check execution directory was replaced during cleanup")
	}
	if err := unix.Unlinkat(fd, checkScratchOwner, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return unix.Unlinkat(parentFD, leaf, unix.AT_REMOVEDIR)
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
	if err := verifyCheckScratch(scratchFD, record); err != nil {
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
func verifyCheckScratch(fd int, record checkScratchRecord) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if uint64(st.Dev) != record.Device || st.Ino != record.Inode || !ownedCheckScratch(st) {
		return errors.New("the check execution directory no longer matches its receipt")
	}
	return nil
}
