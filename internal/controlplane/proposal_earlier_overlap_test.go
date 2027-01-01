// This file checks the saved review and assignment when earlier requests change.
package controlplane

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestProposalRefreshReviewsEarlierEdits checks that the project and two
// earlier revisions form one review and the same assignment across restart.
func TestProposalRefreshReviewsEarlierEdits(t *testing.T) {
	const path = "docs/design/retry.md"
	const backoff = "docs/design/backoff.md"
	const prerequisitePath = "docs/design/retry-approval.md"
	const prerequisiteText = "# Retry approval\n\nReview the rule before building.\n"
	const stable = "\n## Ownership\n\nOrders remain recorded.\nThe customer can read them.\nThe receipt remains available.\n"
	const projectBefore = "# Retry\n\nRetry once.\n" + stable
	const projectAfter = "# Retry\n\nRetry six times.\n" + stable
	const earlierBefore = "# Retry\n\nRetry twice.\n" + stable
	const earlierAfter = "# Retry\n\nRetry three times.\n" + stable
	const current = "# Retry\n\nRetry four times.\n" + stable
	const final = earlierAfter + "\nThe last retry is recorded.\n"
	var options Options
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) { options = *opts })
	writeWorkspaceFiles(t, repo, map[string]string{path: projectBefore})
	productionBuildGit(t, repo, "add", "--", path)
	productionBuildGit(t, repo, "commit", "-m", "Save the project retry rule", "--", path)
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	recordProposalRefreshWorkspace(t, cp, repo)
	owner, guide := asCaller(studioOwner, CallerUser), asCaller(studioOwner, CallerGuide)
	files, evaluation, dependencies, module := studioTwoServiceDesign(t)
	// Seed evaluated designs that differ only in authored documents. The public
	// request, choice and assignment methods below own all update transitions.
	propose := func(id string, documents map[string]string) *genhighbay.ChangeCard {
		t.Helper()
		input := maps.Clone(files)
		maps.Copy(input, documents)
		key, op := prepareStudioDraftFixture(t, cp, id, base, input, module, dependencies, evaluation)
		return proposeStudioDraftFixture(t, cp, key, op, genhighbay.ProposeChangePayload{
			ChangeID: id, Analysis: studioCP1Analysis(),
		})
	}
	first := propose("earlier-retry", map[string]string{path: earlierBefore})
	second := propose("earlier-backoff", map[string]string{path: earlierBefore, backoff: "Wait 10 seconds.\n"})
	require.Equal(t, first.Summary, second.Summary, "identical titles still need distinct source labels")
	later := propose("later-policy", map[string]string{path: current, backoff: "Wait 30 seconds.\n"})
	require.Equal(t, []*genhighbay.ChangeRevision{cardReference(first), cardReference(second)}, later.BasedOn)
	prerequisite := propose("retry-approval", map[string]string{prerequisitePath: prerequisiteText})
	prerequisite = reviseOverlapDocuments(t, cp, prerequisite, nil, nil)
	first = reviseOverlapDocuments(t, cp, first, map[string]string{path: earlierAfter, prerequisitePath: prerequisiteText},
		[]*genhighbay.ChangeRevision{cardReference(prerequisite)})
	second = reviseOverlapDocuments(t, cp, second, map[string]string{
		path: final, backoff: "Wait 20 seconds.\n", prerequisitePath: prerequisiteText,
	}, []*genhighbay.ChangeRevision{cardReference(prerequisite), cardReference(first)})
	writeWorkspaceFiles(t, repo, map[string]string{path: projectAfter})
	productionBuildGit(t, repo, "commit", "-m", "Update the project retry rule", "--", path)
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")

	view, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &later.ChangeID})
	require.NoError(t, err)
	recovery, ok := view.ProposalRecovery.AsRequestUpdatedProposal()
	require.True(t, ok)
	require.EqualValues(t, commit, recovery.Source.ProjectCommit)
	require.Equal(t, []*genhighbay.ChangeRevision{
		cardReference(prerequisite), cardReference(first), cardReference(second),
	}, recovery.Source.EarlierRevisions)
	request := &genhighbay.RequestProposalRefreshPayload{
		ChangeID: later.ChangeID, RequestRevision: later.RequestRevision, Source: recovery.Source, IdempotencyKey: "refresh-policy",
	}
	update, err := cp.RequestProposalRefresh(owner, request)
	require.NoError(t, err)
	take := &genhighbay.TakeDesignUpdatePayload{ChangeID: later.ChangeID}
	read := &genhighbay.GetChangePayload{ChangeID: later.ChangeID}
	work, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	require.Equal(t, genhighbay.DesignUpdateWorkKindWaiting, work.Work.Kind())
	card, err := cp.GetChange(owner, read)
	require.NoError(t, err)
	attention, ok := card.DesignUpdates.Items[0].Status.AsNeedsAttention()
	require.True(t, ok)
	review, ok := attention.Attention.AsConflict()
	require.True(t, ok)
	require.Len(t, review.Files, 2)
	require.Equal(t, backoff, review.Files[0].Path)
	require.Equal(t, path, review.Files[1].Path)
	sources := review.Files[1].Sources
	require.Len(t, sources, 3)
	assert.Equal(t, "Project commit "+commit[:7], sources[0].Name)
	assert.Equal(t, fmt.Sprintf("Request 2 “%s”", first.Summary), sources[1].Name)
	assert.Equal(t, fmt.Sprintf("Request 3 “%s”", second.Summary), sources[2].Name)
	require.Len(t, review.Files[0].Sources, 1)
	assert.Equal(t, sources[2].Name, review.Files[0].Sources[0].Name)
	file, err := cp.GetDesignUpdateConflictFile(owner, &genhighbay.GetDesignUpdateConflictFilePayload{
		ChangeID: later.ChangeID, UpdateID: update.UpdateID, RequestRevision: later.RequestRevision, Path: path,
	})
	require.NoError(t, err)
	proposalText, ok := file.Current.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, current, string(proposalText))
	starting, ok := file.StartingResult.Content.AsText()
	require.True(t, ok)
	require.Equal(t, final, string(starting))
	textRead := &genhighbay.GetDesignUpdateConflictTextPayload{
		ChangeID: later.ChangeID, UpdateID: update.UpdateID, RequestRevision: later.RequestRevision, Path: path,
	}
	for i, sides := range [][2]string{{projectBefore, projectAfter}, {earlierBefore, earlierAfter}, {earlierBefore, final}} {
		for side, selector := range [2]string{sources[i].Before, sources[i].After} {
			textRead.Version = selector
			page, err := cp.GetDesignUpdateConflictText(owner, textRead)
			require.NoError(t, err)
			text, ok := page.Content.Content.AsText()
			require.True(t, ok)
			assert.Equal(t, sides[side], string(text))
		}
	}
	_, err = cp.ResolveDesignUpdate(owner, &genhighbay.ResolveDesignUpdatePayload{
		ChangeID: later.ChangeID, UpdateID: update.UpdateID, RequestRevision: later.RequestRevision, Resolution: "proceed",
	})
	require.NoError(t, err)
	work, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	assignment, ok := work.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, review.Files, readAssignedOverlapFiles(t, assignment))
	prepared, err := os.ReadFile(filepath.Join(assignment.InputDirectory, path))
	require.NoError(t, err)
	assert.Equal(t, string(starting), string(prepared))
	prepared, err = os.ReadFile(filepath.Join(assignment.InputDirectory, backoff))
	require.NoError(t, err)
	assert.Equal(t, "Wait 20 seconds.\n", string(prepared))
	prepared, err = os.ReadFile(filepath.Join(assignment.InputDirectory, prerequisitePath))
	require.NoError(t, err)
	assert.Equal(t, prerequisiteText, string(prepared))
	require.NoError(t, cp.Close())
	reopened, err := newControlPlaneFixture(options)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	work, err = reopened.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	resumed, ok := work.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, assignment, resumed)
	assert.Equal(t, review.Files, readAssignedOverlapFiles(t, resumed))
	// The Architect can edit local files. Membership still comes from the card.
	require.NoError(t, os.WriteFile(resumed.AcceptedInputPath, []byte(`{"resolved_conflicts":[]}`), 0o600))
	assignedRead := &genhighbay.ReadAssignedOverlapInputPayload{
		ChangeID: later.ChangeID, UpdateID: update.UpdateID, RequestRevision: later.RequestRevision,
		Path: path, Version: sources[0].After,
	}
	page, err := reopened.ReadAssignedOverlapInput(guide, assignedRead)
	require.NoError(t, err)
	intervening, ok := page.Content.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, projectAfter, string(intervening))
	assignedRead.Path = backoff
	assignedRead.Version = sources[1].After
	_, err = reopened.ReadAssignedOverlapInput(guide, assignedRead)
	assertRefused(t, err, "not_found")
	_, err = reopened.CancelDesignUpdate(owner, &genhighbay.CancelDesignUpdatePayload{
		ChangeID: later.ChangeID, UpdateID: update.UpdateID,
	})
	require.NoError(t, err)
	request.IdempotencyKey = "refresh-before-earlier-revision-changes"
	staleUpdate, err := reopened.RequestProposalRefresh(owner, request)
	require.NoError(t, err)
	work, err = reopened.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	require.Equal(t, genhighbay.DesignUpdateWorkKindWaiting, work.Work.Kind())
	saved := loadMetadataRecord(t, reopened, later.ChangeID).designUpdate(staleUpdate.UpdateID)
	require.NotNil(t, saved.waitingOverlap())
	reviseOverlapDocuments(t, reopened, first, map[string]string{path: "# Retry\n\nRetry five times.\n"}, first.BasedOn)
	card, err = reopened.GetChange(owner, read)
	require.NoError(t, err)
	require.Len(t, card.DesignUpdates.Items, 2)
	attention, ok = card.DesignUpdates.Items[1].Status.AsNeedsAttention()
	require.True(t, ok)
	stale, ok := attention.Attention.AsConflictUnavailable()
	require.True(t, ok)
	assert.Contains(t, stale.Reason, "Stop this refresh and request it again")
	assert.Equal(t, later.RequestRevision, stale.RequestRevision)
	choice := &genhighbay.ResolveDesignUpdatePayload{
		ChangeID: later.ChangeID, UpdateID: staleUpdate.UpdateID, RequestRevision: later.RequestRevision, Resolution: "proceed",
	}
	_, err = reopened.ResolveDesignUpdate(owner, choice)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, stale.Reason)
	unchanged := loadMetadataRecord(t, reopened, later.ChangeID).designUpdate(staleUpdate.UpdateID)
	assert.Equal(t, saved, unchanged, "reading and refusing a stale source do not save a choice or obstacle")
	choice.Resolution = "stop"
	stopped, err := reopened.ResolveDesignUpdate(owner, choice)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.DesignUpdateStateKindNotApplied, stopped.Status.Kind())
	assert.Equal(t, later.RequestRevision, loadMetadataRecord(t, reopened, later.ChangeID).latest().card.RequestRevision)
}

