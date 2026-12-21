package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// TestPreviousBuildStoryCardKeepsItsRevision reads a card saved by the previous
// build and checks that its Story questions still validate the saved revision
// without appearing in the current API.
func TestPreviousBuildStoryCardKeepsItsRevision(t *testing.T) {
	t.Parallel()
	const revision = "923384c4545e8d3d38424af39cd64df980962fe927bc5e160cf7ac1c64c65fe2"
	cp := newControlPlane(t, Options{})
	raw, err := os.ReadFile(filepath.Join("testdata", "previous-story-card.json"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cp.cards.path("refund"), raw, 0o600))
	owner := WithPrincipal(t.Context(), Principal{
		ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser,
	})

	record, found, err := cp.cards.load("refund")
	require.NoError(t, err)
	require.True(t, found)
	require.NoError(t, cp.cards.save(record))

	card, err := cp.GetChange(owner, &genhighbay.GetChangePayload{ChangeID: "refund"})
	require.NoError(t, err)
	assert.Equal(t, revision, card.RequestRevision)
	require.Len(t, card.Stories, 1)
	assert.Equal(t, "refund", card.Stories[0].Flows[0].Key)
	stories, err := json.Marshal(card.Stories)
	require.NoError(t, err)
	assert.NotContains(t, string(stories), `"questions"`)
}

// TestCardsSurviveANewControlPlane confirms a card, closes the control plane,
// and checks that a new one on the same directory serves the same card,
// owner and revision and can verify it.
func TestCardsSurviveANewControlPlane(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := verificationConfig(t)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	analysis := refundAnalysis("Refunds up to $50 are instant.", &genhighbay.CP1AnalysisAmbiguity{
		Question: "Does the limit include tax?", Options: []string{"with_tax", "without_tax"},
	})

	opts := buildFixtureOptions(t, Options{BuildCacheDir: testmodule.CompilerCache(t), CardsDir: dir, Verification: cfg})
	first, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	proposed := saveProposedCardFixture(t, first, "alice@example.com", "chg", "Refunds up to $50 are instant.", analysis)
	proposed = attachBuildSnapshot(t, first, proposed.ChangeID)
	require.Equal(t, StatusNeedsConfirmation, proposed.Status)
	confirmed, err := first.ConfirmIntent(alice, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: proposed.RequestRevision,
		Answers:  map[string]string{proposed.Ambiguities[0].ID: "with_tax"},
		Examples: proposed.Examples,
	})
	require.NoError(t, err)
	require.Equal(t, StatusConfirmed, confirmed.Status)
	saveStoredBuildFixture(t, first, confirmed)
	candidate := commitBuilderCandidateFixture(t, first, confirmed)
	beforeCard, err := first.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: confirmed.ChangeID})
	require.NoError(t, err)
	beforeClose, err := first.GetBuild(alice, &genhighbay.GetBuildPayload{ChangeID: confirmed.ChangeID})
	require.NoError(t, err)
	require.NoError(t, first.Close())

	restarted := newControlPlane(t, opts)
	got, err := restarted.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Equal(t, beforeCard, got, "the saved card comes back unchanged")
	afterRestart, err := restarted.GetBuild(alice, &genhighbay.GetBuildPayload{ChangeID: confirmed.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, beforeClose, afterRestart, "the owner recovers the same numbered build and assignment read")

	_, err = restarted.GetChange(WithPrincipal(context.Background(), Principal{ID: "bob@example.com", CallerID: "bob@example.com", Kind: CallerUser}), &genhighbay.GetChangePayload{ChangeID: "chg"})
	assert.ErrorContains(t, err, "is not the owner", "ownership is saved with the card")

	again, err := restarted.ConfirmIntent(alice, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: confirmed.RequestRevision,
		Answers: confirmed.Answers, Examples: confirmed.Examples,
	})
	require.NoError(t, err)
	assert.Equal(t, confirmed.RequestRevision, again.RequestRevision, "the design source is saved, so the revision is reproduced")

	run, err := restarted.VerifyChange(asCaller("alice@example.com", CallerBuilder), &genhighbay.VerifyChangePayload{
		ChangeID: "chg", RequestRevision: confirmed.RequestRevision, CandidateCommit: candidate,
	})
	require.NoError(t, err)
	_, running := run.State.AsRunning()
	assert.True(t, running, "a restarted control plane verifies a card confirmed before the restart")

	// The duplicate proposal still uses valid module ingress. This established
	// consumer fixture retains an actual draft snapshot without running Go.
	saved := loadMetadataRecord(t, restarted, confirmed.ChangeID)
	opID := seedStoryRefreshForTest(t, restarted, "alice@example.com", storyRefreshStateSucceeded, saved.stories, "")
	_, err = proposeWithBriefFixture(t, restarted, alice, "Again.", &genhighbay.ProposeChangePayload{
		ChangeID: "chg", Analysis: analysis, StoryRefreshOpID: &opID,
	})
	assert.ErrorContains(t, err, "already exists")
	unchanged, err := restarted.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: confirmed.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, beforeCard, unchanged, "the duplicate proposal does not overwrite the recovered card")
}

