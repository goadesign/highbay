// This file defines the Builder's work read and its next actions.
package design

import . "goa.design/goa/v3/dsl"

// BuilderNextAction names an operation that can advance the Builder's work.
var BuilderNextAction = Type("BuilderNextAction", String, func() {
	Description("An operation the Builder can use to advance its current work.")
	Enum("get_builder_assignment", "generate_code", "check_project", "read_check_output",
		"verify_change", "report_progress")
})

// BuilderCommitment is an authorized Decision relevant to a service slice.
var BuilderCommitment = Type("BuilderCommitment", func() {
	Description("The option and exact promise authorized for a Decision in a Flow that involves the assigned service.")
	Attribute("decision_key", String, "Stable key of the Decision in the saved agreement.")
	Attribute("flow_key", String, "Stable key of the Flow that owns the Decision.")
	Attribute("option", String, "Label of the authorized option in this design.")
	Attribute("commitment", String, "Exact promise that implementing the option must preserve.")
	Required("decision_key", "flow_key", "option", "commitment")
})

// BuilderAgreement describes one exact saved agreement in the build target.
var BuilderAgreement = Type("BuilderAgreement", func() {
	Description("An agreement in the assigned build target. Use its change and revision to read the exact saved Studio design when more context is needed.")
	Attribute("change_id", String, "Change Card whose agreement the build includes.")
	Attribute("request_revision", String, "Exact agreed revision passed with change_id to get_studio_snapshot.")
	Attribute("commitments", ArrayOfRequired(BuilderCommitment), "Authorized commitments in Flows that involve this service.")
	Attribute("other_commitments", Int, "Count of other authorized commitments in the saved design.", func() { Minimum(0) })
	Required("change_id", "request_revision", "commitments", "other_commitments")
})

// BuilderAssigned carries the editable checkout and agreements for this Builder.
var BuilderAssigned = Type("BuilderAssigned", func() {
	Description("The Builder has an assignment it can implement and check. The assignment names the checkout, agreed inputs, and open local check findings.")
	Attribute("assignment", BuilderAssignment, "Material for the current Builder assignment.")
	Required("assignment")
})

// BuilderRepair carries the assignment that a failed verification reopened.
var BuilderRepair = Type("BuilderRepair", func() {
	Description("A verification sent this Builder's slice back for repair. Read its findings, fix the affected service, and check the slice again.")
	Attribute("assignment", BuilderAssignment, "Material for the repair, including the Builder-safe verification findings.")
	Required("assignment")
})

// BuilderVerifyNow names the legacy assignment ready for explicit verification.
var BuilderVerifyNow = Type("BuilderVerifyNow", func() {
	Description("A build without Studio slices has passed its check and its verification inputs are ready. The Builder can select the candidate commit from its assigned checkout and call verify_change.")
	Attribute("assignment", BuilderAssignment, "Checked working folder and exact legacy build inputs.")
	Required("assignment")
})

// BuilderWaiting describes a build that needs work from a sibling or Highbay.
var BuilderWaiting = Type("BuilderWaiting", func() {
	Description("The Builder has no action to take on this build while other work or verification is pending.")
	Attribute("change_id", String, "Change Card of the open build.")
	Attribute("request_revision", String, "Agreed revision the build is using.")
	Attribute("reason", String, workerWaitOwnerDescription+" "+workerWaitTargetSetupDescription+
		" For the Builder, owner also covers a failure to start automatic verification that the person must resolve."+
		" sibling_slices means other service slices still need to pass their checks."+
		" accepted_tests means Highbay still needs to accept the written tests."+
		" verification means Highbay owns starting or running verification."+
		" review means the person can review the passing result.",
		func() {
			Enum("target_setup", "owner", "sibling_slices", "accepted_tests", "verification", "review")
		})
	Required("change_id", "request_revision", "reason")
})

// BuilderDropped identifies work withdrawn before it finished.
var BuilderDropped = Type("BuilderDropped", func() {
	Description("The user dropped a build assigned to this Builder. Stop editing its working copy and leave the existing work in place.")
	Attribute("change_id", String, "Change Card of the dropped build.")
	Attribute("request_revision", String, "Agreed revision of the dropped build.")
	Required("change_id", "request_revision")
})

// BuilderReplaced identifies the build that now owns the Builder's work.
var BuilderReplaced = Type("BuilderReplaced", func() {
	Description("A new build replaced the Builder's earlier assignment. Stop work on the earlier build and read the assignment for the replacement.")
	Attribute("change_id", String, "Change Card of the replaced build.")
	Attribute("request_revision", String, "Agreed revision of the replaced build.")
	Attribute("replacement_change_id", String, "Change Card of the build that replaced the earlier assignment.")
	Attribute("replacement_request_revision", String, "Agreed revision of the replacement build.")
	Required("change_id", "request_revision", "replacement_change_id", "replacement_request_revision")
})

// BuilderNoWork is the waiting outcome for a Builder without an assignment.
var BuilderNoWork = Type("BuilderNoWork", func() {
	Description("The project has no current assignment for this Builder.")
})

// BuilderAssignmentOutcome is the authenticated Builder's current work read.
var BuilderAssignmentOutcome = Type("BuilderAssignmentOutcome", func() {
	Description("The Builder's current work, derived from the authenticated session. Assigned work and repairs include their material. Waiting outcomes have no next action. Undelivered answers to this Builder's ask_person questions ride in answers.")
	OneOf("work", "The Builder's current assignment, repair, verification readiness, or waiting outcome.", func() {
		TypeName("BuilderWork")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("assigned", BuilderAssigned, "The current checkout and the work to implement.")
		Attribute("repair", BuilderRepair, "The assigned checkout and findings to repair.")
		Attribute("verify_now", BuilderVerifyNow, "The checked legacy assignment ready for Builder-started verification.")
		Attribute("waiting", BuilderWaiting, "The open build has no action for this Builder yet.")
		Attribute("dropped", BuilderDropped, "The user withdrew this Builder's earlier work.")
		Attribute("replaced", BuilderReplaced, "A new build supersedes the earlier assignment.")
		Attribute("no_work", BuilderNoWork, "The open build has no assignment for this Builder.")
	})
	Attribute("next_actions", ArrayOfRequired(BuilderNextAction), "Valid next operations for an actionable outcome. Empty while the Builder waits.")
	Attribute("answers", ArrayOfRequired(PersonQuestionAnswer), "The person's answers to this Builder's earlier ask_person questions that no earlier result delivered, oldest first; empty when none await delivery. Each answer is delivered exactly once, in whichever of this read, ask_person, or withdraw_question returns first.")
	Required("work", "next_actions", "answers")
})
