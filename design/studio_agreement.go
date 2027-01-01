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
	Attribute("review", AgreementReview, "The exact values the owner can review before agreeing to this proposal.")
	Attribute("review_id", ReviewID, "Exact review assigned to the proposal when the owner can waive it, either alone or in the same confirmation as the architecture choice.")
	Required("state", "blockers", "review")
})

// AgreementReview describes the values at one proposal read that Agree submits.
var AgreementReview = Type("AgreementReview", func() {
	Description("The reviewed values for one proposal. The page shows the choices and removals and submits these same values on Agree.")
	Attribute("predecessors", ArrayOf(ChangeRevision), "The earlier revisions in effect when these choices and removals were read, in the order the proposal uses them.")
	Attribute("answers", ArrayOf(AgreementAnswer), "The draft answers to the proposal's brief questions, in question order. Show each question and answer together. Send the answers in confirm_intent keyed by question_id. Empty when there are no answers.")
	Attribute("examples", ArrayOf(AcceptanceExample), "The exact saved example table for this proposal.")
	Attribute("choices", ArrayOf(AgreementChoice), "Every choice the saved Agreement would record, in Decision key order. Empty when it would record none. Show these to the person and send the same list as reviewed_choices.")
	Attribute("removals", ArrayOf(DroppedChoice), "Every earlier choice this Agreement would end because the person accepted its removal, in Decision key order. A choice made again since then is not listed. Show these to the person and send the same list as reviewed_removals.")
	Required("predecessors", "answers", "examples", "choices", "removals")
})

// AgreementAnswer pairs a brief question with the answer the proposal implements.
var AgreementAnswer = Type("AgreementAnswer", func() {
	Description("One answer to a brief question that the person reads before agreeing to a proposal.")
	Attribute("question_id", String, "Stable identifier used to submit the answer in confirm_intent.", func() { MinLength(1) })
	Attribute("question", String, "The question the answer resolves.", func() { MinLength(1) })
	Attribute("answer", String, "Option the person chose and this proposal implements.", func() { MinLength(1) })
	Required("question_id", "question", "answer")
})

// AgreementChoice is one answer an Agreement saves.
var AgreementChoice = Type("AgreementChoice", func() {
	Description("One choice recorded by agreeing to a proposal, in the words shown to the person.")
	Attribute("decision_key", String, "Stable key of the Decision.", func() { MinLength(1) })
	Attribute("question", String, "The question the choice answers.")
	Attribute("answer", String, "Label of the chosen option, or the person's own words.", func() { MinLength(1) })
	Attribute("commitment", String, "Exact promise the Agreement authorizes. Omitted when the answer is saved without authorizing a promise, for example on an unfinished Flow.", func() { MinLength(1) })
	Required("decision_key", "question", "answer")
})

// DroppedChoice is an earlier choice that ends with an Agreement.
var DroppedChoice = Type("DroppedChoice", func() {
	Description("An earlier choice that no longer stands once the person agrees to a proposal, because they accepted its removal.")
	Attribute("decision_key", String, "Stable key of the Decision.", func() { MinLength(1) })
	Attribute("question", String, "The question the person answered earlier.")
	Attribute("previous", RecordedCommitment, "The earlier answer, its exact promise, and the revision that recorded it.")
	Required("decision_key", "question", "previous")
})