// TestCardsDirectoryIsHeldByOneControlPlane checks that a second control
// plane cannot open a directory that one already holds.
func TestCardsDirectoryIsHeldByOneControlPlane(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	opts := Options{CardsDir: dir, WorkspaceDir: realTempDir(t), Team: testTeamBinding()}
	newControlPlane(t, opts)
	opts.Team = testTeamBinding()
	_, err := newControlPlaneFixture(opts)
	assert.ErrorContains(t, err, "is in use by another process")

	opts.CardsDir = ""
	_, err = newControlPlaneFixture(opts)
	assert.ErrorContains(t, err, "cards directory is required")
}

// TestCardsLockPassesToTheNextControlPlane checks the card store's lock as a
// project server that replaces itself through exec passes it on: the control
// plane that hands it over leaves the directory locked, the next one opens
// its store with it, and an ordinary shutdown releases it. A lock that is not
// the directory's current lock is released and refused.
func TestCardsLockPassesToTheNextControlPlane(t *testing.T) {
	t.Parallel()
	workspace := realTempDir(t)
	open := func(t *testing.T, dir string, lock *CardsLock) (*ControlPlane, error) {
		t.Helper()
		cp, err := newControlPlaneFixture(Options{CardsDir: dir, CardsLock: lock, WorkspaceDir: workspace, Team: testTeamBinding()})
		if err == nil {
			t.Cleanup(func() { assert.NoError(t, cp.Close()) })
		}
		return cp, err
	}
	// handOver opens a control plane on dir and hands its lock over.
	handOver := func(t *testing.T, dir string) *CardsLock {
		t.Helper()
		first, err := open(t, dir, nil)
		require.NoError(t, err)
		lock, err := first.HandOverCardsLock()
		require.NoError(t, err)
		require.NotNil(t, lock)
		return lock
	}
	held := func(t *testing.T, dir string) bool {
		t.Helper()
		inUse, err := CardStoreInUse(dir)
		require.NoError(t, err)
		return inUse
	}

	t.Run("the next control plane opens the store with it", func(t *testing.T) {
		dir := t.TempDir()
		lock := handOver(t, dir)
		assert.True(t, held(t, dir), "no other process can open the store between the two servers")
		next, err := open(t, dir, lock)
		require.NoError(t, err)
		assert.True(t, held(t, dir))
		require.NoError(t, next.Close())
		assert.False(t, held(t, dir), "an ordinary shutdown releases the lock")
	})

	for _, refused := range []struct {
		name string
		// opts opens the next control plane from the directory the lock
		// was handed over in, and returns the directory it opens.
		opts func(t *testing.T, handedOver string) Options
		says string
	}{
		{
			name: "the directory was replaced",
			opts: func(t *testing.T, handedOver string) Options {
				require.NoError(t, os.Rename(handedOver, handedOver+".moved"))
				require.NoError(t, os.Mkdir(handedOver, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(handedOver, "lock"), nil, 0o600))
				return Options{CardsDir: handedOver, WorkspaceDir: workspace, Team: testTeamBinding()}
			},
			says: "the inherited lock is not the lock of cards directory",
		},
		{
			name: "another project's directory",
			opts: func(t *testing.T, _ string) Options {
				return Options{CardsDir: t.TempDir(), WorkspaceDir: workspace, Team: testTeamBinding()}
			},
			says: "the inherited lock is not the lock of cards directory",
		},
		{
			name: "an invalid binding",
			opts: func(t *testing.T, handedOver string) Options {
				return Options{CardsDir: handedOver, WorkspaceDir: workspace}
			},
			says: "Team is required",
		},
	} {
		t.Run("refused: "+refused.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "cards")
			lock := handOver(t, dir)
			opts := refused.opts(t, dir)
			opts.CardsLock = lock
			_, err := newControlPlaneFixture(opts)
			assert.ErrorContains(t, err, refused.says)
			for _, released := range []string{dir, dir + ".moved", opts.CardsDir} {
				assert.False(t, held(t, released), "%s stays locked after the refusal", released)
			}
		})
	}
}

