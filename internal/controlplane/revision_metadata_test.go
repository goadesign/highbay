// This file checks metadata persistence and mechanical revision transitions.
// Test snapshots enter through storage; later slices own refresh producers.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

// TestRevisionMetadataSurvivesReload keeps older cards valid and verifies that
// a saved design and its revision survive an actual store close and reopen.
func TestRevisionMetadataSurvivesReload(t *testing.T) {
	t.Parallel()
	for _, withMetadata := range []bool{false, true} {
		t.Run(map[bool]string{false: "older card", true: "snapshot card"}[withMetadata], func(t *testing.T) {
			opts := Options{CardsDir: t.TempDir()}
			cp := newControlPlane(t, opts)
			mustPropose(t, cp, asCaller("alice@example.com", CallerGuide),
				"chg", "Keep refunds bounded", refundAnalysis("Keep refunds bounded"))
			record := loadMetadataRecord(t, cp, "chg")
			if withMetadata {
				setMetadataFixture(t, cp, &record, "a")
			}
			saveMetadataRecord(t, cp, record)
			raw, err := os.ReadFile(cp.cards.path("chg"))
			require.NoError(t, err)
			var saved map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(raw, &saved))
			assert.Equal(t, withMetadata, saved["architecture"] != nil)
			assert.Equal(t, withMetadata, saved["design_commit"] != nil)
			assert.Equal(t, withMetadata, saved["made_from"] != nil)
			var content map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(saved["card"], &content))
			for _, field := range []string{"architecture", "design_commit", "made_from"} {
				assert.NotContains(t, content, field)
			}
			require.NoError(t, cp.Close())
			reopened := newControlPlane(t, opts)
			loaded := loadMetadataRecord(t, reopened, "chg")
			assert.Equal(t, record.card.RequestRevision, loaded.card.RequestRevision)
			assert.Equal(t, record.architecture, loaded.architecture)
			assert.Equal(t, record.designCommit, loaded.designCommit)
			assert.Equal(t, record.madeFrom, loaded.madeFrom)
			calculated, err := computeCanonicalRevision(loaded.card, loaded.owner, loaded.designCommit)
			require.NoError(t, err)
			assert.Equal(t, record.card.RequestRevision, calculated)
		})
	}
}

// TestRevisionMetadataStrictDecode rejects partial or malformed metadata while
// retaining Story-only empty topology as a valid saved evaluation.
func TestRevisionMetadataStrictDecode(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	mustPropose(t, cp, asCaller("alice@example.com", CallerGuide),
		"chg", "Keep refunds bounded", refundAnalysis("Keep refunds bounded"))
	record := loadMetadataRecord(t, cp, "chg")
	setMetadataFixture(t, cp, &record, "a")
	saveMetadataRecord(t, cp, record)
	raw, err := os.ReadFile(cp.cards.path("chg"))
	require.NoError(t, err)
	cases := []struct {
		name, want string
		change     func(map[string]any)
	}{
		{name: "missing architecture", want: "must be present together", change: func(v map[string]any) { delete(v, "architecture") }},
		{name: "missing design commit", want: "must be present together", change: func(v map[string]any) { delete(v, "design_commit") }},
		{name: "missing provenance", want: "must be present together", change: func(v map[string]any) { delete(v, "made_from") }},
		{name: "missing evaluation", want: "does not name its evaluation", change: func(v map[string]any) { delete(v, "evaluation") }},
		{name: "two architectures", want: "either in full or in its design evaluation", change: func(v map[string]any) {
			v["architecture_digest"] = strings.Repeat("a", 64)
		}},
		{name: "invalid digest", want: "invalid design digest", change: func(v map[string]any) {
			v["architecture"].(map[string]any)["design_digest"] = "not-a-digest"
		}},
		{name: "invalid design commit", want: "invalid design commit", change: func(v map[string]any) { v["design_commit"] = "require broken" }},
		{name: "invalid provenance", want: "saved provenance", change: func(v map[string]any) {
			v["made_from"].(map[string]any)["start"].(map[string]any)["write"] = 0
		}},
		{name: "null container", want: "null container", change: func(v map[string]any) {
			v["architecture"].(map[string]any)["containers"] = []any{nil}
		}},
		{name: "null edge", want: "null edge", change: func(v map[string]any) {
			v["architecture"].(map[string]any)["edges"] = []any{nil}
		}},
		{name: "null policy", want: "null agent policy", change: func(v map[string]any) {
			v["architecture"].(map[string]any)["agent_policies"] = []any{nil}
		}},
		{name: "null tool", want: "null tool contract", change: func(v map[string]any) {
			v["architecture"].(map[string]any)["tools"] = []any{nil}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var value map[string]any
			require.NoError(t, json.Unmarshal(raw, &value))
			tc.change(value)
			changed, err := json.Marshal(value)
			require.NoError(t, err)
			_, err = decodeCardBytes("chg", filepath.Base(cp.cards.path("chg")), true, changed)
			assert.ErrorContains(t, err, tc.want)
		})
	}
	loaded := loadMetadataRecord(t, cp, "chg")
	assert.Empty(t, loaded.architecture.SystemName)
	assert.Empty(t, loaded.architecture.Containers, "a Story-only result is valid storage")
}

