// This file exercises merge detection and durable drop decisions with real Git.
package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCommitTakenRecognizesSquashBeforeLaterEdit checks the historical tree,
// not only the current tree, while rejecting a different project edit.
func TestCommitTakenRecognizesSquashBeforeLaterEdit(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(), Verification: verificationConfig(t)})
	workspace, _, _ := cp.currentWorkspaceTarget()
	base := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-c", "candidate-fixture")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("candidate\n"), 0o600))
	productionBuildGit(t, workspace, "add", "candidate.txt")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Candidate")
	candidate := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-")
	got, err := commitTaken(t.Context(), workspace, candidate, base)
	require.NoError(t, err)
	assert.False(t, got)
	productionBuildGit(t, workspace, "merge", "--squash", "candidate-fixture")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Take candidate")
	squash := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	got, err = commitTaken(t.Context(), workspace, candidate, squash)
	require.NoError(t, err)
	assert.True(t, got)
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("later edit\n"), 0o600))
	productionBuildGit(t, workspace, "add", "candidate.txt")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Edit candidate")
	tip := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	got, err = commitTaken(t.Context(), workspace, candidate, tip)
	require.NoError(t, err)
	assert.True(t, got)
}

// TestDropBuildPersistsAndRejectsRepeatedDrop checks the Drop result and
// subsequent reads, including worker assignments and a repeated request.
func TestDropBuildPersistsAndRejectsRepeatedDrop(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(), Verification: verificationConfig(t)})
	card := buildableChange(t, cp, "x")
	user := asCaller("alice@example.com", CallerUser)
	first := saveAssignedBuildFixture(t, cp, card)
	payload := &genhighbay.DropBuildPayload{ChangeID: "x", StartedAt: first.StartedAt.Format(time.RFC3339Nano)}
	dropped, err := cp.DropBuild(user, payload)
	require.NoError(t, err)
	start, ok := dropped.Build.AsStarted()
	require.True(t, ok)
	detail, ok := start.Taking.AsDropped()
	require.True(t, ok)
	assert.Empty(t, detail.KeptBranches)
	read, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	start, ok = read.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, genhighbay.BuildDispositionKindDropped, start.Taking.Kind())
	_, err = cp.DropBuild(user, payload)
	assert.Error(t, err)
	assignments, err := builderStateForTest(cp, user)
	require.NoError(t, err)
	assert.True(t, assignments.waiting())
	_, err = cp.GetTestFindings(user, &genhighbay.GetTestFindingsPayload{ChangeID: "x"})
	assertRefused(t, err, "not_found")
	assert.EqualError(t, err, "The user dropped change x: stop work on it; make no more edits or commits for it. The user starts builds on the views page.")
}

// TestDropRefusesStalePageKeepsTheOpenBuild ensures a stale identity never
// changes the provenance, and gives the current start back to the page.
func TestDropRefusesStalePageKeepsTheOpenBuild(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(), Verification: verificationConfig(t)})
	card := buildableChange(t, cp, "x")
	user := asCaller("alice@example.com", CallerUser)
	first := saveAssignedBuildFixture(t, cp, card)
	_, err := cp.DropBuild(user, &genhighbay.DropBuildPayload{ChangeID: "x", StartedAt: "2000-01-01T00:00:00Z"})
	var refusal *genhighbay.OpenBuildRefusal
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, "build_changed", refusal.Name)
	assert.Equal(t, first.StartedAt.Format(time.RFC3339Nano), refusal.Build.StartedAt)
	read, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	start, ok := read.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, genhighbay.BuildDispositionKindBuilding, start.Taking.Kind())
}

