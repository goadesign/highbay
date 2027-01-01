// These tests exercise saved feedback at the brief owner without running a design agent.
package controlplane

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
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
	started, err := testchange.OpenedRequest(cp.BeginChange(architect, &genhighbay.BeginChangePayload{Brief: "Track parcels."}))
	require.NoError(t, err)
	assert.Nil(t, started.NextAction, "the established session keeps the original optional setup result")
	id := started.ChangeID
	opened, err := cp.GetBrief(architect, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Nil(t, opened.NextAction)
	report := &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: id,
		Direction: &genhighbay.BriefDesignDirection{
			SystemScope: "Track parcels.",
			Outcomes:    []string{"Anyone can see each parcel's scan.", "Report late parcels."},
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
	require.NotNil(t, brief.actionableCorrection())
	assert.Equal(t, saved.ID, brief.actionableCorrection().ID)
	assert.Equal(t, initial.Revision+1, brief.Outcomes.Revision)
	assertServiceError(t, brief.checkProposalOutcomes(brief.Outcomes.Revision), "conflict")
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
	assertServiceError(t, err, "conflict")
	const revised = "The parcel owner can see its scan."
	answer := &genhighbay.AddressBriefCorrectionPayload{
		ChangeID: id, PreviousRevision: brief.Outcomes.Revision,
		Response: genhighbay.NewBriefCorrectionResponseReword(&genhighbay.BriefWordingEdit{Wording: revised}),
	}
	_, err = cp.AddressBriefCorrection(person, answer)
	assertServiceError(t, err, "forbidden")
	newer, err := cp.AddressBriefCorrection(architect, answer)
	require.NoError(t, err)
	assert.Equal(t, brief.Outcomes.Revision+1, newer.Revision)
	assert.Equal(t, []string{revised, "Report late parcels."}, newer.Direction.Outcomes)
	_, err = cp.AddressBriefCorrection(architect, answer)
	assertServiceError(t, err, "conflict")
	_, err = cp.withdrawBriefCorrection(person, id, saved.ID, newer.Revision)
	assertServiceError(t, err, "conflict")
	applied, err := cp.submitBriefCorrection(person, id, input)
	require.NoError(t, err)
	assert.Equal(t, saved.ID, applied.ID)
	assert.Equal(t, correctionApplied, applied.State)
	assert.Equal(t, revised, applied.Revised)
	report.PreviousRevision = newer.Revision
	_, err = cp.RecordBriefOutcomes(architect, report)
	assertServiceError(t, err, "conflict")
	report.Direction = newer.Direction
	unchanged, err := cp.RecordBriefOutcomes(architect, report)
	require.NoError(t, err)
	assert.Equal(t, newer.Revision, unchanged.Revision)

	latest, err := cp.submitBriefCorrection(person, id, briefCorrectionSubmission{
		Revision: newer.Revision, Target: 1, Words: "Let the carrier see the scan as well.", RetryKey: "carrier-access",
	})
	require.NoError(t, err)
	answer.PreviousRevision = newer.Revision + 1
	replacement, err := cp.submitBriefCorrection(person, id, briefCorrectionSubmission{
		Revision: answer.PreviousRevision, Target: 1, Words: "Let the recipient see the scan.", RetryKey: "recipient-access",
		Replaces: latest.ID,
	})
	require.NoError(t, err)
	_, err = cp.AddressBriefCorrection(architect, answer)
	assertServiceError(t, err, "conflict")
	answer.PreviousRevision++
	withdrawn, err := cp.withdrawBriefCorrection(person, id, replacement.ID, answer.PreviousRevision)
	require.NoError(t, err)
	assert.Equal(t, correctionWithdrawn, withdrawn.State)
	again, err := cp.withdrawBriefCorrection(person, id, replacement.ID, answer.PreviousRevision)
	require.NoError(t, err)
	assert.Equal(t, withdrawn, again)
	_, err = cp.AddressBriefCorrection(architect, answer)
	assertServiceError(t, err, "conflict")
	report.PreviousRevision = answer.PreviousRevision
	_, err = cp.RecordBriefOutcomes(architect, report)
	assertServiceError(t, err, "conflict")

	proposal := &genhighbay.ProposeChangePayload{
		ChangeID: id, Analysis: refundAnalysis("Track parcels."), OutcomesRevision: brief.Outcomes.Revision,
	}
	_, err = cp.ProposeChange(architect, proposal)
	assertServiceError(t, err, "conflict")
	proposal.OutcomesRevision = withdrawn.DecidedRevision
	_, err = cp.ProposeChange(architect, proposal)
	require.NoError(t, err)
	_, err = cp.submitBriefCorrection(person, id, briefCorrectionSubmission{
		Revision: withdrawn.DecidedRevision, Target: 1, Words: "Update the first outcome again.", RetryKey: "after-proposal",
	})
	assertServiceError(t, err, "conflict")
}

// TestBriefReportAfterWithdrawalKeepsEvidence allows an ordinary report after
// the only correction is withdrawn and keeps evidence from the earlier clarification.
func TestBriefReportAfterWithdrawalKeepsEvidence(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{})
	guide, person := asCaller(pageOwner, CallerGuide), asCaller(pageOwner, CallerUser)
	brief, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Track arrivals."}))
	require.NoError(t, err)
	later := &genhighbay.BriefSourceRead{Label: "Carrier scan codes", Locator: "/evidence/scans.md",
		Observed: "Arrival scans include a carrier code."}
	readReport := &genhighbay.RecordBriefSourceReadsPayload{
		ChangeID: brief.ChangeID, SourceReads: []*genhighbay.BriefSourceRead{later},
	}
	_, err = cp.RecordBriefSourceReads(guide, readReport)
	assertServiceError(t, err, "conflict")
	report := &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: brief.ChangeID,
		Direction: &genhighbay.BriefDesignDirection{
			SystemScope: "Track arriving parcels.", Outcomes: []string{"Show arrival scans."},
		},
	}
	initial, err := cp.RecordBriefOutcomes(guide, report)
	require.NoError(t, err)
	correction, err := cp.SubmitBriefCorrection(person, &genhighbay.SubmitBriefCorrectionPayload{
		ChangeID: brief.ChangeID, OutcomesRevision: initial.Revision,
		Subject: briefCorrectionTarget(1).result(), Text: "Show the latest scan.", IdempotencyKey: "latest",
	})
	require.NoError(t, err)
	read := &genhighbay.BriefSourceRead{Label: "Scanner notes", Locator: "/evidence/scanner.md",
		Observed: "The carrier distinguishes arrival and delivery."}
	answer, err := cp.AddressBriefCorrection(guide, &genhighbay.AddressBriefCorrectionPayload{
		ChangeID: brief.ChangeID, PreviousRevision: correction.OutcomesRevision,
		Response: genhighbay.NewBriefCorrectionResponseNeedsClarification(&genhighbay.BriefCorrectionClarification{
			Reason: "Should a delivery scan count?",
		}),
		AdditionalSourceReads: []*genhighbay.BriefSourceRead{read},
	})
	require.NoError(t, err)
	_, err = cp.RecordBriefSourceReads(person, readReport)
	assertServiceError(t, err, "forbidden")
	_, err = cp.RecordBriefSourceReads(asCaller("other-owner", CallerGuide), readReport)
	assertServiceError(t, err, "not_found")
	beforeRead, err := cp.ListChanges(person)
	require.NoError(t, err)
	added, err := cp.RecordBriefSourceReads(guide, readReport)
	require.NoError(t, err)
	assert.Equal(t, 1, added.Added)
	updated, err := cp.WaitForChanges(person, &genhighbay.WaitForChangesPayload{Since: beforeRead.Version})
	require.NoError(t, err)
	assert.NotEqual(t, beforeRead.Version, updated.Version, "an open Discover page must see new sources")
	stillWaiting, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, answer.Revision, stillWaiting.Outcomes.Revision)
	assert.Equal(t, genhighbay.BriefNextActionKindClarifyCorrection, stillWaiting.NextAction.Action.Kind())
	withdrawn, err := cp.WithdrawBriefCorrection(person, &genhighbay.WithdrawBriefCorrectionPayload{
		ChangeID: brief.ChangeID, CorrectionID: correction.CorrectionID, OutcomesRevision: answer.Revision,
	})
	require.NoError(t, err)
	beforeReplay, err := cp.ListChanges(person)
	require.NoError(t, err)
	replay, err := cp.RecordBriefSourceReads(guide, readReport)
	require.NoError(t, err)
	assert.Zero(t, replay.Added)
	afterReplay, err := cp.ListChanges(person)
	require.NoError(t, err)
	assert.Equal(t, beforeReplay.Version, afterReplay.Version)
	report.PreviousRevision = withdrawn.OutcomesRevision
	report.Direction.Outcomes = []string{"Show arrival times."}
	next, err := cp.RecordBriefOutcomes(guide, report)
	require.NoError(t, err)
	assert.Equal(t, []string{"Show arrival times."}, next.Direction.Outcomes)
	assert.Equal(t, []*genhighbay.BriefSourceRead{read, later}, next.Direction.SourceReads)
}

