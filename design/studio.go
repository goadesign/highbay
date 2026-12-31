// This file declares the System Studio live twin schemas, Skeptic review
// submissions, revision-bound Decision answers, Skeptic finding dismissals, and
// diagram layout persistence operations.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// StudioArea describes one domain responsibility Area and its optional C4 container home.
var StudioArea = Type("StudioArea", func() {
	Description("Domain responsibility Area grouping causal Flow steps, optionally placed inside a C4 service container.")
	Attribute("key", String, "Stable Area identifier.", func() { MinLength(1) })
	Attribute("title", String, "Plain-English Area title.", func() { MinLength(1) })
	Attribute("story", String, "Enclosing Story name.", func() { MinLength(1) })
	Attribute("description", String, "Optional explanation of the Area's responsibility.")
	Attribute("container_key", String, "C4 service container key hosting this Area; absent while unassigned in an early draft.")
	Attribute("owned_state", ArrayOf(String), "Durable tables, state records, or stores owned exclusively by this Area.")
	Required("key", "title", "story", "owned_state")
})

// StudioFlowCall names a Goa service method or MCP tool invoked by a Flow step.
var StudioFlowCall = Type("StudioFlowCall", func() {
	Description("Synchronous Goa service method or MCP tool call declared on a Flow step.")
	Attribute("service_key", String, "Target Goa service / C4 container key.", func() { MinLength(1) })
	Attribute("operation", String, "Method or MCP tool name.", func() { MinLength(1) })
	Required("service_key", "operation")
})

// StudioFlowStreamEvent names a Pulse stream topic published by a Flow step.
var StudioFlowStreamEvent = Type("StudioFlowStreamEvent", func() {
	Description("Pulse stream event publication declared on a Flow step.")
	Attribute("stream_key", String, "Pulse stream key.", func() { MinLength(1) })
	Attribute("topic", String, "Published event topic.", func() { MinLength(1) })
	Required("stream_key", "topic")
})

// StudioFlowPoolJob names a Pulse worker-pool job dispatched or processed by a Flow step.
var StudioFlowPoolJob = Type("StudioFlowPoolJob", func() {
	Description("Pulse worker-pool job dispatch or worker execution declared on a Flow step.")
	Attribute("pool_key", String, "Pulse worker pool key.", func() { MinLength(1) })
	Attribute("job_type", String, "Job type name.", func() { MinLength(1) })
	Required("pool_key", "job_type")
})

// StudioFlowStep describes one causal Trigger, Happens, or Reaction step in a Studio Flow.
var StudioFlowStep = Type("StudioFlowStep", func() {
	Description("One causal step in a Flow DAG: Trigger, Happens, or Reaction.")
	Attribute("key", String, "Flow-scoped stable step key.", func() { MinLength(1) })
	Attribute("kind", String, "Causal step role.", func() {
		Enum("trigger", "happens", "reaction")
	})
	Attribute("actor_key", String, "Actor key initiating a Trigger step.")
	Attribute("area_key", String, "Area key hosting this step when assigned.")
	Attribute("chapter", String, "Optional chapter band title for large multi-flow overviews.")
	Attribute("summary", String, "Plain-English step sentence (may be empty in an incomplete early draft).")
	Attribute("description", String, "Optional detailed step explanation.")
	Attribute("sees", String, "Context visible to the actor before a Trigger fires.")
	Attribute("assumptions", ArrayOf(String), "Assumptions declared on this step in source order. Empty when the step declares none.")
	Attribute("after", ArrayOf(String), "Predecessor step keys that precede this step.")
	Attribute("when", String, "Preceding step key that triggers a Reaction.")
	Attribute("by_agent", String, "Goa-AI durable Agent key executing this Reaction when agent-driven.")
	Attribute("requires_confirmation", Boolean, "True when this step gates side effects behind human Confirmation.")
	Attribute("is_outcome", Boolean, "True when this step marks a terminal Flow or Branch outcome.")
	Attribute("branch_label", String, "Authored Branch label when declared inside a Branch; omitted for trunk steps.")
	Attribute("calls", ArrayOf(StudioFlowCall), "Synchronous Goa RPC or MCP calls performed by this step.")
	Attribute("publishes", ArrayOf(StudioFlowStreamEvent), "Pulse stream topics published by this step.")
	Attribute("dispatches", ArrayOf(StudioFlowPoolJob), "Pulse pool jobs dispatched by this step.")
	Attribute("processes", ArrayOf(StudioFlowPoolJob), "Pulse pool jobs processed by this step.")
	Required(
		"key",
		"kind",
		"summary",
		"assumptions",
		"requires_confirmation",
		"is_outcome",
		"after",
		"calls",
		"publishes",
		"dispatches",
		"processes",
	)
})

// StudioFlowBranch describes an alternate or failure causal branch inside a Flow.
var StudioFlowBranch = Type("StudioFlowBranch", func() {
	Description("Named alternate or failure branch inside a Studio Flow, addressed by its authored label.")
	Attribute("label", String, "Authored branch condition label.", func() { MinLength(1) })
	Attribute("step_keys", ArrayOf(String), "Ordered step keys declared inside this branch.")
	Attribute("diagram_view_key", String, "Exact Model dynamic view for this alternate path when at least one step is bound to the model.", func() { MinLength(1) })
	Required("label", "step_keys")
})

// StudioFlowExample describes one concrete per-flow Example with step-level trace values.
var StudioFlowExample = Type("StudioFlowExample", func() {
	Description("Concrete acceptance Example attached to a Flow, supplying input, step values, and expected outcome for Step-through and E2E generation. Incomplete drafts may hold empty input/expect until completed before Agreement.")
	Attribute("key", String, "Flow-scoped Example key.", func() { MinLength(1) })
	Attribute("title", String, "Short domain scenario title.")
	Attribute("input", String, "Concrete starting request and state.")
	Attribute("step_values", MapOf(String, String), "Concrete intermediate payloads or observations keyed by step_key.")
	Attribute("branch_label", String, "Exact alternate path when the example names steps in a single branch.", func() { MinLength(1) })
	Attribute("diagram_view_key", String, "Model view for the example's path. Omitted when the example spans several branches or its path has no Model view.", func() { MinLength(1) })
	Attribute("expect", String, "Expected observable outcome or refusal.")
	Attribute("verification_kind", String, "deterministic or model_judged check classification.", func() {
		Enum("deterministic", "model_judged")
	})
	Required("key", "title", "input", "step_values", "expect", "verification_kind")
})

// StudioProposedDelta describes one structural graph delta previewed on Decision Option hover/focus.
var StudioProposedDelta = Type("StudioProposedDelta", func() {
	Description("Typed structural container, call, stream, confirmation, or area-move delta previewed on Decision Option focus/hover and checked directly against StructuralSnapshot on revision transition.")
	Attribute("op", String, "Structural operation kind.", func() {
		Enum(
			"adds_container",
			"changes_container",
			"removes_container",
			"adds_call",
			"changes_call",
			"removes_call",
			"adds_stream",
			"adds_confirmation",
			"moves_area",
		)
	})
	Attribute("target", String, "Primary target key (container key, caller container key, stream key, step key, or area key).", func() {
		MinLength(1)
	})
	Attribute("detail", String, "Secondary target key (callee container key for calls, topic for streams, or destination container key for moves_area).")
	Attribute("operation", String, "Method or MCP tool name on adds_call, changes_call, or removes_call.")
	Attribute("transport", String, "Call transport when specified.", func() {
		Enum("grpc", "http", "mcp")
	})
	Attribute("container_kind", String, "Container classification on adds_container or changes_container.", func() {
		Enum("service", "agent", "mcp", "store", "external")
	})
	Attribute("summary", String, "Optional human-facing label shown in the delta preview.")
	Required("op", "target")
})

