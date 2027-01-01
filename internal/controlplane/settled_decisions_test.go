// This file checks that agreed and declined versions keep the Decisions they had.

package controlplane

import (
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestReopenedDeclinedVersionKeepsItsDecisions reads one version just before
// its decline and again after later work that could change what it shows.
func TestReopenedDeclinedVersionKeepsItsDecisions(t *testing.T) {
	t.Parallel()
	one, both := []string{declinedAgreedKey}, []string{declinedAgreedKey, declinedNewKey}
	for _, test := range []struct {
		name string
		// before saves the proposal whose last version is reopened.
		before func(f *declinedAnswersFixture)
		// after runs once the proposal is declined.
		after func(f *declinedAnswersFixture)
		// shows is part of what the version has to show.
		shows string
	}{
		{
			name: "a removal accepted on its earlier draft",
			before: func(f *declinedAnswersFixture) {
				f.revise("first draft", declinedNewKey)
				f.saveAppliedRemoval()
				f.revise("last draft", declinedNewKey)
			},
			after: func(f *declinedAnswersFixture) {
				f.revise("next", one...)
				require.NoError(f.t, f.agree())
			},
			shows: declinedNewKey + ": open",
		},
		{
			name: "choices it left out, after a later agreement",
			before: func(f *declinedAnswersFixture) {
				f.revise("first draft", both...)
				f.answer(declinedNewKey, 0)
				f.revise("last draft")
			},
			after: func(f *declinedAnswersFixture) {
				f.revise("next", one...)
				require.NoError(f.t, f.agree())
			},
			shows: "left out: " + declinedNewKey,
		},
		{
			name: "a removal accepted only on a repeat of its earlier draft",
			before: func(f *declinedAnswersFixture) {
				f.revise("first draft")
				f.revise("last draft")
			},
			after: func(f *declinedAnswersFixture) {
				f.revise("first draft")
				f.saveAppliedRemoval()
				f.decline()
			},
			shows: "left out: " + declinedAgreedKey,
		},
		{
			name: "an answer its earlier draft no longer holds after a repeat",
			before: func(f *declinedAnswersFixture) {
				f.revise("first draft", both...)
				f.answer(declinedNewKey, 0)
				f.revise("last draft", one...)
			},
			after: func(f *declinedAnswersFixture) {
				f.revise("first draft", both...)
				f.decline()
			},
			shows: "left out: " + declinedNewKey,
		},
		{
			name: "no answer from an earlier declined proposal",
			before: func(f *declinedAnswersFixture) {
				f.revise("another proposal", both...)
				f.answer(declinedNewKey, 0)
				f.revise("another draft", both...)
				f.decline()
				f.revise("last draft", both...)
			},
			after: func(*declinedAnswersFixture) {},
			shows: declinedNewKey + ": open",
		},
		{
			name: "an answer whose draft numbers outlive a restart",
			before: func(f *declinedAnswersFixture) {
				f.revise("first draft", both...)
				f.answer(declinedNewKey, 0)
				f.revise("middle draft", both...)
				f.revise("last draft", one...)
			},
			after: func(f *declinedAnswersFixture) {
				f.restart()
				f.revise("another proposal", one...)
				f.revise("another draft", one...)
				f.decline()
			},
			shows: "left out: " + declinedNewKey,
		},
		{
			name: "the person's own words instead of an option",
			before: func(f *declinedAnswersFixture) {
				f.revise("first draft", both...)
				f.saveAppliedWords("Send it on Monday.")
				f.revise("last draft", both...)
			},
			after: func(*declinedAnswersFixture) {},
			shows: declinedNewKey + ": open",
		},
		{
			name: "a removal of an earlier request's choice",
			before: func(f *declinedAnswersFixture) {
				change := f.card
				f.proposeChange("chg-earlier", "earlier request", declinedNewKey)
				f.answer(declinedNewKey, 0)
				require.NoError(f.t, f.agree())
				f.earlier, f.card = f.card, change
				f.revise("first draft", one...)
				f.saveAppliedRemoval()
				f.revise("last draft", one...)
			},
			after: func(*declinedAnswersFixture) {},
			shows: declinedAgreedKey + ": recorded_here",
		},
		{
			name: "a removal of its own promise in place of an earlier request's",
			before: func(f *declinedAnswersFixture) {
				change := f.card
				f.proposeChange("chg-earlier", "earlier request", declinedNewKey)
				f.answer(declinedNewKey, 0)
				require.NoError(f.t, f.agree())
				f.earlier, f.card = f.card, change
				reworded := *f.decisions[declinedNewKey]
				option := *reworded.Options[0]
				option.Commitment = new("Email the summary the next morning.")
				reworded.Options = []*genhighbay.StudioDecisionOption{&option}
				f.decisions[declinedNewKey] = &reworded
				f.revise("first draft", both...)
				f.answer(declinedNewKey, 0)
				f.revise("second draft", one...)
				f.saveAppliedRemoval()
				f.revise("last draft", one...)
			},
			after: func(*declinedAnswersFixture) {},
			shows: declinedAgreedKey + ": recorded_here",
		},
		{
			name: "an earlier request's choice made after its own was removed and agreed",
			before: func(f *declinedAnswersFixture) {
				f.revise("without")
				f.saveAppliedRemoval()
				require.NoError(f.t, f.agree())
				change := f.card
				f.proposeChange("chg-earlier", "earlier request", one...)
				f.answer(declinedAgreedKey, 0)
				require.NoError(f.t, f.agree())
				f.earlier, f.card = f.card, change
				f.revise("last draft", one...)
			},
			after: func(*declinedAnswersFixture) {},
			shows: declinedAgreedKey + ": settled_in_predecessor",
		},
		{
			name: "no choice of an earlier request that its agreement dropped",
			before: func(f *declinedAnswersFixture) {
				change := f.card
				f.proposeChange("chg-earlier", "earlier request", declinedNewKey)
				f.answer(declinedNewKey, 0)
				require.NoError(f.t, f.agree())
				f.earlier, f.card = f.card, change
				f.revise("dropped", one...)
				f.saveAppliedRemoval()
				require.NoError(f.t, f.agree())
				f.revise("last draft", both...)
			},
			after: func(*declinedAnswersFixture) {},
			shows: declinedNewKey + ": open",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newDeclinedAnswersFixture(t)
			f.agreeToTimeline()
			test.before(f)
			version := f.latest()
			want := f.decisionsShown(version)
			require.Contains(t, want, test.shows)
			if !strings.HasPrefix(test.shows, "left out") {
				assert.NotContains(t, want, "left out")
			}
			f.decline()
			test.after(f)
			assert.Equal(t, want, f.decisionsShown(version))
		})
	}
}

