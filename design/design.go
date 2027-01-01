// Package design defines the Goa and Goa-AI MCP contract for the Highbay
// software factory control plane.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

var _ = API("highbay", func() {
	Title("Highbay MCP Software Factory Control Plane")
	Description("The Highbay project server: coding agents propose, build, test and verify changes to a Goa and Goa-AI service through its MCP tools, and the user agrees each change and approves its result on its views page.")
	Version("1.0.0")
})

// AmbiguityQuestion represents a genuine domain question surfaced at Checkpoint 1.
var AmbiguityQuestion = Type("AmbiguityQuestion", func() {
	Description("Domain ambiguity surfaced with concrete examples at Checkpoint 1.")
	Attribute("id", String, "Stable question identifier.")
	Attribute("question", String, "Plain-English question for the user.")
	Attribute("options", ArrayOf(String), "Concrete resolution choices.")
	Attribute("draft_option", String, "The option that this revision's draft design, Story, examples and preserved behaviors already implement. confirm_intent accepts only this answer for the question; the user asks the coding agent to revise the change before confirming any other. Absent when every option works with the draft as it stands.", func() {
		// The revision digest and the saved card marshal this type as generated:
		// an absent value must leave both exactly as they were without the field.
		Meta("struct:tag:json", "draft_option,omitempty")
	})
	Attribute("explanation", String, "What this decision controls and the tradeoffs between its options, for a user who asks for more information than the question and options give. Absent when the guide sent none.", func() {
		// As for draft_option: an absent value must leave the revision digest
		// and the saved card exactly as they were without the field.
		Meta("struct:tag:json", "explanation,omitempty")
	})
	Required("id", "question", "options")
})

// ProposeChangePayload is the input to the CP1 propose_change tool.
var ProposeChangePayload = Type("ProposeChangePayload", func() {
	Description("The analysis for the first Change Card on a submitted brief.")
	Attribute("change_id", String, "Server-issued identifier of the submitted brief this proposal addresses.")
	Attribute("outcomes_revision", Int64, "The brief revision the Architect used in the analysis: revision from get_brief, or revision from the result that last saved the direction.", func() { Minimum(0) })
	Attribute("story_refresh_op_id", String, "op_id of a succeeded draft evaluation for this change. Use refresh_story for the ordinary draft or refresh_drawing_review for a separate drawing review. Highbay saves the evaluated inputs: its design, Stories, architecture, go.mod and made-from list. Required when the project folder holds a go.mod; Highbay reads no file.")
	Attribute("analysis", CP1Analysis, "Your analysis of the saved brief against the target's current design.")
	Required("change_id", "outcomes_revision", "analysis")
})

// ReviseChangePayload is the input to the CP1 revise_change tool.
var ReviseChangePayload = Type("ReviseChangePayload", func() {
	Description("The change's complete feature request as it now stands, a note saying what this revision changes and why, and the caller's analysis, saved as the next revision of an existing Checkpoint 1 Change Card.")
	Attribute("change_id", String, "Change identifier.")
	Attribute("request_revision", String, "request_revision of the latest revision you read: the proposed revision's when the change shows one waiting (proposed_revision.request_revision), otherwise the change's own.")
	Attribute("prompt", String, "The change's complete feature request as it now stands, restated in full from what the user asked for and the answers they chose: every user-stated requirement that still applies, with this and earlier revisions' user-requested additions, changes and removals applied, so a dropped or replaced requirement no longer appears. Never add unconfirmed capabilities, devices, or environment assumptions, and never send only the difference; that goes in revision_note.")
	Attribute("revision_note", String, "What this revision changes and why, in the user's terms, for example \"Legal requires pre-approval before a listing goes live\".")
	Attribute("story_refresh_op_id", String, "op_id of the succeeded evaluation this revision adopts. If take_design_update requires evaluation, use refresh_design_update with that assignment. A Change Card-only update uses an evaluation only when adding the first design. For an unassigned revision or a first design, use the ordinary draft or separate drawing review evaluation. When omitted, the revision keeps every snapshot field of the revision it revises: design, Stories, architecture, go.mod and made-from list, even with zero Stories. A project with a go.mod refuses an omitted op_id when that revision has no design. Highbay reads no file.")
	Attribute("design_update_id", String, "Assigned update_id from take_design_update when this revision applies an accepted Design update. When the assignment requires evaluation, include its succeeded story_refresh_op_id.", func() { MinLength(1) })
	Attribute("analysis", CP1RevisionAnalysis, "Your analysis of the revised prompt against the current card and the target's current design.")
	Required("change_id", "request_revision", "prompt", "revision_note", "analysis")
})

// GetChangePayload is the input to the get_change tool.
var GetChangePayload = Type("GetChangePayload", func() {
	Description("Identifies the Change Card the authenticated owner wants to read.")
	Attribute("change_id", String, "Change identifier.")
	Required("change_id")
})

// DeclineRevisionPayload names the proposed revision the user declines.
var DeclineRevisionPayload = Type("DeclineRevisionPayload", func() {
	Description("Identifies the proposed revision of a confirmed Change Card that the user declines.")
	Attribute("change_id", String, "Change identifier.", func() {
		MinLength(1)
	})
	Attribute("request_revision", String, "request_revision of the proposed revision being declined (proposed_revision.request_revision): 64 lowercase hex characters.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Required("change_id", "request_revision")
})

// InitProjectPayload is the input to the init_project tool.
var InitProjectPayload = Type("InitProjectPayload", func() {
	Description("Optional Go module path, directory and starting content for initializing a new Highbay project in the bound workspace.")
	Attribute("module_path", String, "Optional Go module path of the new service (for example example.com/shop). Omit unless the user gave one: Highbay derives example.com/<service> from the target folder name.", func() {
		MinLength(3)
		Example("example.com/shop")
	})
	Attribute("dir", String, "Use . to initialize the bound workspace itself while preserving allowed agent configuration, or pass a direct child name. When omitted or empty, defaults to . when module_path is omitted, or to the service name derived from module_path when module_path is given.", func() {
		Example(".")
	})
	Attribute("worked_example", Boolean, "Omit it for the user's own product: Highbay creates a blank service with no methods, no Story flows and one test that the program starts, ready for the first change. Set true only when the user asks to see Highbay's worked example, a price-answering service with a helper agent, a model gateway and its own tests.", func() {
		Default(false)
	})
})

// InitProjectResult is the output of the init_project tool.
var InitProjectResult = Type("InitProjectResult", func() {
	Description("Newly initialized Highbay starter project directory, derived service identity, and initial Git commit.")
	Attribute("dir", String, "Physical directory path of the newly created starter project (now the server's active workspace).")
	Attribute("module_path", String, "Initialized Go module path.")
	Attribute("service_name", String, "Derived service name.")
	Attribute("commit", String, "Full commit ID of the initial starter commit created in the initialized repository (40 or 64 lowercase hex characters); start_live_target and verify_change take this commit ID.", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
	})
	Required("dir", "module_path", "service_name", "commit")
})

// GenerateCodePayload is the empty request for the caller's assigned slice.
var GenerateCodePayload = Type("GenerateCodePayload", func() {
	Description("Refreshes the external-client mocks for the calling builder's assigned service slice.")
})

// GenerateCodeResult reports the external-client mock files written by Highbay.
var GenerateCodeResult = Type("GenerateCodeResult", func() {
	Description("The files Highbay wrote for the assigned service and any warnings from publication.")
	Attribute("files_written", ArrayOf(String), "Sorted mock paths relative to the working folder.")
	Attribute("warnings", ArrayOf(String), "Publication warnings that do not prevent using the generated mocks.")
	Required("files_written", "warnings")
})

// ConfigureModelPayload is the input to the configure_model tool.
var ConfigureModelPayload = Type("ConfigureModelPayload", func() {
	Description("Selects either a direct model provider and model name (whose request settings the highbay command handed to the project server) or a running goa-ai model gateway address.")
	Attribute("provider", String, "Direct model provider name when configuring a direct provider; must be paired with model_name and omitted when gateway_addr is set.", func() {
		Enum("anthropic", "openai")
		Example("anthropic")
	})
	Attribute("model_name", String, "Provider model identifier when configuring a direct provider (for example claude-sonnet-4-6 or gpt-5.4-mini); must be paired with provider and omitted when gateway_addr is set.", func() {
		MinLength(1)
		Example("claude-sonnet-4-6")
	})
	Attribute("gateway_addr", String, "Plaintext gRPC host:port of a running goa-ai model gateway; mutually exclusive with provider and model_name.", func() {
		MinLength(1)
		Example("127.0.0.1:9090")
	})
})

// ModelConfig is the output of the configure_model tool.
var ModelConfig = Type("ModelConfig", func() {
	Description("Model configuration that live targets started afterwards receive, after configure_model succeeds.")
	Attribute("provider", String, "Active direct model provider when a direct provider is configured.", func() {
		Enum("anthropic", "openai")
	})
	Attribute("model_name", String, "Active model identifier when a direct provider is configured.", func() {
		MinLength(1)
	})
	Attribute("gateway_addr", String, "Active gRPC model gateway host:port when a model gateway is configured.", func() {
		MinLength(1)
	})
})

// verificationTestProvenance declares the shared VerificationTestSource union
// carried by both PromotionApproval and VerificationRun.
var verificationTestProvenance = Type("VerificationTestProvenance", func() {
	Description("Shared test_source union classifying whether a verification run or promotion approval used the operator's evaluator or agent-written tests.")
	OneOf("test_source", "Where the verification tests came from: evaluator when using the operator's stored evaluator, or written_tests with their commit and a notice.", func() {
		TypeName("VerificationTestSource")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "source")
		Attribute("evaluator", OperatorEvaluatorTests)
		Attribute("written_tests", AgentWrittenTests)
	})
})

// PromotionApproval records a passed CP5 promotion check for one Change Card
// revision.
var PromotionApproval = Type("PromotionApproval", func() {
	Description("Checkpoint 5 approval recorded by approve_merge after the verification report passed and matched the change being promoted: the exact candidate commit, the tests' commit chosen for the revision, and (when promotion settings are configured) the binary digests the promotion target measured. suite_id and environment record what the tests at suite_commit declared in the report and are shown, not compared against separate promotion settings. test_source is derived on each read from how the server chooses tests. The approval is saved with the card in the control plane's cards directory, merges and deploys nothing, is replaced by the next successful approve_merge for the same revision, and is dropped when the user refines the confirmed revision or adopts a proposed one with confirm_intent. A revise_change on a confirmed card leaves it on the confirmed revision, which stays in force until the user adopts the proposal. get_change and confirm_intent return it in approval while the tests' commit chosen for the revision still equals suite_commit and (when a promotion target is configured) the promotion target's current binary digests still equal artifacts, or in unverified_approval when the tests' commit still matches but a configured promotion target cannot verify the candidate's binaries on that read.")
	Attribute("approved_by", String, "User who approved the result.")
	Attribute("run_id", String, "Exact verification run the owner approved.", func() { MinLength(1) })
	Attribute("target_id", BuildTargetID, "Target whose verification run the owner approved.")
	Attribute("agreements", ArrayOf(AgreedChangeSummary), "Agreements included in the approved run, in design order.", func() { MinLength(1) })
	Attribute("report_digest", String, "SHA-256 digest of the approved CP4 verification report.")
	Attribute("candidate_commit", String, "Candidate commit the report was checked against.")
	Attribute("suite_id", String, "Suite identifier the tests at suite_commit declared in the report (shown, not compared).")
	Attribute("suite_commit", String, "Commit of the tests the report ran: the evaluator suite commit in the stored verification settings, or the tests Highbay accepted for the change's build.")
	Attribute("environment", String, "Dependency profile the tests at suite_commit declared in the report, such as sim or scripted-model (shown, not compared).")
	Attribute("artifacts", MapOf(String, String), "SHA-256 digest of each candidate binary the promotion target measured, keyed by binary name; empty when no promotion settings are configured.")
	Attribute("scenario_count", Int, "Number of declared scenarios in the report, every one of which passed.")
	Extend(verificationTestProvenance)
	Required("approved_by", "report_digest", "candidate_commit", "suite_id", "suite_commit", "environment", "artifacts", "scenario_count", "test_source", "target_id", "run_id", "agreements")
})

