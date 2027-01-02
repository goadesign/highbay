// This file checks the way on from saved state Highbay could not read: what
// the workspace names, what stays untouched, and that following it works.
package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStartBuildKeepsAnUnreadableBuildHistory merges one request and leaves a
// second one ready, then makes the saved build history unreadable. Starting a
// build refuses and changes no file, and the merged request is never offered
// for a second build. Both requests keep their place once the file reads again.
func TestStartBuildKeepsAnUnreadableBuildHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// damaged replaces the saved history, or is nil to keep it.
		damaged []byte
		// mode is the history file's permission while the build starts.
		mode     os.FileMode
		recovery genhighbay.UnreadableRecovery
		refusal  string
		message  string
	}{
		{
			name: "damaged", damaged: []byte(`{} {}`), mode: 0o600, recovery: "reset_project",
			refusal: "conflict", message: "run highbay reset in the project folder",
		},
		{
			name: "could not be opened", mode: 0, recovery: "retry",
			refusal: "unavailable", message: "Nothing was removed.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cp := newBuildControlPlane(t, Options{})
			user := asCaller("alice@example.com", CallerUser)
			merged := orderedAgreementFixture(t, cp, "a-refunds")
			next := orderedAgreementFixture(t, cp, "b-receipt")
			target := strings.Repeat("1", 32)
			saveProjectTargetFixture(t, cp, projectBuilds{Finished: []finishedBuild{{
				Number: 1, ChangeID: merged.ChangeID, StartedAt: time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC),
				Merge: &buildMerge{TargetID: target, RunID: strings.Repeat("2", 32)},
				Targets: []buildTarget{{
					ID: target, ProjectCommit: strings.Repeat("d", 40), DesignCommit: strings.Repeat("b", 40),
					Cause: buildTargetAgreement, Agreements: []buildAgreement{merged},
				}},
			}}})
			path := filepath.Join(cp.cards.dir, openBuildRecordFile)
			saved, err := os.ReadFile(path)
			require.NoError(t, err)
			held := saved
			if tc.damaged != nil {
				held = tc.damaged
			}
			require.NoError(t, os.WriteFile(path, held, 0o600))
			require.NoError(t, os.Chmod(path, tc.mode))

			_, err = cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
				Agreements: []*genhighbay.BuildAgreement{next.reference()},
				Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
			})
			assertRefusalSays(t, err, tc.refusal, tc.message)
			workspace, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.Equal(t, []*genhighbay.UnreadableWorkspaceChange{{
				Subject: "build_history", Recovery: tc.recovery,
			}}, workspace.Unreadable)
			assert.Empty(t, workspace.ReadyAgreements, "a merged request must not look ready to build again")
			waiting := make([]string, 0, len(workspace.WaitingAgreements))
			for _, agreement := range workspace.WaitingAgreements {
				waiting = append(waiting, agreement.ChangeID)
			}
			assert.ElementsMatch(t, []string{merged.ChangeID, next.ChangeID}, waiting, "no agreed request disappears")

			require.NoError(t, os.Chmod(path, 0o600))
			kept, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, held, kept)
			files, err := filepath.Glob(path + "*")
			require.NoError(t, err)
			assert.Equal(t, []string{path}, files, "no copy of the history is set aside")

			require.NoError(t, os.WriteFile(path, saved, 0o600))
			workspace, err = cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.Empty(t, workspace.Unreadable)
			assert.Equal(t, []*genhighbay.BuildAgreement{next.reference()}, workspace.ReadyAgreements)
			require.Len(t, workspace.Merged, 1)
			assert.Equal(t, merged.ChangeID, workspace.Merged[0].ChangeID)
		})
	}
}