// TestDraftKeepsTheAgreementItWasMadeOn agrees again to the design a draft was
// made on. The agreement keeps its ID and gets a newer draft number, and the
// draft still starts from what that agreement had decided. One draft drops the
// choice an earlier request made, and the next keeps the one it made afterwards.
func TestDraftKeepsTheAgreementItWasMadeOn(t *testing.T) {
	t.Parallel()
	one := []string{declinedAgreedKey}
	for _, test := range []struct {
		name string
		// settle ends the draft's proposal.
		settle func(f *declinedAnswersFixture)
	}{
		{"declined", func(f *declinedAnswersFixture) { f.decline() }},
		{"agreed in a later draft", func(f *declinedAnswersFixture) {
			f.revise("final", one...)
			require.NoError(f.t, f.agree())
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newDeclinedAnswersFixture(t)
			f.agreeToTimeline()
			f.revise("without")
			f.saveAppliedRemoval()
			require.NoError(t, f.agree())
			base := f.card
			f.proposeChange("chg-earlier", "earlier request", one...)
			f.answer(declinedAgreedKey, 0)
			require.NoError(t, f.agree())
			f.earlier, f.card = f.card, base
			f.revise("dropped")
			f.saveAppliedRemoval()
			dropped := f.latest()

			change := f.card
			f.card, f.earlier = f.earlier, nil
			reworded := *f.decisions[declinedAgreedKey]
			option := *reworded.Options[0]
			option.Commitment = new("Responders see new events within a second.")
			reworded.Options = []*genhighbay.StudioDecisionOption{&option}
			f.decisions[declinedAgreedKey] = &reworded
			f.revise("earlier request again", one...)
			f.answer(declinedAgreedKey, 0)
			require.NoError(t, f.agree())
			f.earlier, f.card = f.card, change
			f.revise("kept", one...)
			kept := f.latest()

			shown := func() string { return f.decisionsShown(dropped) + "then\n" + f.decisionsShown(kept) }
			want := shown()
			require.NotContains(t, f.decisionsShown(dropped), declinedAgreedKey)
			require.Contains(t, f.decisionsShown(kept), declinedAgreedKey+": settled_in_predecessor")
			test.settle(f)
			assert.Equal(t, want, shown(), "after the proposal")
			entries := func() []savedDraftAgreement {
				return loadMetadataRecord(t, f.cp, base.ChangeID).draftAgreements
			}
			first := entries()[len(entries())-1]
			require.Equal(t, base.RequestRevision, first.RequestRevision)

			earlier := f.earlier
			for range 2 {
				f.earlier = nil
				f.revise("between")
				require.NoError(t, f.agree())
				f.revise("without")
				request := &genhighbay.ConfirmIntentPayload{
					ChangeID: base.ChangeID, RequestRevision: f.latest(),
					ReviewedPredecessors: f.card.ProposedRevision.BasedOn,
					Answers:              map[string]string{}, Examples: f.card.Examples, WaiveSkeptic: true,
				}
				again, err := confirmStudioFixture(t, f.cp, f.user, request)
				require.NoError(t, err)
				f.card = again
				require.Equal(t, base.RequestRevision, f.card.RequestRevision)
				f.earlier = earlier
				assert.Equal(t, want, shown(), "after the repeated agreement")
				before := entries()
				_, err = f.cp.ConfirmIntent(f.user, request)
				require.ErrorContains(t, err, "request_revision mismatch")
				_, err = f.cp.ConfirmIntent(f.user, &genhighbay.ConfirmIntentPayload{
					ChangeID: base.ChangeID, RequestRevision: again.RequestRevision,
					ReviewedPredecessors: again.BasedOn,
					Answers:              map[string]string{}, Examples: again.Examples,
				})
				require.NoError(t, err)
				assert.Equal(t, before, entries(), "after the same agreement is sent again")
				f.restart()
				assert.Equal(t, want, shown(), "after a restart")
			}
			assert.Contains(t, entries(), first)

			agreement := &genhighbay.BuildAgreement{ChangeID: base.ChangeID, RequestRevision: base.RequestRevision}
			_, err := f.cp.SetAsideChange(f.user, &genhighbay.SetAsideChangePayload{
				Agreement: agreement, From: genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
			})
			require.NoError(t, err)
			assert.Equal(t, want, shown(), "while set aside")
			require.NoError(t, f.cp.RestoreSetAsideChange(f.user, agreement))
			assert.Equal(t, want, shown(), "after it is restored")
		})
	}
}