// UnverifiedApproval wraps a saved CP5 approval whose evidence could not
// be verified on this read: the current release binaries, or the saved
// verification record behind the approval. The approval itself stands as
// recorded; only its current proof is missing.
var UnverifiedApproval = Type("UnverifiedApproval", func() {
	Description("Saved Checkpoint 5 promotion approval recorded on the Change Card whose evidence could not be verified on this read, because the current release binaries or the saved verification record behind the approval could not be read. The approval stands as recorded; re-verify to replace its evidence.")
	Attribute("approval", PromotionApproval, "Recorded promotion approval from the Change Card.")
	Attribute("reason", String, "Explanation of why the recorded approval's evidence could not be verified on this read and how to recover.")
	Required("approval", "reason")
})

// ProposedRevision is a revision the guide proposed beside a confirmed
// Change Card, waiting for the user to adopt or decline it.
var ProposedRevision = Type("ProposedRevision", func() {
	Description("A revision the guide proposed with revise_change beside the confirmed revision in force. It waits until the user adopts it, by answering its questions and confirming its request_revision with confirm_intent, or declines it with decline_revision. Until then the confirmed revision stays in force with its answers, confirmation, approval, Stories and design source, and architecture preview, verification and approval keep working on it. A later revise_change naming this request_revision replaces it.")
	Attribute("prompt", String, "The change's complete feature request as this revision states it.")
	Attribute("revision_note", String, "What this revision changes and why, as revise_change recorded it; absent on the initial proposal. It is not part of request_revision.")
	Attribute("summary", String, "Plain-English summary of the proposed change.")
	Attribute("ambiguities", ArrayOf(AmbiguityQuestion), "Domain questions the user answers when adopting this revision.")
	Attribute("question_carries", ArrayOf(QuestionCarry), "Earlier Change Card answers shown beside the Story options that carry them, in question order.")
	Attribute("earlier_answer_reviews", ArrayOf(EarlierAnswerReview), "Earlier answers this proposal changes or drops, in the order of the questions. Empty when they all carry forward.")
	Attribute("earlier_example_reviews", ArrayOf(EarlierExampleReview), "Agreed acceptance examples this proposal drops or edits, in agreed-example order, each with the exact agreed text. Empty when they all carry forward unchanged. Studio proposals report none: their flow examples are reviewed with the Stories.")
	Attribute("earlier_preserved_reviews", ArrayOf(EarlierPreservedReview), "Preserved behaviors the agreed revision carries that this proposal no longer lists, in agreed order, each beside the behaviors this proposal adds. Empty when every agreed preserved behavior carries forward.")
	Attribute("examples", ArrayOf(AcceptanceExample), "Concrete examples mapped to evaluator checks.")
	Attribute("preserved_behaviors", ArrayOf(String), "Existing contract invariants preserved by this change.")
	Attribute("stories", ArrayOf(StorySummary), "Evaluated domain Stories of this revision in declaration order; omitted when it has none. Included in its request_revision.")
	Attribute("based_on", ArrayOf(ChangeRevision), "Earlier design revisions Highbay recorded with this proposal, in design order. Reconcile their commitments when reviewing the combination.")
	Attribute("request_revision", String, "SHA-256 digest of this proposed revision: confirm_intent adopts it, decline_revision declines it, and revise_change replaces it when given this value.")
	Attribute("skeptic_status", String, "Skeptic review state for this proposed revision: pending, running, reviewed, same_model_family, waived_while_running, or did_not_run.", func() {
		Enum("pending", "running", "reviewed", "same_model_family", "waived_while_running", "did_not_run")
	})
	Attribute("skeptic_findings", ArrayOf(SkepticFinding), "Findings submitted by the Skeptic for this revision or carried forward by target key.")
	Attribute("draft_answers", MapOf(String, String), "Answers the user chose on this revision and has not confirmed, keyed by ambiguity question ID, that the revision already implements: each is one of its question's options, and is that question's draft_option when it names one, so confirm_intent accepts it as it stands. Present only while this proposal is the change's latest revision. send_team_message records them from a revise_answers context. A revision that keeps the question must still accept the answer, and carries it over unless it adds other options to the question, which the user then answers again; on an agreed revision an answer here can equal the confirmed one, when the user took back a change they had asked for. Never part of request_revision.")
	Attribute("pending_answers", MapOf(String, String), "Answers the user asked the guide to implement on this revision, keyed by ambiguity question ID, that the revision does not implement yet: the user's own text, or an option other than the question's draft_option. Present only while this proposal is the change's latest revision. revise_change accepts a new revision only when it keeps each of these questions with the answer as its draft_option; they then appear in that revision's draft_answers. Never part of request_revision.")
	Attribute("changed_design_files", ArrayOf(String), "Paths of the authored design files (design/, services/*/design/, diagram/, and docs/design/) that differ between the design source the confirmed revision was made from and the one this revision was made from (added, removed or changed), in path order; empty when both were made from the same design files. Adopting the revision binds it to its own design source.")
	Required("prompt", "summary", "question_carries", "earlier_answer_reviews", "earlier_example_reviews", "earlier_preserved_reviews", "examples", "preserved_behaviors", "based_on", "request_revision", "changed_design_files")
})

// ChangeCard is the output of CP1 propose_change, revise_change,
// confirm_intent, decline_revision, approve_merge and get_change.
var ChangeCard = Type("ChangeCard", func() {
	Description("Checkpoint 1 Change Card containing examples, preserved behaviors, optional adopted domain Stories, and audit metadata.")
	Attribute("change_id", String, "Change identifier.")
	Attribute("status", String, "Checkpoint status (needs_confirmation or confirmed).", func() {
		Enum("needs_confirmation", "confirmed")
	})
	Attribute("prompt", String, "The change's complete feature request as this revision states it.")
	Attribute("revision_note", String, "What this revision changes and why, as revise_change recorded it. Absent on the initial proposal. Confirming or adopting keeps it. It is saved with the revision but is not part of request_revision, which covers prompt and the rest of the card's content.")
	Attribute("summary", String, "Plain-English summary of the proposed change from propose_change or revise_change. confirm_intent does not rewrite this text; when status is confirmed, answers records the owner's resolutions for ambiguities.")
	Attribute("ambiguities", ArrayOf(AmbiguityQuestion), "Domain questions surfaced at CP1, retained for audit after confirmation.")
	Attribute("question_carries", ArrayOf(QuestionCarry), "Earlier Change Card answers shown beside the Story options that carry them, in question order.")
	Attribute("earlier_answer_reviews", ArrayOf(EarlierAnswerReview), "Earlier answers the unconfirmed revision changes or drops. A pending proposal reports its reviews inside proposed_revision.")
	Attribute("earlier_example_reviews", ArrayOf(EarlierExampleReview), "Agreed acceptance examples the unconfirmed revision drops or edits. A pending proposal reports its reviews inside proposed_revision.")
	Attribute("earlier_preserved_reviews", ArrayOf(EarlierPreservedReview), "Agreed preserved behaviors the unconfirmed revision no longer lists. A pending proposal reports its reviews inside proposed_revision.")
	Attribute("answers", MapOf(String, String), "Owner-confirmed answers keyed by ambiguity question ID when status is confirmed and ambiguities is non-empty (empty when a confirmed card has no ambiguity questions). Each answer equals one of its question's declared options and takes precedence over open phrasing in summary.")
	Attribute("examples", ArrayOf(AcceptanceExample), "Concrete examples mapped to evaluator checks.")
	Attribute("preserved_behaviors", ArrayOf(String), "Existing contract invariants preserved by this change.")
	Attribute("stories", ArrayOf(StorySummary), "Evaluated domain Stories adopted from refresh_story for this Change Card revision in declaration order; omitted when the card has no Stories. Included in request_revision.")
	Attribute("based_on", ArrayOf(ChangeRevision), "Earlier design revisions in design order. A proposal names the revisions used to prepare it. An agreement names the exact earlier agreements it used and any drafts that were still waiting when it was saved. A waiting draft supplies no authorized choice. Empty for a standalone change. Highbay checks the earlier commitments before adding this agreement to a build.")
	Attribute("confirmed_by", String, "User who confirmed the Change Card.")
	Attribute("request_revision", String, "SHA-256 digest of the canonical versioned Change Card.")
	Attribute("skeptic_status", String, "Skeptic review state for this revision: pending, running, reviewed, same_model_family, waived_while_running, or did_not_run.", func() {
		Enum("pending", "running", "reviewed", "same_model_family", "waived_while_running", "did_not_run")
	})
	Attribute("skeptic_findings", ArrayOf(SkepticFinding), "Findings submitted by the Skeptic for this revision or carried forward by target key.")
	Attribute("approval", PromotionApproval, "Checkpoint 5 approval of this revision, present while suite_commit is still the tests' commit chosen for this revision and (when a promotion target is configured) the promotion target's current binary digests still equal artifacts on this read. It is absent before approve_merge succeeds, whenever the chosen tests' commit or the staged binary digests have changed since, and whenever a configured promotion target's staged binaries cannot be verified (see unverified_approval). It is never hashed into request_revision.")
	Attribute("unverified_approval", UnverifiedApproval, "Saved Checkpoint 5 approval of this revision when suite_commit still matches the chosen tests' commit and promotion settings are configured, but the staged binaries could not be verified on this read. At most one of approval or unverified_approval is set. It is never saved to disk or hashed into request_revision.")
	Attribute("last_merge", MergedChange, "The latest landing Highbay recorded for this change, returned by get_change when available. It may name an earlier request_revision. get_build reports the open build's own result.")
	Attribute("landed_approval", PromotionApproval, "The owner's recorded approval of the exact target and run in last_merge, returned by get_change when the change has that approval saved. This describes a past decision and grants no authorization for a new candidate or promotion.")
	Attribute("draft_answers", MapOf(String, String), "Answers the user chose on this revision and has not confirmed, keyed by ambiguity question ID, that the revision already implements: each is one of its question's options, and is that question's draft_option when it names one, so confirm_intent accepts it as it stands. Reported on the change's latest revision: here while no proposal waits, otherwise on proposed_revision. send_team_message records them from a revise_answers context. A revision that keeps the question must still accept the answer, and carries it over unless it adds other options to the question, which the user then answers again; on an agreed revision an answer here can equal the confirmed one, when the user took back a change they had asked for. Never part of request_revision.")
	Attribute("pending_answers", MapOf(String, String), "Answers the user asked the guide to implement on this revision, keyed by ambiguity question ID, that the revision does not implement yet: the user's own text, or an option other than the question's draft_option. Reported on the change's latest revision: here while no proposal waits, otherwise on proposed_revision. revise_change accepts a new revision only when it keeps each of these questions with the answer as its draft_option; they then appear in that revision's draft_answers. Never part of request_revision.")
	Attribute("proposed_revision", ProposedRevision, "The revision the guide proposed beside this confirmed revision, while it waits for the user to adopt or decline it; absent otherwise. This card's own fields describe the revision in force.")
	Attribute("early_agreement_review", EarlyAgreementReview, "The accepted proposal's waived review. When reported is false, the Skeptic reads and reports on proposal_revision even if another proposal is waiting.")
	Attribute("design_updates", DesignUpdates, "The change owner's current Design updates history, available when the user reads this change with get_change.")
	Required("change_id", "status", "prompt", "summary", "question_carries", "earlier_answer_reviews", "earlier_example_reviews", "earlier_preserved_reviews", "examples", "preserved_behaviors", "based_on", "request_revision")
})

