// This file tests Studio multi-builder registration, per-handle terminal
// isolation, slice terminal tickets and restarts, and pruning orphaned worker
// terminals when a replacement build shrinks builder cardinality.
package project

import (
	"context"
	"errors"
	"testing"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStudioMultiBuilderTerminalIsolationAndShrink verifies:
//   - Registering 3 parallel Studio Builders launches isolated terminals keyed by
//     chorus.handle, scopes a terminal ticket and
//     RestartBuilderSlice to one slice, and isolates per-handle activity.
//   - Replacing that build with a 1-Builder build prunes the 3 stale managed
//     parallel terminals and starts slot 0's builder-<id> without aliasing.
//   - Replacing with a TestWriterOnly build prunes the stale builder terminal.
func TestStudioMultiBuilderTerminalIsolationAndShrink(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	slot1Dir, slot2Dir, slot3Dir, slot0Dir, testsDir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()

	// 1. Start a 3-service parallel build.
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders: []controlplane.BuilderWorkerSlot{
			{Slot: 1, Folder: slot1Dir, ServiceKey: "intake"},
			{Slot: 2, Folder: slot2Dir, ServiceKey: "correlator"},
			{Slot: 3, Folder: slot3Dir, ServiceKey: "remediator"},
		},
		TestWriterFolder: testsDir,
	}))
	h1 := teamName("builder-1", record.ID)
	h2 := teamName("builder-2", record.ID)
	h3 := teamName("builder-3", record.ID)
	build1 := controlplane.BuildIdentity{ChangeID: "chg-1", StartedAt: time.Unix(1_700_000_000, 0)}
	currentAssignments := controlplane.TeamAssignments{
		Target: &genhighbay.BuildTarget{ID: fixtureBuildTargetID}, TargetReady: true,
		BuildIdentity:     &build1,
		BuilderHasWork:    true,
		TestWriterHasWork: true,
		WorkerHasWork:     map[string]bool{h1: true, h2: true, h3: true},
		WorkerSlices:      map[string]string{h1: "intake", h2: "correlator", h3: "remediator"},
	}
	server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) {
		return currentAssignments, nil
	})

	user := userContext(server.state)
	service := "correlator"
	start := &genhighbay.StartTeamRolePayload{Role: "builder", ServiceKey: &service}
	require.NoError(t, server.StartRole(user, start))
	require.Len(t, fakes.core.runs, 1)
	assert.Equal(t, h2, fakes.core.runs[0].Labels["chorus.handle"])
	err := server.StartBuildWorkers(user, fixtureBuildTargetID)
	require.NoError(t, err)
	require.Len(t, fakes.core.runs, 4, "3 parallel builders + 1 test_writer")
	running, found := fakes.core.record("t1")
	require.True(t, found, "the launch above created t1")
	require.Equal(t, h2, running.Labels["chorus.handle"])
	require.Equal(t, "true", running.Labels[labelManaged])
	require.Equal(t, hc.StateLive, running.State)
	running.Foreground = &hc.Foreground{Argv: []string{"/bin/codex"}}
	fakes.core.change(running, hc.ForegroundChanged{Foreground: running.Foreground})
	err = server.StartRole(user, start)
	assert.Equal(t, "conflict", errorName(err))
	assert.ErrorContains(t, err, "this agent is already running")
	assert.Empty(t, fakes.core.kills, "a stale start cannot stop the running Builder")
	assert.Len(t, fakes.core.runs, 4)

	// Feed observed terminals and verify per-handle activity isolation.
	var snap []hc.Terminal
	for _, term := range fakes.core.terminals {
		snap = append(snap, term)
	}
	server.team.observed.replaceTerminals(snap)
	server.team.observed.assignmentsRead(currentAssignments, true)
	program := fakes.core.launchedProgram(h2)
	require.NotEmpty(t, program)
	caller := controlplane.Principal{Kind: controlplane.CallerBuilder, CallerID: h2, Program: program}
	finish := server.RecordRoleActivity(t.Context(), caller, "chg-1", "Checking correlator", &build1)
	require.NotNil(t, finish)
	finish(controlplane.RoleStepRetain, "", "")

	teamSnap, err := server.ReadTeam(t.Context())
	require.NoError(t, err)
	activities := map[string]string{}
	for _, r := range teamSnap.Roles {
		if r.Role == "builder" && r.Activity != nil {
			activities[r.Handle] = *r.Activity
		}
	}
	assert.Equal(t, map[string]string{h2: "Checking correlator"}, activities, "activity must stay scoped to h2")

	// Bare builder terminal ticket is refused when multiple builders exist; slice ticket succeeds.
	_, err = server.CreateTerminalTicket(userContext(server.state), &genhighbay.CreateTerminalTicketPayload{Role: "builder", AgentHandle: h2})
	require.Error(t, err)
	assert.Equal(t, "terminal_unavailable", errorName(err))

	ticket, err := server.CreateTerminalTicket(userContext(server.state), &genhighbay.CreateTerminalTicketPayload{Role: "builder", AgentHandle: h2, ServiceKey: new("correlator")})
	require.NoError(t, err)
	assert.NotEmpty(t, ticket.Ticket)

	// Restart replaces only the selected service's terminal, keeping h1 and h3 untouched.
	runsBeforeRestart := len(fakes.core.runs)
	model, effort := "sonnet", "high"
	require.NoError(t, restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{
		Role: "builder", ServiceKey: &service, ManagedTerminalIDs: []string{running.Address},
		Choice: &genhighbay.RoleAgentModel{
			Client: "claude", Program: "/bin/claude", Model: &model, Thinking: &effort,
		},
	}))
	assert.Len(t, fakes.core.runs, runsBeforeRestart+1)
	assert.Equal(t, h2, fakes.core.runs[len(fakes.core.runs)-1].Labels["chorus.handle"])
	liveHandles := map[string]int{}
	for _, term := range fakes.core.terminals {
		if term.State == hc.StateLive && term.Labels[labelRole] == "builder" {
			liveHandles[term.Labels["chorus.handle"]]++
		}
	}
	assert.Equal(t, map[string]int{h1: 1, h2: 1, h3: 1}, liveHandles)
	observeCore(t, server, fakes)
	after, err := server.ReadTeam(t.Context())
	require.NoError(t, err)
	require.Contains(t, after.SavedChoices, "builder")
	assert.Equal(t, "claude", after.SavedChoices["builder"].Client)
	launched := map[string]*genhighbay.ManagedAgentLaunch{}
	for _, role := range after.Roles {
		if role.Role == "builder" {
			launched[role.Handle] = role.Launched
		}
	}
	assert.Equal(t, map[string]*genhighbay.ManagedAgentLaunch{
		h1: {Client: "codex"},
		h2: {Client: "claude", Model: &model, Thinking: &effort},
		h3: {Client: "codex"},
	}, launched)

	// 2. Replace in-place with a 1-Builder build (slot 0 -> builder-<id>).
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders:         []controlplane.BuilderWorkerSlot{{Slot: 0, Folder: slot0Dir, ServiceKey: "alpha"}},
		TestWriterFolder: testsDir,
	}))
	h0 := teamName("builder", record.ID)
	build2 := controlplane.BuildIdentity{ChangeID: "chg-2", StartedAt: time.Unix(1_700_000_100, 0)}
	currentAssignments = controlplane.TeamAssignments{
		Target: &genhighbay.BuildTarget{ID: fixtureBuildTargetID}, TargetReady: true,
		BuildIdentity:     &build2,
		BuilderHasWork:    true,
		TestWriterHasWork: true,
		WorkerHasWork:     map[string]bool{h0: true},
		WorkerSlices:      map[string]string{h0: "alpha"},
	}
	err = server.StartBuildWorkers(userContext(server.state), fixtureBuildTargetID)
	require.NoError(t, err)

	// All 3 stale parallel builder terminals must be removed and h0 must be running.
	liveAfterShrink := map[string]int{}
	for _, term := range fakes.core.terminals {
		if term.State == hc.StateLive && term.Labels[labelRole] == "builder" {
			liveAfterShrink[term.Labels["chorus.handle"]]++
		}
	}
	assert.Equal(t, map[string]int{h0: 1}, liveAfterShrink, "stale builder-1..3 terminals must be pruned and slot 0 started")

	// 3. Replace in-place with a TestWriterOnly build (0 builders; test_writer already running).
	var snap2 []hc.Terminal
	for _, term := range fakes.core.terminals {
		snap2 = append(snap2, term)
	}
	server.team.observed.replaceTerminals(snap2)
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.TestWriterOnly{TestWriterFolder: testsDir}))
	build3 := controlplane.BuildIdentity{ChangeID: "chg-3", StartedAt: time.Unix(1_700_000_200, 0)}
	currentAssignments = controlplane.TeamAssignments{
		Target: &genhighbay.BuildTarget{ID: fixtureBuildTargetID}, TargetReady: true,
		BuildIdentity:     &build3,
		BuilderHasWork:    false,
		TestWriterHasWork: true,
	}
	err = server.StartBuildWorkers(userContext(server.state), fixtureBuildTargetID)
	require.NoError(t, err)
	for _, term := range fakes.core.terminals {
		assert.NotEqual(t, "builder", term.Labels[labelRole], "stale builder terminal must be pruned on TestWriterOnly build")
	}
}

