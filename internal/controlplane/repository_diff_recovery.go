// This file restores the patch for an exact settled repository review.
package controlplane

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel/codes"
	"golang.org/x/sys/unix"
)

// repositoryDiffRecovery holds the source and scope of an admitted review.
type repositoryDiffRecovery struct {
	repo    string
	base    genhighbay.RepositoryCommit
	commit  genhighbay.RepositoryCommit
	changes func(context.Context) error
}

// RecoverRepositoryDiff lets the project owner read the checked changes again
// without restarting the worker or its checks. The workspace lock excludes
// actions that advance or discard the review while Git renders its patch.
// Only a complete replacement is published. A replay keeps a valid patch.
func (c *ControlPlane) RecoverRepositoryDiff(
	ctx context.Context, p *genhighbay.RecoverRepositoryDiffPayload,
) error {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return err
	}
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	if c.serverCtx.Err() != nil || c.checkWorkDir == "" {
		return genhighbay.MakeUnavailable(errors.New("the server cannot restore the review diff now"))
	}
	c.mu.RLock()
	review, err := c.repositoryDiffRecoveryFor(p)
	c.mu.RUnlock()
	if err != nil {
		return err
	}

	work, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.recover_repository_diff")
	defer span.End()
	work, cancel := context.WithTimeout(work, layoutReadTimeout)
	defer cancel()
	stopOnShutdown := context.AfterFunc(c.serverCtx, cancel)
	defer stopOnShutdown()
	if err := c.verifyRepositoryDiff(p.CheckOpID); err == nil {
		return nil
	} else if !repositoryDiffIsUnavailable(err) {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read saved review diff")
		return genhighbay.MakeUnavailable(errors.New("Highbay could not read the saved review diff. Try again."))
	}
	if err := requireCheckedRepository(work, review.repo); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "open recorded review repository")
		return genhighbay.MakeUnavailable(errors.New("the recorded repository is unavailable; restore access and try again"))
	}
	if err := review.changes(work); err != nil {
		if expectedRequestRefusal(err) {
			return err
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "verify checked changes")
		return genhighbay.MakeUnavailable(errors.New("Highbay could not read the checked commits. Restore them and try again."))
	}
	err = c.restoreRepositoryDiff(work, p, review)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errRepositoryDiffTooLarge):
		return genhighbay.MakeUnprocessable(errRepositoryDiffTooLarge)
	case expectedRequestRefusal(err):
		return err
	default:
		span.RecordError(err)
		span.SetStatus(codes.Error, "restore checked repository diff")
		return genhighbay.MakeUnavailable(errors.New("Highbay could not save the complete diff. Check access to the recorded commits and try again."))
	}
}

// repositoryDiffRecoveryFor selects the caller's current checked commit and
// rejects an earlier check of the same commit. The caller holds the card lock.
func (c *ControlPlane) repositoryDiffRecoveryFor(p *genhighbay.RecoverRepositoryDiffPayload) (
	repositoryDiffRecovery, error,
) {
	moved := genhighbay.MakeConflict(errors.New("the checked review changed; open the current changes"))
	if repairID, ok := p.Review.AsRepair(); ok {
		repair, found, err := c.cards.loadTestRepair()
		if err != nil {
			return repositoryDiffRecovery{}, err
		}
		if !found || repair.ID != repairID || repair.diffOperation() == "" {
			return repositoryDiffRecovery{}, genhighbay.MakeNotFound(errors.New("there is no saved repair to review"))
		}
		if repair.Candidate.Commit != p.CandidateCommit || repair.diffOperation() != p.CheckOpID {
			return repositoryDiffRecovery{}, moved
		}
		if repair.State != "ready_for_approval" && repair.State != "merged" {
			return repositoryDiffRecovery{}, genhighbay.MakeConflict(errors.New("the repair check is not settled"))
		}
		return repositoryDiffRecovery{
			repo: repair.Repo, base: repair.Target.Commit, commit: repair.Candidate.Commit,
			changes: repair.requireReviewedChanges,
		}, nil
	}

	cleanupID, ok := p.Review.AsCleanup()
	if !ok {
		return repositoryDiffRecovery{}, genhighbay.MakeUnprocessable(errors.New("select a repair or cleanup review"))
	}
	feature, err := c.legacyCleanupByID(cleanupID)
	if err != nil {
		return repositoryDiffRecovery{}, err
	}
	migration := *feature.Delivery.Migration
	cleanup := migration.Cleanup
	if cleanup.diffOperation() == "" {
		return repositoryDiffRecovery{}, genhighbay.MakeNotFound(errors.New("there is no saved cleanup to review"))
	}
	if cleanup.Candidate.Commit != p.CandidateCommit || cleanup.diffOperation() != p.CheckOpID {
		return repositoryDiffRecovery{}, moved
	}
	state, _ := c.legacyCleanupProof(feature)
	if state != "ready_for_approval" && state != "merged" {
		return repositoryDiffRecovery{}, genhighbay.MakeConflict(errors.New("the cleanup check is not settled"))
	}
	return repositoryDiffRecovery{
		repo: migration.Repo, base: cleanup.Base, commit: cleanup.Candidate.Commit,
		changes: migration.requireReviewedDeletions,
	}, nil
}

// restoreRepositoryDiff creates or holds the exact settled check's evidence
// directory without entering a live helper's scratch. The workspace lock
// still prevents a new candidate, discard or approval during publication.
func (c *ControlPlane) restoreRepositoryDiff(
	ctx context.Context, p *genhighbay.RecoverRepositoryDiffPayload, review repositoryDiffRecovery,
) (retErr error) {
	dir := filepath.Join(c.checkWorkDir, p.CheckOpID)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fd, err := unix.Open(dir, openDirFlags, 0)
	if err != nil {
		return err
	}
	lock := os.NewFile(uintptr(fd), dir)
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return errors.Join(genhighbay.MakeConflict(errors.New("the check still holds its review files")), lock.Close())
		}
		return errors.Join(err, lock.Close())
	}
	defer func() { retErr = errors.Join(retErr, releaseCheckLock(lock)) }()
	evidence, err := openCheckEvidence(lock)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, evidence.Close()) }()
	if _, err := evidence.Lstat(activeCheckFile); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return err
		}
		return genhighbay.MakeConflict(errors.New("the check has not confirmed that its commands ended"))
	}
	return writeCheckEvidence(evidence, repositoryDiffFile, func(file *os.File) error {
		if err := writeRepositoryDiff(ctx, review.repo, string(review.base), string(review.commit), file); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		c.mu.RLock()
		current, err := c.repositoryDiffRecoveryFor(p)
		c.mu.RUnlock()
		if err != nil {
			return err
		}
		if current.repo != review.repo || current.base != review.base {
			return genhighbay.MakeConflict(errors.New("the checked repository changed; open the current changes"))
		}
		return verifyCheckEvidenceName(lock)
	})
}
