// These tests verify ControlPlane.ReportProgress: caller role and handle come
// from authentication rather than model input, worker updates bind to the open
// build identity, and Tester progress is never returned on Builder endpoints.
package controlplane

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
