// These tests verify the same session admission used by team reads and writes.
package agentstate

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
)

// TestLaunchAction keeps recovery on the exact managed role and exposes why an
// attached or unobserved session cannot be replaced from the page.
func TestLaunchAction(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		facts   LaunchFacts
		kind    genhighbay.AgentLaunchActionKind
		start   string
		restart string
	}{
		{
			name:  "owner can start a stopped assigned worker",
			facts: LaunchFacts{Role: "builder", Availability: "stopped", HasAssignment: true},
			kind:  genhighbay.AgentLaunchActionKindStart,
		},
		{
			name:  "owner can confirm a restart of a running managed worker",
			facts: LaunchFacts{Role: "builder", Availability: "running", HasAssignment: true},
			kind:  genhighbay.AgentLaunchActionKindRestart, start: "already_running",
		},
		{
			name:  "an observed managed terminal can restart before reporting a first status",
			facts: LaunchFacts{Role: "guide", Availability: "running", Launching: true},
			kind:  genhighbay.AgentLaunchActionKindRestart, start: "already_running",
		},
		{
			name:  "an accepted launch with no observed terminal cannot restart",
			facts: LaunchFacts{Role: "guide", Availability: "unknown", Launching: true},
			kind:  genhighbay.AgentLaunchActionKindBlocked, start: "launch_in_progress", restart: "launch_in_progress",
		},
		{
			name:  "owner's attached worker is external",
			facts: LaunchFacts{Role: "builder", Availability: "connected", HasAssignment: true},
			kind:  genhighbay.AgentLaunchActionKindBlocked, start: "attached_session", restart: "attached_session",
		},
		{
			name:  "missing observation does not authorize restart",
			facts: LaunchFacts{Role: "skeptic", Availability: "unknown", HasAssignment: true},
			kind:  genhighbay.AgentLaunchActionKindBlocked, start: "observation_unavailable", restart: "observation_unavailable",
		},
		{
			name:  "repair worker is started by its owning operation",
			facts: LaunchFacts{Role: "test_repair", Availability: "stopped", HasAssignment: true},
			kind:  genhighbay.AgentLaunchActionKindBlocked, start: "operation_owned", restart: "operation_owned",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, test.start, StartRefusal(test.facts))
			assert.Equal(t, test.restart, RestartRefusal(test.facts))
			action := LaunchAction(test.facts)
			assert.Equal(t, test.kind, action.Kind())
			if blocked, ok := action.AsBlocked(); ok {
				assert.Equal(t, test.start, blocked.Reason)
			}
		})
	}
}