// TestBuildReadIgnoresExternalDiff proves repository diff configuration cannot
// execute a program or turn a different tree into a merged build.
func TestBuildReadIgnoresExternalDiff(t *testing.T) {
	t.Parallel()
	cfg := verificationConfig(t)
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(), Verification: cfg})
	card := buildableChange(t, cp, "x")
	user := asCaller("alice@example.com", CallerUser)
	saved := saveAssignedBuildFixture(t, cp, card)
	workspace, _, _ := cp.currentWorkspaceTarget()
	productionBuildGit(t, workspace, "switch", "--quiet", "-c", "candidate-fixture")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("candidate\n"), 0o600))
	productionBuildGit(t, workspace, "add", "candidate.txt")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Candidate")
	candidate := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("different\n"), 0o600))
	productionBuildGit(t, workspace, "add", "candidate.txt")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Different work")
	marker := filepath.Join(t.TempDir(), "executed")
	script := filepath.Join(t.TempDir(), "diff-tool")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 0\n"), 0o700))
	productionBuildGit(t, workspace, "config", "diff.external", script)
	productionBuildGit(t, workspace, "config", "diff.trustExitCode", "true")
	saved.AssembledCommit = candidate
	require.NoError(t, cp.cards.saveOpenBuild(saved))
	writeTargetVerificationFixture(t, cp, saved, passingReport(t, card.RequestRevision, candidate, reportSpec{
		SuiteID: "orders", SuiteCommit: cfg.Plan.SuiteCommit, Environment: "sim",
		Artifacts: map[string]string{"orders": strings.Repeat("e", 64)},
	}))
	read, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	started, ok := read.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, genhighbay.BuildDispositionKindPassed, started.Taking.Kind())
	_, err = os.Stat(marker)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// TestDroppedBuildReportsCurrentKeptBranches observes deleted and newly
// created refs without changing the immutable tips captured by Drop.
func TestDroppedBuildReportsCurrentKeptBranches(t *testing.T) {
	t.Parallel()
	cfg := verificationConfig(t)
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(), Verification: cfg})
	card := buildableChange(t, cp, "x")
	user := asCaller("alice@example.com", CallerUser)
	first := saveAssignedBuildFixture(t, cp, card)
	workspace, _, _ := cp.currentWorkspaceTarget()
	productionBuildGit(t, workspace, "branch", "highbay/build-1")
	_, err := cp.DropBuild(user, &genhighbay.DropBuildPayload{ChangeID: "x", StartedAt: first.StartedAt.Format(time.RFC3339Nano)})
	require.NoError(t, err)
	provenance, found, err := cp.cards.loadMadeFrom()
	require.NoError(t, err)
	require.True(t, found)
	require.Contains(t, provenance.Start.Dropped.BranchTips, "highbay/build-1")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "work.txt"), []byte("work\n"), 0o600))
	productionBuildGit(t, workspace, "add", "work.txt")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Work")
	productionBuildGit(t, workspace, "branch", "--force", "highbay/build-1", "HEAD")
	read, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	started, ok := read.Build.AsStarted()
	require.True(t, ok)
	dropped, ok := started.Taking.AsDropped()
	require.True(t, ok)
	assert.Equal(t, []string{"highbay/build-1"}, dropped.KeptBranches)
	productionBuildGit(t, workspace, "branch", "--delete", "--force", "highbay/build-1")
	read, err = cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	started, ok = read.Build.AsStarted()
	require.True(t, ok)
	dropped, ok = started.Taking.AsDropped()
	require.True(t, ok)
	assert.Empty(t, dropped.KeptBranches)
}

// TestWrittenRunNeedsBothCommits uses independent candidate and tests commits;
// taking tests alone is insufficient, while separately squashing both works.
func TestWrittenRunNeedsBothCommits(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(), Verification: verificationConfig(t)})
	workspace, _, _ := cp.currentWorkspaceTarget()
	productionBuildGit(t, workspace, "switch", "--quiet", "-c", "candidate-fixture")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "candidate.txt"), []byte("candidate\n"), 0o600))
	productionBuildGit(t, workspace, "add", "candidate.txt")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Candidate")
	candidate := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-")
	productionBuildGit(t, workspace, "switch", "--quiet", "-c", "tests-fixture")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "tests.txt"), []byte("tests\n"), 0o600))
	productionBuildGit(t, workspace, "add", "tests.txt")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Tests")
	tests := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-")
	run := verifyrun.Run{Request: verifyrun.Request{Plan: verify.Plan{CandidateCommit: candidate, SuiteCommit: tests, Tests: verify.TestsWritten}}}
	productionBuildGit(t, workspace, "merge", "--squash", "tests-fixture")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Take tests")
	project := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	got, err := runTaken(t.Context(), workspace, project, run)
	require.NoError(t, err)
	assert.False(t, got)
	productionBuildGit(t, workspace, "merge", "--squash", "candidate-fixture")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Take candidate")
	project = productionBuildGit(t, workspace, "rev-parse", "HEAD")
	got, err = runTaken(t.Context(), workspace, project, run)
	require.NoError(t, err)
	assert.True(t, got)
}

