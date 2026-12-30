// This file exercises the Builder's dependency update through the owner view.
package controlplane

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// studioProjectChecksum is present only in the committed project checksum file.
	studioProjectChecksum = "zz.example/unrelated v1.0.0/go.mod h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

	// studioTestRequirement and studioTestChecksums model one resolved runtime dependency.
	studioTestRequirement = "golang.org/x/time v0.16.0"
	studioTestChecksums   = "golang.org/x/time v0.16.0 h1:vMb6ptszcQMkcwiRTAuNNU50gom6++Q/6gY2hDM6VDE=\n" +
		"golang.org/x/time v0.16.0/go.mod h1:rVKOqvZeKvrDKTQiAHJ7wmwP0RzleSphoEA9RcdLA0s=\n"
)

// TestStudioDependencyTargetCarriesIntoAgreedDesign checks the generated base
// keeps the starting checksum bytes, then carries the Builder's new runtime
// dependency into the base for a later Agreement.
func TestStudioDependencyTargetCarriesIntoAgreedDesign(t *testing.T) {
	daemon := newFakeCheckGo(t)
	daemon.onRun = resolveStudioTestDependency

	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) { opts.CheckHelper = daemon.checkHelper(t) })
	files, design, deps, goMod := studioTwoServiceDesign(t)
	files["go.sum"] = studioBuildSeed.goSum
	projectSum := studioProjectChecksum + "\n" + strings.TrimSpace(files["go.sum"]) + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.sum"), []byte(projectSum), 0o600))
	productionBuildGit(t, repo, "add", "--", "go.sum")
	productionBuildGit(t, repo, "commit", "-m", "Save project checksums in their original order")
	project := productionBuildGit(t, repo, "rev-parse", "HEAD")
	first := confirmStudioChange(t, cp, "chg-dependency-first", project, files, goMod, deps, design)
	owner := asCaller(studioOwner, CallerUser)
	firstTarget, err := addSingleAgreement(cp, owner, &genhighbay.BuildAgreement{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision,
	})
	require.NoError(t, err)
	initialID := firstTarget.Progress.Target.ID
	initialBase := mustOpenBuildFile(t, cp).CurrentBaseCommit()
	sum, found, err := readGitBlob(t.Context(), repo, initialBase, "go.sum")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, projectSum, string(sum))
	assert.NotContains(t, productionBuildGit(t, repo, "show", initialBase+":go.mod"), studioTestRequirement)
	builder := asCaller(studioOwner, CallerBuilder)
	earlier, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.NotNil(t, earlier.ServiceKey)
	commitSliceWork(t, earlier.WorkingFolder, *earlier.ServiceKey, "first")
	checked, err := cp.CheckProject(builder)
	require.NoError(t, err)
	require.True(t, requireCheckCompleted(t, checked).Passed)
	branch := earlier.Branch
	source := productionBuildGit(t, repo, "rev-parse", "refs/heads/"+branch)
	_, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	dependencies, err := cp.UpdateDependencies(builder)
	require.NoError(t, err)
	require.Contains(t, dependencies.FilesWritten, "go.mod", dependencies.Message)
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	dependencyTarget := view.OpenBuild.TargetProgress.Target
	require.NotEqual(t, initialID, dependencyTarget.ID)
	assert.Equal(t, firstTarget.Progress.Target.Agreements, dependencyTarget.Agreements)
	dependencyBase := mustOpenBuildFile(t, cp).CurrentBaseCommit()
	assert.Contains(t, productionBuildGit(t, repo, "show", dependencyBase+":go.mod"), studioTestRequirement)

	delete(files, "go.sum")
	require.NotContains(t, studioBuildSeed.goSum, studioTestRequirement, "the Builder supplied the runtime checksums")
	files["docs/design/alpha.md"] += "\nAlpha records the reason for each outcome.\n"
	evaluated, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: files, Manifests: map[string]string{
		"go.mod": goMod, "go.sum": studioBuildSeed.goSum,
	}})
	require.NoError(t, err)
	require.NotContains(t, studioBuildSeed.goSum, strings.TrimSpace(studioTestChecksums))
	second := confirmStudioChange(t, cp, "chg-dependency-second", project, files, goMod, deps, evaluated)
	addition, err := cp.AddToBuild(owner, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: second.ChangeID, RequestRevision: second.RequestRevision}},
		Base: genhighbay.NewActiveBuildStateCurrentTarget(&genhighbay.ActiveBuildStateBranchCurrentTarget{
			TargetID: dependencyTarget.ID,
		}),
	})
	require.NoError(t, err)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		view, err := cp.GetWorkspace(owner)
		if !assert.NoError(c, err) || !assert.NotNil(c, view.OpenBuild) {
			return
		}
		assert.Equal(c, addition.Target, view.OpenBuild.TargetProgress.Target)
		assert.Equal(c, genhighbay.BuildSetupStateKindReady, view.OpenBuild.TargetProgress.Setup.Progress.Kind())
	}, time.Minute, 100*time.Millisecond)
	current := mustOpenBuildFile(t, cp)
	designBase := current.CurrentBaseCommit()
	assert.NotEqual(t, dependencyBase, designBase)
	assert.Contains(t, productionBuildGit(t, repo, "show", designBase+":go.mod"), studioTestRequirement)
	assert.Contains(t, productionBuildGit(t, repo, "show", designBase+":go.sum"), strings.TrimSpace(studioTestChecksums))
	require.Equal(t, *earlier.ServiceKey, current.Slices[0].ServiceKey)
	assert.Equal(t, "checked", current.Slices[0].State)
	require.NotNil(t, current.Slices[0].SourceBranch)
	assert.Equal(t, checkedSliceSource{Commit: source, BaseGeneration: 0}, *current.Slices[0].SourceBranch)
	assert.Equal(t, source, productionBuildGit(t, repo, "rev-parse", "refs/heads/"+branch))

	// The selected project has neither checksum now. Its intervening
	// commits prove the owner added and then removed both lines.
	checksumPath := filepath.Join(repo, "go.sum")
	original, err := os.ReadFile(checksumPath)
	require.NoError(t, err)
	require.NotContains(t, string(original), strings.TrimSpace(studioTestChecksums))
	withChecksums := strings.TrimSpace(string(original)) + "\n" + studioTestChecksums
	require.NoError(t, os.WriteFile(checksumPath, []byte(withChecksums), 0o600))
	productionBuildGit(t, repo, "commit", "-m", "Add the runtime checksums to the project", "--", "go.sum")
	require.NoError(t, os.WriteFile(checksumPath, original, 0o600))
	productionBuildGit(t, repo, "commit", "-m", "Remove the project's runtime checksums", "--", "go.sum")
	removed := productionBuildGit(t, repo, "rev-parse", "HEAD")

	_, err = cp.PauseBuild(owner, &genhighbay.PauseBuildPayload{TargetID: addition.Target.ID})
	require.NoError(t, err)
	beforeResume := mustOpenBuildFile(t, cp)
	resume := &genhighbay.ResumeBuildPayload{TargetID: addition.Target.ID}
	result, err := cp.ResumeBuild(owner, resume)
	require.Nil(t, result)
	assertRefusalSays(t, err, "conflict", "go.sum at project commit "+removed)
	paused := mustOpenBuildFile(t, cp)
	assert.True(t, paused.Paused)
	assert.Empty(t, paused.PendingTargets)
	assert.Equal(t, beforeResume.Targets, paused.Targets)
	assert.Equal(t, beforeResume.Slices, paused.Slices)
	assert.Equal(t, designBase, paused.CurrentBaseCommit())
	view, err = cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.OpenBuild)
	assert.Equal(t, addition.Target.ID, view.OpenBuild.TargetProgress.Target.ID)

	// Restore the Builder's exact root manifest and checksums, but prove
	// that Resume still refuses to overwrite an unrelated project edit.
	requiredMod, found, err := readGitBlob(t.Context(), repo, designBase, "go.mod")
	require.NoError(t, err)
	require.True(t, found)
	modulePath := filepath.Join(repo, "go.mod")
	projectMod, err := os.ReadFile(modulePath)
	require.NoError(t, err)
	require.NotEqual(t, projectMod, requiredMod)
	const ownerEdit = "\n// Keep this project-only change.\n"
	require.NoError(t, os.WriteFile(modulePath, []byte(string(requiredMod)+ownerEdit), 0o600))
	require.NoError(t, os.WriteFile(checksumPath, []byte(withChecksums), 0o600))
	productionBuildGit(t, repo, "commit", "-m", "Restore dependencies with a project-only edit", "--", "go.mod", "go.sum")
	withOwnerEdit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	result, err = cp.ResumeBuild(owner, resume)
	require.Nil(t, result)
	assertRefusalSays(t, err, "conflict", "go.mod at project commit "+withOwnerEdit)
	assert.ErrorContains(t, err, "check out a local branch at commit "+project+". Then select Resume build.")
	unchanged := mustOpenBuildFile(t, cp)
	assert.True(t, unchanged.Paused)
	assert.Equal(t, paused.Targets, unchanged.Targets)
	assert.Empty(t, unchanged.PendingTargets)

	// A byte-for-byte match for the staged module keeps both Agreements.
	require.NoError(t, os.WriteFile(modulePath, requiredMod, 0o600))
	productionBuildGit(t, repo, "commit", "-m", "Use the exact Build manifest", "--", "go.mod")
	repaired := productionBuildGit(t, repo, "rev-parse", "HEAD")
	result, err = cp.ResumeBuild(owner, resume)
	require.NoError(t, err)
	require.NotEqual(t, addition.Target.ID, result.Target.ID)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		view, err := cp.GetWorkspace(owner)
		if !assert.NoError(c, err) || !assert.NotNil(c, view.OpenBuild) {
			return
		}
		assert.Equal(c, result.Target, view.OpenBuild.TargetProgress.Target)
		assert.Equal(c, genhighbay.BuildSetupStateKindReady, view.OpenBuild.TargetProgress.Setup.Progress.Kind())
	}, time.Minute, 100*time.Millisecond)
	reopened := mustOpenBuildFile(t, cp)
	target := reopened.Targets[len(reopened.Targets)-1]
	assert.Equal(t, repaired, target.ProjectCommit)
	assert.Equal(t, paused.Targets[len(paused.Targets)-1].Agreements, target.Agreements)
	stagedMod, found, err := readGitBlob(t.Context(), repo, target.BaseCommit, "go.mod")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, requiredMod, stagedMod)
	assert.Contains(t, productionBuildGit(t, repo, "show", target.BaseCommit+":go.sum"), strings.TrimSpace(studioTestChecksums))
}

