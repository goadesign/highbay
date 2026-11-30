// This file tests the 4-layer System Studio control-plane state machine:
// Change Card snapshots (including stale banners on failed refreshes),
// revision-bound Decision Pin option verification and superseding, Skeptic
// review triggers, model-family status, target_key carry-forward, and
// post-Agreement arrival, plus the Studio Agreement gate.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

const (
	// studioOwner is the neutral principal used across Studio tests.
	studioOwner = "responder@example.com"
)

// TestStudioDecisionStateMachineAndStaleRefreshBanner verifies NoStructuralChange
// immediate confirmation, DraftOption blocking, structural Option transition
// verification (option_mismatch vs confirmed), FindSupersededDecisions on
// intervening edits, stale seen_revision options_updated, and stale proposal
// snapshot preservation when a newer Story refresh fails.
func TestStudioDecisionStateMachineAndStaleRefreshBanner(t *testing.T) {
	t.Parallel()

	team := &teamServiceFixture{}
	cp := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: team},
	})
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	skepticCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "skeptic-1", Kind: CallerSkeptic})

	evalV1 := baseStudioSystemEval()
	op1 := seedStudioRefreshOp(t, cp, studioOwner, "11111111111111111111111111111111", "design-v1", evalV1)

	card1, err := cp.ProposeChange(guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-incidents",
		Prompt:           "Build 3-service incident response studio",
		StoryRefreshOpID: &op1,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	require.NotNil(t, card1.SkepticStatus)
	assert.Equal(t, "pending", *card1.SkepticStatus)

	// 1. Answering NoStructuralChange confirms immediately without messaging guide.
	snap1, err := cp.AnswerDecision(userCtx, &genhighbay.AnswerDecisionPayload{
		ChangeID:        card1.ChangeID,
		RequestRevision: card1.RequestRevision,
		DecisionKey:     "keep_sse_timeline",
		SeenRevision:    card1.RequestRevision,
		Answer:          "Stream timeline over HTTP SSE",
	})
	require.NoError(t, err)
	ansSSE := findAnswerByKey(snap1.DecisionAnswers, "keep_sse_timeline")
	require.NotNil(t, ansSSE)
	assert.Equal(t, "confirmed", ansSSE.Status)
	assert.Nil(t, team.sent, "NoStructuralChange must not message guide")

	// 2. Answering DraftOption records status="draft" and messages guide.
	snapDraft, err := cp.AnswerDecision(userCtx, &genhighbay.AnswerDecisionPayload{
		ChangeID:        card1.ChangeID,
		RequestRevision: card1.RequestRevision,
		DecisionKey:     "rollback_gate",
		SeenRevision:    card1.RequestRevision,
		Answer:          "Two-person hardware key quorum",
	})
	require.NoError(t, err)
	ansDraft := findAnswerByKey(snapDraft.DecisionAnswers, "rollback_gate")
	require.NotNil(t, ansDraft)
	assert.Equal(t, "draft", ansDraft.Status)
	require.NotNil(t, team.sent)
	assert.Equal(t, "guide", team.sent.To)

	// Agreement refuses while rollback_gate sits on an exploratory DraftOption.
	_, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        card1.ChangeID,
		RequestRevision: card1.RequestRevision,
		Answers:         map[string]string{},
		Examples:        card1.Examples,
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, "exploratory draft option")

	// 3. Selecting the structural Option ("Add audit_sink container") sets pending_architect.
	snapPending, err := cp.AnswerDecision(userCtx, &genhighbay.AnswerDecisionPayload{
		ChangeID:        card1.ChangeID,
		RequestRevision: card1.RequestRevision,
		DecisionKey:     "rollback_gate",
		SeenRevision:    card1.RequestRevision,
		Answer:          "Record confirmed rollbacks in audit_sink",
	})
	require.NoError(t, err)
	ansPending := findAnswerByKey(snapPending.DecisionAnswers, "rollback_gate")
	require.NotNil(t, ansPending)
	assert.Equal(t, "pending_architect", ansPending.Status)

	// 4. Revising WITHOUT adding audit_sink produces an option_mismatch diagnostic
	// and keeps rollback_gate in pending_architect, blocking Agreement.
	evalMismatch := baseStudioSystemEval()
	op2 := seedStudioRefreshOp(t, cp, studioOwner, "22222222222222222222222222222222", "design-v2-mismatch", evalMismatch)
	card2, err := cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         card1.ChangeID,
		RequestRevision:  card1.RequestRevision,
		Prompt:           card1.Prompt,
		RevisionNote:     "Revised summary without adding audit_sink yet",
		StoryRefreshOpID: &op2,
		Analysis:         studioCP1RevisionAnalysis(card1.Examples),
	})
	require.NoError(t, err)

	snapMismatch, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card2.ChangeID})
	require.NoError(t, err)
	require.NotEmpty(t, snapMismatch.Diagnostics)
	assert.Equal(t, designeval.CodeOptionMismatch, snapMismatch.Diagnostics[0].Code)
	assert.Equal(t, "pending_architect", findAnswerByKey(snapMismatch.DecisionAnswers, "rollback_gate").Status)

	// 5. Revising WITH audit_sink added satisfies VerifyOptionTransition -> confirmed!
	evalVerified := baseStudioSystemEval()
	evalVerified.Structural.Containers["audit_sink"] = designeval.ContainerSnap{
		Kind:        "service",
		Fingerprint: "fp-audit-sink",
	}
	op3 := seedStudioRefreshOp(t, cp, studioOwner, "33333333333333333333333333333333", "design-v3-verified", evalVerified)
	card3, err := cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         card2.ChangeID,
		RequestRevision:  card2.RequestRevision,
		Prompt:           card2.Prompt,
		RevisionNote:     "Added audit_sink service container",
		StoryRefreshOpID: &op3,
		Analysis:         studioCP1RevisionAnalysis(card2.Examples),
	})
	require.NoError(t, err)

	snapVerified, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card3.ChangeID})
	require.NoError(t, err)
	assert.Empty(t, snapVerified.Diagnostics)
	ansConfirmed := findAnswerByKey(snapVerified.DecisionAnswers, "rollback_gate")
	require.NotNil(t, ansConfirmed)
	assert.Equal(t, "confirmed", ansConfirmed.Status)
	require.NotNil(t, ansConfirmed.VerifiedAtRevision)
	assert.Equal(t, card3.RequestRevision, *ansConfirmed.VerifiedAtRevision)

	// 6. When a subsequent Story refresh fails to compile, GetStudioSnapshot
	// retains the last valid twin marked stale=true with structured compile_error diagnostics and blocked Agreement.
	seedFailedStudioRefreshOp(t, cp, studioOwner, "44444444444444444444444444444444", "services/commander/design/design.go:18: undefined: InvalidType")
	snapStale, err := cp.GetStudioSnapshot(skepticCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card3.ChangeID})
	require.NoError(t, err)
	assert.True(t, snapStale.Stale)
	assert.Equal(t, "failed", snapStale.RefreshState)
	require.NotEmpty(t, snapStale.Diagnostics)
	assert.Contains(t, snapStale.Diagnostics[0].Message, "undefined: InvalidType")
	require.NotNil(t, snapStale.Agreement)
	assert.Equal(t, "blocked", snapStale.Agreement.State)
	require.NotEmpty(t, snapStale.Agreement.Blockers)
	assert.Equal(t, "evaluation_failed", snapStale.Agreement.Blockers[0].Kind)
	assert.NotEmpty(t, snapStale.Flows, "last valid 4-layer twin must remain visible while stale")

	// 7. A manual intervening edit that removes audit_sink marks rollback_gate superseded,
	// and changing Decision options causes a stale seen_revision answer to become options_updated.
	evalSuperseded := baseStudioSystemEval()
	altLabel := "Stream timeline over WebSocket"
	evalSuperseded.Decisions[0].Options = append(evalSuperseded.Decisions[0].Options, &genhighbay.StudioDecisionOptionItem{
		Label: altLabel,
	})
	op5 := seedStudioRefreshOp(t, cp, studioOwner, "55555555555555555555555555555555", "design-v5-superseded", evalSuperseded)
	card4, err := cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         card3.ChangeID,
		RequestRevision:  card3.RequestRevision,
		Prompt:           card3.Prompt,
		RevisionNote:     "Removed audit_sink manually and added WebSocket option",
		StoryRefreshOpID: &op5,
		Analysis:         studioCP1RevisionAnalysis(card3.Examples),
	})
	require.NoError(t, err)

	snapSup, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card4.ChangeID})
	require.NoError(t, err)
	ansSup := findAnswerByKey(snapSup.DecisionAnswers, "rollback_gate")
	require.NotNil(t, ansSup)
	assert.Equal(t, "superseded", ansSup.Status)
	require.NotNil(t, ansSup.SupersededBy)
	assert.Equal(t, "intervening_edit", *ansSup.SupersededBy)

	// Answering keep_sse_timeline with stale seen_revision (card3) after options changed -> options_updated.
	snapOptsUpdated, err := cp.AnswerDecision(userCtx, &genhighbay.AnswerDecisionPayload{
		ChangeID:        card4.ChangeID,
		RequestRevision: card4.RequestRevision,
		DecisionKey:     "keep_sse_timeline",
		SeenRevision:    card3.RequestRevision,
		Answer:          "Stream timeline over HTTP SSE",
	})
	require.NoError(t, err)
	assert.Equal(t, "options_updated", findAnswerByKey(snapOptsUpdated.DecisionAnswers, "keep_sse_timeline").Status)
}

