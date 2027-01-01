// This file tests the 4-layer System Studio control-plane state machine:
// Change Card snapshots (including stale banners on failed refreshes),
// multi-revision Decision Pin option verification and superseding, seen_revision
// checks across revision chains, Skeptic review triggers, model-family status,
// ordered target_key carry-forward, and deferred post-Agreement findings.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testchange"
)

const (
	// studioOwner is the neutral principal used across Studio tests.
	studioOwner = "responder@example.com"
)

// TestStudioCurrentDesignReportsCommittedSyntaxError preserves the file and
// line identified by the parser without exposing the server's absolute path.
func TestStudioCurrentDesignReportsCommittedSyntaxError(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	const file = "design/design.go"
	writeWorkspaceFiles(t, repo, validWorkspaceStub("package design\nvar = invalid\n"))
	require.NoError(t, initCommittedFixtureGit(repo))
	cp := newControlPlane(t, Options{WorkspaceDir: repo})
	snapshot, err := cp.GetStudioSnapshot(asCaller(studioOwner, CallerUser), &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	assert.Equal(t, storyRefreshStateFailed, snapshot.RefreshState)
	require.Len(t, snapshot.Diagnostics, 1)
	diagnostic := snapshot.Diagnostics[0]
	assert.Equal(t, "compile_error", diagnostic.Code)
	assert.Equal(t, new(file), diagnostic.File)
	assert.Equal(t, new(2), diagnostic.Line)
	assert.Contains(t, diagnostic.Message, "syntax error")
	assert.Contains(t, diagnostic.Message, "commit the change")
	assert.NotContains(t, diagnostic.Message, repo)
}

// TestStoryRefreshReportsChangedCommitment checks that refresh and Design
// identify the changed promise and let the person restore it.
func TestStoryRefreshReportsChangedCommitment(t *testing.T) {
	t.Parallel()
	const (
		decisionKey = "rollback_gate"
		selected    = "Record confirmed rollbacks in audit_sink"
		original    = "Show each rollback only for the member signed in."
		reworded    = "Show each rollback only for a member signed in."
		widened     = "Show each rollback to every signed-in member."
	)
	repo, _, cp := newStudioBuildHarness(t)
	readDraftForTest(t, cp)
	authored := studioTwoServiceModule(t)
	writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), authored)
	guide := asCaller(studioOwner, CallerGuide)
	user := asCaller(studioOwner, CallerUser)
	first := baseStudioSystemEval()
	findDecisionOption(findDecision(first.Decisions, decisionKey).Options, selected).Commitment = new(original)
	op := seedStudioAuthoredRefreshOp(t, cp, studioOwner, "11111111111111111111111111111111", "pending-audit", first, authored)
	card, err := proposeWithBriefFixture(t, cp, guide, "Keep an audit for each rollback", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-rollback-audit",
		StoryRefreshOpID: &op,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	answer := func(card *genhighbay.ChangeCard) {
		t.Helper()
		_, err := cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			Answers: []*genhighbay.DecisionSubmission{{
				DecisionKey: decisionKey, Answer: genhighbay.NewDecisionChoiceSelectedOption(selected),
			}},
		})
		require.NoError(t, err)
	}
	answer(card)
	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)

	seedEvaluation := func(id, commitment string) (string, map[string]string) {
		t.Helper()
		evaluation := baseStudioSystemEval()
		evaluation.Structural.Containers["audit_sink"] = designeval.ContainerSnap{Kind: "service", Fingerprint: "fp-audit-sink"}
		evaluation.Structural.Calls[designeval.CallSnapKey("commander", "audit_sink", "record_rollback")] =
			designeval.CallSnap{GRPC: "fp-record-rollback"}
		if commitment == "" {
			evaluation.Decisions = slices.DeleteFunc(evaluation.Decisions, func(decision *genhighbay.StudioDecision) bool {
				return decision.Key == decisionKey
			})
		} else {
			option := findDecisionOption(findDecision(evaluation.Decisions, decisionKey).Options, selected)
			option.Commitment = new(commitment)
			option.NoStructuralChange = true
			option.Deltas = []*genhighbay.StudioProposedDelta{}
		}
		files := maps.Clone(authored)
		files["docs/design/audit.md"] = "# Rollback audit\n\n" + commitment + "\n"
		if commitment == "" {
			// Distinguish the saved proposal and the applied result so a
			// reader can reopen both even though both omit the Decision.
			files["docs/design/audit.md"] += "Audit design with the question removed (" + id + ").\n"
		}
		op := seedStudioAuthoredRefreshOp(t, cp, studioOwner, id, commitment, evaluation, files)
		// The seeded evaluation uses the same saved source order as a real refresh.
		provenance, exists, err := cp.cards.loadMadeFrom()
		require.NoError(t, err)
		require.True(t, exists)
		cp.mu.RLock()
		order, err := cp.draftRevisionOrder(t.Context(), studioOwner, provenance)
		cp.mu.RUnlock()
		require.NoError(t, err)
		wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
		key := storyRefreshKey{owner: studioOwner, workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}
		cp.storyRefreshMu.Lock()
		cp.storyRefreshes[key].revisions = order
		cp.storyRefreshMu.Unlock()
		return op, files
	}
	seedDraft := func(id, commitment string) string {
		t.Helper()
		readDraftForTest(t, cp)
		op, files := seedEvaluation(id, commitment)
		writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), files)
		return op
	}
	revise := func(card *genhighbay.ChangeCard, op, note string, update *string) *genhighbay.ChangeCard {
		t.Helper()
		if update != nil {
			bindSeededRefreshToAssignment(t, cp, guide, card.ChangeID, *update, card.RequestRevision, op)
		}
		result, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
			RevisionNote: note, StoryRefreshOpID: &op, DesignUpdateID: update,
			Analysis: studioCP1RevisionAnalysis(card.Examples),
		}))
		require.NoError(t, err)
		return result
	}
	implementedOp, _ := seedEvaluation("22222222222222222222222222222222", original)
	implemented := revise(card, implementedOp, "Store the rollback audit", &work.UpdateID)
	before := readDecisionSnapshot(t, cp, user, implemented.ChangeID, implemented.RequestRevision)
	confirmed := findAnswerByKey(before.DecisionAnswers, decisionKey)
	require.NotNil(t, confirmed)
	require.Equal(t, decisionStatusConfirmed, confirmed.Status)
	require.Equal(t, &implemented.RequestRevision, confirmed.VerifiedAtRevision)

	standing := func(refresh *genhighbay.StoryRefresh) genhighbay.DecisionStanding {
		t.Helper()
		for _, decision := range refresh.Decisions {
			if decision.Key == decisionKey {
				return decision.Assessment.Standing
			}
		}
		t.Fatalf("refresh is missing decision %q", decisionKey)
		return genhighbay.DecisionStanding{}
	}
	seedDraft("33333333333333333333333333333333", reworded)
	refresh, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	assert.Equal(t, storyRefreshStateSucceeded, refresh.State)
	assert.Equal(t, new(designeval.OutcomeSucceeded), refresh.EvalOutcome)
	assert.Empty(t, refresh.Diagnostics)
	previous, ok := standing(refresh).AsChangedCommitment()
	require.True(t, ok)
	assert.Equal(t, original, previous.Commitment)
	assert.Equal(t, implemented.RequestRevision, previous.Source.RequestRevision)

	restoredOp := seedDraft("44444444444444444444444444444444", original)
	refresh, err = cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	recorded, ok := standing(refresh).AsRecordedInProposal()
	require.True(t, ok)
	assert.Equal(t, implemented.ChangeID, recorded.Source.ChangeID)
	restored := revise(implemented, restoredOp, "Clarify the audit presentation", nil)
	kept := readDecisionSnapshot(t, cp, user, restored.ChangeID, restored.RequestRevision)
	assert.Equal(t, confirmed, findAnswerByKey(kept.DecisionAnswers, decisionKey))

	widenedOp := seedDraft("55555555555555555555555555555555", widened)
	refresh, err = cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	previous, ok = standing(refresh).AsChangedCommitment()
	require.True(t, ok)
	assert.Equal(t, original, previous.Commitment)
	changed := revise(restored, widenedOp, "Widen access to the audit", nil)
	reopened := readDecisionSnapshot(t, cp, user, changed.ChangeID, changed.RequestRevision)
	assert.Empty(t, reopened.Diagnostics)
	assert.Equal(t, decisionStatusOptionsUpdated, findAnswerByKey(reopened.DecisionAnswers, decisionKey).Status)

	// The earlier promise can be kept without selecting or typing the
	// changed option that now has the same label.
	receipt, err := cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID: changed.ChangeID, RequestRevision: changed.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: decisionKey,
			Answer: genhighbay.NewDecisionChoiceResolveRemoval(&genhighbay.DecisionChoiceBranchResolveRemoval{
				Action: "keep",
			}),
		}},
	})
	require.NoError(t, err)
	require.Len(t, receipt.Receipts, 1)
	queued, ok := receipt.Receipts[0].Destination.AsQueued()
	require.True(t, ok)
	changeSaved := func(prior genhighbay.AcceptedDecisionAnswer, answer genhighbay.DecisionChoice) *genhighbay.DesignUpdate {
		t.Helper()
		update, err := cp.ChangeDesignAnswer(user, &genhighbay.ChangeDesignAnswerPayload{
			ChangeID: changed.ChangeID, RequestRevision: changed.RequestRevision, UpdateID: queued.UpdateID,
			PreviousAnswer: &prior,
			Answer:         &genhighbay.DecisionSubmission{DecisionKey: decisionKey, Answer: answer},
		})
		require.NoError(t, err)
		assert.Equal(t, queued.UpdateID, update.UpdateID)
		return update
	}
	replaced := changeSaved(acceptedCommitmentAction(changed.RequestRevision, "keep"),
		genhighbay.NewDecisionChoiceSelectedOption(selected))
	newChoice, ok := replaced.Input.AsAnswer()
	require.True(t, ok)
	require.Len(t, newChoice.Choices, 1)
	assert.Equal(t, selected, newChoice.Choices[0].Answer)
	retainedUpdate := changeSaved(acceptedOrdinaryAnswer(newChoice.Choices[0]), genhighbay.NewDecisionChoiceResolveRemoval(
		&genhighbay.DecisionChoiceBranchResolveRemoval{Action: "keep"},
	))
	oldChoice, ok := retainedUpdate.Input.AsResolveRemoval()
	require.True(t, ok)
	assert.Equal(t, original, oldChoice.Previous.Commitment)
	assignment, err = cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: changed.ChangeID})
	require.NoError(t, err)
	work, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, queued.UpdateID, work.UpdateID)
	keptOp, _ := seedEvaluation("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", original)
	keptChoice := revise(changed, keptOp, "Restore the earlier audit commitment", &work.UpdateID)
	afterKeep := readDecisionSnapshot(t, cp, user, keptChoice.ChangeID, keptChoice.RequestRevision)
	keptAnswer := findAnswerByKey(afterKeep.DecisionAnswers, decisionKey)
	require.NotNil(t, keptAnswer)
	assert.Equal(t, new(original), keptAnswer.Commitment)
	assert.Equal(t, decisionStatusConfirmed, keptAnswer.Status)
	assert.NotContains(t, decisionBlockerKeys(afterKeep.Agreement), decisionKey)

	widenedOp = seedDraft("cccccccccccccccccccccccccccccccc", widened)
	changed = revise(keptChoice, widenedOp, "Propose wider audit access again", nil)
	answer(changed)
	accepted := readDecisionSnapshot(t, cp, user, changed.ChangeID, changed.RequestRevision)
	assert.Equal(t, new(widened), findAnswerByKey(accepted.DecisionAnswers, decisionKey).Commitment)
	assert.Equal(t, decisionStatusConfirmed, findAnswerByKey(accepted.DecisionAnswers, decisionKey).Status)

	t.Run("keep or remove the accepted choice", func(t *testing.T) {
		removedOp := seedDraft("66666666666666666666666666666666", "")
		refresh, err := cp.GetStoryRefresh(guide)
		require.NoError(t, err)
		require.Len(t, refresh.DecisionRemovals, 1)
		assert.Equal(t, widened, refresh.DecisionRemovals[0].Previous.Commitment)

		missing := revise(changed, removedOp, "Remove the rollback audit question", nil)
		before := readDecisionSnapshot(t, cp, user, missing.ChangeID, missing.RequestRevision)
		require.Len(t, before.DecisionRemovals, 1)
		assert.Equal(t, widened, before.DecisionRemovals[0].Previous.Commitment)
		assert.Contains(t, decisionBlockerKeys(before.Agreement), decisionKey)
		workspace, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.True(t, slices.ContainsFunc(workspace.Waiting, func(attention *genhighbay.WorkspaceAttention) bool {
			question, ok := attention.Request.AsQuestion()
			return ok && question.ChangeID == missing.ChangeID && question.DecisionKey == decisionKey
		}))

		respond := func(card *genhighbay.ChangeCard, action string) string {
			t.Helper()
			response, err := cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
				Answers: []*genhighbay.DecisionSubmission{{
					DecisionKey: decisionKey,
					Answer: genhighbay.NewDecisionChoiceResolveRemoval(
						&genhighbay.DecisionChoiceBranchResolveRemoval{Action: action},
					),
				}},
			})
			require.NoError(t, err)
			require.Len(t, response.Receipts, 1)
			queued, ok := response.Receipts[0].Destination.AsQueued()
			require.True(t, ok)
			return queued.UpdateID
		}
		queueAndTake := func(card *genhighbay.ChangeCard, action string) string {
			t.Helper()
			var edited string
			if action == "keep" {
				edited = respond(card, "remove")
				corrected, err := cp.ChangeDesignAnswer(user, &genhighbay.ChangeDesignAnswerPayload{
					ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, UpdateID: edited,
					PreviousAnswer: new(acceptedCommitmentAction(card.RequestRevision, "remove")),
					Answer: &genhighbay.DecisionSubmission{
						DecisionKey: decisionKey,
						Answer: genhighbay.NewDecisionChoiceResolveRemoval(&genhighbay.DecisionChoiceBranchResolveRemoval{
							Action: "keep",
						}),
					},
				})
				require.NoError(t, err)
				assert.Equal(t, edited, corrected.UpdateID)
			}
			update := respond(card, action)
			if edited != "" {
				assert.Equal(t, edited, update)
			}
			assert.Equal(t, update, respond(card, action), "repeating the response reuses the saved update")
			assigned, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
			require.NoError(t, err)
			work, ok := assigned.Work.AsApplying()
			require.True(t, ok)
			assert.Equal(t, update, work.UpdateID)
			assert.Equal(t, designUpdateAssignedRefresh, work.ApplyWith)
			acceptedInput, err := os.ReadFile(work.AcceptedInputPath)
			require.NoError(t, err)
			var saved struct {
				Input genhighbay.DesignUpdateEdit
			}
			require.NoError(t, json.Unmarshal(acceptedInput, &saved))
			response, ok := saved.Input.AsResolveRemoval()
			require.True(t, ok)
			assert.Equal(t, action, response.Action)
			assert.Equal(t, widened, response.Previous.Commitment)
			assert.NotContains(t, string(acceptedInput), "seen_revision")
			return update
		}
		refuse := func(card *genhighbay.ChangeCard, update, op, message string) {
			t.Helper()
			bindSeededRefreshToAssignment(t, cp, guide, card.ChangeID, update, card.RequestRevision, op)
			_, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
				RevisionNote: "Record the response", StoryRefreshOpID: &op, DesignUpdateID: &update,
				Analysis: studioCP1RevisionAnalysis(card.Examples),
			})
			assert.ErrorContains(t, err, message)
		}
		keep := queueAndTake(missing, "keep")
		refuse(missing, keep, removedOp, "restore the accepted commitment")
		restoredOp, _ := seedEvaluation("77777777777777777777777777777777", widened)
		retained := revise(missing, restoredOp, "Restore the exact rollback audit promise", &keep)
		afterKeep := readDecisionSnapshot(t, cp, user, retained.ChangeID, retained.RequestRevision)
		assert.Empty(t, afterKeep.DecisionRemovals)
		assert.NotContains(t, decisionBlockerKeys(afterKeep.Agreement), decisionKey)
		require.NotNil(t, findAnswerByKey(afterKeep.DecisionAnswers, decisionKey))
		assert.Equal(t, new(widened), findAnswerByKey(afterKeep.DecisionAnswers, decisionKey).Commitment)

		removedOp = seedDraft("88888888888888888888888888888888", "")
		missing = revise(retained, removedOp, "Propose dropping the audit question again", nil)
		remove := queueAndTake(missing, "remove")
		stillPresent, _ := seedEvaluation("99999999999999999999999999999999", widened)
		refuse(missing, remove, stillPresent, "remove decision")
		finalOp, _ := seedEvaluation("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "")
		finished := revise(missing, finalOp, "Record the approved removal", &remove)
		afterRemove := readDecisionSnapshot(t, cp, user, finished.ChangeID, finished.RequestRevision)
		assert.Empty(t, afterRemove.DecisionRemovals)
		assert.NotContains(t, decisionBlockerKeys(afterRemove.Agreement), decisionKey)
		earlier := readDecisionSnapshot(t, cp, user, missing.ChangeID, missing.RequestRevision)
		assert.Len(t, earlier.DecisionRemovals, 1, "a later answer cannot rewrite a saved version")
	})
}

