// This file declares the person's early correction to the Architect's saved brief direction.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// BriefScope identifies the sentence describing what the system is responsible for.
var BriefScope = Type("BriefScope", func() {
	Description("The system scope in the Architect's reported direction for the brief.")
})

// BriefOutcomeNumber identifies one outcome in a particular revision of the saved direction.
var BriefOutcomeNumber = Type("BriefOutcomeNumber", func() {
	Description("One outcome selected by its number in the saved direction the person is reading.")
	Attribute("number", Int, "One-based number shown next to that outcome.", func() { Minimum(1) })
	Required("number")
})

// BriefCorrectionSubject identifies the part of the saved direction the person wants to correct.
var BriefCorrectionSubject = Type("BriefCorrectionSubject", func() {
	Description("One scope or outcome in the saved brief direction the person reviewed.")
	OneOf("target", "The scope sentence or the exact outcome the person selected.", func() {
		TypeName("BriefCorrectionTarget")
		Attribute("scope", BriefScope)
		Attribute("outcome", BriefOutcomeNumber)
	})
	Required("target")
})

// PendingBriefCorrection identifies the current item the Architect can address.
var PendingBriefCorrection = Type("PendingBriefCorrection", func() {
	Description("The Architect can address the correction on the current saved direction.")
	Attribute("subject", BriefCorrectionSubject, "The subject in the current direction, even if another correction moved it.")
	Required("subject")
})

// BriefCorrectionClarification records why the Architect needs the person to clarify the request.
var BriefCorrectionClarification = Type("BriefCorrectionClarification", func() {
	Description("The reason the person needs to clarify the saved correction before it can proceed.")
	Attribute("reason", String, "The contradiction or missing detail the person needs to resolve.", func() {
		Pattern(nonBlank)
		MaxLength(3500)
	})
	Required("reason")
})

// BriefCorrectionCoverage explains where the saved direction already covers a correction.
var BriefCorrectionCoverage = Type("BriefCorrectionCoverage", func() {
	Description("The Architect's explanation and the current brief wording that already covers the request.")
	Attribute("reason", String, "How the reported direction covers the person's correction.", func() {
		Pattern(nonBlank)
		MaxLength(3500)
	})
	Attribute("wording", String, "The exact saved scope or outcome that covers the request.")
	Required("reason", "wording")
})

// RevisedBriefWording records the actual new wording saved for an applied correction.
var RevisedBriefWording = Type("RevisedBriefWording", func() {
	Description("The Architect replaced the selected scope or outcome with this wording.")
	Attribute("wording", String, "The new wording in the saved direction.")
	Required("wording")
})

// RemovedBriefOutcome records that the selected outcome was removed from the direction.
var RemovedBriefOutcome = Type("RemovedBriefOutcome", func() {
	Description("The Architect removed the outcome the person asked to change.")
})

// ClosedBriefCorrection records a person's withdrawal or replacement of a correction.
var ClosedBriefCorrection = Type("ClosedBriefCorrection", func() {
	Description("The person chose to stop waiting for this correction or supplied different words for it.")
})

// BriefCorrection is the saved input and current disposition of a requested change to Discover.
var BriefCorrection = Type("BriefCorrection", func() {
	Description("A correction the person saved against the Architect's reported scope or outcome before the first proposal.")
	Attribute("correction_id", String, "Identifier Highbay assigned when the person submitted the correction.", func() { MinLength(1) })
	Attribute("subject", BriefCorrectionSubject, "The subject selected in the direction the person reviewed.")
	Attribute("original", String, "Exact wording of the subject when the person submitted the correction.")
	Attribute("text", String, "The person's requested change.")
	Attribute("outcomes_revision", Int64, "Revision that saved the correction or its latest disposition.", func() { Minimum(1) })
	OneOf("disposition", "What has happened to this correction and who needs to act next.", func() {
		TypeName("BriefCorrectionDisposition")
		Attribute("pending", PendingBriefCorrection)
		Attribute("clarification_requested", BriefCorrectionClarification)
		Attribute("already_covered", BriefCorrectionCoverage)
		Attribute("reworded", RevisedBriefWording)
		Attribute("outcome_removed", RemovedBriefOutcome)
		Attribute("withdrawn", ClosedBriefCorrection)
		Attribute("replaced", ClosedBriefCorrection)
	})
	Required("correction_id", "subject", "original", "text", "outcomes_revision", "disposition")
})

// BriefFeedback shows the accepted corrections in their submission order.
var BriefFeedback = Type("BriefFeedback", func() {
	Description("The submitted brief's corrections and their current results, readable by the project owner.")
	Attribute("corrections", ArrayOf(BriefCorrection), "Accepted corrections in the order the person submitted them. Empty until the first correction is saved.")
	Required("corrections")
})

// ExistingBriefWording identifies the saved subject that already answers a correction.
var ExistingBriefWording = Type("ExistingBriefWording", func() {
	Description("The Architect identifies wording that already covers the requested change and explains why.")
	Attribute("subject", BriefCorrectionSubject, "The current scope or outcome whose wording covers the correction.")
	Attribute("reason", String, "How the saved wording covers the person's request.", func() {
		Pattern(nonBlank)
		MaxLength(3500)
	})
	Required("subject", "reason")
})

