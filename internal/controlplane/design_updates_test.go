// This file exercises Design updates through the store, Architect and document reads.
package controlplane

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDesignUpdatesKeepOrderedEditsAcrossRestart saves two related browser
// edits and an outside edit while the Architect holds the first assignment.
// It reopens the server, resolves an overlap, and reads the earlier designs.
func TestDesignUpdatesKeepOrderedEditsAcrossRestart(t *testing.T) {
	const document = "docs/design/notes.md"
	const original = "# Order notes\n\nTimeout 5 minutes.\n\nRetry once.\n\nThe owner keeps receipts.\n"
	var options Options
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.CheckHelper = nil
		options = *opts
	})
	files, evaluation, dependencies, module := studioTwoServiceDesign(t)
	_, files["go.sum"] = studioManifests(t)
	files[document] = original
	agreed := confirmStudioChange(t, cp, "edit-orders", productionBuildGit(t, repo, "rev-parse", "HEAD"), files, module, dependencies, evaluation)
	user := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	require.NotEmpty(t, agreed.RequestRevision)
	readChange := &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID}
	initial, err := cp.GetChange(user, readChange)
	require.NoError(t, err)
	require.Equal(t, &genhighbay.DesignUpdates{Items: []*genhighbay.DesignUpdate{}}, initial.DesignUpdates)
	guideCard, err := cp.GetChange(guide, readChange)
	require.NoError(t, err)
	require.Nil(t, guideCard.DesignUpdates)
	opener, err := cp.OpenDesignDocument(user, &genhighbay.OpenDesignDocumentPayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Path: document,
	})
	require.NoError(t, err)
	assert.False(t, strings.HasPrefix(opener.EditablePath, repo+string(filepath.Separator)))
	firstText := strings.Replace(original, "5 minutes", "10 minutes", 1)
	firstRequest := &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: agreed.ChangeID, Base: opener.Base, Path: document, Markdown: firstText, IdempotencyKey: "first-save",
	}
	first, err := cp.SubmitDesignUpdate(user, firstRequest)
	require.NoError(t, err)
	work, err := cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{Kind: ArchitectDesignUpdate, ChangeID: agreed.ChangeID, UpdateID: first.UpdateID}, work)
	brief, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Track the next shipment."})
	require.NoError(t, err)
	work, err = cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{Kind: ArchitectBrief, ChangeID: brief.ChangeID}, work)
	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	working, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	require.Equal(t, first.UpdateID, working.UpdateID)
	assert.Equal(t, agreed.RequestRevision, working.RequestRevision)
	assert.Equal(t, designUpdateAssignedRefresh, working.ApplyWith)
	_, err = cp.CancelDesignUpdate(user, &genhighbay.CancelDesignUpdatePayload{
		ChangeID: agreed.ChangeID, UpdateID: first.UpdateID,
	})
	require.ErrorContains(t, err, "only a Design update waiting to proceed can be cancelled")
	work, err = cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Equal(t, ArchitectTask{}, work, "the opened brief and taken edit are no longer opening tasks")
	secondText := strings.ReplaceAll(strings.Replace(firstText, "10 minutes", "15 minutes", 1), "Retry once", "Retry twice")
	secondRequest := &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: agreed.ChangeID, Path: document, Markdown: secondText, IdempotencyKey: "second-save",
		Base: &genhighbay.DesignTextOrigin{From: genhighbay.NewDesignTextSourceUpdate(&genhighbay.DesignTextSourceBranchUpdate{UpdateID: first.UpdateID})},
	}
	second, err := cp.SubmitDesignUpdate(user, secondRequest)
	require.NoError(t, err)
	latestCopy, err := cp.OpenDesignDocument(user, &genhighbay.OpenDesignDocumentPayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Path: document,
	})
	require.NoError(t, err)
	require.NotEqual(t, opener.EditablePath, latestCopy.EditablePath, "a later accepted base needs its own editor file")
	fresh, err := os.ReadFile(latestCopy.EditablePath)
	require.NoError(t, err)
	assert.Equal(t, secondText, string(fresh))
	baseUpdate, ok := latestCopy.Base.From.AsUpdate()
	require.True(t, ok)
	assert.Equal(t, second.UpdateID, baseUpdate.UpdateID)
	outside := strings.ReplaceAll(strings.Replace(original, "5 minutes", "20 minutes", 1), "keeps receipts", "keeps invoices")
	require.NoError(t, cp.Close())
	require.NoError(t, os.WriteFile(opener.EditablePath, []byte(outside), 0o600))
	reopened, err := newControlPlaneFixture(options)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	var third *genhighbay.DesignUpdate
	require.Eventually(t, func() bool {
		card, err := reopened.GetChange(user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
		if err != nil || card.DesignUpdates == nil || len(card.DesignUpdates.Items) != 3 {
			return false
		}
		third = card.DesignUpdates.Items[2]
		return true
	}, 5*time.Second, 25*time.Millisecond)
	assert.Equal(t, "outside_file", third.Source)
	retry, err := reopened.SubmitDesignUpdate(user, secondRequest)
	require.NoError(t, err)
	assert.Equal(t, second.UpdateID, retry.UpdateID)
	assignment, err = reopened.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	working, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	require.Equal(t, first.UpdateID, working.UpdateID)
	appliedFirst := applyAssignedDesignFixture(t, reopened, agreed, working)
	_, err = reopened.CancelDesignUpdate(user, &genhighbay.CancelDesignUpdatePayload{
		ChangeID: agreed.ChangeID, UpdateID: first.UpdateID,
	})
	require.ErrorContains(t, err, "only a Design update waiting to proceed can be cancelled")
	assert.Equal(t, firstText, readDesignUpdateDocument(t, reopened, agreed.ChangeID, appliedFirst.RequestRevision, document))
	assert.NoDirExists(t, working.InputDirectory)
	proposal, err := reopened.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &agreed.ChangeID, RequestRevision: &appliedFirst.RequestRevision,
	})
	require.NoError(t, err)
	require.NotNil(t, proposal.Agreement)
	assert.Equal(t, "blocked", proposal.Agreement.State)
	require.NotEmpty(t, proposal.Agreement.Blockers)
	blocker := proposal.Agreement.Blockers[0]
	assert.Equal(t, "pending_design_updates", blocker.Kind)
	assert.Equal(t, &second.UpdateID, blocker.TargetKey)
	_, err = reopened.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: agreed.ChangeID, RequestRevision: appliedFirst.RequestRevision,
		Answers: map[string]string{}, Examples: agreed.Examples,
	})
	require.ErrorContains(t, err, blocker.Message)
	assignment, err = reopened.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	working, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	require.Equal(t, second.UpdateID, working.UpdateID)
	appliedSecond := applyAssignedDesignFixture(t, reopened, agreed, working)
	assert.Equal(t, secondText, readDesignUpdateDocument(t, reopened, agreed.ChangeID, appliedSecond.RequestRevision, document))
	assignment, err = reopened.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	waiting, ok := assignment.Work.AsWaiting()
	require.True(t, ok)
	require.Equal(t, third.UpdateID, waiting.UpdateID)
	workspace, err := reopened.GetWorkspace(user)
	require.NoError(t, err)
	assert.Contains(t, waitingDesignUpdateIDs(workspace.Waiting), third.UpdateID)
	assert.False(t, slices.ContainsFunc(workspace.Waiting, func(item *genhighbay.WorkspaceAttention) bool {
		proposal, ok := item.Request.AsProposal()
		return ok && proposal.ChangeID == agreed.ChangeID
	}))
	_, err = reopened.ResolveDesignUpdate(user, &genhighbay.ResolveDesignUpdatePayload{
		ChangeID: agreed.ChangeID, UpdateID: third.UpdateID,
		RequestRevision: appliedSecond.RequestRevision, Resolution: "proceed",
	})
	require.NoError(t, err)
	assignment, err = reopened.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	working, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	result, err := os.ReadFile(filepath.Join(working.InputDirectory, document))
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(outside, "Retry once", "Retry twice", 1), string(result))
	appliedThird := applyAssignedDesignFixture(t, reopened, agreed, working)
	updated, err := reopened.GetChange(user, readChange)
	require.NoError(t, err)
	applied, ok := updated.DesignUpdates.Items[2].Status.AsApplied()
	require.True(t, ok)
	assert.Equal(t, appliedThird.RequestRevision, applied.RequestRevision)
	assert.False(t, applied.Reworded)
	assert.False(t, slices.ContainsFunc(applied.Changes, func(change *genhighbay.StudioChange) bool {
		return change.Kind == "doc" && change.Key == document
	}))
	editable, err := os.ReadFile(opener.EditablePath)
	require.NoError(t, err)
	assert.Equal(t, outside, string(editable))
	assert.Equal(t, original, readDesignUpdateDocument(t, reopened, agreed.ChangeID, agreed.RequestRevision, document))
	assert.Equal(t, firstText, readDesignUpdateDocument(t, reopened, agreed.ChangeID, appliedFirst.RequestRevision, document))
}

// TestDesignUpdatesHoldRestoreAfterInterveningEdit checks that a queued
// restore cannot erase an edit the owner had not reviewed when requesting it.
func TestDesignUpdatesHoldRestoreAfterInterveningEdit(t *testing.T) {
	const path = "docs/design/notes.md"
	const initial = "# Order notes\n\nKeep receipts for five days.\n"
	const original = "# Order notes\n\nKeep receipts for seven days.\n"
	const reviewed = "# Order notes\n\nKeep receipts for fourteen days.\n"
	const newer = "# Order notes\n\nKeep receipts for thirty days.\n"
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.CheckHelper = nil
	})
	files, evaluation, dependencies, module := studioTwoServiceDesign(t)
	_, files["go.sum"] = studioManifests(t)
	files[path] = initial
	agreed := confirmStudioChange(t, cp, "restore-order-notes",
		productionBuildGit(t, repo, "rev-parse", "HEAD"), files, module, dependencies, evaluation)
	user := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	take := &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID}
	assignEdit := func(base, text, key string) *genhighbay.DesignUpdateWorkBranchApplying {
		t.Helper()
		update, err := cp.SubmitDesignUpdate(user, &genhighbay.SubmitDesignUpdatePayload{
			ChangeID: agreed.ChangeID, Base: designRevisionBase(base), Path: path,
			Markdown: text, IdempotencyKey: key,
		})
		require.NoError(t, err)
		assignment, err := cp.TakeDesignUpdate(guide, take)
		require.NoError(t, err)
		work, ok := assignment.Work.AsApplying()
		require.True(t, ok)
		require.Equal(t, update.UpdateID, work.UpdateID)
		return work
	}
	historical := assignEdit(agreed.RequestRevision, original, "seven-days")
	target := applyAssignedDesignFixture(t, cp, agreed, historical)
	first := assignEdit(target.RequestRevision, reviewed, "fourteen-days")
	base := applyAssignedDesignFixture(t, cp, agreed, first)
	second := assignEdit(base.RequestRevision, newer, "thirty-days")
	restore, err := cp.RestoreDesignRevision(user, &genhighbay.RestoreDesignRevisionPayload{
		ChangeID: agreed.ChangeID, BaseRevision: base.RequestRevision,
		TargetRevision: target.RequestRevision, IdempotencyKey: "restore-before-edit-finishes",
	})
	require.NoError(t, err)
	require.Equal(t, genhighbay.DesignUpdateStateKindPending, restore.Status.Kind())

	current := applyAssignedDesignFixture(t, cp, agreed, second)
	assignment, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	waiting, ok := assignment.Work.AsWaiting()
	require.True(t, ok, "the Architect must not receive files for a restore against an older proposal")
	assert.Equal(t, restore.UpdateID, waiting.UpdateID)
	assert.NoDirExists(t, cp.cards.designUpdateInputPath(agreed.ChangeID, restore.UpdateID, current.RequestRevision))
	card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	require.Len(t, card.DesignUpdates.Items, 4)
	attention, ok := card.DesignUpdates.Items[3].Status.AsNeedsAttention()
	require.True(t, ok)
	refusal, ok := attention.Attention.AsCannotApply()
	require.True(t, ok)
	assert.Contains(t, refusal.Reason, "changed")
	assert.Contains(t, refusal.Reason, "Update the order notes.")
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Contains(t, waitingDesignUpdateIDs(workspace.Waiting), restore.UpdateID)
	assert.Equal(t, newer, readDesignUpdateDocument(t, cp, agreed.ChangeID, current.RequestRevision, path))

	_, err = cp.CancelDesignUpdate(user, &genhighbay.CancelDesignUpdatePayload{
		ChangeID: agreed.ChangeID, UpdateID: restore.UpdateID,
	})
	require.NoError(t, err)
	fresh, err := cp.RestoreDesignRevision(user, &genhighbay.RestoreDesignRevisionPayload{
		ChangeID: agreed.ChangeID, BaseRevision: current.RequestRevision,
		TargetRevision: target.RequestRevision, IdempotencyKey: "restore-after-review",
	})
	require.NoError(t, err)
	assignment, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, fresh.UpdateID, work.UpdateID)
	applied := applyAssignedDesignFixture(t, cp, agreed, work)
	assert.Equal(t, original, readDesignUpdateDocument(t, cp, agreed.ChangeID, applied.RequestRevision, path))
}

