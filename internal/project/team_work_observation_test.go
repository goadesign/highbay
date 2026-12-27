// These tests distinguish observed work from a registered agent waiting.
package project

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestArchitectForegroundWatch checks that an active background watch does
// not hide work, and a foreground watch waits unless Highbay is still working.
func TestArchitectForegroundWatch(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	guide := teamRole{Role: "guide", Handle: "architect"}
	terminal := hc.Terminal{
		Address: "t1", State: hc.StateLive, PID: 42, Reported: true,
		Status:   &hc.Status{State: "working", Title: "Reading project files"},
		StatusMS: uint64(now.Add(-time.Minute).UnixMilli()),
		Labels:   map[string]string{labelRole: guide.Role, "chorus.handle": guide.Handle},
	}
	for _, test := range []struct {
		name       string
		foreground *hc.Foreground
		pending    bool
		request    bool
		want       string
	}{
		{
			name: "background watch", foreground: &hc.Foreground{PID: 42, Argv: []string{"agent"}},
			want: "working",
		},
		{
			name: "foreground watch", foreground: &hc.Foreground{PID: 47, Argv: []string{"/bin/chorus", "watch", guide.Handle}},
			want: "waiting",
		},
		{
			name: "MCP operation still running", foreground: &hc.Foreground{PID: 47, Argv: []string{"chorus", "watch", guide.Handle}},
			pending: true, want: "working",
		},
		{
			name: "request in flight", foreground: &hc.Foreground{PID: 47, Argv: []string{"chorus", "watch", guide.Handle}},
			request: true, want: "working",
		},
		{
			name: "watch for another role", foreground: &hc.Foreground{PID: 47, Argv: []string{"chorus", "watch", "tester"}},
			want: "working",
		},
		{
			name: "foreground send", foreground: &hc.Foreground{PID: 47, Argv: []string{"chorus", "send"}},
			want: "working",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var observation teamObservation
			live := terminal
			live.Foreground = test.foreground
			observation.replaceTerminals([]hc.Terminal{live})
			observation.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
				{Handle: guide.Handle, WatchingOnThisServer: true},
			}}, true)
			if test.request {
				observation.beginRoleRequest(guide, now)
			}
			finish := observation.recordRoleActivity(func() time.Time { return now }, guide.Role, guide.Handle, "", "Reviewing the request", nil)
			if !test.pending {
				finish(controlplane.RoleStepRetain, "", "")
			}
			state := observation.roleState(now, guide, "")
			assert.Equal(t, test.want, state.State)
			if test.want == "waiting" {
				assert.Nil(t, state.StateSince)
				assert.Nil(t, state.Activity)
				assert.Nil(t, state.ObservedActivity)
			}
		})
	}
}