// StudioDecisionOption describes one choice evaluated from a Story.
var StudioDecisionOption = Type("StudioDecisionOption", func() {
	Description("One selectable option on a Decision, carrying its Story declaration and structural deltas.")
	Attribute("label", String, "Short label that says what happens under this choice.", func() { MinLength(1) })
	Attribute("commitment", String, "Exact promise authorized by choosing this option. An option without a declared promise cannot record authorization.")
	Attribute("summary", String, "Optional explanation of this choice's tradeoff in one or two plain sentences.")
	Attribute("draft", Boolean, "True when DraftOption marked this choice in the Story DSL.")
	Attribute("deltas", ArrayOf(StudioProposedDelta), "Structural deltas previewed on Flows and C4 when focusing or hovering this option.")
	Attribute("no_structural_change", Boolean, "True when this option keeps the current C4/Contract/Flow topology unchanged.")
	Required("label", "draft", "deltas", "no_structural_change")
})

// StudioDecision describes a Decision read from the evaluated Story.
var StudioDecision = Type("StudioDecision", func() {
	Description("Inline architectural or product Decision anchored to a Flow or Step. Early drafts may hold 0 or 1 option until completed before Agreement.")
	studioDecisionFields()
	Attribute("options", ArrayOf(StudioDecisionOption), "Declared options.")
	Required("key", "flow_key", "prompt", "options")
})

// RevisionOption describes a choice for the revision the reader opened.
var RevisionOption = Type("RevisionOption", func() {
	Description("A decision option and whether the displayed revision implements it.")
	Extend(StudioDecisionOption)
	Attribute("in_draft", Boolean, "True when this revision implements the choice. Highbay derives this from the applied answer, or a sole option with no structural change before there is an applied answer. The Architect does not set this field.")
	Attribute("diagram_view_key", String, "Exact Model container view showing the elements and existing calls needed to preview this option, with SoftwareSystemID naming the sole service-owning system when unambiguous. Omitted when the option declares no structural change, or changes nothing the Model can draw. Highbay derives this field on read.", func() { MinLength(1) })
	Required("in_draft")
})

// RevisionDecision describes an evaluated question as seen on one revision.
var RevisionDecision = Type("RevisionDecision", func() {
	Description("Decision and choices shown for the selected design revision.")
	studioDecisionFields()
	Attribute("options", ArrayOf(RevisionOption), "Choices and their status in the displayed draft.")
	Attribute("assessment", DecisionAssessment, "How the Decision stands on this revision.")
	Required("key", "flow_key", "prompt", "options", "assessment")
})

// DecisionSource identifies the earlier change that owns a choice.
var DecisionSource = Type("DecisionSource", func() {
	Description("The saved design revision responsible for an earlier Decision.")
	Attribute("source", ChangeRevision, "Saved change and revision that recorded the choice.")
	Attribute("summary", String, "Name of the change where this Decision belongs.")
	Required("source", "summary")
})

// RecordedCommitment names the exact earlier choice the person accepted.
var RecordedCommitment = Type("RecordedCommitment", func() {
	Description("A saved Decision choice, with the design revision that records its authorization.")
	Extend(DecisionSource)
	Attribute("option", String, "Label of the option the person chose.", func() { MinLength(1) })
	Attribute("commitment", String, "Exact promise the person authorized.", func() { MinLength(1) })
	Required("option", "commitment")
})

// OpenDecision is ready for an answer in this proposal.
var OpenDecision = Type("OpenDecision", func() {
	Description("The person can answer this Decision on this proposal.")
})

// RecordedDecision already has an answer on this change.
var RecordedDecision = Type("RecordedDecision", func() {
	Description("The person answered on this change. The saved answer states whether the Architect still owes work.")
})

// DecisionAssessment describes who needs to act on an evaluated Decision.
var DecisionAssessment = Type("DecisionAssessment", func() {
	Description("Whether this Decision has an answer here or inherits work or authorization from an earlier change.")
	OneOf("standing", "How a Decision stands in this design.", func() {
		TypeName("DecisionStanding")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("open", OpenDecision)
		Attribute("recorded_here", RecordedDecision)
		Attribute("recorded_in_proposal", RecordedCommitment, "An evaluated draft includes this exact choice recorded on an earlier proposal that still awaits Agreement.")
		Attribute("settled_in_predecessor", RecordedCommitment, "An earlier agreed change authorized the exact commitment this draft offers.")
		Attribute("changed_commitment", RecordedCommitment, "This draft removed the accepted commitment from the Decision's options. The person must choose again.")
		Attribute("decide_in_predecessor", DecisionSource, "The person needs to settle the Decision in this earlier change.")
	})
	Required("standing")
})

// DecisionRemoval shows a choice whose Decision no longer appears in the draft.
var DecisionRemoval = Type("DecisionRemoval", func() {
	Description("A Decision is absent from the evaluated draft but still has an authorized commitment. The person can accept removal or ask the Architect to restore the choice.")
	Attribute("decision_key", String, "Stable key of the missing Decision.", func() { MinLength(1) })
	Attribute("prompt", String, "Question the person previously answered.")
	Attribute("previous", RecordedCommitment, "Exact choice this draft would remove.")
	Attribute("assessment", DecisionAssessment, "Whether the person needs to respond here or in an earlier change.")
	Required("decision_key", "prompt", "previous", "assessment")
})

// studioDecisionFields share the evaluated question and its position across
// the authored flow and the choices shown in the Studio snapshot.
func studioDecisionFields() {
	Attribute("key", String, "Stable Decision key.", func() { MinLength(1) })
	Attribute("flow_key", String, "Owning Flow key.", func() { MinLength(1) })
	Attribute("step_key", String, "Optional Step key when anchored directly to one step.")
	Attribute("prompt", String, "Ask what should happen in one plain question.")
	Attribute("architect_view", String, "The Architect's recommendation and tradeoff in one or two plain sentences.")
	Attribute("addresses_finding_id", String, "Optional server-owned skeptic_findings[].id this Decision resolves.")
}

// StudioFlow describes one complete or draft causal Flow in the System Studio.
var StudioFlow = Type("StudioFlow", func() {
	Description("Causal domain Flow rendered in the Flows swimlane view and compiled into TraceTicks and E2E tests.")
	Attribute("key", String, "Stable Flow key.", func() { MinLength(1) })
	Attribute("title", String, "Human-facing Flow title.")
	Attribute("story", String, "Enclosing Story name.", func() { MinLength(1) })
	Attribute("description", String, "Optional summary of the Flow.")
	Attribute("diagram_view_key", String, "Exact Model dynamic view for the trunk path when at least one step is bound to the model.", func() { MinLength(1) })
	Attribute("complete", Boolean, "True when every trunk and branch path has a reachable outcome from the trunk Trigger.")
	Attribute("steps", ArrayOf(StudioFlowStep), "All trunk and branch steps in declaration order.")
	Attribute("branches", ArrayOf(StudioFlowBranch), "Declared alternate/failure branches.")
	Attribute("examples", ArrayOf(StudioFlowExample), "Concrete per-flow Examples.")
	Attribute("decisions", ArrayOf(StudioDecision), "Flow- and step-anchored Decisions.")
	Required("key", "title", "story", "complete", "steps", "branches", "examples", "decisions")
})