// TestDesignUpdateKeepsLaterEditAfterCancellation verifies that accepted edits
// retain their exact base. A second edit can apply without carrying an earlier
// cancelled change into the proposal.
func TestDesignUpdateKeepsLaterEditAfterCancellation(t *testing.T) {
	const document = "docs/design/notes.md"
	const original = "# Order notes\n\nTimeout 5 minutes.\n\nThe owner keeps receipts.\n\nRetry once.\n"
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.CheckHelper = nil
	})
	files, evaluation, dependencies, module := studioTwoServiceDesign(t)
	files[document] = original
	agreed := confirmStudioChange(t, cp, "cancel-order-edit", productionBuildGit(t, repo, "rev-parse", "HEAD"), files, module, dependencies, evaluation)
	user := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	firstText := strings.Replace(original, "5 minutes", "10 minutes", 1)
	first, err := cp.SubmitDesignUpdate(user, &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: agreed.ChangeID, Base: designRevisionBase(agreed.RequestRevision),
		Path: document, Markdown: firstText, IdempotencyKey: "first-save",
	})
	require.NoError(t, err)
	second, err := cp.SubmitDesignUpdate(user, &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: agreed.ChangeID,
		Base:     &genhighbay.DesignTextOrigin{From: genhighbay.NewDesignTextSourceUpdate(&genhighbay.DesignTextSourceBranchUpdate{UpdateID: first.UpdateID})},
		Path:     document, Markdown: strings.Replace(firstText, "Retry once", "Retry twice", 1),
		IdempotencyKey: "second-save",
	})
	require.NoError(t, err)
	_, err = cp.CancelDesignUpdate(user, &genhighbay.CancelDesignUpdatePayload{ChangeID: agreed.ChangeID, UpdateID: first.UpdateID})
	require.NoError(t, err)
	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, second.UpdateID, work.UpdateID)
	result, err := os.ReadFile(filepath.Join(work.InputDirectory, document))
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(original, "Retry once", "Retry twice", 1), string(result))
}

// TestDecisionAnswerWaitsForAnEarlierDocumentEdit shows a saved answer entering
// the same queue while an agreed design remains available to the active build.
func TestDecisionAnswerWaitsForAnEarlierDocumentEdit(t *testing.T) {
	const document = "docs/design/notes.md"
	const decision = "where_to_send_receipt"
	const words = "Send the receipt to both teams."
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.CheckHelper = nil
	})
	files := studioTwoServiceFiles()
	module, goSum := studioManifests(t)
	files[document] = "# Order notes\n\nKeep the receipt.\n"
	const flows = "design/stories/flows.go"
	const flow = `	Flow("ping_flow"`
	files[flows] = strings.Replace(files[flows], flow, `	Flow("receipt_flow", "Send a receipt", func() {
		Trigger("send_receipt", "caller", "Caller asks for a receipt", func() {
			InArea("area_alpha")
		})
		Decision("where_to_send_receipt", "Where should we send a receipt?", func() {
			DraftOption("Send it to the requester's team")
		})
	})
`+flow, 1)
	eval, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: files, Manifests: map[string]string{
		"go.mod": module, "go.sum": goSum,
	}})
	require.NoError(t, err)
	files["go.sum"] = goSum
	agreed := confirmStudioChange(t, cp, "receipt-recipients", productionBuildGit(t, repo, "rev-parse", "HEAD"), files, module, eval.DesignDeps, eval)
	user := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	edit, err := cp.SubmitDesignUpdate(user, &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: agreed.ChangeID, Base: designRevisionBase(agreed.RequestRevision),
		Path: document, Markdown: "# Order notes\n\nKeep a copy of the receipt.\n", IdempotencyKey: "first-save",
	})
	require.NoError(t, err)
	take := &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID}
	assignment, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, edit.UpdateID, work.UpdateID)

	answer := &genhighbay.AnswerDecisionsPayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: decision,
			Answer:      genhighbay.NewDecisionChoiceCustomAnswer(words),
		}},
	}
	receipt, err := cp.AnswerDecisions(user, answer)
	require.NoError(t, err)
	snapshot := readDecisionSnapshot(t, cp, user, agreed.ChangeID, agreed.RequestRevision)
	assert.Nil(t, findAnswerByKey(snapshot.DecisionAnswers, decision))
	_, err = cp.AnswerDecisions(user, answer)
	require.NoError(t, err)
	saved, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	require.Len(t, saved.DesignUpdates.Items, 2)
	queued := saved.DesignUpdates.Items[1]
	choice, ok := queued.Input.AsAnswer()
	require.True(t, ok)
	assert.Equal(t, []*genhighbay.DesignAnswer{{
		DecisionKey: decision, Answer: words, Selection: "custom_answer", SeenRevision: agreed.RequestRevision,
	}}, choice.Choices)
	assert.Equal(t, genhighbay.DesignUpdateStateKindPending, queued.Status.Kind())
	require.Len(t, receipt.Receipts, 1)
	destination, ok := receipt.Receipts[0].Destination.AsQueued()
	require.True(t, ok)
	assert.Equal(t, queued.UpdateID, destination.UpdateID)

	first := applyAssignedDesignFixture(t, cp, agreed, work)
	assignment, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	work, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, queued.UpdateID, work.UpdateID)
	assert.Equal(t, first.RequestRevision, work.RequestRevision)
	changeAnswer := &genhighbay.ChangeDesignAnswerPayload{
		ChangeID: agreed.ChangeID, UpdateID: queued.UpdateID, RequestRevision: first.RequestRevision,
		PreviousAnswer: new(acceptedOrdinaryAnswer(choice.Choices[0])),
		Answer: &genhighbay.DecisionSubmission{
			DecisionKey: decision, Answer: genhighbay.NewDecisionChoiceCustomAnswer("Send it downstairs."),
		},
	}
	_, err = cp.ChangeDesignAnswer(user, changeAnswer)
	var refusal interface{ GoaErrorName() string }
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, "answer_update_started", refusal.GoaErrorName())
	applied := applyAssignedDesignFixture(t, cp, agreed, work, func(files map[string]string) {
		files[document] += "\n" + words + "\n"
	})
	snapshot, err = cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &agreed.ChangeID, RequestRevision: &applied.RequestRevision,
	})
	require.NoError(t, err)
	answerState := findAnswerByKey(snapshot.DecisionAnswers, decision)
	require.NotNil(t, answerState)
	assert.Equal(t, words, answerState.Answer)
	assert.Equal(t, agreed.RequestRevision, answerState.SeenRevision)
	assert.Nil(t, answerState.Commitment)
	_, err = cp.ChangeDesignAnswer(user, changeAnswer)
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, "answer_update_started", refusal.GoaErrorName())
	assert.Equal(t, "# Order notes\n\nKeep the receipt.\n", readDesignUpdateDocument(t, cp, agreed.ChangeID, agreed.RequestRevision, document))

	// A question on an assigned edit resumes that edit when answered.
	waiting, err := cp.SubmitDesignUpdate(user, &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: agreed.ChangeID, Base: designRevisionBase(applied.RequestRevision),
		Path: document, Markdown: "# Order notes\n\nNotify the requester.\n", IdempotencyKey: "clarify-send",
	})
	require.NoError(t, err)
	assignment, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	work, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	pause := &genhighbay.ReportDesignUpdateAttentionPayload{
		ChangeID: agreed.ChangeID, UpdateID: waiting.UpdateID, RequestRevision: work.RequestRevision,
		Attention: genhighbay.NewReportedDesignUpdateObstacleOpenedQuestion(
			&genhighbay.ReportedDesignUpdateObstacleBranchOpenedQuestion{QuestionID: "missing"},
		),
	}
	_, err = cp.ReportDesignUpdateAttention(guide, pause)
	require.ErrorContains(t, err, "existing Decision")
	pause.Attention = genhighbay.NewReportedDesignUpdateObstacleOpenedQuestion(
		&genhighbay.ReportedDesignUpdateObstacleBranchOpenedQuestion{QuestionID: decision},
	)
	_, err = cp.ReportDesignUpdateAttention(guide, pause)
	require.NoError(t, err)
	assert.NoDirExists(t, work.InputDirectory)
	saved, err = cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	needsAttention, ok := saved.DesignUpdates.Items[2].Status.AsNeedsAttention()
	require.True(t, ok)
	openedQuestion, ok := needsAttention.Attention.AsOpenedQuestion()
	require.True(t, ok)
	assert.Equal(t, &genhighbay.DesignUpdateObstacleBranchOpenedQuestion{
		QuestionID: decision,
		Prompt:     "Where should we send a receipt?",
	}, openedQuestion)
	status, err := cp.ProjectStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "A design update needs your decision.", status.Attention, "the status names the reopened Decision Needs you lists")

	const reply = "Also notify the requester's supervisor."
	answer.RequestRevision = applied.RequestRevision
	answer.Answers[0].Answer = genhighbay.NewDecisionChoiceCustomAnswer(reply)
	resumed, err := cp.AnswerDecisions(user, answer)
	require.NoError(t, err)
	resumedDestination, ok := resumed.Receipts[0].Destination.AsQueued()
	require.True(t, ok)
	assert.Equal(t, waiting.UpdateID, resumedDestination.UpdateID)
	assignment, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	work, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, waiting.UpdateID, work.UpdateID)
	status, err = cp.ProjectStatus(t.Context())
	require.NoError(t, err)
	assert.Empty(t, status.Attention, "the resumed update waits on the Architect")
	acceptedInput, err := os.ReadFile(work.AcceptedInputPath)
	require.NoError(t, err)
	assert.Contains(t, string(acceptedInput), reply)
	assert.NotContains(t, string(acceptedInput), "seen_revision")
	saved, err = cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	assert.Len(t, saved.DesignUpdates.Items, 3, "replying to the Architect should resume the existing edit")

	// A different new answer queues behind a failed update. Changing its
	// addressed reply resumes the original position and retains later work.
	pause.Attention = genhighbay.NewReportedDesignUpdateObstacleCannotApply(
		&genhighbay.ReportedDesignUpdateObstacleBranchCannotApply{Reason: "The supervisor is not recorded."},
	)
	_, err = cp.ReportDesignUpdateAttention(guide, pause)
	require.NoError(t, err)
	err = cp.DeferProposal(user, &genhighbay.ChangeRevision{
		ChangeID: agreed.ChangeID, RequestRevision: applied.RequestRevision,
	})
	require.NoError(t, err)
	postponed, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(postponed.Waiting, func(item *genhighbay.WorkspaceAttention) bool {
		update, ok := item.Request.AsDesignUpdate()
		return ok && update.UpdateID == waiting.UpdateID
	}), "Needs you keeps the update while the review is postponed")
	status, err = cp.ProjectStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "A design update needs your decision.", status.Attention,
		"an update that cannot apply asks the owner even while the review is postponed")
	const newWords = "Use the requester’s account."
	answer.Answers[0].Answer = genhighbay.NewDecisionChoiceCustomAnswer(newWords)
	later, err := cp.AnswerDecisions(user, answer)
	require.NoError(t, err)
	laterDestination, ok := later.Receipts[0].Destination.AsQueued()
	require.True(t, ok)
	require.NotEqual(t, waiting.UpdateID, laterDestination.UpdateID)
	assignment, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.DesignUpdateWorkKindWaiting, assignment.Work.Kind())

	changed, err := cp.ChangeDesignAnswer(user, &genhighbay.ChangeDesignAnswerPayload{
		ChangeID: agreed.ChangeID, UpdateID: waiting.UpdateID, RequestRevision: applied.RequestRevision,
		PreviousAnswer: &genhighbay.AcceptedDecisionAnswer{
			SeenRevision: applied.RequestRevision,
			Choice:       genhighbay.NewAcceptedDecisionChoiceCustomAnswer(reply),
		},
		Answer: &genhighbay.DecisionSubmission{
			DecisionKey: decision, Answer: genhighbay.NewDecisionChoiceCustomAnswer("Notify the requester only."),
		},
	})
	require.NoError(t, err)
	assert.Equal(t, waiting.UpdateID, changed.UpdateID)
	require.NotNil(t, changed.Reply)
	assert.Equal(t, "Notify the requester only.", changed.Reply.Answer)
	assert.Equal(t, applied.RequestRevision, changed.Reply.SeenRevision)
	assignment, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	work, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, waiting.UpdateID, work.UpdateID)
	saved, err = cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	require.Len(t, saved.DesignUpdates.Items, 4)
	assert.Equal(t, laterDestination.UpdateID, saved.DesignUpdates.Items[3].UpdateID)
	assert.Equal(t, genhighbay.DesignUpdateStateKindPending, saved.DesignUpdates.Items[3].Status.Kind())
	status, err = cp.ProjectStatus(t.Context())
	require.NoError(t, err)
	assert.Empty(t, status.Attention, "applying and queued updates wait on the Architect")
}