// ConfirmIntentPayload locks the user's confirmed ambiguity answers and example table at CP1.
var ConfirmIntentPayload = Type("ConfirmIntentPayload", func() {
	Description("The user's confirmation of Checkpoint 1 ambiguity answers and concrete examples.")
	Attribute("change_id", String, "Change identifier.")
	Attribute("request_revision", String, "Reviewed CP1 request_revision digest being confirmed.")
	Attribute("reviewed_predecessors", ArrayOf(ChangeRevision), "The exact earlier agreements or waiting drafts the person reviewed, in the order of the proposal's earlier requests. Use the earlier request's agreed revision when Studio reports one, and the recorded revision while it still awaits agreement. When agreeing to several requests together, use the saved agreement returned for each earlier request. Send an empty list for a standalone change.")
	Attribute("reviewed_choices", ArrayOf(AgreementChoice), "The choices the person saw in the proposal's agreement review, or the earlier proposal's review when several requests are agreed together. Send [] when there are none. Highbay refuses with conflict when agreeing would save anything else. Refining an agreement already in force does not use this list.")
	Attribute("reviewed_removals", ArrayOf(DroppedChoice), "The earlier choices the person reviewed as ending with this Agreement, exactly as listed beside the reviewed choices. Send [] when there are none.")
	Attribute("answers", MapOf(String, String), "Selected resolution per ambiguity question ID. Answer every current question, and give each value exactly as one string from that question's options, character for character. On a waiting proposal, an answer must match any answer already recorded for that question. A decision that no option expresses, or an option other than a question's draft_option, goes to the guide first (send_team_message with a revise_answers context); the user confirms the revision that implements it.")
	Attribute("examples", ArrayOf(AcceptanceExample), "The complete example table. For a Studio change, send the saved revision's exact table, which may be empty when its examples are on Story flows. To change it, request a design change and review the revised proposal before Agreement. For other changes, include any examples you edited or added. Keep an existing example's id and give a new example a unique, non-blank id.")
	Attribute("waive_skeptic", Boolean, "When true, waives an unstarted or still-running Skeptic pass and records skeptic_status as waived_while_running. Findings that already need the person's decision still block Agreement.", func() {
		Default(false)
	})
	Attribute("waive_review_id", ReviewID, "Required with waive_skeptic. The current review_id shown for the proposal whose Skeptic review the person chooses to waive.")
	Attribute("keep_architecture", KeepProposalArchitecture, "The owner's explicit choice to keep the architecture with this proposal. Send only when the named proposal offers the choice.")
	Required("change_id", "request_revision", "reviewed_predecessors", "reviewed_choices", "reviewed_removals", "answers", "examples")
})

// C4Container describes one architecture element in a Checkpoint 2 preview.
var C4Container = Type("C4Container", func() {
	Description("Architecture element declared by the target Goa, Goa-AI, or Model design.")
	Attribute("id", String, "Stable container identifier.")
	Attribute("name", String, "Human-readable container name.")
	Attribute("kind", String, "Declared service, agent, toolset, person, system, container, or component.", func() {
		Enum("service", "agent", "toolset", "person", "system", "container", "component")
	})
	Attribute("description", String, "Summary of the container's responsibility.")
	Required("id", "name", "kind", "description")
})

// C4Edge describes a directed contract relationship between two C4 containers.
var C4Edge = Type("C4Edge", func() {
	Description("Directed contract relationship between two C4 containers.")
	Attribute("from_id", String, "Source container ID.")
	Attribute("to_id", String, "Target container ID.")
	Attribute("protocol", String, "Contract or transport relationship.")
	Required("from_id", "to_id", "protocol")
})

// AgentPolicy reports the evaluated Goa-AI runtime guardrails and cache policy for one agent.
var AgentPolicy = Type("AgentPolicy", func() {
	Description("Evaluated Goa-AI cost, safety, history, and cache policy for a single agent.")
	Attribute("agent_id", String, "Scoped agent container identifier.")
	Attribute("max_execution_seconds", Int, "Per-run execution time budget in seconds.")
	Attribute("max_tool_calls", Int, "Per-run retrieval tool-call budget.")
	Attribute("max_recovery_turns", Int, "Maximum consecutive recovery turns after validation failure.")
	Attribute("compress_at_turns", Int, "Turn threshold for history compression.")
	Attribute("keep_recent_turns", Int, "Recent turns retained uncompressed.")
	Attribute("cache_after_system", Boolean, "True when prompt caching places a checkpoint after system prompts.")
	Attribute("cache_after_tools", Boolean, "True when prompt caching places a checkpoint after tool definitions.")
	Required(
		"agent_id",
		"max_execution_seconds",
		"max_tool_calls",
		"max_recovery_turns",
		"compress_at_turns",
		"keep_recent_turns",
		"cache_after_system",
		"cache_after_tools",
	)
})

// ToolInputBinding lists the compiled ordinary and lookup input choices for
// one consumer; it does not assert which installer the application invokes.
var ToolInputBinding = Type("ToolInputBinding", func() {
	Description("Compiled consumer input contracts declared for one selected tool. The application installs a binder and supplies values at runtime; compilation does not prove that wiring.")
	Attribute("args_schema", String, "Generated ordinary bound model input.")
	Attribute("text_only_args_schema", String, "Generated ordinary text-only input, when supported.")
	Attribute("lookup_args_schema", String, "Generated lookup-key input, when declared; application lookup values are not inspected.")
	Attribute("lookup_text_only_args_schema", String, "Generated text-only lookup-key input, when supported.")
	Attribute("injected_fields", ArrayOf(String), "Compiler-listed fields supplied outside the ordinary bound model input.")
	Required("args_schema", "injected_fields")
})

// ToolContract reports the evaluated tool schema, server-data injections,
// confirmation gate, and bounded-result contract for one tool.
var ToolContract = Type("ToolContract", func() {
	Description("Evaluated Goa-AI tool contract summary surfaced at Checkpoint 2.")
	Attribute("id", String, "Consumer agent ID followed by the compiler's tool ID (<agent_id>/<tool_id>).")
	Attribute("toolset", String, "Compiler-selected toolset registration route.")
	Attribute("name", String, "Tool name.")
	Attribute("description", String, "Tool description.")
	Attribute("args_schema", String, "Generated provider model input before consumer binding.")
	Attribute("text_only_args_schema", String, "Generated provider text-only input, when supported.")
	Attribute("input_binding", ToolInputBinding, "Compiled consumer input choices, when binding is declared.")
	Attribute("return_schema", String, "Generated model-visible result schema; empty when the tool declares no result.")
	Attribute("injected_fields", ArrayOf(String), "Compiler-listed runtime or provider fields omitted from the provider model input.")
	Attribute("requires_ui", Boolean, "True when the tool requires a UI-capable runtime.")
	Attribute("requires_confirmation", Boolean, "True when the tool declares a design-time Confirmation gate. This is a declaration: it does not show that the application delivers the approval request or continues after the answer.")
	Attribute("bounded_result", Boolean, "True when the tool declares a BoundedResult cursor/truncation contract.")
	Required(
		"id",
		"toolset",
		"name",
		"description",
		"args_schema",
		"return_schema",
		"injected_fields",
		"requires_confirmation",
		"requires_ui",
		"bounded_result",
	)
})

// DesignSnapshot is an immutable copy of a Go module holding a Goa design.
var DesignSnapshot = Type("DesignSnapshot", func() {
	Description("Exact files of one Go module containing a Goa/Goa-AI design package at design/. Paths are clean, relative to the module root, and name only .go, go.mod and go.sum files; go.mod, go.sum and at least one design/*.go file are required. The evaluator stages exactly these bytes, resolves dependencies only from go.mod and go.sum, and never reads host paths.")
	Attribute("files", MapOf(String, String), "File contents keyed by module-relative path, such as design/design.go or go.mod.")
	Required("files")
})

// PreviewArchitecturePayload is the input to the CP2 preview_architecture tool.
var PreviewArchitecturePayload = Type("PreviewArchitecturePayload", func() {
	Description("Request for the Checkpoint 2 C4 topology and guardrails of one saved Change Card revision, from the architecture saved with it.")
	Attribute("change_id", String, "Change Card identifier.")
	Attribute("request_revision", String, "request_revision of the revision to show: the revision in force, confirmed or awaiting confirmation, or the revision proposed beside a confirmed card.")
	Required("change_id", "request_revision")
})

// ArchitecturePreviewResult is the output of the CP2 preview_architecture tool.
var ArchitecturePreviewResult = Type("ArchitecturePreviewResult", func() {
	Description("Checkpoint 2 C4 container topology, tool contracts, per-agent Goa-AI guardrails, derived from the evaluated candidate design.")
	Attribute("change_id", String, "Bound Change Card identifier.")
	Attribute("request_revision", String, "Bound CP1 request_revision digest.")
	Attribute("design_digest", String, "SHA-256 digest of the design snapshot the revision's refresh evaluated (sorted path and content pairs).")
	Attribute("system_name", String, "API or primary service name declared in the design.")
	Attribute("containers", ArrayOf(C4Container), "Derived C4 containers.")
	Attribute("edges", ArrayOf(C4Edge), "Validated directed edges between declared containers.")
	Attribute("agent_policies", ArrayOf(AgentPolicy), "Evaluated Goa-AI runtime policies per declared agent.")
	Attribute("tools", ArrayOf(ToolContract), "Evaluated Goa-AI tool contracts.")
	Attribute("banner", String, "Plain-English summary of topology and guardrails.")
	Required(
		"change_id",
		"request_revision",
		"design_digest",
		"system_name",
		"containers",
		"edges",
		"agent_policies",
		"tools",
		"banner",
	)
})

// DraftOverridePayload is the input to the CP3 Fast Draft Mode tool.
var DraftOverridePayload = Type("DraftOverridePayload", func() {
	Description("Replace a registered prompt template on the live target started by start_live_target.")
	Attribute("service_key", String, "Service that owns the prompt, required when more than one live service registers the same prompt ID.", func() {
		Pattern(nonBlank)
	})
	Attribute("prompt_id", String, "Identifier of the registered prompt to update.", func() {
		Pattern(nonBlank)
	})
	Attribute("new_content", String, "Replacement text for the prompt template.", func() {
		Pattern(nonBlank)
	})
	Required("prompt_id", "new_content")
})

// DraftOverrideResult reports the prompt version accepted by the live target.
var DraftOverrideResult = Type("DraftOverrideResult", func() {
	Description("The live target's confirmation that it saved the prompt draft.")
	Attribute("prompt_version", String, "Version of the accepted prompt text, as the live target returned it.")
	Attribute("message", String, "Operator-facing status explanation.")
	Required("prompt_version", "message")
})

// StartLiveTargetPayload names the candidate commit a CP3 live target runs.
var StartLiveTargetPayload = Type("StartLiveTargetPayload", func() {
	Description("Owned, confirmed change and candidate commit to build and run as this server's live CP3 target.")
	Attribute("change_id", String, "Owned, confirmed change from get_builder_assignment.", func() { MinLength(1) })
	Attribute("candidate_commit", String, "Full commit ID to build, in the candidate repository's object format.", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
		Example("4f0b3c1d2e5a6978877665544332211009988776")
	})
	Required("change_id", "candidate_commit")
})

// LiveTargetRecord describes the live CP3 target a server now runs.
var LiveTargetRecord = Type("LiveTargetRecord", func() {
	Description("The live CP3 target this server runs and binds draft_override to.")
	Attribute("candidate_commit", String, "The commit the live target was built from.")
	Attribute("url", String, "Loopback origin of the running candidate, for trying requests such as its own API directly.")
	Attribute("message", String, "Operator-facing status explanation.")
	Required("candidate_commit", "url", "message")
})

