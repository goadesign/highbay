// These tests exercise the exact overlap result and the assigned input reads.
package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDesignOverlapDistinguishesAbsence ensures a delete never masquerades
// as an empty file, including when the two sides add different first files.
func TestDesignOverlapDistinguishesAbsence(t *testing.T) {
	t.Parallel()
	absent := designFile{}
	empty := designFile{present: true}
	edited := designFile{present: true, text: "after\n"}
	before := designFile{present: true, text: "before\n"}
	for _, tc := range []struct {
		name                    string
		base, current, incoming designFile
		starting                designFile
		overlap                 bool
		effect                  string
	}{
		{"delete empty base while proposal edits it", empty, edited, absent, absent, true, "deleted"},
		{"delete while proposal empties file", before, empty, absent, absent, true, "deleted"},
		{"edit empty base while proposal deletes it", empty, absent, edited, edited, true, "restored_file"},
		{"empty a file while proposal deletes it", before, absent, empty, empty, true, "restored_empty_file"},
		{"add an empty file while proposal adds text", absent, edited, empty, empty, true, "empty_file"},
		{"add different text at the same path", absent, before, edited, edited, true, "replaced_file"},
		{"fast forward from untouched empty file", empty, empty, absent, absent, false, ""},
		{"keep an empty proposal when update makes no edit", before, empty, before, empty, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			starting, overlap, err := reconcileDesignFile(t.Context(), tc.base, tc.current, tc.incoming)
			require.NoError(t, err)
			assert.Equal(t, tc.starting, starting)
			assert.Equal(t, tc.overlap, overlap)
			if overlap {
				files := designOverlaps{files: map[string]*designOverlap{"design/flows.go": {
					current: tc.current, starting: starting, conflicted: true, replaced: !tc.base.present,
					sources: []designOverlapSource{{name: "Source", before: tc.base, after: tc.incoming}},
				}}}
				review, unavailable := files.review(strings.Repeat("a", 64))
				require.Nil(t, unavailable)
				require.Len(t, review.Files, 1)
				assert.Equal(t, tc.effect, review.Files[0].StartingResult)
			}
		})
	}
}

// TestDesignMarkdownOverlapKeepsPresence validates generated sections without
// letting them turn a removal into a file or change the meaning of empty text.
func TestDesignMarkdownOverlapKeepsPresence(t *testing.T) {
	t.Parallel()
	const path = "docs/design/index.md"
	const prose = "# System\n"
	withVerification, err := designversion.ReplaceGeneratedMarkdown(prose, "verification", "Checks passed.", "")
	require.NoError(t, err)
	empty := designFile{present: true}
	var overlaps designOverlaps

	files := map[string]string{}
	require.NoError(t, overlaps.apply(t.Context(), files, path, "Project commit",
		designFile{text: prose, present: true}, designFile{text: withVerification, present: true},
		[2]string{"", withVerification},
	))
	assert.NotContains(t, files, path, "generated sections cannot restore an intentionally removed file")
	review, unavailable := overlaps.review(strings.Repeat("a", 64))
	assert.Nil(t, review)
	assert.Nil(t, unavailable)

	files[path] = ""
	require.NoError(t, overlaps.apply(t.Context(), files, path, "Project commit", designFile{}, empty, [2]string{}))
	assert.Equal(t, empty, designFileAt(files, path))
	review, unavailable = overlaps.review(strings.Repeat("a", 64))
	assert.Nil(t, review)
	assert.Nil(t, unavailable)

	const malformed = prose + "\n<!-- highbay:generated verification -->\nMissing closing marker.\n"
	files[path] = malformed
	err = overlaps.apply(t.Context(), files, path, "Project commit", empty, empty, [2]string{malformed, ""})
	assert.ErrorIs(t, err, designversion.ErrInvalidGeneratedMarkdown)
	assert.Equal(t, malformed, files[path], "a refusal leaves the exact file intact")
}

