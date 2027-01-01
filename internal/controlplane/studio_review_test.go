// This file exercises the saved independent review through proposal revisions.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
)

// savedSkepticFindings reads the Skeptic findings saved on one revision of
// a change (the latest when revision is empty) through the studio snapshot,
// for tests whose submit call returns the next work outcome instead of the
// recorded findings.
func savedSkepticFindings(
	t *testing.T, cp *ControlPlane, caller context.Context, changeID, revision string,
) []*genhighbay.SkepticFinding {
	t.Helper()
	payload := &genhighbay.GetStudioSnapshotPayload{ChangeID: &changeID}
	if revision != "" {
		payload.RequestRevision = &revision
	}
	snap, err := cp.GetStudioSnapshot(caller, payload)
	require.NoError(t, err)
	return snap.SkepticFindings
}

// holdCurrentSkepticDetail makes the next assignment's detail unreadable
// without changing the card's authoritative report receipt.
func holdCurrentSkepticDetail(t *testing.T, cp *ControlPlane, record storedChangeCard) func() {
	t.Helper()
	ref := record.latest().evaluation.ref
	require.NotNil(t, ref)
	path := filepath.Join(cp.cards.dir, cardEvidenceDirectory, ref.Detail.Digest+".json")
	held := path + ".held"
	require.NoError(t, os.Rename(path, held))
	return func() {
		t.Helper()
		require.NoError(t, os.Rename(held, path))
	}
}

