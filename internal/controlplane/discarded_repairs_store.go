// This file preserves the original attempt while its active slot changes.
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
)

type (
	// discardedRepair records an accepted discard and the evidence needed to
	// reopen exactly one repair or cleanup. The reopened record still identifies
	// the original checkout for preparation after a server restart.
	discardedRepair struct {
		Phase         discardedRepairPhase     `json:"phase"`
		RetentionID   string                   `json:"retention_id"`
		Repair        *testRepairRecord        `json:"repair,omitempty"`
		Cleanup       *legacyCleanupRecord     `json:"cleanup,omitempty"`
		CleanupTarget adoptionTarget           `json:"cleanup_target,omitzero"`
		MigrationID   string                   `json:"migration_id,omitempty"`
		Checkout      isolatedWorktree         `json:"checkout"`
		Copy          *discardedRepairCopy     `json:"copy,omitempty"`
		Superseded    bool                     `json:"superseded,omitempty"`
		Deletion      *discardedRepairDeletion `json:"deletion,omitempty"`
	}

	// discardedRepairDeletion remembers the exclusive move and invalidates
	// approvals captured before the latest deletion began.
	discardedRepairDeletion struct {
		Folder   string `json:"folder"`
		Approval string `json:"approval"`
		Backlink string `json:"backlink"`
		Removing bool   `json:"removing"`
	}

	// discardedRepairPhase records which of the two durable records owns the
	// attempt while discard or reopen is in progress.
	discardedRepairPhase string

	// discardedRepairCopy records a physical directory and its exact linked Git
	// registration. A replacement at either path cannot reopen the attempt.
	discardedRepairCopy struct {
		Directory    discardedDirectory `json:"directory"`
		Registration discardedDirectory `json:"registration"`
		Common       discardedDirectory `json:"common"`
	}

	// discardedDirectory identifies a directory without following a symlink
	// at its path.
	discardedDirectory struct {
		Path   string `json:"path"`
		Device uint64 `json:"device"`
		Inode  uint64 `json:"inode"`
	}
)

const (
	// pendingDiscard owns the discard before the active worker has stopped.
	pendingDiscard discardedRepairPhase = "discarding"
	// keptDiscard has stopped the worker and is visible to the project owner.
	keptDiscard discardedRepairPhase = "kept"
	// pendingReopen owns the transfer back to the active slot.
	pendingReopen discardedRepairPhase = "reopening"
	// reopenedDiscard keeps only its role as proof of the original checkout.
	reopenedDiscard discardedRepairPhase = "reopened"
	// discardedRepairPrefix keeps retained attempts distinct from active records.
	discardedRepairPrefix = "discarded-repair-"
)

// id names the only attempt whose snapshot the record can restore.
func (record discardedRepair) id() string {
	if record.Repair != nil {
		return string(record.Repair.ID)
	}
	return string(record.Cleanup.ID)
}

// validate binds the saved variant to its file and rejects an unknown phase.
func (record discardedRepair) validate(id string) error {
	if (record.Repair == nil) == (record.Cleanup == nil) ||
		(record.Cleanup != nil) != (record.MigrationID != "") {
		return errors.New("discarded work must record one repair or one migration cleanup")
	}
	if !opIDPattern.MatchString(id) || !opIDPattern.MatchString(record.RetentionID) || record.id() != id ||
		!filepath.IsAbs(record.Checkout.Directory) || !filepath.IsAbs(record.Checkout.Repo) {
		return errors.New("discarded work is missing its attempt or checkout identity")
	}
	if deletion := record.Deletion; deletion != nil {
		if record.Phase != keptDiscard || !opIDPattern.MatchString(deletion.Approval) ||
			(deletion.Folder != record.Checkout.Directory && (filepath.Dir(deletion.Folder) != filepath.Dir(record.Checkout.Directory) ||
				!strings.HasPrefix(filepath.Base(deletion.Folder), "discarded-delete-") ||
				!opIDPattern.MatchString(strings.TrimPrefix(filepath.Base(deletion.Folder), "discarded-delete-")))) {
			return errors.New("discarded work has an invalid deletion record")
		}
	}
	switch record.Phase {
	case pendingDiscard, keptDiscard, pendingReopen, reopenedDiscard:
		return nil
	default:
		return fmt.Errorf("unknown discarded repair phase %q", record.Phase)
	}
}

// loadDiscardedRepair reads one attempt under the card lock. A missing record
// means the attempt has never been retained.
func (s *cardStore) loadDiscardedRepair(id string) (discardedRepair, bool, error) {
	if s.lock == nil {
		return discardedRepair{}, false, errCardsClosed
	}
	return readDiscardedRepair(s.dir, id)
}

// readDiscardedRepair reads a published retained record without changing it.
func readDiscardedRepair(dir, id string) (discardedRepair, bool, error) {
	if !opIDPattern.MatchString(id) {
		return discardedRepair{}, false, errors.New("invalid discarded repair ID")
	}
	raw, err := os.ReadFile(discardedRepairPath(dir, id))
	if errors.Is(err, fs.ErrNotExist) {
		return discardedRepair{}, false, nil
	}
	if err != nil {
		return discardedRepair{}, false, &storageError{err: fmt.Errorf("read discarded repair: %w", err)}
	}
	var record discardedRepair
	if err := decodeObject(raw, &record); err != nil {
		return discardedRepair{}, false, fmt.Errorf("decode discarded repair: %w", err)
	}
	if err := record.validate(id); err != nil {
		return discardedRepair{}, false, err
	}
	return record, true, nil
}

// discardedRepairs reads the durable attempt records under the card lock.
func (s *cardStore) discardedRepairs() ([]discardedRepair, error) {
	if s.lock == nil {
		return nil, errCardsClosed
	}
	return readDiscardedRepairs(s.dir)
}

// readDiscardedRepairs reads the published records from the cards directory.
func readDiscardedRepairs(dir string) ([]discardedRepair, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, &storageError{err: fmt.Errorf("list discarded repairs: %w", err)}
	}
	var records []discardedRepair
	for _, entry := range entries {
		name, kept := strings.CutPrefix(entry.Name(), discardedRepairPrefix)
		id, saved := strings.CutSuffix(name, ".json")
		if !kept || !saved || !opIDPattern.MatchString(id) {
			continue
		}
		record, found, err := readDiscardedRepair(dir, id)
		if err != nil {
			return nil, err
		}
		if found {
			records = append(records, record)
		}
	}
	return records, nil
}

// saveDiscardedRepair flushes the new snapshot before replacing the prior
// phase. Callers hold the card write lock through the dependent action.
func (s *cardStore) saveDiscardedRepair(record discardedRepair) error {
	if s.lock == nil {
		return errCardsClosed
	}
	id := record.id()
	if err := record.validate(id); err != nil {
		return err
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode discarded repair: %w", err)
	}
	path := discardedRepairPath(s.dir, id)
	staging := path + ".tmp"
	file, err := openRegularStaging(unix.AT_FDCWD, staging)
	if err != nil {
		return &storageError{err: err}
	}
	if err := writeBriefData(file, raw); err != nil {
		return &storageError{err: fmt.Errorf("write discarded repair: %w", err)}
	}
	if err := os.Rename(staging, path); err != nil {
		return &storageError{err: fmt.Errorf("publish discarded repair: %w", err)}
	}
	if err := syncDir(s.dir); err != nil {
		return &unflushedSaveError{err: err}
	}
	return nil
}

// discardedRepairPath uses a validated attempt ID within the card store.
func discardedRepairPath(dir, id string) string {
	return filepath.Join(dir, discardedRepairPrefix+id+".json")
}