// TestOwnWordsDecisionHandoffAndStarterBaselineReadiness proves that a blank
// 0-flow starter baseline keeps compared_with == "none", open questions and
// pending Skeptic passes never inflate Needs you with a duplicate proposal
// entry, and applying an own-words answer transitions to options_updated so the
// person can confirm the finalized commitment in one click.
func TestOwnWordsDecisionHandoffAndStarterBaselineReadiness(t *testing.T) {
	const decision = "where_to_send_receipt"
	const words = "Send the receipt to both teams."
	team := &teamServiceFixture{}
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.CheckHelper = nil
		opts.Team = &TeamBinding{Owner: studioOwner, Service: team}
	})
	user := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	// statusAttention reads what the project status asks of the owner beside
	// each workspace read, which must agree with Needs you.
	statusAttention := func() string {
		t.Helper()
		status, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		return status.Attention
	}

	// Commit a starter with no complete flows and the command ownership that
	// init_project publishes before the first proposal.
	starterFiles := studioTwoServiceFiles()
	module, _ := studioManifests(t)
	starterFiles["design/stories/flows.go"] = `package stories

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("starter", func() {
	Description("The first change adds a workflow.")
})
`
	writeAndCommitStudioTree(t, repo, starterFiles, module, "Commit blank 0-flow starter")
	root, err := os.OpenRoot(repo)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	starter, err := designeval.ReadModuleSnapshotFromRoot(t.Context(), repo, root)
	require.NoError(t, err)
	generated, err := cp.evaluator.Generate(t.Context(), designeval.ModuleSnapshot{
		Files: starter, Source: designeval.SourceFromRoot(root),
	})
	require.NoError(t, err)
	_, err = genpublish.Publish(t.Context(), root, generated)
	require.NoError(t, err)
	productionBuildGit(t, repo, "add", "--", "gen", "diagram/design.json",
		"services/alpha/cmd/alpha/main.go", "services/alpha/dependencies_gen.go",
		"services/beta/cmd/beta/main.go", "services/beta/dependencies_gen.go")
	productionBuildGit(t, repo, "commit", "-m", "Record the starter's generated commands")

	// Author the first proposal with one finished flow and one open Decision.
	files := studioTwoServiceFiles()
	const flowsPath = "design/stories/flows.go"
	files[flowsPath] = strings.Replace(files[flowsPath], `	Flow("ping_flow", "Ping first service", func() {`, `	Flow("ping_flow", "Ping first service", func() {
		Decision("where_to_send_receipt", "Where should we send a receipt?", func() {
			Option("Requester only", func() {
				NoStructuralChange()
				Commitment("Receipts go only to the requester.")
			})
			DraftOption("Explore team routing")
		})`, 1)
	require.Contains(t, files[flowsPath], "where_to_send_receipt")
	readDraftForTest(t, cp)
	writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), files)
	op, err := cp.RefreshStory(guide)
	require.NoError(t, err)
	var refresh *genhighbay.StoryRefresh
	require.Eventually(t, func() bool {
		var pollErr error
		refresh, pollErr = cp.GetStoryRefresh(guide)
		return pollErr == nil && refresh.State != storyRefreshStateRunning
	}, time.Minute, 25*time.Millisecond)
	require.Equal(t, storyRefreshStateSucceeded, refresh.State)

	proposed, err := proposeWithBriefFixture(t, cp, guide, "Route receipts for orders.", &genhighbay.ProposeChangePayload{
		ChangeID:         "receipt-routing",
		StoryRefreshOpID: op.OpID,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	// Blank 0-flow starter baseline must report compared_with == "none", and
	// Needs you must count only the 1 open question (never 1 question + 1 proposal).
	snapInitial, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &proposed.ChangeID,
	})
	require.NoError(t, err)
	assert.Equal(t, "none", snapInitial.ComparedWith)
	assert.Nil(t, snapInitial.BaseCommit)
	assert.Empty(t, snapInitial.Changes)

	wsInitial, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, wsInitial.ReadyProposals)
	require.Len(t, wsInitial.Waiting, 1, "Needs you counts only the open question")
	q0, ok := wsInitial.Waiting[0].Request.AsQuestion()
	require.True(t, ok)
	assert.Equal(t, decision, q0.DecisionKey)
	assert.Equal(t, "Answer the proposal’s questions.", statusAttention())

	// Person answers in their own words: while queued for the Architect, nothing waits on the person.
	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: decision,
			Answer:      genhighbay.NewDecisionChoiceCustomAnswer(words),
		}},
	})
	require.NoError(t, err)
	wsQueued, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, wsQueued.ReadyProposals)
	assert.Empty(t, wsQueued.Waiting, "queued own-words answer waits on the Architect, not the person")
	assert.Empty(t, statusAttention(), "the status asks nothing while the Architect owes the update")

	// Architect applies the queued answer with a finalized NoStructuralChange option + Commitment.
	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: proposed.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	inputRoot, err := os.OpenRoot(work.InputDirectory)
	require.NoError(t, err)
	draftFiles, err := designversion.ReadDraft(work.InputDirectory, inputRoot, "design")
	require.NoError(t, inputRoot.Close())
	require.NoError(t, err)
	draftFiles[flowsPath] = strings.Replace(
		draftFiles[flowsPath],
		`			Option("Requester only", func() {
				NoStructuralChange()
				Commitment("Receipts go only to the requester.")
			})`,
		`			Option("Both teams", func() {
				NoStructuralChange()
				Commitment("Receipts go to both teams.")
			})
			Option("Requester only", func() {
				DraftOption("Leave only requester")
			})`,
		1,
	)
	draftFiles[flowsPath] = strings.Replace(
		draftFiles[flowsPath],
		`			Option("Requester only", func() {
				DraftOption("Leave only requester")
			})`,
		`			DraftOption("Requester only")`,
		1,
	)
	writeWorkspaceFiles(t, work.InputDirectory, draftFiles)
	op2 := mustRefreshDesignUpdate(t, cp, guide, proposed.ChangeID, work)

	revised, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID:         proposed.ChangeID,
		RequestRevision:  work.RequestRevision,
		Prompt:           proposed.Prompt,
		RevisionNote:     "Offer finalized option for both teams.",
		StoryRefreshOpID: op2.OpID,
		DesignUpdateID:   &work.UpdateID,
		Analysis:         studioCP1RevisionAnalysis(proposed.Examples),
	})
	require.NoError(t, err)

	// Decision must transition from pending_architect to options_updated and reappear in Needs you.
	snapUpdated, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &revised.ChangeID,
	})
	require.NoError(t, err)
	ansUpdated := findAnswerByKey(snapUpdated.DecisionAnswers, decision)
	require.NotNil(t, ansUpdated)
	assert.Equal(t, decisionStatusOptionsUpdated, ansUpdated.Status)
	assert.Equal(t, words, ansUpdated.Answer)

	wsUpdated, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, wsUpdated.ReadyProposals)
	require.Len(t, wsUpdated.Waiting, 1, "options_updated reopens the question for 1-click commitment confirmation")
	qUpdated, ok := wsUpdated.Waiting[0].Request.AsQuestion()
	require.True(t, ok)
	assert.Equal(t, decision, qUpdated.DecisionKey)
	assert.Equal(t, "Answer the proposal’s questions.", statusAttention())

	// The finalized NoStructuralChange option confirms immediately. The owner
	// can walk the proposal or waive the review while the Skeptic works.
	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        revised.ChangeID,
		RequestRevision: revised.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: decision,
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Both teams"),
		}},
	})
	require.NoError(t, err)
	snapConfirmedChoice := readDecisionSnapshot(t, cp, user, revised.ChangeID, revised.RequestRevision)
	ansConfirmed := findAnswerByKey(snapConfirmedChoice.DecisionAnswers, decision)
	require.NotNil(t, ansConfirmed)
	assert.Equal(t, decisionStatusConfirmed, ansConfirmed.Status)
	assert.Equal(t, "skeptic_running", snapConfirmedChoice.Agreement.State)

	wsSkepticRunning, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, wsSkepticRunning.ReadyProposals, 1)
	assert.Equal(t, revised.RequestRevision, wsSkepticRunning.ReadyProposals[0].RequestRevision)
	assert.Empty(t, wsSkepticRunning.Waiting, "the waiver is optional while the Skeptic works")
	assert.Empty(t, statusAttention())

	// A clean report asks the owner to review and confirm the proposal.
	_, err = submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID:         revised.ChangeID,
		ReviewedRevision: revised.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			Kind:        "reviewed",
			TargetKey:   "ping_flow",
			Title:       "Receipt routing matches confirmed commitment",
			SkepticView: "Verified that the flow routes receipts to both teams.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)

	wsReady, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, wsReady.ReadyProposals, 1)
	assert.Equal(t, revised.ChangeID, wsReady.ReadyProposals[0].ChangeID)
	require.Len(t, wsReady.Waiting, 1)
	readyReq, ok := wsReady.Waiting[0].Request.AsProposal()
	require.True(t, ok)
	assert.Equal(t, revised.RequestRevision, readyReq.RequestRevision)
	assert.Equal(t, "Review and confirm the change.", statusAttention())

	reviewed := readAgreementReviewFixture(t, cp, user, revised)
	agreed1, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: revised.ChangeID, RequestRevision: revised.RequestRevision,
		ReviewedPredecessors: reviewed.Predecessors,
		ReviewedChoices:      reviewed.Choices, ReviewedRemovals: reviewed.Removals,
		Answers: map[string]string{}, Examples: revised.Examples,
	})
	require.NoError(t, err)

	// Record Build 1 (started from pre-merge c0) as merged into main at c1 while
	// keeping the existing .highbay-draft folder in place, matching Journey 1 -> 2.
	c0 := productionBuildGit(t, repo, "rev-parse", "HEAD")
	mergedFiles := maps.Clone(draftFiles)
	mergedFiles["docs/design/index.md"] += "\n## Review and verification\n\nApproved and merged.\n"
	writeAndCommitStudioTree(t, repo, mergedFiles, module, "Merge Journey 1 into main")
	c1 := productionBuildGit(t, repo, "rev-parse", "HEAD")
	require.NotEqual(t, c0, c1)

	targetID := strings.Repeat("1", 32)
	cp.mu.Lock()
	saveErr := cp.cards.saveProjectBuilds(projectBuilds{
		Finished: []finishedBuild{{
			Number:    1,
			ChangeID:  agreed1.ChangeID,
			StartedAt: time.Now().UTC(),
			Merge: &buildMerge{
				TargetID: targetID,
				RunID:    "run-1",
				Landing:  &genhighbay.BranchCommit{Branch: "main", HeadCommit: c1},
			},
			Targets: []buildTarget{{
				ID:            targetID,
				ProjectBranch: "main",
				ProjectCommit: c0,
				DesignCommit:  strings.Repeat("a", 40),
				Cause:         buildTargetAgreement,
				Agreements: []buildAgreement{{
					ChangeID:        agreed1.ChangeID,
					RequestRevision: agreed1.RequestRevision,
				}},
			}},
		}},
	})
	cp.mu.Unlock()
	require.NoError(t, saveErr)

	// Case A: A post-merge follow-up proposed and confirmed BEFORE update_draft runs
	// (matching an already-saved post-merge card whose draft provenance still starts at c0
	// while its entries include the merged agreement's authored design) must still enter ReadyAgreements.
	heldFiles := maps.Clone(draftFiles)
	heldFiles["docs/design/index.md"] += "\nHeld post-merge follow-up note.\n"
	writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), heldFiles)
	opHeld, err := cp.RefreshStory(guide)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		var pollErr error
		refresh, pollErr = cp.GetStoryRefresh(guide)
		return pollErr == nil && refresh.State != storyRefreshStateRunning
	}, time.Minute, 25*time.Millisecond)
	require.Equal(t, storyRefreshStateSucceeded, refresh.State)

	heldCard, err := proposeWithBriefFixture(t, cp, guide, "Add held follow-up note.", &genhighbay.ProposeChangePayload{
		ChangeID:         "held-postmerge-followup",
		StoryRefreshOpID: opHeld.OpID,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	assert.Empty(t, heldCard.BasedOn)

	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        heldCard.ChangeID,
		RequestRevision: heldCard.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: decision,
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Both teams"),
		}},
	})
	require.NoError(t, err)

	_, err = submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID:         heldCard.ChangeID,
		ReviewedRevision: heldCard.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			Kind:        "reviewed",
			TargetKey:   "ping_flow",
			Title:       "Held follow-up builds on merged design",
			SkepticView: "Verified merged receipt routing stays intact.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)

	reviewedHeld := readAgreementReviewFixture(t, cp, user, heldCard)
	agreedHeld, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: heldCard.ChangeID, RequestRevision: heldCard.RequestRevision,
		ReviewedPredecessors: reviewedHeld.Predecessors,
		ReviewedChoices:      reviewedHeld.Choices, ReviewedRemovals: reviewedHeld.Removals,
		Answers: map[string]string{}, Examples: heldCard.Examples,
	})
	require.NoError(t, err)

	wsHeld, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, wsHeld.PreparingAgreements, "post-merge card whose draft history includes the merged design must be Ready")
	require.Equal(t, []*genhighbay.BuildAgreement{{
		ChangeID:        agreedHeld.ChangeID,
		RequestRevision: agreedHeld.RequestRevision,
	}}, wsHeld.ReadyAgreements)

	// Verify the negative invariant: an agreement drafted at c0 whose draft provenance
	// omits the merged agreement's authored design must stay in PreparingAgreements.
	agreed1Rec := loadMetadataRecord(t, cp, agreed1.ChangeID)
	heldRec := loadMetadataRecord(t, cp, agreedHeld.ChangeID)
	omittedRec := heldRec
	cardCopy := *heldRec.card
	cardCopy.ChangeID = "omitted-premerge"
	omittedRec.card = &cardCopy
	omittedRec.draftSeq = 0
	omittedRec.madeFrom = &madeFromSnapshot{
		Start:   heldRec.madeFrom.Start,
		Entries: map[string][]madeFromVersion{},
	}
	cp.mu.RLock()
	buildsSnap, loadBuildsErr := cp.cards.loadProjectBuilds()
	provSnap, _, loadProvErr := cp.cards.loadMadeFrom()
	negPlacements, negErr := cp.projectAgreements(
		t.Context(),
		[]storedChangeCard{agreed1Rec, omittedRec},
		buildsSnap,
		provSnap,
	)
	cp.mu.RUnlock()
	require.NoError(t, loadBuildsErr)
	require.NoError(t, loadProvErr)
	require.NoError(t, negErr)
	assert.Empty(t, negPlacements.Ready)
	require.Len(t, negPlacements.Preparing, 1)
	assert.Equal(t, "omitted-premerge", negPlacements.Preparing[0].ChangeID)

	// Case (a): An agreement drafted on an intervening branch commit c0Prime (via
	// update_draft while Build 1 was still running) with BasedOn=[agreed1] must
	// consume agreed1 from BasedOn and enter Ready once Build 1 merges.
	interveningRec := heldRec
	interveningCard := *heldRec.card
	interveningCard.ChangeID = "intervening-commit-followup"
	interveningCard.BasedOn = []*genhighbay.ChangeRevision{{
		ChangeID:        agreed1.ChangeID,
		RequestRevision: agreed1.RequestRevision,
	}}
	interveningRec.card = &interveningCard
	interveningRec.draftSeq = heldRec.draftSeq + 1
	interveningRec.madeFrom = &madeFromSnapshot{
		Start:         heldRec.madeFrom.Start,
		ProjectCommit: strings.Repeat("b", 40),
		Entries:       heldRec.madeFrom.Entries,
	}
	cp.mu.RLock()
	interveningPlacements, interveningErr := cp.projectAgreements(
		t.Context(),
		[]storedChangeCard{agreed1Rec, interveningRec},
		buildsSnap,
		provSnap,
	)
	cp.mu.RUnlock()
	require.NoError(t, interveningErr)
	assert.Empty(t, interveningPlacements.Preparing)
	require.Equal(t, []*genhighbay.BuildAgreement{{
		ChangeID:        interveningCard.ChangeID,
		RequestRevision: interveningCard.RequestRevision,
	}}, interveningPlacements.Ready)

	// Case (b): Across two consecutive merges (Build 1 = agreed1 at c0 -> c1,
	// Build 2 = agreedHeld at c1 -> c2) with no intervening update_draft, a third
	// agreement drafted from c0 before Build 2 merged (covering agreed1 via draft
	// provenance and agreedHeld via BasedOn=[agreedHeld]) must also enter Ready.
	targetID2 := strings.Repeat("2", 32)
	c2 := strings.Repeat("c", 40)
	twoMergesBuilds := projectBuilds{
		Finished: append(slices.Clone(buildsSnap.Finished), finishedBuild{
			Number:    2,
			ChangeID:  agreedHeld.ChangeID,
			StartedAt: time.Now().UTC(),
			Merge: &buildMerge{
				TargetID: targetID2,
				RunID:    "run-2",
				Landing:  &genhighbay.BranchCommit{Branch: "main", HeadCommit: c2},
			},
			Targets: []buildTarget{{
				ID:            targetID2,
				ProjectBranch: "main",
				ProjectCommit: c1,
				DesignCommit:  strings.Repeat("d", 40),
				Cause:         buildTargetAgreement,
				Agreements: []buildAgreement{{
					ChangeID:        agreedHeld.ChangeID,
					RequestRevision: agreedHeld.RequestRevision,
				}},
			}},
		}),
	}
	twoMergeSuccessorRec := heldRec
	twoMergeCard := *heldRec.card
	twoMergeCard.ChangeID = "two-merge-successor"
	twoMergeCard.BasedOn = []*genhighbay.ChangeRevision{{
		ChangeID:        agreedHeld.ChangeID,
		RequestRevision: agreedHeld.RequestRevision,
	}}
	twoMergeSuccessorRec.card = &twoMergeCard
	twoMergeSuccessorRec.draftSeq = heldRec.draftSeq + 2
	cp.mu.RLock()
	twoMergePlacements, twoMergeErr := cp.projectAgreements(
		t.Context(),
		[]storedChangeCard{agreed1Rec, heldRec, twoMergeSuccessorRec},
		twoMergesBuilds,
		provSnap,
	)
	cp.mu.RUnlock()
	require.NoError(t, twoMergeErr)
	assert.Empty(t, twoMergePlacements.Preparing)
	require.Equal(t, []*genhighbay.BuildAgreement{{
		ChangeID:        twoMergeCard.ChangeID,
		RequestRevision: twoMergeCard.RequestRevision,
	}}, twoMergePlacements.Ready)

	// Verify out-of-order BasedOn (reversed relative to merge order) stays in Preparing.
	outOfOrderRec := heldRec
	outOfOrderCard := *heldRec.card
	outOfOrderCard.ChangeID = "out-of-order-basis"
	outOfOrderCard.BasedOn = []*genhighbay.ChangeRevision{
		{ChangeID: agreedHeld.ChangeID, RequestRevision: agreedHeld.RequestRevision},
		{ChangeID: agreed1.ChangeID, RequestRevision: agreed1.RequestRevision},
	}
	outOfOrderRec.card = &outOfOrderCard
	outOfOrderRec.draftSeq = heldRec.draftSeq + 3

	// Verify draft-sequence ordering: an agreement whose draftSeq does not follow
	// the merged agreement's draftSeq stays in Preparing even if Entries share files.
	earlierSeqRec := heldRec
	earlierSeqCard := *heldRec.card
	earlierSeqCard.ChangeID = "earlier-draft-seq"
	earlierSeqCard.BasedOn = nil
	earlierSeqRec.card = &earlierSeqCard
	earlierSeqRec.draftSeq = agreed1Rec.draftSeq

	cp.mu.RLock()
	outOfOrderPlacements, outOfOrderErr := cp.projectAgreements(
		t.Context(),
		[]storedChangeCard{agreed1Rec, heldRec, outOfOrderRec},
		twoMergesBuilds,
		provSnap,
	)
	earlierSeqPlacements, earlierSeqErr := cp.projectAgreements(
		t.Context(),
		[]storedChangeCard{agreed1Rec, earlierSeqRec},
		buildsSnap,
		provSnap,
	)
	cp.mu.RUnlock()
	require.NoError(t, outOfOrderErr)
	assert.Empty(t, outOfOrderPlacements.Ready)
	require.Equal(t, []*genhighbay.BuildAgreement{{
		ChangeID:        outOfOrderCard.ChangeID,
		RequestRevision: outOfOrderCard.RequestRevision,
	}}, outOfOrderPlacements.Preparing)
	require.NoError(t, earlierSeqErr)
	assert.Empty(t, earlierSeqPlacements.Ready)
	require.Equal(t, []*genhighbay.BuildAgreement{{
		ChangeID:        earlierSeqCard.ChangeID,
		RequestRevision: earlierSeqCard.RequestRevision,
	}}, earlierSeqPlacements.Preparing)

	// Case B: When both main (c1) and .highbay-draft appended to the end of
	// docs/design/index.md, the first update_draft surfaces a conflict in ToCorrect
	// and withholds advancing ProjectCommit until the Architect resolves it and calls
	// update_draft cleanly.
	updConflict, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	require.Len(t, updConflict.ToCorrect, 1)
	assert.Equal(t, "docs/design/index.md", updConflict.ToCorrect[0].Path)
	cp.draftMu.Lock()
	provAfterConflict, _, provConflictErr := cp.cards.loadMadeFrom()
	cp.draftMu.Unlock()
	require.NoError(t, provConflictErr)
	assert.Empty(t, provAfterConflict.ProjectCommit, "conflicting update_draft must not advance ProjectCommit")

	followFiles := maps.Clone(mergedFiles)
	followFiles["docs/design/index.md"] += "\nHeld post-merge follow-up note.\nDay-2 follow-up timestamp note.\n"
	followFiles[flowsPath] = strings.Replace(
		followFiles[flowsPath],
		`Expect("Alpha recorded item")`,
		`Expect("Alpha recorded item with mode timestamp")`,
		1,
	)
	writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), followFiles)
	updClean, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	assert.Empty(t, updClean.ToCorrect)
	cp.draftMu.Lock()
	provAfterClean, _, provCleanErr := cp.cards.loadMadeFrom()
	cp.draftMu.Unlock()
	require.NoError(t, provCleanErr)
	assert.Equal(t, c1, provAfterClean.ProjectCommit, "clean update_draft advances ProjectCommit to c1")

	op3, err := cp.RefreshStory(guide)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		var pollErr error
		refresh, pollErr = cp.GetStoryRefresh(guide)
		return pollErr == nil && refresh.State != storyRefreshStateRunning
	}, time.Minute, 25*time.Millisecond)
	require.Equal(t, storyRefreshStateSucceeded, refresh.State)

	followCard, err := proposeWithBriefFixture(t, cp, guide, "Show last mode change time.", &genhighbay.ProposeChangePayload{
		ChangeID:         "followup-timestamp",
		StoryRefreshOpID: op3.OpID,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.ChangeRevision{{
		ChangeID:        agreedHeld.ChangeID,
		RequestRevision: agreedHeld.RequestRevision,
	}}, followCard.BasedOn)

	snapFollow, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &followCard.ChangeID,
	})
	require.NoError(t, err)
	assert.Equal(t, "base_commit", snapFollow.ComparedWith)
	require.NotNil(t, snapFollow.BaseCommit)
	assert.Equal(t, c1, *snapFollow.BaseCommit, "post-merge update_draft advances baselineCommit to c1")

	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID:        followCard.ChangeID,
		RequestRevision: followCard.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: decision,
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Both teams"),
		}},
	})
	require.NoError(t, err)

	_, err = submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID:         followCard.ChangeID,
		ReviewedRevision: followCard.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			Kind:        "reviewed",
			TargetKey:   "ping_flow",
			Title:       "Follow-up example covers service change",
			SkepticView: "Verified updated example expectation.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)

	reviewedFollowUp := readAgreementReviewFixture(t, cp, user, followCard)
	agreed2, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: followCard.ChangeID, RequestRevision: followCard.RequestRevision,
		ReviewedPredecessors: reviewedFollowUp.Predecessors,
		ReviewedChoices:      reviewedFollowUp.Choices, ReviewedRemovals: reviewedFollowUp.Removals,
		Answers: map[string]string{}, Examples: followCard.Examples,
	})
	require.NoError(t, err)

	wsAfterFollowConfirm, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, wsAfterFollowConfirm.PreparingAgreements, "reconciled post-merge follow-up must not deadlock in Preparing")
	require.Equal(t, []*genhighbay.BuildAgreement{
		{
			ChangeID:        agreedHeld.ChangeID,
			RequestRevision: agreedHeld.RequestRevision,
		},
		{
			ChangeID:        agreed2.ChangeID,
			RequestRevision: agreed2.RequestRevision,
		},
	}, wsAfterFollowConfirm.ReadyAgreements)

	followRec := loadMetadataRecord(t, cp, agreed2.ChangeID)
	assert.NoError(t, checkDesignBase(t.Context(), repo, c1, followRec.madeFrom))
}