// TestStudioDecisionStateMachineAndStaleRefreshBanner verifies NoStructuralChange
// immediate confirmation, DraftOption blocking, multi-revision Option delta
// verification (rejecting partial edits and NoStructuralChange rewrite bypasses
// on R2 while confirming once R3 completes R1 -> R3), commitment retention,
// stale answer refusal, structural supersession, and stale snapshot retention.
func TestStudioDecisionStateMachineAndStaleRefreshBanner(t *testing.T) {
	t.Parallel()

	team := &teamServiceFixture{}
	cp := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: team},
	})
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	skepticCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "skeptic-1", Kind: CallerSkeptic})

	evalV1 := baseStudioSystemEval()
	op1 := seedStudioRefreshOp(t, cp, studioOwner, "11111111111111111111111111111111", "design-v1", evalV1)

	card1, err := proposeWithBriefFixture(t, cp, guideCtx, "Build 3-service incident response studio", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-incidents",
		StoryRefreshOpID: &op1,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	require.NotNil(t, card1.SkepticStatus)
	assert.Equal(t, "running", *card1.SkepticStatus)

	// 1. Answering NoStructuralChange confirms immediately without messaging guide.
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        card1.ChangeID,
		RequestRevision: card1.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "keep_sse_timeline",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Stream timeline over HTTP SSE"),
		}},
	})
	require.NoError(t, err)
	snap1 := readDecisionSnapshot(t, cp, userCtx, card1.ChangeID, card1.RequestRevision)
	ansSSE := findAnswerByKey(snap1.DecisionAnswers, "keep_sse_timeline")
	require.NotNil(t, ansSSE)
	assert.Equal(t, "confirmed", ansSSE.Status)
	assert.Nil(t, team.sent, "NoStructuralChange must not message guide")

	// 2. An exploratory option stays visible while it waits in the Design queue.
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        card1.ChangeID,
		RequestRevision: card1.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "rollback_gate",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Two-person hardware key quorum"),
		}},
	})
	require.NoError(t, err)
	snapDraft := readDecisionSnapshot(t, cp, userCtx, card1.ChangeID, card1.RequestRevision)
	ansDraft := findAnswerByKey(snapDraft.DecisionAnswers, "rollback_gate")
	require.NotNil(t, ansDraft)
	assert.Equal(t, "draft", ansDraft.Status)
	cardWithDraft := mustGetChange(t, cp, userCtx, card1.ChangeID)
	require.Len(t, cardWithDraft.DesignUpdates.Items, 1)
	assert.Equal(t, "answer", cardWithDraft.DesignUpdates.Items[0].Source)

	_, err = confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        card1.ChangeID,
		RequestRevision: card1.RequestRevision,
		Answers:         map[string]string{},
		Examples:        card1.Examples,
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, "Pending Design updates must finish")

	// 3. Selecting the 2-delta Option ("adds_container audit_sink" + "adds_call commander->audit_sink")
	// captures the pre-answer expectation and StructuralSnapshot at card1.
	_, err = cp.ChangeDesignAnswer(userCtx, &genhighbay.ChangeDesignAnswerPayload{
		ChangeID:        card1.ChangeID,
		RequestRevision: card1.RequestRevision,
		UpdateID:        cardWithDraft.DesignUpdates.Items[0].UpdateID,
		PreviousAnswer: &genhighbay.AcceptedDecisionAnswer{
			SeenRevision: card1.RequestRevision,
			Choice:       genhighbay.NewAcceptedDecisionChoiceSelectedOption("Two-person hardware key quorum"),
		},
		Answer: &genhighbay.DecisionSubmission{
			DecisionKey: "rollback_gate",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Record confirmed rollbacks in audit_sink"),
		},
	})
	require.NoError(t, err)
	snapPending := readDecisionSnapshot(t, cp, userCtx, card1.ChangeID, card1.RequestRevision)
	ansPending := findAnswerByKey(snapPending.DecisionAnswers, "rollback_gate")
	require.NotNil(t, ansPending)
	assert.Equal(t, "pending_architect", ansPending.Status)
	cp.mu.RLock()
	stored, found, err := cp.cards.loadWorkflow(card1.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	queuedUpdate, _ := stored.unfinishedDecisionAnswer("rollback_gate")
	require.NotNil(t, queuedUpdate)
	input, ok := queuedUpdate.Item.Input.AsAnswer()
	require.True(t, ok)
	require.Len(t, input.Choices, 1)
	_, pending, err := stored.designAnswerState(input.Choices[0])
	require.NoError(t, err)
	require.NotNil(t, pending)
	assert.Equal(t, evalV1.Structural, pending.Before, "reopening the queued answer uses the exact earlier structural baseline")
	assignment, err := cp.TakeDesignUpdate(guideCtx, &genhighbay.TakeDesignUpdatePayload{ChangeID: card1.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, cardWithDraft.DesignUpdates.Items[0].UpdateID, work.UpdateID)

	// 4. On R2 (card2), guide adds audit_sink WITHOUT the call AND rewrites the
	// option in design/stories/ to NoStructuralChange=true: neither the partial
	// edit nor the NoStructuralChange rewrite bypass confirms rollback_gate!
	evalPartial := baseStudioSystemEval()
	evalPartial.Structural.Containers["audit_sink"] = designeval.ContainerSnap{
		Kind:        "service",
		Fingerprint: "fp-audit-sink",
	}
	evalPartial.Decisions[1].Options[0].NoStructuralChange = true
	evalPartial.Decisions[1].Options[0].Deltas = []*genhighbay.StudioProposedDelta{}
	partialSource := studioTwoServiceModule(t)
	op2 := seedStudioAuthoredRefreshOp(t, cp, studioOwner, "22222222222222222222222222222222", "design-v2-partial", evalPartial, partialSource)
	bindSeededRefreshToAssignment(t, cp, guideCtx, card1.ChangeID, work.UpdateID, work.RequestRevision, op2)
	card2, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         card1.ChangeID,
		RequestRevision:  card1.RequestRevision,
		Prompt:           card1.Prompt,
		RevisionNote:     "Added audit_sink without record_rollback call",
		StoryRefreshOpID: &op2,
		DesignUpdateID:   &work.UpdateID,
		Analysis:         studioCP1RevisionAnalysis(card1.Examples),
	}))
	require.NoError(t, err)

	snapMismatch, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card2.ChangeID})
	require.NoError(t, err)
	require.NotEmpty(t, snapMismatch.Diagnostics)
	assert.Equal(t, designeval.CodeOptionMismatch, snapMismatch.Diagnostics[0].Code)
	assert.Equal(t, "pending_architect", findAnswerByKey(snapMismatch.DecisionAnswers, "rollback_gate").Status)

	// 5. On R3 (card3), guide adds the missing commander->audit_sink gRPC call:
	// VerifyOptionTransition(R1 -> R3) succeeds across multiple revisions -> confirmed!
	evalVerified := baseStudioSystemEval()
	evalVerified.Structural.Containers["audit_sink"] = designeval.ContainerSnap{
		Kind:        "service",
		Fingerprint: "fp-audit-sink",
	}
	evalVerified.Structural.Calls[designeval.CallSnapKey("commander", "audit_sink", "record_rollback")] = designeval.CallSnap{
		GRPC: "fp-record-rollback",
	}
	op3 := seedStudioRefreshOp(t, cp, studioOwner, "33333333333333333333333333333333", "design-v3-verified", evalVerified)
	card3, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         card2.ChangeID,
		RequestRevision:  card2.RequestRevision,
		Prompt:           card2.Prompt,
		RevisionNote:     "Added commander -> audit_sink gRPC call",
		StoryRefreshOpID: &op3,
		Analysis:         studioCP1RevisionAnalysis(card2.Examples),
	}))
	require.NoError(t, err)

	snapVerified, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card3.ChangeID})
	require.NoError(t, err)
	assert.Empty(t, snapVerified.Diagnostics)
	ansConfirmed := findAnswerByKey(snapVerified.DecisionAnswers, "rollback_gate")
	require.NotNil(t, ansConfirmed)
	assert.Equal(t, "confirmed", ansConfirmed.Status)
	require.NotNil(t, ansConfirmed.VerifiedAtRevision)
	assert.Equal(t, card3.RequestRevision, *ansConfirmed.VerifiedAtRevision)

	// The previous proposal is stale even though its question still looks the same.
	var svcErr *goa.ServiceError
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        card3.ChangeID,
		RequestRevision: card1.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "keep_sse_timeline",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Stream timeline over HTTP SSE"),
		}},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName())

	// The team moves the audit call from one service to another and changes the
	// label. The same promise stays accepted once the replacement call is proved.
	evalMoved := baseStudioSystemEval()
	evalMoved.Structural.Containers["audit_sink"] = evalVerified.Structural.Containers["audit_sink"]
	evalMoved.Structural.Calls[designeval.CallSnapKey("intake", "audit_sink", "record_rollback")] =
		designeval.CallSnap{GRPC: "fp-record-rollback"}
	movedOption := evalMoved.Decisions[1].Options[0]
	movedOption.Label = "Keep a rollback audit entry"
	movedOption.Deltas = []*genhighbay.StudioProposedDelta{
		{Op: "adds_call", Target: "intake", Detail: new("audit_sink"), Operation: new("record_rollback"), Transport: new("grpc")},
		{Op: "removes_call", Target: "commander", Detail: new("audit_sink"), Operation: new("record_rollback"), Transport: new("grpc")},
	}
	opMoved := seedStudioRefreshOp(t, cp, studioOwner, "66666666666666666666666666666666", "design-v4-moved", evalMoved)
	moved, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         card3.ChangeID,
		RequestRevision:  card3.RequestRevision,
		Prompt:           card3.Prompt,
		RevisionNote:     "Move the audit call to intake",
		StoryRefreshOpID: &opMoved,
		Analysis:         studioCP1RevisionAnalysis(card3.Examples),
	}))
	require.NoError(t, err)
	changeID := moved.ChangeID
	snapMoved, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &changeID})
	require.NoError(t, err)
	require.Empty(t, snapMoved.Diagnostics)
	retained := findAnswerByKey(snapMoved.DecisionAnswers, "rollback_gate")
	require.NotNil(t, retained)
	assert.Equal(t, decisionStatusConfirmed, retained.Status)
	assert.Equal(t, ansConfirmed.Commitment, retained.Commitment)
	assert.Equal(t, card1.RequestRevision, retained.SeenRevision)
	assert.Equal(t, &moved.RequestRevision, retained.VerifiedAtRevision)

	// 6. When a subsequent Story refresh fails to compile, GetStudioSnapshot
	// retains the last valid twin marked stale=true with structured compile_error diagnostics and blocked Agreement.
	seedFailedStudioRefreshOp(t, cp, studioOwner, "44444444444444444444444444444444", "compile_error", "services/commander/design/design.go:18: undefined: InvalidType")
	snapStale, err := cp.GetStudioSnapshot(skepticCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &changeID})
	require.NoError(t, err)
	assert.True(t, snapStale.Stale)
	assert.Equal(t, "failed", snapStale.RefreshState)
	require.NotEmpty(t, snapStale.Diagnostics)
	assert.Equal(t, "compile_error", snapStale.Diagnostics[0].Code)
	assert.Contains(t, snapStale.Diagnostics[0].Message, "undefined: InvalidType")
	require.NotNil(t, snapStale.Agreement)
	assert.Equal(t, "blocked", snapStale.Agreement.State)
	require.NotEmpty(t, snapStale.Agreement.Blockers)
	assert.Equal(t, "evaluation_failed", snapStale.Agreement.Blockers[0].Kind)
	assert.NotEmpty(t, snapStale.Flows, "last valid 4-layer twin must remain visible while stale")

	// 7. A manual edit removes the verified audit call. The timeline option
	// still has its old label but now sends updates to more people.
	evalSuperseded := baseStudioSystemEval()
	evalSuperseded.Decisions[1].Options[0] = movedOption
	evalSuperseded.Decisions[0].Options[0].Commitment = new("Send live timeline updates to everyone on the project.")
	op5 := seedStudioRefreshOp(t, cp, studioOwner, "55555555555555555555555555555555", "design-v5-superseded", evalSuperseded)
	card4, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         changeID,
		RequestRevision:  moved.RequestRevision,
		Prompt:           moved.Prompt,
		RevisionNote:     "Removed the audit call and widened timeline access",
		StoryRefreshOpID: &op5,
		Analysis:         studioCP1RevisionAnalysis(moved.Examples),
	}))
	require.NoError(t, err)

	snapSup, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card4.ChangeID})
	require.NoError(t, err)
	ansSup := findAnswerByKey(snapSup.DecisionAnswers, "rollback_gate")
	require.NotNil(t, ansSup)
	assert.Equal(t, "superseded", ansSup.Status)
	require.NotNil(t, ansSup.SupersededBy)
	assert.Equal(t, "intervening_edit", *ansSup.SupersededBy)

	reopened := findAnswerByKey(snapSup.DecisionAnswers, "keep_sse_timeline")
	require.NotNil(t, reopened)
	assert.Equal(t, decisionStatusOptionsUpdated, reopened.Status)
	assert.Equal(t, ansSSE.Commitment, reopened.Commitment)
	assert.Nil(t, reopened.VerifiedAtRevision)
	assert.Contains(t, snapSup.Agreement.Blockers[0].Message, "commitment")

	// The draft implements the original timeline commitment again. The audit
	// answer still needs confirmation because its verified implementation was undone.
	evalRestored := baseStudioSystemEval()
	currentAuditOption := *movedOption
	currentAuditOption.Label = ansSup.Answer
	currentAuditOption.NoStructuralChange = true
	currentAuditOption.Deltas = []*genhighbay.StudioProposedDelta{}
	evalRestored.Decisions[1].Options[0] = &currentAuditOption
	opRestored := seedStudioRefreshOp(t, cp, studioOwner, "77777777777777777777777777777777", "design-v6-restored", evalRestored)
	restored, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         changeID,
		RequestRevision:  card4.RequestRevision,
		Prompt:           card4.Prompt,
		RevisionNote:     "Send timeline updates only to responders again",
		StoryRefreshOpID: &opRestored,
		Analysis:         studioCP1RevisionAnalysis(card4.Examples),
	}))
	require.NoError(t, err)
	snapRestored, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &changeID})
	require.NoError(t, err)
	retainedTimeline := findAnswerByKey(snapRestored.DecisionAnswers, "keep_sse_timeline")
	require.NotNil(t, retainedTimeline)
	assert.Equal(t, decisionStatusConfirmed, retainedTimeline.Status)
	assert.Equal(t, ansSSE.SeenRevision, retainedTimeline.SeenRevision)
	assert.Equal(t, &restored.RequestRevision, retainedTimeline.VerifiedAtRevision)
	assert.Equal(t, ansSSE.Commitment, retainedTimeline.Commitment)

	// Own words that happen to match the option label are still own words.
	custom, err := cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        changeID,
		RequestRevision: restored.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "keep_sse_timeline",
			Answer:      genhighbay.NewDecisionChoiceCustomAnswer("Stream timeline over HTTP SSE"),
		}},
	})
	require.NoError(t, err)
	snapWords := readDecisionSnapshot(t, cp, userCtx, changeID, restored.RequestRevision)
	words := findAnswerByKey(snapWords.DecisionAnswers, "keep_sse_timeline")
	require.NotNil(t, words)
	assert.Equal(t, decisionStatusPendingArchitect, words.Status)
	assert.Nil(t, words.Commitment)
	queued, ok := custom.Receipts[0].Destination.AsQueued()
	require.True(t, ok)
	_, err = cp.CancelDesignUpdate(userCtx, &genhighbay.CancelDesignUpdatePayload{
		ChangeID: changeID, UpdateID: queued.UpdateID,
	})
	require.NoError(t, err)

	// The person must explicitly confirm the current design for the superseded
	// commitment. Another Story refresh must keep that confirmation in force.
	reconfirmed, err := cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        changeID,
		RequestRevision: restored.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "rollback_gate",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption(currentAuditOption.Label)),
		}},
	})
	require.NoError(t, err)
	confirmation, ok := reconfirmed.Receipts[0].Destination.AsRecorded()
	require.True(t, ok, "the current option needs no work from the Architect")
	assert.Equal(t, decisionStatusConfirmed, confirmation.Status)
	assert.Equal(t, &restored.RequestRevision, confirmation.VerifiedAtRevision)
	assert.Nil(t, confirmation.SupersededBy)

	opAfter := seedStudioRefreshOp(t, cp, studioOwner, "88888888888888888888888888888888", "design-v7-audit-confirmed", evalRestored)
	after, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID: changeID, RequestRevision: restored.RequestRevision, Prompt: restored.Prompt,
		RevisionNote: "Refresh the confirmed audit design", StoryRefreshOpID: &opAfter,
		Analysis: studioCP1RevisionAnalysis(restored.Examples),
	}))
	require.NoError(t, err)
	current := readDecisionSnapshot(t, cp, userCtx, changeID, after.RequestRevision)
	assert.Equal(t, confirmation, findAnswerByKey(current.DecisionAnswers, "rollback_gate"))
	archived := readDecisionSnapshot(t, cp, userCtx, changeID, moved.RequestRevision)
	assert.Equal(t, retained, findAnswerByKey(archived.DecisionAnswers, "rollback_gate"))
	change := mustGetChange(t, cp, userCtx, changeID)
	breadcrumb := slices.IndexFunc(change.DesignUpdates.Items, func(update *genhighbay.DesignUpdate) bool {
		return update.UpdateID == work.UpdateID
	})
	require.NotEqual(t, -1, breadcrumb, "the original Design update remains available")
	original, ok := change.DesignUpdates.Items[breadcrumb].Input.AsAnswer()
	require.True(t, ok)
	require.Len(t, original.Choices, 1)
	assert.Equal(t, ansPending.Answer, original.Choices[0].Answer)
	workspace, err := cp.GetWorkspace(userCtx)
	require.NoError(t, err)
	for _, entry := range workspace.Waiting {
		question, ok := entry.Request.AsQuestion()
		assert.True(t, !ok || question.DecisionKey != "rollback_gate", "Needs you must not reopen the confirmed audit choice")
	}
	agreed, err := confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID: changeID, RequestRevision: after.RequestRevision, Answers: after.Answers,
		Examples: after.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, agreed.Status)
}

