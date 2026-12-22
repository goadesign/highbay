// This journey checks that one saved request can adopt a plain Go command.
package controlplane

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSelectedProgramReachesBuilderAssignment uses the saved Discover choice
// through Story refresh, proposal publication, and the first agreeing owner.
func TestSelectedProgramReachesBuilderAssignment(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the staged Go generator")
	}
	newFakeCheckGo(t)
	repo := realTempDir(t)
	const command = "cmd/ping"
	const otherCommand = "cmd/report"
	const noEntrypoint = "cmd/empty"
	const mainFile = command + "/run.go"
	const mainSource = "package main\n\nfunc main() {}\n"
	const implementation = "services/alpha"
	goMod, goSum := studioManifests(t)
	const nested = command + "/diagnose"
	projectFiles := map[string]string{
		"go.mod": goMod, "go.sum": goSum, mainFile: mainSource,
		otherCommand + "/main.go": mainSource,
		noEntrypoint + "/app.go":  "package main\n",
		"shared/flags/flags.go":   "package flags\n\nvar Verbose bool\n",
		nested + "/go.mod":        "module example.com/diagnose\n\ngo 1.27\n",
		nested + "/main.go":       mainSource,
	}
	const existingFiles = 16
	for _, file := range []string{
		"args.go", "config.go", "env.go", "errors.go", "format.go", "listen.go", "log.go", "metrics.go",
		"options.go", "parse.go", "report.go", "serve.go", "signal.go", "status.go", "version.go",
	} {
		projectFiles[command+"/"+file] = "package main\n"
	}
	writeWorkspaceFiles(t, repo, projectFiles)
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := genhighbay.RepositoryCommit(productionBuildGit(t, repo, "rev-parse", "HEAD"))
	team := testTeamBinding()
	cp := newControlPlane(t, Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: testCheckHelper(t), CheckTimeout: 2 * time.Minute,
		BuildCacheDir: testmodule.CompilerCache(t), HighbayVersion: testmodule.UXPreviewHighbayVersion,
	})
	user, guide := asCaller(team.Owner, CallerUser), asCaller(team.Owner, CallerGuide)
	start := func(key, directory string) *genhighbay.SubmittedBrief {
		t.Helper()
		brief, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
			SubmissionKey: key, Brief: "Add a service that returns the supplied ping.",
			Attachments: []*genhighbay.TeamMessageAttachment{}, Commit: commit,
			Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
			Service:  genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: directory}),
		})
		require.NoError(t, err)
		cp.work.wait(checkWork)
		opened, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: brief.ChangeID})
		require.NoError(t, err)
		require.NotNil(t, opened.RepositoryScope)
		require.NotNil(t, opened.RepositoryScope.Service)
		selected, ok := opened.RepositoryScope.Service.AsExisting()
		require.True(t, ok)
		assert.Equal(t, directory, selected.PackageDir)
		assert.Equal(t, commit, opened.RepositoryScope.Commit)
		return brief
	}
	chosen := start("36d63ad7-06b7-4fde-9c9f-4b8766222519", command)
	other := start("305654ec-6c66-411d-a073-5ed8a280175b", otherCommand)

	draft, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	files := buildMinimalStudioDesign([]string{"alpha"})
	const model = "diagram/model/model.go"
	files[model] = strings.Replace(files[model], `Key("alpha")`, `Key("alpha")
			Prop("implementationPackage", "`+implementation+`")
			Prop("commandPackage", "`+command+`")`, 1)
	writeWorkspaceFiles(t, draft.DraftFolder, files)
	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{
		model: strings.Replace(files[model], `"`+command+`"`, `"`+noEntrypoint+`"`, 1),
	})
	unusable := mustRefreshStory(t, cp, guide)
	assert.Empty(t, unusable.ServicePlacements)
	assert.True(t, slices.ContainsFunc(unusable.Diagnostics, func(diagnostic *genhighbay.StudioDesignDiagnostic) bool {
		return diagnostic.Code == "missing_program_entrypoint" && derefStr(diagnostic.CommandDir) == noEntrypoint &&
			strings.Contains(diagnostic.Message, "reopen the saved request in Discover on the new commit")
	}), "the first refresh explains which program needs a main function")
	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{model: files[model]})

	// Placement must enable the usual import check even for a source file
	// ignored by this host's Go compiler.
	const invalidImport = implementation + "/design/flags_plan9.go"
	const flagsPackage = "example.com/studiobuild/shared/flags"
	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{
		invalidImport: "package design\n\nimport _ \"" + flagsPackage + "\"\n",
	})
	_, err = cp.RefreshStory(guide)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	blocked, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	require.Equal(t, "failed", blocked.State)
	require.NotNil(t, blocked.Diagnostic)
	assert.Contains(t, *blocked.Diagnostic, invalidImport)
	assert.Contains(t, *blocked.Diagnostic, flagsPackage)
	require.NoError(t, os.Remove(filepath.Join(draft.DraftFolder, filepath.FromSlash(invalidImport))))

	refresh := mustRefreshStory(t, cp, guide)
	placement := &genhighbay.ServicePlacement{
		ServiceKey: "alpha", ImplementationDir: implementation, CommandDir: new(command),
		Code: "new", AdoptedCommandFileCount: new(existingFiles),
	}
	require.Contains(t, refresh.ServicePlacements, placement, "%+v", refresh.Diagnostics)
	propose := &genhighbay.ProposeChangePayload{
		ChangeID: other.ChangeID, StoryRefreshOpID: refresh.OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary:     "The ping command serves a Goa method that returns the supplied text.",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{}, Examples: []*genhighbay.CP1AnalysisExample{},
			PreservedBehaviors: []string{},
		},
	}
	_, err = cp.ProposeChange(guide, propose)
	assertRefusalSays(t, err, "unprocessable", "the proposal must use the main package selected for this request in Discover")
	propose.ChangeID = chosen.ChangeID
	card, err := cp.ProposeChange(guide, propose)
	require.NoError(t, err)
	proposal, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	require.Equal(t, []*genhighbay.ServicePlacement{placement}, proposal.NewServiceCode)
	list := &genhighbay.ListProposalCommandFilesPayload{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}
	first, err := cp.ListProposalCommandFiles(user, list)
	require.NoError(t, err)
	require.Len(t, first.Paths, proposalCommandFilePageSize)
	require.NotNil(t, first.NextCursor)
	list.Cursor = new(encodeCursor(other.ChangeID+"/"+card.RequestRevision, proposalCommandFilePageSize))
	_, err = cp.ListProposalCommandFiles(user, list)
	assertRefusalSays(t, err, "unprocessable", "select the next page of this proposal's command files")
	list.Cursor = first.NextCursor
	second, err := cp.ListProposalCommandFiles(user, list)
	require.NoError(t, err)
	assert.Equal(t, existingFiles, len(first.Paths)+len(second.Paths))
	assert.Equal(t, commit, second.Commit)
	assert.Nil(t, second.NextCursor)
	assert.Contains(t, first.Paths, mainFile)
	selectFile := &genhighbay.GetProposalCommandFilePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Path: mainFile,
	}
	writeWorkspaceFiles(t, repo, map[string]string{mainFile: mainSource + "// local edits\n"})
	committed, err := cp.GetProposalCommandFile(user, selectFile)
	require.NoError(t, err)
	text, ok := committed.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, mainSource, string(text))
	assert.Equal(t, commit, committed.Commit)
	writeWorkspaceFiles(t, repo, map[string]string{mainFile: mainSource})
	for _, outside := range []string{otherCommand + "/main.go", nested + "/main.go", "go.mod"} {
		_, err := cp.GetProposalCommandFile(user, &genhighbay.GetProposalCommandFilePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Path: outside,
		})
		assertRefusalSays(t, err, "not_found", "outside this proposal's command files")
	}
	_, err = cp.GetProposalCommandFile(guide, selectFile)
	assertRefusalSays(t, err, "forbidden", "only the project owner")
	_, err = cp.GetProposalCommandFile(user, &genhighbay.GetProposalCommandFilePayload{
		ChangeID: other.ChangeID, RequestRevision: card.RequestRevision, Path: mainFile,
	})
	assertServiceError(t, err, "not_found")
	resolvedSuite, err := cp.cards.readDraftSuiteCommit(t.Context(), loadChange(t, cp, card.ChangeID).designCommit)
	require.NoError(t, err)
	require.Contains(t, resolvedSuite["eval/go.mod"], "module example.com/studiobuild/eval")

	// Running the standalone generator over that design cannot take the
	// existing command even though the proposal can describe it.
	standalone := t.TempDir()
	writeWorkspaceFiles(t, standalone, files)
	writeWorkspaceFiles(t, standalone, map[string]string{"go.mod": goMod, "go.sum": goSum, mainFile: mainSource})
	root, err := os.OpenRoot(standalone)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	snapshot, err := designeval.ReadModuleSnapshotFromRoot(t.Context(), standalone, root)
	require.NoError(t, err)
	generated, err := cp.evaluator.GenerateRepository(t.Context(), root, designeval.ModuleSnapshot{
		Files: snapshot, Source: designeval.SourceFromRoot(root),
	})
	assert.ErrorContains(t, err, "would take over "+mainFile)
	assert.Empty(t, generated)
	assert.NoFileExists(t, filepath.Join(standalone, importguard.InventoryPath))

	agreement, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	_, err = cp.GetProposalCommandFile(user, selectFile)
	assertServiceError(t, err, "conflict")
	started, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
		ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision,
	})
	require.NoError(t, err)
	require.Equal(t, genhighbay.BuildSetupStateKindReady, started.Progress.Setup.Progress.Kind(), "%+v", started.Progress.Setup)
	saved := mustOpenBuildFile(t, cp)
	require.Len(t, saved.Slices, 1)
	builder := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: saved.Slices[0].WorkerHandle, Kind: CallerBuilder})
	assignment, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.NotNil(t, assignment.ImplementationDir)
	assert.Equal(t, implementation, *assignment.ImplementationDir)
	require.NotNil(t, assignment.WritableCommandDir)
	assert.Equal(t, command, *assignment.WritableCommandDir)
	assert.FileExists(t, filepath.Join(assignment.WorkingFolder, "gen", "alpha", "service.go"))
	for _, dir := range []string{repo, standalone, assignment.WorkingFolder} {
		got, err := os.ReadFile(filepath.Join(dir, mainFile))
		require.NoError(t, err)
		assert.Equal(t, mainSource, string(got))
	}

	// The saved agreement continues to distinguish this existing command
	// from a planned new directory when the project's base changes.
	moved := commitStudioDeletion(t, repo, string(commit), "remove-ping-command", mainFile)
	revision, found, err := loadChange(t, cp, agreement.ChangeID).revisionAt(agreement.RequestRevision)
	require.NoError(t, err)
	require.True(t, found)
	base, _, err := cp.synthesizeBuildTargetBase(t.Context(), revision, testSourceStarterLayout,
		repo, "", buildTarget{ProjectCommit: moved}, 1, 0, buildFile{})
	assert.Empty(t, base)
	assert.ErrorContains(t, err, "the selected program at "+command+" needs a func main")

	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{
		model: strings.Replace(files[model], `"`+command+`"`, `"`+otherCommand+`"`, 1),
	})
	changed := mustRefreshStory(t, cp, guide)
	analysis := studioCP1RevisionAnalysis(agreement.Examples)
	analysis.Summary = "Return the supplied ping through another program."
	_, err = cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision,
		Prompt: agreement.Prompt, RevisionNote: "Move the ping endpoint to the reporting command.",
		StoryRefreshOpID: changed.OpID, Analysis: analysis,
	})
	assertRefusalSays(t, err, "unprocessable", "the proposal must use the main package selected for this request in Discover")
	assert.Equal(t, agreement.RequestRevision, loadChange(t, cp, agreement.ChangeID).latest().card.RequestRevision)
}
