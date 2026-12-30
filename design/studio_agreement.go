// This file declares the conditions an owner must resolve before agreeing
// to a proposal revision in System Studio.
package design

import . "goa.design/goa/v3/dsl"

// StudioAgreementBlocker describes one condition currently preventing or awaiting Agreement on a proposal revision.
var StudioAgreementBlocker = Type("StudioAgreementBlocker", func() {
	Description("One server-evaluated condition blocking Agreement (or awaiting an in-progress Skeptic pass) on a proposed Studio revision.")
	Attribute("kind", String, "Blocker category.", func() {
		Enum(
			"pending_design_updates",
			"evaluation_not_run",
			"evaluation_running",
			"evaluation_failed",
			"architecture_evidence",
			"architecture_choice",
			"architecture_repair",
			"existing_program",
			"diagnostic",
			"dependencies_unavailable",
			"missing_specification",
			"missing_flow_or_example",
			"decision",
			"review_note",
			"defect",
			"skeptic_running",
		)
	})
	Attribute("target_key", String, "Design update ID, linked drawing review ID, change ID of the request that chose an existing program, decision key, Skeptic finding ID, service key, or diagnostic target key when applicable.")
	Attribute("message", String, "Plain-English explanation of what needs attention before Agreement.", func() { MinLength(1) })
	Required("kind", "message")
})

// studioAgreementStates declares the possible Agreement actions shared by both design reads.
func studioAgreementStates() {
	Enum("ready", "skeptic_running", "blocked")
}

// StudioAgreementReadiness reports the server's canonical Agreement gate verdict for a proposal revision.
var StudioAgreementReadiness = Type("StudioAgreementReadiness", func() {
	Description("Agreement readiness for a proposed Studio revision. State is ready when the list is empty, skeptic_running when only the independent review remains, and blocked when any other condition remains.")
	Attribute("state", String, "Server verdict on what Agreement actions the person can take.", studioAgreementStates)
	Attribute("blockers", ArrayOf(StudioAgreementBlocker), "The conditions the owner and team must resolve before Agreement, in the order Highbay reports them. The pending review appears alone or alongside an architecture choice the owner can make in the same confirmation.")
	Attribute("review_id", ReviewID, "Exact review assigned to the proposal when the owner can waive it, either alone or in the same confirmation as the architecture choice.")
	Required("state", "blockers")
})
