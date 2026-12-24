// This file tests System Studio snapshot reads and pre-Studio / staged-field
// refusals on *ControlPlane, covering repository_head and Change Card snapshot
// reads plus declared not_found, conflict, and unprocessable refusals.
package controlplane

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

func TestStudioSnapshotAndStubRefusals(t *testing.T) {
	t.Parallel()

	cp := pageControlPlane(t, Options{})
	user := WithPrincipal(t.Context(), Principal{ID: pageOwner, CallerID: pageOwner, Kind: CallerUser})
	skeptic := WithPrincipal(t.Context(), Principal{ID: pageOwner, CallerID: "skeptic-1", Kind: CallerSkeptic})

	// 1. Repository HEAD snapshot succeeds with empty 4-layer slices.
	headSnap, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Equal(t, "repository_head", headSnap.SubjectKind)
	assert.False(t, headSnap.HeadVerified)
	assert.Equal(t, "none", headSnap.RefreshState)

	// 2. Missing change_id returns not_found.
	missingID := "chg-missing"
	_, err = cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &missingID})
	require.Error(t, err)
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "not_found", svcErr.GoaErrorName())

	// 3. Save a proposed Change Card, read its proposal snapshot as Skeptic, and
	// verify conflict on an unknown request_revision.
	card := saveProposedCardFixture(t, cp, pageOwner, "chg-studio", "Build incident studio", &genhighbay.CP1Analysis{
		Summary: "Collaborate on incident flows and C4 topology",
		Examples: []*genhighbay.CP1AnalysisExample{
			{
				Scenario:         "Alert opens incident",
				InputSummary:     "Webhook alert",
				ExpectedOutcome:  "202 Accepted",
				VerificationKind: "deterministic",
			},
		},
	})
	propSnap, err := cp.GetStudioSnapshot(skeptic, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &card.ChangeID,
	})
	require.NoError(t, err)
	assert.Equal(t, "proposal", propSnap.SubjectKind)
	require.NotNil(t, propSnap.RequestRevision)
	assert.Equal(t, card.RequestRevision, *propSnap.RequestRevision)

	wrongRev := strings.Repeat("f", 64)
	_, err = cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID:        &card.ChangeID,
		RequestRevision: &wrongRev,
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName())

	// 4. Pre-Studio Change Card refusals and per-card layout persistence.
	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "d1",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("opt1"),
		}},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "not_found", svcErr.GoaErrorName())

	_, err = cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         card.ChangeID,
		ReviewedRevision: card.RequestRevision,
		ReviewID:         "review_aaaaaaaaaaaaaaaaaaaaaaaaaa",
		Findings:         []*genhighbay.ReportedSkepticFinding{},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName())
	savedCard, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, savedCard.RequestRevision)
	assert.Equal(t, card.SkepticStatus, savedCard.SkepticStatus)
	assert.Empty(t, savedCard.SkepticFindings)

	savedLayout, err := cp.SaveDiagramLayout(user, &genhighbay.SaveDiagramLayoutPayload{
		ChangeID:       &card.ChangeID,
		ViewKey:        "containers",
		ViewLayoutJSON: `{"intake":{"x":120,"y":240}}`,
	})
	require.NoError(t, err)
	assert.Contains(t, savedLayout.LayoutJSON, `"containers"`)

	_, err = cp.WriteBaselineLayout(user)
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "unprocessable", svcErr.GoaErrorName())

	// 5. Staged optional fields on existing live handlers refuse without side effects.
	svcKey := "correlator"
	_, err = cp.SendTeamMessage(user, &genhighbay.SendTeamMessagePayload{
		To:         "builder",
		ServiceKey: &svcKey,
		Text:       "Check correlator",
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "unprocessable", svcErr.GoaErrorName())

	err = cp.RestartTeamRole(user, &genhighbay.RestartTeamRolePayload{
		Role:       "builder",
		ServiceKey: &svcKey,
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "role_not_running", svcErr.GoaErrorName())

	_, err = cp.CreateTerminalTicket(user, &genhighbay.CreateTerminalTicketPayload{
		Role:        "builder",
		AgentHandle: "builder-fixture",
		ServiceKey:  &svcKey,
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "terminal_unavailable", svcErr.GoaErrorName())

	promptID := "triage"
	_, err = cp.DraftOverride(user, &genhighbay.DraftOverridePayload{
		ServiceKey: &svcKey,
		PromptID:   promptID,
		NewContent: "updated prompt",
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "no_live_target", svcErr.GoaErrorName())

	_, err = confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		Answers:         map[string]string{},
		Examples:        card.Examples,
		WaiveSkeptic:    true,
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "unprocessable", svcErr.GoaErrorName())
	unchanged, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, StatusNeedsConfirmation, unchanged.Status)
}
