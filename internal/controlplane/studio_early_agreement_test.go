// These tests bind review evidence to the proposal behind an agreed build.
package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttpclient "github.com/goadesign/highbay/gen/http/highbay/client"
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

// TestEarlyAgreementReviewStaysOffAReplacementAgreement checks that setting
// aside the Agreement in force still allows its review. Once a new Agreement
// replaces it, reopening skips the older waiver even with its row still set
// aside. The earlier review remains submittable and readable by its exact ID.
func TestEarlyAgreementReviewStaysOffAReplacementAgreement(t *testing.T) {
	t.Parallel()
	cp, proposal, agreed := agreementBeforeReviewFixture(t, studioOwner)
	firstReviewID := fixtureReviewID(t, cp, proposal.ChangeID, proposal.RequestRevision)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	user := asCaller(studioOwner, CallerUser)
	aside := &genhighbay.BuildAgreement{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision}
	_, err := cp.SetAsideChange(user, &genhighbay.SetAsideChangePayload{
		Agreement: aside,
		From:      genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	require.NoError(t, err)
	placed, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.BuildAgreement{aside}, placed.SetAsideAgreements)
	assignment, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	waiver, ok := assignment.Work.AsEarlyAgreementOwed()
	require.True(t, ok)
	assert.Equal(t, proposal.RequestRevision, waiver.ProposalRevision)
	assert.Equal(t, firstReviewID, waiver.ReviewID)
	replacement := replaceWaivedAgreementFixture(t, cp, agreed)
	assert.Nil(t, replacement.EarlyAgreementReview)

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
	placed, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.BuildAgreement{aside}, placed.SetAsideAgreements)
	assignment, err = cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.SkepticWorkKindNoWork, assignment.Work.Kind())
	err = cp.RestoreSetAsideChange(user, aside)
	require.NoError(t, err)
	restored, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, restored.SetAsideAgreements)

	// The late report describes the old flow. The replacement can carry it
	// for the Architect to investigate, while the waiver stays with the old Build.
	report := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: agreed.ChangeID, ReviewedRevision: proposal.RequestRevision, ReviewID: firstReviewID,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey: baseStudioSystemEval().Flows[0].Key, Kind: "defect", Title: "Queued approval might expire",
			SkepticView: "The earlier design checked before queueing and did not check again before dispatch.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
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
		view, _, err := cp.changeBuild(user, record, file, true, false, testerCheckReading{})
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

// TestSupersededSkepticReviewEndsAtObservedLanding uses an actual Git landing
// to release an archived waiver before the owner records the merge.
func TestSupersededSkepticReviewEndsAtObservedLanding(t *testing.T) {
	t.Parallel()
	f, proposal, reviewID := buildWithSupersededWaiverFixture(t)
	cp := f.cp
	owner := cp.team.Owner
	skeptic := asCaller(owner, CallerSkeptic)
	cp.assignmentWait = time.Second
	f.writeReport(t, passingReport)

	assignment, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	waiver, ok := assignment.Work.AsEarlyAgreementOwed()
	require.True(t, ok)
	assert.Equal(t, reviewID, waiver.ReviewID)
	assert.Equal(t, proposal.RequestRevision, waiver.ProposalRevision)
	before, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, before.SkepticHasWork)

	productionBuildGit(t, f.repo, "merge", "--ff-only", f.payload.CandidateCommit)
	workspace, err := cp.GetWorkspace(f.ctx)
	require.NoError(t, err)
	assert.Nil(t, workspace.OpenBuild)
	require.Len(t, workspace.Merged, 1)
	assert.Equal(t, f.payload.RunID, workspace.Merged[0].RunID)
	assert.Nil(t, workspace.Merged[0].Landing)
	after, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, after.SkepticHasWork)
	subject, found, err := cp.oldestOwedSkepticChange(skeptic)
	require.NoError(t, err)
	assert.False(t, found)
	assert.Empty(t, subject)

	var resumed atomic.Int32
	team := &teamServiceFixture{ensureSkeptic: func(context.Context) error {
		resumed.Add(1)
		return nil
	}}
	opts := Options{
		CardsDir: cp.cards.dir, WorkspaceDir: f.repo, Verification: cp.verifier.(storedVerification).cfg,
		Team: &TeamBinding{Owner: owner, Service: team},
	}
	require.NoError(t, cp.Close())
	reopened := pageControlPlane(t, opts)
	reopened.assignmentWait = time.Second
	assignment, err = reopened.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.SkepticWorkKindNoWork, assignment.Work.Kind())
	assert.Equal(t, f.build.StartedAt, mustOpenBuildFile(t, reopened).StartedAt, "observing a landing does not record it")
	require.NoError(t, reopened.Close())
	assert.Zero(t, resumed.Load())
}

