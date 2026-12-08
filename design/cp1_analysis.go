// This file declares the Checkpoint 1 analysis a caller sends with
// propose_change and revise_change: the summary, open questions, examples and
// preserved behaviors that Highbay checks, numbers and saves as a Change Card.
package design

import . "goa.design/goa/v3/dsl"

// nonBlank is the pattern every required analysis text matches: it contains at
// least one character that is not whitespace. Highbay saves the text exactly as
// sent, surrounding whitespace included.
//
// Whitespace is exactly what Go's unicode.IsSpace reports, the characters
// strings.TrimSpace removes. The class writes them out instead of using \s,
// whose meaning differs between Go's regexp, which the generated validators
// use, and ECMA-262, which JSON Schema consumers of the MCP tool schemas and
// the OpenAPI document use; written out, both accept and reject the same
// strings. Zero-width characters such as U+200B are not whitespace.
const nonBlank = "[^\\t\\n\\v\\f\\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]"

// CP1AnalysisAmbiguity is one open question the requester must answer.
var CP1AnalysisAmbiguity = Type("CP1AnalysisAmbiguity", func() {
	Description("One product, domain, or operational choice only the requester can make. Highbay gives it the ID <change_id>-ambiguity-NN: numbered in list order in a proposal; in a revision, a question whose text is unchanged keeps its ID and a new question gets the lowest unused number.")
	Attribute("question", String, "The decision as one plain sentence. Put what the choice changes, and the tradeoffs, in explanation. In a revision, repeat a question's text exactly to keep it the same question, so the user's answers to it carry over.", func() {
		Pattern(nonBlank)
	})
	Attribute("explanation", String, "What this decision controls and the concrete tradeoffs between its options, in a few plain sentences. The page shows it only when the user asks for more information. Omit it when the question and its options already say everything.", func() {
		Pattern(nonBlank)
		MaxLength(600)
	})
	Attribute("options", ArrayOfRequired(String, func() {
		Pattern(nonBlank)
	}), "At least two distinct choices, each a short one-line label that names the behavior it selects on its own; what follows from a choice belongs in explanation. The requester's answer must be exactly one of these strings. When the user asked for an answer that is not listed, add their exact text as an option.", func() {
		MinLength(2)
	})
	Attribute("draft_option", String, "The one string in options, character for character, that the draft design, Story, examples and preserved behaviors you send with this proposal already implement. Set it whenever choosing another option would require changing any of them. The user can then confirm only this option. When they choose another option or write their own answer, the page asks you to implement it: revise the change (revise_change) so the draft implements their answer, keep that question's text, include their exact answer in options, and set draft_option to it. Omit it only when every option works with the draft exactly as it stands.", func() {
		Pattern(nonBlank)
	})
	Required("question", "options")
})

// CP1AnalysisExample is one acceptance example of a proposal, before Highbay
// assigns its ID.
var CP1AnalysisExample = Type("CP1AnalysisExample", func() {
	Description("One concrete acceptance example that becomes a check the change must pass. Highbay gives it the ID check_01, check_02, ... in list order.")
	Attribute("scenario", String, "Short name of the situation, in the requester's domain terms.", func() {
		Pattern(nonBlank)
	})
	Attribute("input_summary", String, "The actual request, inputs, and starting state in this scenario, using concrete values from the requester's stated domain and confirmed answers—never placeholders or unstated devices, client apps, or capabilities.", func() {
		Pattern(nonBlank)
	})
	Attribute("expected_outcome", String, "The observable result or refusal that must hold.", func() {
		Pattern(nonBlank)
	})
	Attribute("verification_kind", String, "deterministic when code can check the outcome directly; model_judged when checking it needs judgment.", func() {
		Enum("deterministic", "model_judged")
	})
	Required("scenario", "input_summary", "expected_outcome", "verification_kind")
})

// CP1RevisionAnalysisExample is one acceptance example of a revision, kept from
// the current card through prior_id or new.
var CP1RevisionAnalysisExample = Type("CP1RevisionAnalysisExample", func() {
	Description("One concrete acceptance example of the revised card: a current example kept or edited in place (prior_id set), or a new one.")
	Attribute("prior_id", String, "ID of the current card's example this one keeps or edits, exactly as the card shows it; the example keeps that ID. Omit it for a new example, which gets the lowest check_NN ID the current and revised cards do not use.", func() {
		MinLength(1)
	})
	Attribute("scenario", String, "Short name of the situation, in the requester's domain terms.", func() {
		Pattern(nonBlank)
	})
	Attribute("input_summary", String, "The actual request, inputs, and starting state in this scenario, using concrete values from the requester's stated domain and confirmed answers—never placeholders or unstated devices, client apps, or capabilities.", func() {
		Pattern(nonBlank)
	})
	Attribute("expected_outcome", String, "The observable result or refusal that must hold.", func() {
		Pattern(nonBlank)
	})
	Attribute("verification_kind", String, "deterministic when code can check the outcome directly; model_judged when checking it needs judgment.", func() {
		Enum("deterministic", "model_judged")
	})
	Required("scenario", "input_summary", "expected_outcome", "verification_kind")
})

