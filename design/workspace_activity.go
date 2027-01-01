// This file declares the work a workspace read can establish from saved decisions and observed roles.
package design

import . "goa.design/goa/v3/dsl"

// ProjectActivitySubject covers work for the project as a whole.
var ProjectActivitySubject = Type("ProjectActivitySubject", func() {
	Description("Project-wide work that has no change, build target, or verification run.")
})

// VerificationActivitySubject identifies exactly one result in its owning change.
var VerificationActivitySubject = Type("VerificationActivitySubject", func() {
	Description("A verification run that can be opened on its owning Change Card.")
	Attribute("change_id", String, "Change Card that owns the run.", func() { MinLength(1) })
	Attribute("run_id", String, "Exact running or completed verification run.", func() { MinLength(1) })
	Required("change_id", "run_id")
})

// WorkspaceAgentActivity describes one role's work on the selected subject.
var WorkspaceAgentActivity = Type("WorkspaceAgentActivity", func() {
	Description("A registered agent's current activity, idle presence, last report, or stopped state for the selected subject.")
	Attribute("handle", String, "The role's handle in the same workspace's team snapshot.", func() { MinLength(1) })
	OneOf("state", "What the project server observed for this agent.", func() {
		TypeName("AgentActivityState")
		Attribute("current", CurrentAgentActivity)
		Attribute("idle", IdleAgentActivity)
		Attribute("reported", ReportedAgentActivity)
		Attribute("stopped", StoppedAgentActivity)
	})
	Required("handle", "state")
})

// CurrentAgentActivity describes a running agent's work or need for input.
var CurrentAgentActivity = Type("CurrentAgentActivity", func() {
	Description("A registered agent's current work, waiting state, or need for input.")
	Attribute("status", String, "Observed status. Between steps keeps the checklist of the role's current build assignment while the role waits between turns.", func() {
		Enum("starting", "waiting_to_open", "reading", "working", "between_steps", "auth", "permission",
			"question", "error", "input", "first_turn_without_tools", "queued", "paused", "status_unavailable")
	})
	Attribute("headline", String, "The latest reported or observed work description when one exists.")
	Attribute("steps", ArrayOf(ProgressStep), "Ordered steps the role reported for this work. Empty until the role reports a checklist.")
	Required("status", "steps")
})

// IdleAgentActivity describes a role with nothing in progress.
var IdleAgentActivity = Type("IdleAgentActivity", func() {
	Description("A registered agent with no work in progress. The entry remains only for the role's derived milestone rows, so it carries no status.")
})

// ReportedAgentActivity describes a running role known only by its last report.
var ReportedAgentActivity = Type("ReportedAgentActivity", func() {
	Description("A role that is not stopped and that Highbay does not see working, shown by the last report Highbay accepted from it. The report is dated history: it claims neither that the agent is still doing that work nor that it stopped. Highbay shows it until it starts a new program for the role or the role's build assignment changes. A later turn of the same program does not end it: the program's next report replaces it.")
	Attribute("last_report", AgentReport)
	Required("last_report")
})

// StoppedAgentActivity describes a role that has no running agent.
var StoppedAgentActivity = Type("StoppedAgentActivity", func() {
	Description("A stopped role and the last report Highbay accepted from it, if one exists.")
	Attribute("reason", String, "Whether the agent stopped before opening the current request.", func() {
		Enum("stopped", "before_open")
	})
	OneOf("last_report", "The last accepted report, or an explicit result before the first report.", func() {
		TypeName("LastAgentReport")
		Attribute("reported", AgentReport)
		Attribute("none", EmptyAgentReport)
	})
	Required("reason", "last_report")
})

// AgentReport retains what the agent reported and which work it described.
var AgentReport = Type("AgentReport", func() {
	Description("The last accepted report from a role that Highbay does not see working. It describes what the role reported at that time.")
	Attribute("headline", String, "Headline the agent reported.", func() { MinLength(1) })
	Attribute("reported_at", String, "UTC time when Highbay accepted this report.", func() { Format(FormatDateTime) })
	Attribute("steps", ArrayOf(ProgressStep), "Checklist the agent reported, in its original order.")
	OneOf("subject", "The project, saved request, or build assignment to which the report belongs.", func() {
		TypeName("AgentReportSubject")
		Attribute("project", ProjectActivitySubject)
		Attribute("request", String, "Saved request the agent reported about.", func() { MinLength(1) })
		Attribute("build", AgentBuildReportSubject)
	})
	Required("headline", "reported_at", "steps", "subject")
})

