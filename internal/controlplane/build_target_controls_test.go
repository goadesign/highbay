// This file tests owner actions on saved targets using temporary Git copies.
package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	suitecmd "github.com/goadesign/highbay/verify/suite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestVerifyBuildTargetWaitsForServiceStartupReview refuses the owner's
// verification of an assembled build whose service startup the owner has
// not reviewed yet. The build shows that review instead.
func TestVerifyBuildTargetWaitsForServiceStartupReview(t *testing.T) {
	t.Parallel()
	team := &mergeLifecycleTeam{teamServiceFixture: &teamServiceFixture{}}
	cp := newBuildControlPlane(t, Options{
		Team: &TeamBinding{Owner: "alice@example.com", Service: team}, HighbayVersion: "v0.4.1",
		BuildCacheDir: t.TempDir(), RunsDir: t.TempDir(),
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute},
	})
	user := asCaller("alice@example.com", CallerUser)
	repo := cp.currentWorkspaceDir()
	inventory := strings.Replace(shopInventoryFixture, `"composition":"highbay"`, `"composition":"project"`, 1)
	writeWorkspaceFiles(t, repo, map[string]string{
		"eval/go.mod":              "module example.com/shop/eval\n\ngo 1.27.3\n\nrequire github.com/goadesign/highbay v0.4.0\n",
		"gen/highbay_imports.json": inventory,
	})
	productionBuildGit(t, repo, "add", "--", "eval/go.mod", "gen/highbay_imports.json")
	productionBuildGit(t, repo, "commit", "-m", "Record the project command and existing test suite")
	card := buildableChange(t, cp, "refunds")
	saved := numberedTargetFixture(t, cp, card, 1)
	saved.Roles = buildRolesBuilderOnly
	saved.Targets[0].UsesExistingSuite = true
	saved.AssembledCommit = saved.Base
	saved.Slices[0].State = "checked"
	saved.Slices[0].SliceCommit = saved.Base
	tree := productionBuildGit(t, repo, "rev-parse", saved.Base+"^{tree}")
	saved.Slices[0].TreeDigest = tree
	saved.Slices[0].ProofDigest = computeSliceProofDigest(saved.AttemptID, 0, "shop", saved.Base, tree, "fixture")
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	target := genhighbay.BuildTargetID(saved.newestAcceptedTarget().ID)
	_, err := cp.VerifyBuildTarget(user, &genhighbay.VerifyBuildTargetPayload{TargetID: target})
	assertRefusalSays(t, err, "conflict", errStartupReviewNeeded.Error())
	blocked := mustStartedBuild(t, cp, user, card.ChangeID)
	require.NotNil(t, blocked.TargetProgress)
	assert.NotNil(t, blocked.TargetProgress.ServiceStartup)
}

// TestVerifyBuildTargetRecordsCurrentInputs verifies that the owner can
// produce fresh evidence for the exact saved candidate when the previous
// result is damaged. An obsolete target cannot start a check.
func TestVerifyBuildTargetRecordsCurrentInputs(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	saveAssembledCandidateFixture(t, f.cp, f.req.Plan.CandidateCommit)
	build := mustOpenBuildFile(t, f.cp)
	target := build.newestAcceptedTarget()
	user := asCaller("alice@example.com", CallerUser)
	request := &genhighbay.VerifyBuildTargetPayload{TargetID: genhighbay.BuildTargetID(target.ID)}
	require.NoError(t, os.WriteFile(filepath.Join(f.cfg.RunsDir, f.req.RunID, "result.json"), []byte("{"), 0o600))
	listRequest := &genhighbay.ListTargetVerificationsPayload{TargetID: request.TargetID}
	before, err := f.cp.ListTargetVerifications(user, listRequest)
	require.NoError(t, err)
	assert.True(t, before.UnreadableHoldsApproval)

	stale := *request
	stale.TargetID = genhighbay.BuildTargetID(strings.Repeat("f", 32))
	_, err = f.cp.VerifyBuildTarget(user, &stale)
	var changed *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &changed)
	assert.Equal(t, request.TargetID, changed.Target.ID)

	run, err := f.cp.VerifyBuildTarget(user, request)
	require.NoError(t, err)
	assert.NotEqual(t, f.req.RunID, run.RunID)
	assert.Equal(t, request.TargetID, run.TargetID)
	assert.Equal(t, f.req.Plan.CandidateCommit, run.CandidateCommit)
	assert.Equal(t, f.req.Plan.SuiteCommit, run.SuiteCommit)
	require.NoError(t, verifyrun.Wait(f.cfg.RunsDir, run.RunID))
	saved, _, err := verifyrun.Read(f.cfg.RunsDir, run.RunID)
	require.NoError(t, err)
	assert.Equal(t, f.req.StoryContext.Agreements, saved.StoryContext.Agreements)
	assert.Equal(t, []string{"shop"}, saved.StoryContext.CheckedServices)

	history, err := f.cp.ListTargetVerifications(user, listRequest)
	require.NoError(t, err)
	assert.False(t, history.UnreadableHoldsApproval)
	require.Len(t, history.Runs, 1)
	assert.Equal(t, run.RunID, history.Runs[0].RunID)
	require.Len(t, history.UnreadableRuns, 1)
	assert.Equal(t, f.req.RunID, history.UnreadableRuns[0].RunID)
}

