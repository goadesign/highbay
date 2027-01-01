// This file exercises how a requested change holds Agreement and leaves the queue.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestDesignChangeRequestHoldsAgreementUntilWithdrawal submits a change to a
// saved step, checks that both Agreement readers see the same hold when the
// Architect cannot apply it, and verifies that the owner can withdraw it.
func TestDesignChangeRequestHoldsAgreementUntilWithdrawal(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{})
	owner := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	eval := baseStudioSystemEval()
	eval.Decisions = nil
	op := seedStudioRefreshOp(t, cp, studioOwner, "90000000000000000000000000000000", "change-request", eval)
	card, err := proposeWithBriefFixture(t, cp, guide, "Triage incoming incident reports.", &genhighbay.ProposeChangePayload{
		ChangeID: "incident-triage", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	input := genhighbay.SubmitDesignChangeRequestPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Subject: &genhighbay.DesignChangeSubject{
			Target: genhighbay.NewDesignChangeTargetStep(&genhighbay.DesignChangeTargetBranchStep{
				FlowKey: eval.Flows[0].Key, StepKey: "unrelated_step",
			}),
		},
		Text: "Delay the alert until the intake records it.", IdempotencyKey: "request-intake-order",
	}
	missingSubject := input
	missingSubject.Subject = nil
	_, err = cp.SubmitDesignChangeRequest(owner, &missingSubject)
	require.ErrorContains(t, err, "provide the proposal subject and the requested change")
	stale := input
	stale.RequestRevision = strings.Repeat("a", 64)
	_, err = cp.SubmitDesignChangeRequest(owner, &stale)
	require.ErrorContains(t, err, "the proposal changed; reopen it before requesting a change")
	_, err = cp.SubmitDesignChangeRequest(owner, &input)
	require.ErrorContains(t, err, "selected subject is not in this proposal")
	input.Subject.Target = genhighbay.NewDesignChangeTargetStep(&genhighbay.DesignChangeTargetBranchStep{
		FlowKey: eval.Flows[0].Key, StepKey: eval.Flows[0].Steps[0].Key,
	})
	update, err := cp.SubmitDesignChangeRequest(owner, &input)
	require.NoError(t, err)
	require.Equal(t, genhighbay.DesignUpdateStateKindPending, update.Status.Kind())
	request, ok := update.Input.AsChangeRequest()
	require.True(t, ok)
	assert.Equal(t, input.Text, request.Text)
	assert.Equal(t, input.Subject, request.Subject)
	assert.Equal(t, eval.Flows[0].Steps[0].Summary, request.SubjectTitle)
	require.NotNil(t, request.FlowTitle)
	assert.Equal(t, eval.Flows[0].Title, *request.FlowTitle)

	replayed, err := cp.SubmitDesignChangeRequest(owner, &input)
	require.NoError(t, err)
	assert.Equal(t, update.UpdateID, replayed.UpdateID)
	changed := input
	changed.Text = "Send another alert immediately."
	_, err = cp.SubmitDesignChangeRequest(owner, &changed)
	require.ErrorContains(t, err, "idempotency_key already identifies a different Design update")

	snapshot, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &card.ChangeID, RequestRevision: &card.RequestRevision,
	})
	require.NoError(t, err)
	require.NotNil(t, snapshot.Agreement)
	require.NotEmpty(t, snapshot.Agreement.Blockers)
	assert.Equal(t, "pending_design_updates", snapshot.Agreement.Blockers[0].Kind)
	assert.Equal(t, update.UpdateID, derefStr(snapshot.Agreement.Blockers[0].TargetKey))

	confirmation := &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true,
	}
	_, err = cp.ConfirmIntent(owner, confirmation)
	require.ErrorContains(t, err, "Pending Design updates must finish before you can agree")

	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, update.UpdateID, work.UpdateID)
	assert.Equal(t, card.RequestRevision, work.RequestRevision)
	_, err = cp.ReportDesignUpdateAttention(guide, &genhighbay.ReportDesignUpdateAttentionPayload{
		ChangeID: card.ChangeID, UpdateID: update.UpdateID, RequestRevision: work.RequestRevision,
		Attention: genhighbay.NewReportedDesignUpdateObstacleCannotApply(&genhighbay.ReportedDesignUpdateObstacleBranchCannotApply{
			Reason: "The current design already covers that behavior.",
		}),
	})
	require.NoError(t, err)
	waiting, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	action, ok := waiting.Work.AsWaiting()
	require.True(t, ok)
	assert.Equal(t, update.UpdateID, action.UpdateID)
	_, err = cp.ConfirmIntent(owner, confirmation)
	require.ErrorContains(t, err, "Pending Design updates must finish before you can agree")
	cancelled, err := cp.CancelDesignUpdate(owner, &genhighbay.CancelDesignUpdatePayload{
		ChangeID: card.ChangeID, UpdateID: update.UpdateID,
	})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.DesignUpdateStateKindCancelled, cancelled.Status.Kind())
	assert.NoDirExists(t, work.InputDirectory)

	_, err = cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Applied the change request.", DesignUpdateID: &update.UpdateID,
		StoryRefreshOpID: &op, Analysis: studioCP1RevisionAnalysis(card.Examples),
	})
	require.ErrorContains(t, err, "no Design update is assigned against that revision")
	agreed, err := confirmStudioFixture(t, cp, owner, confirmation)
	require.NoError(t, err)
	assert.Equal(t, StatusConfirmed, agreed.Status)
	stored, err := cp.GetChange(owner, &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, stored.DesignUpdates)
	assert.Equal(t, 0, stored.DesignUpdates.PendingCount)
	assert.Equal(t, []*genhighbay.DesignUpdate{cancelled}, stored.DesignUpdates.Items)

	replayed, err = cp.SubmitDesignChangeRequest(owner, &input)
	require.NoError(t, err)
	assert.Equal(t, cancelled, replayed)
}

