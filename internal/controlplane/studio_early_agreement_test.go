// These tests bind review evidence to the proposal behind an agreed build.
package controlplane

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestConfirmIntentRequiresAnExplicitReviewWaiver verifies both waiver fields
// must name the same owner action before any Agreement is saved.
func TestConfirmIntentRequiresAnExplicitReviewWaiver(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
	guide, skeptic, user := asCaller(studioOwner, CallerGuide), asCaller(studioOwner, CallerSkeptic), asCaller(studioOwner, CallerUser)
	design := baseStudioSystemEval()
	design.Decisions = nil
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("a", 32), "approval", design)
	card, err := proposeWithBriefFixture(t, cp, guide, "Require approval before rollback.", &genhighbay.ProposeChangePayload{
		ChangeID: "explicit-review-waiver", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	id := fixtureReviewID(t, cp, card.ChangeID, card.RequestRevision)
	mismatch := genhighbay.ReviewID("review_bbbbbbbbbbbbbbbbbbbbbbbbbb")
	refuse := func(proposal *genhighbay.ChangeCard, waive bool, review *genhighbay.ReviewID, code, message string) {
		t.Helper()
		before := savedFile(t, cp, proposal.ChangeID)
		_, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision, Examples: proposal.Examples,
			Answers: map[string]string{}, WaiveSkeptic: waive, WaiveReviewID: review,
		})
		assertRefused(t, err, code)
		require.ErrorContains(t, err, message)
		require.Equal(t, before, savedFile(t, cp, proposal.ChangeID))
	}
	refuse(card, true, nil, "conflict", "requested waiver does not match")
	refuse(card, true, &mismatch, "conflict", "requested waiver does not match")
	refuse(card, false, &id, "unprocessable", "waive_review_id requires an explicit waiver")

	_, err = cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: card.ChangeID, ReviewedRevision: card.RequestRevision, ReviewID: id,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	refuse(card, true, nil, "unprocessable", "Skeptic review already finished")
	refuse(card, false, &id, "unprocessable", "waive_review_id requires an explicit waiver")
	refuse(card, false, &mismatch, "unprocessable", "waive_review_id requires an explicit waiver")
	agreed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples,
	})
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, agreed.Status)
	assert.Nil(t, agreed.EarlyAgreementReview)

	legacy := saveProposedCardFixture(t, cp, studioOwner, "legacy-waiver", "Define retry behavior.", studioCP1Analysis())
	refuse(legacy, true, &id, "unprocessable", "only to System Studio revisions")
	refuse(legacy, false, &id, "unprocessable", "waive_review_id requires an explicit waiver")
	confirmedLegacy, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: legacy.ChangeID, RequestRevision: legacy.RequestRevision,
		Answers: map[string]string{}, Examples: legacy.Examples,
	})
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, confirmedLegacy.Status)
	assert.Nil(t, confirmedLegacy.EarlyAgreementReview)

	_, waived := waiveStudioAgreementFixture(t, cp, studioOwner)
	require.NotNil(t, waived.EarlyAgreementReview)
	assert.Equal(t, skepticStatusWaivedWhileRunning, derefStr(waived.SkepticStatus))
}

