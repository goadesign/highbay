// This file exercises Decision ownership across live design revisions.
package controlplane

import (
	"errors"
	"os"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
)

// TestViewsPageKeepsAnAgreedPredecessorChoice checks the proposal, Agreement,
// and Needs you when the next draft keeps a commitment that was already chosen.
func TestViewsPageKeepsAnAgreedPredecessorChoice(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	user := asCaller(pageOwner, CallerUser)
	evaluation := baseStudioSystemEval()
	evaluation.Decisions = evaluation.Decisions[:1]
	decision := evaluation.Decisions[0]
	decision.Options = append(decision.Options, &genhighbay.StudioDecisionOption{
		Label:              "Show timeline on request",
		Commitment:         new("Responders open the timeline when they need it."),
		Deltas:             []*genhighbay.StudioProposedDelta{},
		NoStructuralChange: true,
	})
	firstOp := seedStudioRefreshOp(t, cp, pageOwner, "11111111111111111111111111111111", "timeline", evaluation)
	firstAnalysis := studioCP1Analysis()
	firstAnalysis.Summary = "Choose the live timeline policy"
	first, err := proposeWithBriefFixture(t, cp, guide, "Record the live timeline policy", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-timeline-policy",
		StoryRefreshOpID: &firstOp,
		Analysis:         firstAnalysis,
	})
	require.NoError(t, err)
	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: decision.Key,
			Answer:      genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption(decision.Options[0].Label)),
		}},
	})
	require.NoError(t, err)
	later := *evaluation
	renamed := *decision
	option := *decision.Options[0]
	option.Label = "Show the timeline as events arrive"
	renamed.Options = []*genhighbay.StudioDecisionOption{&option, decision.Options[1]}
	later.Decisions = []*genhighbay.StudioDecision{&renamed}
	secondOp := seedStudioRefreshOp(t, cp, pageOwner, "22222222222222222222222222222222", "timeline-readiness", &later)
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	slot := storyRefreshKey{owner: pageOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes[slot].revisions = []draftDesignRevision{{
		Ref: changeRevision{ChangeID: first.ChangeID, RequestRevision: first.RequestRevision}, InDraft: true,
	}}
	cp.storyRefreshMu.Unlock()
	refresh, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	require.Len(t, refresh.Decisions, 1)
	source, ok := refresh.Decisions[0].Assessment.Standing.AsRecordedInProposal()
	require.True(t, ok)
	assert.Equal(t, first.ChangeID, source.Source.ChangeID)
	assert.Equal(t, first.RequestRevision, source.Source.RequestRevision)
	secondAnalysis := studioCP1Analysis()
	secondAnalysis.Summary = "Show service readiness"
	second, err := proposeWithBriefFixture(t, cp, guide, "Show service readiness", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-service-readiness",
		StoryRefreshOpID: &secondOp,
		Analysis:         secondAnalysis,
	})
	require.NoError(t, err)
	require.Equal(t, []*genhighbay.ChangeRevision{{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision,
	}}, second.BasedOn)

	waiting := readDecisionSnapshot(t, cp, user, second.ChangeID, second.RequestRevision)
	require.NotNil(t, waiting.Agreement)
	require.Len(t, waiting.Decisions, 1)
	owner, deferred := waiting.Decisions[0].Assessment.Standing.AsDecideInPredecessor()
	require.True(t, deferred)
	assert.Equal(t, first.RequestRevision, owner.Source.RequestRevision)
	assert.Contains(t, decisionBlockerKeys(waiting.Agreement), decision.Key)
	assertNoDuplicateDecisionRequest(t, cp, second.ChangeID, decision.Key)

	agreed, err := confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision, Answers: map[string]string{},
		Examples: first.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	snapshot := readDecisionSnapshot(t, cp, user, second.ChangeID, second.RequestRevision)
	require.NotNil(t, snapshot.Agreement)
	require.Len(t, snapshot.Decisions, 1)
	assert.True(t, snapshot.Decisions[0].Options[0].InDraft)
	assert.NotContains(t, decisionBlockerKeys(snapshot.Agreement), decision.Key)
	settled, ok := snapshot.Decisions[0].Assessment.Standing.AsSettledInPredecessor()
	require.True(t, ok)
	assert.Equal(t, agreed.RequestRevision, settled.Source.RequestRevision)
	assert.Equal(t, *decision.Options[0].Commitment, settled.Commitment)
	assertNoDuplicateDecisionRequest(t, cp, second.ChangeID, decision.Key)

	require.NoError(t, cp.Close())
	reopened := newControlPlane(t, Options{
		CardsDir: cp.cards.dir, WorkspaceDir: wsDir,
		Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}},
	})
	persisted := readDecisionSnapshot(t, reopened, user, second.ChangeID, second.RequestRevision)
	assert.Equal(t, snapshot.Decisions, persisted.Decisions)
	assert.Equal(t, snapshot.Agreement, persisted.Agreement)
	assertNoDuplicateDecisionRequest(t, reopened, second.ChangeID, decision.Key)
	view := startPageServer(t, reopened)
	runPageScript(t, view, map[string]any{
		"link": pageLink, "key": decision.Key, "change": second.ChangeID, "revision": second.RequestRevision,
		"settled":       "You chose " + settled.Option + " in “" + agreed.Summary + "”",
		"currentOption": option.Label,
	}, `
const search = "?" + new URLSearchParams({ change: input.change, revision: input.revision, decision: input.key });
const page = await openPage(origin, { search, link: input.link });
await until(() => page.text(".ui-question-card").includes(input.settled), "the earlier answer was not visible");
expect(!page.$(".ui-question-card .ui-question-pick"), "the settled request offered a duplicate answer");
expect(page.text(".ui-question-card").includes("This draft keeps it as " + input.currentOption + "."),
  "the renamed inherited option did not show which choice this draft implements");
page.close();
`)

	removed := later
	removed.Decisions = nil
	seedRemoval := func(id string, records ...*genhighbay.ChangeCard) string {
		t.Helper()
		op := seedStudioRefreshOp(t, reopened, pageOwner, id, "timeline-policy-removal", &removed)
		reopened.storyRefreshMu.Lock()
		for _, card := range records {
			reopened.storyRefreshes[slot].revisions = append(reopened.storyRefreshes[slot].revisions, draftDesignRevision{
				Ref: changeRevision{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}, InDraft: true,
			})
		}
		reopened.storyRefreshMu.Unlock()
		return op
	}
	removedOp := seedRemoval("33333333333333333333333333333333", agreed, second)
	removalAnalysis := studioCP1RevisionAnalysis(second.Examples)
	removalAnalysis.Summary = second.Summary
	removedFromSecond, err := testchange.OpenedDesignCard(reopened.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: second.ChangeID, RequestRevision: second.RequestRevision, Prompt: second.Prompt,
		RevisionNote: "Remove the timeline policy choice", StoryRefreshOpID: &removedOp,
		Analysis: removalAnalysis,
	}))
	require.NoError(t, err)
	thirdOp := seedRemoval("44444444444444444444444444444444", agreed, removedFromSecond)
	thirdAnalysis := studioCP1Analysis()
	thirdAnalysis.Summary = "Measure readiness over time"
	third, err := proposeWithBriefFixture(t, reopened, guide, "Track how long readiness takes", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-timing", StoryRefreshOpID: &thirdOp, Analysis: thirdAnalysis,
	})
	require.NoError(t, err)
	thirdSnapshot := readDecisionSnapshot(t, reopened, user, third.ChangeID, third.RequestRevision)
	require.Len(t, thirdSnapshot.DecisionRemovals, 1)
	owner, deferred = thirdSnapshot.DecisionRemovals[0].Assessment.Standing.AsDecideInPredecessor()
	require.True(t, deferred)
	assert.Equal(t, removedFromSecond.RequestRevision, owner.Source.RequestRevision)
	assert.Contains(t, decisionBlockerKeys(thirdSnapshot.Agreement), decision.Key)
	assertNoDuplicateDecisionRequest(t, reopened, third.ChangeID, decision.Key)
	runPageScript(t, view, map[string]any{
		"link": pageLink, "key": decision.Key, "prompt": decision.Prompt,
		"earlier": removedFromSecond.ChangeID, "revision": removedFromSecond.RequestRevision,
		"later": third.ChangeID, "laterRevision": third.RequestRevision, "earlierTitle": removedFromSecond.Summary,
	}, `
const openQuestion = (change, revision, suffix) => openPage(origin, {
  search: "?" + new URLSearchParams({ change, revision, decision: input.key }),
  link: input.link + "-" + suffix,
});
const later = await openQuestion(input.later, input.laterRevision, "later");
await until(() => later.text(".ui-question-card").includes("Decide in " + input.earlierTitle),
  "the later request did not route the question to its owner");
const source = later.$(".ui-question-card a");
expect(source?.href.includes("change=" + input.earlier), "the decision link opened the wrong request");
expect(!later.$(".ui-question-card .ui-question-pick"), "the later request offered a duplicate answer");
later.close();
const earlier = await openQuestion(input.earlier, input.revision, "earlier");
await until(() => earlier.text(".ui-question-card h2") === input.prompt &&
  earlier.text(".ui-question-card").includes("This proposal drops the promise"),
  "the proposed removal did not display the choice");
const buttons = earlier.$$(".ui-question-card button").map((item) => item.textContent.trim());
expect(buttons.includes("Keep my choice") && buttons.includes("Let this change drop it"),
  "the removal view did not offer both responses");
expect(buttons.filter((text) => text === "Not now" || text === "Back to design" || text === "Skip for now").join() === "Not now",
  "the focused removal must have a single exit");
earlier.$$(".ui-question-card button").find((item) => item.textContent.trim() === "Not now").click();
await until(() => earlier.$(".inspect-page") && !earlier.$(".ui-question-card"), "Not now did not return to Design");
expect(earlier.sent("POST", "/changes/" + input.earlier + "/defer").length === 0 &&
  earlier.sent("POST", "/team/messages").length === 0,
  "leaving the question changed the proposal or sent a message");
earlier.$("#highbay-team-toggle[data-has-requests]").click();
const removal = await until(() => earlier.$$("#highbay-workspace-team-panel a[href*='decision=']").find((item) => {
  const params = new URL(item.href).searchParams;
  return params.get("change") === input.earlier && params.get("revision") === input.revision && params.get("decision") === input.key;
}), "Needs you lost the unanswered removal");
removal.click();
await until(() => earlier.text(".ui-question-card h2") === input.prompt, "the removal did not reopen");
earlier.close();
`)
}