// TestDesignChangeRequestRefreshUsesItsAssignment lets the Architect edit
// the assigned folder, reopens it after restart, and refuses its succeeded
// evaluation after withdrawal. The workspace draft is separate throughout.
func TestDesignChangeRequestRefreshUsesItsAssignment(t *testing.T) {
	hold := &spanHold{
		name: "highbay.controlplane.revise_change", started: make(chan struct{}), release: make(chan struct{}),
	}
	proposalHold := &spanHold{
		name: "highbay.controlplane.propose_change", started: make(chan struct{}), release: make(chan struct{}),
	}
	evaluationHold := &spanHold{
		name: "highbay.controlplane.run_story_refresh", started: make(chan struct{}), release: make(chan struct{}),
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(hold), sdktrace.WithSpanProcessor(proposalHold), sdktrace.WithSpanProcessor(evaluationHold),
	)
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	var reopen Options
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.TracerProvider = provider
		reopen = *opts
	})
	owner := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	readDraftForTest(t, cp)
	projectDraft := filepath.Join(repo, draftFolderName)
	files := studioTwoServiceModule(t)
	writeWorkspaceFiles(t, projectDraft, files)
	ordinary := mustRefreshStory(t, cp, guide)
	card, err := proposeWithBriefFixture(t, cp, guide, "Explain overlapping pings.", &genhighbay.ProposeChangePayload{
		ChangeID: "overlapping-pings", StoryRefreshOpID: ordinary.OpID, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)

	update, err := cp.SubmitDesignChangeRequest(owner, &genhighbay.SubmitDesignChangeRequestPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Text: "Document what happens when two requests overlap.", IdempotencyKey: "overlap",
		Subject: &genhighbay.DesignChangeSubject{Target: genhighbay.NewDesignChangeTargetScope(&genhighbay.DesignChangeScope{})},
	})
	require.NoError(t, err)
	take := &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID}
	assigned, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	work, ok := assigned.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, "refresh_design_update_then_revise_change", work.ApplyWith)
	const path = "docs/design/alpha.md"
	draftText, err := os.ReadFile(filepath.Join(projectDraft, path))
	require.NoError(t, err)
	payload := &genhighbay.RefreshDesignUpdatePayload{
		ChangeID: card.ChangeID, UpdateID: work.UpdateID, RequestRevision: work.RequestRevision,
	}
	proposal := &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Document overlapping requests.", DesignUpdateID: &update.UpdateID,
		Analysis: studioCP1RevisionAnalysis(card.Examples),
	}
	_, err = cp.ReviseChange(guide, proposal)
	require.ErrorContains(t, err, "call refresh_design_update on the assigned source before proposing the result")

	// Moving the assigned folder away and putting it back tests the source
	// identity checks without changing the accepted request or its inputs.
	movedSource := filepath.Join(filepath.Dir(work.InputDirectory), "held-source")
	require.NoError(t, os.Rename(work.InputDirectory, movedSource))
	_, err = cp.RefreshDesignUpdate(guide, payload)
	require.ErrorContains(t, err, "the assigned source folder is no longer available")
	require.NoError(t, os.Rename(movedSource, work.InputDirectory))
	ordinaryOnly := string(draftText) + "\nThis wording was written in the ordinary draft.\n"
	writeWorkspaceFiles(t, projectDraft, map[string]string{path: ordinaryOnly})
	_, err = cp.RefreshDesignUpdate(guide, payload)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	untouchedSource, err := cp.RefreshDesignUpdate(guide, payload)
	require.NoError(t, err)
	require.Equal(t, storyRefreshStateSucceeded, untouchedSource.State, "%+v", untouchedSource)
	proposal.StoryRefreshOpID = untouchedSource.OpID
	provenanceBefore, _, err := cp.cards.loadMadeFrom()
	require.NoError(t, err)
	_, err = cp.ReviseChange(guide, proposal)
	require.ErrorContains(t, err, "the evaluated source has no changes from the assigned proposal")
	provenanceAfter, _, err := cp.cards.loadMadeFrom()
	require.NoError(t, err)
	assert.Equal(t, provenanceBefore, provenanceAfter)
	held, err := cp.GetChange(owner, &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, held.RequestRevision)
	require.Len(t, held.DesignUpdates.Items, 1)
	assert.Equal(t, genhighbay.DesignUpdateStateKindApplying, held.DesignUpdates.Items[0].Status.Kind())
	assert.Equal(t, 1, held.DesignUpdates.PendingCount)
	ordinaryAfterRejection, err := os.ReadFile(filepath.Join(projectDraft, path))
	require.NoError(t, err)
	assert.Equal(t, ordinaryOnly, string(ordinaryAfterRejection))
	writeWorkspaceFiles(t, projectDraft, map[string]string{path: string(draftText)})

	principal, _ := PrincipalFromContext(guide)
	target := designUpdateRefreshTarget{changeID: card.ChangeID, updateID: work.UpdateID, revision: work.RequestRevision}
	snapshot, err := cp.adoptStoryRefreshFrom(principal, *untouchedSource.OpID, target)
	require.NoError(t, err)
	require.NotNil(t, snapshot.assignment)
	mismatched := *snapshot.assignment
	mismatched.opID = "other-evaluation"
	cp.mu.Lock()
	verifyErr := cp.verifyAssignedStoryRefresh(t.Context(), &mismatched)
	cp.mu.Unlock()
	require.ErrorContains(t, verifyErr, "the assigned evaluation changed")
	require.NoError(t, os.Rename(work.InputDirectory, movedSource))
	require.NoError(t, os.Mkdir(work.InputDirectory, 0o700))
	cp.mu.Lock()
	verifyErr = cp.verifyAssignedStoryRefresh(t.Context(), snapshot.assignment)
	cp.mu.Unlock()
	require.ErrorContains(t, verifyErr, "the assigned source folder changed")
	require.NoError(t, os.Remove(work.InputDirectory))
	require.NoError(t, os.Rename(movedSource, work.InputDirectory))

	written := string(draftText) + "\nThe service receives overlapping requests independently.\n"
	writeWorkspaceFiles(t, work.InputDirectory, map[string]string{path: written})

	require.NoError(t, cp.Close())
	cp, err = newControlPlaneFixture(reopen)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	resumed, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	resumedWork, ok := resumed.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, work.InputDirectory, resumedWork.InputDirectory)
	result, err := cp.RefreshDesignUpdate(guide, payload)
	require.NoError(t, err)
	require.NotNil(t, result.OpID)
	cp.work.wait(storyRefreshWork)
	replayed, err := cp.RefreshDesignUpdate(guide, payload)
	require.NoError(t, err)
	require.Equal(t, storyRefreshStateSucceeded, replayed.State, "%+v", replayed)
	assert.Equal(t, result.OpID, replayed.OpID)
	assert.Equal(t, work.InputDirectory, replayed.DraftFolder)
	ordinaryAfter, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	assert.Equal(t, storyRefreshStateNone, ordinaryAfter.State)

	heldEdit := &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Update the specification.", DesignUpdateID: &update.UpdateID,
		StoryRefreshOpID: replayed.OpID, Analysis: studioCP1RevisionAnalysis(card.Examples),
	}
	hold.armed.Store(true)
	publishing := hold.run(t, func() error {
		_, err := cp.ReviseChange(guide, heldEdit)
		return err
	})
	_, err = cp.CancelDesignUpdate(owner, &genhighbay.CancelDesignUpdatePayload{
		ChangeID: card.ChangeID, UpdateID: update.UpdateID,
	})
	require.NoError(t, err)
	hold.releaseOnce()
	hold.armed.Store(false)
	require.ErrorContains(t, awaitHeld(t, publishing), "no Design update is assigned")
	_, err = cp.RefreshDesignUpdate(guide, payload)
	require.ErrorContains(t, err, "no longer assigned")
	assert.NoDirExists(t, work.InputDirectory)
	after, err := os.ReadFile(filepath.Join(projectDraft, path))
	require.NoError(t, err)
	assert.Equal(t, draftText, after)

	replacement, err := cp.SubmitDesignChangeRequest(owner, &genhighbay.SubmitDesignChangeRequestPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Text: "Document how the intake handles concurrent pings.", IdempotencyKey: "concurrent-pings",
		Subject: &genhighbay.DesignChangeSubject{Target: genhighbay.NewDesignChangeTargetScope(&genhighbay.DesignChangeScope{})},
	})
	require.NoError(t, err)
	nextAssignment, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	nextWork, ok := nextAssignment.Work.AsApplying()
	require.True(t, ok)

	// Stopping after writing the draft handoff but before saving the card must
	// never transfer edits from an assignment that is still in progress.
	cp.draftMu.Lock()
	cp.mu.Lock()
	pending := pendingDraftRequest{
		ChangeID: card.ChangeID, UpdateID: replacement.UpdateID, Revision: strings.Repeat("a", 64),
	}
	_, stageErr := cp.stageDraftRequest(pending)
	pending.Revision = strings.Repeat("b", 64)
	_, anotherStageErr := cp.stageDraftRequest(pending)
	cp.mu.Unlock()
	cp.draftMu.Unlock()
	require.NoError(t, stageErr)
	require.ErrorContains(t, anotherStageErr, "call update_draft to finish the saved draft update before publishing")
	require.NoError(t, cp.Close())
	cp, err = newControlPlaneFixture(reopen)
	require.NoError(t, err)
	untouched, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	require.Empty(t, untouched.ToCorrect)
	afterRejectedSave, err := os.ReadFile(filepath.Join(projectDraft, path))
	require.NoError(t, err)
	assert.Equal(t, draftText, afterRejectedSave)

	edit := &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Document concurrent pings.", DesignUpdateID: &replacement.UpdateID,
		StoryRefreshOpID: replayed.OpID, Analysis: studioCP1RevisionAnalysis(card.Examples),
	}
	_, err = cp.ReviseChange(guide, edit)
	require.ErrorContains(t, err, "current evaluation of this Design update assignment")

	writeWorkspaceFiles(t, nextWork.InputDirectory, map[string]string{path: written})
	payload.UpdateID = replacement.UpdateID
	_, err = cp.RefreshDesignUpdate(guide, payload)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	checked, err := cp.RefreshDesignUpdate(guide, payload)
	require.NoError(t, err)
	require.Equal(t, storyRefreshStateSucceeded, checked.State, "%+v", checked)
	// A proposal may have selected the ordinary evaluation while another
	// operation is about to save an assigned edit to the same draft.
	oldOp := seedStoryRefreshForTest(t, cp, studioOwner, storyRefreshStateSucceeded, nil, "")
	saveBriefFixture(t, cp, studioOwner, "beta-note", "Describe the local Beta note.")
	proposalHold.armed.Store(true)
	proposing := proposalHold.run(t, func() error {
		_, err := cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
			ChangeID: "beta-note", StoryRefreshOpID: &oldOp, Analysis: studioCP1Analysis(),
		})
		return err
	})
	const betaDoc = "docs/design/beta.md"
	betaText := files[betaDoc] + "\nThe guide is drafting an unrelated Beta note.\n"
	writeWorkspaceFiles(t, projectDraft, map[string]string{betaDoc: betaText})
	evaluationHold.armed.Store(true)
	evaluating := evaluationHold.run(t, func() error {
		_, err := cp.RefreshStory(guide)
		return err
	})
	running, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	require.Equal(t, storyRefreshStateRunning, running.State)
	require.NotNil(t, running.OpID)
	edit.StoryRefreshOpID = checked.OpID

	// A card write that fails before publication leaves the ordinary work
	// running. Clearing the staged request does not copy the assigned edit.
	blocked := filepath.Join(cp.cards.dir, stagingFile)
	require.NoError(t, os.Mkdir(blocked, 0o700))
	_, err = cp.ReviseChange(guide, edit)
	require.NoError(t, os.Remove(blocked))
	require.ErrorContains(t, err, "save change card")
	stillRunning, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	assert.Equal(t, running.OpID, stillRunning.OpID)
	cleared, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	assert.Empty(t, cleared.Taken)
	assert.Empty(t, cleared.Merged)
	assert.Empty(t, cleared.ToCorrect)

	revised, err := cp.ReviseChange(guide, edit)
	require.NoError(t, err)
	assert.NotEqual(t, card.RequestRevision, revised.RequestRevision)
	proposalHold.releaseOnce()
	assert.ErrorContains(t, awaitHeld(t, proposing), ordinaryDraftRefreshChanged)
	_, err = cp.GetChange(owner, &genhighbay.GetChangePayload{ChangeID: "beta-note"})
	assertRefused(t, err, "not_found")
	evaluationHold.releaseOnce()
	if err := awaitHeld(t, evaluating); err != nil {
		assert.ErrorContains(t, err, ordinaryDraftRefreshChanged)
	}
	cp.work.wait(storyRefreshWork)
	retired, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	assert.Equal(t, storyRefreshStateNone, retired.State)
	_, err = cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: revised.RequestRevision, Prompt: revised.Prompt,
		RevisionNote: "Describe the local Beta note.", StoryRefreshOpID: running.OpID,
		Analysis: studioCP1RevisionAnalysis(revised.Examples),
	})
	require.ErrorContains(t, err, "call refresh_story")
	_, err = cp.CancelDesignUpdate(owner, &genhighbay.CancelDesignUpdatePayload{
		ChangeID: card.ChangeID, UpdateID: replacement.UpdateID,
	})
	require.ErrorContains(t, err, "already included this request in a saved proposal")
	saved := loadMetadataRecord(t, cp, card.ChangeID)
	assert.Equal(t, genhighbay.DesignUpdateStateKindApplied, saved.designUpdate(replacement.UpdateID).Item.Status.Kind())
	savedFiles, _, err := cp.cards.readDesignCommit(t.Context(), saved.designCommit)
	require.NoError(t, err)
	assert.Contains(t, savedFiles[path], "The service receives overlapping requests independently.")
	assert.NoDirExists(t, nextWork.InputDirectory)

	// A concurrent edit to the same place in the ordinary draft requires the
	// Architect's choice before a later request can finish this handoff.
	overlap := string(draftText) + "\nThe ordinary draft deliberately describes a different result.\n"
	writeWorkspaceFiles(t, projectDraft, map[string]string{path: overlap})
	err = cp.finishPriorDraftRequest(guide)
	require.ErrorContains(t, err, "call update_draft to correct the saved draft update before publishing")
	stillOverlapping, err := os.ReadFile(filepath.Join(projectDraft, path))
	require.NoError(t, err)
	assert.Equal(t, overlap, string(stillOverlapping))
	writeWorkspaceFiles(t, projectDraft, map[string]string{path: string(draftText)})

	// Stop after the atomic file replacement but before advancing the handoff.
	provenance, _, err := cp.cards.loadMadeFrom()
	require.NoError(t, err)
	require.NotNil(t, provenance.Request)
	require.Equal(t, revised.RequestRevision, provenance.Request.Revision)
	before := requestDraftVersion(path, requestDraftFile{text: string(draftText), found: true}, true)
	afterVersion := requestDraftVersion(path, requestDraftFile{text: savedFiles[path], found: true}, true)
	provenance.Write++
	provenance.Pending = &pendingDraftWrite{File: path, Before: before, OutsideVersion: afterVersion, Result: afterVersion}
	require.NoError(t, cp.cards.saveMadeFrom(provenance))
	draftRoot, err := os.OpenRoot(projectDraft)
	require.NoError(t, err)
	require.NoError(t, writeUpdatedDraftFile(draftRoot, path, savedFiles[path], afterVersion))
	require.NoError(t, draftRoot.Close())

	require.NoError(t, cp.Close())
	cp, err = newControlPlaneFixture(reopen)
	require.NoError(t, err)

	// Another scoped request can publish before the next ordinary draft edit.
	// Its publication finishes the earlier interrupted copy and then records
	// a handoff from that exact proposal to its successor.
	followUp, err := cp.SubmitDesignChangeRequest(owner, &genhighbay.SubmitDesignChangeRequestPayload{
		ChangeID: card.ChangeID, RequestRevision: revised.RequestRevision,
		Text: "Clarify which request keeps its original order.", IdempotencyKey: "keep-order",
		Subject: &genhighbay.DesignChangeSubject{Target: genhighbay.NewDesignChangeTargetScope(&genhighbay.DesignChangeScope{})},
	})
	require.NoError(t, err)
	followUpAssignment, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	followUpWork, ok := followUpAssignment.Work.AsApplying()
	require.True(t, ok)
	const secondEdit = "The earlier request keeps its original place."
	writeWorkspaceFiles(t, followUpWork.InputDirectory, map[string]string{path: savedFiles[path] + "\n" + secondEdit + "\n"})
	followUpRefresh := &genhighbay.RefreshDesignUpdatePayload{
		ChangeID: card.ChangeID, UpdateID: followUp.UpdateID, RequestRevision: revised.RequestRevision,
	}
	_, err = cp.RefreshDesignUpdate(guide, followUpRefresh)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	followUpCheck, err := cp.RefreshDesignUpdate(guide, followUpRefresh)
	require.NoError(t, err)
	require.Equal(t, storyRefreshStateSucceeded, followUpCheck.State, "%+v", followUpCheck)
	_, err = cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: revised.RequestRevision, Prompt: revised.Prompt,
		RevisionNote: "Keep the earlier request in its original order.", DesignUpdateID: &followUp.UpdateID,
		StoryRefreshOpID: followUpCheck.OpID, Analysis: studioCP1RevisionAnalysis(revised.Examples),
	})
	require.NoError(t, err)

	draftUpdate, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	require.Empty(t, draftUpdate.ToCorrect)
	// An ordinary edit continues from the saved proposal and keeps work the
	// Architect had already started elsewhere in the draft.
	continued, _ := readDraftForTest(t, cp)
	assert.Contains(t, continued[path], "The service receives overlapping requests independently.")
	assert.Equal(t, 1, strings.Count(continued[path], "The service receives overlapping requests independently."))
	assert.Contains(t, continued[path], secondEdit)
	assert.Equal(t, betaText, continued[betaDoc])
	provenance, _, err = cp.cards.loadMadeFrom()
	require.NoError(t, err)
	assert.Nil(t, provenance.Request)
	assert.Nil(t, provenance.Pending)
	assert.NotContains(t, provenance.Taken, path)

	// A later ordinary edit can deliberately remove the saved wording.
	// Updating again after a reopen may not replay the completed handoff.
	writeWorkspaceFiles(t, projectDraft, map[string]string{path: string(draftText)})
	require.NoError(t, cp.Close())
	cp, err = newControlPlaneFixture(reopen)
	require.NoError(t, err)
	again, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	require.Empty(t, again.ToCorrect)
	draftAfterRevert, _ := readDraftForTest(t, cp)
	assert.Equal(t, string(draftText), draftAfterRevert[path])
	assert.Equal(t, betaText, draftAfterRevert[betaDoc])
}

