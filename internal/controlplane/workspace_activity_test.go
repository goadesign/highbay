// These tests cover exact subject selection and delivery over the workspace read.
package controlplane

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

// TestWorkspaceActivityKeepsBothAgreementsOnTheirBuild verifies that two
// reporters on different changes keep their team order under the same target.
func TestWorkspaceActivityKeepsBothAgreementsOnTheirBuild(t *testing.T) {
	t.Parallel()
	state, targetID := activityBuildFixture()

	for _, report := range []struct{ updatedAt, step string }{
		{"2026-12-10T08:01:00Z", "Check the saved agreement"},
		{"2026-12-10T08:03:00Z", "Check the service contract"},
	} {
		second := state.workspaceTeam.Snapshot.Roles[1].Progress
		second.UpdatedAt, second.Steps[0].Title = report.updatedAt, report.step
		activity := activityForProjectChanges(state, nil)
		require.Len(t, activity, 1)
		target, ok := activity[0].Subject.AsBuild()
		require.True(t, ok)
		assert.Equal(t, targetID, target)
		require.Len(t, activity[0].Work, 2)
		for index, want := range []struct{ handle, step string }{
			{"builder-refunds", "Check the saved agreement"},
			{"builder-credits", report.step},
		} {
			agent, ok := activity[0].Work[index].Actor.AsAgent()
			require.True(t, ok)
			assert.Equal(t, want.handle, agent.Handle)
			current, ok := agent.State.AsCurrent()
			require.True(t, ok)
			require.Len(t, current.Steps, 1)
			assert.Equal(t, want.step, current.Steps[0].Title)
		}
	}
}

// TestWorkspaceActivityKeepsSubjectOrder checks two open subjects before and
// after the second subject receives the newest report.
func TestWorkspaceActivityKeepsSubjectOrder(t *testing.T) {
	t.Parallel()
	first, second := "add-credits", "limit-refunds"
	architect := &genhighbay.TeamRoleState{
		Handle: "architect", Role: "guide", Availability: "running", State: "working",
		Progress: &genhighbay.TeamRoleProgress{ChangeID: &second},
	}
	skeptic := &genhighbay.TeamRoleState{
		Handle: "skeptic", Role: "skeptic", Availability: "running", State: "working",
		Progress: &genhighbay.TeamRoleProgress{ChangeID: &first, UpdatedAt: "2026-12-10T08:02:00Z"},
	}
	state := &projectChanges{
		list: &genhighbay.ChangeList{},
		workspaceTeam: WorkspaceTeam{Snapshot: &genhighbay.TeamSnapshot{
			Roles: []*genhighbay.TeamRoleState{architect, skeptic},
		}},
	}
	for _, updatedAt := range []string{"2026-12-10T08:01:00Z", "2026-12-10T08:03:00Z"} {
		architect.Progress.UpdatedAt = updatedAt
		activity := activityForProjectChanges(state, nil)
		require.Len(t, activity, 2)
		for index, id := range []string{first, second} {
			subject, ok := activity[index].Subject.AsChange()
			require.True(t, ok)
			assert.Equal(t, genhighbay.WorkspaceActivitySubjectBranchChange(id), subject)
		}
	}
}

// TestWorkspaceActivityKeepsChecklistsBetweenSteps keeps the build's saved
// progress visible while the terminal reports that its turn has ended.
func TestWorkspaceActivityKeepsChecklistsBetweenSteps(t *testing.T) {
	t.Parallel()
	state, targetID := activityBuildFixture()
	for _, builder := range state.workspaceTeam.Snapshot.Roles {
		builder.State = "waiting"
	}

	activity := activityForProjectChanges(state, nil)
	require.Len(t, activity, 1)
	target, ok := activity[0].Subject.AsBuild()
	require.True(t, ok)
	assert.Equal(t, targetID, target)
	require.Len(t, activity[0].Work, 2)
	for _, work := range activity[0].Work {
		agent, ok := work.Actor.AsAgent()
		require.True(t, ok)
		current, ok := agent.State.AsCurrent()
		require.True(t, ok)
		assert.Equal(t, "between_steps", current.Status)
		require.Len(t, current.Steps, 1)
		assert.Equal(t, "Check the saved agreement", current.Steps[0].Title)
	}

	// A newly executing assignment may not have reported a checklist yet.
	builder := state.workspaceTeam.Snapshot.Roles[0]
	builder.State, builder.Progress = "working", nil
	activity = activityForProjectChanges(state, nil)
	require.Len(t, activity, 1)
	require.Len(t, activity[0].Work, 2)
	agent, ok := activity[0].Work[0].Actor.AsAgent()
	require.True(t, ok)
	assert.Equal(t, builder.Handle, agent.Handle)
	current, ok := agent.State.AsCurrent()
	require.True(t, ok)
	assert.Equal(t, "working", current.Status)
	assert.Empty(t, current.Steps)
}

// TestWorkspaceActivityShowsALastReportAsHistory shows the last report of a
// running role that Highbay does not see working as dated history, never as
// work, and adds no entry for such a role without one.
func TestWorkspaceActivityShowsALastReportAsHistory(t *testing.T) {
	t.Parallel()
	repair := &genhighbay.TeamRoleState{
		Role: "test_repair", Handle: "test-repair-1", Availability: "running", Assignment: "no_work",
	}
	report := &genhighbay.AgentReport{
		Headline: "Updating the dependencies", ReportedAt: "2026-12-15T18:50:50Z",
		Steps: []*genhighbay.ProgressStep{
			{Title: "Read the assignment", Status: "done"},
			{Title: "Reproduce the failure", Status: "in_progress"},
		},
		Subject: genhighbay.NewAgentReportSubjectProject(&genhighbay.ProjectActivitySubject{}),
	}
	for _, state := range []string{"unknown", "waiting"} {
		repair.State = state
		work, _ := activityForObservedRole(repair, ObservedWorkspaceWork{LastReport: report}, nil, nil)
		require.NotNil(t, work, state)
		reported, ok := work.State.AsReported()
		require.True(t, ok, state)
		assert.Same(t, report, reported.LastReport, state)
	}
	work, _ := activityForObservedRole(repair, ObservedWorkspaceWork{}, nil, nil)
	assert.Nil(t, work)
}

