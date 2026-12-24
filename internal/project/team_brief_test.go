// These tests exercise the service responsible for waking the Architect.
package project

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestArchitectFirstAssignedTurn follows a manually started Architect through
// delivery of a saved brief, terminal events, and real MCP request admission.
func TestArchitectFirstAssignedTurn(t *testing.T) {
	server, fakes := teamServer(t)
	ctx := userContext(server.state)
	require.NoError(t, server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}))
	observeCore(t, server, fakes)
	finishTurn := func(turn uint64, state string) {
		terminal, known := fakes.core.record("t1")
		require.True(t, known)
		terminal.Turn = max(terminal.Turn, turn)
		terminal.Status, terminal.Reported = &hc.Status{State: state}, true
		fakes.core.change(terminal, hc.StatusChanged{Status: terminal.Status, Reported: true})
		fakes.core.change(terminal, hc.TurnEnded{Turn: turn, State: state})
		require.Eventually(t, func() bool {
			observed := &server.team.observed
			observed.mu.RLock()
			defer observed.mu.RUnlock()
			return observed.terminals["t1"].Turn == turn
		}, 3*time.Second, 10*time.Millisecond, "the supervisor did not observe the turn")
	}
	cp, err := newControlPlaneFixture(controlplane.Options{
		CardsDir: server.state.CardsDir(), WorkspaceDir: server.state.Record.Directory,
		Team:              &controlplane.TeamBinding{Owner: server.state.Record.Owner, Service: server},
		OperationObserver: server.BeginOperation,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cp.Close()) })
	warning := func() bool {
		workspace, err := cp.GetWorkspace(ctx)
		require.NoError(t, err)
		for _, waiting := range workspace.Waiting {
			if request, ok := waiting.Request.AsAgent(); ok && request.Kind == "first_turn_without_tools" {
				return true
			}
		}
		return false
	}
	finishTurn(1, "done")
	assert.False(t, warning(), "an idle manual start should not ask for recovery")

	handler := server.Handler(controlplane.NewHTTPHandler(cp, server.Authenticate))
	token, err := readCredential(server.state.AgentFile(roleOf(t, server, "guide").Handle))
	require.NoError(t, err)
	frame := func(body, launch string) string {
		request := httptest.NewRequest(http.MethodPost, server.state.Origin()+"/mcp", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("MCP-Protocol-Version", "2025-11-25")
		request.Header.Set("X-Highbay-Terminal", launch)
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, request)
		return reply.Body.String()
	}
	launch := "t1"
	const listChanges = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_changes","arguments":{}}}`
	assert.Contains(t, frame(listChanges, launch), `"structuredContent"`, "an unrelated tool call preceded the brief")

	require.NoError(t, server.WakeArchitect(ctx, controlplane.ArchitectTask{Kind: controlplane.ArchitectBrief, ChangeID: "change-1"}, nil))
	finishTurn(1, "done")
	finishTurn(2, "blocked")
	assert.False(t, warning(), "an old completion or a permission pause should not ask for restart")

	assert.Contains(t, frame(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"highbay://golden-path"}}`, launch), `"contents"`)
	assert.Contains(t, frame(listChanges, "t99"), `"structuredContent"`)
	finishTurn(3, "done")
	assert.True(t, warning(), "the delivered brief's first completed turn used only an MCP resource")
	assert.Contains(t, frame(listChanges, launch), `"structuredContent"`)
	assert.False(t, warning(), "a later admitted call from the same launch clears recovery")
}

// TestManagedToolCallBeforeRunReturns checks the first tool call even if
// the request arrives before Herdr returns the terminal's address.
func TestManagedToolCallBeforeRunReturns(t *testing.T) {
	role := teamRole{Role: "builder", Handle: "builder"}
	terminal := observedTerminal{
		Terminal: hc.Terminal{Address: "t2"}, completedTurn: 1,
	}
	for _, test := range []struct {
		name    string
		caller  string
		warning bool
	}{
		{name: "the newly launched terminal used Highbay", caller: "t2"},
		{name: "a superseded terminal used Highbay", caller: "t1", warning: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var observed teamObservation
			finish := observed.beginManagedLaunch(role, true)
			observed.managedToolAdmitted(role.Handle, test.caller)
			finish(terminal.Address)
			assert.Equal(t, test.warning, observed.needsManagedToolRecovery(role, terminal))
		})
	}
}

// TestObserveArchitectDuringManagedLaunch follows the launch before the
// terminal is known, including a replacement whose prior terminal remains.
func TestObserveArchitectDuringManagedLaunch(t *testing.T) {
	role := teamRole{Role: "guide", Handle: "architect"}
	now := time.Now()
	for _, test := range []struct {
		name      string
		terminals map[string]observedTerminal
		idleState string
	}{
		{name: "first start", idleState: "not_started"},
		{
			name: "replacement", idleState: "ended",
			terminals: map[string]observedTerminal{
				"t1": {Terminal: hc.Terminal{
					Address: "t1", State: hc.StateFinished,
					Labels: map[string]string{labelRole: role.Role, labelManaged: "true"},
				}},
			},
		},
		{
			name: "replacement while the previous terminal is at a shell", idleState: "ended",
			terminals: map[string]observedTerminal{
				"t1": {Terminal: hc.Terminal{
					Address: "t1", State: hc.StateLive, Foreground: &hc.Foreground{Argv: []string{"sh"}},
					Labels: map[string]string{labelRole: role.Role, labelManaged: "true"},
				}},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			observed := teamObservation{terminalsKnown: true, terminals: test.terminals}
			assert.Equal(t, test.idleState, observed.roleState(now, role, "").State)

			refused := observed.beginManagedLaunch(role, true)
			starting := observed.roleState(now, role, "")
			assert.Equal(t, "starting", starting.State)
			assert.EqualValues(t, "unknown", starting.Availability)
			assert.False(t, starting.HasTerminal)
			refused("")
			stopped := observed.roleState(now, role, "")
			assert.Equal(t, test.idleState, stopped.State)
			assert.EqualValues(t, "stopped", stopped.Availability)

			accepted := observed.beginManagedLaunch(role, true)
			observed.terminals = map[string]observedTerminal{
				"t2": {Terminal: hc.Terminal{
					Address: "t2", State: hc.StateLive, Reason: "spawn_pending",
					Labels: map[string]string{labelRole: role.Role, labelManaged: "true"},
				}},
			}
			live := observed.roleState(now, role, "")
			assert.Equal(t, "starting", live.State)
			assert.EqualValues(t, "running", live.Availability)
			assert.True(t, live.HasTerminal)
			accepted("t2")
		})
	}
}

// TestWakeArchitect delivers a saved brief through the first task of a new
// Architect or one channel notice to an attached Architect.
func TestWakeArchitect(t *testing.T) {
	for _, test := range []struct {
		name     string
		attached bool
		running  bool
		starts   int
	}{
		{name: "managed Architect starts when missing", starts: 1},
		{name: "running Architect receives the notice", running: true, starts: 1},
		{name: "attached Architect receives the notice", attached: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			record, _ := server.currentTeam()
			handle := teamName("guide", record.ID)
			if test.running {
				require.NoError(t, server.StartRole(userContext(server.state), &genhighbay.StartTeamRolePayload{Role: "guide"}))
			}
			if test.attached {
				fakes.chorus.set(func(view *genchorus.SwarmView) {
					view.Agents = []*genchorus.Agent{{Handle: handle, WatchingOnThisServer: true}}
				})
				observeChorus(t, server, fakes)
			}

			require.NoError(t, server.WakeArchitect(userContext(server.state), controlplane.ArchitectTask{Kind: controlplane.ArchitectBrief, ChangeID: "change-1"}, nil))
			require.Len(t, fakes.core.runs, test.starts)
			posts := fakes.chorus.posted()
			if !test.attached && !test.running {
				firstMessage := fakes.core.runs[0].Argv[len(fakes.core.runs[0].Argv)-1]
				assert.True(t, strings.HasPrefix(firstMessage, "Open the saved request before reading any background guidance. A saved brief is ready. Call get_brief for change `change-1`."),
					"the exact brief is the first task")
				assert.Empty(t, posts, "the launch task already carries the request")

				return
			}
			require.Len(t, posts, 1)
			assert.Equal(t, "service", posts[0].Kind)
			assert.Equal(t, "#"+record.Team, posts[0].To)
			assert.Equal(t, "@"+handle+" A saved brief is ready. Call get_brief for change `change-1`.", posts[0].Text)
		})
	}
}

// TestWakeArchitectAfterFirstTurn proves a delayed initial wake recognizes
// the launch during its first turn, and later tasks can reach that terminal.
func TestWakeArchitectAfterFirstTurn(t *testing.T) {
	server, fakes := teamServer(t)
	ctx := userContext(server.state)
	first := controlplane.ArchitectTask{Kind: controlplane.ArchitectBrief, ChangeID: "change-1"}
	require.NoError(t, server.WakeArchitect(ctx, first, nil))
	require.Len(t, fakes.core.runs, 1)
	terminal, found := fakes.core.record("t1")
	require.True(t, found)
	terminal.Status, terminal.Reported = &hc.Status{State: "working"}, true
	fakes.core.add(terminal)
	observeCore(t, server, fakes)
	require.NoError(t, server.WakeArchitect(ctx, first, nil))
	assert.Empty(t, fakes.chorus.posted(), "the running first turn already carries the launch task")

	ready := first
	ready.Kind = controlplane.ArchitectBriefReady
	require.NoError(t, server.WakeArchitect(ctx, ready, nil))
	terminal.Turn, terminal.Status = 1, &hc.Status{State: "done"}
	fakes.core.add(terminal)
	observeCore(t, server, fakes)
	require.NoError(t, server.WakeArchitect(ctx, first, nil))
	posts := fakes.chorus.posted()
	require.Len(t, posts, 2)
	assert.Contains(t, posts[0].Text, "The repository checks for change `change-1` passed.")
	assert.Contains(t, posts[1].Text, "Call get_brief for change `change-1`.")
	assert.Len(t, fakes.core.runs, 1, "both tasks reach the existing terminal")
}

// TestReplaceArchitectRecoversUnopenedBrief proves the replacement receives
// the previously launched request only while it remains unopened.
func TestReplaceArchitectRecoversUnopenedBrief(t *testing.T) {
	server, fakes := teamServer(t)
	ctx := userContext(server.state)
	task := controlplane.ArchitectTask{Kind: controlplane.ArchitectBrief, ChangeID: "change-1"}
	server.BindArchitectTaskReader(func(context.Context) (controlplane.ArchitectTask, error) { return task, nil })
	require.NoError(t, server.WakeArchitect(ctx, task, nil))
	record, _ := server.currentTeam()
	guide := teamRole{Role: "guide", Handle: teamName("guide", record.ID)}

	end := func(address string) {
		terminal, exists := fakes.core.record(address)
		require.True(t, exists)
		terminal.State, terminal.ExitCode = hc.StateFinished, new(int32(2))
		fakes.core.add(terminal)
		observeCore(t, server, fakes)
	}
	end("t1")
	stopped, _, _, work := server.team.observed.observeRole(server.now(), guide, server.team.dependencies.Shell)
	assert.Equal(t, genhighbay.RoleAvailability("stopped"), stopped.Availability)
	assert.Equal(t, task, work.LaunchTask)
	require.NoError(t, server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}))
	require.Len(t, fakes.core.runs, 2)
	replacement := fakes.core.runs[1].Argv[len(fakes.core.runs[1].Argv)-1]
	assert.True(t, strings.HasPrefix(replacement, "Open the saved request before reading any background guidance. A saved brief is ready. Call get_brief for change `change-1`."))
	assert.Empty(t, fakes.chorus.posted(), "replacement recovers the saved request without another notice")

	// An initial wake delayed behind Start must recognize the same request.
	require.NoError(t, server.WakeArchitect(ctx, task, nil))
	assert.Empty(t, fakes.chorus.posted(), "the replacement already carries this exact brief")

	task = controlplane.ArchitectTask{}
	end("t2")
	require.NoError(t, server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}))
	require.Len(t, fakes.core.runs, 3)
	replacement = fakes.core.runs[2].Argv[len(fakes.core.runs[2].Argv)-1]
	assert.NotContains(t, replacement, "change-1", "an opened request is no longer a startup task")
	assert.Empty(t, fakes.chorus.posted())
}

// TestReplaceArchitectRecoversOtherSavedTasks follows a Design update and a
// migration through a terminal stop before the Architect opens the task. The
// replacement carries the task only during its first turn; a later wake posts.
func TestReplaceArchitectRecoversOtherSavedTasks(t *testing.T) {
	for _, test := range []struct {
		name string
		task controlplane.ArchitectTask
		wake func(context.Context, *Server, controlplane.ArchitectTask) error
		want string
	}{
		{
			name: "design update",
			task: controlplane.ArchitectTask{
				Kind: controlplane.ArchitectDesignUpdate, ChangeID: "change-update", UpdateID: "update-1",
			},
			wake: func(ctx context.Context, server *Server, task controlplane.ArchitectTask) error {
				_, err := server.wakeArchitect(ctx, task, nil)
				return err
			},
			want: "Call take_design_update for change `change-update`.",
		},
		{
			name: "repository migration",
			task: controlplane.ArchitectTask{
				Kind: controlplane.ArchitectMigration, ChangeID: "feature", StartingCommit: genhighbay.RepositoryCommit(strings.Repeat("a", 40)),
			},
			wake: func(ctx context.Context, server *Server, task controlplane.ArchitectTask) error {
				return server.WakeRepositoryMigration(ctx, task.ChangeID, task.StartingCommit)
			},
			want: "call begin_migration_change",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			ctx := userContext(server.state)
			server.BindArchitectTaskReader(func(context.Context) (controlplane.ArchitectTask, error) { return test.task, nil })
			require.NoError(t, test.wake(ctx, server, test.task))
			require.Len(t, fakes.core.runs, 1)
			argv := fakes.core.runs[0].Argv
			assert.Contains(t, argv[len(argv)-1], test.want)
			assert.Empty(t, fakes.chorus.posted())

			terminal, exists := fakes.core.record("t1")
			require.True(t, exists)
			terminal.State, terminal.ExitCode = hc.StateFinished, new(int32(2))
			fakes.core.add(terminal)
			observeCore(t, server, fakes)
			require.NoError(t, server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}))
			require.Len(t, fakes.core.runs, 2)
			argv = fakes.core.runs[1].Argv
			assert.Contains(t, argv[len(argv)-1], test.want)
			assert.Equal(t, fakes.core.runs[0].Labels[labelLaunchTask], fakes.core.runs[1].Labels[labelLaunchTask])
			require.NoError(t, test.wake(ctx, server, test.task))
			assert.Empty(t, fakes.chorus.posted(), "the replacement already carries that exact task")

			// A wake after the replacement's first turn, such as the owner's
			// retry or a Design update reminder, is a new notice.
			terminal, exists = fakes.core.record("t2")
			require.True(t, exists)
			terminal.Turn, terminal.Status, terminal.Reported = 1, &hc.Status{State: "done"}, true
			fakes.core.add(terminal)
			observeCore(t, server, fakes)
			require.NoError(t, test.wake(ctx, server, test.task))
			posts := fakes.chorus.posted()
			require.Len(t, posts, 1)
			assert.Contains(t, posts[0].Text, test.want)
			assert.Len(t, fakes.core.runs, 2, "the notice reaches the running replacement")
		})
	}
}

// TestArchitectLaunchNotifiesDistinctDesignUpdate keeps the update discoverable
// when a higher-priority brief is the first task of the cold launch.
func TestArchitectLaunchNotifiesDistinctDesignUpdate(t *testing.T) {
	server, fakes := teamServer(t)
	server.BindArchitectTaskReader(func(context.Context) (controlplane.ArchitectTask, error) {
		return controlplane.ArchitectTask{Kind: controlplane.ArchitectBrief, ChangeID: "change-brief"}, nil
	})
	_, err := server.wakeArchitect(userContext(server.state), controlplane.ArchitectTask{
		Kind: controlplane.ArchitectDesignUpdate, ChangeID: "change-update", UpdateID: "update-1",
	}, nil)
	require.NoError(t, err)
	require.Len(t, fakes.core.runs, 1)
	argv := fakes.core.runs[0].Argv
	assert.Contains(t, argv[len(argv)-1], "Call get_brief for change `change-brief`.")
	assert.NotContains(t, argv[len(argv)-1], "Call take_design_update")
	posts := fakes.chorus.posted()
	require.Len(t, posts, 1)
	assert.Contains(t, posts[0].Text, "Call take_design_update for change `change-update`.")
}

// TestArchitectBriefTaskKeys gives the first notice, the follow-up that checks
// passed and each correction their own launch identity, so a terminal started
// for one cannot absorb another, and tells the Architect which tool to call.
func TestArchitectBriefTaskKeys(t *testing.T) {
	t.Parallel()
	tasks := []controlplane.ArchitectTask{
		{Kind: controlplane.ArchitectBrief, ChangeID: "change-1"},
		{Kind: controlplane.ArchitectBriefReady, ChangeID: "change-1"},
		{Kind: controlplane.ArchitectBriefCorrection, ChangeID: "change-1", CorrectionID: "correction-1"},
		{Kind: controlplane.ArchitectBriefCorrection, ChangeID: "change-1", CorrectionID: "correction-2"},
	}
	keys := map[string]struct{}{}
	for _, task := range tasks {
		launch, notice := architectLaunchTask(task, nil)
		keys[launch.key.String()] = struct{}{}
		assert.Equal(t, launchTaskKey(task), launch.key)
		assert.Contains(t, notice, "Call get_brief", task.Kind)
		assert.Contains(t, notice, "`change-1`", task.Kind)
	}
	assert.Len(t, keys, len(tasks))
}