// TestStudioSkepticCarryForwardAgreementGateAndDidNotRun exercises Skeptic
// finding IDs, same_model_family vs reviewed status, A -> B target_key
// carry-forward, AddressesFinding resolution vs user dismissal, Agree without
// review (never waiving landed findings, preserving waived_while_running on
// late arrival), and did_not_run fallback when EnsureSkeptic fails.
func TestStudioSkepticCarryForwardAgreementGateAndDidNotRun(t *testing.T) {
	t.Parallel()

	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{
			SavedChoices: map[string]*genhighbay.RoleAgentChoice{
				"guide":   {Client: "claude", Program: "/bin/claude"},
				"skeptic": {Client: "claude", Program: "/bin/claude"},
			},
		},
	}
	cp := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: team},
	})
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	skepticCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "skeptic-1", Kind: CallerSkeptic})

	evalA := baseStudioSystemEval()
	evalA.Decisions = evalA.Decisions[:1] // keep only keep_sse_timeline
	opA := seedStudioRefreshOp(t, cp, studioOwner, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "design-a", evalA)
	cardA, err := cp.ProposeChange(guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-skeptic",
		Prompt:           "Correlate incident alerts",
		StoryRefreshOpID: &opA,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	// Confirm the sole Decision (NoStructuralChange).
	_, err = cp.AnswerDecision(userCtx, &genhighbay.AnswerDecisionPayload{
		ChangeID:        cardA.ChangeID,
		RequestRevision: cardA.RequestRevision,
		DecisionKey:     "keep_sse_timeline",
		SeenRevision:    cardA.RequestRevision,
		Answer:          "Stream timeline over HTTP SSE",
	})
	require.NoError(t, err)

	// Pending Skeptic blocks ConfirmIntent when waive_skeptic=false.
	_, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        cardA.ChangeID,
		RequestRevision: cardA.RequestRevision,
		Answers:         map[string]string{},
		Examples:        cardA.Examples,
		WaiveSkeptic:    false,
	})
	require.ErrorContains(t, err, "Skeptic review is still pending or running")

	// Advance draft A -> B modifying area "autonomous_mitigation" while leaving "alert_ingestion" untouched,
	// BEFORE Skeptic submits its review of revision A.
	evalB := baseStudioSystemEval()
	evalB.Decisions = evalB.Decisions[:1]
	updatedDesc := "Updated mitigation area description"
	evalB.Areas[1].Description = &updatedDesc
	opB := seedStudioRefreshOp(t, cp, studioOwner, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "design-b", evalB)
	cardB, err := cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         cardA.ChangeID,
		RequestRevision:  cardA.RequestRevision,
		Prompt:           cardA.Prompt,
		RevisionNote:     "Refined mitigation description",
		StoryRefreshOpID: &opB,
		Analysis:         studioCP1RevisionAnalysis(cardA.Examples),
	})
	require.NoError(t, err)

	// Skeptic submits review against revision A while latest is B:
	// finding_01 targets untouched "alert_ingestion" (stale_target=false),
	// finding_02 targets modified "autonomous_mitigation" (stale_target=true).
	revRes, err := cp.SubmitDesignReview(skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		ChangeID:         cardB.ChangeID,
		ReviewedRevision: cardA.RequestRevision,
		Findings: []*genhighbay.SkepticFindingInput{
			{
				TargetKey:   "alert_ingestion",
				Status:      "needs_decision",
				Title:       "Alert webhook burst replay window",
				SkepticView: "Duplicate paging alerts during retries can open duplicate incidents without an idempotency window.",
			},
			{
				TargetKey:   "autonomous_mitigation",
				Status:      "needs_decision",
				Title:       "Stale finding on updated mitigation area",
				SkepticView: "Old mitigation area note.",
			},
			{
				TargetKey:   "intake",
				Status:      "model_reviewed",
				Title:       "SSE timeline read boundary checked",
				SkepticView: "Read-only timeline stream exposes no mutation surface.",
			},
		},
	})
	require.NoError(t, err)
	require.Len(t, revRes.Findings, 3)
	assert.Equal(t, "finding_01", revRes.Findings[0].ID)
	assert.False(t, revRes.Findings[0].StaleTarget, "untouched target_key carries forward active")
	assert.Equal(t, "finding_02", revRes.Findings[1].ID)
	assert.True(t, revRes.Findings[1].StaleTarget, "modified target_key is marked stale_target=true")

	// Agree without review NEVER waives already-landed non-stale needs_decision finding_01!
	_, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        cardB.ChangeID,
		RequestRevision: cardB.RequestRevision,
		Answers:         map[string]string{},
		Examples:        cardB.Examples,
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, `Skeptic finding "finding_01"`)

	// Dismissing finding_01 with a user reason resolves it, allowing WaiveSkeptic while B's own pass is pending!
	afterDismiss, err := cp.DismissSkepticFinding(userCtx, &genhighbay.DismissSkepticFindingPayload{
		ChangeID:        cardB.ChangeID,
		RequestRevision: cardB.RequestRevision,
		FindingID:       "finding_01",
		Reason:          "Webhook provider deduplicates by delivery_id within 15 minutes",
	})
	require.NoError(t, err)
	require.NotNil(t, afterDismiss.SkepticFindings[0].DismissedReason)

	agreed, err := cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        cardB.ChangeID,
		RequestRevision: cardB.RequestRevision,
		Answers:         map[string]string{},
		Examples:        cardB.Examples,
		WaiveSkeptic:    true,
	})
	require.NoError(t, err)
	require.NotNil(t, agreed.SkepticStatus)
	assert.Equal(t, "waived_while_running", *agreed.SkepticStatus)

	// Late Skeptic arrival after Agreement preserves waived_while_running and agreed RequestRevision.
	lateRes, err := cp.SubmitDesignReview(skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		ChangeID:         agreed.ChangeID,
		ReviewedRevision: agreed.RequestRevision,
		Findings: []*genhighbay.SkepticFindingInput{
			{
				TargetKey:   "intake",
				Status:      "model_reviewed",
				Title:       "SSE timeline read boundary checked",
				SkepticView: "Confirmed on B.",
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "waived_while_running", lateRes.SkepticStatus)

	reloaded, err := cp.GetChange(userCtx, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, agreed.RequestRevision, reloaded.RequestRevision)
	require.NotNil(t, reloaded.SkepticStatus)
	assert.Equal(t, "waived_while_running", *reloaded.SkepticStatus)

	// Also verify same_model_family status on exact revision review AND did_not_run when EnsureSkeptic fails.
	evalC := baseStudioSystemEval()
	evalC.Decisions = nil
	opC := seedStudioRefreshOp(t, cp, studioOwner, "cccccccccccccccccccccccccccccccc", "design-c", evalC)
	cardC, err := cp.ProposeChange(guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-same-family",
		Prompt:           "Check same model family review label",
		StoryRefreshOpID: &opC,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	sameFamRes, err := cp.SubmitDesignReview(skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		ChangeID:         cardC.ChangeID,
		ReviewedRevision: cardC.RequestRevision,
		Findings:         []*genhighbay.SkepticFindingInput{},
	})
	require.NoError(t, err)
	assert.Equal(t, "same_model_family", sameFamRes.SkepticStatus)

	// Now make EnsureSkeptic fail (for example no coding agent installed) -> skeptic_status="did_not_run".
	team.mu.Lock()
	team.ensureSkeptic = func(context.Context) error {
		return errors.New("no coding agent installed")
	}
	team.mu.Unlock()

	opD := seedStudioRefreshOp(t, cp, studioOwner, "dddddddddddddddddddddddddddddddd", "design-d", evalC)
	cardD, err := cp.ProposeChange(guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-did-not-run",
		Prompt:           "Allow agreement with warning when Skeptic cannot start",
		StoryRefreshOpID: &opD,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	require.NotNil(t, cardD.SkepticStatus)
	assert.Equal(t, "did_not_run", *cardD.SkepticStatus)

	agreedNoRun, err := cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        cardD.ChangeID,
		RequestRevision: cardD.RequestRevision,
		Answers:         map[string]string{},
		Examples:        cardD.Examples,
		WaiveSkeptic:    false,
	})
	require.NoError(t, err)
	require.NotNil(t, agreedNoRun.SkepticStatus)
	assert.Equal(t, "did_not_run", *agreedNoRun.SkepticStatus)

	// Reject unknown reviewed_revision and unresolvable target_key in SubmitDesignReview.
	var svcErr *goa.ServiceError
	_, err = cp.SubmitDesignReview(skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		ChangeID:         cardD.ChangeID,
		ReviewedRevision: "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
		Findings:         []*genhighbay.SkepticFindingInput{},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "unprocessable", svcErr.GoaErrorName())

	_, err = cp.SubmitDesignReview(skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		ChangeID:         cardD.ChangeID,
		ReviewedRevision: cardD.RequestRevision,
		Findings: []*genhighbay.SkepticFindingInput{
			{
				TargetKey:   "nonexistent_target",
				Status:      "needs_decision",
				Title:       "Invalid target key",
				SkepticView: "Target does not exist.",
			},
		},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "unprocessable", svcErr.GoaErrorName())
}

