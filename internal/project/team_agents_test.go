// These tests cover starting, stopping and interrupting the team's agents in
// herdr-core terminals, and attaching the user's own session as the guide.
package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// attachingProgram is the attach_guide program_id of a test's coding
// session. A test that starts a second program gives it another value.
const attachingProgram = "0123456789abcdef0123456789abcdef"

// TestManagedPermissionDefaults checks the settings shown by Models and the
// permission mode actually passed to a freshly managed Architect.
func TestManagedPermissionDefaults(t *testing.T) {
	for _, test := range []struct {
		name           string
		supported      bool
		savedOff       bool
		supportAppears bool
		want           bool
	}{
		{name: "unconfigured with advertised support", supported: true, want: true},
		{name: "unconfigured without support"},
		{name: "saved off", supported: true, savedOff: true},
		{name: "restart after support appears", supportAppears: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			defer func() { assert.NoError(t, server.Close()) }()
			ctx := userContext(server.state)
			reopen := func() {
				require.NoError(t, server.Close())
				state, err := Open(server.state.Dir)
				require.NoError(t, err)
				reopened, err := NewServer(state, func() {}, server.team.dependencies)
				require.NoError(t, err)
				server = reopened
				ctx = userContext(state)
			}
			option := &genhighbay.InstalledAgentOption{
				Client: "codex", Program: "/bin/codex", Title: "Codex",
				LaunchOptionsStatus: "reported", YoloSupported: test.supported,
			}
			server.team.dependencies.DiscoverAgents = func(context.Context) ([]*genhighbay.InstalledAgentOption, error) {
				return []*genhighbay.InstalledAgentOption{option}, nil
			}
			server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
				return []InstalledAgent{{Option: option}}, nil
			}
			server.team.dependencies.AgentCommand = func(
				choice *genhighbay.RoleAgentChoice, _ []string, _ string,
			) ([]string, error) {
				assert.Equal(t, test.want, choice.Yolo)
				return []string{choice.Program}, nil
			}
			if test.savedOff {
				require.NoError(t, server.SetAgentPermissions(ctx, "guide", &genhighbay.RoleAgentModel{
					Client: option.Client, Program: option.Program,
				}, false))
				reopen()
				require.Contains(t, server.state.Record.SavedChoices, "guide")
				assert.Equal(t, checksOn(), server.state.Record.SavedChoices["guide"].Permission)
			}
			choices, err := server.ListAgentOptions(ctx)
			require.NoError(t, err)
			require.Contains(t, choices.SuggestedChoices, "guide")
			assert.Equal(t, test.want, choices.SuggestedChoices["guide"].Yolo)
			require.NoError(t, server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}))
			require.Len(t, fakes.core.runs, 1)
			if !test.savedOff {
				assert.NotContains(t, server.state.Record.SavedChoices, "guide")
			}
			if test.supportAppears || test.want {
				reopen()
				option.YoloSupported = true
				require.NoError(t, restartRoleError(server, ctx, &genhighbay.RestartTeamRolePayload{
					Role: "guide", ManagedTerminalIDs: []string{"t1"},
				}))
				require.Len(t, fakes.core.runs, 2)
			}
		})
	}
}

// TestModelCommitPreservesPermissions places a Models permission change
// between model admission and the write that accepts a brief or new build.
func TestModelCommitPreservesPermissions(t *testing.T) {
	server, _ := teamServer(t)
	t.Cleanup(func() { assert.NoError(t, server.Close()) })
	ctx := userContext(server.state)
	selected := &genhighbay.RoleAgentModel{Client: "claude", Program: "/bin/claude"}
	model := &genhighbay.RoleAgentModel{Client: "claude", Program: "/bin/claude", Model: new("next-model")}
	roles := []string{"guide", "builder"}
	for _, role := range roles {
		require.NoError(t, server.SetAgentPermissions(ctx, role, selected, true))
	}
	commit, err := server.PrepareAgentModels(ctx, map[string]*genhighbay.RoleAgentModel{"guide": model, "builder": model})
	require.NoError(t, err)
	for _, role := range roles {
		require.NoError(t, server.SetAgentPermissions(ctx, role, selected, false))
	}
	require.NoError(t, commit())
	team, err := server.ReadTeam(ctx)
	require.NoError(t, err)
	for _, role := range roles {
		choice := team.SavedChoices[role]
		require.NotNil(t, choice)
		assert.Equal(t, model.Model, choice.Model)
		assert.Equal(t, checksOn(), choice.Permission)
	}
	launches, err := server.resolveChoices(ctx, []teamRole{{Role: "guide"}, {Role: "builder"}}, nil)
	require.NoError(t, err)
	for _, role := range roles {
		assert.False(t, launches[role].choice.Yolo)
	}
}

// TestSavedPermissionsStayWithTheirExecutable changes the model's executable
// while keeping a prior authorization bound to the one the person selected:
// switching away starts the other executable with prompts, and switching back
// starts the authorized one unattended again.
func TestSavedPermissionsStayWithTheirExecutable(t *testing.T) {
	server, _ := teamServer(t)
	t.Cleanup(func() { assert.NoError(t, server.Close()) })
	ctx := userContext(server.state)
	first := &genhighbay.RoleAgentModel{Client: "claude", Program: "/bin/claude"}
	second := &genhighbay.RoleAgentModel{Client: "claude", Program: "/opt/bin/claude"}
	server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
		return []InstalledAgent{
			{Option: &genhighbay.InstalledAgentOption{Client: first.Client, Program: first.Program, LaunchOptionsStatus: "reported", YoloSupported: true}},
			{Option: &genhighbay.InstalledAgentOption{Client: second.Client, Program: second.Program, LaunchOptionsStatus: "reported", YoloSupported: true}},
		}, nil
	}
	commit, err := server.PrepareAgentModels(ctx, map[string]*genhighbay.RoleAgentModel{"guide": first})
	require.NoError(t, err)
	require.NoError(t, commit())
	require.NoError(t, server.SetAgentPermissions(ctx, "guide", first, true))
	for _, next := range []struct {
		model *genhighbay.RoleAgentModel
		stale *genhighbay.RoleAgentModel
		want  bool
	}{
		{model: second, stale: first},
		{model: first, stale: second, want: true},
	} {
		commit, err := server.PrepareAgentModels(ctx, map[string]*genhighbay.RoleAgentModel{"guide": next.model})
		require.NoError(t, err)
		require.NoError(t, commit())
		assert.Equal(t, "conflict", errorName(server.SetAgentPermissions(ctx, "guide", next.stale, true)))
		reopened, err := Open(server.state.Dir)
		require.NoError(t, err)
		assert.Equal(t, unattendedFor(first.Client, first.Program), reopened.Record.SavedChoices["guide"].Permission)
		launches, err := server.resolveChoices(ctx, []teamRole{{Role: "guide"}}, nil)
		require.NoError(t, err)
		assert.Equal(t, next.model.Program, launches["guide"].choice.Program)
		assert.Equal(t, next.want, launches["guide"].choice.Yolo)
	}
}

// TestPermissionEditWaitsForManagedStart exercises both orders through the
// actual start and restart entry points while the launch probe is blocked.
func TestPermissionEditWaitsForManagedStart(t *testing.T) {
	for _, initial := range []string{"project default", "saved on"} {
		t.Run(initial, func(t *testing.T) {
			server, fakes := teamServer(t)
			t.Cleanup(func() { assert.NoError(t, server.Close()) })
			ctx := userContext(server.state)
			selection := &genhighbay.RoleAgentModel{Client: "codex", Program: "/bin/codex"}
			option := genhighbay.InstalledAgentOption{
				Client: selection.Client, Program: selection.Program, Title: "Codex",
				LaunchOptionsStatus: "reported", YoloSupported: true,
			}
			server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
				return []InstalledAgent{{Option: &option}}, nil
			}
			if initial == "saved on" {
				require.NoError(t, server.SetAgentPermissions(ctx, "guide", selection, true))
			}

			lookedUp := make(chan struct{}, 2)
			server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
				current := option
				current.LaunchOptionsStatus = "unavailable"
				lookedUp <- struct{}{}
				return []InstalledAgent{{Option: &current}}, nil
			}
			probeStarted := make(chan struct{})
			probeGate, releaseProbe := context.WithCancel(t.Context())
			defer releaseProbe()
			var firstProbe sync.Once
			server.team.dependencies.CheckAgentOptions = func(_ context.Context, agent InstalledAgent) (InstalledAgent, error) {
				firstProbe.Do(func() {
					close(probeStarted)
					<-probeGate.Done()
				})
				agent.Option.LaunchOptionsStatus = "reported"
				return agent, nil
			}
			start := make(chan error, 1)
			go func() { start <- server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}) }()
			select {
			case <-probeStarted:
			case err := <-start:
				t.Fatalf("start returned before checking options: %v", err)
			case <-time.After(2 * time.Second):
				t.Fatal("start did not reach the blocked option probe")
			}
			<-lookedUp
			edit := make(chan error, 1)
			go func() { edit <- server.SetAgentPermissions(ctx, "guide", selection, false) }()
			select {
			case <-lookedUp:
			case <-time.After(2 * time.Second):
				t.Fatal("permission edit did not reach the executable lookup")
			}
			select {
			case err := <-edit:
				t.Fatalf("permission edit returned during the blocked start: %v", err)
			case <-time.After(50 * time.Millisecond):
			}
			releaseProbe()
			require.NoError(t, <-start)
			require.NoError(t, <-edit)

			require.NoError(t, restartRoleError(server, ctx, &genhighbay.RestartTeamRolePayload{
				Role: "guide", ManagedTerminalIDs: []string{"t1"},
			}))
			require.Len(t, fakes.core.runs, 2)
			assert.Equal(t, "true", fakes.core.runs[0].Labels[labelLaunchSkipPermissions])
			assert.Equal(t, "false", fakes.core.runs[1].Labels[labelLaunchSkipPermissions])
		})
	}
}

// TestPermissionEditKeepsUnsupportedModel verifies that a client's obsolete
// model and effort cannot prevent the person from keeping permission prompts.
func TestPermissionEditKeepsUnsupportedModel(t *testing.T) {
	server, _ := teamServer(t)
	t.Cleanup(func() { assert.NoError(t, server.Close()) })
	ctx := userContext(server.state)
	selection := &genhighbay.RoleAgentModel{
		Client: "claude", Program: "/bin/claude", Model: new("old-model"), Thinking: new("high"),
	}
	commit, err := server.PrepareAgentModels(ctx, map[string]*genhighbay.RoleAgentModel{"guide": selection})
	require.NoError(t, err)
	require.NoError(t, commit())
	require.NoError(t, server.SetAgentPermissions(ctx, "guide", selection, true))
	server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
		return []InstalledAgent{{Option: &genhighbay.InstalledAgentOption{
			Client: selection.Client, Program: selection.Program, Title: "Claude Code",
			LaunchOptionsStatus: "reported", YoloSupported: true,
		}}}, nil
	}
	require.NoError(t, server.SetAgentPermissions(ctx, "guide", selection, false))
	team, err := server.ReadTeam(ctx)
	require.NoError(t, err)
	assert.Equal(t, &genhighbay.SavedAgentChoice{
		Client: selection.Client, Program: selection.Program, Model: selection.Model,
		Thinking: selection.Thinking, Permission: checksOn(),
	}, team.SavedChoices["guide"])
}