// TraceStepCue describes one simultaneously active step at a single TraceTick.
var TraceStepCue = Type("TraceStepCue", func() {
	Description("C4 container, edge keys, contract reference, and concrete Example value lit up for one active step during Step-through.")
	Attribute("step_key", String, "Active Flow step key.", func() { MinLength(1) })
	Attribute("area_key", String, "Area key of the step when assigned.")
	Attribute("container_key", String, "Resolved C4 container key hosting this step when bound.")
	Attribute("c4_edge_keys", ArrayOf(String), "All C4 relationship keys traversed by this step.")
	Attribute("contract_ref", String, "Human-readable RPC, MCP tool, stream topic, or pool job label.")
	Attribute("value_summary", String, "Concrete Example input, intermediate StepValue, or expected outcome at this step.")
	Attribute("unbound", Boolean, "True when the step's Area or contract target is not yet bound in an early draft.")
	Required("step_key", "c4_edge_keys", "unbound")
})

// TraceTick describes one causal rank tick in the Step-through scrubber.
var TraceTick = Type("TraceTick", func() {
	Description("One causal rank tick in a Flow + Branch + Example Step-through trace.")
	Attribute("flow_key", String, "Flow key.", func() { MinLength(1) })
	Attribute("branch_label", String, "Selected authored Branch label; omitted for the trunk path.")
	Attribute("example_key", String, "Selected Example key (empty when stepping without an Example).")
	Attribute("tick_index", Int, "Zero-based topological rank index.", func() { Minimum(0) })
	Attribute("steps", ArrayOf(TraceStepCue), "Steps firing concurrently at this rank.", func() { MinLength(1) })
	Required("flow_key", "tick_index", "steps")
})

// ClientPackageNaming carries the structured facts of a client_package_name
// diagnostic: which systems could not be given a client package name, which
// services call them, and the package name that was attempted.
var ClientPackageNaming = Type("ClientPackageNaming", func() {
	Description("Structured client package naming failure, present exactly when a diagnostic's code is client_package_name.")
	Attribute("system_names", ArrayOf(String), "Display names of the external systems whose client package could not be named or collides.")
	Attribute("calling_services", ArrayOf(String), "Sorted keys of the services that call the named systems.")
	Attribute("attempted_package", String, "Derived or attempted Go package name; absent when naming was never attempted because a clientPackage override was empty.")
	Required("system_names", "calling_services")
})

var StudioDesignDiagnostic = Type("StudioDesignDiagnostic", func() {
	Description("Issue in a system design or work that prevented the selected design from being evaluated.")
	Attribute("code", String, "Diagnostic category.", func() {
		Enum(
			"compile_error",
			"refresh_error",
			"unresolved_key",
			"missing_c4_edge",
			"incomplete_c4_notation",
			"option_mismatch",
			"missing_doc_anchor",
			"missing_service_doc",
			"client_package_name",
			"service_location",
			"missing_program_entrypoint",
		)
	})
	Attribute("file", String, "Repository-relative file path when known.")
	Attribute("line", Int, "1-based line number when known.", func() { Minimum(1) })
	Attribute("flow_key", String, "Enclosing Story Flow key when the diagnostic belongs to a Flow step or flow-scoped binding.", func() { MinLength(1) })
	Attribute("target_key", String, "Referenced element, relationship, service, decision, or @symbol key.")
	Attribute("client_package", ClientPackageNaming, "Structured naming failure; present exactly when code is client_package_name.")
	Attribute("command_dir", String, "Module-relative command directory when code is missing_program_entrypoint.", func() { MinLength(1) })
	Attribute("message", String, "Plain-English explanation and fix guidance. A refresh_error names the failed action and any known remedy without including compiler or Git output.", func() { MinLength(1) })
	Required("code", "message")
})

// StudioDesignDocRef records one resolved @symbol chip inside docs/design/**/*.md.
var StudioDesignDocRef = Type("StudioDesignDocRef", func() {
	Description("Parsed @symbol cross-reference inside a modular Markdown design specification.")
	Attribute("file", String, "Repository-relative Markdown file path.", func() { MinLength(1) })
	Attribute("line", Int, "1-based line number.", func() { Minimum(1) })
	Attribute("kind", String, "Referenced symbol kind.", func() {
		Enum("service", "method", "event", "client", "flow")
	})
	Attribute("target", String, "Referenced target identifier.", func() { MinLength(1) })
	Required("file", "line", "kind", "target")
})

// StudioDesignDocs holds modular Markdown specifications and read-only source files for the Design Doc view.
var StudioDesignDocs = Type("StudioDesignDocs", func() {
	Description("Modular docs/design/ Markdown specifications, @symbol cross-references, and read-only design/diagram Go files.")
	Attribute("files", ArrayOf(String), "Sorted Markdown paths under docs/design/.")
	Attribute("has_modular_index", Boolean, "True when docs/design/index.md exists and is non-empty.")
	Attribute("service_docs", MapOf(String, String), "Map of service_key to docs/design/<service_key>.md path.")
	Attribute("decision_docs", MapOf(String, String), "Map of decision_key to docs/design/decisions/<decision_key>.md path.")
	Attribute("refs", ArrayOf(StudioDesignDocRef), "Extracted @symbol references in file/line order.")
	Attribute("markdown_files", MapOf(String, String), "Full Markdown contents keyed by repository-relative path.")
	Attribute("source_files", MapOf(String, String), "Read-only authored Go files under design/, services/*/design/, and diagram/.")
	Required("files", "has_modular_index", "service_docs", "decision_docs", "refs", "markdown_files", "source_files")
})

// StudioMethod describes one Goa method's transport exposure for the Contract Sheet.
var StudioMethod = Type("StudioMethod", func() {
	Description("A Goa method as exposed over one transport, with the evaluated declaration and wire mappings.")
	Attribute("name", String, "Method or tool name.", func() { MinLength(1) })
	Attribute("exposure_key", String, "Stable transport kind and operation name within this service.", func() { MinLength(1) })
	Attribute("kind", String, "Transport/exposure kind.", func() {
		Enum("http", "http_sse", "http_websocket", "grpc", "grpc_stream", "mcp_tool", "mcp_resource")
	})
	Attribute("description", String, "Concise domain description.")
	Attribute("payload", StudioContractValue, "Initial Goa method input.")
	Attribute("result", StudioContractValue, "Goa method result outside the stream, when declared.")
	Attribute("streaming_payload", StudioContractValue, "Value received in each client stream item.")
	Attribute("streaming_result", StudioContractValue, "Value sent in each server stream item.")
	Attribute("errors", ArrayOf(StudioContractError), "Declared errors for this exposure.")
	Attribute("access", ArrayOf(StudioContractAccess), "Alternative security requirements declared for this exposure.")
	Attribute("wire", StudioMethodWire, "Names and shapes that this transport exchanges.")
	Attribute("callers", ArrayOf(StudioMethodCaller), "Model relationships that call this operation on this transport.")
	Attribute("doc_symbol", String, "@method:<svc>.<op> symbol anchor.", func() { MinLength(1) })
	Required("name", "exposure_key", "kind", "errors", "access", "wire", "callers", "doc_symbol")
})