// StopLiveTargetResult reports whether a live CP3 target was stopped.
var StopLiveTargetResult = Type("StopLiveTargetResult", func() {
	Description("Result of stopping this server's live CP3 target.")
	Attribute("stopped", Boolean, "True when a live target was running and is now stopped; false when none was running.")
	Attribute("message", String, "Operator-facing status explanation.")
	Required("stopped", "message")
})

// LiveTargetNone is the live target state when none runs.
var LiveTargetNone = Type("LiveTargetNone", func() {
	Description("No live target is running.")
})

// LiveTargetStarting is a live target that is being built and started.
var LiveTargetStarting = Type("LiveTargetStarting", func() {
	Description("A live target is being built from a commit and started. It cannot be stopped until the start finishes.")
	Attribute("candidate_commit", String, "The commit being built.")
	Attribute("since", String, "When the start began.", func() { Format(FormatDateTime) })
	Required("candidate_commit", "since")
})

// LivePrompt is one prompt whose draft a running live target accepted.
var LivePrompt = Type("LivePrompt", func() {
	Description("A prompt whose text the live target replaced with an accepted draft, and the version now in force. There is one entry per (service_key, prompt_id): a later draft of the same prompt replaces it. The text itself is never returned.")
	Attribute("service_key", String, "Service key owning this prompt in a multi-service live target.", func() {
		MinLength(1)
	})
	Attribute("prompt_id", String, "Registered prompt identifier.")
	Attribute("version", String, "Version of the text in force, as the live target returned it.")
	Attribute("accepted_at", String, "When the live target first accepted the version in force. A later draft that the target answers with the same version, such as the same text sent again, keeps this time.", func() { Format(FormatDateTime) })
	Required("prompt_id", "version", "accepted_at")
})

// LiveServiceTarget describes one running service process inside a multi-binary live target.
var LiveServiceTarget = Type("LiveServiceTarget", func() {
	Description("Loopback endpoint and discovered prompt IDs of one running service inside a live target.")
	Attribute("service_key", String, "Service key declared in the system design.", func() { MinLength(1) })
	Attribute("url", String, "Loopback origin of this service.")
	Attribute("available_prompts", ArrayOf(String), "Registered prompt IDs advertised by GET /prompts on this service.")
	Required("service_key", "url", "available_prompts")
})

// RunningLiveTarget is a live target that is running.
var RunningLiveTarget = Type("RunningLiveTarget", func() {
	Description("A running live target.")
	Attribute("candidate_commit", String, "The commit it was built from.")
	Attribute("url", String, "The primary edge origin it listens on, as its evaluator suite reported it.")
	Attribute("started_at", String, "When it became ready.", func() { Format(FormatDateTime) })
	Attribute("prompts", ArrayOf(LivePrompt), "One entry per prompt whose draft it accepted, sorted by service_key and prompt_id; empty when none.")
	Attribute("services", ArrayOf(LiveServiceTarget), "Per-service loopback origins and discovered prompt registries for multi-service live targets.")
	Attribute("target_id", BuildTargetID, "Exact target selected at start. Absent only when a stored evaluator starts a confirmed change with no open build.")
	Attribute("environment", String, "Dependency profile used for this start, when one was recorded.")
	Attribute("active_model", ModelConnection, "Model connection supplied when this result started.")
	Required("candidate_commit", "url", "started_at", "prompts", "active_model")
})

// LiveTargetNotConfirmedStopped is a live target whose processes could not
// be confirmed stopped.
var LiveTargetNotConfirmedStopped = Type("LiveTargetNotConfirmedStopped", func() {
	Description("A live target whose processes could not be confirmed stopped. No other live target can start until they are.")
	Attribute("candidate_commit", String, "The commit it was built from.")
	Attribute("message", String, "What happened and what to do next.")
	Required("candidate_commit", "message")
})

// LiveTargetEnded is the last ready target that ended unexpectedly after
// the server confirmed that all its processes stopped.
var LiveTargetEnded = Type("LiveTargetEnded", func() {
	Description("The last ready target ended unexpectedly and its processes are confirmed stopped. This in-memory observation lasts until an explicit stop, an accepted replacement, or a server restart. It contains no address, prompt, credential or provider detail.")
	Attribute("candidate_commit", String, "The commit the ended target ran.")
	Attribute("started_at", String, "When that target became ready.", func() { Format(FormatDateTime) })
	Attribute("ended_at", String, "When the server observed that target ending.", func() { Format(FormatDateTime) })
	Attribute("message", String, "Fixed explanation of what is known and the builder's next step.")
	Required("candidate_commit", "started_at", "ended_at", "message")
})

// LiveTargetStatus is this server's live target in exactly one state.
var LiveTargetStatus = Type("LiveTargetStatus", func() {
	Description("This server's live target, as get_live_target reports it.")
	OneOf("live_target", "none when no live target runs; starting while one is built and started; running with its commit, address, start time and the prompts whose drafts are in force; not_confirmed_stopped when its processes could not be confirmed stopped; ended when a ready target ended unexpectedly and cleanup is confirmed.", func() {
		TypeName("LiveTargetLifecycle")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("none", LiveTargetNone)
		Attribute("starting", LiveTargetStarting)
		Attribute("running", RunningLiveTarget)
		Attribute("not_confirmed_stopped", LiveTargetNotConfirmedStopped)
		Attribute("ended", LiveTargetEnded)
	})
	Required("live_target")
})

// ModelNone is the model connection when no model is chosen.
var ModelNone = Type("ModelNone", func() {
	Description("No model is chosen. A written-tests live target requires a model choice; a target using stored verification settings may start without one.")
})

// ModelDirect is a direct model provider and model name.
var ModelDirect = Type("ModelDirect", func() {
	Description("A direct model provider and model name. The provider's request settings stay in the project server's memory and are never returned.")
	Attribute("provider", String, "Direct model provider.", func() {
		Enum("anthropic", "openai")
	})
	Attribute("model_name", String, "Provider model identifier.", func() {
		MinLength(1)
	})
	Required("provider", "model_name")
})

// ModelGateway is a running goa-ai model gateway.
var ModelGateway = Type("ModelGateway", func() {
	Description("A running goa-ai model gateway, which chooses the model.")
	Attribute("gateway_addr", String, "Plaintext gRPC host:port of the gateway.", func() {
		MinLength(1)
	})
	Required("gateway_addr")
})

// ModelConnection is the model choice live targets started afterwards use.
var ModelConnection = Type("ModelConnection", func() {
	Description("A model connection for the agents in the application: none, a direct provider, or a gateway.")
	OneOf("connection", "none when no model is chosen; direct with a provider and model name; gateway with a model gateway address.", func() {
		TypeName("ModelEndpoint")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("none", ModelNone)
		Attribute("direct", ModelDirect)
		Attribute("gateway", ModelGateway)
	})
	Required("connection")
})

// ApproveMergePayload is the input to the CP5 approve_merge tool.
var ApproveMergePayload = Type("ApproveMergePayload", func() {
	Description("Identifies the confirmed Change Card revision, the candidate commit being promoted, and the verification report to check. Which tests' commit the report must have run comes from the project's stored verification settings or the tests Highbay accepted for the revision's build, and the report itself and the measured candidate binary digests come from the control plane's promotion target, never from the caller.")
	Attribute("change_id", String, "Confirmed Change Card identifier.")
	Attribute("request_revision", String, "Exact agreed revision the selected run checked.")
	Attribute("target_id", BuildTargetID, "Exact build target the owner saw and selected.")
	Attribute("run_id", String, "Exact completed run the owner selected for approval.", func() { MinLength(1) })
	Attribute("candidate_commit", String, "Full commit ID of the candidate being promoted (40 or 64 lowercase hex characters).", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
	})
	Attribute("report_digest", String, "SHA-256 digest of the CP4 verification report written by highbay verify (64 lowercase hex characters).", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Required("change_id", "request_revision", "candidate_commit", "report_digest", "target_id", "run_id")
})

// DiffPayload is the input to the structural design and module diff tool.
var DiffPayload = Type("DiffPayload", func() {
	Description("Previous and candidate design modules to compare structurally, each evaluated with its own go.mod dependencies.")
	Attribute("old", DesignSnapshot, "Previous design module.")
	Attribute("new", DesignSnapshot, "Candidate design module.")
	Required("old", "new")
})

// DiffResult reports structural declaration and go.mod version deltas without a blanket compatibility claim.
var DiffResult = Type("DiffResult", func() {
	Description("Structural diff of evaluated Goa/Goa-AI declarations and go.mod directives.")
	Attribute("has_changes", Boolean, "True when any declaration, evaluated contract schema, or module directive changed.")
	Attribute("added_declarations", ArrayOf(String), "Added scoped declarations.")
	Attribute("removed_declarations", ArrayOf(String), "Removed scoped declarations.")
	Attribute("modified_declarations", ArrayOf(String), "Declarations whose evaluated schema, route, or policy changed.")
	Attribute("version_deltas", ArrayOf(String), "Changed module require, replace, or exclude directives.")
	Attribute("summary", String, "Human-readable structural diff summary.")
	Required("has_changes", "added_declarations", "removed_declarations", "modified_declarations", "version_deltas", "summary")
})

// VerifyChangePayload starts Checkpoint 4 verification of one candidate commit.
var VerifyChangePayload = Type("VerifyChangePayload", func() {
	Description("Names the confirmed Change Card revision and the candidate commit to verify. What is built and which tests run come from the project, never from the caller: the candidate commit's programs and the tests Highbay accepted for the user's build of the revision or, with stored verification settings, the programs and evaluator suite those settings name.")
	Attribute("change_id", String, "Confirmed Change Card identifier.")
	Attribute("request_revision", String, "Current request_revision of the confirmed Change Card.")
	Attribute("candidate_commit", String, "Full commit ID of the candidate to build and verify (40 or 64 lowercase hex characters).", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
	})
	Required("change_id", "request_revision", "candidate_commit")
})

// GetVerificationPayload names one verification run.
var GetVerificationPayload = Type("GetVerificationPayload", func() {
	Description("Identifies a verification run returned by verify_change.")
	Attribute("run_id", String, "Verification run identifier returned by verify_change.")
	Required("run_id")
})

// VerificationCheck is one check of a repair scenario.
var VerificationCheck = Type("VerificationCheck", func() {
	Description("One deterministic check of a repair scenario.")
	Attribute("name", String, "Check name.")
	Attribute("passed", Boolean, "Whether the check passed.")
	Attribute("diagnostic", String, "Why the check failed; empty when it passed.")
	Required("name", "passed")
})

// VerificationScenario is one declared scenario in the builder view.
var VerificationScenario = Type("VerificationScenario", func() {
	Description("One declared scenario as builders see it. Repair scenarios carry their name, checks and environment error; holdout scenarios appear only as holdout-<n> with their outcome.")
	Attribute("id", String, "Scenario name for a repair scenario, or holdout-<n> for a holdout.")
	Attribute("outcome", String, "How the scenario ended.", func() {
		Enum("passed", "failed", "not_run", "harness_error")
	})
	Attribute("checks", ArrayOf(VerificationCheck), "The repair scenario's checks; empty for holdouts.")
	Attribute("error", String, "The repair scenario's environment error; empty for holdouts.")
	Required("id", "outcome")
})