// TestRequestDraftEditMergesIndependentLines checks that an ordinary edit in
// the same file survives, and an overlapping edit leaves both versions visible.
func TestRequestDraftEditMergesIndependentLines(t *testing.T) {
	t.Parallel()
	const path = "docs/design/notes.md"
	base := requestDraftFile{text: "# Intake\n\nRecord the time.\n\n## Notices\n\nSend a notice.\n", found: true}
	after := requestDraftFile{text: strings.Replace(base.text, "Send a notice.", "Send one notice.", 1), found: true}
	local := requestDraftFile{text: strings.Replace(base.text, "Record the time.", "Record the local time.", 1), found: true}
	edit, err := prepareRequestDraftEdit(t.Context(), path, "design", local, base, after, nil)
	require.NoError(t, err)
	require.Empty(t, edit.problem)
	assert.True(t, edit.merged)
	assert.Contains(t, edit.next.text, "Record the local time.")
	assert.Contains(t, edit.next.text, "Send one notice.")

	local.text = strings.Replace(base.text, "Send a notice.", "Record the notice.", 1)
	edit, err = prepareRequestDraftEdit(t.Context(), path, "design", local, base, after, nil)
	require.NoError(t, err)
	assert.Contains(t, edit.problem, "changed the same lines")
	assert.Contains(t, edit.next.text, "Record the notice.")
	assert.Contains(t, edit.next.text, "Send one notice.")
	assert.Contains(t, edit.next.text, ">>>>>>> saved proposal")
}

