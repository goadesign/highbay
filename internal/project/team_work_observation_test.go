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
				finish(true, "", "")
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
	work := controlplane.BuildWork{BuildIdentity: build, ServiceKey: "catalog"}
	observation.assignmentsRead(controlplane.TeamAssignments{
		BuildIdentity: &build, BuilderHasWork: true,
		WorkerTasks: map[string]controlplane.BuildWork{builder.Handle: work},
	}, true)
	observation.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
		{Handle: builder.Handle, LastSeenUnix: now.Unix()},
	}}, true)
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
	finish(true, "", "")
	assert.Equal(t, "working", observation.roleState(now, builder, "").State,
		"an operation that just completed is work evidence even with a background watch")

	now = now.Add(teamSilentBound)
	quiet := observation.roleState(now, builder, "")
	assert.Equal(t, "unknown", quiet.State, "a background watch can run during a model turn")
	assert.Nil(t, quiet.Progress)
	builder = reportedRole(t, &observation, builder, &genhighbay.TeamRoleProgress{
		Headline: "Checking the request", UpdatedAt: now.Format(time.RFC3339),
	}, &work)
	assert.Equal(t, "working", observation.roleState(now, builder, "").State)
	now = now.Add(teamSilentBound)
	between := observation.roleState(now, builder, "")
	assert.Equal(t, "unknown", between.State)
	require.NotNil(t, between.Progress, "the assignment's last checklist stays between reports")
	observation.assignmentsRead(controlplane.TeamAssignments{}, true)
	finished := observation.roleState(now, builder, "")
	assert.Equal(t, "waiting", finished.State, "a build that needs nothing from the Builder leaves it waiting")
	assert.Nil(t, finished.Progress)
}