// BriefWordingEdit gives the new words for the scope or outcome selected by a correction.
var BriefWordingEdit = Type("BriefWordingEdit", func() {
	Description("The Architect's replacement wording for the single scope or outcome named by the correction.")
	Attribute("wording", String, "The new sentence the person will see for the selected item.", func() {
		Pattern(nonBlank)
		MaxLength(400)
	})
	Required("wording")
})

// BriefOutcomeRemoval describes a response that removes the selected outcome.
var BriefOutcomeRemoval = Type("BriefOutcomeRemoval", func() {
	Description("The Architect answers the correction by removing the selected outcome. The system scope and the only remaining outcome cannot be removed.")
})

// briefFeedbackMethods exposes the person's correction writes and the Architect's response.
func briefFeedbackMethods() {
	Method("address_brief_correction", func() {
		Description("Answer the next pending correction in the brief revision the Architect read. Highbay applies the response to that correction and adds any newly consulted private sources while keeping the rest of the direction. The result returns the saved direction and who acts next.")
		Payload(func() {
			Attribute("change_id", String, "The saved brief for which Highbay assigned the correction.", func() { MinLength(1) })
			Attribute("previous_revision", Int64, "The current direction revision, from outcomes.revision in get_brief or revision in the last direction write result.", func() { Minimum(1) })
			OneOf("response", "The Architect's answer to the selected correction.", func() {
				TypeName("BriefCorrectionResponse")
				Attribute("reword", BriefWordingEdit)
				Attribute("remove_outcome", BriefOutcomeRemoval)
				Attribute("already_covered", ExistingBriefWording)
				Attribute("needs_clarification", BriefCorrectionClarification)
			})
			Attribute("additional_source_reads", ArrayOf(BriefSourceRead), "New private sources the Architect consulted to answer this correction. Earlier source reads remain saved.")
			Required("change_id", "previous_revision", "response")
		})
		Result(BriefDirectionStatus)
		Error("not_found", ErrorResult, "The Architect has no saved brief with this change ID.")
		Error("conflict", ErrorResult, "The brief changed, the first proposal is saved, or the correction no longer needs an Architect response.")
		Error("unprocessable", ErrorResult, "The response does not fit the selected scope or outcome, or migration still holds the brief.")
		Tool("address_brief_correction", "Answer the pending correction at the saved outcomes revision. Supply the new wording, remove the selected outcome, identify existing wording that covers it, or explain what the person needs to clarify. Include any newly consulted private sources. Returns the saved revision, direction, and next action.")
		HTTP(func() {
			PUT("/changes/briefs/{change_id}/correction-response")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("submit_brief_correction", func() {
		Description("Save the person's correction to a scope or an outcome before the first proposal. Highbay checks the exact revision the person reviewed and wakes the Architect from the saved correction. Replaying the same key and input returns that correction and its current disposition.")
		Payload(func() {
			Attribute("change_id", String, "The submitted brief the person is reading.", func() { MinLength(1) })
			Attribute("outcomes_revision", Int64, "Revision of the direction and corrections the person reviewed.", func() { Minimum(1) })
			Attribute("subject", BriefCorrectionSubject, "Exact scope or outcome the person wants to correct in that revision.")
			Attribute("text", String, "The person's requested change.", func() { Pattern(nonBlank); MaxLength(3500) })
			Attribute("idempotency_key", String, "Identifier the browser keeps when retrying the same correction.", func() {
				MinLength(1)
				MaxLength(128)
			})
			Attribute("replaces", String, "Earlier open correction to close in the same save when the person supplies replacement words.", func() { MinLength(1) })
			Required("change_id", "outcomes_revision", "subject", "text", "idempotency_key")
		})
		Result(BriefCorrection)
		Error("not_found", ErrorResult, "The owner's submitted brief does not exist.")
		Error("conflict", ErrorResult, "The brief changed, a proposal was saved, the correction to replace closed, or the key already saved different input.")
		Error("unprocessable", ErrorResult, "The saved direction lacks the selected outcome or the correction input is invalid.")
		HTTP(func() {
			POST("/changes/briefs/{change_id}/corrections")
			Response(StatusAccepted)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("withdraw_brief_correction", func() {
		Description("Withdraw an open correction from the person's saved brief. This leaves the reported direction intact. Repeating a successful withdrawal returns the saved correction.")
		Payload(func() {
			Attribute("change_id", String, "The submitted brief holding the correction.", func() { MinLength(1) })
			Attribute("correction_id", String, "The saved correction the person wants to withdraw.", func() { MinLength(1) })
			Attribute("outcomes_revision", Int64, "Revision of the direction and corrections the person reviewed.", func() { Minimum(1) })
			Required("change_id", "correction_id", "outcomes_revision")
		})
		Result(BriefCorrection)
		Error("not_found", ErrorResult, "The submitted brief or its correction does not exist.")
		Error("conflict", ErrorResult, "The brief changed, a proposal was saved, or the correction already has another result.")
		HTTP(func() {
			DELETE("/changes/briefs/{change_id}/corrections/{correction_id}")
			Param("outcomes_revision")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
}
