// This file declares the Skeptic's review report: the findings and rechecks
// it submits for a reviewed revision and the records Highbay keeps for them.
package design

import (
	. "goa.design/goa/v3/dsl"
)

// SkepticFindingKind determines who acts on an independent review finding.
var SkepticFindingKind = Type("SkepticFindingKind", String, func() {
	Description("A passed check is reviewed. A defect needs an Architect repair and a Skeptic recheck. The Architect decides how to respond to a dissent. A needs_decision finding needs a linked choice from the person.")
	Enum("reviewed", "defect", "dissent", "needs_decision")
})

// ReportedSkepticFinding is one finding submitted by the read-only Skeptic via submit_design_review.
var ReportedSkepticFinding = Type("ReportedSkepticFinding", func() {
	Description("One adversarial domain, failure-mode, or trust-boundary finding submitted by the Skeptic for a reviewed revision.")
	Attribute("target_key", String, "Key of the Flow, Step, Decision, Area, Service, Container, Relationship, Stream, or Pool examined.", func() {
		Pattern(nonBlank)
	})
	Attribute("kind", SkepticFindingKind, "What the review found and who acts on it.")
	Attribute("title", String, "A short title that names the consequence in everyday product language.", func() {
		Pattern(nonBlank)
		MaxLength(200)
	})
	Attribute("skeptic_view", String, "Explain when the problem can happen and what it means for the user in one or two plain sentences. For a check that passed, say what you verified. The note appears with any linked Decision.", func() {
		Pattern(nonBlank)
		MaxLength(1200)
	})
	Required("target_key", "kind", "title", "skeptic_view")
})

// SkepticRecheckOutcome says whether the assigned repair addresses the defect.
var SkepticRecheckOutcome = Type("SkepticRecheckOutcome", String, func() {
	Description("A passed recheck confirms the repair addresses the original defect. A failed recheck leaves the defect open.")
	Enum("passed", "failed")
})

// ReportedSkepticRecheck is the Skeptic's result for a previously filed defect.
var ReportedSkepticRecheck = Type("ReportedSkepticRecheck", func() {
	Description("The result of checking one assigned defect on the proposal under review.")
	Attribute("finding_id", String, "Server-assigned ID of the open defect check.", func() { MinLength(1) })
	Attribute("outcome", SkepticRecheckOutcome, "Whether the repair addresses the defect.")
	Attribute("observation", String, "What the Skeptic checked and what still fails, if anything.", func() {
		Pattern(nonBlank)
	})
	Required("finding_id", "outcome", "observation")
})

// SkepticRecheck preserves one result alongside the original observation.
var SkepticRecheck = Type("SkepticRecheck", func() {
	Description("A saved result of a Skeptic recheck of this finding on one exact proposal.")
	Attribute("reviewed_revision", String, "Proposal revision inspected by the Skeptic.", func() { MinLength(1) })
	Attribute("review_id", ReviewID, "Server-assigned review that accepted this recheck. Older saved rechecks may lack this identity.")
	Attribute("outcome", SkepticRecheckOutcome, "Whether the repair addressed the defect.")
	Attribute("observation", String, "What the Skeptic verified or what still failed.", func() { MinLength(1) })
	Required("reviewed_revision", "outcome", "observation")
})

// SkepticDissentResponse records the Architect's reason for keeping the proposal.
var SkepticDissentResponse = Type("SkepticDissentResponse", func() {
	Description("The Architect's reason for keeping the design as proposed in response to a dissent.")
	Attribute("request_revision", String, "Proposal revision the Architect decided to keep.", func() { MinLength(1) })
	Attribute("reason", String, "Why the Architect kept the proposal.", func() { MinLength(1) })
	Required("request_revision", "reason")
})

// SkepticFinding is the server-owned Skeptic finding record stored on a Change Card revision.
var SkepticFinding = Type("SkepticFinding", func() {
	Description("Saved Skeptic review note for a revision, shown with linked Decisions and other review notes.")
	Attribute("id", String, "Server-assigned identifier that follows the finding across proposal revisions.", func() { MinLength(1) })
	Attribute("target_key", String, "Key of the targeted Flow, Step, Decision, Area, Service, Container, Relationship, Stream, or Pool.", func() { MinLength(1) })
	Attribute("kind", SkepticFindingKind, "What the Skeptic first observed and who acts on it.")
	Attribute("title", String, "A short title that names the consequence in everyday product language.", func() { MinLength(1) })
	Attribute("skeptic_view", String, "Plain-English failure scenario or review note.", func() { MinLength(1) })
	Attribute("reviewed_revision", String, "request_revision the Skeptic originally inspected.", func() { MinLength(1) })
	Attribute("addressed_by_decision_key", String, "Decision key whose AddressesFinding(id) links to this finding, when present.")
	Attribute("rechecks", ArrayOfRequired(SkepticRecheck), "Results checked against the original defect, in the order the server saved them.")
	Attribute("kept_as_designed", SkepticDissentResponse, "The Architect's recorded reason for keeping the design in response to this dissent.")
	Attribute("stale_target", Boolean, "True when carry-forward detected that target_key was modified or removed after reviewed_revision.")
	Required("id", "target_key", "kind", "title", "skeptic_view", "reviewed_revision", "rechecks", "stale_target")
})