// TestUnreportedTerminalUsesWorkEvidence follows a live Builder that never
// reports terminal status from unknown through recognized work and waiting.
func TestUnreportedTerminalUsesWorkEvidence(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	builder := teamRole{Role: "builder", Handle: "builder-1"}
	terminal := hc.Terminal{
		Address: "t1", State: hc.StateLive, PID: 42,
		CreatedMS: uint64(now.Add(-61 * time.Second).UnixMilli()),
		Labels:    map[string]string{labelRole: builder.Role, "chorus.handle": builder.Handle},
	}
	var observation teamObservation
	observation.replaceTerminals([]hc.Terminal{terminal})
	build := controlplane.BuildIdentity{ChangeID: "change", StartedAt: now.Add(-2 * teamSilentBound)}
	work := controlplane.BuildWork{BuildIdentity: build, TargetID: "target-catalog", ServiceKey: "catalog"}
	observation.assignmentsRead(controlplane.TeamAssignments{
		BuildIdentity: &build, BuilderHasWork: true,
		WorkerTasks: map[string]controlplane.BuildWork{builder.Handle: work},
	}, true)
	observation.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
		{Handle: builder.Handle, LastSeenUnix: now.Unix()},
	}}, true)
	// early is within the terminal's first quiet minute.
	early := time.UnixMilli(int64(terminal.CreatedMS)).Add(time.Second)
	assert.Equal(t, "starting", observation.roleState(early, builder, "").State)
	unreported := observation.roleState(now, builder, "")
	assert.True(t, unreported.HasTerminal)
	assert.Equal(t, "nothing_owed", unreported.Assignment, "the Builder has read its active assignment")
	assert.Equal(t, "unknown", unreported.State)
	assert.Equal(t, "none", unreported.Attention)

	clock := func() time.Time { return now }
	finish := observation.recordRoleActivity(clock, builder.Role, builder.Handle, "", "Generating code", &build)
	generating := observation.roleState(now, builder, "")
	assert.Equal(t, "working", generating.State)
	assert.Equal(t, "none", generating.Attention)
	assert.Equal(t, new("Generating code"), generating.Activity)
	now = now.Add(2 * teamSilentBound)
	working := observation.roleState(now, builder, "")
	assert.Equal(t, "working", working.State, "an in-flight operation may take longer than the quiet bound")
	assert.Nil(t, working.StateSince, "a recent observation does not date an unreported transition")
	observation.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
		{Handle: builder.Handle, WatchingOnThisServer: true},
	}}, true)
	finish(controlplane.RoleStepRetain, "", "")
	quiet := observation.roleState(now, builder, "")
	assert.Equal(t, "unknown", quiet.State,
		"a finished operation says what the Builder did, and a background watch can run during a model turn")
	assert.Nil(t, quiet.Progress)

	builder = reportedRole(t, &observation, builder, reportCaller{terminal: "t1"}, &genhighbay.TeamRoleProgress{
		Headline: "Checking the request", UpdatedAt: now.Format(time.RFC3339),
	}, &work)
	reported, _, _, observed := observation.observeRole(now, builder, "")
	assert.Equal(t, "unknown", reported.State, "a report is no proof of work")
	assert.Nil(t, reported.Progress)
	require.NotNil(t, observed.LastReport, "the assignment's report is the Builder's dated last report")
	subject, ok := observed.LastReport.Subject.AsBuild()
	require.True(t, ok)
	assert.Equal(t, "current", subject.Assignment)
	assert.Equal(t, "unknown", observation.roleState(early, builder, "").State,
		"the program's own report shows it has started")
	// Its own watch in the foreground shows the Builder waiting between steps
	// of the assignment, and keeps that assignment's checklist.
	parked := terminal
	parked.Foreground = &hc.Foreground{Argv: []string{"chorus", "watch", builder.Handle}}
	observation.replaceTerminals([]hc.Terminal{parked})
	between, _, _, observed := observation.observeRole(now, builder, "")
	assert.Equal(t, "waiting", between.State)
	require.NotNil(t, between.Progress, "the assignment's checklist stays between steps")
	assert.Nil(t, observed.LastReport)
	// While Highbay cannot read the assignments, the report is dated history.
	assignments := observation.assignments
	observation.assignmentsRead(controlplane.TeamAssignments{}, false)
	unread, _, _, observed := observation.observeRole(now, builder, "")
	assert.Nil(t, unread.Progress)
	require.NotNil(t, observed.LastReport, "Highbay cannot tell whether the assignment changed")
	subject, ok = observed.LastReport.Subject.AsBuild()
	require.True(t, ok)
	assert.Equal(t, "unknown", subject.Assignment, "an unread assignment is not an earlier one")
	observation.assignmentsRead(assignments, true)
	// A program Highbay did not see start did not make the report, which
	// stays the Builder's history until the assignment ends.
	restarted := parked
	restarted.PID = 43
	observation.replaceTerminals([]hc.Terminal{restarted})
	_, _, _, observed = observation.observeRole(now, builder, "")
	assert.NotNil(t, observed.LastReport)
	observation.assignmentsRead(controlplane.TeamAssignments{}, true)
	finished, _, _, observed := observation.observeRole(now, builder, "")
	assert.Equal(t, "waiting", finished.State, "a build that needs nothing from the Builder leaves it waiting")
	assert.Nil(t, finished.Progress)
	assert.Nil(t, observed.LastReport, "the assignment that report described has ended, whichever program made it")
}