// TestEarlyAgreementVerdictKeepsTheLateFinding proves a different proposal
// can carry a defect without owning the original build's verdict evidence.
func TestEarlyAgreementVerdictKeepsTheLateFinding(t *testing.T) {
	t.Parallel()
	cp, proposal, agreed := agreementBeforeReviewFixture(t, studioOwner)
	user := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	start := time.Now().UTC()
	held := heldBuild{
		file: buildFile{
			ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
			StartedAt: start, Number: 1,
		},
		inForce: true,
	}
	taking := genhighbay.NewBuildDispositionPassed(&genhighbay.BuildPassed{RunID: "passing-build"})
	verdict := func() *genhighbay.WorkspaceVerdict {
		t.Helper()
		held.record = loadMetadataRecord(t, cp, agreed.ChangeID)
		view, err := startedBuild(held, taking)
		require.NoError(t, err)
		view.EarlyAgreementReview = held.record.agreementEarlyReview(view.RequestRevision)
		overview := &genhighbay.WorkspaceOverview{}
		open := &genhighbay.OpenBuildSummary{
			ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, StartedAt: view.StartedAt,
		}
		target, _ := viewsBuildTargetFixture(open.ChangeID, open.RequestRevision, agreed.Summary, "main")
		addWorkspaceBuild(overview, agreed.Summary, open, &projectChanges{held: view, target: target})
		require.Len(t, overview.Waiting, 1)
		result, ok := overview.Waiting[0].Request.AsVerdict()
		require.True(t, ok)
		require.NotNil(t, result.EarlyAgreementReview)
		assert.Equal(t, view.EarlyAgreementReview, result.EarlyAgreementReview)
		assert.Equal(t, proposal.RequestRevision, result.EarlyAgreementReview.ProposalRevision)
		assert.Equal(t, agreed.RequestRevision, result.RequestRevision)
		assert.Equal(t, "passing-build", result.RunID)
		return result
	}
	pending := verdict()
	assert.False(t, pending.EarlyAgreementReview.Reported)
	assert.Empty(t, pending.EarlyAgreementReview.LateFindings)
	owed, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.True(t, owed.SkepticHasWork)
	require.Len(t, owed.Unread, 1)

	revised := studioCP1RevisionAnalysis(agreed.Examples)
	revised.Summary = "Describe the approval and rollback in one step."
	newer, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		RevisionNote: revised.Summary, Analysis: revised,
	})
	require.NoError(t, err)
	require.NotNil(t, newer.ProposedRevision)
	require.NotEqual(t, proposal.RequestRevision, newer.ProposedRevision.RequestRevision)
	withNewerProposal, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Contains(t, withNewerProposal.Unread, owed.Unread[0])

	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: proposal.ChangeID, ReviewedRevision: proposal.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "commander", Kind: "defect", Title: "Approval can expire while rollback is queued",
			SkepticView: "The receiver checks expiry on receipt and then queues the command.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	late, err := submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	_, recheckOwed := late.Work.AsRecheckOwed()
	assert.True(t, recheckOwed, "the newer proposal still owes its own review and the new defect needs a recheck")
	work, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, work.Unread, 2, "the Architect learns about the repair and the Skeptic still owes a review")
	assert.Equal(t, NoticeSkepticFollowup, work.Unread[0].NoticeKind)
	after := verdict()
	assert.True(t, after.EarlyAgreementReview.Reported)
	savedFindings := after.EarlyAgreementReview.LateFindings
	require.Len(t, savedFindings, 1)

	_, err = cp.DeclineRevision(user, &genhighbay.DeclineRevisionPayload{
		ChangeID: agreed.ChangeID, RequestRevision: newer.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	assert.Equal(t, after, verdict(), "declining the replacement preserves this verdict")
	read, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, agreed.RequestRevision, read.RequestRevision)
	assert.Equal(t, savedFindings, read.SkepticFindings)
	studio, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &agreed.ChangeID, RequestRevision: &agreed.RequestRevision,
	})
	require.NoError(t, err)
	assert.Equal(t, savedFindings, studio.SkepticFindings)
	replayed, err := submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	_, noWork := replayed.Work.AsNoWork()
	assert.True(t, noWork, "declining the successor ends its separate review")
	assert.Equal(t, after, verdict())
	replacement, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		RevisionNote: revised.Summary, Analysis: revised,
	})
	require.NoError(t, err)
	require.NotNil(t, replacement.ProposedRevision)
	require.Len(t, replacement.ProposedRevision.SkepticFindings, 1)
	assert.Equal(t, savedFindings[0].ID, replacement.ProposedRevision.SkepticFindings[0].ID)

}