// TestBriefCorrectionDispositions distinguishes an explanation from an actual edit,
// and protects a second request when applying an earlier one moves or removes its row.
func TestBriefCorrectionDispositions(t *testing.T) {
	t.Parallel()
	removeOutcome := genhighbay.NewBriefCorrectionResponseRemoveOutcome(&genhighbay.BriefOutcomeRemoval{})
	t.Run("existing wording and clarification keep the direction", func(t *testing.T) {
		direction := &genhighbay.BriefDesignDirection{
			SystemScope: "Track parcels.", Outcomes: []string{"Show scans.", "Show delivery times."},
		}
		brief := briefRecord{Outcomes: &genhighbay.BriefOutcomes{Revision: 3, Direction: direction}, Corrections: []briefCorrection{
			{ID: "first", CurrentTarget: 1, State: correctionPending},
			{ID: "second", CurrentTarget: 2, State: correctionPending},
		}}
		covered := genhighbay.NewBriefCorrectionResponseAlreadyCovered(&genhighbay.ExistingBriefWording{
			Subject: briefCorrectionTarget(1).result(), Reason: "The scan is already visible.",
		})
		unchanged := genhighbay.NewBriefCorrectionResponseReword(&genhighbay.BriefWordingEdit{Wording: direction.Outcomes[0]})
		assertServiceError(t, brief.applyBriefCorrection(unchanged), "unprocessable")
		missing := genhighbay.NewBriefCorrectionResponseAlreadyCovered(&genhighbay.ExistingBriefWording{
			Subject: briefCorrectionTarget(3).result(), Reason: "The third outcome covers it.",
		})
		assertServiceError(t, brief.applyBriefCorrection(missing), "unprocessable")
		assert.EqualValues(t, 3, brief.Outcomes.Revision)
		require.NoError(t, brief.applyBriefCorrection(covered))
		assert.Equal(t, correctionCovered, brief.Corrections[0].State)
		assert.Equal(t, "Show scans.", brief.Corrections[0].Revised)
		clarify := genhighbay.NewBriefCorrectionResponseNeedsClarification(&genhighbay.BriefCorrectionClarification{
			Reason: "Choose a delivery time when two carriers report it.",
		})
		require.NoError(t, brief.applyBriefCorrection(clarify))
		assert.Equal(t, correctionClarify, brief.Corrections[1].State)
		assert.Equal(t, []string{"Show scans.", "Show delivery times."}, direction.Outcomes)
		assert.Nil(t, brief.actionableCorrection())
		assert.True(t, brief.hasOpenCorrection())
		assertServiceError(t, brief.applyBriefCorrection(covered), "conflict")
	})
	t.Run("removing a row only moves an unaffected target", func(t *testing.T) {
		direction := &genhighbay.BriefDesignDirection{
			SystemScope: "Track parcels.", Outcomes: []string{"Show scans.", "Show delivery times."},
		}
		brief := briefRecord{Outcomes: &genhighbay.BriefOutcomes{Revision: 4, Direction: direction}, Corrections: []briefCorrection{
			{ID: "first", CurrentTarget: 1, State: correctionPending},
			{ID: "other-on-same-row", CurrentTarget: 1, State: correctionPending},
			{ID: "still-visible", CurrentTarget: 2, State: correctionPending},
		}}
		require.NoError(t, brief.applyBriefCorrection(removeOutcome))
		assert.True(t, brief.Corrections[0].Removed)
		assert.Equal(t, []string{"Show delivery times."}, direction.Outcomes)
		assert.Equal(t, correctionClarify, brief.Corrections[1].State)
		assert.EqualValues(t, 1, brief.Corrections[2].CurrentTarget)
		require.NotNil(t, brief.actionableCorrection())
		assert.Equal(t, "still-visible", brief.actionableCorrection().ID)
	})
	t.Run("the scope and sole outcome cannot be removed", func(t *testing.T) {
		for _, target := range []briefCorrectionTarget{0, 1} {
			direction := &genhighbay.BriefDesignDirection{SystemScope: "Track parcels.", Outcomes: []string{"Show scans."}}
			brief := briefRecord{Outcomes: &genhighbay.BriefOutcomes{Revision: 3, Direction: direction},
				Corrections: []briefCorrection{{ID: "first", CurrentTarget: target, State: correctionPending}}}
			err := brief.applyBriefCorrection(removeOutcome)
			assertServiceError(t, err, "unprocessable")
			assert.EqualValues(t, 3, brief.Outcomes.Revision)
			assert.Equal(t, correctionPending, brief.Corrections[0].State)
		}
	})
}