// TestAppliedRemovalClearsOnlyTheAcceptedChoice checks that removing one
// earlier choice cannot clear another choice later recorded for the same key.
// TestDependentSnapshotRefusesAnUnavailableEarlierRequest checks what the
// browser can read when a proposal's earlier request can no longer be read:
// the dependent's design read fails with the cause, while its own Change Card
// still names the exact earlier revision. The workspace names an unreadable
// card by its change ID (TestWorkspaceKeepsReadableChanges).
func TestDependentSnapshotRefusesAnUnavailableEarlierRequest(t *testing.T) {
	t.Parallel()
	for _, damage := range []struct {
		name    string
		apply   func(path string) error
		refusal string
	}{
		{
			name: "unreadable", apply: func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) },
			refusal: `decode change card "chg-earlier-request"`,
		},
		{name: "missing", apply: os.Remove, refusal: "an earlier design revision is unavailable"},
	} {
		t.Run(damage.name, func(t *testing.T) {
			t.Parallel()
			cp, earlier, dependent := dependentProposalFixture(t)
			user := asCaller(pageOwner, CallerUser)
			basis := []*genhighbay.ChangeRevision{{ChangeID: earlier.ChangeID, RequestRevision: earlier.RequestRevision}}

			require.NoError(t, damage.apply(cp.cards.path(earlier.ChangeID)))
			_, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
				ChangeID: &dependent.ChangeID, RequestRevision: &dependent.RequestRevision,
			})
			assert.ErrorContains(t, err, damage.refusal)
			// The browser keeps this output behind Technical details because
			// Goa reports an error the service did not name as a fault.
			var named *goa.ServiceError
			assert.False(t, errors.As(err, &named), "the refusal is not a named service error")
			card := mustGetChange(t, cp, user, dependent.ChangeID)
			assert.Equal(t, basis, card.BasedOn, "the dependent's own card still names the exact earlier revision")
		})
	}
}