// checksOn is the saved permission that keeps a client's own prompts.
func checksOn() genhighbay.RolePermission {
	return genhighbay.NewRolePermissionChecksOn(&genhighbay.PermissionPrompts{})
}

// unattendedFor is the saved permission that lets exactly one executable
// start unattended.
func unattendedFor(client, program string) genhighbay.RolePermission {
	return genhighbay.NewRolePermissionUnattended(&genhighbay.AgentExecutable{Client: client, Program: program})
}

// errorName returns the generated error name of err, or "" when it has none.
func errorName(err error) string {
	var named interface{ GoaErrorName() string }
	if errors.As(err, &named) {
		return named.GoaErrorName()
	}
	return ""
}

// buildTeam registers a build's two workers in a scratch folder each and
// gives both work.
func buildTeam(t *testing.T, server *Server) (builder, tests string) {
	t.Helper()
	builder, tests = t.TempDir(), t.TempDir()
	require.NoError(t, server.RegisterBuildRoles(t.Context(), singleSliceFolders(builder, tests)))
	fixtureAssignments(server, true)
	return builder, tests
}

// TestStartAgentsStartsMissingWorkers follows one start: each worker with
// work gets a terminal of its own, in its folder, with the labels the team
// and Chorus follow, the chosen agent's command line and the login
// environment. A new server leaves the running agents alone.
func TestStartAgentsStartsMissingWorkers(t *testing.T) {
	server, fakes := teamServer(t)
	builder, tests := buildTeam(t, server)
	record, _ := server.currentTeam()

	team, err := server.StartAgents(userContext(server.state), nil)
	require.NoError(t, err)
	assert.Equal(t, record.Team, team.Team)
	assert.Equal(t, "The agents are starting. Follow them on the Highbay page.", team.Step)
	require.Len(t, fakes.core.runs, 2)
	for i, want := range []struct {
		role, folder, client, program string
		skip                          bool
	}{
		{"builder", builder, "codex", "/bin/codex", false},
		{"test_writer", tests, "claude", "/bin/claude", true},
	} {
		run := fakes.core.runs[i]
		handle := teamName(want.role, record.ID)
		assert.Equal(t, want.folder, run.Cwd)
		assert.Equal(t, map[string]string{
			labelProject: record.ID, labelRole: want.role, labelManaged: "true",
			labelLaunchClient: want.client, labelLaunchSkipPermissions: strconv.FormatBool(want.skip),
			"chorus.project": record.Directory, "chorus.swarm": record.Team, "chorus.role": want.role, "chorus.handle": handle,
			"chorus.assigned-identity": "true",
		}, run.Labels)
		role := teamRole{Role: want.role, Handle: handle, Folder: want.folder}
		assert.Equal(t, []string{want.program, "--", roleFirstMessage(role, record.Team)}, run.Argv)
		assert.Equal(t, &hc.Size{Cols: 100, Rows: 32}, run.Size)
		assert.Len(t, run.Env, 2)
		assert.Equal(t, "yes", run.Env["LOGIN"])
		assert.True(t, validManagedProgramID(run.Env[ManagedProgramEnv]))
		assert.True(t, run.NoParent && run.OutliveParent && run.NoNotify, "an agent's terminal has no parent and outlives the server")
	}
	assert.Len(t, fakes.trust, 2, "trust is prepared for each agent about to start")
	assert.Equal(t, record.Team, server.state.Record.Team, "the team name is saved at its first use")
	assert.NotContains(t, server.state.Record.SavedChoices, "builder", "a default launch saves no explicit preference")

	// Remove all process-local observations while retaining the saved team
	// and the two terminals in Herdr.
	require.NoError(t, server.Close())
	stateDir, err := filepath.EvalSymlinks(server.state.Dir)
	require.NoError(t, err)
	state, err := Open(stateDir)
	require.NoError(t, err)
	restarted, err := NewServer(state, func() {}, server.team.dependencies)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, restarted.Close()) })
	fixtureAssignments(restarted, true)
	_, err = restarted.StartAgents(userContext(state), nil)
	require.NoError(t, err)
	assert.Len(t, fakes.core.runs, 2, "the new server reuses both running worker terminals")
	assert.Empty(t, fakes.core.kills, "reopening a project ends no running worker")
}

// TestStartAgentsSavesChoicesOnlyForAdmittedRoles gives the Builder to a
// session that appears after the Architect starts in the same request.
func TestStartAgentsSavesChoicesOnlyForAdmittedRoles(t *testing.T) {
	server, fakes := teamServer(t)
	buildTeam(t, server)
	user := userContext(server.state)
	claude := &genhighbay.RoleAgentChoice{Client: "claude", Program: "/bin/claude"}
	codex := &genhighbay.RoleAgentChoice{Client: "codex", Program: "/bin/codex"}
	require.NoError(t, server.saveChoices(user, map[string]*genhighbay.RoleAgentChoice{"builder": claude}))
	record, _ := server.currentTeam()
	oldBuilderChoice := record.SavedChoices["builder"]
	builder := teamRole{Role: "builder", Handle: builderSlotHandle(0, record.ID)}
	require.Contains(t, record.Agents, builder.Handle)
	terminal := hc.Terminal{
		Address: "concurrent-builder", State: hc.StateLive, PID: 42, Labels: roleLabels(record, builder),
		Foreground: &hc.Foreground{Argv: []string{"/bin/claude"}},
	}
	fakes.core.onRun = func(request hc.RunRequest) {
		if request.Labels[labelRole] == "guide" {
			fakes.core.add(terminal)
		}
	}

	_, err := server.StartAgents(user, map[string]*genhighbay.RoleAgentChoice{"guide": codex, "builder": codex})
	require.NoError(t, err)
	require.Equal(t, 2, len(fakes.core.runs))
	assert.Equal(t, "guide", fakes.core.runs[0].Labels[labelRole])
	assert.Equal(t, "test_writer", fakes.core.runs[1].Labels[labelRole])
	assert.Empty(t, fakes.core.kills)
	assert.Empty(t, fakes.core.removes)
	assert.Empty(t, fakes.core.labels)
	remaining, found := fakes.core.record(terminal.Address)
	require.True(t, found)
	assert.Equal(t, terminal, remaining)
	saved, err := Open(server.state.Dir)
	require.NoError(t, err)
	assert.Equal(t, oldBuilderChoice, saved.Record.SavedChoices["builder"], "a skipped role keeps its preference")
	assert.Equal(t, "codex", saved.Record.SavedChoices["guide"].Client, "the role that started saves its choice")
	assert.NotContains(t, saved.Record.SavedChoices, "test_writer", "a default launch saves no preference")
}

// TestStartAgentsReplacesWhatIsLeftOfARole checks that a finished managed
// record is removed and that kept terminals and idle shells lose only labels.
func TestStartAgentsReplacesWhatIsLeftOfARole(t *testing.T) {
	server, fakes := teamServer(t)
	buildTeam(t, server)
	record, _ := server.currentTeam()
	builder := builderSlotHandle(0, record.ID)
	require.Contains(t, record.Agents, builder, "the idle shell belongs to the current Builder")
	labels := func(role string, managed bool) map[string]string {
		labels := map[string]string{labelProject: record.ID, labelRole: role}
		if managed {
			labels[labelManaged] = "true"
		}
		return labels
	}
	fakes.core.add(hc.Terminal{Address: "old-finished", State: hc.StateFinished, Labels: labels("builder", true)})
	oldShell := hc.Terminal{
		Address: "old-shell", State: hc.StateLive, PID: 42,
		Labels:     roleLabels(record, teamRole{Role: "builder", Handle: builder}),
		Foreground: &hc.Foreground{Argv: []string{"-zsh"}},
	}
	oldShell.Labels[labelManaged] = "true"
	oldShell.Labels[labelAssignedChorusIdentity] = "true"
	oldShell.Labels[labelLaunchClient] = "codex"
	oldShell.Labels["user.workspace"] = "planning"
	fakes.core.add(oldShell)
	kept := []hc.Terminal{
		{Address: "managed-kept", State: hc.StateLive, PID: 43, Labels: labels("builder", true),
			Foreground: &hc.Foreground{Argv: []string{"-zsh"}}},
		{Address: "attached-kept", State: hc.StateLive, PID: 44, Labels: labels("test_writer", false),
			Foreground: &hc.Foreground{Argv: []string{"-zsh"}}},
	}
	for _, terminal := range kept {
		terminal.Labels["user.workspace"] = "planning"
		fakes.core.add(terminal)
	}
	fakes.core.add(hc.Terminal{
		Address: "attached", State: hc.StateLive, Labels: labels("test_writer", false), Foreground: &hc.Foreground{Argv: []string{"-zsh"}},
	})
	// A copy of the project on a machine this core added labels its own
	// terminals the same way.
	fakes.core.add(hc.Terminal{
		Address: "studio/t1", State: hc.StateLive, Labels: labels("builder", true), Foreground: &hc.Foreground{Argv: []string{"-zsh"}},
	})
	fakes.core.add(hc.Terminal{
		Address: "studio/t2", State: hc.StateLive, Labels: labels("test_writer", false), Foreground: &hc.Foreground{Argv: []string{"-zsh"}},
	})

	_, err := server.StartAgents(userContext(server.state), nil)
	require.NoError(t, err)
	assert.Empty(t, fakes.core.kills)
	assert.Equal(t, []string{"old-finished"}, fakes.core.removes)
	shell, found := fakes.core.record(oldShell.Address)
	require.True(t, found, "an idle shell remains usable")
	oldShell.Labels = map[string]string{"user.workspace": "planning"}
	assert.Equal(t, oldShell, shell, "release only the role labels")
	for _, terminal := range kept {
		pane, found := fakes.core.record(terminal.Address)
		require.True(t, found, "the pane with a restored shell stays available")
		terminal.Labels = map[string]string{"user.workspace": "planning"}
		assert.Equal(t, terminal, pane)
	}
	attached, found := fakes.core.record("attached")
	require.True(t, found, "a terminal the user attached keeps running")
	assert.Equal(t, hc.StateLive, attached.State)
	assert.Empty(t, attached.Labels, "it no longer stands for the role")
	remote, found := fakes.core.record("studio/t2")
	require.True(t, found)
	assert.Equal(t, labels("test_writer", false), remote.Labels, "another machine's terminal keeps its labels")
	assert.Len(t, fakes.core.runs, 2)
}

