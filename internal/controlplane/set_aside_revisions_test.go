// This file exercises Set aside and Resume for a request that holds an older
// agreement in the build and a newer one agreed for after it.
package controlplane

import (
	"slices"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSetAsideHoldsTheCurrentAgreement sets aside both agreed revisions of one
// request in either order. Only its current agreement keeps a place the owner
// can resume, and a refusal leaves the saved record as it was.
func TestSetAsideHoldsTheCurrentAgreement(t *testing.T) {
	t.Parallel()
	type step struct {
		// older and inBuild name the revision and the place the owner saw it.
		older, inBuild bool
		// build is the reported build effect, or refusal the declared error.
		build, refusal string
		// setAside and waiting say whether the newer agreement is listed there.
		setAside, waiting bool
	}
	for _, tc := range []struct {
		name string
		// earlier keeps another request ahead of the older agreement.
		earlier bool
		// saved starts with no build and the older agreement saved as set aside,
		// as a record holds it once the owner agrees to a newer revision.
		saved bool
		steps []step
	}{
		{name: "newer first", steps: []step{
			{build: "unchanged", setAside: true},
			{older: true, inBuild: true, build: "ended", setAside: true},
			{older: true, inBuild: true, refusal: "target_changed", setAside: true},
		}},
		{name: "build first", steps: []step{
			{older: true, inBuild: true, build: "ended", waiting: true},
			{older: true, refusal: "conflict", waiting: true},
			{build: "unchanged", setAside: true},
			{build: "unchanged", setAside: true},
		}},
		{name: "older agreement saved before", saved: true, steps: []step{
			{older: true, refusal: "conflict", waiting: true},
			{build: "unchanged", setAside: true},
		}},
		{name: "an earlier request stays", earlier: true, steps: []step{
			{older: true, inBuild: true, build: "stays_open", waiting: true},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			team := &mergeLifecycleTeam{teamServiceFixture: &teamServiceFixture{}}
			cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: "alice@example.com", Service: team}})
			user := asCaller("alice@example.com", CallerUser)
			// The workspace compares the newer agreement with the open build.
			repo := cp.currentWorkspaceDir()
			writeWorkspaceFiles(t, repo, map[string]string{"gen/highbay_imports.json": shopInventoryFixture})
			productionBuildGit(t, repo, "add", "--", "gen/highbay_imports.json")
			productionBuildGit(t, repo, "commit", "-m", "Record the generated services")
			var basis []buildAgreement
			if tc.earlier {
				basis = []buildAgreement{orderedAgreementFixture(t, cp, "a-receipts")}
			}
			older := orderedAgreementFixture(t, cp, "b-refunds", basis...)
			card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: older.ChangeID})
			require.NoError(t, err)
			build := numberedTargetFixture(t, cp, card, 1)
			build.Targets[0].Agreements = append(slices.Clone(basis), older)
			state := projectBuilds{Current: &build}
			if tc.saved {
				state = projectBuilds{SetAside: []buildAgreement{older}}
			}
			saveProjectTargetFixture(t, cp, state)
			newer := agreeNewerFixture(t, cp, older)
			// Keep target preparation from running while the owner makes these changes.
			cp.workingCopyTurn <- struct{}{}
			defer func() { <-cp.workingCopyTurn }()

			for i, step := range tc.steps {
				agreement := newer
				if step.older {
					agreement = older
				}
				from := genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{})
				if step.inBuild {
					from = genhighbay.NewAgreementPlacementCurrentTarget(&genhighbay.AgreementPlacementBranchCurrentTarget{
						TargetID: genhighbay.BuildTargetID(build.AttemptID),
					})
				}
				before := readBuildFile(t, cp, older.ChangeID)
				effect, err := cp.SetAsideChange(user, &genhighbay.SetAsideChangePayload{Agreement: agreement.reference(), From: from})
				switch step.refusal {
				case "":
					require.NoError(t, err, "step %d", i)
					assert.Equal(t, step.build, effect.Build, "step %d", i)
				case "target_changed":
					var changed *genhighbay.BuildTargetChanged
					require.ErrorAs(t, err, &changed, "step %d", i)
				default:
					assertRefused(t, err, step.refusal)
				}
				if step.refusal != "" {
					assert.Equal(t, before, readBuildFile(t, cp, older.ChangeID), "step %d saved a refused change", i)
				}
				assertNewerPlacement(t, cp, newer, step.setAside, step.waiting)
				view, err := cp.GetWorkspace(user)
				require.NoError(t, err)
				if step.build == "stays_open" {
					require.NotNil(t, view.OpenBuild)
					assert.Equal(t, []*genhighbay.BuildAgreement{basis[0].reference()}, view.OpenBuild.TargetProgress.Target.Agreements)
				}
				// A page that still shows the older agreement cannot resume it.
				before = readBuildFile(t, cp, older.ChangeID)
				assertRefused(t, cp.RestoreSetAsideChange(user, older.reference()), "conflict")
				assert.Equal(t, before, readBuildFile(t, cp, older.ChangeID))
			}
			if last := tc.steps[len(tc.steps)-1]; last.setAside {
				require.NoError(t, cp.RestoreSetAsideChange(user, newer.reference()))
				assertNewerPlacement(t, cp, newer, false, true)
			}
		})
	}
}

