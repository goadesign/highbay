package controlplane

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
)

// TestAgreementKeepsItsReviewedPredecessor reads one exact Agreement from Studio
// and from the published target's Builder agreement reader before and after a
// different Agreement replaces the request its draft originally relied on.
func TestAgreementKeepsItsReviewedPredecessor(t *testing.T) {
	f := newDeclinedAnswersFixture(t)
	f.decisions[declinedNewKey].Options = append(f.decisions[declinedNewKey].Options,
		decisionOption("Text the summary", "Text the summary when the incident closes."))
	var additionalDraft *genhighbay.ChangeCard
	evaluate := func(tag string) *string {
		op := f.evaluate(tag, declinedNewKey)
		// The underlying Studio fixture declares Areas and Services but omits
		// their resolved bindings. Supply them before any revision is saved,
		// so the Builder reader can route the promise to the intake service.
		dir, dev, ino := f.cp.currentWorkspaceTarget()
		key := storyRefreshKey{owner: agreedOwner, workspaceDir: dir, workspaceDev: dev, workspaceIno: ino}
		f.cp.storyRefreshMu.Lock()
		refresh := f.cp.storyRefreshes[key]
		refresh.systemEval.Bindings.AreaContainers = refresh.systemEval.Structural.AreaContainers
		if additionalDraft != nil {
			refresh.revisions = append(refresh.revisions, draftDesignRevision{
				Ref:     changeRevision{ChangeID: additionalDraft.ChangeID, RequestRevision: additionalDraft.RequestRevision},
				InDraft: true,
			})
		}
		f.cp.storyRefreshMu.Unlock()
		return op
	}
	propose := func(changeID, tag string) {
		t.Helper()
		card, err := proposeWithBriefFixture(t, f.cp, f.guide, "Send an incident summary.", &genhighbay.ProposeChangePayload{
			ChangeID: changeID, StoryRefreshOpID: evaluate(tag), Analysis: studioCP1Analysis(),
		})
		require.NoError(t, err)
		f.card = card
	}
	revise := func(tag string) {
		t.Helper()
		card, err := testchange.OpenedDesignCard(f.cp.ReviseChange(f.guide, &genhighbay.ReviseChangePayload{
			ChangeID: f.card.ChangeID, RequestRevision: f.latest(), Prompt: f.card.Prompt,
			RevisionNote: "Update the summary.", StoryRefreshOpID: evaluate(tag),
			Analysis: studioCP1RevisionAnalysis(f.card.Examples),
		}))
		require.NoError(t, err)
		f.card = card
	}
	propose("chg-summary", "earlier design")
	draft := f.card
	f.answer(declinedNewKey, 0)

	f.earlier = draft
	propose("chg-dependent", "dependent design")
	dependent := f.card
	require.Equal(t, draft.RequestRevision, dependent.BasedOn[0].RequestRevision)
	additionalDraft = dependent
	propose("chg-follow-on", "follow-on design")
	followOn := f.card
	additionalDraft = nil
	f.card = dependent
	assert.ErrorContains(t, confirmReviewedDependency(f, draft), "before confirming Agreement here")

	f.earlier, f.card = nil, draft
	require.NoError(t, f.agree())
	first := f.card
	f.card = dependent
	assertServiceError(t, confirmReviewedDependency(f, draft), "conflict")
	require.NoError(t, confirmReviewedDependency(f, first))
	saved := f.card
	require.Equal(t, StatusConfirmed, saved.Status)
	require.Equal(t, first.RequestRevision, saved.BasedOn[0].RequestRevision)
	record := loadMetadataRecord(t, f.cp, saved.ChangeID)
	proposal, found, err := record.revisionMetadataAt(dependent.RequestRevision)
	require.NoError(t, err)
	require.True(t, found, "the original dependent draft remains in History")
	require.Equal(t, draft.RequestRevision, proposal.card.BasedOn[0].RequestRevision)
	matching, err := sameDesignCommitments(record, dependent.RequestRevision, saved.RequestRevision, StatusNeedsConfirmation)
	require.NoError(t, err)
	require.True(t, matching, "another proposal can rely on C's original draft after C agrees with the same design")
	followOnSnapshot := readDecisionSnapshot(t, f.cp, f.user, followOn.ChangeID, followOn.RequestRevision)
	require.Len(t, followOnSnapshot.AgreedPredecessors, 2)
	assert.Equal(t, first.RequestRevision, followOnSnapshot.AgreedPredecessors[0].RequestRevision)
	assert.Equal(t, saved.RequestRevision, followOnSnapshot.AgreedPredecessors[1].RequestRevision)
	ref := func(card *genhighbay.ChangeCard) buildAgreement {
		return buildAgreement{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}
	}
	readBuilder := func() []*genhighbay.BuilderAgreement {
		t.Helper()
		f.cp.mu.Lock()
		defer f.cp.mu.Unlock()
		record, _, err := f.cp.agreementRevision(ref(saved))
		require.NoError(t, err)
		result, err := f.cp.builderAgreements(heldBuild{
			record: record,
			file: buildFile{Targets: []publishedBuildTarget{{
				buildTarget: buildTarget{Agreements: []buildAgreement{ref(first), ref(saved)}},
			}}},
		}, "intake")
		require.NoError(t, err)
		require.Len(t, result, 2)
		require.Len(t, result[0].Commitments, 1)
		require.Len(t, result[1].Commitments, 1)
		return result
	}
	before := readDecisionSnapshot(t, f.cp, f.user, saved.ChangeID, saved.RequestRevision)
	require.Len(t, before.Decisions, 1)
	choice, ok := before.Decisions[0].Assessment.Standing.AsSettledInPredecessor()
	require.True(t, ok)
	require.Equal(t, first.RequestRevision, choice.Source.RequestRevision)
	require.Equal(t, "Email the summary", choice.Option)
	require.Equal(t, "Email the summary", readBuilder()[1].Commitments[0].Option)
	t.Logf("Before: Studio says %q in %s, Builder shows Email for both members",
		choice.Option, choice.Source.RequestRevision)

	f.card = first
	revise("intermediate design")
	require.NoError(t, f.agree())
	revise("earlier design")
	require.Equal(t, draft.RequestRevision, f.latest(), "the later proposal must repeat the original draft ID")
	f.answer(declinedNewKey, 1)
	require.NoError(t, f.agree())
	replacement := f.card
	require.NotEqual(t, first.RequestRevision, replacement.RequestRevision)
	f.restart()

	after := readDecisionSnapshot(t, f.cp, f.user, saved.ChangeID, saved.RequestRevision)
	require.Len(t, after.Decisions, 1)
	laterChoice, ok := after.Decisions[0].Assessment.Standing.AsSettledInPredecessor()
	require.True(t, ok)
	require.Len(t, after.BasedOn, 1)
	result := readBuilder()
	t.Logf("After restart: saved %s uses %q in %s, earlier request status %s, Builder says %q and %q",
		saved.RequestRevision, laterChoice.Option, laterChoice.Source.RequestRevision,
		after.BasedOn[0].State.Kind(), result[0].Commitments[0].Option, result[1].Commitments[0].Option)
	assert.Equal(t, choice, laterChoice, "an Agreement retains exactly what the owner agreed")
	assert.Equal(t, genhighbay.EarlierRequestStateKindRevised, after.BasedOn[0].State.Kind())
	assert.Equal(t, result[0].Commitments, result[1].Commitments)

	f.card = followOn
	assertServiceError(t, confirmReviewedDependency(f, first, saved), "conflict")
	stillWaiting := mustGetChange(t, f.cp, f.user, followOn.ChangeID)
	assert.Equal(t, followOn.RequestRevision, stillWaiting.RequestRevision)
	assert.Equal(t, StatusNeedsConfirmation, stillWaiting.Status)

	dependentCard := loadMetadataRecord(t, f.cp, saved.ChangeID)
	cards := map[string]storedChangeCard{first.ChangeID: loadMetadataRecord(t, f.cp, first.ChangeID)}
	basis := changeRevisions(dependentCard.card.BasedOn)
	for _, test := range []struct {
		name       string
		earlier    *genhighbay.ChangeCard
		compatible bool
	}{
		{name: "previous agreement", earlier: first, compatible: true},
		{name: "different choice", earlier: replacement, compatible: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			prefix := []buildAgreement{ref(test.earlier)}
			compatible, err := designBasisMatches(basis, prefix, cards)
			require.NoError(t, err)
			assert.Equal(t, test.compatible, compatible, "an open target uses the compatible agreement")
			remaining, err := f.cp.reconcileMergedTargets(t.Context(), dependentCard, saved.RequestRevision,
				basis, "", []mergedBuildTarget{{agreements: prefix}}, cards)
			require.NoError(t, err)
			assert.Equal(t, test.compatible, remaining != nil, "the same agreement fits when it has landed")
		})
	}
}