// TestWorkspaceActivityShowsWorkingBeforeAssignmentRead keeps observed
// terminal work visible while the worker's build ownership is still unknown.
func TestWorkspaceActivityShowsWorkingBeforeAssignmentRead(t *testing.T) {
	t.Parallel()
	state, _ := activityBuildFixture()
	worker := state.workspaceTeam.Snapshot.Roles[0]
	worker.Assignment, worker.Progress = "unknown", nil
	state.workspaceTeam.Snapshot.Roles = []*genhighbay.TeamRoleState{worker}
	delete(state.workspaceTeam.ObservedWork, worker.Handle)

	activity := activityForProjectChanges(state, nil)
	require.Len(t, activity, 1)
	_, ok := activity[0].Subject.AsProject()
	require.True(t, ok)
	require.Len(t, activity[0].Work, 1)
	agent, ok := activity[0].Work[0].Actor.AsAgent()
	require.True(t, ok)
	assert.Equal(t, worker.Handle, agent.Handle)
	current, ok := agent.State.AsCurrent()
	require.True(t, ok)
	assert.Equal(t, "working", current.Status)
	assert.Empty(t, current.Steps)
}

// TestWorkspaceActivityDatesAReportOnTheOpenBuildBeforeAssignmentRead keeps a
// worker's last report with the build the stage shows while Highbay has not
// read whether that build is still the worker's assignment: as dated history
// while its program runs, and as Stopped once it has stopped, for example
// when the project server reopens. The entry claims no current work, and a
// report on any other build is not this build's work.
func TestWorkspaceActivityDatesAReportOnTheOpenBuildBeforeAssignmentRead(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		availability genhighbay.RoleAvailability
		state        string
	}{
		{name: "running", availability: "running", state: "unknown"},
		{name: "stopped", availability: "stopped", state: "ended"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			state, target := activityBuildFixture()
			worker := state.workspaceTeam.Snapshot.Roles[0]
			worker.Availability, worker.State, worker.Assignment, worker.Progress = test.availability, test.state, "unknown", nil
			state.workspaceTeam.Snapshot.Roles = []*genhighbay.TeamRoleState{worker}
			report := &genhighbay.AgentReport{
				Headline: "Implementing the agreement", ReportedAt: "2026-12-10T08:02:00Z",
				Steps: []*genhighbay.ProgressStep{{Title: "Check the saved agreement", Status: "in_progress"}},
				Subject: genhighbay.NewAgentReportSubjectBuild(&genhighbay.AgentBuildReportSubject{
					TargetID: target, Assignment: "unknown",
				}),
			}
			state.workspaceTeam.ObservedWork[worker.Handle] = ObservedWorkspaceWork{LastReport: report}

			activity := activityForProjectChanges(state, nil)
			require.Len(t, activity, 1)
			build, ok := activity[0].Subject.AsBuild()
			require.True(t, ok)
			assert.Equal(t, target, build, "the report stays with the build it describes")
			require.Len(t, activity[0].Work, 1)
			agent, ok := activity[0].Work[0].Actor.AsAgent()
			require.True(t, ok)
			if test.availability == "stopped" {
				stopped, ok := agent.State.AsStopped()
				require.True(t, ok, "a stopped worker stays stopped")
				past, ok := stopped.LastReport.AsReported()
				require.True(t, ok)
				assert.Same(t, report, past)
			} else {
				reported, ok := agent.State.AsReported()
				require.True(t, ok, "a report Highbay cannot tie to the assignment is history, not work")
				assert.Same(t, report, reported.LastReport)
			}

			other := *report
			other.Subject = genhighbay.NewAgentReportSubjectBuild(&genhighbay.AgentBuildReportSubject{
				TargetID: genhighbay.BuildTargetID(strings.Repeat("b", 32)), Assignment: "unknown",
			})
			state.workspaceTeam.ObservedWork[worker.Handle] = ObservedWorkspaceWork{LastReport: &other}
			assert.Empty(t, activityForProjectChanges(state, nil), "a report on another build")
		})
	}
}