// TestSkepticDefectRecheckBindsCurrentProposal proves the design owner keeps
// the original finding and every accepted result as the Architect makes
// document-only repairs.
func TestSkepticDefectRecheckBindsCurrentProposal(t *testing.T) {
	t.Parallel()

	cp := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}},
	})
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	user := asCaller(studioOwner, CallerUser)
	design := baseStudioSystemEval()
	design.Decisions = nil

	// Only the authored document will change between repairs. The evaluated
	// service contracts and flow are the same on every revision.
	refresh := func(id, doc string) string {
		t.Helper()
		return seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat(id, 32), id, design, map[string]string{
			"docs/design/commander.md": doc,
		})
	}
	op := refresh("1", "# Approval\nA late response can approve the rollback.\n")
	card, err := proposeWithBriefFixture(t, cp, guide, "An approval must expire before a rollback can run late.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-defect-recheck",
		StoryRefreshOpID: &op,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	review := &genhighbay.SubmitDesignReviewPayload{
		ChangeID:         card.ChangeID,
		ReviewedRevision: card.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{
			{
				TargetKey:   "commander",
				Kind:        "defect",
				Title:       "A late response can approve a rollback",
				SkepticView: "An approval delivered after expiry still reaches the deploy controller.",
			},
			{
				TargetKey:   "intake",
				Kind:        "dissent",
				Title:       "Consider keeping the event summary longer",
				SkepticView: "A longer summary could help incident responders revisit old alerts.",
			},
		},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	filed, err := submitDesignReviewFixture(t, cp, skeptic, review)
	require.NoError(t, err)
	savedFindings := savedSkepticFindings(t, cp, user, card.ChangeID, "")
	require.Len(t, savedFindings, 2)
	defect, dissent := savedFindings[0], savedFindings[1]
	replayed, err := submitDesignReviewFixture(t, cp, skeptic, review)
	require.NoError(t, err)
	assert.Equal(t, filed.Work, replayed.Work)

	reply := &genhighbay.RecordDissentResponsePayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		FindingID:       dissent.ID,
		Reason:          "Responders already have the full history in their incident record.",
	}
	kept, err := cp.RecordDissentResponse(guide, reply)
	require.NoError(t, err)
	require.NotNil(t, kept.KeptAsDesigned)
	assert.Equal(t, reply.Reason, kept.KeptAsDesigned.Reason)
	assert.Equal(t, dissent.SkepticView, kept.SkepticView)
	reply.FindingID = defect.ID
	_, err = cp.RecordDissentResponse(guide, reply)
	require.ErrorContains(t, err, "is not a dissent")

	agree := func(proposal *genhighbay.ChangeCard, waive bool) error {
		t.Helper()
		_, err := confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
			ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
			Answers: map[string]string{}, Examples: proposal.Examples, WaiveSkeptic: waive,
		})
		return err
	}
	architectNext := "The Architect needs to fix"
	require.ErrorContains(t, agree(card, true), architectNext)
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, workspace.Waiting, "the Architect owns the repair")
	require.Len(t, workspace.Designing, 1)
	assert.Equal(t, card.ChangeID, workspace.Designing[0].ChangeID, "the user can still open the proposal")

	// The Architect cannot turn an open defect into a choice for the person.
	linked := *design
	linked.Decisions = []*genhighbay.StudioDecision{{
		Key: "keep_late_approval", FlowKey: "auto_triage_and_rollback",
		Prompt: "Should a late approval still run the rollback?", AddressesFindingID: &defect.ID,
	}}
	invalid := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("2", 32), "invalid-link", &linked)
	_, err = cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Ask the person to accept the failure", StoryRefreshOpID: &invalid,
		Analysis: studioCP1RevisionAnalysis(card.Examples),
	})
	require.ErrorContains(t, err, "only needs_decision findings accept a user answer")

	revise := func(prior *genhighbay.ChangeCard, op *string, summary string) *genhighbay.ChangeCard {
		t.Helper()
		analysis := studioCP1RevisionAnalysis(prior.Examples)
		analysis.Summary = summary
		saved, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: prior.ChangeID, RequestRevision: prior.RequestRevision, Prompt: prior.Prompt,
			RevisionNote: summary, StoryRefreshOpID: op, Analysis: analysis,
		}))
		require.NoError(t, err)
		return saved
	}
	firstOp := refresh("3", "# Approval\nCheck expiry when an approval is received.\n")
	first := revise(card, &firstOp, "Check expiry on receipt")
	assigned, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, assigned.Unread, 2)
	require.True(t, assigned.SkepticHasWork)
	assert.Equal(t, "skeptic", assigned.Unread[1].Role)
	latest := revise(first, nil, "Reject expired approvals at the receiver")
	require.NotEqual(t, first.RequestRevision, latest.RequestRevision)
	sameWork, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Equal(t, assigned.Unread, sameWork.Unread)
	snap, err := cp.GetStudioSnapshot(skeptic, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, []string{defect.ID}, snap.DefectsToRecheck)
	assert.Equal(t, &latest.RequestRevision, snap.RequestRevision)
	require.NotNil(t, snap.Agreement)
	require.Len(t, snap.Agreement.Blockers, 1)
	assert.Equal(t, "defect", snap.Agreement.Blockers[0].Kind)
	assert.Equal(t, &defect.ID, snap.Agreement.Blockers[0].TargetKey)
	assert.Contains(t, snap.Agreement.Blockers[0].Message, "The Skeptic needs to recheck")
	require.ErrorContains(t, agree(latest, true), "The Skeptic needs to recheck")

	recheck := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: card.ChangeID, ReviewedRevision: first.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{{
			FindingID: defect.ID, Outcome: "passed", Observation: "The old receiver rejected it.",
		}},
	}
	_, err = submitDesignReviewFixture(t, cp, skeptic, recheck)
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName())
	recheck.ReviewedRevision = latest.RequestRevision
	recheck.Rechecks[0].Outcome = "failed"
	recheck.Rechecks[0].Observation = "A queued request still runs if it expires after receipt."
	_, err = submitDesignReviewFixture(t, cp, skeptic, recheck)
	require.NoError(t, err)
	require.Len(t, savedSkepticFindings(t, cp, user, card.ChangeID, "")[0].Rechecks, 1)
	require.ErrorContains(t, agree(latest, true), architectNext)

	secondOp := refresh("4", "# Approval\nCheck expiry again before sending the deploy command.\n")
	fixed := revise(latest, &secondOp, "Reject expired approvals before sending the command")
	again, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, again.Unread, 2)
	assert.NotEqual(t, sameWork.Unread[1].Generation, again.Unread[1].Generation)
	recheck.ReviewedRevision = fixed.RequestRevision
	recheck.ReviewID = fixtureReviewID(t, cp, card.ChangeID, fixed.RequestRevision)
	recheck.Rechecks[0].Outcome = "passed"
	recheck.Rechecks[0].Observation = "The command is skipped when the queued request expires."
	passed, err := submitDesignReviewFixture(t, cp, skeptic, recheck)
	require.NoError(t, err)
	passedFindings := savedSkepticFindings(t, cp, user, card.ChangeID, "")
	require.Len(t, passedFindings, 2)
	require.Len(t, passedFindings[0].Rechecks, 2)
	assert.Equal(t, defect.ID, passedFindings[0].ID)
	assert.Equal(t, defect.SkepticView, passedFindings[0].SkepticView)
	assert.Equal(t, card.RequestRevision, passedFindings[0].ReviewedRevision)
	assert.Equal(t, latest.RequestRevision, passedFindings[0].Rechecks[0].ReviewedRevision)
	assert.Equal(t, fixed.RequestRevision, passedFindings[0].Rechecks[1].ReviewedRevision)
	assert.Equal(t, kept.KeptAsDesigned, passedFindings[1].KeptAsDesigned)
	replayed, err = submitDesignReviewFixture(t, cp, skeptic, recheck)
	require.NoError(t, err)
	assert.Equal(t, passed.Work, replayed.Work)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, workspace.Waiting, 1)
	ready, ok := workspace.Waiting[0].Request.AsProposal()
	require.True(t, ok)
	assert.Equal(t, fixed.RequestRevision, ready.RequestRevision)
	require.NoError(t, agree(fixed, false))
}