// TestApproveAndMergeExistingSuite binds approval and merge to the committed
// project suite and required Story tests of a specification-only build.
func TestApproveAndMergeExistingSuite(t *testing.T) {
	t.Parallel()
	cp, build, repo, otherSuite := existingStorySuiteBuild(t)
	user := asCaller("alice@example.com", CallerUser)
	candidate := build.AssembledCommit
	request := func(suiteCommit string, coversStory bool) *mergeSelection {
		report := passingReport(t, build.RequestRevision, candidate, reportSpec{
			SuiteID: "shop_acceptance", SuiteCommit: suiteCommit, Environment: "sim",
			Artifacts: map[string]string{"shop": "d1"},
		})
		if coversStory {
			report = coveringRefundReport(t, report)
		}
		run := writeTargetVerificationFixture(t, cp, build, report)
		return &mergeSelection{
			ChangeID: run.ChangeID, RequestRevision: run.Plan.RequestRevision,
			CandidateCommit: candidate, ReportDigest: report.Digest, TargetBranch: "project",
			TargetID: genhighbay.BuildTargetID(run.StoryContext.TargetID), RunID: run.RunID, ExpectedHeadCommit: build.Base,
		}
	}
	_, err := testApproveMerge(t, cp, user, request(otherSuite, true))
	assertRefusalSays(t, err, "unprocessable", "The saved verification ran a different suite")
	require.Equal(t, build.Base, productionBuildGit(t, repo, "rev-parse", "refs/heads/project"))

	incomplete := request(build.Base, false)
	review, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: incomplete.RunID})
	require.NoError(t, err)
	story, ok := review.Review.StoryContext.AsRecorded()
	require.True(t, ok)
	mapping, ok := story.Mapping.AsMapped()
	require.True(t, ok)
	require.Len(t, mapping.RequiredTests, 1)
	assert.Equal(t, "refund_over_limit", mapping.RequiredTests[0].Scenario)
	assert.Equal(t, []string{"check_01"}, mapping.RequiredTests[0].ExampleIds)
	completed, ok := review.State.AsCompleted()
	require.True(t, ok)
	assert.True(t, completed.Report.Passed, "preserve the suite's own verdict")
	assert.Equal(t, incomplete.ReportDigest, completed.Report.ReportDigest)
	assert.Equal(t, genhighbay.RunApprovalObservationKindBlocked, review.Review.Approval.Kind())
	require.Len(t, completed.MissingRequiredTests, 1)
	assert.Equal(t, "refund-over-limit", completed.MissingRequiredTests[0].FlowKey)
	_, err = testApproveMerge(t, cp, user, incomplete)
	assertRefusalSays(t, err, "unprocessable", requiredStoryVerification)
	assert.Equal(t, build.Base, productionBuildGit(t, repo, "rev-parse", "refs/heads/project"))
	open := mustStartedBuild(t, cp, user, build.ChangeID)
	require.NotNil(t, open.TargetProgress.Verification)
	assert.Equal(t, "failed", open.TargetProgress.Verification.LatestAttempt.State)
	assert.Empty(t, open.TargetProgress.Verification.LatestAttempt.FailureReasons)
	require.NotNil(t, open.TargetProgress.Verification.LatestAttempt.MissingRequiredTestCount)
	assert.Equal(t, len(completed.MissingRequiredTests), *open.TargetProgress.Verification.LatestAttempt.MissingRequiredTestCount)

	selected := request(build.Base, true)
	landing, err := testApproveMerge(t, cp, user, selected)
	require.NoError(t, err)
	assert.Equal(t, selected.RunID, landing.RunID)
	assert.Equal(t, landing.HeadCommit, productionBuildGit(t, repo, "rev-parse", "refs/heads/project"))
	assert.FileExists(t, filepath.Join(cp.currentWorkspaceDir(), "updated.txt"))
	assertNoBuildSaved(t, cp, build.ChangeID)
}

// TestMixedReusedSuiteRepairsFailedScenariosFirst verifies that a Builder
// repairs a public failure using the same suite before a Tester adds coverage.
func TestMixedReusedSuiteRepairsFailedScenariosFirst(t *testing.T) {
	t.Parallel()
	cp, build, repo, _ := existingStorySuiteBuild(t)
	user := asCaller("alice@example.com", CallerUser)
	builder := asCaller("alice@example.com", CallerBuilder)
	principal, ok := PrincipalFromContext(builder)
	require.True(t, ok)
	spec := reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: build.existingSuiteCommit(), Environment: "sim",
		Artifacts: map[string]string{"shop": "d1"},
	}
	const diagnostic = "services/shop rejected a valid request"
	writeMixedFailure := func(candidate buildFile) verifyrun.Request {
		report := passingReport(t, candidate.RequestRevision, candidate.AssembledCommit, spec)
		failedCase := &report.Evidence.Scenarios[0]
		failedCase.Passed = false
		failedCase.Result.Checks[0].Passed = false
		failedCase.Result.Checks[0].Diagnostic = diagnostic
		failed, err := verify.Assemble(report.Binding, report.Suite, report.Evidence, suitecmd.ExitFailed)
		require.NoError(t, err)
		require.False(t, failed.Passed)
		return writeTargetVerificationFixture(t, cp, candidate, failed)
	}

	// A previous pass without the required flow cannot hide a newer failure.
	earlier := passingReport(t, build.RequestRevision, build.AssembledCommit, spec)
	writeTargetVerificationFixture(t, cp, build, earlier)
	failed := writeMixedFailure(build)
	cp.reconcileAutoVerification(t.Context())
	require.Equal(t, build.Targets, mustOpenBuildFile(t, cp).Targets)
	team, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(team.Unread, func(work AssignmentGeneration) bool {
		return work.Owed() && work.Role == "builder" && work.NoticeKind == NoticeVerificationRepair
	}))
	assert.False(t, team.TestWriterHasWork)
	progress := mustStartedBuild(t, cp, user, build.ChangeID).TargetProgress
	require.NotNil(t, progress)
	require.NotNil(t, progress.Verification)
	attempt := progress.Verification.LatestAttempt
	require.Equal(t, failed.RunID, attempt.RunID)
	require.NotNil(t, attempt.MissingRequiredTestCount)
	assert.Equal(t, 1, *attempt.MissingRequiredTestCount)
	require.Len(t, attempt.FailureReasons, 1)
	assert.Equal(t, diagnostic, attempt.FailureReasons[0].Reason)
	require.NotNil(t, attempt.FailureReasons[0].Check)
	assert.Equal(t, "a", attempt.FailureReasons[0].Check.ScenarioID)

	_, err = testwriter.MakeCopy(t.Context(), cp.currentWorkspaceDir(), testwriter.BuilderSlotRole(0),
		testwriter.SliceBranch(build.Number, "shop"), build.AssembledCommit)
	require.NoError(t, err)
	assignment, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, []string{diagnostic}, assignment.Findings)
	reopened := mustOpenBuildFile(t, cp)
	assert.Equal(t, failed.RunID, reopened.LastRepairedRunID)
	assert.Equal(t, build.Targets, reopened.Targets)
	assert.Empty(t, reopened.AssembledCommit)
	assert.Equal(t, "active", reopened.Slices[0].State)

	// Record the repaired assembly and check the suite selection used by verification.
	candidate := commitStudioMutation(t, repo, build.AssembledCommit, testwriter.BuilderRole.Branch(build.Number), map[string]string{
		"services/shop/updated.txt": "Accept the valid request.\n",
	})
	saveAssembledCandidateFixture(t, cp, candidate)
	repaired := mustOpenBuildFile(t, cp)
	cp.mu.RLock()
	selection, err := cp.testsChoice(Principal{ID: principal.ID, Kind: CallerUser}, repaired.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	assert.Equal(t, failed.Plan.SuiteCommit, selection.commit)
	assert.Equal(t, build.Targets, repaired.Targets)

	// An earlier failure on the repaired candidate cannot reopen Builder work
	// alongside the replacement prompted by its latest passing report.
	writeMixedFailure(repaired)
	passed := passingReport(t, repaired.RequestRevision, candidate, spec)
	writeTargetVerificationFixture(t, cp, repaired, passed)
	require.NoError(t, reopenBuilderRepairForTest(cp, builder, principal, build.ChangeID, cp.currentWorkspaceDir()))
	stillChecked := mustOpenBuildFile(t, cp)
	assert.Equal(t, failed.RunID, stillChecked.LastRepairedRunID)
	assert.Equal(t, repaired.Slices, stillChecked.Slices)

	cp.reconcileAutoVerification(t.Context())
	replacement := mustOpenBuildFile(t, cp)
	require.Len(t, replacement.Targets, 2)
	assert.Equal(t, build.Targets[0], replacement.Targets[0])
	assert.False(t, replacement.Targets[1].UsesExistingSuite)
	assert.Equal(t, candidate, replacement.AssembledCommit)
	assert.Equal(t, repaired.Slices, replacement.Slices)
	assert.Equal(t, testsAssigned, replacement.TestWriter.State)
}