// TestStartAgentsGuide starts an inactive guide from launch facts even when
// picker discovery fails. A new request cannot replace the running guide.
func TestStartAgentsGuide(t *testing.T) {
	server, fakes := teamServer(t)
	fixtureAssignments(server, false)
	var discoveryReads int
	server.team.dependencies.DiscoverAgents = func(context.Context) ([]*genhighbay.InstalledAgentOption, error) {
		discoveryReads++
		return nil, errors.New("picker discovery is offline")
	}
	_, err := server.ListAgentOptions(t.Context())
	require.Error(t, err)
	effort := "high"
	choice := &genhighbay.RoleAgentChoice{Client: "claude", Program: "/bin/claude", Thinking: &effort, Yolo: true}
	requested := map[string]*genhighbay.RoleAgentChoice{"guide": choice}

	team, err := server.StartAgents(userContext(server.state), requested)
	require.NoError(t, err)
	require.Len(t, fakes.core.runs, 1)
	assert.Equal(t, server.state.Record.Directory, fakes.core.runs[0].Cwd, "the guide works in the project folder")
	assert.Equal(t, "guide", fakes.core.runs[0].Labels[labelRole])
	require.Len(t, team.Roles, 1)
	assert.Equal(t, teamName("guide", server.state.Record.ID), team.Roles[0].Handle)
	assert.Contains(t, server.state.Record.Agents, team.Roles[0].Handle, "starting the guide registers it")
	assert.Equal(t, roleChoice{
		Client: "claude", Program: "/bin/claude", Thinking: &effort,
		Permission: unattendedFor("claude", "/bin/claude"),
	}, server.state.Record.SavedChoices["guide"])
	assert.Equal(t, 1, discoveryReads, "launch must only read executable and switch information")

	_, err = server.StartAgents(userContext(server.state), requested)
	assert.Equal(t, "unprocessable", errorName(err), "a running guide is never replaced")
	assert.Len(t, fakes.core.runs, 1)
}

// TestStartAgentsRefusals covers every way a start is refused, each before a
// terminal is started.
func TestStartAgentsRefusals(t *testing.T) {
	for _, test := range []struct {
		name    string
		arrange func(t *testing.T, server *Server, fakes *teamFakes) map[string]*genhighbay.RoleAgentChoice
		want    string
		cause   string
	}{
		{
			name: "the server is stopping",
			arrange: func(t *testing.T, server *Server, _ *teamFakes) map[string]*genhighbay.RoleAgentChoice {
				require.NoError(t, server.Close())
				return nil
			},
			want: "team_unavailable", cause: "stopping",
		},
		{
			name: "assignments cannot be read",
			arrange: func(_ *testing.T, server *Server, _ *teamFakes) map[string]*genhighbay.RoleAgentChoice {
				server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) {
					return controlplane.TeamAssignments{}, errors.New("store locked")
				})
				return nil
			},
			want: "team_unavailable", cause: "project_state",
		},
		{
			name: "herdr-core cannot be reached",
			arrange: func(_ *testing.T, _ *Server, fakes *teamFakes) map[string]*genhighbay.RoleAgentChoice {
				fakes.core.dialErr = errors.New("hc is not installed")
				return nil
			},
			want: "team_unavailable", cause: "hc",
		},
		{
			name: "herdr-core refuses the call",
			arrange: func(_ *testing.T, _ *Server, fakes *teamFakes) map[string]*genhighbay.RoleAgentChoice {
				fakes.core.callErr = hc.ErrClosed
				return nil
			},
			want: "team_unavailable", cause: "hc",
		},
		{
			name: "a role's folder is gone",
			arrange: func(t *testing.T, server *Server, _ *teamFakes) map[string]*genhighbay.RoleAgentChoice {
				require.NoError(t, os.Remove(server.state.Record.Agents[teamName("builder", server.state.Record.ID)].Folder))
				return nil
			},
			want: "team_unavailable", cause: "role_folder",
		},
		{
			name: "a choice names a program that is not installed",
			arrange: func(*testing.T, *Server, *teamFakes) map[string]*genhighbay.RoleAgentChoice {
				return map[string]*genhighbay.RoleAgentChoice{"builder": {Client: "codex", Program: "/bin/other"}}
			},
			want: "unprocessable",
		},
		{
			name: "a choice asks for an option its client lacks",
			arrange: func(*testing.T, *Server, *teamFakes) map[string]*genhighbay.RoleAgentChoice {
				return map[string]*genhighbay.RoleAgentChoice{"builder": {Client: "codex", Program: "/bin/codex", Yolo: true}}
			},
			want: "unprocessable",
		},
		{
			name: "a guide choice without a client",
			arrange: func(*testing.T, *Server, *teamFakes) map[string]*genhighbay.RoleAgentChoice {
				return map[string]*genhighbay.RoleAgentChoice{"guide": nil}
			},
			want: "unprocessable",
		},
		{
			name: "the command line cannot be built",
			arrange: func(_ *testing.T, server *Server, _ *teamFakes) map[string]*genhighbay.RoleAgentChoice {
				server.team.dependencies.AgentCommand = func(*genhighbay.RoleAgentChoice, []string, string) ([]string, error) {
					return nil, errors.New("unknown client")
				}
				return nil
			},
			want: "unprocessable",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			buildTeam(t, server)
			requested := test.arrange(t, server, fakes)
			_, err := server.StartAgents(userContext(server.state), requested)
			require.Error(t, err)
			assert.Equal(t, test.want, errorName(err))
			var unavailable *genproject.TeamUnavailable
			if test.cause != "" && assert.ErrorAs(t, err, &unavailable) {
				assert.Equal(t, test.cause, unavailable.Cause)
			}
			assert.Empty(t, fakes.core.runs)
		})
	}

	t.Run("a client's own settings block the agent", func(t *testing.T) {
		server, fakes := teamServer(t)
		buildTeam(t, server)
		fakes.trustErr = &controlplane.TeamPolicyRefusal{Kind: controlplane.PolicyCodexServerDisabled, Client: "codex", Server: "highbay"}
		_, err := server.StartAgents(userContext(server.state), nil)
		var policy *controlplane.TeamPolicyRefusal
		require.ErrorAs(t, err, &policy, "the control plane phrases the refusal")
		assert.Equal(t, controlplane.PolicyCodexServerDisabled, policy.Kind)
		assert.Empty(t, fakes.core.runs)
	})
}

// TestStartAgentsWithoutWork checks that nothing starts when the open build
// needs no worker, or there is no open build.
func TestStartAgentsWithoutWork(t *testing.T) {
	for _, test := range []struct {
		name        string
		assignments controlplane.TeamAssignments
	}{
		{name: "no build"},
		{name: "merged build", assignments: controlplane.TeamAssignments{
			BuildIdentity: &controlplane.BuildIdentity{ChangeID: "change"}, Merged: true, BuilderHasWork: true,
		}},
		{name: "dropped build", assignments: controlplane.TeamAssignments{
			BuildIdentity: &controlplane.BuildIdentity{ChangeID: "change"}, Dropped: true, BuilderHasWork: true,
		}},
		{name: "open build without work", assignments: controlplane.TeamAssignments{BuildIdentity: &controlplane.BuildIdentity{ChangeID: "change"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			buildTeam(t, server)
			server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) { return test.assignments, nil })
			team, err := server.StartAgents(userContext(server.state), nil)
			require.NoError(t, err)
			assert.Equal(t, "No build workers need work.", team.Step)
			assert.Empty(t, fakes.core.runs)
			assert.Zero(t, fakes.core.dials, "nothing to start asks herdr-core nothing")
		})
	}
}

// TestStopWorkers checks that a build's workers are ended only once that
// exact build is merged or dropped and leaves them no work.
func TestStopWorkers(t *testing.T) {
	build := controlplane.BuildIdentity{ChangeID: "change", StartedAt: time.Unix(10, 0)}
	for _, test := range []struct {
		name        string
		assignments controlplane.TeamAssignments
		stopped     bool
	}{
		{name: "merged", assignments: controlplane.TeamAssignments{BuildIdentity: &build, Merged: true}, stopped: true},
		{name: "dropped", assignments: controlplane.TeamAssignments{BuildIdentity: &build, Dropped: true}, stopped: true},
		{name: "still open", assignments: controlplane.TeamAssignments{BuildIdentity: &build}},
		{name: "merged but a worker still has work", assignments: controlplane.TeamAssignments{BuildIdentity: &build, Merged: true, BuilderHasWork: true}},
		{
			name: "another build",
			assignments: controlplane.TeamAssignments{
				BuildIdentity: &controlplane.BuildIdentity{ChangeID: "change", StartedAt: time.Unix(11, 0)}, Merged: true,
			},
		},
		{name: "no build", assignments: controlplane.TeamAssignments{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			buildTeam(t, server)
			_, err := server.StartAgents(userContext(server.state), map[string]*genhighbay.RoleAgentChoice{
				"guide": {Client: "claude", Program: "/bin/claude"},
			})
			require.NoError(t, err)
			require.Len(t, fakes.core.runs, 3)
			server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) { return test.assignments, nil })

			require.NoError(t, server.StopWorkers(t.Context(), build))
			if !test.stopped {
				assert.Empty(t, fakes.core.kills)
				return
			}
			assert.Len(t, fakes.core.kills, 2, "both workers end")
			assert.Len(t, fakes.core.removes, 2)
			guide, err := fakes.core.List(t.Context(), hc.ListRequest{Labels: map[string]string{labelRole: "guide"}})
			require.NoError(t, err)
			assert.Len(t, guide, 1, "the guide keeps running")
			require.NoError(t, server.StopWorkers(t.Context(), build))
			assert.Len(t, fakes.core.kills, 2, "a build's workers are stopped once")
		})
	}

	t.Run("herdr-core cannot be reached", func(t *testing.T) {
		server, fakes := teamServer(t)
		buildTeam(t, server)
		server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) {
			return controlplane.TeamAssignments{BuildIdentity: &build, Merged: true}, nil
		})
		fakes.core.dialErr = errors.New("hc is not installed")
		var unavailable *genproject.TeamUnavailable
		require.ErrorAs(t, server.StopWorkers(t.Context(), build), &unavailable)
		assert.Equal(t, "hc", unavailable.Cause)
	})
}