// TestDesignOverlapPagesLargeText proves that inline omission leaves every
// byte readable through scoped continuations, including a split UTF-8 rune.
func TestDesignOverlapPagesLargeText(t *testing.T) {
	t.Parallel()
	file := designFile{
		present: true, text: "a" + strings.Repeat("界", browserFileTextLimit) + "\n",
	}
	assert.Equal(t, genhighbay.FileTextOmission("too_large"), file.browserVersion().omitted)
	var complete strings.Builder
	var cursor *string
	for {
		page, err := pageOverlapText(file, cursor, "original")
		require.NoError(t, err)
		text, ok := page.Content.Content.AsText()
		require.True(t, ok)
		require.LessOrEqual(t, len(text), designEvidencePageBytes)
		require.Equal(t, len(file.text), page.TotalBytes)
		complete.WriteString(string(text))
		cursor = page.NextCursor
		if cursor == nil {
			break
		}
		_, err = pageOverlapText(file, cursor, "different-assignment")
		assertRefused(t, err, "conflict")
	}
	assert.Equal(t, file.text, complete.String())
}

// TestUnreadableOverlapCanStopAfterRestart checks that the owner can stop a
// review of unreadable bytes and still read the submitted edit in History.
func TestUnreadableOverlapCanStopAfterRestart(t *testing.T) {
	t.Parallel()
	const document = "docs/design/notes.md"
	const currentText = "# Order notes\n\nRetry twice.\n"
	const savedText = "# Order notes\n\nWait two minutes between retries.\n"
	var options Options
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) { options = *opts })
	files, evaluation, dependencies, module := studioTwoServiceDesign(t)
	_, files["go.sum"] = studioManifests(t)
	files[document] = "# Order notes\n\nRetry\x00once.\n"
	card := confirmStudioChange(t, cp, "unreadable-overlap", productionBuildGit(t, repo, "rev-parse", "HEAD"), files, module, dependencies, evaluation)
	owner, guide := asCaller(studioOwner, CallerUser), asCaller(studioOwner, CallerGuide)
	base := designRevisionBase(card.RequestRevision)
	take := &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID}
	_, err := cp.SubmitDesignUpdate(owner, &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: card.ChangeID, Base: base, Path: document, Markdown: currentText, IdempotencyKey: "clean-doc",
	})
	require.NoError(t, err)
	work, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	assignment, ok := work.Work.AsApplying()
	require.True(t, ok)
	current := applyAssignedDesignFixture(t, cp, card, assignment)
	update, err := cp.SubmitDesignUpdate(owner, &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: card.ChangeID, Base: base, Path: document, Markdown: savedText, IdempotencyKey: "other-edit",
	})
	require.NoError(t, err)
	work, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	waiting, ok := work.Work.AsWaiting()
	require.True(t, ok)
	require.Equal(t, update.UpdateID, waiting.UpdateID)

	require.NoError(t, cp.Close())
	reopened, err := newControlPlaneFixture(options)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	read := &genhighbay.GetChangePayload{ChangeID: card.ChangeID}
	saved, err := reopened.GetChange(owner, read)
	require.NoError(t, err)
	require.Len(t, saved.DesignUpdates.Items, 2)
	attention, ok := saved.DesignUpdates.Items[1].Status.AsNeedsAttention()
	require.True(t, ok)
	unavailable, ok := attention.Attention.AsConflictUnavailable()
	require.True(t, ok)
	assert.Equal(t, current.RequestRevision, unavailable.RequestRevision)
	require.NotNil(t, unavailable.Path)
	assert.Equal(t, document, *unavailable.Path)
	choice := &genhighbay.ResolveDesignUpdatePayload{
		ChangeID: card.ChangeID, UpdateID: update.UpdateID, RequestRevision: current.RequestRevision, Resolution: "proceed",
	}
	_, err = reopened.ResolveDesignUpdate(owner, choice)
	assertRefused(t, err, "conflict")
	choice.Resolution = "stop"
	stale := *choice
	stale.RequestRevision = card.RequestRevision
	_, err = reopened.ResolveDesignUpdate(owner, &stale)
	assertRefused(t, err, "conflict")
	_, err = reopened.ResolveDesignUpdate(owner, choice)
	require.NoError(t, err)
	saved, err = reopened.GetChange(owner, read)
	require.NoError(t, err)
	require.Len(t, saved.DesignUpdates.Items, 2)
	stopped := saved.DesignUpdates.Items[1]
	assert.Equal(t, update.UpdateID, stopped.UpdateID)
	assert.Equal(t, genhighbay.DesignUpdateStateKindNotApplied, stopped.Status.Kind())
	edit, ok := stopped.Input.AsDocumentEdit()
	require.True(t, ok)
	assert.Equal(t, savedText, edit.Markdown)
	assert.Equal(t, currentText, readDesignUpdateDocument(t, reopened, card.ChangeID, current.RequestRevision, document))
}

