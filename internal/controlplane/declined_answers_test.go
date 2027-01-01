// This file checks that declining a proposal also ends the answers its
// versions recorded, while the versions behind the agreed design keep theirs.
package controlplane

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// declinedAgreedKey names the Decision settled by the agreed design.
	declinedAgreedKey = "keep_sse_timeline"
	// declinedNewKey names the Decision a proposal adds.
	declinedNewKey = "summary_delivery"
	// declinedLaterFlow names a Flow the design has not finished.
	declinedLaterFlow = "later_work"
)

// declinedAnswersFixture saves versions of one change whose Decisions vary.
type declinedAnswersFixture struct {
	// t is the running test.
	t *testing.T
	// cp owns the change.
	cp *ControlPlane
	// earlier is the agreed change that later drafts also include, when set.
	earlier *genhighbay.ChangeCard
	// options reopen the same project after a restart.
	options Options
	// guide and user call as the Architect and the project owner.
	guide, user context.Context
	// card is the latest result, whose proposal waits beside an agreement.
	card *genhighbay.ChangeCard
	// decisions supplies the evaluated Decisions by key.
	decisions map[string]*genhighbay.StudioDecision
	// module supplies a design that generates, for tests that apply updates.
	module map[string]string
	// operations counts the seeded evaluations.
	operations int
}

// TestDeclinedAnswersDoNotReachTheNextProposal declines a proposal and proposes
// again. The agreed answer carries over. An answer given only on the declined
// proposal is asked again, whichever of its versions recorded it.
func TestDeclinedAnswersDoNotReachTheNextProposal(t *testing.T) {
	t.Parallel()
	both := []string{declinedAgreedKey, declinedNewKey}
	for _, test := range []struct {
		name string
		// repeat proposes this declined version's exact content again.
		repeat string
		// reword changes the promise answered on the declined proposal.
		reword bool
		// next lists the Decisions in the next proposal.
		next []string
		// open lists the Decisions the person still has to answer.
		open []string
		// removed lists the agreed promises the next proposal leaves out.
		removed []string
	}{
		{name: "new content asks again", next: both, open: []string{declinedNewKey}},
		{name: "the declined content asks again", repeat: "second", next: both, open: []string{declinedNewKey}},
		{name: "a changed promise asks for the first time", reword: true, next: both, open: []string{declinedNewKey}},
		{name: "a declined question can be left out", next: []string{declinedAgreedKey}},
		{
			name: "leaving out the agreed question names the agreed answer", next: []string{declinedNewKey},
			open:    []string{declinedNewKey},
			removed: []string{"Send live timeline updates to incident responders."},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newDeclinedAnswersFixture(t)
			f.propose("agreed", declinedAgreedKey)
			f.answer(declinedAgreedKey, 0)
			require.NoError(t, f.agree())
			f.revise("first", both...)
			f.answer(declinedNewKey, 0)
			f.answer(declinedAgreedKey, 1)
			f.revise("second", both...)
			second := f.latest()
			f.decline()

			if test.reword {
				f.decisions[declinedNewKey].Options[0].Commitment = new("Email the summary every morning.")
			}
			tag := "next"
			if test.repeat != "" {
				tag = test.repeat
			}
			f.revise(tag, test.next...)
			assert.Equal(t, test.repeat != "", second == f.latest())
			f.assertQuestions(test.open, test.removed)
			err := f.agree()
			if len(test.open)+len(test.removed) == 0 {
				assert.NoError(t, err)
			} else {
				assertServiceError(t, err, "unprocessable")
			}
		})
	}
}

