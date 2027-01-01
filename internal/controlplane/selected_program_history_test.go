// These cases check when a request may still change the existing program it chose.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSelectedProgramFollowsProject keeps the permission to change a chosen
// program while the project moves on after its first merge, for each step that
// binds it. A changed case also edits the program after it was chosen.
func TestSelectedProgramFollowsProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		step    string
		changed bool
	}{
		{step: "propose", changed: true},
		{step: "revise"},
		{step: "restart", changed: true},
		{step: "unrelated"},
	} {
		t.Run(tc.step, func(t *testing.T) {
			t.Parallel()
			followSelectedProgram(t, tc.step, tc.changed)
		})
	}
}

// followSelectedProgram selects cmd/ping for a new service, moves the project
// on, and takes the permission through step.
func followSelectedProgram(t *testing.T, step string, changed bool) {
	t.Helper()
	checkGo := newFakeCheckGo(t)
	runtimeVersion, err := testmodule.AdoptedSuiteRuntimeVersion(filepath.Join("..", ".."))
	require.NoError(t, err)
	repo := realTempDir(t)
	const command, implementation = "cmd/ping", "services/alpha"
	const mainFile, addedFile = command + "/run.go", command + "/added.go"
	const mainSource = "package main\n\nfunc main() {}\n"
	const laterSource = "package main\n\nfunc main() { announce() }\n"
	const addedSource = "package main\n\nfunc announce() {}\n"
	goMod, goSum := studioManifests(t)
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": goMod, "go.sum": goSum, mainFile: mainSource})
	require.NoError(t, initCommittedFixtureGit(repo))
	head := func() string { return productionBuildGit(t, repo, "rev-parse", "HEAD") }
	commit := head()
	team := testTeamBinding()
	cp := newControlPlane(t, Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: checkGo.checkHelper(t), CheckTimeout: 2 * time.Minute,
		BuildCacheDir: testmodule.CompilerCache(t), HighbayVersion: runtimeVersion,
	})
	user, guide := asCaller(team.Owner, CallerUser), asCaller(team.Owner, CallerGuide)
	service := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: command})
	brief, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Progress: "start", SubmissionKey: "36d63ad7-06b7-4fde-9c9f-4b8766222519",
		Brief: "Add a service that returns the supplied ping.", Attachments: []*genhighbay.TeamMessageAttachment{},
		Commit: genhighbay.RepositoryCommit(commit), Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")), Service: service,
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	draft, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	files := buildMinimalStudioDesign([]string{"alpha"})
	const model = "diagram/model/model.go"
	files[model] = strings.Replace(files[model], `Key("alpha")`, `Key("alpha")
			Prop("implementationPackage", "`+implementation+`")
			Prop("commandPackage", "`+command+`")`, 1)
	writeWorkspaceFiles(t, draft.DraftFolder, files)
	commitFiles := func(message string, written map[string]string) string {
		writeWorkspaceFiles(t, repo, written)
		for name := range written {
			productionBuildGit(t, repo, "add", "--", name)
		}
		productionBuildGit(t, repo, "commit", "-m", message)
		return head()
	}
	land := func() {
		saveLandingFixture(t, cp, genhighbay.RepositoryCommit(commit))
		for _, name := range []string{"highbay/base-1-g0", "highbay/build-1", "highbay/tests-1"} {
			productionBuildGit(t, repo, "branch", name, commit)
		}
	}
	branch := productionBuildGit(t, repo, "symbolic-ref", "--short", "HEAD")
	// leaveHistory switches to a branch with the same files and no shared commit.
	leaveHistory := func() string {
		productionBuildGit(t, repo, "switch", "--orphan", "unrelated")
		productionBuildGit(t, repo, "restore", "--source", branch, "--staged", "--worktree", "--", ".")
		productionBuildGit(t, repo, "commit", "-m", "Unrelated history")
		return head()
	}
	wantMain := mainSource
	later := map[string]string{"NOTES.md": "An unrelated change.\n"}
	if changed {
		later, wantMain = map[string]string{mainFile: laterSource, addedFile: addedSource}, laterSource
	}
	refresh := func() *genhighbay.StoryRefresh {
		update, err := cp.UpdateDraft(guide)
		require.NoError(t, err)
		require.Empty(t, update.ToCorrect)
		result := mustRefreshStory(t, cp, guide)
		require.Equal(t, "succeeded", result.State)
		return result
	}
	propose := func(changeID string, story *genhighbay.StoryRefresh) (*genhighbay.ChangeCard, error) {
		return testchange.OpenedDesignCard(cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
			ChangeID: changeID, StoryRefreshOpID: story.OpID,
			Analysis: &genhighbay.CP1Analysis{
				Summary: "Return the supplied text.", Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
				Examples: []*genhighbay.CP1AnalysisExample{}, PreservedBehaviors: []string{},
			},
		}))
	}
	if step == "propose" {
		land()
		commitFiles("Later owner change", later)
		_, err := cp.UpdateDraft(guide)
		require.NoError(t, err)
	}
	card, err := propose(brief.ChangeID, mustRefreshStory(t, cp, guide))
	require.NoError(t, err)
	moved := head()
	view := func(card *genhighbay.ChangeCard, wantCommit, wantSource string) {
		t.Helper()
		snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
		require.NoError(t, err)
		require.Len(t, snapshot.NewServiceCode, 1)
		wantCount := 1
		if wantSource != mainSource {
			wantCount = 2
		}
		assert.Equal(t, new(wantCount), snapshot.NewServiceCode[0].AdoptedCommandFileCount)
		page, err := cp.ListProposalCommandFiles(user, &genhighbay.ListProposalCommandFilesPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, ServiceKey: "alpha",
		})
		require.NoError(t, err)
		assert.Len(t, page.Paths, wantCount)
		source, err := readProposalCommand(cp, user, card, mainFile)
		require.NoError(t, err)
		text, _ := source.Content.AsText()
		assert.Equal(t, wantCommit, string(source.Commit))
		assert.Equal(t, wantSource, string(text))
	}
	revise := func() (*genhighbay.ChangeCard, error) {
		result := refresh()
		return reviseSelectedProgram(cp, guide, card, result)
	}
	if step != "propose" {
		view(card, commit, mainSource)
		if step == "revise" {
			land()
		}
		moved = commitFiles("Later owner change", later)
	}
	if step == "unrelated" {
		dependent, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
			Progress: "start", SubmissionKey: "20aa6a2d-d70f-4d38-98be-7411b39e2d51",
			Brief:       "Add a second service while keeping the existing ping service.",
			Attachments: []*genhighbay.TeamMessageAttachment{}, Commit: genhighbay.RepositoryCommit(head()),
			Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
			Service:  genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}),
		})
		require.NoError(t, err)
		cp.work.wait(checkWork)
		_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: dependent.ChangeID})
		require.NoError(t, err)
		dependentDraft, err := cp.UpdateDraft(guide)
		require.NoError(t, err)
		dependentFiles := buildMinimalStudioDesign([]string{"alpha", "beta"})
		dependentFiles[model] = strings.Replace(dependentFiles[model], `Key("alpha")`, `Key("alpha")
			Prop("implementationPackage", "`+implementation+`")
			Prop("commandPackage", "`+command+`")`, 1)
		dependentFiles[model] = strings.Replace(dependentFiles[model], `Key("beta")`, `Key("beta")
			Prop("implementationPackage", "services/beta")
			Prop("commandPackage", "cmd/beta")`, 1)
		writeWorkspaceFiles(t, dependentDraft.DraftFolder, dependentFiles)
		dependentStory := mustRefreshStory(t, cp, guide)
		require.True(t, slices.ContainsFunc(dependentStory.ServicePlacements, func(placement *genhighbay.ServicePlacement) bool {
			return placement.ServiceKey == "beta"
		}), "the second service has an evaluated placement before the request uses an earlier proposal")
		dependentProposal, err := propose(dependent.ChangeID, dependentStory)
		require.NoError(t, err)
		require.Equal(t, []*genhighbay.ChangeRevision{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}}, dependentProposal.BasedOn)

		other := leaveHistory()
		_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
			Progress: "start", ChangeID: brief.ChangeID, Commit: genhighbay.RepositoryCommit(other),
			Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")), Service: service,
		})
		require.NoError(t, err)
		cp.work.wait(checkWork)
		_, err = readProposalCommand(cp, user, card, mainFile)
		assertServiceError(t, err, "conflict")
		page, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
		require.NoError(t, err)
		assert.Empty(t, page.NewServiceCode, "the proposal offers no files it would refuse to open")
		require.NotEmpty(t, page.Agreement.Blockers)
		assert.Equal(t, "existing_program", page.Agreement.Blockers[0].Kind)
		agree := func() (*genhighbay.ChangeCard, error) {
			return confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
				Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true,
			})
		}
		_, err = agree()
		assertRefusalSays(t, err, "unprocessable", "at commit "+commit[:7]+", but its request now starts from commit "+other[:7])
		assert.Equal(t, &card.ChangeID, page.Agreement.Blockers[0].TargetKey)
		// Only setup lets the owner start the request again from the proposal's history.
		const goBack = "start it again from a branch that contains this proposal's commit"
		assert.Contains(t, page.Agreement.Blockers[0].Message, goBack)
		waiting := func() string {
			record := loadChange(t, cp, card.ChangeID)
			request, err := cp.proposalRequest(t.Context(), nil, record, nil)
			require.NoError(t, err)
			assert.Equal(t, "blocked", request.agreementState)
			return request.architectureChoice
		}
		assert.Contains(t, waiting(), "Start that request again from a branch that contains commit "+commit[:7], "Needs you gives the same step")
		_, compared := page.DependencyChanges.AsCompared()
		assert.True(t, compared, "the earlier proposal still shows its own dependency comparison")

		// Returning to the first branch does not restore a choice that moved away.
		land()
		allowedSource := &genhighbay.ProposalSource{
			ProjectCommit: genhighbay.RepositoryCommit(other), EarlierRevisions: []*genhighbay.ChangeRevision{},
		}
		_, err = cp.RequestProposalRefresh(user, &genhighbay.RequestProposalRefreshPayload{
			ChangeID: dependent.ChangeID, RequestRevision: dependentProposal.RequestRevision,
			Source: allowedSource, IdempotencyKey: "cannot-transfer-earlier-program",
		})
		assertRefusalSays(t, err, "conflict", "commit where the existing program was selected")
		assert.Empty(t, loadMetadataRecord(t, cp, dependent.ChangeID).designUpdates)
		page, err = cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
		require.NoError(t, err)
		assert.NotContains(t, page.Agreement.Blockers[0].Message, goBack)
		assert.Empty(t, waiting(), "Needs you lists no step the owner cannot take")
		productionBuildGit(t, repo, "switch", branch)
		begun, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Describe the ping text."}))
		require.NoError(t, err)
		_, err = cp.UpdateDraft(guide)
		require.NoError(t, err)
		_, err = propose(begun.ChangeID, mustRefreshStory(t, cp, guide))
		assertRefusalSays(t, err, "unprocessable", "unrelated project history")
		commitFiles("Change the module on the old branch", map[string]string{
			"go.mod": goMod + "\n// This checkout now needs a new comparison.\n",
		})
		page, err = cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
		require.NoError(t, err)
		restore, blocked := page.ProposalRecovery.AsRestoreProposalSource()
		require.True(t, blocked)
		assert.Contains(t, restore.Reason, "commit where the existing program was selected")
		wrongBranch := genhighbay.RequestProposalRefreshPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			Source:         &genhighbay.ProposalSource{ProjectCommit: genhighbay.RepositoryCommit(head()), EarlierRevisions: []*genhighbay.ChangeRevision{}},
			IdempotencyKey: "refresh-old-program-branch",
		}
		_, err = cp.RequestProposalRefresh(user, &wrongBranch)
		assertRefusalSays(t, err, "conflict", "commit where the existing program was selected")
		assert.Empty(t, loadMetadataRecord(t, cp, card.ChangeID).designUpdates)

		// The same choice on the new branch permits a replacement after
		// setup ends. The owner queues it and the Architect uses that commit.
		productionBuildGit(t, repo, "switch", "unrelated")
		page, err = cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
		require.NoError(t, err)
		recovery, allowed := page.ProposalRecovery.AsRequestUpdatedProposal()
		require.True(t, allowed, "%+v", page.ProposalRecovery)
		assert.EqualValues(t, other, recovery.Source.ProjectCommit)
		update, err := cp.RequestProposalRefresh(user, &genhighbay.RequestProposalRefreshPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Source: recovery.Source,
			IdempotencyKey: "refresh-new-program-branch",
		})
		require.NoError(t, err)
		assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
		require.NoError(t, err)
		job, applying := assignment.Work.AsApplying()
		require.True(t, applying)
		require.NotNil(t, job.TargetCommit)
		assert.Equal(t, recovery.Source.ProjectCommit, *job.TargetCommit)
		const notePath, note = "design/source_note.go", "package design\n\nconst sourceNote = \"reviewed on the selected commit\"\n"
		writeWorkspaceFiles(t, job.InputDirectory, map[string]string{notePath: note})
		payload := &genhighbay.RefreshDesignUpdatePayload{
			ChangeID: card.ChangeID, UpdateID: update.UpdateID, RequestRevision: card.RequestRevision,
		}
		_, err = cp.RefreshDesignUpdate(guide, payload)
		require.NoError(t, err)
		cp.work.wait(storyRefreshWork)
		result, err := cp.RefreshDesignUpdate(guide, payload)
		require.NoError(t, err)
		require.Equal(t, storyRefreshStateSucceeded, result.State, "%+v", result)
		analysis := studioCP1RevisionAnalysis(card.Examples)
		analysis.Summary = "Return the supplied text on the current commit."
		card, err = testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
			DesignUpdateID: &update.UpdateID, RevisionNote: "Use the current project commit.",
			StoryRefreshOpID: result.OpID, Analysis: analysis,
		}))
		require.NoError(t, err)
		view(card, other, mainSource)
		earlierAgreement, err := agree()
		require.NoError(t, err)

		page, err = cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &dependent.ChangeID})
		require.NoError(t, err)
		require.Len(t, page.BasedOn, 1)
		_, revised := page.BasedOn[0].State.AsRevised()
		require.True(t, revised)
		recovery, allowed = page.ProposalRecovery.AsRequestUpdatedProposal()
		require.True(t, allowed, "%+v", page.ProposalRecovery)
		assert.Equal(t, allowedSource.ProjectCommit, recovery.Source.ProjectCommit)
		require.Equal(t, []*genhighbay.ChangeRevision{{ChangeID: card.ChangeID, RequestRevision: earlierAgreement.RequestRevision}}, recovery.Source.EarlierRevisions)
		_, err = cp.RequestProposalRefresh(user, &genhighbay.RequestProposalRefreshPayload{
			ChangeID: dependent.ChangeID, RequestRevision: dependentProposal.RequestRevision,
			Source: allowedSource, IdempotencyKey: "must-select-earlier-replacement",
		})
		assertRefusalSays(t, err, "conflict", "earlier requests changed")
		assert.Empty(t, loadMetadataRecord(t, cp, dependent.ChangeID).designUpdates)

		update, err = cp.RequestProposalRefresh(user, &genhighbay.RequestProposalRefreshPayload{
			ChangeID: dependent.ChangeID, RequestRevision: dependentProposal.RequestRevision,
			Source: recovery.Source, Instructions: "Keep both services.", IdempotencyKey: "refresh-exact-earlier-revision",
		})
		require.NoError(t, err)
		assignment, err = cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: dependent.ChangeID})
		require.NoError(t, err)
		job, applying = assignment.Work.AsApplying()
		require.True(t, applying, "%+v", assignment.Work)
		noteBytes, err := os.ReadFile(filepath.Join(job.InputDirectory, notePath))
		require.NoError(t, err)
		assert.Equal(t, note, string(noteBytes))
		payload = &genhighbay.RefreshDesignUpdatePayload{
			ChangeID: dependent.ChangeID, UpdateID: update.UpdateID, RequestRevision: dependentProposal.RequestRevision,
		}
		_, err = cp.RefreshDesignUpdate(guide, payload)
		require.NoError(t, err)
		cp.work.wait(storyRefreshWork)
		result, err = cp.RefreshDesignUpdate(guide, payload)
		require.NoError(t, err)
		require.Equal(t, storyRefreshStateSucceeded, result.State, "%+v", result)
		updated, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: dependent.ChangeID, RequestRevision: dependentProposal.RequestRevision, Prompt: dependentProposal.Prompt,
			DesignUpdateID: &update.UpdateID, RevisionNote: "Use the updated earlier design.",
			StoryRefreshOpID: result.OpID, Analysis: studioCP1RevisionAnalysis(dependentProposal.Examples),
		}))
		require.NoError(t, err)
		assert.Equal(t, recovery.Source.EarlierRevisions, updated.BasedOn)
		page, err = cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &dependent.ChangeID})
		require.NoError(t, err)
		require.Len(t, page.BasedOn, 1)
		assert.Equal(t, earlierAgreement.RequestRevision, page.BasedOn[0].RequestRevision)
		assert.Empty(t, loadMetadataRecord(t, cp, dependent.ChangeID).agreedRevision())
		confirmed, err := confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
			ChangeID: updated.ChangeID, RequestRevision: updated.RequestRevision,
			ReviewedPredecessors: updated.BasedOn,
			Answers:              map[string]string{}, Examples: updated.Examples, WaiveSkeptic: true,
		})
		require.NoError(t, err)
		assert.Equal(t, confirmed.RequestRevision, loadMetadataRecord(t, cp, dependent.ChangeID).agreedRevision())
		return
	}
	if step == "restart" {
		// In setup, Start on the new commit keeps the card and its permission.
		_, err := cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
			Progress: "start", ChangeID: brief.ChangeID, Commit: genhighbay.RepositoryCommit(moved),
			Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")), Service: service,
		})
		require.NoError(t, err)
		cp.work.wait(checkWork)
		view(card, commit, mainSource)
		card, err = revise()
		require.NoError(t, err)
		view(card, moved, laterSource)
		land()
	}
	if step == "revise" {
		stale := refresh()
		moved = commitFiles("Move on again", map[string]string{"MORE.md": "Another change.\n"})
		_, err := reviseSelectedProgram(cp, guide, card, stale)
		assert.ErrorContains(t, err, "used an older repository commit")
		card, err = revise()
		require.NoError(t, err)
	}
	assert.Equal(t, brief.ChangeID, card.ChangeID)
	view(card, moved, wantMain)
	// Another commit does not withdraw the permission or change the files shown.
	third := commitFiles("Another owner change", map[string]string{command + "/third.go": "package main\n"})
	view(card, moved, wantMain)

	if step == "restart" {
		// After the first merge, another request inherits the restarted choice.
		begun, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Describe the ping text."}))
		require.NoError(t, err)
		_, err = cp.UpdateDraft(guide)
		require.NoError(t, err)
		const spec = "docs/design/alpha.md"
		writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{spec: files[spec] + "\nThe text is returned unchanged.\n"})
		next, err := propose(begun.ChangeID, refresh())
		require.NoError(t, err)
		require.Len(t, next.BasedOn, 1)
		assert.Equal(t, card.ChangeID, next.BasedOn[0].ChangeID)
		source, err := readProposalCommand(cp, user, next, mainFile)
		require.NoError(t, err)
		assert.Equal(t, third, string(source.Commit), "the later request shows its own commit")
		builds, err := cp.cards.loadProjectBuilds()
		require.NoError(t, err)
		builds.SetAside = append(builds.SetAside, buildAgreement{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision})
		saveProjectTargetFixture(t, cp, builds)
		_, err = readProposalCommand(cp, user, next, mainFile)
		assertServiceError(t, err, "conflict")
		target := commitFiles("Change the module after setting the earlier request aside", map[string]string{
			"go.mod": goMod + "\n// Update the module used for the next proposal.\n",
		})
		page, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &next.ChangeID})
		require.NoError(t, err)
		_, canRefresh := page.ProposalRecovery.AsRequestUpdatedProposal()
		assert.False(t, canRefresh, "updating the checkout cannot restore an earlier request's permission")
		_, err = cp.RequestProposalRefresh(user, &genhighbay.RequestProposalRefreshPayload{
			ChangeID: next.ChangeID, RequestRevision: next.RequestRevision,
			Source:         &genhighbay.ProposalSource{ProjectCommit: genhighbay.RepositoryCommit(target), EarlierRevisions: []*genhighbay.ChangeRevision{}},
			IdempotencyKey: "refresh-withdrawn-program",
		})
		assertRefusalSays(t, err, "conflict", "which you set aside")
		assert.Empty(t, loadMetadataRecord(t, cp, next.ChangeID).designUpdates)
		return
	}
	agreed, err := confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	agreement := &genhighbay.BuildAgreement{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision}
	var other string
	if step == "revise" {
		before, err := cp.cards.loadProjectBuilds()
		require.NoError(t, err)
		other = leaveHistory()
		_, err = addSingleAgreement(cp, user, agreement)
		assertRefusalSays(t, err, "conflict", "reviewed at commit "+moved)
		after, err := cp.cards.loadProjectBuilds()
		require.NoError(t, err)
		assert.Equal(t, before, after, "a refused Start saves no target to retry")
		productionBuildGit(t, repo, "switch", branch)
	}
	started, err := addSingleAgreement(cp, user, agreement)
	require.NoError(t, err)
	require.Equal(t, genhighbay.BuildSetupStateKindReady, started.Progress.Setup.Progress.Kind(), "%+v", started.Progress.Setup)
	saved := mustOpenBuildFile(t, cp)
	require.Len(t, saved.Slices, 1)
	builder := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: saved.Slices[0].WorkerHandle, Kind: CallerBuilder})
	assignment, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.NotNil(t, assignment.WritableCommandDir)
	assert.Equal(t, command, *assignment.WritableCommandDir)
	later[mainFile], later[command+"/third.go"] = wantMain, "package main\n"
	for name, want := range later {
		got, err := os.ReadFile(filepath.Join(assignment.WorkingFolder, name))
		require.NoError(t, err)
		assert.Equal(t, want, string(got), name)
	}
	if step != "revise" {
		return
	}
	targetID := started.Progress.Target.ID
	resume := func() error {
		_, err := cp.ResumeBuild(user, &genhighbay.ResumeBuildPayload{TargetID: targetID})
		return err
	}
	_, err = cp.PauseBuild(user, &genhighbay.PauseBuildPayload{TargetID: targetID})
	require.NoError(t, err)
	productionBuildGit(t, repo, "switch", "unrelated")
	paused := mustOpenBuildFile(t, cp)
	assertRefusalSays(t, resume(), "conflict", "then resume the build")
	assert.Equal(t, paused, mustOpenBuildFile(t, cp), "a refused Resume saves no successor")
	productionBuildGit(t, repo, "switch", branch)
	require.NoError(t, resume())

	// The open build keeps the commit it started from, so an agreement
	// reviewed elsewhere waits for another build.
	const flows = "design/stories/flows.go"
	_, err = cp.UpdateDraft(guide)
	require.NoError(t, err)
	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{
		flows: strings.Replace(files[flows], "Ping outcome recorded", "Supplied text returned", 1),
	})
	card = agreed
	card, err = revise()
	require.NoError(t, err)
	require.NotNil(t, card.ProposedRevision)
	agreed, err = confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.ProposedRevision.RequestRevision,
		Answers: map[string]string{}, Examples: card.ProposedRevision.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	require.NotEqual(t, agreement.RequestRevision, agreed.RequestRevision, "the build does not hold this agreement yet")
	builds, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	builds.Current.Targets[len(builds.Current.Targets)-1].ProjectCommit = other
	saveProjectTargetFixture(t, cp, builds)
	before, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	_, err = cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision}},
		Base: genhighbay.NewActiveBuildStateCurrentTarget(&genhighbay.ActiveBuildStateBranchCurrentTarget{
			TargetID: genhighbay.BuildTargetID(builds.Current.newestAcceptedTarget().ID),
		}),
	})
	assertRefusalSays(t, err, "conflict", "After that build is merged or dropped")
	after, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	assert.Equal(t, before, after, "a refused Add saves nothing")
	// Git failing leaves the saved program eligible for a retry.
	record, found, err := cp.cards.load(agreed.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	revision := record.revisionInForce()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	assertServiceError(t, checkBuildProgramHistory(stopped, repo, revision, other, ""), "unavailable")
}