// TestEarlyAgreementReviewStaysOffAReplacementAgreement checks that a
// superseded waiver is offered while its Agreement is set aside. After
// Restore releases it, an already-assigned review remains submittable and
// readable with its earlier Agreement and build.
func TestEarlyAgreementReviewStaysOffAReplacementAgreement(t *testing.T) {
	t.Parallel()
	cp, proposal, agreed := agreementBeforeReviewFixture(t, studioOwner)
	firstReviewID := fixtureReviewID(t, cp, proposal.ChangeID, proposal.RequestRevision)
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	user := asCaller(studioOwner, CallerUser)
	aside := &genhighbay.BuildAgreement{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision}
	_, err := cp.SetAsideChange(user, &genhighbay.SetAsideChangePayload{
		Agreement: aside,
		From:      genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	require.NoError(t, err)
	design := baseStudioSystemEval()
	design.Decisions = nil
	design.Flows[0].Steps[1].Summary = "The mitigation service checks approval again before dispatching the queued rollback."
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("b", 32), "dispatch", design)
	analysis := studioCP1RevisionAnalysis(agreed.Examples)
	analysis.Summary = "Check approvals again immediately before dispatch."
	next, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		StoryRefreshOpID: &op, RevisionNote: analysis.Summary, Analysis: analysis,
	})
	require.NoError(t, err)
	require.NotNil(t, next.ProposedRevision)
	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: agreed.ChangeID, ReviewedRevision: next.ProposedRevision.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	_, err = submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	replacement, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: agreed.ChangeID, RequestRevision: next.ProposedRevision.RequestRevision,
		Examples: next.ProposedRevision.Examples, Answers: map[string]string{},
	})
	require.NoError(t, err)
	require.NotEqual(t, agreed.RequestRevision, replacement.RequestRevision)
	assert.Nil(t, replacement.EarlyAgreementReview)

	assignment, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	waiver, ok := assignment.Work.AsEarlyAgreementOwed()
	require.True(t, ok)
	assert.Equal(t, proposal.RequestRevision, waiver.ProposalRevision)
	assert.Equal(t, firstReviewID, waiver.ReviewID)
	_, err = cp.RestoreSetAsideChange(user, aside)
	require.NoError(t, err)
	generations, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, generations.SkepticHasWork)
	var resumed atomic.Int32
	team := &teamServiceFixture{ensureSkeptic: func(context.Context) error {
		resumed.Add(1)
		return nil
	}}
	opts := Options{CardsDir: cp.cards.dir, WorkspaceDir: cp.currentWorkspaceDir(), Team: &TeamBinding{
		Owner: studioOwner, Service: team,
	}}
	require.NoError(t, cp.Close())
	cp = pageControlPlane(t, opts)
	cp.assignmentWait = time.Second
	assignment, err = cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.SkepticWorkKindNoWork, assignment.Work.Kind())

	// The late report describes the old flow. The replacement can carry it
	// for the Architect to investigate, while the waiver stays with the old Build.
	report.ReviewedRevision = proposal.RequestRevision
	report.ReviewID = firstReviewID
	report.Findings = []*genhighbay.ReportedSkepticFinding{{
		TargetKey: design.Flows[0].Key, Kind: "defect", Title: "Queued approval might expire",
		SkepticView: "The earlier design checked before queueing and did not check again before dispatch.",
	}}
	late, err := submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.SkepticWorkKindNoWork, late.Work.Kind())
	replay, err := submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	assert.Equal(t, late.Work.Kind(), replay.Work.Kind())
	different := *report
	different.Findings = []*genhighbay.ReportedSkepticFinding{}
	_, err = cp.SubmitDesignReview(skeptic, &different)
	assertRefused(t, err, "conflict")
	current, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: replacement.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, replacement.RequestRevision, current.RequestRevision)
	assert.Nil(t, current.EarlyAgreementReview)
	require.Len(t, current.SkepticFindings, 1)
	assert.True(t, current.SkepticFindings[0].StaleTarget)
	assert.Equal(t, proposal.RequestRevision, current.SkepticFindings[0].ReviewedRevision)

	require.NoError(t, initCommittedFixtureGit(cp.currentWorkspaceDir()))
	record := loadMetadataRecord(t, cp, replacement.ChangeID)
	file := buildFile{
		ChangeID: replacement.ChangeID, RequestRevision: replacement.RequestRevision, StartedAt: time.Now(),
		Roles: buildRolesBuilderAndTestWriter, Number: 1,
	}
	readBuild := func() *genhighbay.StartedBuild {
		t.Helper()
		view, _, err := cp.changeBuild(user, record, file, true, false)
		require.NoError(t, err)
		started, ok := view.Build.AsStarted()
		require.True(t, ok)
		return started
	}
	view := readBuild()
	require.True(t, view.InForce)
	assert.Nil(t, view.EarlyAgreementReview)
	assert.Empty(t, record.unresolvedAgreementDefects(record.revisionInForce()))

	file.RequestRevision = agreed.RequestRevision
	old := readBuild()
	assert.False(t, old.InForce)
	require.NotNil(t, old.EarlyAgreementReview)
	assert.Equal(t, proposal.RequestRevision, old.EarlyAgreementReview.ProposalRevision)
	assert.Equal(t, current.SkepticFindings[0].ID, old.EarlyAgreementReview.LateFindings[0].ID)
	require.NoError(t, cp.Close())
	assert.Zero(t, resumed.Load(), "reopening did not relaunch the released review")
}

