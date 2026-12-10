// These tests verify ControlPlane.ReportProgress: caller role and handle come
// from authentication rather than model input, worker updates bind to the open
// build identity, and Tester progress is never returned on Builder endpoints.
package controlplane

import (
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
)

// TestReportProgressDerivesCallerAndTrimsFields verifies that ReportProgress
// forwards the authenticated role and CallerID (never trusting payload identity)
// and normalizes headline, step titles, detail, and next_step.
func TestReportProgressDerivesCallerAndTrimsFields(t *testing.T) {
	t.Parallel()
	var (
		gotRole     string
		gotCallerID string
		gotProgress *genhighbay.TeamRoleProgress
	)
	team := &teamServiceFixture{}
	team.recordProgress = func(role, callerID string, progress *genhighbay.TeamRoleProgress, _ *BuildIdentity) {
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
		ID: "alice@example.com", CallerID: "guide-1234", Kind: CallerGuide,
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
	require.NotNil(t, gotProgress)
	assert.Equal(t, "Drafting refund flow", res.Headline)
	require.NotNil(t, res.NextStep)
	assert.Equal(t, "run refresh_story", *res.NextStep)
	require.Len(t, res.Steps, 2)
	assert.Equal(t, "Verify rollback path", res.Steps[1].Title)
	require.NotNil(t, res.Steps[1].Detail)
	assert.Equal(t, "checking refund preconditions", *res.Steps[1].Detail)
	assert.NotEmpty(t, res.UpdatedAt)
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
	team.recordProgress = func(_, _ string, progress *genhighbay.TeamRoleProgress, _ *BuildIdentity) {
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
// server-owned level-triggered retirement contract on both GetWorkspace and
// GetTeam:
//   - pending proposals keep Architect/Skeptic design progress and activity visible;
//   - agreement (ConfirmIntent) and merge retire pre-settlement design progress
//     (discovering/designing/reviewing) and typed design operation activity while
//     preserving Builder/Tester work, verification/delivery work on the same
//     agreed change, other active changes, pending briefs, and unbound work;
//   - post-agreement amendment drafting (reported after agreement before a new
//     proposal revision is saved) stays visible even across unrelated card saves,
//     documenting the stated contract that a post-agreement report without a
//     revision identifier counts as new work until the next settlement;
//   - newer unconfirmed proposals (record.proposed) and pending design updates
//     keep design progress visible until declined or confirmed.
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
				{Role: "guide", Handle: guideHandle, State: "working", Attention: "none", Assignment: "no_work", HasTerminal: true, TerminalManaged: true},
				{Role: "skeptic", Handle: skepticHandle, State: "working", Attention: "none", Assignment: "no_work", HasTerminal: true, TerminalManaged: true},
				{Role: "builder", Handle: builderHandle, State: "working", Attention: "none", Assignment: "nothing_owed", HasTerminal: true, TerminalManaged: true},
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

	roleByName := func(snap *genhighbay.TeamSnapshot, name string) *genhighbay.TeamRoleState {
		for _, r := range snap.Roles {
			if r.Role == name {
				return r
			}
		}
		t.Fatalf("missing role %q in snapshot", name)
		return nil
	}
	assertBothAPIs := func(check func(label string, snap *genhighbay.TeamSnapshot)) {
		t.Helper()
		ws, err := cp.GetWorkspace(userCtx)
		require.NoError(t, err)
		check("GetWorkspace", ws.Team)
		tm, err := cp.GetTeam(userCtx)
		require.NoError(t, err)
		check("GetTeam", tm)
	}

	// 1. Seed a pending proposal (chg-main), a second pending proposal (chg-other),
	//    and a saved brief (chg-brief).
	pendingCard := saveProposedCardFixture(t, cp, owner, "chg-main",
		"Add tool checkout", refundAnalysis("Add tool checkout"))
	pendingCard = attachBuildSnapshot(t, cp, pendingCard.ChangeID)
	otherCard := saveProposedCardFixture(t, cp, owner, "chg-other",
		"Add overdue reminders", refundAnalysis("Add overdue reminders"))
	saveBriefFixture(t, cp, owner, "chg-brief", "Add inventory export")

	// Record a typed design operation activity (propose_change -> "Preparing the proposal")
	// and pre-agreement reviewing reports from Architect and Skeptic on chg-main.
	finishPropose := cp.beginOperationActivity(guidePrincipal, "propose_change", &genhighbay.ProposeChangePayload{})
	require.NotNil(t, finishPropose)
	finishPropose(pendingCard, true)

	nextConfirm := "Review the proposal and confirm it in Highbay when it matches what you want."
	_, err := cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &pendingCard.ChangeID,
		Stage:    "reviewing",
		Headline: "The checkout design is ready for your confirmation.",
		NextStep: &nextConfirm,
	})
	require.NoError(t, err)
	_, err = cp.ReportProgress(skepticCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &pendingCard.ChangeID,
		Stage:    "reviewing",
		Headline: "Checking checkout edge cases",
	})
	require.NoError(t, err)

	// While chg-main is pending confirmation, both reports and design activity stay visible.
	assertBothAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		skeptic := roleByName(snap, "skeptic")
		require.NotNil(t, guide.Progress, "%s: pending proposal keeps Architect reviewing progress", label)
		assert.Equal(t, "The checkout design is ready for your confirmation.", guide.Progress.Headline)
		require.NotNil(t, guide.Activity, "%s: pending proposal keeps Architect design activity", label)
		require.NotNil(t, skeptic.Progress, "%s: pending proposal keeps Skeptic reviewing progress", label)
	})

	// 2. Agree to chg-main via ConfirmIntent and open a build for it.
	agreedCard, err := cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        pendingCard.ChangeID,
		RequestRevision: pendingCard.RequestRevision,
		Answers:         map[string]string{},
		Examples:        pendingCard.Examples,
	})
	require.NoError(t, err)
	savedBuild := fixtureOpenBuild(t, cp, agreedCard, buildRolesBuilderOnly)
	require.NoError(t, cp.cards.saveOpenBuild(savedBuild))
	_, err = cp.ReportProgress(builderCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "building",
		Headline: "Implementing checkout endpoints",
	})
	require.NoError(t, err)

	// Pre-agreement Architect & Skeptic progress AND typed design activity retire,
	// while Builder progress for the same agreed change stays visible.
	assertBothAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		skeptic := roleByName(snap, "skeptic")
		builder := roleByName(snap, "builder")
		assert.Nil(t, guide.Progress, "%s: agreed change retires pre-agreement Architect reviewing progress", label)
		assert.Nil(t, guide.Activity, "%s: agreed change retires typed design operation activity", label)
		assert.Nil(t, guide.ActiveChangeID, "%s: agreed change clears retired design active_change_id", label)
		assert.Nil(t, skeptic.Progress, "%s: agreed change retires pre-agreement Skeptic reviewing progress", label)
		require.NotNil(t, builder.Progress, "%s: agreed change preserves Builder progress", label)
		assert.Equal(t, "Implementing checkout endpoints", builder.Progress.Headline)
	})

	// 2b. Old discovering report timestamped before agreement also retires on agreed change.
	team.RecordRoleProgress("guide", guideHandle, &genhighbay.TeamRoleProgress{
		ChangeID:  &agreedCard.ChangeID,
		Stage:     "discovering",
		Headline:  "Reading the initial checkout request",
		UpdatedAt: time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano),
	}, nil)
	assertBothAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		assert.Nil(t, roleByName(snap, "guide").Progress, "%s: pre-agreement discovering report retires", label)
	})

	// 3. Genuine verification progress and delivery operation activity on the SAME
	//    already-agreed change remain visible.
	finishVerify := cp.beginOperationActivity(guidePrincipal, "verify_change", &genhighbay.VerifyChangePayload{
		ChangeID: agreedCard.ChangeID,
	})
	require.NotNil(t, finishVerify)
	finishVerify(nil, true)
	_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "verifying",
		Headline: "Running acceptance checks on agreed checkout",
	})
	require.NoError(t, err)
	assertBothAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		require.NotNil(t, guide.Progress, "%s: verifying progress on agreed change stays visible", label)
		assert.Equal(t, "verifying", guide.Progress.Stage)
		require.NotNil(t, guide.Activity, "%s: delivery verify_change activity on agreed change stays visible", label)
		assert.Equal(t, "Verifying the change", *guide.Activity)
	})

	// 4. Post-agreement amendment drafting (before ReviseChange creates a new
	//    proposal) stays visible, even after an unrelated card save updates savedAt.
	//    This also records the stated contract that a post-agreement report without
	//    a revision identifier counts as new work until the next settlement.
	_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "designing",
		Headline: "Drafting checkout amendment before saving revision",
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
	assertBothAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		require.NotNil(t, guide.Progress, "%s: post-agreement amendment drafting stays visible across unrelated card saves", label)
		assert.Equal(t, "Drafting checkout amendment before saving revision", guide.Progress.Headline)
	})

	// 5. Merge settles the change and retires that pre-merge design report.
	func() {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		builds, loadErr := cp.cards.loadProjectBuilds()
		require.NoError(t, loadErr)
		builds.finishCurrentBuild(&buildMerge{
			TargetID: string(savedBuild.Targets[0].ID),
			RunID:    "run-merged-1",
		})
		require.NoError(t, cp.cards.saveProjectBuilds(builds))
	}()
	cp.markDesignSettled(agreedCard.ChangeID)
	assertBothAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		assert.Nil(t, roleByName(snap, "guide").Progress, "%s: merge retires pre-merge design progress", label)
	})

	// 6. A newer unconfirmed proposal on the same agreed/merged change restores
	//    visibility, and declining that proposal retires it again.
	revExamples := make([]*genhighbay.CP1RevisionAnalysisExample, 0, len(agreedCard.Examples))
	for _, ex := range agreedCard.Examples {
		revExamples = append(revExamples, &genhighbay.CP1RevisionAnalysisExample{
			PriorID: &ex.ID, Scenario: ex.Scenario, InputSummary: ex.InputSummary,
			ExpectedOutcome: ex.ExpectedOutcome, VerificationKind: ex.VerificationKind,
		})
	}
	revised, err := cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:        agreedCard.ChangeID,
		RequestRevision: agreedCard.RequestRevision,
		Prompt:          agreedCard.Prompt,
		RevisionNote:    "Add renewal limit to checkout",
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            "Add tool checkout with renewal limit",
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           revExamples,
			RemovedExampleIds:  []string{},
			PreservedBehaviors: agreedCard.PreservedBehaviors,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, revised.ProposedRevision)
	_, err = cp.ReportProgress(guideCtx, &genhighbay.ReportProgressPayload{
		ChangeID: &agreedCard.ChangeID,
		Stage:    "reviewing",
		Headline: "Reviewing renewal-limit proposal",
	})
	require.NoError(t, err)
	assertBothAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		require.NotNil(t, guide.Progress, "%s: newer unconfirmed proposal keeps design progress visible", label)
		assert.Equal(t, "Reviewing renewal-limit proposal", guide.Progress.Headline)
	})
	_, err = cp.DeclineRevision(userCtx, &genhighbay.DeclineRevisionPayload{
		ChangeID:        agreedCard.ChangeID,
		RequestRevision: revised.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	assertBothAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		assert.Nil(t, roleByName(snap, "guide").Progress, "%s: declining newer revision retires its pre-decline report", label)
	})

	// 7. A pending design update on a confirmed card keeps design progress visible.
	func() {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		withUpdate, exists, loadErr := cp.cards.load(agreedCard.ChangeID)
		require.NoError(t, loadErr)
		require.True(t, exists)
		withUpdate.designUpdates = []savedDesignUpdate{{
			Item: genhighbay.DesignUpdate{
				UpdateID: "upd-1",
				Source:   "browser",
				Input:    genhighbay.NewDesignUpdateEditUndo(&genhighbay.DesignUpdateEditBranchUndo{TargetUpdateID: "upd-0"}),
				Status:   genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{}),
			},
		}}
		require.NoError(t, cp.cards.save(withUpdate))
	}()
	team.RecordRoleProgress("guide", guideHandle, &genhighbay.TeamRoleProgress{
		ChangeID:  &agreedCard.ChangeID,
		Stage:     "designing",
		Headline:  "Applying user edit to design doc",
		UpdatedAt: time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano),
	}, nil)
	assertBothAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
		guide := roleByName(snap, "guide")
		require.NotNil(t, guide.Progress, "%s: pending design update keeps Architect design progress visible", label)
		assert.Equal(t, "Applying user edit to design doc", guide.Progress.Headline)
	})

	// 8. Positive controls: another active change (chg-other), a pending brief
	//    (chg-brief), and unbound work (ChangeID == nil) all pass through unchanged.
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
		})
		require.NoError(t, err)
		assertBothAPIs(func(label string, snap *genhighbay.TeamSnapshot) {
			guide := roleByName(snap, "guide")
			require.NotNil(t, guide.Progress, "%s: %s must remain visible", label, tc.name)
			assert.Equal(t, tc.headline, guide.Progress.Headline)
		})
	}
}

func ptr[T any](v T) *T { return &v }