// TestStudioSkepticCarryForwardAgreementGateAndDidNotRun exercises Skeptic
// finding IDs, same_model_family vs reviewed status, A -> B target_key
// carry-forward, ordered replay protection, confirmed-card immutability +
// deferred post-Agreement Skeptic findings, and did_not_run fallback.
func TestStudioSkepticCarryForwardAgreementGateAndDidNotRun(t *testing.T) {
	t.Parallel()

	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{
			SavedChoices: map[string]*genhighbay.SavedAgentChoice{
				"guide":   {Client: "claude", Program: "/bin/claude"},
				"skeptic": {Client: "claude", Program: "/bin/claude"},
			},
		},
	}
	cp := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: team},
	})
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	skepticCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "skeptic-1", Kind: CallerSkeptic})

	evalA := baseStudioSystemEval()
	evalA.Decisions = evalA.Decisions[:1]
	opA := seedStudioRefreshOp(t, cp, studioOwner, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "design-a", evalA)
	cardA, err := proposeWithBriefFixture(t, cp, guideCtx, "Correlate incident alerts", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-skeptic",
		StoryRefreshOpID: &opA,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        cardA.ChangeID,
		RequestRevision: cardA.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "keep_sse_timeline",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Stream timeline over HTTP SSE"),
		}},
	})
	require.NoError(t, err)

	_, err = confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        cardA.ChangeID,
		RequestRevision: cardA.RequestRevision,
		Answers:         map[string]string{},
		Examples:        cardA.Examples,
		WaiveSkeptic:    false,
	})
	require.ErrorContains(t, err, "still needs a Skeptic review")

	evalB := baseStudioSystemEval()
	evalB.Decisions = evalB.Decisions[:1]
	modifiedDesc := "Proposes confirmed canary rollbacks and records audit events."
	evalB.Areas[1].Description = &modifiedDesc
	opB := seedStudioRefreshOp(t, cp, studioOwner, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "design-b", evalB)
	cardB, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         cardA.ChangeID,
		RequestRevision:  cardA.RequestRevision,
		Prompt:           cardA.Prompt,
		RevisionNote:     "Updated autonomous_mitigation description",
		StoryRefreshOpID: &opB,
		Analysis:         studioCP1RevisionAnalysis(cardA.Examples),
	}))
	require.NoError(t, err)

	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         cardB.ChangeID,
		ReviewedRevision: cardA.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{
			{
				TargetKey:   "alert_ingestion",
				Kind:        "needs_decision",
				Title:       "Alert webhook burst replay window",
				SkepticView: "Duplicate paging alerts during retries can open duplicate incidents without an idempotency window.",
			},
			{
				TargetKey:   "autonomous_mitigation",
				Kind:        "needs_decision",
				Title:       "Stale finding on updated mitigation area",
				SkepticView: "Old mitigation area note.",
			},
			{
				TargetKey:   "intake",
				Kind:        "reviewed",
				Title:       "SSE timeline read boundary checked",
				SkepticView: "Read-only timeline stream exposes no mutation surface.",
			},
		},
	})
	require.NoError(t, err)
	revFindings := savedSkepticFindings(t, cp, userCtx, cardB.ChangeID, "")
	require.Len(t, revFindings, 3)
	assert.NotEmpty(t, revFindings[0].ID)
	assert.False(t, revFindings[0].StaleTarget)
	assert.NotEqual(t, revFindings[0].ID, revFindings[1].ID)
	assert.True(t, revFindings[1].StaleTarget)

	_, err = confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        cardB.ChangeID,
		RequestRevision: cardB.RequestRevision,
		Answers:         map[string]string{},
		Examples:        cardB.Examples,
		WaiveSkeptic:    true,
	})
	require.ErrorContains(t, err, revFindings[0].ID)

	findingID := revFindings[0].ID
	evalB.Decisions = append(evalB.Decisions, &genhighbay.StudioDecision{
		Key: "alert_retry_window", FlowKey: "auto_triage_and_rollback",
		Prompt: "How long should repeated alerts be ignored?", AddressesFindingID: &findingID,
		Options: []*genhighbay.StudioDecisionOption{{
			Label:              "15 minutes",
			Commitment:         new("Ignore repeated paging alerts for fifteen minutes."),
			NoStructuralChange: true,
		}},
	})
	opLinked := seedStudioRefreshOp(t, cp, studioOwner, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbc", "design-linked", evalB)
	cardB, err = testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:        cardB.ChangeID,
		RequestRevision: cardB.RequestRevision,
		Prompt:          cardB.Prompt, RevisionNote: "Link the review finding to a Decision.",
		StoryRefreshOpID: &opLinked, Analysis: studioCP1RevisionAnalysis(cardB.Examples),
	}))
	require.NoError(t, err)
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        cardB.ChangeID,
		RequestRevision: cardB.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "alert_retry_window",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("15 minutes"),
		}},
	})
	require.NoError(t, err)

	agreed, err := confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        cardB.ChangeID,
		RequestRevision: cardB.RequestRevision,
		Answers:         map[string]string{},
		Examples:        cardB.Examples,
		WaiveSkeptic:    true,
	})
	require.NoError(t, err)
	require.NotNil(t, agreed.SkepticStatus)
	assert.Equal(t, "waived_while_running", *agreed.SkepticStatus)

	// Repeating an agreed answer leaves the agreement as it was.
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        agreed.ChangeID,
		RequestRevision: agreed.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "keep_sse_timeline",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Stream timeline over HTTP SSE"),
		}},
	})
	require.NoError(t, err)
	answered := readDecisionSnapshot(t, cp, userCtx, agreed.ChangeID, agreed.RequestRevision)
	answer := findAnswerByKey(answered.DecisionAnswers, "keep_sse_timeline")
	require.NotNil(t, answer)
	assert.Equal(t, "Stream timeline over HTTP SSE", answer.Answer)
	assert.Equal(t, decisionStatusConfirmed, answer.Status)
	afterAnswer := mustGetChange(t, cp, userCtx, agreed.ChangeID)
	assert.Equal(t, agreed.RequestRevision, afterAnswer.RequestRevision)
	assert.Empty(t, afterAnswer.DesignUpdates.Items)

	// The Skeptic reports on the proposal it read. The finding appears on the next
	// proposal without changing the result of an agreement retry.
	require.NotNil(t, agreed.EarlyAgreementReview)
	lateRes, err := submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         agreed.ChangeID,
		ReviewedRevision: agreed.EarlyAgreementReview.ProposalRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{
			{
				TargetKey:   "intake",
				Kind:        "needs_decision",
				Title:       "Late post-Agreement rate limit finding",
				SkepticView: "Arrived after Agree without the Skeptic’s review.",
			},
		},
	})
	require.NoError(t, err)
	_, lateNoWork := lateRes.Work.AsNoWork()
	assert.True(t, lateNoWork)
	savedAgreed := mustGetChange(t, cp, userCtx, agreed.ChangeID)
	assert.Equal(t, "waived_while_running", derefStr(savedAgreed.SkepticStatus))

	idempotentAgreed, err := confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        agreed.ChangeID,
		RequestRevision: agreed.RequestRevision,
		Answers:         map[string]string{},
		Examples:        agreed.Examples,
		WaiveSkeptic:    false,
	})
	require.NoError(t, err, "the late report must preserve agreement retries")
	assert.Equal(t, agreed.RequestRevision, idempotentAgreed.RequestRevision)

	// The next proposal carries the issue the Skeptic reported after agreement.
	opNextProp := seedStudioRefreshOp(t, cp, studioOwner, "abababababababababababababab1234", "design-b-prop", evalB)
	nextProp, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         agreed.ChangeID,
		RequestRevision:  agreed.RequestRevision,
		Prompt:           agreed.Prompt,
		RevisionNote:     "Propose follow-up revision",
		StoryRefreshOpID: &opNextProp,
		Analysis:         studioCP1RevisionAnalysis(agreed.Examples),
	}))
	require.NoError(t, err)
	require.NotNil(t, nextProp.ProposedRevision)
	require.Len(t, nextProp.ProposedRevision.SkepticFindings, 4, "the next proposal includes the late finding")

	// Also verify same_model_family status on exact revision review AND did_not_run when EnsureSkeptic fails.
	team.mu.Lock()
	savedGuide := &genhighbay.SavedAgentChoice{
		Client: "codex", Program: "/bin/codex",
		Permission: genhighbay.NewRolePermissionProjectDefault(&genhighbay.ProjectDefaultPermission{}),
	}
	team.snapshot.SavedChoices["guide"] = savedGuide
	team.snapshot.Roles = []*genhighbay.TeamRoleState{
		{Role: "guide", AttachedClient: new("claude"), Choice: savedGuide},
	}
	team.mu.Unlock()
	evalC := baseStudioSystemEval()
	evalC.Decisions = nil
	opC := seedStudioRefreshOp(t, cp, studioOwner, "cccccccccccccccccccccccccccccccc", "design-c", evalC)
	cardC, err := proposeWithBriefFixture(t, cp, guideCtx, "Check same model family review label", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-same-family",
		StoryRefreshOpID: &opC,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         cardC.ChangeID,
		ReviewedRevision: cardC.RequestRevision,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
	})
	require.NoError(t, err)
	savedC := mustGetChange(t, cp, userCtx, cardC.ChangeID)
	assert.Equal(t, "same_model_family", derefStr(savedC.SkepticStatus))

	team.mu.Lock()
	team.ensureSkeptic = func(context.Context) error {
		return errors.New("no coding agent installed")
	}
	team.mu.Unlock()

	opD := seedStudioRefreshOp(t, cp, studioOwner, "dddddddddddddddddddddddddddddddd", "design-d", evalC)
	cardD, err := proposeWithBriefFixture(t, cp, guideCtx, "Allow agreement with warning when Skeptic cannot start", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-did-not-run",
		StoryRefreshOpID: &opD,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	require.NotNil(t, cardD.SkepticStatus)
	assert.Equal(t, "did_not_run", *cardD.SkepticStatus)

	request := &genhighbay.ConfirmIntentPayload{
		ChangeID:        cardD.ChangeID,
		RequestRevision: cardD.RequestRevision,
		Answers:         map[string]string{},
		Examples:        cardD.Examples,
	}
	_, err = confirmStudioFixture(t, cp, userCtx, request)
	require.ErrorContains(t, err, "still needs a Skeptic review")
	request.WaiveSkeptic = true
	agreedNoRun, err := confirmStudioFixture(t, cp, userCtx, request)
	require.NoError(t, err)
	require.NotNil(t, agreedNoRun.SkepticStatus)
	assert.Equal(t, "waived_while_running", *agreedNoRun.SkepticStatus)
	require.NotNil(t, agreedNoRun.EarlyAgreementReview)
	assert.False(t, agreedNoRun.EarlyAgreementReview.Reported)

	// Out-of-order replay: A -> B -> C with delayed A replay preserves B's active finding!
	evalR1 := baseStudioSystemEval()
	evalR1.Decisions = nil
	opR1 := seedStudioRefreshOp(t, cp, studioOwner, "11111111111111111111111111111112", "order-a", evalR1)
	cardR1, err := proposeWithBriefFixture(t, cp, guideCtx, "Verify out-of-order Skeptic replay safety", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-replay-order",
		StoryRefreshOpID: &opR1,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	evalR2 := baseStudioSystemEval()
	evalR2.Decisions = nil
	updatedAreaDesc := "Updated mitigation boundary at revision B."
	evalR2.Areas[1].Description = &updatedAreaDesc
	opR2 := seedStudioRefreshOp(t, cp, studioOwner, "22222222222222222222222222222223", "order-b", evalR2)
	cardR2, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         cardR1.ChangeID,
		RequestRevision:  cardR1.RequestRevision,
		Prompt:           "Verify out-of-order Skeptic replay safety",
		RevisionNote:     "Updated autonomous_mitigation at B",
		StoryRefreshOpID: &opR2,
		Analysis:         studioCP1RevisionAnalysis(cardR1.Examples),
	}))
	require.NoError(t, err)

	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         cardR2.ChangeID,
		ReviewedRevision: cardR2.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{
			{
				TargetKey:   "autonomous_mitigation",
				Kind:        "needs_decision",
				Title:       "Mitigation confirmation timeout race",
				SkepticView: "Current finding recorded against revision B.",
			},
		},
	})
	require.NoError(t, err)

	evalR3 := baseStudioSystemEval()
	evalR3.Decisions = nil
	evalR3.Areas[1].Description = &updatedAreaDesc
	updatedIngestDesc := "Updated ingest note at C."
	evalR3.Areas[0].Description = &updatedIngestDesc
	opR3 := seedStudioRefreshOp(t, cp, studioOwner, "33333333333333333333333333333334", "order-c", evalR3)
	cardR3, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         cardR2.ChangeID,
		RequestRevision:  cardR2.RequestRevision,
		Prompt:           "Verify out-of-order Skeptic replay safety",
		RevisionNote:     "Updated alert_ingestion at C",
		StoryRefreshOpID: &opR3,
		Analysis:         studioCP1RevisionAnalysis(cardR2.Examples),
	}))
	require.NoError(t, err)

	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         cardR3.ChangeID,
		ReviewedRevision: cardR1.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{
			{
				TargetKey:   "autonomous_mitigation",
				Kind:        "reviewed",
				Title:       "Mitigation confirmation timeout race",
				SkepticView: "Stale replay from revision A.",
			},
		},
	})
	require.NoError(t, err)
	replayFindings := savedSkepticFindings(t, cp, userCtx, cardR3.ChangeID, "")
	require.Len(t, replayFindings, 2)
	assert.EqualValues(t, "needs_decision", replayFindings[0].Kind)
	assert.False(t, replayFindings[0].StaleTarget)
	assert.Equal(t, cardR2.RequestRevision, replayFindings[0].ReviewedRevision)
	assert.Equal(t, "Current finding recorded against revision B.", replayFindings[0].SkepticView)
	assert.Equal(t, cardR1.RequestRevision, replayFindings[1].ReviewedRevision)
	assert.True(t, replayFindings[1].StaleTarget)

	// Namespace collision: Flow("intake", ...) and Service("intake", ...) share
	// bare key "intake". Revising ONLY Flow("intake") must still mark a late
	// finding from the prior revision targeting "intake" as StaleTarget=true!
	evalColl1 := baseStudioSystemEval()
	evalColl1.Decisions = nil
	evalColl1.Flows[0].Key = "intake"
	opColl1 := seedStudioRefreshOp(t, cp, studioOwner, "44444444444444444444444444444445", "coll-1", evalColl1)
	cardColl1, err := proposeWithBriefFixture(t, cp, guideCtx, "Verify Flow and Service bare-key fingerprint accumulation", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-target-collision",
		StoryRefreshOpID: &opColl1,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	evalColl2 := baseStudioSystemEval()
	evalColl2.Decisions = nil
	evalColl2.Flows[0].Key = "intake"
	evalColl2.Flows[0].Title = "Updated intake flow title without touching Service(intake)"
	opColl2 := seedStudioRefreshOp(t, cp, studioOwner, "55555555555555555555555555555556", "coll-2", evalColl2)
	cardColl2, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         cardColl1.ChangeID,
		RequestRevision:  cardColl1.RequestRevision,
		Prompt:           "Verify Flow and Service bare-key fingerprint accumulation",
		RevisionNote:     "Revised Flow(intake) only",
		StoryRefreshOpID: &opColl2,
		Analysis:         studioCP1RevisionAnalysis(cardColl1.Examples),
	}))
	require.NoError(t, err)

	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         cardColl2.ChangeID,
		ReviewedRevision: cardColl1.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{
			{
				TargetKey:   "intake",
				Kind:        "needs_decision",
				Title:       "Intake flow retry ambiguity",
				SkepticView: "Reviewed against Flow(intake) at R1 before R2 edited the flow.",
			},
		},
	})
	require.NoError(t, err)
	collFindings := savedSkepticFindings(t, cp, userCtx, cardColl2.ChangeID, "")
	require.Len(t, collFindings, 1)
	assert.True(t, collFindings[0].StaleTarget, "editing Flow(intake) must mark bare 'intake' finding stale even when Service(intake) is unchanged")

	// C4 relationship transport switch (HTTP -> gRPC on the same caller/target/op
	// and edge key) AND pure visual C4 relationships in ModelJSON must both mark
	// prior findings targeting the changed edge StaleTarget=true!
	edgeModelHTTP := `{"model":{"people":[{"id":"p1","key":"oncall","name":"On-Call","relationships":[{"id":"r_vis","key":"watch_ui","sourceId":"p1","destinationId":"c_in","description":"Views dashboard","technology":"HTTPS"}]}],"softwareSystems":[{"id":"s1","key":"platform","name":"Platform","containers":[{"id":"c_in","key":"intake","name":"Intake","serviceName":"intake"},{"id":"c_cmd","key":"commander","name":"Commander","serviceName":"commander","relationships":[{"id":"r_call","key":"read_intake","sourceId":"c_cmd","destinationId":"c_in","description":"Reads spans","technology":"HTTP","transport":"http","calls":["read_error_spans"]}]}]}]}}`
	edgeModelGRPC := `{"model":{"people":[{"id":"p1","key":"oncall","name":"On-Call","relationships":[{"id":"r_vis","key":"watch_ui","sourceId":"p1","destinationId":"c_in","description":"Views dashboard","technology":"WSS"}]}],"softwareSystems":[{"id":"s1","key":"platform","name":"Platform","containers":[{"id":"c_in","key":"intake","name":"Intake","serviceName":"intake"},{"id":"c_cmd","key":"commander","name":"Commander","serviceName":"commander","relationships":[{"id":"r_call","key":"read_intake","sourceId":"c_cmd","destinationId":"c_in","description":"Reads spans","technology":"gRPC","transport":"grpc","calls":["read_error_spans"]}]}]}]}}`

	evalEdge1 := baseStudioSystemEval()
	evalEdge1.Decisions = nil
	evalEdge1.ModelJSON = edgeModelHTTP
	evalEdge1.Bindings.EdgeKeys = map[string][]string{
		designeval.CallEdgeLookupKey("commander", "intake", "read_error_spans"): {"read_intake"},
	}
	evalEdge1.Structural.Calls[designeval.CallSnapKey("commander", "intake", "read_error_spans")] = designeval.CallSnap{
		HTTP: "fp-http-v1",
	}
	opEdge1 := seedStudioRefreshOp(t, cp, studioOwner, "66666666666666666666666666666668", "edge-http", evalEdge1)
	cardEdge1, err := proposeWithBriefFixture(t, cp, guideCtx, "Verify C4 edge transport and visual edge fingerprinting", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-edge-transport",
		StoryRefreshOpID: &opEdge1,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	// First check synthetic Bindings.EdgeKeys + Structural.Calls without ModelJSON (HTTP -> gRPC),
	// AND visual edge change in ModelJSON on a third revision.
	evalEdge2 := baseStudioSystemEval()
	evalEdge2.Decisions = nil
	evalEdge2.ModelJSON = edgeModelHTTP // identical ModelJSON except Structural.Calls switched HTTP->GRPC (synthetic probe case)
	evalEdge2.Bindings.EdgeKeys = map[string][]string{
		designeval.CallEdgeLookupKey("commander", "intake", "read_error_spans"): {"read_intake"},
	}
	evalEdge2.Structural.Calls[designeval.CallSnapKey("commander", "intake", "read_error_spans")] = designeval.CallSnap{
		GRPC: "fp-grpc-v1",
	}
	opEdge2 := seedStudioRefreshOp(t, cp, studioOwner, "77777777777777777777777777777779", "edge-grpc-snap", evalEdge2)
	cardEdge2, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         cardEdge1.ChangeID,
		RequestRevision:  cardEdge1.RequestRevision,
		Prompt:           "Verify C4 edge transport and visual edge fingerprinting",
		RevisionNote:     "Switched read_intake transport to gRPC",
		StoryRefreshOpID: &opEdge2,
		Analysis:         studioCP1RevisionAnalysis(cardEdge1.Examples),
	}))
	require.NoError(t, err)

	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         cardEdge2.ChangeID,
		ReviewedRevision: cardEdge1.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{
			{
				TargetKey:   "read_intake",
				Kind:        "needs_decision",
				Title:       "HTTP bearer header missing on read_intake",
				SkepticView: "HTTP call needs auth header.",
			},
			{
				TargetKey:   "watch_ui",
				Kind:        "needs_decision",
				Title:       "Browser session origin check on watch_ui",
				SkepticView: "Visual C4 edge untouched between R1 and R2.",
			},
		},
	})
	require.NoError(t, err)
	edgeFindings := savedSkepticFindings(t, cp, userCtx, cardEdge2.ChangeID, "")
	require.Len(t, edgeFindings, 2)
	assert.True(t, edgeFindings[0].StaleTarget, "switching HTTP->gRPC on read_intake must mark HTTP finding stale")
	assert.False(t, edgeFindings[1].StaleTarget, "untouched pure visual C4 edge watch_ui must carry forward active")

	// Now revise watch_ui's technology (HTTPS -> WSS) in ModelJSON on R3 -> marks watch_ui stale!
	evalEdge3 := baseStudioSystemEval()
	evalEdge3.Decisions = nil
	evalEdge3.ModelJSON = edgeModelGRPC
	evalEdge3.Bindings.EdgeKeys = evalEdge2.Bindings.EdgeKeys
	evalEdge3.Structural.Calls = maps.Clone(evalEdge2.Structural.Calls)
	opEdge3 := seedStudioRefreshOp(t, cp, studioOwner, "8888888888888888888888888888888a", "edge-vis-wss", evalEdge3)
	cardEdge3, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         cardEdge2.ChangeID,
		RequestRevision:  cardEdge2.RequestRevision,
		Prompt:           "Verify C4 edge transport and visual edge fingerprinting",
		RevisionNote:     "Updated watch_ui technology to WSS",
		StoryRefreshOpID: &opEdge3,
		Analysis:         studioCP1RevisionAnalysis(cardEdge2.Examples),
	}))
	require.NoError(t, err)
	require.Len(t, cardEdge3.SkepticFindings, 2)
	assert.True(t, cardEdge3.SkepticFindings[1].StaleTarget, "updating pure visual C4 edge watch_ui in ModelJSON must mark it stale")
}

