// These tests verify ControlPlane.ReportProgress: caller role and handle come
// from authentication rather than model input, worker updates bind to the open
// build identity, and Tester progress is never returned on Builder endpoints.
package controlplane

import (
	"context"
	"os"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/server"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goa "goa.design/goa/v3/pkg"
)

// TestReportProgressDerivesCallerAndTrimsFields verifies that ReportProgress
// forwards the authenticated role, CallerID, program and terminal (never
// trusting payload identity), normalizes headline, step titles, detail, and
// next_step, and returns the owner's architect_replaced refusal as it is.
func TestReportProgressDerivesCallerAndTrimsFields(t *testing.T) {
	t.Parallel()
	var (
		gotRole     string
		gotCallerID string
		gotProgress *genhighbay.TeamRoleProgress
	)
	team := &teamServiceFixture{replacedProgram: strings.Repeat("a", 32)}
	team.recordProgress = func(role, callerID string, progress *genhighbay.TeamRoleProgress, _ *BuildWork) {
		gotRole = role
		gotCallerID = callerID
		gotProgress = progress
	}
	cp := newControlPlane(t, Options{
		WorkspaceDir: newShopModule(t, nil),
		Team:         &TeamBinding{Owner: "alice@example.com", Service: team},
	})

	detail := "  checking refund preconditions  "
	next := "  run refresh_story  "
	guideCtx := WithPrincipal(t.Context(), Principal{
		ID: "alice@example.com", CallerID: "guide-1234", Kind: CallerGuide, Program: strings.Repeat("b", 32),
		Terminal: "w1:t2",
	})
	res, err := cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		Stage:    "designing",
		Headline: "  Drafting refund flow  ",
		NextStep: &next,
		Steps: []*genhighbay.ProgressStep{
			{Title: "  Model refund trigger  ", Status: "done"},
			{Title: "  Verify rollback path  ", Status: "in_progress", Detail: &detail},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "guide", gotRole)
	assert.Equal(t, "guide-1234", gotCallerID)
	assert.Equal(t, "w1:t2", team.reportedTerminal, "the owner decides whether this terminal proves anything")
	require.NotNil(t, gotProgress)
	assert.Equal(t, "Drafting refund flow", res.Headline)
	require.NotNil(t, res.NextStep)
	assert.Equal(t, "run refresh_story", *res.NextStep)
	require.Len(t, res.Steps, 2)
	assert.Equal(t, "Verify rollback path", res.Steps[1].Title)
	require.NotNil(t, res.Steps[1].Detail)
	assert.Equal(t, "checking refund preconditions", *res.Steps[1].Detail)
	assert.NotEmpty(t, res.UpdatedAt)

	replacedCtx := WithPrincipal(t.Context(), Principal{
		ID: "alice@example.com", CallerID: "guide-1234", Kind: CallerGuide, Program: strings.Repeat("a", 32),
	})
	_, err = cp.ReportProgress(replacedCtx, &genhighbay.ReportProgressPayload{Stage: "designing", Headline: "Old work"})
	var refusal *goa.ServiceError
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, "architect_replaced", refusal.Name)
}