// TestDeclinedRemovalAsksAgain accepts the removal of an agreed answer on a
// proposal the person then declines. The next proposal without the question asks
// about it, even when it repeats the declined content or an earlier version. A
// removal accepted before the agreement keeps its own outcome.
func TestDeclinedRemovalAsksAgain(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		// before saves the agreed design and any version before it.
		before func(*declinedAnswersFixture)
		// declined and next tag the content of the two proposals.
		declined, next string
	}{
		{name: "new content", before: (*declinedAnswersFixture).agreeToTimeline, declined: "declined", next: "next"},
		{name: "the declined content", before: (*declinedAnswersFixture).agreeToTimeline, declined: "declined", next: "declined"},
		{
			name: "a version saved before the question was restored",
			before: func(f *declinedAnswersFixture) {
				f.propose("start", declinedAgreedKey)
				f.answer(declinedAgreedKey, 0)
				f.revise("without the question")
				f.saveAppliedRemoval()
				f.revise("restored", declinedAgreedKey)
				f.answer(declinedAgreedKey, 0)
				require.NoError(f.t, f.agree())
			},
			declined: "without the question", next: "next",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newDeclinedAnswersFixture(t)
			test.before(f)
			kept := loadMetadataRecord(t, f.cp, f.card.ChangeID).designUpdates
			f.revise(test.declined)
			removal := f.saveAppliedRemoval()
			f.assertQuestions(nil, nil)
			f.decline()
			record := loadMetadataRecord(t, f.cp, f.card.ChangeID)
			applied, ok := record.designUpdate(removal).Item.Status.AsApplied()
			require.True(t, ok, "the declined version stays readable from History")
			assert.Equal(t, proposalDeclined, applied.ProposalOutcome)
			for _, update := range record.designUpdates[:len(kept)] {
				applied, _ := update.Item.Status.AsApplied()
				assert.Equal(t, proposalAgreed, applied.ProposalOutcome)
			}
			f.revise(test.next)
			f.assertQuestions(nil, []string{"Send live timeline updates to incident responders."})
		})
	}
}

// TestDecliningARepeatedVersionKeepsItsPlaceBeforeAgreement proposes the exact
// content of a version saved before the agreement, then declines it. Answers on
// the repeat end with it, and a removal accepted before agreeing still holds.
func TestDecliningARepeatedVersionKeepsItsPlaceBeforeAgreement(t *testing.T) {
	t.Parallel()
	both := []string{declinedAgreedKey, declinedNewKey}
	t.Run("an answer on the repeat ends", func(t *testing.T) {
		t.Parallel()
		f := newDeclinedAnswersFixture(t)
		f.propose("start", declinedAgreedKey)
		f.answer(declinedAgreedKey, 0)
		f.revise("with the question", both...)
		earlier := f.latest()
		f.revise("agreed", declinedAgreedKey)
		require.NoError(t, f.agree())
		f.revise("with the question", both...)
		require.Equal(t, earlier, f.latest())
		f.answer(declinedNewKey, 0)
		f.revise("revised", both...)
		f.decline()

		f.revise("next", both...)
		f.assertQuestions([]string{declinedNewKey}, nil)
	})
	for _, test := range []struct {
		name string
		// revised saves another version after the repeat before declining.
		revised bool
		// later lists the Decisions in the proposal after the next agreement.
		later []string
		// open lists the Decisions that proposal still has to ask.
		open []string
	}{
		{name: "asks again", later: both, open: []string{declinedNewKey}},
		{name: "can be left out", later: both[:1]},
		{name: "asks again after another version", revised: true, later: both, open: []string{declinedNewKey}},
	} {
		t.Run("an answer on the repeat stays ended after another agreement and "+test.name, func(t *testing.T) {
			t.Parallel()
			f := newDeclinedAnswersFixture(t)
			f.propose("start", declinedAgreedKey)
			f.answer(declinedAgreedKey, 0)
			f.revise("with the question", both...)
			f.revise("agreed", declinedAgreedKey)
			require.NoError(t, f.agree())
			// The second decline must not bring back what the first one ended.
			for range 2 {
				f.revise("with the question", both...)
				f.answer(declinedNewKey, 0)
				if test.revised {
					f.revise("revised", both...)
				}
				f.decline()
			}
			f.revise("next", declinedAgreedKey)
			f.assertQuestions(nil, nil)
			require.NoError(t, f.agree())
			f.restart()
			f.revise("later", test.later...)
			f.assertQuestions(test.open, nil)
			if err := f.agree(); len(test.open) == 0 {
				assert.NoError(t, err)
			} else {
				assertServiceError(t, err, "unprocessable")
			}
		})
	}
	for _, repeat := range []string{"without the question", "agreed"} {
		t.Run("a removal before agreement holds after repeating "+repeat, func(t *testing.T) {
			t.Parallel()
			f := newDeclinedAnswersFixture(t)
			f.propose("start", both...)
			f.answer(declinedAgreedKey, 0)
			f.answer(declinedNewKey, 0)
			f.revise("without the question", declinedAgreedKey)
			f.saveAppliedRemoval()
			f.revise("agreed", declinedAgreedKey)
			require.NoError(t, f.agree())
			f.revise(repeat, declinedAgreedKey)
			f.revise("revised", declinedAgreedKey)
			f.decline()

			f.revise("next", declinedAgreedKey)
			f.assertQuestions(nil, nil)
		})
	}
}

