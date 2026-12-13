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
	Description("One product, domain, or operational choice only the requester can make. Highbay assigns an ID when it saves the question.")
	Attribute("question", String, "The decision as one plain sentence. Put what the choice changes, and the tradeoffs, in explanation.", func() {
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
	Attribute("draft_option", String, "The one string in options, character for character, that the current design, examples and preserved behaviors already implement. Set it whenever choosing another option would require changing them. The user can then confirm only this option. Omit it when every option works with the draft as it stands.", func() {
		Pattern(nonBlank)
	})
	Required("question", "options")
})

// AmbiguityEdit changes one question in a saved Change Card revision.
var AmbiguityEdit = Type("AmbiguityEdit", func() {
	Description("An addition, edit, removal, or move to a Story Decision. Changes to existing questions name their saved IDs.")
	OneOf("edit", "The question to add or the saved question to change.", func() {
		TypeName("QuestionEdit")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("add", CP1AnalysisAmbiguity, "Ask a new question. Highbay assigns its ID and adds it after the existing questions.")
		Attribute("revise", func() {
			Description("Change an existing question and keep its ID and place in the proposal.")
			Extend(CP1AnalysisAmbiguity)
			Attribute("question_id", String, "ID of the question on the revision being edited.", func() {
				MinLength(1)
			})
			Required("question_id")
		})
		Attribute("carry", func() {
			Description("Show how an evaluated Story carries an earlier Change Card answer. The person authorizes the Story commitment through Agreement.")
			Attribute("question_id", String, "Saved earlier question ID.", func() { MinLength(1) })
			Attribute("decision_key", String, "Stable key of the evaluated Story Decision.", func() { MinLength(1) })
			Attribute("option", String, "Exact label of the Story option that carries the answer.", func() { Pattern(nonBlank) })
			Required("question_id", "decision_key", "option")
		})
		Attribute("remove", func() {
			Description("Remove a question that the new proposal no longer needs to ask.")
			Attribute("question_id", String, "ID of the question on the revision being edited.", func() {
				MinLength(1)
			})
			Required("question_id")
		})
	})
	Required("edit")
})

// AcceptanceExample represents a concrete input/outcome row in a Checkpoint 1 Change Card.
var AcceptanceExample = Type("AcceptanceExample", func() {
	Description("Concrete input and expected outcome confirmed at Checkpoint 1.")
	Attribute("id", String, "Stable example identifier. Default code-assigned IDs use check_01, check_02, ... (valid goa-ai/eval Scenario names). confirm_intent preserves caller-chosen IDs.")
	Attribute("scenario", String, "Plain-English scenario description.")
	Attribute("input_summary", String, "Representative user request and domain fixture state.")
	Attribute("expected_outcome", String, "Expected side effect and response behavior.")
	Attribute("verification_kind", String, "Evaluator check classification (deterministic or model_judged).", func() {
		Enum("deterministic", "model_judged")
	})
	Required("id", "scenario", "input_summary", "expected_outcome", "verification_kind")
})

// RecordedQuestionAnswer is the person's earlier answer to a Change Card question.
var RecordedQuestionAnswer = Type("RecordedQuestionAnswer", func() {
	Description("The exact answer the person gave to a saved Change Card question and the revision where they gave it.")
	Extend(DecisionSource)
	Attribute("question_id", String, "Stable ID of the answered question.", func() { MinLength(1) })
	Attribute("question", String, "The question the person read before answering.")
	Attribute("answer", String, "The option the person chose, exactly as saved.", func() { MinLength(1) })
	Required("question_id", "question", "answer")
})

// QuestionCarry shows an earlier Change Card answer alongside a Story option.
var QuestionCarry = Type("QuestionCarry", func() {
	Description("The earlier answer and the Story option an Architect proposed to carry it. The user authorizes the Story commitment by agreeing to the proposal.")
	Attribute("previous", RecordedQuestionAnswer, "The earlier question and the person's exact answer.")
	Attribute("decision_key", String, "Evaluated Story Decision that now carries the answer.", func() { MinLength(1) })
	Attribute("option", String, "Exact evaluated Story option label.", func() { Pattern(nonBlank) })
	Required("previous", "decision_key", "option")
})

// EarlierAnswerReview presents the earlier answer that a proposal would change.
var EarlierAnswerReview = Type("EarlierAnswerReview", func() {
	Description("An earlier choice that the current proposal can no longer carry forward without the person's response.")
	Attribute("previous", RecordedQuestionAnswer, "The question and the exact earlier answer the person can keep.")
	Attribute("change", String, "Whether the proposal drops the question, stops accepting the answer, or offers new options.", func() {
		Enum("removed", "changed_answer", "new_options")
	})
	Required("previous", "change")
})