// TestVerificationFailureReasonsExplainUnsuccessfulReports checks that a
// rejected report gives the owner a reason even without a failed public check.
func TestVerificationFailureReasonsExplainUnsuccessfulReports(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		edit   func(*verify.Report)
		reason string
	}{
		{"failed exit", func(report *verify.Report) {
			report.SuiteExit = suitecmd.ExitFailed
		}, "The test suite reported a failure."},
		{"suite error", func(report *verify.Report) {
			report.Evidence.Error = "Private evaluator detail"
		}, "The test suite could not finish."},
		{"absent result", func(report *verify.Report) {
			report.Evidence.Scenarios = report.Evidence.Scenarios[1:]
		}, "An acceptance test did not run."},
		{"private failure", func(report *verify.Report) {
			failed := &report.Evidence.Scenarios[1]
			failed.Passed = false
			failed.Result.Checks[0].Passed = false
			failed.Result.Checks[0].Diagnostic = "Private check detail"
		}, "A private acceptance test did not pass."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := passingReport(t, "revision", "candidate", reportSpec{
				SuiteID: "shop_acceptance", SuiteCommit: "tests", Environment: "sim",
				Artifacts: map[string]string{"shop": "d1"},
			})
			tc.edit(&report)
			failed, err := verify.Assemble(report.Binding, report.Suite, report.Evidence, report.SuiteExit)
			require.NoError(t, err)
			require.False(t, failed.Passed)
			attempt, err := buildVerificationAttempt(buildFile{}, verifyrun.Run{
				State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: failed},
			}, 1, true)
			require.NoError(t, err)
			assert.Equal(t, []*genhighbay.VerificationFailure{{Reason: tc.reason}}, attempt.FailureReasons)
		})
	}
}