// TestWorkspaceActivityKeepsTheStoppedReportOnItsOriginalAssignment checks
// that a replacement assignment preserves the past report's scope and that
// working agents never expose the stopped record.
func TestWorkspaceActivityKeepsTheStoppedReportOnItsOriginalAssignment(t *testing.T) {
	t.Parallel()
	state, target := activityBuildFixture()
	role := state.workspaceTeam.Snapshot.Roles[0]
	state.workspaceTeam.Snapshot.Roles = []*genhighbay.TeamRoleState{role}
	state.agentWork = roleAttentionContext{
		activeTargetID: target,
		builds: projectBuilds{Current: &buildFile{
			TargetSetup: buildTargetSetup{State: "ready"},
			Targets:     []publishedBuildTarget{{buildTarget: buildTarget{ID: string(target)}}},
			WorkerSlots: []savedBuilderWorkerSlot{{Slot: 0, Handle: role.Handle}},
			Slices:      []sliceAssignment{{ServiceKey: "refunds", WorkerSlot: 0, WorkerHandle: role.Handle, State: "active"}},
		}},
	}
	facts := state.workspaceTeam.ObservedWork[role.Handle]
	role.State, role.Availability = "ended", "stopped"

	activity := activityForProjectChanges(state, nil)
	require.Len(t, activity, 1)
	agent, ok := activity[0].Work[0].Actor.AsAgent()
	require.True(t, ok)
	stopped, ok := agent.State.AsStopped()
	require.True(t, ok)
	_, neverReported := stopped.LastReport.AsNone()
	assert.True(t, neverReported)

	previous := genhighbay.BuildTargetID(strings.Repeat("b", 32))
	facts.LastReport = &genhighbay.AgentReport{
		Headline: role.Progress.Headline, ReportedAt: role.Progress.UpdatedAt, Steps: role.Progress.Steps,
		Subject: genhighbay.NewAgentReportSubjectBuild(&genhighbay.AgentBuildReportSubject{
			TargetID: previous, ServiceKey: new("refunds"), Assignment: "earlier",
		}),
	}
	state.workspaceTeam.ObservedWork[role.Handle] = facts
	activity = activityForProjectChanges(state, nil)
	require.Len(t, activity, 1)
	build, ok := activity[0].Subject.AsBuild()
	require.True(t, ok)
	assert.Equal(t, target, build, "the stopped role still belongs to its current assignment")
	agent, ok = activity[0].Work[0].Actor.AsAgent()
	require.True(t, ok)
	stopped, ok = agent.State.AsStopped()
	require.True(t, ok)
	past, ok := stopped.LastReport.AsReported()
	require.True(t, ok)
	subject, ok := past.Subject.AsBuild()
	require.True(t, ok)
	assert.Equal(t, previous, subject.TargetID, "the saved report still points to its original build")
	require.NotNil(t, subject.ServiceKey)
	assert.Equal(t, "refunds", *subject.ServiceKey)
	assert.Equal(t, "earlier", subject.Assignment)

	role.State, role.Availability = "working", "running"
	role.Progress = nil
	activity = activityForProjectChanges(state, nil)
	require.Len(t, activity, 1)
	agent, ok = activity[0].Work[0].Actor.AsAgent()
	require.True(t, ok)
	current, ok := agent.State.AsCurrent()
	require.True(t, ok)
	assert.Nil(t, current.Headline)
	assert.Empty(t, current.Steps)
}

// TestWorkspaceActivityExcludesPreviousTargetProgress proves that a worker
// observed before a successor is prepared cannot describe the successor.
func TestWorkspaceActivityExcludesPreviousTargetProgress(t *testing.T) {
	t.Parallel()
	state, previousID := activityBuildFixture()
	nextID := genhighbay.BuildTargetID(strings.Repeat("b", 32))
	state.target.PreviousTarget = state.target.Target
	next := *state.target.Target
	next.ID = nextID
	state.target.Target = &next
	state.target.Setup.Progress = genhighbay.NewBuildSetupStatePreparing(
		&genhighbay.BuildSetupPreparing{Step: "carry_work"},
	)
	for _, observed := range state.workspaceTeam.ObservedWork {
		assert.Equal(t, previousID, observed.AssignedTarget)
	}

	activity := activityForProjectChanges(state, nil)
	require.Len(t, activity, 1)
	target, ok := activity[0].Subject.AsBuild()
	require.True(t, ok)
	assert.Equal(t, nextID, target)
	require.Len(t, activity[0].Work, 1)
	operation, ok := activity[0].Work[0].Actor.AsHighbay()
	require.True(t, ok, "setup can report activity while earlier worker progress is hidden")
	assert.Equal(t, genhighbay.WorkspaceOperationActivity("build_setup"), operation)
}

// TestWorkspaceActivityLaunchChangesWaitVersion changes only the private
// launch observation, proving the selected activity wakes an open browser.
func TestWorkspaceActivityLaunchChangesWaitVersion(t *testing.T) {
	t.Parallel()
	const handle = "architect"
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{{
		Role: "guide", Handle: handle, Availability: "running", State: "waiting",
		Attention: "none", Assignment: "no_work",
	}}}}
	cp := newControlPlane(t, Options{Team: &TeamBinding{Owner: "alice", Service: team}})
	user := WithPrincipal(t.Context(), Principal{ID: "alice", CallerID: "browser", Kind: CallerUser})
	saveBriefFixture(t, cp, "alice", "refunds", "Cap daily refunds.")
	saveBriefFixture(t, cp, "alice", "credits", "Track store credits.")
	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, before.Activity)

	team.mu.Lock()
	team.observedWork = map[string]ObservedWorkspaceWork{
		handle: {LaunchTask: ArchitectTask{Kind: ArchitectBrief, ChangeID: "credits"}},
	}
	team.mu.Unlock()
	changed, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: before.Version})
	require.NoError(t, err)
	require.NotEqual(t, before.Version, changed.Version)
	after, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, changed.Version, after.Version)
	require.Len(t, after.Activity, 1)
	changeID, ok := after.Activity[0].Subject.AsChange()
	require.True(t, ok)
	assert.Equal(t, genhighbay.WorkspaceActivitySubjectBranchChange("credits"), changeID)
	agent, ok := after.Activity[0].Work[0].Actor.AsAgent()
	require.True(t, ok)
	current, ok := agent.State.AsCurrent()
	require.True(t, ok)
	assert.Equal(t, "waiting_to_open", current.Status)
}