// StudioClientPackage summarizes one generated isolated client wrapper under services/<caller>/clients/<pkg>/.
var StudioClientPackage = Type("StudioClientPackage", func() {
	Description("Generated isolated client wrapper package derived from a C4 Uses relationship.")
	Attribute("caller_service", String, "Caller service key.", func() { MinLength(1) })
	Attribute("package_name", String, "Client package directory name under services/<caller>/clients/.", func() { MinLength(1) })
	Attribute("target_key", String, "Destination C4 container, external system, stream, or pool key.", func() { MinLength(1) })
	Attribute("kind", String, "Client wrapper kind.", func() {
		Enum("grpc", "http", "mcp", "pulse_stream", "pulse_pool", "external")
	})
	Attribute("operations", ArrayOf(String), "Wrapped methods, tools, topics, or job types.")
	Attribute("doc_symbol", String, "@client:<caller>.<pkg> symbol anchor.", func() { MinLength(1) })
	Required("caller_service", "package_name", "target_key", "kind", "operations", "doc_symbol")
})

// StudioServiceContract summarizes everything owned and consumed by one Goa Service / C4 Container.
var StudioServiceContract = Type("StudioServiceContract", func() {
	Description("Complete evaluated contract summary of one service container for the C4 Contract Sheet. container_key is omitted in a draft when a Goa Service is declared before its C4 Container.")
	Attribute("service_key", String, "Service key.", func() { MinLength(1) })
	Attribute("container_key", String, "C4 Container key when bound in the C4 model.", func() { MinLength(1) })
	Attribute("title", String, "Display name of the container or service.", func() { MinLength(1) })
	Attribute("description", String, "Responsibility summary.")
	Attribute("transports", ArrayOf(String), "Exposed transports (for example http, sse, mcp, grpc, pulse).")
	Attribute("area_keys", ArrayOf(String), "Nested domain Area keys hosted in this service.")
	Attribute("owned_state", ArrayOf(String), "Union of durable state owned by this service's Areas.")
	Attribute("methods", ArrayOf(StudioMethod), "Declared HTTP/gRPC methods and MCP tools and resources.")
	Attribute("types", ArrayOf(StudioContractType), "Named types used by this service's method exposures.")
	Attribute("agents", ArrayOf(AgentPolicy), "Goa-AI durable Agents hosted in this service.")
	Attribute("agent_tools", ArrayOf(ToolContract), "Goa-AI Agent tool contracts (Inject, BoundedResult, Confirmation).")
	Attribute("publishes", ArrayOf(StudioFlowStreamEvent), "Pulse stream topics published by this service.")
	Attribute("subscribes", ArrayOf(StudioFlowStreamEvent), "Pulse stream topics subscribed by this service.")
	Attribute("dispatches", ArrayOf(StudioFlowPoolJob), "Pulse pool jobs dispatched by this service.")
	Attribute("processes", ArrayOf(StudioFlowPoolJob), "Pulse pool jobs processed by this service.")
	Attribute("clients", ArrayOf(StudioClientPackage), "Generated services/<service_key>/clients/<pkg> wrappers.")
	Attribute("doc_file", String, "Path to docs/design/<service_key>.md when present.")
	Required(
		"service_key",
		"title",
		"transports",
		"area_keys",
		"owned_state",
		"methods",
		"types",
		"agents",
		"agent_tools",
		"publishes",
		"subscribes",
		"dispatches",
		"processes",
		"clients",
	)
})

// StudioPulseStream summarizes a declared story/pulse Stream.
var StudioPulseStream = Type("StudioPulseStream", func() {
	Description("Declared Pulse durable event stream and its typed topics.")
	Attribute("key", String, "Stream key.", func() { MinLength(1) })
	Attribute("description", String, "Stream responsibility.")
	Attribute("max_len", Int, "Bounded retention length when capped; 0 when unbounded.", func() { Minimum(0) })
	Attribute("unbounded", Boolean, "True when the stream explicitly retains events without a MaxLen trim.")
	Attribute("topics", MapOf(String, StudioPulsePayload), "Evaluated payload contract for each topic name.")
	Attribute("types", ArrayOf(StudioContractType), "Named values in the stream's topic payloads.")
	Required("key", "max_len", "unbounded", "topics", "types")
})

// StudioPulsePool summarizes a declared story/pulse Worker Pool.
var StudioPulsePool = Type("StudioPulsePool", func() {
	Description("Declared Pulse consistent-hash worker pool and its job types.")
	Attribute("key", String, "Pool key.", func() { MinLength(1) })
	Attribute("description", String, "Pool responsibility.")
	Attribute("max_queued_jobs", Int, "Maximum queued jobs per pool.", func() { Minimum(0) })
	Attribute("recovery_grace", String, "Sink idle recovery and orphan convergence duration (WithRecoveryGrace).")
	Attribute("jobs", MapOf(String, StudioPulsePayload), "Evaluated payload contract for each job type.")
	Attribute("types", ArrayOf(StudioContractType), "Named values in the pool's job payloads.")
	Required("key", "max_queued_jobs", "jobs", "types")
})

// DecisionAnswerState records the revision-bound state of a user's answer to one Studio Decision.
var DecisionAnswerState = Type("DecisionAnswerState", func() {
	Description("Revision-bound resolution state of one Studio Decision.")
	Attribute("decision_key", String, "Decision key.", func() { MinLength(1) })
	Attribute("answer", String, "Chosen option label or custom user text.", func() { MinLength(1) })
	Attribute("commitment", String, "Exact promise the person authorized by selecting a declared option. Free text and exploratory choices do not authorize a declared promise.")
	Attribute("seen_revision", String, "request_revision visible to the user when the answer was submitted.", func() { MinLength(1) })
	Attribute("verified_at_revision", String, "request_revision where the chosen Option's structural deltas were verified.")
	Attribute("status", String, "Resolution state: confirmed, draft, pending_architect, options_updated, or superseded.", func() {
		Enum("confirmed", "draft", "pending_architect", "options_updated", "superseded")
	})
	Attribute("superseded_by", String, "Later Decision key or gesture description that modified those keys after verified_at_revision.")
	Required("decision_key", "answer", "seen_revision", "status")
})