// TestReportProgressValidatesChangeOwnershipAndRejectsBlockedStatus proves
// code owns derivable change_id scoping (builders derive from or stay inside
// their open build, other roles reject unknown change IDs) and the generated
// schema forbids model-claimed "blocked" step statuses.
func TestReportProgressValidatesChangeOwnershipAndRejectsBlockedStatus(t *testing.T) {
	t.Parallel()
	var (
		recorded    int
		gotProgress *genhighbay.TeamRoleProgress
	)
	team := &teamServiceFixture{}
	team.recordProgress = func(_, _ string, progress *genhighbay.TeamRoleProgress, _ *BuildWork) {
		recorded++
		gotProgress = progress
	}
	cp := newBuildControlPlane(t, Options{
		Team: &TeamBinding{Owner: "alice@example.com", Service: team},
	})

	guideCtx := WithPrincipal(t.Context(), Principal{
		ID: "alice@example.com", CallerID: "guide-1234", Kind: CallerGuide,
	})
	builderCtx := WithPrincipal(t.Context(), Principal{
		ID: "alice@example.com", CallerID: "builder-1234", Kind: CallerBuilder,
	})

	// 1. Unknown change_id from Architect is rejected with not_found.
	unknown := "chg-does-not-exist"
	_, err := cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &unknown,
		Stage:    "designing",
		Headline: "Drafting unknown change",
	})
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "not_found", svcErr.GoaErrorName())
	assert.Equal(t, 0, recorded)

	// 2. Seed a saved unproposed Discover brief, two Change Cards, and an open build bound to chg-active.
	saveBriefFixture(t, cp, "alice@example.com", "chg-brief-only", "Add receipt delivery alerts")
	activeCard := buildableChange(t, cp, "chg-active")
	_ = buildableChange(t, cp, "chg-other")
	savedBuild := fixtureOpenBuild(t, cp, activeCard, buildRolesBuilderOnly)
	require.NoError(t, cp.cards.saveOpenBuild(savedBuild))

	// 2b. Architect reporting against a saved unproposed Discover brief succeeds.
	briefID := "chg-brief-only"
	res, err := cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &briefID,
		Stage:    "discovering",
		Headline: "Inspecting workspace for brief",
	})
	require.NoError(t, err)
	require.NotNil(t, res.ChangeID)
	assert.Equal(t, "chg-brief-only", *res.ChangeID)

	// 3. Architect reporting against a real saved change succeeds.
	validOther := "chg-other"
	res, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &validOther,
		Stage:    "designing",
		Headline: "Designing second change",
	})
	require.NoError(t, err)
	require.NotNil(t, res.ChangeID)
	assert.Equal(t, "chg-other", *res.ChangeID)

	// 4. Builder naming a foreign change outside the open build is rejected.
	beforeForeign := recorded
	_, err = cp.ReportProgress(builderCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &validOther,
		Stage:    "building",
		Headline: "Editing unrelated change",
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "unprocessable", svcErr.GoaErrorName())
	assert.Equal(t, beforeForeign, recorded)

	// 5. Builder omitting change_id derives the open build's change_id automatically.
	res, err = cp.ReportProgress(builderCtx, &genhighbay.ReportProgressPayload{
		Stage:    "building",
		Headline: "Implementing active build handlers",
	})
	require.NoError(t, err)
	require.NotNil(t, res.ChangeID)
	assert.Equal(t, "chg-active", *res.ChangeID)
	require.NotNil(t, gotProgress)
	require.NotNil(t, gotProgress.ChangeID)
	assert.Equal(t, "chg-active", *gotProgress.ChangeID)

	// 6. Generated HTTP schema validation rejects model-claimed "blocked" step status.
	title := "Wait on check"
	status := "blocked"
	body := &genhighbayhttp.ReportProgressRequestBody{
		Stage:    ptr("building"),
		Headline: ptr("Waiting on check"),
		Steps: []*genhighbayhttp.ProgressStepRequestBody{
			{Title: &title, Status: &status},
		},
	}
	require.Error(t, genhighbayhttp.ValidateReportProgressRequestBody(body), "ProgressStep.status must reject model-claimed blocked")
}

