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
		)
	})
	Attribute("file", String, "Repository-relative file path when known.")
	Attribute("line", Int, "1-based line number when known.", func() { Minimum(1) })
	Attribute("flow_key", String, "Enclosing Story Flow key when the diagnostic belongs to a Flow step or flow-scoped binding.", func() { MinLength(1) })
	Attribute("target_key", String, "Referenced element, relationship, service, decision, or @symbol key.")
	Attribute("client_package", ClientPackageNaming, "Structured naming failure; present exactly when code is client_package_name.")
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

// StudioAgreementBlocker describes one condition currently preventing or awaiting Agreement on a proposal revision.
var StudioAgreementBlocker = Type("StudioAgreementBlocker", func() {
	Description("One server-evaluated condition blocking Agreement (or awaiting an in-progress Skeptic pass) on a proposed Studio revision.")
	Attribute("kind", String, "Blocker category.", func() {
		Enum(
			"pending_design_updates",
			"evaluation_not_run",
			"evaluation_running",
			"evaluation_failed",
			"diagnostic",
			"missing_specification",
			"missing_flow_or_example",
			"decision",
			"review_note",
			"defect",
			"skeptic_running",
		)
	})
	Attribute("target_key", String, "Design update ID, decision key, Skeptic finding ID, service key, or diagnostic target key when applicable.")
	Attribute("message", String, "Plain-English explanation of what needs attention before Agreement.", func() { MinLength(1) })
	Required("kind", "message")
})

// studioAgreementStates declares the possible Agreement actions shared by both design reads.
func studioAgreementStates() {
	Enum("ready", "skeptic_running", "blocked")
}