// TestAgreementKeepsAnAnswerFromAnEarlierDraft answers a question that one draft
// leaves out and the agreed draft restores. The agreement holds the answer, so
// declining a repeat of the draft that recorded it changes nothing.
func TestAgreementKeepsAnAnswerFromAnEarlierDraft(t *testing.T) {
	t.Parallel()
	both := []string{declinedAgreedKey, declinedNewKey}
	f := newDeclinedAnswersFixture(t)
	f.propose("start", both...)
	f.answer(declinedAgreedKey, 0)
	f.answer(declinedNewKey, 0)
	f.revise("dropped", declinedAgreedKey)
	f.revise("restored", both...)
	f.assertQuestions(nil, nil)
	require.NoError(t, f.agree())

	f.revise("start", both...)
	f.decline()
	f.restart()
	f.revise("later", both...)
	f.assertQuestions(nil, nil)
	f.revise("left out", declinedAgreedKey)
	f.assertQuestions(nil, []string{"Email the summary when the incident closes."})
}

// TestConsecutiveAgreementsKeepOnePlaceForARepeatedVersion agrees to a proposal
// that repeated an earlier version, then declines the next one. The change keeps
// each version once, and a declined version still shows the agreed answers.
func TestConsecutiveAgreementsKeepOnePlaceForARepeatedVersion(t *testing.T) {
	t.Parallel()
	both := []string{declinedAgreedKey, declinedNewKey}
	f := newDeclinedAnswersFixture(t)
	f.propose("start", declinedAgreedKey)
	f.answer(declinedAgreedKey, 0)
	start := f.latest()
	f.revise("agreed", declinedAgreedKey)
	require.NoError(t, f.agree())
	first := f.card.RequestRevision

	f.revise("start", declinedAgreedKey)
	require.Equal(t, start, f.latest())
	f.revise("second", both...)
	f.answer(declinedNewKey, 0)
	second := f.latest()
	require.NoError(t, f.agree())
	agreed := loadMetadataRecord(t, f.cp, f.card.ChangeID).revisionOrder
	assert.Equal(t, first, agreed[len(agreed)-4], "the first agreement precedes the repeated version")
	assert.Equal(t, []string{start, second, f.card.RequestRevision}, agreed[len(agreed)-3:])
	assert.Len(t, slices.Compact(slices.Sorted(slices.Values(agreed))), len(agreed))

	f.revise("third", both...)
	declined := f.latest()
	f.decline()
	record := loadMetadataRecord(t, f.cp, f.card.ChangeID)
	assert.Equal(t, agreed, record.revisionOrder)
	f.revise("fourth", both...)
	f.assertQuestions(nil, nil)
	snapshot := readDecisionSnapshot(t, f.cp, f.user, f.card.ChangeID, declined)
	require.Len(t, snapshot.Decisions, 2)
	for _, decision := range snapshot.Decisions {
		assert.Equal(t, genhighbay.DecisionStandingKindRecordedHere, decision.Assessment.Standing.Kind())
	}
	assert.NoError(t, f.agree())
}

// TestReopeningADeclinedVersionShowsWhatItLeftOut reads a declined version from
// History. It still names the agreed answer it would have dropped.
func TestReopeningADeclinedVersionShowsWhatItLeftOut(t *testing.T) {
	t.Parallel()
	f := newDeclinedAnswersFixture(t)
	f.propose("agreed", declinedAgreedKey)
	f.answer(declinedAgreedKey, 0)
	require.NoError(t, f.agree())
	f.revise("without the question")
	declined := f.latest()
	f.decline()
	snapshot := readDecisionSnapshot(t, f.cp, f.user, f.card.ChangeID, declined)
	require.Len(t, snapshot.DecisionRemovals, 1)
	assert.Equal(t, "Send live timeline updates to incident responders.", snapshot.DecisionRemovals[0].Previous.Commitment)
}