// TestRetireSettledDesignWorkThroughWorkspaceAndTeam verifies the single
// server-owned stateless retirement contract across GetWorkspace, GetTeam, and
// ProjectStatus:
//   - pending proposals keep completed Architect/Skeptic checklists and design
//     operation activity visible;
//   - agreement (ConfirmIntent) and merge retire completed pre-agreement AND
//     late post-agreement design checklists (discovering/designing/reviewing
//     with every step "done") and settled design operation activity while
//     preserving Builder work, completed verifying checklists on the same
//     agreed change, other active changes, pending briefs, and unbound work;
//   - unfinished amendment checklists (in_progress/pending) and plain 0-step
//     headline reports on an agreed change stay visible across unrelated card
//     saves and idempotent ConfirmIntent retries;
//   - in-flight early-agreement Skeptic reviews keep Skeptic progress/activity
//     visible until ReportDigest lands, then retire;
//   - newer unconfirmed proposals (record.proposed) and pending design updates
//     keep Architect progress visible until declined, applied, or cancelled.
func TestRetireSettledDesignWorkThroughWorkspaceAndTeam(t *testing.T) {
	t.Parallel()

	owner := "alice@example.com"
	guideHandle := "guide-retire-1"
	skepticHandle := "skeptic-retire-1"
	builderHandle := "builder-retire-1"
	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{
			Team:         "shop",
			Channel:      "#shop",
			ChorusStatus: "connected",
			Roles: []*genhighbay.TeamRoleState{
				{Role: "guide", Handle: guideHandle, Availability: "running", State: "working", Attention: "none", Assignment: "no_work", HasTerminal: true, TerminalManaged: true},
				{Role: "skeptic", Handle: skepticHandle, Availability: "running", State: "working", Attention: "none", Assignment: "no_work", HasTerminal: true, TerminalManaged: true},
				{Role: "builder", Handle: builderHandle, Availability: "running", State: "working", Attention: "none", Assignment: "nothing_owed", HasTerminal: true, TerminalManaged: true},
			},
		},
	}
	cp := newBuildControlPlane(t, Options{
		Team: &TeamBinding{Owner: owner, Service: team},
	})

	userCtx := asCaller(owner, CallerUser)
	guidePrincipal := Principal{ID: owner, CallerID: guideHandle, Kind: CallerGuide}
	skepticPrincipal := Principal{ID: owner, CallerID: skepticHandle, Kind: CallerSkeptic}
	builderPrincipal := Principal{ID: owner, CallerID: builderHandle, Kind: CallerBuilder}
	guideCtx := WithPrincipal(t.Context(), guidePrincipal)
	skepticCtx := WithPrincipal(t.Context(), skepticPrincipal)
	builderCtx := WithPrincipal(t.Context(), builderPrincipal)

	doneChecklist := func() []*genhighbay.ProgressStep {
		return []*genhighbay.ProgressStep{
			{Title: "Capture checkout intent", Status: "done"},
			{Title: "Verify architecture preview", Status: "done"},
			{Title: "Publish proposal for review", Status: "done"},
		}
	}
	unfinishedChecklist := func() []*genhighbay.ProgressStep {
		return []*genhighbay.ProgressStep{
			{Title: "Read amendment request", Status: "done"},
			{Title: "Draft updated flows", Status: "in_progress"},
		}
	}
	roleByName := func(snap *genhighbay.TeamSnapshot, name string) *genhighbay.TeamRoleState {
		for _, r := range snap.Roles {
			if r.Role == name {
				return r
			}
		}
		t.Fatalf("missing role %q in snapshot", name)
		return nil
	}
	assertAllAPIs := func(check func(label string, snap *genhighbay.TeamSnapshot), checkStatus func(guideAct, guideChg, skepticAct, skepticChg *string)) {
		t.Helper()
		ws, err := cp.GetWorkspace(userCtx)
		require.NoError(t, err)
		check("GetWorkspace", ws.Team)
		tm, err := cp.GetTeam(userCtx)
		require.NoError(t, err)
		check("GetTeam", tm)
		if checkStatus != nil {
			ps, err := cp.ProjectStatus(t.Context())
			require.NoError(t, err)
			var guideAct, guideChg, skepticAct, skepticChg *string
			for _, r := range ps.Roles {
				switch r.Role {
				case "guide":
					guideAct, guideChg = r.Activity, r.ActiveChangeID
				case "skeptic":
					skepticAct, skepticChg = r.Activity, r.ActiveChangeID
				}
			}
			checkStatus(guideAct, guideChg, skepticAct, skepticChg)
		}
	}

	// 1. Seed a pending proposal (chg-main), a second pending proposal (chg-other),
	//    and a saved brief (chg-brief).
	pendingCard := saveProposedCardFixture(t, cp, owner, "chg-main",
		"Add tool checkout", refundAnalysis("Add tool checkout"))
	otherCard := saveProposedCardFixture(t, cp, owner, "chg-other",
		"Add overdue reminders", refundAnalysis("Add overdue reminders"))
	saveBriefFixture(t, cp, owner, "chg-brief", "Add inventory export")

	// Record a design operation activity (propose_change -> "Preparing the proposal")
	// and completed pre-agreement reviewing checklists from Architect and Skeptic on chg-main.
	finishPropose := cp.beginOperationActivity(t.Context(), guidePrincipal, "propose_change", &genhighbay.ProposeChangePayload{
		ChangeID: pendingCard.ChangeID,
	})
	require.NotNil(t, finishPropose)
	finishPropose(nil, true)
	finishReview := cp.beginOperationActivity(t.Context(), skepticPrincipal, "submit_design_review", &genhighbay.SubmitDesignReviewPayload{
		ChangeID: pendingCard.ChangeID,
	})
	require.NotNil(t, finishReview)
	finishReview(nil, true)

	nextConfirm := "Review the proposal and confirm it in Highbay when it matches what you want."
	_, err := cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &pendingCard.ChangeID,
		Stage:    "reviewing",
		Headline: "The checkout design is ready for your confirmation.",
		NextStep: &nextConfirm,
		Steps:    doneChecklist(),
	})
	require.NoError(t, err)
	_, err = cp.ReportProgress(skepticCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &pendingCard.ChangeID,
		Stage:    "reviewing",
		Headline: "Finished reviewing checkout edge cases",
		Steps:    doneChecklist(),
	})
	require.NoError(t, err)

	// While chg-main is pending confirmation, completed checklists and activity stay visible.
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		skeptic := roleByName(snap, "skeptic")
		require.NotNil(t, guide.Progress, "%s: pending proposal keeps completed Architect checklist", label)
		assert.Equal(t, "The checkout design is ready for your confirmation.", guide.Progress.Headline)
		require.NotNil(t, guide.Activity, "%s: pending proposal keeps Architect design activity", label)
		require.NotNil(t, skeptic.Progress, "%s: pending proposal keeps completed Skeptic checklist", label)
		require.NotNil(t, skeptic.Activity, "%s: pending proposal keeps Skeptic design activity", label)
	}, func(guideAct, guideChg, skepticAct, skepticChg *string) {
		require.NotNil(t, guideAct, "ProjectStatus keeps pending Architect activity")
		require.NotNil(t, guideChg, "ProjectStatus keeps pending Architect change_id")
		require.NotNil(t, skepticAct, "ProjectStatus keeps pending Skeptic activity")
		require.NotNil(t, skepticChg, "ProjectStatus keeps pending Skeptic change_id")
	})

	// 2. Agree to chg-main via ConfirmIntent and open a build with Builder activity + progress.
	agreedCard, err := cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        pendingCard.ChangeID,
		RequestRevision: pendingCard.RequestRevision,
		Answers:         map[string]string{},
		Examples:        pendingCard.Examples,
	})
	require.NoError(t, err)
	// The build needs a design. This one has no saved Skeptic review, because
	// a finished review clears the Skeptic's checklist even before Agreement.
	agreedCard = attachBuildSnapshot(t, cp, agreedCard.ChangeID)
	unreviewed := loadMetadataRecord(t, cp, agreedCard.ChangeID)
	unreviewed.setProposalReview(skepticStatusDidNotRun, savedSkepticPass{})
	saveMetadataRecord(t, cp, unreviewed)
	savedBuild := fixtureOpenBuild(t, cp, agreedCard, buildRolesBuilderAndTestWriter)
	require.NoError(t, cp.cards.saveOpenBuild(savedBuild))
	finishVerify := cp.beginOperationActivity(t.Context(), builderPrincipal, "verify_change", &genhighbay.VerifyChangePayload{
		ChangeID: agreedCard.ChangeID,
	})
	require.NotNil(t, finishVerify)
	finishVerify(nil, true)
	_, err = cp.ReportProgress(builderCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "building",
		Headline: "Implementing checkout endpoints",
		Steps:    doneChecklist(),
	})
	require.NoError(t, err)

	// Completed pre-agreement Architect & Skeptic checklists AND design activity retire
	// across GetWorkspace, GetTeam, and ProjectStatus, while Builder work stays visible.
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		skeptic := roleByName(snap, "skeptic")
		builder := roleByName(snap, "builder")
		assert.Nil(t, guide.Progress, "%s: agreed change retires completed Architect reviewing checklist", label)
		assert.Nil(t, guide.Activity, "%s: agreed change retires Architect design activity", label)
		assert.Nil(t, guide.ActiveChangeID, "%s: agreed change clears retired Architect active_change_id", label)
		assert.Nil(t, skeptic.Progress, "%s: agreed change retires completed Skeptic reviewing checklist", label)
		assert.Nil(t, skeptic.Activity, "%s: agreed change retires Skeptic design activity", label)
		assert.Nil(t, skeptic.ActiveChangeID, "%s: agreed change clears retired Skeptic active_change_id", label)
		require.NotNil(t, builder.Progress, "%s: agreed change preserves Builder progress", label)
		assert.Equal(t, "Implementing checkout endpoints", builder.Progress.Headline)
		require.NotNil(t, builder.Activity, "%s: agreed change preserves Builder verify_change activity", label)
		assert.Equal(t, "Verifying the change", *builder.Activity)
	}, func(guideAct, guideChg, skepticAct, skepticChg *string) {
		assert.Nil(t, guideAct, "ProjectStatus retires Architect design activity on agreed change")
		assert.Nil(t, guideChg, "ProjectStatus clears Architect active_change_id on agreed change")
		assert.Nil(t, skepticAct, "ProjectStatus retires Skeptic design activity on agreed change")
		assert.Nil(t, skepticChg, "ProjectStatus clears Skeptic active_change_id on agreed change")
	})

	// 2b. Late completed design checklists reported AFTER ConfirmIntent (the live
	//     "confirm this proposal" race) also retire immediately across discovering,
	//     designing, and reviewing stages.
	for _, stage := range []string{"discovering", "designing", "reviewing"} {
		_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
			ChangeID: &agreedCard.ChangeID,
			Stage:    stage,
			Headline: "Late completed " + stage + " checklist",
			NextStep: &nextConfirm,
			Steps:    doneChecklist(),
		})
		require.NoError(t, err)
		assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
			assert.Nil(t, roleByName(snap, "guide").Progress, "%s: late completed %s checklist retires on agreed change", label, stage)
		}, nil)
	}

	// 3. A completed verifying checklist (all steps "done") on the SAME agreed change
	//    remains visible because verifying is not a pre-agreement design stage.
	_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "verifying",
		Headline: "All acceptance checks verified",
		Steps:    doneChecklist(),
	})
	require.NoError(t, err)
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		require.NotNil(t, guide.Progress, "%s: completed verifying checklist on agreed change stays visible", label)
		assert.Equal(t, "verifying", guide.Progress.Stage)
	}, nil)

	// 4. Unfinished post-agreement amendment drafting (in_progress step) and plain
	//    headline-only reports (0 steps) stay visible across unrelated card saves
	//    and idempotent ConfirmIntent retries.
	_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "designing",
		Headline: "Drafting checkout amendment before saving revision",
		Steps:    unfinishedChecklist(),
	})
	require.NoError(t, err)
	func() {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		reloaded, exists, loadErr := cp.cards.load(agreedCard.ChangeID)
		require.NoError(t, loadErr)
		require.True(t, exists)
		require.NoError(t, cp.cards.save(reloaded))
	}()
	_, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        agreedCard.ChangeID,
		RequestRevision: agreedCard.RequestRevision,
		Answers:         map[string]string{},
		Examples:        agreedCard.Examples,
	})
	require.NoError(t, err)
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		require.NotNil(t, guide.Progress, "%s: unfinished amendment checklist survives card saves and ConfirmIntent retry", label)
		assert.Equal(t, "Drafting checkout amendment before saving revision", guide.Progress.Headline)
	}, nil)

	_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "designing",
		Headline: "Investigating follow-up checkout amendment",
	})
	require.NoError(t, err)
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		require.NotNil(t, guide.Progress, "%s: plain headline-only report without checklist stays visible", label)
		assert.Equal(t, "Investigating follow-up checkout amendment", guide.Progress.Headline)
	}, nil)

	// 4b. An in-flight revise_change operation on the already-confirmed card
	//     stays visible across GetWorkspace, GetTeam, and ProjectStatus before
	//     the new proposal revision is saved, while a completed design checklist
	//     on that same settled card remains retired. Once the operation completes
	//     without opening a new proposal, the completed activity retires.
	_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "reviewing",
		Headline: "Old completed checklist on confirmed card",
		Steps:    doneChecklist(),
	})
	require.NoError(t, err)
	finishRevise := cp.beginOperationActivity(t.Context(), guidePrincipal, "revise_change", &genhighbay.ReviseChangePayload{
		ChangeID: agreedCard.ChangeID,
	})
	require.NotNil(t, finishRevise)
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		assert.Nil(t, guide.Progress, "%s: completed checklist stays retired during in-flight revise_change", label)
		require.NotNil(t, guide.Activity, "%s: in-flight revise_change activity stays visible on confirmed card", label)
		assert.Equal(t, "Revising the proposal", *guide.Activity)
		require.NotNil(t, guide.ActiveChangeID, "%s: in-flight revise_change keeps active_change_id", label)
		assert.Equal(t, agreedCard.ChangeID, *guide.ActiveChangeID)
	}, func(guideAct, guideChg, _, _ *string) {
		require.NotNil(t, guideAct, "ProjectStatus preserves in-flight revise_change activity")
		assert.Equal(t, "Revising the proposal", *guideAct)
		require.NotNil(t, guideChg, "ProjectStatus preserves in-flight revise_change change_id")
		assert.Equal(t, agreedCard.ChangeID, *guideChg)
	})
	finishRevise(nil, true)
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		assert.Nil(t, guide.Activity, "%s: completed revise_change activity retires while card remains settled", label)
		assert.Nil(t, guide.ActiveChangeID, "%s: completed revise_change clears active_change_id while settled", label)
	}, func(guideAct, guideChg, _, _ *string) {
		assert.Nil(t, guideAct, "ProjectStatus retires completed revise_change activity while settled")
		assert.Nil(t, guideChg, "ProjectStatus clears completed revise_change change_id while settled")
	})

	// 5. An in-flight early-agreement Skeptic review keeps Skeptic's completed
	//    checklist and activity visible while running, then retires both once
	//    ReportDigest lands. Architect remains retired throughout.
	func() {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		rec, exists, loadErr := cp.cards.load(agreedCard.ChangeID)
		require.NoError(t, loadErr)
		require.True(t, exists)
		pass := newSkepticPass(rec.draftSeq)
		rec.earlyAgreementReview = savedEarlyAgreementReview{
			ReviewID: pass.ReviewID, DraftSeq: pass.DraftSeq,
			ProposalRevision: agreedCard.RequestRevision, AgreedRevision: agreedCard.RequestRevision,
		}
		require.NoError(t, cp.cards.save(rec))
	}()
	finishEarlyReview := cp.beginOperationActivity(t.Context(), skepticPrincipal, "submit_design_review", &genhighbay.SubmitDesignReviewPayload{
		ChangeID: agreedCard.ChangeID,
	})
	require.NotNil(t, finishEarlyReview)
	finishEarlyReview(nil, true)
	_, err = cp.ReportProgress(skepticCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "reviewing",
		Headline: "Finishing early-agreement Skeptic audit",
		Steps:    doneChecklist(),
	})
	require.NoError(t, err)
	_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "reviewing",
		Headline: "Architect completed pre-agreement checklist",
		Steps:    doneChecklist(),
	})
	require.NoError(t, err)
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		require.NotNil(t, roleByName(snap, "skeptic").Progress, "%s: in-flight early-agreement review keeps Skeptic progress visible", label)
		require.NotNil(t, roleByName(snap, "skeptic").Activity, "%s: in-flight early-agreement review keeps Skeptic activity visible", label)
		assert.Nil(t, roleByName(snap, "guide").Progress, "%s: early-agreement Skeptic review does not reopen Architect progress", label)
	}, func(_, _, skepticAct, _ *string) {
		require.NotNil(t, skepticAct, "ProjectStatus keeps in-flight early-agreement Skeptic activity")
	})

	func() {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		rec, exists, loadErr := cp.cards.load(agreedCard.ChangeID)
		require.NoError(t, loadErr)
		require.True(t, exists)
		rec.earlyAgreementReview.ReportDigest = "sha256:early-report-done"
		require.NoError(t, cp.cards.save(rec))
	}()
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		assert.Nil(t, roleByName(snap, "skeptic").Progress, "%s: settled early-agreement review retires Skeptic progress", label)
		assert.Nil(t, roleByName(snap, "skeptic").Activity, "%s: settled early-agreement review retires Skeptic activity", label)
	}, func(_, _, skepticAct, _ *string) {
		assert.Nil(t, skepticAct, "ProjectStatus retires settled early-agreement Skeptic activity")
	})

	// 6. A newer unconfirmed proposal on the agreed change keeps completed
	//    checklists visible, and declining that proposal retires them again.
	revExamples := make([]*genhighbay.CP1RevisionAnalysisExample, 0, len(agreedCard.Examples))
	for _, ex := range agreedCard.Examples {
		revExamples = append(revExamples, &genhighbay.CP1RevisionAnalysisExample{
			PriorID: &ex.ID, Scenario: ex.Scenario, InputSummary: ex.InputSummary,
			ExpectedOutcome: ex.ExpectedOutcome, VerificationKind: ex.VerificationKind,
		})
	}
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:        agreedCard.ChangeID,
		RequestRevision: agreedCard.RequestRevision,
		Prompt:          agreedCard.Prompt,
		RevisionNote:    "Add renewal limit to checkout",
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            "Add tool checkout with renewal limit",
			QuestionEdits:      []*genhighbay.AmbiguityEdit{},
			Examples:           revExamples,
			RemovedExampleIds:  []string{},
			PreservedBehaviors: agreedCard.PreservedBehaviors,
		},
	}))
	require.NoError(t, err)
	require.NotNil(t, revised.ProposedRevision)
	_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "reviewing",
		Headline: "Renewal-limit proposal ready for confirmation",
		Steps:    doneChecklist(),
	})
	require.NoError(t, err)
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		require.NotNil(t, guide.Progress, "%s: newer unconfirmed proposal keeps completed checklist visible", label)
		assert.Equal(t, "Renewal-limit proposal ready for confirmation", guide.Progress.Headline)
	}, nil)
	_, err = cp.DeclineRevision(userCtx, &genhighbay.DeclineRevisionPayload{
		ChangeID:        agreedCard.ChangeID,
		RequestRevision: revised.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		assert.Nil(t, roleByName(snap, "guide").Progress, "%s: declining newer revision retires its completed checklist", label)
	}, nil)

	// 7. A pending design update on a confirmed card keeps Architect progress
	//    visible (without reopening Skeptic), and cancelling it through
	//    CancelDesignUpdate retires Architect.
	func() {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		withUpdate, exists, loadErr := cp.cards.load(agreedCard.ChangeID)
		require.NoError(t, loadErr)
		require.True(t, exists)
		withUpdate.designUpdates = []savedDesignUpdate{{
			RetryKey: "retry-upd-1",
			Item: genhighbay.DesignUpdate{
				UpdateID: "upd-1",
				Source:   "document",
				Base: &genhighbay.DesignTextOrigin{
					From: genhighbay.NewDesignTextSourceUpdate(&genhighbay.DesignTextSourceBranchUpdate{UpdateID: "upd-0"}),
				},
				Input:  genhighbay.NewDesignUpdateEditUndo(&genhighbay.DesignUpdateEditBranchUndo{TargetUpdateID: "upd-0"}),
				Status: genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{}),
			},
		}}
		require.NoError(t, cp.cards.save(withUpdate))
	}()
	_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "designing",
		Headline: "Applying user edit to design doc",
		Steps:    doneChecklist(),
	})
	require.NoError(t, err)
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		require.NotNil(t, guide.Progress, "%s: pending design update keeps Architect checklist visible", label)
		assert.Equal(t, "Applying user edit to design doc", guide.Progress.Headline)
		assert.Nil(t, roleByName(snap, "skeptic").Progress, "%s: pending design update does not reopen Skeptic checklist", label)
	}, nil)

	_, err = cp.CancelDesignUpdate(userCtx, &genhighbay.CancelDesignUpdatePayload{
		ChangeID: agreedCard.ChangeID,
		UpdateID: "upd-1",
	})
	require.NoError(t, err)
	assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		assert.Nil(t, roleByName(snap, "guide").Progress, "%s: cancelling design update retires Architect checklist", label)
	}, nil)

	// 8. Positive controls: another active change (chg-other), a pending brief
	//    (chg-brief), and unbound work (ChangeID == nil) all pass through unchanged
	//    even when their checklists are all "done".
	for _, tc := range []struct {
		name     string
		changeID *string
		stage    string
		headline string
	}{
		{name: "other active proposal", changeID: &otherCard.ChangeID, stage: "reviewing", headline: "Reviewing overdue reminders"},
		{name: "pending brief", changeID: ptr("chg-brief"), stage: "discovering", headline: "Inspecting inventory export brief"},
		{name: "unbound work", changeID: nil, stage: "discovering", headline: "Inspecting project layout"},
	} {
		_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
			ChangeID: tc.changeID,
			Stage:    tc.stage,
			Headline: tc.headline,
			Steps:    doneChecklist(),
		})
		require.NoError(t, err)
		assertAllAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
			guide := roleByName(snap, "guide")
			require.NotNil(t, guide.Progress, "%s: %s must remain visible", label, tc.name)
			assert.Equal(t, tc.headline, guide.Progress.Headline)
		}, nil)
	}
}