// TestDesignUpdateDropsSupersededOverlapFromAssignment verifies that a newer
// proposal containing the edit cannot advertise source versions from an older review.
func TestDesignUpdateDropsSupersededOverlapFromAssignment(t *testing.T) {
	t.Parallel()
	const path = "docs/design/retry.md"
	const original = "# Retry\n\nRetry once.\n"
	const changed = "# Retry\n\nRetry twice.\n"
	const accepted = "# Retry\n\nRetry three times.\n"
	var options Options
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) { options = *opts })
	files, evaluation, dependencies, module := studioTwoServiceDesign(t)
	files[path] = original
	agreed := confirmStudioChange(t, cp, "retry-policy", productionBuildGit(t, repo, "rev-parse", "HEAD"), files, module, dependencies, evaluation)
	owner, guide := asCaller(studioOwner, CallerUser), asCaller(studioOwner, CallerGuide)
	draft := filepath.Join(repo, draftFolderName)
	readDraftForTest(t, cp)
	writeWorkspaceFiles(t, draft, studioTwoServiceModule(t))
	propose := func(previous, text string) string {
		t.Helper()
		writeWorkspaceFiles(t, draft, map[string]string{path: text})
		checked := mustRefreshStory(t, cp, guide)
		result, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: agreed.ChangeID, RequestRevision: previous, Prompt: agreed.Prompt,
			RevisionNote: "Update the retry rule.", StoryRefreshOpID: checked.OpID,
			Analysis: studioCP1RevisionAnalysis(agreed.Examples),
		})
		require.NoError(t, err)
		require.NotNil(t, result.ProposedRevision)
		return result.ProposedRevision.RequestRevision
	}
	first := propose(agreed.RequestRevision, changed)
	update, err := cp.SubmitDesignUpdate(owner, &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: agreed.ChangeID, Base: designRevisionBase(agreed.RequestRevision), Path: path,
		Markdown: accepted, IdempotencyKey: "choose-three-retries",
	})
	require.NoError(t, err)
	take := &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID}
	work, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	require.Equal(t, genhighbay.DesignUpdateWorkKindWaiting, work.Work.Kind())
	_, err = cp.ResolveDesignUpdate(owner, &genhighbay.ResolveDesignUpdatePayload{
		ChangeID: agreed.ChangeID, UpdateID: update.UpdateID, RequestRevision: first, Resolution: "proceed",
	})
	require.NoError(t, err)
	approved := loadMetadataRecord(t, cp, agreed.ChangeID).designUpdate(update.UpdateID).ApprovedOverlap
	require.NotNil(t, approved)
	require.Equal(t, first, approved.RequestRevision)
	require.Len(t, approved.Files, 1)
	selector := approved.Files[0].Sources[0].After

	second := propose(first, accepted)
	require.NotEqual(t, first, second)
	work, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	assignment, ok := work.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, update.UpdateID, assignment.UpdateID)
	assert.Equal(t, second, assignment.RequestRevision)
	prepared, err := os.ReadFile(filepath.Join(assignment.InputDirectory, path))
	require.NoError(t, err)
	assert.Equal(t, accepted, string(prepared))
	assert.Equal(t, []*genhighbay.DesignOverlapFile{}, readAssignedOverlapFiles(t, assignment))
	assert.Nil(t, loadMetadataRecord(t, cp, agreed.ChangeID).designUpdate(update.UpdateID).ApprovedOverlap)
	read := &genhighbay.ReadAssignedOverlapInputPayload{
		ChangeID: agreed.ChangeID, UpdateID: update.UpdateID, RequestRevision: second, Path: path, Version: selector,
	}
	_, err = cp.ReadAssignedOverlapInput(guide, read)
	assertRefused(t, err, "conflict")
	require.NoError(t, cp.Close())
	reopened, err := newControlPlaneFixture(options)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	work, err = reopened.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	resumed, ok := work.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, assignment, resumed)
	assert.Equal(t, []*genhighbay.DesignOverlapFile{}, readAssignedOverlapFiles(t, resumed))
	_, err = reopened.ReadAssignedOverlapInput(guide, read)
	assertRefused(t, err, "conflict")
}