// TestStudioAnswerDurabilityUnfinishedDraftsAndDay2Gate verifies that:
// (1) AnswerDecision persists the revision-bound answer before messaging guide
// and sends nothing on a stale request_revision conflict;
// (2) Unfinished draft Flows with unbound notes/decisions do not block Agreement
// when another Flow is complete; and
// (3) Day-2 service edits without Flow structure changes require a new/modified
// Example on an existing finished Flow exercising the changed service.
func TestStudioAnswerDurabilityUnfinishedDraftsAndDay2Gate(t *testing.T) {
	t.Parallel()

	var cp *ControlPlane
	var answerSavedBeforeSend bool
	team := &teamServiceFixture{}
	team.send = func(ctx context.Context, p *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
		if sk, ok := p.Context.AsStudioKey(); ok {
			snap, err := cp.GetStudioSnapshot(
				WithPrincipal(ctx, Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser}),
				&genhighbay.GetStudioSnapshotPayload{ChangeID: sk.ChangeID},
			)
			if err == nil && findAnswerByKey(snap.DecisionAnswers, sk.TargetKey) != nil {
				answerSavedBeforeSend = true
			}
		}
		return fixtureTeamMessage(p.Text), nil
	}
	cp = pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: team},
	})
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})

	// 1. Seed a baseline 4-layer design, then propose a Day-2 edit touching
	// docs/design/commander.md plus an unfinished draft flow "escalate" with an
	// unbound note and unanswered draft Decision.
	baseline := baseStudioSystemEval()
	baseline.Decisions = nil
	after := baseStudioSystemEval()
	after.Decisions = []*genhighbay.StudioDecisionItem{
		{
			Key:     "draft_escalation_channel",
			FlowKey: "escalate",
			Prompt:  "Which paging channel should secondary escalation use?",
			Options: []*genhighbay.StudioDecisionOptionItem{{Label: "Voice call", Draft: true}},
		},
	}
	escalateKey := "escalate"
	after.Flows = append(after.Flows, &genhighbay.StudioFlowItem{
		Key:      escalateKey,
		Title:    "Draft secondary escalation",
		Complete: false,
		Steps:    []*genhighbay.StudioFlowStepItem{{Key: "draft_step", Kind: "trigger", Summary: "Draft"}},
	})
	after.Diagnostics = []*genhighbay.StudioDesignDiagnosticItem{
		{
			Code:      "unresolved_key",
			FlowKey:   &escalateKey,
			TargetKey: &escalateKey,
			Message:   `Step "draft_step" in flow "escalate" needs a declared Model Container.`,
		},
	}
	after.Outcome = designeval.OutcomeSucceededWithDiagnostics

	encodedBaseline, err := designSourceFromModuleSnapshot(map[string]string{
		"docs/design/commander.md": "# Commander v1\n",
	})
	require.NoError(t, err)
	encodedAfter, err := designSourceFromModuleSnapshot(map[string]string{
		"docs/design/commander.md": "# Commander v2\nUpdated timeout policy.\n",
	})
	require.NoError(t, err)
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	opIDBase := "dededededededededededededededede"
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes = map[storyRefreshKey]*storyRefreshOp{
		{owner: studioOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}: {
			id:             opIDBase,
			state:          storyRefreshStateSucceeded,
			evalOutcome:    baseline.Outcome,
			snapshotDigest: "snap-day1-baseline",
			designSource:   encodedBaseline,
			designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
			systemEval:     baseline,
		},
	}
	cp.storyRefreshMu.Unlock()

	day1Card, err := cp.ProposeChange(guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-day2",
		Prompt:           "Initial incidents triage and rollback system",
		StoryRefreshOpID: &opIDBase,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	confirmedDay1, err := cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        day1Card.ChangeID,
		RequestRevision: day1Card.RequestRevision,
		Answers:         map[string]string{},
		Examples:        day1Card.Examples,
		WaiveSkeptic:    true,
	})
	require.NoError(t, err)

	opID := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes[storyRefreshKey{owner: studioOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}] = &storyRefreshOp{
		id:             opID,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    after.Outcome,
		snapshotDigest: "snap-day2-missing-example",
		designSource:   encodedAfter,
		designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
		systemEval:     after,
	}
	cp.storyRefreshMu.Unlock()

	card, err := cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         confirmedDay1.ChangeID,
		RequestRevision:  confirmedDay1.RequestRevision,
		Prompt:           "Tighten commander rollback confirmation timeout",
		RevisionNote:     "Updated commander timeout policy and started draft escalate flow",
		StoryRefreshOpID: &opID,
		Analysis:         studioCP1RevisionAnalysis(confirmedDay1.Examples),
	})
	require.NoError(t, err)
	require.NotNil(t, card.ProposedRevision)
	proposedRev := card.ProposedRevision.RequestRevision

	// Stale request_revision on AnswerDecision fails with conflict BEFORE sending any team message.
	_, err = cp.AnswerDecision(userCtx, &genhighbay.AnswerDecisionPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: "0000000000000000000000000000000000000000000000000000000000000000",
		DecisionKey:     "draft_escalation_channel",
		SeenRevision:    proposedRev,
		Answer:          "Voice call",
	})
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName())
	assert.Nil(t, team.sent, "stale request_revision must never send an instruction to guide")

	// Valid AnswerDecision saves durably BEFORE SendMessage executes.
	_, err = cp.AnswerDecision(userCtx, &genhighbay.AnswerDecisionPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: proposedRev,
		DecisionKey:     "draft_escalation_channel",
		SeenRevision:    proposedRev,
		Answer:          "Voice call",
	})
	require.NoError(t, err)
	assert.True(t, answerSavedBeforeSend, "accepted Decision answer must be saved before messaging guide")

	// Agreement exempts unfinished flow "escalate" diagnostics & draft Decision,
	// AND catches that Day-2 changed service "commander" lacks a new/modified Flow Example!
	_, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: proposedRev,
		Answers:         map[string]string{},
		Examples:        card.ProposedRevision.Examples,
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, `Day-2 change modifies service "commander"`)

	// Adding a Flow Example on finished Flow "auto_triage_and_rollback" (which hosts commander's area) unblocks Agreement!
	afterWithExample := *after
	flowCopy := *after.Flows[0]
	flowCopy.Examples = []*genhighbay.StudioFlowExampleItem{
		{
			Key:              "commander_timeout_expiry",
			Title:            "Expired confirmation window cancels rollback",
			Input:            "Alert spike + 15m responder silence",
			Expect:           "Mitigation cancelled without rollback call",
			VerificationKind: "deterministic",
		},
	}
	afterWithExample.Flows = []*genhighbay.StudioFlowItem{&flowCopy, after.Flows[1]}

	opID2 := "efefefefefefefefefefefefefefefef"
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes[storyRefreshKey{owner: studioOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}] = &storyRefreshOp{
		id:             opID2,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    afterWithExample.Outcome,
		snapshotDigest: "snap-day2-with-example",
		designSource:   encodedAfter,
		designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
		systemEval:     &afterWithExample,
	}
	cp.storyRefreshMu.Unlock()

	revised, err := cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         card.ChangeID,
		RequestRevision:  proposedRev,
		Prompt:           "Tighten commander rollback confirmation timeout",
		RevisionNote:     "Added commander_timeout_expiry Example on auto_triage_and_rollback",
		StoryRefreshOpID: &opID2,
		Analysis:         studioCP1RevisionAnalysis(card.ProposedRevision.Examples),
	})
	require.NoError(t, err)
	require.NotNil(t, revised.ProposedRevision)

	snapWithExample, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &revised.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, snapWithExample.Agreement)
	assert.Equal(t, "skeptic_running", snapWithExample.Agreement.State)
	require.Len(t, snapWithExample.Agreement.Blockers, 1)
	assert.Equal(t, "skeptic_running", snapWithExample.Agreement.Blockers[0].Kind)

	// Service/C4 diagnostics whose target_key happens to share an unfinished Flow's name (FlowKey == nil) are NEVER exempt!
	assert.False(t, isExemptUnfinishedFlowDiagnostic(&genhighbay.StudioDesignDiagnosticItem{
		Code:      "unresolved_key",
		TargetKey: &escalateKey,
		Message:   `Model relationship calls escalate.notify, which is not mounted.`,
	}, map[string]bool{escalateKey: true}))

	agreedDay2, err := cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        revised.ChangeID,
		RequestRevision: revised.ProposedRevision.RequestRevision,
		Answers:         map[string]string{},
		Examples:        revised.ProposedRevision.Examples,
		WaiveSkeptic:    true,
	})
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, agreedDay2.Status)

	snapConfirmed, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &agreedDay2.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, "confirmed", snapConfirmed.SubjectKind)
	assert.Nil(t, snapConfirmed.Agreement, "agreement readiness must be omitted when subject_kind != proposal")
}