// TestSkepticReopensReviewWhenProposalContentReturns ensures a restored
// proposal wakes a new pass even when its content hash was reviewed before.
func TestSkepticReopensReviewWhenProposalContentReturns(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	safe := baseStudioSystemEval()
	safe.Decisions = nil
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("a", 32), "safe", safe)
	original, err := proposeWithBriefFixture(t, cp, guide, "Require approval for rollback.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-restore-design",
		StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	work := func() AssignmentGeneration {
		t.Helper()
		assigned, err := cp.assignmentGenerations(t.Context())
		require.NoError(t, err)
		require.True(t, assigned.SkepticHasWork)
		for _, item := range assigned.Unread {
			if item.Role == "skeptic" {
				return item
			}
		}
		t.Fatal("the supervisor received no Skeptic assignment")
		return AssignmentGeneration{}
	}
	first := work()
	originalReview := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: original.ChangeID, ReviewedRevision: original.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "commander", Kind: "reviewed", Title: "Approval gates rollback",
			SkepticView: "The design checks for a current approval before rollback.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	_, err = submitDesignReviewFixture(t, cp, skeptic, originalReview)
	require.NoError(t, err)

	revise := func(prior *genhighbay.ChangeCard, op, note string) *genhighbay.ChangeCard {
		t.Helper()
		analysis := studioCP1RevisionAnalysis(prior.Examples)
		analysis.Summary = original.Summary
		saved, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: prior.ChangeID, RequestRevision: prior.RequestRevision, Prompt: prior.Prompt,
			RevisionNote: note, StoryRefreshOpID: &op, Analysis: analysis,
		}))
		require.NoError(t, err)
		return saved
	}
	unsafe := baseStudioSystemEval()
	unsafe.Decisions = nil
	unsafe.ModelJSON = `{"name":"Incident Platform","version":"2"}`
	step := unsafe.Flows[0].Steps[0]
	step.RequiresConfirmation = !step.RequiresConfirmation
	changedOp := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("b", 32), "changed", unsafe)
	changed := revise(original, changedOp, "Change the approval check")
	require.NotEqual(t, original.RequestRevision, changed.RequestRevision)
	assert.NotEqual(t, first.Generation, work().Generation)
	defectReport := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: changed.ChangeID, ReviewedRevision: changed.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "commander", Kind: "defect", Title: "A rollback can bypass approval",
			SkepticView: "The new path can start rollback before checking approval.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	// The earlier report has a receipt even if the distinct current design
	// cannot supply the next assignment. The current review still needs it.
	before := loadMetadataRecord(t, cp, original.ChangeID)
	archived := before.designHistory[original.RequestRevision].Revision
	require.NotNil(t, archived)
	require.NotEmpty(t, archived.SkepticPass.ReportDigest)
	require.NotNil(t, archived.Evaluation)
	current := before.latest()
	require.NotNil(t, current.evaluation.ref)
	require.NotEqual(t, archived.Evaluation.Detail, current.evaluation.ref.Detail)
	cardPath := cp.cards.path(original.ChangeID)
	raw, err := os.ReadFile(cardPath)
	require.NoError(t, err)
	restoreDetail := holdCurrentSkepticDetail(t, cp, before)
	_, err = cp.SubmitDesignReview(skeptic, originalReview)
	assertRefusalSays(t, err, "unavailable", "This exact design review was already accepted.")
	different := *originalReview
	different.Findings = []*genhighbay.ReportedSkepticFinding{}
	_, err = cp.SubmitDesignReview(skeptic, &different)
	assertRefused(t, err, "conflict")
	_, err = cp.SubmitDesignReview(asCaller("other-owner@example.com", CallerSkeptic), originalReview)
	assertRefused(t, err, "forbidden")
	_, err = submitDesignReviewFixture(t, cp, skeptic, defectReport)
	assert.Error(t, err, "a new review still needs the current design evidence")
	after, err := os.ReadFile(cardPath)
	require.NoError(t, err)
	assert.Equal(t, raw, after)
	restoreDetail()
	retry, err := cp.SubmitDesignReview(skeptic, originalReview)
	require.NoError(t, err)
	owed, ok := retry.Work.AsReviewOwed()
	require.True(t, ok)
	assert.Equal(t, changed.RequestRevision, owed.ReviewedRevision)
	assert.Equal(t, before.savedAt, loadMetadataRecord(t, cp, original.ChangeID).savedAt)

	_, err = submitDesignReviewFixture(t, cp, skeptic, defectReport)
	require.NoError(t, err)
	filedFindings := savedSkepticFindings(t, cp, skeptic, original.ChangeID, "")
	require.Len(t, filedFindings, 2)

	restoredOp := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("c", 32), "safe", safe)
	restored := revise(changed, restoredOp, "Restore the earlier approval check")
	require.Equal(t, original.RequestRevision, restored.RequestRevision)
	assert.NotEqual(t, first.Generation, work().Generation, "the supervisor must announce another review")
	replayed, err := submitDesignReviewFixture(t, cp, skeptic, originalReview)
	require.NoError(t, err)
	stillOwed, ok := replayed.Work.AsRecheckOwed()
	require.True(t, ok)
	require.Equal(t, []string{filedFindings[1].ID}, stillOwed.DefectIds)

	recheck := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: restored.ChangeID, ReviewedRevision: restored.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{{
			FindingID: filedFindings[1].ID, Outcome: "passed",
			Observation: "The restored path checks approval before starting rollback.",
		}},
	}
	repaired, err := submitDesignReviewFixture(t, cp, skeptic, recheck)
	require.NoError(t, err)
	repairedFindings := savedSkepticFindings(t, cp, skeptic, original.ChangeID, "")
	require.Len(t, repairedFindings, 2)
	assert.Equal(t, filedFindings[0], repairedFindings[0])
	replay, err := submitDesignReviewFixture(t, cp, skeptic, recheck)
	require.NoError(t, err)
	assert.Equal(t, repaired.Work, replay.Work)
}

