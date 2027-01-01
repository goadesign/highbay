// These tests check the committed dependency versions a proposal can expose to its owner.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
)

// TestProposalDependencyFilesReadPinnedChanges checks that the owner can
// open the reviewed files after the project checkout moves.
func TestProposalDependencyFilesReadPinnedChanges(t *testing.T) {
	t.Parallel()
	const (
		projectMod = "module example.com/shop\n\ngo 1.27.3\n"
		projectSum = "example.com/legacy v1.0.0 h1:old\n"
		addedSum   = "example.com/new v1.0.0 h1:new\n"
		newComment = "// retain the documented module version\n"
	)
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{"design/design.go": "package design\n"})
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	productionBuildGit(t, repo, "add", "--", "design/design.go")
	productionBuildGit(t, repo, "commit", "-m", "Start without a module manifest")
	noManifest := productionBuildGit(t, repo, "rev-parse", "HEAD")
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": projectMod, "go.sum": projectSum})
	productionBuildGit(t, repo, "add", "--", "go.mod", "go.sum")
	productionBuildGit(t, repo, "commit", "-m", "Record the project dependencies")
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	cp := newControlPlane(t, Options{WorkspaceDir: repo})
	owner := asCaller(cp.team.Owner, CallerUser)
	candidate := map[string]string{"go.mod": projectMod + newComment, "go.sum": addedSum}
	card := saveDraftSourceCardFixture(t, cp, "module-review", candidate)
	record := loadMetadataRecord(t, cp, card.ChangeID)
	record.madeFrom.Start.ProjectCommit = noManifest
	added, err := compareProposalDependencies(t.Context(), repo, record.madeFrom, map[string]string{"go.mod": projectMod})
	require.NoError(t, err, "the absence of go.mod at a readable commit is an ordinary addition")
	require.Len(t, added.Files, 1)
	assert.Equal(t, genhighbay.DependencyFile("go.mod"), added.Files[0].Name)

	record.madeFrom.Start.ProjectCommit = commit
	review, err := compareProposalDependencies(t.Context(), repo, record.madeFrom, candidate)
	require.NoError(t, err)
	require.Len(t, review.Files, 2)
	assert.Equal(t, genhighbay.DependencyFile("go.mod"), review.Files[0].Name)
	assert.Equal(t, genhighbay.DependencyFile("go.sum"), review.Files[1].Name)
	require.NotEmpty(t, review.Files[0].Digest)
	require.NotEmpty(t, review.Files[1].Digest)
	emptyReview, err := compareProposalDependencies(
		t.Context(), repo, record.madeFrom, map[string]string{"go.mod": projectMod},
	)
	require.NoError(t, err)
	assert.Empty(t, emptyReview.Files, "an unchanged earlier proposal has no files to review")
	oldID, err := computeCanonicalRevisionWithStories(
		record.card, record.owner, record.designCommit, record.designDeps, record.stories, nil,
	)
	require.NoError(t, err)
	unchangedID, err := computeCanonicalRevisionWithEvidence(
		record.card, record.owner, record.designCommit, record.designDeps, record.stories,
		nil, nil, emptyReview, nil, record.madeFrom,
	)
	require.NoError(t, err)
	assert.Equal(t, oldID, unchangedID, "recording a completed empty comparison preserves the revision")

	// The detail route requires the same saved comparison as Agreement.
	saveMetadataRecord(t, cp, record)
	file := &genhighbay.GetProposalDependencyFilePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, File: "go.mod",
	}
	_, err = cp.GetProposalDependencyFile(owner, file)
	assertRefusalSays(t, err, "unavailable", dependencyComparisonNeedsRefresh)

	record.dependencyReview = review
	record.card.RequestRevision, err = computeCanonicalRevisionWithEvidence(
		record.card, record.owner, record.designCommit, record.designDeps, record.stories,
		nil, nil, review, nil, record.madeFrom,
	)
	require.NoError(t, err)
	saveMetadataRecord(t, cp, record)
	file.RequestRevision = record.card.RequestRevision
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": projectMod + "// later project edit\n", "go.sum": ""})
	productionBuildGit(t, repo, "commit", "-m", "Change project files after the proposal", "--", "go.mod", "go.sum")
	moved := productionBuildGit(t, repo, "rev-parse", "HEAD")
	olderBasis := *record.madeFrom
	olderBasis.ProjectCommit = moved
	err = cp.cards.checkAgreedBuildGoMod(t.Context(), repo, "", moved, record.designCommit, &olderBasis, nil)
	assertRefusalSays(t, err, "design_changed_outside", "dependency comparison")
	renewed, err := compareProposalDependencies(t.Context(), repo, &olderBasis, candidate)
	require.NoError(t, err)
	renewedID, err := computeCanonicalRevisionWithEvidence(
		record.card, record.owner, record.designCommit, record.designDeps, record.stories,
		nil, nil, renewed, nil, &olderBasis,
	)
	require.NoError(t, err)
	assert.NotEqual(t, file.RequestRevision, renewedID, "the same draft compared to other project bytes is a different proposal")
	require.NoError(t, cp.cards.checkAgreedBuildGoMod(
		t.Context(), repo, "", moved, record.designCommit, &olderBasis, renewed,
	))
	detail, err := cp.GetProposalDependencyFile(owner, file)
	require.NoError(t, err)
	patch, ok := detail.Patch.Content.AsPatch()
	require.True(t, ok)
	assert.Contains(t, string(patch), "+"+strings.TrimSpace(newComment))
	original, ok := detail.Before.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, projectMod, string(original))
	proposed, ok := detail.After.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, projectMod+newComment, string(proposed))

	file.File = "go.sum"
	detail, err = cp.GetProposalDependencyFile(owner, file)
	require.NoError(t, err)
	original, ok = detail.Before.Content.AsText()
	require.True(t, ok)
	proposed, ok = detail.After.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, projectSum, string(original))
	assert.Equal(t, projectSum+addedSum, string(proposed), "a draft-only checksum deletion has no effect")
	_, err = cp.GetProposalDependencyFile(asCaller(cp.team.Owner, CallerGuide), file)
	assertRefusalSays(t, err, "forbidden", "only the project owner")

	// An unavailable checksum blob must not prevent opening go.mod. The
	// committed object is temporarily moved only within this test repository.
	blob := productionBuildGit(t, repo, "rev-parse", commit+":go.sum")
	object := filepath.Join(repo, ".git", "objects", blob[:2], blob[2:])
	parked := object + ".parked"
	require.NoError(t, os.Rename(object, parked))
	t.Cleanup(func() { assert.NoError(t, os.Rename(parked, object)) })
	file.File = "go.mod"
	_, err = cp.GetProposalDependencyFile(owner, file)
	require.NoError(t, err)
	file.File = "go.sum"
	_, err = cp.GetProposalDependencyFile(owner, file)
	assertRefusalSays(t, err, "unavailable", "dependency comparison")

	// Swapping the reviewed file names without changing the revision would
	// misstate the work the owner agreed to and must fail to load.
	record.dependencyReview.Files[0].Name = "go.sum"
	saveMetadataRecord(t, cp, record)
	_, err = cp.GetProposalDependencyFile(owner, file)
	require.ErrorContains(t, err, "does not match its request_revision")
}

