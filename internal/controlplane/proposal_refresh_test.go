// This file exercises an assigned proposal refresh against one committed project.
package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestProposalRefreshPublishesBesideAgreement evaluates the selected project
// source, saves only the proposal, and lets the owner keep the earlier Agreement.
func TestProposalRefreshPublishesBesideAgreement(t *testing.T) {
	repo, _, cp := newStudioBuildHarness(t)
	recordProposalRefreshWorkspace(t, cp, repo)
	files := studioTwoServiceModule(t)
	files["go.mod"] += "\n// Review this module with its design.\n"
	const flowsPath = "design/stories/flows.go"
	const pendingOutcome = "The caller keeps the pending order."
	files[flowsPath] = strings.TrimSuffix(files[flowsPath], "})\n") + `
	Flow("pending_order", "Review a pending order", func() {
		Trigger("view_pending", "caller", "The caller opens their pending order")
		Example("pending_retained", "Keep the pending order", func() {
			Input("pending order")
			Expect("` + pendingOutcome + `")
			Kind("deterministic")
		})
	})
})
`
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod": files["go.mod"], "go.sum": files["go.sum"],
	})
	productionBuildGit(t, repo, "commit", "-m", "Record the module for design", "--", "go.mod", "go.sum")

	owner := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	readDraftForTest(t, cp)
	draft := filepath.Join(repo, draftFolderName)
	writeWorkspaceFiles(t, draft, files)
	original := mustRefreshStory(t, cp, guide)
	card, err := proposeWithBriefFixture(t, cp, guide, "Explain when an order is recorded.", &genhighbay.ProposeChangePayload{
		ChangeID: "order-intake", StoryRefreshOpID: original.OpID, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	projectModule := files["go.mod"] + "\n// Build from the updated project commit.\n"
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": projectModule})
	productionBuildGit(t, repo, "commit", "-m", "Update the project's module", "--", "go.mod")
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	current, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	_, compared := current.DependencyChanges.AsCompared()
	require.True(t, compared, "the new checkout does not replace the exact proposal comparison")
	recovery, ok := current.ProposalRecovery.AsRequestUpdatedProposal()
	require.True(t, ok)
	assert.EqualValues(t, commit, recovery.Source.ProjectCommit)
	assert.Contains(t, recovery.Reason, "You can save the reviewed design.")
	initialReview := fixtureReviewID(t, cp, card.ChangeID, card.RequestRevision)
	confirmation := &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Answers: map[string]string{},
		Examples: card.Examples, WaiveSkeptic: true, WaiveReviewID: &initialReview,
	}
	agreement, err := confirmStudioFixture(t, cp, owner, confirmation)
	require.NoError(t, err)

	// Saving an uncommitted diagram layout on Current design must not block a
	// proposal refresh when no authored design Go file embeds diagram/layout.json.
	headSnapshot, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	require.NotNil(t, headSnapshot.HeadCommit)
	require.NotNil(t, headSnapshot.LayoutDigest)
	_, err = cp.SaveCurrentDesignLayout(owner, &genhighbay.SaveCurrentDesignLayoutPayload{
		HeadCommit:     genhighbay.RepositoryCommit(*headSnapshot.HeadCommit),
		LayoutDigest:   *headSnapshot.LayoutDigest,
		ViewKey:        "services",
		ViewLayoutJSON: `{"orders":{"x":120,"y":80}}`,
	})
	require.NoError(t, err)

	current, err = cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	recovery, ok = current.ProposalRecovery.AsRequestUpdatedProposal()
	require.True(t, ok)
	assert.EqualValues(t, commit, recovery.Source.ProjectCommit)
	assert.Equal(t, "The current checkout has an unreviewed go.mod. To build on this checkout, request an updated proposal.", recovery.Reason)
	update, err := cp.RequestProposalRefresh(owner, &genhighbay.RequestProposalRefreshPayload{
		ChangeID: card.ChangeID, RequestRevision: agreement.RequestRevision, Source: recovery.Source,
		IdempotencyKey: "current-project-module",
	})
	require.NoError(t, err)
	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	require.NotNil(t, work.TargetCommit)
	assert.Equal(t, recovery.Source.ProjectCommit, *work.TargetCommit)
	in := &genhighbay.RefreshDesignUpdatePayload{
		ChangeID: card.ChangeID, UpdateID: update.UpdateID, RequestRevision: agreement.RequestRevision,
	}
	_, err = cp.RefreshDesignUpdate(guide, in)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	checked, err := cp.RefreshDesignUpdate(guide, in)
	require.NoError(t, err)
	require.Equal(t, storyRefreshStateSucceeded, checked.State, "%+v", checked)
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: agreement.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Use the committed project module.", DesignUpdateID: &update.UpdateID,
		StoryRefreshOpID: checked.OpID, Analysis: studioCP1RevisionAnalysis(agreement.Examples),
	}))
	require.NoError(t, err)
	require.NotNil(t, revised.ProposedRevision)
	assert.Equal(t, agreement.RequestRevision, revised.RequestRevision)
	record := loadMetadataRecord(t, cp, card.ChangeID)
	require.Equal(t, commit, record.latest().madeFrom.reviewedProjectCommit())
	saved, _, err := cp.cards.readDesignCommit(t.Context(), record.latest().designCommit)
	require.NoError(t, err)
	assert.Equal(t, projectModule, saved["go.mod"])
	draftModule, err := os.ReadFile(filepath.Join(draft, "go.mod"))
	require.NoError(t, err)
	assert.Equal(t, files["go.mod"], string(draftModule))

	renamedAnalysis := studioCP1RevisionAnalysis(record.latest().card.Examples)
	renamedAnalysis.Summary = "Record orders and preserve their intake history."
	renamed, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: revised.ProposedRevision.RequestRevision,
		Prompt: card.Prompt, RevisionNote: "Describe the refreshed request.",
		Analysis: renamedAnalysis,
	}))
	require.NoError(t, err)
	require.NotNil(t, renamed.ProposedRevision)
	assert.NotEqual(t, revised.ProposedRevision.RequestRevision, renamed.ProposedRevision.RequestRevision)
	record = loadMetadataRecord(t, cp, card.ChangeID)
	assert.Equal(t, commit, record.latest().madeFrom.reviewedProjectCommit())
	require.NotEmpty(t, record.latest().skepticPass.ReviewID)
	assert.NotEqual(t, initialReview, genhighbay.ReviewID(record.latest().skepticPass.ReviewID))
	view, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	assert.JSONEq(t, `{"services":{"orders":{"x":120,"y":80}}}`, view.LayoutJSON)
	require.NotNil(t, view.Agreement)
	assert.Equal(t, "skeptic_running", view.Agreement.State)
	_, err = cp.ConfirmIntent(owner, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: renamed.ProposedRevision.RequestRevision, Answers: map[string]string{},
		Examples: record.latest().card.Examples, WaiveSkeptic: true, WaiveReviewID: &initialReview,
	})
	assertRefusalSays(t, err, "conflict", "does not match the proposal's current review")

	// A later edit from the same project commit changes an assertion on an
	// unfinished Flow. It has no changed service or new finished Flow evidence.
	edit, err := cp.SubmitDesignChangeRequest(owner, &genhighbay.SubmitDesignChangeRequestPayload{
		ChangeID: card.ChangeID, RequestRevision: renamed.ProposedRevision.RequestRevision,
		Text: "Change what happens to a pending order.", IdempotencyKey: "pending-order-outcome",
		Subject: &genhighbay.DesignChangeSubject{
			Target: genhighbay.NewDesignChangeTargetScope(&genhighbay.DesignChangeScope{}),
		},
	})
	require.NoError(t, err)
	assignment, err = cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	work, ok = assignment.Work.AsApplying()
	require.True(t, ok)
	changedFlow := strings.Replace(files[flowsPath], pendingOutcome, "The caller discards the pending order.", 1)
	require.NotEqual(t, files[flowsPath], changedFlow)
	writeWorkspaceFiles(t, work.InputDirectory, map[string]string{flowsPath: changedFlow})
	in = &genhighbay.RefreshDesignUpdatePayload{
		ChangeID: card.ChangeID, UpdateID: edit.UpdateID, RequestRevision: work.RequestRevision,
	}
	_, err = cp.RefreshDesignUpdate(guide, in)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	checked, err = cp.RefreshDesignUpdate(guide, in)
	require.NoError(t, err)
	require.Equal(t, storyRefreshStateSucceeded, checked.State, "%+v", checked)
	changed, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: work.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Change the pending-order assertion.", DesignUpdateID: &edit.UpdateID,
		StoryRefreshOpID: checked.OpID, Analysis: studioCP1RevisionAnalysis(agreement.Examples),
	}))
	require.NoError(t, err)
	view, err = cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, view.Agreement)
	assert.Equal(t, "blocked", view.Agreement.State)
	assert.Contains(t, view.Agreement.Blockers, &genhighbay.StudioAgreementBlocker{
		Kind: "missing_flow_or_example", Message: "system design modifies no finished Flow, Flow Example, or service contract relative to the base design; add or update a finished Flow or Example before confirming Agreement",
	})
	changedReview := fixtureReviewID(t, cp, card.ChangeID, changed.ProposedRevision.RequestRevision)
	_, err = cp.ConfirmIntent(owner, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: changed.ProposedRevision.RequestRevision, Answers: map[string]string{},
		Examples: agreement.Examples, WaiveSkeptic: true, WaiveReviewID: &changedReview,
	})
	assertRefusalSays(t, err, "unprocessable", "modifies no finished Flow")
	declined, err := cp.DeclineRevision(owner, &genhighbay.DeclineRevisionPayload{
		ChangeID: card.ChangeID, RequestRevision: changed.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	assert.Equal(t, agreement.RequestRevision, declined.RequestRevision)
	assert.Nil(t, declined.ProposedRevision)
}

// TestRequestProposalRefreshKeepsOneCommittedAssignment checks that the
// owner's selected revision and commit survive retries and a second browser tab.
func TestRequestProposalRefreshKeepsOneCommittedAssignment(t *testing.T) {
	t.Parallel()
	const oldMod = "module example.com/shop\n\ngo 1.27.3\n"
	const newMod = oldMod + "\n// Store orders locally.\n"
	repo := realTempDir(t)
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": oldMod, "notes.txt": "original project notes\n"})
	productionBuildGit(t, repo, "add", "--", "go.mod", "notes.txt")
	productionBuildGit(t, repo, "commit", "-m", "Record the original module")
	original := productionBuildGit(t, repo, "rev-parse", "HEAD")
	opts := Options{WorkspaceDir: repo, CardsDir: t.TempDir()}
	cp := newControlPlane(t, opts)
	recordProposalRefreshWorkspace(t, cp, repo)
	card := saveDraftSourceCardFixture(t, cp, "proposal-refresh", map[string]string{"go.mod": oldMod})
	record := loadMetadataRecord(t, cp, card.ChangeID)
	record.madeFrom.Start.ProjectCommit = original
	record.systemEval = &designeval.SystemEvaluation{
		Outcome:          designeval.OutcomeSucceeded,
		ServiceContracts: []*genhighbay.StudioServiceContract{{ServiceKey: "orders"}},
	}
	saveMetadataRecord(t, cp, record)

	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": newMod})
	productionBuildGit(t, repo, "commit", "-m", "Document the updated module", "--", "go.mod")
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	owner := asCaller(cp.team.Owner, CallerUser)
	workspace, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	assert.Empty(t, workspace.ReadyProposals, "Work cannot promise Agreement without a saved comparison")
	require.Len(t, workspace.Waiting, 1)
	waiting, ok := workspace.Waiting[0].Request.AsProposal()
	require.True(t, ok)
	assert.Equal(t, card.RequestRevision, waiting.RequestRevision)
	require.NoError(t, cp.DeferProposal(owner, &genhighbay.ChangeRevision{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	}))
	deferred, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	assert.Empty(t, deferred.Waiting)
	require.Len(t, deferred.Designing, 1)
	require.NotNil(t, deferred.Designing[0].Deferral)
	assert.False(t, deferred.Designing[0].Deferral.AgreementReady)
	record = loadMetadataRecord(t, cp, card.ChangeID)
	record.dependencyReview, err = compareProposalDependencies(
		t.Context(), repo, record.madeFrom, map[string]string{"go.mod": oldMod},
	)
	require.NoError(t, err)
	saveMetadataRecord(t, cp, record)

	// The owner's saved choice can authorize this descendant, but cannot
	// authorize a refresh on a branch with no common project history.
	saveBriefFixture(t, cp, cp.team.Owner, card.ChangeID, card.Prompt)
	brief, found, err := cp.cards.loadBrief(card.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	_, device, inode, volume, err := openWorkspaceRootAndStat(repo)
	require.NoError(t, err)
	service := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "cmd/shop"})
	brief.Delivery = &briefDelivery{
		briefRepositoryScope: briefRepositoryScope{Commit: genhighbay.RepositoryCommit(original), Service: &service},
		State:                "sent",
		DesignTarget: &adoptionTarget{
			Directory: repo, Device: device, Inode: inode, VolumeID: volume,
			Module: "example.com/shop", Commit: genhighbay.RepositoryCommit(original),
		},
	}
	require.NoError(t, cp.cards.replaceBriefManifest(brief))
	productionBuildGit(t, repo, "switch", "--orphan", "unrelated")
	productionBuildGit(t, repo, "restore", "--source", "main", "--staged", "--worktree", "--", ".")
	productionBuildGit(t, repo, "commit", "-m", "Record matching files on an unrelated history")
	unrelated := productionBuildGit(t, repo, "rev-parse", "HEAD")
	snapshot, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	_, compared := snapshot.DependencyChanges.AsCompared()
	assert.True(t, compared, "the selected program does not gate the saved comparison")
	_, restoreSource := snapshot.ProposalRecovery.AsRestoreProposalSource()
	assert.True(t, restoreSource)
	_, err = cp.RequestProposalRefresh(owner, &genhighbay.RequestProposalRefreshPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Source:         &genhighbay.ProposalSource{ProjectCommit: genhighbay.RepositoryCommit(unrelated), EarlierRevisions: []*genhighbay.ChangeRevision{}},
		IdempotencyKey: "unrelated-checkout",
	})
	assertRefusalSays(t, err, "conflict", "commit where the existing program was selected")
	assert.Empty(t, loadMetadataRecord(t, cp, card.ChangeID).designUpdates)
	productionBuildGit(t, repo, "switch", "main")

	payload := genhighbay.RequestProposalRefreshPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Source:         &genhighbay.ProposalSource{ProjectCommit: genhighbay.RepositoryCommit(commit), EarlierRevisions: []*genhighbay.ChangeRevision{}},
		IdempotencyKey: "first-tab",
	}
	stale := payload
	stale.Source = &genhighbay.ProposalSource{ProjectCommit: genhighbay.RepositoryCommit(original), EarlierRevisions: []*genhighbay.ChangeRevision{}}
	_, err = cp.RequestProposalRefresh(owner, &stale)
	assertRefusalSays(t, err, "conflict", "project commit changed")

	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": newMod + "// uncommitted\n"})
	_, err = cp.RequestProposalRefresh(owner, &payload)
	assertRefusalSays(t, err, "conflict", `commit the project changes to "go.mod"`)
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": newMod, "notes.txt": "independent working copy edit\n"})
	guide := asCaller(cp.team.Owner, CallerGuide)
	t.Run("lost saved source leaves the instructions in History", func(t *testing.T) {
		latest := loadMetadataRecord(t, cp, card.ChangeID).latest()
		designRepo := filepath.Join(cp.cards.dir, designRepoName)
		blob := productionBuildGit(t, designRepo, "rev-parse", latest.designCommit+":go.mod")
		object := filepath.Join(designRepo, "objects", blob[:2], blob[2:])
		parked := object + ".parked"
		hideSavedManifest := func(t *testing.T) {
			t.Helper()
			require.NoError(t, os.Rename(object, parked))
			t.Cleanup(func() { assert.NoError(t, os.Rename(parked, object)) })
		}
		request := payload
		request.IdempotencyKey = "lost-saved-source"
		request.Instructions = "Check the original order case when updating the design."
		read := &genhighbay.GetChangePayload{ChangeID: card.ChangeID}
		t.Run("before acceptance", func(t *testing.T) {
			hideSavedManifest(t)
			page, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
			require.NoError(t, err)
			missing, ok := page.DependencyChanges.AsUnavailable()
			require.True(t, ok)
			assert.False(t, missing.CanRetry)
			assert.Equal(t, dependencyComparisonNeedsRefresh, missing.Reason)
			_, offered := page.ProposalRecovery.AsRequestUpdatedProposal()
			assert.False(t, offered)
			_, err = cp.RequestProposalRefresh(owner, &request)
			assertRefusalSays(t, err, "unprocessable", missing.Reason)
			saved := mustGetChange(t, cp, owner, read.ChangeID)
			assert.Empty(t, saved.DesignUpdates.Items)
		})

		accepted, err := cp.RequestProposalRefresh(owner, &request)
		require.NoError(t, err)
		hideSavedManifest(t)
		take := &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID}
		work, err := cp.TakeDesignUpdate(guide, take)
		require.NoError(t, err)
		waiting, ok := work.Work.AsWaiting()
		require.True(t, ok)
		assert.Equal(t, accepted.UpdateID, waiting.UpdateID)

		saved := mustGetChange(t, cp, owner, read.ChangeID)
		require.Len(t, saved.DesignUpdates.Items, 1)
		update := saved.DesignUpdates.Items[0]
		assert.Equal(t, accepted.UpdateID, update.UpdateID)
		attention, ok := update.Status.AsNeedsAttention()
		require.True(t, ok)
		reason, ok := attention.Attention.AsCannotApply()
		require.True(t, ok)
		assert.Contains(t, reason.Reason, "Withdraw this request")
		assert.Contains(t, reason.Reason, "update the draft")
		projectRefresh, ok := update.Input.AsProjectRefresh()
		require.True(t, ok)
		assert.Equal(t, request.Instructions, projectRefresh.Instructions)
		assert.Equal(t, request.Source, projectRefresh.Source)
		again, err := cp.RequestProposalRefresh(owner, &request)
		require.NoError(t, err)
		assert.Equal(t, update, again)

		cancelled, err := cp.CancelDesignUpdate(owner, &genhighbay.CancelDesignUpdatePayload{
			ChangeID: card.ChangeID, UpdateID: accepted.UpdateID,
		})
		require.NoError(t, err)
		assert.Equal(t, genhighbay.DesignUpdateStateKindCancelled, cancelled.Status.Kind())
		after := mustGetChange(t, cp, owner, read.ChangeID)
		require.Len(t, after.DesignUpdates.Items, 1)
		assert.Equal(t, cancelled, after.DesignUpdates.Items[0])
		assert.Equal(t, card.RequestRevision, after.RequestRevision)
	})
	// An uncommitted layout saved on Current design stays allowed on ordinary
	// projects, both when newly written and when edited again before committing.
	headLayout, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	require.NotNil(t, headLayout.HeadCommit)
	require.NotNil(t, headLayout.LayoutDigest)
	_, err = cp.SaveCurrentDesignLayout(owner, &genhighbay.SaveCurrentDesignLayoutPayload{
		HeadCommit:     genhighbay.RepositoryCommit(*headLayout.HeadCommit),
		LayoutDigest:   *headLayout.LayoutDigest,
		ViewKey:        "services",
		ViewLayoutJSON: `{"orders":{"x":40,"y":60}}`,
	})
	require.NoError(t, err)
	headLayout, err = cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{})
	require.NoError(t, err)
	_, err = cp.SaveCurrentDesignLayout(owner, &genhighbay.SaveCurrentDesignLayoutPayload{
		HeadCommit:     genhighbay.RepositoryCommit(*headLayout.HeadCommit),
		LayoutDigest:   *headLayout.LayoutDigest,
		ViewKey:        "services",
		ViewLayoutJSON: `{"orders":{"x":90,"y":110}}`,
	})
	require.NoError(t, err)

	first, err := cp.RequestProposalRefresh(owner, &payload)
	require.NoError(t, err)
	require.Equal(t, genhighbay.DesignUpdateStateKindPending, first.Status.Kind())
	second := payload
	second.IdempotencyKey = "second-tab"
	again, err := cp.RequestProposalRefresh(owner, &second)
	require.NoError(t, err)
	require.Equal(t, first.UpdateID, again.UpdateID)
	record = loadMetadataRecord(t, cp, card.ChangeID)
	require.Len(t, record.designUpdates, 2, "the withdrawn request and one shared active request")
	assert.Equal(t, card.RequestRevision, record.latest().card.RequestRevision)

	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	require.NotNil(t, work.TargetCommit)
	assert.EqualValues(t, commit, *work.TargetCommit)
	assert.Equal(t, "refresh_design_update_then_revise_change", work.ApplyWith)
	draftMod, err := os.ReadFile(filepath.Join(work.InputDirectory, "go.mod"))
	require.NoError(t, err)
	assert.Equal(t, newMod, string(draftMod))

	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	replayed, err := cp.RequestProposalRefresh(owner, &second)
	require.NoError(t, err)
	assert.Equal(t, first.UpdateID, replayed.UpdateID)
	assert.Equal(t, genhighbay.DesignUpdateStateKindApplying, replayed.Status.Kind())
	reopened, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	restored, ok := reopened.Work.AsApplying()
	require.True(t, ok)
	assert.Equal(t, work, restored)
	_, err = cp.RequestProposalRefresh(owner, &stale)
	assertRefusalSays(t, err, "conflict", "idempotency_key")

	t.Run("embedded diagram layout requires commit", func(t *testing.T) {
		embedRepo := realTempDir(t)
		productionBuildGit(t, embedRepo, "init", "--initial-branch=main")
		writeWorkspaceFiles(t, embedRepo, map[string]string{
			"go.mod":              oldMod,
			"diagram/embed.go":    "package diagram\n\nimport _ \"embed\"\n\n//go:embed layout.json\nvar embeddedLayout []byte\n",
			"diagram/layout.json": "{\n  \"services\": {\n    \"orders\": {\"x\": 10, \"y\": 20}\n  }\n}\n",
		})
		productionBuildGit(t, embedRepo, "add", "--", "go.mod", "diagram/embed.go", "diagram/layout.json")
		productionBuildGit(t, embedRepo, "commit", "-m", "Embed diagram layout in design package")
		embedCommit := productionBuildGit(t, embedRepo, "rev-parse", "HEAD")

		embedCP := newControlPlane(t, Options{WorkspaceDir: embedRepo, CardsDir: t.TempDir()})
		recordProposalRefreshWorkspace(t, embedCP, embedRepo)
		embedOwner := asCaller(embedCP.team.Owner, CallerUser)
		embedSnap, err := embedCP.GetStudioSnapshot(embedOwner, &genhighbay.GetStudioSnapshotPayload{})
		require.NoError(t, err)
		require.NotNil(t, embedSnap.HeadCommit)
		require.NotNil(t, embedSnap.LayoutDigest)
		_, err = embedCP.SaveCurrentDesignLayout(embedOwner, &genhighbay.SaveCurrentDesignLayoutPayload{
			HeadCommit:     genhighbay.RepositoryCommit(*embedSnap.HeadCommit),
			LayoutDigest:   *embedSnap.LayoutDigest,
			ViewKey:        "services",
			ViewLayoutJSON: `{"orders":{"x":200,"y":300}}`,
		})
		require.NoError(t, err)

		err = checkProposalRefreshFiles(
			t.Context(),
			embedRepo,
			draftProjectRevision{repo: embedRepo, commit: embedCommit},
			storedRevision{},
			nil,
		)
		assertRefusalSays(t, err, "conflict", `commit the project changes to "diagram/layout.json"`)
	})
}

