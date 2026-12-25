// This file verifies that reports and waivers apply to one published review.
package controlplane

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestAnEffectiveDecisionChoiceStartsAnInspectableReview verifies a changed
// commitment under the same request revision and a replay of the same answer.
func TestAnEffectiveDecisionChoiceStartsAnInspectableReview(t *testing.T) {
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t), Team: &TeamBinding{
		Owner: studioOwner, Service: &teamServiceFixture{},
	}}
	cp := pageControlPlane(t, opts)
	guide, skeptic, user := asCaller(studioOwner, CallerGuide), asCaller(studioOwner, CallerSkeptic), asCaller(studioOwner, CallerUser)
	eval := baseStudioSystemEval()
	const commitment = "Send a receipt to the on-call responder."
	eval.Decisions = []*genhighbay.StudioDecision{{
		Key: "notify", FlowKey: eval.Flows[0].Key, Prompt: "Who receives the receipt?",
		Options: []*genhighbay.StudioDecisionOption{{
			Label: "On-call responder", Commitment: new(commitment), NoStructuralChange: true,
		}, {
			Label: "All responders", Commitment: new("Send a receipt to all responders."), NoStructuralChange: true,
		}},
	}}
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("a", 32), "choice", eval)
	proposal, err := proposeWithBriefFixture(t, cp, guide, "Send a rollback receipt.", &genhighbay.ProposeChangePayload{
		ChangeID: "effective-choice-review", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	oldID := fixtureReviewID(t, cp, proposal.ChangeID, proposal.RequestRevision)
	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: proposal.ChangeID, ReviewedRevision: proposal.RequestRevision, ReviewID: oldID,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	_, err = cp.SubmitDesignReview(skeptic, report)
	require.NoError(t, err)
	answer := &genhighbay.AnswerDecisionsPayload{
		ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "notify", Answer: genhighbay.NewDecisionChoiceSelectedOption("On-call responder"),
		}},
	}
	_, err = cp.AnswerDecisions(user, answer)
	require.NoError(t, err)
	assignment, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	work, ok := assignment.Work.AsReviewOwed()
	require.True(t, ok)
	require.Equal(t, proposal.RequestRevision, work.ReviewedRevision)
	require.NotEqual(t, oldID, work.ReviewID)
	_, err = cp.SubmitDesignReview(skeptic, report)
	require.ErrorContains(t, err, "does not name the assigned review")
	_, err = cp.AnswerDecisions(user, answer)
	require.NoError(t, err)
	require.Equal(t, work.ReviewID, fixtureReviewID(t, cp, proposal.ChangeID, proposal.RequestRevision))

	overview, err := cp.GetDesignOverview(skeptic, &genhighbay.GetDesignOverviewPayload{
		ChangeID: &proposal.ChangeID, RequestRevision: &proposal.RequestRevision, ReviewID: &work.ReviewID,
	})
	require.NoError(t, err)
	index := slices.IndexFunc(overview.Evidence, func(reference *genhighbay.DesignEvidenceReference) bool {
		return reference.Kind == "decision_answers"
	})
	require.NotEqual(t, -1, index)
	item, err := cp.ReadDesignDetail(skeptic, &genhighbay.DesignEvidenceQuery{
		Target: genhighbay.NewStudioSourceTargetRevision(&genhighbay.StudioSourceRevision{
			ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
		}),
		ReviewID: &work.ReviewID,
		Selection: genhighbay.NewDesignEvidenceSelectionItem(&genhighbay.DesignEvidenceItem{
			Kind: "decision_answers", Reference: overview.Evidence[index].Reference,
		}),
	})
	require.NoError(t, err)
	content, ok := item.Detail.AsItem()
	require.True(t, ok)
	require.Contains(t, content.Text, commitment)
	require.NoError(t, cp.Close())

	reopened := pageControlPlane(t, opts)
	nextEval := baseStudioSystemEval()
	nextEval.Decisions = nil
	nextOp := seedStudioRefreshOp(t, reopened, studioOwner, strings.Repeat("b", 32), "second", nextEval)
	_, err = proposeWithBriefFixture(t, reopened, guide, "Record an alert acknowledgement.", &genhighbay.ProposeChangePayload{
		ChangeID: "another-review", StoryRefreshOpID: &nextOp, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	afterRestart, err := reopened.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	firstAfterRestart, ok := afterRestart.Work.AsReviewOwed()
	require.True(t, ok)
	require.Equal(t, work.ReviewID, firstAfterRestart.ReviewID, "a later proposal must not jump the saved review after restart")
	require.Equal(t, 1, firstAfterRestart.RemainingOwed)
}

// TestDefectRepairUsesAcceptedReviewOccurrence checks that a new review after
// an effective choice rechecks the defect even when the request revision is
// unchanged. Once adopted, the repair survives a later unrelated edit.
func TestDefectRepairUsesAcceptedReviewOccurrence(t *testing.T) {
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
	guide, skeptic, user := asCaller(studioOwner, CallerGuide), asCaller(studioOwner, CallerSkeptic), asCaller(studioOwner, CallerUser)
	eval := baseStudioSystemEval()
	eval.Decisions = []*genhighbay.StudioDecision{{
		Key: "notify", FlowKey: eval.Flows[0].Key, Prompt: "Who receives the receipt?",
		Options: []*genhighbay.StudioDecisionOption{
			{Label: "On-call responder", Commitment: new("Send a receipt to the on-call responder."), NoStructuralChange: true},
			{Label: "All responders", Commitment: new("Send a receipt to all responders."), NoStructuralChange: true},
		},
	}}
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("a", 32), "choice", eval)
	proposal, err := proposeWithBriefFixture(t, cp, guide, "Send a rollback receipt.", &genhighbay.ProposeChangePayload{
		ChangeID: "effective-choice-defect", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	_, err = submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: proposal.ChangeID, ReviewedRevision: proposal.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "commander", Kind: "defect", Title: "The rollback receipt can be lost",
			SkepticView: "A retry can drop the receipt before it reaches the operator.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	choose := func(label genhighbay.DecisionChoiceBranchSelectedOption) *genhighbay.SkepticRecheckOwed {
		t.Helper()
		_, err := cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
			ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
			Answers: []*genhighbay.DecisionSubmission{{
				DecisionKey: "notify", Answer: genhighbay.NewDecisionChoiceSelectedOption(label),
			}},
		})
		require.NoError(t, err)
		assignment, err := cp.GetSkepticAssignment(skeptic)
		require.NoError(t, err)
		work, ok := assignment.Work.AsRecheckOwed()
		require.True(t, ok)
		require.Equal(t, proposal.RequestRevision, work.ReviewedRevision)
		require.Len(t, work.DefectIds, 1)
		return work
	}
	submit := func(work *genhighbay.SkepticRecheckOwed, outcome genhighbay.SkepticRecheckOutcome) error {
		t.Helper()
		_, err := cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
			ChangeID: work.ChangeID, ReviewedRevision: work.ReviewedRevision, ReviewID: work.ReviewID,
			Findings: []*genhighbay.ReportedSkepticFinding{},
			Rechecks: []*genhighbay.ReportedSkepticRecheck{{
				FindingID: work.DefectIds[0], Outcome: outcome, Observation: "Checked receipt delivery after retry.",
			}},
		})
		return err
	}
	first := choose("On-call responder")
	require.NoError(t, submit(first, "passed"))
	firstSaved := loadMetadataRecord(t, cp, proposal.ChangeID)
	require.True(t, firstSaved.hasPassedDefectRecheck(firstSaved.latest(), first.DefectIds[0]))
	reopened := choose("All responders")
	require.NotEqual(t, first.ReviewID, reopened.ReviewID)
	require.Equal(t, first.DefectIds, reopened.DefectIds)
	_, err = cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: reopened.ChangeID, ReviewedRevision: reopened.ReviewedRevision, ReviewID: reopened.ReviewID,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.ErrorContains(t, err, "needs 1 defect recheck results")
	require.NoError(t, submit(reopened, "failed"))
	failed := loadMetadataRecord(t, cp, proposal.ChangeID)
	require.False(t, failed.hasPassedDefectRecheck(failed.latest(), first.DefectIds[0]))
	confirm := &genhighbay.ConfirmIntentPayload{
		ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
		Examples: proposal.Examples, Answers: map[string]string{},
	}
	_, err = cp.ConfirmIntent(user, confirm)
	require.ErrorContains(t, err, "The Architect needs to fix")
	require.ErrorContains(t, err, "The Skeptic then rechecks it before Agreement.")

	repaired := choose("On-call responder")
	require.NoError(t, submit(repaired, "passed"))
	agreed, err := cp.ConfirmIntent(user, confirm)
	require.NoError(t, err)
	read, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	require.Len(t, read.SkepticFindings, 1)
	require.False(t, openDefect(read.SkepticFindings[0]))
	checks := read.SkepticFindings[0].Rechecks
	require.NotEmpty(t, checks)
	require.Equal(t, &repaired.ReviewID, checks[len(checks)-1].ReviewID)
	saved := loadMetadataRecord(t, cp, agreed.ChangeID)
	require.False(t, architectOwesCardWork([]storedChangeCard{saved}), "the adopted repair owes no Architect work")
	next, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		RevisionNote: "Clarify the receipt request.", Analysis: studioCP1RevisionAnalysis(agreed.Examples),
	})
	require.NoError(t, err)
	require.NotNil(t, next.ProposedRevision)
	assignment, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	fresh, ok := assignment.Work.AsReviewOwed()
	require.True(t, ok, "the already adopted repair remains valid while the unrelated proposal is reviewed")
	require.Equal(t, next.ProposedRevision.RequestRevision, fresh.ReviewedRevision)
	snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &agreed.ChangeID, RequestRevision: &fresh.ReviewedRevision,
	})
	require.NoError(t, err)
	require.Len(t, snapshot.SkepticFindings, 1)
	require.False(t, openDefect(snapshot.SkepticFindings[0]))
}