// TestCardStoreInUseOnlyProbesExistingLock covers the read-only CLI probe
// before the writer opens the store, while it holds the lock, and after close.
func TestCardStoreInUseOnlyProbesExistingLock(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "cards")
	held, err := CardStoreInUse(dir)
	require.NoError(t, err)
	assert.False(t, held)
	_, err = os.Stat(dir)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, os.Mkdir(dir, 0o700))
	held, err = CardStoreInUse(dir)
	require.NoError(t, err)
	assert.False(t, held)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)

	writer, err := openCardStore(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, writer.close()) })
	held, err = CardStoreInUse(dir)
	require.NoError(t, err)
	assert.True(t, held)
	require.NoError(t, writer.close())
	held, err = CardStoreInUse(dir)
	require.NoError(t, err)
	assert.False(t, held)

	idle, err := WithIdleCardStore(dir, func() error {
		held, probeErr := CardStoreInUse(dir)
		require.NoError(t, probeErr)
		assert.True(t, held, "the card-store lock remains held while maintenance runs")
		second, startErr := openCardStore(dir)
		if second != nil {
			assert.NoError(t, second.close())
		}
		assert.ErrorContains(t, startErr, "in use")
		return nil
	})
	require.NoError(t, err)
	assert.True(t, idle)

	fresh := filepath.Join(t.TempDir(), "initial-cards")
	idle, err = WithIdleCardStore(fresh, func() error {
		held, probeErr := CardStoreInUse(fresh)
		require.NoError(t, probeErr)
		assert.True(t, held, "maintenance owns the writer lock before the first server starts")
		other, openErr := openCardStore(fresh)
		if other != nil {
			assert.NoError(t, other.close())
		}
		assert.ErrorContains(t, openErr, "in use")
		return nil
	})
	require.NoError(t, err)
	assert.True(t, idle)
	held, err = CardStoreInUse(fresh)
	require.NoError(t, err)
	assert.False(t, held)
}

// TestCardStoreCloseReleasesDuplicatedLock checks the shutdown contract even
// while another descriptor still refers to the lock, as happens between fork
// and exec when an unrelated goroutine starts a child process.
func TestCardStoreCloseReleasesDuplicatedLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first, err := openCardStore(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, first.close()) })
	fd, err := syscall.Dup(int(first.lock.Fd()))
	require.NoError(t, err)
	duplicate := os.NewFile(uintptr(fd), "duplicated cards lock")
	t.Cleanup(func() { assert.NoError(t, duplicate.Close()) })

	_, err = openCardStore(dir)
	require.ErrorContains(t, err, "is in use by another process")
	require.NoError(t, first.close())

	second, err := openCardStore(dir)
	require.NoError(t, err, "Close releases the lock while the duplicate remains open")
	t.Cleanup(func() { assert.NoError(t, second.close()) })
	_, err = openCardStore(dir)
	assert.ErrorContains(t, err, "is in use by another process", "the new writer still holds an exclusive lock")
}

// TestUnreadableCardsAreErrors checks that a saved card file that is not a
// complete, consistent card fails the call instead of being skipped.
func TestUnreadableCardsAreErrors(t *testing.T) {
	t.Parallel()
	saved := confirmedCardFile(t)
	var file struct {
		Card struct{ RequestRevision string } `json:"card"`
	}
	require.NoError(t, json.Unmarshal([]byte(saved), &file))
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{"not JSON", "{", "decode change card"},
		{"another card's content", `{"card":{"ChangeID":"other"},"owner":"alice@example.com"}`, "does not hold that card"},
		{"trailing data", saved + "}", "trailing data"},
		{"content changed after saving", strings.Replace(saved, "Refunds up to $50 are instant.", "Refunds up to $500 are instant.", 1), "does not match its request_revision"},
		{"only an ID and owner", `{"card":{"ChangeID":"chg"},"owner":"alice@example.com"}`, "unknown status"},
		{
			"recorded answers for another revision",
			strings.TrimSuffix(saved, "}") + `,"answer_draft":{"base_revision":"0000","answers":{"chg-ambiguity-01":"with_tax"}}}`,
			"recorded answers that are not for its latest revision",
		},
		{
			"a recorded answer to a question the card does not ask",
			strings.TrimSuffix(saved, "}") + `,"answer_draft":{"base_revision":"` + file.Card.RequestRevision + `","answers":{"chg-ambiguity-09":"with_tax"}}}`,
			"a recorded answer its latest revision does not ask for",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cp := newControlPlane(t, Options{})
			require.NoError(t, os.WriteFile(cp.cards.path("chg"), []byte(c.content), 0o600))
			_, err := cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
			assert.ErrorContains(t, err, c.want)
		})
	}
}

// TestChangeCardIgnoresRemovedFields proves a saved card carrying fields a
// later build removed (the historical `notified`, at the file top level and
// inside the card object) still reads: card files are written only by the
// control plane into its private state folder. Restoring
// DisallowUnknownFields in decodeCardBytes makes this fail.
func TestChangeCardIgnoresRemovedFields(t *testing.T) {
	t.Parallel()
	saved := confirmedCardFile(t)
	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(saved), &doc))
	doc["notified"] = true
	doc["card"].(map[string]any)["design_source"] = "request"
	raw, err := json.Marshal(doc)
	require.NoError(t, err)

	cp := newControlPlane(t, Options{})
	require.NoError(t, os.WriteFile(cp.cards.path("chg"), raw, 0o600))
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	card, err := cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Equal(t, "chg", card.ChangeID)
}