// TestOlderPassedRunCanEstablishMerged keeps the newest pass for display but
// lets any eligible pass prove that the user's branch took the build.
func TestOlderPassedRunCanEstablishMerged(t *testing.T) {
	t.Parallel()
	cfg := verificationConfig(t)
	workspace, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.Team.Owner = "alice@example.com"
		opts.Verification = cfg
		if opts.BuildCacheDir == "" {
			opts.BuildCacheDir = t.TempDir()
		}
	})
	card := confirmTwoServiceBuild(t, cp, workspace, "x")
	user := asCaller("alice@example.com", CallerUser)
	opened := startTwoServicePredecessor(t, cp, user, card)
	plan := cfg.Plan
	plan.Tests = verify.TestsEvaluator
	older := assembleCheckedStudioFixture(t, cp, workspace, "old candidate")
	writeStudioPassFixture(t, cp, older, plan, strings.Repeat("a", 32), time.Second)
	saved := assembleCheckedStudioFixture(t, cp, workspace, "new candidate")
	writeStudioPassFixture(t, cp, saved, plan, strings.Repeat("b", 32), 2*time.Second)
	old, newer := older.AssembledCommit, saved.AssembledCommit
	read, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	started, ok := read.Build.AsStarted()
	require.True(t, ok)
	passed, ok := started.Taking.AsPassed()
	require.True(t, ok)
	assert.Equal(t, newer, passed.CandidateCommit)
	currentAssignments, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.False(t, currentAssignments.BuilderHasWork, "the selected evaluator passed on the current assembled candidate")
	// Choosing new evaluator inputs makes the old passes stale for more work,
	// but does not erase the user's ability to take that historical build.
	cp.mu.Lock()
	selected := cp.verifier.(storedVerification)
	selected.cfg.Plan.SuiteCommit = strings.Repeat("c", 40)
	cp.mu.Unlock()
	beforeMerged, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, beforeMerged.LatestRunPassed, "stale-input unmerged build loses its current pass")
	assert.False(t, beforeMerged.BuilderHasWork, "assembled Studio build owes verification to Highbay, not Builder polling")
	assert.False(t, beforeMerged.Merged)
	productionBuildGit(t, workspace, "merge", "--quiet", "--no-ff", "-m", "Take old candidate", old)
	read, err = cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	started, ok = read.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, genhighbay.BuildDispositionKindMerged, started.Taking.Kind())
	beforeStaleAction := readBuildFile(t, cp, card.ChangeID)
	_, err = cp.PauseBuild(user, &genhighbay.PauseBuildPayload{TargetID: opened.Progress.Target.ID})
	var closedTarget *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &closedTarget)
	assert.Nil(t, closedTarget.Target)
	assert.Equal(t, beforeStaleAction, readBuildFile(t, cp, card.ChangeID))
	afterMerged, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Equal(t, beforeMerged.BuildIdentity, afterMerged.BuildIdentity)
	assert.True(t, afterMerged.Merged, "supervisor must observe merge of an eligible older pass even after inputs change")
	assert.False(t, afterMerged.BuilderHasWork)
	assert.False(t, afterMerged.TestWriterHasWork)
	// Taking the build ends its worker assignments. The fixture agreed early,
	// so the independent design review still needs to report.
	assert.True(t, afterMerged.SkepticHasWork)
	require.Len(t, afterMerged.Unread, 1)
	assert.Equal(t, "skeptic", afterMerged.Unread[0].Role)
	project := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	files := studioTwoServiceFiles()
	goMod, goSum := studioManifests(t)
	const flow = "design/stories/flows.go"
	files[flow] = strings.Replace(files[flow], "Alpha recorded item", "Alpha recorded and confirmed item", 1)
	eval, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: files, Manifests: map[string]string{"go.mod": goMod, "go.sum": goSum}})
	require.NoError(t, err)
	y := confirmStudioChange(t, cp, "y", project, files, goMod, eval.DesignDeps, eval)
	_, err = cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: y.ChangeID, RequestRevision: y.RequestRevision}},
		Base: genhighbay.NewActiveBuildStateCurrentTarget(&genhighbay.ActiveBuildStateBranchCurrentTarget{
			TargetID: opened.Progress.Target.ID,
		}),
	})
	require.ErrorAs(t, err, &closedTarget)
	assert.Nil(t, closedTarget.Target)
	assert.Equal(t, beforeStaleAction, readBuildFile(t, cp, card.ChangeID))
	followUp, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
		ChangeID: "y", RequestRevision: y.RequestRevision,
	})
	require.NoError(t, err)
	stopped, _ := followUp.Progress.Setup.Progress.AsStopped()
	require.Equal(t, genhighbay.BuildSetupStateKindReady, followUp.Progress.Setup.Progress.Kind(),
		"Follow-up Build setup stopped: %+v", stopped)
	cp.mu.RLock()
	next, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 2, next.Number)
	assert.Equal(t, project, next.Base)
}