// TestAttachGuide covers which herdr-core terminal, if any, the calling
// session is found in.
func TestAttachGuide(t *testing.T) {
	terminalID := func(id string) *string { return &id }
	for _, test := range []struct {
		name      string
		terminals func(directory string) []hc.Terminal
		payload   genproject.AttachGuidePayload
		dialErr   error
		labeled   string
	}{
		{name: "a session outside herdr-core", payload: genproject.AttachGuidePayload{ProgramID: attachingProgram}},
		{
			name: "named by its terminal ID, in the project folder",
			terminals: func(directory string) []hc.Terminal {
				return []hc.Terminal{{Address: "t7", State: hc.StateLive, Cwd: directory}}
			},
			payload: genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: terminalID("t7")},
			labeled: "t7",
		},
		{
			name: "named by its terminal ID, working below the project folder",
			terminals: func(directory string) []hc.Terminal {
				return []hc.Terminal{{Address: "t7", State: hc.StateLive, Cwd: "/elsewhere", Foreground: &hc.Foreground{Cwd: filepath.Join(directory, "service")}}}
			},
			payload: genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: terminalID("t7")},
			labeled: "t7",
		},
		{
			name: "named by its terminal ID, in another folder",
			terminals: func(directory string) []hc.Terminal {
				return []hc.Terminal{{Address: "t7", State: hc.StateLive, Cwd: filepath.Dir(directory)}}
			},
			payload: genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: terminalID("t7")},
		},
		{
			name: "a folder that only shares the project folder's prefix",
			terminals: func(directory string) []hc.Terminal {
				return []hc.Terminal{{Address: "t7", State: hc.StateLive, Cwd: directory + "-copy"}}
			},
			payload: genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: terminalID("t7")},
		},
		{
			name: "found by the terminal's own process",
			terminals: func(directory string) []hc.Terminal {
				return []hc.Terminal{
					{Address: "t3", State: hc.StateLive, PID: 400, Cwd: directory},
					{Address: "t4", State: hc.StateLive, PID: 900, Cwd: directory},
				}
			},
			payload: genproject.AttachGuidePayload{ProgramID: attachingProgram, AncestorPids: []int{402, 401, 400}},
			labeled: "t3",
		},
		{
			name: "found by the terminal's foreground process",
			terminals: func(directory string) []hc.Terminal {
				return []hc.Terminal{{Address: "t3", State: hc.StateLive, PID: 400, Cwd: directory, Foreground: &hc.Foreground{PID: 401, Cwd: directory}}}
			},
			payload: genproject.AttachGuidePayload{ProgramID: attachingProgram, AncestorPids: []int{402, 401}},
			labeled: "t3",
		},
		{
			name: "a terminal on another machine has the session's process ID too",
			terminals: func(directory string) []hc.Terminal {
				return []hc.Terminal{
					{Address: "t3", State: hc.StateLive, PID: 400, Cwd: directory},
					{Address: "studio/t3", State: hc.StateLive, PID: 400, Cwd: directory},
				}
			},
			payload: genproject.AttachGuidePayload{ProgramID: attachingProgram, AncestorPids: []int{402, 401, 400}},
			labeled: "t3",
		},
		{
			name: "two terminals match and cannot be told apart",
			terminals: func(directory string) []hc.Terminal {
				return []hc.Terminal{
					{Address: "t3", State: hc.StateLive, PID: 400, Cwd: directory},
					{Address: "t4", State: hc.StateLive, PID: 401, Cwd: directory},
				}
			},
			payload: genproject.AttachGuidePayload{ProgramID: attachingProgram, AncestorPids: []int{401, 400}},
		},
		{
			name: "a finished terminal",
			terminals: func(directory string) []hc.Terminal {
				return []hc.Terminal{{Address: "t7", State: hc.StateFinished, Cwd: directory}}
			},
			payload: genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: terminalID("t7")},
		},
		{
			name:    "herdr-core cannot be reached",
			payload: genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: terminalID("t7")},
			dialErr: errors.New("hc is not installed"),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			record, _ := server.currentTeam()
			if test.terminals != nil {
				for _, terminal := range test.terminals(record.Directory) {
					fakes.core.add(terminal)
				}
			}
			fakes.core.dialErr = test.dialErr
			handle := teamName("guide", record.ID)

			result, err := server.AttachGuide(teamContext(server.state), &test.payload)
			require.NoError(t, err)
			assert.Equal(t, &genproject.AttachGuideResult{Team: record.Team, Handle: handle, HasTerminal: test.labeled != ""}, result)
			assert.Equal(t, agentRecord{Role: "guide", Folder: record.Directory}, server.state.Record.Agents[handle])
			assert.Equal(t, record.Team, server.state.Record.Team)
			if test.labeled == "" {
				assert.Empty(t, fakes.core.labels)
				return
			}
			labeled, found := fakes.core.record(test.labeled)
			require.True(t, found)
			assert.Equal(t, map[string]string{
				labelProject: record.ID, labelRole: "guide",
				"chorus.project": record.Directory, "chorus.swarm": record.Team, "chorus.role": "guide", "chorus.handle": handle,
			}, labeled.Labels, "an attached terminal is the user's: it is not marked as Highbay's")
		})
	}

	t.Run("replaces the guide Highbay started and the one attached before", func(t *testing.T) {
		server, fakes := teamServer(t)
		record, _ := server.currentTeam()
		fakes.core.add(hc.Terminal{Address: "managed", State: hc.StateLive, Labels: map[string]string{labelProject: record.ID, labelRole: "guide", labelManaged: "true"}})
		fakes.core.add(hc.Terminal{Address: "before", State: hc.StateLive, Labels: map[string]string{
			labelProject: record.ID, labelRole: "guide",
			"chorus.swarm": record.Team, "chorus.handle": teamName("guide", record.ID),
		}})
		fakes.core.add(hc.Terminal{Address: "t7", State: hc.StateLive, Cwd: record.Directory})
		id := "t7"
		result, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: &id})
		require.NoError(t, err)
		assert.True(t, result.HasTerminal)
		assert.Equal(t, []string{"managed"}, fakes.core.removes, "the guide Highbay started ends")
		before, found := fakes.core.record("before")
		require.True(t, found, "the session attached before keeps running")
		assert.Empty(t, before.Labels)
	})

	t.Run("preserves the Chorus identity of an attached terminal", func(t *testing.T) {
		server, fakes := teamServer(t)
		record, _ := server.currentTeam()
		other := map[string]string{
			"chorus.swarm": "other-swarm", "chorus.handle": "other-handle",
			labelAssignedChorusIdentity: "true",
		}
		first, second := "t6", "t7"
		fakes.core.add(hc.Terminal{Address: first, State: hc.StateLive, Cwd: record.Directory, Labels: other})
		fakes.core.add(hc.Terminal{Address: second, State: hc.StateLive, Cwd: record.Directory})
		for _, address := range []string{first, second} {
			result, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: &address})
			require.NoError(t, err)
			require.True(t, result.HasTerminal)
			terminal, found := fakes.core.record(first)
			require.True(t, found)
			for key, value := range other {
				assert.Equal(t, value, terminal.Labels[key])
			}
			if address == second {
				assert.Equal(t, other, terminal.Labels, "detaching releases only Highbay's labels")
			}
		}
	})

	t.Run("refuses a detached editor while a user terminal runs the guide", func(t *testing.T) {
		server, fakes := teamServer(t)
		record, _ := server.currentTeam()
		address := "t7"
		fakes.core.add(hc.Terminal{
			Address: address, State: hc.StateLive, Cwd: record.Directory,
			Foreground: &hc.Foreground{Argv: []string{"/bin/codex"}},
		})
		ctx := teamContext(server.state)
		result, err := server.AttachGuide(ctx, &genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: &address})
		require.NoError(t, err)
		require.True(t, result.HasTerminal)
		before, present := fakes.core.record(address)
		require.True(t, present)
		require.NotContains(t, before.Labels, labelManaged)
		credential, err := server.state.AgentCredential(result.Handle)
		require.NoError(t, err)

		detached, err := server.AttachGuide(ctx, &genproject.AttachGuidePayload{ProgramID: attachingProgram, Client: new("cursor")})
		require.Error(t, err)
		assert.Equal(t, "architect_active", errorName(err))
		assert.Nil(t, detached)
		after, present := fakes.core.record(address)
		require.True(t, present)
		assert.Equal(t, before, after)
		assert.Empty(t, fakes.core.kills)
		reopened, err := Discover(filepath.Dir(server.state.Dir), record.Directory)
		require.NoError(t, err)
		reopenedCredential, err := reopened.AgentCredential(result.Handle)
		require.NoError(t, err)
		assert.True(t, reopenedCredential == credential, "the active Architect keeps its credential")
	})

	t.Run("refusals", func(t *testing.T) {
		server, _ := teamServer(t)
		_, err := server.AttachGuide(userContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram})
		assert.Equal(t, "forbidden", errorName(err), "only the highbay command attaches a guide")
		require.NoError(t, server.Close())
		_, err = server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram})
		var unavailable *genproject.TeamUnavailable
		require.ErrorAs(t, err, &unavailable)
		assert.Equal(t, "stopping", unavailable.Cause)
	})
}