// TestWorkspaceActivityShowsTheArchitectOpeningOnlyARequestItOwes covers the
// Architect launched for a saved repository request. Before its first read,
// a sent request is waiting to be opened, or was stopped before it opened.
// After a read, the request is being read until the Architect reports. A
// request that told the Architect to wait, awaits the owner's retry, or is
// not sent yet is neither, whatever the terminal is doing.
func TestWorkspaceActivityShowsTheArchitectOpeningOnlyARequestItOwes(t *testing.T) {
	t.Parallel()
	read := time.Now().UTC()
	tests := []struct {
		name         string
		delivery     briefDelivery
		read         *time.Time
		availability genhighbay.RoleAvailability
		state        string
		want         string // "", "stopped: <reason>", or a current status
	}{
		{"sent, before the first read", briefDelivery{State: "sent"}, nil, "running", "waiting", "waiting_to_open"},
		{"sent to an attached session, before the first read", briefDelivery{State: "sent"}, nil, "connected", "waiting", "waiting_to_open"},
		{"sent, stopped before the first read", briefDelivery{State: "sent"}, nil, "stopped", "ended", "stopped: before_open"},
		{"read, then resumed after the checks passed", briefDelivery{State: "sent"}, &read, "running", "working", "reading"},
		{"read, follow-up being sent", briefDelivery{State: "sent", Resume: "sending"}, &read, "running", "working", "reading"},
		{"told to wait at its first read", briefDelivery{State: "sent", Resume: "owed"}, nil, "running", "waiting", ""},
		{"attached session told to wait at its first read", briefDelivery{State: "sent", Resume: "owed"}, nil, "connected", "waiting", ""},
		{"told to wait at its first read, then stopped", briefDelivery{State: "sent", Resume: "owed"}, nil, "stopped", "ended", ""},
		{"read, then told to wait in the same turn", briefDelivery{State: "sent", Resume: "owed"}, &read, "running", "working", "working"},
		{"follow-up awaiting the owner's retry", briefDelivery{State: "sent", Resume: "retry"}, nil, "running", "waiting", ""},
		{"first notice awaiting the owner's retry", briefDelivery{State: "retry"}, nil, "running", "waiting", ""},
		{"saved again for a new commit", briefDelivery{State: "queued"}, nil, "running", "waiting", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			delivery := tt.delivery
			brief := briefRecord{ChangeID: "refunds", Owner: "alice", Delivery: &delivery, ArchitectReadAt: tt.read}
			role := &genhighbay.TeamRoleState{
				Role: "guide", Handle: "architect", Availability: tt.availability, State: tt.state,
				Attention: "none", Assignment: "no_work", ObservedActivity: new("Answering in the terminal"),
			}
			facts := ObservedWorkspaceWork{LaunchTask: ArchitectTask{Kind: ArchitectBrief, ChangeID: "refunds"}}
			work, changeID := activityForObservedRole(role, facts, map[string]briefRecord{"refunds": brief}, nil)
			if tt.want == "" {
				assert.Nil(t, work)
				return
			}
			require.NotNil(t, work)
			assert.Equal(t, "refunds", changeID)
			if reason, found := strings.CutPrefix(tt.want, "stopped: "); found {
				stopped, ok := work.State.AsStopped()
				require.True(t, ok)
				assert.Equal(t, reason, stopped.Reason)
				return
			}
			current, ok := work.State.AsCurrent()
			require.True(t, ok)
			assert.Equal(t, tt.want, current.Status)
		})
	}
}

// TestWorkspaceActivityShowsTheDesignCheckInProgressOnTheProject proves that
// the check of the draft, which names no change, belongs to the project with
// its current stage, and disappears when no check is in progress.
func TestWorkspaceActivityShowsTheDesignCheckInProgressOnTheProject(t *testing.T) {
	t.Parallel()
	state := &projectChanges{
		list:          &genhighbay.ChangeList{},
		workspaceTeam: WorkspaceTeam{Snapshot: &genhighbay.TeamSnapshot{}},
		records: []storedChangeCard{
			{owner: "alice", draftSeq: 1, card: &genhighbay.ChangeCard{ChangeID: "earlier", Status: StatusNeedsConfirmation}},
			{owner: "alice", draftSeq: 2, card: &genhighbay.ChangeCard{ChangeID: "current", Status: StatusNeedsConfirmation}},
			{owner: "alice", card: &genhighbay.ChangeCard{ChangeID: "first-intent", Status: StatusNeedsConfirmation}},
		},
	}
	assert.Empty(t, activityForProjectChanges(state, nil))

	state.storyEvaluation = storyEvaluationVersion{State: storyRefreshStateRunning, Step: designCheckGenerating}
	activity := activityForProjectChanges(state, nil)
	require.Len(t, activity, 1)
	_, onProject := activity[0].Subject.AsProject()
	assert.True(t, onProject)
	require.Len(t, activity[0].Work, 1)
	check, ok := activity[0].Work[0].Actor.AsDesignCheck()
	require.True(t, ok)
	assert.Equal(t, designCheckGenerating, check.Step)

	// A call reading the draft shows the check before its operation starts.
	state.storyEvaluation = storyEvaluationVersion{State: storyRefreshStateSucceeded, Step: designCheckReadingDraft}
	activity = activityForProjectChanges(state, nil)
	require.Len(t, activity, 1)
	require.Len(t, activity[0].Work, 1)
	check, ok = activity[0].Work[0].Actor.AsDesignCheck()
	require.True(t, ok)
	assert.Equal(t, designCheckReadingDraft, check.Step)

	for _, ended := range []string{storyRefreshStateFailed, storyRefreshStateSucceeded} {
		state.storyEvaluation = storyEvaluationVersion{State: ended}
		assert.Empty(t, activityForProjectChanges(state, nil), ended)
	}
}