// TestDropBeforeAnyAssignmentAdvancesTheNextNumber preserves the saved number
// even when no worker ever created a numbered branch.
func TestDropBeforeAnyAssignmentAdvancesTheNextNumber(t *testing.T) {
	t.Parallel()
	repo, _, cp := newStudioBuildHarness(t)
	card := confirmTwoServiceBuild(t, cp, repo, "x")
	user := asCaller(studioOwner, CallerUser)
	first := saveAssignedBuildFixture(t, cp, card)
	dropped, err := cp.DropBuild(user, &genhighbay.DropBuildPayload{ChangeID: "x", StartedAt: first.StartedAt.Format(time.RFC3339Nano)})
	require.NoError(t, err)
	started, ok := dropped.Build.AsStarted()
	require.True(t, ok)
	info, ok := started.Taking.AsDropped()
	require.True(t, ok)
	assert.Empty(t, info.KeptBranches)
	y := confirmTwoServiceBuild(t, cp, repo, "y")
	useStudioTwoServiceGeneration(t, cp)
	second, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{ChangeID: "y", RequestRevision: y.RequestRevision})
	require.NoError(t, err)
	assert.NotEqual(t, first.StartedAt.Format(time.RFC3339Nano), second.Build.StartedAt)
	cp.mu.RLock()
	saved, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 2, saved.Number)
}

// TestDropSurvivesOwnerRestart reloads the Drop record without another save.
func TestDropSurvivesOwnerRestart(t *testing.T) {
	t.Parallel()
	cfg := verificationConfig(t)
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(), Verification: cfg})
	card := buildableChange(t, cp, "x")
	user := asCaller("alice@example.com", CallerUser)
	first := saveAssignedBuildFixture(t, cp, card)
	_, err := cp.DropBuild(user, &genhighbay.DropBuildPayload{ChangeID: "x", StartedAt: first.StartedAt.Format(time.RFC3339Nano)})
	require.NoError(t, err)
	path := filepath.Join(cp.cards.dir, madeFromFileName)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	cardsDir := cp.cards.dir
	workspace, _, _ := cp.currentWorkspaceTarget()
	require.NoError(t, cp.Close())
	reopened := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(), CardsDir: cardsDir, WorkspaceDir: workspace, Verification: cfg})
	read, err := reopened.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	started, ok := read.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, genhighbay.BuildDispositionKindDropped, started.Taking.Kind())
	assignments, err := builderStateForTest(reopened, user)
	require.NoError(t, err)
	assert.True(t, assignments.waiting())
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

// TestDropAcceptsMergedBuild keeps Drop available even when the project took it.
func TestDropAcceptsMergedBuild(t *testing.T) {
	t.Parallel()
	cfg := verificationConfig(t)
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(), Verification: cfg})
	card := buildableChange(t, cp, "x")
	user := asCaller("alice@example.com", CallerUser)
	first := saveAssignedBuildFixture(t, cp, card)
	cp.mu.RLock()
	saved, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	workspace, _, _ := cp.currentWorkspaceTarget()
	productionBuildGit(t, workspace, "switch", "--quiet", "-c", "highbay/build-1")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "merged.txt"), []byte("merged\n"), 0o600))
	productionBuildGit(t, workspace, "add", "merged.txt")
	productionBuildGit(t, workspace, "commit", "--quiet", "-m", "Candidate")
	candidate := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-")
	productionBuildGit(t, workspace, "merge", "--quiet", "--no-ff", "-m", "Take candidate", candidate)
	writeTargetVerificationFixture(t, cp, saved, passingReport(t, card.RequestRevision, candidate, reportSpec{
		SuiteID: "orders", SuiteCommit: cfg.Plan.SuiteCommit, Environment: "sim",
		Artifacts: map[string]string{"orders": strings.Repeat("e", 64)},
	}))
	read, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: "x"})
	require.NoError(t, err)
	started, ok := read.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, genhighbay.BuildDispositionKindMerged, started.Taking.Kind())
	dropped, err := cp.DropBuild(user, &genhighbay.DropBuildPayload{ChangeID: "x", StartedAt: first.StartedAt.Format(time.RFC3339Nano)})
	require.NoError(t, err)
	started, ok = dropped.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, genhighbay.BuildDispositionKindDropped, started.Taking.Kind())
}