// TestDecliningProposalKeepsChangeRequest verifies that the owner can decline
// a replacement proposal without withdrawing a request they made on it.
func TestDecliningProposalKeepsChangeRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		removedStep bool
	}{
		{name: "subject still exists"},
		{name: "subject was introduced by the declined proposal", removedStep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
			owner := asCaller(studioOwner, CallerUser)
			guide := asCaller(studioOwner, CallerGuide)
			first := baseStudioSystemEval()
			first.Decisions = nil
			op := seedStudioRefreshOp(t, cp, studioOwner, "91000000000000000000000000000001", "first", first)
			card, err := proposeWithBriefFixture(t, cp, guide, "Triage incident reports.", &genhighbay.ProposeChangePayload{
				ChangeID: "incident-review", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
			})
			require.NoError(t, err)
			agreed, err := confirmStudioFixture(t, cp, owner, &genhighbay.ConfirmIntentPayload{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
				Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true,
			})
			require.NoError(t, err)

			second := baseStudioSystemEval()
			second.Decisions = nil
			flow := second.Flows[0]
			flow.Title = "Review delivery failures"
			flow.Steps[0].Summary = "Record the delivery report"
			requestedStep := flow.Steps[0].Key
			requestedTitle := flow.Steps[0].Summary
			if tc.removedStep {
				requestedStep = "notify_owner"
				requestedTitle = "Notify the incident owner"
				flow.Steps = append(flow.Steps, &genhighbay.StudioFlowStep{
					Key: requestedStep, Kind: "reaction", Summary: requestedTitle,
				})
			}
			op = seedStudioRefreshOp(t, cp, studioOwner, "91000000000000000000000000000002", "second", second)
			revised, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
				ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
				RevisionNote: "Clarify incident triage.", StoryRefreshOpID: &op,
				Analysis: studioCP1RevisionAnalysis(agreed.Examples),
			})
			require.NoError(t, err)
			require.NotNil(t, revised.ProposedRevision)
			proposal := revised.ProposedRevision.RequestRevision
			input := &genhighbay.SubmitDesignChangeRequestPayload{
				ChangeID: agreed.ChangeID, RequestRevision: proposal, Text: "Explain what happens when delivery fails.",
				IdempotencyKey: "delivery-failure",
				Subject: &genhighbay.DesignChangeSubject{Target: genhighbay.NewDesignChangeTargetStep(
					&genhighbay.DesignChangeTargetBranchStep{FlowKey: flow.Key, StepKey: requestedStep},
				)},
			}
			update, err := cp.SubmitDesignChangeRequest(owner, input)
			require.NoError(t, err)
			request, ok := update.Input.AsChangeRequest()
			require.True(t, ok)
			assert.Equal(t, requestedTitle, request.SubjectTitle)
			require.NotNil(t, request.FlowTitle)
			assert.Equal(t, flow.Title, *request.FlowTitle)
			initialTask, err := cp.NextArchitectTask(t.Context())
			require.NoError(t, err)
			require.Equal(t, update.UpdateID, initialTask.UpdateID)
			take := &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID}
			assignment, err := cp.TakeDesignUpdate(guide, take)
			require.NoError(t, err)
			oldWork, ok := assignment.Work.AsApplying()
			require.True(t, ok)

			_, err = cp.DeclineRevision(owner, &genhighbay.DeclineRevisionPayload{
				ChangeID: agreed.ChangeID, RequestRevision: proposal,
			})
			require.NoError(t, err)
			assert.NoDirExists(t, oldWork.InputDirectory)
			stillAgreed, err := cp.GetChange(owner, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
			require.NoError(t, err)
			assert.Equal(t, agreed.RequestRevision, stillAgreed.RequestRevision)
			assert.Nil(t, stillAgreed.ProposedRevision)
			require.NotNil(t, stillAgreed.DesignUpdates)
			require.Len(t, stillAgreed.DesignUpdates.Items, 1)
			retained := stillAgreed.DesignUpdates.Items[0]
			assert.Equal(t, update.UpdateID, retained.UpdateID)
			assert.Equal(t, update.Base, retained.Base)
			assert.Equal(t, update.Input, retained.Input)
			original, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{
				ChangeID: &agreed.ChangeID, RequestRevision: &proposal,
			})
			require.NoError(t, err)
			require.NotEmpty(t, original.Flows)
			assert.Equal(t, flow.Title, original.Flows[0].Title)
			assert.True(t, slices.ContainsFunc(original.Flows[0].Steps, func(step *genhighbay.StudioFlowStep) bool {
				return step.Key == requestedStep && step.Summary == requestedTitle
			}))

			returnedTask, err := cp.NextArchitectTask(t.Context())
			require.NoError(t, err)
			assignment, err = cp.TakeDesignUpdate(guide, take)
			require.NoError(t, err)
			if tc.removedStep {
				attention, ok := retained.Status.AsNeedsAttention()
				require.True(t, ok)
				assert.Equal(t, genhighbay.DesignUpdateObstacleKindCannotApply, attention.Attention.Kind())
				assert.Equal(t, genhighbay.DesignUpdateWorkKindWaiting, assignment.Work.Kind())
			} else {
				assert.Equal(t, genhighbay.DesignUpdateStateKindPending, retained.Status.Kind())
				assert.NotEqual(t, initialTask, returnedTask, "the declined proposal's update returns as a new task")
				assert.Equal(t, update.UpdateID, returnedTask.UpdateID)
				work, ok := assignment.Work.AsApplying()
				require.True(t, ok)
				assert.Equal(t, update.UpdateID, work.UpdateID)
				assert.Equal(t, agreed.RequestRevision, work.RequestRevision)
				assert.NotEqual(t, oldWork.InputDirectory, work.InputDirectory)
			}
			withdrawn, err := cp.CancelDesignUpdate(owner, &genhighbay.CancelDesignUpdatePayload{
				ChangeID: agreed.ChangeID, UpdateID: update.UpdateID,
			})
			require.NoError(t, err)
			replayed, err := cp.SubmitDesignChangeRequest(owner, input)
			require.NoError(t, err)
			assert.Equal(t, withdrawn, replayed)
			changed := *input
			changed.Text = "Send it again after a failure."
			_, err = cp.SubmitDesignChangeRequest(owner, &changed)
			require.ErrorContains(t, err, "idempotency_key already identifies a different Design update")
		})
	}
}