// seedStudioRefreshOp records a succeeded in-memory storyRefreshOp carrying sysEval.
func seedStudioRefreshOp(
	t *testing.T,
	cp *ControlPlane,
	owner, opID, tag string,
	sysEval *designeval.SystemEvaluation,
) string {
	t.Helper()
	encoded, err := designSourceFromModuleSnapshot(map[string]string{
		"design/stories/incidents.go": fmt.Sprintf("package stories // %s\n", tag),
	})
	require.NoError(t, err)
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	key := storyRefreshKey{
		owner:        owner,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
	}
	cp.storyRefreshMu.Lock()
	if cp.storyRefreshes == nil {
		cp.storyRefreshes = make(map[storyRefreshKey]*storyRefreshOp)
	}
	cp.storyRefreshes[key] = &storyRefreshOp{
		id:             opID,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    sysEval.Outcome,
		snapshotDigest: "snap-" + tag,
		designSource:   encoded,
		designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
		systemEval:     sysEval,
	}
	cp.storyRefreshMu.Unlock()
	return opID
}

// seedFailedStudioRefreshOp records a failed in-memory storyRefreshOp with diagnostic.
func seedFailedStudioRefreshOp(t *testing.T, cp *ControlPlane, owner, opID, diagnostic string) {
	t.Helper()
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	key := storyRefreshKey{
		owner:        owner,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
	}
	cp.storyRefreshMu.Lock()
	if cp.storyRefreshes == nil {
		cp.storyRefreshes = make(map[storyRefreshKey]*storyRefreshOp)
	}
	cp.storyRefreshes[key] = &storyRefreshOp{
		id:             opID,
		state:          storyRefreshStateFailed,
		evalOutcome:    designeval.OutcomeFailed,
		snapshotDigest: "snap-failed",
		diagnostic:     diagnostic,
	}
	cp.storyRefreshMu.Unlock()
}