// TestDesignUpdateRejectsEvaluationFromDeclinedProposal verifies that a draft
// evaluation cannot apply an edit taken against the agreed design.
func TestDesignUpdateRejectsEvaluationFromDeclinedProposal(t *testing.T) {
	t.Parallel()
	const (
		document = "docs/design/retry.md"
		original = "# Retry\n\nRetry once.\n\nLog the outcome.\n"
		declined = "# Retry\n\nRetry twice.\n\nLog the outcome.\n"
		edit     = "# Retry\n\nRetry once.\n\nLog the final outcome.\n"
		reworded = "# Retry\n\nRetry once.\n\nRecord the final outcome in the log.\n"
	)
	repo, _, cp := newStudioBuildHarness(t)
	files, evaluation, dependencies, module := studioTwoServiceDesign(t)
	_, files["go.sum"] = studioManifests(t)
	files[document] = original
	agreed := confirmStudioChange(t, cp, "retry-policy", productionBuildGit(t, repo, "rev-parse", "HEAD"), files, module, dependencies, evaluation)
	owner, guide := asCaller(studioOwner, CallerUser), asCaller(studioOwner, CallerGuide)
	readDraftForTest(t, cp)
	draft := filepath.Join(repo, draftFolderName)
	draftFiles := studioTwoServiceModule(t)
	draftFiles[document] = declined
	writeWorkspaceFiles(t, draft, draftFiles)
	previousOp := seedStudioAuthoredRefreshOp(t, cp, studioOwner,
		"11111111111111111111111111111111", "retry-twice", evaluation, draftFiles)
	revision := &genhighbay.ReviseChangePayload{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision, Prompt: agreed.Prompt,
		RevisionNote: "Update the retry rule.", StoryRefreshOpID: &previousOp,
		Analysis: studioCP1RevisionAnalysis(agreed.Examples),
	}
	proposed, err := cp.ReviseChange(guide, revision)
	require.NoError(t, err)
	require.NotNil(t, proposed.ProposedRevision)
	proposalRevision := proposed.ProposedRevision.RequestRevision
	require.Equal(t, declined, readDesignUpdateDocument(t, cp, agreed.ChangeID, proposalRevision, document))

	// A document edit based on the agreement survives declining the proposal.
	update, err := cp.SubmitDesignUpdate(owner, &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: agreed.ChangeID, Base: designRevisionBase(agreed.RequestRevision),
		Path: document, Markdown: edit, IdempotencyKey: "log-final-outcome",
	})
	require.NoError(t, err)
	_, err = cp.DeclineRevision(owner, &genhighbay.DeclineRevisionPayload{
		ChangeID: agreed.ChangeID, RequestRevision: proposalRevision,
	})
	require.NoError(t, err)
	writeWorkspaceFiles(t, draft, map[string]string{"go.sum": files["go.sum"] + "\n"})
	taken, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	assignment, ok := taken.Work.AsApplying()
	require.True(t, ok)
	require.Equal(t, update.UpdateID, assignment.UpdateID)
	require.Equal(t, agreed.RequestRevision, assignment.RequestRevision)
	checksums, err := os.ReadFile(filepath.Join(assignment.InputDirectory, "go.sum"))
	require.NoError(t, err)
	assert.Equal(t, files["go.sum"], string(checksums))

	revision.DesignUpdateID = &update.UpdateID
	revision.RevisionNote = "Log the final outcome."
	_, err = cp.ReviseChange(guide, revision)
	require.Error(t, err, "the declined proposal's evaluation cannot publish this edit")
	assertRefused(t, err, "unprocessable")
	card, err := cp.GetChange(owner, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, agreed.RequestRevision, card.RequestRevision)
	assert.Nil(t, card.ProposedRevision)
	require.Len(t, card.DesignUpdates.Items, 1)
	assert.Equal(t, genhighbay.DesignUpdateStateKindApplying, card.DesignUpdates.Items[0].Status.Kind())

	// Provide the evaluated files from the Architect's assignment. A real
	// directory identity still has to survive the save with the right update.
	require.Equal(t, designUpdateAssignedRefresh, assignment.ApplyWith)
	prepared, err := os.ReadFile(filepath.Join(assignment.InputDirectory, document))
	require.NoError(t, err)
	require.Equal(t, edit, string(prepared))
	writeWorkspaceFiles(t, assignment.InputDirectory, map[string]string{document: reworded})
	input, err := os.OpenRoot(assignment.InputDirectory)
	require.NoError(t, err)
	assignedFiles, err := designversion.ReadDraft(assignment.InputDirectory, input, "design")
	require.NoError(t, input.Close())
	require.NoError(t, err)
	assignedOp := seedStudioAuthoredRefreshOp(t, cp, studioOwner,
		"22222222222222222222222222222222", "log-final-outcome", evaluation, assignedFiles)
	bindSeededRefreshToAssignment(t, cp, guide, agreed.ChangeID, assignment.UpdateID, assignment.RequestRevision, assignedOp)
	revision.StoryRefreshOpID = &assignedOp
	published, err := cp.ReviseChange(guide, revision)
	require.NoError(t, err)
	require.NotNil(t, published.ProposedRevision)
	newRevision := published.ProposedRevision.RequestRevision
	assert.Equal(t, reworded, readDesignUpdateDocument(t, cp, agreed.ChangeID, newRevision, document))
	saved, err := cp.GetChange(owner, &genhighbay.GetChangePayload{ChangeID: agreed.ChangeID})
	require.NoError(t, err)
	require.Len(t, saved.DesignUpdates.Items, 1)
	applied, ok := saved.DesignUpdates.Items[0].Status.AsApplied()
	require.True(t, ok)
	assert.Equal(t, newRevision, applied.RequestRevision)
	assert.True(t, applied.Reworded)

	const unrelated = "docs/design/local-notes.md"
	const note = "# Local notes\n\nUnpublished work.\n"
	writeWorkspaceFiles(t, draft, map[string]string{unrelated: note})
	conflicting := strings.Replace(declined, "Log the outcome.", "Keep no log.", 1)
	writeWorkspaceFiles(t, draft, map[string]string{document: conflicting})
	_, err = cp.RefreshStory(guide)
	require.ErrorContains(t, err, "call update_draft to resolve conflicts with the saved Design update")
	assertRefused(t, err, "conflict")
	retained, err := os.ReadFile(filepath.Join(draft, document))
	require.NoError(t, err)
	assert.Equal(t, conflicting, string(retained))

	writeWorkspaceFiles(t, draft, map[string]string{document: declined})
	mergedDraft, _ := readDraftForTest(t, cp)
	assert.Equal(t, strings.Replace(reworded, "Retry once.", "Retry twice.", 1), mergedDraft[document])
	assert.Equal(t, note, mergedDraft[unrelated])
}