// TestBriefIgnoresRemovedFields proves a saved brief carrying a field a
// later build removed still loads: brief records are written only by the
// control plane. Restoring DisallowUnknownFields in loadBriefDirectory
// makes this fail.
func TestBriefIgnoresRemovedFields(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	brief := briefRecord{
		ChangeID: "chg", Owner: "alice@example.com", SubmissionKey: "key",
		Brief: "Cap refunds.", Attachments: []briefAttachment{}, SubmittedAt: time.Unix(1, 0).UTC(),
	}
	raw, err := json.Marshal(brief)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	doc["removed_field"] = true
	raw, err = json.Marshal(doc)
	require.NoError(t, err)
	dir := filepath.Join(cp.cards.dir, briefsDirectory, briefDirectoryName("chg"))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, briefManifest), raw, 0o600))
	got, found, err := cp.cards.loadBrief("chg")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "Cap refunds.", got.Brief)
}

// TestWorkspaceRecordIgnoresRemovedFields proves workspace.json carrying a
// field a later build removed still reads. Restoring
// DisallowUnknownFields in readWorkspaceRecord makes this fail.
func TestWorkspaceRecordIgnoresRemovedFields(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	raw, err := json.Marshal(workspaceFile{})
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	doc["removed_field"] = true
	raw, err = json.Marshal(doc)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cp.cards.dir, workspaceRecordFile), raw, 0o600))
	_, found, err := cp.readWorkspaceRecord()
	require.NoError(t, err)
	assert.True(t, found)
}

// TestAdoptionIgnoresRemovedFields proves the saved adoption record carrying
// a field a later build removed still loads. Restoring
// DisallowUnknownFields in decodeObject makes this fail.
func TestAdoptionIgnoresRemovedFields(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	raw, err := json.Marshal(savedAdoption{})
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	doc["removed_field"] = true
	raw, err = json.Marshal(doc)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cp.cards.dir, adoptionFile), raw, 0o600))
	_, err = cp.cards.loadAdoption()
	require.NoError(t, err)
}

// TestCardFilesStayInsideTheDirectory checks that card file names come from
// a hash of the change ID.
func TestCardFilesStayInsideTheDirectory(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	path := cp.cards.path("../../etc/passwd")
	assert.Equal(t, cp.cards.dir, filepath.Dir(path))
	assert.NotEqual(t, cp.cards.path("Req-1"), cp.cards.path("req-1"), "IDs differing only in case get different files")
}

// TestRequestsFinishingAfterCloseDoNotWrite closes the control plane while an
// approve_merge waits on the promotion target and checks that the approval
// writes nothing to the directory a new control plane now holds.
func TestRequestsFinishingAfterCloseDoNotWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	spec := reportSpec{
		SuiteID: "orders_acceptance", SuiteCommit: strings.Repeat("b", 40), Environment: "sim",
		Artifacts: map[string]string{"orders": "d1"},
	}
	target := &promotionTargetStub{artifacts: spec.Artifacts, loading: make(chan struct{}), release: make(chan struct{})}
	cp, err := newControlPlaneFixture(buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(), CardsDir: dir, Verification: verificationConfig(t), PromotionTarget: target}))
	require.NoError(t, err)
	card := saveStoredCardBuildFixture(t, cp, nil)
	commit := commitBuilderCandidateFixture(t, cp, card)
	target.report = passingReport(t, card.RequestRevision, commit, spec)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	payload := approveTargetFixture(t, cp, target.report)
	approved := make(chan error, 1)
	go func() {
		_, err := cp.ApproveMerge(alice, payload)
		approved <- err
	}()
	<-target.loading
	require.NoError(t, cp.Close())
	next := newControlPlane(t, Options{CardsDir: dir})
	close(target.release)

	assert.ErrorIs(t, <-approved, errCardsClosed, "the request that outlived Close fails")
	saved, ok, err := next.cards.load("chg")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Nil(t, saved.card.Approval, "and writes nothing to the directory the next control plane holds")
	assert.NoError(t, cp.Close(), "closing twice does nothing")
}