// TestDecliningProposalRetiresItsTakenAnswer follows queued and taken answers
// through decline, correction, and another Architect assignment.
func TestDecliningProposalRetiresItsTakenAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		wantState    genhighbay.DesignUpdateStateKind
		editNewer    bool
		corrections  []int
		leavePending bool
		retireReply  bool
	}{
		{name: "choices on the declined proposal", wantState: genhighbay.DesignUpdateStateKindCancelled},
		{name: "untaken choices on the declined proposal", wantState: genhighbay.DesignUpdateStateKindCancelled, leavePending: true},
		{name: "choices on the restored agreement", wantState: genhighbay.DesignUpdateStateKindPending},
		{name: "mixed choices corrected in order", wantState: genhighbay.DesignUpdateStateKindNeedsAttention, editNewer: true, corrections: []int{0, 2}},
		{name: "mixed choices corrected in reverse", wantState: genhighbay.DesignUpdateStateKindNeedsAttention, editNewer: true, corrections: []int{2, 0}},
		{name: "untaken mixed choices", wantState: genhighbay.DesignUpdateStateKindNeedsAttention, editNewer: true, corrections: []int{0, 2}, leavePending: true},
		{name: "missing Decision reply goes to History", wantState: genhighbay.DesignUpdateStateKindNeedsAttention, editNewer: true, corrections: []int{0}, retireReply: true},
		{name: "mixed choices cancelled", wantState: genhighbay.DesignUpdateStateKindNeedsAttention, editNewer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testDeclineTakenAnswer(t, tc.wantState, tc.editNewer, tc.corrections, tc.leavePending, tc.retireReply)
		})
	}
}