func TestManagedGuideTerminalPersistenceAndValidation(t *testing.T) {
	server, fakes := teamServer(t)
	fixtureAssignments(server, false)
	record, _ := server.currentTeam()
	handle := teamName("guide", record.ID)

	// Starting a managed guide persists its herdr-core terminal address on disk.
	_, err := server.StartAgents(userContext(server.state), map[string]*genhighbay.RoleAgentChoice{
		"guide": {Client: "claude", Program: "/bin/claude"},
	})
	require.NoError(t, err)
	require.Len(t, fakes.core.runs, 1)
	assert.Equal(t, agentRecord{Role: "guide", Folder: record.Directory, Terminal: "t1"}, server.state.Record.Agents[handle])

	reopened, err := Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	assert.Equal(t, "t1", reopened.Record.Agents[handle].Terminal)

	// Restarting the managed guide updates the persisted terminal to the new address.
	require.NoError(t, restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{
		Role: "guide", ManagedTerminalIDs: []string{"t1"},
	}))
	assert.Equal(t, agentRecord{Role: "guide", Folder: record.Directory, Terminal: "t2"}, server.state.Record.Agents[handle])

	reopened, err = Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	assert.Equal(t, "t2", reopened.Record.Agents[handle].Terminal)

	// A managed guide self-attaching inside its own managed terminal preserves
	// its persisted Terminal instead of wiping it.
	managedID := "t2"
	_, err = server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: &managedID})
	require.NoError(t, err)
	assert.Equal(t, agentRecord{Role: "guide", Folder: record.Directory, Terminal: "t2"}, server.state.Record.Agents[handle])
	reopened, err = Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	assert.Equal(t, "t2", reopened.Record.Agents[handle].Terminal)

	// A detached editor cannot claim the running managed Architect's role,
	// and its refused attach writes nothing, so it can attach later.
	credential, err := reopened.AgentCredential(handle)
	require.NoError(t, err)
	stateFiles := func() map[string][]byte {
		t.Helper()
		files := map[string][]byte{}
		for _, name := range []string{"project.json", managedSessionsName} {
			raw, err := os.ReadFile(filepath.Join(server.state.Dir, name))
			require.NoError(t, err)
			files[name] = raw
		}
		return files
	}
	beforeRefusal := stateFiles()
	other, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram, Client: new("codex")})
	require.ErrorContains(t, err, "The Architect is already running")
	assert.Equal(t, "architect_active", errorName(err))
	assert.Nil(t, other)
	assert.Equal(t, beforeRefusal, stateFiles(), "a refused attach writes no state file")
	reopened, err = Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	assert.Equal(t, managedID, reopened.Record.Agents[handle].Terminal)
	afterRefusal, err := reopened.AgentCredential(handle)
	require.NoError(t, err)
	assert.True(t, afterRefusal == credential, "the active Architect keeps its credential")
	managed, present := fakes.core.record(managedID)
	require.True(t, present)
	assert.Equal(t, hc.StateLive, managed.State)
	assert.NotContains(t, fakes.core.kills, managedID)

	// Failed inspection leaves the same binding. The editor can attach after
	// Core is reachable again and confirms the terminal is gone.
	fakes.core.mu.Lock()
	fakes.core.callErr = hc.ErrClosed
	fakes.core.mu.Unlock()
	other, err = server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram})
	require.Error(t, err)
	assert.Equal(t, "team_unavailable", errorName(err))
	assert.Nil(t, other)
	reopened, err = Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	assert.Equal(t, managedID, reopened.Record.Agents[handle].Terminal)
	fakes.core.mu.Lock()
	fakes.core.callErr = nil
	delete(fakes.core.terminals, managedID)
	fakes.core.mu.Unlock()

	attached, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram})
	require.NoError(t, err)
	assert.Equal(t, handle, attached.Handle)
	assert.False(t, attached.HasTerminal)
	assert.Equal(t, agentRecord{Role: "guide", Folder: record.Directory}, server.state.Record.Agents[handle])

	reopened, err = Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	assert.Empty(t, reopened.Record.Agents[handle].Terminal)

	// A failed RestartRole clears the retired managed guide terminal so stale
	// addresses cannot survive after removeManagedWorkerTerminals removes it.
	require.NoError(t, restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{
		Role: "guide",
	}))
	assert.Equal(t, "t3", server.state.Record.Agents[handle].Terminal)
	fakes.core.mu.Lock()
	fakes.core.runErr = errors.New("launch refused")
	fakes.core.mu.Unlock()
	require.Error(t, restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{
		Role: "guide", ManagedTerminalIDs: []string{"t3"},
	}))
	assert.Empty(t, server.state.Record.Agents[handle].Terminal)
	reopened, err = Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	assert.Empty(t, reopened.Record.Agents[handle].Terminal)
	fakes.core.mu.Lock()
	fakes.core.runErr = nil
	fakes.core.mu.Unlock()

	// Terminal stream reconciliation clears the persisted guide terminal on
	// Finished, LabelsChanged (removing managed label), and Snapshot (absent).
	require.NoError(t, restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{
		Role: "guide", ManagedTerminalIDs: []string{"t3"},
	}))
	assert.Equal(t, "t4", server.state.Record.Agents[handle].Terminal)
	server.reconcileManagedTerminalEvent(t.Context(), hc.Event{Terminal: "t4", Change: hc.Finished{}}, record.ID)
	assert.Empty(t, server.state.Record.Agents[handle].Terminal)

	require.NoError(t, restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{
		Role: "guide", ManagedTerminalIDs: []string{"t4"},
	}))
	assert.Equal(t, "t5", server.state.Record.Agents[handle].Terminal)
	server.reconcileManagedTerminalEvent(t.Context(), hc.Event{
		Terminal: "t5",
		Change:   hc.LabelsChanged{Labels: map[string]string{labelProject: record.ID, labelRole: "guide"}},
	}, record.ID)
	assert.Empty(t, server.state.Record.Agents[handle].Terminal)

	require.NoError(t, restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{
		Role: "guide", ManagedTerminalIDs: []string{"t5"},
	}))
	assert.Equal(t, "t6", server.state.Record.Agents[handle].Terminal)
	snapshot := hc.Snapshot{}
	server.team.observed.applyTerminals(snapshot, record.ID)
	fakes.core.mu.Lock()
	fakes.core.callErr = hc.ErrClosed
	fakes.core.mu.Unlock()
	server.reconcileManagedTerminalInventory(t.Context())
	assert.Equal(t, "t6", server.state.Record.Agents[handle].Terminal, "an unavailable lookup preserves the address")

	fakes.core.mu.Lock()
	fakes.core.callErr = nil
	delete(fakes.core.terminals, "t6")
	fakes.core.mu.Unlock()
	server.reconcileManagedTerminalInventory(t.Context())
	assert.Empty(t, server.state.Record.Agents[handle].Terminal)

	// RecordStoppedManagedTerminals reloads project.json so CLI stop
	// paths never clobber fields saved by the server after Discover.
	stale, err := Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	require.NoError(t, restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{Role: "guide", ManagedTerminalIDs: []string{"t6"}, Choice: &genhighbay.RoleAgentModel{Client: "codex", Program: "/bin/codex"}}))
	assert.Equal(t, "t7", server.state.Record.Agents[handle].Terminal)
	ended, found := fakes.core.record("t7")
	require.True(t, found)
	require.NoError(t, stale.RecordStoppedManagedTerminals([]hc.Terminal{ended}))
	reopened, err = Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	assert.Empty(t, reopened.Record.Agents[handle].Terminal)
	assert.Equal(t, server.state.Record.SavedChoices, reopened.Record.SavedChoices,
		"recording the end must preserve fields saved after Discover")

	// The subscriber can miss a relabeling while the terminal keeps running.
	require.NoError(t, restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{
		Role: "guide", ManagedTerminalIDs: []string{"t7"},
	}))
	require.Equal(t, "t8", managedGuideAddress(server))
	relabeled, err := fakes.core.Label(t.Context(), "t8", map[string]string{labelManaged: ""})
	require.NoError(t, err)
	require.Equal(t, hc.StateLive, relabeled.State)
	server.reconcileManagedTerminalInventory(t.Context())
	assert.Empty(t, server.state.Record.Agents[handle].Terminal,
		"a live terminal that no longer belongs to the managed guide loses its saved address")

	// An attach could save a terminal on a machine this core added. That
	// address binds nothing here, and its absence proves no end.
	require.NoError(t, server.state.bindAgentSession(handle, "studio/t3"))
	_, roles := server.currentTeam()
	guide, found := guideRole(roles)
	require.True(t, found)
	assert.Empty(t, guide.ManagedTerminal, "a terminal on another machine is not this server's")
	server.reconcileManagedTerminalInventory(t.Context())
	_, roles = server.currentTeam()
	guide, found = guideRole(roles)
	require.True(t, found)
	assert.False(t, guide.ManagedStopped, "nothing on this machine ended")

	// While herdr-core cannot be reached, only a binding on this machine
	// keeps a session outside Herdr from attaching as the Architect.
	fakes.core.mu.Lock()
	fakes.core.dialErr = errors.New("hc is not installed")
	fakes.core.mu.Unlock()
	fakes.core.drop()
	outside := &genproject.AttachGuidePayload{ProgramID: attachingProgram, Client: new("codex")}
	_, err = server.AttachGuide(teamContext(server.state), outside)
	require.NoError(t, err, "a terminal on another machine does not block the attach")
	assert.Empty(t, server.state.Record.Agents[handle].Terminal, "the attach replaces its address")
	require.NoError(t, server.state.bindAgentSession(handle, "t8"))
	_, err = server.AttachGuide(teamContext(server.state), outside)
	var unavailable *genproject.TeamUnavailable
	require.ErrorAs(t, err, &unavailable, "a binding on this machine survives a failed Core inspection")
	assert.Equal(t, "hc", unavailable.Cause)
	assert.Equal(t, "t8", server.state.Record.Agents[handle].Terminal)

	// The discoverable record still stores only the managed guide binding.
	assert.NoError(t, validateAgent(handle, agentRecord{Role: "guide", Folder: record.Directory, Terminal: "t-12"}))
	assert.Error(t, validateAgent("builder-1", agentRecord{Role: "builder", Folder: record.Directory, Terminal: "t-12"}))
	assert.Error(t, validateAgent("skeptic-1", agentRecord{Role: "skeptic", Folder: record.Directory, Terminal: "t-12"}))
	assert.Error(t, validateAgent(handle, agentRecord{Role: "guide", Folder: record.Directory, Terminal: "bad term"}))
	assert.Error(t, validateAgent(handle, agentRecord{Role: "guide", Folder: record.Directory, Terminal: "bad\nterm"}))
}

// TestManagedGuideTerminalSurvivesCoreRecovery follows the Lost and Restarted
// records in Core's lost_kept_terminal_restarts_in_place_in_its_last_folder.
// A loss is recoverable even when the subscription reconnects during it.
func TestManagedGuideTerminalSurvivesCoreRecovery(t *testing.T) {
	for _, useSnapshot := range []bool{false, true} {
		name := "events"
		if useSnapshot {
			name = "reconnect snapshots"
		}
		t.Run(name, func(t *testing.T) {
			server, fakes := teamServer(t)
			user := userContext(server.state)
			require.NoError(t, server.StartRole(user, &genhighbay.StartTeamRolePayload{Role: "guide"}))
			require.Len(t, fakes.core.runs, 1)
			terminal, found := fakes.core.record(fakes.core.runs[0].address)
			require.True(t, found)
			handle := terminal.Labels["chorus.handle"]
			record, _ := server.currentTeam()
			observeCore(t, server, fakes)

			apply := func(terminal hc.Terminal, change hc.Change) {
				t.Helper()
				fakes.core.add(terminal)
				if useSnapshot {
					server.team.observed.terminalsLost()
					observeCore(t, server, fakes)
					server.reconcileManagedTerminalInventory(t.Context())
				} else {
					event := hc.Event{Terminal: terminal.Address, Change: change}
					server.team.observed.applyTerminals(event, record.ID)
					server.reconcileManagedTerminalEvent(t.Context(), event, record.ID)
				}
			}
			for _, foreground := range []string{"/bin/claude", "-zsh"} {
				originalPID := terminal.PID
				terminal.PID, terminal.Foreground, terminal.Reason = 0, nil, "holder_lost"
				apply(terminal, hc.Lost{End: hc.CloseReason{Reason: terminal.Reason}})
				saved, err := Open(server.state.Dir)
				require.NoError(t, err)
				assert.Equal(t, terminal.Address, saved.Record.Agents[handle].Terminal)
				state := roleOf(t, server, "guide")
				assert.Equal(t, "starting", state.State)
				assert.EqualValues(t, "running", state.Availability)

				terminal.PID, terminal.Reason = originalPID+1, ""
				apply(terminal, hc.Restarted{Terminal: terminal})
				terminal.Foreground = &hc.Foreground{Argv: []string{foreground}}
				apply(terminal, hc.ForegroundChanged{Foreground: terminal.Foreground})
				state = roleOf(t, server, "guide")
				if foreground == "-zsh" {
					assert.EqualValues(t, "stopped", state.Availability)
				} else {
					assert.EqualValues(t, "running", state.Availability)
				}
			}
		})
	}
}

// ensureSkepticForTest exercises the real terminal start with a saved review supplied by the test.
func ensureSkepticForTest(server *Server, ctx context.Context) error {
	return server.EnsureSkeptic(ctx, func(_ context.Context, start func() error) error {
		return start()
	})
}

