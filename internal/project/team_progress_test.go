// These tests own the live role progress checklist and Chorus channel read
// sequence projection on ReadTeam. Worker checklists follow their assignments,
// parallel slots stay isolated, and ChannelReadSeq mirrors Chorus positions.
package project

import (
	"testing"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTeamObservationProgressLifetime verifies that agent-reported progress
// hides when the design role is blocked or the Builder's work is settled.
func TestTeamObservationProgressLifetime(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	guideRole := teamRole{Role: "guide", Handle: "guide-abc"}
	builder1 := teamRole{Role: "builder", Handle: "builder-1-abc", ServiceKey: "orders"}
	builder2 := teamRole{Role: "builder", Handle: "builder-2-abc", ServiceKey: "billing"}
	build1 := controlplane.BuildIdentity{ChangeID: "chg-1", StartedAt: now.Add(-time.Minute)}
	orders := controlplane.BuildWork{BuildIdentity: build1, ServiceKey: "orders"}

	obs := &teamObservation{
		terminalsKnown: true,
		terminals: map[string]observedTerminal{
			"t-guide": {Terminal: hc.Terminal{
				Address:    "t-guide",
				State:      hc.StateLive,
				Reported:   true,
				Labels:     map[string]string{labelProject: "p", labelRole: "guide", "chorus.handle": "guide-abc"},
				Status:     &hc.Status{State: "working"},
				Foreground: &hc.Foreground{Name: "claude"},
			}},
			"t-b1": {Terminal: hc.Terminal{
				Address:    "t-b1",
				State:      hc.StateLive,
				Reported:   true,
				Labels:     map[string]string{labelProject: "p", labelRole: "builder", "chorus.handle": "builder-1-abc"},
				Status:     &hc.Status{State: "working"},
				Foreground: &hc.Foreground{Name: "claude"},
			}},
			"t-b2": {Terminal: hc.Terminal{
				Address:    "t-b2",
				State:      hc.StateLive,
				Reported:   true,
				Labels:     map[string]string{labelProject: "p", labelRole: "builder", "chorus.handle": "builder-2-abc"},
				Status:     &hc.Status{State: "working"},
				Foreground: &hc.Foreground{Name: "claude"},
			}},
		},
		assignmentsKnown: true,
		assignments: controlplane.TeamAssignments{
			BuildIdentity: &build1,
			WorkerHasWork: map[string]bool{"builder-1-abc": true, "builder-2-abc": true},
			WorkerSlices:  map[string]string{"builder-1-abc": "orders", "builder-2-abc": "billing"},
			WorkerTasks:   map[string]controlplane.BuildWork{builder1.Handle: orders},
		},
	}

	nextStep := "Run refresh_story once draft compiles"
	obs.recordRoleProgress("guide", "guide-abc", &genhighbay.TeamRoleProgress{
		Stage:     "designing",
		Headline:  "Drafting refund flow and service boundaries",
		NextStep:  &nextStep,
		UpdatedAt: now.Format(time.RFC3339),
		Steps: []*genhighbay.ProgressStep{
			{Title: "Read brief and outcomes", Status: "done"},
			{Title: "Write Story flows", Status: "in_progress"},
		},
	}, nil)
	obs.recordRoleProgress("builder", "builder-1-abc", &genhighbay.TeamRoleProgress{
		Stage:     "building",
		Headline:  "Implementing orders service handlers",
		UpdatedAt: now.Format(time.RFC3339),
		Steps:     []*genhighbay.ProgressStep{{Title: "Write handlers", Status: "in_progress"}},
	}, &orders)

	gotGuide := obs.roleState(now, guideRole, "/bin/zsh")
	require.NotNil(t, gotGuide.Progress)
	assert.Equal(t, "Drafting refund flow and service boundaries", gotGuide.Progress.Headline)
	require.Len(t, gotGuide.Progress.Steps, 2)

	// Parallel Builder slots never cross-contaminate, and omitted change_id
	// derives from the active build identity at projection time.
	gotB1 := obs.roleState(now, builder1, "/bin/zsh")
	require.NotNil(t, gotB1.Progress)
	assert.Equal(t, "Implementing orders service handlers", gotB1.Progress.Headline)
	require.NotNil(t, gotB1.Progress.ChangeID)
	assert.Equal(t, "chg-1", *gotB1.Progress.ChangeID)
	gotB2 := obs.roleState(now, builder2, "/bin/zsh")
	assert.Nil(t, gotB2.Progress)

	// Transitioning guide to blocked (needs_you) clears/hides stale progress immediately.
	obs.applyTerminals(hc.Event{
		Terminal: "t-guide",
		Change: hc.StatusChanged{
			Reported: true,
			Status:   &hc.Status{State: "blocked", Kind: "question"},
		},
	}, "p")
	gotBlocked := obs.roleState(now, guideRole, "/bin/zsh")
	assert.Equal(t, "needs_you", gotBlocked.State)
	assert.Equal(t, "question", gotBlocked.Attention)
	assert.Nil(t, gotBlocked.Progress, "stale working checklist must never sit beside a needs_you blocker")

	// Returning to working does not resurrect the cleared progress.
	obs.applyTerminals(hc.Event{
		Terminal: "t-guide",
		Change: hc.StatusChanged{
			Reported: true,
			Status:   &hc.Status{State: "working"},
		},
	}, "p")
	assert.Nil(t, obs.roleState(now, guideRole, "/bin/zsh").Progress)

	// Merging the open build hides the finished build's worker progress.
	obs.assignmentsRead(controlplane.TeamAssignments{
		BuildIdentity: &build1,
		Merged:        true,
	}, true)
	assert.Nil(t, obs.roleState(now, builder1, "/bin/zsh").Progress)
}

// TestReadTeamProjectsChorusChannelReadSeq verifies that ReadTeam populates
// ChannelReadSeq from Chorus Channel.Positions for the project's primary
// channel without altering roles absent from Positions.
func TestReadTeamProjectsChorusChannelReadSeq(t *testing.T) {
	t.Parallel()
	server, _ := teamServer(t)
	record, _ := server.currentTeam()
	_, err := registerTestAgent(server, "guide-123", "guide", t.TempDir())
	require.NoError(t, err)
	_, err = registerTestAgent(server, "builder-123", "builder", t.TempDir())
	require.NoError(t, err)
	server.team.observed.chorusRead(&genchorus.SwarmView{
		Swarm: record.Team,
		Etag:  "v7",
		Channels: []*genchorus.Channel{{
			Name:    "#" + record.Team,
			HeadSeq: 12,
			Positions: []*genchorus.Position{
				{Handle: "guide-123", ReadSeq: 12, Behind: 0},
				{Handle: "builder-123", ReadSeq: 9, Behind: 3, Mentioned: true},
			},
		}},
	}, true)

	snap, err := server.ReadTeam(t.Context())
	require.NoError(t, err)
	byHandle := make(map[string]*genhighbay.TeamRoleState, len(snap.Roles))
	for _, role := range snap.Roles {
		byHandle[role.Handle] = role
	}
	require.NotNil(t, byHandle["guide-123"].ChannelReadSeq)
	assert.Equal(t, 12, *byHandle["guide-123"].ChannelReadSeq)
	require.NotNil(t, byHandle["builder-123"].ChannelReadSeq)
	assert.Equal(t, 9, *byHandle["builder-123"].ChannelReadSeq)
}

// TestProgressScopeStaysFixedAcrossActiveChangeSwitch proves an Architect
// progress checklist recorded without a change_id stays Project-only even after
// the Architect later switches activity onto a different change.
func TestProgressScopeStaysFixedAcrossActiveChangeSwitch(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	guideRole := teamRole{Role: "guide", Handle: "guide-abc"}
	obs := &teamObservation{
		terminalsKnown: true,
		terminals: map[string]observedTerminal{
			"t-guide": {Terminal: hc.Terminal{
				Address:    "t-guide",
				State:      hc.StateLive,
				Reported:   true,
				Labels:     map[string]string{labelProject: "p", labelRole: "guide", "chorus.handle": "guide-abc"},
				Status:     &hc.Status{State: "working"},
				Foreground: &hc.Foreground{Name: "claude"},
			}},
		},
	}

	obs.recordRoleActivity(time.Now, "guide", "guide-abc", "chg-receipts", "Reading receipts brief", nil)
	obs.recordRoleProgress("guide", "guide-abc", &genhighbay.TeamRoleProgress{
		Stage:     "discovering",
		Headline:  "Mapping receipt delivery paths",
		UpdatedAt: now.Format(time.RFC3339),
		Steps:     []*genhighbay.ProgressStep{{Title: "Inspect receipts brief", Status: "in_progress"}},
	}, nil)

	// Architect later reads a separate invoices brief without sending a new report_progress.
	obs.recordRoleActivity(time.Now, "guide", "guide-abc", "chg-invoices", "Reading invoices brief", nil)

	got := obs.roleState(now, guideRole, "/bin/zsh")
	require.NotNil(t, got.ActiveChangeID)
	assert.Equal(t, "chg-invoices", *got.ActiveChangeID)
	require.NotNil(t, got.Progress)
	assert.Nil(t, got.Progress.ChangeID, "omitted progress change_id must stay Project-only and never re-bind to a later ActiveChangeID")
}

// TestBuilderProgressFollowsAssignment keeps each checklist between turns and
// retires it when its Builder moves to a new service or restarts.
func TestBuilderProgressFollowsAssignment(t *testing.T) {
	var observed teamObservation
	now := time.Now()
	sibling := teamRole{Role: "builder", Handle: "builder-first"}
	idle := teamRole{Role: "builder", Handle: "builder-second"}
	build := controlplane.BuildIdentity{ChangeID: "change", StartedAt: now}
	orders := controlplane.BuildWork{BuildIdentity: build, TargetID: "target-1", ServiceKey: "orders"}
	billing := controlplane.BuildWork{BuildIdentity: build, TargetID: "target-1", ServiceKey: "billing"}
	tasks := controlplane.TeamAssignments{BuildIdentity: &build, WorkerTasks: map[string]controlplane.BuildWork{
		sibling.Handle: orders, idle.Handle: billing,
	}}
	observed.assignmentsRead(tasks, true)
	observed.applyTerminals(hc.Snapshot{Terminals: []hc.Terminal{
		{Address: "t1", State: hc.StateLive, Reported: true, Status: &hc.Status{State: "working"},
			Labels: map[string]string{labelRole: sibling.Role, "chorus.handle": sibling.Handle}},
		{Address: "t2", State: hc.StateLive, Reported: true, Status: &hc.Status{State: "working"},
			Labels: map[string]string{labelRole: idle.Role, "chorus.handle": idle.Handle}},
	}}, "project")
	orderProgress := &genhighbay.TeamRoleProgress{
		Stage: "building", Headline: "Implementing orders", UpdatedAt: now.Format(time.RFC3339), ChangeID: &build.ChangeID,
	}
	billingProgress := &genhighbay.TeamRoleProgress{
		Stage: "building", Headline: "Implementing billing", UpdatedAt: now.Format(time.RFC3339), ChangeID: &build.ChangeID,
	}
	observed.recordRoleProgress(sibling.Role, sibling.Handle, orderProgress, &orders)
	observed.recordRoleProgress(idle.Role, idle.Handle, billingProgress, &billing)
	observed.applyTerminals(hc.Event{Terminal: "t2", Change: hc.StatusChanged{
		Status: &hc.Status{State: "idle"}, Reported: true,
	}}, "project")
	role, _, _, waitingWork := observed.observeRole(now, idle, "")
	assert.Equal(t, "waiting", role.State)
	assert.Equal(t, billingProgress, role.Progress)
	assert.Equal(t, genhighbay.BuildTargetID("target-1"), waitingWork.AssignedTarget)
	assert.Equal(t, orderProgress, observed.roleState(now, sibling, "").Progress)
	observed.applyTerminals(hc.Event{Terminal: "t2", Change: hc.StatusChanged{
		Status: &hc.Status{State: "blocked", Kind: "auth"}, Reported: true,
	}}, "project")
	blocked := observed.roleState(now, idle, "")
	assert.Equal(t, "needs_you", blocked.State)
	assert.Equal(t, billingProgress, blocked.Progress, "a sign-in prompt keeps this assignment's checklist")
	observed.applyTerminals(hc.Event{Terminal: "t2", Change: hc.StatusChanged{
		Status: &hc.Status{State: "working"}, Reported: true,
	}}, "project")
	assert.Equal(t, billingProgress, observed.roleState(now, idle, "").Progress)

	tasks.WorkerTasks = map[string]controlplane.BuildWork{
		sibling.Handle: orders, idle.Handle: {BuildIdentity: build, TargetID: "target-2", ServiceKey: "notices"},
	}
	observed.assignmentsRead(tasks, true)
	reassigned, _, _, newWork := observed.observeRole(now, idle, "")
	assert.Equal(t, genhighbay.BuildTargetID("target-2"), newWork.AssignedTarget)
	assert.Nil(t, reassigned.Progress, "the new target must not show the previous target's checklist")
	observed.recordRoleProgress(idle.Role, idle.Handle, billingProgress, new(tasks.WorkerTasks[idle.Handle]))
	observed.clearWorkerActivity(idle)
	assert.Nil(t, observed.roleState(now, idle, "").Progress)
	assert.Equal(t, orderProgress, observed.roleState(now, sibling, "").Progress)
	tasks.Paused = true
	observed.assignmentsRead(tasks, true)
	_, _, _, pausedWork := observed.observeRole(now, idle, "")
	assert.Empty(t, pausedWork.AssignedTarget, "paused work has no active target")
}

// TestReadWorkspaceTeamReportsPendingActivityState verifies that
// ReadWorkspaceTeam surfaces in-flight Highbay operations in PendingActivities
// atomically with the role snapshot and clears the pending marker once the
// operation completes.
func TestReadWorkspaceTeamReportsPendingActivityState(t *testing.T) {
	t.Parallel()
	server, _ := teamServer(t)
	_, err := registerTestAgent(server, "guide-123", "guide", t.TempDir())
	require.NoError(t, err)
	server.team.observed.replaceTerminals([]hc.Terminal{{
		Address:  "t-guide",
		State:    hc.StateLive,
		Reported: true,
		Labels:   map[string]string{labelRole: "guide", "chorus.handle": "guide-123", labelManaged: "true"},
		Status:   &hc.Status{State: "working"},
	}})

	finish := server.RecordRoleActivity("guide", "guide-123", "chg-1", "Revising the proposal", nil)
	require.NotNil(t, finish)

	wt, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	key := controlplane.RoleActivityKey("guide", "guide-123")
	assert.True(t, wt.PendingActivities[key], "in-flight operation must be flagged pending on ReadWorkspaceTeam")

	finish(true, "", "")
	wt, err = server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.False(t, wt.PendingActivities[key], "completed operation must clear its pending marker on ReadWorkspaceTeam")
}