// TestDecliningTheFirstDesignLeavesNoVersion declines two evaluated versions
// beside an agreement that has no design. History keeps both.
func TestDecliningTheFirstDesignLeavesNoVersion(t *testing.T) {
	t.Parallel()
	f := newDeclinedAnswersFixture(t)
	const request = "Refunds up to $50 are instant."
	proposed := saveProposedCardFixture(t, f.cp, agreedOwner, "chg-summary", request, refundAnalysis(request))
	agreed, err := f.cp.ConfirmIntent(f.user, &genhighbay.ConfirmIntentPayload{
		ChangeID: proposed.ChangeID, RequestRevision: proposed.RequestRevision,
		Answers: map[string]string{}, Examples: proposed.Examples,
	})
	require.NoError(t, err)
	f.card = agreed
	f.revise("first", declinedNewKey)
	first := f.latest()
	f.revise("second", declinedNewKey)
	second := f.latest()
	f.decline()

	record := loadMetadataRecord(t, f.cp, "chg-summary")
	assert.Empty(t, record.revisionOrder)
	assert.Empty(t, record.revisionTargets)
	assert.Contains(t, record.designHistory, first)
	assert.Contains(t, record.designHistory, second)
}

// newDeclinedAnswersFixture prepares a project and two answerable Decisions.
func newDeclinedAnswersFixture(t *testing.T) *declinedAnswersFixture {
	t.Helper()
	options := Options{
		CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t),
		Team: &TeamBinding{Owner: agreedOwner, Service: &teamServiceFixture{}},
	}
	cp := newControlPlane(t, options)
	agreed := baseStudioSystemEval().Decisions[0]
	agreed.Options = append(agreed.Options,
		decisionOption("Show timeline on request", "Responders open the timeline when they need it."))
	return &declinedAnswersFixture{
		t: t, cp: cp, options: options, guide: asCaller(agreedOwner, CallerGuide), user: asCaller(agreedOwner, CallerUser),
		decisions: map[string]*genhighbay.StudioDecision{
			declinedAgreedKey: agreed,
			declinedNewKey: {
				Key: declinedNewKey, FlowKey: agreed.FlowKey, Prompt: "How should the incident summary arrive?",
				Options: []*genhighbay.StudioDecisionOption{
					decisionOption("Email the summary", "Email the summary when the incident closes."),
				},
			},
		},
	}
}

// decisionOption offers one promise that changes nothing in the design.
func decisionOption(label, commitment string) *genhighbay.StudioDecisionOption {
	return &genhighbay.StudioDecisionOption{
		Label: label, Commitment: &commitment, NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
	}
}

// restart reopens the saved project in a new server.
func (f *declinedAnswersFixture) restart() {
	f.t.Helper()
	require.NoError(f.t, f.cp.Close())
	f.cp = newControlPlane(f.t, f.options)
}

// evaluate seeds an evaluation whose files depend only on the tag.
func (f *declinedAnswersFixture) evaluate(tag string, keys ...string) *string {
	f.operations++
	evaluation := baseStudioSystemEval()
	evaluation.Decisions = nil
	for _, key := range keys {
		decision := *f.decisions[key]
		evaluation.Decisions = append(evaluation.Decisions, &decision)
		if decision.FlowKey == declinedLaterFlow {
			later := *evaluation.Flows[0]
			later.Key, later.Complete = decision.FlowKey, false
			evaluation.Flows = append(evaluation.Flows, &later)
		}
	}
	// Agreement needs a finished Flow that differs from the agreed design.
	evaluation.Flows[0].Steps[1].Summary = "Confirmed canary rollback completes: " + tag
	op := seedStudioAuthoredRefreshOp(
		f.t, f.cp, agreedOwner, fmt.Sprintf("%032x", f.operations), tag, evaluation, f.designFiles(tag),
	)
	if f.earlier != nil {
		dir, dev, ino := f.cp.currentWorkspaceTarget()
		key := storyRefreshKey{owner: agreedOwner, workspaceDir: dir, workspaceDev: dev, workspaceIno: ino}
		f.cp.storyRefreshMu.Lock()
		f.cp.storyRefreshes[key].revisions = []draftDesignRevision{{
			Ref: changeRevision{ChangeID: f.earlier.ChangeID, RequestRevision: f.earlier.RequestRevision}, InDraft: true,
		}}
		f.cp.storyRefreshMu.Unlock()
	}
	return &op
}