// TestProposalsAndRevisionsFinishingAfterCloseDoNotWrite holds a
// propose_change or revise_change at its span start, before it checks and
// saves the card, closes the control plane, lets a new control plane take
// the cards directory, and then releases the request. The request fails with
// errCardsClosed and writes nothing to the directory the new control plane
// holds: no card for a proposal, and the card unchanged for a revision.
func TestProposalsAndRevisionsFinishingAfterCloseDoNotWrite(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	// open returns a control plane on a new cards directory whose next span
	// named held stops at its start until hold is released.
	open := func(t *testing.T, held string) (*ControlPlane, *spanHold, string) {
		t.Helper()
		dir := t.TempDir()
		hold := &spanHold{name: held, started: make(chan struct{}), release: make(chan struct{})}
		tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(hold))
		t.Cleanup(func() { assert.NoError(t, tp.Shutdown(context.Background())) })
		return newControlPlane(t, Options{CardsDir: dir, TracerProvider: tp}), hold, dir
	}

	t.Run("propose_change", func(t *testing.T) {
		cp, hold, dir := open(t, "highbay.controlplane.propose_change")
		hold.armed.Store(true)
		done := hold.run(t, func() error {
			_, err := proposeWithBriefFixture(t, cp, alice, "Refunds up to $50 are instant.", &genhighbay.ProposeChangePayload{
				ChangeID: "late", Analysis: refundAnalysis("Refunds up to $50 are instant."),
			})
			return err
		})
		require.NoError(t, cp.Close())
		next := newControlPlane(t, Options{CardsDir: dir})
		hold.releaseOnce()

		assert.ErrorIs(t, awaitHeld(t, done), errCardsClosed, "the proposal that outlived Close fails")
		_, saved, err := next.cards.load("late")
		require.NoError(t, err)
		assert.False(t, saved, "and saves no card in the directory the next control plane holds")
	})

	t.Run("revise_change", func(t *testing.T) {
		cp, hold, dir := open(t, "highbay.controlplane.revise_change")
		card := mustPropose(t, cp, alice, "chg", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
		before, err := os.ReadFile(cp.cards.path("chg"))
		require.NoError(t, err)
		hold.armed.Store(true)
		check01 := "check_01"
		done := hold.run(t, func() error {
			_, err := cp.ReviseChange(alice, &genhighbay.ReviseChangePayload{
				ChangeID: "chg", RequestRevision: card.RequestRevision, Prompt: "Refunds up to $60 are instant.",
				RevisionNote: "Revise the change.",
				Analysis: &genhighbay.CP1RevisionAnalysis{
					Summary:       "Refunds up to $60 are instant.",
					QuestionEdits: []*genhighbay.AmbiguityEdit{},
					Examples: []*genhighbay.CP1RevisionAnalysisExample{{
						PriorID: &check01, Scenario: "Refund at the limit", InputSummary: "Order total $60.00",
						ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
					}},
					RemovedExampleIds:  []string{},
					PreservedBehaviors: []string{},
				},
			})
			return err
		})
		require.NoError(t, cp.Close())
		next := newControlPlane(t, Options{CardsDir: dir})
		hold.releaseOnce()

		assert.ErrorIs(t, awaitHeld(t, done), errCardsClosed, "the revision that outlived Close fails")
		after, err := os.ReadFile(next.cards.path("chg"))
		require.NoError(t, err)
		assert.Equal(t, string(before), string(after), "and leaves the card in the directory the next control plane holds unchanged")
		got, err := next.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
		require.NoError(t, err)
		assert.Equal(t, card.RequestRevision, got.RequestRevision)
	})
}

// TestAFailedSaveKeepsThePreviousCard makes the directory read-only and
// checks that a confirm_intent that cannot be saved leaves the saved card as
// it was.
func TestAFailedSaveKeepsThePreviousCard(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cp := newControlPlane(t, Options{CardsDir: dir})
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	saveCard(t, cp, nil)
	card, err := cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(dir, 0o700)) })

	_, err = cp.ConfirmIntent(alice, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: card.RequestRevision, Examples: []*genhighbay.AcceptanceExample{{
			ID: "chg-check-02", Scenario: "Another refund", InputSummary: "Order total $10.00",
			ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
		}},
	})
	require.ErrorContains(t, err, "save change card")
	got, err := cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Equal(t, card, got)
}

