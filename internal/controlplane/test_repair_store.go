// This file stores one project owner's isolated repository repair outside Git.
package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"golang.org/x/sys/unix"
)

// testRepairRecord keeps the branch, starting evidence, and exact candidate
// together. The current checkout's ability to merge is derived on each read.
type testRepairRecord struct {
	ID              genhighbay.TestRepairID          `json:"id"`
	Target          adoptionTarget                   `json:"target"`
	Baseline        *genhighbay.BaselineCheck        `json:"baseline,omitempty"`
	DependencyFloor *genhighbay.DependencyFloorBlock `json:"dependency_floor,omitempty"`
	Repo            string                           `json:"repo"`
	Prefix          string                           `json:"prefix"`
	TargetRef       string                           `json:"target_ref"`
	State           genhighbay.TestRepairState       `json:"state"`
	Message         string                           `json:"message,omitempty"`
	// ApplyRefusal explains a Git-settings block while applying the checked repair.
	ApplyRefusal *repositoryApplyRefusal     `json:"apply_refusal,omitempty"`
	Candidate    *genhighbay.RepairCandidate `json:"candidate,omitempty"`
	DesignOutput *string                     `json:"design_output,omitempty"`
}

const testRepairFile = "test-repair.json"

const testRepairFolderPrefix = ".highbay-test-repair-"

// IsTestRepairFolder identifies a linked copy owned by a repair attempt. A
// coding client in one of these folders must never attach as the Architect.
func IsTestRepairFolder(name string) bool {
	id, ok := strings.CutPrefix(name, testRepairFolderPrefix)
	return ok && opIDPattern.MatchString(id)
}

// loadTestRepair reads the saved repair under the caller's card lock.
func (s *cardStore) loadTestRepair() (testRepairRecord, bool, error) {
	if s.files.Closed() {
		return testRepairRecord{}, false, records.ErrClosed
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, testRepairFile))
	if errors.Is(err, fs.ErrNotExist) {
		return testRepairRecord{}, false, nil
	}
	if err != nil {
		return testRepairRecord{}, false, &storageError{err: fmt.Errorf("read test repair: %w", err)}
	}
	var repair testRepairRecord
	if err := decodeObject(raw, &repair); err != nil {
		return testRepairRecord{}, false, fmt.Errorf("decode test repair: %w", err)
	}
	if !opIDPattern.MatchString(string(repair.ID)) || repair.Target.Device == 0 || repair.Target.Inode == 0 ||
		!filepath.IsAbs(repair.Repo) || !filepath.IsAbs(repair.Target.Directory) ||
		!strings.HasPrefix(repair.TargetRef, "refs/heads/") ||
		(repair.Prefix != "" && !fs.ValidPath(repair.Prefix)) {
		return testRepairRecord{}, false, errors.New("saved repair is missing its starting branch or module identity")
	}
	if err := repair.validateStartingPoint(); err != nil {
		return testRepairRecord{}, false, err
	}
	if err := genhighbay.ValidateTestRepairStateValue(repair.State); err != nil {
		return testRepairRecord{}, false, fmt.Errorf("decode test repair state: %w", err)
	}
	if repair.Candidate != nil {
		if err := genhighbay.ValidateRepairCandidateValue(repair.Candidate); err != nil {
			return testRepairRecord{}, false, fmt.Errorf("decode checked repair candidate: %w", err)
		}
	} else if repair.State == "checking" || repair.State == "ready_for_approval" ||
		repair.State == "merging" || repair.State == "merged" {
		return testRepairRecord{}, false, errors.New("saved test repair state requires a candidate")
	}
	return repair, true, nil
}