// TestRepeatedDraftLeavesAgreementsAlone repeats the content of a draft saved
// before the agreement, with a different answer or removal. Whatever the person
// then does, the agreement, its draft, and requests built on it stay the same.
func TestRepeatedDraftLeavesAgreementsAlone(t *testing.T) {
	t.Parallel()
	one, both := []string{declinedAgreedKey}, []string{declinedAgreedKey, declinedNewKey}
	earlierRequest := func(f *declinedAnswersFixture) {
		f.proposeChange("chg-earlier", "earlier request", declinedNewKey)
		f.answer(declinedNewKey, 0)
		require.NoError(f.t, f.agree())
		f.earlier = f.card
		require.Contains(f.t, f.choicesInherited(f.earlier), declinedNewKey)
	}
	for _, test := range []struct {
		name string
		// before saves the drafts before the one the person agrees to.
		before func(f *declinedAnswersFixture)
		// repeat lists the Decisions in the repeated draft, and decide acts on it.
		repeat []string
		decide func(f *declinedAnswersFixture)
		// agreed lists the Decisions in the agreed design.
		agreed []string
		// inherits reports whether a dependent request gets the new Decision's
		// choice, and later whether the next agreement passes one on.
		inherits, later bool
	}{
		{
			name: "an answer on the repeat",
			before: func(f *declinedAnswersFixture) {
				f.propose("start", one...)
				f.answer(declinedAgreedKey, 0)
				f.revise("repeated", both...)
			},
			repeat: both, agreed: one, later: true,
			decide: func(f *declinedAnswersFixture) {
				f.answer(declinedNewKey, 0)
				require.Contains(f.t, f.decisionsShown(f.latest()), declinedNewKey+": recorded_here")
			},
		},
		{
			name: "a removal on the repeat of a choice the agreement keeps",
			before: func(f *declinedAnswersFixture) {
				earlierRequest(f)
				f.propose("repeated", one...)
				f.answer(declinedAgreedKey, 0)
			},
			repeat: one, decide: func(f *declinedAnswersFixture) { f.saveAppliedRemoval() },
			agreed: both, inherits: true,
		},
		{
			name: "a repeat of the draft whose removal the agreement accepted",
			before: func(f *declinedAnswersFixture) {
				earlierRequest(f)
				f.propose("repeated", one...)
				f.answer(declinedAgreedKey, 0)
				f.saveAppliedRemoval()
			},
			repeat: one, decide: func(*declinedAnswersFixture) {}, agreed: one,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newDeclinedAnswersFixture(t)
			test.before(f)
			f.revise("agreed", test.agreed...)
			draft := f.latest()
			require.NoError(t, f.agree())
			agreed := f.card
			inherited := func(agreement *genhighbay.ChangeCard) string {
				if f.earlier == nil {
					return f.choicesInherited(agreement)
				}
				return f.choicesInherited(agreement) + f.choicesInherited(f.earlier, agreement)
			}
			shown := func() string {
				return "agreement\n" + f.decisionsShown(agreed.RequestRevision) + "built on it\n" + inherited(agreed)
			}
			want, wantDraft := shown(), f.decisionsShown(draft)
			require.Contains(t, want, "inherits: "+declinedAgreedKey)
			require.Contains(t, wantDraft, declinedAgreedKey+": recorded_here")
			assert.Equal(t, test.inherits, strings.Contains(want, "inherits: "+declinedNewKey))
			check := func(when string) {
				t.Helper()
				assert.Equal(t, want, shown(), when)
				assert.Equal(t, wantDraft, f.decisionsShown(draft), when)
			}

			f.revise("another", both...)
			f.saveAppliedWords("Send it on Monday.")
			f.decline()
			check("after declining new content")
			f.revise("repeated", test.repeat...)
			test.decide(f)
			check("while the repeat waits")
			f.restart()
			check("after a restart")
			f.decline()
			check("after the decline")
			f.revise("agreed", test.agreed...)
			require.Equal(t, draft, f.latest())
			f.decline()
			check("after declining a repeat of the agreed draft")
			f.revise("repeated", test.repeat...)
			test.decide(f)
			f.revise("later", test.repeat...)
			require.NoError(t, f.agree())
			check("after another agreement")
			assert.Equal(t, test.later, strings.Contains(inherited(f.card), "inherits: "+declinedNewKey))
			f.restart()
			check("after another agreement and a restart")
		})
	}
}

// TestConfirmingAnAgreementAgainKeepsIt confirms an agreed design a second time
// after the earlier request it was proposed on agreed to another design. The
// Agreement still records the choice it dropped and keeps its ID. Drafts
// declined before and after still open, also after a restart.
func TestConfirmingAnAgreementAgainKeepsIt(t *testing.T) {
	t.Parallel()
	f := newDeclinedAnswersFixture(t)
	f.propose("earlier design", declinedNewKey)
	f.answer(declinedNewKey, 0)
	waiting := f.card
	f.earlier = waiting
	f.proposeChange("chg-dependent", "dependent design")
	dependent := f.card
	f.earlier, f.card = nil, waiting
	require.NoError(t, f.agree())
	earlier := f.card

	f.earlier, f.card = waiting, dependent
	f.saveAppliedRemoval()
	reviewed := f.terms()
	require.Len(t, reviewed.removals, 1)
	require.NoError(t, confirmReviewedDependency(f, earlier))
	agreed := f.card
	record := loadMetadataRecord(t, f.cp, agreed.ChangeID)
	require.Len(t, record.decisionChanges, 1)
	require.NotNil(t, record.decisionChanges[0].Ended)
	f.revise("declined before", declinedNewKey)
	f.decline()

	f.earlier, f.card = nil, earlier
	f.revise("another earlier design", declinedNewKey)
	require.NoError(t, f.agree())

	f.earlier = waiting
	again, err := f.cp.ConfirmIntent(f.user, &genhighbay.ConfirmIntentPayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
		ReviewedPredecessors: agreed.BasedOn,
		ReviewedChoices:      reviewed.choices,
		ReviewedRemovals:     reviewed.removals,
		Answers:              map[string]string{}, Examples: agreed.Examples,
	})
	require.NoError(t, err)
	assert.Equal(t, agreed.RequestRevision, again.RequestRevision)
	assert.Equal(t, record.decisionChanges, loadMetadataRecord(t, f.cp, agreed.ChangeID).decisionChanges)

	f.card = again
	f.revise("declined after", declinedNewKey)
	f.decline()
	f.restart()
	_, err = f.cp.GetChange(f.user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, []savedDraftAgreement{{DraftSeq: record.draftSeq, RequestRevision: agreed.RequestRevision}},
		loadMetadataRecord(t, f.cp, agreed.ChangeID).draftAgreements)
}