// dependentProposalFixture saves pageOwner's proposal chg-earlier-request and
// a proposal chg-dependent whose design Highbay recorded as made on it.
func dependentProposalFixture(t *testing.T) (cp *ControlPlane, earlier, dependent *genhighbay.ChangeCard) {
	t.Helper()
	cp = pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	earlierOp := seedStudioRefreshOp(t, cp, pageOwner, "11111111111111111111111111111111", "earlier", baseStudioSystemEval())
	earlier, err := proposeWithBriefFixture(t, cp, guide, "Record the earlier policy", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-earlier-request", StoryRefreshOpID: &earlierOp, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	dependentOp := seedStudioRefreshOp(t, cp, pageOwner, "22222222222222222222222222222222", "dependent", baseStudioSystemEval())
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	slot := storyRefreshKey{owner: pageOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes[slot].revisions = []draftDesignRevision{{
		Ref: changeRevision{ChangeID: earlier.ChangeID, RequestRevision: earlier.RequestRevision}, InDraft: true,
	}}
	cp.storyRefreshMu.Unlock()
	dependent, err = proposeWithBriefFixture(t, cp, guide, "Build on the earlier policy", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-dependent", StoryRefreshOpID: &dependentOp, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	require.Equal(t, []*genhighbay.ChangeRevision{{ChangeID: earlier.ChangeID, RequestRevision: earlier.RequestRevision}},
		dependent.BasedOn)
	return cp, earlier, dependent
}

func TestAppliedRemovalClearsOnlyTheAcceptedChoice(t *testing.T) {
	t.Parallel()
	const (
		key      = "timeline-delivery"
		applied  = "follow-up-revision"
		previous = "Send live timeline updates to responders."
	)
	source := genhighbay.ChangeRevision{ChangeID: "chg-timeline", RequestRevision: "earlier-revision"}
	revision := storedRevision{
		card:     &genhighbay.ChangeCard{RequestRevision: "later-follow-up-revision"},
		draftSeq: 2,
	}
	record := storedChangeCard{
		card:     &genhighbay.ChangeCard{RequestRevision: applied},
		draftSeq: 1,
		proposed: &revision,
		designUpdates: []savedDesignUpdate{{Item: genhighbay.DesignUpdate{
			Input: genhighbay.NewDesignUpdateEditResolveRemoval(&genhighbay.DesignUpdateEditBranchResolveRemoval{
				DecisionKey: key,
				Action:      "remove",
				Previous:    &genhighbay.RecordedCommitment{Commitment: previous, Source: &source},
			}),
			Status: genhighbay.NewDesignUpdateStateApplied(&genhighbay.DesignUpdateStateBranchApplied{
				RequestRevision: applied, ProposalOutcome: proposalWaiting,
			}),
		}}},
	}
	for _, test := range []struct {
		name       string
		source     genhighbay.ChangeRevision
		commitment string
		wantChoice bool
	}{
		{"the authorized choice is removed", source, previous, false},
		{"another commitment survives", source, "Open the timeline on request.", true},
		{"a choice from another revision survives", genhighbay.ChangeRevision{
			ChangeID: source.ChangeID, RequestRevision: "newer-revision",
		}, previous, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			choices := map[string]earlierDecision{key: {choice: &genhighbay.RecordedCommitment{
				Commitment: test.commitment, Source: &test.source,
			}}}
			clearAcceptedRemovals(record.openRemovals()[applied], choices)
			_, kept := choices[key]
			assert.Equal(t, test.wantChoice, kept)
		})
	}
}

// TestDecisionAssessmentUsesLatestUnagreedAnswer checks that an older draft's
// choice cannot settle a different answer the current draft needs confirmed.
func TestDecisionAssessmentUsesLatestUnagreedAnswer(t *testing.T) {
	t.Parallel()
	const (
		key    = "delivery_channel"
		banner = "Show alerts on the dashboard."
		email  = "Email alerts to the requester."
	)
	decision := &genhighbay.StudioDecision{
		Key: key, FlowKey: "send_alerts", Prompt: "How should alerts arrive?",
		Options: []*genhighbay.StudioDecisionOption{{
			Label: "Dashboard banner", Commitment: new(banner), NoStructuralChange: true,
		}},
	}
	current := &genhighbay.DecisionAnswerState{
		DecisionKey: key, Answer: "Email", Commitment: new(email), Status: decisionStatusOptionsUpdated,
	}
	for _, test := range []struct {
		name    string
		earlier string
		want    genhighbay.DecisionStandingKind
	}{
		{"an older different choice cannot answer the current question", banner, genhighbay.DecisionStandingKindOpen},
		{"the same earlier choice still shows why it needs review", email, genhighbay.DecisionStandingKindChangedCommitment},
	} {
		t.Run(test.name, func(t *testing.T) {
			const changeID = "alerts"
			earlier := &genhighbay.DecisionAnswerState{
				DecisionKey: key, Commitment: new(test.earlier), Status: decisionStatusConfirmed,
			}
			basis := decisionBasis{choices: map[string]earlierDecision{
				key: {
					answer: earlier,
					choice: &genhighbay.RecordedCommitment{
						Commitment: test.earlier, Source: &genhighbay.ChangeRevision{ChangeID: changeID},
					},
				},
			}}
			assessment := basis.assessDecisions(changeID, &evaluationWorkflow{
				Decisions: []*genhighbay.StudioDecision{decision},
			}, []*genhighbay.DecisionAnswerState{current})
			assert.Equal(t, test.want, assessment.standing[key].Kind())
			assert.Same(t, current, assessment.answers[key])
			assert.Nil(t, assessment.inDraft[key])
			assert.True(t, assessment.question(key), "Needs you must ask for the current choice")
			assert.True(t, assessment.blocks(decision), "Agreement must wait for the current choice")
		})
	}
}

// TestRestoredProposalKeepsItsConfirmedDecision revises away a confirmed
// option and restores the exact draft before the owner attempts Agreement.
func TestRestoredProposalKeepsItsConfirmedDecision(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name                string
		choseShorter        bool
		unrelatedEdit       bool
		needsStructuralWork bool
	}{
		{name: "original_choice"},
		{name: "newer_choice", choseShorter: true},
		{name: "unrelated_edit", unrelatedEdit: true},
		{name: "unimplemented_option", needsStructuralWork: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			checkRestoredProposalDecision(t, scenario.choseShorter, scenario.unrelatedEdit, scenario.needsStructuralWork)
		})
	}
}