// VerificationCounts counts declared scenarios by outcome.
var VerificationCounts = Type("VerificationCounts", func() {
	Description("Every declared scenario, counted by outcome.")
	Attribute("required", Int, "Scenarios the suite declares.")
	Attribute("passed", Int, "Scenarios that passed.")
	Attribute("failed", Int, "Scenarios whose checks failed.")
	Attribute("not_run", Int, "Declared scenarios the suite did not report.")
	Attribute("harness_error", Int, "Scenarios that could not be evaluated.")
	Required("required", "passed", "failed", "not_run", "harness_error")
})

// BuilderVerificationReport is the builder view of a CP4 report.
var BuilderVerificationReport = Type("BuilderVerificationReport", func() {
	Description("The builder view of a Checkpoint 4 verification report: counts, verdict and repair scenario checks. Holdout details, evidence and logs stay with the evaluator.")
	Attribute("report_digest", String, "SHA-256 digest of the full report the evaluator saved; approve_merge and highbay approve take this digest.")
	Attribute("counts", VerificationCounts, "Every declared scenario, counted by outcome.")
	Attribute("passed", Boolean, "The verdict: true only when every declared scenario passed and the suite ran cleanly.")
	Attribute("suite_failed", Boolean, "Whether the evaluator suite itself failed or ended abnormally.")
	Attribute("scenarios", ArrayOf(VerificationScenario), "Every declared scenario in declaration order.")
	Required("report_digest", "counts", "passed", "suite_failed", "scenarios")
})

// MissingStoryTest identifies a required public scenario the suite omitted.
var MissingStoryTest = Type("MissingStoryTest", func() {
	Description("A finished flow from the accepted Story and the public scenario its project suite did not declare.")
	Attribute("story", String, "Story that contains the finished flow.")
	Attribute("flow_key", String, "Key of the finished flow in that Story.")
	Required("story", "flow_key")
})

// VerificationCompleted is the state of a run that produced a report.
var VerificationCompleted = Type("VerificationCompleted", func() {
	Description("The run produced a verification report. An omitted Story test prevents approval even when the suite passed.")
	Attribute("suite_id", String, "Evaluator suite the report was produced by.")
	Attribute("environment", String, "Dependency profile the suite ran the candidate with, such as sim.")
	Attribute("report", BuilderVerificationReport, "The builder view of the report.")
	Attribute("missing_required_tests", ArrayOf(MissingStoryTest),
		"Finished Story flows whose required public scenarios the suite did not declare. Empty when no known requirement is missing.")
	Required("suite_id", "environment", "report", "missing_required_tests")
})

// VerificationStartupFailure identifies the approved resource that needs
// attention before the person retries startup.
var VerificationStartupFailure = Type("VerificationStartupFailure", func() {
	Description("A service or local dependency in the approved setup could not start. The resource key and cause tell the person what to fix before retrying startup.")
	Attribute("resource", String, "Key of the service or dependency that could not start.", func() {
		MinLength(1)
	})
	Attribute("resource_kind", String, "Which kind of resource the key names.", func() {
		Enum("service", "dependency")
	})
	Attribute("cause", String, "Why the approved resource could not start.", func() {
		Enum("container_engine_unavailable", "port_refused", "readiness_timeout", "process_failed")
	})
	Attribute("scenario_total", Int, "Number of scenarios declared by this run's suite before startup stopped.", func() {
		Minimum(0)
	})
	Required("resource", "resource_kind", "cause", "scenario_total")
})

// VerificationNotCompleted is the state of a run that produced no report.
var VerificationNotCompleted = Type("VerificationNotCompleted", func() {
	Description("The run was accepted but did not complete: a step failed, or its processes ended or were canceled or timed out before it finished. The summary states where it stopped, without command output; full evidence, including any partial report saved while it was being stopped, stays with the evaluator.")
	Attribute("kind", String, "execution_failed when a step failed; interrupted when the run's process ended before it finished.", func() {
		Enum("execution_failed", "interrupted")
	})
	Attribute("stage", VerificationStage, "Where the run stopped.")
	Attribute("summary", String, "Builder-safe description of what stopped the run; never command output.")
	Attribute("startup_failure", VerificationStartupFailure, "The approved resource that could not start, returned when stage is startup.")
	Required("kind", "stage", "summary")
})

// VerificationRun reports one CP4 verification run.
var VerificationRun = Type("VerificationRun", func() {
	Description("One Checkpoint 4 verification run of a candidate commit for a confirmed Change Card revision, and its current state. The run keeps the revision it was started for, so a later confirm_intent does not change it.")
	Attribute("run_id", String, "Verification run identifier; get_verification takes it.")
	Attribute("change_id", String, "Change Card whose agreement closes the ordered set checked by this run.")
	Attribute("target_id", BuildTargetID, "Exact build target Highbay accepted for this run.")
	Attribute("agreements", ArrayOf(AgreedChangeSummary), "Agreements checked by this run in design order, including after another target replaces it.", func() { MinLength(1) })
	Attribute("request_revision", String, "Change Card revision the run verifies.")
	Attribute("candidate_commit", String, "Candidate commit the run builds and verifies.")
	Attribute("suite_commit", String, "Commit of the tests the run uses: the operator's evaluator, or the tests accepted for the change's build.")
	Attribute("accepted_at", String, "When the run was accepted.", func() { Format(FormatDateTime) })
	Attribute("inputs_current", Boolean, "Whether this run's agreed revision and selected tests match the current Change Card and the usable build or the stored verification settings. For a Studio build, the run must also match the saved assembled commit and accepted target. This observation does not establish the current candidate working tree, deployment or approval.")
	Attribute("candidate_binaries_dir", String, "Absolute folder containing the binaries built by this completed run. Returned only to the user when promotion settings are configured, so the user can publish these exact binaries before approval. Agents never receive this private path.", func() { MinLength(1) })
	Extend(verificationTestProvenance)
	OneOf("state", "Exactly one of running, completed or not_completed.", func() {
		TypeName("VerificationRunState")
		Attribute("running", VerificationRunning)
		Attribute("completed", VerificationCompleted)
		Attribute("not_completed", VerificationNotCompleted)
	})
	Required("run_id", "change_id", "request_revision", "candidate_commit", "suite_commit", "accepted_at", "inputs_current", "test_source", "state", "target_id", "agreements")
})

// OperatorEvaluatorTests is a run whose tests are the operator's evaluator.
var OperatorEvaluatorTests = Type("OperatorEvaluatorTests", func() {
	Description("The run used the operator's evaluator: the one stored with highbay verification set, or the one named on highbay verify's command line.")
})

// AgentWrittenTests is a run whose tests a test writer on this machine wrote.
var AgentWrittenTests = Type("AgentWrittenTests", func() {
	Description("The run used the tests Highbay accepted for the change's build, which a separate agent on this machine wrote.")
	Attribute("commit", String, "Commit Highbay recorded the accepted tests at; the same as suite_commit.")
	Attribute("notice", String, "Always: These tests were written by a separate agent on this machine and are not isolated from the builder.")
	Required("commit", "notice")
})

// ListVerificationsPayload names the Change Card whose verification runs are listed.
var ListVerificationsPayload = Type("ListVerificationsPayload", func() {
	Description("Identifies the Change Card whose verification runs are listed for its owner.")
	Attribute("change_id", String, "Change Card identifier.", func() {
		MinLength(1)
	})
	Required("change_id")
})

// VerificationListResult lists the owner's verification runs for one Change Card.
var VerificationListResult = Type("VerificationListResult", func() {
	Description("All Checkpoint 4 verification runs started by the owner for one Change Card, ordered newest first by accepted_at (tie-broken by run_id).")
	Attribute("change_id", String, "Change Card identifier.")
	Attribute("runs", ArrayOf(VerificationRun), "Verification runs for change_id in newest-first order.")
	Attribute("unreadable_run_ids", ArrayOf(String), "Run IDs whose saved records could not be read and are therefore missing from runs, in run ID order. Empty when every started run was read: a non-empty list means this listing is partial.")
	Required("change_id", "runs", "unreadable_run_ids")
})