// designFiles returns the authored files of the version with this tag.
func (f *declinedAnswersFixture) designFiles(tag string) map[string]string {
	if f.module == nil {
		return map[string]string{"design/stories/incidents.go": fmt.Sprintf("package stories // %s\n", tag)}
	}
	files := maps.Clone(f.module)
	files["docs/design/index.md"] += "\nNote: " + tag + "\n"
	return files
}

// useDraft gives the project a design that generates and a draft holding the
// version with this tag, so the server can apply Design updates.
func (f *declinedAnswersFixture) useDraft(tag string) {
	f.t.Helper()
	f.module = studioTwoServiceModule(f.t)
	writeWorkspaceFiles(f.t, f.options.WorkspaceDir, f.module)
	readDraftForTest(f.t, f.cp)
	writeWorkspaceFiles(f.t, filepath.Join(f.options.WorkspaceDir, draftFolderName), f.designFiles(tag))
}

// propose saves the first version of the change.
func (f *declinedAnswersFixture) propose(tag string, keys ...string) {
	f.t.Helper()
	f.proposeChange("chg-summary", tag, keys...)
}

// proposeChange saves the first version of the named change and selects it.
func (f *declinedAnswersFixture) proposeChange(changeID, tag string, keys ...string) {
	f.t.Helper()
	card, err := proposeWithBriefFixture(f.t, f.cp, f.guide, "Send an incident summary.", &genhighbay.ProposeChangePayload{
		ChangeID: changeID, StoryRefreshOpID: f.evaluate(tag, keys...), Analysis: studioCP1Analysis(),
	})
	require.NoError(f.t, err)
	f.card = card
}

// revise saves the next version.
func (f *declinedAnswersFixture) revise(tag string, keys ...string) {
	f.t.Helper()
	card, err := testchange.OpenedDesignCard(f.cp.ReviseChange(f.guide, &genhighbay.ReviseChangePayload{
		ChangeID: f.card.ChangeID, RequestRevision: f.latest(), Prompt: f.card.Prompt,
		RevisionNote: "Update the summary.", StoryRefreshOpID: f.evaluate(tag, keys...),
		Analysis: studioCP1RevisionAnalysis(f.card.Examples),
	}))
	require.NoError(f.t, err)
	f.card = card
}

// apply takes the next queued Design update and publishes its result.
func (f *declinedAnswersFixture) apply(tag string, keys ...string) {
	f.t.Helper()
	taken, err := f.cp.TakeDesignUpdate(f.guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: f.card.ChangeID})
	require.NoError(f.t, err)
	work, ok := taken.Work.AsApplying()
	require.True(f.t, ok, "the update is %s", taken.Work.Kind())
	op := f.evaluate(tag, keys...)
	bindSeededRefreshToAssignment(f.t, f.cp, f.guide, f.card.ChangeID, work.UpdateID, work.RequestRevision, *op)
	card, err := testchange.OpenedDesignCard(f.cp.ReviseChange(f.guide, &genhighbay.ReviseChangePayload{
		ChangeID: f.card.ChangeID, RequestRevision: work.RequestRevision, Prompt: f.card.Prompt,
		RevisionNote: "Update the summary.", StoryRefreshOpID: op, DesignUpdateID: &work.UpdateID,
		Analysis: studioCP1RevisionAnalysis(f.card.Examples),
	}))
	require.NoError(f.t, err)
	f.card = card
}

// latest names the waiting proposal, or the card's own revision without one.
func (f *declinedAnswersFixture) latest() string {
	if f.card.ProposedRevision != nil {
		return f.card.ProposedRevision.RequestRevision
	}
	return f.card.RequestRevision
}

// answer records an option the latest version already implements.
func (f *declinedAnswersFixture) answer(key string, option int) {
	f.t.Helper()
	_, err := f.cp.AnswerDecisions(f.user, &genhighbay.AnswerDecisionsPayload{
		ChangeID: f.card.ChangeID, RequestRevision: f.latest(),
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: key,
			Answer: genhighbay.NewDecisionChoiceSelectedOption(
				genhighbay.DecisionChoiceBranchSelectedOption(f.decisions[key].Options[option].Label)),
		}},
	})
	require.NoError(f.t, err)
}

// agreeToTimeline agrees to one design whose only Decision is answered.
func (f *declinedAnswersFixture) agreeToTimeline() {
	f.t.Helper()
	f.propose("agreed", declinedAgreedKey)
	f.answer(declinedAgreedKey, 0)
	require.NoError(f.t, f.agree())
}