// TestWorkspaceActivityShowsSavedDesignUpdates checks the user's activity and
// requests for attention while no Architect session is available.
func TestWorkspaceActivityShowsSavedDesignUpdates(t *testing.T) {
	t.Parallel()
	const changeID = "refunds"
	const revision = "refunds-revision"
	answer := &genhighbay.DesignAnswer{
		DecisionKey: "retention", Answer: "Keep receipts for 30 days.",
		Selection: "custom_answer", SeenRevision: revision,
	}
	edit := genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{
		Path: "docs/design/refunds.md", Markdown: "# Refunds\n",
	})
	pending := genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{})
	applying := genhighbay.NewDesignUpdateStateApplying(&genhighbay.DesignUpdateApplying{})
	state := &projectChanges{
		list:          &genhighbay.ChangeList{},
		workspaceTeam: WorkspaceTeam{Snapshot: &genhighbay.TeamSnapshot{}},
		records: []storedChangeCard{{
			owner: "alice",
			card: &genhighbay.ChangeCard{
				ChangeID: changeID, RequestRevision: revision, Status: StatusConfirmed,
			},
			designUpdates: []savedDesignUpdate{
				{Item: genhighbay.DesignUpdate{
					UpdateID: "edit-with-reply", Input: edit, Status: pending, Reply: answer,
				}},
				{Item: genhighbay.DesignUpdate{
					UpdateID: "answer", Status: pending,
					Input: genhighbay.NewDesignUpdateEditAnswer(&genhighbay.DesignUpdateEditBranchAnswer{
						Choices: []*genhighbay.DesignAnswer{answer},
					}),
				}},
				{Item: genhighbay.DesignUpdate{
					UpdateID: "undo", Status: pending,
					Input: genhighbay.NewDesignUpdateEditUndo(&genhighbay.DesignUpdateEditBranchUndo{
						TargetUpdateID: "previous-update",
					}),
				}},
				{Item: genhighbay.DesignUpdate{
					UpdateID: "restore", Status: pending,
					Input: genhighbay.NewDesignUpdateEditRestore(&genhighbay.DesignUpdateEditBranchRestore{
						TargetRevision: "previous-revision",
					}),
				}},
				{Item: genhighbay.DesignUpdate{
					UpdateID: "needs-decision", Input: edit,
					Status: genhighbay.NewDesignUpdateStateNeedsAttention(&genhighbay.DesignUpdateAttention{
						Attention: genhighbay.NewDesignUpdateObstacleOpenedQuestion(
							&genhighbay.DesignUpdateObstacleBranchOpenedQuestion{
								QuestionID: "retention", Prompt: "How long should we keep receipts?",
							},
						),
					}),
				}},
			},
		}},
	}

	state.activity = activityForProjectChanges(state, nil)
	overview := (&ControlPlane{}).workspaceOverview(t.Context(), state)
	require.Len(t, overview.Activity, 1)
	subject, ok := overview.Activity[0].Subject.AsChange()
	require.True(t, ok)
	assert.Equal(t, genhighbay.WorkspaceActivitySubjectBranchChange(changeID), subject)
	require.Len(t, overview.Activity[0].Work, 4)
	want := []*genhighbay.WorkspaceDesignUpdateActivity{
		{UpdateID: "edit-with-reply", RequestRevision: revision, Kind: "document_edit", Phase: "pending", HasAnswers: true},
		{UpdateID: "answer", RequestRevision: revision, Kind: "answer", Phase: "pending", HasAnswers: true},
		{UpdateID: "undo", RequestRevision: revision, Kind: "undo", Phase: "pending"},
		{UpdateID: "restore", RequestRevision: revision, Kind: "restore", Phase: "pending"},
	}
	for i, work := range overview.Activity[0].Work {
		update, ok := work.Actor.AsDesignUpdate()
		require.True(t, ok)
		assert.Equal(t, want[i], update)
	}
	require.Len(t, overview.Waiting, 1)
	waiting, ok := overview.Waiting[0].Request.AsDesignUpdate()
	require.True(t, ok)
	assert.Equal(t, "needs-decision", waiting.UpdateID)

	state.records[0].designUpdates[0].Item.Status = applying
	next := activityForProjectChanges(state, nil)
	require.Len(t, next, 1)
	require.Len(t, next[0].Work, 4)
	update, ok := next[0].Work[0].Actor.AsDesignUpdate()
	require.True(t, ok)
	want[0].Phase = "applying"
	assert.Equal(t, want[0], update)
}