// testDeclineTakenAnswer uses the same Decision keys in the confirmed and
// proposed revisions. The saved scope of each choice determines its outcome.
func testDeclineTakenAnswer(
	t *testing.T, wantState genhighbay.DesignUpdateStateKind, editNewer bool, corrections []int, leavePending, retireReply bool,
) {
	t.Helper()
	const document = "docs/design/notes.md"
	const original = "# Notes\n\nSave the delivery receipt.\n"
	const edited = "# Notes\n\nKeep the delivery receipt with the order.\n"
	const noticeKey = "delivery_notice"
	const earlierLabel = "Email"
	const earlierPromise = "The service sends email after delivery."
	const noticeLabel = "Explore a dashboard notice"
	const newerLabel = "Explore a banner"
	const windowKey = "delivery_window"
	const earlierWindow = "The same day"
	const laterWindow = "The next day"
	const receiptKey = "delivery_receipt"
	const earlierReceipt = "Save an email receipt"
	const alternateReceipt = "Explore a printed receipt"
	const newerReceipt = "Explore a dashboard receipt"
	const dashboardKey = "dashboard_notice"
	const dashboardWords = "Show this in a dashboard with no export."
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t),
		Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}}
	cp := pageControlPlane(t, opts)
	owner := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	// Both revisions offer the Decision that the person already agreed.
	evaluate := func(proposal bool) *designeval.SystemEvaluation {
		result := baseStudioSystemEval()
		flow := result.Flows[0].Key
		result.Decisions = []*genhighbay.StudioDecision{
			{Key: noticeKey, FlowKey: flow, Prompt: "Where should the notice appear?", Options: []*genhighbay.StudioDecisionOption{
				{Label: earlierLabel, Commitment: new(earlierPromise), NoStructuralChange: true},
				{Label: noticeLabel, Draft: true}, {Label: newerLabel, Draft: true},
			}},
			{Key: windowKey, FlowKey: flow, Prompt: "When does delivery happen?", Options: []*genhighbay.StudioDecisionOption{
				{Label: earlierWindow, Commitment: new("The order arrives the same day."), NoStructuralChange: true},
				{Label: laterWindow, Draft: true},
			}},
			{Key: receiptKey, FlowKey: flow, Prompt: "Where should the receipt be recorded?", Options: []*genhighbay.StudioDecisionOption{
				{Label: earlierReceipt, Commitment: new("Keep an email receipt."), NoStructuralChange: true},
				{Label: alternateReceipt, Draft: true}, {Label: newerReceipt, Draft: true},
			}},
		}
		if proposal && retireReply {
			result.Decisions = append(result.Decisions, &genhighbay.StudioDecision{
				Key: dashboardKey, FlowKey: flow, Prompt: "What should the dashboard show?",
				Options: []*genhighbay.StudioDecisionOption{{Label: "Explore a delivery dashboard", Draft: true}},
			})
		}
		return result
	}
	// A single receipt can have two choices that need review and one that stays valid.
	answerAt := func(changeID, revision, notice, window, receipt string) *genhighbay.AnswerDecisionsResult {
		choices := []*genhighbay.DecisionSubmission{
			{DecisionKey: noticeKey, Answer: genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption(notice))},
			{DecisionKey: windowKey, Answer: genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption(window))},
		}
		if receipt != "" {
			choices = append(choices, &genhighbay.DecisionSubmission{
				DecisionKey: receiptKey, Answer: genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption(receipt)),
			})
		}
		answer, err := cp.AnswerDecisions(owner, &genhighbay.AnswerDecisionsPayload{
			ChangeID: changeID, RequestRevision: revision, Answers: choices,
		})
		require.NoError(t, err)
		return answer
	}
	firstOp := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("1", 32), "agreed", evaluate(false),
		map[string]string{document: original})
	card, err := proposeWithBriefFixture(t, cp, guide, "Record deliveries.", &genhighbay.ProposeChangePayload{
		ChangeID: "record-deliveries", StoryRefreshOpID: &firstOp, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	answerAt(card.ChangeID, card.RequestRevision, earlierLabel, earlierWindow, earlierReceipt)
	agreedReview := fixtureReviewID(t, cp, card.ChangeID, card.RequestRevision)
	require.NotEmpty(t, agreedReview)
	reviewed := readAgreementReviewFixture(t, cp, owner, card)
	agreed, err := cp.ConfirmIntent(owner, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		ReviewedPredecessors: reviewed.Predecessors,
		ReviewedChoices:      reviewed.Choices, ReviewedRemovals: reviewed.Removals,
		Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true, WaiveReviewID: &agreedReview,
	})
	require.NoError(t, err)
	var accepted *genhighbay.AnswerDecisionsResult
	choiceCount, receiptChoice := 3, alternateReceipt
	if retireReply {
		choiceCount, receiptChoice = 2, ""
	}
	if wantState != genhighbay.DesignUpdateStateKindCancelled {
		accepted = answerAt(card.ChangeID, agreed.RequestRevision, noticeLabel, laterWindow, receiptChoice)
	}
	proposalOp := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("2", 32), "notice", evaluate(true),
		map[string]string{document: original, "docs/design/proposal.md": "# Delivery notices\n"})
	proposed, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		RevisionNote: "Explore a delivery notice.", StoryRefreshOpID: &proposalOp,
		Analysis: studioCP1RevisionAnalysis(agreed.Examples),
	})
	require.NoError(t, err)
	require.NotNil(t, proposed.ProposedRevision)
	proposal := proposed.ProposedRevision.RequestRevision
	if wantState == genhighbay.DesignUpdateStateKindCancelled {
		accepted = answerAt(card.ChangeID, proposal, noticeLabel, laterWindow, alternateReceipt)
	}
	require.Len(t, accepted.Receipts, choiceCount)
	queued, ok := accepted.Receipts[0].Destination.AsQueued()
	require.True(t, ok)
	window, ok := accepted.Receipts[1].Destination.AsQueued()
	require.True(t, ok)
	require.Equal(t, queued.UpdateID, window.UpdateID)
	replace := func(revision string, prior *genhighbay.DesignAnswer, label string) (*genhighbay.DesignUpdate, error) {
		return cp.ChangeDesignAnswer(owner, &genhighbay.ChangeDesignAnswerPayload{
			ChangeID: card.ChangeID, UpdateID: queued.UpdateID, RequestRevision: revision,
			PreviousAnswer: new(acceptedOrdinaryAnswer(prior)),
			Answer: &genhighbay.DecisionSubmission{
				DecisionKey: prior.DecisionKey,
				Answer:      genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption(label)),
			},
		})
	}
	takenLabel, takenReceipt := noticeLabel, alternateReceipt
	if editNewer {
		_, err = replace(proposal, &genhighbay.DesignAnswer{
			DecisionKey: noticeKey, Answer: noticeLabel, Selection: "selected_option", SeenRevision: agreed.RequestRevision,
		}, newerLabel)
		require.NoError(t, err)
		takenLabel = newerLabel
		if !retireReply {
			_, err = replace(proposal, &genhighbay.DesignAnswer{
				DecisionKey: receiptKey, Answer: alternateReceipt, Selection: "selected_option", SeenRevision: agreed.RequestRevision,
			}, newerReceipt)
			require.NoError(t, err)
			takenReceipt = newerReceipt
		}
	}
	take := &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID}
	var taken *genhighbay.DesignUpdateWorkBranchApplying
	if !leavePending {
		assignment, err := cp.TakeDesignUpdate(guide, take)
		require.NoError(t, err)
		work, ok := assignment.Work.AsApplying()
		require.True(t, ok)
		require.Equal(t, queued.UpdateID, work.UpdateID)
		taken = work
	}
	var reply *genhighbay.AnswerDecisionsPayload
	if retireReply {
		_, err := cp.ReportDesignUpdateAttention(guide, &genhighbay.ReportDesignUpdateAttentionPayload{
			ChangeID: card.ChangeID, UpdateID: queued.UpdateID, RequestRevision: proposal,
			Attention: genhighbay.NewReportedDesignUpdateObstacleOpenedQuestion(
				&genhighbay.ReportedDesignUpdateObstacleBranchOpenedQuestion{QuestionID: dashboardKey},
			),
		})
		require.NoError(t, err)
		reply = &genhighbay.AnswerDecisionsPayload{
			ChangeID: card.ChangeID, RequestRevision: proposal,
			Answers: []*genhighbay.DecisionSubmission{{DecisionKey: dashboardKey, Answer: genhighbay.NewDecisionChoiceCustomAnswer(dashboardWords)}},
		}
		receipt, err := cp.AnswerDecisions(owner, reply)
		require.NoError(t, err)
		require.Len(t, receipt.Receipts, 1)
		destination, ok := receipt.Receipts[0].Destination.AsQueued()
		require.True(t, ok)
		assert.Equal(t, queued.UpdateID, destination.UpdateID)
	}
	edit, err := cp.SubmitDesignUpdate(owner, &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: card.ChangeID, Base: designRevisionBase(agreed.RequestRevision),
		Path: document, Markdown: edited, IdempotencyKey: "receipt-wording",
	})
	require.NoError(t, err)

	decline := &genhighbay.DeclineRevisionPayload{ChangeID: card.ChangeID, RequestRevision: proposal}
	_, err = cp.DeclineRevision(owner, decline)
	require.NoError(t, err)
	_, err = cp.DeclineRevision(owner, decline)
	assertRefused(t, err, "conflict")
	read := &genhighbay.GetChangePayload{ChangeID: card.ChangeID}
	declined, err := cp.GetChange(owner, read)
	require.NoError(t, err)
	assert.Equal(t, agreed.RequestRevision, declined.RequestRevision)
	assert.Nil(t, declined.ProposedRevision)
	require.NotNil(t, declined.DesignUpdates)
	itemCount := 2
	if retireReply {
		itemCount++
	}
	require.Len(t, declined.DesignUpdates.Items, itemCount)
	row := declined.DesignUpdates.Items[0]
	assert.Equal(t, queued.UpdateID, row.UpdateID)
	require.Equal(t, wantState, row.Status.Kind())
	answers, ok := row.Input.AsAnswer()
	require.True(t, ok)
	require.Len(t, answers.Choices, choiceCount)
	assert.Equal(t, takenLabel, answers.Choices[0].Answer)
	assert.Equal(t, laterWindow, answers.Choices[1].Answer)
	if !retireReply {
		assert.Equal(t, takenReceipt, answers.Choices[2].Answer)
	}
	if taken != nil {
		assert.NoDirExists(t, taken.InputDirectory)
	}
	assert.Equal(t, edit, declined.DesignUpdates.Items[itemCount-1])
	if retireReply {
		historical := declined.DesignUpdates.Items[1]
		assert.NotEqual(t, row.UpdateID, historical.UpdateID)
		assert.Equal(t, row.AcceptedAt, historical.AcceptedAt)
		assert.Equal(t, genhighbay.DesignUpdateStateKindNotApplied, historical.Status.Kind())
		archived, ok := historical.Input.AsAnswer()
		require.True(t, ok)
		assert.Equal(t, []*genhighbay.DesignAnswer{{DecisionKey: dashboardKey, Answer: dashboardWords,
			Selection: "custom_answer", SeenRevision: proposal}}, archived.Choices)
		assert.Nil(t, row.Reply)
		assert.Nil(t, historical.Reply)
		assert.Equal(t, 1, declined.DesignUpdates.PendingCount, "only the independent edit is pending")
		assert.Equal(t, 1, declined.DesignUpdates.AttentionCount)
		_, err = cp.AnswerDecisions(owner, reply)
		assertRefused(t, err, "conflict")
		_, err = replace(agreed.RequestRevision, archived.Choices[0], dashboardWords)
		assertRefused(t, err, "not_found")
	}
	assert.Equal(t, agreedReview, fixtureReviewID(t, cp, card.ChangeID, agreed.RequestRevision))
	assertOwnerAction := func(want bool) {
		t.Helper()
		workspace, err := cp.GetWorkspace(owner)
		require.NoError(t, err)
		listed := slices.ContainsFunc(workspace.Waiting, func(item *genhighbay.WorkspaceAttention) bool {
			update, ok := item.Request.AsDesignUpdate()
			return ok && update.ChangeID == card.ChangeID && update.UpdateID == queued.UpdateID
		})
		assert.Equal(t, want, listed, "Needs you lists only an answer that requires the person's action")
		status, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		assert.Equal(t, want, status.Attention == "A design update needs your decision.",
			"ProjectStatus uses the same owner action as Needs you")
	}
	assertOwnerAction(wantState == genhighbay.DesignUpdateStateKindNeedsAttention)
	restored, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	notice := findAnswerByKey(restored.DecisionAnswers, noticeKey)
	require.NotNil(t, notice)
	assert.Equal(t, new(earlierPromise), notice.Commitment)
	if taken != nil {
		oldPublication := &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: proposal, Prompt: card.Prompt, RevisionNote: "Apply the notice answer.",
			DesignUpdateID: &taken.UpdateID, StoryRefreshOpID: &proposalOp, Analysis: studioCP1RevisionAnalysis(card.Examples),
		}
		_, err = cp.ReviseChange(guide, oldPublication)
		assertRefused(t, err, "conflict")
		oldPublication.RequestRevision = agreed.RequestRevision
		_, err = cp.ReviseChange(guide, oldPublication)
		assertRefused(t, err, "conflict")
	}

	// Mixed scopes need an owner action before any of the choices can apply.
	if wantState == genhighbay.DesignUpdateStateKindNeedsAttention {
		waiting, ok := row.Status.AsNeedsAttention()
		require.True(t, ok)
		obstacle, ok := waiting.Attention.AsCannotApply()
		require.True(t, ok)
		assert.Contains(t, obstacle.Reason, newerLabel)
		if retireReply {
			assert.Contains(t, obstacle.Reason, "in History")
		} else {
			assert.Contains(t, obstacle.Reason, newerReceipt)
		}
		assert.NotContains(t, obstacle.Reason, laterWindow)
		assignment, err := cp.TakeDesignUpdate(guide, take)
		require.NoError(t, err)
		assert.Equal(t, genhighbay.DesignUpdateWorkKindWaiting, assignment.Work.Kind())
		_, err = cp.ResolveDesignUpdate(owner, &genhighbay.ResolveDesignUpdatePayload{
			ChangeID: card.ChangeID, UpdateID: queued.UpdateID,
			RequestRevision: card.RequestRevision, Resolution: "proceed",
		})
		assertRefused(t, err, "conflict")
		if len(corrections) != 0 {
			labels := []string{noticeLabel, laterWindow, alternateReceipt}
			last := corrections[len(corrections)-1]
			partial := row
			if !retireReply {
				first := corrections[0]
				partial, err = replace(agreed.RequestRevision, answers.Choices[first], labels[first])
				require.NoError(t, err)
				assert.Equal(t, row.UpdateID, partial.UpdateID)
				waiting, ok := partial.Status.AsNeedsAttention()
				require.True(t, ok)
				remaining, ok := waiting.Attention.AsCannotApply()
				require.True(t, ok)
				assert.Contains(t, remaining.Reason, answers.Choices[last].Answer)
				assert.NotContains(t, remaining.Reason, answers.Choices[first].Answer)
				assertOwnerAction(true)
				assignment, err = cp.TakeDesignUpdate(guide, take)
				require.NoError(t, err)
				assert.Equal(t, genhighbay.DesignUpdateWorkKindWaiting, assignment.Work.Kind())
			}

			require.NoError(t, cp.Close())
			cp = pageControlPlane(t, opts)
			_, err = replace(proposal, answers.Choices[last], labels[last])
			assertRefused(t, err, "conflict")
			reopened, err := cp.GetChange(owner, read)
			require.NoError(t, err)
			require.NotNil(t, reopened.DesignUpdates)
			require.Len(t, reopened.DesignUpdates.Items, itemCount)
			assert.Equal(t, partial, reopened.DesignUpdates.Items[0])
			assert.Equal(t, declined.DesignUpdates.Items[1:], reopened.DesignUpdates.Items[1:])
			assertOwnerAction(true)
			unreviewed := answers.Choices[last]
			_, err = cp.AnswerDecisions(owner, &genhighbay.AnswerDecisionsPayload{
				ChangeID: card.ChangeID, RequestRevision: agreed.RequestRevision,
				Answers: []*genhighbay.DecisionSubmission{{
					DecisionKey: unreviewed.DecisionKey,
					Answer:      genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption(unreviewed.Answer)),
				}},
			})
			var review *genhighbay.AnswerChangeConflict
			require.ErrorAs(t, err, &review)
			assert.Equal(t, queued.UpdateID, review.UpdateID)
			assert.Equal(t, unreviewed.DecisionKey, review.DecisionKey)
			assert.Equal(t, new(acceptedOrdinaryAnswer(unreviewed)), review.CurrentAnswer)
			if !retireReply {
				first := corrections[0]
				stale := answers.Choices[first]
				_, err = replace(agreed.RequestRevision, stale, stale.Answer)
				var conflict *genhighbay.AnswerChangeConflict
				require.ErrorAs(t, err, &conflict)
				assert.Equal(t, "answer_changed", conflict.Name)
				assert.Equal(t, queued.UpdateID, conflict.UpdateID)
				assert.Equal(t, stale.DecisionKey, conflict.DecisionKey)
				assert.Equal(t, &genhighbay.AcceptedDecisionAnswer{
					SeenRevision: agreed.RequestRevision,
					Choice: genhighbay.NewAcceptedDecisionChoiceSelectedOption(
						genhighbay.AcceptedDecisionChoiceBranchSelectedOption(labels[first]),
					),
				}, conflict.CurrentAnswer)
				afterConflict, err := cp.GetChange(owner, read)
				require.NoError(t, err)
				assert.Equal(t, reopened.DesignUpdates, afterConflict.DesignUpdates)
			}
			corrected, err := replace(agreed.RequestRevision, answers.Choices[last], labels[last])
			require.NoError(t, err)
			require.Equal(t, genhighbay.DesignUpdateStateKindPending, corrected.Status.Kind())
			correctedAnswers, ok := corrected.Input.AsAnswer()
			require.True(t, ok)
			require.Len(t, correctedAnswers.Choices, choiceCount)
			for _, index := range corrections {
				assert.Equal(t, labels[index], correctedAnswers.Choices[index].Answer)
				assert.Equal(t, agreed.RequestRevision, correctedAnswers.Choices[index].SeenRevision)
			}
			assert.Equal(t, answers.Choices[1], correctedAnswers.Choices[1])
			// The earlier tab can retry its accepted write after the sibling
			// correction becomes ready, using the original receipt it read.
			first := corrections[0]
			replayed, err := replace(agreed.RequestRevision, answers.Choices[first], labels[first])
			require.NoError(t, err)
			assert.Equal(t, corrected, replayed)
		} else {
			cancelled, err := cp.CancelDesignUpdate(owner, &genhighbay.CancelDesignUpdatePayload{
				ChangeID: card.ChangeID, UpdateID: queued.UpdateID,
			})
			require.NoError(t, err)
			assert.Equal(t, row.Input, cancelled.Input)
			assert.Equal(t, genhighbay.DesignUpdateStateKindCancelled, cancelled.Status.Kind())
		}
	}

	assignment, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err, "the declined proposal does not strand later edits")
	next, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, agreed.RequestRevision, next.RequestRevision)
	assertOwnerAction(false)
	if wantState == genhighbay.DesignUpdateStateKindPending || len(corrections) != 0 {
		assert.Equal(t, queued.UpdateID, next.UpdateID)
		if taken != nil {
			assert.NotEqual(t, taken.InputDirectory, next.InputDirectory)
		}
		return
	}
	assert.Equal(t, edit.UpdateID, next.UpdateID)
	words, err := os.ReadFile(filepath.Join(next.InputDirectory, document))
	require.NoError(t, err)
	assert.Equal(t, edited, string(words))
}

