// This file exercises Design updates through the store, Architect and document reads.
package controlplane

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designversion"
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
		opts.Checker, opts.CheckHelper = nil, nil
		options = *opts
	})
	files, evaluation, dependencies, module := studioTwoServiceDesign(t)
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
	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	working, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	require.Equal(t, first.UpdateID, working.UpdateID)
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
	reopened, err := New(options)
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
	appliedFirst := applyAssignedDesignFixture(t, reopened, repo, agreed, working)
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
	appliedSecond := applyAssignedDesignFixture(t, reopened, repo, agreed, working)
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
		ChangeID: agreed.ChangeID, UpdateID: third.UpdateID, Resolution: "use_user_edit",
	})
	require.NoError(t, err)
	assignment, err = reopened.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	working, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	result, err := os.ReadFile(filepath.Join(working.InputDirectory, document))
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(outside, "Retry once", "Retry twice", 1), string(result))
	appliedThird := applyAssignedDesignFixture(t, reopened, repo, agreed, working)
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

// TestDesignUpdateKeepsLaterEditAfterCancellation verifies that accepted edits
// retain their exact base. A second edit can apply without carrying an earlier
// cancelled change into the proposal.
func TestDesignUpdateKeepsLaterEditAfterCancellation(t *testing.T) {
	const document = "docs/design/notes.md"
	const original = "# Order notes\n\nTimeout 5 minutes.\n\nThe owner keeps receipts.\n\nRetry once.\n"
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.Checker, opts.CheckHelper = nil, nil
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
		opts.Checker, opts.CheckHelper = nil, nil
	})
	files, _, _, module := studioTwoServiceDesign(t)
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
	eval, err := cp.evaluator.EvaluateSystem(t.Context(), files, map[string]string{
		"go.mod": module, "go.sum": studioBuildSeed.goSum,
	})
	require.NoError(t, err)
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

	answer := &genhighbay.AnswerDecisionPayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, DecisionKey: decision,
		Answer: genhighbay.NewDecisionChoiceCustomAnswer(words),
	}
	snapshot, err := cp.AnswerDecision(user, answer)
	require.NoError(t, err)
	assert.Nil(t, findAnswerByKey(snapshot.DecisionAnswers, decision))
	_, err = cp.AnswerDecision(user, answer)
	require.NoError(t, err)
	saved, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	require.Len(t, saved.DesignUpdates.Items, 2)
	queued := saved.DesignUpdates.Items[1]
	choice, ok := queued.Input.AsAnswer()
	require.True(t, ok)
	assert.Equal(t, &genhighbay.DesignUpdateEditBranchAnswer{DecisionKey: decision, Answer: words, Selection: "custom_answer"}, choice)
	assert.Equal(t, genhighbay.DesignUpdateStateKindPending, queued.Status.Kind())

	first := applyAssignedDesignFixture(t, cp, repo, agreed, work)
	assignment, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	work, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, queued.UpdateID, work.UpdateID)
	assert.Equal(t, first.RequestRevision, work.RequestRevision)
	applied := applyAssignedDesignFixture(t, cp, repo, agreed, work, func(files map[string]string) {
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

	const reply = "Also notify the requester's supervisor."
	answer.RequestRevision = applied.RequestRevision
	answer.Answer = genhighbay.NewDecisionChoiceCustomAnswer(reply)
	_, err = cp.AnswerDecision(user, answer)
	require.NoError(t, err)
	assignment, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	work, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, waiting.UpdateID, work.UpdateID)
	acceptedInput, err := os.ReadFile(work.AcceptedInputPath)
	require.NoError(t, err)
	assert.Contains(t, string(acceptedInput), reply)
	saved, err = cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	assert.Len(t, saved.DesignUpdates.Items, 3, "replying to the Architect should resume the existing edit")
}

// applyAssignedDesignFixture uses the Architect's normal draft, refresh, and
// revision operations to publish the prepared source for one update.
func applyAssignedDesignFixture(
	t *testing.T, cp *ControlPlane, repo string, card *genhighbay.ChangeCard, work *genhighbay.DesignUpdateWorkBranchApplying,
	edit ...func(map[string]string),
) *genhighbay.ProposedRevision {
	t.Helper()
	guide := asCaller(studioOwner, CallerGuide)
	readDraftForTest(t, cp)
	input, err := os.OpenRoot(work.InputDirectory)
	require.NoError(t, err)
	files, err := designversion.ReadDraft(work.InputDirectory, input)
	require.NoError(t, input.Close())
	for _, change := range edit {
		change(files)
	}
	require.NoError(t, err)
	writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), files)
	op, err := cp.RefreshStory(guide)
	require.NoError(t, err)
	require.NotNil(t, op.OpID)
	var last *genhighbay.StoryRefresh
	require.Eventually(t, func() bool {
		var err error
		last, err = cp.GetStoryRefresh(guide)
		return err == nil && last.State != storyRefreshStateRunning
	}, time.Minute, 25*time.Millisecond)
	require.Equal(t, storyRefreshStateSucceeded, last.State, "%+v", last)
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