// TestReconcileMissingStoryTestsKeepsCheckedWork exercises recovery of an
// existing completed report. A paused build does not accept worker changes,
// and a repeated reconciliation leaves the one successor in place.
func TestReconcileMissingStoryTestsKeepsCheckedWork(t *testing.T) {
	t.Parallel()
	cp, build, repo, _ := existingStorySuiteBuild(t)
	team := cp.team.Service.(*teamServiceFixture)
	team.mu.Lock()
	team.register = func(_ context.Context, folders BuildFolders) error {
		assert.IsType(t, TestWriterForTarget{}, folders)
		return errors.New("fixture Tester registration stopped")
	}
	team.mu.Unlock()
	report := passingReport(t, build.RequestRevision, build.AssembledCommit, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: build.Base, Environment: "sim",
		Artifacts: map[string]string{"shop": "d1"},
	})
	priorReport := passingReport(t, build.RequestRevision, build.AssembledCommit, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: build.Base, Environment: "sim",
		Artifacts: map[string]string{"shop": "d1"},
	})
	prior := writeTargetVerificationFixture(t, cp, build, coveringRefundReport(t, priorReport))
	run := writeTargetVerificationFixture(t, cp, build, report)

	build.Paused = true
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})
	cp.reconcileAutoVerification(t.Context())
	require.Equal(t, build.Targets, mustOpenBuildFile(t, cp).Targets)

	build.Paused = false
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})
	require.NoError(t, cp.resumeSavedBuildSetup())
	require.EventuallyWithT(t, func(check *assert.CollectT) {
		cp.mu.RLock()
		current, _, err := cp.cards.loadOpenBuild()
		cp.mu.RUnlock()
		if assert.NoError(check, err) && assert.Len(check, current.Targets, 2) {
			assert.Equal(check, "stopped", current.TargetSetup.State, current.TargetSetup.Reason)
			assert.Contains(check, current.TargetSetup.Reason, "fixture Tester registration stopped")
		}
	}, 5*time.Second, 10*time.Millisecond)
	user := asCaller("alice@example.com", CallerUser)
	stopped := mustOpenBuildFile(t, cp)
	oldTarget := genhighbay.BuildTargetID(build.Targets[0].ID)
	newTarget := genhighbay.BuildTargetID(stopped.Targets[1].ID)
	_, err := cp.FinishBuildSetup(user, &genhighbay.FinishBuildSetupPayload{TargetID: oldTarget})
	var changed *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &changed)
	assert.Equal(t, newTarget, changed.Target.ID)

	team.mu.Lock()
	team.register = nil
	team.mu.Unlock()
	retried, err := cp.FinishBuildSetup(user, &genhighbay.FinishBuildSetupPayload{TargetID: newTarget})
	require.NoError(t, err)
	assert.Equal(t, newTarget, retried.Target.ID)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, retried.Setup.Progress.Kind())
	cp.reconcileAutoVerification(t.Context())

	repaired := mustOpenBuildFile(t, cp)
	require.Len(t, repaired.Targets, 2)
	assert.Equal(t, build.Targets[0], repaired.Targets[0])
	assert.Equal(t, build.Number, repaired.Number)
	assert.Equal(t, build.BaseGeneration, repaired.BaseGeneration)
	assert.Equal(t, build.BaseCommits, repaired.BaseCommits)
	assert.Equal(t, build.AssembledCommit, repaired.AssembledCommit)
	assert.Equal(t, build.Slices, repaired.Slices)
	assert.Equal(t, build.WorkerSlots, repaired.WorkerSlots)
	assert.Equal(t, build.Targets[0].Agreements, repaired.Targets[1].Agreements)
	assert.False(t, repaired.Targets[1].UsesExistingSuite)
	assert.Equal(t, "ready", repaired.TargetSetup.State, repaired.TargetSetup.Reason)
	assert.Equal(t, testsAssigned, repaired.TestWriter.State)
	assert.Equal(t, build.Base, productionBuildGit(t, repo, "rev-parse", "refs/heads/project"))
	assignment, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, assignment.BuilderHasWork)
	assert.True(t, assignment.TestWriterHasWork)
	runs, _, err := verifyrun.List(cp.runsDir, run.Owner, run.ChangeID)
	require.NoError(t, err)
	require.Len(t, runs, 2)
	assert.Equal(t, run.RunID, runs[0].Request.RunID)
	assert.Equal(t, report.Digest, runs[0].State.Report.Digest)
	assert.Equal(t, prior.RunID, runs[1].Request.RunID)
	assert.True(t, runs[1].Passed(), "the earlier passing report remains readable")

	// If a suite the Tester accepted later omits a case at execution time,
	// it still cannot approve. An existing Tester assignment cannot spawn
	// another tests-only target in response to the same verification result.
	tests := commitStudioMutation(t, repo, build.Base, testwriter.TestsRole.Branch(build.Number), map[string]string{
		"eval/acceptance/replacement.go": "package acceptance\n",
	})
	acceptTests(t, cp, build.ChangeID, tests)
	repaired = mustOpenBuildFile(t, cp)
	replacement := passingReport(t, build.RequestRevision, build.AssembledCommit, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: tests, Environment: "sim",
		Artifacts: map[string]string{"shop": "d1"},
	})
	replacementRun := writeTargetVerificationFixture(t, cp, repaired, replacement)
	cp.reconcileAutoVerification(t.Context())
	again := mustOpenBuildFile(t, cp)
	assert.Equal(t, repaired.Targets, again.Targets)
	assert.Equal(t, tests, again.TestWriter.Commit)
	newReview, err := cp.ReviewVerification(user, &genhighbay.ReviewVerificationPayload{RunID: replacementRun.RunID})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.RunApprovalObservationKindBlocked, newReview.Review.Approval.Kind())
}

// TestUnpublishedStoryTestReplacementRetriesOnResume checks that an owner
// can recover from an unwritable staging file without replacing the old suite.
func TestUnpublishedStoryTestReplacementRetriesOnResume(t *testing.T) {
	t.Parallel()
	cp, build, _, _ := existingStorySuiteBuild(t)
	user := asCaller("alice@example.com", CallerUser)
	target := genhighbay.BuildTargetID(build.Targets[0].ID)
	report := passingReport(t, build.RequestRevision, build.AssembledCommit, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: build.existingSuiteCommit(), Environment: "sim",
		Artifacts: map[string]string{"shop": "d1"},
	})
	writeTargetVerificationFixture(t, cp, build, report)

	staging := filepath.Join(cp.cards.dir, openBuildStagingFile)
	require.NoError(t, os.Mkdir(staging, 0o700))
	cp.reconcileAutoVerification(t.Context())

	assert.Equal(t, build.Targets, mustOpenBuildFile(t, cp).Targets)
	progress := mustStartedBuild(t, cp, user, build.ChangeID).TargetProgress
	require.NotNil(t, progress)
	require.NotNil(t, progress.Verification)
	require.NotNil(t, progress.Verification.LatestAttempt.MissingRequiredTestCount)
	assert.Equal(t, 1, *progress.Verification.LatestAttempt.MissingRequiredTestCount)
	assert.Equal(t, target, progress.Target.ID)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, progress.Setup.Progress.Kind())
	assigned, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, assigned.TestWriterHasWork)

	require.NoError(t, os.Remove(staging))
	paused, err := cp.PauseBuild(user, &genhighbay.PauseBuildPayload{TargetID: target})
	require.NoError(t, err)
	assert.True(t, paused.Paused)
	resumed, resumeErr := cp.ResumeBuild(user, &genhighbay.ResumeBuildPayload{TargetID: target})
	cp.work.wait(checkWork)
	replacement := mustOpenBuildFile(t, cp)
	require.Len(t, replacement.Targets, 2)
	assert.Equal(t, build.Targets[0], replacement.Targets[0])
	assert.Equal(t, build.AssembledCommit, replacement.AssembledCommit)
	assert.False(t, replacement.Paused)
	assert.Equal(t, "ready", replacement.TargetSetup.State, replacement.TargetSetup.Reason)
	// Resume returns the unpaused target, or names the successor if the
	// scheduled reconciliation publishes it before Resume's final read.
	if resumeErr != nil {
		var changed *genhighbay.BuildTargetChanged
		require.ErrorAs(t, resumeErr, &changed)
		require.NotNil(t, changed.Target)
		assert.Equal(t, genhighbay.BuildTargetID(replacement.Targets[1].ID), changed.Target.ID)
	} else {
		assert.Equal(t, target, resumed.Target.ID)
		assert.False(t, resumed.Paused)
	}
	assigned, err = cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, assigned.TestWriterHasWork)
}

