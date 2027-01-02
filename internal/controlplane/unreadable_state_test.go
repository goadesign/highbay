// This file checks the way on from saved state Highbay could not read: what
// the workspace names, what stays untouched, and that following it works.
package controlplane

import (
	"context"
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
			name: "null", damaged: []byte(`null`), mode: 0o600, recovery: "reset_project",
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

// TestFailedReadNamesItsOwnRequest makes two requests unreadable for different
// reasons. Each read names the request it was asked for and the step for that
// one, whichever of the two Highbay finds first in its folder.
func TestFailedReadNamesItsOwnRequest(t *testing.T) {
	t.Parallel()
	const owner = "alice@example.com"
	guide, user := asCaller(owner, CallerGuide), asCaller(owner, CallerUser)
	for _, ids := range [][2]string{{"refunds", "credits"}, {"credits", "refunds"}} {
		damaged, other := ids[0], ids[1]
		t.Run(damaged+" damaged, "+other+" could not be opened", func(t *testing.T) {
			t.Parallel()
			cp := newControlPlane(t, Options{})
			for _, id := range ids {
				mustPropose(t, cp, guide, id, "Track "+id, refundAnalysis("Track "+id))
			}
			require.NoError(t, os.WriteFile(cp.cards.path(damaged), []byte("{"), 0o600))
			require.NoError(t, os.Chmod(cp.cards.path(other), 0))
			want := []*genhighbay.UnreadableWorkspaceChange{
				{Subject: "request", Recovery: "reset_project", ChangeID: &damaged, Summary: new("Track " + damaged)},
				{Subject: "request", Recovery: "retry", ChangeID: &other, Summary: new("Track " + other)},
			}
			workspace, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.ElementsMatch(t, want, workspace.Unreadable)
			for _, state := range want {
				for _, caller := range []context.Context{user, guide} {
					_, err := cp.GetChange(caller, &genhighbay.GetChangePayload{ChangeID: *state.ChangeID})
					assertUnreadable(t, err, state)
				}
			}
		})
		t.Run(damaged+" damaged without its text, "+other+" lost its text", func(t *testing.T) {
			t.Parallel()
			cp := newControlPlane(t, Options{})
			mustPropose(t, cp, guide, damaged, "Track "+damaged, refundAnalysis("Track "+damaged))
			saveBriefFixture(t, cp, owner, other, "Track "+other)
			require.NoError(t, os.WriteFile(cp.cards.path(damaged), []byte("{"), 0o600))
			for _, id := range ids {
				require.NoError(t, os.Remove(briefManifestPath(cp, id)))
			}
			workspace, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.Len(t, workspace.Unreadable, len(ids), "a request with two damaged files is listed once")
			for id, recovery := range map[string]genhighbay.UnreadableRecovery{damaged: "reset_project", other: "new_request"} {
				_, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: id})
				assertUnreadable(t, err, &genhighbay.UnreadableWorkspaceChange{
					Subject: "request", Recovery: recovery, ChangeID: &id,
				})
			}
		})
	}
}