// TestReopeningLegacyProposalRequiresAProvedReview keeps its findings while
// scheduling a fresh inspection when its old receipt lacked a review identity.
func TestReopeningLegacyProposalRequiresAProvedReview(t *testing.T) {
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t), Team: &TeamBinding{
		Owner: studioOwner, Service: &teamServiceFixture{},
	}}
	cp := pageControlPlane(t, opts)
	guide, skeptic, user := asCaller(studioOwner, CallerGuide), asCaller(studioOwner, CallerSkeptic), asCaller(studioOwner, CallerUser)
	eval := baseStudioSystemEval()
	eval.Decisions = nil
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("a", 32), "legacy", eval)
	proposal, err := proposeWithBriefFixture(t, cp, guide, "Require approval for rollback.", &genhighbay.ProposeChangePayload{
		ChangeID: "legacy-reviewed-proposal", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	_, err = submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: proposal.ChangeID, ReviewedRevision: proposal.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "commander", Kind: "reviewed", Title: "Approval gates rollback", SkepticView: "Checked for an approval gate.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	legacy := loadMetadataRecord(t, cp, proposal.ChangeID)
	require.NotEmpty(t, legacy.skepticPass.ReportDigest)
	legacy.skepticPass.ReviewID = ""
	cp.mu.Lock()
	err = cp.cards.saveAt(legacy, legacy.savedAt)
	cp.mu.Unlock()
	require.NoError(t, err)
	require.NoError(t, cp.Close())

	reopened := pageControlPlane(t, opts)
	recovered := loadMetadataRecord(t, reopened, proposal.ChangeID)
	require.Equal(t, legacy.savedAt, recovered.savedAt)
	require.Equal(t, legacy.skepticFindings, recovered.skepticFindings)
	require.NotEmpty(t, recovered.skepticPass.ReviewID)
	require.Empty(t, recovered.skepticPass.ReportDigest)
	_, err = reopened.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision, Answers: map[string]string{}, Examples: proposal.Examples,
	})
	require.ErrorContains(t, err, "still needs a Skeptic review")
}

