// This file exercises the status callback with saved cards, runs and one Git history.
package controlplane

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestProjectStatusFollowsSavedChange exercises the project management
// callback. No agents, promotion checks or builds run. The tiny Git fixture
// proves that taking the passed commit changes the status on the next read.
func TestProjectStatusFollowsSavedChange(t *testing.T) {
	t.Parallel()
	workspace := realTempDir(t)
	const owner = "alice@example.com"
	guide := &genhighbay.TeamRoleState{
		Role: "guide", Handle: "guide-test", HasTerminal: true, TerminalManaged: true, State: "needs_you", Attention: "question",
		Assignment: "no_work", Choice: &genhighbay.SavedAgentChoice{
			Client: "codex", Program: "/bin/codex",
			Permission: genhighbay.NewRolePermissionUnattended(&genhighbay.AgentExecutable{Client: "codex", Program: "/bin/codex"}),
		},
		ActiveChangeID: new("chg-next"), Activity: new("Updating the design draft"),
	}
	builder := &genhighbay.TeamRoleState{
		Role: "builder", Handle: "builder-test", State: "not_started", Attention: "none", Assignment: "no_work",
	}
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
		Team: "test-project", Roles: []*genhighbay.TeamRoleState{guide, builder},
	}}
	runsDir := realTempDir(t)
	cp := newBuildControlPlane(t, Options{
		WorkspaceDir: workspace, Team: &TeamBinding{Owner: owner, Service: team},
		Verification: &VerificationConfig{
			RunsDir: runsDir, Plan: verify.Plan{SuiteCommit: strings.Repeat("2", 40)},
		},
	})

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
				Choice: &genproject.SavedAgentChoice{
					Client: "codex", Program: "/bin/codex",
					Permission: genproject.NewRolePermissionUnattended(&genproject.AgentExecutable{Client: "codex", Program: "/bin/codex"}),
				},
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
	questions := []*genhighbay.PersonQuestionRequest{{
		QuestionID: "q-status-1", Role: "guide", Handle: guide.Handle,
		Subject:  &genhighbay.PersonQuestionSubject{Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{})},
		Question: "Should reminders include the due date?",
		Message:  &genhighbay.TeamMessageRef{Channel: fixtureTeamChannel, Seq: 1, SentAtMs: 1700000001000},
		AskedAt:  "2026-01-01T00:00:00Z",
	}}
	team.personQuestions = questions
	check("describe", "The Architect needs your attention.", nil)
	team.personQuestions = nil
	confirmed := buildableChange(t, cp, "chg")
	check("build", "Start a build for the current agreement.", confirmed)

	user := asCaller(owner, CallerUser)
	agreement := &genhighbay.BuildAgreement{
		ChangeID: confirmed.ChangeID, RequestRevision: confirmed.RequestRevision,
	}
	setAside, err := cp.SetAsideChange(user, &genhighbay.SetAsideChangePayload{
		Agreement: agreement,
		From:      genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.BuildAgreement{agreement}, setAside.SetAsideAgreements)
	assert.Empty(t, setAside.ReadyAgreements)
	check("build", "", confirmed)
	team.personQuestions = questions
	check("build", "The Architect needs your attention.", confirmed)
	team.personQuestions = nil
	restored, err := cp.RestoreSetAsideChange(user, agreement)
	require.NoError(t, err)
	assert.Empty(t, restored.SetAsideAgreements)
	assert.Equal(t, []*genhighbay.BuildAgreement{agreement}, restored.ReadyAgreements)
	check("build", "Start a build for the current agreement.", confirmed)

	pending := saveStatusProposal(t, cp, owner, "chg-next")
	saveStatusProposal(t, cp, "another@example.com", "chg-other")
	check("agree", "Review and confirm the change.", pending)

	build := saveStoredBuildFixture(t, cp, confirmed)
	startedAt := build.StartedAt
	productionBuildGit(t, workspace, "switch", "--quiet", "-c", "candidate", build.CurrentBaseCommit())
	productionBuildGit(t, workspace, "commit", "--quiet", "--allow-empty", "-m", "Verified change")
	candidate := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-")
	saveAssembledCandidateFixture(t, cp, candidate)
	cp.mu.RLock()
	story, err := cp.acceptedVerificationStory(build, build.newestAcceptedTarget(), nil)
	cp.mu.RUnlock()
	require.NoError(t, err)
	writeListedRunAt(t, runsDir, owner, confirmed, strings.Repeat("1", 32), startedAt.Add(-time.Second), true, candidate, story)
	check("build", "", confirmed)
	writeListedRunAt(t, runsDir, owner, confirmed, strings.Repeat("2", 32), startedAt.Add(time.Second), false, candidate, story)
	check("check", "Review the latest check.", confirmed)
	writeListedRunAt(t, runsDir, owner, confirmed, strings.Repeat("3", 32), startedAt.Add(2*time.Second), true, candidate, story)
	check("approve", "Review the passing check for approval.", confirmed)
	// A revision of the built change asks its open question ahead of the
	// build's step, and postponing that review gives the build's step back.
	revision := proposeRevision(t, cp, confirmed.ChangeID, confirmed.RequestRevision, "Add a receipt after the refund.")
	check("approve", "Answer the proposal’s questions.", confirmed)
	_, err = cp.DeferProposal(user, &genhighbay.ChangeRevision{
		ChangeID: confirmed.ChangeID, RequestRevision: revision.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	check("approve", "Review the passing check for approval.", confirmed)

	// While the build is paused, its Builder's permission request stays out
	// of Needs you; the status line names the build's step first.
	cp.mu.Lock()
	paused, found, err := cp.cards.loadOpenBuild()
	if err == nil && found {
		paused.Paused = true
		err = cp.cards.saveOpenBuild(paused)
	}
	cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, found)
	builderRequests := func() []string {
		t.Helper()
		view, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		var kinds []string
		for _, item := range view.Waiting {
			if request, ok := item.Request.AsAgent(); ok && request.Role == "builder" {
				kinds = append(kinds, request.Kind)
			}
		}
		return kinds
	}
	builder.State, builder.Attention, builder.Assignment = "needs_you", "permission", "unread"
	check("approve", "Review the passing check for approval.", confirmed)
	assert.Empty(t, builderRequests())

	// Taking the passed commit outside Highbay closes the build, so its pause
	// no longer quiets the Builder in either view. With the build closed, the
	// postponed revision is the change's next step, as once the take is recorded.
	productionBuildGit(t, workspace, "merge", "--quiet", "--ff-only", candidate)
	check("agree", "The Builder needs your attention.", confirmed)
	assert.Equal(t, []string{"permission"}, builderRequests())

	// Adopting the postponed revision makes an agreement the taken build
	// never held: the status asks for its build instead of calling it merged,
	// and the closed build still quiets no worker once the step is set aside.
	adopted := adoptProposal(t, cp, confirmed.ChangeID, revision.ProposedRevision)
	check("build", "Start a build for the current agreement.", adopted)
	_, err = cp.SetAsideChange(user, &genhighbay.SetAsideChangePayload{
		Agreement: &genhighbay.BuildAgreement{ChangeID: adopted.ChangeID, RequestRevision: adopted.RequestRevision},
		From:      genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	require.NoError(t, err)
	check("build", "The Builder needs your attention.", adopted)
	assert.Equal(t, []string{"permission"}, builderRequests())
	builder.State, builder.Attention, builder.Assignment = "not_started", "none", "no_work"
	// Whether the branch took the paused build of the earlier agreement
	// decides whether it quiets workers, so a failed Git read fails the
	// status, as it fails the workspace. Once the build is no longer paused,
	// no answer depends on that read and the status does not make it.
	headFile := filepath.Join(workspace, ".git", "HEAD")
	head, err := os.ReadFile(headFile)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(headFile, []byte("ref: refs/heads/missing\n"), 0o644))
	_, err = cp.ProjectStatus(t.Context())
	var gitFailure *exec.ExitError
	assert.ErrorAs(t, err, &gitFailure)
	cp.mu.Lock()
	paused.Paused = false
	err = cp.cards.saveOpenBuild(paused)
	cp.mu.Unlock()
	require.NoError(t, err)
	check("build", "", adopted)
	require.NoError(t, os.WriteFile(headFile, head, 0o644))

	require.NoError(t, cp.cards.saveMadeFrom(madeFromRecord{
		Write: 2,
		Start: madeFromStart{Write: 2, Dropped: &droppedBuild{
			ChangeID: confirmed.ChangeID, StartedAt: startedAt, Number: build.Number,
		}},
	}))
	// Once its build is dropped the status follows the adopted agreement,
	// which is set aside and asks nothing.
	check("build", "", adopted)
	assert.Len(t, team.calls, 26)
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

// TestProjectStatusAfterEarlierTargetLands covers a build whose target [A]
// passed before Add B published and passed [A, B], when the project branch
// then takes only [A]'s candidate outside Highbay. The take closes the build
// for every reader: the workspace lists only A as merged and offers B for a
// new build, Start build accepts B, and the status names B's build step
// instead of the [A, B] pass. Recording the take changes none of them.
// Taking the [A, B] candidate as well lands B.
func TestProjectStatusAfterEarlierTargetLands(t *testing.T) {
	t.Parallel()
	workspace, runsDir := realTempDir(t), realTempDir(t)
	const owner = "alice@example.com"
	cp := newBuildControlPlane(t, Options{
		WorkspaceDir: workspace, Team: &TeamBinding{Owner: owner, Service: &teamServiceFixture{}},
		Verification: &VerificationConfig{RunsDir: runsDir, Plan: verify.Plan{SuiteCommit: strings.Repeat("2", 40)}},
	})
	user := asCaller(owner, CallerUser)
	status := func() []string {
		t.Helper()
		got, err := cp.ProjectStatus(t.Context())
		require.NoError(t, err)
		return []string{got.ChangeID, got.Stage, got.Attention}
	}
	// pass records a passing check of the build's newest target on candidate.
	pass := func(card *genhighbay.ChangeCard, candidate, runID string, after time.Duration) {
		t.Helper()
		saveAssembledCandidateFixture(t, cp, candidate)
		built := mustOpenBuildFile(t, cp)
		cp.mu.RLock()
		story, err := cp.acceptedVerificationStory(built, built.newestAcceptedTarget(), nil)
		cp.mu.RUnlock()
		require.NoError(t, err)
		writeListedRunAt(t, runsDir, owner, card, runID, built.StartedAt.Add(after), true, candidate, story)
	}
	a := buildableChange(t, cp, "chg-a")
	build := saveStoredBuildFixture(t, cp, a)
	productionBuildGit(t, workspace, "switch", "--quiet", "-c", "candidate", build.CurrentBaseCommit())
	productionBuildGit(t, workspace, "commit", "--quiet", "--allow-empty", "-m", "Verified A")
	candidateA := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "commit", "--quiet", "--allow-empty", "-m", "Verified A and B")
	candidateAB := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-")
	targetA, runA := build.newestAcceptedTarget().ID, strings.Repeat("a", 32)
	pass(a, candidateA, runA, time.Second)

	// Add B: the successor target holds [A, B] and B becomes the build's change.
	b := buildableChange(t, cp, "chg-b")
	added := mustOpenBuildFile(t, cp)
	successor := added.Targets[0]
	var err error
	successor.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	successor.Agreements = append(slices.Clone(successor.Agreements), buildAgreement{
		ChangeID: b.ChangeID, RequestRevision: b.RequestRevision,
	})
	added.Targets = append(added.Targets, successor)
	added.ChangeID, added.RequestRevision = b.ChangeID, b.RequestRevision
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &added})
	pass(b, candidateAB, strings.Repeat("b", 32), 2*time.Second)
	assert.Equal(t, []string{b.ChangeID, "approve", "Review the passing check for approval."}, status())

	productionBuildGit(t, workspace, "merge", "--quiet", "--ff-only", candidateA)
	observed, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, observed.OpenBuild)
	require.Len(t, observed.Merged, 1)
	assert.Equal(t, []string{a.ChangeID, targetA, runA},
		[]string{observed.Merged[0].ChangeID, string(observed.Merged[0].TargetID), observed.Merged[0].RunID})
	agreementB := &genhighbay.BuildAgreement{ChangeID: b.ChangeID, RequestRevision: b.RequestRevision}
	assert.Equal(t, []*genhighbay.BuildAgreement{agreementB}, observed.ReadyAgreements, "B did not land")
	assert.Equal(t, []string{b.ChangeID, "build", "Start a build for the current agreement."}, status())
	closed, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: b.ChangeID})
	require.NoError(t, err)
	held, ok := closed.Build.AsStarted()
	require.True(t, ok)
	cp.mu.RLock()
	err = cp.checkReadyAgreements(t.Context(), Principal{ID: owner, Kind: CallerUser},
		[]buildAgreement{{ChangeID: b.ChangeID, RequestRevision: b.RequestRevision}}, held)
	cp.mu.RUnlock()
	assert.NoError(t, err, "Start build accepts the agreement the take did not land")

	// Start build records the take before it opens the next build; the
	// recorded take reads exactly as the observed one.
	cp.mu.RLock()
	unrecorded, err := cp.cards.loadProjectBuilds()
	cp.mu.RUnlock()
	require.NoError(t, err)
	recorded := unrecorded
	recorded.Finished = slices.Clone(unrecorded.Finished)
	recorded.finishCurrentBuild(&buildMerge{TargetID: targetA, RunID: runA})
	saveProjectTargetFixture(t, cp, recorded)
	placement := func(view *genhighbay.WorkspaceOverview) []any {
		return []any{
			view.OpenBuild, view.Merged, view.ReadyAgreements, view.WaitingAgreements, view.PreparingAgreements,
			view.SetAsideAgreements, view.AgreementSummaries, view.CheckableMerges,
		}
	}
	afterRecord, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, placement(observed), placement(afterRecord))
	assert.Equal(t, []string{b.ChangeID, "build", "Start a build for the current agreement."}, status())
	saveProjectTargetFixture(t, cp, unrecorded)

	productionBuildGit(t, workspace, "merge", "--quiet", "--ff-only", candidateAB)
	landed, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Nil(t, landed.OpenBuild)
	targets := map[string]genhighbay.BuildTargetID{}
	for _, change := range landed.Merged {
		targets[change.ChangeID] = change.TargetID
	}
	assert.Equal(t, map[string]genhighbay.BuildTargetID{
		a.ChangeID: genhighbay.BuildTargetID(successor.ID), b.ChangeID: genhighbay.BuildTargetID(successor.ID),
	}, targets)
	assert.Empty(t, landed.ReadyAgreements)
	assert.Equal(t, []string{b.ChangeID, "merged", ""}, status())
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
	saveBriefFixture(t, cp, owner, id, card.Prompt)
	saveMetadataRecord(t, cp, storedChangeCard{card: card, owner: owner})
	return card
}