// TestSkepticNotesHandOffToArchitect follows an unfinished review through
// saved notes, a retry, a copy-only revision, and linking a Decision.
func TestSkepticNotesHandOffToArchitect(t *testing.T) {
	t.Parallel()

	team := &teamServiceFixture{}
	cp := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: team},
	})
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	design := baseStudioSystemEval()
	op := seedStudioRefreshOp(
		t, cp, studioOwner, "11111111111111111111111111111101", "handoff-a", design,
	)
	card, err := proposeWithBriefFixture(t, cp, guide, "Receive incident alerts", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-review-handoff",
		StoryRefreshOpID: &op,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	waiting, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, waiting.Unread, 1)
	assert.Equal(t, "skeptic", waiting.Unread[0].Role)

	review := &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         card.ChangeID,
		ReviewedRevision: card.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{
			{
				TargetKey:   "webhook_arrives",
				Kind:        "needs_decision",
				Title:       "Repeated alerts",
				SkepticView: "An alert may arrive twice. How long should duplicates be ignored?",
			},
			{
				TargetKey:   "rollback_executed",
				Kind:        "needs_decision",
				Title:       "Old rollback requests",
				SkepticView: "An old request may arrive after a newer approval.",
			},
			{
				TargetKey:   "intake",
				Kind:        "reviewed",
				Title:       "Timeline access",
				SkepticView: "Reading the timeline does not change any incident.",
			},
		},
	}
	_, err = submitDesignReviewFixture(t, cp, skeptic, review)
	require.NoError(t, err)
	reviewedFindings := savedSkepticFindings(t, cp, skeptic, card.ChangeID, card.RequestRevision)
	require.Len(t, reviewedFindings, 3)
	savedReview := mustGetChange(t, cp, skeptic, card.ChangeID)
	reviewedStatus := derefStr(savedReview.SkepticStatus)
	owed, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, owed.SkepticHasWork)
	require.Len(t, owed.Unread, 2, "only unlinked blocking notes owe an Architect handoff")
	for _, notice := range owed.Unread {
		assert.Equal(t, "guide", notice.Role)
		assert.Equal(t, NoticeSkepticFollowup, notice.NoticeKind)
		assert.Equal(t, card.ChangeID, notice.ChangeID)
	}
	assert.NotEqual(t, owed.Unread[0].Generation, owed.Unread[1].Generation)

	_, err = submitDesignReviewFixture(t, cp, skeptic, review)
	require.NoError(t, err)
	replayed, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Equal(t, owed.Unread, replayed.Unread, "an exact replay has no new notice")

	copyCard, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		Prompt:          card.Prompt,
		RevisionNote:    "Clarify the text describing the alert.",
		Analysis:        studioCP1RevisionAnalysis(card.Examples),
	}))
	require.NoError(t, err)
	copied, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Equal(t, owed.Unread, copied.Unread, "copy edits carry the same review notes")

	linkedDesign := baseStudioSystemEval()
	linkedID := reviewedFindings[0].ID
	linkedDesign.Decisions = append(linkedDesign.Decisions, &genhighbay.StudioDecision{
		Key:                "duplicate_alert_window",
		FlowKey:            "auto_triage_and_rollback",
		Prompt:             "How long should repeated alerts be ignored?",
		AddressesFindingID: &linkedID,
		Options: []*genhighbay.StudioDecisionOption{
			{Label: "Ignore for five minutes", NoStructuralChange: true},
		},
	})
	linkOp := seedStudioRefreshOp(
		t, cp, studioOwner, "11111111111111111111111111111103", "handoff-c", linkedDesign,
	)
	linked, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID:         card.ChangeID,
		RequestRevision:  copyCard.RequestRevision,
		Prompt:           card.Prompt,
		RevisionNote:     "Ask how long to ignore repeated alerts.",
		StoryRefreshOpID: &linkOp,
		Analysis:         studioCP1RevisionAnalysis(card.Examples),
	}))
	require.NoError(t, err)
	assert.NotEqual(t, reviewedStatus, derefStr(linked.SkepticStatus))
	done, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, done.SkepticHasWork, "adding a new Decision owes another review")
	require.Len(t, done.Unread, 2, "the unlinked finding still needs the Architect")
	assert.Contains(t, owed.Unread, done.Unread[0], "the retained finding keeps its notice")
	require.Len(t, linked.SkepticFindings, 3)
	assert.Equal(t, "duplicate_alert_window", derefStr(linked.SkepticFindings[0].AddressedByDecisionKey))
	assert.Nil(t, linked.SkepticFindings[1].AddressedByDecisionKey)

	// The new Decision has its own assignment, even when the original
	// observation remains relevant.
	review.ReviewedRevision = linked.RequestRevision
	view := review.Findings[0].SkepticView
	review.Findings[0].SkepticView = "A different observation after the Decision was linked."
	_, err = submitDesignReviewFixture(t, cp, skeptic, review)
	require.ErrorContains(t, err, "does not name the assigned review")
	review.Findings[0].SkepticView = view
	repeated, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Equal(t, done.Unread, repeated.Unread, "the existing handoff stays in force")

	// A structural revision needs its own review. An earlier result cannot
	// hand off work for the current draft while that review is pending.
	nextDesign := baseStudioSystemEval()
	nextDesign.Structural.Containers["audit"] = designeval.ContainerSnap{
		Kind: "service", Fingerprint: "fp-audit",
	}
	nextDesign.Flows[0].Steps[0].Summary = "An upstream exchange delivers a signed alert"
	nextOp := seedStudioRefreshOp(
		t, cp, studioOwner, "11111111111111111111111111111104", "handoff-d", nextDesign,
	)
	next, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID:         linked.ChangeID,
		RequestRevision:  linked.RequestRevision,
		Prompt:           linked.Prompt,
		RevisionNote:     "Add signed alerts and their audit record.",
		StoryRefreshOpID: &nextOp,
		Analysis:         studioCP1RevisionAnalysis(linked.Examples),
	}))
	require.NoError(t, err)
	review.ReviewID = fixtureReviewID(t, cp, linked.ChangeID, linked.RequestRevision)
	review.Findings = []*genhighbay.ReportedSkepticFinding{{
		TargetKey:   "alert_ingestion",
		Kind:        "needs_decision",
		Title:       "Late correction",
		SkepticView: "A corrected alert can arrive after responders close the incident.",
	}}
	_, err = submitDesignReviewFixture(t, cp, skeptic, review)
	require.NoError(t, err)
	lateFindings := savedSkepticFindings(t, cp, skeptic, next.ChangeID, "")
	require.Len(t, lateFindings, 4)
	assert.False(t, lateFindings[3].StaleTarget, "the late note's target is unchanged")
	assert.Nil(t, lateFindings[3].AddressedByDecisionKey, "the note has no linked Decision")
	awaitingCurrent, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, awaitingCurrent.Unread, 3)
	assert.Equal(t, "skeptic", awaitingCurrent.Unread[2].Role)
	currentRecord := loadMetadataRecord(t, cp, next.ChangeID)
	assert.True(t, architectOwesCardWork([]storedChangeCard{currentRecord}), "attention and the Architect wake see the same saved follow-up")

	_, err = submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         next.ChangeID,
		ReviewedRevision: next.RequestRevision,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
	})
	require.NoError(t, err)
	assert.True(t, savedSkepticFindings(t, cp, skeptic, next.ChangeID, "")[0].StaleTarget)
	afterCurrent, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, afterCurrent.Unread, 2, "the prior unlinked note and the new late note still need the Architect")
	assert.Contains(t, afterCurrent.Unread, repeated.Unread[0])
	for _, notice := range afterCurrent.Unread {
		assert.Equal(t, "guide", notice.Role)
		assert.Equal(t, NoticeSkepticFollowup, notice.NoticeKind)
	}
}

