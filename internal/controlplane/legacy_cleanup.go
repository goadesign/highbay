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
	feature, err := c.loadMigrationFeature(p.FeatureChangeID)
	if err != nil {
		return nil, err
	}
	migration := feature.Delivery.Migration
	if migration.Cleanup != nil && migration.Cleanup.settled() {
		return nil, genhighbay.MakeConflict(errors.New("the owner already settled this migration's cleanup"))
	}
	landing, _, err := c.migrationLanding(feature)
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
		state, _ := c.legacyCleanupProof(feature)
		if c.repositoryWorkerAction(CallerLegacyCleanup, migration.Cleanup.workerHandle(), state) == "none" {
			return c.legacyCleanupResult(ctx, feature), nil
		}
	}
	migration.Cleanup.State, migration.Cleanup.Message = "preparing", ""
	if err := c.cards.replaceBriefManifest(feature); err != nil {
		return nil, err
	}
	c.startRepositoryWork(ctx, string(migration.Cleanup.ID), func(work context.Context) { c.prepareLegacyCleanup(work, feature) })
	return c.legacyCleanupResult(ctx, feature), nil
}

// GetLegacyCleanupAssignment reads only the attempt bound to this credential.
func (c *ControlPlane) GetLegacyCleanupAssignment(ctx context.Context) (*genhighbay.LegacyCleanupAssignment, error) {
	c.mu.RLock()
	feature, err := c.ownedLegacyCleanup(ctx)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	return c.legacyCleanupAssignment(feature), nil
}

// CheckLegacyCleanup freezes the worker's one commit and starts both checks
// under server ownership. The candidate never comes from a caller-supplied ref.
func (c *ControlPlane) CheckLegacyCleanup(ctx context.Context) (*genhighbay.LegacyCleanupAssignment, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	feature, err := c.ownedLegacyCleanup(ctx)
	if err != nil {
		return nil, err
	}
	migration := feature.Delivery.Migration
	cleanup := migration.Cleanup
	state, proof := c.legacyCleanupProof(feature)
	if state == "checking" || state == "verifying_story" {
		return c.legacyCleanupAssignment(feature), nil
	}
	if c.repositoryWork != nil || c.serverCtx.Err() != nil ||
		(state != "working" && state != "interrupted" && state != "ready_for_approval") {
		return nil, genhighbay.MakeConflict(errors.New("the cleanup cannot start a check now"))
	}
	if err := c.requireBoundAdoptionWorkspace(migration.Target); err != nil {
		return nil, err
	}
	commit, retired, err := c.checkedLegacyCleanup(ctx, *migration, *cleanup)
	if err != nil {
		return nil, err
	}
	if state == "ready_for_approval" && proof.Commit == commit {
		return c.legacyCleanupAssignment(feature), nil
	}
	_, original, err := c.migrationLanding(feature)
	if err != nil {
		return nil, err
	}
	cleanup.State, cleanup.Message = "checking", ""
	check := repairSetupFailure(newOperationID(), "Checking the selected module.")
	check.State = "running"
	cleanup.Candidate = &genhighbay.LegacyCleanupCandidate{
		Commit: commit, RetiredFiles: retired, ModuleCheck: check, StoryState: "not_started",
	}
	if err := c.cards.replaceBriefManifest(feature); err != nil {
		return nil, err
	}
	c.startRepositoryWork(ctx, string(cleanup.ID), func(work context.Context) { c.checkLegacyCandidate(work, feature, original) })
	return c.legacyCleanupAssignment(feature), nil
}

// prepareLegacyCleanup opens the private linked checkout and launches the
// worker. A server shutdown leaves the accepted preparation recoverable.
func (c *ControlPlane) prepareLegacyCleanup(ctx context.Context, feature briefRecord) {
	work, cancel := context.WithTimeout(ctx, mergeWriteTimeout)
	defer cancel()
	migration := *feature.Delivery.Migration
	cleanup := *migration.Cleanup
	checkout := cleanup.checkout(c.cards.dir, migration)
	message := repositoryWorkerLaunchFailure
	c.workspaceMu.RLock()
	err := c.requireBoundAdoptionWorkspace(migration.Target)
	c.workspaceMu.RUnlock()
	if err != nil {
		message = err.Error()
	} else if err = checkout.create(work, string(cleanup.Base)); err != nil {
		message = isolatedCheckoutFailure(err)
	} else {
		folder := filepath.Join(checkout.Directory, filepath.FromSlash(migration.Prefix))
		err = c.team.Service.StartLegacyCleanupWorker(work, cleanup.workerHandle(), folder)
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		otel.Handle(err)
		c.updateLegacyCleanup(feature, "preparing", func(current *legacyCleanupRecord) {
			current.State, current.Message = "setup_failed", message
		})
		return
	}
	c.updateLegacyCleanup(feature, "preparing", func(current *legacyCleanupRecord) { current.State = "working" })
}

