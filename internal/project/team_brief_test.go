// These tests exercise the service responsible for waking the Architect.
package project

import (
	"testing"

	genchorus "github.com/goadesign/chorus/gen/view"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWakeArchitect starts a missing Architect and reaches an attached one
// through the same typed channel notice.
func TestWakeArchitect(t *testing.T) {
	for _, test := range []struct {
		name     string
		attached bool
		starts   int
	}{
		{name: "managed Architect starts when missing", starts: 1},
		{name: "attached Architect receives the notice", attached: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			record, _ := server.currentTeam()
			handle := teamName("guide", record.ID)
			if test.attached {
				fakes.chorus.set(func(view *genchorus.SwarmView) {
					view.Agents = []*genchorus.Agent{{Handle: handle, WatchingOnThisServer: true}}
				})
				observeChorus(t, server, fakes)
			}

			require.NoError(t, server.WakeArchitect(userContext(server.state), "change-1", nil))
			assert.Len(t, fakes.core.runs, test.starts)
			posts := fakes.chorus.posted()
			require.Len(t, posts, 1)
			assert.Equal(t, "service", posts[0].Kind)
			assert.Equal(t, "#"+record.Team, posts[0].To)
			assert.Equal(t, "@"+handle+" A saved brief is ready. Call get_brief for change `change-1`.", posts[0].Text)
		})
	}
}
