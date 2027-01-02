// These tests exercise the service responsible for waking the Architect.
package project

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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

	_, err = cp.SubmitBrief(ctx, &genhighbay.SubmitBriefPayload{
		SubmissionKey: "c2160ba1-a466-44f5-8b72-77fbbb20e5ab",
		Brief:         "Show stock changes on the order timeline.", Attachments: []*genhighbay.TeamMessageAttachment{},
	})
	require.NoError(t, err)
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
			finish(terminal.Address, false)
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
			refused("", true)
			stopped, _, _, work := observed.observeRole(now, role, "")
			assert.Equal(t, test.idleState, stopped.State)
			assert.EqualValues(t, "stopped", stopped.Availability)
			assert.True(t, work.Observation.LaunchFailed)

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
			accepted("t2", false)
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
		retry    bool
		starts   int
	}{
		{name: "managed Architect starts when missing", starts: 1},
		{name: "a cold retry delivers in the first instruction", retry: true, starts: 1},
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

			require.NoError(t, server.WakeArchitect(userContext(server.state), controlplane.ArchitectNotice{
				Task:          controlplane.ArchitectTask{Kind: controlplane.ArchitectBrief, ChangeID: "change-1"},
				FreshDelivery: test.retry,
			}))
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

// TestWakeArchitectDuringRecovery keeps the old pane and posts the saved
// request. The old first instruction belongs to the process Core lost.
func TestWakeArchitectDuringRecovery(t *testing.T) {
	server, fakes := teamServer(t)
	user := userContext(server.state)
	notice := controlplane.ArchitectNotice{
		Task: controlplane.ArchitectTask{Kind: controlplane.ArchitectBrief, ChangeID: "change-1"},
	}
	require.NoError(t, server.WakeArchitect(user, notice))
	require.Len(t, fakes.core.runs, 1)
	terminal, found := fakes.core.record(fakes.core.runs[0].address)
	require.True(t, found)
	terminal.PID, terminal.Reason = 0, "holder_lost"
	fakes.core.add(terminal)

	require.NoError(t, server.WakeArchitect(user, notice))
	assert.Len(t, fakes.core.runs, 1)
	assert.Empty(t, fakes.core.labels)
	posts := fakes.chorus.posted()
	require.Len(t, posts, 1)
	assert.Contains(t, posts[0].Text, "Call get_brief for change `change-1`.")
}

// TestWakeArchitectAfterFirstTurn proves a delayed initial wake recognizes
// the launch during its first turn, and later tasks can reach that terminal.
func TestWakeArchitectAfterFirstTurn(t *testing.T) {
	server, fakes := teamServer(t)
	ctx := userContext(server.state)
	first := controlplane.ArchitectTask{Kind: controlplane.ArchitectBrief, ChangeID: "change-1"}
	require.NoError(t, server.WakeArchitect(ctx, controlplane.ArchitectNotice{Task: first}))
	require.Len(t, fakes.core.runs, 1)
	terminal, found := fakes.core.record("t1")
	require.True(t, found)
	terminal.Status, terminal.Reported = &hc.Status{State: "working"}, true
	fakes.core.add(terminal)
	observeCore(t, server, fakes)
	require.NoError(t, server.WakeArchitect(ctx, controlplane.ArchitectNotice{Task: first}))
	assert.Empty(t, fakes.chorus.posted(), "the running first turn already carries the launch task")

	ready := first
	ready.Kind = controlplane.ArchitectBriefReady
	require.NoError(t, server.WakeArchitect(ctx, controlplane.ArchitectNotice{Task: ready}))
	terminal.Turn, terminal.Status = 1, &hc.Status{State: "done"}
	fakes.core.add(terminal)
	observeCore(t, server, fakes)
	require.NoError(t, server.WakeArchitect(ctx, controlplane.ArchitectNotice{Task: first}))
	posts := fakes.chorus.posted()
	require.Len(t, posts, 2)
	assert.Contains(t, posts[0].Text, "The repository checks for change `change-1` passed.")
	assert.Contains(t, posts[1].Text, "Call get_brief for change `change-1`.")
	assert.Len(t, fakes.core.runs, 1, "both tasks reach the existing terminal")

	// A Design update that returned to the queue is a new task. A launch that
	// carried an earlier delivery of it, or a delivery whose saved return a
	// rollback cleared, cannot stand in for the return; a launch carrying the
	// return covers exactly that return. A launch carrying the person's
	// correction covers that correction, not a later one on the same request.
	// A readiness launch covers no notice, since a request can owe readiness
	// again during that first turn.
	initial := controlplane.ArchitectTask{Kind: controlplane.ArchitectDesignUpdate, ChangeID: "change-2", UpdateID: "update-1"}
	returned, again := initial, initial
	returned.ReturnID, again.ReturnID = "return-1", "return-2"
	correction := controlplane.ArchitectTask{
		Kind: controlplane.ArchitectBriefCorrection, ChangeID: "change-3", CorrectionID: "correction-1",
	}
	replacement := correction
	replacement.CorrectionID = "correction-2"
	for _, test := range []struct {
		launch          controlplane.ArchitectTask
		label           string
		carried, posted []controlplane.ArchitectTask
	}{
		{
			launch: initial, label: "design-update:change-2:update-1",
			carried: []controlplane.ArchitectTask{initial}, posted: []controlplane.ArchitectTask{returned},
		},
		{
			launch: returned, label: "design-update:change-2:update-1:return-1",
			carried: []controlplane.ArchitectTask{returned}, posted: []controlplane.ArchitectTask{initial, again},
		},
		{
			launch: correction, label: "brief-correction:change-3:correction-1",
			carried: []controlplane.ArchitectTask{correction}, posted: []controlplane.ArchitectTask{replacement},
		},
		{launch: ready, label: "brief-ready:change-1", posted: []controlplane.ArchitectTask{ready}},
	} {
		server, fakes := teamServer(t)
		ctx := userContext(server.state)
		require.NoError(t, server.WakeArchitect(ctx, controlplane.ArchitectNotice{Task: test.launch}))
		require.Len(t, fakes.core.runs, 1)
		assert.Equal(t, test.label, fakes.core.runs[0].Labels[labelLaunchTask])
		terminal, found := fakes.core.record("t1")
		require.True(t, found)
		terminal.Status, terminal.Reported = &hc.Status{State: "working"}, true
		fakes.core.add(terminal)
		observeCore(t, server, fakes)
		for _, task := range test.carried {
			require.NoError(t, server.WakeArchitect(ctx, controlplane.ArchitectNotice{Task: task}))
		}
		assert.Empty(t, fakes.chorus.posted(), test.label)
		for _, task := range test.posted {
			require.NoError(t, server.WakeArchitect(ctx, controlplane.ArchitectNotice{Task: task}))
		}
		assert.Len(t, fakes.chorus.posted(), len(test.posted), test.label)
		assert.Len(t, fakes.core.runs, 1, test.label)
	}
}

// TestLaunchLabelsRejectOtherForms reads a Design update or correction label
// String could not have written as no task, so it matches no notice. Both
// kinds share the field checks; only a Design update has a third field.
func TestLaunchLabelsRejectOtherForms(t *testing.T) {
	t.Parallel()
	for _, label := range []string{
		"design-update:change-1",
		"design-update::update-1",
		"design-update:change-1:update-1:",
		"design-update:change-1::return-1",
		"design-update:change-1:update-1:return-1:more",
		"brief-correction:change-1:correction-1:return-1",
	} {
		assert.Equal(t, launchTaskKey{}, parseLaunchTaskKey(label), label)
	}
}

// TestRetryArchitectDuringFirstTurn follows an undelivered notice through
// the saved request, a replacement's first task, and the owner's Send/Retry.
func TestRetryArchitectDuringFirstTurn(t *testing.T) {
	for _, test := range []struct {
		name     string
		strategy genhighbay.RepositoryStrategy
		notice   string
	}{
		{name: "send an existing project brief", notice: "Call get_brief"},
		{name: "retry a repository brief", strategy: "adopt_with_request", notice: "Call get_brief"},
		{name: "retry a repository migration", strategy: "migrate_first", notice: "call begin_migration_change"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			t.Cleanup(func() { require.NoError(t, server.Close()) })
			state := server.state
			workspace := state.Record.Directory
			opts := controlplane.Options{WorkspaceDir: workspace}
			var commit genhighbay.RepositoryCommit
			if test.strategy != "" {
				resetTestGit(t, workspace, "init", "--quiet", "--initial-branch=main")
				require.NoError(t, os.WriteFile(filepath.Join(workspace, "go.mod"),
					[]byte("module example.com/service\n\ngo 1.27\n"), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(workspace, "main.go"),
					[]byte("package main\nfunc main() {}\n"), 0o600))
				resetTestGit(t, workspace, "add", "--", "go.mod", "main.go")
				resetTestGit(t, workspace, "commit", "--quiet", "-m", "Existing Go service")
				commit = genhighbay.RepositoryCommit(resetTestGit(t, workspace, "rev-parse", "HEAD"))
				opts.ObserveWorkspace = controlplane.ObserveLocalWorkspace
				opts.CheckTimeout = 15 * time.Second
				opts.CheckHelper = func() *exec.Cmd {
					return exec.Command("/bin/sh", "-c", `
IFS= read -r spec
case "$spec" in
    *'"tool":"run_baseline_check"'*) printf '%s\n' '{"baseline":{"state":"passed","message":"Baseline tests passed."}}' ;;
    *'"tool":"check_module_floors"'*) printf '%s\n' '{"module_floors":{"state":"passed"}}' ;;
    *) exit 1 ;;
esac`)
				}
			}
			opts.CardsDir = state.CardsDir()
			opts.Team = &controlplane.TeamBinding{Owner: state.Record.Owner, Service: server}
			cp, err := newControlPlaneFixture(opts)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, cp.Close()) })
			server.BindArchitectTaskReader(cp.NextArchitectTask)

			owner := userContext(state)
			start := &genhighbay.StartTeamRolePayload{Role: "guide"}
			require.NoError(t, server.StartRole(owner, start))
			fakes.chorus.interceptPosts(func(_ context.Context, post *genchorus.PostMessagePayload) error {
				if strings.Contains(post.Text, test.notice) {
					return errors.New("Chorus could not store the notice")
				}
				return nil
			})
			const key = "ed29bde1-6540-4e91-b861-ba7ce8a623ba"
			const brief = "Add a health page."
			var saved *genhighbay.SubmittedBrief
			if test.strategy == "" {
				saved, err = cp.SubmitBrief(owner, &genhighbay.SubmitBriefPayload{SubmissionKey: key, Brief: brief})
			} else {
				saved, err = cp.StartRepositoryBrief(owner, &genhighbay.StartRepositoryBriefPayload{
					Progress:      "start",
					SubmissionKey: key, Brief: brief, Commit: commit, Strategy: &test.strategy,
					Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
				})
			}
			require.NoError(t, err)
			read := &genhighbay.ReadSubmittedBriefPayload{ChangeID: saved.ChangeID}
			if test.strategy != "" {
				require.EventuallyWithT(t, func(collect *assert.CollectT) {
					fresh, err := cp.ReadSubmittedBrief(owner, read)
					if assert.NoError(collect, err) {
						assert.Equal(collect, &genhighbay.BriefActions{Notice: "retry"}, fresh.Actions)
					}
				}, 5*time.Second, 20*time.Millisecond)
			}
			require.Empty(t, fakes.chorus.posted())
			fakes.chorus.interceptPosts(nil)

			terminal, found := fakes.core.record("t1")
			require.True(t, found)
			terminal.State, terminal.ExitCode = hc.StateFinished, new(int32(2))
			fakes.core.add(terminal)
			require.NoError(t, server.StartRole(owner, start))
			require.Len(t, fakes.core.runs, 2)
			replacement, found := fakes.core.record("t2")
			require.True(t, found)
			require.Zero(t, replacement.Turn)
			require.Contains(t, replacement.Argv[len(replacement.Argv)-1], test.notice)
			require.Empty(t, fakes.chorus.posted())

			require.NoError(t, cp.SendBriefToArchitect(owner, &genhighbay.SendBriefToArchitectPayload{ChangeID: saved.ChangeID}))
			posts := fakes.chorus.posted()
			require.Len(t, posts, 1, "the running replacement must receive the owner's explicit notice")
			assert.Contains(t, posts[0].Text, test.notice)
			assert.Len(t, fakes.core.runs, 2, "the explicit notice reaches the running replacement")
		})
	}
}