// StudioChange describes one added, changed, or removed item relative to a Change Card's comparison baseline.
var StudioChange = Type("StudioChange", func() {
	Description("One added, changed, or removed element, relationship, flow, step, decision, contract, or design document relative to the snapshot's comparison baseline.")
	Attribute("kind", String, "Domain item category.", func() {
		Enum(
			"person",
			"software_system",
			"container",
			"component",
			"relationship",
			"area",
			"flow",
			"step",
			"branch",
			"decision",
			"example",
			"service",
			"method",
			"agent",
			"tool",
			"client",
			"stream",
			"pool",
			"doc",
		)
	})
	Attribute("key", String, "Item key within its kind (or parent_key scope).", func() { MinLength(1) })
	Attribute("parent_key", String, "Enclosing Flow key for step, branch, decision, or example; Service key for method, agent, tool, or client; SoftwareSystem key for container; or Container key for component.", func() {
		MinLength(1)
	})
	Attribute("change", String, "Diff classification against the comparison baseline.", func() {
		Enum("added", "changed", "removed")
	})
	Attribute("title", String, "Display title or summary (baseline title when change is removed, current title otherwise).", func() {
		MinLength(1)
	})
	Attribute("before", String, "Concise plain-English summary or removed Markdown excerpt from the comparison baseline when change is changed or removed.", func() {
		MinLength(1)
		MaxLength(2000)
	})
	Attribute("after", String, "Concise plain-English summary or added Markdown excerpt from the target revision when change is changed or added.", func() {
		MinLength(1)
		MaxLength(2000)
	})
	Required("kind", "key", "change", "title")
})

// StudioModelView identifies an authored view in the returned Model JSON.
var StudioModelView = Type("StudioModelView", func() {
	Description("An authored Model view available at the selected evaluated revision.")
	Attribute("view_key", String, "Exact key to pass to the Model viewer.", func() { MinLength(1) })
	Attribute("title", String, "Authored title that describes the view's scope.")
	Required("view_key")
})

// EarlierRequestAgreement is the agreement an earlier request has now.
var EarlierRequestAgreement = Type("EarlierRequestAgreement", func() {
	Description("The earlier request's current agreement keeps the commitments of the recorded revision, so Agree on this design can rely on it.")
	Attribute("agreed_revision", String, "The request_revision of that agreement. It can differ from the recorded revision when the agreement was saved as a later revision. Open it to read what Agree relies on.", func() {
		MinLength(1)
	})
	Required("agreed_revision")
})

// EarlierProposal is an earlier request still waiting at the recorded revision.
var EarlierProposal = Type("EarlierProposal", func() {
	Description("The earlier request's latest revision is the recorded one, and it still waits for agreement.")
})

// RevisedEarlierRequest is an earlier request revised after this design.
var RevisedEarlierRequest = Type("RevisedEarlierRequest", func() {
	Description("The earlier request's latest design is a different revision, so this design needs an update before the person can agree.")
})

// UnavailableEarlierRequest is an earlier request the caller cannot read.
var UnavailableEarlierRequest = Type("UnavailableEarlierRequest", func() {
	Description("The caller cannot read the earlier request, and nothing more is said about it.")
})

// EarlierRequest is one earlier request a design was made on, at the revision
// Highbay recorded with the design, and what its Change Card shows now.
var EarlierRequest = Type("EarlierRequest", func() {
	Description("An earlier request this design was made on, at the exact revision Highbay recorded with the design. Agreeing to the design needs each earlier request agreed with the commitments of that revision.")
	Extend(ChangeRevision)
	OneOf("state", "What the earlier request's Change Card shows now, read with this snapshot.", func() {
		TypeName("EarlierRequestState")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("agreed", EarlierRequestAgreement)
		Attribute("proposal", EarlierProposal)
		Attribute("revised", RevisedEarlierRequest)
		Attribute("unavailable", UnavailableEarlierRequest)
	})
	Required("state")
})

// StudioSnapshot is the complete live twin payload rendered by the System Studio.
var StudioSnapshot = Type("StudioSnapshot", func() {
	Description("Complete System Studio snapshot for repository HEAD, an active Change Card revision, or a waiting proposed revision.")
	Attribute("subject_kind", String, "Which subject this snapshot describes.", func() {
		Enum("repository_head", "proposal", "confirmed")
	})
	Attribute("change_id", String, "Bound Change Card ID when subject_kind is proposal or confirmed.")
	Attribute("request_revision", String, "Bound request_revision when subject_kind is proposal or confirmed.")
	Attribute("based_on", ArrayOf(EarlierRequest), "Earlier design revisions Highbay recorded with this exact design, in design order. Empty for the project design and standalone changes.")
	Attribute("agreed_predecessors", ArrayOf(BuildAgreement), "The first earlier designs whose current agreements keep the reviewed design and commitments. Stops before the first predecessor that has no matching agreement.")
	Attribute("head_commit", String, "Repository HEAD commit when subject_kind is repository_head.")
	Attribute("repository_documents", RepositoryDocumentCatalog, "Read-only repository Markdown paths at head_commit for the user in Current design.")
	Attribute("repository_document_commit", RepositoryCommit, "The owned saved design's repository baseline to check when opening linked Markdown. Omitted for Current design and a saved design without a committed baseline.")
	Attribute("head_verified", Boolean, "True when repository_head has a passed verification report; false shows Design read from repository · Not yet checked.")
	Attribute("dependency_floor_block", DependencyFloorBlock, "Selected module versions that prevent Current design from being evaluated at head_commit.")
	studioRefreshState()
	Attribute("stale", Boolean, "True when the latest draft evaluation failed and the canvas retains the last valid twin.")
	Attribute("diagnostics", ArrayOf(StudioDesignDiagnostic), "Structured system design evaluation diagnostics.")
	Attribute("model_json", String, "Evaluated goa.design/model JSON consumed by ModelViewer, including the scope and sequence views returned on this snapshot.")
	Attribute("system_context_views", ArrayOf(StudioModelView), "Authored System context views in model order. Empty when there is no System context view.")
	Attribute("landscape_views", ArrayOf(StudioModelView), "Authored Landscape views that show a software system with a service container, in model order. Empty when no Landscape view shows such a system.")
	Attribute("services_views", ArrayOf(StudioModelView), "Authored Services views in model order. Empty when there is no Services view.")
	Attribute("proposal_view_key", String, "Exact Model view for elements and connections reached by this proposal, when any are known.", func() { MinLength(1) })
	Attribute("layout_json", String, "Merged diagram layout JSON string keyed by viewKey -> elementKey.")
	Attribute("layout_digest", String, "SHA-256 digest of the exact project diagram/layout.json bytes in layout_json, or of their absence. save_current_design_layout accepts an arrangement of these diagrams only while the file still matches it. Present with head_commit when subject_kind is repository_head.", layoutDigestPattern)
	Attribute("view_layout_digests", MapOf(String, String, func() {
		Elem(layoutDigestPattern)
	}), "Digest of each saved arrangement in layout_json, by view key. A view that is not listed has no saved arrangement. Present with layout_digest when at least one view has one.")
	Attribute("areas", ArrayOf(StudioArea), "Declared domain Areas.")
	Attribute("flows", ArrayOf(StudioFlow), "Declared causal Flows.")
	Attribute("proposal_flow_keys", ArrayOf(String), "Flows still present in the proposal that changed relative to its base, in Flow order. All Flows on an initial proposal and empty for repository_head.")
	Attribute("decisions", ArrayOf(RevisionDecision), "All Decisions across Flows and which options this revision implements.")
	Attribute("decision_removals", ArrayOf(DecisionRemoval), "Previously accepted choices whose removal still needs a response.")
	Attribute("decision_answers", ArrayOf(DecisionAnswerState), "Revision-bound Decision answer records.")
	studioSkepticStatus()
	Attribute("review_recovery", ReviewRecovery, "How the owner can recover the current proposal's incomplete review, including while other conditions block Agreement.")
	Attribute("skeptic_findings", ArrayOf(SkepticFinding), "Server-owned Skeptic findings.")
	Attribute("defects_to_recheck", ArrayOf(String), "Finding IDs the Skeptic must recheck on this proposal. Empty when no check is owed.")
	Attribute("agreement", StudioAgreementReadiness, "Server-evaluated Agreement gate readiness, present if and only if subject_kind is proposal.")
	OneOf("dependency_changes", "For the project owner, the dependency comparison on the selected proposal or the reason it is unavailable. Absent outside a saved Studio proposal.", func() {
		TypeName("DependencyChanges")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("compared", ComparedDependencies)
		Attribute("unavailable", UnavailableDependencyComparison)
	})
	Attribute("proposal_architecture", ProposalArchitecture, "The reviewed architecture evidence for a proposal adopting a committed project.")
	Attribute("trace_ticks", ArrayOf(TraceTick), "Compiled Step-through TraceTicks across Flows, Branches, and Examples.")
	Attribute("service_contracts", ArrayOf(StudioServiceContract), "Per-service Contract Sheet summaries.")
	Attribute("new_service_code", ArrayOf(ServicePlacement), "Locations the proposed design reserves for the Builder to write new service code. Empty when the proposal reserves none or the snapshot describes the current or agreed design.")
	Attribute("pulse_streams", ArrayOf(StudioPulseStream), "Declared Pulse event streams.")
	Attribute("pulse_pools", ArrayOf(StudioPulsePool), "Declared Pulse worker pools.")
	Attribute("design_docs", StudioDesignDocs, "Modular docs/design/ specifications and read-only Go design source tree.")
	studioComparisonKind()
	Attribute("base_commit", String, "Repository commit SHA compared against when compared_with is base_commit.", func() {
		Pattern("^[0-9a-f]{40}$")
	})
	Attribute("changes", ArrayOf(StudioChange), "Added, changed, and removed items relative to compared_with (empty when compared_with is none or nothing changed).")
	Attribute("embedded_design_changes", EmbeddedDesignChanges, "Changes to files used by Go embed in this design compared with the same baseline. Present when at least one embedded file changed.")
	Required(
		"subject_kind",
		"based_on",
		"agreed_predecessors",
		"head_verified",
		"refresh_state",
		"stale",
		"diagnostics",
		"model_json",
		"system_context_views",
		"landscape_views",
		"services_views",
		"layout_json",
		"areas",
		"flows",
		"proposal_flow_keys",
		"decisions",
		"decision_removals",
		"decision_answers",
		"skeptic_status",
		"skeptic_findings",
		"defects_to_recheck",
		"trace_ticks",
		"service_contracts",
		"new_service_code",
		"pulse_streams",
		"pulse_pools",
		"design_docs",
		"compared_with",
		"changes",
	)
})

