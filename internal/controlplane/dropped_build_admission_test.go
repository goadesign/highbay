// This file preserves real post-drop recovery when content keeps the same digest.
package controlplane

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDroppedBuildSameRevisionRecovery covers an unchanged design with a new
// post-drop refresh, both before and after the project has built services.
func TestDroppedBuildSameRevisionRecovery(t *testing.T) {
	t.Parallel()
	t.Run("new system", func(t *testing.T) {
		t.Parallel()
		exerciseDroppedBuildSameRevisionRecovery(t, false)
	})
	t.Run("existing system", func(t *testing.T) {
		t.Parallel()
		exerciseDroppedBuildSameRevisionRecovery(t, true)
	})
}

// TestDraftedBeforeDropMatchesOnlyAgreedProvenance covers the strict generation
// boundary and the separate missing-agreement/design admission conditions.
func TestDraftedBeforeDropMatchesOnlyAgreedProvenance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		agreed, design, dropped bool
		draft                   uint64
		want                    bool
	}{
		{name: "before actual drop", agreed: true, design: true, dropped: true, draft: 1, want: true},
		{name: "at actual drop", agreed: true, design: true, dropped: true, draft: 2},
		{name: "after actual drop", agreed: true, design: true, dropped: true, draft: 3},
		{name: "no actual drop", agreed: true, design: true, draft: 1},
		{name: "no agreement", design: true, dropped: true, draft: 1},
		{name: "no saved provenance", agreed: true, dropped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := storedChangeCard{card: &genhighbay.ChangeCardResult{
				Status: StatusNeedsConfirmation, RequestRevision: "revision",
			}}
			if tc.agreed {
				record.card.Status = StatusConfirmed
			}
			if tc.design {
				record.madeFrom = &madeFromSnapshot{Start: madeFromStart{Write: tc.draft}}
			}
			provenance := madeFromRecord{Start: madeFromStart{Write: 2}}
			if tc.dropped {
				provenance.Start.Dropped = &droppedBuild{}
			}
			assert.Equal(t, tc.want, draftedBeforeDrop(record, provenance))
		})
	}
}