// TestSelectedDraftAnswerKeepsItsAssignment exercises an answer batch whose
// draft is edited before every selected exploratory option has a promise.
func TestSelectedDraftAnswerKeepsItsAssignment(t *testing.T) {
	t.Parallel()
	const document = "docs/design/notes.md"
	const original = "# Notes\n\nSend a notice when a hold expires.\n"
	const edited = "# Notes\n\nNotify the member after one day.\n"
	const windowKey = "hold_window"
	const windowLabel = "One full day"
	const noticeKey = "notice_recipient"
	const noticeLabel = "The library member"
	const noticeCommitment = "The library notifies the member when their hold expires."
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t),
		Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}}
	cp := pageControlPlane(t, opts)
	owner := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	// Each draft keeps the same Decisions while the two selected options are finalized.
	evaluateOptions := func(windowFinal, noticeFinal bool) *designeval.SystemEvaluation {
		evaluation := baseStudioSystemEval()
		window := &genhighbay.StudioDecisionOption{Label: windowLabel, Draft: !windowFinal}
		if windowFinal {
			window.Commitment = new("The hold expires after one day.")
			window.NoStructuralChange = true
		}
		notice := &genhighbay.StudioDecisionOption{Label: noticeLabel, Draft: !noticeFinal}
		if noticeFinal {
			notice.Commitment = new(noticeCommitment)
			notice.NoStructuralChange = true
		}
		flow := evaluation.Flows[0].Key
		evaluation.Decisions = []*genhighbay.StudioDecision{
			{Key: windowKey, FlowKey: flow, Prompt: "How long does the hold last?", Options: []*genhighbay.StudioDecisionOption{
				window, {Label: "Three full days", Draft: true},
			}},
			{Key: noticeKey, FlowKey: flow, Prompt: "Who gets the expiry notice?", Options: []*genhighbay.StudioDecisionOption{
				notice, {Label: "The pickup desk", Commitment: new("The pickup desk gets a notice when a hold expires."), NoStructuralChange: true},
			}},
		}
		return evaluation
	}
	files := studioTwoServiceModule(t)
	files[document] = original
	firstOp := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("1", 32), "original",
		evaluateOptions(false, false), files)
	card, err := proposeWithBriefFixture(t, cp, guide, "Explain how library holds expire.", &genhighbay.ProposeChangePayload{
		ChangeID: "library-holds", StoryRefreshOpID: &firstOp, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	initialReview := fixtureReviewID(t, cp, card.ChangeID, card.RequestRevision)
	require.NotEmpty(t, initialReview)
	receipts, err := cp.AnswerDecisions(owner, &genhighbay.AnswerDecisionsPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{
			{DecisionKey: windowKey, Answer: genhighbay.NewDecisionChoiceSelectedOption("Three full days")},
			{DecisionKey: noticeKey, Answer: genhighbay.NewDecisionChoiceSelectedOption(noticeLabel)},
		},
	})
	require.NoError(t, err)
	require.Len(t, receipts.Receipts, 2)
	queued, ok := receipts.Receipts[0].Destination.AsQueued()
	require.True(t, ok)
	second, ok := receipts.Receipts[1].Destination.AsQueued()
	require.True(t, ok)
	require.Equal(t, queued.UpdateID, second.UpdateID)
	_, err = cp.ChangeDesignAnswer(owner, &genhighbay.ChangeDesignAnswerPayload{
		ChangeID: card.ChangeID, UpdateID: queued.UpdateID, RequestRevision: card.RequestRevision,
		PreviousAnswer: &genhighbay.AcceptedDecisionAnswer{
			SeenRevision: card.RequestRevision,
			Choice:       genhighbay.NewAcceptedDecisionChoiceSelectedOption("Three full days"),
		},
		Answer: &genhighbay.DecisionSubmission{DecisionKey: windowKey, Answer: genhighbay.NewDecisionChoiceSelectedOption(windowLabel)},
	})
	require.NoError(t, err)
	take := &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID}
	assignment, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	taken, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	require.Equal(t, queued.UpdateID, taken.UpdateID)

	files[document] = edited
	writeWorkspaceFiles(t, taken.InputDirectory, files)
	op := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("2", 32), "partial",
		evaluateOptions(true, false), files)
	bindSeededRefreshToAssignment(t, cp, guide, card.ChangeID, taken.UpdateID, taken.RequestRevision, op)
	revision := &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: taken.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Document the expiry notice.", StoryRefreshOpID: &op,
		DesignUpdateID: &taken.UpdateID, Analysis: studioCP1RevisionAnalysis(card.Examples),
	}
	_, err = cp.ReviseChange(guide, revision)
	require.ErrorContains(t, err, noticeKey)
	assert.ErrorContains(t, err, noticeLabel)
	assert.NotContains(t, err.Error(), windowKey, "the replacement option is already finalized")
	read := &genhighbay.GetChangePayload{ChangeID: card.ChangeID}
	saved, err := cp.GetChange(owner, read)
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, saved.RequestRevision)
	require.NotNil(t, saved.DesignUpdates)
	require.Len(t, saved.DesignUpdates.Items, 1)
	assert.Equal(t, genhighbay.DesignUpdateStateKindApplying, saved.DesignUpdates.Items[0].Status.Kind())
	assert.Equal(t, original, readDesignUpdateDocument(t, cp, card.ChangeID, card.RequestRevision, document))
	assert.Equal(t, initialReview, fixtureReviewID(t, cp, card.ChangeID, card.RequestRevision),
		"refusing the unfinished answer keeps the current review")

	require.NoError(t, cp.Close())
	reopened := pageControlPlane(t, opts)
	retaken, err := reopened.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	resumed, ok := retaken.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, taken, resumed)
	words, err := os.ReadFile(filepath.Join(resumed.InputDirectory, document))
	require.NoError(t, err)
	assert.Equal(t, edited, string(words))
	op = seedStudioAuthoredRefreshOp(t, reopened, studioOwner, strings.Repeat("3", 32), "finalized",
		evaluateOptions(true, true), files)
	bindSeededRefreshToAssignment(t, reopened, guide, card.ChangeID, resumed.UpdateID, resumed.RequestRevision, op)
	finalized, err := reopened.ReviseChange(guide, revision)
	require.NoError(t, err)
	finalReview := fixtureReviewID(t, reopened, card.ChangeID, finalized.RequestRevision)
	require.NotEmpty(t, finalReview)
	assert.NotEqual(t, initialReview, finalReview, "the finalized Design choices require their own review")
	_, err = reopened.ReviseChange(guide, revision)
	assertRefused(t, err, "conflict")
	saved, err = reopened.GetChange(owner, read)
	require.NoError(t, err)
	require.NotNil(t, saved.DesignUpdates)
	require.Len(t, saved.DesignUpdates.Items, 1)
	applied, ok := saved.DesignUpdates.Items[0].Status.AsApplied()
	require.True(t, ok)
	assert.Equal(t, finalized.RequestRevision, applied.RequestRevision)
	assert.Equal(t, edited, readDesignUpdateDocument(t, reopened, card.ChangeID, finalized.RequestRevision, document))
	snapshot, err := reopened.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	notice := findAnswerByKey(snapshot.DecisionAnswers, noticeKey)
	require.NotNil(t, notice)
	assert.Nil(t, notice.Commitment)
	confirm := &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: finalized.RequestRevision,
		Answers: map[string]string{}, Examples: finalized.Examples, WaiveSkeptic: true, WaiveReviewID: &initialReview,
	}
	_, err = reopened.ConfirmIntent(owner, confirm)
	assertRefused(t, err, "conflict")
	confirm.WaiveReviewID = &finalReview
	agreed, err := confirmStudioFixture(t, reopened, owner, confirm)
	require.NoError(t, err)
	snapshot, err = reopened.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &agreed.ChangeID})
	require.NoError(t, err)
	notice = findAnswerByKey(snapshot.DecisionAnswers, noticeKey)
	require.NotNil(t, notice)
	assert.Equal(t, new(noticeCommitment), notice.Commitment)
}