// TestEarlyAgreementEmptyReviewReportsCompletion proves an accepted empty
// report has a receipt and can never be replaced by a different report.
func TestEarlyAgreementEmptyReviewReportsCompletion(t *testing.T) {
	t.Parallel()
	cp, proposal, agreed := agreementBeforeReviewFixture(t, studioOwner)
	user := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	analysis := studioCP1RevisionAnalysis(agreed.Examples)
	analysis.Summary = proposal.Summary
	newer, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		RevisionNote: "Keep the same design.", Analysis: analysis,
	})
	require.NoError(t, err)
	require.NotNil(t, newer.ProposedRevision)
	require.Equal(t, proposal.RequestRevision, newer.ProposedRevision.RequestRevision)
	_, err = cp.DeclineRevision(user, &genhighbay.DeclineRevisionPayload{
		ChangeID: agreed.ChangeID, RequestRevision: newer.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: proposal.ChangeID, ReviewedRevision: proposal.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	saved, err := submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	_, savedNoWork := saved.Work.AsNoWork()
	assert.True(t, savedNoWork, "the declined successor leaves no further Skeptic work")
	record := loadMetadataRecord(t, cp, agreed.ChangeID)
	receipt := record.agreementEarlyReview(agreed.RequestRevision)
	require.NotNil(t, receipt)
	assert.True(t, receipt.Reported)
	assert.Empty(t, receipt.LateFindings)

	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	retry, err := submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	assert.Equal(t, saved, retry)
	report.Findings = []*genhighbay.ReportedSkepticFinding{{
		TargetKey: "commander", Kind: "reviewed", Title: "Approval checked", SkepticView: "Approval was checked.",
	}}
	_, err = submitDesignReviewFixture(t, cp, skeptic, report)
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName())
	after, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, before.Version, after.Version)
}

// TestSkepticCompletesWaivedReviewBeforeReplacement follows a Skeptic that
// starts after agreement and directs the Architect to a newly reported defect.
func TestSkepticCompletesWaivedReviewBeforeReplacement(t *testing.T) {
	t.Parallel()
	cp, proposal, agreed := agreementBeforeReviewFixture(t, studioOwner)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	work, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.True(t, work.SkepticHasWork)
	require.Len(t, work.Unread, 1)
	assert.Equal(t, "skeptic", work.Unread[0].Role)

	current, err := cp.GetChange(skeptic, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	require.Nil(t, current.ProposedRevision)
	early := current.EarlyAgreementReview
	require.NotNil(t, early)
	require.False(t, early.Reported)
	require.Equal(t, proposal.RequestRevision, early.ProposalRevision)
	snapshot, err := cp.GetStudioSnapshot(skeptic, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &agreed.ChangeID, RequestRevision: &early.ProposalRevision,
	})
	require.NoError(t, err)
	require.Equal(t, &proposal.RequestRevision, snapshot.RequestRevision)
	assert.Equal(t, "confirmed", snapshot.SubjectKind)

	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: agreed.ChangeID, ReviewedRevision: agreed.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "commander", Kind: "defect", Title: "Queued rollback can outlast approval",
			SkepticView: "The receiver needs to check approval before dispatching the command.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	_, err = submitDesignReviewFixture(t, cp, skeptic, report)
	require.ErrorContains(t, err, early.ProposalRevision)
	report.ReviewedRevision = *snapshot.RequestRevision
	_, err = submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	after, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, after.SkepticHasWork)
	require.Len(t, after.Unread, 1)
	assert.Equal(t, "guide", after.Unread[0].Role)
	assert.Equal(t, NoticeSkepticFollowup, after.Unread[0].NoticeKind)
	assert.Equal(t, agreed.ChangeID, after.Unread[0].ChangeID)
}

