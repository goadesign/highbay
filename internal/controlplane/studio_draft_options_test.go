// This file checks the draft option returned when the reader opens a saved design.
package controlplane

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/server"
	"github.com/goadesign/highbay/internal/testchange"
)

// TestStudioDraftOptionUsesCurrentCommitment checks a renamed option and an
// applied answer whose structural changes were later superseded.
func TestStudioDraftOptionUsesCurrentCommitment(t *testing.T) {
	t.Parallel()

	const (
		key        = "notify"
		revisionID = "saved-revision"
		oldLabel   = "Notify requester"
		newLabel   = "Notify the person who requested it"
		promise    = "Send confirmation to the requester."
	)
	answer := &genhighbay.DesignAnswer{DecisionKey: key, Selection: "selected_option", Answer: oldLabel}
	card := &genhighbay.ChangeCard{RequestRevision: revisionID}
	record := storedChangeCard{
		card:          card,
		revisionOrder: []string{revisionID},
		designUpdates: []savedDesignUpdate{{Item: genhighbay.DesignUpdate{
			Input: genhighbay.NewDesignUpdateEditAnswer(&genhighbay.DesignUpdateEditBranchAnswer{
				Choices: []*genhighbay.DesignAnswer{answer},
			}),
			Status: genhighbay.NewDesignUpdateStateApplied(&genhighbay.DesignUpdateStateBranchApplied{
				RequestRevision: revisionID, ProposalOutcome: proposalWaiting,
			}),
		}}},
	}
	authored := []*genhighbay.StudioDecision{{
		Key: key,
		Options: []*genhighbay.StudioDecisionOption{
			{Label: oldLabel, Commitment: new("Show a confirmation in the activity log."), NoStructuralChange: true},
			{Label: newLabel, Commitment: new(promise)},
		},
	}}
	for _, test := range []struct {
		name   string
		status string
		want   bool
	}{
		{name: "commitment identifies the renamed option", status: decisionStatusConfirmed, want: true},
		{name: "superseded answer gives no draft option", status: decisionStatusSuperseded},
	} {
		t.Run(test.name, func(t *testing.T) {
			revision := storedRevision{
				card: card,
				decisionAnswers: []*genhighbay.DecisionAnswerState{{
					DecisionKey: key, Answer: oldLabel, Commitment: new(promise), Status: test.status,
				}},
			}
			assessment := revisionDecisionAssessment{applied: record.studioAppliedAnswers(revision)}
			choices := studioSnapshotDecisions(authored, assessment)[0].Options
			assert.False(t, choices[0].InDraft, "the old label identifies a different promise")
			assert.Equal(t, test.want, choices[1].InDraft, choices[1].Label)
		})
	}
}

// TestDeclinedAnswerShowsOnlyOnItsOwnVersion checks that an answer applied on a
// declined proposal shows when the person reopens that version, and does not
// settle a later proposal that repeats its content.
func TestDeclinedAnswerShowsOnlyOnItsOwnVersion(t *testing.T) {
	t.Parallel()
	f := newDeclinedAnswersFixture(t)
	f.agreeToTimeline()
	f.revise("declined", declinedNewKey)
	declined := f.latest()
	f.saveAppliedWords("Send it on Monday.")
	f.decline()
	applied := func() map[string]studioAppliedChoice {
		record := loadMetadataRecord(t, f.cp, f.card.ChangeID)
		revision, found, err := record.revisionMetadataAt(declined)
		require.NoError(t, err)
		require.True(t, found)
		return record.studioAppliedAnswers(revision)
	}
	assert.Contains(t, applied(), declinedNewKey)
	f.revise("declined", declinedNewKey)
	require.Equal(t, declined, f.latest())
	assert.Empty(t, applied())
}