// TestInvalidRevisionMetadataLeavesPreviousCard saves no partial group and
// leaves the previously persisted revision and provenance byte-for-byte intact.
func TestInvalidRevisionMetadataLeavesPreviousCard(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	mustPropose(t, cp, asCaller("alice@example.com", CallerGuide),
		"chg", "Keep refunds bounded", refundAnalysis("Keep refunds bounded"))
	record := loadMetadataRecord(t, cp, "chg")
	setMetadataFixture(t, cp, &record, "a")
	saveMetadataRecord(t, cp, record)
	before, err := os.ReadFile(cp.cards.path("chg"))
	require.NoError(t, err)
	record.designCommit = ""
	cp.mu.Lock()
	err = cp.cards.save(record)
	cp.mu.Unlock()
	assert.ErrorContains(t, err, "must be present together")
	after, err := os.ReadFile(cp.cards.path("chg"))
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

// TestProposedRevisionMetadataIsCheckedOnLoad validates a proposal's metadata
// as its own group rather than borrowing the agreed revision's complete group.
func TestProposedRevisionMetadataIsCheckedOnLoad(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	confirmedChange(t, cp, "chg")
	record := loadMetadataRecord(t, cp, "chg")
	setMetadataFixture(t, cp, &record, "a")
	saveMetadataRecord(t, cp, record)
	next := nextMetadataRevision(t, cp, record, "b")
	// A concurrent refresh can record a completed comparison with no changes
	// while preserving the revision seen by a text-only update.
	record.dependencyReview = &savedDependencyReview{Files: []dependencyFileEvidence{}}
	saveMetadataRecord(t, cp, record)
	_, err := cp.saveRevision(t.Context(), trace.SpanFromContext(t.Context()),
		Principal{ID: "alice@example.com", Kind: CallerGuide},
		&genhighbay.ReviseChangePayload{ChangeID: "chg", RequestRevision: record.card.RequestRevision}, next,
		refreshedSnapshot{}, preparedDesignCommit{}, preparedDesignCommit{}, nil)
	require.NoError(t, err)
	saved := loadMetadataRecord(t, cp, "chg")
	require.NotNil(t, saved.latest().dependencyReview, "the text-only change keeps the latest comparison")
	assert.Empty(t, saved.latest().dependencyReview.Files)
	raw, err := os.ReadFile(cp.cards.path("chg"))
	require.NoError(t, err)
	var value map[string]any
	require.NoError(t, json.Unmarshal(raw, &value))
	delete(value["proposed"].(map[string]any), "design_commit")
	changed, err := json.Marshal(value)
	require.NoError(t, err)
	_, err = decodeCardBytes("chg", filepath.Base(cp.cards.path("chg")), true, changed)
	assert.ErrorContains(t, err, "proposed revision metadata")
	assert.ErrorContains(t, err, "must be present together")
}

// TestSavedProvenanceDoesNotFollowTheLiveDraft keeps a revision readable when
// a later dropped build starts a new guide list. Only the live list changes.
func TestSavedProvenanceDoesNotFollowTheLiveDraft(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	confirmedChange(t, cp, "chg")
	record := loadMetadataRecord(t, cp, "chg")
	setMetadataFixture(t, cp, &record, "a")
	saveMetadataRecord(t, cp, record)
	cp.draftMu.Lock()
	err := cp.cards.saveMadeFrom(madeFromRecord{
		Write: 2,
		Start: madeFromStart{
			Write: 2, ProjectCommit: strings.Repeat("c", 40),
			Dropped: &droppedBuild{
				ChangeID: "other", Number: 1,
				StartedAt:  time.Date(2026, 11, 14, 1, 2, 3, 0, time.UTC),
				BranchTips: map[string]string{},
			},
		},
		Entries: map[string][]madeFromVersion{}, Taken: map[string]madeFromTake{},
	})
	cp.draftMu.Unlock()
	require.NoError(t, err)
	loaded := loadMetadataRecord(t, cp, "chg")
	assert.Equal(t, uint64(1), loaded.madeFrom.Start.Write)
	assert.Equal(t, record.madeFrom, loaded.madeFrom)
}

// TestRevisionMetadataSurvivesMechanicalTransitions covers the reconstruction
// paths of latest, saveRevision, confirmation/adoption and proposal decline.
func TestRevisionMetadataSurvivesMechanicalTransitions(t *testing.T) {
	t.Parallel()
	for _, confirmed := range []bool{false, true} {
		t.Run(map[bool]string{false: "replace unconfirmed", true: "propose decline and adopt"}[confirmed], func(t *testing.T) {
			cp := newControlPlane(t, Options{})
			guide := asCaller("alice@example.com", CallerGuide)
			user := asCaller("alice@example.com", CallerUser)
			mustPropose(t, cp, guide, "chg", "Keep refunds bounded", refundAnalysis("Keep refunds bounded"))
			record := loadMetadataRecord(t, cp, "chg")
			setMetadataFixture(t, cp, &record, "a")
			setAgreeableDesign(t, cp, &record, "refund")
			saveMetadataRecord(t, cp, record)
			if confirmed {
				_, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
					ChangeID: "chg", RequestRevision: record.card.RequestRevision, Examples: record.card.Examples,
					Answers: map[string]string{},
				})
				require.NoError(t, err)
				record = loadMetadataRecord(t, cp, "chg")
				assert.Equal(t, strings.Repeat("a", 64), record.architecture.DesignDigest)
			}
			latest := record.latest()
			assert.Equal(t, record.architecture, latest.architecture)
			assert.Equal(t, record.designCommit, latest.designCommit)
			assert.Equal(t, record.madeFrom, latest.madeFrom)

			next := nextMetadataRevision(t, cp, record, "b")
			// This private writer fixture models an already selected refresh.
			// Public producer behavior is covered through refresh adoption.
			cp.draftMu.Lock()
			err := cp.cards.saveMadeFrom(madeFromRecord{
				Write: 1, Start: next.madeFrom.Start, Entries: map[string][]madeFromVersion{},
			})
			cp.draftMu.Unlock()
			require.NoError(t, err)
			files := readDesignFixture(t, cp, next.designCommit)
			prepared, err := cp.cards.prepareDesignCommit(t.Context(), files, "design")
			require.NoError(t, err)
			snapshot := refreshedSnapshot{
				files: files, entryDir: "design", systemEval: next.systemEval, madeFrom: next.madeFrom,
			}
			selectedOperation := "selected-refresh-operation"
			payload := &genhighbay.ReviseChangePayload{
				ChangeID: "chg", RequestRevision: record.card.RequestRevision, StoryRefreshOpID: &selectedOperation,
			}
			_, err = cp.saveRevision(t.Context(), trace.SpanFromContext(t.Context()),
				Principal{ID: "alice@example.com", Kind: CallerGuide}, payload, next, snapshot, prepared, preparedDesignCommit{}, nil)
			require.NoError(t, err)
			loaded := loadMetadataRecord(t, cp, "chg")
			assert.Equal(t, next.architecture, loaded.latest().architecture)
			assert.Equal(t, next.designCommit, loaded.latest().designCommit)
			assert.Equal(t, next.madeFrom, loaded.latest().madeFrom)
			if !confirmed {
				assert.Nil(t, loaded.proposed)
				return
			}
			assert.Equal(t, record.architecture, loaded.architecture, "a proposal preserves the agreed snapshot")
			_, err = cp.DeclineRevision(user, &genhighbay.DeclineRevisionPayload{
				ChangeID: "chg", RequestRevision: next.card.RequestRevision,
			})
			require.NoError(t, err)
			declined := loadMetadataRecord(t, cp, "chg")
			assert.Nil(t, declined.proposed)
			assert.Equal(t, record.architecture, declined.architecture)
			assert.Equal(t, record.designCommit, declined.designCommit)
			assert.Equal(t, record.madeFrom, declined.madeFrom)
			_, err = cp.saveRevision(t.Context(), trace.SpanFromContext(t.Context()),
				Principal{ID: "alice@example.com", Kind: CallerGuide}, payload, next, snapshot, prepared, preparedDesignCommit{}, nil)
			require.NoError(t, err)
			makeAgreeable(t, cp, "chg", "exchange")
			waiting := loadMetadataRecord(t, cp, "chg").proposed.card
			_, err = cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
				ChangeID: "chg", RequestRevision: waiting.RequestRevision, Examples: waiting.Examples,
				Answers: map[string]string{},
			})
			require.NoError(t, err)
			adopted := loadMetadataRecord(t, cp, "chg")
			assert.Nil(t, adopted.proposed)
			assert.Equal(t, next.architecture, adopted.architecture)
			assert.Equal(t, next.designCommit, adopted.designCommit)
			assert.Equal(t, next.madeFrom, adopted.madeFrom)
		})
	}
}

