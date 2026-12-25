// This file preserves real post-drop recovery when content keeps the same digest.
package controlplane

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDroppedBuildSameRevisionRecovery covers an unchanged design with a new
// post-drop refresh, both before and after the project has built services.
// The refreshed proposal owes its own review before the person agrees again.
func TestDroppedBuildSameRevisionRecovery(t *testing.T) {
	t.Parallel()
	t.Run("new system", func(t *testing.T) {
		t.Parallel()
		exerciseDroppedBuildSameRevisionRecovery(t, false, "")
	})
	t.Run("existing system", func(t *testing.T) {
		t.Parallel()
		exerciseDroppedBuildSameRevisionRecovery(t, true, "")
	})
}

// TestDroppedBuildRecoveryKeepsTheEarlierChoice agrees to a different
// finalized option after Drop and reopens the original design and build.
func TestDroppedBuildRecoveryKeepsTheEarlierChoice(t *testing.T) {
	t.Parallel()
	workspace, _, cp := newStudioBuildHarness(t)
	guide := asCaller(studioOwner, CallerGuide)
	user := asCaller(studioOwner, CallerUser)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	const changeID, decision = "receipt-recovery", "receipt_route"
	files := studioTwoServiceFiles()
	const storyPath = "design/stories/flows.go"
	const flow = "\tFlow(\"ping_flow\", \"Ping first service\", func() {"
	require.Contains(t, files[storyPath], flow)
	files[storyPath] = strings.Replace(files[storyPath], flow, flow+`
		Decision("receipt_route", "Who should receive a receipt?", func() {
			Option("Requester", func() {
				NoStructuralChange()
				Commitment("Send the receipt to the requester.")
			})
			Option("Both teams", func() {
				NoStructuralChange()
				Commitment("Send the receipt to the requester and the operating team.")
			})
		})`, 1)

	// Evaluate the same authored sources on both sides of Drop.
	writeDraft := func() {
		t.Helper()
		readDraftForTest(t, cp)
		writeWorkspaceFiles(t, filepath.Join(workspace, draftFolderName), files)
	}
	choose := func(revision, label string) {
		t.Helper()
		result, err := cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
			ChangeID: changeID, RequestRevision: revision,
			Answers: []*genhighbay.DecisionSubmission{{
				DecisionKey: decision,
				Answer: genhighbay.NewDecisionChoiceSelectedOption(
					genhighbay.DecisionChoiceBranchSelectedOption(label),
				),
			}},
		})
		require.NoError(t, err)
		require.Len(t, result.Receipts, 1)
		answer, ok := result.Receipts[0].Destination.AsRecorded()
		require.True(t, ok)
		require.Equal(t, label, answer.Answer)
		require.Equal(t, decisionStatusConfirmed, answer.Status)
	}
	agree := func(revision string, examples []*genhighbay.AcceptanceExample) *genhighbay.ChangeCard {
		t.Helper()
		work, err := cp.GetSkepticAssignment(skeptic)
		require.NoError(t, err)
		review, ok := work.Work.AsReviewOwed()
		require.True(t, ok)
		require.Equal(t, revision, review.ReviewedRevision)
		_, err = cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
			ChangeID: changeID, ReviewedRevision: revision, ReviewID: review.ReviewID,
			Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
		})
		require.NoError(t, err)
		card, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID: changeID, RequestRevision: revision,
			Answers: map[string]string{}, Examples: examples,
		})
		require.NoError(t, err)
		return card
	}

	writeDraft()
	initial := mustProposeFromRefresh(t, cp, guide, changeID,
		"Record a receipt for each completed ping.", studioCP1Analysis())
	choose(initial.RequestRevision, "Requester")
	before := agree(initial.RequestRevision, initial.Examples)
	started, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
		ChangeID: changeID, RequestRevision: before.RequestRevision,
	})
	require.NoError(t, err)
	require.NotNil(t, started.Build)
	_, err = cp.DropBuild(user, &genhighbay.DropBuildPayload{
		ChangeID: changeID, StartedAt: started.Build.StartedAt,
	})
	require.NoError(t, err)

	writeDraft()
	fresh := mustRefreshStory(t, cp, guide)
	revised, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: changeID, RequestRevision: before.RequestRevision,
		Prompt: before.Prompt, RevisionNote: "Refresh after dropping the build.",
		StoryRefreshOpID: fresh.OpID, Analysis: studioCP1RevisionAnalysis(before.Examples),
	})
	require.NoError(t, err)
	require.NotNil(t, revised.ProposedRevision)
	choose(revised.ProposedRevision.RequestRevision, "Both teams")
	after := agree(revised.ProposedRevision.RequestRevision, revised.ProposedRevision.Examples)
	require.NotEqual(t, before.RequestRevision, after.RequestRevision)

	// Link readers and old builds must continue to use the earlier choice.
	oldBuild, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: changeID})
	require.NoError(t, err)
	dropped, ok := oldBuild.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, started.Build.StartedAt, dropped.StartedAt)
	assert.Equal(t, genhighbay.BuildDispositionKindDropped, dropped.Taking.Kind())
	assert.Equal(t, before.RequestRevision, dropped.RequestRevision)
	assert.False(t, dropped.InForce)

	for _, version := range []struct{ revision, choice string }{
		{dropped.RequestRevision, "Requester"},
		{after.RequestRevision, "Both teams"},
	} {
		snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
			ChangeID: new(changeID), RequestRevision: &version.revision,
		})
		require.NoError(t, err)
		answer := findAnswerByKey(snapshot.DecisionAnswers, decision)
		require.NotNil(t, answer)
		assert.Equal(t, version.choice, answer.Answer)
	}
}