// TestConfirmIntentRecordsAppliedFinalizedCommitment checks that an
// exploratory draft answer settled by the Architect's finalized option
// records no commitment at refresh, and that confirming intent after a
// second revision records the newest finalized wording.
func TestConfirmIntentRecordsAppliedFinalizedCommitment(t *testing.T) {
	t.Parallel()

	const (
		decisionKey   = "expired_invitation"
		chosen        = "Delete expired invitations"
		firstPromise  = "An expired invitation is deleted."
		secondPromise = "An expired invitation is deleted at once."
	)
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	user := asCaller(pageOwner, CallerUser)
	files := studioTwoServiceModule(t)
	seed := func(digit, note string, option *genhighbay.StudioDecisionOption) string {
		t.Helper()
		evaluation := baseStudioSystemEval()
		evaluation.Decisions = []*genhighbay.StudioDecision{{
			Key: decisionKey, FlowKey: evaluation.Flows[0].Key, Prompt: "What happens to expired invitations?",
			Options: []*genhighbay.StudioDecisionOption{
				{
					Label: "Keep expired invitations", Commitment: new("Staff can read expired invitations."),
					NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
				},
				option,
			},
		}}
		files["docs/design/invitations.md"] = "# Invitations\n\n" + note + "\n"
		return seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat(digit, 32), note, evaluation, files)
	}
	initialOp := seed("1", "Staff can read expired invitations.", &genhighbay.StudioDecisionOption{
		Label: chosen, Draft: true, Deltas: []*genhighbay.StudioProposedDelta{},
	})
	initial, err := proposeWithBriefFixture(t, cp, guide, "Decide how to handle expired invitations.", &genhighbay.ProposeChangePayload{
		ChangeID: "applied-promise", StoryRefreshOpID: &initialOp, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID: initial.ChangeID, RequestRevision: initial.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: decisionKey, Answer: genhighbay.NewDecisionChoiceSelectedOption(chosen),
		}},
	})
	require.NoError(t, err)
	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: initial.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	revise := func(parent *genhighbay.ChangeCard, digit, note, promise string, updateID *string) *genhighbay.ChangeCard {
		t.Helper()
		op := seed(digit, note, &genhighbay.StudioDecisionOption{
			Label: chosen, Commitment: new(promise), NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
		})
		if updateID != nil {
			bindSeededRefreshToAssignment(t, cp, guide, parent.ChangeID, *updateID, parent.RequestRevision, op)
		}
		result, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: parent.ChangeID, RequestRevision: parent.RequestRevision, Prompt: parent.Prompt,
			RevisionNote: note, StoryRefreshOpID: &op, DesignUpdateID: updateID,
			Analysis: studioCP1RevisionAnalysis(parent.Examples),
		}))
		require.NoError(t, err)
		return result
	}
	applied := revise(initial, "2", "The draft deletes expired invitations.", firstPromise, &work.UpdateID)
	appliedAnswer := findAnswerByKey(readDecisionSnapshot(t, cp, user, applied.ChangeID, applied.RequestRevision).DecisionAnswers, decisionKey)
	assert.Equal(t, decisionStatusDraft, appliedAnswer.Status)
	assert.Nil(t, appliedAnswer.Commitment, "refresh never writes the finalized commitment")
	second := revise(applied, "3", "The draft deletes expired invitations at once.", secondPromise, nil)
	listed := readDecisionSnapshot(t, cp, user, second.ChangeID, second.RequestRevision).Agreement.Review.Choices
	require.Len(t, listed, 1)
	assert.Equal(t, secondPromise, derefStr(listed[0].Commitment), "the person reads the promise Agreement will save")
	confirm := func(promise string) (*genhighbay.ChangeCard, error) {
		choice := *listed[0]
		choice.Commitment = &promise
		return confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
			ChangeID: second.ChangeID, RequestRevision: second.RequestRevision,
			ReviewedChoices: []*genhighbay.AgreementChoice{&choice},
			Answers:         second.Answers, Examples: second.Examples, WaiveSkeptic: true,
		})
	}
	_, err = confirm(firstPromise)
	assertServiceError(t, err, "conflict")
	confirmed, err := confirm(secondPromise)
	require.NoError(t, err)
	agreed := findAnswerByKey(readDecisionSnapshot(t, cp, user, confirmed.ChangeID, confirmed.RequestRevision).DecisionAnswers, decisionKey)
	require.NotNil(t, agreed.Commitment)
	assert.Equal(t, secondPromise, *agreed.Commitment, "confirming intent records the newest finalized wording")
	assert.Equal(t, decisionStatusConfirmed, agreed.Status)
}