// AgentBuildReportSubject identifies the build assignment described in a report.
var AgentBuildReportSubject = Type("AgentBuildReportSubject", func() {
	Description("The build target and, for a Builder, the service it worked on when it reported.")
	Attribute("target_id", BuildTargetID, "Exact build target the report describes.")
	Attribute("service_key", String, "Service this Builder was assigned when it reported.", func() { MinLength(1) })
	Attribute("assignment", String, "How the reported assignment relates to the agent's assignment now: current when it is the same, earlier when Highbay has read a different or ended assignment, and unknown while Highbay has not read the build's assignments.", func() {
		Enum("current", "earlier", "unknown")
	})
	Required("target_id", "assignment")
})

// EmptyAgentReport means this registered role has no accepted report.
var EmptyAgentReport = Type("EmptyAgentReport", func() {
	Description("Highbay has accepted no progress report for the stopped role.")
})

// WorkspaceOperationActivity identifies a project operation the server owns.
var WorkspaceOperationActivity = Type("WorkspaceOperationActivity", String, func() {
	Description("An observed Highbay operation, including a passing verification result that does not require action. " +
		"The repository check holding Highbay's check slot is a repository_check entry instead.")
	Enum("initializing", "repair_check", "build_setup", "verification_running", "verification_passed")
})

// RepositoryCheckActivity is what the repository check holding Highbay's
// check slot is doing, read together with the slot.
var RepositoryCheckActivity = Type("RepositoryCheckActivity", func() {
	Description("The repository check that holds Highbay's check slot, read in the same step as the slot itself: a " +
		"first-use setup check, or after the first merge a check of the pending migration's recovery. One check at a " +
		"time holds the slot, and it can belong to an earlier checkout than the one Discover or the migration shows, " +
		"which then waits for it. A check waiting for the owner to confirm that its commands ended has no entry.")
	OneOf("state", "What the check holding the slot is doing.", func() {
		TypeName("RepositoryCheckActivityState")
		Attribute("progress", ObservedRepositoryCheck, "Highbay's latest observation of the check: what it reported last, that this server cannot follow it, or that Highbay keeps trying to save its result, also after the owner stopped it.")
		Attribute("stopping", StoppingRepositoryCheck, "The owner stopped the check, and it keeps the slot until its commands end.")
		Attribute("dependencies_passed", PassedDependencyCheck, "The design dependency check passed, and its saved result keeps the slot until the next step takes it.")
		Attribute("service_imports", ServiceImportCheck, "Highbay checks the committed design's service boundaries after the baseline tests passed. This check reports no progress.")
	})
	Required("state")
})

// ObservedRepositoryCheck is a first-use check together with Highbay's latest
// observation of it.
var ObservedRepositoryCheck = Type("ObservedRepositoryCheck", func() {
	Description("A baseline or design dependency check holding the slot, with Highbay's latest observation of it.")
	Attribute("check", String, "Which check holds the slot: dependencies selects Go modules, and baseline runs the module's tests.", func() {
		Enum("dependencies", "baseline")
	})
	Attribute("observation", RepositoryCheckObservation, "Highbay's latest observation of the check, read with the slot.")
	Required("check", "observation")
})

// StoppingRepositoryCheck is a first-use check the owner stopped whose
// commands have not ended yet.
var StoppingRepositoryCheck = Type("StoppingRepositoryCheck", func() {
	Description("A baseline or design dependency check the owner stopped. It keeps the slot until its commands end.")
	Attribute("check", String, "Which check the owner stopped: dependencies selects Go modules, and baseline runs the module's tests.", func() {
		Enum("dependencies", "baseline")
	})
	Required("check")
})

