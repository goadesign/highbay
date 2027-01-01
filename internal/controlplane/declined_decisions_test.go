// This file checks that a reopened declined version keeps the Decisions it had.

package controlplane

import (
	"fmt"
	"os"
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
				f.revise("first draft")
				f.saveAppliedRemoval()
				f.revise("last draft")
			},
			after: func(f *declinedAnswersFixture) {
				f.revise("next", one...)
				require.NoError(f.t, f.agree())
			},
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
				earlier := f.card
				f.card = change
				f.reviseOn(earlier, "first draft", one...)
				f.saveAppliedRemoval()
				f.reviseOn(earlier, "last draft", one...)
			},
			after: func(*declinedAnswersFixture) {},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newDeclinedAnswersFixture(t)
			f.agreeToTimeline()
			test.before(f)
			version := f.latest()
			want := f.decisionsShown(version)
			if test.shows == "" {
				assert.NotContains(t, want, "left out")
			} else {
				assert.Contains(t, want, test.shows)
			}
			f.decline()
			test.after(f)
			assert.Equal(t, want, f.decisionsShown(version))
		})
	}
}

// TestDeclinedDecisionsRecordOnlyChanges declines drafts that share one answer,
// then repeats them all, so no version reads the first record any more.
func TestDeclinedDecisionsRecordOnlyChanges(t *testing.T) {
	t.Parallel()
	f := newDeclinedAnswersFixture(t)
	f.agreeToTimeline()
	var previous uint64
	for range 2 {
		for draft := range 3 {
			f.revise(fmt.Sprintf("draft %d", draft), declinedAgreedKey)
		}
		f.decline()
		saved := loadMetadataRecord(t, f.cp, f.card.ChangeID).declinedDecisions
		require.Len(t, saved, 1)
		assert.Equal(t, declinedAgreedKey, saved[0].DecisionKey)
		assert.Greater(t, saved[0].DraftSeq, previous)
		previous = saved[0].DraftSeq
	}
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

// TestSavedDeclinedDecisionsMatchTheirSources covers each refused record.
func TestSavedDeclinedDecisionsMatchTheirSources(t *testing.T) {
	t.Parallel()
	const key = declinedNewKey
	promise := "Email the summary when the incident closes."
	file := func(states ...savedDeclinedDecision) cardFile {
		return cardFile{
			Card: &savedCard{ChangeID: "chg-summary"},
			DesignUpdates: []savedDesignUpdate{{Item: genhighbay.DesignUpdate{
				UpdateID: "answered",
				Input: genhighbay.NewDesignUpdateEditAnswer(&genhighbay.DesignUpdateEditBranchAnswer{
					Choices: []*genhighbay.DesignAnswer{{DecisionKey: key}},
				}),
				Status: genhighbay.NewDesignUpdateStateApplied(&genhighbay.DesignUpdateStateBranchApplied{}),
			}}},
			DeclinedDecisions: states,
		}
	}
	choice := func(changeID, decisionKey string) *savedDeclinedChoice {
		return &savedDeclinedChoice{
			Question: "How should the incident summary arrive?",
			Commitment: &genhighbay.RecordedCommitment{
				Source: &genhighbay.ChangeRevision{ChangeID: changeID}, Commitment: promise,
			},
			Answer: &genhighbay.DecisionAnswerState{DecisionKey: decisionKey, Commitment: &promise},
		}
	}
	valid := savedDeclinedDecision{DraftSeq: 2, DecisionKey: key, Choice: choice("chg-summary", key), Updates: []string{"answered"}}
	require.NoError(t, validateDeclinedDecisions(file(valid, savedDeclinedDecision{DraftSeq: 3, DecisionKey: key})))
	for _, test := range []struct {
		name    string
		states  []savedDeclinedDecision
		refusal string
	}{
		{"no Decision", []savedDeclinedDecision{{DraftSeq: 2}}, "no key"},
		{"repeated draft", []savedDeclinedDecision{valid, valid}, "out of draft order"},
		{"another change", []savedDeclinedDecision{{DraftSeq: 2, DecisionKey: key, Choice: choice("chg-other", key)}}, "recorded choice"},
		{"another answer", []savedDeclinedDecision{{DraftSeq: 2, DecisionKey: key, Choice: choice("chg-summary", "other")}}, "recorded choice"},
		{"unknown update", []savedDeclinedDecision{{DraftSeq: 2, DecisionKey: key, Updates: []string{"gone"}}}, "unknown Design update"},
		{"unrelated update", []savedDeclinedDecision{{DraftSeq: 2, DecisionKey: "other", Updates: []string{"answered"}}}, "did not decide it"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorContains(t, validateDeclinedDecisions(file(test.states...)), test.refusal)
		})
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
		fmt.Fprintf(&shown, "left out: %s from %s\n", removal.DecisionKey, removal.Previous.Source.ChangeID)
	}
	return shown.String()
}

// reviseOn saves the next version on a design that includes an earlier change.
func (f *declinedAnswersFixture) reviseOn(earlier *genhighbay.ChangeCard, tag string, keys ...string) {
	f.t.Helper()
	f.saveRevision(tag, []draftDesignRevision{{
		Ref: changeRevision{ChangeID: earlier.ChangeID, RequestRevision: earlier.RequestRevision}, InDraft: true,
	}}, keys...)
}