// TestStudioDependencyTargetKeepsQueuedRepairBase follows one Builder through
// two direct checks, a failed verification that reopens both services, a
// dependency update during the first repair, and delivery of the queued repair.
func TestStudioDependencyTargetKeepsQueuedRepairBase(t *testing.T) {
	daemon := newFakeCheckGo(t)
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.CheckHelper = daemon.checkHelper(t)
		opts.BuildCacheDir = studioFixtureBuildCache(t)
		opts.RunsDir = t.TempDir()
		opts.WrittenTestRuns = &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute}
	})
	useStudioTwoServiceGeneration(t, cp)
	card := confirmTwoServiceBuild(t, cp, repo, "chg-queued-repair")
	owner := asCaller(studioOwner, CallerUser)
	builder := asCaller(studioOwner, CallerBuilder)
	start, err := addSingleAgreement(cp, owner, &genhighbay.BuildAgreement{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	initialID := start.Progress.Target.ID
	g0 := mustOpenBuildFile(t, cp).CurrentBaseCommit()

	// The single slot checks Alpha and switches to Beta. Both editing branches remain.
	alpha, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.Equal(t, new("alpha"), alpha.ServiceKey)
	commitSliceWork(t, alpha.WorkingFolder, "alpha", "first")
	alphaTip := productionBuildGit(t, repo, "rev-parse", "refs/heads/"+alpha.Branch)
	const alphaFile = "services/alpha/impl_first.go"
	alphaContent := productionBuildGit(t, repo, "show", alphaTip+":"+alphaFile)
	alphaCheck, err := cp.CheckProject(builder)
	require.NoError(t, err)
	require.True(t, requireCheckCompleted(t, alphaCheck).Passed)
	beta, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.Equal(t, new("beta"), beta.ServiceKey)
	commitSliceWork(t, beta.WorkingFolder, "beta", "first")
	betaCheck, err := cp.CheckProject(builder)
	require.NoError(t, err)
	require.True(t, requireCheckCompleted(t, betaCheck).Passed)

	// Seed the accepted suite and its failed verification of the assembled services.
	checked := mustOpenBuildFile(t, cp)
	require.Len(t, checked.WorkerSlots, 1)
	require.NotEmpty(t, checked.AssembledCommit)
	require.Nil(t, checked.Slices[0].SourceBranch, "Alpha passed directly on its editing branch")
	checked.TestWriter = testWriterAssignment{State: testsAccepted, Commit: g0, CheckedAt: time.Now().UTC()}
	checked.ReportNumber = 1
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &checked})
	failed := failingReport(t, card.RequestRevision, checked.AssembledCommit, reportSpec{
		SuiteID: "service_acceptance", SuiteCommit: g0, Environment: "sim",
		Artifacts:      map[string]string{"alpha": "a1", "beta": "b1"},
		PublicScenario: "ping_flow",
	})
	writeTargetVerificationFixture(t, cp, checked, failed)
	repair, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.Equal(t, beta.Branch, repair.Branch)
	assert.Equal(t, g0, repair.BaseCommit)
	before := mustStartedBuild(t, cp, owner, card.ChangeID).Slices[0]
	require.Equal(t, "alpha", before.ServiceKey)
	assert.Equal(t, "queued", before.State)
	assert.Equal(t, new(initialID), before.AdoptedTargetID)
	assert.Nil(t, before.UpdateState)

	// Beta publishes a new base, but the queued Alpha branch still holds its old base.
	daemon.setOnRun(resolveStudioTestDependency)
	result, err := cp.UpdateDependencies(builder)
	require.NoError(t, err)
	require.Contains(t, result.FilesWritten, "go.mod", result.Message)
	updated := mustStartedBuild(t, cp, owner, card.ChangeID)
	latestID := updated.TargetProgress.Target.ID
	require.NotEqual(t, initialID, latestID)
	latest := mustOpenBuildFile(t, cp)
	g1 := latest.CurrentBaseCommit()
	assert.Equal(t, "queued", updated.Slices[0].State)
	assert.Equal(t, 0, updated.Slices[0].BaseGeneration)
	assert.Equal(t, new(initialID), updated.Slices[0].AdoptedTargetID)
	assert.Equal(t, new("waiting"), updated.Slices[0].UpdateState)
	assert.Equal(t, alphaTip, productionBuildGit(t, repo, "rev-parse", "refs/heads/"+alpha.Branch))

	// Finishing Beta claims Alpha. Reading the repair joins its branch and carries it to g1.
	betaRepair, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, beta.Branch, betaRepair.Branch)
	assert.Equal(t, g1, betaRepair.BaseCommit)
	betaCheck, err = cp.CheckProject(builder)
	require.NoError(t, err)
	assert.Contains(t, requireCheckCompleted(t, betaCheck).Message, `Assigned next queued slice "alpha"`)
	list := &genhighbay.ListBuildWorkingCopyFilesPayload{TargetID: latestID, ServiceKey: "alpha"}
	beforeAdoption, err := cp.ListBuildWorkingCopyFiles(owner, list)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.RepositoryCommit(g0), beforeAdoption.Base)
	alreadyClaimed := mustStartedBuild(t, cp, owner, card.ChangeID).Slices[0]
	assert.Equal(t, new("waiting"), alreadyClaimed.UpdateState)
	alphaRepair, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.Equal(t, alpha.Branch, alphaRepair.Branch)
	assert.Equal(t, g1, alphaRepair.BaseCommit)
	assert.Equal(t, new(1), alphaRepair.BaseGeneration)
	tip := productionBuildGit(t, alphaRepair.WorkingFolder, "rev-parse", "HEAD")
	contains, err := buildCommitInHistory(t.Context(), repo, g1, tip)
	require.NoError(t, err)
	assert.True(t, contains, "the assignment's editing branch contains its reported base")
	assert.Equal(t, alphaContent, productionBuildGit(t, repo, "show", tip+":"+alphaFile))
	manifest, err := os.ReadFile(filepath.Join(alphaRepair.WorkingFolder, "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(manifest), studioTestRequirement)
	files, err := cp.ListBuildWorkingCopyFiles(owner, list)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.RepositoryCommit(g1), files.Base)
	assert.Equal(t, genhighbay.RepositoryCommit(tip), files.Head)
	_, compared := files.Committed.State.AsCompared()
	assert.True(t, compared)
	assert.True(t, slices.ContainsFunc(files.Files, func(file *genhighbay.WorkingCopyFile) bool {
		return file.Name == alphaFile && file.CommittedStatus == "A"
	}), "Alpha's original committed work is listed")
	assert.Equal(t, new(latestID), mustStartedBuild(t, cp, owner, card.ChangeID).Slices[0].AdoptedTargetID)
}

// resolveStudioTestDependency supplies a successful dependency resolution and
// updates only the check helper's staged manifests.
func resolveStudioTestDependency(command *checkGoCommand) (string, string, int) {
	if len(command.Args) < 2 || command.Args[0] != "list" || command.Args[1] != "-mod=mod" {
		return "", "", 0
	}
	for name, extra := range map[string]string{
		"go.mod": "\nrequire " + studioTestRequirement + "\n", "go.sum": studioTestChecksums,
	} {
		file := filepath.Join(command.Dir, name)
		before, err := os.ReadFile(file)
		if err != nil && (name != "go.sum" || !errors.Is(err, os.ErrNotExist)) {
			return "", err.Error(), 1
		}
		if !strings.Contains(string(before), strings.TrimSpace(extra)) {
			if err := os.WriteFile(file, append(before, []byte(extra)...), 0o600); err != nil {
				return "", err.Error(), 1
			}
		}
	}
	return "", "", 0
}