// TestLateReviewOfSupersededProposalReachesNextDraft proves a delayed report
// about an unaccepted proposal can inform a later revision.
func TestLateReviewOfSupersededProposalReachesNextDraft(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	user := asCaller(studioOwner, CallerUser)
	design := baseStudioSystemEval()
	design.Decisions = nil
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("a", 32), "approval", design)
	first, err := proposeWithBriefFixture(t, cp, guide, "Require approval before rollback.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-superseded-review",
		StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	firstReview := fixtureReviewID(t, cp, first.ChangeID, first.RequestRevision)
	revised := studioCP1RevisionAnalysis(first.Examples)
	revised.Summary = "Check approval before sending the rollback command."
	revisedDesign := baseStudioSystemEval()
	revisedDesign.Decisions = nil
	target := revisedDesign.Areas[1]
	target.Description = new("The mitigation service queues and dispatches approved rollbacks.")
	revisedOp := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("b", 32), "approval", revisedDesign)
	second, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision, Prompt: first.Prompt,
		StoryRefreshOpID: &revisedOp, RevisionNote: revised.Summary, Analysis: revised,
	})
	require.NoError(t, err)
	require.NotEqual(t, first.RequestRevision, second.RequestRevision)
	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: first.ChangeID, ReviewedRevision: second.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	_, err = submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	agreed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: second.ChangeID, RequestRevision: second.RequestRevision,
		Answers: map[string]string{}, Examples: second.Examples,
	})
	require.NoError(t, err)
	require.Nil(t, agreed.EarlyAgreementReview)

	report.ReviewedRevision = first.RequestRevision
	report.ReviewID = firstReview
	report.Findings = []*genhighbay.ReportedSkepticFinding{{
		TargetKey: target.Key, Kind: "defect", Title: "A queued rollback needs a fresh approval check",
		SkepticView: "Approval can expire before the queued rollback is sent.",
	}}
	delayed, err := submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	_, delayedNoWork := delayed.Work.AsNoWork()
	assert.True(t, delayedNoWork, "a recheck requires a proposal")
	current, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	assert.Nil(t, current.EarlyAgreementReview)
	require.Len(t, current.SkepticFindings, 1)
	finding := current.SkepticFindings[0]
	assert.True(t, finding.StaleTarget)
	assert.Equal(t, first.RequestRevision, finding.ReviewedRevision)

	next, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		RevisionNote: "Consider the earlier question about queued rollback.", Analysis: revised,
	})
	require.NoError(t, err)
	require.NotNil(t, next.ProposedRevision)
	require.Len(t, next.ProposedRevision.SkepticFindings, 1)
	assert.Equal(t, finding, next.ProposedRevision.SkepticFindings[0])
	check, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	recheck, owed := check.Work.AsRecheckOwed()
	require.True(t, owed)
	require.Equal(t, []string{finding.ID}, recheck.DefectIds)
	_, err = cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: recheck.ChangeID, ReviewedRevision: recheck.ReviewedRevision, ReviewID: recheck.ReviewID,
		Findings: []*genhighbay.ReportedSkepticFinding{},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{{
			FindingID: finding.ID, Outcome: "passed", Observation: "The queued command checks approval again before dispatch.",
		}},
	})
	require.NoError(t, err)
	declined, err := cp.DeclineRevision(user, &genhighbay.DeclineRevisionPayload{
		ChangeID: agreed.ChangeID, RequestRevision: next.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	assert.Equal(t, agreed.RequestRevision, declined.RequestRevision)
	require.Len(t, declined.SkepticFindings, 1)
	assert.Equal(t, finding, declined.SkepticFindings[0])
	notices, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	var repair []AssignmentGeneration
	for _, notice := range notices.Unread {
		if notice.Role == "guide" && notice.NoticeKind == NoticeSkepticFollowup && notice.ChangeID == agreed.ChangeID {
			repair = append(repair, notice)
		}
	}
	require.Len(t, repair, 1, "declining the repair proposal leaves the earlier defect owed once")

	replayed, err := cp.SubmitDesignReview(skeptic, report)
	require.NoError(t, err)
	_, stillNoRecheck := replayed.Work.AsNoWork()
	assert.True(t, stillNoRecheck, "a replay creates no recheck before the Architect proposes")
}

// TestReopeningLegacyWaiverKeepsItsAcceptedReport verifies that assigning an
// identity at startup preserves the waived proposal and its accepted findings.
func TestReopeningLegacyWaiverKeepsItsAcceptedReport(t *testing.T) {
	t.Parallel()
	cp, proposal, agreed := agreementBeforeReviewFixture(t, studioOwner)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: proposal.ChangeID, ReviewedRevision: proposal.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "commander", Kind: "defect", Title: "Queued rollback can reuse expired approval",
			SkepticView: "The receiver checks approval expiry before it queues the rollback.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	_, err := submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	record := loadMetadataRecord(t, cp, agreed.ChangeID)
	legacy := record.earlyAgreementReview
	legacy.ReviewID, legacy.AgreedRevision, legacy.DraftSeq, legacy.Evidence = "", "", 0, nil
	record.earlyAgreementReview = legacy
	saveMetadataRecord(t, cp, record)

	opts := Options{CardsDir: cp.cards.dir, WorkspaceDir: cp.currentWorkspaceDir(), Team: &TeamBinding{
		Owner: studioOwner, Service: &teamServiceFixture{},
	}}
	require.NoError(t, cp.Close())
	reopened := pageControlPlane(t, opts)
	recovered := loadMetadataRecord(t, reopened, agreed.ChangeID).earlyAgreementReview
	require.NotEmpty(t, recovered.ReviewID)
	assert.Equal(t, agreed.RequestRevision, recovered.AgreedRevision)
	assert.Equal(t, proposal.RequestRevision, recovered.ProposalRevision)
	assert.Equal(t, legacy.ReportDigest, recovered.ReportDigest)
	assert.Equal(t, legacy.Findings, recovered.Findings)

	report.ReviewID = genhighbay.ReviewID(recovered.ReviewID)
	_, err = reopened.SubmitDesignReview(skeptic, report)
	require.NoError(t, err)
}

// agreementBeforeReviewFixture saves a complete proposal and accepts it while
// its independent review is still pending.
func agreementBeforeReviewFixture(
	t *testing.T, owner string,
) (*ControlPlane, *genhighbay.ChangeCard, *genhighbay.ChangeCard) {
	t.Helper()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: owner, Service: &teamServiceFixture{}}})
	proposal, agreed := waiveStudioAgreementFixture(t, cp, owner)
	return cp, proposal, agreed
}

// waiveStudioAgreementFixture adopts a Studio proposal while its assigned
// Skeptic review is still pending in the caller's project.
func waiveStudioAgreementFixture(
	t *testing.T, cp *ControlPlane, owner string,
) (*genhighbay.ChangeCard, *genhighbay.ChangeCard) {
	t.Helper()
	guide := asCaller(owner, CallerGuide)
	user := asCaller(owner, CallerUser)
	design := baseStudioSystemEval()
	design.Decisions = nil
	op := seedStudioRefreshOp(t, cp, owner, strings.Repeat("a", 32), "approval", design)
	proposal, err := proposeWithBriefFixture(t, cp, guide, "Require an unexpired rollback approval.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-early-agreement",
		StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	agreed, err := confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
		ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
		Answers: map[string]string{}, Examples: proposal.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	require.NotEqual(t, proposal.RequestRevision, agreed.RequestRevision)
	require.NotNil(t, agreed.EarlyAgreementReview)
	assert.Equal(t, proposal.RequestRevision, agreed.EarlyAgreementReview.ProposalRevision)
	return proposal, agreed
}
