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

// commitBuilderCandidateFixture commits authored work in the current Builder's
// copy and records it as the checked candidate. Test acceptance is independent.
func commitBuilderCandidateFixture(
	t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard,
) string {
	t.Helper()
	assignment, build := readBuilderFixture(t, cp, card)
	writeBuilderDesignFixture(t, cp, assignment.WorkingFolder, build.DesignCommit)
	writeWorkspaceFiles(t, assignment.WorkingFolder, map[string]string{
		"builder_work.txt": "Implement the agreed change.\n",
	})
	candidate := commitAllForLayoutTest(t, assignment.WorkingFolder)
	saveAssembledCandidateFixture(t, cp, candidate)
	return candidate
}

// readBuilderCandidateFixture installs a test's candidate in the current
// Builder copy and records the assembled commit that verification reads.
func readBuilderCandidateFixture(
	t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard, candidate string,
) string {
	t.Helper()
	assignment, _ := readBuilderFixture(t, cp, card)
	gitForLayoutTest(t, assignment.WorkingFolder, "reset", "--hard", candidate)
	saveAssembledCandidateFixture(t, cp, candidate)
	return assignment.WorkingFolder
}

// saveAssembledCandidateFixture supplies the durable outcome of the slice
// checker and assembler to tests of verification and report consumers.
func saveAssembledCandidateFixture(t *testing.T, cp *ControlPlane, candidate string) {
	t.Helper()
	build := mustOpenBuildFile(t, cp)
	workspace := cp.currentWorkspaceDir()
	tree := productionBuildGit(t, workspace, "rev-parse", candidate+"^{tree}")
	checkedAt := time.Now().UTC()
	build.AssembledCommit = candidate
	for i := range build.Slices {
		slice := &build.Slices[i]
		slice.State, slice.SliceCommit, slice.TreeDigest = "checked", candidate, tree
		slice.ProofDigest = computeSliceProofDigest(build.AttemptID, build.BaseGeneration,
			slice.ServiceKey, candidate, tree, "verification-fixture")
		slice.LastCheckAt = &checkedAt
	}
	// Candidate preflight also reads the assembly reference in Git.
	productionBuildGit(t, workspace, "update-ref",
		"refs/heads/"+testwriter.BuilderRole.Branch(build.Number), candidate)
	cp.mu.Lock()
	err := cp.cards.saveOpenBuild(build)
	cp.mu.Unlock()
	require.NoError(t, err)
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
	copy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.BuilderSlotRole(0),
		testwriter.SliceBranch(build.Number, build.Slices[0].ServiceKey), build.CurrentBaseCommit())
	require.NoError(t, err)
	record := loadMetadataRecord(t, cp, card.ChangeID)
	assignment, err := getBuilderMaterial(cp, asCaller(record.owner, CallerBuilder))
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