// TestAgreementWithWaitingPredecessor confirms a finished Flow while the
// earlier request's question on an unfinished Flow legitimately waits.
func TestAgreementWithWaitingPredecessor(t *testing.T) {
	for _, test := range []struct {
		name    string
		answers bool
		state   genhighbay.EarlierRequestStateKind
	}{
		{name: "new authorization", answers: true, state: genhighbay.EarlierRequestStateKindRevised},
		{name: "no new authorization", state: genhighbay.EarlierRequestStateKindAgreed},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newDeclinedAnswersFixture(t)
			f.decisions[declinedNewKey].FlowKey = declinedLaterFlow
			f.propose("earlier design", declinedNewKey)
			waiting := f.card
			f.earlier = waiting
			f.proposeChange("chg-dependent", "dependent design", declinedNewKey)
			require.NoError(t, confirmReviewedDependency(f, waiting))
			saved := f.card
			require.Equal(t, StatusConfirmed, saved.Status)
			before := readDecisionSnapshot(t, f.cp, f.user, saved.ChangeID, saved.RequestRevision)
			require.Len(t, before.Decisions, 1)
			require.Len(t, before.BasedOn, 1)
			require.Equal(t, genhighbay.EarlierRequestStateKindProposal, before.BasedOn[0].State.Kind())
			require.Equal(t, genhighbay.DecisionStandingKindDecideInPredecessor,
				before.Decisions[0].Assessment.Standing.Kind())

			f.earlier, f.card = nil, waiting
			if test.answers {
				f.answer(declinedNewKey, 0)
			}
			require.NoError(t, f.agree())
			f.restart()
			after := readDecisionSnapshot(t, f.cp, f.user, saved.ChangeID, saved.RequestRevision)
			require.Len(t, after.Decisions, 1)
			assert.Equal(t, before.Decisions[0].Assessment.Standing, after.Decisions[0].Assessment.Standing)
			assert.Equal(t, test.state, after.BasedOn[0].State.Kind())
		})
	}
}

// confirmReviewedDependency agrees to the selected proposal with the earlier
// revision the test's owner actually reviewed.
func confirmReviewedDependency(f *declinedAnswersFixture, earlier ...*genhighbay.ChangeCard) error {
	f.t.Helper()
	reviewed := make([]*genhighbay.ChangeRevision, 0, len(earlier))
	for _, card := range earlier {
		reviewed = append(reviewed, &genhighbay.ChangeRevision{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		})
	}
	card, err := confirmStudioFixture(f.t, f.cp, f.user, &genhighbay.ConfirmIntentPayload{
		ChangeID: f.card.ChangeID, RequestRevision: f.latest(), WaiveSkeptic: true,
		ReviewedPredecessors: reviewed,
		Answers:              map[string]string{}, Examples: f.card.Examples,
	})
	if err == nil {
		f.card = card
	}
	return err
}