// saveAppliedRemoval records that the person let the latest version drop the
// one answer it leaves out.
func (f *declinedAnswersFixture) saveAppliedRemoval() string {
	f.t.Helper()
	snapshot := readDecisionSnapshot(f.t, f.cp, f.user, f.card.ChangeID, f.latest())
	require.Len(f.t, snapshot.DecisionRemovals, 1)
	dropped := snapshot.DecisionRemovals[0]
	return f.saveApplied(genhighbay.NewDesignUpdateEditResolveRemoval(&genhighbay.DesignUpdateEditBranchResolveRemoval{
		DecisionKey: dropped.DecisionKey, Action: "remove", Previous: dropped.Previous,
	}))
}

// saveAppliedWords records that the latest version implements the person's own
// words for the new Decision instead of one of its options.
func (f *declinedAnswersFixture) saveAppliedWords(words string) {
	f.t.Helper()
	f.saveApplied(genhighbay.NewDesignUpdateEditAnswer(&genhighbay.DesignUpdateEditBranchAnswer{
		Choices: []*genhighbay.DesignAnswer{{DecisionKey: declinedNewKey, Selection: "custom_answer", Answer: words}},
	}))
}

// saveApplied saves a finished Design update on the latest version directly,
// because applying one generates the whole module.
func (f *declinedAnswersFixture) saveApplied(input genhighbay.DesignUpdateEdit) string {
	f.t.Helper()
	version := f.latest()
	record := loadMetadataRecord(f.t, f.cp, f.card.ChangeID)
	queued := record.queueDesignUpdate(fmt.Sprintf("update-%d", len(record.designUpdates)), genhighbay.DesignUpdate{
		Source: "answer", Base: designRevisionBase(version), Input: input,
	})
	saved := record.designUpdate(queued.UpdateID)
	saved.AppliedFrom = version
	saved.Item.Status = genhighbay.NewDesignUpdateStateApplied(&genhighbay.DesignUpdateStateBranchApplied{
		RequestRevision: version, Changes: []*genhighbay.StudioChange{}, ProposalOutcome: proposalWaiting,
	})
	saveMetadataRecord(f.t, f.cp, record)
	return queued.UpdateID
}

// agree accepts the latest version without waiting for the Skeptic.
func (f *declinedAnswersFixture) agree() error {
	f.t.Helper()
	basis := f.card.BasedOn
	if f.card.ProposedRevision != nil {
		basis = f.card.ProposedRevision.BasedOn
	}
	card, err := confirmStudioFixture(f.t, f.cp, f.user, &genhighbay.ConfirmIntentPayload{
		ChangeID: f.card.ChangeID, RequestRevision: f.latest(),
		ReviewedPredecessors: basis,
		Answers:              map[string]string{}, Examples: f.card.Examples, WaiveSkeptic: true,
	})
	if err == nil {
		f.card = card
	}
	return err
}

// decline discards the waiting proposal.
func (f *declinedAnswersFixture) decline() {
	f.t.Helper()
	card, err := f.cp.DeclineRevision(f.user, &genhighbay.DeclineRevisionPayload{
		ChangeID: f.card.ChangeID, RequestRevision: f.latest(),
	})
	require.NoError(f.t, err)
	f.card = card
}

// assertQuestions compares the latest version's open Decisions and the
// promises it leaves out with what the person should be asked.
func (f *declinedAnswersFixture) assertQuestions(open, removed []string) {
	f.t.Helper()
	snapshot := readDecisionSnapshot(f.t, f.cp, f.user, f.card.ChangeID, f.latest())
	var gotOpen, gotRemoved []string
	for _, decision := range snapshot.Decisions {
		if decision.Assessment.Standing.Kind() != genhighbay.DecisionStandingKindRecordedHere {
			assert.Equal(f.t, genhighbay.DecisionStandingKindOpen, decision.Assessment.Standing.Kind())
			gotOpen = append(gotOpen, decision.Key)
		}
	}
	for _, removal := range snapshot.DecisionRemovals {
		gotRemoved = append(gotRemoved, removal.Previous.Commitment)
	}
	assert.Equal(f.t, open, gotOpen)
	assert.Equal(f.t, removed, gotRemoved)
}