// TestEnsureSkepticChecksTerminalLessReviewer keeps a registered reviewer
// when Chorus cannot confirm its connection or already has its listener.
func TestEnsureSkepticChecksTerminalLessReviewer(t *testing.T) {
	server, fakes := teamServer(t)
	fixtureAssignments(server, false)
	record, roles := server.currentTeam()
	skeptic := server.skeptic(record, roles)
	_, err := registerTestAgent(server, skeptic.Handle, skeptic.Role, skeptic.Folder)
	require.NoError(t, err)
	observeCore(t, server, fakes)
	fakes.chorus.fail(context.DeadlineExceeded)
	server.team.observed.chorusRead(nil, false)
	unavailable := roleOf(t, server, "skeptic")
	require.Equal(t, genhighbay.RoleAvailability("unknown"), unavailable.Availability)
	require.NotNil(t, unavailable.ReviewDelivery)
	require.Equal(t, genhighbay.ReviewDelivery("unknown"), *unavailable.ReviewDelivery)
	require.Equal(t, "team_unavailable", errorName(ensureSkepticForTest(server, t.Context())))
	require.Empty(t, fakes.core.runs)

	channel := "#" + record.Team
	fakes.chorus.fail(nil)
	for _, agent := range []*genchorus.Agent{nil, {Handle: skeptic.Handle, LastSeenUnix: server.now().Unix(), Channels: []string{channel}}} {
		fakes.chorus.set(func(view *genchorus.SwarmView) {
			view.Agents = nil
			if agent != nil {
				view.Agents = []*genchorus.Agent{agent}
			}
		})
		observeChorus(t, server, fakes)
		role := roleOf(t, server, "skeptic")
		require.Equal(t, genhighbay.RoleAvailability("unknown"), role.Availability)
		require.NotNil(t, role.ReviewDelivery)
		require.Equal(t, genhighbay.ReviewDelivery("unconfirmed"), *role.ReviewDelivery)
		ensureErr := ensureSkepticForTest(server, t.Context())
		require.Equal(t, "conflict", errorName(ensureErr))
		assert.Contains(t, ensureErr.Error(), "Reconnect the existing Skeptic")
		assert.Contains(t, ensureErr.Error(), "unused shell")
		require.Equal(t, "conflict", errorName(server.StartRole(userContext(server.state), &genhighbay.StartTeamRolePayload{Role: "skeptic"})))
		require.Equal(t, "conflict", errorName(restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{
			Role: "skeptic",
		})))
		require.Empty(t, fakes.core.runs)
	}
	question, err := server.AskPersonQuestion(t.Context(), "skeptic", skeptic.Handle, "Which interval?", "", projectSubject())
	require.NoError(t, err)
	posted, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
		To: "skeptic", Text: "Use calendar days.", ReplyTo: &question.Message.Seq,
	}, nil)
	require.NoError(t, err)
	require.Contains(t, posted.Text, "Use calendar days.")
	require.Empty(t, fakes.core.runs, "saving a reply cannot start an unconfirmed reviewer")
	pending, err := server.PendingPersonAnswers(t.Context(), skeptic.Handle)
	require.NoError(t, err)
	require.Len(t, pending, 1)

	fakes.chorus.set(func(view *genchorus.SwarmView) {
		view.Agents = []*genchorus.Agent{{Handle: skeptic.Handle, Channels: []string{channel}, WatchingOnThisServer: true}}
	})
	// The start rechecks Chorus even when the page last saw a dormant reviewer.
	require.NoError(t, ensureSkepticForTest(server, t.Context()))
	require.Empty(t, fakes.core.runs)
	observeChorus(t, server, fakes)
	role := roleOf(t, server, "skeptic")
	require.Equal(t, genhighbay.RoleAvailability("connected"), role.Availability)
	require.NotNil(t, role.ReviewDelivery)
	require.Equal(t, genhighbay.ReviewDelivery("subscribed"), *role.ReviewDelivery)
	answer, err := server.TakePersonAnswers(t.Context(), skeptic.Handle)
	require.NoError(t, err)
	require.Equal(t, pending, answer)
	require.Equal(t, question.QuestionID, answer[0].QuestionID)
	again, err := server.TakePersonAnswers(t.Context(), skeptic.Handle)
	require.NoError(t, err)
	require.Empty(t, again)
}

// TestFirstSkepticLaunchKeepsExactRefusal distinguishes preparation, a
// definite Core refusal before spawn, and a lost reply after a possible spawn.
func TestFirstSkepticLaunchKeepsExactRefusal(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want genhighbay.RoleAvailability
	}{
		{name: "Core rejects before starting", err: &hc.KindError{Kind: "invalid_params"}, want: "stopped"},
		{name: "Core reply is lost", err: hc.ErrClosed, want: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			fixtureAssignments(server, false)
			record, roles := server.currentTeam()
			skeptic := server.skeptic(record, roles)
			buildCommand := server.team.dependencies.AgentCommand
			server.team.dependencies.AgentCommand = func(*genhighbay.RoleAgentChoice, []string, string) ([]string, error) {
				return nil, errors.New("invalid first launch choice")
			}
			require.Error(t, ensureSkepticForTest(server, t.Context()))
			existing, current := server.currentTeam()
			require.False(t, server.skeptic(existing, current).Registered)
			server.team.dependencies.AgentCommand = buildCommand

			fakes.core.runErr = tc.err
			require.Equal(t, "team_unavailable", errorName(ensureSkepticForTest(server, t.Context())))
			require.Empty(t, fakes.core.runs)
			credential, err := readCredential(server.state.AgentFile(skeptic.Handle))
			require.NoError(t, err)
			observeCore(t, server, fakes)
			observeChorus(t, server, fakes)
			require.Equal(t, tc.want, roleOf(t, server, "skeptic").Availability)
			fakes.core.runErr = nil

			channel := "#" + record.Team
			fakes.chorus.set(func(view *genchorus.SwarmView) {
				view.Agents = []*genchorus.Agent{{Handle: skeptic.Handle, Channels: []string{channel}}}
			})
			require.Equal(t, "conflict", errorName(ensureSkepticForTest(server, t.Context())))
			require.Empty(t, fakes.core.runs, "a dormant Chorus registration could still own the name")
			fakes.chorus.set(func(view *genchorus.SwarmView) { view.Agents = nil })
			if tc.want == "unknown" {
				require.Equal(t, "conflict", errorName(ensureSkepticForTest(server, t.Context())))
				require.Empty(t, fakes.core.runs)
				return
			}
			// A listener can reconnect after the first read while Highbay
			// prepares the retry. The existing session can receive the review.
			agentEnv := server.team.dependencies.AgentEnv
			server.team.dependencies.AgentEnv = func(ctx context.Context, state *State) (map[string]string, error) {
				fakes.chorus.set(func(view *genchorus.SwarmView) {
					view.Agents = []*genchorus.Agent{{
						Handle: skeptic.Handle, Channels: []string{channel}, WatchingOnThisServer: true,
					}}
				})
				return agentEnv(ctx, state)
			}
			require.NoError(t, ensureSkepticForTest(server, t.Context()))
			require.Zero(t, len(fakes.core.runs), "the retry leaves the reconnected reviewer in place")
			server.team.dependencies.AgentEnv = agentEnv
			fakes.chorus.set(func(view *genchorus.SwarmView) { view.Agents = nil })
			require.NoError(t, ensureSkepticForTest(server, t.Context()))
			require.Len(t, fakes.core.runs, 1)
			saved, err := readCredential(server.state.AgentFile(skeptic.Handle))
			require.NoError(t, err)
			require.Equal(t, credential, saved, "retry keeps the original credential")
		})
	}
}

// TestSkepticRetryReadsExactStopAfterReopening checks old records whose
// retirement could mean a takeover or lost launch reply. It also checks that
// a verified stop survives reopening and a subsequent definite Run refusal.
func TestSkepticRetryReadsExactStopAfterReopening(t *testing.T) {
	for _, tc := range []struct {
		name    string
		legacy  bool
		program string
	}{
		{name: "earlier user-owned takeover", legacy: true},
		{name: "earlier indeterminate managed launch", legacy: true, program: managedProgramPrefix + strings.Repeat("a", 64)},
		{name: "confirmed end survives a refused launch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			fixtureAssignments(server, false)
			require.NoError(t, ensureSkepticForTest(server, t.Context()))
			skeptic := roleOf(t, server, "skeptic")
			terminal, found := fakes.core.record("t1")
			require.True(t, found)
			ended, err := fakes.core.Kill(t.Context(), terminal.Address)
			require.NoError(t, err)
			require.NoError(t, fakes.core.Remove(t.Context(), terminal.Address))
			server.reconcileManagedTerminalEvent(t.Context(),
				hc.Event{Terminal: ended.Address, Change: hc.Removed{}}, server.state.Record.ID)
			require.NoError(t, server.Close())
			if tc.legacy {
				// Older Highbay wrote retired without a terminal in either case.
				// Neither gave a later reader a terminal whose end it could verify.
				legacy := map[string]managedAgentSession{skeptic.Handle: {Retired: true, Program: tc.program}}
				require.NoError(t, writeJSON(filepath.Join(server.state.Dir, managedSessionsName), legacy, server.state.syncFolder))
			}
			saved, err := Discover(filepath.Dir(server.state.Dir), server.state.Record.Directory)
			require.NoError(t, err)
			reopened, err := NewServer(saved, func() {}, server.team.dependencies)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
			fixtureAssignments(reopened, false)
			observeCore(t, reopened, fakes)
			if tc.legacy {
				require.Equal(t, genhighbay.RoleAvailability("unknown"), roleOf(t, reopened, "skeptic").Availability)
				require.Equal(t, "conflict", errorName(ensureSkepticForTest(reopened, t.Context())))
				require.Len(t, fakes.core.runs, 1)
				return
			}
			require.Equal(t, genhighbay.RoleAvailability("stopped"), roleOf(t, reopened, "skeptic").Availability)
			beforeRefusal := saved.sessions[skeptic.Handle]
			fakes.core.runErr = &hc.KindError{Kind: "invalid_params", Message: "refused before start"}
			require.Equal(t, "team_unavailable", errorName(ensureSkepticForTest(reopened, t.Context())))
			assert.Equal(t, genhighbay.RoleAvailability("stopped"), roleOf(t, reopened, "skeptic").Availability)
			afterRefusal, err := Discover(filepath.Dir(saved.Dir), saved.Record.Directory)
			require.NoError(t, err)
			require.NoError(t, afterRefusal.loadManagedSessions())
			assert.Equal(t, beforeRefusal, afterRefusal.sessions[skeptic.Handle])
			fakes.core.runErr = nil
			require.NoError(t, ensureSkepticForTest(reopened, t.Context()))
			observeCore(t, reopened, fakes)
			require.Equal(t, genhighbay.RoleAvailability("running"), roleOf(t, reopened, "skeptic").Availability)
		})
	}
}