// baseStudioSystemEval builds a clean 4-layer SystemEvaluation with two areas,
// one complete flow, two service contracts, and two Decisions (one
// NoStructuralChange and one with both DraftOption and AddsContainer Option).
func baseStudioSystemEval() *designeval.SystemEvaluation {
	intakeKey := "intake"
	commanderKey := "commander"
	areaIngest := "alert_ingestion"
	areaMitigate := "autonomous_mitigation"
	descIngest := "Ingests webhook alerts and serves timeline SSE."
	descMitigate := "Proposes confirmed canary rollbacks."
	flowDesc := "End-to-end incident flow."
	svcKind := "service"
	modelJSON := `{"name":"Incident Platform","version":"1"}`
	return &designeval.SystemEvaluation{
		Outcome:   designeval.OutcomeSucceeded,
		ModelJSON: modelJSON,
		Areas: []*genhighbay.StudioAreaItem{
			{
				Key:          areaIngest,
				Title:        "Alert Ingestion",
				Description:  &descIngest,
				ContainerKey: &intakeKey,
				OwnedState:   []string{"incidents"},
			},
			{
				Key:          areaMitigate,
				Title:        "Autonomous Mitigation",
				Description:  &descMitigate,
				ContainerKey: &commanderKey,
				OwnedState:   []string{"mitigation_runs"},
			},
		},
		Flows: []*genhighbay.StudioFlowItem{
			{
				Key:         "auto_triage_and_rollback",
				Title:       "Correlate alert spike and gate rollback",
				Description: &flowDesc,
				Complete:    true,
				Steps: []*genhighbay.StudioFlowStepItem{
					{
						Key:        "webhook_arrives",
						Kind:       "trigger",
						AreaKey:    &areaIngest,
						Summary:    "Alert webhook arrives",
						After:      []string{},
						Calls:      []*genhighbay.StudioFlowCallItem{{ServiceKey: "intake", Operation: "ingest_alert"}},
						Publishes:  []*genhighbay.StudioFlowStreamEventItem{},
						Dispatches: []*genhighbay.StudioFlowPoolJobItem{},
						Processes:  []*genhighbay.StudioFlowPoolJobItem{},
					},
					{
						Key:        "rollback_executed",
						Kind:       "outcome",
						AreaKey:    &areaMitigate,
						Summary:    "Confirmed canary rollback completes",
						IsOutcome:  true,
						After:      []string{"webhook_arrives"},
						Calls:      []*genhighbay.StudioFlowCallItem{},
						Publishes:  []*genhighbay.StudioFlowStreamEventItem{},
						Dispatches: []*genhighbay.StudioFlowPoolJobItem{},
						Processes:  []*genhighbay.StudioFlowPoolJobItem{},
					},
				},
				Branches: []*genhighbay.StudioFlowBranchItem{},
			},
		},
		Decisions: []*genhighbay.StudioDecisionItem{
			{
				Key:    "keep_sse_timeline",
				Prompt: "How should live incident timeline updates reach responders?",
				Options: []*genhighbay.StudioDecisionOptionItem{
					{
						Label:              "Stream timeline over HTTP SSE",
						NoStructuralChange: true,
						Deltas:             []*genhighbay.StudioProposedDeltaItem{},
					},
				},
			},
			{
				Key:    "rollback_gate",
				Prompt: "Where should confirmed rollback audit records be stored?",
				Options: []*genhighbay.StudioDecisionOptionItem{
					{
						Label:              "Record confirmed rollbacks in audit_sink",
						NoStructuralChange: false,
						Deltas: []*genhighbay.StudioProposedDeltaItem{
							{
								Op:            "adds_container",
								Target:        "audit_sink",
								ContainerKind: &svcKind,
							},
						},
					},
					{
						Label:  "Two-person hardware key quorum",
						Draft:  true,
						Deltas: []*genhighbay.StudioProposedDeltaItem{},
					},
				},
			},
		},
		ServiceContracts: []*genhighbay.StudioServiceContractItem{
			{
				ServiceKey:   "intake",
				ContainerKey: &intakeKey,
				AreaKeys:     []string{areaIngest},
				Transports:   []string{"http", "sse"},
				Methods:      []*genhighbay.StudioMethodSummaryItem{},
				Agents:       []*genhighbay.AgentPolicyItem{},
			},
			{
				ServiceKey:   "commander",
				ContainerKey: &commanderKey,
				AreaKeys:     []string{areaMitigate},
				Transports:   []string{"grpc"},
				Methods:      []*genhighbay.StudioMethodSummaryItem{},
				Agents:       []*genhighbay.AgentPolicyItem{},
			},
		},
		Structural: designeval.StructuralSnapshot{
			Containers: map[string]designeval.ContainerSnap{
				"intake":    {Kind: "service", Fingerprint: "fp-intake"},
				"commander": {Kind: "service", Fingerprint: "fp-commander"},
			},
			Calls:         map[string]designeval.CallSnap{},
			Streams:       map[string]bool{},
			Confirmations: map[string]bool{},
			AreaContainers: map[string]string{
				"alert_ingestion":       "intake",
				"autonomous_mitigation": "commander",
			},
		},
	}
}