// recordProposalRefreshWorkspace marks the existing test repository as an
// initialized workspace using the same identity that a restart verifies.
func recordProposalRefreshWorkspace(t *testing.T, cp *ControlPlane, repo string) {
	t.Helper()
	_, device, inode, volume, err := openWorkspaceRootAndStat(repo)
	require.NoError(t, err)
	token := newOperationID()
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", workspaceGitIDFile), []byte(token), 0o600))
	require.NoError(t, cp.writeWorkspaceRecord(workspaceFile{
		Dir: ".", InPlace: true, WSDev: device, WSIno: inode, VolumeID: volume, Token: token,
	}))
}

// TestProposalRefreshKeepsDependencyEdits checks when a refresh can preserve
// dependency edits and which sources it shows when those edits overlap.
func TestProposalRefreshKeepsDependencyEdits(t *testing.T) {
	t.Parallel()
	const (
		oldVersion = "go 1.27.3"
		oldMod     = "module example.com/shop\n\n" + oldVersion + "\n\n" +
			"// Keep the checked dependency versions.\n" +
			"// Review version changes before publishing.\n" +
			"// Record exclusions below.\n"
		oldSum = "example.com/initial v1.0.0 h1:initial\n"
	)
	repo := realTempDir(t)
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": oldMod, "go.sum": oldSum})
	productionBuildGit(t, repo, "add", "--", "go.mod", "go.sum")
	productionBuildGit(t, repo, "commit", "-m", "Record the original dependencies")
	original := productionBuildGit(t, repo, "rev-parse", "HEAD")
	basis := &madeFromSnapshot{Start: madeFromStart{ProjectCommit: original}}

	for _, tt := range []struct {
		name, file, proposal, project string
		attention                     bool
		projectMissing                bool
	}{
		{
			name: "unchanged module", file: "go.mod", proposal: oldMod,
			project: oldMod + "\n// Project documentation.\n",
		},
		{
			name: "project removed an unchanged module", file: "go.mod",
			proposal: oldMod, projectMissing: true,
		},
		{
			name: "module edit needs its original file", file: "go.mod",
			proposal: oldMod + "\n// Proposal documentation.\n",
			project:  oldMod + "\n// Project documentation.\n", attention: true,
		},
		{
			name: "module edit already in the project", file: "go.mod",
			proposal: oldMod + "\n// Shared documentation.\n", project: oldMod + "\n// Shared documentation.\n",
		},
		{
			name: "checksum additions need their original file", file: "go.sum",
			proposal: oldSum + "example.com/new v1.0.0 h1:new\n", project: oldSum, attention: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{"go.mod": oldMod, "go.sum": oldSum}
			files[tt.file] = tt.proposal
			review, err := compareProposalDependencies(t.Context(), repo, basis, files)
			require.NoError(t, err)
			prior := storedRevision{madeFrom: basis, dependencyReview: review}
			project := map[string]string{"go.mod": oldMod, "go.sum": oldSum}
			project[tt.file] = tt.project
			if tt.projectMissing {
				delete(project, tt.file)
			}
			blob := productionBuildGit(t, repo, "rev-parse", original+":"+tt.file)
			object := filepath.Join(repo, ".git", "objects", blob[:2], blob[2:])
			parked := object + ".parked"
			require.NoError(t, os.Rename(object, parked))
			t.Cleanup(func() { assert.NoError(t, os.Rename(parked, object)) })

			overlaps := &designOverlaps{}
			attention, err := reconcileProposalRefreshDependencies(
				t.Context(), prior, draftProjectRevision{repo: repo}, files, project, overlaps,
			)
			require.NoError(t, err)
			if tt.attention {
				require.NotNil(t, attention)
				refusal, ok := attention.AsCannotApply()
				require.True(t, ok)
				assert.Contains(t, refusal.Reason, original)
				assert.Equal(t, tt.proposal, files[tt.file])
			} else {
				require.Nil(t, attention)
				after := designFileAt(project, tt.file)
				assert.Equal(t, after, designFileAt(files, tt.file))
				before := designFile{text: tt.proposal, present: true}
				if tt.file == "go.mod" && before != after {
					file := overlaps.files[tt.file]
					require.NotNil(t, file)
					assert.Equal(t, before, file.current)
					assert.Equal(t, after, file.starting)
					require.Len(t, file.sources, 1)
					assert.Equal(t, before, file.sources[0].before)
					assert.Equal(t, after, file.sources[0].after)
				}
			}
		})
	}

	t.Run("later edit overlaps a project change", func(t *testing.T) {
		const path = "go.mod"
		const projectVersion = "go 1.27.4"
		const earlierVersion = "go 1.27.5"
		const projectOnly = "exclude example.com/receipt v1.0.0"
		const earlierName = "Request 1 “Update the Go version”"
		ctx := t.Context()
		files := map[string]string{path: oldMod, "go.sum": oldSum}
		comparison, err := compareProposalDependencies(ctx, repo, basis, files)
		require.NoError(t, err)
		require.Empty(t, comparison.Files)

		projectMod := strings.Replace(oldMod, oldVersion, projectVersion, 1) + "\n" + projectOnly + "\n"
		writeWorkspaceFiles(t, repo, map[string]string{path: projectMod})
		productionBuildGit(t, repo, "commit", "-m", "Update the project manifest", "--", path)
		project := draftProjectRevision{repo: repo, commit: productionBuildGit(t, repo, "rev-parse", "HEAD")}
		manifests, err := readDependencyManifests(ctx, repo, "", project.commit, dependencyFiles[:])
		require.NoError(t, err)
		overlaps := &designOverlaps{}
		prior := storedRevision{madeFrom: basis, dependencyReview: comparison}
		attention, err := reconcileProposalRefreshDependencies(ctx, prior, project, files, manifests, overlaps)
		require.NoError(t, err)
		require.Nil(t, attention)

		proposal := designFile{text: oldMod, present: true}
		earlier := designFile{text: strings.Replace(oldMod, oldVersion, earlierVersion, 1), present: true}
		require.NoError(t, overlaps.apply(ctx, files, path, earlierName, proposal, earlier, [2]string{}))

		file := overlaps.files[path]
		require.NotNil(t, file)
		assert.True(t, file.conflicted)
		assert.Equal(t, proposal, file.current)
		assert.Equal(t, []designOverlapSource{
			{name: "Project commit " + project.commit[:7], before: proposal, after: designFileAt(manifests, path)},
			{name: earlierName, before: proposal, after: earlier},
		}, file.sources)
		expected := designFile{text: strings.Replace(projectMod, projectVersion, earlierVersion, 1), present: true}
		assert.Equal(t, expected, file.starting)
		assert.Equal(t, expected, designFileAt(files, path))
		patch, err := compareFileVersions(ctx, t.TempDir(), file.current.browserVersion(), file.starting.browserVersion())
		require.NoError(t, err)
		hunks, ok := patch.Content.AsPatch()
		require.True(t, ok)
		assert.Contains(t, string(hunks), "-"+oldVersion)
		assert.Contains(t, string(hunks), "+"+earlierVersion)
		assert.Contains(t, string(hunks), "+"+projectOnly)
	})
}