// TestUnreportedTerminalKeepsLastChecklist follows a Test repair worker whose
// terminal never reports a status. Its report proves no current work, so it
// is the role's dated last report, never its live checklist, except while a
// Highbay operation it called is still pending. Highbay orders no wait or wake
// in the terminal against a report: neither, in either order and queued
// behind the report, ends it or brings it back as live work, before or after
// a project server restart. A report that arrives before Highbay sees the
// program that made it start stays the role's dated last report, and never
// becomes the live checklist of the program Highbay then sees. Only Highbay's
// own start of a new program, and the program's exit, end it.
func TestUnreportedTerminalKeepsLastChecklist(t *testing.T) {
	t.Parallel()
	server, _ := teamServer(t)
	project := server.state.Record.ID
	repairRole := string(controlplane.CallerTestRepair)
	agent, err := registerTestAgent(server, "test-repair-1", repairRole, t.TempDir())
	require.NoError(t, err)
	handle := agent.ActorID
	role := teamRole{Role: repairRole, Handle: handle}
	// in is the terminal Highbay started the program in, which its relay
	// names on each report.
	in := "t1"
	require.NoError(t, server.state.bindAgentSession(handle, in))
	unreported := func(pid uint32) hc.Terminal {
		return hc.Terminal{
			Address: "t1", State: hc.StateLive, PID: pid,
			CreatedMS: uint64(server.now().Add(-2 * teamSilentBound).UnixMilli()),
			Labels:    map[string]string{labelProject: project, labelRole: repairRole, "chorus.handle": handle},
		}
	}
	parked := &hc.Foreground{Argv: []string{"/bin/chorus", "watch", handle}}
	park := hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{Foreground: parked}}
	wake := hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{}}
	// observe applies an update as the server's terminal subscription does.
	observe := func(server *Server, updates ...hc.StreamUpdate) {
		for _, update := range updates {
			server.team.observed.applyTerminals(update, project)
		}
	}
	// follow gives a newly opened server the build and Chorus reads.
	follow := func(server *Server) {
		server.team.observed.assignmentsRead(controlplane.TeamAssignments{}, true)
		server.team.observed.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
			{Handle: handle, WatchingOnThisServer: true},
		}}, true)
	}
	// shown reads the worker as the workspace does: its state, its live
	// checklist, and the report Activity shows as dated history.
	shown := func(server *Server) (*genhighbay.TeamRoleState, *genhighbay.AgentReport) {
		_, roles := server.currentTeam()
		at := slices.IndexFunc(roles, func(role teamRole) bool { return role.Handle == handle })
		require.GreaterOrEqual(t, at, 0)
		state, _, _, work := server.team.observed.observeRole(server.now(), roles[at], "")
		return state, work.LastReport
	}
	// dated asserts the worker shows headline only as its dated last report.
	dated := func(server *Server, state string, headline, why string) {
		t.Helper()
		role, history := shown(server)
		assert.Equal(t, state, role.State, why)
		assert.Nil(t, role.Progress, why)
		if assert.NotNil(t, history, why) {
			assert.Equal(t, headline, history.Headline, why)
		}
	}
	program := ""
	report := func(server *Server, headline string) {
		require.NoError(t, server.RecordRoleProgress(repairRole, handle, program, in, &genhighbay.TeamRoleProgress{
			Stage: "repairing", Headline: headline,
			Steps: []*genhighbay.ProgressStep{
				{Title: "Read the assignment", Status: "done"},
				{Title: "Reproduce the failure", Status: "in_progress"},
			},
		}, nil))
	}
	follow(server)
	observe(server, hc.Snapshot{Terminals: []hc.Terminal{unreported(42)}})

	// A report is no proof of work: the background watch and the build's
	// assignments show neither work nor a wait.
	report(server, "Updating the dependencies")
	dated(server, "unknown", "Updating the dependencies", "a fresh report")
	// A pending Highbay operation is work: the checklist is live while it
	// runs, and dated again once it returns.
	finish := server.team.observed.recordRoleActivity(server.now, repairRole, handle, "", "Running the tests", nil)
	working, history := shown(server)
	assert.Equal(t, "working", working.State)
	require.NotNil(t, working.Progress)
	assert.Equal(t, "Updating the dependencies", working.Progress.Headline)
	assert.Nil(t, history, "live work is not history")
	finish(controlplane.RoleStepRetain, "", "")
	dated(server, "unknown", "Updating the dependencies", "the operation returned")

	// Its own Chorus watch in the foreground shows the worker waiting, with
	// its last report dated, and the wake brings back neither work nor a
	// live checklist.
	observe(server, park)
	dated(server, "waiting", "Updating the dependencies", "parked")
	observe(server, wake)
	dated(server, "unknown", "Updating the dependencies", "woken")

	// The program reports, then waits and wakes before Highbay applies
	// either update: the report stays, whatever order the updates arrive in,
	// and through a lost event that shows the program waiting.
	report(server, "Pinning the toolchain")
	observe(server, park, wake)
	dated(server, "unknown", "Pinning the toolchain", "park and wake queued behind the report")
	report(server, "Rerunning the failure")
	observe(server, wake, park)
	dated(server, "waiting", "Rerunning the failure", "wake and park queued behind the report")
	waitingAgain := unreported(42)
	waitingAgain.Foreground = parked
	report(server, "Checking the fix")
	observe(server, hc.Missed{Terminals: []hc.Terminal{waitingAgain}}, wake)
	dated(server, "unknown", "Checking the fix", "a lost event showed the program waiting")

	// The same holds across a project server restart, with the wait and the
	// wake queued behind a report made before it.
	report(server, "Reading the logs")
	reopened := reopenTeamServer(t, server)
	follow(reopened)
	observe(reopened, hc.Snapshot{Terminals: []hc.Terminal{unreported(42)}})
	dated(reopened, "unknown", "Reading the logs", "after a project server restart")
	observe(reopened, park, wake)
	dated(reopened, "unknown", "Reading the logs", "park and wake after a project server restart")

	// A restart Highbay has not applied yet binds the report to the old
	// program. The new one Highbay then sees has no live checklist, even
	// while it works, and the role keeps the report as dated history.
	report(reopened, "Updating the lockfile")
	observe(reopened, hc.Missed{Terminals: []hc.Terminal{unreported(43)}})
	dated(reopened, "unknown", "Updating the lockfile", "the report came before the restart was applied")
	finish = reopened.team.observed.recordRoleActivity(reopened.now, repairRole, handle, "", "Running the tests", nil)
	working, history = shown(reopened)
	assert.Equal(t, "working", working.State)
	assert.Nil(t, working.Progress, "the new program did not make that report")
	require.NotNil(t, history)
	finish(controlplane.RoleStepRetain, "", "")

	// Highbay's own start of the handle ends every earlier report for good.
	// The new program's first report, made before Highbay sees it start or
	// restart, is the role's dated last report, never the old one.
	choice := &genhighbay.RoleAgentChoice{Client: "codex"}
	start, err := reopened.forgetPreviousProgram(role, choice)
	require.NoError(t, err)
	program = start.after.Program
	_, history = shown(reopened)
	assert.Nil(t, history, "the new program shows no earlier report")
	report(reopened, "Starting over")
	observe(reopened, hc.Event{Terminal: "t1", Change: hc.Restarted{Terminal: unreported(44)}})
	dated(reopened, "unknown", "Starting over", "the report came before the restart was applied")
	start, err = reopened.forgetPreviousProgram(role, choice)
	require.NoError(t, err)
	program = start.after.Program
	in = "t2"
	require.NoError(t, reopened.state.bindAgentSession(handle, in))
	observe(reopened, hc.Event{Terminal: "t1", Change: hc.Removed{}})
	report(reopened, "Starting in a new terminal")
	observe(reopened, hc.Event{Terminal: "t2", Change: hc.Created{Terminal: func() hc.Terminal {
		created := unreported(45)
		created.Address = "t2"
		return created
	}()}})
	dated(reopened, "unknown", "Starting in a new terminal", "the report came before the start was applied")

	// A report Highbay accepts while it cannot see the terminals names no
	// program: it is dated history during the outage and after it. A live
	// checklist is dated history during an outage and live again after it.
	reopened.team.observed.terminalsLost()
	report(reopened, "Reading the failure")
	_, history = shown(reopened)
	require.NotNil(t, history, "Highbay shows the report it accepted")
	finish = reopened.team.observed.recordRoleActivity(reopened.now, repairRole, handle, "", "Running the tests", nil)
	observe(reopened, hc.Snapshot{Terminals: []hc.Terminal{func() hc.Terminal {
		created := unreported(45)
		created.Address = "t2"
		return created
	}()}})
	working, history = shown(reopened)
	assert.Equal(t, "working", working.State)
	assert.Nil(t, working.Progress, "no program is known to have made that report")
	require.NotNil(t, history)
	report(reopened, "Fixing the failure")
	working, _ = shown(reopened)
	require.NotNil(t, working.Progress)
	reopened.team.observed.terminalsLost()
	dated(reopened, "unknown", "Fixing the failure", "Highbay cannot see the terminals")
	observe(reopened, hc.Snapshot{Terminals: []hc.Terminal{func() hc.Terminal {
		created := unreported(45)
		created.Address = "t2"
		return created
	}()}})
	working, _ = shown(reopened)
	require.NotNil(t, working.Progress, "the same program is still working")
	finish(controlplane.RoleStepRetain, "", "")

	// An ended program is a stopped role that keeps its last report.
	observe(reopened, hc.Event{Terminal: "t2", Change: hc.Finished{}})
	ended, history := shown(reopened)
	assert.Equal(t, "ended", ended.State)
	assert.Equal(t, genhighbay.RoleAvailability("stopped"), ended.Availability)
	assert.Nil(t, ended.Progress)
	require.NotNil(t, history)
	assert.Equal(t, "Fixing the failure", history.Headline)
}