// TestDesignCheckNamesWhatItCannotRead makes a saved request or the build
// history unreadable and checks a design. The Architect reads which one it is
// and the step that helps, and the workspace names the same step. When that
// step is to try again, the check starts as soon as the file opens.
func TestDesignCheckNamesWhatItCannotRead(t *testing.T) {
	// The check's compiler never answers; an accepted check proves the point.
	installFakeGo(t, "#!/bin/sh\nexec sleep 600\n")
	const request, history = "request", "build_history"
	guide := asCaller("alice@example.com", CallerGuide)
	user := asCaller("alice@example.com", CallerUser)
	for _, tc := range []struct {
		name string
		// unreadable says which saved file fails.
		unreadable genhighbay.UnreadableSubject
		// draft makes the Architect's draft folder before the file fails.
		draft bool
		// damaged replaces the file's content, which otherwise can't be opened.
		damaged bool
		// initialized marks a project past first use. Before that, every draft
		// operation reads the build history first.
		initialized bool
		refusal     string
		message     string
	}{
		{
			name: "damaged request", unreadable: request, damaged: true, refusal: "conflict",
			message: `Highbay can't read the saved request "Cap refunds" (refunds), so it can't work on this design.`,
		},
		{
			name: "damaged request beside a draft", unreadable: request, draft: true, damaged: true, refusal: "conflict",
			message: `Highbay can't read the saved request "Cap refunds" (refunds), so it can't work on this design.`,
		},
		{
			name: "request could not be opened", unreadable: request, refusal: "unavailable",
			message: `Highbay couldn't open the saved request "Cap refunds" (refunds), so it couldn't work on this design.`,
		},
		{
			name: "request beside a draft could not be opened", unreadable: request, draft: true, refusal: "unavailable",
			message: `Highbay couldn't open the saved request "Cap refunds" (refunds), so it couldn't work on this design.`,
		},
		{
			name: "damaged build history", unreadable: history, damaged: true, refusal: "conflict",
			message: "Highbay can't read this project's build history, so it can't work on this design.",
		},
		{
			name: "damaged build history after first use", unreadable: history, draft: true, damaged: true,
			initialized: true, refusal: "conflict",
			message: "Highbay can't read this project's build history, so it can't work on this design.",
		},
		{
			name: "build history could not be opened", unreadable: history, refusal: "unavailable",
			message: "Highbay couldn't open this project's build history, so it couldn't work on this design.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := realTempDir(t)
			cp := newControlPlane(t, Options{WorkspaceDir: project})
			cp.storyRefreshWait = 50 * time.Millisecond
			// The folder has no Go module yet, so the proposal needs no check.
			card := mustPropose(t, cp, guide, "refunds", "Cap refunds", refundAnalysis("Cap refunds"))
			writeWorkspaceFiles(t, project, validWorkspaceStub("package design\n"))
			saveProjectTargetFixture(t, cp, projectBuilds{})
			if tc.draft {
				readDraftForTest(t, cp)
			}
			if tc.initialized {
				require.NoError(t, cp.writeWorkspaceRecord(workspaceFile{Dir: "."}))
			}
			want := &genhighbay.UnreadableWorkspaceChange{Subject: tc.unreadable, Recovery: "retry"}
			path := filepath.Join(cp.cards.dir, openBuildRecordFile)
			if tc.unreadable == request {
				path = cp.cards.path(card.ChangeID)
				want.ChangeID, want.Summary = &card.ChangeID, new("Cap refunds")
			}
			if tc.damaged {
				want.Recovery = "reset_project"
				require.NoError(t, os.WriteFile(path, []byte(`{} {}`), 0o600))
			} else {
				require.NoError(t, os.Chmod(path, 0))
			}

			_, refusal := cp.RefreshStory(guide)
			assertRefusalSays(t, refusal, tc.refusal, tc.message)
			if tc.unreadable == history && !tc.initialized {
				_, err := cp.UpdateDraft(guide)
				assertRefusalSays(t, err, tc.refusal, tc.message)
			}
			workspace, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.Equal(t, []*genhighbay.UnreadableWorkspaceChange{want}, workspace.Unreadable)
			if tc.damaged {
				assert.ErrorContains(t, refusal, "Tell the person to run highbay reset in the project folder.")
				return
			}
			require.NoError(t, os.Chmod(path, 0o600))
			_, err = cp.RefreshStory(guide)
			require.NoError(t, err, "the check starts once the file opens")
			workspace, err = cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.Empty(t, workspace.Unreadable)
		})
	}
}