// SubmitDesignReviewPayload is sent by the read-only Skeptic via submit_design_review.
var SubmitDesignReviewPayload = Type("SubmitDesignReviewPayload", func() {
	Description("Adversarial domain and boundary review submitted by the Skeptic for a specific Change Card revision.")
	Attribute("change_id", String, "Reviewed Change Card identifier.", func() { MinLength(1) })
	Attribute("review_id", ReviewID, "The review_id from the assignment whose proposal was inspected.")
	Attribute("reviewed_revision", String, "Exact request_revision inspected by the Skeptic.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Attribute("findings", ArrayOfRequired(ReportedSkepticFinding), "New findings from this review. Empty if the review found nothing to record.")
	Attribute("rechecks", ArrayOfRequired(ReportedSkepticRecheck), "Results for the defects assigned on this proposal. Empty when no defects were assigned.")
	Required("change_id", "review_id", "reviewed_revision", "findings", "rechecks")
})

// RecordDissentResponsePayload binds the Architect's reason to one current proposal.
var RecordDissentResponsePayload = Type("RecordDissentResponsePayload", func() {
	Description("The Architect explains why the proposal keeps its design after a nonblocking dissent.")
	Attribute("change_id", String, "Change Card whose proposal was reviewed.", func() { MinLength(1) })
	Attribute("request_revision", String, "Exact current proposal revision the Architect is keeping.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Attribute("finding_id", String, "ID of the review finding classified as dissent.", func() { MinLength(1) })
	Attribute("reason", String, "Give the reason in terms the person who requested the change can understand.", func() {
		Pattern(nonBlank)
	})
	Required("change_id", "request_revision", "finding_id", "reason")
})

// DecisionSubmission pairs one Decision key with the person's selected option or custom answer.
var DecisionSubmission = Type("DecisionSubmission", func() {
	Description("One Decision key paired with the person's selected option or custom answer.")
	Attribute("decision_key", String, "Answered Decision key.", func() { MinLength(1) })
	OneOf("answer", "Select an option, answer in the person's own words, or respond to a proposed removal.", func() {
		TypeName("DecisionChoice")
		Attribute("selected_option", String, "Exact label of the option on this proposal.", func() { Pattern(nonBlank) })
		Attribute("custom_answer", String, "The person's answer in their own words.", func() { Pattern(nonBlank) })
		Attribute("resolve_removal", func() {
			Description("The person's response to a proposal that would change or remove an earlier choice.")
			Attribute("action", String, "Restore the earlier choice, or allow its removal when the question is absent.", func() {
				Enum("remove", "keep")
			})
			Required("action")
		})
		Attribute("resolve_example", func() {
			Description("The person's response to a proposal that drops or edits an agreed acceptance example named by decision_key.")
			Attribute("action", String, "Restore the agreed example, or accept the proposal's edited or dropped example.", func() {
				Enum("keep", "accept")
			})
			Required("action")
		})
		Attribute("resolve_preserved", func() {
			Description("The person's response to a proposal that no longer lists an agreed preserved behavior named exactly by decision_key.")
			Attribute("action", String, "Restore the agreed preserved behavior, or accept its removal.", func() {
				Enum("keep", "accept")
			})
			Required("action")
		})
	})
	Required("decision_key", "answer")
})

// DecisionAnswerReceipt identifies where one submitted answer was saved.
var DecisionAnswerReceipt = Type("DecisionAnswerReceipt", func() {
	Description("The accepted answer and where the owner can follow it after submission.")
	Attribute("decision_key", String, "The Decision the person answered.", func() { MinLength(1) })
	OneOf("destination", "Whether the revision implements the answer or an update owns the remaining work.", func() {
		TypeName("DecisionAnswerDestination")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("recorded", DecisionAnswerState)
		Attribute("queued", func() {
			Description("The exact Design update that accepted the answer, including a resumed edit.")
			Attribute("update_id", String, "Design update to reopen for the outcome.", func() { MinLength(1) })
			Required("update_id")
		})
	})
	Required("decision_key", "destination")
})

// SaveDiagramLayoutPayload names the Change Card and the arrangement of one of its diagrams.
var SaveDiagramLayoutPayload = Type("SaveDiagramLayoutPayload", func() {
	Description("The arrangement of one C4 view to save with a Change Card.")
	Attribute("change_id", String, "Change Card that keeps the arrangement.", func() { MinLength(1) })
	viewLayoutAttributes()
	Required("change_id", "view_key", "view_layout_json")
})

// SaveDiagramLayoutResult returns the layouts of a Change Card's diagrams.
var SaveDiagramLayoutResult = Type("SaveDiagramLayoutResult", func() {
	Description("The project's diagram layout with the Change Card's saved arrangements merged over it.")
	Attribute("layout_json", String, "Serialized layout map keyed by viewKey -> elementKey.")
	Required("layout_json")
})

// SaveCurrentDesignLayoutPayload names the design and layout file the user was
// shown, and the arrangement of one of its diagrams.
var SaveCurrentDesignLayoutPayload = Type("SaveCurrentDesignLayoutPayload", func() {
	Description("The arrangement of one Current design C4 view, with the commit and the layout file the user arranged it on.")
	Attribute("head_commit", RepositoryCommit, "head_commit of the snapshot the user arranged.")
	Attribute("layout_digest", String, "layout_digest of the same snapshot.", layoutDigestPattern)
	viewLayoutAttributes()
	Required("head_commit", "layout_digest", "view_key", "view_layout_json")
})

// SaveCurrentDesignLayoutResult identifies the layout file that holds the arrangement.
var SaveCurrentDesignLayoutResult = Type("SaveCurrentDesignLayoutResult", func() {
	Description("The diagram/layout.json that now holds the arrangement. The user commits it.")
	Attribute("view_layout_digest", String, "Digest of the arrangement the file now has for view_key, as in view_layout_digests of a snapshot that shows it.", layoutDigestPattern)
	Required("view_layout_digest")
})

// viewLayoutAttributes declares the arrangement of one C4 view as the diagram
// viewer reports it.
func viewLayoutAttributes() {
	Attribute("view_key", String, "C4 view key.", func() { MinLength(1) })
	Attribute("view_layout_json", String, "JSON-serialized ViewLayout object for view_key (element coordinates, edge bend points, and deleted flags) as reported by ModelViewer onSaveLayout.", func() {
		MinLength(2)
		MaxLength(1048576)
	})
}

// layoutDigestPattern accepts one lowercase SHA-256 digest.
func layoutDigestPattern() {
	Pattern("^[0-9a-f]{64}$")
}

// studioMethods declares the System Studio HTTP and MCP endpoints on Service("highbay").
func studioMethods() {
	repositoryDocumentMethod()
	revisionRepositoryDocumentMethod()
	proposalCommandFileMethods()
	proposalDependencyFileMethod()
	proposalArchitectureMethods()

	Method("get_studio_snapshot", func() {
		Description("Return the evaluated design for repository HEAD or an exact saved revision of a change, including previously applied Design updates.")
		Payload(func() {
			Attribute("change_id", String, "Optional Change Card identifier; omit to read repository HEAD.")
			Attribute("request_revision", String, "Exact saved revision on change_id. Omit to open the latest revision.")
		})
		Result(StudioSnapshot)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("conflict", ErrorResult, "request_revision does not name the agreed revision, waiting proposal, or waived review's proposal.")
		Error("unprocessable", ErrorResult, "Reading a request_revision requires a change_id.")
		Error("unavailable", ErrorResult, "The committed design evaluation exceeded its time budget. The caller can retry.")
		HTTP(func() {
			GET("/studio/snapshot")
			Param("change_id")
			Param("request_revision")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("get_studio_source_index", func() {
		Description("Read definitions and references in the authored Go files of the exact design already open in the browser.")
		Payload(StudioSourceSelection)
		Result(StudioSourceIndex)
		Error("not_found", ErrorResult, "The addressed Change Card does not exist.")
		Error("conflict", ErrorResult, "The saved revision is unavailable or the repository HEAD has moved.")
		HTTP(func() {
			POST("/studio/source-index")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})

	Method("answer_decisions", func() {
		Description("Save answers to Story Decisions or responses to changes to earlier Change Card answers on the exact revision the person read. If a different answer still awaits the Architect or the owner's review after a decline, refuse the whole batch and identify the answer to review. Return where each choice was recorded, or the exact Design update that owns the remaining work.")
		Payload(func() {
			Attribute("change_id", String, "Change Card identifier.", func() { MinLength(1) })
			Attribute("request_revision", String, "Exact proposal revision the person saw when answering.", func() {
				Pattern("^[0-9a-f]{64}$")
			})
			Attribute("answers", ArrayOf(DecisionSubmission), "Distinct decisions or earlier questions answered together on request_revision.", func() {
				MinLength(1)
			})
			Required("change_id", "request_revision", "answers")
		})
		Result(func() {
			Attribute("receipts", ArrayOf(DecisionAnswerReceipt), "Where each submitted answer was saved, in submission order.", func() { MinLength(1) })
			Required("receipts")
		})
		Error("not_found", ErrorResult, "No Change Card, Decision, or earlier question exists with the given identifiers.")
		Error("answer_changed", AnswerChangeConflict, "A saved answer is waiting. Review its receipt before replacing it. No answers from this submission were saved.")
		Error("conflict", ErrorResult, "The proposal changed, the question belongs to an earlier proposal, or the response is already saved.")
		Error("unprocessable", ErrorResult, "A decision key is duplicated, or a selected option is not on its decision or has no commitment to authorize.")
		HTTP(func() {
			POST("/changes/{change_id}/decisions/answers")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("answer_changed", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})

	Method("change_design_answer", func() {
		Description("Replace one accepted answer in its exact Design update on the proposal the person read if the choice still matches the receipt they opened. Keep the update ID and the other choices in order. Repeating an identical accepted replacement on the current proposal returns the saved update. After the person declines a proposal, return the update to the Architect once all remaining choices have been reviewed on the current design. A correction to an answer the Architect reported as blocked resumes the assignment.")
		Payload(func() {
			designUpdateIdentity()
			Attribute("request_revision", String, "Exact proposal revision the person saw when changing the answer.", func() {
				Pattern("^[0-9a-f]{64}$")
			})
			Attribute("previous_answer", AcceptedDecisionAnswer, "Exact accepted choice the person saw on the addressed Decision's receipt before editing.")
			Attribute("answer", DecisionSubmission, "The decision already in the update and its replacement choice.")
			Required("change_id", "update_id", "request_revision", "previous_answer", "answer")
		})
		Result(DesignUpdate)
		designUpdateWriteErrors()
		Error("answer_changed", AnswerChangeConflict, "The addressed answer changed. Review its current choice before replacing it.")
		Error("answer_update_started", ErrorResult, "The Architect is applying the addressed update or already applied it. Submit a different answer as a new Design update.")
		HTTP(func() {
			POST("/changes/{change_id}/design-updates/{update_id}/answer")
			Response(StatusOK)
			designUpdateErrorResponses()
			Response("answer_changed", StatusConflict)
			Response("answer_update_started", StatusConflict)
		})
	})

	Method("export_agreed_design_view", func() {
		Description("Render one diagram from the owner's exact agreed revision, including an earlier agreement. Spatial views use the saved arrangement and flow views can render as sequences. Export does not change the design.")
		Payload(func() {
			Attribute("change_id", String, "Change Card whose agreed diagram to export.", func() { MinLength(1) })
			Attribute("request_revision", String, "Exact agreed revision whose diagram to render.", func() { MinLength(1) })
			Attribute("view_key", String, "Exact key of a view returned with this revision.", func() { MinLength(1) })
			Attribute("presentation", String, "Spatial diagram or flow sequence.", func() { Enum("spatial", "sequence") })
			Required("change_id", "request_revision", "view_key", "presentation")
		})
		Result(func() {
			Attribute("svg", String, "Standalone SVG document for the selected view.", func() { MinLength(1) })
			Required("svg")
		})
		Error("not_found", ErrorResult, "No Change Card exists with that ID.")
		Error("conflict", ErrorResult, "The revision does not identify an agreement the owner can export.")
		Error("unprocessable", ErrorResult, "The requested view or presentation is not available in that agreed design.")
		Error("unavailable", ErrorResult, "The server could not complete the diagram render.")
		HTTP(func() {
			POST("/studio/diagram/export")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("get_skeptic_assignment", func() {
		Description("Return the authenticated Skeptic's next review and the calls valid from it. The read returns when work is owed or waits up to about 30 seconds for work to appear. A waived review of a replaced Agreement is offered while the exact Agreement is in the open build's newest accepted target. A landing Highbay sees in Git closes the build for this decision. Reading it marks nothing read. Every owed outcome carries the change, exact revision, and how to reach the original request.")
		Result(SkepticAssignmentOutcome)
		Error("unavailable", ErrorResult, "Highbay could not establish the current Skeptic assignment. The caller can retry the read.")
		Tool("get_skeptic_assignment", "Read your current work outcome; it takes no arguments and Highbay derives the work from your session. The result's work says exactly one of: review_owed (open the assigned review_id and reviewed_revision with get_studio_snapshot, inspect relevant evidence with read_design_detail, then submit_design_review with the same review_id and the revision inspected), recheck_owed (check each repair named in defect_ids on reviewed_revision and submit exactly one passed or failed verdict per defect ID, with any new findings in the same submission), early_agreement_owed (inspect the assigned review_id and proposal_revision and submit its review with empty rechecks), or no_work. next_actions names the valid next calls; follow it. original_brief says how to reach the original request: saved_brief opens with get_brief, no_saved_brief reads it with get_change.")
		HTTP(func() {
			GET("/assignments/skeptic")
			Response(StatusOK)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("retry_design_review", func() {
		Description("Start a Skeptic terminal for the current proposal's incomplete review. Highbay checks the exact owed review and starts a Skeptic terminal if a new session is still needed. The review remains owed until Highbay accepts the report.")
		Payload(func() {
			Attribute("change_id", String, "Change Card holding the current proposal whose review needs a Skeptic.")
			Attribute("review_id", ReviewID, "The review ID in the retry offer on that proposal's Studio snapshot.")
			Attribute("request_revision", String, "Exact proposal revision shown with the retry offer.")
			Required("change_id", "review_id", "request_revision")
		})
		Error("conflict", ErrorResult, "The proposal changed, the review finished, or the team does not show that a Skeptic needs to start. Read the current proposal again.")
		Error("unprocessable", ErrorResult, "A coding-agent setting must be corrected before the Skeptic can start.")
		Error("team_unavailable", ErrorResult, "Highbay could not read the current review, start the Skeptic, or save the launch result.")
		HTTP(func() {
			POST("/studio/changes/{change_id}/reviews/{review_id}/retry")
			Response(StatusNoContent)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})

	Method("submit_design_review", func() {
		Description("Save the Skeptic's findings and assigned defect rechecks for the exact revision inspected. The server issues IDs for new findings and retains the original observations. Only a passed recheck on the current proposal can close a defect. A waived review is saved against the Agreement that adopted it. Highbay checks the next work before accepting a new report and returns that work in the same envelope as get_skeptic_assignment. An exact replay returns the current work or confirms prior acceptance if Highbay cannot read the next assignment.")
		Payload(SubmitDesignReviewPayload)
		Result(SkepticAssignmentOutcome)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("conflict", ErrorResult, "The recheck names an earlier proposal or no review is outstanding for this submission.")
		Error("unprocessable", ErrorResult, "A finding target or recheck does not match the reviewed proposal or assignment.")
		Error("unavailable", ErrorResult, "Highbay could not determine the next assignment. The message distinguishes a report that was not saved from an exact replay of an accepted report.")
		Tool("submit_design_review", "Record the review of the exact proposal you inspected using the assigned review_id. Use reviewed for passed checks, defect for required repairs, dissent for an acceptable design you would change, and needs_decision for choices only the person can make. Supply one result for each assigned defect recheck. It returns your next work outcome: follow its next_actions, and when it names another owed review or recheck, do that work next without waiting for a new notice.")
		HTTP(func() {
			POST("/changes/{change_id}/design-review")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("record_dissent_response", func() {
		Description("Record the Architect's reason for keeping a proposal after a dissent. The saved finding keeps the Skeptic's original observation.")
		Payload(RecordDissentResponsePayload)
		Result(SkepticFinding)
		Error("not_found", ErrorResult, "No such change or finding exists on this proposal.")
		Error("conflict", ErrorResult, "This is no longer the current proposal.")
		Error("unprocessable", ErrorResult, "The finding is not a dissent.")
		Tool("record_dissent_response", "Tell the person why you kept the proposal in response to a dissent. Use the finding ID and the current proposal revision.")
		HTTP(func() {
			POST("/changes/{change_id}/design-review/{finding_id}/response")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})

	Method("save_diagram_layout", func() {
		Description("Save the arrangement of one of a Change Card's diagrams on the card. Merging the change writes it to diagram/layout.json.")
		Payload(SaveDiagramLayoutPayload)
		Result(SaveDiagramLayoutResult)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("unprocessable", ErrorResult, "view_key or ViewLayout entries (coordinates, bend points, or deleted flags) are invalid, or the card's layouts alone would be too large for a diagram/layout.json that Highbay can read.")
		HTTP(func() {
			POST("/studio/layout")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})

	Method("save_current_design_layout", func() {
		Description("Replace the whole arrangement of one Current design diagram in diagram/layout.json in the project folder, keeping the arrangements of other diagrams. An element or call that the request leaves out has no saved arrangement afterwards. Nothing is written unless the checked-out commit and the layout file are still the ones the user was shown. Highbay does not commit the file.")
		Payload(SaveCurrentDesignLayoutPayload)
		Result(SaveCurrentDesignLayoutResult)
		Error("conflict", ErrorResult, "The checked-out commit or diagram/layout.json is no longer the one the user was shown. The message names the file with another program's version when that version is not at diagram/layout.json. Reload Current design before saving again.")
		Error("working_copy_busy", ErrorResult, "A Git merge, rebase, cherry-pick or revert is in progress, or Highbay is updating the project folder. Save again when it finishes.")
		Error("unprocessable", ErrorResult, "The arrangement is invalid, diagram/layout.json would become larger than Highbay can read, or the file is deleted but still tracked, ignored by Git, or not a regular file.")
		HTTP(func() {
			POST("/studio/layout/current")
			Response(StatusOK)
			Response("conflict", StatusConflict)
			Response("working_copy_busy", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
}
