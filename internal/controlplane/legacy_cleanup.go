// This file owns the isolated cleanup attempt and its worker's scope.
package controlplane

import (
	"context"
	"errors"
	"path/filepath"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel"
)

// StartLegacyCleanup admits an isolated attempt from the exact verified
// migration landing, or resumes a previously accepted attempt.
func (c *ControlPlane) StartLegacyCleanup(
	ctx context.Context, p *genhighbay.StartLegacyCleanupPayload,
) (*genhighbay.LegacyCleanup, error) {
	if err := c.requireAdoptionOwner(ctx); err != nil {
		return nil, err
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.checkHelper == nil || c.checkWorkDir == "" || verifierRuns(c.verifier) == nil || c.serverCtx.Err() != nil {
		return nil, genhighbay.MakeUnavailable(errors.New("the project needs module checks and Story verification to start cleanup"))
	}
	start, err := c.loadMigrationAuthorization(p.MigrationChangeID)
	if err != nil {
		return nil, err
	}
	migration := start.binding
	if migration.Cleanup != nil && migration.Cleanup.settled() {
		return nil, genhighbay.MakeConflict(errors.New("the owner already settled this migration's cleanup"))
	}
	if cleanup := migration.Cleanup; cleanup != nil && cleanup.State != "discarded" {
		pending, err := c.discardPending(string(cleanup.ID))
		if err != nil {
			return nil, err
		}
		if pending || cleanup.State == "discarding" {
			return nil, genhighbay.MakeConflict(errors.New("wait for the cleanup to finish discarding before starting another"))
		}
	}
	landing, _, err := c.migrationLanding(start)
	if err != nil {
		return nil, err
	}
	base := genhighbay.RepositoryCommit(landing.Landing.HeadCommit)
	if err := c.requireMigrationCheckout(ctx, *migration, base); err != nil {
		return nil, err
	}
	if migration.Cleanup == nil || migration.Cleanup.State == "discarded" {
		if c.repositoryWork != nil {
			return nil, genhighbay.MakeConflict(errors.New("wait for the active isolated repository operation"))
		}
		migration.Cleanup = &legacyCleanupRecord{ID: genhighbay.LegacyCleanupID(newOperationID()), Base: base}
	} else {
		state, _ := c.legacyCleanupProof(start)
		if c.repositoryWorkerAction(CallerLegacyCleanup, migration.Cleanup.workerHandle(), state) == "none" {
			return c.legacyCleanupResult(ctx, start), nil
		}
	}
	if migration.Cleanup.State != "working" && migration.Cleanup.State != "preparing" {
		migration.Cleanup.Message = ""
	}
	migration.Cleanup.State = "preparing"
	if err := start.save(c.cards); err != nil {
		return nil, err
	}
	c.startRepositoryWork(ctx, string(migration.Cleanup.ID), func(work context.Context) { c.prepareLegacyCleanup(work, start) })
	return c.legacyCleanupResult(ctx, start), nil
}

// GetLegacyCleanupAssignment reads only the attempt bound to this credential.
func (c *ControlPlane) GetLegacyCleanupAssignment(ctx context.Context) (*genhighbay.LegacyCleanupAssignment, error) {
	c.mu.RLock()
	start, err := c.ownedLegacyCleanup(ctx)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	return c.legacyCleanupAssignment(start), nil
}

// CheckLegacyCleanup freezes the worker's one commit and starts both checks
// under server ownership. The candidate never comes from a caller-supplied ref.
func (c *ControlPlane) CheckLegacyCleanup(ctx context.Context) (*genhighbay.LegacyCleanupAssignment, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	start, err := c.ownedLegacyCleanup(ctx)
	if err != nil {
		return nil, err
	}
	migration := start.binding
	cleanup := migration.Cleanup
	state, proof := c.legacyCleanupProof(start)
	if state == "checking" || state == "verifying_story" {
		return c.legacyCleanupAssignment(start), nil
	}
	if c.repositoryWork != nil || c.serverCtx.Err() != nil ||
		(state != "working" && state != "interrupted" && state != "ready_for_approval") {
		return nil, genhighbay.MakeConflict(errors.New("the cleanup cannot start a check now"))
	}
	if err := c.requireRepositoryWorkWorkspace(migration.Target, "cleanup"); err != nil {
		return nil, err
	}
	commit, retired, err := c.checkedLegacyCleanup(ctx, *migration, *cleanup)
	if err != nil {
		return nil, err
	}
	if state == "ready_for_approval" && proof.Commit == commit {
		return c.legacyCleanupAssignment(start), nil
	}
	_, original, err := c.migrationLanding(start)
	if err != nil {
		return nil, err
	}
	cleanup.State, cleanup.Message = "checking", ""
	check := repairSetupFailure(newOperationID(), "Checking the selected module.")
	check.State = "running"
	cleanup.Candidate = &genhighbay.LegacyCleanupCandidate{
		Commit: commit, RetiredFiles: retired, ModuleCheck: check, StoryState: "not_started",
	}
	if err := start.save(c.cards); err != nil {
		return nil, err
	}
	c.startRepositoryWork(ctx, string(cleanup.ID), func(work context.Context) { c.checkLegacyCandidate(work, start, original) })
	return c.legacyCleanupAssignment(start), nil
}

// prepareLegacyCleanup opens the private linked checkout and launches the
// worker. A server shutdown leaves the accepted preparation recoverable.
func (c *ControlPlane) prepareLegacyCleanup(ctx context.Context, start migrationAuthorization) {
	work, cancel := context.WithTimeout(ctx, mergeWriteTimeout)
	defer cancel()
	migration := *start.binding
	cleanup := *migration.Cleanup
	checkout := cleanup.checkout(c.cards.dir, migration)
	message, err := c.prepareRepositoryCheckout(work, string(cleanup.ID), checkout, string(cleanup.Base))
	if err == nil {
		message = repositoryWorkerLaunchFailure
		folder := filepath.Join(checkout.Directory, filepath.FromSlash(migration.Prefix))
		err = c.team.Service.StartLegacyCleanupWorker(work, cleanup.workerHandle(), folder)
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		otel.Handle(err)
		c.updateLegacyCleanup(start, "preparing", func(current *legacyCleanupRecord) {
			current.State, current.Message = "setup_failed", message
		})
		return
	}
	c.updateLegacyCleanup(start, "preparing", func(current *legacyCleanupRecord) { current.State = "working" })
}

// findLegacyCleanup reads the exact attempt named by its owner or worker.
// The caller holds the card lock.
func (c *ControlPlane) findLegacyCleanup(match func(legacyCleanupRecord) bool) (migrationAuthorization, error) {
	starts, err := c.migrationAuthorizations()
	if err != nil {
		return migrationAuthorization{}, err
	}
	for _, start := range starts {
		if start.binding.Cleanup == nil {
			continue
		}
		cleanup := start.binding.Cleanup
		if cleanup.ID != "" && match(*cleanup) {
			return start, nil
		}
	}
	return migrationAuthorization{}, genhighbay.MakeNotFound(errors.New("there is no saved cleanup for that project action"))
}

// ownedLegacyCleanup admits only the worker's own current attempt under the card lock.
func (c *ControlPlane) ownedLegacyCleanup(ctx context.Context) (migrationAuthorization, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerLegacyCleanup || principal.ID != c.team.Owner {
		return migrationAuthorization{}, genhighbay.MakeNotFound(errors.New("this credential has no cleanup assignment"))
	}
	start, err := c.findLegacyCleanup(func(cleanup legacyCleanupRecord) bool {
		return cleanup.workerHandle() == principal.CallerID &&
			cleanup.State != "discarding" && cleanup.State != "discarded" && cleanup.State != "merging" &&
			!cleanup.settled()
	})
	if err != nil {
		return migrationAuthorization{}, err
	}
	pending, err := c.discardPending(string(start.binding.Cleanup.ID))
	if err != nil {
		return migrationAuthorization{}, err
	}
	if pending {
		return migrationAuthorization{}, genhighbay.MakeNotFound(errors.New("this credential has no cleanup assignment"))
	}
	return start, nil
}

// updateLegacyCleanup commits a helper's result only while its saved attempt
// and active phase still own that result.
func (c *ControlPlane) updateLegacyCleanup(
	expected migrationAuthorization, phase string, apply func(*legacyCleanupRecord),
) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, err := c.loadMigrationAuthorization(expected.changeID)
	if err != nil {
		otel.Handle(err)
		return false
	}
	cleanup := current.binding.Cleanup
	if cleanup == nil || cleanup.ID != expected.binding.Cleanup.ID || cleanup.State != phase {
		return false
	}
	apply(cleanup)
	if err := current.save(c.cards); err != nil {
		otel.Handle(err)
		return false
	}
	return true
}