// TestEnsureSkepticAndDistinctFamilySelection verifies that EnsureSkeptic
// registers the read-only skeptic in the project folder, prefers a distinct
// client family from the saved guide choice (falling back to the sole installed
// family when only one exists), wakes @skeptic in Chorus on pending Studio
// reviews, and starts a missing skeptic when messaged directly.
func TestEnsureSkepticAndDistinctFamilySelection(t *testing.T) {
	t.Run("a lost reviewer and its recovered shell do not confirm an end", func(t *testing.T) {
		server, fakes := teamServer(t)
		fixtureAssignments(server, false)
		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		require.Len(t, fakes.core.runs, 1)
		terminal, found := fakes.core.record(fakes.core.runs[0].address)
		require.True(t, found)
		observeCore(t, server, fakes)
		project := server.state.Record.ID
		event := hc.Event{Terminal: terminal.Address, Change: hc.Lost{End: hc.CloseReason{Reason: "holder_lost"}}}
		terminal.PID, terminal.Reason = 0, "holder_lost"
		fakes.core.add(terminal)
		server.team.observed.applyTerminals(event, project)
		server.reconcileManagedTerminalEvent(t.Context(), event, project)
		assert.Equal(t, "starting", roleOf(t, server, "skeptic").State)
		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		assert.Len(t, fakes.core.runs, 1)

		// Seeing a shell at the recovered address cannot rule out a
		// reviewer attached outside the foreground.
		terminal.PID, terminal.Reason = 42, ""
		terminal.Foreground = &hc.Foreground{Argv: []string{"-zsh"}}
		fakes.core.add(terminal)
		observeCore(t, server, fakes)
		assert.EqualValues(t, "unknown", roleOf(t, server, "skeptic").Availability)
		assert.Equal(t, "conflict", errorName(ensureSkepticForTest(server, t.Context())))
		assert.Len(t, fakes.core.runs, 1)

		terminal.State, terminal.Reason, terminal.Foreground = hc.StateFinished, "exited", nil
		fakes.core.add(terminal)
		observeCore(t, server, fakes)
		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		assert.Len(t, fakes.core.runs, 2)
	})

	t.Run("prefers distinct family from saved guide even when guide uses claude", func(t *testing.T) {
		server, fakes := teamServer(t)
		fixtureAssignments(server, false)

		_, err := server.StartAgents(userContext(server.state), map[string]*genhighbay.RoleAgentChoice{
			"guide": {Client: "claude", Program: "/bin/claude"},
		})
		require.NoError(t, err)
		require.Len(t, fakes.core.runs, 1)

		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		require.Len(t, fakes.core.runs, 2)
		skepticRun := fakes.core.runs[1]
		skepticHandle := teamName("skeptic", server.state.Record.ID)
		assert.Equal(t, "skeptic", skepticRun.Labels[labelRole])
		assert.Equal(t, server.state.SkepticDir(), skepticRun.Cwd)
		assert.Equal(t, "/bin/codex", skepticRun.Argv[0], "skeptic must choose codex when guide already uses claude")
		assert.Equal(t, agentRecord{Role: "skeptic", Folder: server.state.SkepticDir()}, server.state.Record.Agents[skepticHandle])
		assert.NotContains(t, server.state.Record.SavedChoices, "skeptic")

		// Discover from inside SkepticDir resolves back to the owning project State.
		discovered, err := Discover(filepath.Dir(server.state.Dir), server.state.SkepticDir())
		require.NoError(t, err)
		assert.Equal(t, server.state.Record.ID, discovered.Record.ID)

		// Repeated EnsureSkeptic leaves the running skeptic untouched.
		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		assert.Len(t, fakes.core.runs, 2)
	})

	t.Run("prefers distinct family when guide attached via AttachGuide even over older saved choice", func(t *testing.T) {
		server, fakes := teamServer(t)
		fixtureAssignments(server, false)
		server.state.mu.Lock()
		server.state.Record.SavedChoices = map[string]roleChoice{
			"guide": {Client: "codex", Program: "/bin/codex", Permission: checksOn()},
		}
		server.state.mu.Unlock()

		claudeClient := "claude"
		_, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{
			ProgramID: attachingProgram,
			Client:    &claudeClient,
		})
		require.NoError(t, err)

		cp, err := newControlPlaneFixture(controlplane.Options{
			CardsDir: server.state.CardsDir(), WorkspaceDir: server.state.Record.Directory,
			Team: &controlplane.TeamBinding{Owner: server.state.Record.Owner, Service: server},
		})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, cp.Close()) })
		snapBefore, err := cp.GetTeam(userContext(server.state))
		require.NoError(t, err)
		require.NoError(t, genhighbay.ValidateTeamSnapshotValue(snapBefore))
		require.NotNil(t, snapBefore.SavedChoices["guide"])
		assert.Equal(t, "codex", snapBefore.SavedChoices["guide"].Client, "saved guide preference must remain untouched")
		var guideRole *genhighbay.TeamRoleState
		for _, r := range snapBefore.Roles {
			if r.Role == "guide" {
				guideRole = r
			}
		}
		require.NotNil(t, guideRole)
		require.NotNil(t, guideRole.Choice)
		assert.Equal(t, snapBefore.SavedChoices["guide"].Client, guideRole.Choice.Client)
		assert.Equal(t, snapBefore.SavedChoices["guide"].Program, guideRole.Choice.Program)
		assert.Equal(t, &claudeClient, guideRole.AttachedClient)

		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		require.Len(t, fakes.core.runs, 1)
		assert.Equal(t, "/bin/codex", fakes.core.runs[0].Argv[0], "attached claude guide must cause EnsureSkeptic to pick codex")

		// Orphan skeptic-<id> directory for a removed project yields empty Record.ID without synthesizing project-<id>.
		orphanDir := filepath.Join(filepath.Dir(server.state.Dir), "skeptic-"+strings.Repeat("b", 64), ".highbay-skeptic")
		require.NoError(t, os.MkdirAll(orphanDir, 0o700))
		orphanState, err := Discover(filepath.Dir(server.state.Dir), orphanDir)
		require.NoError(t, err)
		assert.Empty(t, orphanState.Record.ID)
		assert.Empty(t, orphanState.Dir)
	})

	t.Run("indeterminate restart keeps the new Skeptic unresolved", func(t *testing.T) {
		server, fakes := teamServer(t)
		server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) {
			return controlplane.TeamAssignments{SkepticHasWork: true}, nil
		})
		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		skeptic := roleOf(t, server, "skeptic")
		server.team.observed.chorusRead(&genchorus.SwarmView{
			Agents: []*genchorus.Agent{{Handle: skeptic.Handle, LastSeenUnix: server.now().Unix()}},
		}, true)

		fakes.core.runErr = hc.ErrClosed
		user := userContext(server.state)
		assert.Equal(t, "team_unavailable", errorName(restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{
			Role: "skeptic", ManagedTerminalIDs: []string{"t1"},
		})))
		fakes.core.runErr = nil
		observeCore(t, server, fakes)

		unresolved := roleOf(t, server, "skeptic")
		assert.Equal(t, genhighbay.RoleAvailability("unknown"), unresolved.Availability)
		assert.Equal(t, "unknown", unresolved.State, "the earlier stop says nothing about the new launch")
		assert.False(t, unresolved.HasTerminal)
		require.Equal(t, "conflict", errorName(ensureSkepticForTest(server, t.Context())))
		require.Len(t, fakes.core.runs, 1)
	})

	t.Run("a live user-owned Skeptic keeps the assignment until Core confirms its end", func(t *testing.T) {
		server, fakes := teamServer(t)
		fixtureAssignments(server, false)
		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		skeptic := roleOf(t, server, "skeptic")
		terminal, found := fakes.core.record("t1")
		require.True(t, found)
		program := fakes.core.runs[0].Env[ManagedProgramEnv]
		require.True(t, validManagedProgramID(program))
		report := func(program, headline string) error {
			return server.RecordRoleProgress("skeptic", skeptic.Handle, program, terminal.Address,
				&genhighbay.TeamRoleProgress{Stage: "designing", Headline: headline}, nil)
		}
		require.NoError(t, report(program, "Reading the design"))
		terminal, err := fakes.core.Label(t.Context(), terminal.Address, map[string]string{labelManaged: ""})
		require.NoError(t, err)
		observeCore(t, server, fakes)
		server.reconcileManagedTerminalEvent(t.Context(), hc.Event{
			Terminal: terminal.Address, Change: hc.LabelsChanged{Labels: terminal.Labels, Record: &terminal},
		}, server.state.Record.ID)
		bindings := server.state.trackedTerminalBindings()
		require.Len(t, bindings, 1)
		assert.True(t, bindings[0].detached, "Highbay must not control a user-owned terminal")
		require.NoError(t, report(program, "Continuing in the user-owned terminal"))
		caller := controlplane.Principal{
			Kind: controlplane.CallerSkeptic, CallerID: skeptic.Handle, Terminal: terminal.Address,
		}
		_, err = fakes.core.Label(t.Context(), terminal.Address, map[string]string{"chorus.handle": ""})
		require.NoError(t, err)
		observeCore(t, server, fakes)
		assert.Nil(t, server.RecordRoleActivity(t.Context(), caller, "", "Unassigned terminal", nil))
		require.Equal(t, "conflict", errorName(ensureSkepticForTest(server, t.Context())))
		require.Len(t, fakes.core.runs, 1, "the missing label cannot authorize a new Skeptic")
		_, err = fakes.core.Label(t.Context(), terminal.Address, map[string]string{"chorus.handle": skeptic.Handle})
		require.NoError(t, err)
		observeCore(t, server, fakes)

		// The external Skeptic can receive its review when Highbay cannot
		// read launch options for a new coding agent.
		require.Equal(t, genhighbay.RoleAvailability("connected"), roleOf(t, server, "skeptic").Availability)
		installed := server.team.dependencies.InstalledAgents
		server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
			return nil, context.DeadlineExceeded
		}
		ensureErr := ensureSkepticForTest(server, t.Context())
		server.team.dependencies.InstalledAgents = installed
		require.NoError(t, ensureErr)
		assert.Len(t, fakes.core.runs, 1, "the review keeps the existing user-owned terminal")

		finish := server.RecordRoleActivity(t.Context(), caller, "", "Reviewing the design", nil)
		require.NotNil(t, finish, "the freshly started user-owned Skeptic can report")
		finish(controlplane.RoleStepRetain, "", "")
		require.NoError(t, report("", "Reviewing from the new session"))
		assert.Error(t, report(program, "Reporting from the previous session"))
		caller.Program = program
		assert.Nil(t, server.RecordRoleActivity(t.Context(), caller, "", "Previous work", nil))

		// Core's verified closure enables a new launch for the same review.
		ended, err := fakes.core.Kill(t.Context(), terminal.Address)
		require.NoError(t, err)
		server.reconcileManagedTerminalEvent(t.Context(), hc.Event{
			Terminal: ended.Address, Change: hc.Finished{},
		}, server.state.Record.ID)
		observeCore(t, server, fakes)
		require.Equal(t, genhighbay.RoleAvailability("stopped"), roleOf(t, server, "skeptic").Availability)
		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		require.Len(t, fakes.core.runs, 2)
	})

	t.Run("the channel terminal must be this reviewer process", func(t *testing.T) {
		server, fakes := teamServer(t)
		fixtureAssignments(server, false)
		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		terminal, found := fakes.core.record("t1")
		require.True(t, found)
		record, roles := server.currentTeam()
		skeptic := server.skeptic(record, roles)
		fakes.chorus.set(func(view *genchorus.SwarmView) {
			view.Agents = []*genchorus.Agent{{
				Handle: skeptic.Handle, Channels: []string{"#" + record.Team}, TerminalAvailable: true,
			}}
		})
		observeChorus(t, server, fakes)
		observeCore(t, server, fakes)
		state := roleOf(t, server, "skeptic")
		require.Equal(t, genhighbay.RoleAvailability("running"), state.Availability)
		require.NotNil(t, state.ReviewDelivery)
		assert.Equal(t, genhighbay.ReviewDelivery("joining"), *state.ReviewDelivery,
			"a Chorus update arriving before Core's process-start label stays joining on turn 0 rather than flashing reconnect or claiming subscribed")
		fakes.core.mu.Lock()
		updated := fakes.core.terminals[terminal.Address]
		updated.Status = &hc.Status{State: "idle"}
		updated.Reported = true
		fakes.core.terminals[terminal.Address] = updated
		fakes.core.mu.Unlock()
		observeCore(t, server, fakes)
		state = roleOf(t, server, "skeptic")
		require.NotNil(t, state.ReviewDelivery)
		assert.Equal(t, genhighbay.ReviewDelivery("unconfirmed"), *state.ReviewDelivery)
		_, err := fakes.core.Label(t.Context(), terminal.Address, map[string]string{
			"chorus.process-start": strconv.FormatUint(uint64(terminal.PID), 10) + ":fixture-identity",
		})
		require.NoError(t, err)
		observeCore(t, server, fakes)
		state = roleOf(t, server, "skeptic")
		require.NotNil(t, state.ReviewDelivery)
		assert.Equal(t, genhighbay.ReviewDelivery("subscribed"), *state.ReviewDelivery)
	})

	t.Run("falls back to sole installed family and posts unread review notice in Chorus", func(t *testing.T) {
		server, fakes := teamServer(t)
		server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
			return []InstalledAgent{{
				Option: &genhighbay.InstalledAgentOption{
					Client: "codex", Program: "/bin/codex", ModelSupported: true, LaunchOptionsStatus: "reported",
				},
			}}, nil
		}
		server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) {
			return controlplane.TeamAssignments{
				SkepticHasWork: true,
				Unread:         []controlplane.AssignmentGeneration{{Role: "skeptic", Generation: "rev-skeptic-1"}},
			}, nil
		})

		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		require.Len(t, fakes.core.runs, 1)
		assert.Equal(t, "/bin/codex", fakes.core.runs[0].Argv[0])

		record, _ := server.currentTeam()
		skepticHandle := teamName("skeptic", record.ID)
		channel := "#" + record.Team
		fakes.chorus.set(func(view *genchorus.SwarmView) {
			view.Agents = []*genchorus.Agent{{Handle: skepticHandle, Channels: []string{channel}}}
		})
		observeChorus(t, server, fakes)
		server.refreshAssignments(t.Context(), *server.team.assignments.Load())

		posts := fakes.chorus.posted()
		require.Len(t, posts, 1)
		assert.Contains(t, posts[0].Text, "@"+skepticHandle+" Highbay: design review is waiting.")
		assert.Contains(t, posts[0].Text, "Call get_skeptic_assignment: it names the exact change and revision you owe")
		assert.Contains(t, posts[0].Text, "the earlier revision in based_on")
		assert.Contains(t, posts[0].Text, "the defect repairs to verdict when the work is a recheck")
		assert.Contains(t, posts[0].Text, "submit_design_review")
		assert.Contains(t, posts[0].Text, "When no reviews remain, wait for the next assignment in Project channel.")
		assert.NotContains(t, posts[0].Text, "chorus watch")
	})

	t.Run("messaging @skeptic starts a missing skeptic and delivers the mention", func(t *testing.T) {
		server, fakes := teamServer(t)
		fixtureAssignments(server, false)

		msg, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
			To:   "skeptic",
			Text: "Double-check rollback confirmation timeout.",
		}, nil)
		require.NoError(t, err)
		require.Len(t, fakes.core.runs, 1)
		assert.Equal(t, "skeptic", fakes.core.runs[0].Labels[labelRole])
		assert.Contains(t, msg.Text, "@"+teamName("skeptic", server.state.Record.ID)+" Double-check rollback confirmation timeout.")
	})
}

