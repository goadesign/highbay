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
	Attribute("state", String, "Observed work, startup, or input state for this role.", func() {
		Enum("starting", "waiting_to_open", "reading", "working", "stopped", "stopped_before_open",
			"auth", "permission", "question", "silent", "error", "input")
	})
	Attribute("headline", String, "The latest reported or observed work description when one exists.")
	Attribute("design_update_id", String, "The Design update this role has taken, when its assignment is a Design update.", func() {
		MinLength(1)
	})
	Attribute("steps", ArrayOf(ProgressStep), "Ordered steps the role reported for this work. Empty until the role reports a checklist.")
	Required("handle", "state", "steps")
})

// WorkspaceOperationActivity identifies a project operation the server owns.
var WorkspaceOperationActivity = Type("WorkspaceOperationActivity", String, func() {
	Description("An observed Highbay operation, including a passing verification result that does not require action.")
	Enum("initializing", "baseline", "evaluating_design", "build_setup", "verification_running", "verification_passed")
})

// WorkspacePendingAnswers identifies an accepted group waiting to be taken.
var WorkspacePendingAnswers = Type("WorkspacePendingAnswers", func() {
	Description("Answers saved on a Change Card that the Architect has yet to take.")
	Attribute("update_id", String, "Exact saved update holding the waiting answers.", func() { MinLength(1) })
	Attribute("request_revision", String, "Proposal to open beside the waiting answers.", func() { MinLength(1) })
	Required("update_id", "request_revision")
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
	Description("Work observed by the server, including accepted answers waiting for their turn.")
	OneOf("actor", "The role, project operation, or saved answers that have work.", func() {
		TypeName("WorkspaceActivityActor")
		Attribute("agent", WorkspaceAgentActivity)
		Attribute("highbay", WorkspaceOperationActivity)
		Attribute("pending_answers", WorkspacePendingAnswers)
	})
	Required("actor")
})
