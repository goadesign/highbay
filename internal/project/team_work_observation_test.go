// These tests distinguish observed work from a registered agent waiting.
package project

import (
	"maps"
	"testing"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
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
			name: "MCP operation still running", foreground: &hc.Foreground{PID: 47, Argv: []string{"chorus", "watch"}},
			pending: true, want: "working",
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

// TestBackgroundWatcherOnlyReadsWaiting checks that a terminal whose only
// running job is its own background Chorus watcher reads waiting, while a
// real background job in the same tree keeps it working. The process trees
// are the shapes sampled live from Claude, Codex and Cursor terminals:
// MCP stdio helpers are direct children started with the client, the
// watcher sits under a shell (Claude, Cursor) or directly (Codex, whose
// one-command shells exec into the command), and real work runs under a
// shell or as a later direct child.
func TestBackgroundWatcherOnlyReadsWaiting(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	guide := teamRole{Role: "guide", Handle: "architect"}
	proc := func(ppid, age int, args string) ProcessInfo {
		return ProcessInfo{PPID: ppid, AgeSeconds: age, Args: args}
	}
	onlyWatcher := map[int]ProcessInfo{
		100: proc(1, 3600, "claude --dangerously-skip-permissions"),
		101: proc(100, 3599, "/Users/x/bin/highbay stdio"),
		102: proc(100, 3599, "/Users/x/bin/surla stdio"),
		103: proc(100, 3000, "/bin/zsh -c chorus watch architect -wait 24h"),
		104: proc(103, 3000, "chorus watch architect -wait 24h"),
	}
	withBackgroundTest := maps.Clone(onlyWatcher)
	withBackgroundTest[105] = proc(100, 200, "/bin/zsh -c go test ./...")
	withBackgroundTest[106] = proc(105, 200, "go test ./...")
	withBackgroundTest[107] = proc(106, 199, "/usr/local/go/pkg/tool/compile")
	codexDirectChildren := map[int]ProcessInfo{
		100: proc(1, 3600, "codex --dangerously-bypass-approvals-and-sandbox"),
		101: proc(100, 3599, "/Users/x/bin/highbay stdio"),
		102: proc(100, 3000, "chorus watch architect -wait 24h"),
		103: proc(100, 100, "go test -count=1 ./..."),
	}
	shellProgram := map[int]ProcessInfo{
		100: proc(1, 3600, "/bin/zsh -l"),
		101: proc(100, 3600, "claude --dangerously-skip-permissions"),
		102: proc(101, 3599, "/Users/x/bin/highbay stdio"),
		103: proc(101, 3000, "/bin/zsh -c chorus watch architect -wait 24h"),
		104: proc(103, 3000, "chorus watch architect -wait 24h"),
	}
	otherHandle := maps.Clone(onlyWatcher)
	otherHandle[104] = proc(103, 3000, "chorus watch builder-1 -wait 24h")

	for _, test := range []struct {
		name      string
		terminal  hc.Terminal
		processes map[int]ProcessInfo
		known     bool
		statusAge time.Duration
		recentReq bool
		pending   bool
		want      string
	}{
		{
			name:      "only watcher under a shell",
			terminal:  hc.Terminal{PID: 100, Foreground: &hc.Foreground{PID: 100, Argv: []string{"claude"}}},
			processes: onlyWatcher,
			known:     true,
			statusAge: 2 * teamSilentBound,
			want:      "waiting",
		},
		{
			name:      "watcher plus a background test run",
			terminal:  hc.Terminal{PID: 100, Foreground: &hc.Foreground{PID: 100, Argv: []string{"claude"}}},
			processes: withBackgroundTest,
			known:     true,
			statusAge: 2 * teamSilentBound,
			want:      "working",
		},
		{
			name:      "direct watcher plus a later direct command",
			terminal:  hc.Terminal{PID: 100, Foreground: &hc.Foreground{PID: 100, Argv: []string{"codex"}}},
			processes: codexDirectChildren,
			known:     true,
			statusAge: 2 * teamSilentBound,
			want:      "working",
		},
		{
			name:      "fresh status still working",
			terminal:  hc.Terminal{PID: 100, Foreground: &hc.Foreground{PID: 100, Argv: []string{"claude"}}},
			processes: onlyWatcher,
			known:     true,
			statusAge: 10 * time.Second,
			want:      "working",
		},
		{
			name:      "recent Highbay request still working",
			terminal:  hc.Terminal{PID: 100, Foreground: &hc.Foreground{PID: 100, Argv: []string{"claude"}}},
			processes: onlyWatcher,
			known:     true,
			statusAge: 2 * teamSilentBound,
			recentReq: true,
			want:      "working",
		},
		{
			name:      "unknown snapshot keeps foreground rule",
			terminal:  hc.Terminal{PID: 100, Foreground: &hc.Foreground{PID: 100, Argv: []string{"claude"}}},
			known:     false,
			statusAge: 2 * teamSilentBound,
			want:      "working",
		},
		{
			name:      "shell program with client below it",
			terminal:  hc.Terminal{PID: 100, Foreground: &hc.Foreground{PID: 101, Argv: []string{"claude"}}},
			processes: shellProgram,
			known:     true,
			statusAge: 2 * teamSilentBound,
			want:      "waiting",
		},
		{
			name:      "watcher for another handle",
			terminal:  hc.Terminal{PID: 100, Foreground: &hc.Foreground{PID: 100, Argv: []string{"claude"}}},
			processes: otherHandle,
			known:     true,
			statusAge: 2 * teamSilentBound,
			want:      "working",
		},
		{
			name:      "pending step still working",
			terminal:  hc.Terminal{PID: 100, Foreground: &hc.Foreground{PID: 100, Argv: []string{"claude"}}},
			processes: onlyWatcher,
			known:     true,
			statusAge: 2 * teamSilentBound,
			pending:   true,
			want:      "working",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var observation teamObservation
			terminal := test.terminal
			terminal.Address = "t1"
			terminal.State = hc.StateLive
			terminal.Reported = true
			terminal.Status = &hc.Status{State: "working", Msg: "1 shell still running"}
			terminal.StatusMS = uint64(now.Add(-test.statusAge).UnixMilli())
			terminal.Labels = map[string]string{labelRole: guide.Role, "chorus.handle": guide.Handle}
			observation.replaceTerminals([]hc.Terminal{terminal})
			observation.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
				{Handle: guide.Handle, WatchingOnThisServer: true},
			}}, true)
			observation.processesRead(test.processes, test.known)
			finish := observation.recordRoleActivity(func() time.Time { return now }, guide.Role, guide.Handle, "", "Reviewing the request", nil)
			if !test.pending {
				finish(true, "", "")
			}
			if test.recentReq {
				observation.beginRoleRequest(guide, now.Add(-20*time.Second))
				observation.finishRoleRequest(guide.Handle, now.Add(-10*time.Second))
			}
			state := observation.roleState(now, guide, "/bin/zsh")
			assert.Equal(t, test.want, state.State)
			if test.want == "waiting" {
				assert.Nil(t, state.Activity)
				assert.Nil(t, state.ObservedActivity)
			}
		})
	}
}