// TestAssessAppliedFinalizedDraftAnswer checks which saved answers the
// Architect's finalized option settles: only an exploratory draft answer
// whose exact label the finalized option carries, never a reworded label,
// custom words, or an empty commitment. A saved commitment settles by its
// exact wording instead, independent of the label.
func TestAssessAppliedFinalizedDraftAnswer(t *testing.T) {
	t.Parallel()

	const key = "expired_invitation"
	promise := "An expired invitation is deleted."
	finalized := &genhighbay.StudioDecisionOption{
		Label: "Delete expired invitations", Commitment: new(promise),
		NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
	}
	keep := &genhighbay.StudioDecisionOption{
		Label: "Keep expired invitations", Commitment: new("Staff can read expired invitations."),
		NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
	}
	tests := []struct {
		name        string
		options     []*genhighbay.StudioDecisionOption
		answer      *genhighbay.DecisionAnswerState
		wantApplied bool
		wantBlocks  bool
	}{
		{
			name:    "finalized same label settles the draft answer",
			options: []*genhighbay.StudioDecisionOption{keep, finalized},
			answer: &genhighbay.DecisionAnswerState{
				DecisionKey: key, Answer: "Delete expired invitations", Status: decisionStatusDraft,
			},
			wantApplied: true,
		},
		{
			name: "still a draft option does not settle",
			options: []*genhighbay.StudioDecisionOption{keep, {
				Label: "Delete expired invitations", Draft: true,
				Deltas: []*genhighbay.StudioProposedDelta{},
			}},
			answer: &genhighbay.DecisionAnswerState{
				DecisionKey: key, Answer: "Delete expired invitations", Status: decisionStatusDraft,
			},
			wantBlocks: true,
		},
		{
			name: "reworded label does not settle",
			options: []*genhighbay.StudioDecisionOption{keep, {
				Label: "Remove expired invitations", Commitment: new(promise),
				NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
			}},
			answer: &genhighbay.DecisionAnswerState{
				DecisionKey: key, Answer: "Delete expired invitations", Status: decisionStatusDraft,
			},
			wantBlocks: true,
		},
		{
			name:    "custom words never settle",
			options: []*genhighbay.StudioDecisionOption{keep, finalized},
			answer: &genhighbay.DecisionAnswerState{
				DecisionKey: key, Answer: "Delete expired invitations", Status: decisionStatusPendingArchitect,
			},
			wantBlocks: true,
		},
		{
			name: "empty commitment does not settle",
			options: []*genhighbay.StudioDecisionOption{keep, {
				Label: "Delete expired invitations", Commitment: new(""),
				NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
			}},
			answer: &genhighbay.DecisionAnswerState{
				DecisionKey: key, Answer: "Delete expired invitations", Status: decisionStatusDraft,
			},
			wantBlocks: true,
		},
		{
			name:    "saved commitment settles by exact wording, not by label",
			options: []*genhighbay.StudioDecisionOption{keep, finalized},
			answer: &genhighbay.DecisionAnswerState{
				DecisionKey: key, Answer: "Remove them", Commitment: new(promise), Status: decisionStatusConfirmed,
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			decision := &genhighbay.StudioDecision{
				Key: key, FlowKey: "expired", Prompt: "What happens to expired invitations?",
				Options: test.options,
			}
			assessment := (decisionBasis{}).assessDecisions("chg", &evaluationWorkflow{
				Decisions: []*genhighbay.StudioDecision{decision},
			}, []*genhighbay.DecisionAnswerState{test.answer})
			applied := assessment.appliedInDraft(decision)
			if test.wantApplied {
				assert.Same(t, finalized, applied)
				assert.Same(t, finalized, assessment.inDraft[key])
			} else {
				assert.Nil(t, applied)
			}
			assert.False(t, assessment.question(key), "no case waits for the person here")
			assert.Equal(t, test.wantBlocks, assessment.blocks(decision))
		})
	}
}