// TestSkepticReportWaitsForReadableNextAssignment verifies an unrelated
// historical waiver cannot cause a report to be published behind an error.
// An accepted replay still identifies its saved receipt during the outage.
func TestSkepticReportWaitsForReadableNextAssignment(t *testing.T) {
	t.Parallel()
	f, _, _ := buildWithSupersededWaiverFixture(t)
	cp := f.cp
	owner := cp.team.Owner
	skeptic := asCaller(owner, CallerSkeptic)
	principal, _ := PrincipalFromContext(skeptic)
	buildPath := filepath.Join(cp.cards.dir, openBuildRecordFile)
	validBuild, err := os.ReadFile(buildPath)
	require.NoError(t, err)
	handler := NewHTTPHandler(cp, fixtureCredentials(map[string]Principal{"reviewer": principal}))
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	serve := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer reviewer")
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}

	for _, tc := range []struct {
		name, opID string
		waive      bool
	}{
		{name: "proposal", opID: strings.Repeat("c", 32)},
		{name: "waived Agreement", opID: strings.Repeat("d", 32), waive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const prompt = "Record the project owner's decision before sending the result."
			design := baseStudioSystemEval()
			design.Decisions = nil
			op := seedStudioRefreshOp(t, cp, owner, tc.opID, "report-"+tc.name, design)
			card, err := proposeWithBriefFixture(t, cp, asCaller(owner, CallerGuide), prompt, &genhighbay.ProposeChangePayload{
				ChangeID: "chg-report-" + tc.opID[:1], StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
			})
			require.NoError(t, err)
			reviewID := fixtureReviewID(t, cp, card.ChangeID, card.RequestRevision)
			if tc.waive {
				_, err := cp.ConfirmIntent(asCaller(owner, CallerUser), &genhighbay.ConfirmIntentPayload{
					ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
					Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true, WaiveReviewID: &reviewID,
				})
				require.NoError(t, err)
			}
			finding := &genhighbay.ReportedSkepticFinding{
				Kind: "defect", TargetKey: design.Flows[0].Key,
				Title: "Record the decision", SkepticView: "The result can be sent before the person confirms.",
			}
			report := &genhighbay.SubmitDesignReviewPayload{
				ChangeID: card.ChangeID, ReviewedRevision: card.RequestRevision, ReviewID: reviewID,
				Findings: []*genhighbay.ReportedSkepticFinding{finding}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
			}
			httpBody, err := json.Marshal(genhighbayhttpclient.NewSubmitDesignReviewRequestBody(report))
			require.NoError(t, err)
			mcpArguments := fmt.Sprintf(`{"change_id":%q,"reviewed_revision":%q,"review_id":%q,"findings":[{"kind":%q,"target_key":%q,"title":%q,"skeptic_view":%q}],"rechecks":[]}`,
				report.ChangeID, report.ReviewedRevision, report.ReviewID,
				finding.Kind, finding.TargetKey, finding.Title, finding.SkepticView)
			cardPath := cp.cards.path(card.ChangeID)
			before, err := os.ReadFile(cardPath)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(buildPath, []byte("{"), 0o600))
			answer := fixturePersonAnswer("q-next-review", "Which policy applies?", "Keep the current policy.")
			f.team.mu.Lock()
			f.team.personAnswers = map[string][]*genhighbay.PersonQuestionAnswer{principal.CallerID: {answer}}
			f.team.mu.Unlock()
			response := serve(http.MethodGet, "/assignments/skeptic", "")
			assert.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
			assert.Equal(t, "unavailable", response.Header().Get("goa-error"))
			response = serve(http.MethodPost, "/team/questions", `{"question":"Should the review continue?","context":""}`)
			assert.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
			assert.Equal(t, "team_unavailable", response.Header().Get("goa-error"))
			response = serve(http.MethodPost, "/changes/"+card.ChangeID+"/design-review", string(httpBody))
			assert.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
			assert.Equal(t, "unavailable", response.Header().Get("goa-error"))
			assert.Contains(t, response.Body.String(), "Your design review was not saved.")
			refused, err := os.ReadFile(cardPath)
			require.NoError(t, err)
			assert.Equal(t, before, refused)

			require.NoError(t, os.WriteFile(buildPath, validBuild, 0o600))
			outcome, err := cp.SubmitDesignReview(skeptic, report)
			require.NoError(t, err)
			assert.Equal(t, genhighbay.SkepticWorkKindEarlyAgreementOwed, outcome.Work.Kind())
			outcome, err = cp.GetSkepticAssignment(skeptic)
			require.NoError(t, err)
			assert.Equal(t, []*genhighbay.PersonQuestionAnswer{answer}, outcome.Answers)
			accepted, err := os.ReadFile(cardPath)
			require.NoError(t, err)
			assert.NotEqual(t, before, accepted)
			require.NoError(t, os.WriteFile(buildPath, []byte("{"), 0o600))
			failure, _ := mcpToolCall(t, server.URL, "reviewer", "submit_design_review", mcpArguments)
			assert.Contains(t, failure, "This exact design review was already accepted.")
			assert.Contains(t, failure, "Highbay could not read the next assignment.")
			different := *report
			different.Findings = []*genhighbay.ReportedSkepticFinding{}
			_, err = cp.SubmitDesignReview(skeptic, &different)
			assertRefused(t, err, "conflict")
			replayed, err := os.ReadFile(cardPath)
			require.NoError(t, err)
			assert.Equal(t, accepted, replayed)
			require.NoError(t, os.WriteFile(buildPath, validBuild, 0o600))

			// The accepted receipt is authoritative even when this card's own
			// design detail, independent of the build, cannot be read.
			record := loadMetadataRecord(t, cp, card.ChangeID)
			restoreDetail := holdCurrentSkepticDetail(t, cp, record)
			response = serve(http.MethodPost, "/changes/"+card.ChangeID+"/design-review", string(httpBody))
			assert.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
			assert.Equal(t, "unavailable", response.Header().Get("goa-error"))
			assert.Contains(t, response.Body.String(), "This exact design review was already accepted.")
			_, err = cp.SubmitDesignReview(skeptic, &different)
			assertRefused(t, err, "conflict")
			restoreDetail()
			replayed, err = os.ReadFile(cardPath)
			require.NoError(t, err)
			assert.Equal(t, accepted, replayed)
		})
	}
}