// reopenTeamServer stops server and opens the project's next server on the
// same saved state, as a restart or handoff does. The next server starts
// with nothing observed.
func reopenTeamServer(t *testing.T, server *Server) *Server {
	t.Helper()
	require.NoError(t, server.Close())
	saved, err := Discover(filepath.Dir(server.state.Dir), server.state.Record.Directory)
	require.NoError(t, err)
	reopened, err := NewServer(saved, func() {}, server.team.dependencies)
	require.NoError(t, err)
	reopened.now = server.now
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	return reopened
}

// TestLostProgramCannotStayWorking follows a kept terminal between Core's
// Lost and Restarted events. The old working report cannot stand for recovery.
func TestLostProgramCannotStayWorking(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	guide := teamRole{Role: "guide", Handle: "guide-1"}
	var observation teamObservation
	observation.replaceTerminals([]hc.Terminal{{
		Address: "t1", State: hc.StateLive, PID: 42, Labels: map[string]string{labelRole: guide.Role},
		Status: &hc.Status{State: "working", Title: "Drafting"}, Reported: true,
	}})
	observation.applyTerminals(hc.Event{
		Terminal: "t1", Change: hc.Lost{End: hc.CloseReason{Reason: "signaled"}},
	}, "")
	state := observation.roleState(now, guide, "")
	assert.Equal(t, "starting", state.State)
	assert.EqualValues(t, "connected", state.Availability)
	assert.Nil(t, state.ObservedActivity)
}
