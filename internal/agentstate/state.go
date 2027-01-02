// Package agentstate determines what a registered agent is doing from the
// project's terminal observations and the control plane's saved work.
package agentstate

import genhighbay "github.com/goadesign/highbay/gen/highbay"

// Observation describes one registered agent's session before considering
// which work the project currently needs from it.
type Observation struct {
	// Phase is the observed terminal phase, or the confirmed lack of a session.
	Phase string
	// Prompt identifies the observed block on one live terminal, when present.
	Prompt *genhighbay.TerminalPrompt
	// Terminal is managed or attached when one live terminal is identified.
	Terminal string
	// CompetingTerminals prevents attributing a program's phase to this agent.
	CompetingTerminals bool
	// PendingOperation means an admitted agent operation is still in progress.
	PendingOperation bool
	// Parked means the terminal foreground is the agent's own channel watcher.
	Parked bool
	// WaitingForAssignment means the pending operation waits for work to begin.
	WaitingForAssignment bool
	// LaunchFailed means the launch owner observed a definite start failure.
	LaunchFailed bool
	// FirstTurnWithoutTools is true until the same program uses a Highbay tool.
	FirstTurnWithoutTools bool
	// LastReport is the agent's dated prior report, when one is available.
	LastReport *genhighbay.AgentReport
}

// Work is the current saved work that applies to this exact agent.
type Work struct {
	// Owed means a current task still needs this agent to act.
	Owed bool
	// PausedTarget identifies the agent's paused target, when assigned to one.
	PausedTarget genhighbay.BuildTargetID
	// Restarting means an automatic start is underway for the exact assignment.
	Restarting bool
	// Queued describes applicable service work waiting on an actual prerequisite.
	Queued *genhighbay.QueuedServiceWork
	// SettledReview means the observed turn belonged to a submitted review.
	SettledReview bool
	// BeforeOpen means the Architect has not opened the exact request it owes.
	BeforeOpen bool
}

// Decide returns one state using facts from the supplied work and agent only.
// A live prompt remains discoverable even when the assignment is paused or
// complete. Recovery and missing status require work Highbay still needs.
func Decide(observed Observation, work Work) genhighbay.AgentState {
	switch {
	case observed.Prompt != nil && !observed.CompetingTerminals:
		return genhighbay.NewAgentStateNeedsTerminalInput(observed.Prompt)
	case work.PausedTarget != "":
		return genhighbay.NewAgentStatePaused(&genhighbay.PausedAgentWork{TargetID: work.PausedTarget})
	case work.Restarting:
		return genhighbay.NewAgentStateStarting(&genhighbay.AgentStarting{})
	case work.Owed && observed.LaunchFailed:
		return recovery("launch_failed")
	case work.Owed && observed.Phase == "error":
		return recovery("session_failed")
	case work.Owed && observed.FirstTurnWithoutTools:
		return recovery("first_turn_without_tools")
	case work.Owed && observed.Phase == "ended":
		if work.BeforeOpen {
			return recovery("stopped_before_open")
		}
		return recovery("stopped_while_owed")
	case observed.PendingOperation && !observed.WaitingForAssignment:
		return genhighbay.NewAgentStateWorking(&genhighbay.AgentWorking{})
	case observed.Phase == "starting" && !observed.Parked:
		return genhighbay.NewAgentStateStarting(&genhighbay.AgentStarting{})
	case observed.Phase == "working" && !work.SettledReview && !observed.Parked && !observed.WaitingForAssignment:
		return genhighbay.NewAgentStateWorking(&genhighbay.AgentWorking{})
	case work.Queued != nil:
		return genhighbay.NewAgentStateQueued(work.Queued)
	case work.Owed && observed.Phase == "not_started":
		return recovery("not_started")
	case work.Owed && unavailable(observed):
		return genhighbay.NewAgentStateStatusUnavailable(&genhighbay.AgentStatusUnavailable{
			Reason: unavailableReason(observed), LastReport: observed.LastReport,
		})
	default:
		return genhighbay.NewAgentStateIdle(&genhighbay.AgentIdle{Session: idleSession(observed)})
	}
}

// recovery gives the remedies a typed reason to display for the exact agent.
func recovery(reason string) genhighbay.AgentState {
	return genhighbay.NewAgentStateRecovery(&genhighbay.AgentRecovery{Reason: reason})
}

// unavailable distinguishes absent observation from a known wait.
func unavailable(observed Observation) bool {
	return observed.CompetingTerminals || observed.Phase == "unknown" &&
		!observed.Parked && !observed.WaitingForAssignment
}

// unavailableReason names the missing evidence so the owner can choose an action.
func unavailableReason(observed Observation) string {
	switch {
	case observed.CompetingTerminals:
		return "competing_terminals"
	case observed.Terminal != "":
		return "no_terminal_status"
	default:
		return "observation_unavailable"
	}
}

// idleSession describes the last observation of a session without owed work.
func idleSession(observed Observation) string {
	switch observed.Phase {
	case "not_started":
		return "not_started"
	case "error":
		if observed.Terminal != "" && !observed.CompetingTerminals {
			return "failed"
		}
		return "stopped"
	case "ended":
		return "stopped"
	case "waiting":
		return "waiting"
	}
	if observed.Parked || observed.WaitingForAssignment || observed.Terminal != "" && !unavailable(observed) {
		return "waiting"
	}
	return "unknown"
}