// TestUnreportedTerminalKeepsLastChecklist follows a Test repair worker whose
// terminal never reports a status. Between reports it keeps its own last
// checklist, without claiming work or a wait, while the program that made it
// still runs. Highbay compares the terminal it observes now with the one it
// saved with the report, so neither a lost event nor a project server
// restart gives the checklist to another program or takes it from the one
// still running. The program's own Chorus watch in the foreground ends the
// turn the checklist described, for good, but never a report that arrived
// after Highbay applied that wait. A report whose program Highbay cannot
// observe stays visible as dated history.
func TestUnreportedTerminalKeepsLastChecklist(t *testing.T) {
	t.Parallel()
	server, _ := teamServer(t)
	project := server.state.Record.ID
	repairRole := string(controlplane.CallerTestRepair)
	agent, err := registerTestAgent(server, "test-repair-1", repairRole, t.TempDir())
	require.NoError(t, err)
	handle := agent.ActorID
	unreported := func(pid uint32) hc.Terminal {
		return hc.Terminal{
			Address: "t1", State: hc.StateLive, PID: pid,
			CreatedMS: uint64(server.now().Add(-2 * teamSilentBound).UnixMilli()),
			Labels:    map[string]string{labelProject: project, labelRole: repairRole, "chorus.handle": handle},
		}
	}
	// observe applies an update as the server's terminal subscription does.
	observe := func(server *Server, update hc.StreamUpdate) {
		server.applyTerminalUpdate(t.Context(), update, project)
	}
	// follow gives a newly opened server the build and Chorus reads.
	follow := func(server *Server) {
		server.team.observed.assignmentsRead(controlplane.TeamAssignments{}, true)
		server.team.observed.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
			{Handle: handle, WatchingOnThisServer: true},
		}}, true)
	}
	// worker reads the worker as the browser does, quiet after its report.
	worker := func(server *Server, quiet time.Duration) *genhighbay.TeamRoleState {
		_, roles := server.currentTeam()
		at := slices.IndexFunc(roles, func(role teamRole) bool { return role.Handle == handle })
		require.GreaterOrEqual(t, at, 0)
		return server.team.observed.roleState(server.now().Add(quiet), roles[at], "")
	}
	// history reads the report Activity shows as dated history.
	history := func(server *Server) *genhighbay.AgentReport {
		_, roles := server.currentTeam()
		at := slices.IndexFunc(roles, func(role teamRole) bool { return role.Handle == handle })
		require.GreaterOrEqual(t, at, 0)
		_, _, _, work := server.team.observed.observeRole(server.now().Add(teamSilentBound), roles[at], "")
		return work.LastReport
	}
	report := func(server *Server) {
		require.NoError(t, server.RecordRoleProgress(repairRole, handle, &genhighbay.TeamRoleProgress{
			Stage: "repairing", Headline: "Updating the dependencies",
			Steps: []*genhighbay.ProgressStep{
				{Title: "Read the assignment", Status: "done"},
				{Title: "Reproduce the failure", Status: "in_progress"},
			},
		}, nil))
	}
	follow(server)
	observe(server, hc.Snapshot{Terminals: []hc.Terminal{unreported(42)}})
	report(server)
	assert.Equal(t, "working", worker(server, 0).State, "a new report is work evidence")

	// Neither a background watch nor the build's assignments say the repair
	// waits, so its state is unknown and the last checklist stays.
	quiet := worker(server, teamSilentBound)
	assert.Equal(t, "unknown", quiet.State)
	require.NotNil(t, quiet.Progress)
	assert.Equal(t, "Updating the dependencies", quiet.Progress.Headline)
	assert.Len(t, quiet.Progress.Steps, 2)

	// A restart the observer never saw still retires it: the terminal runs
	// another program now.
	restarted := unreported(43)
	observe(server, hc.Missed{Terminals: []hc.Terminal{restarted}})
	assert.Nil(t, worker(server, teamSilentBound).Progress, "the new program did none of that work")

	// A project server restart keeps the running program's checklist.
	report(server)
	reopened := reopenTeamServer(t, server)
	follow(reopened)
	observe(reopened, hc.Snapshot{Terminals: []hc.Terminal{restarted}})
	kept := worker(reopened, teamSilentBound)
	assert.Equal(t, "unknown", kept.State)
	require.NotNil(t, kept.Progress, "the program that reported is still running")
	assert.Equal(t, "repairing", kept.Progress.Stage)

	// Its own Chorus watch in the foreground shows the worker idle, and ends
	// that turn for good: not after it wakes, nor after a server restart.
	parked := &hc.Foreground{Argv: []string{"/bin/chorus", "watch", handle}}
	observe(reopened, hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{Foreground: parked}})
	waiting := worker(reopened, teamSilentBound)
	assert.Equal(t, "waiting", waiting.State)
	assert.Nil(t, waiting.Progress)
	observe(reopened, hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{}})
	assert.Nil(t, worker(reopened, teamSilentBound).Progress, "the next turn starts without it")
	again := reopenTeamServer(t, reopened)
	follow(again)
	observe(again, hc.Snapshot{Terminals: []hc.Terminal{restarted}})
	assert.Nil(t, worker(again, teamSilentBound).Progress, "Highbay already saw that turn end")
	assert.Nil(t, history(again), "an ended turn's report is no running role's history")

	// A report that arrives before Highbay applies the wake belongs to the
	// next turn. The wait it outran retires nothing more, whatever update
	// comes next.
	observe(again, hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{Foreground: parked}})
	report(again)
	observe(again, hc.Event{Terminal: "t1", Change: hc.TitleChanged{Title: "repair"}})
	observe(again, hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{}})
	require.NotNil(t, worker(again, teamSilentBound).Progress, "the report came after the wait")
	observe(again, hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{Foreground: parked}})
	observe(again, hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{}})
	assert.Nil(t, worker(again, teamSilentBound).Progress, "the next wait ended that report's turn")
	// When Highbay misses the program waking and waiting again, the snapshot
	// that shows it waiting ends the turn reported in between.
	observe(again, hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{Foreground: parked}})
	report(again)
	waitingAgain := restarted
	waitingAgain.Foreground = parked
	observe(again, hc.Missed{Terminals: []hc.Terminal{waitingAgain}})
	observe(again, hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{}})
	assert.Nil(t, worker(again, teamSilentBound).Progress, "the program waited after it reported")

	// Highbay's own start of the handle replaces the program. The stopped
	// role keeps the report as its last one.
	report(again)
	require.NotNil(t, worker(again, teamSilentBound).Progress)
	require.NoError(t, again.forgetPreviousProgram(teamRole{Role: repairRole, Handle: handle}))
	assert.Nil(t, worker(again, teamSilentBound).Progress)
	assert.Nil(t, history(again), "the new program shows no earlier report")
	_, roles := again.currentTeam()
	at := slices.IndexFunc(roles, func(role teamRole) bool { return role.Handle == handle })
	require.NotNil(t, roles[at].LastReport)
	assert.Equal(t, "Updating the dependencies", roles[at].LastReport.Headline)

	// A report Highbay accepts while it cannot see the terminals names no
	// program. It is dated history, during the outage and after it, and never
	// the live checklist; the next report is live again.
	again.team.observed.terminalsLost()
	report(again)
	assert.Nil(t, worker(again, teamSilentBound).Progress)
	require.NotNil(t, history(again), "Highbay shows the report it accepted")
	observe(again, hc.Snapshot{Terminals: []hc.Terminal{restarted}})
	assert.Nil(t, worker(again, teamSilentBound).Progress)
	require.NotNil(t, history(again))
	assert.Equal(t, "Updating the dependencies", history(again).Headline)
	report(again)
	require.NotNil(t, worker(again, teamSilentBound).Progress)
	assert.Nil(t, history(again))
	// A live checklist is dated history while Highbay cannot see the
	// terminals, and live again once it sees the same program.
	again.team.observed.terminalsLost()
	assert.Nil(t, worker(again, teamSilentBound).Progress)
	require.NotNil(t, history(again))
	observe(again, hc.Snapshot{Terminals: []hc.Terminal{restarted}})
	require.NotNil(t, worker(again, teamSilentBound).Progress)
	// Highbay's own start never hands a report it could not tie to a program
	// to the new one.
	again.team.observed.terminalsLost()
	report(again)
	require.NotNil(t, history(again))
	require.NoError(t, again.forgetPreviousProgram(teamRole{Role: repairRole, Handle: handle}))
	assert.Nil(t, history(again), "the new program shows no earlier report")
	observe(again, hc.Snapshot{Terminals: []hc.Terminal{restarted}})

	// An ended program shows no live checklist.
	report(again)
	observe(again, hc.Event{Terminal: "t1", Change: hc.Finished{}})
	ended := worker(again, teamSilentBound)
	assert.Equal(t, "ended", ended.State)
	assert.Nil(t, ended.Progress)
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

// TestLostProgramCannotStayWorking follows the kept terminal's loss before
// Herdr replaces the program. The old working report cannot hide a crash.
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
	assert.Equal(t, "error", state.State)
	assert.Nil(t, state.ObservedActivity)
}
