// This file declares the focused reads coding agents use to review a saved design.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// DesignEvidenceKind names a collection of facts within one evaluated design.
var DesignEvidenceKind = Type("DesignEvidenceKind", String, func() {
	Description("The part of an evaluated design to read, such as a changed Flow or an operation's evaluated request and response.")
	Enum(
		"agreement_blockers", "diagnostics", "flows", "changes", "decisions",
		"decision_removals", "decision_answers", "findings", "areas", "services",
		"operations", "types", "containers", "relationships", "agent_policies",
		"agent_tools", "service_policies", "service_tools", "streams", "pools", "documents", "dependency_floor",
		"verification_plan", "trace_ticks", "embedded_files", "model", "design_predecessors",
		"architecture_summary", "architecture_repair_gaps", "source_files", "agreed_predecessors", "clients",
		"published_events", "subscribed_events", "dispatched_jobs", "processed_jobs",
		"service_placements", "document_references", "unused_tools",
	)
})

// DesignEvidenceReference locates one item by position within a named collection.
var DesignEvidenceReference = Type("DesignEvidenceReference", func() {
	Description("Owner-issued reference for one item in a named collection of the exact design.")
	Attribute("kind", DesignEvidenceKind, "Collection containing the item.")
	Attribute("reference", String, "Owner-issued identity to pass unchanged when opening this item.", func() { MaxLength(120) })
	Attribute("key", String, "Authored or server-assigned key, when it fits in the index page.")
	Attribute("scope", String, "Enclosing Flow, service or container key, when applicable and it fits in the index page.")
	Attribute("label", String, "Short item label, when it fits in the index page.")
	Attribute("verification", String, "Flow coverage in generated Story tests, when the item is a Flow.", func() {
		Enum("included", "unfinished", "generation_blocked", "not_generated")
	})
	Attribute("example_count", Int, "Number of Examples declared on the Flow.", func() { Minimum(0) })
	Required("kind", "reference")
})

// DesignEvidenceCount reports the number of available items without their bodies.
var DesignEvidenceCount = Type("DesignEvidenceCount", func() {
	Description("Count of items available from one named collection in the selected design.")
	Attribute("kind", DesignEvidenceKind, "Collection to open.")
	Attribute("count", Int, "Number of items in this collection.", func() { Minimum(0) })
	Required("kind", "count")
})

// DesignOverview gives the reviewer the design's identity and the evidence to open next.
var DesignOverview = Type("DesignOverview", func() {
	Description("First view of an evaluated design. Open a listed item or continue a collection with read_design_detail.")
	Attribute("change_id", String, "Change Card owning the selected revision, when reviewing a saved design.")
	Attribute("request_revision", String, "Exact saved revision to pass to read_design_detail.")
	Attribute("review_id", ReviewID, "Assigned review selected by the Skeptic for these evidence reads.")
	Attribute("head_commit", RepositoryCommit, "Exact repository HEAD to pass to read_design_detail when reviewing the current design.")
	Attribute("subject_kind", String, "Whether this is the repository design, a proposal, or an agreed design.", func() {
		Enum("repository_head", "proposal", "confirmed")
	})
	studioRefreshState()
	studioSkepticStatus()
	Attribute("agreement_state", String, "Agreement readiness for proposals that have a current readiness verdict.", studioAgreementStates)
	studioComparisonKind()
	Attribute("base_commit", RepositoryCommit, "Baseline commit when compared_with is base_commit.")
	Attribute("head_verified", Boolean, "Whether the reviewed repository HEAD has a passing verification.")
	Attribute("stale", Boolean, "True when a failed refresh left this previously evaluated design visible.")
	Attribute("sections", ArrayOf(DesignEvidenceCount), "Total available entries in every evidence collection.")
	Attribute("evidence", ArrayOf(DesignEvidenceReference), "First review entries, including Flow and Example coverage and affected design changes.")
	Required("subject_kind", "refresh_state", "skeptic_status", "compared_with", "head_verified", "stale", "sections", "evidence")
})

