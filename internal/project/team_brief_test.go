// These tests exercise the service responsible for waking the Architect.
package project

import (
	"context"
	"strings"
	"testing"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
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
	brief := "change-1"
	server.BindUnopenedBriefReader(func(context.Context) (string, error) { return brief, nil })
	require.NoError(t, server.WakeArchitect(ctx, brief, nil))

	end := func(address string) {
		terminal, exists := fakes.core.record(address)
		require.True(t, exists)
		terminal.State, terminal.ExitCode = hc.StateFinished, new(int32(2))
		fakes.core.add(terminal)
		observeCore(t, server, fakes)
	}
	end("t1")
	require.NoError(t, server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}))
	require.Len(t, fakes.core.runs, 2)
	replacement := fakes.core.runs[1].Argv[len(fakes.core.runs[1].Argv)-1]
	assert.True(t, strings.HasPrefix(replacement, "Open the saved request before reading any background guidance. A saved brief is ready. Call get_brief for change `change-1`."))
	assert.Empty(t, fakes.chorus.posted(), "replacement recovers the saved request without another notice")

	// An initial wake delayed behind Start must recognize the same request.
	require.NoError(t, server.WakeArchitect(ctx, brief, nil))
	assert.Empty(t, fakes.chorus.posted(), "the replacement already carries this exact brief")

	brief = ""
	end("t2")
	require.NoError(t, server.StartRole(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}))
	require.Len(t, fakes.core.runs, 3)
	replacement = fakes.core.runs[2].Argv[len(fakes.core.runs[2].Argv)-1]
	assert.NotContains(t, replacement, "change-1", "an opened request is no longer a startup task")
	assert.Empty(t, fakes.chorus.posted())
}
