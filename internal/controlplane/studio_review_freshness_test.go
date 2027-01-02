// This file verifies that reports and waivers apply to one published review.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/testchange"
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
	agreed, err := confirmStudioFixture(t, cp, user, confirm)
	require.NoError(t, err)
	read := mustGetChange(t, cp, user, agreed.ChangeID)
	require.Len(t, read.SkepticFindings, 1)
	require.False(t, openDefect(read.SkepticFindings[0]))
	checks := read.SkepticFindings[0].Rechecks
	require.NotEmpty(t, checks)
	require.Equal(t, &repaired.ReviewID, checks[len(checks)-1].ReviewID)
	saved := loadMetadataRecord(t, cp, agreed.ChangeID)
	require.False(t, architectOwesCardWork([]storedChangeCard{saved}), "the adopted repair owes no Architect work")
	next, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		RevisionNote: "Clarify the receipt request.", Analysis: studioCP1RevisionAnalysis(agreed.Examples),
	}))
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

// TestViewsPageRetriesAReviewAfterReopening reproduces the
// interrupted restart for a previously accepted review, with and without
// historical repair verdicts. The owner retries from the reopened proposal and
// reads the accepted outcome after a browser reload.
func TestViewsPageRetriesAReviewAfterReopening(t *testing.T) {
	for _, tc := range []struct {
		name    string
		defects int
	}{
		{name: "zero_defects"},
		{name: "four_passed_repairs", defects: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			team := &teamServiceFixture{}
			opts := Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t), Team: &TeamBinding{
				Owner: pageOwner, Service: team,
			}}
			cp := pageControlPlane(t, opts)
			guide := asCaller(pageOwner, CallerGuide)
			skeptic := asCaller(pageOwner, CallerSkeptic)
			owner := asCaller(pageOwner, CallerUser)
			eval := baseStudioSystemEval()
			eval.Decisions = nil
			if tc.defects > 0 {
				eval.Decisions = []*genhighbay.StudioDecision{{
					Key: "notify", FlowKey: eval.Flows[0].Key, Prompt: "Who receives the rollback receipt?",
					Options: []*genhighbay.StudioDecisionOption{
						{Label: "On-call responder", Commitment: new("Send a rollback receipt to the on-call responder."), NoStructuralChange: true},
						{Label: "All responders", Commitment: new("Send a rollback receipt to all responders."), NoStructuralChange: true},
					},
				}}
			}
			op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("a", 32), "legacy", eval)
			proposal, err := proposeWithBriefFixture(t, cp, guide, "Require approval for rollback.", &genhighbay.ProposeChangePayload{
				ChangeID: "legacy-reviewed-proposal", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
			})
			require.NoError(t, err)
			findings := []*genhighbay.ReportedSkepticFinding{}
			for i := range tc.defects {
				findings = append(findings, &genhighbay.ReportedSkepticFinding{
					TargetKey: "commander", Kind: "defect", Title: fmt.Sprintf("Rollback receipt issue %d", i+1),
					SkepticView: "A retry can drop the receipt before it reaches the operator.",
				})
			}
			_, err = submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
				ChangeID: proposal.ChangeID, ReviewedRevision: proposal.RequestRevision,
				Findings: findings, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
			})
			require.NoError(t, err)

			// An effective change queues rechecks of the earlier report. Save
			// a real accepted recheck before representing the legacy format.
			if tc.defects > 0 {
				_, err = cp.AnswerDecisions(owner, &genhighbay.AnswerDecisionsPayload{
					ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
					Answers: []*genhighbay.DecisionSubmission{{
						DecisionKey: "notify", Answer: genhighbay.NewDecisionChoiceSelectedOption("On-call responder"),
					}},
				})
				require.NoError(t, err)
				assignment, err := cp.GetSkepticAssignment(skeptic)
				require.NoError(t, err)
				work, ok := assignment.Work.AsRecheckOwed()
				require.True(t, ok)
				require.Len(t, work.DefectIds, tc.defects)
				rechecks := make([]*genhighbay.ReportedSkepticRecheck, 0, tc.defects)
				for _, id := range work.DefectIds {
					rechecks = append(rechecks, &genhighbay.ReportedSkepticRecheck{
						FindingID: id, Outcome: "passed", Observation: "The receipt reaches the responder after a retry.",
					})
				}
				_, err = cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
					ChangeID: work.ChangeID, ReviewedRevision: work.ReviewedRevision, ReviewID: work.ReviewID,
					Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: rechecks,
				})
				require.NoError(t, err)
			}
			legacy := loadMetadataRecord(t, cp, proposal.ChangeID)
			snapshotRequest := &genhighbay.GetStudioSnapshotPayload{
				ChangeID: &proposal.ChangeID, RequestRevision: &proposal.RequestRevision,
			}
			before, err := cp.GetStudioSnapshot(owner, snapshotRequest)
			require.NoError(t, err)
			require.NotNil(t, before.Agreement)
			require.Equal(t, "ready", before.Agreement.State)
			require.Len(t, before.SkepticFindings, tc.defects)
			for _, finding := range before.SkepticFindings {
				require.False(t, openDefect(finding), "the original accepted review proved this repair")
			}
			require.NotEmpty(t, legacy.skepticPass.ReportDigest)
			oldReviewID := genhighbay.ReviewID(legacy.skepticPass.ReviewID)
			require.NotEmpty(t, oldReviewID)
			legacy.skepticPass.ReviewID = ""
			cp.mu.Lock()
			err = cp.cards.saveAt(legacy, legacy.savedAt)
			cp.mu.Unlock()
			require.NoError(t, err)
			require.NoError(t, cp.Close())
			stoppedSkeptic := &genhighbay.TeamRoleState{
				Role: "skeptic", Handle: "skeptic-1", Availability: "stopped",
				State: "ended", Attention: "none", Assignment: "unread",
			}
			team.mu.Lock()
			team.snapshot.Roles = []*genhighbay.TeamRoleState{stoppedSkeptic}
			team.mu.Unlock()

			// Wait until startup attempted the launch and the supervisor took
			// over. No live agent exists to clear the pending state.
			attempted := make(chan struct{}, 1)
			supervising := make(chan struct{})
			attempts := 0
			const failedStart = "The coding agent did not respond to its launch check. Try again."
			retryFailure := failedStart
			retryStatus := 503
			var retryError error = genhighbay.MakeTeamUnavailable(errors.New(failedStart))
			if tc.defects > 0 {
				policy := &TeamPolicyRefusal{Kind: PolicyConfigUnusable, Client: "codex", Detail: "config.toml"}
				retryError = policy
				retryFailure = "Codex configuration file config.toml could not be read or safely used. " +
					"Fix its syntax, permissions, or path/symlink outside .highbay-build and .highbay-tests, then choose Retry review again."
				retryStatus = 422
			}
			team.ensureSkeptic = func(context.Context) error {
				attempts++
				switch attempts {
				case 1:
					attempted <- struct{}{}
					return genhighbay.MakeTeamUnavailable(errors.New(failedStart))
				case 2:
					return retryError
				case 3:
					team.mu.Lock()
					team.snapshot.Roles = []*genhighbay.TeamRoleState{{
						Role: "skeptic", Handle: "skeptic-1", Availability: "running",
						State: "working", Attention: "none", Assignment: "unread",
					}}
					team.mu.Unlock()
					return nil
				default:
					return errors.New("the fixture attempted another Skeptic launch")
				}
			}
			team.supervise = func(ctx context.Context, _ AssignmentReader) error {
				close(supervising)
				<-ctx.Done()
				return nil
			}
			reopened := pageControlPlane(t, opts)
			select {
			case <-supervising:
			case <-time.After(5 * time.Second):
				t.Fatal("the reopened server did not finish startup")
			}
			select {
			case <-attempted:
			default:
				t.Fatal("the reopened server did not try to start the Skeptic")
			}
			roleStatus, err := team.ReadTeam(owner)
			require.NoError(t, err)
			require.Len(t, roleStatus.Roles, 1)
			require.Equal(t, stoppedSkeptic.Availability, roleStatus.Roles[0].Availability)
			recovered := loadMetadataRecord(t, reopened, proposal.ChangeID)
			require.Equal(t, legacy.savedAt, recovered.savedAt)
			require.Equal(t, legacy.skepticFindings, recovered.skepticFindings)
			require.Empty(t, recovered.skepticPass.ReportDigest)
			freshReviewID := genhighbay.ReviewID(recovered.skepticPass.ReviewID)
			require.NotEmpty(t, freshReviewID)
			require.NotEqual(t, oldReviewID, freshReviewID)

			snapshot, err := reopened.GetStudioSnapshot(owner, snapshotRequest)
			require.NoError(t, err)
			require.Equal(t, "did_not_run", snapshot.SkepticStatus)
			require.Equal(t, freshReviewID, recoveryReviewID(t, snapshot.ReviewRecovery))
			require.NotNil(t, snapshot.Agreement)
			require.Len(t, snapshot.DefectsToRecheck, tc.defects)

			// Work, Needs you and project status name recovery even when
			// repairs make the optional waiver unavailable.
			overview, err := reopened.GetWorkspace(owner)
			require.NoError(t, err)
			require.Len(t, overview.Designing, 1)
			require.Equal(t, freshReviewID, recoveryReviewID(t, overview.Designing[0].ReviewRecovery))
			require.Len(t, overview.Waiting, 1)
			retry, ok := overview.Waiting[0].Request.AsReviewRecovery()
			require.True(t, ok)
			require.Equal(t, proposal.ChangeID, retry.ChangeID)
			require.Equal(t, proposal.RequestRevision, retry.RequestRevision)
			status, err := reopened.ProjectStatus(owner)
			require.NoError(t, err)
			require.Equal(t, "Retry the design review from the proposal’s Overview.", status.Attention)

			team.mu.Lock()
			team.snapshot.Roles = []*genhighbay.TeamRoleState{{
				Role: "skeptic", Handle: "skeptic-1", Availability: "connected",
				State: "waiting", Attention: "none", Assignment: "no_work",
			}}
			team.mu.Unlock()
			attached, err := reopened.GetWorkspace(owner)
			require.NoError(t, err)
			require.NotEqual(t, overview.Version, attached.Version)
			require.Empty(t, attached.Waiting)
			require.Equal(t, overview.ReadyProposals, attached.ReadyProposals)
			require.Len(t, attached.Designing, 1)
			require.Nil(t, attached.Designing[0].ReviewRecovery)
			status, err = reopened.ProjectStatus(owner)
			require.NoError(t, err)
			require.Empty(t, status.Attention)
			team.mu.Lock()
			team.personQuestions = []*genhighbay.PersonQuestionRequest{{
				QuestionID: "review-question", Role: "guide", Handle: "architect",
				Subject:  &genhighbay.PersonQuestionSubject{Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{})},
				Question: "When do you want to tell the operators?", AskedAt: "2026-01-01T00:00:00Z",
				Message: &genhighbay.TeamMessageRef{Channel: fixtureTeamChannel, Seq: 1, SentAtMs: 1767225600000},
			}}
			team.mu.Unlock()
			withQuestion, err := reopened.GetWorkspace(owner)
			require.NoError(t, err)
			require.Len(t, withQuestion.Waiting, 1)
			question, ok := withQuestion.Waiting[0].Request.AsPersonQuestion()
			require.True(t, ok)
			require.Equal(t, "review-question", question.QuestionID)
			status, err = reopened.ProjectStatus(owner)
			require.NoError(t, err)
			require.Equal(t, "The Architect needs your attention.", status.Attention)
			team.mu.Lock()
			team.snapshot.Roles = []*genhighbay.TeamRoleState{stoppedSkeptic}
			team.personQuestions = nil
			team.mu.Unlock()

			assignment, err := reopened.GetSkepticAssignment(skeptic)
			require.NoError(t, err)
			rechecks := make([]*genhighbay.ReportedSkepticRecheck, 0, tc.defects)
			if tc.defects == 0 {
				require.Equal(t, "skeptic_running", snapshot.Agreement.State)
				require.Equal(t, &freshReviewID, snapshot.Agreement.ReviewID)
				work, ok := assignment.Work.AsReviewOwed()
				require.True(t, ok)
				require.Equal(t, proposal.RequestRevision, work.ReviewedRevision)
				require.Equal(t, freshReviewID, work.ReviewID)
			} else {
				require.Equal(t, "blocked", snapshot.Agreement.State)
				require.Nil(t, snapshot.Agreement.ReviewID)
				require.Len(t, snapshot.Agreement.Blockers, tc.defects)
				for _, blocker := range snapshot.Agreement.Blockers {
					require.Equal(t, "defect", blocker.Kind)
				}
				work, ok := assignment.Work.AsRecheckOwed()
				require.True(t, ok)
				require.Equal(t, proposal.RequestRevision, work.ReviewedRevision)
				require.Equal(t, freshReviewID, work.ReviewID)
				require.ElementsMatch(t, snapshot.DefectsToRecheck, work.DefectIds)
				for _, id := range work.DefectIds {
					rechecks = append(rechecks, &genhighbay.ReportedSkepticRecheck{
						FindingID: id, Outcome: "passed", Observation: "This fresh review confirms delivery after a retry.",
					})
				}
			}
			_, err = reopened.ConfirmIntent(owner, &genhighbay.ConfirmIntentPayload{
				ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
				Answers: map[string]string{}, Examples: proposal.Examples,
			})
			require.Error(t, err, "an ordinary Agreement still needs the current review")
			err = reopened.RetryDesignReview(owner, &genhighbay.RetryDesignReviewPayload{
				ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision, ReviewID: oldReviewID,
			})
			require.Equal(t, "conflict", goaErrorName(err))
			if tc.defects > 0 {
				_, err = reopened.ConfirmIntent(owner, &genhighbay.ConfirmIntentPayload{
					ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
					Answers: map[string]string{}, Examples: proposal.Examples,
					WaiveSkeptic: true, WaiveReviewID: &freshReviewID,
				})
				require.Error(t, err, "an outstanding repair still blocks Agreement")
			}

			ps := startPageServer(t, reopened)
			ps.act("submit current review", func() {
				roleStatus, err := team.ReadTeam(owner)
				require.NoError(t, err)
				require.Len(t, roleStatus.Roles, 1)
				require.Equal(t, "skeptic", roleStatus.Roles[0].Role)
				report := &genhighbay.SubmitDesignReviewPayload{
					ChangeID: proposal.ChangeID, ReviewedRevision: proposal.RequestRevision, ReviewID: oldReviewID,
					Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: rechecks,
				}
				_, err = reopened.SubmitDesignReview(skeptic, report)
				require.Error(t, err, "the legacy identity must not accept a new report")
				owed, err := reopened.GetStudioSnapshot(owner, snapshotRequest)
				require.NoError(t, err)
				require.Equal(t, "running", owed.SkepticStatus)
				require.Nil(t, owed.ReviewRecovery)
				require.Equal(t, snapshot.Agreement, owed.Agreement, "a stale report cannot change what the owner sees")
				running, err := reopened.GetWorkspace(owner)
				require.NoError(t, err)
				require.Empty(t, running.Waiting)
				require.Equal(t, overview.ReadyProposals, running.ReadyProposals)
				status, err := reopened.ProjectStatus(owner)
				require.NoError(t, err)
				require.Empty(t, status.Attention)
				report.ReviewID = freshReviewID
				_, err = reopened.SubmitDesignReview(skeptic, report)
				require.NoError(t, err)
				accepted, err := reopened.GetStudioSnapshot(owner, snapshotRequest)
				require.NoError(t, err)
				require.Equal(t, "ready", accepted.Agreement.State)
				require.Empty(t, accepted.DefectsToRecheck)
				status, err = reopened.ProjectStatus(owner)
				require.NoError(t, err)
				require.Equal(t, "Review and confirm the change.", status.Attention)
				for _, finding := range accepted.SkepticFindings {
					require.False(t, openDefect(finding))
					require.NotEmpty(t, finding.Rechecks)
					require.Equal(t, &freshReviewID, finding.Rechecks[len(finding.Rechecks)-1].ReviewID)
				}
			})
			runPageScript(t, ps, map[string]any{
				"change": proposal.ChangeID, "revision": proposal.RequestRevision, "title": proposal.Summary,
				"defects": tc.defects, "start": genhighbayhttp.RetryDesignReviewHighbayPath(proposal.ChangeID, string(freshReviewID)),
				"failure": retryFailure, "failure_status": retryStatus,
			}, `
const search = "?change=" + input.change + "&revision=" + input.revision;
const recoverySearch = search + "&focus=review-recovery";
const page = await openPage(origin, { link: input.link });
const findButton = (name) => page.$$("main button").find((button) => button.textContent.trim() === name);
const loaded = (candidate) => candidate.text("main h1") === input.title;
const work = await until(() => page.$$("main a").find((link) =>
  link.textContent.includes(input.title) && link.textContent.includes("Review incomplete")), "Work did not link to review recovery");
expect(new page.win.URL(work.href).search === recoverySearch, "Work did not link to the exact proposal");
expect(page.text("#highbay-team-toggle").match(/Needs you (\d+)/)?.[1] === "1", "Team did not count the failed review");
page.$("#highbay-team-toggle[data-has-requests]").click();
const recoveryLink = await until(() => page.$$("#highbay-workspace-team-panel li").find((row) =>
  row.textContent.includes("Review incomplete") && row.textContent.includes(input.title))?.querySelector("a"),
  "Team did not explain the failed review");
expect(new page.win.URL(recoveryLink.href).search === recoverySearch, "Team did not link to the exact proposal");
recoveryLink.click();
await until(() => loaded(page) && findButton("Retry review"), "the current proposal did not offer Retry");
expect(page.sent("POST", input.start).length === 0, "opening the recovery link started the review");
expect(page.doc.body.textContent.includes("The independent review is incomplete."), "the failed startup had no status");

if (input.defects > 0) {
  expect(page.doc.body.textContent.includes("The Skeptic needs to recheck 4 repairs"), "the four repairs were not assigned to the Skeptic");
  expect(!findButton("Agree without the Skeptic’s review"), "unproved repairs allowed an early Agreement");
  findButton("4 review findings").click();
  await until(() => page.doc.body.textContent.includes("The Skeptic needs to recheck this repair."),
    "the review record lost its assigned recheck state");
} else {
  expect(findButton("Agree without the Skeptic’s review"), "the zero-defect proposal lost its explicit waiver");
}
const architecture = page.$$('nav[aria-label="Design studio"] a').find((link) => link.textContent === "Architecture");
expect(architecture, "Architecture was not available");
architecture.click();
const returnTo = await until(() => page.$$("main .inspect-notices a").find((link) => link.textContent === "Retry review in Overview"),
  "the reading tab did not place the recovery link in its inset notices");
expect(!findButton("Retry review"), "the reading tab offered another Retry");
returnTo.click();
const first = await until(() => findButton("Retry review"), "Overview did not restore the Retry action");
expect(page.$$("main button").filter((button) => button.textContent.trim() === "Retry review").length === 1,
  "Overview offered duplicate Retry actions");
if (input.defects > 0) {
  first.focus();
  const advanceReconnect = page.holdTimeout(4000);
  const overview = "GET /workspace/overview";
  await control(origin, "hold", { key: overview });
  await control(origin, "reply", {
    key: "GET /change-updates", status: 503,
    body: { name: "unavailable", id: "fixture", message: "The connection failed.", temporary: true, timeout: false, fault: false },
  });
  const showingReconnect = () => page.$$(".recovery-banner").some((banner) => !banner.hidden && banner.textContent.includes("Reconnecting"));
  const focusedAndWaiting = () => first === findButton("Retry review") && page.doc.activeElement === first &&
    !first.disabled && first.getAttribute("aria-disabled") === "true";
  await until(() => showingReconnect() && focusedAndWaiting(),
    "Reconnect did not keep the exact Retry button focused and unavailable");
  first.click();
  expect(page.sent("POST", input.start).length === 0, "Retry started the Skeptic while reconnecting");
  await advanceReconnect();
  await control(origin, "wait-held", { key: overview });
  expect(showingReconnect() && focusedAndWaiting(), "Retry became available before a fresh workspace read");
  await control(origin, "release", { key: overview });
  await until(() => !showingReconnect() && page.doc.activeElement === first && first.getAttribute("aria-disabled") !== "true" && !first.disabled,
    "the fresh workspace did not restore the focused review action");

  const retryRequest = "POST " + input.start;
  await control(origin, "hold", { key: retryRequest });
  first.click();
  await control(origin, "wait-held", { key: retryRequest });
  await until(() => first === findButton("Retrying review…") && page.doc.activeElement === first &&
    !first.disabled && first.getAttribute("aria-busy") === "true", "the outstanding retry lost focus or busy state");
  first.click();
  expect(page.sent("POST", input.start).length === 1, "a second press started another review");
  await control(origin, "release", { key: retryRequest });
} else {
  first.click();
}
await until(() => page.doc.body.textContent.includes(input.failure), "the page hid the actual failed retry");
expect(page.sent("POST", input.start).length === 1, "the failed retry did not name the exact saved review");
expect(page.sent("POST", input.start)[0].status === input.failure_status, "the retry sent the wrong refusal status");
const second = await until(() => findButton("Retry review"), "the failed retry removed recovery");
second.focus();
second.click();
await until(() => !findButton("Retry review") && !findButton("Retrying review…"), "the accepted retry still offered recovery");
expect(page.sent("POST", input.start).length === 2, "the accepted retry targeted a different review");
expect(page.doc.activeElement === page.$("main h1"), "focus was lost when Retry left the page");
await until(() => !page.$("#highbay-team-toggle[data-has-requests]"), "Needs you counted a review the Skeptic owns");
expect(page.doc.body.textContent.includes(input.defects > 0
  ? "Waiting for the Skeptic to recheck 4 repairs" : "Waiting for the Skeptic."),
  "the accepted retry gave no progress status");
if (input.defects === 0) {
  expect(findButton("Agree without the Skeptic’s review"), "the waiting proposal lost its explicit waiver");
}
await control(origin, "act", { key: "submit current review" });

const storage = page.win.localStorage;
page.close();
const reread = await openPage(origin, { storage, search });
await until(() => loaded(reread) && reread.doc.body.textContent.includes("Review complete."),
  "reloading the proposal did not show the accepted current report");
expect(reread.text("#highbay-team-toggle").match(/Needs you (\d+)/)?.[1] === "1", "the reviewed proposal did not ask the owner to agree");
expect(!reread.$$("main button").some((button) => button.textContent.trim() === "Retry review"),
  "the accepted report still offered recovery");
reread.close();
`)
		})
	}
}

