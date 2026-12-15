// These tests distinguish observed work from a registered agent waiting.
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
	setObservedRoleProgress(t, &observation, builder.Role, builder.Handle, &genhighbay.TeamRoleProgress{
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
// terminal never reports a status. Between reports it keeps its own handle's
// last checklist without claiming work or a wait, until an event shows that
// the reported work ended.
func TestUnreportedTerminalKeepsLastChecklist(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	repair := teamRole{Role: string(controlplane.CallerTestRepair), Handle: "test-repair-1"}
	unreported := func(address, handle string) hc.Terminal {
		return hc.Terminal{
			Address: address, State: hc.StateLive, PID: 42,
			CreatedMS: uint64(now.Add(-2 * teamSilentBound).UnixMilli()),
			Labels:    map[string]string{labelRole: repair.Role, "chorus.handle": handle},
		}
	}
	terminal := unreported("t1", repair.Handle)
	var observation teamObservation
	observation.replaceTerminals([]hc.Terminal{terminal})
	observation.assignmentsRead(controlplane.TeamAssignments{}, true)
	observation.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
		{Handle: repair.Handle, WatchingOnThisServer: true},
	}}, true)
	report := func() {
		setObservedRoleProgress(t, &observation, repair.Role, repair.Handle, &genhighbay.TeamRoleProgress{
			Headline: "Updating the dependencies", UpdatedAt: now.Format(time.RFC3339),
			Steps: []*genhighbay.ProgressStep{
				{Title: "Read the assignment", Status: "done"},
				{Title: "Reproduce the failure", Status: "in_progress"},
			},
		}, nil)
	}
	report()
	assert.Equal(t, "working", observation.roleState(now, repair, "").State, "a new report is work evidence")

	// Neither a background watch nor the build's assignments say the repair
	// waits, so its state is unknown and the last checklist stays.
	now = now.Add(teamSilentBound)
	quiet := observation.roleState(now, repair, "")
	assert.Equal(t, "unknown", quiet.State)
	require.NotNil(t, quiet.Progress)
	assert.Equal(t, "Updating the dependencies", quiet.Progress.Headline)
	assert.Len(t, quiet.Progress.Steps, 2)

	// Another registration for the same role never shows this checklist.
	other := teamRole{Role: repair.Role, Handle: "test-repair-2"}
	observation.replaceTerminals([]hc.Terminal{terminal, unreported("t2", other.Handle)})
	assert.Nil(t, observation.roleState(now, other, "").Progress)
	assert.NotNil(t, observation.roleState(now, repair, "").Progress)
	// Nor does another registration's restart or idle retire it.
	observation.applyTerminals(hc.Event{Terminal: "t2", Change: hc.Restarted{Terminal: unreported("t2", other.Handle)}}, "p")
	observation.applyTerminals(hc.Event{Terminal: "t2", Change: hc.StatusChanged{
		Reported: true, Status: &hc.Status{State: "idle"},
	}}, "p")
	assert.NotNil(t, observation.roleState(now, repair, "").Progress)

	// Its own Chorus watch in the foreground shows the worker idle.
	observation.applyTerminals(hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{
		Foreground: &hc.Foreground{Argv: []string{"/bin/chorus", "watch", repair.Handle}},
	}}, "p")
	parked := observation.roleState(now, repair, "")
	assert.Equal(t, "waiting", parked.State)
	assert.Nil(t, parked.Progress)
	observation.applyTerminals(hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{}}, "p")
	assert.Nil(t, observation.roleState(now, repair, "").Progress, "the idle worker's next turn starts without it")

	// A program restarted in the same terminal did none of the reported work.
	report()
	observation.applyTerminals(hc.Event{Terminal: "t1", Change: hc.Restarted{Terminal: terminal}}, "p")
	assert.Nil(t, observation.roleState(now, repair, "").Progress)

	// Highbay's own start of the same handle replaces the program as well.
	report()
	observation.clearWorkerActivity(repair)
	assert.Nil(t, observation.roleState(now, repair, "").Progress)

	// A reported idle retires it, and an ended program shows no live checklist.
	report()
	observation.applyTerminals(hc.Event{Terminal: "t1", Change: hc.StatusChanged{
		Reported: true, Status: &hc.Status{State: "idle"},
	}}, "p")
	assert.Nil(t, observation.roleState(now, repair, "").Progress)
	report()
	observation.applyTerminals(hc.Event{Terminal: "t1", Change: hc.Finished{}}, "p")
	ended := observation.roleState(now, repair, "")
	assert.Equal(t, "ended", ended.State)
	assert.Nil(t, ended.Progress)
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