// TestInstalledLaunchArgsFlowIntoManagedTerminals verifies that launch switches
// observed during the single installed-agent probe flow into managed terminal
// argv for each matching role, and that a failed probe refuses RestartRole
// before terminating the running agent.
func TestInstalledLaunchArgsFlowIntoManagedTerminals(t *testing.T) {
	server, fakes := teamServer(t)
	buildTeam(t, server)
	probes := 0
	var probeErr error
	server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
		return []InstalledAgent{
			{
				Option: &genhighbay.InstalledAgentOption{Client: "codex", Program: "/bin/codex", Title: "Codex"},
			},
			{
				Option: &genhighbay.InstalledAgentOption{Client: "claude", Program: "/bin/claude", Title: "Claude Code"},
			},
		}, nil
	}
	server.team.dependencies.CheckAgentOptions = func(_ context.Context, agent InstalledAgent) (InstalledAgent, error) {
		if agent.Option.Client == "claude" {
			return agent, errors.New("Claude Code did not report its options")
		}
		probes++
		assert.Equal(t, "codex", agent.Option.Client)
		if probeErr != nil {
			return agent, probeErr
		}
		agent.Option.LaunchOptionsStatus = "reported"
		agent.LaunchArgs = []string{"--no-daemon"}
		return agent, nil
	}

	_, err := server.StartAgents(userContext(server.state), map[string]*genhighbay.RoleAgentChoice{
		"guide": {Client: "codex", Program: "/bin/codex"},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, probes, "one installed-agent probe serves every role started together")
	require.Len(t, fakes.core.runs, 3)

	byRole := map[string]hc.RunRequest{}
	for _, run := range fakes.core.runs {
		byRole[run.Labels[labelRole]] = run.RunRequest
	}
	assert.Equal(t, []string{"/bin/codex", "--no-daemon", "--"}, byRole["guide"].Argv[:3])
	assert.Equal(t, []string{"/bin/codex", "--no-daemon", "--"}, byRole["builder"].Argv[:3])
	assert.Equal(t, []string{"/bin/claude", "--"}, byRole["test_writer"].Argv[:2])

	// A failed installed-agent probe during RestartRole must refuse before
	// killing the running managed terminal.
	probeErr = errors.New("codex help failed")
	err = restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{
		Role: "guide", ManagedTerminalIDs: []string{"t1"},
	})
	require.Error(t, err)
	assert.Equal(t, "unavailable", errorName(err))
	terminals, listErr := fakes.core.List(t.Context(), hc.ListRequest{All: true, Labels: map[string]string{labelRole: "guide"}})
	require.NoError(t, listErr)
	require.Len(t, terminals, 1)
	assert.Equal(t, hc.StateLive, terminals[0].State)
}

// TestAgentLaunchRetainsAChoiceWhenItsOptionsCannotBeChecked exercises the
// picker, preference save, launch, and the independent Skeptic fallback.
func TestAgentLaunchRetainsAChoiceWhenItsOptionsCannotBeChecked(t *testing.T) {
	server, fakes := teamServer(t)
	ctx := userContext(server.state)
	options := func() []*genhighbay.InstalledAgentOption {
		return []*genhighbay.InstalledAgentOption{
			{Client: "codex", Program: "/bin/codex", Title: "Codex", LaunchOptionsStatus: "unavailable"},
			{Client: "claude", Program: "/bin/claude", Title: "Claude Code", LaunchOptionsStatus: "unavailable"},
			{Client: "opencode", Program: "/bin/opencode", Title: "OpenCode", LaunchOptionsStatus: "unavailable"},
		}
	}
	catalogReads := 0
	server.team.dependencies.DiscoverAgents = func(context.Context) ([]*genhighbay.InstalledAgentOption, error) {
		catalogReads++
		return options(), nil
	}
	server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
		agents := options()
		return []InstalledAgent{{Option: agents[0]}, {Option: agents[1]}, {Option: agents[2]}}, nil
	}
	var probes []string
	codexAvailable := false
	server.team.dependencies.CheckAgentOptions = func(_ context.Context, agent InstalledAgent) (InstalledAgent, error) {
		probes = append(probes, agent.Option.Client)
		if agent.Option.Client == "codex" && !codexAvailable {
			return agent, context.DeadlineExceeded
		}
		agent.Option.LaunchOptionsStatus = "reported"
		return agent, nil
	}

	installed, err := server.ListInstalledAgents(ctx)
	require.NoError(t, err)
	require.Len(t, installed.Agents, 3)
	assert.Equal(t, "/bin/codex", installed.Agents[0].Program)
	assert.Zero(t, catalogReads, "installed choices must be available before catalog discovery")
	assert.Empty(t, probes, "presence does not check advertised switches")

	first, err := server.ListAgentOptions(ctx)
	require.NoError(t, err)
	require.Len(t, first.Agents, 3)
	assert.Equal(t, "unavailable", first.Agents[0].LaunchOptionsStatus)
	codex := first.SuggestedChoices["guide"]
	require.NotNil(t, codex)
	require.Equal(t, "codex", codex.Client)
	assert.Equal(t, codex, installed.SuggestedChoices["guide"])
	refreshed, err := server.ListAgentOptions(ctx)
	require.NoError(t, err)
	assert.Equal(t, codex, refreshed.SuggestedChoices["guide"])

	err = server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide", Choice: codex})
	require.ErrorContains(t, err, "Codex did not respond when Highbay checked its launch options. Try again.")
	assert.Equal(t, "unavailable", errorName(err))
	assert.Equal(t, []string{"codex"}, probes)
	assert.Empty(t, fakes.core.runs)

	claude := &genhighbay.RoleAgentChoice{Client: "claude", Program: "/bin/claude"}
	unsupported := *claude
	model := "expected-model"
	unsupported.Model = &model
	err = server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide", Choice: &unsupported})
	require.Error(t, err)
	assert.Equal(t, "unprocessable", errorName(err))
	assert.Equal(t, []string{"codex", "claude"}, probes)
	assert.Empty(t, fakes.core.runs)

	save, err := server.PrepareAgentModels(ctx, map[string]*genhighbay.RoleAgentModel{
		"guide": {Client: claude.Client, Program: claude.Program},
	})
	require.NoError(t, err)
	require.NoError(t, save())
	require.NoError(t, server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide", Choice: claude}))
	assert.Equal(t, []string{"codex", "claude"}, probes, "a standard non-Codex launch needs no option probe")
	require.Len(t, fakes.core.runs, 1)
	assert.Equal(t, "/bin/claude", fakes.core.runs[0].Argv[0])

	err = ensureSkepticForTest(server, ctx)
	require.ErrorContains(t, err, "Codex did not respond")
	assert.Equal(t, "team_unavailable", errorName(err))
	assert.Equal(t, []string{"codex", "claude", "codex"}, probes)
	assert.Len(t, fakes.core.runs, 1, "a timed-out independent choice must not switch to another client")

	codexAvailable = true
	require.NoError(t, ensureSkepticForTest(server, ctx))
	assert.Equal(t, []string{"codex", "claude", "codex", "codex"}, probes)
	require.Len(t, fakes.core.runs, 2)
	assert.Equal(t, "/bin/codex", fakes.core.runs[1].Argv[0])
}
