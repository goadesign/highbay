// This file shares start and restart admission between team reads and writes.
package agentstate

import genhighbay "github.com/goadesign/highbay/gen/highbay"

// LaunchFacts describe one exact agent before an owner launch action.
type LaunchFacts struct {
	// Role identifies the registered agent's role.
	Role string
	// Availability describes who controls the observed session, if any.
	Availability genhighbay.RoleAvailability
	// HasAssignment means the agent may start for a current assignment.
	HasAssignment bool
	// Launching means an accepted launch still has no observed session.
	Launching bool
	// Recovering means the observed program failed after it started.
	Recovering bool
}

// LaunchAction describes the action a read can offer from its current facts.
// The project obtains fresh facts and runs the same admission at the write.
func LaunchAction(facts LaunchFacts) genhighbay.AgentLaunchAction {
	if facts.Recovering && RestartRefusal(facts) == "" {
		return genhighbay.NewAgentLaunchActionRestart(&genhighbay.AgentRestart{})
	}
	reason := StartRefusal(facts)
	switch reason {
	case "":
		return genhighbay.NewAgentLaunchActionStart(&genhighbay.AgentStart{})
	case "already_running", "no_assignment":
		return genhighbay.NewAgentLaunchActionRestart(&genhighbay.AgentRestart{})
	default:
		return genhighbay.NewAgentLaunchActionBlocked(&genhighbay.AgentLaunchBlocked{Reason: reason})
	}
}

// StartRefusal reports why an agent cannot start without ending a live program.
// An empty reason permits a start of the exact resolved agent.
func StartRefusal(facts LaunchFacts) string {
	if reason := RestartRefusal(facts); reason != "" {
		return reason
	}
	if facts.Availability == "running" {
		return "already_running"
	}
	if facts.Role != "guide" && !facts.HasAssignment {
		return "no_assignment"
	}
	return ""
}

// RestartRefusal reports why an agent cannot be restarted in a managed
// session. An empty reason still requires validating the exact terminal set.
func RestartRefusal(facts LaunchFacts) string {
	switch facts.Role {
	case "guide", "skeptic", "builder", "test_writer":
	default:
		return "operation_owned"
	}
	switch {
	case facts.Availability == "connected":
		return "attached_session"
	case facts.Availability == "running":
		// The owner can replace the exact observed terminal even before the
		// program reports its first status. The write checks its identity again.
		return ""
	case facts.Launching:
		return "launch_in_progress"
	case facts.Availability == "stopped":
		return ""
	default:
		return "observation_unavailable"
	}
}
