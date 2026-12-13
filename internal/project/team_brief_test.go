// These tests exercise the service responsible for waking the Architect.
package project

import (
	"context"
	"strings"
	"testing"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

			require.NoError(t, server.WakeArchitect(userContext(server.state), "change-1", nil))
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

// TestReplaceArchitectRecoversUnopenedBrief proves the replacement receives
// the previously launched request only while it remains unopened.
func TestReplaceArchitectRecoversUnopenedBrief(t *testing.T) {
	server, fakes := teamServer(t)
	ctx := userContext(server.state)
	task := controlplane.ArchitectTask{Kind: controlplane.ArchitectBrief, ChangeID: "change-1"}
	server.BindArchitectTaskReader(func(context.Context) (controlplane.ArchitectTask, error) { return task, nil })
	require.NoError(t, server.WakeArchitect(ctx, task.ChangeID, nil))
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
	require.NoError(t, server.WakeArchitect(ctx, task.ChangeID, nil))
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
// migration through a terminal stop before the Architect opens the task.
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
				_, _, err := server.wakeArchitect(ctx, task, nil)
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
	_, _, err := server.wakeArchitect(userContext(server.state), controlplane.ArchitectTask{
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
