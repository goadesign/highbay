// This file tests that the team view shows what project.json holds after a
// team setting's save to it fails partway.
package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTeamSettingsFollowTheSavedRecord dismisses a notice, saves a role
// choice, sets the builder limit and saves the team name, each through a
// project.json save that fails. A save that left the
// file as it was changes nothing: the team view and the reopened record both
// lack the change. A save that replaced the file but could not sync its
// folder is refused too, yet the team view and the reopened record both show
// the change, because every reader of project.json already sees it.
func TestTeamSettingsFollowTheSavedRecord(t *testing.T) {
	t.Parallel()
	const (
		notice = "single_agent_family"
		limit  = 2
		team   = "renamed-team"
	)
	writers := []struct {
		name string
		// write changes the setting through its owning writer.
		write func(context.Context, *Server) error
		// shown reports whether a team snapshot or a record holds the change.
		shown func(*genhighbay.TeamSnapshot, Record) (live, saved bool)
	}{
		{
			name: "dismissed notice",
			write: func(ctx context.Context, server *Server) error {
				return server.DismissNotice(ctx, notice)
			},
			shown: func(team *genhighbay.TeamSnapshot, record Record) (bool, bool) {
				return slices.Contains(team.DismissedNotices, notice),
					slices.Contains(record.DismissedNotices, notice)
			},
		},
		{
			name: "saved choice",
			write: func(ctx context.Context, server *Server) error {
				return server.saveChoices(ctx, map[string]*genhighbay.RoleAgentChoice{
					"builder": {Client: "codex", Program: "codex"},
				})
			},
			shown: func(team *genhighbay.TeamSnapshot, record Record) (bool, bool) {
				_, live := team.SavedChoices["builder"]
				_, saved := record.SavedChoices["builder"]
				return live, saved
			},
		},
		{
			name: "builder limit",
			write: func(ctx context.Context, server *Server) error {
				return server.SaveParallelBuilderLimit(ctx, limit)
			},
			shown: func(snapshot *genhighbay.TeamSnapshot, record Record) (bool, bool) {
				return snapshot.MaxParallelBuilders == limit, record.MaxParallelBuilders == limit
			},
		},
		{
			name: "team name",
			write: func(ctx context.Context, server *Server) error {
				return server.saveTeamName(ctx, team)
			},
			shown: func(snapshot *genhighbay.TeamSnapshot, record Record) (bool, bool) {
				return snapshot.Team == team, record.Team == team
			},
		},
	}
	for _, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			state := testState(t)
			// failSync makes syncing the state folder fail after a file in
			// it was replaced.
			var failSync atomic.Bool
			state.syncFolder = func(dir string) error {
				if failSync.Load() && dir == state.Dir {
					return errors.New("input/output error")
				}
				return syncDirectory(dir)
			}
			_, dependencies := fixtureTeam(context.Background())
			server, err := NewServer(state, func() {}, dependencies)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, server.Close()) })
			ctx := teamContext(state)
			shown := func() (live, saved bool) {
				t.Helper()
				team, err := server.ReadTeam(ctx)
				require.NoError(t, err)
				reopened, err := Discover(filepath.Dir(state.Dir), state.Record.Directory)
				require.NoError(t, err)
				return writer.shown(team, reopened.Record)
			}

			// A directory in place of project.json makes the replacement
			// fail, so the file keeps its old content.
			recordFile := filepath.Join(state.Dir, "project.json")
			aside := filepath.Join(t.TempDir(), "project.json")
			require.NoError(t, os.Rename(recordFile, aside))
			require.NoError(t, os.Mkdir(recordFile, 0o700))
			err = writer.write(ctx, server)
			require.NoError(t, os.Remove(recordFile))
			require.NoError(t, os.Rename(aside, recordFile))
			assert.Equal(t, "team_unavailable", errorName(err))
			live, saved := shown()
			assert.False(t, saved, "a save that replaced nothing leaves the record as it was")
			assert.False(t, live, "the team view matches the record the save left as it was")

			failSync.Store(true)
			err = writer.write(ctx, server)
			failSync.Store(false)
			assert.Equal(t, "team_unavailable", errorName(err))
			live, saved = shown()
			assert.True(t, saved, "the save replaced the record")
			assert.True(t, live, "the team view matches the replaced record")
		})
	}
}