// TestChangedStudioExampleReachesBuildThroughReview exercises the owner-facing
// refusal and the supported route to a revised, reviewed agreement.
func TestChangedStudioExampleReachesBuildThroughReview(t *testing.T) {
	t.Parallel()
	repo, _, cp := newStudioBuildHarness(t)
	guide, skeptic, user := asCaller(studioOwner, CallerGuide), asCaller(studioOwner, CallerSkeptic), asCaller(studioOwner, CallerUser)
	readDraftForTest(t, cp)
	files := studioTwoServiceModule(t)
	writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), files)
	refresh := mustRefreshStory(t, cp, guide)
	analysis := studioCP1Analysis()
	analysis.Summary = "Record each ping separately."
	analysis.Examples[0].Scenario = "Two requests reach Alpha"
	analysis.Examples[0].InputSummary = "Two pings at the same time"
	analysis.Examples[0].ExpectedOutcome = "Alpha responds to each ping."
	first, err := proposeWithBriefFixture(t, cp, guide, "Record both requests when pings overlap.", &genhighbay.ProposeChangePayload{
		ChangeID: "review-changed-ping-example", StoryRefreshOpID: refresh.OpID, Analysis: analysis,
	})
	require.NoError(t, err)
	report := func(proposal *genhighbay.ChangeCard) {
		t.Helper()
		_, err := submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
			ChangeID: proposal.ChangeID, ReviewedRevision: proposal.RequestRevision,
			Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
		})
		require.NoError(t, err)
	}
	report(first)
	const expected = "Alpha responds to each ping and records both requests independently."
	changed := *first.Examples[0]
	changed.ExpectedOutcome = expected
	confirmation := &genhighbay.ConfirmIntentPayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision,
		Answers: map[string]string{}, Examples: []*genhighbay.AcceptanceExample{&changed},
	}
	_, err = cp.ConfirmIntent(user, confirmation)
	require.ErrorContains(t, err, "Request a design change")
	stillOffered, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: first.ChangeID})
	require.NoError(t, err)
	require.Equal(t, first.RequestRevision, stillOffered.RequestRevision)
	require.Equal(t, first.Examples, stillOffered.Examples)

	update, err := cp.SubmitDesignChangeRequest(user, &genhighbay.SubmitDesignChangeRequestPayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision,
		Text: expected, IdempotencyKey: "record-both-pings",
		Subject: &genhighbay.DesignChangeSubject{Target: genhighbay.NewDesignChangeTargetScope(&genhighbay.DesignChangeScope{})},
	})
	require.NoError(t, err)
	assigned, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: first.ChangeID})
	require.NoError(t, err)
	edits, ok := assigned.Work.AsApplying()
	require.True(t, ok)
	require.Equal(t, update.UpdateID, edits.UpdateID)
	const doc = "docs/design/alpha.md"
	writeWorkspaceFiles(t, edits.InputDirectory, map[string]string{doc: files[doc] + "\n" + expected + "\n"})
	refreshInput := &genhighbay.RefreshDesignUpdatePayload{
		ChangeID: first.ChangeID, UpdateID: edits.UpdateID, RequestRevision: edits.RequestRevision,
	}
	_, err = cp.RefreshDesignUpdate(guide, refreshInput)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	checked, err := cp.RefreshDesignUpdate(guide, refreshInput)
	require.NoError(t, err)
	require.Equal(t, storyRefreshStateSucceeded, checked.State)
	newAnalysis := studioCP1RevisionAnalysis(first.Examples)
	newAnalysis.Summary = "Record overlapping pings independently."
	newAnalysis.Examples[0].ExpectedOutcome = expected
	second, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision, Prompt: first.Prompt,
		RevisionNote: newAnalysis.Summary, DesignUpdateID: &edits.UpdateID, StoryRefreshOpID: checked.OpID,
		Analysis: newAnalysis,
	})
	require.NoError(t, err)
	confirmation.RequestRevision, confirmation.Examples = second.RequestRevision, second.Examples
	_, err = cp.ConfirmIntent(user, confirmation)
	require.ErrorContains(t, err, "still needs a Skeptic review")
	report(second)
	agreed, err := cp.ConfirmIntent(user, confirmation)
	require.NoError(t, err)
	_, err = addSingleAgreement(cp, user, &genhighbay.BuildAgreement{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision})
	require.NoError(t, err)
	build, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	started, ok := build.Build.AsStarted()
	require.True(t, ok)
	require.Len(t, started.Examples, 1)
	require.Equal(t, expected, started.Examples[0].ExpectedOutcome)
}