// TestChangedStudioExampleReachesBuildThroughReview exercises the owner-facing
// refusal and the supported route to a revised, reviewed agreement.
func TestChangedStudioExampleReachesBuildThroughReview(t *testing.T) {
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
	stillOffered := mustGetChange(t, cp, user, first.ChangeID)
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
	second, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision, Prompt: first.Prompt,
		RevisionNote: newAnalysis.Summary, DesignUpdateID: &edits.UpdateID, StoryRefreshOpID: checked.OpID,
		Analysis: newAnalysis,
	}))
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
	updated, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		RevisionNote: "Move the approval check to the alert.", StoryRefreshOpID: &op,
		Analysis: studioCP1RevisionAnalysis(agreed.Examples),
	}))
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
	stored := mustGetChange(t, reopened, user, newAgreement.ChangeID)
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
		next, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: prior.ChangeID, RequestRevision: prior.RequestRevision, Prompt: prior.Prompt,
			RevisionNote: note, StoryRefreshOpID: refreshed, Analysis: analysis,
		}))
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
		card, err := testchange.OpenedDesignCard(server.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
			RevisionNote: "Move the approval check to the alert.", StoryRefreshOpID: &op,
			Analysis: studioCP1RevisionAnalysis(agreed.Examples),
		}))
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