var _ = Service("highbay", func() {
	Description("Owns Highbay's software factory lifecycle across Checkpoint 1 intent and Story Change Cards, Checkpoint 2 C4 architecture and guardrail previews, Checkpoint 3 live target prompt overrides, Checkpoint 4 verification runs, Checkpoint 5 promotion approvals and merges, and the browser workspace's team conversation and terminal controls.")
	Error("forbidden", ErrorResult, "The authenticated caller may not perform this operation or does not own the resource.")
	HTTP(func() { Response("forbidden", StatusForbidden) })

	MCP("highbay", "1.0.0")
	JSONRPC(func() {
		POST("/mcp")
	})

	Method("golden_path", func() {
		Description("Serve the Highbay Golden Path architecture playbook for Goa-AI multi-service agentic platforms.")
		Result(String)
		Resource("golden_path", "highbay://golden-path", "text/markdown")
		HTTP(func() {
			GET("/golden-path")
			Response(StatusOK)
		})
	})

	Method("model_diagram_writing", func() {
		Description("Serve the writing guide from Highbay's pinned Model version. The Architect uses it to write C4 designs and the Skeptic uses it to review the evaluated diagrams.")
		Result(String)
		Resource("model_diagram_writing", "highbay://model-diagram-writing", "text/markdown")
		HTTP(func() {
			GET("/model-diagram-writing")
			Response(StatusOK)
		})
	})

	Method("propose_change", func() {
		Description("Save the first Checkpoint 1 Change Card using the person's words from the submitted brief and the caller's analysis. Highbay checks the analysis's structure and cross-field rules, gives ambiguities the IDs <change_id>-ambiguity-NN and examples the IDs check_01, check_02, ... in list order, binds the card to the authenticated owner, and computes request_revision. With story_refresh_op_id, Highbay saves what that succeeded draft operation evaluated: the draft's design, Stories, architecture, go.mod and made-from list; it reads no file. A project with a go.mod requires story_refresh_op_id for a new card; with neither a go.mod nor an op_id, the card records no design. An op_id whose refresh read the draft before the user dropped a build is refused with drafted_before_drop. Every card waits for user confirmation, including a card without ambiguities. Highbay runs no model for this step and cannot judge whether the analysis is complete or correct.")
		Payload(ProposeChangePayload)
		Result(ChangeCard)
		Error("not_found", ErrorResult, "There is no submitted brief for change_id. For a new request in the coding session, call begin_change first.")
		Error("conflict", ErrorResult, "A Change Card already exists; the person saved the request or asked only for a plan, and has not started design; a brief correction is open; the direction must be recorded again on the request's commit; or the analysis does not use the brief's current revision.")
		Error("unprocessable", ErrorResult, "The request could not be accepted: change_id is blank, an ambiguity repeats an option, story_refresh_op_id does not name a current succeeded evaluation of this change's draft, or the project folder holds a go.mod and story_refresh_op_id is missing. The message says which; nothing was saved.")
		Error("drafted_before_drop", ErrorResult, "A build was dropped after this refresh. Call refresh_story to remake and evaluate the draft.")
		Tool("propose_change", "Save the first proposal on the server-issued change_id of a saved brief for the user to review in the browser. Read highbay://golden-path first. Pass the succeeded evaluation's op_id as story_refresh_op_id. A separate drawing review must use the result of refresh_drawing_review for its own change_id. Ground the draft, Story, summary, and examples strictly in capabilities, devices, channels, and external systems the user stated or the project already declares—never invent unstated capabilities or environment assumptions as product defaults, and raise open capability or scope questions as a Decision in design/stories/ on a system design (sending analysis.ambiguities: []) or in analysis.ambiguities in a project without a system design. Highbay keeps the saved brief as the request text. Write the analysis in concise plain domain language for a user who knows only their goal—never mention Highbay's worked example, repository file paths (such as design/design.go), or Highbay's -listen flag, and send preserved_behaviors: [] on a brand-new product. Every card awaits the user's confirmation, including a card without open questions.")
		HTTP(func() {
			POST("/changes/propose")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("drafted_before_drop", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})

	Method("revise_change", func() {
		Description("Save the next revision of an existing Checkpoint 1 Change Card from the change's complete feature request as it now stands, a note saying what this revision changes and why, and the guide's analysis. Only the guide revises a change; only the user confirms or adopts a revision, with confirm_intent on the views page. The request is bound to the latest revision: the proposed revision's request_revision when one waits, otherwise the card's. On a card that was never confirmed, the new revision replaces it. On a confirmed card, the new revision is saved as the proposed revision beside the confirmed one, replacing any earlier proposal, and the confirmed revision stays in force with its answers, confirmation, approval, Stories and design source until the user adopts the proposal with confirm_intent or declines it. The analysis accounts for every example of the revision it revises exactly once, keeping or editing it through prior_id or dropping it through removed_example_ids. Highbay keeps the IDs of kept examples, gives new examples the lowest check_NN ID neither card uses, adopts the evaluated source's design, Stories, architecture, go.mod and made-from list when story_refresh_op_id is given, without reading any file, or keeps every snapshot field of the revision it revises when it is omitted, even with zero Stories, and saves the new revision in needs_confirmation status for the user's review. When the assigned update requires evaluation, the operation must come from refresh_design_update for that assignment. The analysis sends additions, edits, removals, and carries in question_edits. A carry names the Story Decision and the option that implements the earlier answer. The Story commitment is authorized only through Agreement. An edited question keeps its ID and position, and Highbay assigns IDs to new questions. The answers the user chose on the revised revision bind the new one, or the request is refused: it must keep each question listed in pending_answers and name the answer as its draft_option, and on every question it keeps it must still accept the answer listed in draft_answers. The user's recorded answers, and the confirmed answers of an agreed revision, then carry over, as draft_answers, to every question that keeps its ID and whose options and draft_option still accept them; a question that gains an option other than an answer the user was waiting for stays open, so the user answers it again. The new revision has no confirmed answers, confirmed_by or approval: earlier decisions otherwise carry over only where the analysis restates them in its summary, examples or preserved behaviors. The result is the change as get_change returns it. Highbay runs no model for this step and cannot judge whether the analysis is complete or correct. A project with a go.mod refuses an omitted op_id when the revision being revised has no design. A refresh from before the user dropped a build is refused with drafted_before_drop.")
		Payload(ReviseChangePayload)
		Result(ChangeCard)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("conflict", ErrorResult, "request_revision does not name the latest revision (the waiting proposal's, when one waits); read the change with get_change.")
		Error("unprocessable", ErrorResult, "The request could not be accepted: change_id, request_revision, prompt or revision_note is blank, a question edit references an unknown or repeated ID, an ambiguity repeats an option, the analysis does not account for every example of the revision it revises exactly once, the analysis drops or does not implement an answer listed in pending_answers or keeps a question without accepting its answer listed in draft_answers, story_refresh_op_id does not name a current succeeded evaluation of the required source, a card-only assignment tries to replace an existing design, or the project folder holds a go.mod and story_refresh_op_id is missing when the revision being revised has no design. The message says which; the card did not change.")
		Error("drafted_before_drop", ErrorResult, "The evaluation used a design from before a dropped build. The message identifies how the Architect can proceed.")
		Tool("revise_change", "Revise an existing Checkpoint 1 Change Card with updated requirements. Name the latest revision you read in request_revision: proposed_revision.request_revision when get_change shows a proposal waiting, otherwise the card's. Send the complete feature request as it now stands in prompt, restating only what the user asked for and the answers they chose with additions, changes and removals applied (never only the change, and never adding unconfirmed capabilities, devices, or environment assumptions), say in revision_note what this revision changes and why, and send a new analysis made against that revision and the design in your draft folder: keep or edit each of its examples through prior_id, list the dropped ones in removed_example_ids, and restate the confirmed decisions that still hold in summary, examples or preserved_behaviors. When get_change shows pending_answers on that revision, the user is waiting for the draft to implement them: edit each saved question by ID in question_edits, include the user's exact answer in its options, set draft_option to that answer, and change the draft to match. Leave other questions alone unless the revision changes or removes them. On the first Story revision, use carry to name the implemented Decision option for an earlier answer, or remove to ask the person to approve dropping it. If take_design_update requires evaluation, pass the succeeded op_id from refresh_design_update for that assignment as story_refresh_op_id. A card-only assignment keeps the saved design. If it accompanies the first Story design, pass the succeeded evaluation of the ordinary draft or drawing review. For a revision without an assignment, pass that evaluation when adopting a new design. Omit it to keep the revision's design, Stories, architecture, go.mod and made-from list, even with zero Stories. On a confirmed card your revision becomes a proposal beside the confirmed one, which stays in force until the user adopts or declines the proposal on the views page; you cannot withdraw a proposal, only replace it by revising again.")
		HTTP(func() {
			POST("/changes/revise")
			Response(StatusOK)
			Response("drafted_before_drop", StatusConflict)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})

	Method("confirm_intent", func() {
		Description("Confirm or refine a Checkpoint 1 Change Card with the complete ambiguity answers and example table, or adopt the revision the guide proposed beside a confirmed card. Only the user's browser session calls it, from the views page; the guide revises with revise_change and never confirms. Naming the proposed revision's request_revision adopts it: its questions are answered, it becomes the confirmed revision in force under a new request_revision with no approval, and the proposal is gone. While a proposal waits, refining the confirmed revision is refused: adopt or decline the proposal first. Otherwise the request names the card's request_revision. On Studio changes the example table must equal the saved table. The user can request a design change so the guide revises it for review. On other changes, changed answers or examples produce a new request_revision; unchanged ones return the card as it is, with a saved approval returned in approval only while its suite_commit is still the tests' commit chosen for this revision and either no promotion target is configured or its binary digests still match the promotion target's current binaries, or in unverified_approval when a promotion target is configured and cannot measure the candidate's binaries. A decision that no option expresses goes to the guide, which records it with revise_change; the user then confirms the resulting revision. The same holds for an option the draft does not implement: when a question names its draft_option, any other answer is refused until the guide has revised the change so the design, Story, examples and preserved behaviors implement it. Every confirmation drops the answers recorded on the change (draft_answers and pending_answers), including one that changes nothing on an agreed card. The agreement stays available for the owner to add to a build.")
		Payload(ConfirmIntentPayload)
		Result(ChangeCard)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("conflict", ErrorResult, "The selected revision, a recorded answer, a choice the Agreement would save or end, or an earlier request changed after review, or a waiting proposal prevents refinement of the confirmed revision. Review the latest proposal before agreeing. Adopt or decline a waiting proposal before refining its confirmed revision.")
		Error("unprocessable", ErrorResult, "The submitted answers, examples, or System Studio Agreement gate checks did not pass (such as an unresolved Decision on a finished Flow, an unaddressed non-stale Skeptic needs_decision finding, a system design diagnostic or missing service specification, missing Flow or Example coverage, or an unwaived pending/running Skeptic review); the message states which check failed.")
		Error("unavailable", ErrorResult, "Highbay temporarily could not read the saved dependency comparison. No agreement was saved. The current proposal shows how to retry the comparison.")
		Tool("confirm_intent", "Confirm or refine Checkpoint 1 ambiguity answers and example checks for the card's current request_revision, or adopt a waiting proposed revision by naming its request_revision with answers to its questions. Send the exact earlier revisions reviewed, in design order, or an empty list for a standalone change. Send the choices and removals the person reviewed, or empty lists when there are none. If an earlier revision or one of those choices changed, review the latest proposal before confirming. A decision that no option expresses, or an option other than a question's draft_option, goes to the guide, which records it with revise_change; the user then confirms the resulting revision.")
		HTTP(func() {
			POST("/changes/confirm")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("get_change", func() {
		Description("Return the owner's current Change Card, including its request_revision and any waiting proposal. last_merge gives the latest landing Highbay recorded and can name an earlier revision. landed_approval gives the owner's saved approval of that exact result. get_build reports the open build's own result. The approval and unverified_approval fields describe the current revision's promotion approval against today's test and artifact inputs. Reading changes nothing.")
		Payload(GetChangePayload)
		Result(ChangeCard)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Tool("get_change", "Read the current Change Card, its request_revision, and any waiting proposal. last_merge gives the latest landing Highbay recorded and may name an earlier revision. landed_approval gives the owner's approval of that exact result. Use get_build for an open build's result.")
		HTTP(func() {
			GET("/changes/{change_id}")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
		})
	})

	Method("decline_revision", func() {
		Description("Decline the revision the guide proposed beside a confirmed Checkpoint 1 Change Card. The proposal is removed and the confirmed revision in force stays exactly as it was, with its answers, confirmation, approval, Stories and design source. Unfinished Design updates based on proposals newer than the confirmed revision end; change requests and updates based on the confirmed revision stay open. Only the user may decline; the guide replaces a proposal by revising again. The result is the change as get_change returns it.")
		Payload(DeclineRevisionPayload)
		Result(ChangeCard)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("conflict", ErrorResult, "No proposed revision waits, or request_revision does not name it; read the change with get_change.")
		Tool("decline_revision", "Decline the revision the guide proposed beside a confirmed Change Card, naming proposed_revision.request_revision; the confirmed revision stays in force.")
		HTTP(func() {
			POST("/changes/decline")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})

	Method("preview_architecture", func() {
		Description("Return the Checkpoint 2 C4 container topology, tool contracts, and Goa-AI guardrails of one saved Change Card revision, from the architecture its refresh evaluated and the revision saved; it reads and evaluates no file. The revision is the one in force, confirmed or awaiting confirmation, or the one proposed beside a confirmed card, so the user reviews the architecture before confirming: confirming queues the change to build. It refuses a design with no Goa API or Service container and an agent without positive TimeBudget and DefaultCaps(MaxToolCalls). The result reports what the design declares; it does not compare the design with the Change Card's requirements. The guide sees the architecture of an unsaved draft with highbay preview -dir <draft_folder>.")
		Payload(PreviewArchitecturePayload)
		Result(ArchitecturePreviewResult)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("conflict", ErrorResult, "request_revision names neither the revision in force nor the proposed revision, for example a proposal that another proposal replaced; read the current revisions with get_change.")
		Error("unprocessable", ErrorResult, "The request or evaluated design did not meet Checkpoint 2 requirements, or the revision records no architecture to show; the message states which check failed.")
		HTTP(func() {
			POST("/changes/preview")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})

	Method("draft_override", func() {
		Description("Replace a prompt template on the live target started by start_live_target and return the version that target accepted. A rejected update leaves the target's text unchanged. An update_not_confirmed error means the target may or may not have applied the draft.")
		Payload(DraftOverridePayload)
		Result(DraftOverrideResult)
		Error("no_live_target", ErrorResult, "No live target is running, so nothing changed. Call start_live_target with an owned confirmed change_id and a candidate commit first.")
		Error("prompt_not_found", ErrorResult, "The live target has no prompt with this ID; nothing changed.")
		Error("invalid_prompt", ErrorResult, "The live target rejected the template because it does not render; nothing changed.")
		Error("live_target_ended", ErrorResult, "The live target is no longer running; start it again with start_live_target.")
		Error("target_rejected_credential", ErrorResult, "The live target rejected this server's key; nothing changed. Start the target again with start_live_target.")
		Error("update_not_confirmed", ErrorResult, "The live target did not confirm the update, so it may or may not have applied it. Keep the draft and send it again.")
		Tool("draft_override", "Replace a registered prompt template on the live target. Use the prompt ID from the target's prompt list and include service_key when the same ID is registered by multiple live services. Returns the version the target accepted.")
		HTTP(func() {
			POST("/sandbox/draft")
			Response(StatusOK)
			Response("no_live_target", StatusConflict)
			Response("prompt_not_found", StatusNotFound)
			Response("invalid_prompt", StatusUnprocessableEntity)
			Response("live_target_ended", StatusConflict)
			Response("target_rejected_credential", StatusBadGateway)
			Response("update_not_confirmed", StatusBadGateway)
		})
	})

	Method("start_live_target", func() {
		Description("Build the candidate commit for the owner's confirmed change and bind draft_override to this server's one live target. Stored verification settings use the operator's evaluator and need no build. Otherwise the change's current revision must have a build with accepted tests. The candidate programs come from candidate_commit and the test program from the accepted tests commit. When the generated test program declares no model gateway, the target starts without a model connection. Other written test programs require a chosen model. With a direct provider the executor serves the model through a loopback gateway and passes no provider settings to the program. Any local process can use that gateway while the target runs without receiving the provider key. Card, tests, model and plan refusals preserve the running target. After those checks a replacement stops the old target and discards its drafts, even if the new startup fails. An unexpected exit is reported after confirmed cleanup. A server restart leaves no live target.")
		Error("not_found", ErrorResult, "No owned Change Card exists with this change_id.")
		Error("conflict", ErrorResult, "The change is not confirmed, a required commit is unavailable, the project folder was replaced, or the candidate changes hand-written test-module files or shares no history with the accepted tests.")
		Error("no_build", ErrorResult, "The current change revision has no usable build.")
		Error("tests_not_accepted", ErrorResult, "The current build has no accepted tests; the message names who acts next.")
		Error("no_test_layout", ErrorResult, "The candidate or accepted tests lacks the required test layout.")
		Payload(StartLiveTargetPayload)
		Result(LiveTargetRecord)
		Error("live_target_unavailable", ErrorResult, "The server cannot build or start the target. The message identifies unavailable verification, a missing model, or a test program whose declared requirements could not be verified.")
		Error("live_target_failed", ErrorResult, "The live target could not be built or started; the message says which step failed.")
		Tool("start_live_target", "Start the local application for your confirmed change_id at candidate_commit. If it has editable prompts, draft_override can try new wording. Without stored verification settings, the current build's accepted tests start the target. They require a chosen model unless their generated command declares that it can start without one. Tell the user when a refusal names their next step. A refusal preserves a running target. An accepted replacement discards its prompt drafts even if the new start fails. Commit prompt text to preserve it.")
		HTTP(func() {
			POST("/live-target")
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("no_build", StatusConflict)
			Response("tests_not_accepted", StatusConflict)
			Response("no_test_layout", StatusConflict)
			Response(StatusOK)
			Response("live_target_unavailable", StatusNotImplemented)
			Response("live_target_failed", StatusUnprocessableEntity)
		})
	})

	Method("stop_live_target", func() {
		Description("Stop the running candidate named in the request and unbind its prompt drafts. Refuse if the running candidate has changed. If none runs, report that and clear an ended notice for this commit.")
		Payload(func() {
			Attribute("candidate_commit", String, "Full candidate commit returned by start_live_target or get_live_target.", func() {
				Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
			})
			Required("candidate_commit")
		})
		Result(StopLiveTargetResult)
		Error("conflict", ErrorResult, "A different candidate is running. Read the live target before stopping it.")
		Error("live_target_stop_failed", ErrorResult, "The live target's processes could not be confirmed stopped; stop and start Highbay.")
		Tool("stop_live_target", "Stop the candidate_commit returned by start_live_target or get_live_target. This discards every prompt draft applied to it. If a different candidate is now running, read get_live_target again.")
		HTTP(func() {
			DELETE("/live-target")
			Param("candidate_commit")
			Response(StatusOK)
			Response("conflict", StatusConflict)
			Response("live_target_stop_failed", StatusInternalServerError)
		})
	})

	Method("get_live_target", func() {
		Description("Report this server's live target: none; starting, with the commit being built; running, with its commit, its address, when it became ready and, for each prompt whose draft it accepted, the prompt identifier, the version in force and when it was accepted; ended after an unexpected ending with confirmed cleanup, or not confirmed stopped, with what to do next. Prompt text is never returned. It changes nothing and saves nothing: an ended observation lasts until explicit stop, an accepted replacement, or server restart.")
		Result(LiveTargetStatus)
		Tool("get_live_target", "Report this server's live target. It changes nothing. It answers none; starting, with the commit being built; running, with its commit, its address, when it became ready and, for each prompt whose draft it accepted, the prompt identifier, the version in force and when it was accepted (never the text); ended with commit, start and observed end times and a safe next step, or not_confirmed_stopped, with what to do next.")
		HTTP(func() {
			GET("/live-target")
			Response(StatusOK)
		})
	})

	Method("verify_change", func() {
		Description("Start Checkpoint 4 verification of a candidate commit for the owner's confirmed Change Card revision and return its run_id at once. The change's build must be the project's open build, not dropped, and the builder's working copy must have joined it. Every service slice must be checked at the current base_generation and candidate_commit must equal assembled_commit on highbay/build-<n>. Before any run Highbay checks, with git in the project's repository: the candidate is on highbay/build-<n>, descends from the build's base and is not that base (except Tester-only Flow/Example builds), and holds no commit of another build's branch that the base lacks; its authored design files across design/, services/*/design/, diagram/, and docs/design/ match the build's agreed design source version for version; and every design version at its merge base with the project's commit is one the revision was made from. With verification settings stored with highbay verification set, the run uses the operator's evaluator. Otherwise Highbay must have accepted the build's tests: the run builds the candidate's service binaries from the candidate commit and runs the generated entry point of the tests at the accepted commit. The server builds the commit and runs the tests in a separate process that keeps running when the caller disconnects or the server restarts; the builds, the tests and the programs they start run as ordinary processes with the user's file and network access. get_verification reads its state. Only the builder view of the report is ever returned, with where its tests came from. A candidate the user already merged still verifies.")
		Payload(VerifyChangePayload)
		Result(VerificationRun)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("conflict", ErrorResult, "The Change Card is not confirmed or its request_revision does not match, the candidate commit is not in the project's repository or is not the current assembled_commit after all slices pass check_project, the project folder was replaced after the server started, the candidate's authored design files differ from the build's design source, or (without stored verification settings) the candidate changes hand-written files in the test module.")
		Error("no_build", ErrorResult, "No build of this change is open (the user built another change or none), the user dropped it, or the open build is for another revision of the change. The message names what Highbay found and the user's step.")
		Error("tests_not_accepted", ErrorResult, "Without stored verification settings: Highbay has not accepted the tests of the change's build. The message names the test writer's state and who acts, and ends with the step.")
		Error("no_test_layout", ErrorResult, "Without stored verification settings: a commit lacks the test layout highbay init makes, the accepted tests' commit is no longer in the project's repository, or the project folder is not in a git repository. The message names the commit or folder and what is missing, and ends with the step.")
		Error("not_implemented", ErrorResult, "This server has no verification configuration, so it cannot run Checkpoint 4 verifications.")
		Error("assignment_unread", ErrorResult, "A build started after your last assignment read. Stop your current work and call get_builder_assignment without arguments.")
		Error("copy_off_branch", CopyOffBranch, "Git state prevents using the Builder's copy. The message gives the condition and who can act.")
		Error("working_folder_missing", ErrorResult, "Your working folder is missing; ask the user to build this change again on the views page.")
		Error("build_branch_mismatch", ErrorResult, "The candidate is not on your build's branch, does not descend from the build's base, is the base itself, or holds a commit of another build's branch that the base lacks. The message names the commit and, for another build's work, its branch and the files it changed, and states the goal: your branch and working copy hold none of that work.")
		Error("design_changed_outside", ErrorResult, "A design file at the candidate's merge base with the project's commit is not a version the revision was made from: it was changed outside Highbay. The message names the file and the commit. When the change is uncommitted, the user commits the design change in the project folder, then asks the guide to call update_draft, refresh_story and revise_change.")
		Tool("verify_change", "Start verification for the assembled_commit from get_build at its agreed revision. Highbay ordinarily starts verification once the slices pass and the tests are ready. Read the returned run_id with get_verification.")
		HTTP(func() {
			POST("/changes/{change_id}/verifications")
			Response(StatusOK)
			Response("assignment_unread", StatusConflict)
			Response("copy_off_branch", StatusConflict)
			Response("working_folder_missing", StatusConflict)
			Response("build_branch_mismatch", StatusConflict)
			Response("design_changed_outside", StatusConflict)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("no_build", StatusConflict)
			Response("tests_not_accepted", StatusConflict)
			Response("no_test_layout", StatusConflict)
			Response("not_implemented", StatusNotImplemented)
		})
	})

	Method("get_verification", func() {
		Description("Return the current state of a verification run to the owner who started it: running, completed with the builder view of its report, or not completed with where it stopped, and where its tests came from. A run keeps the Change Card revision it was started for. The test writer reads only the runs of a change it has an assignment for.")
		Payload(GetVerificationPayload)
		Result(VerificationRun)
		Error("not_found", ErrorResult, "No verification run exists with this run_id.")
		Error("not_implemented", ErrorResult, "This server has no verification configuration, so it cannot read verification runs.")
		Tool("get_verification", "Read the state of a CP4 verification run started by verify_change.")
		HTTP(func() {
			GET("/verifications/{run_id}")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("not_implemented", StatusNotImplemented)
		})
	})

	Method("list_verifications", func() {
		Description("Return all Checkpoint 4 verification runs started by the owner for a Change Card, ordered newest first by accepted_at (tie-broken by run_id), with each run's current state, the Change Card revision it was started for and where its tests came from. Works whether the Change Card is currently confirmed or in needs_confirmation after a later revision. The test writer lists only the runs of a change it has an assignment for.")
		Payload(ListVerificationsPayload)
		Result(VerificationListResult)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("not_implemented", ErrorResult, "This server has no verification configuration, so it cannot list verification runs.")
		Tool("list_verifications", "List all CP4 verification runs started for a Change Card, newest first.")
		HTTP(func() {
			GET("/changes/{change_id}/verifications")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("not_implemented", StatusNotImplemented)
		})
	})

	Method("approve_merge", func() {
		Description("Record Checkpoint 5 approval for the owner's confirmed Change Card revision. The control plane chooses the tests' commit the same way verify_change does (the suite commit in the project's stored verification settings, or the tests Highbay accepted for the change's build at request_revision), loads the verification report by digest, re-derives the report from its evidence with verify.Approve, and records the approval on the card when the report passed for candidate_commit, request_revision, and that tests' commit. When promotion settings are configured with highbay promotion set (or a PromotionTarget is bound), approve_merge also checks that the staged binaries in <release_dir>/<candidate_commit>/ match the report's binary digests and records those digests in artifacts; without promotion settings, no release folder or staged binaries are required and artifacts is empty. The report's suite_id and environment are what the tests at suite_commit declared and are recorded on the approval without a separate comparison. Nothing is merged or deployed. It checks again, with git, that the candidate is on the build's branch, descends from its base and holds no other build's work.")
		Payload(ApproveMergePayload)
		Result(ChangeCard)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("conflict", ErrorResult, "The Change Card is not confirmed, its request_revision does not match, or the accepted tests changed while approving; confirm the card, read the current revision with get_change, or approve again.")
		Error("no_build", ErrorResult, "Without stored verification settings: the user has not built the change's revision in force with a test writer, so no tests are accepted for it. The message names the revision built, if any, and ends with the user's step.")
		Error("tests_not_accepted", ErrorResult, "Without stored verification settings: Highbay has not accepted the tests of the change's build. The message names the test writer's state and who acts, and ends with the step.")
		Error("unprocessable", ErrorResult, "The verification report did not pass or does not match the Change Card, the chosen tests' commit, or (when promotion settings are configured) the promotion target's staged binary digests.")
		Error("not_implemented", ErrorResult, "This control plane has no verification configuration bound to it.")
		Error("build_branch_mismatch", ErrorResult, "The run's candidate is no longer on the build's branch, or that branch now holds another build's work: the builder verifies again, then the user approves that run.")
		Tool("approve_merge", "Approve the passed run_id for the exact target_id, agreement, candidate and verification report the owner reviewed. With promotion settings, also checks that the staged release binaries match the report.")
		HTTP(func() {
			POST("/changes/approve")
			Response(StatusOK)
			Response("build_branch_mismatch", StatusConflict)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("no_build", StatusConflict)
			Response("tests_not_accepted", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("not_implemented", StatusNotImplemented)
		})
	})

	Method("diff", func() {
		Description("Compare evaluated Goa designs and go.mod directives without emitting a blanket compatibility verdict.")
		Payload(DiffPayload)
		Result(DiffResult)
		Tool("diff", "Compute structural Goa design and go.mod dependency diffs.")
		HTTP(func() {
			POST("/diff")
			Response(StatusOK)
		})
	})

	Method("configure_model", func() {
		Description("Choose, on a running control plane without restarting, the model that CP3 live targets started afterwards receive: a direct provider and model name, whose request settings the highbay command handed to the project server with hand_over_model_settings, or a running gRPC model gateway. With written tests, a direct provider is served by the executor's loopback model gateway and the accepted test program receives only that gateway, never provider settings. The executor-owned gateway has no authentication: any local process, including another user's, can use it while the target runs without receiving the provider key. With stored verification settings, the evaluator receives the choice and its chosen provider's settings. A configured gateway is passed through unchanged.")
		Payload(ConfigureModelPayload)
		Result(ModelConfig)
		Error("unprocessable", ErrorResult, "The field combination is invalid, or the project server holds no request settings for the chosen provider; the message names the provider's key variable and how to hand it over.")
		Error("unavailable", ErrorResult, "The project server is shutting down, to stop or to be replaced by another build, and the choice did not change. Call again on a running server.")
		Tool("configure_model", "Switch the model provider and model name (such as anthropic/claude-sonnet-4-6 or openai/gpt-5.4-mini, whose key the user exported in the shell that ran highbay) or attach a running model gateway address, without restarting the project server. Live targets that start_live_target starts afterwards plan with this model.")
		HTTP(func() {
			POST("/cp1/model")
			Response(StatusOK)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("get_model_connection", func() {
		Description("Report the model choice live targets started afterwards receive: none, a direct provider and model name, or a model gateway address. It starts as none. While no model is chosen, a hand_over_model_settings call that holds a provider's settings selects that provider's default model; every accepted configure_model call replaces the choice. It never returns an API key or any other setting value, and it changes nothing. Verification runs do not use this choice.")
		Result(ModelConnection)
		HTTP(func() {
			GET("/cp1/model")
			Response(StatusOK)
		})
	})

	Method("hand_over_model_settings", func() {
		Description("The highbay command, after it confirms the project server's identity, hands over the request settings of each model provider whose key is set in the shell it runs in: the key and the listed settings that route and authenticate the provider's requests. The project server holds them in memory only and forgets them when it stops. A live target using stored verification settings receives the chosen provider's held settings; a verification with that evaluator receives every held provider's settings. Accepted written tests receive no provider settings in verification or live targets: for a direct live model the executor serves an executor-owned loopback model gateway. It has no authentication: any local process, including another user's, can use it while the target runs without receiving the provider key. The check helper receives none. An absent provider attribute keeps what is held for that provider. A present one replaces everything held for it and must include the provider's key variable; an empty one is refused, because it is neither a way to keep nor a way to forget. A request with neither attribute changes nothing and reports what is held. When no model is chosen and a provider is now held, live targets use that provider's default model, anthropic before openai; any other choice stays. The result names the held variables and the model choice, never a value. Only the highbay command's management credential may call this operation; it is never an MCP tool.")
		Payload(HandOverModelSettingsPayload)
		Result(ModelSettings)
		Error("unprocessable", ErrorResult, "A provider's settings do not include its key variable, or a value contains a NUL character. The message names the provider and the variable, never a value; nothing held changed.")
		Error("unavailable", ErrorResult, "The project server is shutting down, to stop or to be replaced by another build, and nothing held changed. Hand the settings over again to the running server.")
		HTTP(func() {
			POST("/cp1/model/settings")
			Response(StatusOK)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("init_project", func() {
		Description("Initialize a Highbay starter project in the bound workspace. Highbay generates the Go module, service, and verification harness and commits the starter. A clean documentation-only Git repository keeps its branch, history, and tracked documentation. The project is blank unless worked_example requests the worked example. The tool reports progress during generation and publication.")
		Payload(InitProjectPayload)
		Result(InitProjectResult)
		Error("conflict", ErrorResult, "The workspace already holds a project, a pending starter setup, or durable work based on it; the target directory or an existing path cannot be preserved; or repository attribute rules or concurrent branch or working-tree changes stopped starter setup.")
		Error("unprocessable", ErrorResult, "The module path or child directory name is invalid.")
		Error("not_implemented", ErrorResult, "This control plane has no exact Highbay module version configured for starter generation.")
		Tool("init_project", "Initialize a new Highbay starter project inside the bound workspace directory, create its initial Git commit, and switch the server's active workspace to that project. With no arguments, initializes the bound folder in place and derives its module path from the folder name. When the user gives a module path, pass module_path and set dir to \".\" to initialize in place. Pass worked_example: true only when the user asks to see Highbay's worked example. Returns the created commit ID in commit for start_live_target and verify_change.")
		HTTP(func() {
			POST("/workspace/init")
			Response(StatusOK)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("not_implemented", StatusNotImplemented)
		})
	})

	Method("generate_code", func() {
		Description("Read the calling builder's assigned service slice and refresh its generated external-client mocks. Highbay reads the external-client inventory and Go module manifests from the build base, then writes the mock files from the working copy's client interfaces. It returns the files written and any publication warnings.")
		Payload(GenerateCodePayload)
		Result(GenerateCodeResult)
		builderCopyRefusals()
		Error("conflict", ErrorResult, "The open build is for an earlier agreed revision or the caller has no active service slice at the current build base.")
		Error("unprocessable", ErrorResult, "The assigned working copy or one of its external-client interfaces cannot be read or used to generate a mock.")
		Tool("generate_code", "Refresh the generated external-client mocks for your assigned service slice after changing an external-client interface. Use the returned file paths to see which mocks were written.")
		HTTP(func() {
			POST("/workspace/generate")
			Body(GenerateCodePayload)
			Response(StatusOK)
			builderCopyRefusalResponses()
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})

	Method("check_project", func() {
		Description("Check the Builder’s assigned source with the developer’s Go toolchain and GOWORK=off in private operation files. A Studio slice runs tests under services/<service_key>/ and validates service imports. Highbay records a passing check of the clean slice commit at the current build base, assigns any next queued slice, and assembles highbay/build-<n> when all slices are checked. The returned result includes passed and a bounded message. Read the full output with read_check_output.")
		Result(CheckProjectResult)
		builderCopyRefusals()
		Error("conflict", ErrorResult, "All Studio service slices assigned to this Builder slot are already verified at the current base_generation; wait for sibling slices and tests to finish before calling verify_change.")
		Error("unprocessable", ErrorResult, "The working folder contains no Go module.")
		Error("not_implemented", ErrorResult, "This control plane has no check runner configured.")
		Error("unavailable", ErrorResult, "The Go toolchain is unavailable or the project server is stopping.")
		Tool("check_project", "Run the assigned module's tests with the project's local Go toolchain. If the result says running, call check_project again to wait for this check. The completed result includes the verdict and an operation ID for reading the output. Commit your changes under services/<service_key>/ on the branch in your assignment before checking a Studio slice for assembly. A passing check of that commit records the slice. Read more output with read_check_output(op_id). If the check reports missing Go requirements or checksums, call update_dependencies before checking again.")
		HTTP(func() {
			POST("/workspace/check")
			Response(StatusOK)
			builderCopyRefusalResponses()
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("not_implemented", StatusNotImplemented)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("update_dependencies", func() {
		Description("Resolve Go dependencies in private operation files with the developer’s Go toolchain and GOWORK=off. Highbay validates changes to a Studio service slice’s root go.mod and go.sum against the agreed design, records them in the build base, and advances a clean working copy. Other assigned modules use go mod tidy and write changed module manifests back. When the test writer owns eval/, the Builder’s operation skips it.")
		Result(UpdateDependenciesResult)
		builderCopyRefusals()
		Error("conflict", ErrorResult, "All Studio service slices assigned to this Builder slot are already verified, or the open build or shared Studio base changed while resolving dependencies; read the current assignment before retrying.")
		Error("unprocessable", ErrorResult, "The working folder contains no Go module.")
		Error("not_implemented", ErrorResult, "This control plane has no check runner configured.")
		Error("unavailable", ErrorResult, "The Go toolchain is unavailable or the project server is stopping.")
		Tool("update_dependencies", "Resolve missing Go requirements or checksums that check_project reported. Read your current assignment first. For a Studio slice the result tells you whether Highbay advanced your working copy to the new build base. Commit your service changes before checking the slice for assembly.")
		HTTP(func() {
			POST("/workspace/dependencies")
			Response(StatusOK)
			builderCopyRefusalResponses()
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("not_implemented", StatusNotImplemented)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("read_check_output", func() {
		Description("Return one page of check output, with a cursor for the next page and the count of bytes not captured. A direct HTTP read by the browser owner returns up to 1 MiB. Other reads return up to 16 KiB. A repair worker can read only its baseline and repair checks.")
		Payload(ReadCheckOutputPayload)
		Result(CheckOutputPage)
		Error("not_found", ErrorResult, "No accessible output exists for the selected operation.")
		Error("unprocessable", ErrorResult, "The request does not specify exactly one of op_id or cursor, or the cursor is invalid.")
		Tool("read_check_output", "Read up to 16 KiB of saved output for a check you can access. For the first page pass only the check's op_id. For a later page pass only the previous page's next_cursor as cursor. A positive dropped_bytes count means part of the output was not captured.")
		HTTP(func() {
			POST("/workspace/check/output")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	traceMethods()
	storyRefreshMethods()
	teamMethods()
	agentWorkflowMethods()
	mergeReviewMethods()
	changeListMethods()
	briefMethods()
	migrationMethods()
	testRepairMethods()
	buildMethods()
	buildTargetMethods()
	serviceStartupMethods()
	verificationReviewMethod()
	studioMethods()
	designReviewMethods()
	designUpdateMethods()
})

// builderCopyRefusals declares a builder tool's open-build and working-copy refusals.
func builderCopyRefusals() {
	Error("working_copy_busy", ErrorResult, "The Builder's copy is in use or awaits review by the project owner. The message gives the next action.")
	Error("no_build", ErrorResult, "No build is open, or the user dropped it: stop work on it and make no more edits or commits for it. The user starts builds on the views page.")
	Error("assignment_unread", ErrorResult, "A build started after your last assignment read. Stop your current work and call get_builder_assignment without arguments.")
	Error("copy_off_branch", CopyOffBranch, "Git state prevents using the Builder's copy. The message gives the condition and who can act.")
	Error("working_folder_missing", ErrorResult, "Your working folder is missing; ask the user to build this change again on the views page.")
}

// builderCopyRefusalResponses maps the builder working-copy refusals to HTTP.
func builderCopyRefusalResponses() {
	Response("working_copy_busy", StatusConflict)
	Response("no_build", StatusConflict)
	Response("assignment_unread", StatusConflict)
	Response("copy_off_branch", StatusConflict)
	Response("working_folder_missing", StatusConflict)
}