// DesignEvidenceCatalog selects a page of reference entries within a collection.
var DesignEvidenceCatalog = Type("DesignEvidenceCatalog", func() {
	Description("Browse a collection without reading its item bodies. Use scope for the service, Flow or container already identified in the design.")
	Attribute("kind", DesignEvidenceKind, "Collection to browse.")
	Attribute("cursor", String, "Continuation returned by the previous catalog page.", func() { MaxLength(120) })
	Attribute("scope", String, "Restrict results to this exact enclosing key, such as the service owning an operation.", func() { MinLength(1) })
	Required("kind")
})

// DesignEvidenceItem selects one cataloged item and an optional continuation.
var DesignEvidenceItem = Type("DesignEvidenceItem", func() {
	Description("Open the selected item or continue its content after a previous page.")
	Attribute("kind", DesignEvidenceKind, "Collection returned in the reference.")
	Attribute("reference", String, "Exact reference returned in the overview or catalog.", func() { MaxLength(120) })
	Attribute("cursor", String, "Continuation returned by the previous content page.", func() { MaxLength(120) })
	Required("kind", "reference")
})

// DesignEvidencePage is the reference index for one collection.
var DesignEvidencePage = Type("DesignEvidencePage", func() {
	Description("A page of references in the selected collection. Its next_cursor continues the same collection and scope.")
	Attribute("items", ArrayOf(DesignEvidenceReference), "References to items in this page.")
	Attribute("next_cursor", String, "Continuation for this collection and scope. Absent at the end.")
	Required("items")
})

// DesignEvidenceContent preserves all selected item bytes across consecutive pages.
var DesignEvidenceContent = Type("DesignEvidenceContent", func() {
	Description("One page of an evidence record with the item's full key, owning scope when present, and value. Concatenate text pages in byte order before reading the JSON record.")
	Attribute("format", String, "Format of the record's value. Markdown and Go values carry the exact authored text as a string.", func() { Enum("json", "markdown", "go") })
	Attribute("text", String, "Exact JSON record bytes for this range. The record may span several pages.")
	Attribute("total_bytes", Int, "UTF-8 length of the complete JSON record.", func() { Minimum(0) })
	Attribute("next_cursor", String, "Continuation for this item version. Absent when complete.")
	Required("format", "text", "total_bytes")
})

// ArchitectureOverview identifies the validated saved architecture and its available evidence.
var ArchitectureOverview = Type("ArchitectureOverview", func() {
	Description("Saved Checkpoint 2 architecture, guardrails and tool contract indexes for an exact revision. Open individual entries with read_design_detail.")
	Attribute("change_id", String, "Change Card owning the saved revision.")
	Attribute("request_revision", String, "Exact saved revision whose architecture was inspected.")
	Attribute("design_digest", String, "Digest of the design snapshot evaluated for this architecture.")
	Attribute("sections", ArrayOf(DesignEvidenceCount), "Counts of available C4 nodes and relationships, agent policies and model-facing tool contracts.")
	Attribute("evidence", ArrayOf(DesignEvidenceReference), "First architecture references to open for review.")
	Required("change_id", "request_revision", "design_digest", "sections", "evidence")
})

// DesignEvidenceQuery identifies the exact subject and the evidence to open.
var DesignEvidenceQuery = Type("DesignEvidenceQuery", func() {
	Description("Browse a collection or open an item within the exact revision or repository commit returned by the overview.")
	Extend(StudioSourceSelection)
	Attribute("review_id", ReviewID, "The Skeptic's assigned review, used with its exact saved revision to read that occurrence.")
	OneOf("selection", "Browse references in a collection or open one reference to read its content.", func() {
		TypeName("DesignEvidenceSelection")
		Attribute("catalog", DesignEvidenceCatalog, "Browse a collection, optionally for an exact scope.")
		Attribute("item", DesignEvidenceItem, "Read the exact reference returned by the overview or catalog.")
	})
	Required("selection")
})

// DesignEvidenceResult carries a bounded page for a selected catalog or item.
var DesignEvidenceResult = Type("DesignEvidenceResult", func() {
	Description("Requested design evidence page and its continuation, if any.")
	OneOf("detail", "Result matching the selected catalog or item.", func() {
		TypeName("DesignEvidenceDetail")
		Attribute("catalog", DesignEvidencePage, "Page of item references.")
		Attribute("item", DesignEvidenceContent, "Page of the selected item's content.")
	})
	Required("detail")
})