// checkRestoredProposalDecision builds the original draft and the intervening
// revision, optionally recording a new choice before restoring the original.
func checkRestoredProposalDecision(t *testing.T, choseShorter, unrelatedEdit, needsStructuralWork bool) {
	t.Helper()
	const (
		key             = "receipt_retention"
		shorter         = "Three days"
		longer          = "Ten days"
		shortCommitment = "Keep receipts for three days."
		longCommitment  = "Keep receipts for ten days."
		archiveService  = "receipt_archive"
	)
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	user := asCaller(pageOwner, CallerUser)
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	slot := storyRefreshKey{owner: pageOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}
	var basis []draftDesignRevision
	seed := func(id, tag string, option *genhighbay.StudioDecisionOption) string {
		t.Helper()
		evaluation := baseStudioSystemEval()
		evaluation.Decisions = []*genhighbay.StudioDecision{{
			Key: key, FlowKey: evaluation.Flows[0].Key, Prompt: "How long should receipts remain available?",
			Options: []*genhighbay.StudioDecisionOption{option},
		}}
		if option.Label == longer && option.NoStructuralChange {
			evaluation.Structural.Containers[archiveService] = designeval.ContainerSnap{Kind: "service", Fingerprint: "archive"}
		}
		op := seedStudioRefreshOp(t, cp, pageOwner, id, tag, evaluation)
		cp.storyRefreshMu.Lock()
		cp.storyRefreshes[slot].revisions = basis
		cp.storyRefreshMu.Unlock()
		return op
	}
	answer := func(card *genhighbay.ChangeCard, label string) {
		t.Helper()
		_, err := cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			Answers: []*genhighbay.DecisionSubmission{{
				DecisionKey: key, Answer: genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption(label)),
			}},
		})
		require.NoError(t, err)
	}
	agree := func(card *genhighbay.ChangeCard) (*genhighbay.ChangeCard, error) {
		return confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Answers: card.Answers,
			ReviewedPredecessors: card.BasedOn,
			Examples:             card.Examples, WaiveSkeptic: true,
		})
	}
	shortOption := genhighbay.StudioDecisionOption{Label: shorter, Commitment: new(shortCommitment), NoStructuralChange: true}
	longOption := genhighbay.StudioDecisionOption{Label: longer, Commitment: new(longCommitment), NoStructuralChange: true}
	baselineOp := seed("11111111111111111111111111111111", "short-retention", &shortOption)
	baseline, err := proposeWithBriefFixture(t, cp, guide, "Keep receipts available for a limited time.",
		&genhighbay.ProposeChangePayload{
			ChangeID: "receipt-baseline", StoryRefreshOpID: &baselineOp, Analysis: studioCP1Analysis(),
		})
	require.NoError(t, err)
	answer(baseline, shorter)
	agreed, err := agree(baseline)
	require.NoError(t, err)
	basis = []draftDesignRevision{{
		Ref: changeRevision{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision}, InDraft: true,
	}}
	longerOp := seed("22222222222222222222222222222222", "long-retention", &longOption)
	analysis := studioCP1Analysis()
	analysis.Summary = "Keep receipts available longer"
	first, err := proposeWithBriefFixture(t, cp, guide, "Give customers more time to reopen their receipts.",
		&genhighbay.ProposeChangePayload{
			ChangeID: "extend-receipt-retention", StoryRefreshOpID: &longerOp, Analysis: analysis,
		})
	require.NoError(t, err)
	require.Equal(t, []*genhighbay.ChangeRevision{{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision}}, first.BasedOn)
	answer(first, longer)
	initial := readDecisionSnapshot(t, cp, user, first.ChangeID, first.RequestRevision)
	confirmed := findAnswerByKey(initial.DecisionAnswers, key)
	require.NotNil(t, confirmed)
	require.Equal(t, decisionStatusConfirmed, confirmed.Status)
	require.Equal(t, &first.RequestRevision, confirmed.VerifiedAtRevision)
	revise := func(previous *genhighbay.ChangeCard, op, note string) *genhighbay.ChangeCard {
		t.Helper()
		analysis := studioCP1RevisionAnalysis(previous.Examples)
		analysis.Summary = first.Summary
		result, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: previous.ChangeID, RequestRevision: previous.RequestRevision, Prompt: previous.Prompt,
			RevisionNote: note, StoryRefreshOpID: &op, Analysis: analysis,
		}))
		require.NoError(t, err)
		return result
	}
	shorterOp := seed("33333333333333333333333333333333", "short-retention", &shortOption)
	changed := revise(first, shorterOp, "Return to the shorter retention period.")
	require.NotEqual(t, first.RequestRevision, changed.RequestRevision)
	mismatch := readDecisionSnapshot(t, cp, user, changed.ChangeID, changed.RequestRevision)
	require.Equal(t, decisionStatusOptionsUpdated, findAnswerByKey(mismatch.DecisionAnswers, key).Status)
	assert.Contains(t, decisionBlockerKeys(mismatch.Agreement), key)
	if choseShorter {
		answer(changed, shorter)
	}

	restoredTag := "long-retention"
	restoredOption := longOption
	if unrelatedEdit {
		restoredTag = "long-retention-with-description-edit"
	}
	if needsStructuralWork {
		restoredTag = "long-retention-needs-archive"
		restoredOption.NoStructuralChange = false
		restoredOption.Deltas = []*genhighbay.StudioProposedDelta{{Op: "adds_container", Target: archiveService}}
	}
	restoredOp := seed("44444444444444444444444444444444", restoredTag, &restoredOption)
	restored := revise(changed, restoredOp, "Restore the longer retention period.")
	if unrelatedEdit || needsStructuralWork {
		require.NotEqual(t, first.RequestRevision, restored.RequestRevision)
	} else {
		require.Equal(t, first.RequestRevision, restored.RequestRevision)
	}
	snapshot := readDecisionSnapshot(t, cp, user, restored.ChangeID, restored.RequestRevision)
	require.Len(t, snapshot.Decisions, 1)
	require.Len(t, snapshot.Decisions[0].Options, 1)
	assert.Equal(t, longer, snapshot.Decisions[0].Options[0].Label)
	restoredAnswer := findAnswerByKey(snapshot.DecisionAnswers, key)
	require.NotNil(t, restoredAnswer)
	if choseShorter {
		assert.Equal(t, shorter, restoredAnswer.Answer)
		assert.Equal(t, shortOption.Commitment, restoredAnswer.Commitment)
		assert.Equal(t, changed.RequestRevision, restoredAnswer.SeenRevision)
		assert.Equal(t, decisionStatusOptionsUpdated, restoredAnswer.Status)
		assert.Contains(t, decisionBlockerKeys(snapshot.Agreement), key)
		_, err := agree(restored)
		assert.ErrorContains(t, err, "no longer offers the commitment you accepted")
		return
	}
	if needsStructuralWork {
		assert.Equal(t, longOption.Commitment, restoredAnswer.Commitment)
		assert.Equal(t, decisionStatusPendingArchitect, restoredAnswer.Status)
		assert.Nil(t, restoredAnswer.VerifiedAtRevision)
		assert.Contains(t, decisionBlockerKeys(snapshot.Agreement), key)
		require.Len(t, snapshot.Diagnostics, 1)
		assert.Equal(t, designeval.CodeOptionMismatch, snapshot.Diagnostics[0].Code)
		assert.Contains(t, snapshot.Diagnostics[0].Message, archiveService)
		_, err := agree(restored)
		assert.ErrorContains(t, err, "still waiting on the Architect")
		return
	}
	assert.True(t, snapshot.Decisions[0].Options[0].InDraft)
	confirmedOnRestore := *confirmed
	confirmedOnRestore.VerifiedAtRevision = &restored.RequestRevision
	assert.Equal(t, &confirmedOnRestore, restoredAnswer)
	assert.NotContains(t, decisionBlockerKeys(snapshot.Agreement), key)
	assertNoDuplicateDecisionRequest(t, cp, restored.ChangeID, key)
	final, err := agree(restored)
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, final.Status)
}

// assertNoDuplicateDecisionRequest checks the common Needs you view while a
// proposal inherits either an unresolved choice or its settled commitment.
func assertNoDuplicateDecisionRequest(t *testing.T, cp *ControlPlane, changeID, key string) {
	t.Helper()
	workspace, err := cp.GetWorkspace(asCaller(pageOwner, CallerUser))
	require.NoError(t, err)
	for _, attention := range workspace.Waiting {
		if question, ok := attention.Request.AsQuestion(); ok && question.ChangeID == changeID {
			assert.NotEqual(t, key, question.DecisionKey)
		}
	}
}

// decisionBlockerKeys lists only the choices the person must resolve before Agreement.
func decisionBlockerKeys(readiness *genhighbay.StudioAgreementReadiness) []string {
	var keys []string
	for _, blocker := range readiness.Blockers {
		if blocker.Kind == "decision" && blocker.TargetKey != nil {
			keys = append(keys, *blocker.TargetKey)
		}
	}
	return keys
}