// activityBuildFixture provides exact observations for two changes in one target.
func activityBuildFixture() (*projectChanges, genhighbay.BuildTargetID) {
	target, _ := viewsBuildTargetFixture("refunds", "agreed-refunds", "Cap refunds", "main")
	target.Target.Agreements = append(target.Target.Agreements,
		&genhighbay.BuildAgreement{ChangeID: "credits", RequestRevision: "agreed-credits"},
	)
	id := target.Target.ID
	worker := func(changeID, stamp string) *genhighbay.TeamRoleState {
		return &genhighbay.TeamRoleState{
			Handle: "builder-" + changeID, Role: "builder", Availability: "running",
			State: "working", Assignment: "nothing_owed", Attention: "none",
			Progress: &genhighbay.TeamRoleProgress{
				ChangeID: &changeID, Stage: "building", Headline: "Implementing the agreement", UpdatedAt: stamp,
				Steps: []*genhighbay.ProgressStep{{Title: "Check the saved agreement", Status: "in_progress"}},
			},
		}
	}
	return &projectChanges{
		target: target,
		list: &genhighbay.ChangeList{OpenBuild: &genhighbay.OpenBuildSummary{
			ChangeID: "credits", RequestRevision: "agreed-credits", StartedAt: "2026-12-10T08:00:00Z",
		}},
		workspaceTeam: WorkspaceTeam{
			Snapshot: &genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{
				worker("refunds", "2026-12-10T08:02:00Z"), worker("credits", "2026-12-10T08:01:00Z"),
			}},
			ObservedWork: map[string]ObservedWorkspaceWork{
				"builder-refunds": {AssignedTarget: id},
				"builder-credits": {AssignedTarget: id},
			},
		},
	}, id
}

// TestMilestoneOnlyEntryCarriesNoStatus separates saved milestones from
// current work, including a submitted review with a still-open terminal turn.
func TestMilestoneOnlyEntryCarriesNoStatus(t *testing.T) {
	t.Parallel()
	rows := []*genhighbay.ProgressMilestone{reviewSubmittedMilestone()}
	tests := []struct {
		name string
		role *genhighbay.TeamRoleState
		want string // "", "idle", or a current status
	}{
		{"skeptic waiting with a row", &genhighbay.TeamRoleState{
			Role: "skeptic", Handle: "skeptic-1", Availability: "unknown", State: "waiting",
			Assignment: "no_work", Milestones: rows,
		}, "idle"},
		{"builder ended with a row", &genhighbay.TeamRoleState{
			Role: "builder", Handle: "builder-1", Availability: "unknown", State: "ended",
			Assignment: "nothing_owed", Milestones: rows,
		}, "idle"},
		{"tester waiting with a row", &genhighbay.TeamRoleState{
			Role: "test_writer", Handle: "tester-1", Availability: "unknown", State: "waiting",
			Assignment: "nothing_owed", Milestones: rows,
		}, "idle"},
		{"skeptic working, assignment complete, with a row", &genhighbay.TeamRoleState{
			Role: "skeptic", Handle: "skeptic-1", Availability: "running", State: "working",
			Assignment: "no_work", Milestones: rows, HasTerminal: true, TerminalManaged: true,
		}, "idle"},
		{"skeptic working on another review after submitting one", &genhighbay.TeamRoleState{
			Role: "skeptic", Handle: "skeptic-1", Availability: "running", State: "working",
			Assignment: "nothing_owed", Milestones: rows,
		}, "working"},
		{"skeptic working on a newly assigned recheck", &genhighbay.TeamRoleState{
			Role: "skeptic", Handle: "skeptic-1", Availability: "running", State: "working",
			Assignment: "unread", Milestones: rows,
		}, "working"},
		{"skeptic working while its assignment read is unavailable", &genhighbay.TeamRoleState{
			Role: "skeptic", Handle: "skeptic-1", Availability: "running", State: "working",
			Assignment: "unknown", Milestones: rows,
		}, "working"},
		{"skeptic waiting without a row", &genhighbay.TeamRoleState{
			Role: "skeptic", Handle: "skeptic-1", Availability: "unknown", State: "waiting",
			Assignment: "no_work",
		}, ""},
		{"skeptic working and owed without a row", &genhighbay.TeamRoleState{
			Role: "skeptic", Handle: "skeptic-1", Availability: "unknown", State: "working",
			Assignment: "nothing_owed",
		}, "working"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			work, _ := activityForObservedRole(tt.role, ObservedWorkspaceWork{}, nil, nil)
			if tt.want == "" {
				assert.Nil(t, work)
				return
			}
			require.NotNil(t, work)
			if tt.want == "idle" {
				_, ok := work.State.AsIdle()
				assert.True(t, ok, "work visible only through a milestone carries no current status")
				return
			}
			current, ok := work.State.AsCurrent()
			require.True(t, ok)
			assert.Equal(t, tt.want, current.Status)
			assert.Nil(t, current.Headline)
		})
	}
}