// saveTestRepair publishes a complete repair record before a dependent
// operation can start. An unflushed save has already replaced the record.
// The caller holds the card write lock.
func (s *cardStore) saveTestRepair(repair testRepairRecord) error {
	if s.files.Closed() {
		return records.ErrClosed
	}
	if err := repair.validateStartingPoint(); err != nil {
		return err
	}
	raw, err := json.Marshal(repair)
	if err != nil {
		return fmt.Errorf("encode test repair: %w", err)
	}
	staging := filepath.Join(s.dir, testRepairFile+".tmp")
	file, err := openRegularStaging(unix.AT_FDCWD, staging)
	if err != nil {
		return &storageError{err: err}
	}
	_, err = file.Write(raw)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return &storageError{err: fmt.Errorf("write test repair: %w", err)}
	}
	if err := os.Rename(staging, filepath.Join(s.dir, testRepairFile)); err != nil {
		return &storageError{err: fmt.Errorf("publish test repair: %w", err)}
	}
	if err := syncDir(s.dir); err != nil {
		return &unflushedSaveError{err: err}
	}
	return nil
}

// validateStartingPoint binds the repair to one starting failure.
func (repair testRepairRecord) validateStartingPoint() error {
	if (repair.Baseline != nil) == (repair.DependencyFloor != nil) {
		return errors.New("saved repair must have a failed baseline or a design update")
	}
	if b := repair.Baseline; b != nil {
		if !opIDPattern.MatchString(b.OpID) || b.State != "tests_failed" ||
			b.Commit != repair.Target.Commit || b.ModulePath != repair.Target.Module {
			return errors.New("saved repair baseline does not match its starting commit and module")
		}
		return nil
	}
	return genhighbay.ValidateDependencyFloorBlockValue(repair.DependencyFloor)
}

// reason projects the validated saved variant into the shared service result.
func (repair testRepairRecord) reason() genhighbay.RepairReason {
	if repair.Baseline != nil {
		return genhighbay.NewRepairReasonFailedBaseline(repair.Baseline)
	}
	return genhighbay.NewRepairReasonDependencyFloor(repair.DependencyFloor)
}

// withCandidateCheck binds both repair paths to the same checked commit and diff.
func (repair testRepairRecord) withCandidateCheck(
	commit genhighbay.RepositoryCommit, changes []*genhighbay.RepairFileChange,
) testRepairRecord {
	repair.State, repair.Message = "checking", ""
	repair.DesignOutput = nil
	repair.Candidate = &genhighbay.RepairCandidate{
		Commit: commit, ChangedFiles: changes,
		CandidateCheck: &genhighbay.RepairCheck{
			OpID: newOperationID(), State: "running",
			FailedPackages: []*genhighbay.TestPackageFailure{}, BuildFailedPackages: []string{},
		},
	}
	return repair
}

// recordedRunningCheck identifies the execution the saved repair is waiting
// for. A distinct original test execution takes over from the candidate check.
func (repair testRepairRecord) recordedRunningCheck() *genhighbay.RepairCheck {
	if repair.State != "checking" {
		return nil
	}
	if proof := repair.Candidate.OriginalTestProof; proof != nil && proof.State == "running" {
		return proof
	}
	check := repair.Candidate.CandidateCheck
	if check.State != "running" {
		return nil
	}
	return check
}

// workerHandle names a credential for this attempt alone. It fits Chorus's
// identifier limit without sharing a Studio Builder handle.
func (repair testRepairRecord) workerHandle() string {
	return "repair-" + string(repair.ID[:24])
}

// branch names only the repair's private branch in the user's repository.
func (repair testRepairRecord) branch() string {
	return "highbay/fix-" + string(repair.ID)
}

// worktree locates the private checkout owned by this repair record.
func (repair testRepairRecord) worktree(cardsDir string) string {
	return filepath.Join(cardsDir, testRepairFolderPrefix+string(repair.ID))
}

// checkout binds the repair's saved identity to the shared Git worktree owner.
func (repair testRepairRecord) checkout(cardsDir string) isolatedWorktree {
	return isolatedWorktree{Directory: repair.worktree(cardsDir), Repo: repair.Repo, Branch: repair.branch()}
}
