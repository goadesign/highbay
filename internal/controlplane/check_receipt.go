// This file keeps the cleanup of an exited check's files across restarts. One
// receipt file in the check's operation folder records how far that cleanup
// got, and an exited check's verdict is used only once it is complete.
package controlplane

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/renameat"
)

type (
	// checkReceipt names the one receipt file an operation folder holds.
	// The receipt moves from claimed to held or removed by renames under the
	// operation lock, so a crash leaves exactly one of them.
	checkReceipt int

	// checkCleanup is what an exited check's files allow for its verdict.
	checkCleanup int

	// checkFilesKept reports an exited check whose Go commands stopped but
	// whose files Highbay has not verified are removed. Its verdict waits:
	// startCheckHelper returns it in place of the helper's answer, and the
	// baseline saves that answer as cleanup_pending or cleanup_unverified.
	// Every other caller handles it as the error it was before: the helper's
	// own error when it had one, otherwise the files it could not remove.
	checkFilesKept struct {
		// opID is the check's operation ID.
		opID string
		// result is the helper's answer when cause is nil.
		result checkHelperResult
		// cause is why the check has no answer: the helper's error, or why
		// the helper ended without a result.
		cause error
		// cleanup is checkFilesPending or checkFilesUnverified.
		cleanup checkCleanup
		// detail says why the removal was not verified. It can name the
		// check's folder, so it goes on the trace and never to rest.
		detail error
	}

	// CheckOperations is what recovery found in a project's check operation
	// folders after it removed the files of every check whose Go commands
	// stopped. A reset shows Kept and Unconfirmed before the person confirms
	// and refuses when either differs under the lock.
	CheckOperations struct {
		// InUse reports that a check helper holds an operation, or that
		// Highbay did not confirm a check's Go commands stopped.
		InUse bool
		// Kept are the operation IDs of exited checks whose temporary folder
		// Highbay verified is still the check's own but could not remove.
		Kept []string
		// Unconfirmed are the operation IDs of exited checks whose temporary
		// files Highbay could not confirm were removed: the folder is no
		// longer at its name, another folder took the name, or the folder
		// could not be read.
		Unconfirmed []string
		// unresolved joins why each of Kept and Unconfirmed was not removed.
		// The errors can name the folders, so only the project server's
		// trace reads them.
		unresolved error
	}
)

const (
	// noCheckReceipt: the folder holds no receipt. Either the check never
	// claimed a temporary folder outside its operation folder, or its
	// cleanup is complete.
	noCheckReceipt checkReceipt = iota
	// claimedCheckReceipt: the check may still have files in the temporary
	// folder the receipt records.
	claimedCheckReceipt
	// heldCheckReceipt: the check's Go commands stopped, and Highbay has not
	// yet verified that the recorded folder is removed.
	heldCheckReceipt
	// removedCheckReceipt: no file of the check remains outside its
	// operation folder. Only the check's files inside it may remain.
	removedCheckReceipt
)

const (
	// checkFilesRemoved: every file the check left is verified removed, so
	// its verdict stands.
	checkFilesRemoved checkCleanup = iota
	// checkFilesPending: a receipt keeps the cleanup, and a retry can still
	// verify it.
	checkFilesPending
	// checkFilesUnverified: nothing can verify the cleanup anymore.
	checkFilesUnverified
)

const (
	// checkHeldFile is the receipt of a stopped check whose recorded folder
	// is not verified removed.
	checkHeldFile = "execution-held.json"
	// checkRemovedFile is the receipt of a check whose recorded folder, if
	// any, is verified removed.
	checkRemovedFile = "execution-removed.json"
)

var (
	// errCheckReceiptLost reports that the receipt of a check's temporary
	// folder disappeared while the check ran, so nothing can identify the
	// folder.
	errCheckReceiptLost = errors.New("the receipt naming the check's temporary folder is missing")

	// checkReceiptFiles names each receipt's file.
	checkReceiptFiles = [...]string{
		claimedCheckReceipt: checkScratchFile, heldCheckReceipt: checkHeldFile, removedCheckReceipt: checkRemovedFile,
	}

	// checkOutputFiles are the files of an operation folder that stay after
	// its scratch is removed: the check's output and evidence.
	checkOutputFiles = []string{
		outputFile, outputMetaFile, repositoryDiffFile, serviceImportsFile, importReportFile,
		baselineTestFailuresFile, baselineSourceFile,
	}
)

// RecoverCheckOperations recovers registered idle scratch in the project
// whose cards folder is cardsDir and reports what may still use it or leave
// files behind. Its caller keeps operation admission closed while acting on
// the result. Recovery keeps every receipt that proves an exited check's
// cleanup, because only the project server knows whether a saved check still
// needs it.
func RecoverCheckOperations(cardsDir string) (CheckOperations, error) {
	return recoverCheckOperations(cardsDir, func(string) bool { return false })
}