// TestRepeatedAgreementKeepsEarlierChoices agrees to a design, to another one,
// and then to the first design again. Equal choices of this change give the
// same ID, and different ones get their own.
func TestRepeatedAgreementKeepsEarlierChoices(t *testing.T) {
	t.Parallel()
	both := []string{declinedAgreedKey, declinedNewKey}
	shown := func(f *declinedAnswersFixture, agreements ...*genhighbay.ChangeCard) string {
		var all strings.Builder
		for _, agreement := range agreements {
			all.WriteString(f.decisionsShown(agreement.RequestRevision))
			all.WriteString(f.choicesInherited(agreement))
		}
		require.Contains(f.t, all.String(), "inherits: "+declinedNewKey)
		return all.String()
	}
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprintf("own choice changed %t", change), func(t *testing.T) {
			t.Parallel()
			f := newDeclinedAnswersFixture(t)
			f.propose("start", both...)
			f.answer(declinedAgreedKey, 0)
			f.answer(declinedNewKey, 0)
			require.NoError(t, f.agree())
			// Leaving the Decisions out for one draft drops their saved answers,
			// so the next agreement takes them from the one before it.
			f.revise("without")
			f.revise("first", both...)
			require.NoError(t, f.agree())
			first := f.card
			f.revise("without")
			f.revise("second", both...)
			if change {
				f.answer(declinedAgreedKey, 1)
			}
			require.NoError(t, f.agree())
			second := f.card
			want := shown(f, first, second)

			f.revise("without")
			f.revise("first", both...)
			require.NoError(t, f.agree())
			assert.Equal(t, change, first.RequestRevision != f.card.RequestRevision)
			assert.Equal(t, want, shown(f, first, second))
			f.restart()
			assert.Equal(t, want, shown(f, first, second))
		})
	}
}

// TestRepeatedAgreementCoversOtherChoices agrees to a design whose unfinished
// Flow asks a question, changes the choice behind it, and agrees to the same
// design again. The new agreement shares the first one's ID only when both
// stand on the same choice. Earlier agreements never change.
func TestRepeatedAgreementCoversOtherChoices(t *testing.T) {
	t.Parallel()
	const own, letter = "Text the summary when the incident closes.", "Send a letter when the incident closes."
	both := []string{declinedAgreedKey, declinedNewKey}
	remove := func(f *declinedAnswersFixture) string {
		f.revise("dropped", declinedAgreedKey)
		f.saveAppliedRemoval()
		dropped := f.latest()
		require.NoError(f.t, f.agree())
		return dropped
	}
	replaceAndRemove := func(f *declinedAnswersFixture) string {
		f.revise("own", both...)
		f.answer(declinedNewKey, 1)
		require.NoError(f.t, f.agree())
		return remove(f)
	}
	stopOffering := func(f *declinedAnswersFixture) string {
		asked := f.decisions[declinedNewKey]
		other := *asked
		other.Options = []*genhighbay.StudioDecisionOption{decisionOption("Send a letter", letter)}
		f.decisions[declinedNewKey] = &other
		f.revise("letter", both...)
		f.answer(declinedNewKey, 0)
		require.NoError(f.t, f.agree())
		f.decisions[declinedNewKey] = asked
		return ""
	}
	for _, test := range []struct {
		name string
		// answered is the Decision the earlier request chose.
		answered string
		// change runs between the two agreements to the same design. It returns
		// the draft that left the Decision out, if any.
		change func(f *declinedAnswersFixture) string
		// sameID reports whether both agreements stand on the same choice.
		sameID bool
		// want is what the repeated agreement saves.
		want savedDecisionChange
	}{
		{name: "the earlier request's choice removed", answered: declinedNewKey, change: remove},
		{name: "its replacement removed", answered: declinedNewKey, change: replaceAndRemove},
		{name: "an own choice removed, none before it", answered: declinedAgreedKey, change: replaceAndRemove, sameID: true},
		{
			name: "its replacement no longer offered", answered: declinedNewKey, change: stopOffering,
			want: savedDecisionChange{DecisionKey: declinedNewKey, OwnCommitment: letter},
		},
		{
			name: "an own choice no longer offered", answered: declinedAgreedKey, change: stopOffering,
			want: savedDecisionChange{DecisionKey: declinedNewKey, OwnCommitment: letter},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newDeclinedAnswersFixture(t)
			asked := *f.decisions[declinedNewKey]
			asked.Options = append(slices.Clone(asked.Options), decisionOption("Text the summary", own))
			f.decisions[declinedNewKey] = &asked
			request := func(changeID, key string, option int) *genhighbay.ChangeCard {
				f.proposeChange(changeID, changeID, key)
				f.answer(key, option)
				require.NoError(t, f.agree())
				return f.card
			}
			another := request("chg-another", declinedNewKey, 1)
			f.earlier = request("chg-earlier", test.answered, 0)
			if test.want.DecisionKey == "" && !test.sameID {
				test.want = savedDecisionChange{DecisionKey: declinedNewKey, Ended: &savedEndedChoice{
					Source:     changeRevision{ChangeID: "chg-earlier", RequestRevision: f.earlier.RequestRevision},
					Commitment: "Email the summary when the incident closes.",
				}}
			}
			later := asked
			later.FlowKey = declinedLaterFlow
			f.decisions[declinedNewKey] = &later
			f.propose("first", both...)
			if test.answered != declinedAgreedKey {
				f.answer(declinedAgreedKey, 0)
			}
			require.NoError(t, f.agree())
			first := f.card
			shown := func(agreement *genhighbay.ChangeCard) string {
				return f.decisionsShown(agreement.RequestRevision) + f.choicesInherited(f.earlier, agreement)
			}
			wantFirst := shown(first)

			dropped := test.change(f)
			second := f.card
			wantSecond := shown(second)
			f.revise("first", both...)
			wantRepeat := f.decisionsShown(f.latest())
			if os.Geteuid() != 0 {
				require.NoError(t, os.Chmod(f.options.CardsDir, 0o500))
				err := f.agree()
				require.NoError(t, os.Chmod(f.options.CardsDir, 0o700))
				require.Error(t, err)
				assert.Equal(t, wantRepeat, f.decisionsShown(f.latest()), "after a failed save")
				assert.Equal(t, wantFirst, shown(first), "after a failed save")
				assert.Equal(t, wantSecond, shown(second), "after a failed save")
			}
			require.NoError(t, f.agree())
			repeat := f.card
			assert.Equal(t, test.sameID, first.RequestRevision == repeat.RequestRevision)
			record := loadMetadataRecord(t, f.cp, repeat.ChangeID)
			var effects []savedDecisionChange
			for _, change := range record.decisionChanges {
				if change.Ended != nil || change.OwnCommitment != "" {
					effects = append(effects, change)
				}
			}
			if test.sameID {
				assert.Empty(t, effects)
			} else {
				require.Len(t, effects, 1)
				effect := effects[0]
				assert.Equal(t, test.want.DecisionKey, effect.DecisionKey)
				assert.Equal(t, test.want.Ended, effect.Ended)
				assert.Equal(t, test.want.OwnCommitment, effect.OwnCommitment)
				if effect.OwnCommitment != "" {
					previous, found, err := record.revisionMetadataAt(second.RequestRevision)
					require.NoError(t, err)
					require.True(t, found)
					authorization := decisionChangeFor(previous.decisionChanges, effect.DecisionKey)
					assert.Equal(t, authorization.AuthorizedDraft, effect.AuthorizedDraft)
					assert.Equal(t, authorization.authorizationSource(previous.card), effect.authorizationSource(record.card))
				}
				assert.NotEqual(t, wantFirst, shown(repeat))
			}
			wantThird := shown(repeat)
			for _, when := range []string{"after agreeing again", "after a restart"} {
				assert.Equal(t, wantFirst, shown(first), when)
				assert.Equal(t, wantSecond, shown(second), when)
				assert.Equal(t, wantThird, shown(repeat), when)
				if dropped != "" {
					// The other request's choice has a different source and promise.
					assert.Contains(t, f.choicesInherited(another, second), own, when)
					assert.Contains(t, f.choicesInherited(another, repeat), own, when)
					assert.Contains(t, f.choicesInherited(repeat, another), own, when)
					f.cp.mu.Lock()
					basis, err := f.cp.readDecisionBasis(agreedOwner, []changeRevision{
						{ChangeID: another.ChangeID, RequestRevision: another.RequestRevision},
						{ChangeID: first.ChangeID, RequestRevision: dropped},
					}, refreshDecisionBasis)
					f.cp.mu.Unlock()
					require.NoError(t, err)
					require.NotNil(t, basis.choices[declinedNewKey].choice, when)
					assert.Equal(t, own, basis.choices[declinedNewKey].choice.Commitment, when)
				}
				f.restart()
			}
			if test.want.OwnCommitment != "" {
				record.settledDecisions = nil
				err := record.readSettledDecisions(record.revisionInForce(), decisionBasis{choices: map[string]earlierDecision{}})
				assert.ErrorContains(t, err, "does not match its agreement")
			}
		})
	}
}

