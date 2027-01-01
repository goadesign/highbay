// This file checks that the newest run stays historical evidence while its
// input match follows the agreed revision and the tests selected today.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestListChangesCurrentInputsFollowAcceptedWrittenTests exercises real build
// starts and saved-state reads with simulated preparation and checker verdicts.
// Neither candidate code nor a model runs; saveListedTestState supplies the
// checker's durable result, rather than testing how that result is obtained.
func TestListChangesCurrentInputsFollowAcceptedWrittenTests(t *testing.T) {
	t.Parallel()
	runsDir := t.TempDir()
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(),
		RunsDir:         runsDir,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute},
	})
	user := asCaller("alice@example.com", CallerUser)
	card := buildableChange(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, card)
	savedBuild, story := checkedBaseStoryFixture(t, cp)
	runID := strings.Repeat("1", 32)
	writeListedRunAt(t, runsDir, "alice@example.com", card, runID,
		savedBuild.StartedAt.Add(time.Second), true, savedBuild.AssembledCommit, story)
	editVerificationRequest(t, runsDir, runID, func(req *verifyrun.Request) {
		req.Plan.Tests = verify.TestsWritten
		req.Plan.BaseCommit = savedBuild.testsBaseCommit()
	})
	listed := func(want bool) *genhighbay.ChangeList {
		t.Helper()
		list, err := cp.ListChanges(user)
		require.NoError(t, err)
		require.Len(t, list.Changes, 1)
		require.NotNil(t, list.Changes[0].LatestVerification)
		assert.Equal(t, runID, list.Changes[0].LatestVerification.RunID)
		assert.Equal(t, "passed", list.Changes[0].LatestVerification.State)
		assert.Equal(t, want, list.Changes[0].LatestVerification.InputsCurrent)
		return list
	}
	listed(false)
	commit := strings.Repeat("2", 40)
	saveListedTestState(t, cp, card.ChangeID, testsAccepted, commit)
	accepted := listed(true)
	assert.Equal(t, accepted.Version, listed(true).Version, "unchanged inputs keep the version")
	for _, state := range []string{testsReported, testsNeedChanges, testsCouldNotRun} {
		t.Run(state, func(t *testing.T) {
			saveListedTestState(t, cp, card.ChangeID, state, "")
			listed(false)
		})
	}
	saveListedTestState(t, cp, card.ChangeID, testsAccepted, commit)
	listed(true)
	saveListedTestState(t, cp, card.ChangeID, testsAccepted, strings.Repeat("3", 40))
	listed(false) // Same revision, but accepted tests T2 replace recorded T1.
	saveListedTestState(t, cp, card.ChangeID, testsAccepted, commit)
	setListedRunSource(t, runsDir, runID, verify.TestsEvaluator)
	listed(false) // A matching commit cannot erase the test-source distinction.
	setListedRunSource(t, runsDir, runID, verify.TestsWritten)
	listed(true)

	// The list must neither consume assignments nor rewrite the saved build.
	buildPath := filepath.Join(cp.cards.dir, openBuildRecordFile)
	before, err := os.ReadFile(buildPath)
	require.NoError(t, err)
	listed(true)
	after, err := os.ReadFile(buildPath)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	build := mustStartedBuild(t, cp, user, card.ChangeID)
	assert.False(t, build.Builder.Read)
	assert.False(t, build.TestWriter.Read)

	// A formerly usable builder-only build supplies no written tests after a
	// switch away from a stored evaluator, even if its saved verdict matches.
	cp.mu.Lock()
	saved, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)
	saved.Roles = buildRolesBuilderOnly
	require.NoError(t, cp.cards.saveOpenBuild(saved))
	cp.mu.Unlock()
	listed(false)

	// A replacement at the same revision cannot inherit a run from the
	// previous Build, even if both selected the same tests.
	saveAssignedBuildFixture(t, cp, card)
	saveListedTestState(t, cp, card.ChangeID, testsAccepted, commit)
	reset := listed(false)
	assert.NotEqual(t, accepted.Version, reset.Version)
	assert.Equal(t, accepted.Changes[0].SavedAt, reset.Changes[0].SavedAt)
	assert.Equal(t, accepted.Changes[0].RequestRevision, reset.Changes[0].RequestRevision)
}

