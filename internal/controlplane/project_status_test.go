// This file exercises the status callback with saved cards, runs and one Git history.
package controlplane

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestProjectStatusFollowsSavedChange exercises the project management
// callback. No agents, promotion checks or builds run. The tiny Git fixture
// proves that taking the passed commit changes the status on the next read.
func TestProjectStatusFollowsSavedChange(t *testing.T) {
	t.Parallel()
	cards, err := openCardStore(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cards.close()) })
	workspace := realTempDir(t)
	const owner = "alice@example.com"
	guide := &genhighbay.TeamRoleState{
		Role: "guide", Handle: "guide-test", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "question",
		Assignment: "no_work", Choice: &genhighbay.RoleAgentChoice{Client: "codex", Program: "/bin/codex"},
		ActiveChangeID: new("chg-next"), Activity: new("Updating the design draft"),
	}
	builder := &genhighbay.TeamRoleState{
		Role: "builder", Handle: "builder-test", State: "not_started", Attention: "none", Assignment: "no_work",
	}
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
		Team: "test-project", Roles: []*genhighbay.TeamRoleState{guide, builder},
	}}
	runsDir := realTempDir(t)
	cp := &ControlPlane{
		cards: cards, initialWorkspaceRoot: workspace, activeWorkspaceDir: workspace,
		team: TeamBinding{Owner: owner, Service: team}, runsDir: runsDir,
		verifier: storedVerification{cfg: &VerificationConfig{
			Plan: verify.Plan{SuiteCommit: strings.Repeat("2", 40)},
		}},
	}

	check := func(stage, attention string, card *genhighbay.ChangeCard) {
		t.Helper()
		status, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		require.NoError(t, genproject.ValidateProjectStatusValue(status))
		assert.Equal(t, stage, status.Stage)
		assert.Equal(t, attention, status.Attention)
		assert.Equal(t, filepath.Base(workspace), status.ProjectName)
		assert.Equal(t, workspace, status.Directory)
		assert.Equal(t, "test-project", status.Team)
		// Each role keeps whether it has a terminal the page can open: the
		// guide does, the builder that has not started does not.
		assert.Equal(t, []*genproject.RoleStatus{
			{
				Role: guide.Role, Handle: guide.Handle, HasTerminal: true, TerminalManaged: true, State: guide.State,
				Attention: guide.Attention, Assignment: guide.Assignment,
				Choice:         (*genproject.RoleAgentChoice)(guide.Choice),
				ActiveChangeID: guide.ActiveChangeID, Activity: guide.Activity,
			},
			{
				Role: builder.Role, Handle: builder.Handle, HasTerminal: false, TerminalManaged: false, State: builder.State,
				Attention: builder.Attention, Assignment: builder.Assignment,
			},
		}, status.Roles)
		if card == nil {
			assert.Empty(t, status.ChangeID)
			assert.Empty(t, status.ChangeTitle)
		} else {
			assert.Equal(t, card.ChangeID, status.ChangeID)
			assert.Equal(t, card.Summary, status.ChangeTitle)
		}
	}

	check("describe", "The Architect needs your attention.", nil)
	guide.State, guide.Attention = "waiting", "none"
	team.personQuestions = []*genhighbay.PersonQuestionRequest{{
		QuestionID: "q-status-1", Role: "guide", Handle: guide.Handle,
		Subject:  &genhighbay.PersonQuestionSubject{Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{})},
		Question: "Should reminders include the due date?",
		Message:  &genhighbay.TeamMessageRef{Channel: fixtureTeamChannel, Seq: 1, SentAtMs: 1700000001000},
		AskedAt:  "2026-01-01T00:00:00Z",
	}}
	check("describe", "The Architect needs your attention.", nil)
	team.personQuestions = nil
	confirmed := saveCard(t, cp, nil)
	check("build", "Start a build for the current agreement.", confirmed)
	pending := saveStatusProposal(t, cp, owner, "chg-next")
	saveStatusProposal(t, cp, "another@example.com", "chg-other")
	check("agree", "Review and confirm the change.", pending)

	startedAt := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	build := buildFile{
		ChangeID: confirmed.ChangeID, RequestRevision: confirmed.RequestRevision, StartedAt: startedAt,
		Number: 1, Base: strings.Repeat("3", 40), Roles: buildRolesBuilderOnly,
		DesignCommit: strings.Repeat("d", 40),
		MadeFrom:     madeFromSnapshot{Start: madeFromStart{Write: 1}},
		TestWriter:   testWriterAssignment{State: testsAssigned},
	}
	require.NoError(t, cards.saveOpenBuild(build))
	writeListedRun(t, runsDir, owner, confirmed, strings.Repeat("1", 32), startedAt.Add(-time.Second), true)
	check("build", "", confirmed)

	writeListedRun(t, runsDir, owner, confirmed, strings.Repeat("2", 32), startedAt.Add(2*time.Second), false)
	check("check", "Review the latest check.", confirmed)

	ensureBuildFixtureRepository(t, workspace)
	productionBuildGit(t, workspace, "switch", "--quiet", "-c", "candidate")
	productionBuildGit(t, workspace, "commit", "--quiet", "--allow-empty", "-m", "Verified change")
	candidate := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-")
	writeListedRunAt(t, runsDir, owner, confirmed, strings.Repeat("3", 32), startedAt, true, candidate, verifyrun.StoryContext{})
	check("approve", "Review the passing check for approval.", confirmed)

	productionBuildGit(t, workspace, "merge", "--quiet", "--ff-only", candidate)
	check("merged", "", confirmed)
	require.NoError(t, cards.saveMadeFrom(madeFromRecord{
		Write: 2,
		Start: madeFromStart{Write: 2, Dropped: &droppedBuild{
			ChangeID: confirmed.ChangeID, StartedAt: startedAt, Number: build.Number,
		}},
	}))
	check("agree", "Review and confirm the change.", pending)
	assert.Len(t, team.calls, 9)
	for _, call := range team.calls {
		assert.Equal(t, "read", call)
	}
}