// TestRepeatedAgreementKeepsTypedAnswers restores the design of an earlier
// agreement after the person answered an unfinished Flow in other words. The
// server applies every answer and restore.
func TestRepeatedAgreementKeepsTypedAnswers(t *testing.T) {
	t.Parallel()
	const monday, friday = "Send it on Monday.", "Send it on Friday."
	f := newDeclinedAnswersFixture(t)
	f.useDraft("start")
	later := *f.decisions[declinedNewKey]
	later.FlowKey = declinedLaterFlow
	f.decisions[declinedNewKey] = &later
	answer := func(words, tag string) string {
		_, err := f.cp.AnswerDecisions(f.user, &genhighbay.AnswerDecisionsPayload{
			ChangeID: f.card.ChangeID, RequestRevision: f.latest(),
			Answers: []*genhighbay.DecisionSubmission{{
				DecisionKey: declinedNewKey, Answer: genhighbay.NewDecisionChoiceCustomAnswer(
					genhighbay.DecisionChoiceBranchCustomAnswer(words)),
			}},
		})
		require.NoError(t, err)
		f.apply(tag, declinedNewKey)
		require.NoError(t, f.agree())
		return f.card.RequestRevision
	}
	restore := func(target, tag string) {
		_, err := f.cp.RestoreDesignRevision(f.user, &genhighbay.RestoreDesignRevisionPayload{
			ChangeID: f.card.ChangeID, BaseRevision: f.latest(), TargetRevision: target,
			IdempotencyKey: fmt.Sprintf("restore-%d", f.operations),
		})
		require.NoError(t, err)
		f.apply(tag, declinedNewKey)
	}
	assertWords := func(want map[string]string, when string) {
		t.Helper()
		for revision, words := range want {
			saved := findAnswerByKey(readDecisionSnapshot(
				t, f.cp, f.user, f.card.ChangeID, revision).DecisionAnswers, declinedNewKey)
			require.NotNil(t, saved, when)
			assert.Equal(t, words, saved.Answer, when)
			assert.Nil(t, saved.Commitment, when)
		}
	}
	f.propose("start", declinedNewKey)
	first := answer(monday, "first")
	second := answer(friday, "second")
	want := map[string]string{first: monday, second: friday}
	assertWords(want, "after two agreements")

	restore(first, "first")
	assertWords(want, "while the repeat waits")
	f.decline()
	assertWords(want, "after declining the repeat")

	restore(first, "first")
	require.NoError(t, f.agree())
	repeat := f.card.RequestRevision
	require.NotContains(t, want, repeat, "other words need another agreement ID")
	want[repeat] = friday
	assertWords(want, "after agreeing to the repeat")

	restore(second, "second")
	require.NoError(t, f.agree())
	assert.Equal(t, second, f.card.RequestRevision, "the same words keep the agreement ID")
	f.restart()
	assertWords(want, "after a restart")
}