// TestSetAsideStaysWhileAProposalWaits keeps the current agreement set aside
// while a later proposal for the same request awaits the owner.
func TestSetAsideStaysWhileAProposalWaits(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{
		Team: &TeamBinding{Owner: "alice@example.com", Service: &mergeLifecycleTeam{teamServiceFixture: &teamServiceFixture{}}},
	})
	agreement := orderedAgreementFixture(t, cp, "a-refunds")
	saveProjectTargetFixture(t, cp, projectBuilds{SetAside: []buildAgreement{agreement}})
	record := loadMetadataRecord(t, cp, agreement.ChangeID)
	proposal := record.revisionInForce()
	card := *proposal.card
	card.Status, card.Summary = StatusNeedsConfirmation, "Review larger refunds"
	card.ConfirmedBy, card.Approval, card.Answers = nil, nil, nil
	var err error
	card.RequestRevision, err = computeCanonicalRevision(&card, record.owner, record.designCommit)
	require.NoError(t, err)
	proposal.card = &card
	record.proposed = &proposal
	saveMetadataRecord(t, cp, record)

	assertNewerPlacement(t, cp, agreement, true, false)
	require.NoError(t, cp.RestoreSetAsideChange(asCaller("alice@example.com", CallerUser), agreement.reference()))
	assertNewerPlacement(t, cp, agreement, false, true)
}

// TestEarlierRequestStandingUsesTheCurrentAgreement judges a later design's
// earlier request by the agreement in force, whatever older one is saved.
func TestEarlierRequestStandingUsesTheCurrentAgreement(t *testing.T) {
	t.Parallel()
	ref := changeRevision{ChangeID: "refunds", RequestRevision: strings.Repeat("a", 64)}
	current := buildAgreement{ChangeID: ref.ChangeID, RequestRevision: strings.Repeat("b", 64)}
	agreed := agreedAt(&genhighbay.ChangeCard{RequestRevision: current.RequestRevision})
	for _, tc := range []struct {
		name     string
		setAside buildAgreement
		state    genhighbay.EarlierRequestState
		want     programStanding
	}{
		{"older agreement saved", buildAgreement(ref), agreed, programPending},
		{"current agreement set aside", current, agreed, programWithdrawn},
		{"proposal beside an older agreement", current, waitingAt("Review larger refunds", nil), programPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			builds := projectBuilds{SetAside: []buildAgreement{tc.setAside}}
			assert.Equal(t, tc.want, programPredecessorStanding(builds, ref, tc.state))
		})
	}
}

// agreeNewerFixture saves a newer agreement for the same request and keeps the
// older one in its history, as agreeing to an update does.
func agreeNewerFixture(t *testing.T, cp *ControlPlane, older buildAgreement) buildAgreement {
	t.Helper()
	record := loadMetadataRecord(t, cp, older.ChangeID)
	prior := record.revisionInForce()
	card := *record.card
	card.Summary = "Review larger refunds"
	var err error
	card.RequestRevision, err = computeCanonicalRevision(&card, record.owner, record.designCommit)
	require.NoError(t, err)
	require.NotEqual(t, older.RequestRevision, card.RequestRevision)
	record.card = &card
	record.rememberDesign(prior)
	saveMetadataRecord(t, cp, record)
	return buildAgreement{ChangeID: older.ChangeID, RequestRevision: card.RequestRevision}
}

// assertNewerPlacement reads the workspace as a reload does and checks the one
// place that lists agreement. Set aside never lists another revision.
func assertNewerPlacement(t *testing.T, cp *ControlPlane, agreement buildAgreement, setAside, waiting bool) {
	t.Helper()
	view, err := cp.GetWorkspace(asCaller("alice@example.com", CallerUser))
	require.NoError(t, err)
	want := []*genhighbay.BuildAgreement{}
	if setAside {
		want = append(want, agreement.reference())
	}
	assert.Equal(t, want, view.SetAsideAgreements)
	outside := append(view.WaitingAgreements, view.PreparingAgreements...)
	assert.Equal(t, waiting, len(outside) == 1 && *outside[0] == *agreement.reference(), "waiting or preparing: %v", outside)
}
