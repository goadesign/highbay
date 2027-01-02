// This file checks the saved-operation boundary with explicit evaluation
// fixtures. Native workspace journeys use the real refresh fixture separately.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestAdoptionKeepsOnlyItsOwnSnapshotHistory fixes the A/op-B/intervening-C
// counterexample: the card holds A/B, while the live list retains A/C/B.
func TestAdoptionKeepsOnlyItsOwnSnapshotHistory(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	const file = "design/design.go"
	a := "package design\n\nconst Version = \"A\"\n"
	b := "package design\n\nconst Version = \"B\"\n"
	c := "package design\n\nconst Version = \"C\"\n"
	writeWorkspaceFiles(t, project, validWorkspaceStub(a))
	cp := newControlPlane(t, Options{WorkspaceDir: project})
	_, initial := readDraftForTest(t, cp)
	writeWorkspaceFiles(t, filepath.Join(project, draftFolderName), map[string]string{file: b})
	opID := seedStoryRefreshForTest(t, cp, "alice@example.com", storyRefreshStateSucceeded, sampleAdoptedStories(), "")
	selected, err := cp.adoptStoryRefresh(Principal{ID: "alice@example.com"}, opID)
	require.NoError(t, err)
	selectedHistory := cloneMadeFromSnapshot(selected.madeFrom)
	cp.draftMu.Lock()
	func() {
		defer cp.draftMu.Unlock()
		live, _, err := cp.cards.loadMadeFrom()
		require.NoError(t, err)
		live.Write++
		_, err = cp.enterDraftVersion(&live, file, map[string]string{file: c})
		require.NoError(t, err)
		require.NoError(t, cp.cards.saveMadeFrom(live))
	}()
	// Neither folder remains readable as a design. Adoption still selects B.
	writeWorkspaceFiles(t, project, map[string]string{"go.mod": "broken", file: "not Go"})
	writeWorkspaceFiles(t, filepath.Join(project, draftFolderName), map[string]string{file: "not Go"})
	card, err := proposeWithBriefFixture(t, cp, asCaller("alice@example.com", CallerGuide), "Keep refunds bounded", &genhighbay.ProposeChangePayload{
		ChangeID: "selected-b", Analysis: refundAnalysis("Keep refunds bounded"),
		StoryRefreshOpID: &opID,
	})
	require.NoError(t, err)
	saved := loadMetadataRecord(t, cp, card.ChangeID)
	assert.Equal(t, selected.files, readDesignFixture(t, cp, saved.designCommit))
	assert.Equal(t, selected.stories, saved.stories)
	assert.Equal(t, selected.architecture, saved.architecture)
	assert.Equal(t, initial.Start, saved.madeFrom.Start)
	assert.Equal(t, []madeFromVersion{
		{Version: designversion.Version(file, a), Entered: 1}, {Version: designversion.Version(file, b), Entered: 3},
	}, saved.madeFrom.Entries[file])
	live, _, err := cp.cards.loadMadeFrom()
	require.NoError(t, err)
	assert.Equal(t, []madeFromVersion{
		{Version: designversion.Version(file, a), Entered: 1}, {Version: designversion.Version(file, c), Entered: 2},
		{Version: designversion.Version(file, b), Entered: 3},
	}, live.Entries[file])
	again, err := cp.adoptStoryRefresh(Principal{ID: "alice@example.com"}, opID)
	require.NoError(t, err)
	assert.Equal(t, selectedHistory, again.madeFrom, "saving cannot rewrite the retained operation")
}

// TestSnapshotStorageFailureLeavesTheCardAbsent exercises the actual list
// writer failure and records truthful failure telemetry on the owning operation.
func TestSnapshotStorageFailureLeavesTheCardAbsent(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	writeWorkspaceFiles(t, project, validWorkspaceStub("package design\n"))
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	cp := newControlPlane(t, Options{WorkspaceDir: project, TracerProvider: provider})
	opID := seedStoryRefreshForTest(t, cp, "alice@example.com", storyRefreshStateSucceeded, nil, "")
	before, err := os.ReadFile(filepath.Join(cp.cards.dir, madeFromFileName))
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(cp.cards.dir, madeFromStagingFile), 0o700))
	_, err = proposeWithBriefFixture(t, cp, asCaller("alice@example.com", CallerGuide), "Keep refunds bounded", &genhighbay.ProposeChangePayload{
		ChangeID: "chg", Analysis: refundAnalysis("Keep refunds bounded"), StoryRefreshOpID: &opID,
	})
	require.Error(t, err)
	_, exists, err := cp.cards.load("chg")
	require.NoError(t, err)
	assert.False(t, exists)
	after, err := os.ReadFile(filepath.Join(cp.cards.dir, madeFromFileName))
	require.NoError(t, err)
	assert.Equal(t, before, after)
	spans := exporter.GetSpans()
	require.NotEmpty(t, spans)
	operation := spans[len(spans)-1]
	assert.Equal(t, "highbay.controlplane.propose_change", operation.Name)
	assert.Equal(t, codes.Error, operation.Status.Code)
	assert.NotEmpty(t, operation.Events)
}