// TestDroppedBuildRecoveryChecksTheNewBase confirms that reusing an
// agreed design still needs a meaningful change against the new project commit.
func TestDroppedBuildRecoveryChecksTheNewBase(t *testing.T) {
	t.Parallel()
	for _, projectUpdate := range []string{"beta contract changed", "design already committed"} {
		t.Run(projectUpdate, func(t *testing.T) {
			t.Parallel()
			exerciseDroppedBuildSameRevisionRecovery(t, false, projectUpdate)
		})
	}
	t.Run("changed beta needs its missing specification", func(t *testing.T) {
		t.Parallel()
		exerciseDroppedBuildSameRevisionRecovery(t, true, "beta specification newly required")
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
			record := storedChangeCard{card: &genhighbay.ChangeCard{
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
func exerciseDroppedBuildSameRevisionRecovery(t *testing.T, existingDesign bool, projectUpdate string) {
	t.Helper()
	workspace, _, cp := newStudioBuildHarness(t)
	guide := asCaller(studioOwner, CallerGuide)
	user := asCaller(studioOwner, CallerUser)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	files, evaluation, dependencies, goMod := studioTwoServiceDesign(t)
	betaSpecificationMissing := projectUpdate == "beta specification newly required"
	betaContractChanged := projectUpdate == "beta contract changed" || betaSpecificationMissing
	if betaSpecificationMissing {
		delete(files, "docs/design/beta.md")
		_, sum := studioManifests(t)
		var err error
		evaluation, err = cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
			Authored: files, Manifests: map[string]string{"go.mod": goMod, "go.sum": sum},
		})
		require.NoError(t, err)
		require.Len(t, evaluation.Diagnostics, 1)
		dependencies = evaluation.DesignDeps
	}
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
	agreedReview := fixtureReviewID(t, cp, card.ChangeID, card.RequestRevision)
	if projectUpdate == "" {
		_, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		})
		require.NoError(t, err)
	} else {
		// Admission and generation belong to the successful replay tests. The
		// denial cases start with a saved build and exercise Drop and Agreement.
		saveAssignedBuildFixture(t, cp, card)
	}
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
	revise := func(op *string) *genhighbay.ChangeCard {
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
				Summary: card.Summary, QuestionEdits: []*genhighbay.AmbiguityEdit{},
				Examples: examples, RemovedExampleIds: []string{}, PreservedBehaviors: card.PreservedBehaviors,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, revised.ProposedRevision)
		return revised
	}
	confirm := func(revised *genhighbay.ChangeCard) (*genhighbay.ChangeCard, error) {
		t.Helper()
		return cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID: card.ChangeID, RequestRevision: revised.ProposedRevision.RequestRevision,
			Answers: card.Answers, Examples: revised.ProposedRevision.Examples,
		})
	}
	readSnapshot := func(revised *genhighbay.ChangeCard) *genhighbay.StudioSnapshot {
		t.Helper()
		proposal := revised.ProposedRevision.RequestRevision
		snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
			ChangeID: &card.ChangeID, RequestRevision: &proposal,
		})
		require.NoError(t, err)
		require.NotNil(t, snapshot.Agreement)
		return snapshot
	}
	read(false)
	// A waiting pre-drop proposal cannot repair provenance.
	stale := revise(nil)
	staleReview := fixtureReviewID(t, cp, card.ChangeID, stale.ProposedRevision.RequestRevision)
	if projectUpdate != "" {
		published := maps.Clone(files)
		if betaContractChanged {
			const betaService = "services/beta/design/design.go"
			published[betaService] = strings.Replace(published[betaService], "/beta/ping", "/beta/status", 1)
		}
		writeWorkspaceFiles(t, workspace, published)
		productionBuildGit(t, workspace, "add", "--", "design", "diagram", "docs/design", "services")
		productionBuildGit(t, workspace, "commit", "-m", projectUpdate)
	}
	dropped, err := cp.DropBuild(user, &genhighbay.DropBuildPayload{
		ChangeID: card.ChangeID, StartedAt: verdictTime(original.StartedAt),
	})
	require.NoError(t, err)
	assert.True(t, dropped.DraftedBeforeDrop)
	read(true)
	staleSnap := readSnapshot(stale)
	assert.Equal(t, "blocked", staleSnap.Agreement.State)
	assert.Equal(t, "confirmed_revision", staleSnap.ComparedWith)
	assert.Empty(t, staleSnap.Changes)
	_, err = confirm(stale)
	assertRefused(t, err, "unprocessable")
	_, err = cp.DeclineRevision(user, &genhighbay.DeclineRevisionPayload{
		ChangeID: card.ChangeID, RequestRevision: stale.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	staleBuild := read(true)
	assert.True(t, staleBuild.InForce)
	_, err = addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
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
	saved := loadMetadataRecord(t, cp, card.ChangeID)
	require.NotNil(t, saved.proposed)
	assert.NotEqual(t, saved.designCommit, saved.proposed.designCommit, "the refresh includes a new go.sum snapshot")
	assert.Equal(t, productionBuildGit(t, workspace, "rev-parse", "HEAD"), saved.proposed.baselineCommit)
	assert.Equal(t, base, saved.baselineCommit)
	if existingDesign && projectUpdate == "" {
		// A reload shares the already evaluated baseline when both revisions
		// name the same commit. A different commit was covered above.
		require.NotNil(t, saved.baselineEval)
		assert.Same(t, saved.baselineEval, saved.proposed.baselineEval)
		assertRefuseChangedDropRecoveryInputs(t, cp, saved)
	}
	if projectUpdate != "" {
		revSnap := readSnapshot(revised)
		assert.Equal(t, "blocked", revSnap.Agreement.State)
		assert.Equal(t, "base_commit", revSnap.ComparedWith)
		require.NotNil(t, revSnap.BaseCommit)
		assert.Equal(t, saved.proposed.baselineCommit, *revSnap.BaseCommit)
		if betaContractChanged {
			assert.Equal(t, "changed", indexChangesForTest(revSnap.Changes)["service:/beta"])
		} else {
			assert.Empty(t, revSnap.Changes)
		}
		_, err = confirm(revised)
		assertRefused(t, err, "unprocessable")
		want := "modifies no finished Flow, Flow Example, or service contract"
		if betaContractChanged {
			want = "Day-2 change modifies service \"beta\""
		}
		if betaSpecificationMissing {
			require.NotEmpty(t, revSnap.Agreement.Blockers)
			blocker := revSnap.Agreement.Blockers[0]
			assert.Equal(t, "missing_specification", blocker.Kind)
			assert.Equal(t, "beta", derefStr(blocker.TargetKey))
			assert.Equal(t, skepticStatusDidNotRun, derefStr(revised.ProposedRevision.SkepticStatus))
			want = blocker.Message
		}
		assert.ErrorContains(t, err, want)
		stillWaiting, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
		require.NoError(t, err)
		assert.Equal(t, card.RequestRevision, stillWaiting.RequestRevision)
		require.NotNil(t, stillWaiting.ProposedRevision)
		assert.Equal(t, revised.ProposedRevision.RequestRevision, stillWaiting.ProposedRevision.RequestRevision)
		return
	}
	// A declined proposal, the drop and a new evaluation came between this
	// proposal and the agreed one, so the Skeptic is assigned a new review.
	// It first reports the review the person waived to agree the first time;
	// that report does not cover the new proposal.
	report := func(id genhighbay.ReviewID, revision string) {
		t.Helper()
		_, err := cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
			ChangeID: card.ChangeID, ReviewedRevision: revision, ReviewID: id,
			Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
		})
		require.NoError(t, err)
	}
	work, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	waived, ok := work.Work.AsEarlyAgreementOwed()
	require.True(t, ok)
	assert.Equal(t, agreedReview, waived.ReviewID)
	report(waived.ReviewID, waived.ProposalRevision)
	owedSnap := readSnapshot(revised)
	assert.Equal(t, "skeptic_running", owedSnap.Agreement.State)
	work, err = cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	owed, ok := work.Work.AsReviewOwed()
	require.True(t, ok)
	assert.Equal(t, card.ChangeID, owed.ChangeID)
	assert.Equal(t, revised.ProposedRevision.RequestRevision, owed.ReviewedRevision)
	require.NotNil(t, owedSnap.Agreement.ReviewID)
	assert.Equal(t, owed.ReviewID, *owedSnap.Agreement.ReviewID)
	assert.NotEqual(t, agreedReview, owed.ReviewID)
	assert.NotEqual(t, staleReview, owed.ReviewID)
	_, err = confirm(revised)
	assertRefused(t, err, "unprocessable")
	assert.ErrorContains(t, err, "still needs a Skeptic review")
	report(owed.ReviewID, owed.ReviewedRevision)
	revSnap := readSnapshot(revised)
	assert.Equal(t, "ready", revSnap.Agreement.State)
	if existingDesign {
		assert.Equal(t, "base_commit", revSnap.ComparedWith)
		require.NotNil(t, revSnap.BaseCommit)
		assert.Equal(t, base, *revSnap.BaseCommit)
		assert.Equal(t, "changed", indexChangesForTest(revSnap.Changes)["example:ping_flow/basic_ping"])
	} else {
		assert.Equal(t, "none", revSnap.ComparedWith)
		assert.Nil(t, revSnap.BaseCommit)
		assert.Empty(t, revSnap.Changes)
	}
	adopted, err := confirm(revised)
	require.NoError(t, err, "the same design can be agreed on after a reviewed post-drop refresh")
	assert.Equal(t, card.RequestRevision, adopted.RequestRevision)
	recovered := loadMetadataRecord(t, cp, card.ChangeID)
	assert.Equal(t, saved.designCommit, recovered.designCommit, "the same agreement still opens its original commit")
	assert.Equal(t, saved.proposed.designCommit, recovered.designAtRevision(saved.proposed.card.RequestRevision),
		"the newer evaluated snapshot remains available on its original proposal")
	beforeCard, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, beforeCard.RequestRevision)
	assert.Nil(t, beforeCard.ProposedRevision)
	before := read(false)
	assert.True(t, before.InForce)
	assert.Equal(t, genhighbay.BuildDispositionKindDropped, before.Taking.Kind())
	started, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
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
	assert.Equal(t, genhighbay.BuildDispositionKindBuilding, after.Taking.Kind())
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