// TestReviseWithoutRefreshKeepsTheCompleteSavedSnapshot drives the real
// revision operation after the workspace changes. Omitting a refresh must
// preserve the saved design and every snapshot field, even with zero Stories,
// and must not reread a workspace design that is no longer safe to read.
func TestReviseWithoutRefreshKeepsTheCompleteSavedSnapshot(t *testing.T) {
	t.Parallel()
	for _, hasStories := range []bool{false, true} {
		t.Run(map[bool]string{false: "zero Stories", true: "with Stories"}[hasStories], func(t *testing.T) {
			for _, unreadable := range []bool{false, true} {
				t.Run(map[bool]string{false: "changed workspace", true: "unsafe workspace design"}[unreadable], func(t *testing.T) {
					workspace := t.TempDir()
					designFile := filepath.Join(workspace, "design", "design.go")
					require.NoError(t, os.Mkdir(filepath.Dir(designFile), 0o700))
					require.NoError(t, os.WriteFile(designFile, []byte("package design\n\nconst Saved = true\n"), 0o600))
					require.NoError(t, os.WriteFile(filepath.Join(workspace, "go.mod"),
						[]byte("module example.com/a\n\ngo 1.27.3\n"), 0o600))
					cp := newControlPlane(t, Options{WorkspaceDir: workspace})
					guide := asCaller("alice@example.com", CallerGuide)
					saveDraftSourceCardFixture(t, cp, "chg", map[string]string{"design/design.go": "package design\n\nconst Saved = true\n"})
					record := loadMetadataRecord(t, cp, "chg")
					setMetadataFixture(t, cp, &record, "a")
					if hasStories {
						record.stories = sampleAdoptedStories()
						record.card.Stories = storySummaryItemsOrNil(record.stories)
						var err error
						record.card.RequestRevision, err = computeCanonicalRevision(record.card, record.owner, record.designCommit)
						require.NoError(t, err)
					}
					saveMetadataRecord(t, cp, record)
					original := loadMetadataRecord(t, cp, "chg")

					if unreadable {
						outside := filepath.Join(t.TempDir(), "outside.go")
						require.NoError(t, os.WriteFile(outside, []byte("package outside\n"), 0o600))
						require.NoError(t, os.Remove(designFile))
						require.NoError(t, os.Symlink(outside, designFile))
					} else {
						require.NoError(t, os.WriteFile(designFile, []byte("package design\n\nconst Changed = true\n"), 0o600))
					}
					require.NoError(t, os.WriteFile(filepath.Join(workspace, "go.mod"),
						[]byte("module example.com/changed\n\ngo 1.27.3\n"), 0o600))
					prior := original.card.Examples[0]
					revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
						ChangeID: "chg", RequestRevision: original.card.RequestRevision,
						Prompt:       "Keep refunds bounded and preserve the agreed snapshot",
						RevisionNote: "Revise the change.",
						Analysis: &genhighbay.CP1RevisionAnalysis{
							Summary: "Keep refunds bounded and preserve the agreed snapshot",
							Examples: []*genhighbay.CP1RevisionAnalysisExample{{
								PriorID: &prior.ID, Scenario: prior.Scenario, InputSummary: prior.InputSummary,
								ExpectedOutcome: prior.ExpectedOutcome, VerificationKind: prior.VerificationKind,
							}},
							QuestionEdits: []*genhighbay.AmbiguityEdit{}, RemovedExampleIds: []string{},
							PreservedBehaviors: original.card.PreservedBehaviors,
						},
					}))
					require.NoError(t, err, "a revision without a refresh must not read the changed workspace")
					loaded := loadMetadataRecord(t, cp, "chg")
					assert.Equal(t, original.designCommit, loaded.designCommit)
					assert.Equal(t, original.stories, loaded.stories)
					assert.Equal(t, original.architecture, loaded.architecture)
					assert.Equal(t, original.designCommit, loaded.designCommit)
					assert.Equal(t, original.madeFrom, loaded.madeFrom)
					expected, err := computeCanonicalRevision(revised, original.owner, original.designCommit)
					require.NoError(t, err)
					assert.Equal(t, expected, revised.RequestRevision, "the revision still hashes its saved design source")
				})
			}
		})
	}
}