// buildWithSupersededWaiverFixture leaves the earlier Agreement in a numbered
// build while the currently agreed revision has finished its own review.
func buildWithSupersededWaiverFixture(
	t *testing.T,
) (*mergeFixture, *genhighbay.ChangeCard, genhighbay.ReviewID) {
	t.Helper()
	f := newUnapprovedMergeFixture(t)
	proposal, agreed := waiveStudioAgreementFixture(t, f.cp, f.cp.team.Owner)
	reviewID := fixtureReviewID(t, f.cp, proposal.ChangeID, proposal.RequestRevision)
	f.build = fixtureOpenBuild(t, f.cp, agreed, buildRolesBuilderOnly)
	f.build.AssembledCommit = f.payload.CandidateCommit
	f.payload.ChangeID, f.payload.RequestRevision = agreed.ChangeID, agreed.RequestRevision
	saveProjectTargetFixture(t, f.cp, projectBuilds{Current: &f.build})
	replaceWaivedAgreementFixture(t, f.cp, agreed)
	return f, proposal, reviewID
}

// replaceWaivedAgreementFixture agrees to a reviewed change in dispatch
// behavior while retaining the earlier waiver's exact review.
func replaceWaivedAgreementFixture(
	t *testing.T, cp *ControlPlane, agreed *genhighbay.ChangeCard,
) *genhighbay.ChangeCard {
	t.Helper()
	owner := cp.team.Owner
	design := baseStudioSystemEval()
	design.Decisions = nil
	design.Flows[0].Steps[1].Summary = "The mitigation service checks approval again before dispatching the queued rollback."
	op := seedStudioRefreshOp(t, cp, owner, strings.Repeat("b", 32), "dispatch", design)
	analysis := studioCP1RevisionAnalysis(agreed.Examples)
	analysis.Summary = "Check approvals again immediately before dispatch."
	next, err := cp.ReviseChange(asCaller(owner, CallerGuide), &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		StoryRefreshOpID: &op, RevisionNote: analysis.Summary, Analysis: analysis,
	})
	require.NoError(t, err)
	require.NotNil(t, next.ProposedRevision)
	_, err = submitDesignReviewFixture(t, cp, asCaller(owner, CallerSkeptic), &genhighbay.SubmitDesignReviewPayload{
		ChangeID: agreed.ChangeID, ReviewedRevision: next.ProposedRevision.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	replacement, err := cp.ConfirmIntent(asCaller(owner, CallerUser), &genhighbay.ConfirmIntentPayload{
		ChangeID: agreed.ChangeID, RequestRevision: next.ProposedRevision.RequestRevision,
		Examples: next.ProposedRevision.Examples, Answers: map[string]string{},
	})
	require.NoError(t, err)
	require.NotEqual(t, agreed.RequestRevision, replacement.RequestRevision)
	return replacement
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