// TestStudioNotifyHoldoutAndRepairNotices verifies that notifyAssignments posts
// identical build-level redacted holdout wakeup notices to every Studio Builder
// slot and targeted repair notices to matched slots without leaking details.
func TestStudioNotifyHoldoutAndRepairNotices(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	channel := "#" + record.Team
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders: []controlplane.BuilderWorkerSlot{
			{Slot: 1, Folder: t.TempDir(), ServiceKey: "intake"},
			{Slot: 2, Folder: t.TempDir(), ServiceKey: "triage"},
		},
		TestWriterFolder: t.TempDir(),
	}))
	h1 := teamName("builder-1", record.ID)
	h2 := teamName("builder-2", record.ID)
	holdout := controlplane.TeamAssignments{
		BuilderHasWork: true,
		Unread: []controlplane.AssignmentGeneration{
			{Role: "builder", Handle: h1, Generation: "gen-holdout-1", NoticeKind: controlplane.NoticeVerificationHoldout},
			{Role: "builder", Handle: h2, Generation: "gen-holdout-2", NoticeKind: controlplane.NoticeVerificationHoldout},
		},
	}
	server.notifyAssignments(t.Context(), holdout, 0)
	require.Empty(t, fakes.chorus.posted(), "a notice posted before the first join can be behind the recipient's starting position")

	server.team.observed.chorusRead(&genchorus.SwarmView{
		Agents: []*genchorus.Agent{
			{Handle: h1, Channels: []string{channel}},
			{Handle: h2, Channels: []string{channel}},
		},
	}, true)

	// Joined members receive the same notice even when neither is watching.
	server.notifyAssignments(t.Context(), holdout, 0)
	posts := fakes.chorus.posted()
	require.Len(t, posts, 2)
	assert.Contains(t, posts[0].Text, "@"+h1+" ")
	assert.Contains(t, posts[1].Text, "@"+h2+" ")
	assert.Equal(t, posts[0].Text[len("@"+h1+" "):], posts[1].Text[len("@"+h2+" "):], "holdout notice wording must be identical across all Builders")
	assert.Contains(t, posts[0].Text, "hidden holdout check")
	assert.NotContains(t, posts[0].Text, "intake")
	assert.NotContains(t, posts[0].Text, "triage")

	// 2. Public failure targeting h2 wakes only h2 with the public repair wording.
	server.notifyAssignments(t.Context(), controlplane.TeamAssignments{
		BuilderHasWork: true,
		Unread: []controlplane.AssignmentGeneration{
			{Role: "builder", Handle: h2, Generation: "gen-repair-2", NoticeKind: controlplane.NoticeVerificationRepair},
		},
	}, 0)
	posts = fakes.chorus.posted()
	require.Len(t, posts, 3)
	assert.Contains(t, posts[2].Text, "@"+h2+" ")
	assert.Contains(t, posts[2].Text, "inspect the public findings")
}