// Error states why the check's answer was not used.
func (k *checkFilesKept) Error() string {
	if k.cause != nil {
		return k.cause.Error()
	}
	return fmt.Sprintf("check %s could not remove its files: %v", k.opID, k.detail)
}

// Unwrap returns the helper's own error, so callers keep reading its service
// error name and flags.
func (k *checkFilesKept) Unwrap() error {
	return k.cause
}

// recoverCheckOperations runs recovery in every operation folder of cardsDir.
// prune reports operations whose removed receipt no saved check refers to;
// recovery deletes such a receipt once the check's own files are gone.
func recoverCheckOperations(cardsDir string, prune func(opID string) bool) (CheckOperations, error) {
	var found CheckOperations
	work := filepath.Join(cardsDir, checkWorkFolder)
	entries, err := os.ReadDir(work)
	if errors.Is(err, os.ErrNotExist) {
		return found, nil
	}
	if err != nil {
		return found, err
	}
	var recoveryErr error
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || !opIDPattern.MatchString(id) {
			continue
		}
		state, left, err := recoverCheckOperation(filepath.Join(work, id), prune(id))
		found.InUse = found.InUse || state != checkOperationIdle
		switch left {
		case scratchKept:
			found.Kept = append(found.Kept, id)
		case scratchUnknown, scratchNameEmpty:
			found.Unconfirmed = append(found.Unconfirmed, id)
		}
		switch {
		case left != scratchRemoved:
			found.unresolved = errors.Join(found.unresolved, fmt.Errorf("check %s keeps its files: %w", id,
				cmp.Or(err, recordedScratchError(left))))
		case err != nil:
			recoveryErr = errors.Join(recoveryErr, fmt.Errorf("recover check %s: %w", id, err))
		}
	}
	return found, recoveryErr
}

// recoverCheckOperation recovers one operation folder under its lock. A
// claimed receipt is recovered as before receipts had phases: its folder is
// removed once verified and the receipt is deleted. A held receipt's folder
// is removed once verified, and the receipt becomes removed; otherwise left
// says what Highbay established about the folder and err why, which keeps
// the folder's cleanup without stopping the caller. A removed receipt is
// deleted only for prune, with the files the check left in its operation
// folder.
func recoverCheckOperation(dir string, prune bool) (checkOperationState, recordedScratch, error) {
	lock, held, err := lockCheckOperation(dir)
	switch {
	case held:
		return checkOperationHeld, scratchRemoved, err
	case lock == nil && err == nil:
		return checkOperationIdle, scratchRemoved, nil
	case lock == nil:
		return checkOperationUnconfirmed, scratchRemoved, err
	}
	state, left, err := recoverLockedOperation(lock, prune)
	return state, left, errors.Join(err, releaseCheckLock(lock))
}

// recoverLockedOperation is recoverCheckOperation for the held lock.
func recoverLockedOperation(lock *os.File, prune bool) (checkOperationState, recordedScratch, error) {
	if active, err := activeCheckEvidence(lock); active || err != nil {
		return checkOperationUnconfirmed, scratchRemoved, err
	}
	receipt, record, err := readCheckReceipt(int(lock.Fd()))
	if err != nil {
		return checkOperationIdle, scratchRemoved, err
	}
	switch receipt {
	case claimedCheckReceipt:
		_, err := removeOperationScratch(lock)
		return checkOperationIdle, scratchRemoved, err
	case heldCheckReceipt:
		left, err := removeRecordedCheckScratch(lock.Name(), record)
		if left != scratchRemoved {
			return checkOperationIdle, left, err
		}
		return checkOperationIdle, scratchRemoved, moveCheckReceipt(lock, heldCheckReceipt, removedCheckReceipt)
	case removedCheckReceipt:
		if !prune {
			return checkOperationIdle, scratchRemoved, nil
		}
		if err := removeLocalCheckFiles(lock); err != nil {
			return checkOperationIdle, scratchRemoved, err
		}
		return checkOperationIdle, scratchRemoved, deleteCheckReceipt(lock, removedCheckReceipt)
	}
	return checkOperationIdle, scratchRemoved, nil
}

