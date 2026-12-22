// These tests exercise saved feedback at the brief owner without running a design agent.
package controlplane

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBriefCorrectionReopens protects the accepted input, the revision shared by the person
// and Architect, and first proposal publication against the same saved brief.
func TestBriefCorrectionReopens(t *testing.T) {
	t.Parallel()
	const owner = "owner"
	person := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})
	architect := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "architect", Kind: CallerGuide})
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t), Team: &TeamBinding{Owner: owner, Service: &teamServiceFixture{}}}
	cp := newControlPlane(t, opts)
	started, err := cp.BeginChange(architect, &genhighbay.BeginChangePayload{Brief: "Track parcels."})
	require.NoError(t, err)
	assert.Nil(t, started.NextAction, "the established session keeps the original optional setup result")
	id := started.ChangeID
	opened, err := cp.GetBrief(architect, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Nil(t, opened.NextAction)
	report := &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: id,
		Direction: &genhighbay.BriefDesignDirection{
			SystemScope: "Track parcels.", Outcomes: []string{"Anyone can see each parcel's scan."},
		},
	}
	initial, err := cp.RecordBriefOutcomes(architect, report)
	require.NoError(t, err)
	require.NotNil(t, initial.NextAction)
	assert.Equal(t, genhighbay.BriefNextActionKindReadyToDraft, initial.NextAction.Action.Kind())
	input := briefCorrectionSubmission{Revision: initial.Revision, Target: 1, Words: "Only the parcel owner can see its scan.", RetryKey: "owner-only"}
	_, err = cp.submitBriefCorrection(architect, id, input)
	assertServiceError(t, err, "forbidden")
	saved, err := cp.submitBriefCorrection(person, id, input)
	require.NoError(t, err)
	assert.Equal(t, report.Direction.Outcomes[0], saved.Original)
	require.NoError(t, cp.Close())

	cp = newControlPlane(t, opts)
	replayed, err := cp.submitBriefCorrection(person, id, input)
	require.NoError(t, err)
	assert.Equal(t, saved, replayed)
	changed := input
	changed.Words = "Keep the original wording."
	_, err = cp.submitBriefCorrection(person, id, changed)
	assertServiceError(t, err, "conflict")

	brief, found, err := cp.lookupOwnedBrief(owner, id)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, saved.ID, brief.firstActionableCorrectionID())
	assert.Equal(t, initial.Revision+1, brief.Outcomes.Revision)
	assertServiceError(t, brief.checkProposalOutcomes(&brief.Outcomes.Revision), "conflict")
	opened, err = cp.GetBrief(architect, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Nil(t, opened.Adoption, "the established project has no adoption result")
	require.NotNil(t, opened.NextAction)
	selected, ok := opened.NextAction.Action.AsAddressCorrection()
	require.True(t, ok)
	assert.Equal(t, saved.ID, selected.CorrectionID)
	legacy, err := cp.ReadSubmittedBrief(person, &genhighbay.ReadSubmittedBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Nil(t, legacy.Feedback, "the earlier browser must be able to decode its original response shape")
	current, err := cp.ReadSubmittedBrief(person, &genhighbay.ReadSubmittedBriefPayload{ChangeID: id, CorrectionDetails: new(true)})
	require.NoError(t, err)
	require.NotNil(t, current.Feedback)
	require.Len(t, current.Feedback.Corrections, 1)
	assert.Equal(t, saved.ID, current.Feedback.Corrections[0].CorrectionID)
	assert.Equal(t, input.Words, current.Feedback.Corrections[0].Text)

	_, err = cp.RecordBriefOutcomes(architect, report)
	assertServiceError(t, err, "conflict")
	report.PreviousRevision = brief.Outcomes.Revision
	_, err = cp.RecordBriefOutcomes(architect, report)
	assertServiceError(t, err, "unprocessable")
	report.Direction.Outcomes = []string{"The parcel owner can see its scan."}
	newer, err := cp.RecordBriefOutcomes(architect, report)
	require.NoError(t, err)
	assert.Equal(t, brief.Outcomes.Revision+1, newer.Revision)
	_, err = cp.withdrawBriefCorrection(person, id, saved.ID, newer.Revision)
	assertServiceError(t, err, "conflict")
	applied, err := cp.submitBriefCorrection(person, id, input)
	require.NoError(t, err)
	assert.Equal(t, saved.ID, applied.ID)
	assert.Equal(t, correctionApplied, applied.State)
	assert.Equal(t, report.Direction.Outcomes[0], applied.Revised)

	latest, err := cp.submitBriefCorrection(person, id, briefCorrectionSubmission{
		Revision: newer.Revision, Target: 1, Words: "Let the carrier see the scan as well.", RetryKey: "carrier-access",
	})
	require.NoError(t, err)
	withdrawn, err := cp.withdrawBriefCorrection(person, id, latest.ID, newer.Revision+1)
	require.NoError(t, err)
	assert.Equal(t, correctionWithdrawn, withdrawn.State)
	again, err := cp.withdrawBriefCorrection(person, id, latest.ID, newer.Revision+1)
	require.NoError(t, err)
	assert.Equal(t, withdrawn, again)
	report.PreviousRevision = newer.Revision + 1
	_, err = cp.RecordBriefOutcomes(architect, report)
	assertServiceError(t, err, "conflict")

	proposal := &genhighbay.ProposeChangePayload{
		ChangeID: id, Analysis: refundAnalysis("Track parcels."), OutcomesRevision: &brief.Outcomes.Revision,
	}
	_, err = cp.ProposeChange(architect, proposal)
	assertServiceError(t, err, "conflict")
	proposal.OutcomesRevision = nil
	_, err = cp.ProposeChange(architect, proposal)
	assertServiceError(t, err, "conflict")
	proposal.OutcomesRevision = &withdrawn.DecidedRevision
	_, err = cp.ProposeChange(architect, proposal)
	require.NoError(t, err)
	_, err = cp.submitBriefCorrection(person, id, briefCorrectionSubmission{
		Revision: withdrawn.DecidedRevision, Target: 1, Words: "Update the first outcome again.", RetryKey: "after-proposal",
	})
	assertServiceError(t, err, "conflict")
}

// TestBriefCorrectionDispositions distinguishes an explanation from an actual edit,
// and protects a second request when applying an earlier one moves or removes its row.
func TestBriefCorrectionDispositions(t *testing.T) {
	t.Parallel()
	direction := &genhighbay.BriefDesignDirection{
		SystemScope: "Track parcels.", Outcomes: []string{"Show scans.", "Show delivery times."},
	}
	t.Run("existing wording and clarification keep the direction", func(t *testing.T) {
		brief := briefRecord{Outcomes: &genhighbay.BriefOutcomes{Revision: 3, Direction: direction}, Corrections: []briefCorrection{
			{ID: "first", CurrentTarget: 1, State: correctionPending},
			{ID: "second", CurrentTarget: 2, State: correctionPending},
		}}
		require.NoError(t, brief.resolveBriefCorrection(direction, briefCorrectionResolution{
			State: correctionCovered, CoveredBy: 1, Reason: "The scan is already visible.",
		}))
		assert.Equal(t, correctionCovered, brief.Corrections[0].State)
		assert.Equal(t, "Show scans.", brief.Corrections[0].Revised)
		brief.Outcomes.Revision++
		require.NoError(t, brief.resolveBriefCorrection(direction, briefCorrectionResolution{
			State: correctionClarify, Reason: "Choose a delivery time when two carriers report it.",
		}))
		assert.Equal(t, correctionClarify, brief.Corrections[1].State)
		assert.Empty(t, brief.firstActionableCorrectionID())
		assert.True(t, brief.hasOpenCorrection())
	})
	t.Run("removing a row only moves an unaffected target", func(t *testing.T) {
		brief := briefRecord{Outcomes: &genhighbay.BriefOutcomes{Revision: 4, Direction: direction}, Corrections: []briefCorrection{
			{ID: "first", CurrentTarget: 1, State: correctionPending},
			{ID: "other-on-same-row", CurrentTarget: 1, State: correctionPending},
			{ID: "still-visible", CurrentTarget: 2, State: correctionPending},
		}}
		require.NoError(t, brief.resolveBriefCorrection(&genhighbay.BriefDesignDirection{
			SystemScope: direction.SystemScope, Outcomes: direction.Outcomes[1:],
		}, briefCorrectionResolution{State: correctionApplied}))
		assert.True(t, brief.Corrections[0].Removed)
		assert.Equal(t, correctionClarify, brief.Corrections[1].State)
		assert.EqualValues(t, 1, brief.Corrections[2].CurrentTarget)
		assert.Equal(t, "still-visible", brief.firstActionableCorrectionID())
	})
}