// TestPublishedStoryTestReplacementOffersSetupRetry checks that a failed
// directory flush leaves the visible successor stopped and retryable.
func TestPublishedStoryTestReplacementOffersSetupRetry(t *testing.T) {
	t.Parallel()
	cp, build, _, _ := existingStorySuiteBuild(t)
	user := asCaller("alice@example.com", CallerUser)
	principal, ok := PrincipalFromContext(user)
	require.True(t, ok)
	report := passingReport(t, build.RequestRevision, build.AssembledCommit, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: build.existingSuiteCommit(), Environment: "sim",
		Artifacts: map[string]string{"shop": "d1"},
	})
	run := writeTargetVerificationFixture(t, cp, build, report)
	syncFailure := errors.New("fixture could not flush the replacement target")
	cp.mu.Lock()
	syncBuildDir := cp.cards.syncBuildDir
	failSync := true
	cp.cards.syncBuildDir = func(dir *os.File) error {
		if failSync {
			failSync = false
			return syncFailure
		}
		return syncBuildDir(dir)
	}
	cp.mu.Unlock()

	err := cp.prepareMissingStoryTests(user, principal, build, run.RunID)
	require.ErrorIs(t, err, syncFailure)
	replacement := mustOpenBuildFile(t, cp)
	require.Len(t, replacement.Targets, 2)
	assert.Equal(t, build.Targets[0], replacement.Targets[0])
	assert.Equal(t, build.AssembledCommit, replacement.AssembledCommit)
	target := genhighbay.BuildTargetID(replacement.Targets[1].ID)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.OpenBuild)
	progress := workspace.OpenBuild.TargetProgress
	require.NotNil(t, progress)
	assert.Equal(t, target, progress.Target.ID)
	stopped, ok := progress.Setup.Progress.AsStopped()
	require.True(t, ok, "the published target exposes Retry build setup")
	assert.Equal(t, "prepare_workers", stopped.Step)
	assert.Contains(t, stopped.Reason, "could not finish saving")
	team := cp.team.Service.(*teamServiceFixture)
	team.mu.Lock()
	beforeRetry := slices.Clone(team.calls)
	team.mu.Unlock()
	assert.NotContains(t, beforeRetry, "register")
	assert.NotContains(t, beforeRetry, "start")

	cp.reconcileAutoVerification(t.Context())
	assert.Equal(t, replacement.Targets, mustOpenBuildFile(t, cp).Targets)
	retried, err := cp.FinishBuildSetup(user, &genhighbay.FinishBuildSetupPayload{TargetID: target})
	require.NoError(t, err)
	assert.Equal(t, target, retried.Target.ID)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, retried.Setup.Progress.Kind())
	assigned, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, assigned.TestWriterHasWork)
	team.mu.Lock()
	registrations := slices.DeleteFunc(slices.Clone(team.calls), func(call string) bool {
		return call != "register"
	})
	team.mu.Unlock()
	assert.Equal(t, []string{"register"}, registrations)
}

// coveringRefundReport records the named Story test on the same bound suite
// and candidate used by the fixture.
func coveringRefundReport(t *testing.T, report verify.Report) verify.Report {
	t.Helper()
	report.Suite.Scenarios[0].ID = "refund_over_limit"
	report.Evidence.Scenarios[0].ID = "refund_over_limit"
	complete, err := verify.Assemble(report.Binding, report.Suite, report.Evidence, report.SuiteExit)
	require.NoError(t, err)
	return complete
}

// TestSetupContinuesAfterAPublishedSave follows a build whose setup save
// other reads see but whose flush failed, as a disk error leaves it: Highbay
// treats the step as taken. A ready build still starts automatic
// verification, which here finds the Story tests a passing report lacks. Retry
// build setup then starts the Tester after its start_workers step, instead of
// stopping that step, and its answer is a fault that names the restart risk.
func TestSetupContinuesAfterAPublishedSave(t *testing.T) {
	t.Parallel()
	cp, build, _, _ := existingStorySuiteBuild(t)
	team := cp.team.Service.(*teamServiceFixture)
	team.mu.Lock()
	team.register = func(context.Context, BuildFolders) error {
		return errors.New("fixture Tester registration stopped")
	}
	team.mu.Unlock()
	report := passingReport(t, build.RequestRevision, build.AssembledCommit, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: build.Base, Environment: "sim",
		Artifacts: map[string]string{"shop": "d1"},
	})
	writeTargetVerificationFixture(t, cp, build, report)
	build.TargetSetup = buildTargetSetup{State: "preparing", Step: "start_workers"}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})

	failBuildFlushOf(cp, func(saved buildFile) bool { return saved.TargetSetup.State == "ready" })
	err := cp.saveBuildTargetSetup(build.Targets[0].ID, buildTargetSetup{State: "ready"})
	require.Error(t, err)
	require.True(t, savePublished(err))
	cp.work.wait(checkWork)
	stopped := mustOpenBuildFile(t, cp)
	require.Len(t, stopped.Targets, 2, "automatic verification added the missing Story tests")
	require.Equal(t, "stopped", stopped.TargetSetup.State, stopped.TargetSetup.Reason)

	team.mu.Lock()
	team.register = nil
	team.mu.Unlock()
	starts := team.workerStarts()
	failBuildFlushOf(cp, func(saved buildFile) bool { return saved.TargetSetup.Step == "start_workers" })
	user := asCaller("alice@example.com", CallerUser)
	_, err = cp.FinishBuildSetup(user, &genhighbay.FinishBuildSetupPayload{
		TargetID: genhighbay.BuildTargetID(stopped.Targets[1].ID),
	})
	assertRefusalSays(t, err, "fault",
		"Highbay finished this build's setup, but a disk error means restarting this computer can undo it.")
	finished := mustOpenBuildFile(t, cp)
	assert.Equal(t, "ready", finished.TargetSetup.State, finished.TargetSetup.Reason)
	assert.Equal(t, starts+1, team.workerStarts(), "the Tester started once")
}

