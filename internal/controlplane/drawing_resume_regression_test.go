package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDrawingReviewBuildUsesApprovedCheckout exercises both owner actions on
// the approved agreement and keeps the same paused target and copy on refusal.
func TestDrawingReviewBuildUsesApprovedCheckout(t *testing.T) {
	fixture := newProposalArchitectureFixture(t, "gen/shared")
	cp, feature := fixture.cp, fixture.card
	repo, pinned := fixture.target.Directory, string(fixture.target.Commit)
	owner := asCaller(cp.team.Owner, CallerUser)
	page, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &feature.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, page.ProposalArchitecture)
	offer, ok := page.ProposalArchitecture.SeparateRepair.AsAvailable()
	require.True(t, ok)
	review, err := cp.StartArchitectureRepair(owner, &genhighbay.StartArchitectureRepairPayload{
		ChangeID: feature.ChangeID, RequestRevision: feature.RequestRevision,
		RepairChangeID: offer.RepairChangeID, ExpectedCommit: fixture.target.Commit,
	})
	require.NoError(t, err)
	card := saveBuildStoryCard(t, cp, review.ChangeID, StatusConfirmed, nil)
	agreement := &genhighbay.BuildAgreement{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}
	const branch = "main"
	checkoutReason := "original branch \"main\" at commit " + pinned

	// Start sees only the owner's committed go.mod change. It must keep the
	// agreed review and name the branch at its approved commit.
	module, err := os.ReadFile(filepath.Join(repo, "go.mod"))
	require.NoError(t, err)
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": string(module) + "\n// Later dependency edit.\n"})
	productionBuildGit(t, repo, "commit", "-m", "Save a later module edit", "--", "go.mod")
	later := productionBuildGit(t, repo, "rev-parse", "HEAD")
	started, err := cp.AddToBuild(owner, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{agreement},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.Nil(t, started)
	assertRefusalSays(t, err, "conflict", checkoutReason)
	assertNoBuildSaved(t, cp, card.ChangeID)

	// This disposable checkout keeps the later branch. Stage a ready Build
	// from the original pin with an actual linked Tester copy.
	const laterBranch = "later-project-work"
	productionBuildGit(t, repo, "branch", "-m", laterBranch)
	productionBuildGit(t, repo, "switch", "-c", branch, pinned)
	build := fixtureOpenBuild(t, cp, card, buildRolesTestWriterOnly)
	build.WorkerSlots, build.Slices = nil, nil
	build.TestWriterOnly, build.AssembledCommit = true, build.CurrentBaseCommit()
	build.Targets[0].ProjectBranch = branch
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &build})
	tester, err := testwriter.MakeCopy(t.Context(), repo, testwriter.TestsRole,
		testwriter.TestsRole.Branch(build.Number), build.CurrentBaseCommit())
	require.NoError(t, err)
	const testerWork = "Uncommitted drawing review tests.\n"
	writeWorkspaceFiles(t, tester.Project(), map[string]string{"test-notes.txt": testerWork})
	target := genhighbay.BuildTargetID(build.AttemptID)
	paused, err := cp.PauseBuild(owner, &genhighbay.PauseBuildPayload{TargetID: target})
	require.NoError(t, err)
	require.True(t, paused.Paused)
	require.Equal(t, target, paused.Target.ID)

	productionBuildGit(t, repo, "merge", "--ff-only", laterBranch)
	resume := &genhighbay.ResumeBuildPayload{TargetID: target}
	result, err := cp.ResumeBuild(owner, resume)
	require.Nil(t, result)
	assertRefusalSays(t, err, "conflict", checkoutReason)
	productionBuildGit(t, repo, "switch", "-c", "other-branch-at-the-pin", pinned)
	result, err = cp.ResumeBuild(owner, resume)
	require.Nil(t, result)
	assertRefusalSays(t, err, "conflict", checkoutReason)
	stillPaused := mustOpenBuildFile(t, cp)
	assert.True(t, stillPaused.Paused)
	assert.Equal(t, build.Targets, stillPaused.Targets)
	assert.Empty(t, stillPaused.PendingTargets)

	productionBuildGit(t, repo, "branch", "-m", branch, "advanced-original-branch")
	productionBuildGit(t, repo, "switch", "-c", branch, pinned)
	result, err = cp.ResumeBuild(owner, resume)
	require.NoError(t, err)
	assert.False(t, result.Paused)
	assert.Equal(t, target, result.Target.ID)
	assert.Equal(t, build.Targets, mustOpenBuildFile(t, cp).Targets)
	assert.Equal(t, later, productionBuildGit(t, repo, "rev-parse", "refs/heads/"+laterBranch))
	kept, err := os.ReadFile(filepath.Join(tester.Project(), "test-notes.txt"))
	require.NoError(t, err)
	assert.Equal(t, testerWork, string(kept))
}