// findLegacyCleanup reads the exact attempt named by its owner or worker.
// The caller holds the card lock.
func (c *ControlPlane) findLegacyCleanup(match func(legacyCleanupRecord) bool) (briefRecord, error) {
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, nil, nil)
	if err != nil {
		return briefRecord{}, err
	}
	for _, feature := range briefs.pending {
		if feature.Delivery == nil || feature.Delivery.Migration == nil || feature.Delivery.Migration.Cleanup == nil {
			continue
		}
		cleanup := feature.Delivery.Migration.Cleanup
		if cleanup.ID != "" && match(*cleanup) {
			return feature, nil
		}
	}
	return briefRecord{}, genhighbay.MakeNotFound(errors.New("there is no saved cleanup for that project action"))
}

// ownedLegacyCleanup admits only the worker's own current attempt under the card lock.
func (c *ControlPlane) ownedLegacyCleanup(ctx context.Context) (briefRecord, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerLegacyCleanup || principal.ID != c.team.Owner {
		return briefRecord{}, genhighbay.MakeNotFound(errors.New("this credential has no cleanup assignment"))
	}
	return c.findLegacyCleanup(func(cleanup legacyCleanupRecord) bool {
		return cleanup.workerHandle() == principal.CallerID &&
			cleanup.State != "discarding" && cleanup.State != "discarded" && cleanup.State != "merging" &&
			!cleanup.settled()
	})
}

// updateLegacyCleanup commits a helper's result only while its saved attempt
// and active phase still own that result.
func (c *ControlPlane) updateLegacyCleanup(
	expected briefRecord, phase string, apply func(*legacyCleanupRecord),
) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, err := c.loadMigrationFeature(expected.ChangeID)
	if err != nil {
		otel.Handle(err)
		return false
	}
	cleanup := current.Delivery.Migration.Cleanup
	if cleanup == nil || cleanup.ID != expected.Delivery.Migration.Cleanup.ID || cleanup.State != phase {
		return false
	}
	apply(cleanup)
	if err := c.cards.replaceBriefManifest(current); err != nil {
		otel.Handle(err)
		return false
	}
	return true
}

// legacyCleanupAssignment reports the worker's actual checkout and verdict.
func (c *ControlPlane) legacyCleanupAssignment(feature briefRecord) *genhighbay.LegacyCleanupAssignment {
	migration := feature.Delivery.Migration
	cleanup := migration.Cleanup
	worktree := cleanup.checkout(c.cards.dir, *migration)
	state, candidate := c.legacyCleanupProof(feature)
	return &genhighbay.LegacyCleanupAssignment{
		Folder: filepath.Join(worktree.Directory, filepath.FromSlash(migration.Prefix)),
		Branch: worktree.Branch, StartingCommit: migration.Target.Commit, MigrationCommit: cleanup.Base,
		State: genhighbay.LegacyCleanupState(state), Candidate: candidate,
	}
}

// legacyCleanupProof reads the server-owned Story result for the exact
// candidate. A running supervisor's result remains readable across restart.
func (c *ControlPlane) legacyCleanupProof(feature briefRecord) (string, *genhighbay.LegacyCleanupCandidate) {
	cleanup := feature.Delivery.Migration.Cleanup
	if cleanup.Candidate == nil || cleanup.Candidate.StoryRunID == nil {
		return cleanup.State, cleanup.Candidate
	}
	candidate := *cleanup.Candidate
	req, state, err := verifyrun.Read(c.runsDir, *candidate.StoryRunID)
	changeID := migrationChangeID(feature)
	if err != nil || req.Owner != feature.Owner || req.ReplaysRunID == "" || req.Plan.CandidateCommit != string(candidate.Commit) ||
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