// TestStudioStaleServiceTerminalTicketRefused verifies that a service-scoped
// builder terminal ticket minted while worker slot h2 owned "correlator" is
// refused with terminal_unavailable if h2 moves to another slice before attach.
func TestStudioStaleServiceTerminalTicketRefused(t *testing.T) {
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	slot1Dir, slot2Dir, testsDir := t.TempDir(), t.TempDir(), t.TempDir()

	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.SliceBuilders{
		Builders: []controlplane.BuilderWorkerSlot{
			{Slot: 1, Folder: slot1Dir, ServiceKey: "intake"},
			{Slot: 2, Folder: slot2Dir, ServiceKey: "correlator"},
		},
		TestWriterFolder: testsDir,
	}))
	h1 := teamName("builder-1", record.ID)
	h2 := teamName("builder-2", record.ID)
	build1 := controlplane.BuildIdentity{ChangeID: "chg-stale", StartedAt: time.Unix(1_700_000_000, 0)}
	currentAssignments := controlplane.TeamAssignments{
		Target: &genhighbay.BuildTarget{ID: fixtureBuildTargetID}, TargetReady: true,
		BuildIdentity:     &build1,
		BuilderHasWork:    true,
		TestWriterHasWork: true,
		WorkerHasWork:     map[string]bool{h1: true, h2: true},
		WorkerSlices:      map[string]string{h1: "intake", h2: "correlator"},
	}
	server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) {
		return currentAssignments, nil
	})

	ctx := userContext(server.state)
	err := server.StartBuildWorkers(ctx, fixtureBuildTargetID)
	require.NoError(t, err)
	var snap []hc.Terminal
	for _, term := range fakes.core.terminals {
		snap = append(snap, term)
	}
	server.team.observed.replaceTerminals(snap)
	server.team.observed.assignmentsRead(currentAssignments, true)

	// 0. Valid fresh ticket for "correlator" attaches cleanly to h2's terminal.
	validTicket, err := server.CreateTerminalTicket(ctx, &genhighbay.CreateTerminalTicketPayload{Role: "builder", AgentHandle: h2, ServiceKey: new("correlator")})
	require.NoError(t, err)
	svcKey := "correlator"
	exitCode := int32(0)
	fakes.core.stream.events <- hc.TerminalClosed{Reason: hc.CloseReason{Reason: "exited", ExitCode: &exitCode}}
	require.NoError(t, server.AttachTerminal(ctx, &genhighbay.AttachRoleTerminalPayload{
		Role:       "builder",
		ServiceKey: &svcKey,
		Ticket:     validTicket.Ticket,
		Cols:       80,
		Rows:       24,
		Observe:    true,
	}, newFakeViewer()))
	require.Len(t, fakes.core.attaches, 1, "valid service-scoped ticket must attach once")
	fakes.core.attaches = nil

	// Mint a ticket for "correlator" (currently owned by h2).
	ticket, err := server.CreateTerminalTicket(ctx, &genhighbay.CreateTerminalTicketPayload{Role: "builder", AgentHandle: h2, ServiceKey: new("correlator")})
	require.NoError(t, err)

	// 1. Rotate h2 onto "remediator" and move "correlator" to h1 before AttachTerminal.
	currentAssignments.WorkerSlices = map[string]string{h1: "correlator", h2: "remediator"}
	server.team.observed.assignmentsRead(currentAssignments, true)

	attachCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err = server.AttachTerminal(attachCtx, &genhighbay.AttachRoleTerminalPayload{
		Role:       "builder",
		ServiceKey: &svcKey,
		Ticket:     ticket.Ticket,
		Cols:       80,
		Rows:       24,
		Observe:    true,
	}, newFakeViewer())
	require.Error(t, err)
	assert.Equal(t, "terminal_unavailable", errorName(err), "stale service-scoped ticket must not attach after slot moves")
	assert.Contains(t, err.Error(), "Choose an agent again in Agents")
	assert.Empty(t, fakes.core.attaches, "herdr-core must never receive an attach for a stale slice ticket")

	// Consumed stale ticket cannot be replayed even if h2 regains "correlator".
	currentAssignments.WorkerSlices = map[string]string{h1: "intake", h2: "correlator"}
	server.team.observed.assignmentsRead(currentAssignments, true)
	err = server.AttachTerminal(attachCtx, &genhighbay.AttachRoleTerminalPayload{
		Role:       "builder",
		ServiceKey: &svcKey,
		Ticket:     ticket.Ticket,
		Cols:       80,
		Rows:       24,
		Observe:    true,
	}, newFakeViewer())
	require.Error(t, err)
	assert.Equal(t, "unprocessable", errorName(err), "consumed ticket must not be replayable")

	// 2. Dropped/replaced build (empty live WorkerSlices) must fail closed even
	// when observed cache and initial role.ServiceKey still reference "correlator".
	ticketDropped, err := server.CreateTerminalTicket(ctx, &genhighbay.CreateTerminalTicketPayload{Role: "builder", AgentHandle: h2, ServiceKey: new("correlator")})
	require.NoError(t, err)
	currentAssignments.WorkerSlices = nil
	err = server.AttachTerminal(attachCtx, &genhighbay.AttachRoleTerminalPayload{
		Role:       "builder",
		ServiceKey: &svcKey,
		Ticket:     ticketDropped.Ticket,
		Cols:       80,
		Rows:       24,
		Observe:    true,
	}, newFakeViewer())
	require.Error(t, err)
	assert.Equal(t, "terminal_unavailable", errorName(err), "empty live WorkerSlices must refuse stale ticket")
	assert.Empty(t, fakes.core.attaches)

	// 3. Unknown live assignments (readAssignments error) must fail closed.
	currentAssignments.WorkerSlices = map[string]string{h1: "intake", h2: "correlator"}
	ticketErr, err := server.CreateTerminalTicket(ctx, &genhighbay.CreateTerminalTicketPayload{Role: "builder", AgentHandle: h2, ServiceKey: new("correlator")})
	require.NoError(t, err)
	server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) {
		return controlplane.TeamAssignments{}, errors.New("assignment read failed")
	})
	err = server.AttachTerminal(attachCtx, &genhighbay.AttachRoleTerminalPayload{
		Role:       "builder",
		ServiceKey: &svcKey,
		Ticket:     ticketErr.Ticket,
		Cols:       80,
		Rows:       24,
		Observe:    true,
	}, newFakeViewer())
	require.Error(t, err)
	assert.Equal(t, "terminal_unavailable", errorName(err), "assignment read failure must fail closed")
	assert.Empty(t, fakes.core.attaches)
}