// TestListChangesKeepsEarlierRevisionRuns checks both the card-wide newest
// selection and history after a newly agreed revision replaces the run's inputs.
func TestListChangesKeepsEarlierRevisionRuns(t *testing.T) {
	t.Parallel()
	runsDir := t.TempDir()
	plan := verify.Plan{SuiteCommit: strings.Repeat("2", 40)}
	cp := newControlPlane(t, buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(), Verification: &VerificationConfig{RunsDir: runsDir, Plan: plan}}))
	user := asCaller("alice@example.com", CallerUser)
	first := buildableChange(t, cp, "chg")
	saveStoredBuildFixture(t, cp, first)
	firstBuild, firstStory := checkedBaseStoryFixture(t, cp)
	runID := strings.Repeat("1", 32)
	firstAccepted := firstBuild.StartedAt.Add(time.Second)
	writeListedRunAt(t, runsDir, "alice@example.com", first, runID,
		firstAccepted, false, firstBuild.AssembledCommit, firstStory)
	initial, err := cp.ListChanges(user)
	require.NoError(t, err)
	require.Len(t, initial.Changes, 1)
	require.NotNil(t, initial.Changes[0].LatestVerification)
	assert.True(t, initial.Changes[0].LatestVerification.InputsCurrent)

	second, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision, Answers: map[string]string{},
		Examples: append(first.Examples, &genhighbay.AcceptanceExample{
			ID: "check_02", Scenario: "Refund over the limit", InputSummary: "Order total $50.01",
			ExpectedOutcome: "Waits for a manager", VerificationKind: "deterministic",
		}),
	})
	require.NoError(t, err)
	require.NotEqual(t, first.RequestRevision, second.RequestRevision)
	list, err := cp.ListChanges(user)
	require.NoError(t, err)
	assert.Equal(t, second.RequestRevision, list.Changes[0].RequestRevision)
	assert.Equal(t, runID, list.Changes[0].LatestVerification.RunID)
	assert.Equal(t, "failed", list.Changes[0].LatestVerification.State)
	assert.True(t, list.Changes[0].LatestVerification.InputsCurrent, "the accepted build still owns its verification")

	saveStoredBuildFixture(t, cp, second)
	// Before the next run, the old failure is still inspectable. Its inputs
	// no longer say whether this build passes.
	detail, err := cp.GetChange(agreedGuide, &genhighbay.GetChangePayload{ChangeID: second.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, detail.Verification)
	previous := detail.Verification.LatestVerification
	require.NotNil(t, previous)
	assert.False(t, previous.InputsCurrent)
	assert.Equal(t, &genhighbay.GetVerificationPayload{RunID: runID}, previous.GetVerification)
	secondBuild, secondStory := checkedBaseStoryFixture(t, cp)
	nextRunID := strings.Repeat("2", 32)
	secondAccepted := secondBuild.StartedAt
	if !secondAccepted.After(firstAccepted) {
		secondAccepted = firstAccepted.Add(time.Millisecond)
	}
	writeListedRunAt(t, runsDir, "alice@example.com", second, nextRunID,
		secondAccepted, true, secondBuild.AssembledCommit, secondStory)
	list, err = cp.ListChanges(user)
	require.NoError(t, err)
	assert.Equal(t, nextRunID, list.Changes[0].LatestVerification.RunID)
	assert.True(t, list.Changes[0].LatestVerification.InputsCurrent)
	history, err := cp.ListVerifications(user, &genhighbay.ListVerificationsPayload{ChangeID: first.ChangeID})
	require.NoError(t, err)
	require.Len(t, history.Runs, 2)
	assert.Equal(t, nextRunID, history.Runs[0].RunID)
	assert.Equal(t, runID, history.Runs[1].RunID)
	assert.Equal(t, first.RequestRevision, history.Runs[1].RequestRevision)
	assert.False(t, history.Runs[1].InputsCurrent)

	// Damage to the open build's history must not hide either the verified
	// request or an unrelated proposal that the Architect needs to reopen.
	other := saveProposedCardFixture(t, cp, "alice@example.com", "chg-other",
		"Show pending refunds.", refundAnalysis("Show pending refunds."))
	require.NoError(t, os.WriteFile(filepath.Join(cp.cards.dir, madeFromFileName), []byte("{"), 0o600))
	for _, card := range []*genhighbay.ChangeCard{second, other} {
		detail, err := cp.GetChange(agreedGuide, &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
		require.NoError(t, err)
		assert.Equal(t, card.RequestRevision, detail.Card.RequestRevision)
		require.NotNil(t, detail.Verification)
		assert.True(t, detail.Verification.VerificationUnreadable)
		assert.Nil(t, detail.Verification.LatestVerification)
	}
}

// TestListChangesCurrentInputsFollowStoredSuite reopens the same records under
// each immutable server configuration. No build is needed for stored tests;
// changing only the selected suite changes the fact and the list version.
func TestListChangesCurrentInputsFollowStoredSuite(t *testing.T) {
	t.Parallel()
	cardsDir, runsDir := t.TempDir(), t.TempDir()
	plan := verify.Plan{SuiteCommit: strings.Repeat("2", 40)}
	options := func(selected verify.Plan) Options {
		return Options{BuildCacheDir: t.TempDir(), CardsDir: cardsDir, Verification: &VerificationConfig{RunsDir: runsDir, Plan: selected}}
	}
	cp := newControlPlane(t, options(plan))
	card := confirmedChange(t, cp, "chg")
	runID := strings.Repeat("1", 32)
	writeListedRun(t, runsDir, "alice@example.com", card, runID,
		time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), true)
	user := asCaller("alice@example.com", CallerUser)
	baseline, err := cp.ListChanges(user)
	require.NoError(t, err)
	require.Len(t, baseline.Changes, 1)
	require.NotNil(t, baseline.Changes[0].LatestVerification)
	assert.True(t, baseline.Changes[0].LatestVerification.InputsCurrent)
	assertNoBuildSaved(t, cp, card.ChangeID)
	require.NoError(t, cp.Close(), "release the card store before reopening it")
	cases := []struct {
		name   string
		change func(*verify.Plan)
	}{
		{name: "repository", change: func(p *verify.Plan) { p.SuiteRepo = t.TempDir() }},
		{name: "commit", change: func(p *verify.Plan) { p.SuiteCommit = strings.Repeat("3", 40) }},
		{name: "module", change: func(p *verify.Plan) { p.SuiteModule = "eval" }},
		{name: "command", change: func(p *verify.Plan) { p.SuiteCommand = "./cmd/other-evals" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			selected := plan
			tc.change(&selected)
			reopened := newControlPlane(t, options(selected))
			list, err := reopened.ListChanges(user)
			require.NoError(t, err)
			require.Len(t, list.Changes, 1)
			assert.False(t, list.Changes[0].LatestVerification.InputsCurrent)
			assert.Equal(t, runID, list.Changes[0].LatestVerification.RunID)
			assert.Equal(t, baseline.Changes[0].SavedAt, list.Changes[0].SavedAt)
			assert.Equal(t, baseline.Changes[0].RequestRevision, list.Changes[0].RequestRevision)
			assert.NotEqual(t, baseline.Version, list.Version, "the changed fact alone moves the version")
			again, err := reopened.ListChanges(user)
			require.NoError(t, err)
			assert.Equal(t, list.Version, again.Version)
			require.NoError(t, reopened.Close())
		})
	}
	unchanged := newControlPlane(t, options(plan))
	list, err := unchanged.ListChanges(user)
	require.NoError(t, err)
	assert.True(t, list.Changes[0].LatestVerification.InputsCurrent)
	assert.Equal(t, baseline.Version, list.Version)

	setListedRunSource(t, runsDir, runID, verify.TestsWritten)
	list, err = unchanged.ListChanges(user)
	require.NoError(t, err)
	assert.False(t, list.Changes[0].LatestVerification.InputsCurrent)
	setListedRunSource(t, runsDir, runID, verify.TestsEvaluator)
	require.NoError(t, unchanged.Close())
	withoutVerifier := newControlPlane(t, Options{CardsDir: cardsDir, RunsDir: runsDir})
	list, err = withoutVerifier.ListChanges(user)
	require.NoError(t, err)
	assert.False(t, list.Changes[0].LatestVerification.InputsCurrent)
	require.NoError(t, withoutVerifier.Close())

	written := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir: cardsDir, RunsDir: runsDir,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute},
	})
	list, err = written.ListChanges(user)
	require.NoError(t, err)
	assert.False(t, list.Changes[0].LatestVerification.InputsCurrent, "switching source does not reuse the old evaluator verdict")
}