// TestReplaceArchitectRecoversUnopenedBrief proves the replacement receives
// the previously launched request only while it remains unopened.
func TestReplaceArchitectRecoversUnopenedBrief(t *testing.T) {
	server, fakes := teamServer(t)
	ctx := userContext(server.state)
	task := controlplane.ArchitectTask{Kind: controlplane.ArchitectBrief, ChangeID: "change-1"}
	server.BindArchitectTaskReader(func(context.Context) (controlplane.ArchitectTask, error) { return task, nil })
	require.NoError(t, server.WakeArchitect(ctx, controlplane.ArchitectNotice{Task: task}))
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
	require.NoError(t, server.WakeArchitect(ctx, controlplane.ArchitectNotice{Task: task}))
	assert.Empty(t, fakes.chorus.posted(), "the replacement already carries this exact brief")

	task = controlplane.ArchitectTask{}
	end("t2")
	require.NoError(t, server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}))
	require.Len(t, fakes.core.runs, 3)
	replacement = fakes.core.runs[2].Argv[len(fakes.core.runs[2].Argv)-1]
	assert.NotContains(t, replacement, "change-1", "an opened request is no longer a startup task")
	assert.Empty(t, fakes.chorus.posted())
}

// TestReplaceArchitectRecoversOtherSavedTasks follows saved work through a
// terminal stop. The replacement carries the task during its first turn;
// a later explicit wake posts to that terminal.
func TestReplaceArchitectRecoversOtherSavedTasks(t *testing.T) {
	for _, test := range []struct {
		name string
		task controlplane.ArchitectTask
		want string
	}{
		{
			name: "design update",
			task: controlplane.ArchitectTask{
				Kind: controlplane.ArchitectDesignUpdate, ChangeID: "change-update", UpdateID: "update-1",
			},
			want: "Call take_design_update for change `change-update`.",
		},
		{
			name: "repository migration",
			task: controlplane.ArchitectTask{
				Kind: controlplane.ArchitectMigration, ChangeID: "feature", StartingCommit: genhighbay.RepositoryCommit(strings.Repeat("a", 40)),
			},
			want: "call begin_migration_change",
		},
		{
			name: "drawing review refresh",
			task: controlplane.ArchitectTask{
				Kind: controlplane.ArchitectDrawingRefresh, ChangeID: "feature",
				StartingCommit: genhighbay.RepositoryCommit(strings.Repeat("b", 40)),
			},
			want: "after its drawing review. Call get_brief and follow its next_action.",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			ctx := userContext(server.state)
			server.BindArchitectTaskReader(func(context.Context) (controlplane.ArchitectTask, error) { return test.task, nil })
			notice := controlplane.ArchitectNotice{Task: test.task}
			require.NoError(t, server.WakeArchitect(ctx, notice))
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
			require.NoError(t, server.WakeArchitect(ctx, notice))
			assert.Empty(t, fakes.chorus.posted(), "the replacement already carries that exact task")

			// A wake after the replacement's first turn, such as the owner's
			// retry or a Design update reminder, is a new notice.
			terminal, exists = fakes.core.record("t2")
			require.True(t, exists)
			terminal.Turn, terminal.Status, terminal.Reported = 1, &hc.Status{State: "done"}, true
			fakes.core.add(terminal)
			observeCore(t, server, fakes)
			require.NoError(t, server.WakeArchitect(ctx, notice))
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
	_, err := server.wakeArchitect(userContext(server.state), controlplane.ArchitectNotice{
		Task: controlplane.ArchitectTask{Kind: controlplane.ArchitectDesignUpdate, ChangeID: "change-update", UpdateID: "update-1"},
	})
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
		launch, notice := architectLaunchTask(task)
		keys[launch.key.String()] = struct{}{}
		assert.Equal(t, launchTaskKey(task), launch.key)
		assert.Contains(t, notice, "Call get_brief", task.Kind)
		assert.Contains(t, notice, "`change-1`", task.Kind)
	}
	assert.Len(t, keys, len(tasks))
}