// TestEveryScopeReplacementRaisesTheRevision keeps a report or proposal the
// Architect prepared on an earlier scope from passing, even after the request
// returns to that scope, and asks for the direction again on the request's
// commit when it was recorded on another commit or on none.
func TestEveryScopeReplacementRaisesTheRevision(t *testing.T) {
	const a, b = genhighbay.RepositoryCommit("1111111111111111111111111111111111111111"),
		genhighbay.RepositoryCommit("2222222222222222222222222222222222222222")
	service := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."})
	brief := briefRecord{
		Delivery: queuedRepositoryDelivery(a, service),
		Outcomes: &genhighbay.BriefOutcomes{Revision: 1, PlannedCommit: new(a)},
	}
	assert.False(t, brief.needsRecheck(false), "the direction names the request's commit")
	assert.True(t, brief.canReplayOutcomeReport(0), "the report that saved revision 1 can be retried")

	brief.noteScopeChanged()
	brief.Delivery.Commit = b
	assert.EqualValues(t, 2, brief.revision())
	assert.True(t, brief.needsRecheck(false), "the direction names another commit")
	assert.False(t, brief.needsRecheck(true), "a proposed change is never rechecked")
	assert.False(t, brief.canReplayOutcomeReport(1), "a scope replacement is no report to retry")

	brief.noteScopeChanged()
	brief.Delivery.Commit = a
	assert.EqualValues(t, 3, brief.revision(), "returning to the first scope raises the revision again")
	assert.False(t, brief.needsRecheck(false))
	assert.False(t, brief.canReplayOutcomeReport(1))
	assert.False(t, brief.canReplayOutcomeReport(2))

	brief.Outcomes.PlannedCommit = nil
	assert.True(t, brief.needsRecheck(false), "a direction recorded on no commit is recorded again")
	brief.Delivery = nil
	assert.False(t, brief.needsRecheck(false), "a request without a commit is never rechecked")

	scoped := briefRecord{Delivery: queuedRepositoryDelivery(a, service)}
	scoped.noteScopeChanged()
	assert.EqualValues(t, 1, scoped.revision(), "before any direction, the scope's own revision")
}