// TestLostRequestTextLetsThePersonSendItAgain damages the submitted text of a
// request that has no design yet. The workspace asks for a new request, and the
// new one gets its design although the damaged one is still there.
func TestLostRequestTextLetsThePersonSendItAgain(t *testing.T) {
	installFakeGo(t, "#!/bin/sh\nexec sleep 600\n")
	const owner, words = "alice@example.com", "Keep track of credits"
	guide, user := asCaller(owner, CallerGuide), asCaller(owner, CallerUser)
	project := realTempDir(t)
	writeWorkspaceFiles(t, project, validWorkspaceStub("package design\n"))
	cp := newControlPlane(t, Options{WorkspaceDir: project})
	cp.storyRefreshWait = 50 * time.Millisecond
	saveBriefFixture(t, cp, owner, "credits", words)
	manifest := filepath.Join(cp.cards.dir, briefsDirectory, briefDirectoryName("credits"), briefManifest)
	require.NoError(t, os.WriteFile(manifest, []byte("{"), 0o600))
	lost := []*genhighbay.UnreadableWorkspaceChange{{Subject: "request", Recovery: "new_request"}}
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, lost, workspace.Unreadable)

	sent, err := cp.SubmitBrief(user, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "0f6a7c52-9d0b-4f53-8a55-9a0ce0a3c1de", Brief: words,
	})
	require.NoError(t, err)
	_, err = cp.RefreshStory(guide)
	require.NoError(t, err, "a lost text stops no design check")
	checked := seedStoryRefreshForTest(t, cp, owner, storyRefreshStateSucceeded, nil, "")
	card, err := testchange.OpenedDesignCard(cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID: sent.ChangeID, StoryRefreshOpID: &checked, Analysis: refundAnalysis("Track credits"),
	}))
	require.NoError(t, err)
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, lost, workspace.Unreadable)
	require.Len(t, workspace.Designing, 1)
	assert.Equal(t, card.ChangeID, workspace.Designing[0].ChangeID)
	assert.Equal(t, genhighbay.ChangeStage("proposal"), workspace.Designing[0].State)
}

// TestBuildStartsAgainAfterResettingAnOpenBuild loses the submitted text of a
// request while its build is open and a Builder has uncommitted work. The
// workspace asks for the reset. Once the project's saved state is gone, the
// next request builds under the next number in the same working copies, and the
// earlier work stays on the earlier build's branch. The project package checks
// what highbay reset itself removes.
//
// It makes real Git working copies twice, because the next number and the kept
// work come from Git alone.
func TestBuildStartsAgainAfterResettingAnOpenBuild(t *testing.T) {
	t.Parallel()
	var opts Options
	repo, _, cp := newStudioBuildHarness(t, func(o *Options) { opts = *o })
	user := asCaller(studioOwner, CallerUser)
	builder := asCaller(studioOwner, CallerBuilder)
	start := func(cp *ControlPlane, changeID string) *genhighbay.BuilderAssignment {
		t.Helper()
		card := confirmTwoServiceBuild(t, cp, repo, changeID)
		useStudioTwoServiceGeneration(t, cp)
		_, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
			ChangeID: changeID, RequestRevision: card.RequestRevision,
		})
		require.NoError(t, err)
		assignment, err := getBuilderMaterial(cp, builder)
		require.NoError(t, err)
		return assignment
	}
	earlier := start(cp, "a-refunds")
	assert.Equal(t, testwriter.SliceBranch(1, "alpha"), earlier.Branch)
	const note = "services/alpha/note.go"
	writeWorkspaceFiles(t, earlier.WorkingFolder, map[string]string{note: "package alpha\n"})

	manifest := filepath.Join(opts.CardsDir, briefsDirectory, briefDirectoryName("a-refunds"), briefManifest)
	require.NoError(t, os.WriteFile(manifest, []byte("{"), 0o600))
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.UnreadableWorkspaceChange{{
		Subject: "request", Recovery: "reset_project", ChangeID: new("a-refunds"),
	}}, workspace.Unreadable)

	require.NoError(t, cp.Close())
	require.NoError(t, os.RemoveAll(opts.CardsDir))
	fresh, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, fresh.Close()) })
	next := start(fresh, "b-receipt")
	assert.Equal(t, testwriter.SliceBranch(2, "alpha"), next.Branch)
	assert.Equal(t, earlier.WorkingFolder, next.WorkingFolder)
	assert.NoFileExists(t, filepath.Join(next.WorkingFolder, filepath.FromSlash(note)))
	assert.Equal(t, "package alpha", productionBuildGit(t, repo, "show", earlier.Branch+":"+note))
}
