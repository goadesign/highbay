// Skeptic assignment design: the work outcome the Skeptic reads with
// get_skeptic_assignment and the envelope submit_design_review returns.
package design

import (
	. "goa.design/goa/v3/dsl"
)

// ReviewID identifies one server-assigned review, including when a revision returns.
var ReviewID = Type("ReviewID", String, func() {
	Description("Server-issued identity of the independent review assigned for one publication of a design. The same content can be offered for another review later.")
	Pattern("^review_[a-z2-7]{26}$")
})

// SkepticNextAction names one call the Skeptic may make from its current work outcome.
var SkepticNextAction = Type("SkepticNextAction", String, func() {
	Description("One valid next call for the Skeptic, computed by Highbay from the same saved state that derived the work outcome: read the work again, open the proposal snapshot or the original brief, update the progress checklist the person sees, or submit the review.")
	Enum("get_skeptic_assignment", "get_studio_snapshot", "read_design_detail", "get_change", "get_brief", "report_progress", "submit_design_review")
})

// SavedBrief is the original-brief variant for a change whose brief the person saved.
var SavedBrief = Type("SavedBrief", func() {
	Description("The person saved a brief for this change: open it with get_brief for the original request and its attachments before reviewing.")
	Attribute("change_id", String, "Change Card identifier the saved brief belongs to.")
	Required("change_id")
})

// NoSavedBrief is the original-brief variant for a change with no saved brief.
var NoSavedBrief = Type("NoSavedBrief", func() {
	Description("No brief was saved for this change: the original request is the one recorded on the Change Card itself, read with get_change.")
	Attribute("change_id", String, "Change Card identifier whose recorded request to read.")
	Required("change_id")
})

// OriginalBrief says where a change's original request lives.
var OriginalBrief = Type("OriginalBrief", func() {
	Description("How to reach the original request for a change under review: a brief the person saved, or the request recorded on the Change Card when none was saved.")
	OneOf("origin", "Where the original request for this change lives.", func() {
		TypeName("OriginalBriefOrigin")
		Meta("oneof:type:field", "state")
		Attribute("saved_brief", SavedBrief)
		Attribute("no_saved_brief", NoSavedBrief)
	})
})

// SkepticReviewOwed is work the Skeptic owes: a review of one proposal revision.
var SkepticReviewOwed = Type("SkepticReviewOwed", func() {
	Description("The Skeptic owes a review of this proposal revision: no submitted review covers it, and no carried defect repair from an earlier review awaits a verdict on it. Inspect the whole revision and submit the review for exactly that revision.")
	Attribute("change_id", String, "Change Card identifier of the proposal to review.")
	Attribute("review_id", ReviewID, "The assigned review to open and report against.")
	Attribute("reviewed_revision", String, "Exact request_revision to open with get_studio_snapshot and read_design_detail and then submit against.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Attribute("remaining_owed", Int, "How many other owed reviews, defect rechecks, and early-agreement reviews wait behind this one across the project. Zero when this is the only owed work.", func() {
		Minimum(0)
	})
	Attribute("original_brief", OriginalBrief, "How to reach the original request for this change: a saved brief, or the request recorded on the Change Card.")
	Required("change_id", "review_id", "reviewed_revision", "remaining_owed", "original_brief")
})