// TestASavedApprovalNeedsAPromotionTarget saves an approved
// card and verifies that without promotion settings it is returned in Approval,
// while with promotion settings whose release binaries cannot be read it is
// returned in UnverifiedApproval without mutating the saved card on disk.
func TestASavedApprovalNeedsAPromotionTarget(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	recorded := &genhighbay.PromotionApproval{
		ApprovedBy: "alice@example.com", CandidateCommit: strings.Repeat("c", 40),
		SuiteID: "orders", SuiteCommit: strings.Repeat("b", 40), Environment: "sim",
		Artifacts: map[string]string{"orders": strings.Repeat("e", 64)},
	}
	// Without promotion settings, the recorded run proves the saved approval.
	cpNoTarget := newControlPlane(t, buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(), Verification: verificationConfig(t)}))
	withoutPromotion := saveStoredCardBuildFixture(t, cpNoTarget, recorded)
	gotNoTarget, err := cpNoTarget.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Equal(t, withoutPromotion.Approval, gotNoTarget.Approval)
	assert.Nil(t, gotNoTarget.UnverifiedApproval)

	// With promotion settings whose release binaries cannot be read, the card
	// is served with unverified_approval while the saved record on disk is
	// untouched.
	target := &promotionTargetStub{artifactsErr: errors.New("missing release directory")}
	cp := newControlPlane(t, buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(), Verification: verificationConfig(t), PromotionTarget: target}))
	approved := saveStoredCardBuildFixture(t, cp, recorded)
	got, err := cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Nil(t, got.Approval)
	require.NotNil(t, got.UnverifiedApproval)
	assert.Equal(t, approved.Approval, got.UnverifiedApproval.Approval)
	assert.Contains(t, got.UnverifiedApproval.Reason, "read the approval again")
	assert.Contains(t, got.UnverifiedApproval.Reason, "Open Evidence & runs to find that run")
	saved, ok, err := cp.cards.load("chg")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Nil(t, saved.card.UnverifiedApproval)
	assert.Equal(t, approved, saved.card, "the approval itself stays saved, unchanged")
	approved.Approval = nil
	approved.UnverifiedApproval = got.UnverifiedApproval
	approved.DesignUpdates = &genhighbay.DesignUpdates{Items: []*genhighbay.DesignUpdate{}}
	approved.QuestionCarries = []*genhighbay.QuestionCarry{}
	approved.EarlierAnswerReviews = []*genhighbay.EarlierAnswerReview{}
	approved.EarlierExampleReviews = []*genhighbay.EarlierExampleReview{}
	approved.EarlierPreservedReviews = []*genhighbay.EarlierPreservedReview{}
	assert.Equal(t, approved, got, "the rest of the card is served with unverified_approval")
}

// TestSavedApprovalReadsItsRunWithoutAnOpenBuild checks that saved approval
// evidence remains readable after the build that produced it is closed.
func TestSavedApprovalReadsItsRunWithoutAnOpenBuild(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	artifactDigest := strings.Repeat("e", 64)
	cfg := verificationConfig(t)
	target := &promotionTargetStub{artifacts: map[string]string{"orders": artifactDigest}}
	cp := newControlPlane(t, buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(), Verification: cfg, PromotionTarget: target}))
	approved := saveStoredCardBuildFixture(t, cp, &genhighbay.PromotionApproval{
		ApprovedBy: "alice@example.com", CandidateCommit: strings.Repeat("c", 40),
		SuiteID: "orders", SuiteCommit: cfg.Plan.SuiteCommit, Environment: "sim", Artifacts: target.artifacts,
	})
	require.NoError(t, os.Remove(filepath.Join(cp.cards.dir, openBuildRecordFile)))
	got, err := cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Equal(t, approved.Approval, got.Approval)
	require.NoError(t, os.Remove(filepath.Join(cp.runsDir, approved.Approval.RunID, "request.json")))
	unproved, err := cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Nil(t, unproved.Approval)
	require.NotNil(t, unproved.UnverifiedApproval)
	assert.Equal(t, approved.Approval, unproved.UnverifiedApproval.Approval)
	assert.Contains(t, unproved.UnverifiedApproval.Reason, "The run saved with this approval could not be read")
}

