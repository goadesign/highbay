// This file tests System Studio Agreement gate invariants, AnswerDecision
// durability before messaging guide, unfinished draft Flow exemptions,
// multi-service Day-2 Flow/Example coverage requirements, and cross-card
// workspace refresh_story isolation.
package controlplane

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// TestStudioAnswerDurabilityUnfinishedDraftsAndDay2Gate verifies that:
// (1) AnswerDecision persists the revision-bound answer before messaging guide
// and sends nothing on a stale request_revision conflict;
// (2) Unfinished draft Flows with unbound notes/decisions do not block Agreement
// when another Flow is complete;
// (3) Day-2 service edits require every changed service to be exercised by a
// new/updated Flow structure or Example (even if an unrelated Flow also changed); and
// (4) Failed workspace refresh_story blocks the active proposal identically in
// GetStudioSnapshot and ConfirmIntent without contaminating older proposals.
func TestStudioAnswerDurabilityUnfinishedDraftsAndDay2Gate(t *testing.T) {
	t.Parallel()

	var cp *ControlPlane
	var answerSavedBeforeSend bool
	team := &teamServiceFixture{}
	team.send = func(ctx context.Context, p *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
		if change, ok := p.Context.AsRefineChange(); ok {
			snap, err := cp.GetStudioSnapshot(
				WithPrincipal(ctx, Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser}),
				&genhighbay.GetStudioSnapshotPayload{ChangeID: &change.ChangeID, RequestRevision: &change.RequestRevision},
			)
			if err == nil {
				for _, answer := range snap.DecisionAnswers {
					if strings.Contains(p.Text, answer.DecisionKey) && strings.Contains(p.Text, answer.Answer) {
						answerSavedBeforeSend = true
					}
				}
			}
		}
		return fixtureTeamMessage(p.Text), nil
	}
	cp = pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: team},
	})
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})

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
	intakeArea := "alert_ingestion"
	// Add a finished intake-only flow AND an unfinished draft flow: editing an
	// intake-only flow must NOT bypass the Day-2 Example requirement on commander!
	after.Flows = append(after.Flows,
		&genhighbay.StudioFlowItem{
			Key:      "intake_health_ping",
			Title:    "Intake health check flow",
			Complete: true,
			Steps: []*genhighbay.StudioFlowStepItem{
				{
					Key:       "ping_arrives",
					Kind:      "trigger",
					AreaKey:   &intakeArea,
					Summary:   "Health ping arrives at intake",
					IsOutcome: true,
				},
			},
		},
		&genhighbay.StudioFlowItem{
			Key:      escalateKey,
			Title:    "Draft secondary escalation",
			Complete: false,
			Steps:    []*genhighbay.StudioFlowStepItem{{Key: "draft_step", Kind: "trigger", Summary: "Draft"}},
		},
	)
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
	baselineProvenance := fixtureStoryProvenance(t, cp)
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes = map[storyRefreshKey]*storyRefreshOp{
		{owner: studioOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}: {
			id:             opIDBase,
			state:          storyRefreshStateSucceeded,
			evalOutcome:    baseline.Outcome,
			snapshotDigest: "snap-day1-baseline",
			files:          decodeFixtureDesign(t, encodedBaseline, "module example.com/studio\n"),
			architecture:   &savedArchitecture{DesignDigest: strings.Repeat("a", 64)},
			madeFrom:       baselineProvenance,
			designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
			systemEval:     baseline,
		},
	}
	cp.storyRefreshMu.Unlock()

	day1Card, err := proposeWithBriefFixture(t, cp, guideCtx, &genhighbay.ProposeChangePayload{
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
	firstProvenance := fixtureStoryProvenance(t, cp)
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes[storyRefreshKey{owner: studioOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}] = &storyRefreshOp{
		id:             opID,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    after.Outcome,
		snapshotDigest: "snap-day2-missing-example",
		files:          decodeFixtureDesign(t, encodedAfter, "module example.com/studio\n"),
		architecture:   &savedArchitecture{DesignDigest: strings.Repeat("a", 64)},
		madeFrom:       firstProvenance,
		designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
		systemEval:     after,
	}
	cp.storyRefreshMu.Unlock()

	card, err := cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         confirmedDay1.ChangeID,
		RequestRevision:  confirmedDay1.RequestRevision,
		Prompt:           "Tighten commander rollback confirmation timeout",
		RevisionNote:     "Updated commander timeout policy, added intake_health_ping, and started draft escalate flow",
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
		Answer:          genhighbay.NewAnswerSelectedOption("Voice call"),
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
		Answer:          genhighbay.NewAnswerSelectedOption("Voice call"),
	})
	require.NoError(t, err)
	assert.True(t, answerSavedBeforeSend, "accepted Decision answer must be saved before messaging guide")

	// Agreement exempts unfinished flow "escalate" AND catches that Day-2 changed
	// service "commander" still lacks a Flow/Example exercising commander even
	// though unrelated intake-only flow "intake_health_ping" was added!
	_, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: proposedRev,
		Answers:         map[string]string{},
		Examples:        card.ProposedRevision.Examples,
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, `Day-2 change modifies service "commander"`)

	// Adding a Flow Example on finished Flow "auto_triage_and_rollback" (exercising commander) unblocks Agreement!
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
	afterWithExample.Flows = []*genhighbay.StudioFlowItem{&flowCopy, after.Flows[1], after.Flows[2]}

	opID2 := "efefefefefefefefefefefefefefefef"
	exampleProvenance := fixtureStoryProvenance(t, cp)
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes[storyRefreshKey{owner: studioOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}] = &storyRefreshOp{
		id:             opID2,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    afterWithExample.Outcome,
		snapshotDigest: "snap-day2-with-example",
		files:          decodeFixtureDesign(t, encodedAfter, "module example.com/studio\n"),
		architecture:   &savedArchitecture{DesignDigest: strings.Repeat("a", 64)},
		madeFrom:       exampleProvenance,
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

	// A failed workspace refresh_story blocks BOTH GetStudioSnapshot.Agreement and ConfirmIntent on the active proposal!
	seedFailedStudioRefreshOp(t, cp, studioOwner, "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0", "design/stories/incidents.go:18: syntax error")
	snapFailedOp, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &revised.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, snapFailedOp.Agreement)
	assert.Equal(t, "blocked", snapFailedOp.Agreement.State)
	require.NotEmpty(t, snapFailedOp.Agreement.Blockers)
	assert.Equal(t, "evaluation_failed", snapFailedOp.Agreement.Blockers[0].Kind)

	_, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        revised.ChangeID,
		RequestRevision: revised.ProposedRevision.RequestRevision,
		Answers:         map[string]string{},
		Examples:        revised.ProposedRevision.Examples,
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, snapFailedOp.Agreement.Blockers[0].Message)

	// Restore the succeeded refresh op and confirm Agreement cleanly.
	finalProvenance := fixtureStoryProvenance(t, cp)
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes[storyRefreshKey{owner: studioOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}] = &storyRefreshOp{
		id:             opID2,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    afterWithExample.Outcome,
		snapshotDigest: "snap-day2-with-example",
		files:          decodeFixtureDesign(t, encodedAfter, "module example.com/studio\n"),
		architecture:   &savedArchitecture{DesignDigest: strings.Repeat("a", 64)},
		madeFrom:       finalProvenance,
		designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
		systemEval:     &afterWithExample,
	}
	cp.storyRefreshMu.Unlock()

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

	// Propose two independent cards A then B, fail workspace refresh_story while
	// drafting B, and then submit a Skeptic review on A (updating A.SavedAt).
	// B must remain blocked by the failed refresh while A becomes ready!
	skepticCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "skeptic-1", Kind: CallerSkeptic})
	evalClean := baseStudioSystemEval()
	evalClean.Decisions = nil
	opCardA := seedStudioRefreshOp(t, cp, studioOwner, "66666666666666666666666666666667", "card-a", evalClean)
	cardA, err := proposeWithBriefFixture(t, cp, guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-draft-seq-a",
		Prompt:           "Independent proposal A",
		StoryRefreshOpID: &opCardA,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	opCardB := seedStudioRefreshOp(t, cp, studioOwner, "77777777777777777777777777777778", "card-b", evalClean)
	cardB, err := proposeWithBriefFixture(t, cp, guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-draft-seq-b",
		Prompt:           "Newer active proposal B",
		StoryRefreshOpID: &opCardB,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	seedFailedStudioRefreshOp(t, cp, studioOwner, "88888888888888888888888888888889", "design/stories/incidents.go:42: broken draft B")
	_, err = cp.SubmitDesignReview(skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.SkepticRecheckInput{},
		ChangeID:         cardA.ChangeID,
		ReviewedRevision: cardA.RequestRevision,
		Findings:         []*genhighbay.SkepticFindingInput{},
	})
	require.NoError(t, err)

	snapA, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &cardA.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, snapA.Agreement)
	assert.Equal(t, "ready", snapA.Agreement.State, "Skeptic review updating A.SavedAt must not transfer B's failed draft refresh onto A")

	snapB, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &cardB.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, snapB.Agreement)
	assert.Equal(t, "blocked", snapB.Agreement.State, "active draft target B must stay blocked by the failed workspace refresh")
	_, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        cardB.ChangeID,
		RequestRevision: cardB.RequestRevision,
		Answers:         map[string]string{},
		Examples:        cardB.Examples,
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, "broken draft B")
}

