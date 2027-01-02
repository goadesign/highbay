// This file declares the state Highbay returns for a registered project agent.
package design

import . "goa.design/goa/v3/dsl"

// TerminalPrompt is a live terminal prompt observed by Highbay.
var TerminalPrompt = Type("TerminalPrompt", func() {
	Description("A live agent terminal is waiting for the owner. The reason comes from the terminal's reported block kind.")
	Attribute("reason", String, "The reported kind of block. Unspecified means the terminal reported a block without identifying what it asks for.", func() {
		Enum("permission", "auth", "question", "unspecified")
	})
	Attribute("terminal", String, "Managed terminals accept input in the workspace. Attached terminals accept input in the owner's own terminal window.", func() {
		Enum("managed", "attached")
	})
	Attribute("title", String, "The program's reported prompt title, for the project owner.", func() { MaxLength(160) })
	Attribute("message", String, "The program's reported prompt message, for the project owner.", func() { MaxLength(512) })
	Attribute("since", String, "When Herdr reports the terminal entered the blocked state. Optional while Highbay supports Herdr 0.1.22, whose live status events omit the timestamp.", func() { Format(FormatDateTime) })
	Required("reason", "terminal")
})

// AgentRecovery is a failure that requires the owner to recover an agent.
var AgentRecovery = Type("AgentRecovery", func() {
	Description("The observed reason an agent cannot continue work Highbay needs it to perform.")
	Attribute("reason", String, "Work needs an agent that did not start, failed to launch, stopped, or missed Highbay's tools on its first turn.", func() {
		Enum("not_started", "session_failed", "launch_failed", "first_turn_without_tools", "stopped_while_owed", "stopped_before_open")
	})
	Required("reason")
})

// AgentStarting means a launch is underway and the agent has not begun work.
var AgentStarting = Type("AgentStarting", func() {
	Description("Highbay accepted a start or automatic replacement, or observed the live terminal starting its program.")
})

// AgentWorking means Highbay sees the agent doing work now.
var AgentWorking = Type("AgentWorking", func() {
	Description("A current agent turn, foreground process, or pending operation that Highbay observed doing work.")
})

// QueuedServiceWork is an exact service whose Builder cannot begin yet.
var QueuedServiceWork = Type("QueuedServiceWork", func() {
	Description("Saved service work that must wait for an available Builder or for Highbay to prepare the build target.")
	Attribute("target_id", BuildTargetID, "Build target the saved service work belongs to.")
	Attribute("service_key", String, "Service the Builder will work on once it can start.", func() { MinLength(1) })
	Attribute("reason", String, "The prerequisite holding the service work.", func() { Enum("builder_slot", "build_setup") })
	Required("target_id", "service_key", "reason")
})

// AgentStatusUnavailable means Highbay cannot determine how owed work is going.
var AgentStatusUnavailable = Type("AgentStatusUnavailable", func() {
	Description("The agent owes work, and Highbay has no confirmed current work or prompt. The owner can inspect the available terminal or use an admitted recovery action.")
	Attribute("reason", String, "Whether Highbay cannot read the session, the live terminal gave no status, or competing terminals prevent it from identifying the session.", func() {
		Enum("observation_unavailable", "no_terminal_status", "competing_terminals")
	})
	Attribute("last_report", AgentReport, "Last accepted progress report, with its original time and subject, when the agent has reported before. It is dated evidence of previous work.")
	Required("reason")
})

// PausedAgentWork identifies an agent's work on a paused build.
var PausedAgentWork = Type("PausedAgentWork", func() {
	Description("Work bound to a build target that the owner paused. The agent may still have an attached terminal the owner controls.")
	Attribute("target_id", BuildTargetID, "The paused target the owner can resume to continue this work.")
	Required("target_id")
})

// AgentIdle means Highbay has no active work to show for this agent.
var AgentIdle = Type("AgentIdle", func() {
	Description("The agent has no active work that needs its attention. A dated report or completed service check can still be shown as history.")
	Attribute("session", String, "Whether the agent never started, is waiting, reported an error from a live session, has stopped, or has no current session observation.", func() {
		Enum("not_started", "waiting", "failed", "stopped", "unknown")
	})
	Required("session")
})

// agentState declares the closed result of determining what a registered agent is doing.
func agentState() {
	OneOf("agent_state", "The agent's current state, derived by Highbay from its work and the observed session.", func() {
		TypeName("AgentState")
		Attribute("needs_terminal_input", TerminalPrompt)
		Attribute("recovery", AgentRecovery)
		Attribute("starting", AgentStarting)
		Attribute("working", AgentWorking)
		Attribute("queued", QueuedServiceWork)
		Attribute("status_unavailable", AgentStatusUnavailable)
		Attribute("paused", PausedAgentWork)
		Attribute("idle", AgentIdle)
	})
}

// AgentStart describes an agent that can start in a new managed terminal.
var AgentStart = Type("AgentStart", func() {
	Description("The project owner can start the registered agent without ending any running program.")
})

// AgentRestart describes an agent the owner can replace in a managed terminal.
var AgentRestart = Type("AgentRestart", func() {
	Description("The project owner can confirm ending the observed managed terminals and restarting the exact agent.")
})

// AgentLaunchBlocked explains why the owner has no start or restart action.
var AgentLaunchBlocked = Type("AgentLaunchBlocked", func() {
	Description("The agent cannot be started or restarted directly from its current workspace entry.")
	Attribute("reason", String, "The observed assignment, terminal ownership, or launch condition that prevents the action.", func() {
		Enum("attached_session", "observation_unavailable", "launch_in_progress", "no_assignment", "operation_owned")
	})
	Required("reason")
})

// agentLaunchAction lists the available start or restart action for this entry.
func agentLaunchAction() {
	OneOf("launch_action", "Action available to the owner for the exact agent and the currently observed managed terminal set.", func() {
		TypeName("AgentLaunchAction")
		Attribute("start", AgentStart)
		Attribute("restart", AgentRestart)
		Attribute("blocked", AgentLaunchBlocked)
	})
}