// TestFailedReadNamesTheStepThatHelps makes one saved file of a request
// unreadable. The read that needs the file fails with the same step as the
// workspace, and its message tells an agent what to do next.
func TestFailedReadNamesTheStepThatHelps(t *testing.T) {
	t.Parallel()
	const (
		owner  = "alice@example.com"
		id     = "refunds"
		asked  = "Refunds up to $50 are instant."
		reset  = "Tell the person to run highbay reset in the project folder."
		retry  = "Repeat this call once."
		resend = "To go on with this work, start a new request."
	)
	user := asCaller(owner, CallerUser)
	getChange := func(cp *ControlPlane) error {
		_, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: id})
		return err
	}
	readText := func(cp *ControlPlane) error {
		_, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: id})
		return err
	}
	request := genhighbay.UnreadableWorkspaceChange{Subject: "request", ChangeID: new(id)}
	named := request
	named.Summary = new(asked)
	history := genhighbay.UnreadableWorkspaceChange{Subject: "build_history"}
	for _, tc := range []struct {
		name string
		// designed gives the request a design. Otherwise it has its text alone.
		designed bool
		damage   func(t *testing.T, cp *ControlPlane)
		read     func(cp *ControlPlane) error
		// want is the named state without its step.
		want     genhighbay.UnreadableWorkspaceChange
		recovery genhighbay.UnreadableRecovery
		message  string
	}{
		{
			name: "damaged text", read: readText, want: request, recovery: "new_request", message: resend,
			damage: func(t *testing.T, cp *ControlPlane) {
				require.NoError(t, os.WriteFile(briefManifestPath(cp, id), []byte("null"), 0o600))
			},
		},
		{
			name: "missing text", read: readText, want: request, recovery: "new_request", message: resend,
			damage: func(t *testing.T, cp *ControlPlane) {
				require.NoError(t, os.Remove(briefManifestPath(cp, id)))
			},
		},
		{
			name: "text could not be opened", read: readText, want: request, recovery: "retry", message: retry,
			damage: func(t *testing.T, cp *ControlPlane) {
				require.NoError(t, os.Chmod(briefManifestPath(cp, id), 0))
			},
		},
		{
			name: "missing text of a design", designed: true, read: readText, want: request, recovery: "reset_project", message: reset,
			damage: func(t *testing.T, cp *ControlPlane) {
				require.NoError(t, os.RemoveAll(filepath.Dir(briefManifestPath(cp, id))))
			},
		},
		{
			name: "missing design file", designed: true, read: getChange, want: named, recovery: "reset_project", message: reset,
			damage: func(t *testing.T, cp *ControlPlane) {
				detail := loadMetadataRecord(t, cp, id).evaluation.ref.Detail
				require.NoError(t, os.Remove(filepath.Join(cp.cards.dir, cardEvidenceDirectory, detail.Digest+".json")))
			},
		},
		{
			name: "damaged build history", designed: true, read: getChange, want: history, recovery: "reset_project", message: reset,
			damage: func(t *testing.T, cp *ControlPlane) {
				require.NoError(t, os.WriteFile(filepath.Join(cp.cards.dir, openBuildRecordFile), []byte("null"), 0o600))
			},
		},
		{
			name: "build history could not be opened", designed: true, read: getChange, want: history, recovery: "retry", message: retry,
			damage: func(t *testing.T, cp *ControlPlane) {
				saveProjectTargetFixture(t, cp, projectBuilds{})
				require.NoError(t, os.Chmod(filepath.Join(cp.cards.dir, openBuildRecordFile), 0))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cp := newBuildControlPlane(t, Options{})
			if tc.designed {
				buildableChange(t, cp, id)
			} else {
				saveBriefFixture(t, cp, owner, id, asked)
			}
			tc.damage(t, cp)
			tc.want.Recovery = tc.recovery
			err := tc.read(cp)
			assertUnreadable(t, err, &tc.want)
			assert.ErrorContains(t, mapMCPRefusal(err), tc.message)
			workspace, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.Len(t, workspace.Unreadable, 1)
			assert.Equal(t, tc.want.Subject, workspace.Unreadable[0].Subject)
			assert.Equal(t, tc.recovery, workspace.Unreadable[0].Recovery)
		})
	}

	t.Run("no such request", func(t *testing.T) {
		t.Parallel()
		cp := newControlPlane(t, Options{})
		saveBriefFixture(t, cp, "bob@example.com", "credits", asked)
		for _, unknown := range []string{id, "credits"} {
			_, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: unknown})
			assert.Equal(t, "not_found", goaErrorName(err), unknown)
		}
		assert.Equal(t, "not_found", goaErrorName(getChange(cp)))
	})
	t.Run("another owner's damaged request", func(t *testing.T) {
		t.Parallel()
		cp := newBuildControlPlane(t, Options{})
		buildableChange(t, cp, id)
		detail := loadMetadataRecord(t, cp, id).evaluation.ref.Detail
		require.NoError(t, os.Remove(briefManifestPath(cp, id)))
		require.NoError(t, os.Remove(filepath.Join(cp.cards.dir, cardEvidenceDirectory, detail.Digest+".json")))
		_, err := cp.ReadSubmittedBrief(
			asCaller("bob@example.com", CallerUser), &genhighbay.ReadSubmittedBriefPayload{ChangeID: id},
		)
		assert.Equal(t, "not_found", goaErrorName(err))
		text := request
		text.Recovery = "reset_project"
		assertUnreadable(t, readText(cp), &text)
	})
	t.Run("Highbay is closing", func(t *testing.T) {
		t.Parallel()
		cp := newControlPlane(t, Options{})
		mustPropose(t, cp, asCaller(owner, CallerGuide), id, asked, refundAnalysis(asked))
		require.NoError(t, cp.Close())
		card, text := named, request
		card.Recovery, text.Recovery = "retry", "retry"
		assertUnreadable(t, getChange(cp), &card)
		assertUnreadable(t, readText(cp), &text)
	})
}

// assertUnreadable checks that a read failed with the typed error that names
// want, and that the error says nothing about the file or its decoder.
func assertUnreadable(t *testing.T, err error, want *genhighbay.UnreadableWorkspaceChange) {
	t.Helper()
	var unreadable *genhighbay.UnreadableSavedState
	if assert.ErrorAs(t, err, &unreadable) {
		assert.Equal(t, want, unreadable.State)
		assert.NotRegexp(t, `\.json|unexpected EOF|permission denied`, unreadable.Message)
	}
}

// briefManifestPath returns the file that holds changeID's submitted text.
func briefManifestPath(cp *ControlPlane, changeID string) string {
	return filepath.Join(cp.cards.dir, briefsDirectory, briefDirectoryName(changeID), briefManifest)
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
	require.NoError(t, os.WriteFile(briefManifestPath(cp, "credits"), []byte("{"), 0o600))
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

	require.NoError(t, os.WriteFile(briefManifestPath(cp, "a-refunds"), []byte("{"), 0o600))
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