// TestReplacingTheDesignKeepsEverythingElse covers each saved field, so a new
// one is kept unless the design in force owns it.
func TestReplacingTheDesignKeepsEverythingElse(t *testing.T) {
	t.Parallel()
	var empty, before storedChangeCard
	var revision storedRevision
	fillFields(reflect.ValueOf(&before).Elem())
	fillFields(reflect.ValueOf(&revision).Elem())
	empty.setRevisionInForce(revision)
	assert.Equal(t, revision, empty.revisionInForce())
	after := before
	after.setRevisionInForce(revision)

	kept, design := reflect.ValueOf(before), reflect.TypeFor[storedRevision]()
	for i := range kept.NumField() {
		field := kept.Type().Field(i)
		if _, owned := design.FieldByName(field.Name); owned {
			continue
		}
		require.False(t, kept.Field(i).IsZero(), field.Name)
		assert.True(t, reflect.DeepEqual(fieldValue(&before, i), fieldValue(&after, i)), field.Name)
	}
}

// fillFields gives every field of a struct a value other than its zero value.
func fillFields(value reflect.Value) {
	for i := range value.NumField() {
		field := value.Field(i)
		field = reflect.NewAt(field.Type(), field.Addr().UnsafePointer()).Elem()
		switch field.Kind() {
		case reflect.Pointer:
			field.Set(reflect.New(field.Type().Elem()))
		case reflect.Map:
			field.Set(reflect.MakeMap(field.Type()))
		case reflect.Slice:
			field.Set(reflect.MakeSlice(field.Type(), 1, 1))
		case reflect.String:
			field.SetString("saved")
		case reflect.Uint64:
			field.SetUint(7)
		case reflect.Bool:
			field.SetBool(true)
		case reflect.Struct:
			fillFields(field)
		}
	}
}

// fieldValue reads one field of a saved change.
func fieldValue(record *storedChangeCard, i int) any {
	field := reflect.ValueOf(record).Elem().Field(i)
	return reflect.NewAt(field.Type(), field.Addr().UnsafePointer()).Elem().Interface()
}

// TestSettledDecisionsRecordOnlyChanges declines drafts that share one answer,
// then repeats them all, so no version reads the first record any more.
func TestSettledDecisionsRecordOnlyChanges(t *testing.T) {
	t.Parallel()
	f := newDeclinedAnswersFixture(t)
	f.agreeToTimeline()
	var previous uint64
	for range 2 {
		for draft := range 3 {
			f.revise(fmt.Sprintf("draft %d", draft), declinedAgreedKey)
		}
		f.decline()
		saved := loadMetadataRecord(t, f.cp, f.card.ChangeID).settledDecisions
		require.Len(t, saved, 1)
		assert.Equal(t, declinedAgreedKey, saved[0].DecisionKey)
		assert.Greater(t, saved[0].DraftSeq, previous)
		previous = saved[0].DraftSeq
	}

	// The drafts made on the first agreement share one record of it, kept until
	// a later proposal that repeats every one of them is settled.
	agreements := func() []savedDraftAgreement {
		return loadMetadataRecord(t, f.cp, f.card.ChangeID).draftAgreements
	}
	first := savedDraftAgreement{DraftSeq: 1, RequestRevision: f.card.RequestRevision}
	assert.Equal(t, []savedDraftAgreement{first}, agreements())
	f.revise("other", declinedAgreedKey)
	require.NoError(t, f.agree())
	for _, tag := range []string{"draft 0", "draft 1", "draft 2", "other"} {
		f.revise(tag, declinedAgreedKey)
	}
	assert.Equal(t, []savedDraftAgreement{first}, agreements())
	f.decline()
	require.Len(t, agreements(), 1)
	assert.Equal(t, f.card.RequestRevision, agreements()[0].RequestRevision)
}

// TestDraftNumbersStayAboveSavedVersions covers a store Highbay can read only
// in part, and one it cannot read at all.
func TestDraftNumbersStayAboveSavedVersions(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	record := storedChangeCard{draftSeq: 3, designHistory: map[string]savedHistoricalDesign{
		"declined": {Revision: &proposedFile{DraftSeq: 6}},
	}}
	require.NoError(t, os.WriteFile(cp.cards.path("chg-unreadable"), []byte("{"), 0o600))
	cp.mu.Lock()
	defer cp.mu.Unlock()
	next, err := cp.nextDraftSeqLocked(record)
	require.NoError(t, err)
	assert.Equal(t, uint64(7), next)

	closed := &ControlPlane{cards: &cardStore{}}
	_, err = closed.nextDraftSeqLocked(record)
	assert.ErrorIs(t, err, errCardsClosed)
}