// TestOwnWordsDecisionTransitionGuards exercises the two applyRevisionStudioTransitions
// guards on queued own-words answers: (1) a revision whose options are all still
// exploratory DraftOptions keeps the answer in pending_architect, and (2) an applied
// DesignUpdate whose finalized options were already present transitions the answer
// to options_updated even when the option list itself did not change.
func TestOwnWordsDecisionTransitionGuards(t *testing.T) {
	t.Parallel()
	const decisionKey = "delivery_channel"

	seedGuardOp := func(t *testing.T, cp *ControlPlane, opID, tag string, sysEval *designeval.SystemEvaluation) string {
		t.Helper()
		files := studioTwoServiceModule(t)
		files["docs/design/index.md"] += "\nNote: " + tag + "\n"
		return seedStudioAuthoredRefreshOp(t, cp, studioOwner, opID, tag, sysEval, files)
	}

	t.Run("draft_only_options_keep_pending_architect", func(t *testing.T) {
		t.Parallel()
		cp := pageControlPlane(t, Options{
			Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}},
		})
		user := asCaller(studioOwner, CallerUser)
		guide := asCaller(studioOwner, CallerGuide)

		initial := baseStudioSystemEval()
		initial.Decisions = []*genhighbay.StudioDecision{{
			Key:    decisionKey,
			Prompt: "How should alerts arrive?",
			Options: []*genhighbay.StudioDecisionOption{{
				Label: "Explore push notification",
				Draft: true,
			}},
		}}
		op1 := seedGuardOp(t, cp, strings.Repeat("1", 32), "draft-only-1", initial)
		card, err := proposeWithBriefFixture(t, cp, guide, "Send alerts.", &genhighbay.ProposeChangePayload{
			ChangeID: "guard-draft-only", StoryRefreshOpID: &op1, Analysis: studioCP1Analysis(),
		})
		require.NoError(t, err)

		_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			Answers: []*genhighbay.DecisionSubmission{{
				DecisionKey: decisionKey,
				Answer:      genhighbay.NewDecisionChoiceCustomAnswer("Send alerts to team inbox."),
			}},
		})
		require.NoError(t, err)

		taken, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
		require.NoError(t, err)
		applying, ok := taken.Work.AsApplying()
		require.True(t, ok)

		nextEval := baseStudioSystemEval()
		nextEval.Decisions = []*genhighbay.StudioDecision{{
			Key:    decisionKey,
			Prompt: "How should alerts arrive?",
			Options: []*genhighbay.StudioDecisionOption{
				{Label: "Explore push notification", Draft: true},
				{Label: "Explore team inbox", Draft: true},
			},
		}}
		op2 := seedGuardOp(t, cp, strings.Repeat("2", 32), "draft-only-2", nextEval)
		bindSeededRefreshToAssignment(t, cp, guide, card.ChangeID, applying.UpdateID, applying.RequestRevision, op2)
		revised, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: applying.RequestRevision, Prompt: card.Prompt,
			RevisionNote:     "Added exploratory inbox option without finalized commitment yet.",
			StoryRefreshOpID: &op2, DesignUpdateID: &applying.UpdateID, Analysis: studioCP1RevisionAnalysis(card.Examples),
		})
		require.NoError(t, err)

		snap, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &revised.ChangeID})
		require.NoError(t, err)
		ans := findAnswerByKey(snap.DecisionAnswers, decisionKey)
		require.NotNil(t, ans)
		assert.Equal(t, decisionStatusPendingArchitect, ans.Status, "exploratory-only options must not reopen as options_updated")
	})

	t.Run("applied_answer_with_unchanged_finalized_options_reopens", func(t *testing.T) {
		t.Parallel()
		const optionLabel = "Dashboard banner"
		const originalWords = "Keep the dashboard banner with clear wording."
		const laterWords = "Send alerts by email instead."
		repo, _, cp := newStudioBuildHarness(t)
		readDraftForTest(t, cp)
		draft := studioTwoServiceModule(t)
		draft["docs/design/index.md"] += "\nNote: unchanged-opts-1\n"
		writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), draft)
		user := asCaller(studioOwner, CallerUser)
		guide := asCaller(studioOwner, CallerGuide)

		makeEval := func() *designeval.SystemEvaluation {
			ev := baseStudioSystemEval()
			ev.Decisions = []*genhighbay.StudioDecision{{
				Key:     decisionKey,
				FlowKey: ev.Flows[0].Key,
				Prompt:  "How should alerts arrive?",
				Options: []*genhighbay.StudioDecisionOption{{
					Label:              optionLabel,
					NoStructuralChange: true,
					Draft:              false,
					Commitment:         new("Show alerts as a dashboard banner."),
				}},
			}}
			return ev
		}
		op1 := seedGuardOp(t, cp, strings.Repeat("3", 32), "unchanged-opts-1", makeEval())
		card, err := proposeWithBriefFixture(t, cp, guide, "Send alerts.", &genhighbay.ProposeChangePayload{
			ChangeID: "guard-unchanged-opts", StoryRefreshOpID: &op1, Analysis: studioCP1Analysis(),
		})
		require.NoError(t, err)

		_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			Answers: []*genhighbay.DecisionSubmission{{
				DecisionKey: decisionKey,
				Answer:      genhighbay.NewDecisionChoiceCustomAnswer(originalWords),
			}},
		})
		require.NoError(t, err)

		taken, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
		require.NoError(t, err)
		applying, ok := taken.Work.AsApplying()
		require.True(t, ok)

		op2 := seedGuardOp(t, cp, strings.Repeat("4", 32), "unchanged-opts-2", makeEval())
		bindSeededRefreshToAssignment(t, cp, guide, card.ChangeID, applying.UpdateID, applying.RequestRevision, op2)
		revised, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: applying.RequestRevision, Prompt: card.Prompt,
			RevisionNote:     "Updated design prose while keeping finalized option unchanged.",
			StoryRefreshOpID: &op2, DesignUpdateID: &applying.UpdateID, Analysis: studioCP1RevisionAnalysis(card.Examples),
		})
		require.NoError(t, err)

		snap, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &revised.ChangeID})
		require.NoError(t, err)
		ans := findAnswerByKey(snap.DecisionAnswers, decisionKey)
		require.NotNil(t, ans)
		assert.Equal(t, decisionStatusOptionsUpdated, ans.Status, "applied DesignUpdate with unchanged finalized options must reopen for confirmation")
		assert.Equal(t, originalWords, ans.Answer)

		// The explicit choice names what the draft implements. Its earlier
		// custom Design update owns the words, not the option marker.
		_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
			ChangeID: revised.ChangeID, RequestRevision: revised.RequestRevision,
			Answers: []*genhighbay.DecisionSubmission{{
				DecisionKey: decisionKey, Answer: genhighbay.NewDecisionChoiceSelectedOption(optionLabel),
			}},
		})
		require.NoError(t, err)
		confirmed := readDecisionSnapshot(t, cp, user, revised.ChangeID, revised.RequestRevision)
		require.Len(t, confirmed.Decisions, 1)
		require.Len(t, confirmed.Decisions[0].Options, 1)
		assert.True(t, confirmed.Decisions[0].Options[0].InDraft, "the confirmed option belongs to this draft")

		// A later custom answer cannot change this revision while queued.
		// After applying the update, the new revision reflects the new answer.
		_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
			ChangeID: revised.ChangeID, RequestRevision: revised.RequestRevision,
			Answers: []*genhighbay.DecisionSubmission{{
				DecisionKey: decisionKey, Answer: genhighbay.NewDecisionChoiceCustomAnswer(laterWords),
			}},
		})
		require.NoError(t, err)
		queued := readDecisionSnapshot(t, cp, user, revised.ChangeID, revised.RequestRevision)
		assert.True(t, queued.Decisions[0].Options[0].InDraft, "a queued custom answer leaves the current draft marker")
		taken, err = cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: revised.ChangeID})
		require.NoError(t, err)
		later, ok := taken.Work.AsApplying()
		require.True(t, ok)
		op3 := seedGuardOp(t, cp, strings.Repeat("5", 32), "unchanged-opts-3", makeEval())
		bindSeededRefreshToAssignment(t, cp, guide, revised.ChangeID, later.UpdateID, later.RequestRevision, op3)
		current, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: revised.ChangeID, RequestRevision: later.RequestRevision, Prompt: revised.Prompt,
			RevisionNote:     "Offer a choice after receiving the new custom answer.",
			StoryRefreshOpID: &op3, DesignUpdateID: &later.UpdateID, Analysis: studioCP1RevisionAnalysis(revised.Examples),
		})
		require.NoError(t, err)
		updated := readDecisionSnapshot(t, cp, user, current.ChangeID, current.RequestRevision)
		assert.False(t, updated.Decisions[0].Options[0].InDraft, "the later applied custom answer names no option")
		savedLater := findAnswerByKey(updated.DecisionAnswers, decisionKey)
		require.NotNil(t, savedLater)
		assert.Equal(t, laterWords, savedLater.Answer)
		assert.Nil(t, savedLater.Commitment)
		assert.Equal(t, "blocked", updated.Agreement.State)
		workspace, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		assert.True(t, slices.ContainsFunc(workspace.Waiting, func(entry *genhighbay.WorkspaceAttention) bool {
			question, ok := entry.Request.AsQuestion()
			return ok && question.DecisionKey == decisionKey && question.RequestRevision == current.RequestRevision
		}), "Needs you lists the question from the later answer's revision")
		archived := readDecisionSnapshot(t, cp, user, revised.ChangeID, revised.RequestRevision)
		assert.True(t, archived.Decisions[0].Options[0].InDraft, "the earlier draft retains its confirmed choice")
		change, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: current.ChangeID})
		require.NoError(t, err)
		require.Len(t, change.DesignUpdates.Items, 2)
		assert.Equal(t, applying.UpdateID, change.DesignUpdates.Items[0].UpdateID)
		original, ok := change.DesignUpdates.Items[0].Input.AsAnswer()
		require.True(t, ok)
		require.Len(t, original.Choices, 1)
		assert.Equal(t, originalWords, original.Choices[0].Answer)
	})
}