// TestViewsPageStudioDraftOptionTracksAppliedAnswer reads the draft option
// before and after the Architect applies a choice. The applied choice stays
// settled on its finalized promise.
func TestViewsPageStudioDraftOptionTracksAppliedAnswer(t *testing.T) {
	t.Parallel()

	const (
		decisionKey = "expired_invitation"
		existing    = "Keep expired invitations"
		chosen      = "Delete expired invitations"
		commitment  = "An expired invitation is deleted."
	)
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	user := asCaller(pageOwner, CallerUser)
	files := studioTwoServiceModule(t)

	seed := func(digit, note string, option *genhighbay.StudioDecisionOption) string {
		t.Helper()
		evaluation := baseStudioSystemEval()
		evaluation.Decisions = []*genhighbay.StudioDecision{{
			Key: decisionKey, FlowKey: evaluation.Flows[0].Key, Prompt: "What happens to expired invitations?",
			Options: []*genhighbay.StudioDecisionOption{
				{
					Label: existing, Commitment: new("Staff can read expired invitations."),
					NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
				},
				option,
			},
		}}
		files["docs/design/invitations.md"] = "# Invitations\n\n" + note + "\n"
		return seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat(digit, 32), note, evaluation, files)
	}

	initialOp := seed("1", "Staff can read expired invitations.", &genhighbay.StudioDecisionOption{
		Label: chosen, Draft: true, Deltas: []*genhighbay.StudioProposedDelta{},
	})
	initial, err := proposeWithBriefFixture(t, cp, guide, "Decide how to handle expired invitations.", &genhighbay.ProposeChangePayload{
		ChangeID: "expired-invitations", StoryRefreshOpID: &initialOp, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)

	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID: initial.ChangeID, RequestRevision: initial.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: decisionKey, Answer: genhighbay.NewDecisionChoiceSelectedOption(chosen),
		}},
	})
	require.NoError(t, err)
	queued := readDecisionSnapshot(t, cp, user, initial.ChangeID, initial.RequestRevision)
	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: initial.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)

	revise := func(
		parent *genhighbay.ChangeCard, digit, note string, option *genhighbay.StudioDecisionOption, updateID *string,
	) *genhighbay.ChangeCard {
		t.Helper()
		op := seed(digit, note, option)
		if updateID != nil {
			bindSeededRefreshToAssignment(t, cp, guide, parent.ChangeID, *updateID, parent.RequestRevision, op)
		}
		result, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: parent.ChangeID, RequestRevision: parent.RequestRevision, Prompt: parent.Prompt,
			RevisionNote: note, StoryRefreshOpID: &op, DesignUpdateID: updateID,
			Analysis: studioCP1RevisionAnalysis(parent.Examples),
		}))
		require.NoError(t, err)
		return result
	}
	applied := revise(initial, "2", "The draft deletes expired invitations.", &genhighbay.StudioDecisionOption{
		Label: chosen, Commitment: new(commitment), NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
	}, &work.UpdateID)
	assert.Empty(t, readDecisionSnapshot(t, cp, user, applied.ChangeID, applied.RequestRevision).Diagnostics)
	t.Run("applied choice stays settled on its finalized promise", func(t *testing.T) {
		ps := startPageServer(t, cp)
		runPageScript(t, ps, map[string]any{
			"change": applied.ChangeID, "revision": applied.RequestRevision,
			"chosen": chosen, "promise": commitment,
		}, `
const search = "?" + new URLSearchParams({ change: input.change, revision: input.revision });
const page = await openPage(origin, { search, link: input.link });
await until(() => page.$$("button").some(button => button.textContent.includes("answer")), "the recorded answers entry did not appear");
const trigger = page.$$("button").find(button => button.textContent.includes("answer"));
if (trigger === undefined) throw new Error("buttons: " + page.$$("button").map(button => JSON.stringify(button.textContent)).join(" | "));
trigger.click();
await until(() => page.$(".dp") !== null && page.$(".dp h2")?.textContent === "Your answers", "the recorded answers pane did not open");
expect(page.$("dialog[open]") === null, "the recorded answers opened as a modal dialog instead of a pane");
expect(page.text("body").includes(input.chosen), "the chosen label was not shown");
expect(page.text("body").includes("This draft promises: " + input.promise), "the finalized promise was not shown");
expect(!page.text("body").includes("is now modeled in this draft"), "the settled choice reopened for confirmation");
page.close();
`)
	})

	renamed := revise(applied, "3", "The draft describes its new transfer policy.", &genhighbay.StudioDecisionOption{
		Label: "Explore transferring invitations", Draft: true, Deltas: []*genhighbay.StudioProposedDelta{},
	}, nil)
	before := readDecisionSnapshot(t, cp, user, initial.ChangeID, initial.RequestRevision)
	modeled := readDecisionSnapshot(t, cp, user, applied.ChangeID, applied.RequestRevision)
	current := readDecisionSnapshot(t, cp, user, renamed.ChangeID, renamed.RequestRevision)
	modeledAnswer := findAnswerByKey(modeled.DecisionAnswers, decisionKey)
	assert.Equal(t, decisionStatusDraft, modeledAnswer.Status, "an applied draft answer stays settled, never reopened")
	assert.Nil(t, modeledAnswer.Commitment, "refresh writes no commitment; confirm intent records it")

	for _, test := range []struct {
		name     string
		snapshot *genhighbay.StudioSnapshot
		want     string
	}{
		{name: "pending answer leaves old option", snapshot: queued, want: existing},
		{name: "older revision excludes applied answer", snapshot: before, want: existing},
		{name: "applied choice is the only draft option", snapshot: modeled, want: chosen},
		{name: "missing applied choice suppresses fallback", snapshot: current},
	} {
		t.Run(test.name, func(t *testing.T) {
			wire, err := json.Marshal(genhighbayhttp.NewGetStudioSnapshotResponseBody(test.snapshot))
			require.NoError(t, err)
			var response struct {
				Decisions []struct {
					Options []struct {
						Label   string `json:"label"`
						InDraft *bool  `json:"in_draft"`
					} `json:"options"`
				} `json:"decisions"`
			}
			require.NoError(t, json.Unmarshal(wire, &response))
			require.Len(t, response.Decisions, 1)
			require.Len(t, response.Decisions[0].Options, 2)
			for _, option := range response.Decisions[0].Options {
				assert.Equal(t, new(option.Label == test.want), option.InDraft, option.Label)
			}
		})
	}
}