// existingStorySuiteBuild supplies a checked candidate and an unchanged public
// Story on a target that selects the committed project suite.
func existingStorySuiteBuild(t *testing.T) (*ControlPlane, buildFile, string, string) {
	t.Helper()
	layout := newLayoutRepo(t, filepath.Join(realTempDir(t), "repo"))
	productionBuildGit(t, layout.workspace, "switch", "-c", "project", layout.candidate)
	cp := newBuildControlPlane(t, Options{
		WorkspaceDir: layout.workspace, RunsDir: realTempDir(t), BuildCacheDir: realTempDir(t),
		WrittenTestRuns: &WrittenTestRuns{ReportDir: realTempDir(t), Timeout: time.Minute},
	})
	stories := refundStory("Manager reviews refunds over the limit")
	stories[0].Flows[0].ExampleIDs = []string{"check_01"}
	card := saveBuildStoryCard(t, cp, "keep-existing-suite", StatusConfirmed, stories)
	build := numberedTargetFixture(t, cp, card, 1)
	build.Roles = buildRolesBuilderOnly
	build.Targets[0].UsesExistingSuite = true
	repo := filepath.Dir(filepath.Dir(layout.workspace))
	candidate := commitStudioMutation(t, repo, build.Base, testwriter.BuilderRole.Branch(1), map[string]string{
		"services/shop/updated.txt": "Apply the updated specification.\n",
	})
	tree := productionBuildGit(t, repo, "rev-parse", candidate+"^{tree}")
	build.AssembledCommit = candidate
	build.Slices[0].State = "checked"
	build.Slices[0].SliceCommit = candidate
	build.Slices[0].TreeDigest = tree
	build.Slices[0].ProofDigest = computeSliceProofDigest(build.AttemptID, 0, "shop", candidate, tree, "fixture")
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})
	return cp, build, repo, layout.tests
}

// TestRunChecksAgainAfterItsSave opens a checks-only build whose saves fail.
// A failure before the build's save publishes it saves nothing and is the
// declared unavailable. Once that save publishes the build, its setup runs:
// a failed flush of the build's save, or of the setup's ready save, still
// starts the Tester, and the answer is a fault that names the restart risk.
// Another action that replaces the new build's target before Highbay reads it
// back is a fault too, since run_checks_again declares no target_changed.
func TestRunChecksAgainAfterItsSave(t *testing.T) {
	t.Parallel()
	user := asCaller("alice@example.com", CallerUser)
	open := func(t *testing.T) (*ControlPlane, *teamServiceFixture, *genhighbay.RunChecksAgainPayload, string) {
		t.Helper()
		layout := newLayoutRepo(t, filepath.Join(realTempDir(t), "repo"))
		productionBuildGit(t, layout.workspace, "switch", "-c", "project", layout.candidate)
		cp := newBuildControlPlane(t, Options{
			WorkspaceDir: layout.workspace, CardsDir: t.TempDir(), RunsDir: t.TempDir(),
			BuildCacheDir: t.TempDir(), HighbayVersion: testHighbayVersion,
			WrittenTestRuns: &WrittenTestRuns{
				ReportDir: t.TempDir(), Timeout: time.Minute, Command: []string{"/bin/sh", "-c", "exit 0", "sh"},
			},
		})
		checks := numberedTargetFixture(t, cp, buildableChange(t, cp, "check-refunds"), 1)
		saveProjectTargetFixture(t, cp, projectBuilds{Finished: []finishedBuild{{
			Number: 1, ChangeID: checks.ChangeID, StartedAt: checks.StartedAt, ChecksOnly: true,
			Merge:   &buildMerge{TargetID: checks.Targets[0].ID, RunID: "passed-checks"},
			Targets: []buildTarget{*checks.newestAcceptedTarget()},
		}}})
		request := &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(checks.AttemptID)}
		return cp, cp.team.Service.(*teamServiceFixture), request, checks.ChangeID
	}
	assertReadyChecks := func(t *testing.T, cp *ControlPlane, team *teamServiceFixture) {
		t.Helper()
		view, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.Empty(t, view.CheckableMerges)
		require.NotNil(t, view.OpenBuild)
		require.NotNil(t, view.OpenBuild.TargetProgress)
		assert.Equal(t, genhighbay.BuildSetupStateKindReady, view.OpenBuild.TargetProgress.Setup.Progress.Kind(),
			"the published build's setup ran")
		assert.True(t, mustOpenBuildFile(t, cp).TestWriterOnly)
		assert.Equal(t, 1, team.workerStarts(), "the Tester started once")
	}

	t.Run("build save", func(t *testing.T) {
		t.Parallel()
		cp, team, request, changeID := open(t)
		// A directory where the save stages the record fails it before the rename.
		staging := filepath.Join(cp.cards.dir, openBuildStagingFile)
		require.NoError(t, os.Mkdir(staging, 0o700))
		_, err := cp.RunChecksAgain(user, request)
		assertRefused(t, err, "unavailable")
		assertNoBuildSaved(t, cp, changeID)
		require.NoError(t, os.Remove(staging))

		failNextBuildFlush(cp)
		_, err = cp.RunChecksAgain(user, request)
		assertRefusalSays(t, err, "fault",
			"Highbay opened a checks-only build for these changes, but a disk error means restarting this computer can undo it.")
		assertReadyChecks(t, cp, team)
	})

	t.Run("setup's ready save", func(t *testing.T) {
		t.Parallel()
		cp, team, request, _ := open(t)
		failBuildFlushOf(cp, func(saved buildFile) bool { return saved.TargetSetup.State == "ready" })
		_, err := cp.RunChecksAgain(user, request)
		assertRefusalSays(t, err, "fault",
			"Highbay finished this build's setup, but a disk error means restarting this computer can undo it.")
		assertReadyChecks(t, cp, team)
	})

	t.Run("another action's target", func(t *testing.T) {
		t.Parallel()
		cp, team, request, _ := open(t)
		team.mu.Lock()
		team.register = func(context.Context, BuildFolders) error {
			// Another action queues the next target while the setup runs.
			cp.mu.Lock()
			defer cp.mu.Unlock()
			saved, _, err := cp.cards.loadOpenBuild()
			if err != nil {
				return err
			}
			current := saved.newestAcceptedTarget()
			next := buildTargetTransition{buildTarget: *current, PredecessorID: current.ID}
			next.ID = strings.Repeat("e", 32)
			saved.PendingTargets = append(saved.PendingTargets, next)
			return cp.cards.saveOpenBuild(saved)
		}
		team.mu.Unlock()
		_, err := cp.RunChecksAgain(user, request)
		assertRefusalSays(t, err, "fault",
			"Highbay opened a checks-only build for these changes, but another action changed it before Highbay read it back.")
		assert.Zero(t, team.workerStarts(), "the replaced target starts nobody")
	})
}