// TestARecheckKeepsTheWordingThePersonSettled covers a recheck of a direction
// that a person's correction settled: the Architect confirms the same scope
// and outcomes on the request's commit, and only the person changes them.
func TestARecheckKeepsTheWordingThePersonSettled(t *testing.T) {
	t.Parallel()
	const planned, current = genhighbay.RepositoryCommit("1111111111111111111111111111111111111111"),
		genhighbay.RepositoryCommit("2222222222222222222222222222222222222222")
	cp := newControlPlane(t, Options{})
	settled := &genhighbay.BriefDesignDirection{
		SystemScope: "Track parcels.", Outcomes: []string{"Only the parcel owner can see its scan."},
	}
	brief := briefRecord{
		ChangeID:    "change-settled",
		Delivery:    queuedRepositoryDelivery(current, genhighbay.AdoptionService{}),
		Outcomes:    &genhighbay.BriefOutcomes{Revision: 2, Direction: settled, PlannedCommit: new(planned)},
		Corrections: []briefCorrection{{ID: "owner-only", State: correctionApplied}},
	}
	require.True(t, brief.needsRecheck(false))
	reworded := &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: brief.ChangeID, PreviousRevision: 2,
		Direction: &genhighbay.BriefDesignDirection{
			SystemScope: settled.SystemScope, Outcomes: []string{"Anyone can see each parcel's scan."},
		},
	}
	_, err := cp.recordBriefDirection(&brief, reworded)
	assertRefusalSays(t, err, "conflict", "a correction the person settled fixed this direction; "+
		"record the same scope and outcomes on commit "+string(current))
	assert.Same(t, settled, brief.Outcomes.Direction, "the refusal keeps the settled direction")

	confirmed := *reworded
	confirmed.Direction = &genhighbay.BriefDesignDirection{SystemScope: settled.SystemScope, Outcomes: settled.Outcomes}
	changed, err := cp.recordBriefDirection(&brief, &confirmed)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, [2]any{int64(3), current}, [2]any{brief.Outcomes.Revision, *brief.Outcomes.PlannedCommit})
	assert.False(t, brief.needsRecheck(false))
}