// TestCurrentSavedCardRoundTripExcludesResponseOnlyApproval verifies that cardStore.save
// saves current card data without response-only UnverifiedApproval, across
// nil/empty collections and optional Approval fields.
func TestCurrentSavedCardRoundTripExcludesResponseOnlyApproval(t *testing.T) {
	t.Parallel()
	confirmedBy := "alice@example.com"
	cases := []struct {
		name string
		card *genhighbay.ChangeCard
	}{
		{
			name: "confirmed with approval and populated collections",
			card: &genhighbay.ChangeCard{
				ChangeID: "chg-full",
				Status:   StatusConfirmed,
				Prompt:   "Refunds up to $50 are instant.",
				Summary:  "Instant refunds up to $50.",
				Ambiguities: []*genhighbay.AmbiguityQuestion{{
					ID: "chg-full-ambiguity-01", Question: "Include tax?", Options: []string{"yes", "no"},
				}},
				Answers: map[string]string{"chg-full-ambiguity-01": "yes"},
				Examples: []*genhighbay.AcceptanceExample{{
					ID: "chg-full-check-01", Scenario: "Limit", InputSummary: "$50",
					ExpectedOutcome: "Instant", VerificationKind: "deterministic",
				}},
				PreservedBehaviors: []string{"Over $50 requires manager."},
				ConfirmedBy:        &confirmedBy,
				Approval: &genhighbay.PromotionApproval{
					ApprovedBy: "alice@example.com", ReportDigest: strings.Repeat("a", 64),
					CandidateCommit: strings.Repeat("b", 40), SuiteID: "orders",
					SuiteCommit: strings.Repeat("c", 40), Environment: "sim",
					RunID: strings.Repeat("1", 32), TargetID: genhighbay.BuildTargetID(strings.Repeat("2", 32)),
					TestSource: genhighbay.NewVerificationTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{}),
					Artifacts:  map[string]string{"orders": strings.Repeat("d", 64)}, ScenarioCount: 3,
				},
				UnverifiedApproval: &genhighbay.UnverifiedApproval{
					Approval: &genhighbay.PromotionApproval{ApprovedBy: "must-not-persist"},
					Reason:   "response-only field must never be written to disk",
				},
			},
		},
		{
			name: "needs_confirmation with nil optional fields and nil/empty collections",
			card: &genhighbay.ChangeCard{
				ChangeID: "chg-minimal",
				Status:   StatusNeedsConfirmation,
				Prompt:   "Add audit log.",
				Summary:  "Write audit log entries.",
				Examples: []*genhighbay.AcceptanceExample{{
					ID: "chg-minimal-check-01", Scenario: "Audit", InputSummary: "Action",
					ExpectedOutcome: "Logged", VerificationKind: "deterministic",
				}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cp := newControlPlane(t, Options{})
			rev, err := computeCanonicalRevision(tc.card, "alice@example.com", "")
			require.NoError(t, err)
			tc.card.RequestRevision = rev
			if tc.card.Approval != nil {
				tc.card.Approval.Agreements = []*genhighbay.AgreedChangeSummary{{
					ChangeID: tc.card.ChangeID, RequestRevision: rev, Summary: tc.card.Summary,
				}}
			}
			require.NoError(t, cp.cards.save(storedChangeCard{
				card: tc.card, owner: "alice@example.com",
			}))

			raw, err := os.ReadFile(cp.cards.path(tc.card.ChangeID))
			require.NoError(t, err)
			assert.NotContains(t, string(raw), "UnverifiedApproval")
			assert.NotContains(t, string(raw), "unverified_approval")

			loaded, ok, err := cp.cards.load(tc.card.ChangeID)
			require.NoError(t, err)
			require.True(t, ok)
			assert.Nil(t, loaded.card.UnverifiedApproval)
			expected := *tc.card
			expected.UnverifiedApproval = nil
			expected.BasedOn = nonNilSlice(expected.BasedOn)
			assert.Equal(t, &expected, loaded.card)
		})
	}
}

// saveCard saves a confirmed card "chg" owned by alice, with approval, in
// cp's store and returns it.
func saveCard(t *testing.T, cp *ControlPlane, approval *genhighbay.PromotionApproval) *genhighbay.ChangeCard {
	t.Helper()
	confirmedBy := "alice@example.com"
	card := &genhighbay.ChangeCard{
		ChangeID: "chg", Status: StatusConfirmed, Prompt: "Refunds up to $50 are instant.",
		Summary: "Refunds up to $50 are instant.", Ambiguities: []*genhighbay.AmbiguityQuestion{},
		Answers: map[string]string{}, PreservedBehaviors: []string{}, ConfirmedBy: &confirmedBy,
		Examples: []*genhighbay.AcceptanceExample{{
			ID: "chg-check-01", Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
			ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
		}},
	}
	rev, err := computeCanonicalRevision(card, "alice@example.com", "")
	require.NoError(t, err)
	card.RequestRevision = rev
	card.Approval = approval
	saveBriefFixture(t, cp, confirmedBy, card.ChangeID, card.Prompt)
	require.NoError(t, cp.cards.save(storedChangeCard{card: card, owner: "alice@example.com"}))
	return card
}

// confirmedCardFile returns the saved file content of a confirmed card "chg".
func confirmedCardFile(t *testing.T) string {
	t.Helper()
	cp := newControlPlane(t, Options{})
	saveCard(t, cp, nil)
	data, err := os.ReadFile(cp.cards.path("chg"))
	require.NoError(t, err)
	return string(data)
}

// TestAnUnfinishedSaveIsHarmless leaves a partly written staging file, as a
// save that crashed before its rename would, and checks that a new control
// plane still serves the saved card and that the next save succeeds.
func TestAnUnfinishedSaveIsHarmless(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	workspace := realTempDir(t)
	first := newControlPlane(t, Options{CardsDir: dir, WorkspaceDir: workspace})
	saveCard(t, first, nil)
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	card, err := first.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	require.NoError(t, first.Close())
	require.NoError(t, os.WriteFile(filepath.Join(dir, stagingFile), []byte(`{"card":`), 0o600))

	next := newControlPlane(t, Options{CardsDir: dir, WorkspaceDir: workspace})
	got, err := next.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	assert.Equal(t, card, got, "the saved card is untouched")

	updated, err := next.ConfirmIntent(alice, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: card.RequestRevision, Examples: []*genhighbay.AcceptanceExample{{
			ID: "chg-check-02", Scenario: "Another refund", InputSummary: "Order total $10.00",
			ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
		}},
	})
	require.NoError(t, err)
	got, err = next.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	updated.DesignUpdates = &genhighbay.DesignUpdates{Items: []*genhighbay.DesignUpdate{}}
	assert.Equal(t, updated, got, "the next save overwrites the staging file and publishes")
	assert.NoFileExists(t, filepath.Join(dir, stagingFile), "the rename consumed it")
}