// readAssignedOverlapFiles reads the version selectors from the same input
// file that the Architect receives.
func readAssignedOverlapFiles(t *testing.T, work *genhighbay.DesignUpdateWorkBranchApplying) []*genhighbay.DesignOverlapFile {
	t.Helper()
	data, err := os.ReadFile(work.AcceptedInputPath)
	require.NoError(t, err)
	var input struct {
		Resolved []*genhighbay.DesignOverlapFile `json:"resolved_conflicts"`
	}
	require.NoError(t, json.Unmarshal(data, &input))
	return input.Resolved
}

// cardReference identifies the earlier revision a dependent proposal records.
func cardReference(card *genhighbay.ChangeCard) *genhighbay.ChangeRevision {
	return &genhighbay.ChangeRevision{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}
}

// reviseOverlapDocuments seeds a new saved Markdown-only revision. The design
// evaluation still describes the same Go source, and the prior files stay in History.
func reviseOverlapDocuments(
	t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard, changed map[string]string, basis []*genhighbay.ChangeRevision,
) *genhighbay.ChangeCard {
	t.Helper()
	record := loadMetadataRecord(t, cp, card.ChangeID)
	previous := record.latest()
	files := readDesignFixture(t, cp, previous.designCommit)
	maps.Copy(files, changed)
	record.designCommit = saveDesignFixture(t, cp, files)
	next := *previous.card
	next.BasedOn = basis
	revision, err := computeCanonicalRevisionWithEvidence(
		&next, record.owner, record.designCommit, previous.designDeps, previous.stories,
		previous.decisionAnswers, previous.decisionChanges, previous.dependencyReview,
		previous.architectureReview.revisionIdentity(previous.baselineCommit), previous.madeFrom,
	)
	require.NoError(t, err)
	next.RequestRevision = revision
	record.card = &next
	record.rememberDesign(previous)
	saveMetadataRecord(t, cp, record)
	return &next
}