// CP1Analysis is the caller's analysis of a new feature request.
var CP1Analysis = Type("CP1Analysis", func() {
	Description("Product-level Change Card shown to the person before code is written. Write each field in everyday product language. " +
		"Keep Highbay runner flags and repository file paths out of Change Card fields. " +
		"Follow highbay://golden-path for which choices to ask the person, what to record as assumptions, and what the team resolves. " +
		"Highbay checks the structure and cross-field rules.")
	Attribute("summary", String, "Write a short proposal headline about what changes for the person, following highbay://golden-path. Ground it in what they asked for and the options the draft already implements.", func() {
		Pattern(nonBlank)
		MaxLength(280)
	})
	Attribute("ambiguities", ArrayOfRequired(CP1AnalysisAmbiguity), "For a project without a system design, include the open choices only the person can make under highbay://golden-path. In a system design, define each open choice as a Decision in the Story and send an empty list. Send an empty list when nothing is open.")
	Attribute("examples", ArrayOfRequired(CP1AnalysisExample), "Concrete acceptance examples in plain domain terms, never placeholder text, unstated capabilities, or leftovers of Highbay's worked example; each becomes a check the change must pass. For System Studio proposals whose concrete examples live on evaluated Story Flows, pass an empty list ([]). Non-Studio proposals require at least one example.")
	Attribute("preserved_behaviors", ArrayOfRequired(String, func() {
		Pattern(nonBlank)
	}), "Existing user-facing behaviors of an established product that this change must keep, each stated in plain domain terms; send an empty list ([]) on a new product (including the first change after init_project: a blank project has no behavior to keep, and Highbay's worked example is replaced rather than preserved) or when none apply.")
	Required("summary", "ambiguities", "examples", "preserved_behaviors")
})

// CP1RevisionAnalysis is the caller's analysis of a revised feature request
// against the current Change Card.
var CP1RevisionAnalysis = Type("CP1RevisionAnalysis", func() {
	Description("Update to the current Change Card reflecting the revised request and draft design. " +
		"Keep Highbay runner flags and repository file paths out of Change Card fields. " +
		"Follow highbay://golden-path for what to ask and how to write it. " +
		"For a project without a system design, keep each question that still applies and repeat its text exactly so its answer carries over. " +
		"A question in pending_answers must keep the person's exact answer in options and as draft_option. A question in draft_answers must still accept that answer if you keep it. " +
		"Keep each confirmed answer unless the revised request or design changes it. When you drop a question whose answer still applies, state that commitment in the summary, examples or preserved behaviors. " +
		"Apply explicit changes to the decisions, examples and preserved behaviors they affect. Highbay checks the structure and how every prior example is accounted for.")
	Attribute("summary", String, "Write a short proposal headline about what changes for the person, following highbay://golden-path. Ground it in what they asked for or confirmed and the options the draft already implements.", func() {
		Pattern(nonBlank)
		MaxLength(280)
	})
	Attribute("ambiguities", ArrayOfRequired(CP1AnalysisAmbiguity), "For a project without a system design, keep and update the person's open choices under highbay://golden-path. In a system design, define each open choice as a Decision in the Story and send an empty list.")
	Attribute("examples", ArrayOfRequired(CP1RevisionAnalysisExample), "Concrete acceptance examples in plain domain terms. Give prior_id for each current example you keep or edit; omit it for new ones. For System Studio revisions whose concrete examples live on evaluated Story Flows, pass an empty list ([]) (accounting for any retired prior card examples in removed_example_ids). Non-Studio revisions require at least one example.")
	Attribute("removed_example_ids", ArrayOfRequired(String, func() {
		MinLength(1)
	}), "IDs of the current card's examples this revision drops. Every current example ID appears exactly once, either as an examples[].prior_id or here; send an empty list when none are dropped.")
	Attribute("preserved_behaviors", ArrayOfRequired(String, func() {
		Pattern(nonBlank)
	}), "Existing user-facing behaviors of the product that this revision must keep, each stated in plain domain terms; empty when none apply.")
	Required("summary", "ambiguities", "examples", "removed_example_ids", "preserved_behaviors")
})