// TestRetireSettledDesignWorkRecordsUnreadableCardSpan verifies that GetTeam
// records an OpenTelemetry error span when a Change Card file referenced by an
// Architect progress report cannot be read, while still returning the live
// team snapshot (matching GetWorkspace's unreadable-card isolation).
func TestRetireSettledDesignWorkRecordsUnreadableCardSpan(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	owner := "alice@example.com"
	guideHandle := "guide-corrupt-1"
	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{
			Team:         "shop",
			Channel:      "#shop",
			ChorusStatus: "connected",
			Roles: []*genhighbay.TeamRoleState{
				{Role: "guide", Handle: guideHandle, Availability: "running", State: "working", Attention: "none", Assignment: "no_work", HasTerminal: true, TerminalManaged: true},
			},
		},
	}
	cp := newControlPlane(t, Options{
		WorkspaceDir:   newShopModule(t, nil),
		Team:           &TeamBinding{Owner: owner, Service: team},
		TracerProvider: provider,
	})
	card := saveProposedCardFixture(t, cp, owner, "chg-corrupt",
		"Corrupt card fixture", refundAnalysis("Corrupt card fixture"))
	guideCtx := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: guideHandle, Kind: CallerGuide})
	_, err := cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &card.ChangeID,
		Stage:    "reviewing",
		Headline: "Ready for confirmation",
		Steps:    []*genhighbay.ProgressStep{{Title: "Draft proposal", Status: "done"}},
	})
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(cp.cards.path(card.ChangeID), []byte("{corrupt"), 0o600))

	userCtx := asCaller(owner, CallerUser)
	tm, err := cp.GetTeam(userCtx)
	require.NoError(t, err, "GetTeam stays available when one Change Card file is damaged")
	require.Len(t, tm.Roles, 1)
	require.NotNil(t, tm.Roles[0].Progress)

	var foundErrSpan bool
	for _, sp := range exporter.GetSpans() {
		if sp.Name == "highbay.controlplane.read_settled_design_card" && sp.Status.Code == codes.Error && len(sp.Events) > 0 {
			foundErrSpan = true
			break
		}
	}
	assert.True(t, foundErrSpan, "unreadable Change Card during team retirement must record an error span")
}

func ptr[T any](v T) *T { return &v }
