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

// partialLanding is a build of A whose target [A] passed on candidateA before
// Add B published the successor target [A, B], which passed on candidateAB.
// The project branch holds neither candidate yet. agreedOwner owns the cards.
type partialLanding struct {
	cp                      *ControlPlane
	workspace               string
	a, b                    *genhighbay.ChangeCard
	targetA, runA           string
	successor               publishedBuildTarget
	candidateA, candidateAB string
}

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

	guideState, builderState := "needs_terminal_input", "idle"
	// reviewers holds the Skeptic that starts when a changed design needs its review.
	var reviewers []*genproject.RoleStatus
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
		// Each role exposes its current state and whether the page can open its terminal.
		assert.Equal(t, append([]*genproject.RoleStatus{
			{
				Role: guide.Role, Handle: guide.Handle, HasTerminal: true, TerminalManaged: true, State: guideState,
				Assignment: guide.Assignment,
				Choice: &genproject.SavedAgentChoice{
					Client: "codex", Program: "/bin/codex",
					Permission: genproject.NewRolePermissionUnattended(&genproject.AgentExecutable{Client: "codex", Program: "/bin/codex"}),
				},
				ActiveChangeID: guide.ActiveChangeID, Activity: guide.Activity,
			},
			{
				Role: builder.Role, Handle: builder.Handle, HasTerminal: builder.HasTerminal,
				TerminalManaged: builder.TerminalManaged, State: builderState,
				Assignment: builder.Assignment,
			},
		}, reviewers...), status.Roles)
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
	guideState = "idle"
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
	check("build", "Start a build for this agreement.", confirmed)

	user := asCaller(owner, CallerUser)
	agreement := &genhighbay.BuildAgreement{
		ChangeID: confirmed.ChangeID, RequestRevision: confirmed.RequestRevision,
	}
	_, err := cp.SetAsideChange(user, &genhighbay.SetAsideChangePayload{
		Agreement: agreement,
		From:      genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	require.NoError(t, err)
	setAside, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.BuildAgreement{agreement}, setAside.SetAsideAgreements)
	assert.Empty(t, setAside.ReadyAgreements)
	check("build", "", confirmed)
	team.personQuestions = questions
	check("build", "The Architect needs your attention.", confirmed)
	team.personQuestions = nil
	err = cp.RestoreSetAsideChange(user, agreement)
	require.NoError(t, err)
	restored, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, restored.SetAsideAgreements)
	assert.Equal(t, []*genhighbay.BuildAgreement{agreement}, restored.ReadyAgreements)
	check("build", "Start a build for this agreement.", confirmed)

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
	// A revision of the built change asks for its review ahead of the
	// build's step, and postponing that review gives the build's step back.
	revision := proposeRevision(t, cp, confirmed.ChangeID, confirmed.RequestRevision, "Add a receipt after the refund.")
	reviewers = []*genproject.RoleStatus{{Role: "skeptic", Handle: "skeptic-1", State: "working", Assignment: "unread"}}
	check("approve", "Review the proposed revision.", confirmed)
	err = cp.DeferProposal(user, &genhighbay.ChangeRevision{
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
	builder.HasTerminal, builder.TerminalManaged, builder.Availability = true, true, "running"
	builderState = "needs_terminal_input"
	check("approve", "Review the passing check for approval.", confirmed)
	assert.Equal(t, []string{"permission"}, builderRequests(), "a live prompt remains reachable while the build is paused")

	// Taking the passed commit outside Highbay closes the build. The postponed
	// revision is the change's next step, and the live prompt stays reachable.
	productionBuildGit(t, workspace, "merge", "--quiet", "--ff-only", candidate)
	check("agree", "The Builder needs your attention.", confirmed)
	assert.Equal(t, []string{"permission"}, builderRequests())

	// Adopting the postponed revision makes an agreement the taken build
	// never held: the status asks for its build instead of calling it merged,
	// and the closed build still quiets no worker once the step is set aside.
	adopted := adoptProposal(t, cp, confirmed.ChangeID, revision.ProposedRevision)
	check("build", "Start a build for this agreement.", adopted)
	_, err = cp.SetAsideChange(user, &genhighbay.SetAsideChangePayload{
		Agreement: &genhighbay.BuildAgreement{ChangeID: adopted.ChangeID, RequestRevision: adopted.RequestRevision},
		From:      genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	require.NoError(t, err)
	check("build", "The Builder needs your attention.", adopted)
	assert.Equal(t, []string{"permission"}, builderRequests())
	builder.State, builder.Attention, builder.Assignment = "not_started", "none", "no_work"
	builder.HasTerminal, builder.TerminalManaged, builder.Availability = false, false, "stopped"
	builderState = "idle"
	// Whether the branch took the open build decides which card the status
	// follows, so a failed Git read fails the status as it fails the
	// workspace, whether or not the build is paused.
	headFile := filepath.Join(workspace, ".git", "HEAD")
	head, err := os.ReadFile(headFile)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(headFile, []byte("ref: refs/heads/missing\n"), 0o644))
	for _, pause := range []bool{true, false} {
		cp.mu.Lock()
		paused.Paused = pause
		err = cp.cards.saveOpenBuild(paused)
		cp.mu.Unlock()
		require.NoError(t, err)
		_, err = cp.ProjectStatus(t.Context())
		var gitFailure *exec.ExitError
		assert.ErrorAs(t, err, &gitFailure, "paused: %t", pause)
		_, err = cp.GetWorkspace(user)
		assert.Error(t, err, "the workspace makes the same read; paused: %t", pause)
	}
	require.NoError(t, os.WriteFile(headFile, head, 0o644))
	check("build", "", adopted)

	require.NoError(t, cp.cards.saveMadeFrom(madeFromRecord{
		Write: 2,
		Start: madeFromStart{Write: 2, Dropped: &droppedBuild{
			ChangeID: confirmed.ChangeID, StartedAt: startedAt, Number: build.Number,
		}},
	}))
	// Once its build is dropped the status follows the adopted agreement,
	// which is set aside and asks nothing.
	check("build", "", adopted)
	assert.Len(t, team.calls, 25)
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
	before := mustGetChange(t, cp, agreedUser, changeRequest.ChangeID)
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
	change := mustGetChange(t, cp, agreedUser, changeRequest.ChangeID)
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
// new build, Start build accepts B, and the status follows the card it
// follows once the take is recorded. With no newer card that is B's build
// step instead of the [A, B] pass; a newer proposal C's question comes first,
// also when the build holds an earlier revision of B; a newer agreement D
// names B's build as earlier, ready with D, or another agreement, by D's
// place in the order, and an unreadable B still holds D back. Recording the take changes none of them.
// Taking the [A, B] candidate as well lands B. Before any take, a newer
// revision of B drafted on A is added to the open build, never started.
func TestProjectStatusAfterEarlierTargetLands(t *testing.T) {
	t.Parallel()
	type expected struct {
		afterA, landed           []string
		readyAfterA, landedReady []*genhighbay.BuildAgreement
	}
	cases := []struct {
		name string
		// newer saves a card after the [A, B] pass and returns what the
		// status names once Git holds only A, then once it holds [A, B],
		// with the agreements the workspace offers at each point.
		newer func(t *testing.T, f partialLanding) expected
	}{
		{name: "only A and B", newer: func(t *testing.T, f partialLanding) expected {
			return expected{
				afterA:      []string{f.b.ChangeID, f.b.Summary, "build", "Start a build for this agreement."},
				landed:      []string{f.b.ChangeID, f.b.Summary, "merged", ""},
				readyAfterA: []*genhighbay.BuildAgreement{f.agreementB()},
				landedReady: []*genhighbay.BuildAgreement{},
			}
		}},
		{name: "newer question", newer: func(t *testing.T, f partialLanding) expected {
			c := f.saveNewerQuestion(t)
			question := []string{c.ChangeID, c.Summary, "agree", "Answer the proposal’s questions."}
			return expected{
				afterA: question, landed: question,
				readyAfterA: []*genhighbay.BuildAgreement{f.agreementB()}, landedReady: []*genhighbay.BuildAgreement{},
			}
		}},
		{name: "newer agreement after B", newer: func(t *testing.T, f partialLanding) expected {
			// D was drafted without B, so Start build accepts only B first.
			d := buildableChange(t, f.cp, "chg-d")
			return expected{
				afterA:      []string{d.ChangeID, d.Summary, "build", "Start a build for the earlier agreement first."},
				landed:      []string{d.ChangeID, d.Summary, "build", "Start a build for this agreement."},
				readyAfterA: []*genhighbay.BuildAgreement{f.agreementB()},
				landedReady: []*genhighbay.BuildAgreement{{ChangeID: d.ChangeID, RequestRevision: d.RequestRevision}},
			}
		}},
		{name: "newer agreement drafted on B", newer: func(t *testing.T, f partialLanding) expected {
			// D was drafted on B, so Start build takes B and D together.
			d := orderedAgreementFixture(t, f.cp, "chg-d", buildAgreement{
				ChangeID: f.b.ChangeID, RequestRevision: f.b.RequestRevision,
			})
			summary := loadMetadataRecord(t, f.cp, d.ChangeID).card.Summary
			return expected{
				afterA:      []string{d.ChangeID, summary, "build", "Start a build for the 2 ready agreements."},
				landed:      []string{d.ChangeID, summary, "build", "Start a build for this agreement."},
				readyAfterA: []*genhighbay.BuildAgreement{f.agreementB(), d.reference()},
				landedReady: []*genhighbay.BuildAgreement{d.reference()},
			}
		}},
		{name: "newer agreement set aside", newer: func(t *testing.T, f partialLanding) expected {
			// The project can still build B, which D's line names as another
			// agreement, not one that includes D.
			d := buildableChange(t, f.cp, "chg-d")
			_, err := f.cp.SetAsideChange(agreedUser, &genhighbay.SetAsideChangePayload{
				Agreement: &genhighbay.BuildAgreement{ChangeID: d.ChangeID, RequestRevision: d.RequestRevision},
				From:      genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
			})
			require.NoError(t, err)
			return expected{
				afterA:      []string{d.ChangeID, d.Summary, "build", "Start a build for the other ready agreement."},
				landed:      []string{d.ChangeID, d.Summary, "build", ""},
				readyAfterA: []*genhighbay.BuildAgreement{f.agreementB()},
				landedReady: []*genhighbay.BuildAgreement{},
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPartialLanding(t)
			cp, a, b := f.cp, f.a, f.b
			want := tc.newer(t, f)
			assert.Equal(t, []string{b.ChangeID, b.Summary, "approve", "Review the passing check for approval."},
				f.status(t), "the open build's card comes first")

			productionBuildGit(t, f.workspace, "merge", "--quiet", "--ff-only", f.candidateA)
			observed, err := cp.GetWorkspace(agreedUser)
			require.NoError(t, err)
			assert.Nil(t, observed.OpenBuild)
			require.Len(t, observed.Merged, 1)
			assert.Equal(t, []string{a.ChangeID, f.targetA, f.runA},
				[]string{observed.Merged[0].ChangeID, string(observed.Merged[0].TargetID), observed.Merged[0].RunID})
			assert.Equal(t, want.readyAfterA, observed.ReadyAgreements, "B did not land")
			assert.Equal(t, want.afterA, f.status(t))
			closed, err := cp.GetBuild(agreedUser, &genhighbay.GetBuildPayload{ChangeID: b.ChangeID})
			require.NoError(t, err)
			held, ok := closed.Build.AsStarted()
			require.True(t, ok)
			merged, ok := held.Taking.AsMerged()
			require.True(t, ok)
			cp.mu.RLock()
			err = cp.checkReadyAgreements(t.Context(), Principal{ID: agreedOwner, Kind: CallerUser},
				[]buildAgreement{{ChangeID: b.ChangeID, RequestRevision: b.RequestRevision}},
				&buildMerge{TargetID: string(merged.TargetID), RunID: merged.RunID})
			cp.mu.RUnlock()
			assert.NoError(t, err, "Start build accepts the agreement the take did not land")

			// Start build records the take before it opens the next build; the
			// recorded take reads exactly as the observed one.
			restore := f.recordTakeOfA(t)
			placement := func(view *genhighbay.WorkspaceOverview) []any {
				return []any{
					view.OpenBuild, view.Merged, view.ReadyAgreements, view.WaitingAgreements, view.PreparingAgreements,
					view.SetAsideAgreements, view.AgreementSummaries, view.CheckableMerges,
				}
			}
			afterRecord, err := cp.GetWorkspace(agreedUser)
			require.NoError(t, err)
			assert.Equal(t, placement(observed), placement(afterRecord))
			assert.Equal(t, want.afterA, f.status(t))
			restore()

			productionBuildGit(t, f.workspace, "merge", "--quiet", "--ff-only", f.candidateAB)
			both, err := cp.GetWorkspace(agreedUser)
			require.NoError(t, err)
			assert.Nil(t, both.OpenBuild)
			targets := map[string]genhighbay.BuildTargetID{}
			for _, change := range both.Merged {
				targets[change.ChangeID] = change.TargetID
			}
			assert.Equal(t, map[string]genhighbay.BuildTargetID{
				a.ChangeID: genhighbay.BuildTargetID(f.successor.ID), b.ChangeID: genhighbay.BuildTargetID(f.successor.ID),
			}, targets)
			assert.Equal(t, want.landedReady, both.ReadyAgreements)
			assert.Equal(t, want.landed, f.status(t))
		})
	}

	t.Run("superseded build", func(t *testing.T) {
		t.Parallel()
		f := newPartialLanding(t)
		// Adopting a newer revision of B leaves the build of its earlier
		// revision open, no longer in force.
		revised := proposeRevision(t, f.cp, f.b.ChangeID, f.b.RequestRevision, "Refunds up to $60 are instant.")
		adopted := adoptProposal(t, f.cp, f.b.ChangeID, revised.ProposedRevision)
		c := f.saveNewerQuestion(t)
		// The adopted revision was drafted without A, so it waits until the
		// open build closes and neither Start build nor Add to build takes it.
		open, err := f.cp.GetWorkspace(agreedUser)
		require.NoError(t, err)
		assert.NotNil(t, open.OpenBuild)
		assert.Empty(t, open.ReadyAgreements)
		assert.Equal(t, []string{adopted.ChangeID, adopted.Summary, "build", ""},
			f.status(t), "the open build's card comes first")

		productionBuildGit(t, f.workspace, "merge", "--quiet", "--ff-only", f.candidateA)
		observed, err := f.cp.GetWorkspace(agreedUser)
		require.NoError(t, err)
		assert.Nil(t, observed.OpenBuild, "the workspace closes the build the branch took")
		question := []string{c.ChangeID, c.Summary, "agree", "Answer the proposal’s questions."}
		assert.Equal(t, question, f.status(t))
		restore := f.recordTakeOfA(t)
		assert.Equal(t, question, f.status(t))
		restore()
	})

	t.Run("superseded build ready to add", func(t *testing.T) {
		t.Parallel()
		f := newPartialLanding(t)
		revised := proposeRevision(t, f.cp, f.b.ChangeID, f.b.RequestRevision, "Refunds up to $60 are instant.")
		adoptProposal(t, f.cp, f.b.ChangeID, revised.ProposedRevision)
		// Drafted on A, the adopted revision of B follows A in the open
		// build, so the person adds it there rather than starting a build.
		record := loadMetadataRecord(t, f.cp, f.b.ChangeID)
		record.card.BasedOn = revisionReferences([]changeRevision{{
			ChangeID: f.a.ChangeID, RequestRevision: f.a.RequestRevision,
		}})
		digest, err := computeCanonicalRevision(record.card, record.owner, record.designCommit)
		require.NoError(t, err)
		record.card.RequestRevision = digest
		saveMetadataRecord(t, f.cp, record)
		open, err := f.cp.GetWorkspace(agreedUser)
		require.NoError(t, err)
		assert.NotNil(t, open.OpenBuild)
		assert.Equal(t, []*genhighbay.BuildAgreement{{ChangeID: f.b.ChangeID, RequestRevision: digest}}, open.ReadyAgreements)
		add := []string{f.b.ChangeID, record.card.Summary, "build", "Add this agreement to the open build."}
		assert.Equal(t, add, f.status(t))

		// The workspace offers Add only while it can read the build's newest
		// result and name every agreement of its target.
		result := filepath.Join(f.cp.runsDir, strings.Repeat("b", 32), "result.json")
		saved, err := os.ReadFile(result)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(result, []byte("{"), 0o600))
		unreadable, err := f.cp.GetWorkspace(agreedUser)
		require.NoError(t, err)
		if assert.NotNil(t, unreadable.OpenBuild) && assert.NotNil(t, unreadable.OpenBuild.TargetProgress) {
			assert.Equal(t, "verification_unreadable", unreadable.OpenBuild.TargetProgress.Phase)
		}
		assert.Equal(t, []string{f.b.ChangeID, record.card.Summary, "build", ""}, f.status(t))
		require.NoError(t, os.WriteFile(result, saved, 0o600))
		assert.Equal(t, add, f.status(t))
		require.NoError(t, os.Remove(filepath.Join(
			f.cp.cards.dir, briefsDirectory, briefDirectoryName(f.a.ChangeID), briefManifest,
		)))
		assert.Equal(t, []string{f.b.ChangeID, record.card.Summary, "build", ""}, f.status(t))
	})

	t.Run("unreadable earlier agreement", func(t *testing.T) {
		t.Parallel()
		f := newPartialLanding(t)
		d := buildableChange(t, f.cp, "chg-d")
		require.NoError(t, os.Remove(filepath.Join(
			f.cp.cards.dir, briefsDirectory, briefDirectoryName(f.b.ChangeID), briefManifest,
		)))
		// Start build still requires B before D, but the workspace cannot
		// show B, so the status names no build step for either.
		productionBuildGit(t, f.workspace, "merge", "--quiet", "--ff-only", f.candidateA)
		waiting := []string{d.ChangeID, d.Summary, "build", ""}
		assert.Equal(t, waiting, f.status(t))
		f.cp.mu.RLock()
		err := f.cp.checkReadyAgreements(t.Context(), Principal{ID: agreedOwner, Kind: CallerUser},
			[]buildAgreement{{ChangeID: d.ChangeID, RequestRevision: d.RequestRevision}}, nil)
		f.cp.mu.RUnlock()
		assertServiceError(t, err, "conflict")
		restore := f.recordTakeOfA(t)
		assert.Equal(t, waiting, f.status(t))
		restore()
	})
}

// newPartialLanding saves A, its build and [A]'s passing check, then B as
// Add B saves it with [A, B]'s passing check, in a real project folder.
func newPartialLanding(t *testing.T) partialLanding {
	t.Helper()
	workspace, runsDir := realTempDir(t), realTempDir(t)
	cp := newBuildControlPlane(t, Options{
		WorkspaceDir: workspace, Team: &TeamBinding{Owner: agreedOwner, Service: &teamServiceFixture{}},
		Verification: &VerificationConfig{RunsDir: runsDir, Plan: verify.Plan{SuiteCommit: strings.Repeat("2", 40)}},
	})
	// pass records a passing check of the build's newest target on candidate.
	pass := func(card *genhighbay.ChangeCard, candidate, runID string, after time.Duration) {
		t.Helper()
		saveAssembledCandidateFixture(t, cp, candidate)
		built := mustOpenBuildFile(t, cp)
		cp.mu.RLock()
		story, err := cp.acceptedVerificationStory(built, built.newestAcceptedTarget(), nil)
		cp.mu.RUnlock()
		require.NoError(t, err)
		writeListedRunAt(t, runsDir, agreedOwner, card, runID, built.StartedAt.Add(after), true, candidate, story)
	}
	f := partialLanding{cp: cp, workspace: workspace, a: buildableChange(t, cp, "chg-a")}
	build := saveStoredBuildFixture(t, cp, f.a)
	productionBuildGit(t, workspace, "switch", "--quiet", "-c", "candidate", build.CurrentBaseCommit())
	productionBuildGit(t, workspace, "commit", "--quiet", "--allow-empty", "-m", "Verified A")
	f.candidateA = productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "commit", "--quiet", "--allow-empty", "-m", "Verified A and B")
	f.candidateAB = productionBuildGit(t, workspace, "rev-parse", "HEAD")
	productionBuildGit(t, workspace, "switch", "--quiet", "-")
	f.targetA, f.runA = build.newestAcceptedTarget().ID, strings.Repeat("a", 32)
	pass(f.a, f.candidateA, f.runA, time.Second)

	// Add B: the successor target holds [A, B] and B becomes the build's change.
	f.b = buildableChange(t, cp, "chg-b")
	added := mustOpenBuildFile(t, cp)
	f.successor = added.Targets[0]
	var err error
	f.successor.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	f.successor.Agreements = append(slices.Clone(f.successor.Agreements), buildAgreement{
		ChangeID: f.b.ChangeID, RequestRevision: f.b.RequestRevision,
	})
	added.Targets = append(added.Targets, f.successor)
	added.ChangeID, added.RequestRevision = f.b.ChangeID, f.b.RequestRevision
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &added})
	pass(f.b, f.candidateAB, strings.Repeat("b", 32), 2*time.Second)
	return f
}