// TestUndoReviewsEveryOverlap checks that undo reviews both edited files
// and keeps the current generated verification section.
func TestUndoReviewsEveryOverlap(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	const (
		alpha      = "docs/design/alpha.md"
		beta       = "docs/design/beta.md"
		recordOnly = "docs/design/verification.md"
	)
	before, after, current := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	withVerification := func(text, receipt string) string {
		t.Helper()
		markdown, err := designversion.ReplaceGeneratedMarkdown(text, "verification", receipt, "")
		require.NoError(t, err)
		return markdown
	}
	initialAlpha, err := designversion.ReplaceGeneratedMarkdown(
		withVerification("initial alpha\n", "Original check passed."), "decision_log", "Retained decision evidence.", "",
	)
	require.NoError(t, err)
	currentAlpha := withVerification("current alpha\n", "Latest check passed.")
	currentVerification := withVerification("# Evidence\n", "Latest check passed.")
	record := storedChangeCard{
		card: &genhighbay.ChangeCard{RequestRevision: current},
		designCommit: saveDesignFixture(t, cp, map[string]string{
			alpha: currentAlpha, beta: "current beta\n", recordOnly: currentVerification,
		}),
		designHistory: map[string]savedHistoricalDesign{
			before: {Revision: &proposedFile{DesignCommit: saveDesignFixture(t, cp, map[string]string{
				alpha: initialAlpha, beta: "initial beta\n",
				recordOnly: withVerification("# Evidence\n", "Original check passed."),
			})}},
			after: {Revision: &proposedFile{DesignCommit: saveDesignFixture(t, cp, map[string]string{
				alpha: withVerification("updated alpha\n", "Earlier check passed."), beta: "updated beta\n",
				recordOnly: withVerification("# Evidence\n", "Earlier check passed."),
			})}},
		},
		designUpdates: []savedDesignUpdate{{
			AppliedFrom: before,
			Item: genhighbay.DesignUpdate{
				UpdateID: "previous-edit",
				Status: genhighbay.NewDesignUpdateStateApplied(
					&genhighbay.DesignUpdateStateBranchApplied{RequestRevision: after},
				),
			},
		}},
	}
	update := savedDesignUpdate{
		Item: genhighbay.DesignUpdate{
			Input: genhighbay.NewDesignUpdateEditUndo(&genhighbay.DesignUpdateEditBranchUndo{
				TargetUpdateID: "previous-edit",
			}),
		},
	}
	var overlaps designOverlaps
	files, _, attention, err := cp.prepareDesignUpdateSource(t.Context(), record, update, nil, &overlaps)
	require.NoError(t, err)
	require.Nil(t, attention)
	review, unavailable := overlaps.review(current)
	require.Nil(t, unavailable)
	require.NotNil(t, review)
	undo := []*genhighbay.DesignOverlapSource{{Name: "Saved update being undone", Before: "source_0_before", After: "source_0_after"}}
	assert.Equal(t, []*genhighbay.DesignOverlapFile{
		{Path: alpha, StartingResult: "file", Sources: undo}, {Path: beta, StartingResult: "file", Sources: undo},
	}, review.Files)
	assert.Nil(t, update.ApprovedOverlap)
	assert.Equal(t, strings.Replace(initialAlpha, "Original check passed.", "Latest check passed.", 1), files[alpha])
	assert.Equal(t, initialAlpha, overlaps.files[alpha].sources[0].after.text)
	assert.Equal(t, files[alpha], overlaps.files[alpha].starting.text)
	assert.Equal(t, "initial beta\n", files[beta])
	assert.Equal(t, currentVerification, files[recordOnly])
}