// assertRefuseChangedDropRecoveryInputs verifies that only exact, current
// replay selects the committed design, without rerunning the compiler.
func assertRefuseChangedDropRecoveryInputs(t *testing.T, cp *ControlPlane, saved storedChangeCard) {
	t.Helper()
	for _, tc := range []struct {
		name   string
		change func(*storedRevision)
	}{
		{"edited design", func(next *storedRevision) {
			files := readDesignFixture(t, cp, next.designCommit)
			for path, text := range files {
				files[path] = strings.Replace(text, "Alpha recorded item", "Alpha stored item", 1)
			}
			next.designCommit = saveDesignFixture(t, cp, files)
		}},
		{"changed module manifest", func(next *storedRevision) {
			files := readDesignFixture(t, cp, next.designCommit)
			files["go.mod"] += "\n// Additional module guidance.\n"
			next.designCommit = saveDesignFixture(t, cp, files)
		}},
		{"different dependency graph", func(next *storedRevision) {
			next.designDeps = maps.Clone(next.designDeps)
			next.designDeps["example.com/another-module"] = "v1.0.0"
		}},
		{"earlier draft generation", func(next *storedRevision) {
			older := *next.madeFrom
			older.Start.Write--
			next.madeFrom = &older
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := *saved.proposed
			tc.change(&target)
			cp.mu.RLock()
			comparison, err := cp.studioAgreementBaseline(t.Context(), saved, target, true)
			cp.mu.RUnlock()
			require.NoError(t, err)
			assert.Same(t, saved.systemEval, comparison.evaluation)
		})
	}
}