// applyAssignedDesignFixture evaluates and publishes the prepared source for
// one update, including any edits the test makes as the Architect.
func applyAssignedDesignFixture(
	t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard, work *genhighbay.DesignUpdateWorkBranchApplying,
	edit ...func(map[string]string),
) *genhighbay.ProposedRevision {
	t.Helper()
	require.Equal(t, designUpdateAssignedRefresh, work.ApplyWith)
	guide := asCaller(studioOwner, CallerGuide)
	if len(edit) > 0 {
		input, err := os.OpenRoot(work.InputDirectory)
		require.NoError(t, err)
		files, err := designversion.ReadDraft(work.InputDirectory, input, "design")
		require.NoError(t, input.Close())
		require.NoError(t, err)
		for _, change := range edit {
			change(files)
		}
		writeWorkspaceFiles(t, work.InputDirectory, files)
	}
	op := mustRefreshDesignUpdate(t, cp, guide, card.ChangeID, work)
	revised, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: work.RequestRevision, Prompt: card.Prompt, RevisionNote: "Update the order notes.",
		StoryRefreshOpID: op.OpID, DesignUpdateID: &work.UpdateID, Analysis: studioCP1RevisionAnalysis(card.Examples),
	})
	require.NoError(t, err)
	require.NotNil(t, revised.ProposedRevision)
	return revised.ProposedRevision
}

// readDesignUpdateDocument reads Markdown through the exact Studio revision address.
func readDesignUpdateDocument(t *testing.T, cp *ControlPlane, changeID, revision, path string) string {
	t.Helper()
	result, err := cp.GetStudioSnapshot(asCaller(studioOwner, CallerUser), &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &changeID, RequestRevision: &revision,
	})
	require.NoError(t, err)
	require.NotNil(t, result.RequestRevision)
	require.Equal(t, revision, *result.RequestRevision)
	return result.DesignDocs.MarkdownFiles[path]
}

// waitingDesignUpdateIDs identifies the queued edits listed in Needs you.
func waitingDesignUpdateIDs(waiting []*genhighbay.WorkspaceAttention) []string {
	var ids []string
	for _, item := range waiting {
		if update, ok := item.Request.AsDesignUpdate(); ok {
			ids = append(ids, update.UpdateID)
		}
	}
	return ids
}