// TestProposalRefreshReviewsEveryOverlap proves that the person sees both
// overlapping inputs before approval and the Architect can combine both
// behaviors using the originals exposed by the assigned read. Restart keeps
// the same approved paths and the Architect's edited files.
func TestProposalRefreshReviewsEveryOverlap(t *testing.T) {
	t.Parallel()
	const (
		story = "design/stories/flows.go"
		index = "docs/design/index.md"
		base  = "exclude example.com/overlap v1.0.0"
		first = "exclude example.com/overlap v1.0.1"
		later = "exclude example.com/overlap v1.0.2"
	)
	var options Options
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) { options = *opts })
	files := studioTwoServiceModule(t)
	starter := strings.TrimRight(files["go.mod"], "\n") + "\n\n" + base + "\n"
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": starter})
	productionBuildGit(t, repo, "add", "--", "go.mod")
	productionBuildGit(t, repo, "commit", "-m", "Record the initial manifest")
	recordProposalRefreshWorkspace(t, cp, repo)
	owner, guide := asCaller(cp.team.Owner, CallerUser), asCaller(cp.team.Owner, CallerGuide)

	seed := files[story]
	draft := filepath.Join(repo, draftFolderName)
	readDraftForTest(t, cp)
	files["go.mod"] = strings.Replace(starter, base, later, 1)
	files[story] = strings.TrimSuffix(seed, "})\n") + `
	Flow("review_receipt", "Review the receipt", func() {
		Trigger("load_receipt", "caller", "The caller asks for a receipt", func() {
			InArea("area_alpha")
			Calls("alpha", "ping")
		})
		Happens("receipt_shown", "The receipt is shown", func() {
			After("load_receipt")
			InArea("area_alpha")
			AsOutcome()
		})
		Example("retained_receipt", "Keep the receipt", func() {
			Input("receipt")
			Expect("The receipt is shown.")
			Kind("deterministic")
		})
	})
})
`
	writeWorkspaceFiles(t, draft, files)
	card := mustProposeFromRefresh(t, cp, guide, "review-receipt", "Keep a receipt available.", studioCP1Analysis())

	landed := studioTwoServiceFiles()
	landed[story] = strings.Replace(seed, "Alpha recorded item", "Alpha recorded the accepted ping", 1)
	landed["go.mod"] = strings.Replace(starter, base, first, 1)
	verificationIndex, err := designversion.ReplaceGeneratedMarkdown(
		landed[index], "verification", "Approved and merged.\n\nAll verification scenarios passed.", "",
	)
	require.NoError(t, err)
	landed[index] = verificationIndex
	writeWorkspaceFiles(t, repo, landed)
	productionBuildGit(t, repo, "add", "--", "design", "diagram", "docs/design", "services", "go.mod")
	productionBuildGit(t, repo, "commit", "-m", "Record the first project's design")
	projectCommit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	update, err := cp.RequestProposalRefresh(owner, &genhighbay.RequestProposalRefreshPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, IdempotencyKey: "exact-overlap",
		Source: &genhighbay.ProposalSource{ProjectCommit: genhighbay.RepositoryCommit(projectCommit), EarlierRevisions: []*genhighbay.ChangeRevision{}},
	})
	require.NoError(t, err)
	take := &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID}
	work, err := cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	require.Equal(t, genhighbay.DesignUpdateWorkKindWaiting, work.Work.Kind())
	waiting, err := cp.GetChange(owner, &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	require.Len(t, waiting.DesignUpdates.Items, 1)
	attention, ok := waiting.DesignUpdates.Items[0].Status.AsNeedsAttention()
	require.True(t, ok)
	review, ok := attention.Attention.AsConflict()
	require.True(t, ok)
	assert.Equal(t, card.RequestRevision, review.RequestRevision)
	project := []*genhighbay.DesignOverlapSource{{Name: "Project commit " + projectCommit[:7], Before: "source_0_before", After: "source_0_after"}}
	require.Equal(t, []*genhighbay.DesignOverlapFile{
		{Path: story, StartingResult: "replaced_file", Sources: project}, {Path: "go.mod", StartingResult: "file", Sources: project},
	}, review.Files)

	fileRead := &genhighbay.GetDesignUpdateConflictFilePayload{
		ChangeID: card.ChangeID, UpdateID: update.UpdateID, RequestRevision: card.RequestRevision, Path: "go.mod",
	}
	detail, err := cp.GetDesignUpdateConflictFile(owner, fileRead)
	require.NoError(t, err)
	preview, ok := detail.StartingResult.Content.AsText()
	require.True(t, ok)
	require.Equal(t, landed["go.mod"], string(preview))
	proceed := &genhighbay.ResolveDesignUpdatePayload{
		ChangeID: card.ChangeID, UpdateID: update.UpdateID, RequestRevision: card.RequestRevision,
		Resolution: "proceed",
	}
	stale := *proceed
	stale.RequestRevision = strings.Repeat("0", 64)
	const changedProposal = "The proposal changed since this overlap review was prepared. Check the current proposal."
	_, err = cp.ResolveDesignUpdate(owner, &stale)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, changedProposal)
	stale.Resolution = "stop"
	_, err = cp.ResolveDesignUpdate(owner, &stale)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, changedProposal)
	staleFile := *fileRead
	staleFile.RequestRevision = stale.RequestRevision
	_, err = cp.GetDesignUpdateConflictFile(owner, &staleFile)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, changedProposal)

	_, err = cp.ResolveDesignUpdate(owner, proceed)
	require.NoError(t, err)
	const closedChoice = "This overlap review is no longer open. Your choice wasn’t applied. Check the update in History."
	_, err = cp.ResolveDesignUpdate(owner, proceed)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, closedChoice)
	stop := *proceed
	stop.Resolution = "stop"
	_, err = cp.ResolveDesignUpdate(owner, &stop)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, closedChoice)
	const closedReview = "This overlap review is no longer open. Check the update in History."
	_, err = cp.GetDesignUpdateConflictFile(owner, fileRead)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, closedReview)
	_, err = cp.GetDesignUpdateConflictText(owner, &genhighbay.GetDesignUpdateConflictTextPayload{
		ChangeID: card.ChangeID, UpdateID: update.UpdateID, RequestRevision: card.RequestRevision,
		Path: "go.mod", Version: "starting_result",
	})
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, closedReview)
	work, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	assignment, ok := work.Work.AsApplying()
	require.True(t, ok)
	require.Equal(t, review.Files, readAssignedOverlapFiles(t, assignment))
	preparedMod, err := os.ReadFile(filepath.Join(assignment.InputDirectory, "go.mod"))
	require.NoError(t, err)
	require.Equal(t, string(preview), string(preparedMod))
	preparedIndex, err := os.ReadFile(filepath.Join(assignment.InputDirectory, index))
	require.NoError(t, err)
	require.Equal(t, verificationIndex, string(preparedIndex), "the assignment keeps the landed verification record")
	read := &genhighbay.ReadAssignedOverlapInputPayload{
		ChangeID: card.ChangeID, UpdateID: update.UpdateID, RequestRevision: card.RequestRevision, Path: "go.mod",
		Version: "current",
	}
	_, err = cp.ReadAssignedOverlapInput(asCaller(cp.team.Owner, CallerBuilder), read)
	assertRefused(t, err, "forbidden")
	oldModule, err := cp.ReadAssignedOverlapInput(guide, read)
	require.NoError(t, err)
	moduleText, ok := oldModule.Content.Content.AsText()
	require.True(t, ok)
	require.Contains(t, string(moduleText), later)
	read.Path = story
	oldStory, err := cp.ReadAssignedOverlapInput(guide, read)
	require.NoError(t, err)
	storyText, ok := oldStory.Content.Content.AsText()
	require.True(t, ok)
	preparedStory, err := os.ReadFile(filepath.Join(assignment.InputDirectory, story))
	require.NoError(t, err)
	_, receipt, found := strings.Cut(string(storyText), "\tFlow(\"review_receipt\"")
	require.True(t, found)
	combined := strings.TrimSuffix(string(preparedStory), "})\n") + "\tFlow(\"review_receipt\"" + receipt
	_, excluded, found := strings.Cut(string(moduleText), "\nexclude ")
	require.True(t, found)
	writeWorkspaceFiles(t, assignment.InputDirectory, map[string]string{
		story: combined, "go.mod": string(preparedMod) + "\nexclude " + excluded,
	})
	require.NoError(t, cp.Close())
	cp, err = newControlPlaneFixture(options)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	work, err = cp.TakeDesignUpdate(guide, take)
	require.NoError(t, err)
	restarted, ok := work.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, assignment, restarted)
	assignedStory, err := os.ReadFile(filepath.Join(restarted.InputDirectory, story))
	require.NoError(t, err)
	assert.Equal(t, combined, string(assignedStory))
	refresh := &genhighbay.RefreshDesignUpdatePayload{
		ChangeID: card.ChangeID, UpdateID: update.UpdateID, RequestRevision: card.RequestRevision,
	}
	_, err = cp.RefreshDesignUpdate(guide, refresh)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	evaluated, err := cp.RefreshDesignUpdate(guide, refresh)
	require.NoError(t, err)
	require.Equal(t, storyRefreshStateSucceeded, evaluated.State, "%v", evaluated.Diagnostic)
	_, err = cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote:   "Keep the accepted ping and the receipt.",
		DesignUpdateID: &update.UpdateID, StoryRefreshOpID: evaluated.OpID,
		Analysis: studioCP1RevisionAnalysis(card.Examples),
	})
	require.NoError(t, err)
	published := loadMetadataRecord(t, cp, card.ChangeID).latest()
	saved := readDesignFixture(t, cp, published.designCommit)
	assert.Contains(t, saved[story], "Alpha recorded the accepted ping")
	assert.Contains(t, saved[story], "The receipt is shown.")
	assert.Contains(t, saved["go.mod"], first)
	assert.Contains(t, saved["go.mod"], later)
	_, err = cp.ReadAssignedOverlapInput(guide, read)
	assertRefused(t, err, "conflict")
}