// legacyCleanupAssignment reports the worker's actual checkout and verdict.
func (c *ControlPlane) legacyCleanupAssignment(start migrationAuthorization) *genhighbay.LegacyCleanupAssignment {
	migration := start.binding
	cleanup := migration.Cleanup
	worktree := cleanup.checkout(c.cards.dir, *migration)
	state, candidate := c.legacyCleanupProof(start)
	return &genhighbay.LegacyCleanupAssignment{
		Folder: filepath.Join(worktree.Directory, filepath.FromSlash(migration.Prefix)),
		Branch: worktree.Branch, StartingCommit: migration.Target.Commit, MigrationCommit: cleanup.Base,
		State: genhighbay.LegacyCleanupState(state), Candidate: candidate,
	}
}

// legacyCleanupProof reads the server-owned Story result for the exact
// candidate. A running supervisor's result remains readable across restart.
func (c *ControlPlane) legacyCleanupProof(start migrationAuthorization) (string, *genhighbay.LegacyCleanupCandidate) {
	cleanup := start.binding.Cleanup
	if cleanup.Candidate == nil || cleanup.Candidate.StoryRunID == nil {
		return cleanup.State, cleanup.Candidate
	}
	candidate := *cleanup.Candidate
	req, state, err := verifyrun.Read(c.runsDir, *candidate.StoryRunID)
	changeID := start.changeID
	if err != nil || req.Owner != c.team.Owner || req.ReplaysRunID == "" || req.Plan.CandidateCommit != string(candidate.Commit) ||
		!slices.ContainsFunc(req.StoryContext.Agreements, func(checked verifyrun.AgreementEvidence) bool {
			return checked.ChangeID == changeID
		}) {
		candidate.StoryRunID = nil
		candidate.StoryState = "interrupted"
	} else {
		switch state.Kind {
		case verifyrun.StateRunning:
			candidate.StoryState = "running"
		case verifyrun.StateCompleted:
			candidate.StoryState = "failed"
			if state.Report.Passed {
				candidate.StoryState = "passed"
			}
		default:
			candidate.StoryState = "interrupted"
		}
	}
	if cleanup.State == "verifying_story" {
		switch candidate.StoryState {
		case "passed":
			return "ready_for_approval", &candidate
		case "failed", "interrupted":
			return "working", &candidate
		}
	}
	return cleanup.State, &candidate
}