// TestSlotActivityNamesTheCheckHoldingTheSlot proves that the project's
// Activity follows the first-use check that holds the slot by its operation
// and its own saved record, whatever the selected checkout: the check's
// progress while it runs, after a restart and while its result waits to be
// saved, also after the owner's stop; the stop alone while its commands end,
// even after a check of another commit replaced its record; and, for the
// dependency check, its passed result while the next step has not taken the
// slot. The service boundary check that reuses the baseline's operation
// reports no progress, even beside the baseline's last observation, and a
// check waiting for the owner's confirmation, another operation or a free slot
// shows nothing.
func TestSlotCheckActivityFollowsTheCheckHoldingTheSlot(t *testing.T) {
	t.Parallel()
	const dependencyOp, baselineOp, otherOp = "dependency-op", "baseline-op", "other-op"
	goa := adoptionTarget{Class: repoclass.ClassGoaGoldenPath, Commit: "c1", Module: "example.com/shop"}
	dependencies := func(state string) *adoptionDependencies {
		return &adoptionDependencies{Target: goa, OpID: dependencyOp, State: state}
	}
	baseline := func(state string) *genhighbay.BaselineCheck {
		return &genhighbay.BaselineCheck{OpID: baselineOp, Commit: goa.Commit, ModulePath: goa.Module, State: state}
	}
	unconfirmedBaseline := baseline("interrupted")
	unconfirmedBaseline.FailureReason = new(genhighbay.BaselineFailureReason("cleanup_failed"))
	stopped := func(check, op string) []stoppedCheck {
		return []stoppedCheck{{Target: goa, Check: check, OpID: op}}
	}
	testing2 := checkHelperProgress{Step: checkStepTests, Packages: &goTestProgress{
		Finished: 2, LastCompleted: &goTestPackageResult{Package: "example.com/shop/no_tests", Action: "skip"},
	}}
	comparing := checkHelperProgress{Step: checkStepDependencies}
	unsaved := &genhighbay.UnsavedRepositoryCheck{Reason: "no_space"}
	observing := func(op string, progress checkHelperProgress) *runningCheckObservation {
		return &runningCheckObservation{opID: op, progress: progress}
	}
	saving := func(op string) *runningCheckObservation {
		return &runningCheckObservation{opID: op, unsaved: unsaved}
	}
	activity := func(state genhighbay.RepositoryCheckActivityState) *genhighbay.RepositoryCheckActivity {
		return &genhighbay.RepositoryCheckActivity{State: state}
	}
	observed := func(check, op string, progress genhighbay.RepositoryCheckProgress) *genhighbay.RepositoryCheckActivity {
		return activity(genhighbay.NewRepositoryCheckActivityStateProgress(&genhighbay.ObservedRepositoryCheck{
			Check: check, Observation: &genhighbay.RepositoryCheckObservation{OpID: op, Progress: progress},
		}))
	}
	testingActivity := observed(stoppedBaseline, baselineOp, testing2.view())
	testingObservation, ok := testingActivity.State.AsProgress()
	require.True(t, ok)
	testingObservation.Observation.LastCompleted = &genhighbay.GoTestPackageResult{
		Package: "example.com/shop/no_tests", Result: "skipped",
	}
	stopping := func(check string) *genhighbay.RepositoryCheckActivity {
		return activity(genhighbay.NewRepositoryCheckActivityStateStopping(&genhighbay.StoppingRepositoryCheck{Check: check}))
	}
	notSaved := genhighbay.NewRepositoryCheckProgressUnsaved(unsaved)
	unobserved := genhighbay.NewRepositoryCheckProgressUnobserved(&genhighbay.UnobservedRepositoryCheck{})
	for _, tc := range []struct {
		name     string
		saved    savedAdoption
		active   string
		observed *runningCheckObservation
		// following means this server holds the check's stop handle.
		following bool
		want      *genhighbay.RepositoryCheckActivity
	}{
		{name: "a free slot", saved: savedAdoption{Baseline: baseline("running"), BaselineTarget: goa}},
		{
			name: "running baseline tests", saved: savedAdoption{Baseline: baseline("running"), BaselineTarget: goa},
			active: baselineOp, observed: observing(baselineOp, testing2), following: true,
			want: testingActivity,
		},
		{
			name:  "baseline tests an earlier server started",
			saved: savedAdoption{Baseline: baseline("running"), BaselineTarget: goa}, active: baselineOp,
			want: observed(stoppedBaseline, baselineOp, unobserved),
		},
		{
			name:  "baseline tests whose result waits to be saved",
			saved: savedAdoption{Baseline: baseline("running"), BaselineTarget: goa}, active: baselineOp,
			observed: saving(baselineOp), want: observed(stoppedBaseline, baselineOp, notSaved),
		},
		{
			name: "baseline tests the owner stopped while their commands end",
			saved: savedAdoption{
				Baseline: baseline("running"), BaselineTarget: goa, Stopped: stopped(stoppedBaseline, baselineOp),
			},
			active: baselineOp, observed: observing(baselineOp, testing2), following: true,
			want: stopping(stoppedBaseline),
		},
		{
			name:     "baseline tests of another operation",
			saved:    savedAdoption{Baseline: baseline("running"), BaselineTarget: goa},
			active:   otherOp,
			observed: observing(baselineOp, testing2),
		},
		{
			name:  "baseline tests waiting for the owner's confirmation",
			saved: savedAdoption{Baseline: unconfirmedBaseline, BaselineTarget: goa}, active: baselineOp,
			observed: saving(baselineOp),
		},
		{
			name: "a running dependency check", saved: savedAdoption{Dependencies: dependencies("checking")},
			active: dependencyOp, observed: observing(dependencyOp, comparing), following: true,
			want: observed(stoppedDependencies, dependencyOp, comparing.view()),
		},
		{
			name: "a dependency check whose result waits to be saved", saved: savedAdoption{Dependencies: dependencies("checking")},
			active: dependencyOp, observed: saving(dependencyOp),
			want: observed(stoppedDependencies, dependencyOp, notSaved),
		},
		{
			name: "a dependency check the owner stopped while its commands end",
			saved: savedAdoption{
				Dependencies: dependencies("checking"), Stopped: stopped(stoppedDependencies, dependencyOp),
			},
			active: dependencyOp, observed: observing(dependencyOp, comparing), following: true,
			want: stopping(stoppedDependencies),
		},
		{
			name: "a stopped dependency check whose result waits to be saved",
			saved: savedAdoption{
				Dependencies: dependencies("checking"), Stopped: stopped(stoppedDependencies, dependencyOp),
			},
			active: dependencyOp, observed: saving(dependencyOp),
			want: observed(stoppedDependencies, dependencyOp, notSaved),
		},
		{
			name:  "a stopped dependency check whose record another commit replaced",
			saved: savedAdoption{Stopped: stopped(stoppedDependencies, dependencyOp)}, active: dependencyOp,
			want: stopping(stoppedDependencies),
		},
		{
			name:  "a passed dependency check waiting for the next step",
			saved: savedAdoption{Dependencies: dependencies("passed")}, active: dependencyOp,
			want: activity(genhighbay.NewRepositoryCheckActivityStateDependenciesPassed(&genhighbay.PassedDependencyCheck{})),
		},
		{
			name: "baseline tests the passed dependency check handed the slot to",
			saved: savedAdoption{
				Dependencies: dependencies("passed"), Baseline: baseline("running"), BaselineTarget: goa,
			},
			active: baselineOp, observed: observing(baselineOp, testing2), following: true,
			want: testingActivity,
		},
		{
			name: "a dependency check beside an older passed baseline",
			saved: savedAdoption{
				Dependencies: dependencies("checking"), Baseline: baseline("passed"), BaselineTarget: goa,
			},
			active: dependencyOp, observed: observing(dependencyOp, comparing), following: true,
			want: observed(stoppedDependencies, dependencyOp, comparing.view()),
		},
		{
			name: "a dependency check of another operation", saved: savedAdoption{Dependencies: dependencies("checking")},
			active: otherOp,
		},
		{
			name:  "a dependency check waiting for the owner's confirmation",
			saved: savedAdoption{Dependencies: dependencies("cleanup_failed")}, active: dependencyOp,
		},
		{
			name: "the service boundary check on the passed baseline's operation",
			saved: savedAdoption{
				Baseline: baseline("passed"), BaselineTarget: goa, ImportScan: needsDesignInventory,
			},
			active: baselineOp, observed: observing(baselineOp, testing2), following: true,
			want: activity(genhighbay.NewRepositoryCheckActivityStateServiceImports(&genhighbay.ServiceImportCheck{})),
		},
		{
			name: "a service boundary check waiting for the owner's confirmation",
			saved: savedAdoption{
				Baseline: baseline("passed"), BaselineTarget: goa, ImportScan: needsDesignInventory,
				ImportGeneration: &serviceImportGeneration{ID: "generation-op"},
			},
			active: baselineOp,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &ControlPlane{activeAdoptionBaseline: tc.active}
			if tc.following {
				c.stopActiveCheck = func(error) {}
			}
			assert.Equal(t, tc.want, c.slotCheckActivity(tc.saved, tc.active, tc.observed))
		})
	}
}