// metadataFixture supplies a complete, structurally valid Story-only snapshot.
func metadataFixture(t *testing.T, cp *ControlPlane, mark string) (*savedArchitecture, string, *madeFromSnapshot) {
	t.Helper()
	commit := saveDesignFixture(t, cp, map[string]string{
		"go.mod":           "module example.com/" + mark + "\n\ngo 1.27.3\n",
		"design/design.go": "package design\n",
	})
	return &savedArchitecture{DesignDigest: strings.Repeat(mark, 64)}, commit,
		&madeFromSnapshot{Start: madeFromStart{Write: 1}, Entries: map[string][]madeFromVersion{}}
}

// evaluationFixture is the evaluation of a design without flows, for tests
// that save a design and don't look at what its evaluation says. Its system
// name differs from the fixtures' architecture, so that the saved file keeps
// that architecture in full and tests can read it back.
func evaluationFixture() *designeval.SystemEvaluation {
	return &designeval.SystemEvaluation{
		Result: designeval.Result{SystemName: "Evaluated design"}, Outcome: designeval.OutcomeSucceeded,
	}
}

// setMetadataFixture binds a separately recorded design to the fixture's revision.
func setMetadataFixture(t *testing.T, cp *ControlPlane, record *storedChangeCard, mark string) {
	t.Helper()
	record.architecture, record.designCommit, record.madeFrom = metadataFixture(t, cp, mark)
	record.systemEval, record.evaluation = evaluationFixture(), evaluationBinding{}
	revision, err := computeCanonicalRevisionWithDeps(record.card, record.owner, record.designCommit, record.designDeps)
	require.NoError(t, err)
	record.card.RequestRevision = revision
}