// TestStudioUnfinishedDraftSkepticGateAndRefreshDiagnostics verifies that:
// (1) GetStoryRefresh returns eval_outcome and structured diagnostics for
// succeeded_with_diagnostics Studio evaluations; and
// (2) ProposeChange on a Studio draft with an unfinished flow and only exempt
// unfinished-flow diagnostics treats the draft as complete and requires Skeptic
// review before non-waived ConfirmIntent.
func TestStudioUnfinishedDraftSkepticGateAndRefreshDiagnostics(t *testing.T) {
	t.Parallel()

	var skepticEnsured bool
	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{
			SavedChoices: map[string]*genhighbay.SavedAgentChoice{
				"guide":   {Client: "claude", Program: "/bin/claude"},
				"skeptic": {Client: "codex", Program: "/bin/codex"},
			},
		},
		ensureSkeptic: func(context.Context) error {
			skepticEnsured = true
			return nil
		},
	}
	cp := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: team},
	})
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})

	escalateKey := "escalate"
	evalDraft := baseStudioSystemEval()
	evalDraft.Decisions = nil
	evalDraft.Flows = append(evalDraft.Flows, &genhighbay.StudioFlow{
		Key:      escalateKey,
		Title:    "Draft secondary escalation",
		Story:    "Incident triage",
		Complete: false,
		Steps:    []*genhighbay.StudioFlowStep{{Key: "draft_step", Kind: "trigger", Summary: "Draft", UsesTools: []string{}}},
	})
	evalDraft.Diagnostics = []*genhighbay.StudioDesignDiagnostic{
		{
			Code:      "unresolved_key",
			FlowKey:   &escalateKey,
			TargetKey: &escalateKey,
			Message:   `Step "draft_step" in flow "escalate" needs a declared Model Container.`,
		},
	}
	evalDraft.Outcome = designeval.OutcomeSucceededWithDiagnostics

	opID := seedStudioRefreshOp(t, cp, studioOwner, "99999999999999999999999999999999", "unfinished-exempt", evalDraft)

	refreshRes, err := cp.GetStoryRefresh(guideCtx)
	require.NoError(t, err)
	require.NotNil(t, refreshRes.EvalOutcome)
	assert.Equal(t, designeval.OutcomeSucceededWithDiagnostics, *refreshRes.EvalOutcome)
	require.Len(t, refreshRes.Diagnostics, 1)
	assert.Equal(t, "unresolved_key", refreshRes.Diagnostics[0].Code)

	card, err := proposeWithBriefFixture(t, cp, guideCtx, "Add incident triage with unfinished secondary escalation sketch", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-unfinished-exempt-skeptic",
		StoryRefreshOpID: &opID,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	assert.True(t, skepticEnsured, "complete Studio draft with only exempt unfinished-flow diagnostics must ensure Skeptic")
	require.NotNil(t, card.SkepticStatus)
	assert.Equal(t, skepticStatusRunning, *card.SkepticStatus)

	initialAssignments, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, initialAssignments.SkepticHasWork)
	require.Len(t, initialAssignments.Unread, 1, "running Skeptic review must emit an Unread generation so Chorus wakes an idle Skeptic")
	assert.Equal(t, "skeptic", initialAssignments.Unread[0].Role)
	firstGen := initialAssignments.Unread[0].Generation
	assert.NotEmpty(t, firstGen)

	_, err = confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		Answers:         map[string]string{},
		Examples:        card.Examples,
		WaiveSkeptic:    false,
	})
	require.ErrorContains(t, err, "still needs a Skeptic review")

	skepticCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "skeptic-1", Kind: CallerSkeptic})
	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         card.ChangeID,
		ReviewedRevision: card.RequestRevision,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
	})
	require.NoError(t, err)
	afterReview, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, afterReview.SkepticHasWork)
	assert.Empty(t, afterReview.Unread)

	copyRevised, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		Prompt:          card.Prompt,
		RevisionNote:    "Updated draft copy without structural or flow changes",
		Analysis:        studioCP1RevisionAnalysis(card.Examples),
	}))
	require.NoError(t, err)
	require.NotNil(t, copyRevised.SkepticStatus)
	assert.Equal(t, skepticStatusReviewed, *copyRevised.SkepticStatus, "copy-only revision must preserve reviewed Skeptic status without re-waking Skeptic")
	afterCopyRevise, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.False(t, afterCopyRevise.SkepticHasWork)
	assert.Empty(t, afterCopyRevise.Unread)

	evalDraftStructural := baseStudioSystemEval()
	evalDraftStructural.Decisions = nil
	evalDraftStructural.Structural.Containers["audit"] = designeval.ContainerSnap{
		Kind:        "service",
		Fingerprint: "fp-audit",
	}
	opID3 := seedStudioRefreshOp(t, cp, studioOwner, "99999999999999999999999999999997", "unfinished-exempt-structural", evalDraftStructural)
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         card.ChangeID,
		RequestRevision:  copyRevised.RequestRevision,
		Prompt:           card.Prompt,
		RevisionNote:     "Added internal audit gRPC container",
		StoryRefreshOpID: &opID3,
		Analysis:         studioCP1RevisionAnalysis(copyRevised.Examples),
	}))
	require.NoError(t, err)
	require.NotNil(t, revised.SkepticStatus)
	assert.Equal(t, skepticStatusRunning, *revised.SkepticStatus)
	afterRevise, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, afterRevise.SkepticHasWork)
	require.Len(t, afterRevise.Unread, 1)
	assert.Equal(t, "skeptic", afterRevise.Unread[0].Role)
	genA := afterRevise.Unread[0].Generation
	assert.NotEqual(t, firstGen, genA)

	// Proposing a second card B alongside running card A emits an independent
	// Unread generation for B without mutating A's generation, and reviewing B
	// leaves A's exact generation intact.
	opIDB := seedStudioRefreshOp(t, cp, studioOwner, "99999999999999999999999999999996", "second-card-b", evalDraft)
	cardB, err := proposeWithBriefFixture(t, cp, guideCtx, "Add parallel notification routing card", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-second-skeptic-card",
		StoryRefreshOpID: &opIDB,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	bothUnread, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, bothUnread.Unread, 2)
	gotGens := []string{bothUnread.Unread[0].Generation, bothUnread.Unread[1].Generation}
	assert.Contains(t, gotGens, genA)

	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         cardB.ChangeID,
		ReviewedRevision: cardB.RequestRevision,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
	})
	require.NoError(t, err)
	afterReviewB, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, afterReviewB.Unread, 1)
	assert.Equal(t, genA, afterReviewB.Unread[0].Generation)

	// Incomplete Studio card C (missing_service_doc) reports skeptic_status="did_not_run",
	// rejects early SubmitDesignReview, and triggers Skeptic once a doc-only ReviseChange
	// completes the draft without changing Structural or Flows.
	intakeKey := "intake"
	evalIncomplete := baseStudioSystemEval()
	evalIncomplete.Decisions = nil
	evalIncomplete.Diagnostics = []*genhighbay.StudioDesignDiagnostic{
		{
			Code:      "missing_service_doc",
			TargetKey: &intakeKey,
			Message:   `Service "intake" is missing docs/design/intake.md.`,
		},
	}
	evalIncomplete.Outcome = designeval.OutcomeSucceededWithDiagnostics
	opIDC1 := seedStudioRefreshOp(t, cp, studioOwner, "99999999999999999999999999999995", "incomplete-card-c1", evalIncomplete)
	cardC, err := proposeWithBriefFixture(t, cp, guideCtx, "Draft card missing service specification initially", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-incomplete-then-complete",
		StoryRefreshOpID: &opIDC1,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	require.NotNil(t, cardC.SkepticStatus)
	assert.Equal(t, skepticStatusDidNotRun, *cardC.SkepticStatus, "incomplete Studio draft must report did_not_run, not pending")
	snapC1, err := cp.GetStudioSnapshot(skepticCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &cardC.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, skepticStatusDidNotRun, snapC1.SkepticStatus)
	withIncompleteC, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, withIncompleteC.Unread, 1, "incomplete card C must not emit an Unread Skeptic generation")

	var svcErr *goa.ServiceError
	unassignedReview := genhighbay.ReviewID(newSkepticPass(1).ReviewID)
	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         cardC.ChangeID,
		ReviewedRevision: cardC.RequestRevision,
		ReviewID:         unassignedReview,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName(), "the incomplete draft had no assigned review")

	evalCompleteC := baseStudioSystemEval()
	evalCompleteC.Decisions = nil
	opIDC2 := seedStudioRefreshOp(t, cp, studioOwner, "99999999999999999999999999999994", "complete-card-c2", evalCompleteC)
	revisedC, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         cardC.ChangeID,
		RequestRevision:  cardC.RequestRevision,
		Prompt:           cardC.Prompt,
		RevisionNote:     "Added docs/design/intake.md without structural or flow changes",
		StoryRefreshOpID: &opIDC2,
		Analysis:         studioCP1RevisionAnalysis(cardC.Examples),
	}))
	require.NoError(t, err)
	require.NotNil(t, revisedC.SkepticStatus)
	assert.Equal(t, skepticStatusRunning, *revisedC.SkepticStatus, "completing a previously incomplete draft must trigger Skeptic review")
	withCompleteC, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, withCompleteC.Unread, 2, "completed card C must emit its own Unread Skeptic generation alongside A")

	// Submitting against C's earlier incomplete revision remains rejected even after C becomes complete.
	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         cardC.ChangeID,
		ReviewedRevision: cardC.RequestRevision,
		ReviewID:         fixtureReviewID(t, cp, cardC.ChangeID, revisedC.RequestRevision),
		Findings:         []*genhighbay.ReportedSkepticFinding{},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName(), "the new review does not cover the earlier incomplete draft")

	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         cardC.ChangeID,
		ReviewedRevision: revisedC.RequestRevision,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
	})
	require.NoError(t, err)
	savedC2 := mustGetChange(t, cp, skepticCtx, cardC.ChangeID)
	assert.Equal(t, skepticStatusReviewed, derefStr(savedC2.SkepticStatus))

	// Pre-fix saved card upgrade: loading an incomplete card persisted on disk with
	// skeptic_status="pending" and revision_targets populated normalizes model-visible
	// status to did_not_run and rejects SubmitDesignReview.
	opLegacy := seedStudioRefreshOp(t, cp, studioOwner, "99999999999999999999999999999993", "legacy-saved-incomplete", evalIncomplete)
	legacyCard, err := proposeWithBriefFixture(t, cp, guideCtx, "Simulate pre-fix saved incomplete card", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-legacy-saved-pending",
		StoryRefreshOpID: &opLegacy,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	cp.mu.Lock()
	legacyRec, ok, err := cp.cards.load(legacyCard.ChangeID)
	require.NoError(t, err)
	require.True(t, ok)
	pending := skepticStatusPending
	legacyRec.skepticStatus = pending
	legacyRec.card.SkepticStatus = &pending
	legacyRec.revisionTargets = map[string]map[string]string{
		legacyCard.RequestRevision: allTargetFingerprints(evalIncomplete),
	}
	require.NoError(t, cp.cards.save(legacyRec))
	cp.mu.Unlock()

	loadedLegacy := mustGetChange(t, cp, skepticCtx, legacyCard.ChangeID)
	require.NotNil(t, loadedLegacy.SkepticStatus)
	assert.Equal(t, skepticStatusDidNotRun, *loadedLegacy.SkepticStatus)
	snapLegacy, err := cp.GetStudioSnapshot(skepticCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &legacyCard.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, skepticStatusDidNotRun, snapLegacy.SkepticStatus)
	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         legacyCard.ChangeID,
		ReviewedRevision: legacyCard.RequestRevision,
		ReviewID:         unassignedReview,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName(), "the saved targets do not prove an assignment")

	// Confirmed card A + pre-fix saved incomplete proposal B -> docs-only ReviseChange C:
	// late submission of B must be rejected while valid late submission of A still succeeds.
	// A broken document reference makes B incomplete even when its service contracts
	// match A's. Missing specifications for unchanged services are out of scope.
	opPropA := seedStudioRefreshOp(t, cp, studioOwner, "99999999999999999999999999999990", "prop-confirmed-a", evalCompleteC)
	propCardA, err := proposeWithBriefFixture(t, cp, guideCtx, "Verify saved incomplete proposal target cleanup", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-legacy-saved-proposal",
		StoryRefreshOpID: &opPropA,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         propCardA.ChangeID,
		ReviewedRevision: propCardA.RequestRevision,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
	})
	require.NoError(t, err)
	confirmedPropA, err := cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        propCardA.ChangeID,
		RequestRevision: propCardA.RequestRevision,
		Answers:         map[string]string{},
		Examples:        propCardA.Examples,
	})
	require.NoError(t, err)
	evalWithUnrelatedSpec := baseStudioSystemEval()
	evalWithUnrelatedSpec.Decisions = nil
	evalWithUnrelatedSpec.Outcome = designeval.OutcomeSucceededWithDiagnostics
	evalWithUnrelatedSpec.Diagnostics = []*genhighbay.StudioDesignDiagnostic{{
		Code:      "missing_service_doc",
		TargetKey: new("commander"),
		Message:   `Service "commander" is missing docs/design/commander.md.`,
	}}
	opPropASpec := seedStudioAuthoredRefreshOp(t, cp, studioOwner, "99999999999999999999999999999987",
		"prop-confirmed-a-specification", evalWithUnrelatedSpec, map[string]string{
			"design/stories/incidents.go": "package stories // prop-confirmed-a\n",
			"docs/design/intake.md":       "# Alert intake\n\n@service:intake receives webhook alerts.\n",
		})
	amendedPropA, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID: confirmedPropA.ChangeID, RequestRevision: confirmedPropA.RequestRevision, Prompt: confirmedPropA.Prompt,
		RevisionNote: "Document the alert intake contract.", StoryRefreshOpID: &opPropASpec,
		Analysis: studioCP1RevisionAnalysis(confirmedPropA.Examples),
	}))
	require.NoError(t, err)
	require.NotNil(t, amendedPropA.ProposedRevision)
	assert.Equal(t, skepticStatusRunning, derefStr(amendedPropA.ProposedRevision.SkepticStatus))
	amendmentReview := &genhighbay.SubmitDesignReviewPayload{
		ChangeID: amendedPropA.ChangeID, ReviewedRevision: amendedPropA.ProposedRevision.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}
	_, err = submitDesignReviewFixture(t, cp, skepticCtx, amendmentReview)
	require.NoError(t, err)
	confirmedPropA, err = cp.ConfirmIntent(userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID: confirmedPropA.ChangeID, RequestRevision: amendedPropA.ProposedRevision.RequestRevision,
		Examples: amendedPropA.ProposedRevision.Examples,
	})
	require.NoError(t, err)
	confirmedRecord := loadMetadataRecord(t, cp, confirmedPropA.ChangeID)
	require.Equal(t, evalWithUnrelatedSpec.Diagnostics, confirmedRecord.systemEval.Diagnostics)
	evalBrokenReference := baseStudioSystemEval()
	evalBrokenReference.Decisions = nil
	evalBrokenReference.Outcome = designeval.OutcomeSucceededWithDiagnostics
	evalBrokenReference.Diagnostics = []*genhighbay.StudioDesignDiagnostic{
		{
			Code:      "missing_doc_anchor",
			File:      new("docs/design/index.md"),
			Line:      new(3),
			TargetKey: new("@service:notifications"),
			Message:   "docs/design/index.md:3 references @service:notifications, which is not declared in the evaluated design",
		},
	}
	opPropB := seedStudioRefreshOp(t, cp, studioOwner, "99999999999999999999999999999989", "prop-incomplete-b", evalBrokenReference)
	withPropB, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         confirmedPropA.ChangeID,
		RequestRevision:  confirmedPropA.RequestRevision,
		Prompt:           confirmedPropA.Prompt,
		RevisionNote:     "Incomplete Day-2 proposal B",
		StoryRefreshOpID: &opPropB,
		Analysis:         studioCP1RevisionAnalysis(confirmedPropA.Examples),
	}))
	require.NoError(t, err)
	require.NotNil(t, withPropB.ProposedRevision)
	require.Equal(t, skepticStatusDidNotRun, derefStr(withPropB.ProposedRevision.SkepticStatus))
	revPropB := withPropB.ProposedRevision.RequestRevision

	cp.mu.Lock()
	propRec, ok, err := cp.cards.load(confirmedPropA.ChangeID)
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, propRec.proposed)
	propRec.proposed.skepticStatus = pending
	propRec.proposed.card.SkepticStatus = &pending
	propRec.revisionTargets[revPropB] = allTargetFingerprints(evalBrokenReference)
	require.NoError(t, cp.cards.save(propRec))
	cp.mu.Unlock()

	opPropC := seedStudioRefreshOp(t, cp, studioOwner, "99999999999999999999999999999988", "prop-complete-c", evalCompleteC)
	withPropC, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         confirmedPropA.ChangeID,
		RequestRevision:  revPropB,
		Prompt:           confirmedPropA.Prompt,
		RevisionNote:     "Completed Day-2 proposal C with docs fix",
		StoryRefreshOpID: &opPropC,
		Analysis:         studioCP1RevisionAnalysis(confirmedPropA.Examples),
	}))
	require.NoError(t, err)
	require.NotNil(t, withPropC.ProposedRevision)
	assert.Equal(t, skepticStatusRunning, derefStr(withPropC.ProposedRevision.SkepticStatus))

	_, err = submitDesignReviewFixture(t, cp, skepticCtx, &genhighbay.SubmitDesignReviewPayload{
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
		ChangeID:         confirmedPropA.ChangeID,
		ReviewedRevision: revPropB,
		ReviewID:         unassignedReview,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName(), "the replaced incomplete proposal had no assigned review")

	_, err = cp.SubmitDesignReview(skepticCtx, amendmentReview)
	require.NoError(t, err)
	cp.mu.RLock()
	recA, foundA, loadErr := cp.cards.load(confirmedPropA.ChangeID)
	proposedStatus := ""
	if recA.proposed != nil {
		proposedStatus = recA.proposed.skepticStatus
	}
	cp.mu.RUnlock()
	require.NoError(t, loadErr)
	require.True(t, foundA)
	assert.Equal(t, skepticStatusRunning, proposedStatus, "valid late review of confirmed A succeeds without marking C reviewed")

	// Complete card whose initial Skeptic launch failed (did_not_run) preserves
	// did_not_run across copy-only revisions even if EnsureSkeptic later succeeds.
	failLaunch := true
	teamFail := &teamServiceFixture{
		ensureSkeptic: func(context.Context) error {
			if failLaunch {
				return errors.New("agent unavailable")
			}
			return nil
		},
	}
	cpDidNotRun := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: teamFail},
	})
	opDNR1 := seedStudioRefreshOp(t, cpDidNotRun, studioOwner, "99999999999999999999999999999992", "dnr-v1", evalCompleteC)
	cardDNR1, err := proposeWithBriefFixture(t, cpDidNotRun, guideCtx, "Preserve did_not_run across copy-only revisions", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-complete-did-not-run-copy",
		StoryRefreshOpID: &opDNR1,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	require.NotNil(t, cardDNR1.SkepticStatus)
	assert.Equal(t, skepticStatusDidNotRun, *cardDNR1.SkepticStatus)
	failLaunch = false
	cardDNR2, err := testchange.OpenedDesignCard(cpDidNotRun.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:        cardDNR1.ChangeID,
		RequestRevision: cardDNR1.RequestRevision,
		Prompt:          cardDNR1.Prompt,
		RevisionNote:    "Copy-only edit after initial did_not_run",
		Analysis:        studioCP1RevisionAnalysis(cardDNR1.Examples),
	}))
	require.NoError(t, err)
	require.NotNil(t, cardDNR2.SkepticStatus)
	assert.Equal(t, skepticStatusDidNotRun, *cardDNR2.SkepticStatus, "copy-only revision on a complete did_not_run card must preserve did_not_run")
}

