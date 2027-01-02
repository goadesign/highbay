// These tests exercise the state shared by workspace, Build, and CLI reads.
package agentstate

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
)

// TestDecide covers each state and the transitions that compete for it.
func TestDecide(t *testing.T) {
	t.Parallel()
	attachedPrompt := &genhighbay.TerminalPrompt{
		Reason: "permission", Terminal: "attached",
	}
	managedPrompt := &genhighbay.TerminalPrompt{
		Reason: "unspecified", Terminal: "managed",
	}
	queued := &genhighbay.QueuedServiceWork{
		TargetID: "target-2", ServiceKey: "loans", Reason: "builder_slot",
	}
	lastReport := &genhighbay.AgentReport{
		Headline: "Writing the refund handler", ReportedAt: "2027-01-01T17:01:00Z",
		Subject: genhighbay.NewAgentReportSubjectProject(&genhighbay.ProjectActivitySubject{}),
		Steps:   []*genhighbay.ProgressStep{},
	}
	tests := []struct {
		name     string
		observed Observation
		work     Work
		want     genhighbay.AgentState
	}{
		{
			name:     "attached watcher waits without a terminal observation",
			observed: Observation{Phase: "waiting"},
			work:     Work{Owed: true},
			want:     genhighbay.NewAgentStateIdle(&genhighbay.AgentIdle{Session: "waiting"}),
		},
		{
			name:     "paused attached agent retains its live prompt",
			observed: Observation{Phase: "needs_you", Prompt: attachedPrompt},
			work:     Work{Owed: true, PausedTarget: "target-2"},
			want:     genhighbay.NewAgentStateNeedsTerminalInput(attachedPrompt),
		},
		{
			name:     "finished agent retains its unspecified live prompt",
			observed: Observation{Phase: "needs_you", Prompt: managedPrompt},
			want:     genhighbay.NewAgentStateNeedsTerminalInput(managedPrompt),
		},
		{
			name:     "paused Build with a still-live managed prompt",
			observed: Observation{Phase: "needs_you", Prompt: managedPrompt},
			work:     Work{Owed: true, PausedTarget: "target-2"},
			want:     genhighbay.NewAgentStateNeedsTerminalInput(managedPrompt),
		},
		{
			name:     "paused build wins over stale work",
			observed: Observation{Phase: "working", Terminal: "attached", PendingOperation: true},
			work:     Work{Owed: true, PausedTarget: "target-2"},
			want:     genhighbay.NewAgentStatePaused(&genhighbay.PausedAgentWork{TargetID: "target-2"}),
		},
		{
			name:     "automatic replacement wins over the ended process",
			observed: Observation{Phase: "ended"},
			work:     Work{Owed: true, Restarting: true},
			want:     genhighbay.NewAgentStateStarting(&genhighbay.AgentStarting{}),
		},
		{
			name:     "accepted launch has no progress yet",
			observed: Observation{Phase: "starting"},
			work:     Work{Owed: true},
			want:     genhighbay.NewAgentStateStarting(&genhighbay.AgentStarting{}),
		},
		{
			name:     "launch failed with work owed",
			observed: Observation{Phase: "not_started", LaunchFailed: true},
			work:     Work{Owed: true},
			want:     genhighbay.NewAgentStateRecovery(&genhighbay.AgentRecovery{Reason: "launch_failed"}),
		},
		{
			name:     "first turn owed tools",
			observed: Observation{Phase: "waiting", Terminal: "managed", FirstTurnWithoutTools: true},
			work:     Work{Owed: true},
			want:     genhighbay.NewAgentStateRecovery(&genhighbay.AgentRecovery{Reason: "first_turn_without_tools"}),
		},
		{
			name:     "Architect stopped before opening the brief",
			observed: Observation{Phase: "ended"},
			work:     Work{Owed: true, BeforeOpen: true},
			want:     genhighbay.NewAgentStateRecovery(&genhighbay.AgentRecovery{Reason: "stopped_before_open"}),
		},
		{
			name:     "quiet terminal with pending work is working",
			observed: Observation{Phase: "unknown", Terminal: "managed", PendingOperation: true},
			work:     Work{Owed: true},
			want:     genhighbay.NewAgentStateWorking(&genhighbay.AgentWorking{}),
		},
		{
			name:     "reported working before first progress",
			observed: Observation{Phase: "working", Terminal: "managed"},
			work:     Work{Owed: true},
			want:     genhighbay.NewAgentStateWorking(&genhighbay.AgentWorking{}),
		},
		{
			name:     "Builder with a checked slice still owes a repair after stopping",
			observed: Observation{Phase: "ended"},
			work:     Work{Owed: true},
			want:     genhighbay.NewAgentStateRecovery(&genhighbay.AgentRecovery{Reason: "stopped_while_owed"}),
		},
		{
			name:     "saved service is queued behind a slot",
			observed: Observation{Phase: "not_started"},
			work:     Work{Owed: true, Queued: queued},
			want:     genhighbay.NewAgentStateQueued(queued),
		},
		{
			name:     "quiet terminal with owed work is unavailable",
			observed: Observation{Phase: "unknown", Terminal: "managed"},
			work:     Work{Owed: true},
			want: genhighbay.NewAgentStateStatusUnavailable(&genhighbay.AgentStatusUnavailable{
				Reason: "no_terminal_status",
			}),
		},
		{
			name:     "unavailable status retains the prior report and time",
			observed: Observation{Phase: "unknown", Terminal: "managed", LastReport: lastReport},
			work:     Work{Owed: true},
			want: genhighbay.NewAgentStateStatusUnavailable(&genhighbay.AgentStatusUnavailable{
				Reason: "no_terminal_status", LastReport: lastReport,
			}),
		},
		{
			name:     "competing terminals cannot establish an agent's status",
			observed: Observation{Phase: "unknown", CompetingTerminals: true},
			work:     Work{Owed: true},
			want: genhighbay.NewAgentStateStatusUnavailable(&genhighbay.AgentStatusUnavailable{
				Reason: "competing_terminals",
			}),
		},
		{
			name:     "quiet terminal without owed work stays idle",
			observed: Observation{Phase: "unknown", Terminal: "managed"},
			want:     genhighbay.NewAgentStateIdle(&genhighbay.AgentIdle{Session: "unknown"}),
		},
		{
			name:     "a live terminal reports an error after work is complete",
			observed: Observation{Phase: "error", Terminal: "managed"},
			want:     genhighbay.NewAgentStateIdle(&genhighbay.AgentIdle{Session: "failed"}),
		},
		{
			name:     "a stopped terminal has no live error to show",
			observed: Observation{Phase: "error"},
			want:     genhighbay.NewAgentStateIdle(&genhighbay.AgentIdle{Session: "stopped"}),
		},
		{
			name:     "submitted review is idle even while the terminal winds down",
			observed: Observation{Phase: "working", Terminal: "managed"},
			work:     Work{SettledReview: true},
			want:     genhighbay.NewAgentStateIdle(&genhighbay.AgentIdle{Session: "waiting"}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, Decide(tt.observed, tt.work))
		})
	}
}