// TestSavedSettledDecisionsMatchTheirSources covers each refused record.
func TestSavedSettledDecisionsMatchTheirSources(t *testing.T) {
	t.Parallel()
	const key = declinedNewKey
	promise := "Email the summary when the incident closes."
	file := func(states ...savedSettledDecision) cardFile {
		return cardFile{
			Card: &savedCard{ChangeID: "chg-summary"},
			DesignUpdates: []savedDesignUpdate{{Item: genhighbay.DesignUpdate{
				UpdateID: "answered",
				Input: genhighbay.NewDesignUpdateEditAnswer(&genhighbay.DesignUpdateEditBranchAnswer{
					Choices: []*genhighbay.DesignAnswer{{DecisionKey: key}},
				}),
				Status: genhighbay.NewDesignUpdateStateApplied(&genhighbay.DesignUpdateStateBranchApplied{}),
			}}},
			SettledDecisions: states,
		}
	}
	choice := func(changeID, decisionKey string) *savedSettledChoice {
		return &savedSettledChoice{
			Question: "How should the incident summary arrive?",
			Commitment: &genhighbay.RecordedCommitment{
				Source: &genhighbay.ChangeRevision{ChangeID: changeID}, Commitment: promise,
			},
			Answer: &genhighbay.DecisionAnswerState{DecisionKey: decisionKey, Commitment: &promise},
		}
	}
	valid := savedSettledDecision{DraftSeq: 2, DecisionKey: key, Choice: choice("chg-summary", key), Updates: []string{"answered"}}
	require.NoError(t, validateSettledDecisions(file(valid, savedSettledDecision{DraftSeq: 3, DecisionKey: key})))
	for _, test := range []struct {
		name    string
		states  []savedSettledDecision
		refusal string
	}{
		{"no Decision", []savedSettledDecision{{DraftSeq: 2}}, "no key"},
		{"repeated draft", []savedSettledDecision{valid, valid}, "out of draft order"},
		{"another change", []savedSettledDecision{{DraftSeq: 2, DecisionKey: key, Choice: choice("chg-other", key)}}, "recorded choice"},
		{"another answer", []savedSettledDecision{{DraftSeq: 2, DecisionKey: key, Choice: choice("chg-summary", "other")}}, "recorded choice"},
		{"unknown update", []savedSettledDecision{{DraftSeq: 2, DecisionKey: key, Updates: []string{"gone"}}}, "unknown Design update"},
		{"unrelated update", []savedSettledDecision{{DraftSeq: 2, DecisionKey: "other", Updates: []string{"answered"}}}, "did not decide it"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorContains(t, validateSettledDecisions(file(test.states...)), test.refusal)
		})
	}

	saved := func(agreements ...savedDraftAgreement) cardFile {
		return cardFile{
			Card: &savedCard{ChangeID: "chg-summary", RequestRevision: "current", Status: StatusConfirmed},
			DesignHistory: map[string]savedHistoricalDesign{
				"earlier": {Revision: &proposedFile{Card: &savedCard{Status: StatusConfirmed}}},
				"draft":   {Revision: &proposedFile{Card: &savedCard{Status: StatusNeedsConfirmation}}},
			},
			DraftAgreements: agreements,
		}
	}
	require.NoError(t, validateSettledDecisions(saved(
		savedDraftAgreement{2, "earlier"}, savedDraftAgreement{4, "current"}, savedDraftAgreement{6, "earlier"},
	)))
	for refusal, agreements := range map[string][]savedDraftAgreement{
		"out of draft order": {{4, "current"}, {2, "earlier"}},
		"unknown agreement":  {{2, "gone"}},
		"did not agree to":   {{2, "draft"}},
	} {
		assert.ErrorContains(t, validateSettledDecisions(saved(agreements...)), refusal)
	}
}

// decisionsShown renders each Decision, the option marked as in the draft and
// the choices left out, as get_studio_snapshot returns them for one version.
func (f *declinedAnswersFixture) decisionsShown(version string) string {
	f.t.Helper()
	snapshot := readDecisionSnapshot(f.t, f.cp, f.user, f.card.ChangeID, version)
	var shown strings.Builder
	for _, decision := range snapshot.Decisions {
		fmt.Fprintf(&shown, "%s: %s", decision.Key, decision.Assessment.Standing.Kind())
		for _, option := range decision.Options {
			if option.InDraft {
				fmt.Fprintf(&shown, ", in draft: %s", option.Label)
			}
		}
		shown.WriteString("\n")
	}
	for _, removal := range snapshot.DecisionRemovals {
		fmt.Fprintf(&shown, "left out: %s %s\n", removal.DecisionKey, describeChoice(removal.Previous))
	}
	return shown.String()
}