// RecordedExample is an acceptance example exactly as an agreed revision saved it.
var RecordedExample = Type("RecordedExample", func() {
	Description("The exact acceptance example from the revision in force and the revision where it was agreed.")
	Extend(DecisionSource)
	Attribute("example_id", String, "Stable ID of the agreed example.", func() { MinLength(1) })
	Attribute("scenario", String, "Plain-English scenario description, exactly as agreed.")
	Attribute("input_summary", String, "Representative user request and domain fixture state, exactly as agreed.")
	Attribute("expected_outcome", String, "Expected side effect and response behavior, exactly as agreed.")
	Attribute("verification_kind", String, "Evaluator check classification (deterministic or model_judged), exactly as agreed.", func() {
		Enum("deterministic", "model_judged")
	})
	Required("example_id", "scenario", "input_summary", "expected_outcome", "verification_kind")
})

// EarlierExampleReview presents an agreed acceptance example that a proposal
// drops or edits, with the proposal's edited text beside the agreed text.
var EarlierExampleReview = Type("EarlierExampleReview", func() {
	Description("An agreed acceptance example the current proposal drops or changes, shown so the person can keep the agreed example or accept the proposal's version.")
	Attribute("previous", RecordedExample, "The exact agreed example the person can keep.")
	Attribute("change", String, "Whether the proposal drops the example or edits its text.", func() {
		Enum("removed", "edited")
	})
	Attribute("current", AcceptanceExample, "The proposal's edited example with the same ID; present only when the proposal edits the example.")
	Required("previous", "change")
})

// RecordedPreservedBehavior is one preserved behavior exactly as an agreed revision saved it.
var RecordedPreservedBehavior = Type("RecordedPreservedBehavior", func() {
	Description("The exact preserved-behavior text from the revision in force and the revision where it was agreed.")
	Extend(DecisionSource)
	Attribute("text", String, "The preserved behavior, exactly as agreed.", func() { Pattern(nonBlank) })
	Required("text")
})

// EarlierPreservedReview presents a preserved behavior an agreed revision
// carries that the current proposal no longer lists, beside the behaviors
// the proposal adds so a rewording reads as a rewording.
var EarlierPreservedReview = Type("EarlierPreservedReview", func() {
	Description("A preserved behavior the current proposal drops, shown with the preserved behaviors it adds so the person can keep the agreed behavior or accept its removal.")
	Attribute("previous", RecordedPreservedBehavior, "The exact agreed preserved behavior the person can keep.")
	Attribute("current", ArrayOf(String), "Preserved behaviors this proposal lists that the agreed revision did not, in proposal order; empty when the proposal adds none.")
	Required("previous", "current")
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
		"Send edits only for questions you change. A question that still asks for the same decision keeps its ID even if you reword it. " +
		"For each answer in pending_answers, keep its question, include the exact answer in options, and set draft_option to it. A question in draft_answers must still accept that answer if you keep it. " +
		"Keep each confirmed answer unless the revised request or design changes it. When you drop a question whose answer still applies, state that commitment in the summary, examples or preserved behaviors. " +
		"Apply explicit changes to the decisions, examples and preserved behaviors they affect. Highbay checks the structure and how every prior example is accounted for.")
	Attribute("summary", String, "Write a short proposal headline about what changes for the person, following highbay://golden-path. Ground it in what they asked for or confirmed and the options the draft already implements.", func() {
		Pattern(nonBlank)
		MaxLength(280)
	})
	Attribute("question_edits", ArrayOfRequired(AmbiguityEdit), "Questions to add, edit, remove, or carry. Name each saved question at most once and leave all others out. When first adopting a Story, use carry for each earlier answer it implements or remove to ask the person to drop it. Remove unanswered Change Card questions and put open choices in Story Decisions. Send [] when no questions change.")
	Attribute("examples", ArrayOfRequired(CP1RevisionAnalysisExample), "Concrete acceptance examples in plain domain terms. Give prior_id for each current example you keep or edit; omit it for new ones. For System Studio revisions whose concrete examples live on evaluated Story Flows, pass an empty list ([]) (accounting for any retired prior card examples in removed_example_ids). Non-Studio revisions require at least one example.")
	Attribute("removed_example_ids", ArrayOfRequired(String, func() {
		MinLength(1)
	}), "IDs of the current card's examples this revision drops. Every current example ID appears exactly once, either as an examples[].prior_id or here; send an empty list when none are dropped.")
	Attribute("preserved_behaviors", ArrayOfRequired(String, func() {
		Pattern(nonBlank)
	}), "Existing user-facing behaviors of the product that this revision must keep, each stated in plain domain terms; empty when none apply.")
	Required("summary", "question_edits", "examples", "removed_example_ids", "preserved_behaviors")
})
