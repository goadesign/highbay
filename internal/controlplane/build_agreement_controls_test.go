// This file exercises exact proposal and agreement placement through the workspace.
package controlplane

import (
	"context"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeferProposal removes only the reviewed revision from Needs you and
// lets the next revision ask for review again.
func TestDeferProposal(t *testing.T) {
	t.Parallel()
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: t.TempDir()}
	cp := newControlPlane(t, opts)
	user := asCaller("alice@example.com", CallerUser)
	guide := asCaller("alice@example.com", CallerGuide)
	card := mustPropose(t, cp, guide, "refunds", "Cap refunds", refundAnalysis("Cap refunds"))
	for _, tc := range []struct{ name, changeID, revision, refusal string }{
		{"missing", "unknown-change", card.RequestRevision, "not_found"},
		{"older revision", card.ChangeID, strings.Repeat("0", 64), "conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cp.DeferProposal(user, &genhighbay.ChangeRevision{ChangeID: tc.changeID, RequestRevision: tc.revision})
			assertRefused(t, err, tc.refusal)
		})
	}
	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, before.Waiting, 1)
	deferred, err := cp.DeferProposal(user, &genhighbay.ChangeRevision{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision})
	require.NoError(t, err)
	assert.Empty(t, deferred.Waiting)
	assert.Equal(t, before.ReadyProposals, deferred.ReadyProposals)
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	reopened, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, deferred, reopened)

	payload := revisionPayload(card.ChangeID, card.RequestRevision, "Use a lower refund limit", card.Examples[0].ID)
	payload.Analysis.Ambiguities = []*genhighbay.CP1AnalysisAmbiguity{}
	updated, err := cp.ReviseChange(guide, payload)
	require.NoError(t, err)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, view.Waiting, 1)
	proposal, ok := view.Waiting[0].Request.AsProposal()
	require.True(t, ok)
	assert.Equal(t, updated.RequestRevision, proposal.RequestRevision)
	assert.NotEqual(t, card.RequestRevision, proposal.RequestRevision)
}

// TestSetAsideAndRestoreAnOpenAgreement keeps the earlier build prefix, asks
// later designs to reconcile, and stops the exact build if its first member leaves.
func TestSetAsideAndRestoreAnOpenAgreement(t *testing.T) {
	t.Parallel()
	team := &mergeLifecycleTeam{teamServiceFixture: &teamServiceFixture{}}
	cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: "alice@example.com", Service: team}})
	user := asCaller("alice@example.com", CallerUser)
	a := orderedAgreementFixture(t, cp, "a-refunds")
	b := orderedAgreementFixture(t, cp, "b-receipt", a)
	c := orderedAgreementFixture(t, cp, "c-audit", a, b)
	card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: c.ChangeID})
	require.NoError(t, err)
	saved := numberedTargetFixture(t, cp, card, 1)
	saved.Targets[0].Agreements = []buildAgreement{a, b, c}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	// Keep target preparation from running while the owner makes these changes.
	cp.workingCopyTurn <- struct{}{}
	defer func() { <-cp.workingCopyTurn }()
	request := func(agreement buildAgreement, id string) *genhighbay.SetAsideChangePayload {
		return &genhighbay.SetAsideChangePayload{
			Agreement: agreement.reference(),
			From: genhighbay.NewAgreementPlacementCurrentTarget(&genhighbay.AgreementPlacementBranchCurrentTarget{
				TargetID: genhighbay.BuildTargetID(id),
			}),
		}
	}
	for _, tc := range []struct {
		name, refusal string
		agreement     buildAgreement
	}{
		{"missing", "not_found", buildAgreement{ChangeID: "unknown", RequestRevision: a.RequestRevision}},
		{"older revision", "conflict", buildAgreement{ChangeID: a.ChangeID, RequestRevision: strings.Repeat("0", 64)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := readBuildFile(t, cp, saved.ChangeID)
			_, err := cp.SetAsideChange(user, request(tc.agreement, saved.AttemptID))
			assertRefused(t, err, tc.refusal)
			assert.Equal(t, before, readBuildFile(t, cp, saved.ChangeID))
		})
	}
	view, err := cp.SetAsideChange(user, request(b, saved.AttemptID))
	require.NoError(t, err)
	require.NotNil(t, view.OpenBuild)
	prefix := view.OpenBuild.TargetProgress.Target
	assert.Equal(t, []*genhighbay.BuildAgreement{a.reference()}, prefix.Agreements)
	assert.Equal(t, []*genhighbay.BuildAgreement{b.reference()}, view.SetAsideAgreements)
	assert.Equal(t, []*genhighbay.BuildAgreement{c.reference()}, view.PreparingAgreements)
	assert.Empty(t, team.stopped)
	_, err = cp.SetAsideChange(user, request(a, saved.AttemptID))
	var changed *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &changed)
	assert.Equal(t, prefix, changed.Target)
	team.onStop = func(ctx context.Context) error {
		view, err := cp.GetWorkspace(ctx)
		if assert.NoError(t, err) {
			assert.Nil(t, view.OpenBuild)
		}
		return nil
	}
	ended, err := cp.SetAsideChange(user, request(a, string(prefix.ID)))
	require.NoError(t, err)
	assert.Nil(t, ended.OpenBuild)
	assert.Equal(t, []BuildIdentity{{ChangeID: saved.ChangeID, StartedAt: saved.StartedAt}}, team.stopped)

	for _, tc := range []struct {
		name, refusal string
		agreement     buildAgreement
	}{
		{"missing", "not_found", buildAgreement{ChangeID: "unknown", RequestRevision: a.RequestRevision}},
		{"not set aside", "conflict", c},
	} {
		t.Run("restore "+tc.name, func(t *testing.T) {
			_, err := cp.RestoreSetAsideChange(user, tc.agreement.reference())
			assertRefused(t, err, tc.refusal)
		})
	}
	restored, err := cp.RestoreSetAsideChange(user, a.reference())
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.BuildAgreement{b.reference()}, restored.SetAsideAgreements)
	assert.Equal(t, []*genhighbay.BuildAgreement{a.reference()}, restored.ReadyAgreements)
}