// TestNoOpRevisionCannotOverwriteAConcurrentModuleRefresh checks that a
// changed evaluated module causes a stale request to conflict.
func TestNoOpRevisionCannotOverwriteAConcurrentModuleRefresh(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	writeWorkspaceFiles(t, project, validWorkspaceStub("package design\n"))
	hold := &spanHold{name: "highbay.controlplane.revise_change", started: make(chan struct{}), release: make(chan struct{})}
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(hold))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	cp := newControlPlane(t, Options{WorkspaceDir: project, TracerProvider: provider})
	guide := asCaller("alice@example.com", CallerGuide)
	opA := seedStoryRefreshForTest(t, cp, "alice@example.com", storyRefreshStateSucceeded, nil, "")
	card, err := proposeWithBriefFixture(t, cp, guide, "Keep refunds bounded", &genhighbay.ProposeChangePayload{
		ChangeID: "chg", Analysis: refundAnalysis("Keep refunds bounded"), StoryRefreshOpID: &opA,
	})
	require.NoError(t, err)
	old := loadMetadataRecord(t, cp, "chg")
	writeWorkspaceFiles(t, filepath.Join(project, draftFolderName), map[string]string{
		"go.mod": readDesignFixture(t, cp, old.designCommit)["go.mod"] + "\n// newer module snapshot\n",
	})
	opB := seedStoryRefreshForTest(t, cp, "alice@example.com", storyRefreshStateSucceeded, nil, "")
	payload := func(op *string) *genhighbay.ReviseChangePayload {
		prior := card.Examples[0]
		return &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt, RevisionNote: "Revise the change.", StoryRefreshOpID: op,
			Analysis: &genhighbay.CP1RevisionAnalysis{
				Summary: card.Summary, QuestionEdits: []*genhighbay.AmbiguityEdit{}, RemovedExampleIds: []string{},
				PreservedBehaviors: card.PreservedBehaviors,
				Examples: []*genhighbay.CP1RevisionAnalysisExample{{
					PriorID: &prior.ID, Scenario: prior.Scenario, InputSummary: prior.InputSummary,
					ExpectedOutcome: prior.ExpectedOutcome, VerificationKind: prior.VerificationKind,
				}},
			},
		}
	}
	hold.armed.Store(true)
	done := hold.run(t, func() error {
		_, err := cp.ReviseChange(guide, payload(nil))
		return err
	})
	newer, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, payload(&opB)))
	require.NoError(t, err)
	assert.NotEqual(t, card.RequestRevision, newer.RequestRevision, "the evaluated module is part of the saved design")
	selected := loadMetadataRecord(t, cp, "chg")
	assert.NotEqual(t, readDesignFixture(t, cp, old.designCommit)["go.mod"], readDesignFixture(t, cp, selected.designCommit)["go.mod"])
	liveBefore, err := os.ReadFile(filepath.Join(cp.cards.dir, madeFromFileName))
	require.NoError(t, err)
	hold.releaseOnce()
	assertServiceError(t, awaitHeld(t, done), "conflict")
	kept := loadMetadataRecord(t, cp, "chg")
	assert.Equal(t, selected.designCommit, kept.designCommit)
	assert.Equal(t, selected.stories, kept.stories)
	assert.Equal(t, selected.architecture, kept.architecture)
	assert.Equal(t, selected.madeFrom, kept.madeFrom)
	liveAfter, err := os.ReadFile(filepath.Join(cp.cards.dir, madeFromFileName))
	require.NoError(t, err)
	assert.Equal(t, liveBefore, liveAfter, "omission never re-enters a design")
}

// TestMissingRefreshOpCannotReadAProjectDesign keeps the module gate cheap and
// permits legacy/no-Story saved designs to survive ordinary text revisions.
func TestMissingRefreshOpCannotReadAProjectDesign(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	writeWorkspaceFiles(t, project, map[string]string{"go.mod": "broken module", "design/design.go": "not Go"})
	cp := newControlPlane(t, Options{WorkspaceDir: project})
	guide := asCaller("alice@example.com", CallerGuide)
	_, err := proposeWithBriefFixture(t, cp, guide, "Keep refunds bounded", &genhighbay.ProposeChangePayload{
		ChangeID: "new", Analysis: refundAnalysis("Keep refunds bounded"),
	})
	assertServiceError(t, err, "unprocessable")
	assert.ErrorContains(t, err, "story_refresh_op_id is required")
	legacy := saveProposedCardFixture(t, cp, "alice@example.com", "legacy", "Keep refunds bounded", refundAnalysis("Keep refunds bounded"))
	_, err = cp.ReviseChange(guide, revisionPayload("legacy", legacy.RequestRevision, "Review refunds", legacy.Examples[0].ID))
	assert.ErrorContains(t, err, "story_refresh_op_id is required")
	record := loadMetadataRecord(t, cp, "legacy")
	setMetadataFixture(t, cp, &record, "a")
	saveMetadataRecord(t, cp, record)
	_, err = cp.ReviseChange(guide, revisionPayload("legacy", record.card.RequestRevision, "Review refunds", record.card.Examples[0].ID))
	require.NoError(t, err)
	kept := loadMetadataRecord(t, cp, "legacy")
	assert.Equal(t, record.designCommit, kept.designCommit)
	assert.Equal(t, record.madeFrom, kept.madeFrom)
}