// agreementB is B's agreement as the workspace lists it.
func (f partialLanding) agreementB() *genhighbay.BuildAgreement {
	return &genhighbay.BuildAgreement{ChangeID: f.b.ChangeID, RequestRevision: f.b.RequestRevision}
}

// status reads the change, title, stage and next step the project status names.
func (f partialLanding) status(t *testing.T) []string {
	t.Helper()
	got, err := f.cp.ProjectStatus(t.Context())
	require.NoError(t, err)
	return []string{got.ChangeID, got.ChangeTitle, got.Stage, got.Attention}
}

// saveNewerQuestion saves C, a proposal with an open question for the owner,
// after every other card.
func (f partialLanding) saveNewerQuestion(t *testing.T) *genhighbay.ChangeCard {
	t.Helper()
	return saveProposedCardFixture(t, f.cp, agreedOwner, "chg-c", "Email a refund receipt.",
		refundAnalysis("Email a refund receipt.", refundTaxQuestion()))
}

// recordTakeOfA saves the build record as Start build saves it once Git
// shows [A]'s candidate, and returns the step that restores the unrecorded one.
func (f partialLanding) recordTakeOfA(t *testing.T) func() {
	t.Helper()
	f.cp.mu.RLock()
	unrecorded, err := f.cp.cards.loadProjectBuilds()
	f.cp.mu.RUnlock()
	require.NoError(t, err)
	recorded := unrecorded
	recorded.Finished = slices.Clone(unrecorded.Finished)
	recorded.finishCurrentBuild(&buildMerge{TargetID: f.targetA, RunID: f.runA})
	saveProjectTargetFixture(t, f.cp, recorded)
	return func() { saveProjectTargetFixture(t, f.cp, unrecorded) }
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
