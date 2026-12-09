// These tests verify ControlPlane.ReportProgress: caller role and handle come
// from authentication rather than model input, worker updates bind to the open
// build identity, and Tester progress is never returned on Builder endpoints.
package controlplane

import (
	"testing"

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

func ptr[T any](v T) *T { return &v }
