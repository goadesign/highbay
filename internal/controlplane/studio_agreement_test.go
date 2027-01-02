// This file tests System Studio Agreement gate invariants, AnswerDecisions
// durability in the Design updates queue, unfinished draft Flow exemptions,
// multi-service Day-2 Flow/Example coverage requirements, and cross-card
// workspace refresh_story isolation.
package controlplane

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testchange"
)

// TestStudioComparisonBaselinePresentationAndState locks the two settled
// contracts a baseline serves at once: presentation (compared_with follows
// Flow completeness, so a zero-Flow starter presents a first walkthrough)
// and affected-service comparison (the evaluation is kept either way).
func TestStudioComparisonBaselinePresentationAndState(t *testing.T) {
	t.Parallel()
	cp := &ControlPlane{}
	commit := "0123456789abcdef0123456789abcdef01234567"
	record := storedChangeCard{}

	zeroFlow := storedRevision{
		baselineEval:         personTestEval(nil),
		baselineDesignCommit: "tree1",
		baselineCommit:       commit,
	}
	zeroFlow.baselineEval.Flows = nil
	baseline, err := cp.studioComparisonBaseline(t.Context(), record, zeroFlow, false)
	require.NoError(t, err)
	assert.Equal(t, baselineEvaluated, baseline.state)
	assert.Same(t, zeroFlow.baselineEval, baseline.evaluation,
		"evaluated services survive for the affected comparison")
	assert.Equal(t, "none", baseline.comparedWith,
		"no complete Flow presents a first walkthrough, as settled earlier")
	assert.Empty(t, baseline.projectCommit)

	complete := storedRevision{
		baselineEval:         personTestEval(nil),
		baselineDesignCommit: "tree1",
		baselineCommit:       commit,
	}
	baseline, err = cp.studioComparisonBaseline(t.Context(), record, complete, false)
	require.NoError(t, err)
	assert.Equal(t, baselineEvaluated, baseline.state)
	assert.Equal(t, "base_commit", baseline.comparedWith)
	assert.Equal(t, commit, baseline.projectCommit)
}

// TestReconciledAgreementSelectsCoverageAndKeepsDesignChanges checks that a
// verified replacement uses the committed Flow baseline while the person still
// sees the change against the earlier Agreement.
func TestReconciledAgreementSelectsCoverageAndKeepsDesignChanges(t *testing.T) {
	t.Parallel()
	cp := &ControlPlane{}
	agreed := storedChangeCard{
		card: &genhighbay.ChangeCard{
			Status: StatusConfirmed, Prompt: "Record the receipt.", RequestRevision: strings.Repeat("a", 64),
		},
		designCommit: "agreed-design",
		systemEval:   personTestEval(nil),
	}
	commit := strings.Repeat("b", 40)
	for _, tc := range []struct {
		name, prompt, proof string
		wantProject         bool
	}{
		{"recorded successor", agreed.card.Prompt, agreed.card.RequestRevision, true},
		{"ordinary amendment", agreed.card.Prompt, "", false},
		{"changed request", "Remove the receipt.", agreed.card.RequestRevision, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := storedRevision{
				card: &genhighbay.ChangeCard{Status: StatusNeedsConfirmation, Prompt: tc.prompt},
				madeFrom: &madeFromSnapshot{
					Start: madeFromStart{Write: 1, ProjectCommit: commit}, ReconcilesAgreement: tc.proof,
				},
				baselineEval: personTestEval(nil), baselineDesignCommit: "landed-design", baselineCommit: commit,
			}
			baseline, err := cp.studioDesignComparison(t.Context(), agreed, next, true)
			require.NoError(t, err)
			assert.Equal(t, "confirmed_revision", baseline.forDesignChanges().comparedWith)
			assert.Equal(t, agreed.designCommit, baseline.forDesignChanges().designCommit)
			if tc.wantProject {
				assert.Equal(t, "base_commit", baseline.comparedWith)
				assert.Same(t, next.baselineEval, baseline.evaluation)
			} else {
				assert.Same(t, agreed.systemEval, baseline.evaluation)
			}
		})
	}
}