// TestAddedAgreementComparisonRequiresUnchangedInputs keeps a prior read
// failure from deciding an Add after its Agreement or Build inputs changed.
func TestAddedAgreementComparisonRequiresUnchangedInputs(t *testing.T) {
	t.Parallel()
	revision := storedRevision{card: &genhighbay.ChangeCard{RequestRevision: strings.Repeat("a", 64)}}
	projectCommit := strings.Repeat("b", 40)
	dependencyBase := strings.Repeat("c", 40)
	otherCommit := strings.Repeat("d", 40)
	compared := addedAgreementComparison{
		source: agreementSource(revision), projectCommit: projectCommit, dependencyBase: dependencyBase,
	}
	require.NoError(t, compared.check(revision, projectCommit, dependencyBase))
	assertRefusalSays(t, addedAgreementComparison{}.check(revision, projectCommit, dependencyBase),
		"conflict", "changed while Highbay checked")
	compared.readErr = genhighbay.MakeUnavailable(context.DeadlineExceeded)
	assertRefusalSays(t, compared.check(revision, projectCommit, dependencyBase), "unavailable", "deadline")
	assertRefusalSays(t, compared.check(revision, otherCommit, dependencyBase), "conflict", "changed while Highbay checked")
	assertRefusalSays(t, compared.check(revision, projectCommit, otherCommit), "conflict", "changed while Highbay checked")
}

// reviseSelectedProgram revises card with the design refresh evaluated.
func reviseSelectedProgram(
	cp *ControlPlane, guide context.Context, card *genhighbay.ChangeCard, refresh *genhighbay.StoryRefresh,
) (*genhighbay.ChangeCard, error) {
	analysis := studioCP1RevisionAnalysis(card.Examples)
	analysis.Summary = "Return the supplied text on the current commit."
	return testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Use the current project commit.", StoryRefreshOpID: refresh.OpID, Analysis: analysis,
	}))
}

// readProposalCommand opens one program file as the owner does from the proposal.
func readProposalCommand(
	cp *ControlPlane, user context.Context, card *genhighbay.ChangeCard, file string,
) (*genhighbay.CheckedFileSource, error) {
	return cp.GetProposalCommandFile(user, &genhighbay.GetProposalCommandFilePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, ServiceKey: "alpha", Path: file,
	})
}