// TestRunChecksAgain recognizes exact prior merges and keeps the original
// merge when the current checkout starts a new checks-only build.
func TestRunChecksAgain(t *testing.T) {
	t.Parallel()
	layout := newLayoutRepo(t, filepath.Join(realTempDir(t), "repo"))
	productionBuildGit(t, layout.workspace, "switch", "-c", "project", layout.candidate)
	runsDir, reportDir := t.TempDir(), t.TempDir()
	opts := Options{
		WorkspaceDir: layout.workspace, CardsDir: t.TempDir(), RunsDir: runsDir,
		BuildCacheDir: t.TempDir(), HighbayVersion: testHighbayVersion,
		WrittenTestRuns: &WrittenTestRuns{
			ReportDir: reportDir, Timeout: time.Minute,
			Command: []string{"/bin/sh", "-c", "exit 0", "sh"},
		},
	}
	cp := newBuildControlPlane(t, opts)
	user := asCaller("alice@example.com", CallerUser)
	checksCard := buildableChange(t, cp, "check-refunds")
	serviceCard := buildableChange(t, cp, "implement-refunds")
	checks := numberedTargetFixture(t, cp, checksCard, 1)
	services := numberedTargetFixture(t, cp, serviceCard, 2)
	prior := projectBuilds{Finished: []finishedBuild{
		{Number: 1, ChangeID: checks.ChangeID, StartedAt: checks.StartedAt, Merge: &buildMerge{TargetID: checks.Targets[0].ID, RunID: "passed-checks"}, ChecksOnly: true,
			Targets: []buildTarget{*checks.newestAcceptedTarget()}},
		{Number: 2, ChangeID: services.ChangeID, StartedAt: services.StartedAt, Merge: &buildMerge{TargetID: services.Targets[0].ID, RunID: "passed-services"},
			Targets: []buildTarget{*services.newestAcceptedTarget()}},
	}}
	saveProjectTargetFixture(t, cp, prior)
	request := &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(checks.AttemptID)}
	priorLanding := &genhighbay.MergedChange{
		ChangeID: checksCard.ChangeID, RequestRevision: checksCard.RequestRevision, Summary: checksCard.Summary,
		TargetID: request.TargetID, RunID: "passed-checks",
	}

	// Restart with the operator's evaluator after a recorded written-test
	// landing. A request cannot open work for a Tester this project won't use.
	require.NoError(t, cp.Close())
	stored := opts
	stored.WrittenTestRuns = nil
	stored.Verification = &VerificationConfig{RunsDir: runsDir}
	cp = newBuildControlPlane(t, stored)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, view.CheckableMerges)
	assert.Contains(t, view.Merged, priorLanding)
	assertChecksAgainRefusesWithoutChanges(t, cp, user, request, "conflict", "uses a stored evaluator")
	require.NoError(t, cp.Close())
	cp = newBuildControlPlane(t, opts)
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, view.CheckableMerges, 1)
	assert.Equal(t, request.TargetID, view.CheckableMerges[0].ID)
	assert.Contains(t, view.Merged, priorLanding)

	for _, tc := range []struct{ name, id, refusal string }{
		{"missing", strings.Repeat("f", 32), "not_found"},
		{"merged service", services.AttemptID, "conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cp.RunChecksAgain(user, &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(tc.id)})
			assertRefused(t, err, tc.refusal)
			assertNoBuildSaved(t, cp, checks.ChangeID)
		})
	}
	repo := cp.currentWorkspaceDir()
	writeWorkspaceFiles(t, repo, map[string]string{"current.txt": "check the current project\n"})
	productionBuildGit(t, repo, "add", "current.txt")
	productionBuildGit(t, repo, "commit", "-m", "Advance the project after the merge")
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	result, err := cp.RunChecksAgain(user, request)
	require.NoError(t, err)
	assert.NotEqual(t, request.TargetID, result.Target.ID)
	assert.Equal(t, commit, result.Target.ProjectCommit)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, result.Setup.Progress.Kind())
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Contains(t, view.Merged, priorLanding)
	current := mustOpenBuildFile(t, cp)
	assert.Equal(t, 3, current.Number)
	assert.True(t, current.TestWriterOnly)
	assert.Equal(t, commit, current.AssembledCommit)
	before := readBuildFile(t, cp, checks.ChangeID)
	_, err = cp.RunChecksAgain(user, request)
	assertRefusalSays(t, err, "conflict", "Finish the open build")
	assert.Equal(t, before, readBuildFile(t, cp, checks.ChangeID))

	testRequest := &genhighbay.VerifyBuildTargetPayload{TargetID: result.Target.ID}
	_, err = cp.VerifyBuildTarget(user, testRequest)
	assertRefusalSays(t, err, "conflict", "This build's tests aren't accepted yet. The Tester writes the required tests and reports them finished.")
	testsCopy, err := testwriter.MakeCopy(user, repo, testwriter.TestsRole, testwriter.TestsRole.Branch(current.Number), commit)
	require.NoError(t, err)
	writeWorkspaceFiles(t, testsCopy.Project(), map[string]string{"eval/acceptance/recheck.go": "package acceptance\n"})
	productionBuildGit(t, testsCopy.Project(), "add", "eval/acceptance/recheck.go")
	productionBuildGit(t, testsCopy.Project(), "commit", "-m", "Record the repeated check")
	tests := productionBuildGit(t, testsCopy.Project(), "rev-parse", "HEAD")
	acceptTests(t, cp, checks.ChangeID, tests)

	run, err := cp.VerifyBuildTarget(user, testRequest)
	require.NoError(t, err)
	assert.Equal(t, commit, run.CandidateCommit)
	assert.Equal(t, tests, run.SuiteCommit)
	require.NoError(t, verifyrun.Wait(runsDir, run.RunID))
	saved, _, err := verifyrun.Read(runsDir, run.RunID)
	require.NoError(t, err)
	report := passingReport(t, run.RequestRevision, commit, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: tests, Environment: "sim",
		Artifacts: map[string]string{"shop": "d1"},
	})
	writeStudioRunOnDisk(t, runsDir, reportDir, verifyrun.Run{
		Request: saved, State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: report},
	})
	landing, err := testApproveMerge(t, cp, user, &mergeSelection{
		ChangeID: checks.ChangeID, RequestRevision: run.RequestRevision,
		CandidateCommit: commit, ReportDigest: report.Digest, TargetBranch: "project",
		TargetID: result.Target.ID, RunID: run.RunID, ExpectedHeadCommit: commit,
	})
	require.NoError(t, err)
	assert.Equal(t, run.RunID, landing.RunID)
	assert.FileExists(t, filepath.Join(repo, "eval", "acceptance", "recheck.go"))
	history, err := cp.ListTargetVerifications(user, &genhighbay.ListTargetVerificationsPayload{TargetID: result.Target.ID})
	require.NoError(t, err)
	assert.Equal(t, landing, history.MergedBranch)

	// Git took a checks-only target after Add published a second target
	// that needs a Builder. The first target's own run governs fresh checks.
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")
	later := buildableChange(t, cp, "check-receipts")
	taken := current
	taken.Number, taken.StartedAt, taken.MergeAttempt = 4, time.Now().UTC(), nil
	taken.AttemptID, err = newStudioAttemptID()
	require.NoError(t, err)
	first := buildTarget{
		ID: taken.AttemptID, Agreements: []buildAgreement{{ChangeID: checksCard.ChangeID, RequestRevision: checksCard.RequestRevision}},
		DesignCommit: taken.DesignCommit, ProjectBranch: "project", ProjectCommit: head, Cause: buildTargetAgreement,
	}
	taken.Targets = []publishedBuildTarget{{buildTarget: first, BaseCommit: head}}
	taken.Base, taken.AssembledCommit, taken.BaseCommits = head, head, map[int]string{0: head}
	taken.TargetSetup = buildTargetSetup{State: "ready"}
	writeTargetVerificationFixture(t, cp, taken, passingReport(t, checksCard.RequestRevision, head, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: tests, Environment: "sim", Artifacts: map[string]string{"shop": "d1"},
	}))
	second := first
	second.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	second.Agreements = append(slices.Clone(first.Agreements), buildAgreement{
		ChangeID: later.ChangeID, RequestRevision: later.RequestRevision,
	})
	taken.Targets = append(taken.Targets, publishedBuildTarget{buildTarget: second, BaseCommit: head})
	taken.ChangeID, taken.RequestRevision = later.ChangeID, later.RequestRevision
	taken.AttemptID, taken.AssembledCommit = second.ID, ""
	taken.Roles, taken.TestWriterOnly = buildRolesBuilderAndTestWriter, false
	taken.WorkerSlots, taken.Slices = services.WorkerSlots, services.Slices
	taken.TestWriter, taken.ReportNumber = testWriterAssignment{State: testsAssigned}, 0
	cp.mu.RLock()
	builds, err := cp.cards.loadProjectBuilds()
	cp.mu.RUnlock()
	require.NoError(t, err)
	builds.Current = &taken
	saveProjectTargetFixture(t, cp, builds)
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	var checkable []genhighbay.BuildTargetID
	for _, target := range view.CheckableMerges {
		checkable = append(checkable, target.ID)
	}
	assert.Equal(t, []genhighbay.BuildTargetID{
		genhighbay.BuildTargetID(checks.AttemptID), genhighbay.BuildTargetID(first.ID),
	}, checkable)
	assert.Contains(t, view.AgreementSummaries, &genhighbay.AgreedChangeSummary{
		ChangeID: checksCard.ChangeID, RequestRevision: checksCard.RequestRevision, Summary: checksCard.Summary,
	})
	_, err = cp.RunChecksAgain(user, &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(second.ID)})
	assertRefused(t, err, "conflict")
	// The checks-only build closes the taken build. A file where the merge
	// comparisons folder belongs makes the removal of the taken build's
	// comparison fail for every user after the new build is saved, so the
	// answer is a fault that says so, and the build still opens.
	comparisons := filepath.Join(cp.cards.dir, mergeReviewDirectory)
	require.NoError(t, os.RemoveAll(comparisons))
	require.NoError(t, os.WriteFile(comparisons, nil, 0o600))
	_, err = cp.RunChecksAgain(user, &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(first.ID)})
	assertRefusalSays(t, err, "fault",
		"Highbay opened a checks-only build for these changes, but Highbay couldn't remove files it no longer uses")
	reopened := mustOpenBuildFile(t, cp)
	assert.Equal(t, 5, reopened.Number)
	assert.Equal(t, first.Agreements, reopened.newestAcceptedTarget().Agreements)

	require.NoError(t, cp.Close())
	_, err = cp.RunChecksAgain(user, request)
	assertRefusalSays(t, err, "unavailable", "the server is shutting down")
}