// TestWaivedReviewReceiptSurvivesASecondWaiver verifies that a new review needs
// its archived evidence and a replay needs its saved receipt and current work.
func TestWaivedReviewReceiptSurvivesASecondWaiver(t *testing.T) {
	cp, first, agreed := agreementBeforeReviewFixture(t, studioOwner)
	guide, skeptic, user := asCaller(studioOwner, CallerGuide), asCaller(studioOwner, CallerSkeptic), asCaller(studioOwner, CallerUser)
	firstReviewID := fixtureReviewID(t, cp, first.ChangeID, first.RequestRevision)
	changed := baseStudioSystemEval()
	changed.Decisions = nil
	changed.Areas[0].Title = "Rollback Alert Intake"
	step := changed.Flows[0].Steps[0]
	step.RequiresConfirmation = !step.RequiresConfirmation
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("d", 32), "second", changed)
	updated, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		RevisionNote: "Move the approval check to the alert.", StoryRefreshOpID: &op,
		Analysis: studioCP1RevisionAnalysis(agreed.Examples),
	})
	require.NoError(t, err)
	require.NotNil(t, updated.ProposedRevision)
	second := updated.ProposedRevision
	secondReviewID := fixtureReviewID(t, cp, updated.ChangeID, second.RequestRevision)
	require.NotEqual(t, firstReviewID, secondReviewID)
	newAgreement, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: updated.ChangeID, RequestRevision: second.RequestRevision, Answers: map[string]string{},
		Examples: second.Examples, WaiveSkeptic: true, WaiveReviewID: &secondReviewID,
	})
	require.NoError(t, err)

	overview, err := cp.GetDesignOverview(skeptic, &genhighbay.GetDesignOverviewPayload{
		ChangeID: &first.ChangeID, RequestRevision: &first.RequestRevision, ReviewID: &firstReviewID,
	})
	require.NoError(t, err)
	require.Equal(t, firstReviewID, *overview.ReviewID)
	require.Equal(t, first.RequestRevision, *overview.RequestRevision)
	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: first.ChangeID, ReviewedRevision: first.RequestRevision, ReviewID: firstReviewID,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	record := loadMetadataRecord(t, cp, first.ChangeID)
	archived := record.waivedReviewHistory[string(firstReviewID)]
	require.NotNil(t, archived.Evidence)
	require.NotNil(t, record.earlyAgreementReview.Evidence)
	detail := archived.Evidence.Evaluation.Detail.Digest
	require.NotEqual(t, record.earlyAgreementReview.Evidence.Evaluation.Detail.Digest, detail)
	detailPath := filepath.Join(cp.cards.dir, cardEvidenceDirectory, detail+".json")
	require.NoError(t, os.Rename(detailPath, detailPath+".saved"))
	require.NoError(t, cp.cards.checkCurrentEvidence(record))
	_, err = cp.SubmitDesignReview(skeptic, report)
	require.ErrorIs(t, err, os.ErrNotExist)
	stillPending := loadMetadataRecord(t, cp, first.ChangeID).waivedReviewHistory[string(firstReviewID)]
	require.Empty(t, stillPending.ReportDigest)
	require.NoError(t, os.Rename(detailPath+".saved", detailPath))

	result, err := cp.SubmitDesignReview(skeptic, report)
	require.NoError(t, err)
	stillOwed, ok := result.Work.AsEarlyAgreementOwed()
	require.True(t, ok)
	require.Equal(t, secondReviewID, stillOwed.ReviewID)
	accepted := loadMetadataRecord(t, cp, first.ChangeID)
	require.NotEmpty(t, accepted.waivedReviewHistory[string(firstReviewID)].ReportDigest)
	require.NoError(t, os.Rename(detailPath, detailPath+".saved"))

	opts := Options{CardsDir: cp.cards.dir, WorkspaceDir: cp.currentWorkspaceDir(), Team: &TeamBinding{
		Owner: studioOwner, Service: &teamServiceFixture{},
	}}
	require.NoError(t, cp.Close())
	reopened := pageControlPlane(t, opts)
	replayed, err := reopened.SubmitDesignReview(skeptic, report)
	require.NoError(t, err)
	require.Equal(t, result.Work, replayed.Work)
	current, err := reopened.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	require.Equal(t, result.Work, current.Work)
	stored, err := reopened.GetChange(user, &genhighbay.GetChangePayload{ChangeID: newAgreement.ChangeID})
	require.NoError(t, err)
	require.False(t, stored.EarlyAgreementReview.Reported)
	conflict := *report
	conflict.Findings = []*genhighbay.ReportedSkepticFinding{{
		TargetKey: "commander", Kind: "reviewed", Title: "Approval is required", SkepticView: "Checked the approval rule.",
	}}
	_, err = reopened.SubmitDesignReview(skeptic, &conflict)
	assertRefused(t, err, "conflict")
	require.ErrorContains(t, err, "a different report was already accepted for the waived review")
	require.Equal(t, accepted.savedAt, loadMetadataRecord(t, reopened, first.ChangeID).savedAt)
}