// TestStudioAnswerDecisionsBatchAtomicity proves answer_decisions validates the
// entire batch before mutating the Change Card, rejects duplicates and stale
// revisions without partial writes, and records immediate + queued choices in
// one save with a single Design update ready for the Architect.
func TestStudioAnswerDecisionsBatchAtomicity(t *testing.T) {
	t.Parallel()

	team := &teamServiceFixture{}
	cp := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: studioOwner, Service: team},
	})
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})
	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})

	evaluation := baseStudioSystemEval()
	evaluation.Decisions = append(evaluation.Decisions, &genhighbay.StudioDecision{
		Key: "notice_location", FlowKey: evaluation.Flows[0].Key, Prompt: "Where should the notices appear?",
		Options: []*genhighbay.StudioDecisionOption{{Label: "Keep notices in the ledger", Draft: true}},
	})
	op1 := seedStudioRefreshOp(t, cp, studioOwner, "21111111111111111111111111111111", "batch-v1", evaluation)
	card, err := proposeWithBriefFixture(t, cp, guideCtx, "Batch decision commit verification", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-batch-decisions",
		StoryRefreshOpID: &op1,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	readyUpdates := func() map[ArchitectTask]struct{} {
		work, err := cp.assignmentGenerations(t.Context())
		require.NoError(t, err)
		pending := make(map[ArchitectTask]struct{})
		for _, generation := range work.Unread {
			if generation.ArchitectTask != nil {
				pending[*generation.ArchitectTask] = struct{}{}
			}
		}
		return pending
	}
	assert.Empty(t, readyUpdates())

	// 1. Duplicate decision_key is rejected without writing anything.
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{
			{
				DecisionKey: "keep_sse_timeline",
				Answer:      genhighbay.NewDecisionChoiceSelectedOption("Stream timeline over HTTP SSE"),
			},
			{
				DecisionKey: "keep_sse_timeline",
				Answer:      genhighbay.NewDecisionChoiceSelectedOption("Stream timeline over HTTP SSE"),
			},
		},
	})
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "unprocessable", svcErr.GoaErrorName())

	// 2. Unknown second decision leaves the valid first decision unpersisted.
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{
			{
				DecisionKey: "keep_sse_timeline",
				Answer:      genhighbay.NewDecisionChoiceSelectedOption("Stream timeline over HTTP SSE"),
			},
			{
				DecisionKey: "missing_decision",
				Answer:      genhighbay.NewDecisionChoiceCustomAnswer("anything"),
			},
		},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "not_found", svcErr.GoaErrorName())

	unchangedSnap, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &card.ChangeID, RequestRevision: &card.RequestRevision,
	})
	require.NoError(t, err)
	assert.Empty(t, unchangedSnap.DecisionAnswers, "failed batch must not persist the earlier valid submission")
	assert.Empty(t, readyUpdates(), "failed batch must not give the Architect an update to take")

	// 3. Stale revision is rejected with conflict.
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: "rev-stale",
		Answers: []*genhighbay.DecisionSubmission{
			{
				DecisionKey: "keep_sse_timeline",
				Answer:      genhighbay.NewDecisionChoiceSelectedOption("Stream timeline over HTTP SSE"),
			},
		},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "conflict", svcErr.GoaErrorName())

	// 4. Valid batch commits immediate + queued decisions in one update.
	_, err = cp.AnswerDecisions(userCtx, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{
			{
				DecisionKey: "keep_sse_timeline",
				Answer:      genhighbay.NewDecisionChoiceSelectedOption("Stream timeline over HTTP SSE"),
			},
			{
				DecisionKey: "rollback_gate",
				Answer:      genhighbay.NewDecisionChoiceSelectedOption("Record confirmed rollbacks in audit_sink"),
			},
			{
				DecisionKey: "notice_location",
				Answer:      genhighbay.NewDecisionChoiceSelectedOption("Keep notices in the ledger"),
			},
		},
	})
	require.NoError(t, err)
	snap := readDecisionSnapshot(t, cp, userCtx, card.ChangeID, card.RequestRevision)
	ansSSE := findAnswerByKey(snap.DecisionAnswers, "keep_sse_timeline")
	require.NotNil(t, ansSSE)
	assert.Equal(t, decisionStatusConfirmed, ansSSE.Status)
	ansRollback := findAnswerByKey(snap.DecisionAnswers, "rollback_gate")
	require.NotNil(t, ansRollback)
	assert.Equal(t, decisionStatusPendingArchitect, ansRollback.Status)
	updatedCard := mustGetChange(t, cp, userCtx, card.ChangeID)
	require.Len(t, updatedCard.DesignUpdates.Items, 1)
	assert.Equal(t, "answer", updatedCard.DesignUpdates.Items[0].Source)
	assert.Equal(t, map[ArchitectTask]struct{}{{
		Kind: ArchitectDesignUpdate, ChangeID: card.ChangeID, UpdateID: updatedCard.DesignUpdates.Items[0].UpdateID,
	}: {}}, readyUpdates())

	beforeTake, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assignment, err := cp.TakeDesignUpdate(guideCtx, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	applying, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	afterTake, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, afterTake.Opened, 1, "taking the update leaves the Architect responsible for it")
	pendingIndex := slices.IndexFunc(beforeTake.Unread, func(generation AssignmentGeneration) bool {
		return generation.ArchitectTask != nil
	})
	require.NotEqual(t, -1, pendingIndex)
	assert.Equal(t, beforeTake.Unread[pendingIndex].Generation, afterTake.Opened[0].Generation)
	_, err = cp.ReportDesignUpdateAttention(guideCtx, &genhighbay.ReportDesignUpdateAttentionPayload{
		ChangeID: card.ChangeID, UpdateID: applying.UpdateID, RequestRevision: applying.RequestRevision,
		Attention: genhighbay.NewReportedDesignUpdateObstacleCannotApply(
			&genhighbay.ReportedDesignUpdateObstacleBranchCannotApply{Reason: "The rollout condition needs a reply."},
		),
	})
	require.NoError(t, err)
	held, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Empty(t, held.Opened, "requiring the person's response ends reminder eligibility")

	// Each new answer returns the held update to the Architect as new work.
	// Taking it keeps that identity; returning it again replaces it.
	generations := []string{beforeTake.Unread[pendingIndex].Generation}
	priorAnswer := genhighbay.AcceptedDecisionAnswer{
		SeenRevision: card.RequestRevision,
		Choice:       genhighbay.NewAcceptedDecisionChoiceSelectedOption("Record confirmed rollbacks in audit_sink"),
	}
	for _, option := range []genhighbay.DecisionChoiceBranchSelectedOption{
		"Two-person hardware key quorum", "Record confirmed rollbacks in audit_sink",
	} {
		_, err = cp.ChangeDesignAnswer(userCtx, &genhighbay.ChangeDesignAnswerPayload{
			ChangeID: card.ChangeID, UpdateID: applying.UpdateID, RequestRevision: card.RequestRevision,
			PreviousAnswer: &priorAnswer,
			Answer: &genhighbay.DecisionSubmission{
				DecisionKey: "rollback_gate", Answer: genhighbay.NewDecisionChoiceSelectedOption(option),
			},
		})
		require.NoError(t, err)
		priorAnswer.Choice = genhighbay.NewAcceptedDecisionChoiceSelectedOption(
			genhighbay.AcceptedDecisionChoiceBranchSelectedOption(option),
		)
		returned, err := cp.assignmentGenerations(t.Context())
		require.NoError(t, err)
		index := slices.IndexFunc(returned.Unread, func(generation AssignmentGeneration) bool {
			return generation.ArchitectTask != nil
		})
		require.NotEqual(t, -1, index)
		assert.NotContains(t, generations, returned.Unread[index].Generation, "a returned update is a new notice")
		generations = append(generations, returned.Unread[index].Generation)
		assignment, err = cp.TakeDesignUpdate(guideCtx, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
		require.NoError(t, err)
		applying, ok = assignment.Work.AsApplying()
		require.True(t, ok)
		retaken, err := cp.assignmentGenerations(t.Context())
		require.NoError(t, err)
		require.Len(t, retaken.Opened, 1)
		assert.Equal(t, returned.Unread[index].Generation, retaken.Opened[0].Generation)
		_, err = cp.ReportDesignUpdateAttention(guideCtx, &genhighbay.ReportDesignUpdateAttentionPayload{
			ChangeID: card.ChangeID, UpdateID: applying.UpdateID, RequestRevision: applying.RequestRevision,
			Attention: genhighbay.NewReportedDesignUpdateObstacleCannotApply(
				&genhighbay.ReportedDesignUpdateObstacleBranchCannotApply{Reason: "The rollout condition needs a reply."},
			),
		})
		require.NoError(t, err)
	}

	// The person's correction resumes an Architect-reported block even after
	// another proposal becomes current. Other choices retain their own revision.
	op2 := seedStudioRefreshOp(t, cp, studioOwner, "21111111111111111111111111111112", "batch-v2", evaluation)
	current, err := testchange.OpenedDesignCard(cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Refresh the rollout review.", StoryRefreshOpID: &op2,
		Analysis: studioCP1RevisionAnalysis(card.Examples),
	}))
	require.NoError(t, err)
	require.NotEqual(t, card.RequestRevision, current.RequestRevision)
	corrected, err := cp.ChangeDesignAnswer(userCtx, &genhighbay.ChangeDesignAnswerPayload{
		ChangeID: card.ChangeID, UpdateID: applying.UpdateID, RequestRevision: current.RequestRevision,
		PreviousAnswer: &priorAnswer,
		Answer: &genhighbay.DecisionSubmission{
			DecisionKey: "rollback_gate",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Two-person hardware key quorum"),
		},
	})
	require.NoError(t, err)
	assert.Equal(t, applying.UpdateID, corrected.UpdateID)
	assert.Equal(t, genhighbay.DesignUpdateStateKindPending, corrected.Status.Kind())
	choices, ok := corrected.Input.AsAnswer()
	require.True(t, ok)
	require.Len(t, choices.Choices, 2)
	assert.Equal(t, current.RequestRevision, choices.Choices[0].SeenRevision)
	assert.Equal(t, "notice_location", choices.Choices[1].DecisionKey)
	assert.Equal(t, "Keep notices in the ledger", choices.Choices[1].Answer)
	assert.Equal(t, card.RequestRevision, choices.Choices[1].SeenRevision)
}