// numberedTargetFixture binds a ready single-slice target to the fixture's
// actual checkout and saved agreement without compiling a service.
func numberedTargetFixture(t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard, number int) buildFile {
	t.Helper()
	saved := fixtureOpenBuild(t, cp, card, buildRolesBuilderAndTestWriter)
	saved.Number = number
	saved.Answers, saved.Examples = nonNilSlice(saved.Answers), nonNilSlice(saved.Examples)
	saved.PreservedBehaviors = nonNilSlice(saved.PreservedBehaviors)
	saved.BaseCommits = map[int]string{0: saved.Base}
	saved.WorkerSlots = []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder"}}
	saved.Slices = []sliceAssignment{{ServiceKey: "shop", WorkerSlot: 0, WorkerHandle: "builder", State: "active"}}
	id, err := newStudioAttemptID()
	require.NoError(t, err)
	saved.AttemptID = id
	branch := productionBuildGit(t, cp.currentWorkspaceDir(), "branch", "--show-current")
	saved.Targets = []publishedBuildTarget{{buildTarget: buildTarget{
		ID: id, ProjectBranch: branch, ProjectCommit: saved.Base, DesignCommit: saved.DesignCommit,
		Agreements: []buildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}}, Cause: buildTargetAgreement,
	}, BaseCommit: saved.Base}}
	saved.TargetSetup = buildTargetSetup{State: "ready"}
	return saved
}

// saveProjectTargetFixture writes an explicit fixture record through the
// same validation and persistence owner as production build actions.
func saveProjectTargetFixture(t *testing.T, cp *ControlPlane, state projectBuilds) {
	t.Helper()
	cp.mu.Lock()
	err := cp.cards.saveProjectBuilds(state)
	cp.mu.Unlock()
	require.NoError(t, err)
}