// TestWaivedReviewReadsItsOwnBaseline covers two waived occurrences that
// share the same content digest and have different saved comparisons.
func TestWaivedReviewReadsItsOwnBaseline(t *testing.T) {
	cp, proposal, agreed := agreementBeforeReviewFixture(t, studioOwner)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	record := loadMetadataRecord(t, cp, agreed.ChangeID)
	freeze := func(commit, id string) savedEarlyAgreementReview {
		t.Helper()
		base := record.revisionInForce()
		card := *base.card
		card.RequestRevision = proposal.RequestRevision
		base.card = &card
		base.skepticPass.ReviewID = id
		comparison := studioBaseline{
			comparedWith: "base_commit", projectCommit: commit, evaluation: baseStudioSystemEval(),
		}
		waived, err := cp.cards.waiveSkepticReview(base, comparison, agreed.RequestRevision)
		require.NoError(t, err)
		return waived
	}
	first := freeze(strings.Repeat("a", 40), record.earlyAgreementReview.ReviewID)
	second := freeze(strings.Repeat("b", 40), newSkepticPass(2).ReviewID)
	record.earlyAgreementReview = second
	record.waivedReviewHistory = map[string]savedEarlyAgreementReview{first.ReviewID: first}
	cp.mu.Lock()
	err := cp.cards.save(record)
	cp.mu.Unlock()
	require.NoError(t, err)

	for _, waiver := range []savedEarlyAgreementReview{first, second} {
		actual, err := cp.GetDesignOverview(skeptic, &genhighbay.GetDesignOverviewPayload{
			ChangeID: &agreed.ChangeID, RequestRevision: &proposal.RequestRevision,
			ReviewID: new(genhighbay.ReviewID(waiver.ReviewID)),
		})
		require.NoError(t, err)
		require.NotNil(t, actual.BaseCommit)
		require.Equal(t, waiver.Evidence.BaselineCommit, string(*actual.BaseCommit))
	}

	const findingTitle = "Queued rollbacks can reuse an expired approval"
	outcome, err := cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: agreed.ChangeID, ReviewedRevision: first.ProposalRevision, ReviewID: genhighbay.ReviewID(first.ReviewID),
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "commander", Kind: "defect", Title: findingTitle,
			SkepticView: "The receiver checks approval expiry before it queues the rollback.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	owed, ok := outcome.Work.AsEarlyAgreementOwed()
	require.True(t, ok)
	require.Equal(t, second.ReviewID, string(owed.ReviewID))

	user := asCaller(studioOwner, CallerUser)
	snapshot := &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &agreed.ChangeID, RequestRevision: &agreed.RequestRevision,
	}
	view, err := cp.GetStudioSnapshot(user, snapshot)
	require.NoError(t, err)
	require.Len(t, view.SkepticFindings, 1)
	require.Equal(t, findingTitle, view.SkepticFindings[0].Title)

	// A repeated Agreement can already carry the rechecked finding in its
	// own design. The archived report still contains the original observation.
	record = loadMetadataRecord(t, cp, agreed.ChangeID)
	carried := cloneSingleSkepticFinding(view.SkepticFindings[0])
	accepted := genhighbay.ReviewID(newSkepticPass(3).ReviewID)
	report := &genhighbay.SubmitDesignReviewPayload{Rechecks: []*genhighbay.ReportedSkepticRecheck{{
		FindingID: carried.ID, Outcome: "passed", Observation: "The receiver checks approval expiry before starting the rollback.",
	}}}
	digest, err := skepticReviewDigest(report)
	require.NoError(t, err)
	record.skepticPass = savedSkepticPass{ReviewID: string(accepted), DraftSeq: 3, ReportDigest: digest}
	carried.Rechecks = []*genhighbay.SkepticRecheck{{
		ReviewedRevision: agreed.RequestRevision, ReviewID: &accepted, Outcome: report.Rechecks[0].Outcome,
		Observation: report.Rechecks[0].Observation,
	}}
	record.skepticFindings = []*genhighbay.SkepticFinding{carried}
	saveMetadataRecord(t, cp, record)

	view, err = cp.GetStudioSnapshot(user, snapshot)
	require.NoError(t, err)
	require.Len(t, view.SkepticFindings, 1)
	require.Equal(t, carried.Rechecks, view.SkepticFindings[0].Rechecks)
}