// designReviewMethods declares the bounded MCP reads separately from the browser's full design.
func designReviewMethods() {
	Method("get_design_overview", func() {
		Description("Read the identity, readiness and initial evidence index for a saved design or the current committed project.")
		Payload(func() {
			Attribute("change_id", String, "Change Card to review. Omit both arguments to read the committed project.", func() { MinLength(1) })
			Attribute("request_revision", String, "Exact saved revision. Omit to read the latest revision of change_id.", func() { Pattern("^[0-9a-f]{64}$") })
			Attribute("review_id", ReviewID, "The Skeptic's assigned review. Supply its change_id and request_revision to open that occurrence.")
		})
		Result(DesignOverview)
		Error("not_found", ErrorResult, "The Change Card does not exist.")
		Error("conflict", ErrorResult, "The revision is no longer saved.")
		Error("unprocessable", ErrorResult, "Reading request_revision requires change_id.")
		Error("unavailable", ErrorResult, "Committed design evaluation timed out. Retry the read.")
		Tool("get_studio_snapshot", "Read readiness, changed items and Flow and Example coverage. For an assigned review, pass its review_id with change_id and request_revision to inspect that occurrence. Otherwise pass change_id and request_revision for a saved revision, change_id alone for its latest revision, or no arguments for the committed project. The result identifies the exact design and evidence available in read_design_detail.")
	})

	Method("get_architecture_overview", func() {
		Description("Validate Checkpoint 2 and index the saved architecture for the exact Change Card revision without reading the workspace.")
		Payload(PreviewArchitecturePayload)
		Result(ArchitectureOverview)
		Error("not_found", ErrorResult, "The Change Card does not exist.")
		Error("conflict", ErrorResult, "request_revision names no saved revision of this change.")
		Error("unprocessable", ErrorResult, "The saved architecture or request fails a Checkpoint 2 prerequisite.")
		Tool("preview_architecture", "Validate and index one saved Change Card revision's C4 topology, evaluated guardrails and model-facing tool contracts. Pass change_id and exact request_revision. Open referenced evidence with read_design_detail.")
	})

	Method("read_design_detail", func() {
		Description("Browse one evidence collection or read one item's complete content in pages from the selected design.")
		Payload(DesignEvidenceQuery)
		Result(DesignEvidenceResult)
		Error("not_found", ErrorResult, "The Change Card does not exist.")
		Error("conflict", ErrorResult, "The target changed, or the reference or cursor does not match the selected evidence.")
		Error("unprocessable", ErrorResult, "The selection, reference or cursor is invalid.")
		Error("unavailable", ErrorResult, "Committed design evaluation timed out. Retry the read.")
		Tool("read_design_detail", "Open evidence from get_studio_snapshot, preview_architecture, or the repair_drawings in get_brief. Browse a collection on the same exact target. For an assigned review, pass the overview's review_id with the revision target. Use a service scope to find only its operations or types. Follow next_cursor until the relevant evidence is complete.")
	})
}

// studioRefreshState declares the same refresh state for full and focused design reads.
func studioRefreshState() {
	Attribute("refresh_state", String, "Latest system design evaluation state. awaiting_start means Highbay "+
		"has not run the repository's committed design because no request is started on this commit yet: "+
		"before a project has its own Highbay design, Highbay runs design code only on a commit the person "+
		"started a request or a migration on. The source files and documents are still returned.", func() {
		Enum("none", "running", "succeeded", "succeeded_with_diagnostics", "failed", "awaiting_start")
	})
}

// studioSkepticStatus declares the same skeptic status for full and focused design reads.
func studioSkepticStatus() {
	Attribute("skeptic_status", String, "Saved Skeptic review state for this revision. Running records that the Skeptic started for this review. Team availability can change before the report arrives.", func() {
		Enum("pending", "running", "reviewed", "same_model_family", "waived_while_running", "did_not_run")
	})
}

// studioComparisonKind declares the baseline shared by full and focused design reads.
func studioComparisonKind() {
	Attribute("compared_with", String, "Comparison baseline used to compute changes: none when viewing repository_head or an initial greenfield Change Card with no prior baseline; base_commit when comparing against the Change Card's starting repository commit; confirmed_revision when comparing a waiting mid-build Proposed Revision against the agreed revision in force.", func() {
		Enum("none", "base_commit", "confirmed_revision")
	})
}
