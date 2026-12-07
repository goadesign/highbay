// This file supplies committed builder work for execution-entry unit tests.
// Historical report fixtures continue to write their saved requests directly.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/require"
)

// writeTargetVerificationFixture durably records the exact run a fixture's
// simulated evaluator completed. It uses the real agreement snapshot.
func writeTargetVerificationFixture(
	t *testing.T, cp *ControlPlane, build buildFile, report verify.Report,
) verifyrun.Request {
	t.Helper()
	var plan verify.Plan
	switch verifier := cp.verifier.(type) {
	case storedVerification:
		plan = verifier.cfg.Plan
	case writtenTestVerification:
		plan = verifier.runs.Plan
		plan.Tests = verify.TestsWritten
		plan.BaseCommit = build.testsBaseCommit()
	}
	cp.mu.RLock()
	story, err := cp.acceptedVerificationStory(build, build.newestAcceptedTarget(), nil)
	record, found, loadErr := cp.cards.load(build.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.NoError(t, loadErr)
	require.True(t, found)
	runID := verifyrun.NewRunID()
	plan.SuiteCommit = report.Binding.SuiteCommit
	plan.RequestRevision = report.Binding.RequestRevision
	plan.CandidateCommit = report.Binding.CandidateCommit
	plan.WorkDir = filepath.Join(cp.runsDir, runID, "work")
	req := verifyrun.Request{
		RunID: runID, Owner: record.owner, ChangeID: build.ChangeID,
		AcceptedAt: time.Now().UTC(), Plan: plan, StoryContext: story,
	}
	require.NoError(t, os.MkdirAll(plan.ReportDir, 0o700))
	writeStudioRunOnDisk(t, cp.runsDir, plan.ReportDir, verifyrun.Run{
		Request: req, State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: report},
	})
	return req
}

// addVerificationTargetFixture binds a synthetic build to the target its
// verification requests will name. The numbered build keeps its own
// independent attempt ID for slice proofs.
func addVerificationTargetFixture(t *testing.T, build *buildFile) string {
	t.Helper()
	id, err := newStudioAttemptID()
	require.NoError(t, err)
	build.Targets = []publishedBuildTarget{{
		buildTarget: buildTarget{
			ID: id, ProjectCommit: build.Base, DesignCommit: build.DesignCommit,
			Agreements: []buildAgreement{{ChangeID: build.ChangeID, RequestRevision: build.RequestRevision}},
			Cause:      buildTargetAgreement,
		},
		BaseCommit: build.Base,
	}}
	build.TargetSetup = buildTargetSetup{State: "ready"}
	return id
}

// approveTargetFixture records the request a user sees for a completed fixture run.
func approveTargetFixture(t *testing.T, cp *ControlPlane, report verify.Report) *genhighbay.ApproveMergePayload {
	t.Helper()
	run := writeTargetVerificationFixture(t, cp, mustOpenBuildFile(t, cp), report)
	return &genhighbay.ApproveMergePayload{
		ChangeID: run.ChangeID, RequestRevision: run.Plan.RequestRevision,
		CandidateCommit: run.Plan.CandidateCommit, ReportDigest: report.Digest,
		RunID: run.RunID, TargetID: genhighbay.BuildTargetID(run.StoryContext.TargetID),
	}
}

// commitBuilderCandidateFixture requires an existing numbered build, makes its
// real builder copy through the copy owner, reads the assignment through the
// control plane and commits authored work on that build's branch. It neither
// starts a build nor changes test acceptance or historical report records.
func commitBuilderCandidateFixture(
	t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard,
) string {
	t.Helper()
	assignment, build := readBuilderFixture(t, cp, card)
	writeBuilderDesignFixture(t, cp, assignment.WorkingFolder, build.DesignCommit)
	writeWorkspaceFiles(t, assignment.WorkingFolder, map[string]string{
		"builder_work.txt": "Implement the agreed change.\n",
	})
	return commitAllForLayoutTest(t, assignment.WorkingFolder)
}

// readBuilderCandidateFixture places a test's authored immutable candidate on
// its numbered build branch after the real assignment read. Its caller starts
// the build at the intended project base; no saved build facts are rewritten.
func readBuilderCandidateFixture(
	t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard, candidate string,
) string {
	t.Helper()
	assignment, _ := readBuilderFixture(t, cp, card)
	gitForLayoutTest(t, assignment.WorkingFolder, "reset", "--hard", candidate)
	return assignment.WorkingFolder
}

// writeBuilderDesignFixture authors the assignment's exact saved files in a
// candidate fixture. It runs no generator and leaves excluded files alone.
func writeBuilderDesignFixture(t *testing.T, cp *ControlPlane, folder, commit string) {
	t.Helper()
	files := authoredDesignFixture(t, cp, commit)
	require.NotEmpty(t, files)
	writeWorkspaceFiles(t, folder, files)
}

// readBuilderFixture opens the build's real builder copy and reads its
// assignment through the owner, without changing tests or making a candidate.
func readBuilderFixture(
	t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard,
) (*genhighbay.BuilderAssignment, buildFile) {
	t.Helper()
	cp.mu.RLock()
	build, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found, "execution fixtures must first establish their open build")
	require.Equal(t, card.ChangeID, build.ChangeID)
	require.Equal(t, card.RequestRevision, build.RequestRevision)
	workspace := cp.currentWorkspaceDir()
	copy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.BuilderRole,
		testwriter.BuilderRole.Branch(build.Number), build.Base)
	require.NoError(t, err)
	record := loadMetadataRecord(t, cp, card.ChangeID)
	assignment, err := cp.GetBuilderAssignment(asCaller(record.owner, CallerBuilder),
		&genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	require.True(t, assignment.Read)
	require.Equal(t, copy.Project(), assignment.WorkingFolder)
	return assignment, build
}

// verificationSourceOptions configures both unit profiles at construction so
// the report checker never races a later replacement of its verifier.
func verificationSourceOptions(cfg *VerificationConfig, stored bool) Options {
	if stored {
		return Options{BuildCacheDir: filepath.Join(cfg.RunsDir, "build-cache"), Verification: cfg}
	}
	return Options{BuildCacheDir: filepath.Join(cfg.RunsDir, "build-cache"), RunsDir: cfg.RunsDir, WrittenTestRuns: &WrittenTestRuns{
		ReportDir: cfg.Plan.ReportDir, Command: cfg.Command, Timeout: cfg.Timeout,
	}}
}