// TestListChangesUnconfirmedInputsAreNotCurrent checks that matching a
// proposed revision cannot establish a match before the user agrees it.
func TestListChangesUnconfirmedInputsAreNotCurrent(t *testing.T) {
	t.Parallel()
	runsDir := t.TempDir()
	cp := newControlPlane(t, Options{BuildCacheDir: t.TempDir(), Verification: &VerificationConfig{
		RunsDir: runsDir, Plan: verify.Plan{SuiteCommit: strings.Repeat("2", 40)},
	}})
	guide := asCaller("alice@example.com", CallerGuide)
	card := mustPropose(t, cp, guide, "chg", "Refunds up to $50 are instant.",
		refundAnalysis("Refunds up to $50 are instant."))
	writeListedRun(t, runsDir, "alice@example.com", card, strings.Repeat("1", 32),
		time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), true)
	list, err := cp.ListChanges(guide)
	require.NoError(t, err)
	require.Len(t, list.Changes, 1)
	require.NotNil(t, list.Changes[0].LatestVerification)
	assert.False(t, list.Changes[0].LatestVerification.InputsCurrent)
}

// saveListedTestState simulates the report checker's saved result for a build
// started through StartBuild. It preserves the independently owned assignment
// and build fields; no candidate compilation or test evaluation runs.
func saveListedTestState(t *testing.T, cp *ControlPlane, changeID, state, commit string) {
	t.Helper()
	cp.mu.Lock()
	defer cp.mu.Unlock()
	saved, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	require.True(t, found)
	saved.ReportNumber = 1
	saved.TestWriter = testWriterAssignment{
		State: state, Commit: commit,
	}
	switch state {
	case testsNeedChanges:
		saved.TestWriter.Findings = []string{"The required test is missing."}
	case testsCouldNotRun:
		saved.TestWriter.Reason, saved.TestWriter.Step = "The check could not start.", "Build again."
	}
	if state != testsReported {
		saved.TestWriter.CheckedAt = time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	}
	require.NoError(t, cp.cards.saveOpenBuild(saved))
}

// setListedRunSource changes only the fixture request's test source. The
// supervisor and report writers are simulated by writeListedRun; the real
// verifyrun readers still validate these saved requests and reports.
func setListedRunSource(t *testing.T, runsDir, runID string, source verify.TestsSource) {
	t.Helper()
	file := filepath.Join(runsDir, runID, "request.json")
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	var request verifyrun.Request
	require.NoError(t, json.Unmarshal(raw, &request))
	request.Plan.Tests = source
	raw, err = json.Marshal(request)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, raw, 0o600))
}