// PassedDependencyCheck is a passed design dependency check waiting for the
// next step to take the slot.
var PassedDependencyCheck = Type("PassedDependencyCheck", func() {
	Description("The design dependency check passed. Its saved result keeps the slot until the next step, such as the baseline tests, takes it or the slot is released.")
})

// ServiceImportCheck is the service boundary check, which reuses the passed
// baseline's operation.
var ServiceImportCheck = Type("ServiceImportCheck", func() {
	Description("Highbay checks the committed design's service boundaries. The check reuses the passed baseline's operation and reports no progress.")
})

// DesignCheckProgress reports the step Highbay's running check of the
// Architect's draft has reached.
var DesignCheckProgress = Type("DesignCheckProgress", func() {
	Description("Highbay's check of the project's design draft, from the moment refresh_story starts reading " +
		"the draft until the check ends. It belongs to the project because the draft names no change. " +
		"It disappears when the check ends, or when refresh_story fails before starting it.")
	Attribute("step", DesignCheckStep, "The step the check has reached.")
	Required("step")
})

// DesignCheckStep names the stage the design check is in.
var DesignCheckStep = Type("DesignCheckStep", String, func() {
	Description("The stage the design check is in: reading the draft and its project commit, compiling " +
		"the design, generating its code in memory, finding each service's code, then the remaining checks. " +
		"A check skips the stages its draft does not need, such as finding service code for a design without " +
		"services.")
	Enum("reading_draft", "compiling", "generating", "finding_service_code", "finishing")
})

// WorkspaceDesignUpdateActivity identifies a saved update still in the queue.
var WorkspaceDesignUpdateActivity = Type("WorkspaceDesignUpdateActivity", func() {
	Description("A saved Design update waiting for the Architect or already taken for application.")
	Attribute("update_id", String, "Exact saved update to open on its change.", func() { MinLength(1) })
	Attribute("request_revision", String, "Latest proposal to open beside the saved update.", func() { MinLength(1) })
	Attribute("kind", String, "What the person asked the Architect to apply.", func() {
		kinds := make([]any, len(designUpdateEdits))
		for i, edit := range designUpdateEdits {
			kinds[i] = edit.name
		}
		Enum(kinds...)
	})
	Attribute("phase", String, "The saved queue phase. Pending waits for the Architect to take it. Applying means the Architect already took it.", func() {
		Enum("pending", "applying")
	})
	Attribute("has_answers", Boolean, "True when the update holds choices or a reply to the Architect that the person can reopen.")
	Required("update_id", "request_revision", "kind", "phase", "has_answers")
})

// WorkspaceActivity records the current work for one subject in stable order.
var WorkspaceActivity = Type("WorkspaceActivity", func() {
	Description("Current observed activity for one subject, in an order that is independent of progress updates.")
	OneOf("subject", "The work's project, change, build target, or verification run.", func() {
		TypeName("WorkspaceActivitySubject")
		Attribute("project", ProjectActivitySubject)
		Attribute("change", String, "Exact change being worked on.", func() { MinLength(1) })
		Attribute("build", BuildTargetID)
		Attribute("verification", VerificationActivitySubject)
	})
	Attribute("work", ArrayOf(WorkspaceActivityWork), "Current agents in team order, followed by saved Design updates in queue order, the first-use repository check or the project's initialization, Highbay's other operations and the running design check.", func() {
		MinLength(1)
	})
	Required("subject", "work")
})

// WorkspaceActivityWork identifies role work or work recorded by Highbay.
var WorkspaceActivityWork = Type("WorkspaceActivityWork", func() {
	Description("Work observed by the server, including saved Design updates still in the queue.")
	OneOf("actor", "A role, project operation, first-use repository check, running design check, or saved Design update.", func() {
		TypeName("WorkspaceActivityActor")
		Attribute("agent", WorkspaceAgentActivity)
		Attribute("highbay", WorkspaceOperationActivity)
		Attribute("repository_check", RepositoryCheckActivity)
		Attribute("design_check", DesignCheckProgress)
		Attribute("design_update", WorkspaceDesignUpdateActivity)
	})
	Required("actor")
})