// TestRestoredAgreementKeepsEarlierChoiceRemovals verifies that promises a
// person agreed to end stay ended in Studio and the Builder after the earlier
// request authorizes the same promise again.
func TestRestoredAgreementKeepsEarlierChoiceRemovals(t *testing.T) {
	for _, test := range []struct {
		name, restoredDesign string
		unfinished           bool
	}{
		{name: "first design and omitted Decision", restoredDesign: "first"},
		{name: "carried choice on an unfinished Flow", restoredDesign: "carried", unfinished: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newDeclinedAnswersFixture(t)
			key := declinedNewKey
			decision := f.decisions[key]
			decision.Options = append(decision.Options,
				decisionOption("Text the summary", "Text the summary when the incident closes."))
			f.proposeChange("chg-earlier", "first", key)
			f.answer(key, 0)
			require.NoError(t, f.agree())
			original := f.card
			f.revise("carried", key)
			require.NoError(t, f.agree())
			carried := f.card
			require.Equal(t, f.choicesInherited(original), f.choicesInherited(carried))

			f.earlier = carried
			f.proposeChange("chg-declined", "keeps the earlier choice", key)
			require.NoError(t, f.agree())
			f.revise("declines a proposed removal")
			f.saveAppliedRemoval()
			declined := f.latest()
			beforeDecline := f.decisionsShown(declined)
			require.NotContains(t, beforeDecline, key)
			f.decline()
			declinedChange := f.card

			f.proposeChange("chg-dependent", "leaves out the earlier choice", declinedAgreedKey)
			f.answer(declinedAgreedKey, 0)
			f.saveAppliedRemoval()
			if test.unfinished {
				later := *decision
				later.FlowKey = declinedLaterFlow
				f.decisions[key] = &later
				f.revise("removes the choice on an unfinished Flow", declinedAgreedKey, key)
			}
			require.NoError(t, f.agree())
			dependent := f.card
			f.decisions[key] = decision

			builderCommitments := func() int {
				t.Helper()
				f.cp.mu.RLock()
				defer f.cp.mu.RUnlock()
				items, err := f.cp.builderAgreements(heldBuild{
					record: storedChangeCard{owner: agreedOwner},
					file: buildFile{Targets: []publishedBuildTarget{{
						buildTarget: buildTarget{Agreements: []buildAgreement{{
							ChangeID: dependent.ChangeID, RequestRevision: dependent.RequestRevision,
						}}},
					}}},
				}, "intake")
				require.NoError(t, err)
				require.Len(t, items, 1)
				for _, commitment := range items[0].Commitments {
					assert.NotEqual(t, key, commitment.DecisionKey)
				}
				return len(items[0].Commitments) + items[0].OtherCommitments
			}
			beforeAgreement := f.decisionsShown(dependent.RequestRevision)
			require.Equal(t, 1, builderCommitments(), "the Builder receives the agreement's own choice")

			f.earlier, f.card = nil, carried
			f.revise("first", key)
			require.NoError(t, f.agree())
			assert.Equal(t, original.RequestRevision, f.card.RequestRevision,
				"restoring the same design while Email still stands retains the Agreement")
			f.revise("text", key)
			f.answer(key, 1)
			require.NoError(t, f.agree())
			f.revise("without the Decision")
			f.revise(test.restoredDesign, key)
			f.answer(key, 0)
			require.NoError(t, f.agree())
			fresh := f.card
			assert.NotEqual(t, original.RequestRevision, fresh.RequestRevision)
			assert.NotEqual(t, carried.RequestRevision, fresh.RequestRevision)
			assert.Contains(t, f.choicesInherited(fresh), fresh.RequestRevision)
			f.restart()

			f.card = declinedChange
			assert.Equal(t, beforeDecline, f.decisionsShown(declined))
			f.card = dependent
			assert.Equal(t, beforeAgreement, f.decisionsShown(dependent.RequestRevision))
			assert.Equal(t, 1, builderCommitments(), "the removed choice does not become a Builder commitment")

			f.earlier = fresh
			f.proposeChange("chg-fresh", "proposes removing the fresh choice", declinedAgreedKey)
			snapshot := readDecisionSnapshot(t, f.cp, f.user, f.card.ChangeID, f.latest())
			require.Len(t, snapshot.DecisionRemovals, 1)
			assert.Equal(t, fresh.RequestRevision, snapshot.DecisionRemovals[0].Previous.Source.RequestRevision)

			record := loadMetadataRecord(t, f.cp, fresh.ChangeID)
			old := original
			if test.restoredDesign == "carried" {
				old = carried
			}
			compatible, err := sameDesignCommitments(record, old.RequestRevision, fresh.RequestRevision, StatusConfirmed)
			require.NoError(t, err)
			assert.False(t, compatible, "a Build cannot substitute the newly authorized choice")

			if test.unfinished {
				damaged := record
				damaged.decisionChanges = slices.Clone(record.decisionChanges)
				require.Len(t, damaged.decisionChanges, 1)
				damaged.decisionChanges[0].AuthorizedDraft--
				saveMetadataRecord(t, f.cp, damaged)
				_, err = f.cp.GetChange(f.user, &genhighbay.GetChangePayload{ChangeID: fresh.ChangeID})
				assert.ErrorContains(t, err, "does not match its request_revision")

				damaged.decisionChanges[0] = record.decisionChanges[0]
				damaged.decisionChanges[0].AuthorizationRevision = original.RequestRevision
				card, base := *record.card, record.revisionInForce()
				card.RequestRevision, err = record.confirmedRevisionIdentity(
					&card, &base, record.decisionAnswers, damaged.decisionChanges, false,
				)
				require.NoError(t, err)
				damaged.card = &card
				saveMetadataRecord(t, f.cp, damaged)
				_, err = f.cp.GetChange(f.user, &genhighbay.GetChangePayload{ChangeID: fresh.ChangeID})
				assert.ErrorContains(t, err, "names an invalid source")

				damaged = record
				damaged.designHistory = maps.Clone(record.designHistory)
				archived := damaged.designHistory[carried.RequestRevision]
				require.NotNil(t, archived.Revision)
				file := *archived.Revision
				file.DecisionChanges = slices.Clone(file.DecisionChanges)
				require.Len(t, file.DecisionChanges, 1)
				require.Equal(t, original.RequestRevision, file.DecisionChanges[0].AuthorizationRevision)
				file.DecisionChanges[0].AuthorizationRevision = ""
				archived.Revision = &file
				damaged.designHistory[carried.RequestRevision] = archived
				saveMetadataRecord(t, f.cp, damaged)
				_, err = f.cp.GetStudioSnapshot(f.user, &genhighbay.GetStudioSnapshotPayload{
					ChangeID: &dependent.ChangeID, RequestRevision: &dependent.RequestRevision,
				})
				assert.ErrorContains(t, err, "does not match its request_revision")
			}
		})
	}
}

// choicesInherited lists what a request built on these agreements starts from.
func (f *declinedAnswersFixture) choicesInherited(agreements ...*genhighbay.ChangeCard) string {
	f.t.Helper()
	var refs []changeRevision
	for _, card := range agreements {
		refs = append(refs, changeRevision{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision})
	}
	f.cp.mu.Lock()
	defer f.cp.mu.Unlock()
	basis, err := f.cp.readDecisionBasis(agreedOwner, refs, agreedDecisionBasis)
	require.NoError(f.t, err)
	var choices strings.Builder
	for _, key := range slices.Sorted(maps.Keys(basis.choices)) {
		fmt.Fprintf(&choices, "inherits: %s %s\n", key, describeChoice(basis.choices[key].choice))
	}
	return choices.String()
}

// describeChoice states a choice's exact source and promise.
func describeChoice(choice *genhighbay.RecordedCommitment) string {
	return fmt.Sprintf("%q from %s at %s", choice.Commitment, choice.Source.ChangeID, choice.Source.RequestRevision)
}
