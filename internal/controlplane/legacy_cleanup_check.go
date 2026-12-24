// This file verifies the selected module and the migration's accepted Story.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel"
)

// checkLegacyCandidate checks the frozen commit without building anything
// from the worker's mutable checkout. The two checks have distinct owners.
func (c *ControlPlane) checkLegacyCandidate(ctx context.Context, start migrationAuthorization, original verifyrun.Request) {
	migration := *start.binding
	cleanup := *migration.Cleanup
	commit := string(cleanup.Candidate.Commit)
	opID := cleanup.Candidate.ModuleCheck.OpID
	report, needsFreshCheck := c.runRepairModuleCheck(ctx, opID, checkToolRepair, func(work context.Context, dir string, evidence *os.Root) (string, error) {
		if err := captureRepositoryDiff(work, migration.Repo, string(cleanup.Base), commit, evidence); err != nil {
			return "", err
		}
		files, err := listBaselineFiles(work, migration.Repo, migration.Prefix, string(cleanup.Base))
		if err != nil {
			return "", err
		}
		if err := stageDeclaredTestModules(work, migration.Repo, dir, files); err != nil {
			return "", err
		}
		if err := exportBaselineModule(work, migration.Repo, migration.Prefix, commit, dir); err != nil {
			return "", err
		}
		return "", nil
	})
	stopping := ctx.Err() != nil || c.serverCtx.Err() != nil
	// A finished verdict, such as a machine without Go, is saved for this
	// candidate even while the server stops. Only a check the stop ended
	// leaves the cleanup interrupted.
	if needsFreshCheck || report.State != "passed" {
		c.updateLegacyCleanup(start, "checking", func(current *legacyCleanupRecord) {
			current.State = "working"
			if needsFreshCheck {
				current.Message = repairCleanupWarning
			} else if stopping && report.State == "interrupted" {
				current.State = "interrupted"
			}
			current.Candidate.ModuleCheck = report
		})
		return
	}
	// A stopping server starts no Story. After a restart, the cleanup is
	// interrupted and the worker checks the same candidate again.
	if stopping {
		return
	}
	runID := verifyrun.NewRunID()
	if !c.updateLegacyCleanup(start, "checking", func(current *legacyCleanupRecord) {
		current.Candidate.ModuleCheck = report
		current.Candidate.StoryRunID = &runID
	}) {
		return
	}
	c.updateLegacyCleanup(start, "checking", func(current *legacyCleanupRecord) {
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
