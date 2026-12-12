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
		card: card,
		designUpdates: []savedDesignUpdate{{Item: genhighbay.DesignUpdate{
			Input: genhighbay.NewDesignUpdateEditAnswer(&genhighbay.DesignUpdateEditBranchAnswer{
				Choices: []*genhighbay.DesignAnswer{answer},
			}),
			Status: genhighbay.NewDesignUpdateStateApplied(&genhighbay.DesignUpdateStateBranchApplied{
				RequestRevision: revisionID,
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

// TestViewsPageStudioDraftOptionTracksAppliedAnswer reads the draft option
// before, during, and after the Architect applies a choice and reopens the
// question through the browser.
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
	files, _, _, mod := studioTwoServiceDesign(t)
	files["go.mod"], files["go.sum"] = mod, studioBuildSeed.goSum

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
		result, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: parent.ChangeID, RequestRevision: parent.RequestRevision, Prompt: parent.Prompt,
			RevisionNote: note, StoryRefreshOpID: &op, DesignUpdateID: updateID,
			Analysis: studioCP1RevisionAnalysis(parent.Examples),
		})
		require.NoError(t, err)
		return result
	}
	applied := revise(initial, "2", "The draft deletes expired invitations.", &genhighbay.StudioDecisionOption{
		Label: chosen, Commitment: new(commitment), NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
	}, &work.UpdateID)
	assert.Empty(t, readDecisionSnapshot(t, cp, user, applied.ChangeID, applied.RequestRevision).Diagnostics)
	t.Run("reopened question identifies the draft choice", func(t *testing.T) {
		ps := startPageServer(t, cp)
		runPageScript(t, ps, map[string]any{
			"change": applied.ChangeID, "revision": applied.RequestRevision, "decision": decisionKey,
			"chosen": chosen, "previous": existing,
		}, `
const search = "?" + new URLSearchParams({ change: input.change, revision: input.revision, decision: input.decision });
const page = await openPage(origin, { search, link: input.link });
await until(() => page.text(".ui-question-card").includes("Your earlier choice"), "the applied choice did not reopen");
const options = page.$$(".ui-question-option");
const chosen = options.find(option => option.textContent.includes(input.chosen));
const previous = options.find(option => option.textContent.includes(input.previous));
expect(chosen?.textContent.includes("In this draft"), "the applied choice did not carry the draft badge");
expect(previous && !previous.textContent.includes("In this draft"), "the former choice still carried the draft badge");
expect(page.text(".ui-question-card").includes("is now modeled in this draft"), "the reopened answer did not invite confirmation");
page.close();
`)
	})

	renamed := revise(applied, "3", "The draft describes its new transfer policy.", &genhighbay.StudioDecisionOption{
		Label: "Explore transferring invitations", Draft: true, Deltas: []*genhighbay.StudioProposedDelta{},
	}, nil)
	before := readDecisionSnapshot(t, cp, user, initial.ChangeID, initial.RequestRevision)
	modeled := readDecisionSnapshot(t, cp, user, applied.ChangeID, applied.RequestRevision)
	current := readDecisionSnapshot(t, cp, user, renamed.ChangeID, renamed.RequestRevision)
	assert.Equal(t, decisionStatusOptionsUpdated, findAnswerByKey(modeled.DecisionAnswers, decisionKey).Status)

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