// TestWorkspaceActivityShowsTheSlotCheckOnTheProject proves that the check
// holding the slot is Highbay's own work on the project, and that a running
// initialization takes its place.
func TestWorkspaceActivityShowsTheSlotCheckOnTheProject(t *testing.T) {
	t.Parallel()
	state := &projectChanges{
		list:          &genhighbay.ChangeList{},
		workspaceTeam: WorkspaceTeam{Snapshot: &genhighbay.TeamSnapshot{}},
	}
	assert.Empty(t, activityForProjectChanges(state, nil))
	check := &genhighbay.RepositoryCheckActivity{State: genhighbay.NewRepositoryCheckActivityStateDependenciesPassed(
		&genhighbay.PassedDependencyCheck{},
	)}
	activity := activityForProjectChanges(state, check)
	require.Len(t, activity, 1)
	_, onProject := activity[0].Subject.AsProject()
	assert.True(t, onProject)
	require.Len(t, activity[0].Work, 1)
	shown, ok := activity[0].Work[0].Actor.AsRepositoryCheck()
	require.True(t, ok)
	assert.Same(t, check, shown)

	phase := "Checking the folder"
	state.list.InitializingPhase = &phase
	activity = activityForProjectChanges(state, check)
	require.Len(t, activity, 1)
	require.Len(t, activity[0].Work, 1)
	operation, ok := activity[0].Work[0].Actor.AsHighbay()
	require.True(t, ok)
	assert.Equal(t, genhighbay.WorkspaceOperationActivity("initializing"), operation)
}

// projectRepositoryCheck returns the first-use check that overview's Activity
// shows on the project, or nil when it shows none.
func projectRepositoryCheck(overview *genhighbay.WorkspaceOverview) *genhighbay.RepositoryCheckActivity {
	for _, entry := range overview.Activity {
		if _, onProject := entry.Subject.AsProject(); !onProject {
			continue
		}
		for _, work := range entry.Work {
			if check, ok := work.Actor.AsRepositoryCheck(); ok {
				return check
			}
		}
	}
	return nil
}

// activityForObservedRole supplies the state produced by the same decision
// the workspace uses, then tests which request receives the activity evidence.
func activityForObservedRole(
	role *genhighbay.TeamRoleState, observed ObservedWorkspaceWork, briefs map[string]briefRecord,
	updates map[string]*savedDesignUpdate,
) (*genhighbay.WorkspaceAgentActivity, string) {
	copy := *role
	work := roleAttentionContext{}
	for _, brief := range briefs {
		work.pendingBriefs = append(work.pendingBriefs, brief)
		work.architectOwesWork = work.architectOwesWork || brief.architectActsNext()
	}
	team := WorkspaceTeam{ObservedWork: map[string]ObservedWorkspaceWork{role.Handle: withFixturePrompt(role, observed)}}
	copy.AgentState, _ = teamAgentState(team, &copy, work)
	return selectAgentActivity(&copy, observed, briefs, updates, false)
}

// activityForProjectChanges uses the same composed team state as GetWorkspace.
func activityForProjectChanges(state *projectChanges, slotCheck *genhighbay.RepositoryCheckActivity) []*genhighbay.WorkspaceActivity {
	state.terminalRequests = workspaceTerminalRequests(state)
	return selectWorkspaceActivity(state, slotCheck)
}