// SkepticRecheckOwed is work the Skeptic owes: verdicts on carried defect repairs.
var SkepticRecheckOwed = Type("SkepticRecheckOwed", func() {
	Description("The Skeptic owes verdicts on carried defect repairs: defects from an earlier review were repaired into this proposal revision, and each defect in defect_ids needs exactly one passed or failed recheck in the submission for reviewed_revision. New findings from inspecting the revision ride in the same submission.")
	Attribute("change_id", String, "Change Card identifier of the proposal carrying the repairs.")
	Attribute("review_id", ReviewID, "The assigned review to open and report against.")
	Attribute("reviewed_revision", String, "Exact request_revision carrying the repairs, inspected with get_studio_snapshot and read_design_detail and submitted against.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Attribute("defect_ids", ArrayOfRequired(String), "IDs of the open defects to recheck, in the order Highbay recorded them. The submission must carry one recheck result for each.")
	Attribute("remaining_owed", Int, "How many other owed reviews, defect rechecks, and early-agreement reviews wait behind this one across the project. Zero when this is the only owed work.", func() {
		Minimum(0)
	})
	Attribute("based_on", String, "Request revision of the Skeptic's latest submitted review on this change — the earlier design these repairs are checked against.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Attribute("original_brief", OriginalBrief, "How to reach the original request for this change: a saved brief, or the request recorded on the Change Card.")
	Required("change_id", "review_id", "reviewed_revision", "defect_ids", "remaining_owed", "based_on", "original_brief")
})

// SkepticEarlyAgreementOwed is work the Skeptic owes: the waived review of an agreed design.
var SkepticEarlyAgreementOwed = Type("SkepticEarlyAgreementOwed", func() {
	Description("The design was agreed while its review was waived; the Skeptic still owes that review. Inspect proposal_revision and submit the review for exactly that revision with empty rechecks. It stays owed while a newer proposal waits.")
	Attribute("change_id", String, "Change Card identifier of the agreed design.")
	Attribute("review_id", ReviewID, "The waived review to open and report against, even when another occurrence has the same proposal_revision.")
	Attribute("proposal_revision", String, "Exact request_revision of the waived proposal to open with get_studio_snapshot and read_design_detail.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Attribute("remaining_owed", Int, "How many other owed reviews, defect rechecks, and early-agreement reviews wait behind this one across the project. Zero when this is the only owed work.", func() {
		Minimum(0)
	})
	Attribute("original_brief", OriginalBrief, "How to reach the original request for this change: a saved brief, or the request recorded on the Change Card.")
	Required("change_id", "review_id", "proposal_revision", "remaining_owed", "original_brief")
})

// SkepticNoWork is the waiting outcome when no Skeptic work is owed.
var SkepticNoWork = Type("SkepticNoWork", func() {
	Description("No Skeptic work is owed: every open proposal has its submitted review (or none is open), and no waived review or defect recheck waits. This is a waiting outcome, not an error: the bounded read already waited for work to appear, and Highbay's assignment notice wakes this session when a review becomes owed.")
})

// SkepticAssignmentOutcome is the Skeptic's current work: one outcome and the valid next calls.
var SkepticAssignmentOutcome = Type("SkepticAssignmentOutcome", func() {
	Description("The Skeptic's current work, derived by Highbay from the caller's authenticated Skeptic session: exactly one outcome applies, and next_actions names the calls valid from it, so the next step follows from this result alone. Reading it records no review state; the saved proposals and submitted reviews alone decide the outcome. Undelivered answers to this Skeptic's ask_person questions ride in answers.")
	OneOf("work", "Where the Skeptic's work stands: a review owed on a proposal revision, verdicts owed on carried defect repairs, a waived early-agreement review still owed, or no_work while waiting for the next proposal.", func() {
		TypeName("SkepticWork")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("review_owed", SkepticReviewOwed)
		Attribute("recheck_owed", SkepticRecheckOwed)
		Attribute("early_agreement_owed", SkepticEarlyAgreementOwed)
		Attribute("no_work", SkepticNoWork)
	})
	Attribute("next_actions", ArrayOfRequired(SkepticNextAction), "The calls valid from this outcome, computed by the same saved state that derived it.")
	Attribute("answers", ArrayOfRequired(PersonQuestionAnswer), "The person's answers to this Skeptic's earlier ask_person questions that no earlier result delivered, oldest first; empty when none await delivery. Each answer is delivered exactly once, in whichever of this read, ask_person, or withdraw_question returns first.")
	Required("work", "next_actions", "answers")
})