// TestReviewReuseRequiresTheSameAuthoredDesign covers an actual authored
// Story link and a later commitment change with the same Flow structure.
func TestReviewReuseRequiresTheSameAuthoredDesign(t *testing.T) {
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
	guide, skeptic := asCaller(studioOwner, CallerGuide), asCaller(studioOwner, CallerSkeptic)
	const sourcePath = "design/stories/incidents.go"
	const source = `package stories

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Incident response", func() {
	Flow("auto_triage_and_rollback", "Correlate alerts", func() {
		Decision("notify", "Who gets a rollback receipt?", func() {
			Option("Notify responders", func() {
				Commitment("Send the receipt to responders.")
				NoStructuralChange()
			})
			DraftOption("Explore team routing")
		})
	})
})
`
	seed := func(digit, text, findingID, commitment string) string {
		t.Helper()
		eval := baseStudioSystemEval()
		eval.DesignDeps = map[string]string{storyDSLModule: "v1.0.0#h1:saved-story-fixture"}
		decision := &genhighbay.StudioDecision{
			Key: "notify", FlowKey: eval.Flows[0].Key, Prompt: "Who gets a rollback receipt?",
			Options: []*genhighbay.StudioDecisionOption{
				{Label: "Notify responders", Commitment: &commitment, NoStructuralChange: true},
				{Label: "Explore team routing", Draft: true},
			},
		}
		if findingID != "" {
			decision.AddressesFindingID = &findingID
		}
		eval.Decisions = []*genhighbay.StudioDecision{decision}
		return seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat(digit, 32), digit, eval, map[string]string{sourcePath: text})
	}
	const original = "Send the receipt to responders."
	op := seed("a", source, "", original)
	first, err := proposeWithBriefFixture(t, cp, guide, "Send a rollback receipt.", &genhighbay.ProposeChangePayload{
		ChangeID: "review-after-finding-link", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	review := fixtureReviewID(t, cp, first.ChangeID, first.RequestRevision)
	_, err = cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: first.ChangeID, ReviewedRevision: first.RequestRevision, ReviewID: review,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "commander", Kind: "needs_decision", Title: "Choose who receives the receipt",
			SkepticView: "The person needs to authorize who sees the rollback outcome.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	findings := savedSkepticFindings(t, cp, skeptic, first.ChangeID, "")
	require.Len(t, findings, 1)

	revise := func(prior *genhighbay.ChangeCard, note string, refreshed *string) *genhighbay.ChangeCard {
		t.Helper()
		analysis := studioCP1RevisionAnalysis(prior.Examples)
		analysis.Summary = note
		next, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: prior.ChangeID, RequestRevision: prior.RequestRevision, Prompt: prior.Prompt,
			RevisionNote: note, StoryRefreshOpID: refreshed, Analysis: analysis,
		})
		require.NoError(t, err)
		return next
	}
	summary := revise(first, "Describe the receipt more clearly", nil)
	require.Equal(t, review, fixtureReviewID(t, cp, summary.ChangeID, summary.RequestRevision))
	findingsID := findings[0].ID
	linkedSource := strings.Replace(source, "\t\t\tOption(", "\t\t\tAddressesFinding(\""+findingsID+"\")\n\t\t\tOption(", 1)
	linkedOp := seed("b", linkedSource, findingsID, original)
	linked := revise(summary, "Link the existing Decision to the finding", &linkedOp)
	require.Equal(t, review, fixtureReviewID(t, cp, linked.ChangeID, linked.RequestRevision))
	const replacement = "Publish the receipt to all staff."
	changedSource := strings.Replace(linkedSource, original, replacement, 1)
	changedOp := seed("c", changedSource, findingsID, replacement)
	changed := revise(linked, "Change who receives the receipt", &changedOp)
	require.NotEqual(t, review, fixtureReviewID(t, cp, changed.ChangeID, changed.RequestRevision))
}

