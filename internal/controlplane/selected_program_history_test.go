// These cases check when a request may still change the existing program it chose.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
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
		{step: "inherit", changed: true},
		{step: "restart", changed: true},
		{step: "unrelated"},
		{step: "refusals"},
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
	if step == "propose" {
		land()
		commitFiles("Later owner change", later)
		_, err := cp.UpdateDraft(guide)
		require.NoError(t, err)
	}
	card, err := cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID: brief.ChangeID, StoryRefreshOpID: mustRefreshStory(t, cp, guide).OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary: "Return the supplied text.", Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
			Examples: []*genhighbay.CP1AnalysisExample{}, PreservedBehaviors: []string{},
		},
	})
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
		if step != "restart" && step != "unrelated" {
			land()
		}
		moved = commitFiles("Later owner change", later)
	}
	if step == "unrelated" {
		branch := productionBuildGit(t, repo, "symbolic-ref", "--short", "HEAD")
		productionBuildGit(t, repo, "switch", "--orphan", "unrelated")
		productionBuildGit(t, repo, "restore", "--source", branch, "--staged", "--worktree", "--", ".")
		productionBuildGit(t, repo, "commit", "-m", "Unrelated history")
		other := head()
		_, err := cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
			Progress: "start", ChangeID: brief.ChangeID, Commit: genhighbay.RepositoryCommit(other),
			Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")), Service: service,
		})
		require.NoError(t, err)
		cp.work.wait(checkWork)
		_, err = readProposalCommand(cp, user, card, mainFile)
		assertServiceError(t, err, "conflict")
		land()
		begun, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Describe the ping text."})
		require.NoError(t, err)
		_, err = cp.UpdateDraft(guide)
		require.NoError(t, err)
		_, err = cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
			ChangeID: begun.ChangeID, StoryRefreshOpID: mustRefreshStory(t, cp, guide).OpID,
			Analysis: &genhighbay.CP1Analysis{
				Summary: "Describe the text.", Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
				Examples: []*genhighbay.CP1AnalysisExample{}, PreservedBehaviors: []string{},
			},
		})
		assertRefusalSays(t, err, "unprocessable", "unrelated project history")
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
		return
	}
	if step == "refusals" {
		stale := refresh()
		commitFiles("Move on again", map[string]string{"MORE.md": "Another change.\n"})
		_, err := reviseSelectedProgram(cp, guide, card, stale)
		assert.ErrorContains(t, err, "used an older repository commit", "stale draft")

		edit := func(name, want string, change func(*briefDelivery)) {
			saved, _, err := cp.lookupOwnedBrief(team.Owner, card.ChangeID)
			require.NoError(t, err)
			altered := saved
			delivery, target := *saved.Delivery, *saved.Delivery.DesignTarget
			delivery.DesignTarget = &target
			change(&delivery)
			altered.Delivery = &delivery
			require.NoError(t, cp.cards.replaceBriefManifest(altered))
			_, err = revise()
			assert.ErrorContains(t, err, want, name)
			require.NoError(t, cp.cards.replaceBriefManifest(saved))
		}
		edit("module", "started in the Go module example.com/other", func(d *briefDelivery) { d.DesignTarget.Module = "example.com/other" })
		edit("folder", "replaced or removed", func(d *briefDelivery) { d.DesignTarget.Inode++ })
		edit("unselected", "did not select an existing main package", func(d *briefDelivery) { d.Service = nil })

		commitFiles("Add another program", map[string]string{"cmd/other/main.go": mainSource})
		_, err = cp.UpdateDraft(guide)
		require.NoError(t, err)
		writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{model: strings.Replace(files[model], `"`+command+`"`, `"cmd/other"`, 1)})
		_, err = revise()
		assert.ErrorContains(t, err, "must use the main package selected for this request", "another command")
		writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{model: files[model]})

		commitFiles("Remove the main function", map[string]string{mainFile: "package main\n"})
		_, err = revise()
		assert.ErrorContains(t, err, "must use the main package selected for this request", "missing main")
		commitFiles("Restore the main function", map[string]string{mainFile: mainSource})

		branch := productionBuildGit(t, repo, "symbolic-ref", "--short", "HEAD")
		productionBuildGit(t, repo, "switch", "--orphan", "unrelated")
		productionBuildGit(t, repo, "restore", "--source", branch, "--staged", "--worktree", "--", ".")
		productionBuildGit(t, repo, "commit", "-m", "Unrelated history")
		_, err = revise()
		assert.ErrorContains(t, err, "does not contain the commit this request started from", "unrelated history")
		productionBuildGit(t, repo, "switch", branch)
		_, err = revise()
		assert.NoError(t, err, "the same request recovers")
		return
	}
	if step != "propose" {
		card, err = revise()
		require.NoError(t, err)
	}
	assert.Equal(t, brief.ChangeID, card.ChangeID)
	view(card, moved, wantMain)
	// Another commit does not withdraw the permission or change the files shown.
	third := commitFiles("Another owner change", map[string]string{command + "/third.go": "package main\n"})
	view(card, moved, wantMain)

	if step == "inherit" {
		begun, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Describe the ping text."})
		require.NoError(t, err)
		_, err = cp.UpdateDraft(guide)
		require.NoError(t, err)
		const spec = "docs/design/alpha.md"
		writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{spec: files[spec] + "\nThe text is returned unchanged.\n"})
		next, err := cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
			ChangeID: begun.ChangeID, StoryRefreshOpID: refresh().OpID,
			Analysis: &genhighbay.CP1Analysis{
				Summary: "Describe the text.", Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
				Examples: []*genhighbay.CP1AnalysisExample{}, PreservedBehaviors: []string{},
			},
		})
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
		return
	}
	agreed, err := confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	started, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision})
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
}

// reviseSelectedProgram revises card with the design refresh evaluated.
func reviseSelectedProgram(
	cp *ControlPlane, guide context.Context, card *genhighbay.ChangeCard, refresh *genhighbay.StoryRefresh,
) (*genhighbay.ChangeCard, error) {
	analysis := studioCP1RevisionAnalysis(card.Examples)
	analysis.Summary = "Return the supplied text on the current commit."
	return cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Use the current project commit.", StoryRefreshOpID: refresh.OpID, Analysis: analysis,
	})
}

// readProposalCommand opens one program file as the owner does from the proposal.
func readProposalCommand(
	cp *ControlPlane, user context.Context, card *genhighbay.ChangeCard, file string,
) (*genhighbay.CheckedFileSource, error) {
	return cp.GetProposalCommandFile(user, &genhighbay.GetProposalCommandFilePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, ServiceKey: "alpha", Path: file,
	})
}