// TestCardsWithInvalidUTF8RoundTrip saves a card whose text holds invalid
// UTF-8, which only a Go caller can supply, and checks it reads back under
// the same request_revision: json.Marshal writes such bytes as U+FFFD, and so
// does every later encoding of the decoded card. The change_id itself must be
// valid (TestChangeIDsMustBeValidUTF8), and answer keys are code-owned
// ambiguity IDs.
func TestCardsWithInvalidUTF8RoundTrip(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	confirmedBy := "alice\xff"
	card := &genhighbay.ChangeCard{ChangeID: "chg", Status: StatusConfirmed, Prompt: "Refunds \xff", ConfirmedBy: &confirmedBy}
	rev, err := computeCanonicalRevision(card, "alice\xff", "")
	require.NoError(t, err)
	card.RequestRevision = rev
	require.NoError(t, cp.cards.save(storedChangeCard{card: card, owner: "alice\xff"}))
	saved, ok, err := cp.cards.load("chg")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, rev, saved.card.RequestRevision)
}

// TestStagingDoesNotFollowLinks plants a link at the staging name and checks
// that a save fails instead of writing through it.
func TestStagingDoesNotFollowLinks(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	victim := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(victim, []byte("keep"), 0o600))
	require.NoError(t, os.Symlink(victim, filepath.Join(cp.cards.dir, stagingFile)))

	confirmedBy := "alice@example.com"
	card := &genhighbay.ChangeCard{ChangeID: "chg", Status: StatusConfirmed, ConfirmedBy: &confirmedBy}
	err := cp.cards.save(storedChangeCard{card: card, owner: "alice@example.com"})
	assert.ErrorContains(t, err, "save change card")
	data, err := os.ReadFile(victim)
	require.NoError(t, err)
	assert.Equal(t, "keep", string(data))
}

// TestChangeIDsMustBeValidUTF8 checks that propose_change rejects an ID that
// could not be found again once saved.
func TestChangeIDsMustBeValidUTF8(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	_, err := proposeWithBriefFixture(t, cp, WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser}),
		"Refunds up to $50 are instant.", &genhighbay.ProposeChangePayload{ChangeID: "chg\xff", Analysis: refundAnalysis("Refunds up to $50 are instant.")})
	assertServiceError(t, err, "unprocessable")
	assert.ErrorContains(t, err, `["change_id"]: invalid UTF-8`)
}

// TestPrincipalIDsMustBeValidUTF8 checks that a principal whose ID holds
// invalid UTF-8, which only a Go authenticator can supply, is treated as
// unauthenticated, so no card is saved under an owner it could not match.
func TestPrincipalIDsMustBeValidUTF8(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	bad := WithPrincipal(context.Background(), Principal{ID: "alice\xff", CallerID: "alice\xff", Kind: CallerUser})
	_, err := proposeWithBriefFixture(t, cp, bad, "Refunds up to $50 are instant.", &genhighbay.ProposeChangePayload{ChangeID: "chg", Analysis: refundAnalysis("Refunds up to $50 are instant.")})
	assert.ErrorContains(t, err, "authenticated principal is required")
	_, err = cp.GetChange(bad, &genhighbay.GetChangePayload{ChangeID: "chg"})
	assert.ErrorContains(t, err, "authenticated principal is required")
	_, saved, err := cp.cards.load("chg")
	require.NoError(t, err)
	assert.False(t, saved)
}

// TestCloseRemovesTheEvaluatorWorkspace checks that a control plane that
// never evaluates creates no design evaluator workspace, that one that did
// removes it on Close, and that it refuses evaluations afterwards.
func TestCloseRemovesTheEvaluatorWorkspace(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	incomplete := &genhighbay.DesignSnapshot{Files: map[string]string{"design/design.go": "package design\n"}}

	cards := t.TempDir()
	cp := newControlPlane(t, Options{CardsDir: cards})
	evalParent := filepath.Join(cards, "designeval")
	assert.Empty(t, workspaces(t, evalParent), "a control plane that never evaluates creates no evaluator workspace")
	_, err := cp.Diff(alice, &genhighbay.DiffPayload{Old: incomplete, New: incomplete})
	require.Error(t, err)
	require.Len(t, workspaces(t, evalParent), 1)
	require.NoError(t, cp.Close())
	assert.Empty(t, workspaces(t, evalParent))
	_, err = cp.Diff(alice, &genhighbay.DiffPayload{Old: incomplete, New: incomplete})
	require.ErrorContains(t, err, "design evaluator is closed")
	require.NoError(t, cp.Close(), "closing again repeats the same results")
}