// TestReviewOfDeclinedProposalCannotCompleteItsReturn covers an identical
// revision and draft sequence offered again by a reopened server.
func TestReviewOfDeclinedProposalCannotCompleteItsReturn(t *testing.T) {
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t),
		Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}},
	}
	cp := pageControlPlane(t, opts)
	guide, skeptic, user := asCaller(studioOwner, CallerGuide), asCaller(studioOwner, CallerSkeptic), asCaller(studioOwner, CallerUser)
	eval := baseStudioSystemEval()
	eval.Decisions = nil
	seed := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("a", 32), "original", eval)
	first, err := proposeWithBriefFixture(t, cp, guide, "Require approval for rollback.", &genhighbay.ProposeChangePayload{
		ChangeID: "review-after-reopen", StoryRefreshOpID: &seed, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	_, err = submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: first.ChangeID, ReviewedRevision: first.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	agreed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision, Answers: first.Answers, Examples: first.Examples,
	})
	require.NoError(t, err)

	proposeAgain := func(server *ControlPlane, opDigit string) *genhighbay.ProposedRevision {
		t.Helper()
		changed := baseStudioSystemEval()
		changed.Decisions = nil
		step := changed.Flows[0].Steps[0]
		step.RequiresConfirmation = !step.RequiresConfirmation
		op := seedStudioRefreshOp(t, server, studioOwner, strings.Repeat(opDigit, 32), "changed", changed)
		card, err := server.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
			RevisionNote: "Move the approval check to the alert.", StoryRefreshOpID: &op,
			Analysis: studioCP1RevisionAnalysis(agreed.Examples),
		})
		require.NoError(t, err)
		require.NotNil(t, card.ProposedRevision)
		return card.ProposedRevision
	}
	firstOffer := proposeAgain(cp, "b")
	firstWake, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, firstWake.Unread)
	firstWork, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	firstReview, ok := firstWork.Work.AsReviewOwed()
	require.True(t, ok)
	_, err = cp.DeclineRevision(user, &genhighbay.DeclineRevisionPayload{
		ChangeID: agreed.ChangeID, RequestRevision: firstOffer.RequestRevision,
	})
	require.NoError(t, err)
	require.NoError(t, cp.Close())

	reopened := pageControlPlane(t, opts)
	secondOffer := proposeAgain(reopened, "c")
	require.Equal(t, firstOffer.RequestRevision, secondOffer.RequestRevision)
	secondWake, err := reopened.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, secondWake.Unread)
	require.NotEqual(t, firstWake.Unread, secondWake.Unread)
	secondWork, err := reopened.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	secondReview, ok := secondWork.Work.AsReviewOwed()
	require.True(t, ok)
	require.NotEqual(t, firstReview.ReviewID, secondReview.ReviewID)
	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: agreed.ChangeID, ReviewedRevision: firstOffer.RequestRevision, ReviewID: firstReview.ReviewID,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	confirm := &genhighbay.ConfirmIntentPayload{
		ChangeID: agreed.ChangeID, RequestRevision: secondOffer.RequestRevision,
		Answers: map[string]string{}, Examples: secondOffer.Examples,
	}
	_, err = reopened.SubmitDesignReview(skeptic, report)
	require.ErrorContains(t, err, "no longer on offer for the submitted review")
	outcome, err := reopened.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	require.Equal(t, secondWork.Work, outcome.Work)
	_, err = reopened.ConfirmIntent(user, confirm)
	require.ErrorContains(t, err, "still needs a Skeptic review")
	confirm.WaiveSkeptic, confirm.WaiveReviewID = true, &firstReview.ReviewID
	_, err = reopened.ConfirmIntent(user, confirm)
	require.ErrorContains(t, err, "does not match the proposal's current review")
	confirm.WaiveSkeptic, confirm.WaiveReviewID = false, nil
	report.ReviewID = secondReview.ReviewID
	_, err = reopened.SubmitDesignReview(skeptic, report)
	require.NoError(t, err)
	_, err = reopened.ConfirmIntent(user, confirm)
	require.NoError(t, err)
}