// TestWatcherWaitFlipIsQuiet checks that a background test starting under a
// waiting agent flips the role back to working with no post, no notice, and
// no change to any other role: the state word is the only visible change.
func TestWatcherWaitFlipIsQuiet(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	guide := teamRole{Role: "guide", Handle: "architect"}
	skeptic := teamRole{Role: "skeptic", Handle: "skeptic-1"}
	proc := func(ppid, age int, args string) ProcessInfo {
		return ProcessInfo{PPID: ppid, AgeSeconds: age, Args: args}
	}
	onlyWatcher := map[int]ProcessInfo{
		100: proc(1, 3600, "claude --dangerously-skip-permissions"),
		103: proc(100, 3000, "/bin/zsh -c chorus watch architect -wait 24h"),
		104: proc(103, 3000, "chorus watch architect -wait 24h"),
	}
	withTest := maps.Clone(onlyWatcher)
	withTest[105] = proc(100, 10, "/bin/zsh -c go test ./...")
	withTest[106] = proc(105, 10, "go test ./...")
	var observation teamObservation
	terminal := hc.Terminal{
		Address: "t1", State: hc.StateLive, PID: 100, Reported: true,
		Status:     &hc.Status{State: "working", Msg: "1 shell still running"},
		StatusMS:   uint64(now.Add(-2 * teamSilentBound).UnixMilli()),
		Foreground: &hc.Foreground{PID: 100, Argv: []string{"claude"}},
		Labels:     map[string]string{labelRole: guide.Role, "chorus.handle": guide.Handle},
	}
	observation.replaceTerminals([]hc.Terminal{terminal})
	observation.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
		{Handle: guide.Handle, WatchingOnThisServer: true},
	}}, true)
	observation.processesRead(onlyWatcher, true)
	before := observation.roleState(now, guide, "/bin/zsh")
	assert.Equal(t, "waiting", before.State)
	skepticBefore := observation.roleState(now, skeptic, "/bin/zsh")
	observation.processesRead(withTest, true)
	after := observation.roleState(now, guide, "/bin/zsh")
	assert.Equal(t, "working", after.State)
	assert.Equal(t, before.Assignment, after.Assignment)
	assert.Equal(t, before.HasTerminal, after.HasTerminal)
	assert.Equal(t, skepticBefore.State, observation.roleState(now, skeptic, "/bin/zsh").State)
	assert.Empty(t, observation.notices, "the flip posts nothing and records no notice")
}

// TestUnreportedTerminalUsesWorkEvidence checks a client that never sends
// status: presence is reachability, and accepted work prevents a false block.
func TestUnreportedTerminalUsesWorkEvidence(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	builder := teamRole{Role: "builder", Handle: "builder-1"}
	terminal := hc.Terminal{
		Address: "t1", State: hc.StateLive, PID: 42,
		CreatedMS: uint64(now.Add(-2 * teamSilentBound).UnixMilli()),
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
	assert.Equal(t, "silent", observation.roleState(now, builder, "").Attention, "presence alone is not work")

	clock := func() time.Time { return now }
	finish := observation.recordRoleActivity(clock, builder.Role, builder.Handle, "", "Checking the code", nil)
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
	assert.Equal(t, "waiting", observation.roleState(now, builder, "").State)
	setObservedRoleProgress(t, &observation, builder.Role, builder.Handle, &genhighbay.TeamRoleProgress{
		Headline: "Checking the request", UpdatedAt: now.Format(time.RFC3339),
	}, &work)
	assert.Equal(t, "working", observation.roleState(now, builder, "").State)
	now = now.Add(teamSilentBound)
	observation.assignmentsRead(controlplane.TeamAssignments{}, true)
	assert.Equal(t, "waiting", observation.roleState(now, builder, "").State)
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