// TestAddToBuildRefusesNonReadySelection refuses a skipped ready agreement
// and a design whose earlier agreements need reconciliation.
func TestAddToBuildRefusesNonReadySelection(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	user := asCaller("alice@example.com", CallerUser)
	a := orderedAgreementFixture(t, cp, "a-refunds")
	b := orderedAgreementFixture(t, cp, "b-receipt", a)
	c := orderedAgreementFixture(t, cp, "c-audit", a)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, []*genhighbay.BuildAgreement{a.reference(), b.reference()}, view.ReadyAgreements)
	require.Equal(t, []*genhighbay.BuildAgreement{c.reference()}, view.PreparingAgreements)
	for _, tc := range []struct {
		name, refusal, message string
		agreement              buildAgreement
	}{
		{"skips the first ready agreement", "conflict", "choose their first changes in order", b},
		{"requires reconciliation", "unprocessable", "must be reconciled", c},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
				Agreements: []*genhighbay.BuildAgreement{tc.agreement.reference()},
				Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
			})
			assertRefusalSays(t, err, tc.refusal, tc.message)
			assertNoBuildSaved(t, cp, tc.agreement.ChangeID)
		})
	}
}

// orderedAgreementFixture pins prior saved agreements without re-running the
// compiler for a test of the project's placement and selection rules.
func orderedAgreementFixture(t *testing.T, cp *ControlPlane, id string, basis ...buildAgreement) buildAgreement {
	t.Helper()
	card := buildableChange(t, cp, id)
	record := loadMetadataRecord(t, cp, card.ChangeID)
	refs := make([]changeRevision, len(basis))
	for i, agreement := range basis {
		refs[i] = changeRevision(agreement)
	}
	record.card.BasedOn = revisionReferences(refs)
	digest, err := computeCanonicalRevision(record.card, record.owner, record.designCommit)
	require.NoError(t, err)
	record.card.RequestRevision = digest
	saveMetadataRecord(t, cp, record)
	return buildAgreement{ChangeID: id, RequestRevision: digest}
}
