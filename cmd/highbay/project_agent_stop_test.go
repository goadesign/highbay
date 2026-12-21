// These tests reopen project state after each CLI path that ends an agent.
package main

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/uxplayer/teamfixture"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCLIStopsRememberManagedArchitect checks the saved binding and the
// availability the next server reports while Chorus still sees the old watch.
func TestCLIStopsRememberManagedArchitect(t *testing.T) {
	for _, command := range []string{"stop", "upgrade", "down"} {
		t.Run(command, func(t *testing.T) {
			t.Chdir(t.TempDir())
			ctx := t.Context()
			runtime := testProjectRuntimeAt(t.TempDir())
			state, err := runtime.admitAndDiscover(ctx, ".")
			require.NoError(t, err)
			lock, err := state.StartLock(ctx)
			require.NoError(t, err)
			_, initErr := state.Initialize("uid:test")
			require.NoError(t, lock.Close())
			require.NoError(t, initErr)

			team := teamfixture.New()
			server, err := project.NewServer(state, func() {}, team.Dependencies(ctx))
			require.NoError(t, err)
			require.NoError(t, server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}))
			snapshot, err := server.ReadTeam(ctx)
			require.NoError(t, err)
			require.Len(t, snapshot.Roles, 1)
			handle := snapshot.Roles[0].Handle
			terminal, found := team.Terminal(handle)
			require.True(t, found)
			require.Equal(t, terminal.Address, state.Record.Agents[handle].Terminal)
			require.NoError(t, server.Close())
			terminal.CreatedMS = uint64(time.Now().Add(-2 * time.Minute).UnixMilli())
			var events []string
			core := &fakeHerdrDownClient{events: &events, terminals: []hc.Terminal{terminal}}
			runtime.stopHerdr = func(context.Context) (herdrDownClient, error) { return core, nil }

			switch command {
			case "stop":
				require.NoError(t, runtime.stopProject(ctx, state, io.Discard))
			case "upgrade":
				build := strings.Repeat("0", 64)
				refusal := &genproject.UpgradeStopRefusal{Name: "upgrade_blocked", Cause: "agent_state_unknown"}
				stopped, _ := serveUpgradeFixture(t, state, build, strings.Repeat("a", 64), refusal, refusal, nil)
				identity, err := projectClient(state).Identity(ctx)
				require.NoError(t, err)
				startLock, err := state.StartLock(ctx)
				require.NoError(t, err)
				// The first attempt names the silent agent; the second closes
				// the terminal the person agreed to close.
				silent, _, err := runtime.stopForUpgrade(ctx, state, projectClient(state), identity, nil)
				require.ErrorIs(t, err, errSilentAgentsUnanswered)
				_, ended, err := runtime.stopForUpgrade(ctx, state, projectClient(state), identity, silent)
				require.NoError(t, startLock.Close())
				require.NoError(t, err)
				require.Len(t, ended, 1)
				require.Contains(t, events, "hc.kill:"+terminal.Address)
				select {
				case <-stopped:
				default:
					t.Fatal("the older project server is still running")
				}
			case "down":
				require.NoError(t, cleanStoppedProjectTerminals(ctx, state, core, []hc.Terminal{terminal}, make(map[string]bool)))
			}
			require.Empty(t, core.terminals)
			team.RemoveTerminal(terminal.Address)

			reopened, err := project.Discover(filepath.Dir(state.Dir), state.Record.Directory)
			require.NoError(t, err)
			require.Empty(t, reopened.Record.Agents[handle].Terminal, "the CLI releases the saved address")
			deps := team.Dependencies(ctx)
			deps.DialTerminals = func(context.Context) (project.TeamTerminals, error) { return nil, hc.ErrClosed }
			next, err := project.NewServer(reopened, func() {}, deps)
			require.NoError(t, err)
			observation, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			assignments := func(context.Context) (controlplane.TeamAssignments, error) {
				return controlplane.TeamAssignments{}, nil
			}
			go func() { done <- next.Supervise(observation, assignments, make(chan struct{}, 1)) }()
			t.Cleanup(func() {
				cancel()
				assert.NoError(t, <-done)
				assert.NoError(t, next.Close())
			})
			require.Eventually(t, func() bool {
				observed, err := next.ReadTeam(ctx)
				return err == nil && observed.ChorusStatus == "connected" && len(observed.Roles) == 1
			}, time.Second, 10*time.Millisecond, "the next server sees the orphaned Chorus watch")
			observed, err := next.ReadTeam(ctx)
			require.NoError(t, err)
			require.Len(t, observed.Roles, 1)
			assert.Equal(t, genhighbay.RoleAvailability("unknown"), observed.Roles[0].Availability,
				"the ended Architect's orphaned watch cannot prove that an editor attached")
		})
	}
}