// TestProjectStatusAfterBuildCloses checks that all readers use the latest
// landing after a change has landed twice, without confusing a newer agreement
// with the earlier merge.
func TestProjectStatusAfterBuildCloses(t *testing.T) {
	t.Parallel()
	const owner = "alice@example.com"
	cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: owner, Service: &teamServiceFixture{}}})
	card := buildableChange(t, cp, "refunds")
	build := numberedTargetFixture(t, cp, card, 1)
	state := projectBuilds{Current: &build}
	target := build.newestAcceptedTarget()
	state.finishCurrentBuild(&buildMerge{TargetID: target.ID, RunID: strings.Repeat("a", 32)})
	saveProjectTargetFixture(t, cp, state)

	status, err := cp.ProjectStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, card.ChangeID, status.ChangeID)
	assert.Equal(t, "merged", status.Stage)
	assert.Empty(t, status.Attention)

	proposed := proposeRevision(t, cp, card.ChangeID, card.RequestRevision, "Add a receipt after the refund.")
	require.NotNil(t, proposed.ProposedRevision)
	current := adoptProposal(t, cp, card.ChangeID, proposed.ProposedRevision)
	require.NotEqual(t, card.RequestRevision, current.RequestRevision)
	buildRequest := &genhighbay.GetBuildPayload{ChangeID: current.ChangeID}
	changeRequest := &genhighbay.GetChangePayload{ChangeID: current.ChangeID}
	waiting, err := cp.GetBuild(agreedUser, buildRequest)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.ChangeBuildStateKindNotStarted, waiting.Build.Kind())
	before, err := cp.GetChange(agreedUser, changeRequest)
	require.NoError(t, err)
	require.NotNil(t, before.LastMerge)
	assert.Equal(t, card.RequestRevision, before.LastMerge.RequestRevision)
	assert.Nil(t, before.LandedApproval)

	second := numberedTargetFixture(t, cp, current, 2)
	state.Current = &second
	newest := second.newestAcceptedTarget()
	runID := strings.Repeat("b", 32)
	state.finishCurrentBuild(&buildMerge{TargetID: newest.ID, RunID: runID})
	saveProjectTargetFixture(t, cp, state)

	status, err = cp.ProjectStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "merged", status.Stage)
	assert.Equal(t, current.Summary, status.ChangeTitle)
	workspace, err := cp.GetWorkspace(agreedUser)
	require.NoError(t, err)
	require.Len(t, workspace.Merged, 1)
	landed := workspace.Merged[0]
	assert.Equal(t, current.RequestRevision, landed.RequestRevision)
	assert.Equal(t, genhighbay.BuildTargetID(newest.ID), landed.TargetID)
	assert.Equal(t, runID, landed.RunID)
	assert.Nil(t, landed.Landing, "a merge observed outside Highbay has no recorded branch landing")

	closed, err := cp.GetBuild(agreedUser, buildRequest)
	require.NoError(t, err)
	latest, ok := closed.Build.AsMerged()
	require.True(t, ok)
	assert.Equal(t, landed, latest)
	change, err := cp.GetChange(agreedUser, changeRequest)
	require.NoError(t, err)
	assert.Equal(t, landed, change.LastMerge)
	assert.Nil(t, change.LandedApproval)
	list, err := cp.ListChanges(agreedUser)
	require.NoError(t, err)
	require.Len(t, list.Changes, 1)
	assert.Equal(t, landed, list.Changes[0].LastMerge)
}

// saveStatusProposal writes an unconfirmed card under the indicated owner so
// the callback's selection can be tested without invoking the guide flow.
func saveStatusProposal(t *testing.T, cp *ControlPlane, owner, id string) *genhighbay.ChangeCard {
	t.Helper()
	card := &genhighbay.ChangeCard{
		ChangeID: id, Status: StatusNeedsConfirmation,
		Prompt: "Add a refund receipt.", Summary: "Add a refund receipt.",
	}
	var err error
	card.RequestRevision, err = computeCanonicalRevision(card, owner, "")
	require.NoError(t, err)
	saveMetadataRecord(t, cp, storedChangeCard{card: card, owner: owner})
	return card
}