// settleExitedCheck finishes the files of the check whose helper just exited,
// under the operation lock the server kept, and reports what they allow for
// its verdict. external reports that the server claimed a temporary folder
// outside the operation folder for this check; without one, removing the
// check's files inside the operation folder is complete cleanup. inUse
// reports that the check's Go commands may still be running, as recovery
// reports for readCheckOperation, and then nothing is removed. A cleanup Highbay could
// not verify keeps a held receipt where it can, and err says why it was not
// verified; for a verified cleanup err holds only failures that change
// nothing, such as deleting the finished receipt.
func settleExitedCheck(lock *os.File, external bool) (inUse bool, cleanup checkCleanup, err error) {
	if active, err := activeCheckEvidence(lock); active || err != nil {
		return active, checkFilesUnverified, err
	}
	receipt, record, err := readCheckReceipt(int(lock.Fd()))
	if err != nil {
		return false, checkFilesUnverified, err
	}
	switch {
	case receipt == noCheckReceipt && external:
		return false, checkFilesUnverified, errors.Join(errCheckReceiptLost, removeLocalCheckFiles(lock))
	case receipt == heldCheckReceipt:
		return false, checkFilesUnverified, errors.New("the check already holds a cleanup receipt")
	case receipt == claimedCheckReceipt:
		left, err := removeRecordedCheckScratch(lock.Name(), record)
		if left != scratchRemoved {
			cleanup, holdErr := holdExitedCheck(lock, left)
			return false, cleanup, errors.Join(err, recordedScratchError(left), holdErr)
		}
	}
	// No file of the check remains outside its operation folder.
	if err := removeLocalCheckFiles(lock); err != nil {
		switch receipt {
		case noCheckReceipt:
			_, writeErr := writeAtomic(int(lock.Fd()), checkRemovedFile, []byte("{}"), true)
			if writeErr != nil {
				return false, checkFilesUnverified, errors.Join(err, writeErr)
			}
		case claimedCheckReceipt:
			if moveErr := moveCheckReceipt(lock, claimedCheckReceipt, removedCheckReceipt); moveErr != nil {
				return false, checkFilesUnverified, errors.Join(err, moveErr)
			}
		}
		return false, checkFilesPending, err
	}
	if receipt == noCheckReceipt {
		return false, checkFilesRemoved, nil
	}
	return false, checkFilesRemoved, deleteCheckReceipt(lock, receipt)
}

// settleHeldCheck retries the cleanup a held or removed receipt keeps for
// the check that holds lock, whose verdict a saved hold waits on. cleanup is
// checkFilesRemoved once every file of the check is verified removed; the
// caller then saves the verdict and deletes the receipt (deleteSettledReceipt).
// For checkFilesRemoved, err holds only a failure that changes nothing.
// It is checkFilesPending while a later retry can still verify them, with
// left saying what Highbay established and err why, and checkFilesUnverified
// once nothing can: the receipt is missing or unreadable, or nothing is at
// the folder's name.
func settleHeldCheck(lock *os.File) (cleanup checkCleanup, left recordedScratch, err error) {
	if active, err := activeCheckEvidence(lock); active || err != nil {
		return checkFilesPending, scratchUnknown, errors.Join(err, errors.New("the check's folder says its Go commands may run"))
	}
	receipt, record, err := readCheckReceipt(int(lock.Fd()))
	if err != nil {
		return checkFilesUnverified, scratchUnknown, err
	}
	var moveErr error
	switch receipt {
	case heldCheckReceipt:
		left, removeErr := removeRecordedCheckScratch(lock.Name(), record)
		switch left {
		case scratchNameEmpty:
			return checkFilesUnverified, left, recordedScratchError(left)
		case scratchKept, scratchUnknown:
			return checkFilesPending, left, removeErr
		}
		// The removal is verified now. A held receipt the rename could not
		// move is deleted as the settled one, and the failure changes
		// nothing for the verdict.
		moveErr = moveCheckReceipt(lock, heldCheckReceipt, removedCheckReceipt)
	case removedCheckReceipt:
	default:
		return checkFilesUnverified, scratchUnknown, errCheckReceiptLost
	}
	if walkErr := removeLocalCheckFiles(lock); walkErr != nil {
		return checkFilesPending, scratchKept, walkErr
	}
	return checkFilesRemoved, scratchRemoved, moveErr
}

// deleteSettledReceipt deletes the held or removed receipt of the check
// that holds lock once its verdict is saved.
func deleteSettledReceipt(lock *os.File) error {
	receipt, _, err := readCheckReceipt(int(lock.Fd()))
	if err != nil || receipt == noCheckReceipt {
		return err
	}
	return deleteCheckReceipt(lock, receipt)
}

// holdExitedCheck keeps the cleanup of an exited check whose recorded folder
// left reports was not removed: the claimed receipt becomes held, and the
// check's other files in its operation folder are removed. Only a folder
// still at its name can be verified later. err joins the failures, which a
// later attempt retries.
func holdExitedCheck(lock *os.File, left recordedScratch) (checkCleanup, error) {
	if err := moveCheckReceipt(lock, claimedCheckReceipt, heldCheckReceipt); err != nil {
		return checkFilesUnverified, err
	}
	err := removeLocalCheckFiles(lock)
	if left == scratchNameEmpty {
		return checkFilesUnverified, err
	}
	return checkFilesPending, err
}

