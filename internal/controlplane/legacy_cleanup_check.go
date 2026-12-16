// This file verifies the selected module and the migration's accepted Story.
package controlplane

import (
	"context"
	"path/filepath"
	"time"

	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel"
)

// checkLegacyCandidate checks the frozen commit without building anything
// from the worker's mutable checkout. The two checks have distinct owners.
func (c *ControlPlane) checkLegacyCandidate(ctx context.Context, feature briefRecord, original verifyrun.Request) {
	migration := *feature.Delivery.Migration
	cleanup := *migration.Cleanup
	commit := string(cleanup.Candidate.Commit)
	opID := cleanup.Candidate.ModuleCheck.OpID
	report := c.runRepairModuleCheck(ctx, opID, checkToolRepair, func(work context.Context, dir string) (map[string]checkToolSource, error) {
		if err := captureRepositoryDiff(work, migration.Repo, string(cleanup.Base), commit, filepath.Dir(dir)); err != nil {
			return nil, err
		}
		if err := exportBaselineModule(work, migration.Repo, migration.Prefix, commit, dir); err != nil {
			return nil, err
		}
		return committedCheckToolSetup(work, migration.Repo, migration.Prefix, commit)
	})
	stopping := ctx.Err() != nil || c.serverCtx.Err() != nil
	if stopping && report.State != "interrupted" {
		return
	}
	if report.State != "passed" {
		c.updateLegacyCleanup(feature, "checking", func(current *legacyCleanupRecord) {
			current.State = "working"
			if stopping {
				current.State = "interrupted"
			}
			current.Candidate.ModuleCheck = report
		})
		return
	}
	runID := verifyrun.NewRunID()
	if !c.updateLegacyCleanup(feature, "checking", func(current *legacyCleanupRecord) {
		current.Candidate.ModuleCheck = report
		current.Candidate.StoryRunID = &runID
	}) {
		return
	}
	c.updateLegacyCleanup(feature, "checking", func(current *legacyCleanupRecord) {
		if ctx.Err() != nil {
			return
		}
		if err := c.startLegacyStory(runID, original, commit); err != nil {
			otel.Handle(err)
			current.State, current.Candidate.StoryState = "working", "interrupted"
			current.Message = "Highbay could not start the accepted migration Story against this cleanup."
		} else {
			current.State, current.Candidate.StoryState = "verifying_story", "running"
		}
	})
}

// startLegacyStory reuses the accepted plan and Story evidence from the
// migration's merge, changing only the candidate and new run's scratch identity.
func (c *ControlPlane) startLegacyStory(runID string, original verifyrun.Request, commit string) error {
	cfg := verifierRuns(c.verifier)
	request := original
	request.RunID, request.AcceptedAt, request.Timeout = runID, time.Now().UTC(), cfg.Timeout
	request.ReplaysRunID = original.RunID
	request.Plan.CandidateCommit = commit
	request.Plan.WorkDir = filepath.Join(cfg.RunsDir, runID, "work")
	var settings []modelsettings.Settings
	if request.Plan.Tests == verify.TestsEvaluator {
		settings = c.evaluatorSettings()
	}
	_, err := verifyrun.Start(cfg.RunsDir, request, cfg.Command, settings, c.buildCacheDir, c.verificationEnv...)
	return err
}