// TestAgreementRecoversAfterDependencyReadFailure verifies that unreadable
// evidence holds Agreement and that the original proposal can open again.
func TestAgreementRecoversAfterDependencyReadFailure(t *testing.T) {
	repo, _, cp := newStudioBuildHarness(t)
	owner := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	files := studioTwoServiceModule(t)
	files["go.mod"] += "\n// Module reviewed with the design.\n"
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod": files["go.mod"], "go.sum": files["go.sum"],
	})
	productionBuildGit(t, repo, "commit", "-m", "Record the module for design", "--", "go.mod", "go.sum")
	readDraftForTest(t, cp)
	writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), files)
	original := mustRefreshStory(t, cp, guide)
	card, err := proposeWithBriefFixture(t, cp, guide, "Explain when an order is recorded.", &genhighbay.ProposeChangePayload{
		ChangeID: "order-intake", StoryRefreshOpID: original.OpID, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	reviewID := fixtureReviewID(t, cp, card.ChangeID, card.RequestRevision)
	confirmation := &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Answers: map[string]string{},
		Examples: card.Examples, WaiveSkeptic: true, WaiveReviewID: &reviewID,
	}
	// verifyRefusal checks the whole message, so a refusal cannot also carry
	// a recovery step that outlives the failure.
	verifyRefusal := func(t *testing.T, err error, name, message string) {
		t.Helper()
		var refusal *goa.ServiceError
		require.ErrorAs(t, err, &refusal)
		assert.Equal(t, name, refusal.Name)
		assert.Equal(t, message, refusal.Message)
		saved := loadMetadataRecord(t, cp, card.ChangeID)
		assert.Empty(t, saved.agreedRevision())
		assert.Equal(t, card.RequestRevision, saved.latest().card.RequestRevision)
	}
	t.Run("interrupted dependency read", func(t *testing.T) {
		caller, cancel := context.WithCancel(owner)
		t.Cleanup(cancel)
		resume := startPausedInGit(t, "cat-file --batch", "Agreement reached the dependency file comparison",
			func() error {
				_, err := cp.ConfirmIntent(caller, confirmation)
				return err
			})
		cancel()
		verifyRefusal(t, resume(), "unavailable",
			"Highbay didn’t save this agreement. It temporarily couldn’t read the dependency comparison.")
	})
	proposed := loadMetadataRecord(t, cp, card.ChangeID).latest()
	reviewed := proposed.madeFrom.projectCommit()
	for _, missing := range []struct {
		name, gitDir, commit string
		canRetry             bool
		reason, refusal      string
	}{
		{
			name: "missing committed dependency file", gitDir: filepath.Join(repo, ".git"), commit: reviewed,
			canRetry: true, reason: "Restore project commit " + reviewed,
			refusal: "Highbay didn’t save this agreement. It couldn’t read the dependency files at project commit " + reviewed + ".",
		},
		{
			name: "missing saved proposal file", gitDir: filepath.Join(cp.cards.dir, designRepoName), commit: proposed.designCommit,
			reason:  "Ask the Architect to update the draft and publish a new proposal.",
			refusal: "Highbay didn’t save this agreement. It couldn’t verify the saved dependency comparison.",
		},
	} {
		t.Run(missing.name, func(t *testing.T) {
			blob := productionBuildGit(t, missing.gitDir, "rev-parse", missing.commit+":go.mod")
			object := filepath.Join(missing.gitDir, "objects", blob[:2], blob[2:])
			parked := object + ".parked"
			require.NoError(t, os.Rename(object, parked))
			t.Cleanup(func() { assert.NoError(t, os.Rename(parked, object)) })

			page, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
			require.NoError(t, err)
			current, unavailable := page.DependencyChanges.AsUnavailable()
			require.True(t, unavailable)
			assert.Equal(t, missing.canRetry, current.CanRetry)
			assert.Contains(t, current.Reason, missing.reason)
			_, err = cp.ConfirmIntent(owner, confirmation)
			verifyRefusal(t, err, "unprocessable", missing.refusal)
		})
	}
	page, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	_, compared := page.DependencyChanges.AsCompared()
	require.True(t, compared, "restoring the original Git object makes the same comparison available")
	agreement, err := confirmStudioFixture(t, cp, owner, confirmation)
	require.NoError(t, err)
	saved := loadMetadataRecord(t, cp, card.ChangeID)
	assert.Equal(t, agreement.RequestRevision, saved.agreedRevision())

	t.Run("a newer proposal saves while the comparison waits", func(t *testing.T) {
		revise := func(prior, summary string) (*genhighbay.ChangeCard, error) {
			analysis := studioCP1RevisionAnalysis(agreement.Examples)
			analysis.Summary = summary
			return testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
				ChangeID: card.ChangeID, RequestRevision: prior, Prompt: card.Prompt,
				RevisionNote: summary, Analysis: analysis,
			}))
		}
		first, err := revise(agreement.RequestRevision, "Explain when the system records the order.")
		require.NoError(t, err)
		require.NotNil(t, first.ProposedRevision)
		prior := first.ProposedRevision.RequestRevision
		firstReviewID := fixtureReviewID(t, cp, card.ChangeID, prior)
		pending := &genhighbay.ConfirmIntentPayload{
			ChangeID: card.ChangeID, RequestRevision: prior, Answers: map[string]string{},
			Examples: agreement.Examples, WaiveSkeptic: true, WaiveReviewID: &firstReviewID,
		}
		caller, cancel := context.WithCancel(owner)
		t.Cleanup(cancel)
		resume := startPausedInGit(t, "cat-file --batch", "Agreement reached the dependency file comparison",
			func() error {
				_, err := cp.ConfirmIntent(caller, pending)
				return err
			})
		type result struct {
			card *genhighbay.ChangeCard
			err  error
		}
		revised := make(chan result, 1)
		go func() {
			card, err := revise(prior, "Describe the recorded order.")
			revised <- result{card: card, err: err}
		}()
		var next result
		select {
		case next = <-revised:
		case <-time.After(5 * time.Second):
			cancel()
			err := resume()
			t.Fatalf("ReviseChange waited for the dependency comparison: %v", err)
		}
		require.NoError(t, next.err)
		require.NotNil(t, next.card.ProposedRevision)
		cancel()
		assertRefusalSays(t, resume(), "conflict", "request_revision mismatch")
		after := loadMetadataRecord(t, cp, card.ChangeID)
		assert.Equal(t, agreement.RequestRevision, after.agreedRevision())
		assert.Equal(t, next.card.ProposedRevision.RequestRevision, after.latest().card.RequestRevision)
	})

	t.Run("the saved design needs a fresh proposal", func(t *testing.T) {
		stored := loadMetadataRecord(t, cp, card.ChangeID).latest()
		designRepo := filepath.Join(cp.cards.dir, designRepoName)
		blob := productionBuildGit(t, designRepo, "rev-parse", stored.designCommit+":go.mod")
		object := filepath.Join(designRepo, "objects", blob[:2], blob[2:])
		parked := object + ".parked"
		require.NoError(t, os.Rename(object, parked))
		t.Cleanup(func() { assert.NoError(t, os.Rename(parked, object)) })

		blocked, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
		require.NoError(t, err)
		unavailable, ok := blocked.DependencyChanges.AsUnavailable()
		require.True(t, ok)
		assert.False(t, unavailable.CanRetry)
		assert.Equal(t, dependencyComparisonNeedsRefresh, unavailable.Reason)
		repeated, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
		require.NoError(t, err)
		stillUnavailable, ok := repeated.DependencyChanges.AsUnavailable()
		require.True(t, ok)
		assert.Equal(t, unavailable, stillUnavailable)

		files["go.mod"] += "\nexclude example.com/legacy v1.0.0\n"
		writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), files)
		refreshed := mustRefreshStory(t, cp, guide)
		analysis := studioCP1RevisionAnalysis(agreement.Examples)
		analysis.Summary = "Review the dependency on a fresh design"
		revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: stored.card.RequestRevision, Prompt: card.Prompt,
			RevisionNote: analysis.Summary, StoryRefreshOpID: refreshed.OpID, Analysis: analysis,
		}))
		require.NoError(t, err)
		require.NotNil(t, revised.ProposedRevision)
		available, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{
			ChangeID: &card.ChangeID, RequestRevision: &revised.ProposedRevision.RequestRevision,
		})
		require.NoError(t, err)
		compared, ok := available.DependencyChanges.AsCompared()
		require.True(t, ok)
		assert.Equal(t, []genhighbay.DependencyFile{"go.mod"}, compared.Files)
	})
}

// TestStudioBuildGoSumKeepsOnlyApprovedAdditions checks the staged result
// after the project advances and removes a line in the proposal's source.
func TestStudioBuildGoSumKeepsOnlyApprovedAdditions(t *testing.T) {
	t.Parallel()
	const (
		removed = "example.com/legacy v1.0.0 h1:old\n"
		kept    = "example.com/current v1.0.0 h1:current\n"
		added   = "example.com/new v1.0.0 h1:new\n"
	)
	approved := newChecksumLines(removed, removed+added)
	actual, present := studioBuildGoSum(map[string]string{"go.sum": kept}, approved, nil)
	require.True(t, present)
	assert.Equal(t, kept+added, actual)
}