// StudioAgreementReadiness reports the server's canonical Agreement gate verdict for a proposal revision.
var StudioAgreementReadiness = Type("StudioAgreementReadiness", func() {
	Description("Server-evaluated Agreement readiness for a proposed Studio revision so the browser never duplicates ConfirmIntent's gate rules. Invariant: state is ready iff blockers is empty; state is skeptic_running iff blockers holds a single skeptic_running item; state is blocked iff blockers holds at least one non-skeptic_running item.")
	Attribute("state", String, "Server verdict on what Agreement actions the person can take.", studioAgreementStates)
	Attribute("blockers", ArrayOf(StudioAgreementBlocker), "Conditions ordered by priority: unfinished Design updates, user choices (decision, review_note), evaluation state (evaluation_failed, evaluation_running, evaluation_not_run), team obligations (defect, diagnostic, missing_specification, missing_flow_or_example), and skeptic_running only when no other blocker exists.")
	Required("state", "blockers")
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

// StudioSnapshot is the complete live twin payload rendered by the System Studio.
var StudioSnapshot = Type("StudioSnapshot", func() {
	Description("Complete System Studio snapshot for repository HEAD, an active Change Card revision, or a waiting proposed revision.")
	Attribute("subject_kind", String, "Which subject this snapshot describes.", func() {
		Enum("repository_head", "proposal", "confirmed")
	})
	Attribute("change_id", String, "Bound Change Card ID when subject_kind is proposal or confirmed.")
	Attribute("request_revision", String, "Bound request_revision when subject_kind is proposal or confirmed.")
	Attribute("based_on", ArrayOf(ChangeRevision), "Earlier design revisions Highbay recorded with this exact design, in design order. Empty for the project design and standalone changes.")
	Attribute("agreed_predecessors", ArrayOf(BuildAgreement), "The first earlier designs whose current agreements keep the reviewed design and commitments. Stops before the first predecessor that has no matching agreement.")
	Attribute("head_commit", String, "Repository HEAD commit when subject_kind is repository_head.")
	Attribute("repository_documents", RepositoryDocumentCatalog, "Read-only repository Markdown paths at head_commit for the user in Current design.")
	Attribute("head_verified", Boolean, "True when repository_head has a passed verification report; false shows Design read from repository · Not yet checked.")
	Attribute("dependency_floor_block", DependencyFloorBlock, "Selected module versions that prevent Current design from being evaluated at head_commit.")
	studioRefreshState()
	Attribute("stale", Boolean, "True when the latest draft evaluation failed and the canvas retains the last valid twin.")
	Attribute("diagnostics", ArrayOf(StudioDesignDiagnostic), "Structured system design evaluation diagnostics.")
	Attribute("model_json", String, "Evaluated goa.design/model JSON consumed by ModelViewer, including the scope and sequence views returned on this snapshot.")
	Attribute("system_context_views", ArrayOf(StudioModelView), "Authored System context views in model order. Empty when there is no System context view.")
	Attribute("services_views", ArrayOf(StudioModelView), "Authored Services views in model order. Empty when there is no Services view.")
	Attribute("proposal_view_key", String, "Exact Model view for elements and connections reached by this proposal, when any are known.", func() { MinLength(1) })
	Attribute("layout_json", String, "Merged diagram layout JSON string keyed by viewKey -> elementKey.")
	Attribute("baseline_layout_dirty", Boolean, "True when viewing repository_head with unsaved drags in baseline_layout.json ready to write to diagram/layout.json.")
	Attribute("areas", ArrayOf(StudioArea), "Declared domain Areas.")
	Attribute("flows", ArrayOf(StudioFlow), "Declared causal Flows.")
	Attribute("proposal_flow_keys", ArrayOf(String), "Flows still present in the proposal that changed relative to its base, in Flow order. All Flows on an initial proposal and empty for repository_head.")
	Attribute("decisions", ArrayOf(RevisionDecision), "All Decisions across Flows and which options this revision implements.")
	Attribute("decision_removals", ArrayOf(DecisionRemoval), "Previously accepted choices whose removal still needs a response.")
	Attribute("decision_answers", ArrayOf(DecisionAnswerState), "Revision-bound Decision answer records.")
	studioSkepticStatus()
	Attribute("skeptic_findings", ArrayOf(SkepticFinding), "Server-owned Skeptic findings.")
	Attribute("defects_to_recheck", ArrayOf(String), "Finding IDs the Skeptic must recheck on this proposal. Empty when no check is owed.")
	Attribute("agreement", StudioAgreementReadiness, "Server-evaluated Agreement gate readiness, present if and only if subject_kind is proposal.")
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
		"services_views",
		"layout_json",
		"baseline_layout_dirty",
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
	Attribute("reviewed_revision", String, "Exact request_revision inspected by the Skeptic.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Attribute("findings", ArrayOfRequired(ReportedSkepticFinding), "New findings from this review. Empty if the review found nothing to record.")
	Attribute("rechecks", ArrayOfRequired(ReportedSkepticRecheck), "Results for the defects assigned on this proposal. Empty when no defects were assigned.")
	Required("change_id", "reviewed_revision", "findings", "rechecks")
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

// SaveDiagramLayoutPayload saves the C4 view layout object for a Change Card or repository HEAD baseline.
var SaveDiagramLayoutPayload = Type("SaveDiagramLayoutPayload", func() {
	Description("Save the C4 view layout JSON object (node positions, relationship bend-point routes, and deleted-route flags) for view_key into the Change Card's layout map (when change_id is set) or baseline_layout.json (when viewing repository HEAD).")
	Attribute("change_id", String, "Optional Change Card ID; omit when modifying layout on repository HEAD.")
	Attribute("view_key", String, "C4 view key.", func() { MinLength(1) })
	Attribute("view_layout_json", String, "JSON-serialized ViewLayout object for view_key (element coordinates, edge bend points, and deleted flags) as reported by ModelViewer onSaveLayout.", func() {
		MinLength(2)
		MaxLength(1048576)
	})
	Required("view_key", "view_layout_json")
})

// SaveDiagramLayoutResult returns the updated merged layout JSON.
var SaveDiagramLayoutResult = Type("SaveDiagramLayoutResult", func() {
	Description("Updated diagram layout JSON after saving element coordinates, edge bend points, and deleted flags.")
	Attribute("layout_json", String, "Serialized layout map keyed by viewKey -> elementKey.")
	Attribute("baseline_layout_dirty", Boolean, "True when baseline_layout.json holds unwritten repository HEAD layout changes.")
	Required("layout_json", "baseline_layout_dirty")
})

// WriteBaselineLayoutResult reports writing baseline_layout.json to diagram/layout.json.
var WriteBaselineLayoutResult = Type("WriteBaselineLayoutResult", func() {
	Description("Outcome of writing baseline_layout.json into diagram/layout.json in a clean working tree.")
	Attribute("path", String, "Written repository-relative file path (diagram/layout.json).")
	Attribute("baseline_layout_dirty", Boolean, "False once written cleanly.")
	Required("path", "baseline_layout_dirty")
})

// studioMethods declares the System Studio HTTP and MCP endpoints on Service("highbay").
func studioMethods() {
	repositoryDocumentMethod()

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
		Description("Save answers to Story Decisions or responses to changes to earlier Change Card answers on the exact revision the person read. Validate every answer before writing the Change Card once. Return where each choice was recorded, or the exact Design update that owns the remaining work.")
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
		Error("conflict", ErrorResult, "The proposal changed, the question belongs to an earlier proposal, or the response is already saved.")
		Error("unprocessable", ErrorResult, "A decision key is duplicated, or a selected option is not on its decision or has no commitment to authorize.")
		HTTP(func() {
			POST("/changes/{change_id}/decisions/answers")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})

	Method("change_design_answer", func() {
		Description("Replace one accepted answer in its exact Design update on the proposal the person read. Keep the update ID and the other choices in order. A replacement on an update the Architect could not apply readies that update for another attempt. If the Architect is applying the update or already applied it, return a refusal without changing it.")
		Payload(func() {
			designUpdateIdentity()
			Attribute("request_revision", String, "Exact proposal revision the person saw when changing the answer.", func() {
				Pattern("^[0-9a-f]{64}$")
			})
			Attribute("answer", DecisionSubmission, "The decision already in the update and its replacement choice.")
			Required("change_id", "update_id", "request_revision", "answer")
		})
		Result(DesignUpdate)
		designUpdateWriteErrors()
		Error("answer_update_started", ErrorResult, "The Architect is applying the addressed update or already applied it. No changes were saved.")
		HTTP(func() {
			POST("/changes/{change_id}/design-updates/{update_id}/answer")
			Response(StatusOK)
			designUpdateErrorResponses()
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
		Description("Return the Skeptic's current work outcome and the calls valid from it, derived by Highbay from the caller's authenticated Skeptic session; it takes no payload. The call returns at once when a review, defect recheck, or waived early-agreement review is owed, and otherwise waits up to about 30 seconds for work to appear before returning the current outcome. The outcome is derived from the saved proposals and submitted reviews alone: reading it marks nothing read, and every owed outcome carries the change, the exact revision to inspect, and how the original request is reached.")
		Result(SkepticAssignmentOutcome)
		Tool("get_skeptic_assignment", "Read your current work outcome; it takes no arguments and Highbay derives the work from your session. The result's work says exactly one of: review_owed (open reviewed_revision with get_studio_snapshot, inspect relevant evidence with read_design_detail, then submit_design_review for that revision), recheck_owed (check each repair named in defect_ids on reviewed_revision and submit exactly one passed or failed verdict per defect ID, with any new findings in the same submission), early_agreement_owed (inspect proposal_revision and submit its review with empty rechecks), or no_work. next_actions names the valid next calls; follow it. original_brief says how to reach the original request: saved_brief opens with get_brief, no_saved_brief reads it with get_change.")
		HTTP(func() {
			GET("/assignments/skeptic")
			Response(StatusOK)
		})
	})

	Method("submit_design_review", func() {
		Description("Save the Skeptic's findings and assigned defect rechecks for the revision inspected. The server issues IDs for new findings and retains the original observations. Only a passed recheck on the current proposal can close a defect. A report on a proposal whose review was waived is recorded against the agreement that adopted it. The result returns the Skeptic's next work outcome, the same envelope get_skeptic_assignment returns, derived from the saved state after this submission: the next owed review or recheck, or no_work when none remains.")
		Payload(SubmitDesignReviewPayload)
		Result(SkepticAssignmentOutcome)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("conflict", ErrorResult, "The recheck names an earlier proposal or no review is outstanding for this submission.")
		Error("unprocessable", ErrorResult, "A finding target or recheck does not match the reviewed proposal or assignment.")
		Tool("submit_design_review", "Record the review of the exact proposal you inspected. Use reviewed for passed checks, defect for required repairs, dissent for an acceptable design you would change, and needs_decision for choices only the person can make. Supply one result for each assigned defect recheck. It returns your next work outcome: follow its next_actions, and when it names another owed review or recheck, do that work next without waiting for a new notice.")
		HTTP(func() {
			POST("/changes/{change_id}/design-review")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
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
		Description("Save C4 element coordinates, edge bend points, and deleted flags for view_key into the Change Card's server-owned layout map (merged key-by-key at merge_change) or into baseline_layout.json when viewing repository HEAD.")
		Payload(SaveDiagramLayoutPayload)
		Result(SaveDiagramLayoutResult)
		Error("not_found", ErrorResult, "change_id was provided, but no Change Card exists with that ID.")
		Error("unprocessable", ErrorResult, "view_key or ViewLayout entries (coordinates, bend points, or deleted flags) are invalid.")
		HTTP(func() {
			POST("/studio/layout")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})

	Method("write_baseline_layout", func() {
		Description("Write saved repository HEAD ViewLayout entries (coordinates, bend points, and deleted flags) from baseline_layout.json into diagram/layout.json when the project working tree is clean.")
		Result(WriteBaselineLayoutResult)
		Error("dirty_worktree", ErrorResult, "Commit or stash tracked working-tree changes, or finish or abort the Git operation already in progress, before writing diagram/layout.json.")
		Error("unprocessable", ErrorResult, "No unwritten baseline layout changes exist or diagram/layout.json cannot be written.")
		HTTP(func() {
			POST("/studio/layout/write")
			Response(StatusOK)
			Response("dirty_worktree", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
}

// studioRefreshState declares the same refresh state for full and focused design reads.
func studioRefreshState() {
	Attribute("refresh_state", String, "Latest system design evaluation state.", func() {
		Enum("none", "running", "succeeded", "succeeded_with_diagnostics", "failed")
	})
}

// studioSkepticStatus declares the same skeptic status for full and focused design reads.
func studioSkepticStatus() {
	Attribute("skeptic_status", String, "Skeptic review state for this revision.", func() {
		Enum("pending", "running", "reviewed", "same_model_family", "waived_while_running", "did_not_run")
	})
}

// studioComparisonKind declares the same compared with for full and focused design reads.
func studioComparisonKind() {
	Attribute("compared_with", String, "Comparison baseline used to compute changes: none when viewing repository_head or an initial greenfield Change Card with no prior baseline; base_commit when comparing against the Change Card's starting repository commit; confirmed_revision when comparing a waiting mid-build Proposed Revision against the agreed revision in force.", func() {
		Enum("none", "base_commit", "confirmed_revision")
	})
}