// exerciseDroppedBuildSameRevisionRecovery uses the real draft evaluator and
// build producer on either a first change or a change to a committed design.
func exerciseDroppedBuildSameRevisionRecovery(t *testing.T, existingDesign bool) {
	t.Helper()
	workspace, _, cp := newStudioBuildHarness(t)
	guide := asCaller(studioOwner, CallerGuide)
	user := asCaller(studioOwner, CallerUser)
	files, evaluation, dependencies, goMod := studioTwoServiceDesign(t)
	if existingDesign {
		baseline := maps.Clone(files)
		const storyFile = "design/stories/flows.go"
		baseline[storyFile] = strings.Replace(baseline[storyFile], "Alpha recorded item", "Alpha queued item", 1)
		writeWorkspaceFiles(t, workspace, baseline)
		productionBuildGit(t, workspace, "add", "--", "design", "diagram", "docs/design", "services")
		productionBuildGit(t, workspace, "commit", "-m", "Commit the existing system design")
	}
	base := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	card := confirmStudioChange(t, cp, "same-revision", base, files, goMod, dependencies, evaluation)
	_, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	observed, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	require.NotNil(t, observed.OpID)
	cp.mu.RLock()
	original, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	read := func(want bool) *genhighbay.StartedBuild {
		t.Helper()
		public, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
		require.NoError(t, err)
		assert.Equal(t, want, public.DraftedBeforeDrop)
		started, ok := public.Build.AsStarted()
		require.True(t, ok)
		return started
	}
	revise := func(op *string) *genhighbay.ChangeCardResult {
		t.Helper()
		examples := make([]*genhighbay.CP1RevisionAnalysisExample, 0, len(card.Examples))
		for _, example := range card.Examples {
			id := example.ID
			examples = append(examples, &genhighbay.CP1RevisionAnalysisExample{
				PriorID: &id, Scenario: example.Scenario, InputSummary: example.InputSummary,
				ExpectedOutcome: example.ExpectedOutcome, VerificationKind: example.VerificationKind,
			})
		}
		revised, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
			RevisionNote:     "Revise the change.",
			StoryRefreshOpID: op,
			Analysis: &genhighbay.CP1RevisionAnalysis{
				Summary: card.Summary, Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
				Examples: examples, RemovedExampleIds: []string{}, PreservedBehaviors: card.PreservedBehaviors,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, revised.ProposedRevision)
		return revised
	}
	confirm := func(revised *genhighbay.ChangeCardResult) (*genhighbay.ChangeCardResult, error) {
		t.Helper()
		return cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID: card.ChangeID, RequestRevision: revised.ProposedRevision.RequestRevision,
			Answers: card.Answers, Examples: revised.ProposedRevision.Examples,
		})
	}
	readAgreement := func(revised *genhighbay.ChangeCardResult) string {
		t.Helper()
		proposal := revised.ProposedRevision.RequestRevision
		snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
			ChangeID: &card.ChangeID, RequestRevision: &proposal,
		})
		require.NoError(t, err)
		require.NotNil(t, snapshot.Agreement)
		return snapshot.Agreement.State
	}
	read(false)
	// A waiting pre-drop proposal cannot repair provenance.
	stale := revise(nil)
	dropped, err := cp.DropBuild(user, &genhighbay.DropBuildPayload{
		ChangeID: card.ChangeID, StartedAt: verdictTime(original.StartedAt),
	})
	require.NoError(t, err)
	assert.True(t, dropped.DraftedBeforeDrop)
	read(true)
	assert.Equal(t, "blocked", readAgreement(stale))
	_, err = confirm(stale)
	assertRefused(t, err, "unprocessable")
	_, err = cp.DeclineRevision(user, &genhighbay.DeclineRevisionPayload{
		ChangeID: card.ChangeID, RequestRevision: stale.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	staleBuild := read(true)
	assert.True(t, staleBuild.InForce)
	_, err = cp.StartBuild(user, &genhighbay.StartBuildPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	assertRefused(t, err, "drafted_before_drop")
	// Evaluate the same authored files with the new draft provenance.
	readDraftForTest(t, cp)
	writeWorkspaceFiles(t, filepath.Join(workspace, draftFolderName), files)
	refreshed := mustRefreshStory(t, cp, guide)
	require.NotEqual(t, *observed.OpID, *refreshed.OpID)
	revised := revise(refreshed.OpID)
	read(true) // A refreshed proposal still waits beside the stale agreement.
	assert.Equal(t, "ready", readAgreement(revised))
	adopted, err := confirm(revised)
	require.NoError(t, err, "the same design can be agreed on after a new post-drop refresh")
	assert.Equal(t, card.RequestRevision, adopted.RequestRevision)
	beforeCard, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, beforeCard.RequestRevision)
	assert.Nil(t, beforeCard.ProposedRevision)
	before := read(false)
	assert.True(t, before.InForce)
	assert.Equal(t, genhighbay.BuildTakingKindDropped, before.Taking.Kind())
	started, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{
		ChangeID: card.ChangeID, RequestRevision: beforeCard.RequestRevision,
	})
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, started.Build.RequestRevision)
	afterCard, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, beforeCard.RequestRevision, afterCard.RequestRevision)
	assert.Equal(t, beforeCard.Examples, afterCard.Examples)
	assert.Nil(t, afterCard.ProposedRevision)
	after := read(false)
	assert.True(t, after.InForce)
	assert.Equal(t, genhighbay.BuildTakingKindBuilding, after.Taking.Kind())
	assert.False(t, after.Builder.Read)
	assert.False(t, after.TestWriter.Read)
	assert.Zero(t, after.TestWriter.Report)
	cp.mu.RLock()
	next, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, original.Number+1, next.Number)
	assert.Equal(t, productionBuildGit(t, workspace, "rev-parse", "HEAD"), next.Base)
	assert.NotEqual(t, original.StartedAt, next.StartedAt)
}