// TestProposalRefreshRequiresTheNewPrerequisite keeps the original proposal
// saved when an earlier design adds a prerequisite and that prerequisite moves.
func TestProposalRefreshRequiresTheNewPrerequisite(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, buildFixtureOptions(t, Options{}))
	warehouse := evaluatedProposal(t, cp, "chg-warehouse", "Read the default warehouse.")
	stock := evaluatedProposal(t, cp, "chg-stock", "Read stock from the project.")
	checkout := evaluatedProposal(t, cp, "chg-checkout", "Warn when stock runs out.")
	for _, card := range []*genhighbay.ChangeCard{warehouse, stock, checkout} {
		record := loadMetadataRecord(t, cp, card.ChangeID)
		record.systemEval = &designeval.SystemEvaluation{Outcome: designeval.OutcomeSucceeded}
		saveMetadataRecord(t, cp, record)
	}
	ref := func(card *genhighbay.ChangeCard) changeRevision {
		return changeRevision{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}
	}
	setBasis := func(card *genhighbay.ChangeCard, summary string, basis ...changeRevision) storedChangeCard {
		t.Helper()
		record := loadMetadataRecord(t, cp, card.ChangeID)
		prior := record.latest()
		next := *record.card
		next.Summary = summary
		next.BasedOn = revisionReferences(basis)
		revision, err := computeCanonicalRevision(&next, record.owner, record.designCommit)
		require.NoError(t, err)
		require.NotEqual(t, card.RequestRevision, revision)
		next.RequestRevision = revision
		record.card = &next
		record.rememberDesign(prior)
		saveMetadataRecord(t, cp, record)
		return record
	}
	later := setBasis(checkout, checkout.Summary, ref(stock))
	replacement := setBasis(stock, "Read stock from the default warehouse.", ref(warehouse))
	current := []changeRevision{ref(warehouse), ref(replacement.card)}

	cp.mu.RLock()
	plan, err := cp.proposalRefreshPredecessors(later)
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.Empty(t, plan.blocked, "the reviewed prerequisite is available")
	assert.Equal(t, current, plan.basis)
	assert.Equal(t, current, plan.selected)
	assert.True(t, plan.added)
	require.Len(t, plan.edits, 1, "the replacement already contains the prerequisite's design")
	wrong := &genhighbay.ProposalSource{EarlierRevisions: revisionReferences(current[1:])}
	assertRefusalSays(t, plan.require(wrong), "conflict", "earlier requests changed")
	exact := &genhighbay.ProposalSource{
		ProjectCommit:    genhighbay.RepositoryCommit(later.latest().madeFrom.projectCommit()),
		EarlierRevisions: revisionReferences(current),
	}
	require.NoError(t, plan.require(exact))

	queued := later.queueDesignUpdate("include-warehouse", genhighbay.DesignUpdate{
		Source: "request", Base: designRevisionBase(later.card.RequestRevision),
		Input: genhighbay.NewDesignUpdateEditProjectRefresh(&genhighbay.DesignUpdateEditBranchProjectRefresh{
			Source: exact, Instructions: "Keep the checkout warning.",
		}),
	})
	saveMetadataRecord(t, cp, later)
	movedWarehouse := setBasis(warehouse, "Read the selected warehouse.")
	guide := asCaller(later.owner, CallerGuide)
	_, err = cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: checkout.ChangeID})
	require.NoError(t, err)
	reopened := loadMetadataRecord(t, cp, checkout.ChangeID)
	assert.Equal(t, later.card.RequestRevision, reopened.latest().card.RequestRevision)
	assert.Equal(t, later.card.BasedOn, reopened.latest().card.BasedOn)
	row := reopened.designUpdate(queued.UpdateID)
	require.NotNil(t, row)
	attention, waiting := row.Item.Status.AsNeedsAttention()
	require.True(t, waiting)
	refusal, refused := attention.Attention.AsCannotApply()
	require.True(t, refused)
	assert.Contains(t, refusal.Reason, "needs a version or order")
	assert.Contains(t, refusal.Reason, "warehouse")

	currentStock := setBasis(replacement.card, "Read stock from the selected warehouse.", ref(movedWarehouse.card))
	cp.mu.RLock()
	plan, err = cp.proposalRefreshPredecessors(reopened)
	cp.mu.RUnlock()
	require.NoError(t, err)
	assert.Empty(t, plan.blocked)
	assert.Equal(t, []changeRevision{ref(movedWarehouse.card), ref(currentStock.card)}, plan.selected)
	assertRefusalSays(t, plan.require(exact), "conflict", "earlier requests changed")
	assert.Equal(t, []changeRevision{ref(stock)}, changeRevisions(reopened.latest().card.BasedOn))
}
