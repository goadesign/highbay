// This file prepares replacement tests for a checked candidate when its
// existing project suite omitted a required Story scenario.
package controlplane

import (
	"context"
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel/codes"
)

// reconcileResumedStoryVerification watches the previously accepted runs of
// the reused suite. The new server did not start them and has no exit channel
// for them. A run started on this server uses the normal exit notification.
func (c *ControlPlane) reconcileResumedStoryVerification(ctx context.Context, saved buildFile) {
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.resume_story_verification")
	defer span.End()
	target := saved.newestAcceptedTarget()
	runs, _, err := verifyrun.ListBuild(c.runsDir, c.team.Owner, saved.Number, saved.StartedAt)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read resumed verification runs")
	}
	for _, run := range runs {
		request := run.Request
		if run.State.Kind != verifyrun.StateRunning || request.ReplaysRunID != "" ||
			request.StoryContext.TargetID != target.ID || request.Plan.CandidateCommit != saved.AssembledCommit ||
			request.Plan.SuiteCommit != saved.existingSuiteCommit() {
			continue
		}
		if err := verifyrun.WaitForCompletion(ctx, c.runsDir, request); err != nil && !errors.Is(err, context.Canceled) {
			span.RecordError(err)
			span.SetStatus(codes.Error, "observe resumed verification")
		}
	}
	if ctx.Err() == nil {
		c.reconcileAutoVerification(ctx)
	}
}

// missingStoryTestResults names the Story's required tests the suite omitted.
// An invalid mapping cannot name a missing test and cannot approve the run.
func missingStoryTestResults(run verifyrun.Run) []*genhighbay.MissingStoryTest {
	tests, err := run.MissingStoryTests()
	if err != nil || len(tests) == 0 {
		return []*genhighbay.MissingStoryTest{}
	}
	result := make([]*genhighbay.MissingStoryTest, len(tests))
	for i, test := range tests {
		result[i] = &genhighbay.MissingStoryTest{Story: test.Story, FlowKey: test.Key}
	}
	return result
}

// prepareMissingStoryTests accepts a successor that changes only the suite.
// The original run and published target remain readable under their old IDs.
func (c *ControlPlane) prepareMissingStoryTests(
	ctx context.Context, principal Principal, build buildFile, runID string,
) error {
	accepted, finish, err := c.admitBuildStart(ctx)
	if err != nil {
		return err
	}
	saved, err := c.saveStoryTestTarget(accepted, principal, build.newestAcceptedTarget().ID, runID)
	if err != nil || saved.Number == 0 {
		finish()
		return err
	}
	c.resumeSavedPublishedWorkers(WithPrincipal(accepted, principal), finish, saved)
	return nil
}

// saveStoryTestTarget rechecks the target and the run together. A replacement,
// pause, newer run, or merge can happen while reconciliation releases its
// read lock. The saved target resumes through ordinary worker setup.
func (c *ControlPlane) saveStoryTestTarget(
	ctx context.Context, principal Principal, targetID, runID string,
) (buildFile, error) {
	workspace := c.currentWorkspaceDir()
	c.studioRunMu.Lock()
	defer c.studioRunMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found {
		return buildFile{}, err
	}
	target := saved.newestAcceptedTarget()
	if target == nil || target.ID != targetID || saved.MergeAttempt != nil ||
		saved.existingSuiteCommit() == "" || !readyForAutoVerification(saved, false) {
		return buildFile{}, nil
	}
	open, _, history, err := c.observeTargetsInProject(ctx, workspace, saved)
	if err != nil || open == nil {
		return buildFile{}, err
	}
	if _, latest, err := c.currentVerificationDecision(principal, saved, history); err != nil || latest != runID {
		return buildFile{}, err
	}
	if err := ctx.Err(); err != nil {
		return buildFile{}, err
	}
	id, err := newStudioAttemptID()
	if err != nil {
		return buildFile{}, err
	}
	published := saved.Targets[len(saved.Targets)-1]
	published.ID, published.Cause, published.UsesExistingSuite = id, buildTargetStoryTests, false
	saved.Targets = append(saved.Targets, published)
	saved.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_workers"}
	saved.Roles = buildRolesBuilderAndTestWriter
	saved.TestWriter = testWriterAssignment{State: testsAssigned}
	saved.ReportNumber = 0
	saved.LastRepairedRunID = ""
	saved.AutoVerifyFailure = nil
	if saveErr := c.cards.saveOpenBuild(saved); saveErr != nil {
		if !savePublished(saveErr) {
			return buildFile{}, saveErr
		}
		// A failed directory flush can leave the replacement visible.
		// Keep the same target retryable before starting any workers.
		saved.TargetSetup = buildTargetSetup{
			State:  "stopped",
			Step:   "prepare_workers",
			Reason: "Highbay could not finish saving the Tester setup. Check that Highbay can write to project storage.",
		}
		return buildFile{}, errors.Join(saveErr, c.cards.saveOpenBuild(saved))
	}
	return saved, nil
}
