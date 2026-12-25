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
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRebuildFromScratch checks each refusal before allowing the owner to
// replace the selected copies. Earlier branch commits remain available.
func TestRebuildFromScratch(t *testing.T) {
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
	target := saved.newestAcceptedTarget()
	ownerRequest := &genhighbay.RebuildFromScratchPayload{TargetID: genhighbay.BuildTargetID(target.ID)}
	_, err := cp.VerifyBuildTarget(user, &genhighbay.VerifyBuildTargetPayload{TargetID: ownerRequest.TargetID})
	assertRefusalSays(t, err, "conflict", errStartupReviewNeeded.Error())
	blocked := mustStartedBuild(t, cp, user, card.ChangeID)
	require.NotNil(t, blocked.TargetProgress)
	require.NotNil(t, blocked.TargetProgress.ServiceStartup)
	builder, err := testwriter.MakeCopy(user, repo, testwriter.BuilderSlotRole(0), testwriter.SliceBranch(1, "shop"), saved.Base)
	require.NoError(t, err)
	tester, err := testwriter.MakeCopy(user, repo, testwriter.TestsRole, testwriter.TestsRole.Branch(1), saved.Base)
	require.NoError(t, err)
	writeWorkspaceFiles(t, builder.Project(), map[string]string{"kept.txt": "previous committed work\n"})
	productionBuildGit(t, builder.Project(), "add", "kept.txt")
	productionBuildGit(t, builder.Project(), "commit", "-m", "Keep the earlier Builder work")
	kept := productionBuildGit(t, builder.Project(), "rev-parse", "HEAD")
	writeWorkspaceFiles(t, builder.Project(), map[string]string{"unfinished.txt": "damaged Builder copy\n"})
	writeWorkspaceFiles(t, tester.Project(), map[string]string{"unfinished.txt": "damaged Tester copy\n"})
	writeWorkspaceFiles(t, repo, map[string]string{"operator.txt": "the project owner's file\n"})
	parent := t

	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *genhighbay.RebuildFromScratchPayload)
		message string
	}{
		{name: "stale target", prepare: func(_ *testing.T, p *genhighbay.RebuildFromScratchPayload) {
			p.TargetID = genhighbay.BuildTargetID(strings.Repeat("f", 32))
		}},
		{name: "incomplete setup", prepare: func(t *testing.T, _ *genhighbay.RebuildFromScratchPayload) {
			preparing := saved
			preparing.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
			saveProjectTargetFixture(t, cp, projectBuilds{Current: &preparing})
			t.Cleanup(func() { saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved}) })
		}, message: "Finish setup for this target"},
		{name: "attached worker", prepare: func(t *testing.T, _ *genhighbay.RebuildFromScratchPayload) {
			team.mu.Lock()
			team.snapshot.Roles = []*genhighbay.TeamRoleState{{Role: "builder", HasTerminal: true, State: "working", Availability: "connected"}}
			team.mu.Unlock()
			t.Cleanup(func() {
				team.mu.Lock()
				team.snapshot.Roles = nil
				team.mu.Unlock()
			})
		}, message: "Close the attached workers"},
		{name: "moved checkout", prepare: func(t *testing.T, _ *genhighbay.RebuildFromScratchPayload) {
			productionBuildGit(t, repo, "switch", "-c", "other")
			t.Cleanup(func() { productionBuildGit(parent, repo, "switch", target.ProjectBranch) })
		}, message: "The project checkout changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := *ownerRequest
			tc.prepare(t, &request)
			before := readBuildFile(t, cp, card.ChangeID)
			_, err := cp.RebuildFromScratch(user, &request)
			if tc.message == "" {
				var changed *genhighbay.BuildTargetChanged
				require.ErrorAs(t, err, &changed)
				assert.Equal(t, ownerRequest.TargetID, changed.Target.ID)
			} else {
				assertRefusalSays(t, err, "conflict", tc.message)
			}
			assert.Equal(t, before, readBuildFile(t, cp, card.ChangeID))
			assert.Empty(t, team.stopped)
			assert.FileExists(t, filepath.Join(builder.Project(), "unfinished.txt"))
			assert.FileExists(t, filepath.Join(tester.Project(), "unfinished.txt"))
		})
	}

	team.onStop = func(context.Context) error { return errors.New("fixture could not stop managed workers") }
	_, err = cp.RebuildFromScratch(user, ownerRequest)
	assertRefusalSays(t, err, "unavailable", "could not stop managed workers")
	assert.True(t, mustOpenBuildFile(t, cp).Paused)
	assert.FileExists(t, filepath.Join(builder.Project(), "unfinished.txt"))
	team.onStop = nil

	progress, err := cp.RebuildFromScratch(user, ownerRequest)
	require.NoError(t, err)
	identity := BuildIdentity{ChangeID: saved.ChangeID, StartedAt: saved.StartedAt}
	assert.Equal(t, []BuildIdentity{identity, identity}, team.stopped)
	assert.NotEqual(t, ownerRequest.TargetID, progress.Target.ID)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, progress.Setup.Progress.Kind())
	assert.Equal(t, target.Agreements, buildAgreements(progress.Target.Agreements))
	current := mustOpenBuildFile(t, cp)
	assert.Equal(t, 2, current.Number)
	assert.Equal(t, buildRolesBuilderAndTestWriter, current.Roles)
	assert.Empty(t, current.existingSuiteCommit())
	outcome, err := cp.GetTestWriterAssignment(asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	startup, ok := outcome.Work.AsStartup()
	require.True(t, ok)
	assert.Equal(t, progress.Target.ID, startup.TargetID)
	assert.Equal(t, kept, productionBuildGit(t, repo, "rev-parse", testwriter.SliceBranch(1, "shop")))
	assert.Equal(t, testwriter.SliceBranch(2, "shop"), productionBuildGit(t, builder.Project(), "branch", "--show-current"))
	assert.Equal(t, testwriter.TestsRole.Branch(2), productionBuildGit(t, tester.Project(), "branch", "--show-current"))
	assert.NoFileExists(t, filepath.Join(builder.Project(), "unfinished.txt"))
	assert.NoFileExists(t, filepath.Join(tester.Project(), "unfinished.txt"))
	assert.FileExists(t, filepath.Join(repo, "operator.txt"))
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
// project suite selected by a specification-only build without a Tester.
func TestApproveAndMergeExistingSuite(t *testing.T) {
	t.Parallel()
	layout := newLayoutRepo(t, filepath.Join(realTempDir(t), "repo"))
	productionBuildGit(t, layout.workspace, "switch", "-c", "project", layout.candidate)
	cp := newBuildControlPlane(t, Options{
		WorkspaceDir: layout.workspace, RunsDir: realTempDir(t), BuildCacheDir: realTempDir(t),
		WrittenTestRuns: &WrittenTestRuns{ReportDir: realTempDir(t), Timeout: time.Minute},
	})
	user := asCaller("alice@example.com", CallerUser)
	card := buildableChange(t, cp, "keep-existing-suite")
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

	request := func(suiteCommit string) *mergeSelection {
		report := passingReport(t, card.RequestRevision, candidate, reportSpec{
			SuiteID: "shop_acceptance", SuiteCommit: suiteCommit, Environment: "sim",
			Artifacts: map[string]string{"shop": "d1"},
		})
		run := writeTargetVerificationFixture(t, cp, build, report)
		return &mergeSelection{
			ChangeID: run.ChangeID, RequestRevision: run.Plan.RequestRevision,
			CandidateCommit: candidate, ReportDigest: report.Digest, TargetBranch: "project",
			TargetID: genhighbay.BuildTargetID(run.StoryContext.TargetID), RunID: run.RunID, ExpectedHeadCommit: build.Base,
		}
	}
	_, err := testApproveMerge(t, cp, user, request(layout.tests))
	assertRefusalSays(t, err, "unprocessable", "The saved verification ran a different suite")
	require.Equal(t, build.Base, productionBuildGit(t, repo, "rev-parse", "refs/heads/project"))

	selected := request(build.Base)
	landing, err := testApproveMerge(t, cp, user, selected)
	require.NoError(t, err)
	assert.Equal(t, selected.RunID, landing.RunID)
	assert.Equal(t, landing.HeadCommit, productionBuildGit(t, repo, "rev-parse", "refs/heads/project"))
	assert.FileExists(t, filepath.Join(layout.workspace, "updated.txt"))
	assertNoBuildSaved(t, cp, card.ChangeID)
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
	assertRefusalSays(t, err, "conflict", "the tests of this build are not accepted")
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
	_, err = cp.RunChecksAgain(user, &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(first.ID)})
	require.NoError(t, err)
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