// loadMetadataRecord reads through the store under its normal owner lock.
func loadMetadataRecord(t *testing.T, cp *ControlPlane, changeID string) storedChangeCard {
	t.Helper()
	cp.mu.RLock()
	record, exists, err := cp.cards.load(changeID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, exists)
	return record
}

// saveMetadataRecord saves through the store under its normal owner lock.
func saveMetadataRecord(t *testing.T, cp *ControlPlane, record storedChangeCard) {
	t.Helper()
	cp.mu.Lock()
	err := cp.cards.save(record)
	cp.mu.Unlock()
	require.NoError(t, err)
}

// nextMetadataRevision constructs the already-validated input of saveRevision;
// it does not choose a refresh snapshot or change producer behavior.
func nextMetadataRevision(t *testing.T, cp *ControlPlane, record storedChangeCard, mark string) storedRevision {
	t.Helper()
	card := *record.card
	card.Status = StatusNeedsConfirmation
	card.Prompt += " again"
	card.ConfirmedBy = nil
	card.Answers = map[string]string{}
	card.Approval = nil
	card.RequestRevision = ""
	architecture, commit, madeFrom := metadataFixture(t, cp, mark)
	revision, err := computeCanonicalRevision(&card, record.owner, commit)
	require.NoError(t, err)
	card.RequestRevision = revision
	return storedRevision{
		card: &card, designCommit: commit, stories: record.stories,
		architecture: architecture, systemEval: evaluationFixture(), madeFrom: madeFrom,
	}
}
