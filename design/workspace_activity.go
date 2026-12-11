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
	Description("A registered agent's observed work for the selected subject and reported checklist.")
	Attribute("handle", String, "The role's handle in the same workspace's team snapshot.", func() { MinLength(1) })
	Attribute("state", String, "Observed role state. Between steps keeps the current checklist while the role waits between turns.", func() {
		Enum("starting", "waiting_to_open", "reading", "working", "between_steps", "stopped", "stopped_before_open",
			"auth", "permission", "question", "silent", "error", "input")
	})
	Attribute("headline", String, "The latest reported or observed work description when one exists.")
	Attribute("steps", ArrayOf(ProgressStep), "Ordered steps the role reported for this work. Empty until the role reports a checklist.")
	Required("handle", "state", "steps")
})

// WorkspaceOperationActivity identifies a project operation the server owns.
var WorkspaceOperationActivity = Type("WorkspaceOperationActivity", String, func() {
	Description("An observed Highbay operation, including a passing verification result that does not require action.")
	Enum("initializing", "baseline", "evaluating_design", "build_setup", "verification_running", "verification_passed")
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

// WorkspaceActivity records the selected activity and other current work for one subject.
var WorkspaceActivity = Type("WorkspaceActivity", func() {
	Description("Current observed activity for one subject, with the selected work first and any other work on that subject following.")
	OneOf("subject", "The work's project, change, build target, or verification run.", func() {
		TypeName("WorkspaceActivitySubject")
		Attribute("project", ProjectActivitySubject)
		Attribute("change", String, "Exact change being worked on.", func() { MinLength(1) })
		Attribute("build", BuildTargetID)
		Attribute("verification", VerificationActivitySubject)
	})
	Attribute("work", ArrayOf(WorkspaceActivityWork), "The selected work first, followed by the other active roles or operations for this subject.", func() {
		MinLength(1)
	})
	Required("subject", "work")
})

// WorkspaceActivityWork identifies role work or work recorded by Highbay.
var WorkspaceActivityWork = Type("WorkspaceActivityWork", func() {
	Description("Work observed by the server, including saved Design updates still in the queue.")
	OneOf("actor", "A role, project operation, or saved Design update.", func() {
		TypeName("WorkspaceActivityActor")
		Attribute("agent", WorkspaceAgentActivity)
		Attribute("highbay", WorkspaceOperationActivity)
		Attribute("design_update", WorkspaceDesignUpdateActivity)
	})
	Required("actor")
})