// TestStudioSpecificationChangeNeedsExistingFinishedFlow requires evidence
// for the affected service, even when no public contract changed.
func TestStudioSpecificationChangeNeedsExistingFinishedFlow(t *testing.T) {
	t.Parallel()
	baseline := baseStudioSystemEval()
	baseline.Flows = []*genhighbay.StudioFlow{{
		Key:      "intake_ping",
		Story:    "Incident response",
		Complete: true,
		Steps: []*genhighbay.StudioFlowStep{{
			Key:       "ping_arrives",
			AreaKey:   new("alert_ingestion"),
			UsesTools: []string{},
		}},
	}}
	changes := designeval.ChangedServices(baseline, baseline, []string{"docs/design/commander.md"})
	require.Equal(t, []designeval.ServiceChange{{ServiceKey: "commander", CanReuseFlow: true}}, changes)
	require.ErrorContains(t, checkStudioFlowEvidence(workflowOf(baseline), flowWorkflowOf(baseline), changes, false), `Day-2 change modifies service "commander"`)
}

// TestStudioAnswerDurabilityUnfinishedDraftsAndDay2Gate verifies that:
// (1) AnswerDecisions saves the revision-bound choice in Design updates
// and saves nothing on a stale request_revision conflict;
// (2) Unfinished draft Flows with unbound notes/decisions do not block Agreement
// when another Flow is complete;
// (3) Day-2 service edits require every changed service to be exercised by a
// new/updated Flow structure or Example (even if an unrelated Flow also changed); and
// (4) Failed workspace refresh_story blocks the active proposal identically in
// GetStudioSnapshot and ConfirmIntent without contaminating older proposals.
func TestStudioAnswerDurabilityUnfinishedDraftsAndDay2Gate(t *testing.T) {
	t.Parallel()

	team := &teamServiceFixture{}
	cp := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: team},
	})
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})

	baseline := baseStudioSystemEval()
	baseline.Decisions = nil
	after := baseStudioSystemEval()
	after.Decisions = []*genhighbay.StudioDecision{
		{
			Key:     "draft_escalation_channel",
			FlowKey: "escalate",
			Prompt:  "Which paging channel should secondary escalation use?",
			Options: []*genhighbay.StudioDecisionOption{{Label: "Voice call", Draft: true}},
		},
	}
	escalateKey := "escalate"
	intakeArea := "alert_ingestion"
	// Add a finished intake-only flow AND an unfinished draft flow: editing an
	// intake-only flow must NOT bypass the Day-2 Example requirement on commander!
	after.Flows = append(after.Flows,
		&genhighbay.StudioFlow{
			Key:      "intake_health_ping",
			Title:    "Intake health check flow",
			Story:    "Incident response",
			Complete: true,
			Steps: []*genhighbay.StudioFlowStep{
				{
					Key:       "ping_arrives",
					Kind:      "trigger",
					AreaKey:   &intakeArea,
					Summary:   "Health ping arrives at intake",
					IsOutcome: true,
					UsesTools: []string{},
				},
			},
		},
		&genhighbay.StudioFlow{
			Key:      escalateKey,
			Title:    "Draft secondary escalation",
			Story:    "Incident response",
			Complete: false,
			Steps:    []*genhighbay.StudioFlowStep{{Key: "draft_step", Kind: "trigger", Summary: "Draft", UsesTools: []string{}}},
		},
	)
	after.Diagnostics = []*genhighbay.StudioDesignDiagnostic{
		{
			Code:      "unresolved_key",
			FlowKey:   &escalateKey,
			StepKey:   new("draft_step"),
			TargetKey: &escalateKey,
			Message:   `Step "draft_step" in flow "escalate" needs a declared Model Container.`,
		},
	}
	after.Outcome = designeval.OutcomeSucceededWithDiagnostics
	for _, service := range after.ServiceContracts {
		if service.ServiceKey == "commander" {
			service.Methods = append(service.Methods, &genhighbay.StudioMethod{
				Name: "TimeoutStatus", ExposureKey: "grpc:TimeoutStatus", Kind: "grpc",
			})
		}
	}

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

	day1Card, err := proposeWithBriefFixture(t, cp, guideCtx, "Initial incidents triage and rollback system", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-day2",
		StoryRefreshOpID: &opIDBase,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	confirmedDay1, err := confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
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

	card, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         confirmedDay1.ChangeID,
		RequestRevision:  confirmedDay1.RequestRevision,
		Prompt:           "Tighten commander rollback confirmation timeout",
		RevisionNote:     "Updated commander timeout policy, added intake_health_ping, and started draft escalate flow",
		StoryRefreshOpID: &opID,
		Analysis:         studioCP1RevisionAnalysis(confirmedDay1.Examples),
	}))
	require.NoError(t, err)
	require.NotNil(t, card.ProposedRevision)
	proposedRev := card.ProposedRevision.RequestRevision

	// Stale request_revision on AnswerDecisions fails with conflict BEFORE sending any team message.
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: "0000000000000000000000000000000000000000000000000000000000000000",
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "draft_escalation_channel",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Voice call"),
		}},
	})
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName())
	assert.Nil(t, team.sent, "stale request_revision must never send an instruction to guide")

	// A valid answer is readable in the owner's queue. Cancel this exploratory
	// update before exercising the independent Day-2 Agreement gate.
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: proposedRev,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "draft_escalation_channel",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Voice call"),
		}},
	})
	require.NoError(t, err)
	withAnswer := mustGetChange(t, cp, userCtx, card.ChangeID)
	require.Len(t, withAnswer.DesignUpdates.Items, 1)
	item := withAnswer.DesignUpdates.Items[0]
	accepted, ok := item.Input.AsAnswer()
	require.True(t, ok)
	require.Len(t, accepted.Choices, 1)
	assert.Equal(t, "Voice call", accepted.Choices[0].Answer)
	_, err = cp.CancelDesignUpdate(userCtx, &genhighbay.CancelDesignUpdatePayload{ChangeID: card.ChangeID, UpdateID: item.UpdateID})
	require.NoError(t, err)

	// Agreement exempts unfinished flow "escalate" AND catches that Day-2 changed
	// service "commander" still lacks a Flow/Example exercising commander even
	// though unrelated intake-only flow "intake_health_ping" was added!
	_, err = confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: proposedRev,
		Answers:         map[string]string{},
		Examples:        card.ProposedRevision.Examples,
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, `Day-2 change modifies service "commander"`)
	workspace, err := cp.GetWorkspace(userCtx)
	require.NoError(t, err)
	assert.False(t, slices.ContainsFunc(workspace.ReadyProposals, func(proposal *genhighbay.WorkspaceProposal) bool {
		return proposal.ChangeID == card.ChangeID
	}))
	assert.False(t, slices.ContainsFunc(workspace.Waiting, func(attention *genhighbay.WorkspaceAttention) bool {
		proposal, ok := attention.Request.AsProposal()
		return ok && proposal.ChangeID == card.ChangeID
	}), "the Architect owes evidence for this contract change")

	// Adding a Flow Example on finished Flow "auto_triage_and_rollback" (exercising commander) unblocks Agreement!
	afterWithExample := *after
	flowCopy := *after.Flows[0]
	flowCopy.Examples = []*genhighbay.StudioFlowExample{
		{
			Key:              "commander_timeout_expiry",
			Title:            "Expired confirmation window cancels rollback",
			Input:            "Alert spike + 15m responder silence",
			Expect:           "Mitigation cancelled without rollback call",
			VerificationKind: "deterministic",
		},
	}
	afterWithExample.Flows = []*genhighbay.StudioFlow{&flowCopy, after.Flows[1], after.Flows[2]}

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

	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         card.ChangeID,
		RequestRevision:  proposedRev,
		Prompt:           "Tighten commander rollback confirmation timeout",
		RevisionNote:     "Added commander_timeout_expiry Example on auto_triage_and_rollback",
		StoryRefreshOpID: &opID2,
		Analysis:         studioCP1RevisionAnalysis(card.ProposedRevision.Examples),
	}))
	require.NoError(t, err)
	require.NotNil(t, revised.ProposedRevision)

	snapWithExample, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &revised.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, snapWithExample.Agreement)
	assert.Equal(t, "skeptic_running", snapWithExample.Agreement.State)
	require.Len(t, snapWithExample.Agreement.Blockers, 1)
	assert.Equal(t, "skeptic_running", snapWithExample.Agreement.Blockers[0].Kind)

	// Service/C4 diagnostics whose target_key happens to share an unfinished Flow's name (FlowKey == nil) are NEVER exempt!
	assert.False(t, isExemptUnfinishedFlowDiagnostic(&genhighbay.StudioDesignDiagnostic{
		Code:      "unresolved_key",
		TargetKey: &escalateKey,
		Message:   `Model relationship calls escalate.notify, which is not mounted.`,
	}, map[string]bool{escalateKey: true}))

	// A failed workspace refresh_story blocks BOTH GetStudioSnapshot.Agreement and ConfirmIntent on the active proposal!
	seedFailedStudioRefreshOp(t, cp, studioOwner, "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0", "compile_error", "design/stories/incidents.go:18: syntax error")
	snapFailedOp, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &revised.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, snapFailedOp.Agreement)
	assert.Equal(t, "blocked", snapFailedOp.Agreement.State)
	require.NotEmpty(t, snapFailedOp.Agreement.Blockers)
	assert.Equal(t, "evaluation_failed", snapFailedOp.Agreement.Blockers[0].Kind)

	_, err = confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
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

	agreedDay2, err := confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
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
	cardA, err := proposeWithBriefFixture(t, cp, guideCtx, "Independent proposal A", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-draft-seq-a",
		StoryRefreshOpID: &opCardA,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	opCardB := seedStudioRefreshOp(t, cp, studioOwner, "77777777777777777777777777777778", "card-b", evalClean)
	cardB, err := proposeWithBriefFixture(t, cp, guideCtx, "Newer active proposal B", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-draft-seq-b",
		StoryRefreshOpID: &opCardB,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	seedFailedStudioRefreshOp(t, cp, studioOwner, "88888888888888888888888888888889", "compile_error", "design/stories/incidents.go:42: broken draft B")
	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         cardA.ChangeID,
		ReviewedRevision: cardA.RequestRevision,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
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
	workspace, err = cp.GetWorkspace(userCtx)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(workspace.ReadyProposals, func(proposal *genhighbay.WorkspaceProposal) bool {
		return proposal.ChangeID == cardA.ChangeID
	}))
	assert.False(t, slices.ContainsFunc(workspace.Waiting, func(attention *genhighbay.WorkspaceAttention) bool {
		proposal, ok := attention.Request.AsProposal()
		return ok && proposal.ChangeID == cardB.ChangeID
	}), "the Architect owns the active evaluation failure")
	_, err = confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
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

// seedStudioAuthoredRefreshOp uses synthetic evaluation results and authored
// files with the draft record current when the test supplies them.
func seedStudioAuthoredRefreshOp(
	t *testing.T, cp *ControlPlane, owner, opID, tag string,
	sysEval *designeval.SystemEvaluation, files map[string]string,
) string {
	t.Helper()
	files = maps.Clone(files)
	if _, supplied := files["go.mod"]; !supplied {
		files["go.mod"] = "module example.com/studio\n"
	}
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	key := storyRefreshKey{
		owner:        owner,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
	}
	list := fixtureDraftProvenance(t, cp)
	provenance := list.snapshot()
	designDeps := map[string]string{"goa.design/goa/v3": "v3.26.2#h1:test"}
	maps.Copy(designDeps, sysEval.DesignDeps)
	cp.storyRefreshMu.Lock()
	if cp.storyRefreshes == nil {
		cp.storyRefreshes = make(map[storyRefreshKey]*storyRefreshOp)
	}
	cp.storyRefreshes[key] = &storyRefreshOp{
		id:             opID,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    sysEval.Outcome,
		snapshotDigest: "snap-" + tag,
		files:          files,
		architecture:   &savedArchitecture{DesignDigest: strings.Repeat("a", 64)},
		madeFrom:       &provenance,
		listWrite:      list.Write,
		designDeps:     designDeps,
		stories:        cloneStorySummaries(sysEval.Stories),
		systemEval:     sysEval,
	}
	cp.storyRefreshMu.Unlock()
	return opID
}

// seedFailedStudioRefreshOp records a failed in-memory storyRefreshOp with diagnostic.
func seedFailedStudioRefreshOp(t *testing.T, cp *ControlPlane, owner, opID, code, message string) {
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
		diagnostic:     &genhighbay.StudioDesignDiagnostic{Code: code, Message: message},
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
		Areas: []*genhighbay.StudioArea{
			{
				Key:          areaIngest,
				Title:        "Alert Ingestion",
				Story:        "Incident response",
				Description:  &descIngest,
				ContainerKey: &intakeKey,
				OwnedState:   []string{"incidents"},
			},
			{
				Key:          areaMitigate,
				Title:        "Autonomous Mitigation",
				Story:        "Incident response",
				Description:  &descMitigate,
				ContainerKey: &commanderKey,
				OwnedState:   []string{"mitigation_runs"},
			},
		},
		Flows: []*genhighbay.StudioFlow{
			{
				Key:         "auto_triage_and_rollback",
				Title:       "Correlate alert spike and gate rollback",
				Story:       "Incident response",
				Description: &flowDesc,
				Complete:    true,
				Steps: []*genhighbay.StudioFlowStep{
					{
						Key:         "webhook_arrives",
						Kind:        "trigger",
						AreaKey:     &areaIngest,
						Summary:     "Alert webhook arrives",
						Assumptions: []string{},
						After:       []string{},
						UsesTools:   []string{},
						Calls:       []*genhighbay.StudioFlowCall{{ServiceKey: "intake", Operation: "ingest_alert"}},
						Publishes:   []*genhighbay.StudioFlowStreamEvent{},
						Dispatches:  []*genhighbay.StudioFlowPoolJob{},
						Processes:   []*genhighbay.StudioFlowPoolJob{},
					},
					{
						Key:         "rollback_executed",
						Kind:        "reaction",
						AreaKey:     &areaMitigate,
						Summary:     "Confirmed canary rollback completes",
						Assumptions: []string{},
						IsOutcome:   true,
						After:       []string{"webhook_arrives"},
						UsesTools:   []string{},
						Calls:       []*genhighbay.StudioFlowCall{},
						Publishes:   []*genhighbay.StudioFlowStreamEvent{},
						Dispatches:  []*genhighbay.StudioFlowPoolJob{},
						Processes:   []*genhighbay.StudioFlowPoolJob{},
					},
				},
				Branches: []*genhighbay.StudioFlowBranch{},
			},
		},
		Decisions: []*genhighbay.StudioDecision{
			{
				Key:     "keep_sse_timeline",
				FlowKey: "auto_triage_and_rollback",
				Prompt:  "How should live incident timeline updates reach responders?",
				Options: []*genhighbay.StudioDecisionOption{
					{
						Label:              "Stream timeline over HTTP SSE",
						Commitment:         new("Send live timeline updates to incident responders."),
						NoStructuralChange: true,
						Deltas:             []*genhighbay.StudioProposedDelta{},
					},
				},
			},
			{
				Key:     "rollback_gate",
				FlowKey: "auto_triage_and_rollback",
				Prompt:  "Where should confirmed rollback audit records be stored?",
				Options: []*genhighbay.StudioDecisionOption{
					{
						Label:              "Record confirmed rollbacks in audit_sink",
						Commitment:         new("Keep an audit entry for every confirmed rollback."),
						NoStructuralChange: false,
						Deltas: []*genhighbay.StudioProposedDelta{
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
						Deltas: []*genhighbay.StudioProposedDelta{},
					},
				},
			},
		},
		ServiceContracts: []*genhighbay.StudioServiceContract{
			{
				ServiceKey:   "intake",
				ContainerKey: &intakeKey,
				Title:        "Incident Intake",
				AreaKeys:     []string{areaIngest},
				Transports:   []string{"http", "sse"},
				Methods:      []*genhighbay.StudioMethod{},
				Agents:       []*genhighbay.AgentPolicy{},
			},
			{
				ServiceKey:   "commander",
				ContainerKey: &commanderKey,
				Title:        "Incident Commander",
				AreaKeys:     []string{areaMitigate},
				Transports:   []string{"grpc"},
				Methods:      []*genhighbay.StudioMethod{},
				Agents:       []*genhighbay.AgentPolicy{},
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
func studioCP1RevisionAnalysis(priorExamples []*genhighbay.AcceptanceExample) *genhighbay.CP1RevisionAnalysis {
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
		QuestionEdits:      []*genhighbay.AmbiguityEdit{},
		Examples:           items,
		RemovedExampleIds:  []string{},
		PreservedBehaviors: []string{},
	}
}

// findAnswerByKey looks up a DecisionAnswerState by DecisionKey.
func findAnswerByKey(items []*genhighbay.DecisionAnswerState, key string) *genhighbay.DecisionAnswerState {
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
			ServiceContracts: []*genhighbay.StudioServiceContract{{ServiceKey: "catalog"}},
			Flows:            []*genhighbay.StudioFlow{{Key: "find_an_edition", Story: "Catalog discovery", Complete: true}},
			Diagnostics: []*genhighbay.StudioDesignDiagnostic{{
				Code: "incomplete_c4_notation", TargetKey: &key, Message: message,
			}},
		},
	}
	assessment := (decisionBasis{}).assessDecisions("", workflowOf(draft.systemEval), nil)
	_, err := validateStudioAgreementGate(draft, agreementWorkflowOf(draft.systemEval), assessment, studioBaseline{}, nil, "", nil, false)
	assert.ErrorContains(t, err, message)

	draft.systemEval.Outcome = designeval.OutcomeSucceeded
	draft.systemEval.Diagnostics = nil
	status, err := validateStudioAgreementGate(draft, agreementWorkflowOf(draft.systemEval), assessment, studioBaseline{}, nil, "", nil, false)
	assert.NoError(t, err)
	assert.Equal(t, skepticStatusReviewed, status)
}

// TestComputeStudioAgreementReadinessEvaluationKinds pins the evaluation
// blocker kinds: a running check is its own kind so the UI can write its own
// words for it, while every server message stays the Architect's actionable
// text.
func TestComputeStudioAgreementReadinessEvaluationKinds(t *testing.T) {
	running := computeAgreementFromWorkflow(storedRevision{}, nil, revisionDecisionAssessment{}, studioBaseline{}, nil, storyRefreshStateRunning, nil, nil)
	require.Len(t, running.Blockers, 1)
	assert.Equal(t, "evaluation_running", running.Blockers[0].Kind)
	assert.Equal(t, "system design evaluation is currently running; wait for it to finish before confirming Agreement", running.Blockers[0].Message)

	notRun := computeAgreementFromWorkflow(storedRevision{}, nil, revisionDecisionAssessment{}, studioBaseline{}, nil, storyRefreshStateNone, nil, nil)
	require.Len(t, notRun.Blockers, 1)
	assert.Equal(t, "evaluation_not_run", notRun.Blockers[0].Kind)
	assert.Equal(t, "system design has not been evaluated yet; run refresh_story before confirming Agreement", notRun.Blockers[0].Message)

	failed := computeAgreementFromWorkflow(storedRevision{}, nil, revisionDecisionAssessment{}, studioBaseline{}, nil, storyRefreshStateFailed,
		[]*genhighbay.StudioDesignDiagnostic{{Code: "compile_error", Message: "undefined: MissingStatusType"}}, nil)
	require.Len(t, failed.Blockers, 1)
	assert.Equal(t, "evaluation_failed", failed.Blockers[0].Kind)
	assert.Contains(t, failed.Blockers[0].Message, "undefined: MissingStatusType")

	succeeded := computeAgreementFromWorkflow(storedRevision{}, nil, revisionDecisionAssessment{}, studioBaseline{}, nil, storyRefreshStateSucceeded, nil, nil)
	for _, blocker := range succeeded.Blockers {
		assert.NotContains(t, blocker.Kind, "evaluation_")
	}
}