// recordedScratchError describes a recorded folder that was not removed
// without an error of its own.
func recordedScratchError(left recordedScratch) error {
	if left == scratchNameEmpty {
		return errors.New("the check execution directory is no longer at its name")
	}
	return nil
}

// releaseCheckFiles removes the files of the check that holds lock, for its
// helper once the check's Go commands stopped. It removes the recorded
// temporary folder only once verified, and then the receipt becomes removed.
// Every receipt stays for the project server, which decides at the helper's
// exit whether the check's verdict stands; see settleExitedCheck. removed
// reports that this call verified and removed the recorded folder. A folder
// no longer at its name keeps its claimed receipt and is no error here.
func releaseCheckFiles(lock *os.File) (removed bool, err error) {
	// A folder that no longer sits at its name keeps every file, its marker
	// included: commands may still use whatever took the name.
	if err := verifyCheckEvidenceName(lock); err != nil {
		return false, err
	}
	fd := int(lock.Fd())
	// All callers have either stopped their command groups or established
	// that none can be running. A crash during removal can now be recovered.
	if err := unix.Unlinkat(fd, activeCheckFile, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	receipt, record, err := readCheckReceipt(fd)
	if err != nil {
		return false, err
	}
	if receipt == claimedCheckReceipt {
		left, err := removeRecordedCheckScratch(lock.Name(), record)
		if err != nil {
			return false, err
		}
		if removed = left == scratchRemoved; removed {
			if err := moveCheckReceipt(lock, claimedCheckReceipt, removedCheckReceipt); err != nil {
				return false, err
			}
		}
	}
	return removed, removeLocalCheckFiles(lock)
}

// readCheckReceipt reads the one receipt the locked operation folder holds.
// Two receipts, one that is not a regular file and one that does not decode
// are refused before anyone acts on them.
func readCheckReceipt(operationFD int) (checkReceipt, checkScratchRecord, error) {
	found := noCheckReceipt
	var raw []byte
	for _, receipt := range []checkReceipt{claimedCheckReceipt, heldCheckReceipt, removedCheckReceipt} {
		data, ok, err := readAtNoFollow(operationFD, receipt.file())
		if err != nil {
			return noCheckReceipt, checkScratchRecord{}, fmt.Errorf("read the check receipt %s: %w", receipt.file(), err)
		}
		if !ok {
			continue
		}
		if found != noCheckReceipt {
			return noCheckReceipt, checkScratchRecord{}, fmt.Errorf("the check folder holds both %s and %s", found.file(), receipt.file())
		}
		found, raw = receipt, data
	}
	var record checkScratchRecord
	if found == noCheckReceipt {
		return found, record, nil
	}
	if err := decodeObject(raw, &record); err != nil {
		return noCheckReceipt, checkScratchRecord{}, fmt.Errorf("decode the check receipt %s: %w", found.file(), err)
	}
	return found, record, nil
}

// moveCheckReceipt renames the locked operation's receipt from one phase to
// the next and makes the rename durable. It never replaces a receipt.
func moveCheckReceipt(lock *os.File, from, to checkReceipt) error {
	fd := int(lock.Fd())
	if err := renameat.NoReplace(fd, from.file(), fd, to.file()); err != nil {
		return fmt.Errorf("record the check's cleanup: %w", err)
	}
	if err := fsyncDir(fd); err != nil {
		return fmt.Errorf("record the check's cleanup: %w", err)
	}
	return nil
}

// deleteCheckReceipt deletes the locked operation's finished receipt.
func deleteCheckReceipt(lock *os.File, receipt checkReceipt) error {
	fd := int(lock.Fd())
	if err := unix.Unlinkat(fd, receipt.file(), 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete the check's finished receipt: %w", err)
	}
	return fsyncDir(fd)
}

// removeLocalCheckFiles removes the check's files inside the locked
// operation folder: everything except its output and its receipts. The
// caller confirmed that no Go command of the check runs.
func removeLocalCheckFiles(lock *os.File) (retErr error) {
	root, err := openCheckEvidence(lock)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if slices.Contains(checkOutputFiles, e.Name()) || slices.Contains(checkReceiptFiles[:], e.Name()) {
			continue
		}
		// Go can leave read-only temporary directories.
		walkErr := fs.WalkDir(root.FS(), e.Name(), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return root.Chmod(path, 0o700)
			}
			return nil
		})
		errs = append(errs, errors.Join(walkErr, root.RemoveAll(e.Name())))
	}
	return errors.Join(errors.Join(errs...), verifyCheckEvidenceName(lock))
}

// file is the receipt's file name in the operation folder.
func (r checkReceipt) file() string {
	return checkReceiptFiles[r]
}