// TestSkepticLateReviewRetryRetainsOriginalEvidence covers a report that first
// reaches the server after a newer proposal was saved.
func TestSkepticLateReviewRetryRetainsOriginalEvidence(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	user := asCaller(studioOwner, CallerUser)
	design := baseStudioSystemEval()
	design.Decisions = nil
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("a", 32), "approval", design)
	first, err := proposeWithBriefFixture(t, cp, guide, "Review the rollback approval boundary.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-late-observation",
		StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	revised := studioCP1RevisionAnalysis(first.Examples)
	revised.Summary = "Require approval before sending the rollback request."
	newer, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision, Prompt: first.Prompt,
		RevisionNote: revised.Summary, Analysis: revised,
	}))
	require.NoError(t, err)
	require.NotEqual(t, first.RequestRevision, newer.RequestRevision)

	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: first.ChangeID, ReviewedRevision: first.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "commander", Kind: "reviewed", Title: "Rollback checks the user's approval",
			SkepticView: "The controller checks approval before sending the rollback request.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	saved, err := submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	savedFindings := savedSkepticFindings(t, cp, user, first.ChangeID, "")
	require.Len(t, savedFindings, 1)
	assert.Equal(t, first.RequestRevision, savedFindings[0].ReviewedRevision)
	_, noWork := saved.Work.AsNoWork()
	require.True(t, noWork, "the report completes the same review after a summary edit")
	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	retry, err := submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	assert.Equal(t, saved, retry, "a late retry must not append new findings")

	report.Findings[0].SkepticView = "A different observation of the same target."
	_, err = submitDesignReviewFixture(t, cp, skeptic, report)
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName())
	after, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, before.Version, after.Version, "replays must not change the observable record")
}

// TestSkepticReplaysTheSameReportAfterSummaryEdit proves that a proposal can
// retain its completed pass when the person sees a revised summary.
func TestSkepticReplaysTheSameReportAfterSummaryEdit(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	user := asCaller(studioOwner, CallerUser)
	design := baseStudioSystemEval()
	design.Decisions = nil
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("a", 32), "approval", design)
	first, err := proposeWithBriefFixture(t, cp, guide, "Require approval before rollback.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-summarized-review",
		StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: first.ChangeID, ReviewedRevision: first.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: "commander", Kind: "reviewed", Title: "Approval gates rollback",
			SkepticView: "The design checks for a current approval before rollback.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	_, err = submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	require.Len(t, savedSkepticFindings(t, cp, user, first.ChangeID, first.RequestRevision), 1)

	revised := studioCP1RevisionAnalysis(first.Examples)
	revised.Summary = "Check for approval before sending a rollback request."
	newer, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision, Prompt: first.Prompt,
		RevisionNote: revised.Summary, Analysis: revised,
	}))
	require.NoError(t, err)
	require.NotEqual(t, first.RequestRevision, newer.RequestRevision)
	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	report.ReviewedRevision = newer.RequestRevision
	retry, err := submitDesignReviewFixture(t, cp, skeptic, report)
	require.NoError(t, err)
	_, isNoWork := retry.Work.AsNoWork()
	assert.True(t, isNoWork, "the retained pass covers the newer revision")
	assert.Equal(t, first.RequestRevision, savedSkepticFindings(t, cp, user, first.ChangeID, "")[0].ReviewedRevision)
	after, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, before.Version, after.Version)
}