// studioCP1Analysis returns a minimal valid CP1Analysis for Studio tests.
func studioCP1Analysis() *genhighbay.CP1Analysis {
	return &genhighbay.CP1Analysis{
		Summary:     "Correlate paging alerts and gate canary rollbacks on responder confirmation.",
		Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
		Examples: []*genhighbay.CP1AnalysisExample{
			{
				Scenario:         "Confirmed rollback executes after alert correlation",
				InputSummary:     "5xx spike webhook + responder confirmation",
				ExpectedOutcome:  "Deploy controller rolls back canary and records timeline event",
				VerificationKind: "deterministic",
			},
		},
		PreservedBehaviors: []string{},
	}
}

// studioCP1RevisionAnalysis preserves priorExamples in a CP1RevisionAnalysis.
func studioCP1RevisionAnalysis(priorExamples []*genhighbay.ExampleItem) *genhighbay.CP1RevisionAnalysis {
	items := make([]*genhighbay.CP1RevisionAnalysisExample, 0, len(priorExamples))
	for _, ex := range priorExamples {
		id := ex.ID
		items = append(items, &genhighbay.CP1RevisionAnalysisExample{
			PriorID:          &id,
			Scenario:         ex.Scenario,
			InputSummary:     ex.InputSummary,
			ExpectedOutcome:  ex.ExpectedOutcome,
			VerificationKind: ex.VerificationKind,
		})
	}
	return &genhighbay.CP1RevisionAnalysis{
		Summary:            "Correlate paging alerts and gate canary rollbacks on responder confirmation.",
		Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
		Examples:           items,
		RemovedExampleIds:  []string{},
		PreservedBehaviors: []string{},
	}
}

// findAnswerByKey looks up a DecisionAnswerStateItem by DecisionKey.
func findAnswerByKey(items []*genhighbay.DecisionAnswerStateItem, key string) *genhighbay.DecisionAnswerStateItem {
	for _, item := range items {
		if item != nil && item.DecisionKey == key {
			return item
		}
	}
	return nil
}