// TestStudioProposalAndRevisionRejectAnalysisAmbiguities proves the documented
// "Studio owns open choices" rule is enforced at both propose_change and
// revise_change ingress so evaluated Studio proposals never mix card-level
// ambiguities with Story Decisions.
func TestStudioProposalAndRevisionRejectAnalysisAmbiguities(t *testing.T) {
	t.Parallel()

	cp := pageControlPlane(t, Options{})
	guideCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "guide-1", Kind: CallerGuide})

	op1 := seedStudioRefreshOp(t, cp, studioOwner, "31111111111111111111111111111111", "studio-ambig-v1", baseStudioSystemEval())
	badPropose := studioCP1Analysis()
	badPropose.Ambiguities = []*genhighbay.CP1AnalysisAmbiguity{
		{Question: "Should retries also email ops?", Options: []string{"Yes", "No"}},
	}
	_, err := proposeWithBriefFixture(t, cp, guideCtx, "Studio ambiguity exclusion check", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-studio-no-ambig",
		StoryRefreshOpID: &op1,
		Analysis:         badPropose,
	})
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "unprocessable", svcErr.GoaErrorName())
	assert.Contains(t, err.Error(), "ambiguities: in a system design")

	// Proposing with [] ambiguities succeeds, then revising with non-empty ambiguities fails.
	card, err := testchange.OpenedDesignCard(cp.ProposeChange(guideCtx, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-studio-no-ambig",
		StoryRefreshOpID: &op1,
		Analysis:         studioCP1Analysis(),
	}))
	require.NoError(t, err)

	op2 := seedStudioRefreshOp(t, cp, studioOwner, "32222222222222222222222222222222", "studio-ambig-v2", baseStudioSystemEval())
	_, err = cp.ReviseChange(guideCtx, &genhighbay.ReviseChangePayload{
		ChangeID:         card.ChangeID,
		RequestRevision:  card.RequestRevision,
		Prompt:           card.Prompt,
		RevisionNote:     "Attempt to add card ambiguity on Studio design",
		StoryRefreshOpID: &op2,
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary: "Revised summary",
			QuestionEdits: []*genhighbay.AmbiguityEdit{
				addQuestionEdit(&genhighbay.CP1AnalysisAmbiguity{Question: "Should retries also email ops?", Options: []string{"Yes", "No"}}),
			},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{},
			PreservedBehaviors: []string{},
		},
	})
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "unprocessable", svcErr.GoaErrorName())
	assert.Contains(t, err.Error(), "question_edits: in a system design")
}