// seedStudioRefreshOp records a succeeded in-memory storyRefreshOp carrying sysEval.
func seedStudioRefreshOp(
	t *testing.T,
	cp *ControlPlane,
	owner, opID, tag string,
	sysEval *designeval.SystemEvaluation,
) string {
	t.Helper()
	return seedStudioAuthoredRefreshOp(t, cp, owner, opID, tag, sysEval, map[string]string{
		"design/stories/incidents.go": fmt.Sprintf("package stories // %s\n", tag),
	})
}

// seedStudioAuthoredRefreshOp lets tests vary the actual authored files
// independently of the evaluated service contracts and flows.
func seedStudioAuthoredRefreshOp(
	t *testing.T, cp *ControlPlane, owner, opID, tag string,
	sysEval *designeval.SystemEvaluation, files map[string]string,
) string {
	t.Helper()
	encoded, err := designSourceFromModuleSnapshot(files)
	require.NoError(t, err)
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	key := storyRefreshKey{
		owner:        owner,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
	}
	provenance := fixtureStoryProvenance(t, cp)
	cp.storyRefreshMu.Lock()
	if cp.storyRefreshes == nil {
		cp.storyRefreshes = make(map[storyRefreshKey]*storyRefreshOp)
	}
	cp.storyRefreshes[key] = &storyRefreshOp{
		id:             opID,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    sysEval.Outcome,
		snapshotDigest: "snap-" + tag,
		files:          decodeFixtureDesign(t, encoded, "module example.com/studio\n"),
		architecture:   &savedArchitecture{DesignDigest: strings.Repeat("a", 64)},
		madeFrom:       provenance,
		designDeps:     map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"},
		stories:        cloneStorySummaries(sysEval.Stories),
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
// NoStructuralChange and one with both DraftOption and multi-delta Option).
func baseStudioSystemEval() *designeval.SystemEvaluation {
	intakeKey := "intake"
	commanderKey := "commander"
	areaIngest := "alert_ingestion"
	areaMitigate := "autonomous_mitigation"
	descIngest := "Ingests webhook alerts and serves timeline SSE."
	descMitigate := "Proposes confirmed canary rollbacks."
	flowDesc := "End-to-end incident flow."
	svcKind := "service"
	auditKey := "audit_sink"
	recordOp := "record_rollback"
	grpcProto := "grpc"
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
						Key:         "webhook_arrives",
						Kind:        "trigger",
						AreaKey:     &areaIngest,
						Summary:     "Alert webhook arrives",
						Assumptions: []string{},
						After:       []string{},
						Calls:       []*genhighbay.StudioFlowCallItem{{ServiceKey: "intake", Operation: "ingest_alert"}},
						Publishes:   []*genhighbay.StudioFlowStreamEventItem{},
						Dispatches:  []*genhighbay.StudioFlowPoolJobItem{},
						Processes:   []*genhighbay.StudioFlowPoolJobItem{},
					},
					{
						Key:         "rollback_executed",
						Kind:        "reaction",
						AreaKey:     &areaMitigate,
						Summary:     "Confirmed canary rollback completes",
						Assumptions: []string{},
						IsOutcome:   true,
						After:       []string{"webhook_arrives"},
						Calls:       []*genhighbay.StudioFlowCallItem{},
						Publishes:   []*genhighbay.StudioFlowStreamEventItem{},
						Dispatches:  []*genhighbay.StudioFlowPoolJobItem{},
						Processes:   []*genhighbay.StudioFlowPoolJobItem{},
					},
				},
				Branches: []*genhighbay.StudioFlowBranchItem{},
			},
		},
		Decisions: []*genhighbay.StudioDecisionItem{
			{
				Key:     "keep_sse_timeline",
				FlowKey: "auto_triage_and_rollback",
				Prompt:  "How should live incident timeline updates reach responders?",
				Options: []*genhighbay.StudioDecisionOptionItem{
					{
						Label:              "Stream timeline over HTTP SSE",
						Commitment:         new("Send live timeline updates to incident responders."),
						NoStructuralChange: true,
						Deltas:             []*genhighbay.StudioProposedDeltaItem{},
					},
				},
			},
			{
				Key:     "rollback_gate",
				FlowKey: "auto_triage_and_rollback",
				Prompt:  "Where should confirmed rollback audit records be stored?",
				Options: []*genhighbay.StudioDecisionOptionItem{
					{
						Label:              "Record confirmed rollbacks in audit_sink",
						Commitment:         new("Keep an audit entry for every confirmed rollback."),
						NoStructuralChange: false,
						Deltas: []*genhighbay.StudioProposedDeltaItem{
							{
								Op:            "adds_container",
								Target:        "audit_sink",
								ContainerKind: &svcKind,
							},
							{
								Op:        "adds_call",
								Target:    "commander",
								Detail:    &auditKey,
								Operation: &recordOp,
								Transport: &grpcProto,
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
				Methods:      []*genhighbay.StudioMethodItem{},
				Agents:       []*genhighbay.AgentPolicyItem{},
			},
			{
				ServiceKey:   "commander",
				ContainerKey: &commanderKey,
				AreaKeys:     []string{areaMitigate},
				Transports:   []string{"grpc"},
				Methods:      []*genhighbay.StudioMethodItem{},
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

// TestStudioAgreementBlocksIncompleteC4Notation confirms that the existing
// gate shows the notation finding and accepts the corrected revision.
func TestStudioAgreementBlocksIncompleteC4Notation(t *testing.T) {
	key := "reference_catalog"
	message := `"Reference catalog" in Services has no description. Add one sentence saying what it does.`
	draft := storedRevision{
		skepticStatus: skepticStatusReviewed,
		systemEval: &designeval.SystemEvaluation{
			Outcome:          designeval.OutcomeSucceededWithDiagnostics,
			ServiceContracts: []*genhighbay.StudioServiceContractItem{{ServiceKey: "catalog"}},
			Flows:            []*genhighbay.StudioFlowItem{{Key: "find_an_edition", Complete: true}},
			Diagnostics: []*genhighbay.StudioDesignDiagnosticItem{{
				Code: "incomplete_c4_notation", TargetKey: &key, Message: message,
			}},
		},
	}
	_, err := validateStudioAgreementGate(draft, nil, nil, nil, "", "", false)
	assert.ErrorContains(t, err, message)

	draft.systemEval.Outcome = designeval.OutcomeSucceeded
	draft.systemEval.Diagnostics = nil
	status, err := validateStudioAgreementGate(draft, nil, nil, nil, "", "", false)
	assert.NoError(t, err)
	assert.Equal(t, skepticStatusReviewed, status)
}
