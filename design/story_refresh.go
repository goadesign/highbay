// This file declares the guide draft Story refresh and status operations.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// DraftDecision reports the standing of a Decision found by a refresh.
var DraftDecision = Type("DraftDecision", func() {
	Description("How a Decision from the evaluated draft relates to choices already saved in Highbay.")
	Attribute("key", String, "Key of the Decision in the evaluated draft.", func() { MinLength(1) })
	Attribute("assessment", DecisionAssessment, "How the Decision stands in the evaluated draft.")
	Required("key", "assessment")
})

// StoryStep describes one starting event, intermediate action, or outcome in a Story flow.
var StoryStep = Type("StoryStep", func() {
	Description("Starting event, intermediate action, or outcome in a Story flow in declaration order.")
	Attribute("key", String, "Flow-scoped step key.")
	Attribute("actor_key", String, "Story-scoped key of the actor performing or observing the step. Empty for facts and reactions without an actor.")
	Attribute("summary", String, "Timeline sticky-note sentence for the step.")
	Attribute("description", String, "Optional longer explanation of the step.")
	Attribute("kind", String, "Step position in the flow: start, step, or outcome.", func() {
		Enum("start", "step", "outcome")
	})
	Required("key", "actor_key", "summary", "kind")
})

// StoryFlow describes one ordered timeline path through a domain Story.
var StoryFlow = Type("StoryFlow", func() {
	Description("Ordered timeline path through a domain Story in declaration order.")
	Attribute("key", String, "Story-scoped flow key.")
	Attribute("title", String, "Human-facing flow title.")
	Attribute("description", String, "Optional longer explanation of the flow.")
	Attribute("complete", Boolean, "True when the flow's trigger reaches every step and the main path and each branch have an outcome.")
	Attribute("steps", ArrayOf(StoryStep), "Starting, intermediate, and outcome steps in declaration order.")
	Required("key", "title", "complete", "steps")
})

// StoryActor describes one domain role declared in a Story.
var StoryActor = Type("StoryActor", func() {
	Description("Domain role declared in a Story in declaration order.")
	Attribute("key", String, "Story-scoped actor key.")
	Attribute("title", String, "Human-facing actor label.")
	Attribute("description", String, "Optional longer explanation of the actor role.")
	Required("key", "title")
})

// StorySummary describes one evaluated domain Story in declaration order.
var StorySummary = Type("StorySummary", func() {
	Description("Evaluated domain Story extracted from the bound workspace design in declaration order.")
	Attribute("name", String, "Human-facing Story title.")
	Attribute("description", String, "Optional longer explanation of the Story.")
	Attribute("actors", ArrayOf(StoryActor), "Domain roles declared in the Story in declaration order.")
	Attribute("flows", ArrayOf(StoryFlow), "Timeline paths declared in the Story in declaration order.")
	Required("name", "actors", "flows")
})

// ServicePlacement tells readers where a service is implemented and started.
var ServicePlacement = Type("ServicePlacement", func() {
	Description("A service's resolved implementation and command in the project module. Existing code has a package link, and new code has a location reserved for the Builder.")
	Attribute("service_key", String, "Key of the Goa service in the evaluated design.", func() { MinLength(1) })
	Attribute("implementation_dir", String, "Directory of the implementation relative to the project module.", func() { MinLength(1) })
	Attribute("command_dir", String, "Directory of the command relative to the project module. Omitted for an implementation with no command.", func() { MinLength(1) })
	Attribute("code", String, "Whether the evaluated design uses existing code or reserves the location for new code.", func() { Enum("existing", "new") })
	Attribute("adopted_command_file_count", Int, "Committed files in the writable scope of the existing command the proposal would use with a new implementation. Omitted for ordinary new or already linked commands.", func() { Minimum(1) })
	Required("service_key", "implementation_dir", "code")
})

// StoryRefresh reports the project owner's current Story refresh operation for the guide's draft.
var StoryRefresh = Type("StoryRefresh", func() {
	Description("Current Story refresh operation of the project's owner for the guide's draft: the user, the guide and the builder all act for the owner, so they read the same one. state is none when no refresh has run yet in this server process for the guide's draft; running while evaluation is in progress; succeeded with the evaluated stories, optional eval_outcome, and structured diagnostics; or failed with a safe diagnostic.")
	Attribute("draft_folder", String, "Absolute path of the draft this operation evaluates. An ordinary workspace with no evaluation reports its intended .highbay-draft path, which refresh_story creates when needed.")
	Attribute("op_id", String, "Identifier of the owner's current Story refresh operation for the guide's draft; present when state is running, succeeded, or failed. Pass it as story_refresh_op_id to propose_change or revise_change once state is succeeded to adopt the evaluated Story into a Change Card.")
	Attribute("state", String, "Current operation state: none, running, succeeded, or failed.", func() {
		Enum("none", "running", "succeeded", "failed")
	})
	Attribute("eval_outcome", String, "Draft evaluation outcome when state is succeeded or failed. The value is succeeded when the draft has no reported diagnostics, succeeded_with_diagnostics when evaluation succeeds with draft diagnostics, and failed when the refresh fails.", func() {
		Enum("succeeded", "succeeded_with_diagnostics", "failed")
	})
	Attribute("snapshot_digest", String, "Canonical SHA-256 digest of the draft snapshot read when this refresh started; present when state is running, succeeded, or failed.")
	Attribute("stories", ArrayOf(StorySummary), "Evaluated domain Stories in declaration order when state is succeeded (empty when the design declares no Stories or when state is none, running, or failed).")
	Attribute("diagnostics", ArrayOf(StudioDesignDiagnostic), "Draft evaluation findings such as unresolved Story keys or missing C4 relationships. Agreement assesses required service specifications against the baseline for a saved revision.")
	Attribute("service_placements", ArrayOf(ServicePlacement), "Existing packages selected and locations reserved for new code, in service key order. Empty until the draft has resolved service locations.")
	Attribute("diagnostic", String, "Safe failure or timeout diagnostic when state is failed; omitted otherwise.")
	Attribute("decisions", ArrayOf(DraftDecision), "Standing of Decisions evaluated from this draft. Empty until evaluation succeeds.")
	Attribute("decision_removals", ArrayOf(DecisionRemoval), "Previously accepted choices whose removal still needs a response.")
	Attribute("message", String, "Summary of the current Story refresh state and next action. After a dropped build remakes the draft and until a revision is saved from it, names the dropped change and says that edits made before then are gone.")
	Required("state", "stories", "diagnostics", "service_placements", "decisions", "decision_removals", "message", "draft_folder")
})

// DraftCorrection is one file to correct before update_draft can bring a
// change forward, with the folder that says who corrects it.
var DraftCorrection = Type("DraftCorrection", func() {
	Description("A file to correct before update_draft can bring a change forward, and the folder that holds it. When folder is draft_folder, the guide corrects the file in its draft. When folder is project_folder, the file is the user's own, in the project folder: the guide tells the user what to correct there and waits, and never edits it. The guide calls update_draft again until none is listed, then refresh_story.")
	Attribute("path", String, "Path relative to the folder that folder names, such as design/types.go, services/orders/design/design.go, diagram/model/model.go, docs/design/orders.md, or go.mod.")
	Attribute("folder", String, "Which folder holds the file to correct: draft_folder is the guide's draft, at the result's draft_folder; project_folder is the user's project folder, which holds the draft.", func() {
		Enum("draft_folder", "project_folder")
	})
	Attribute("problem", String,
		"The condition to resolve and the next action. A draft correction can identify a merge conflict, "+
			"a removal that overlaps another edit, a Go parse error and its line, an interrupted or unmerged write "+
			"to check, or a module setting that differs from the project. A project correction can identify "+
			"a Go parse error and its line, a missing module declaration, or a committed toolchain setting "+
			"the design check cannot load. The project owner chooses and commits the toolchain correction.")
	Required("path", "folder", "problem")
})

// DraftUpdateResult reports what update_draft brought into the draft.
var DraftUpdateResult = Type("DraftUpdateResult", func() {
	Description("Design changes brought into the Architect's ordinary draft from a saved Design update or from the project folder. The lists report files taken, merged, or needing correction in this call.")
	Attribute("draft_folder", String, "Absolute path of the guide's draft folder.")
	Attribute("taken", ArrayOf(String), "Files the draft took from the saved proposal or project folder because the draft had not independently changed them, in path order.")
	Attribute("merged", ArrayOf(String), "Files whose changes merged with independent draft edits without conflict, in path order.")
	Attribute("to_correct", ArrayOf(DraftCorrection), "Files to correct before refreshing, each in the folder it names, in path order; empty when none.")
	Required("draft_folder", "taken", "merged", "to_correct")
})

// storyRefreshMethods exposes guide draft Story evaluation over HTTP and MCP.
func storyRefreshMethods() {
	Method("refresh_story", func() {
		Description("Read the guide's draft, .highbay-draft in the project folder: its go.mod, go.sum, Go design files under design/, services/*/design/, and diagram/ in gofmt form, diagram/layout.json, and Markdown specifications under docs/design/, never the rest of the project. If a saved Design update is waiting to enter the ordinary draft, apply its exact edits before evaluating. If those edits overlap existing draft work, call update_draft to see what to correct. When the draft is missing, Highbay makes it first, from the newest design a Change Card holds whose versions are all on the draft's made-from list, with the project's go.mod and go.sum, or else from the project folder; after the user dropped a build, it makes the draft again from the project folder and says so in message until a revision is saved. Compute the canonical snapshot_digest and start or reuse the project owner's in-memory Story refresh operation, which every caller acting for the owner reads; it is reused only while the draft and its made-from list are unchanged. Return promptly with op_id, state, snapshot_digest and draft_folder while evaluation continues on a server-owned context that survives client disconnects. A succeeded operation keeps the evaluated system design, Stories, architecture, diagnostics, the draft's go.mod and the made-from list it read. An unchanged committed service-design import that the proposed rules newly restrict can await the request's review when propose_change or revise_change consumes the evaluation. A new or edited import violation fails the refresh and identifies the offending file and import.")
		Result(StoryRefresh)
		Error("unprocessable", ErrorResult, "The project folder holds no go.mod (run init_project or create go.mod), an authored Go design file under design/, services/*/design/, or diagram/ cannot be parsed, a docs/design/ or diagram/layout.json entry is invalid, or the draft is a link or a file rather than a folder.")
		Error("conflict", ErrorResult, "The saved proposal or draft changed during preparation, the saved Design update overlaps existing draft work, or a saved request or the build history is damaged. Follow the message: call update_draft and correct any listed files, or ask the project owner for the reset it names.")
		Error("not_implemented", ErrorResult, "The draft needs its first test module and this server has no exact published Highbay version to pin it to.")
		Error("unavailable", ErrorResult, "The control plane is shutting down and is no longer starting Story refresh operations, or a saved request or the build history could not be opened this time.")
		Tool("refresh_story", "Start or reuse an evaluation of your draft (design/, services/*/design/, diagram/, and docs/design/), waiting briefly so fast evaluations return succeeded or failed directly, and otherwise returning op_id, state running, snapshot_digest and draft_folder. The design runs as an ordinary process with the user's file and network access. Takes no input. If a saved Design update needs draft corrections, call update_draft first. Write the next revision's design only in draft_folder, never in the project folder, and run go there as GOWORK=off go …. When state is still running, poll get_story_refresh until state is succeeded or failed. Draft diagnostics cover the design itself. If the result says an unchanged committed import needs review, submit the evaluation with the proposal so Highbay can check that request. Agreement assesses required service specifications after the evaluated draft is saved with a Change Card. Unresolved keys and missing C4 edges inside unfinished Story flows remain advisory.")
		HTTP(func() {
			POST("/workspace/story/refresh")
			Response(StatusOK)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("conflict", StatusConflict)
			Response("not_implemented", StatusNotImplemented)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("refresh_design_update", func() {
		Description("Evaluate the Architect's edited source when a Design update assignment directs the Architect to evaluate its own folder. The assignment must still name the current proposal. Highbay reuses an evaluation while the source is unchanged and returns its operation identifier. A succeeded operation can save only that assignment through revise_change.")
		Payload(func() {
			designUpdateIdentity()
			Attribute("request_revision", String, "Current proposal revision from the Design update assignment.", func() { MinLength(1) })
			Required("change_id", "update_id", "request_revision")
		})
		Result(StoryRefresh)
		designUpdateWriteErrors()
		Error("unavailable", ErrorResult, "The control plane is shutting down.")
		Tool("refresh_design_update", "Evaluate the edited input_directory from take_design_update when apply_with is refresh_design_update_then_revise_change. Use its update_id and request_revision for the addressed change_id. If the result is running, call refresh_design_update again with the same assignment. If it succeeds, pass its op_id as story_refresh_op_id together with the update_id to revise_change. A withdrawn or replaced assignment cannot publish a result.")
		HTTP(func() {
			POST("/changes/{change_id}/design-updates/{update_id}/refresh")
			Response(StatusOK)
			designUpdateErrorResponses()
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("refresh_drawing_review", func() {
		Description("Evaluate the Architect's draft for an active separate drawing review. Highbay reads the source prepared from the exact commit the person authorized for this repair and keeps the evaluation with this repair. Repeat the request to read its progress.")
		Payload(func() {
			Attribute("change_id", String, "The drawing review's own change ID from get_brief.", func() { MinLength(1) })
			Required("change_id")
		})
		Result(StoryRefresh)
		architectureRepairErrors()
		Tool("refresh_drawing_review", "Evaluate the drawing review draft_folder returned by get_brief. Pass the drawing review's own change_id. Repeat with the same change_id while the result is running. Pass the succeeded result's op_id as story_refresh_op_id when proposing or revising that drawing review.")
		HTTP(func() {
			POST("/changes/{change_id}/drawing-review/refresh")
			Response(StatusOK)
			architectureRepairErrorResponses()
		})
	})

	Method("get_story_refresh", func() {
		Description("Return the project owner's current in-memory Story refresh operation for the guide's draft, the same one for every caller acting for the owner: op_id, state (none, running, succeeded, or failed), eval_outcome, snapshot_digest, draft_folder, evaluated stories, structured diagnostics, or a failure diagnostic. When no refresh has been run yet in this server process for the guide's draft, state is none with the intended draft_folder and a message instructing the caller to run refresh_story; this read succeeds before a go.mod or draft folder exists.")
		Result(StoryRefresh)
		Tool("get_story_refresh", "Read the current Story refresh operation for the guide's draft: op_id, state (none, running, succeeded, or failed), eval_outcome, snapshot_digest, draft_folder, stories, structured diagnostics, or failure diagnostic. Takes no input. When state is none, call refresh_story first.")
		HTTP(func() {
			GET("/workspace/story/refresh")
			Response(StatusOK)
		})
	})

	Method("update_draft", func() {
		Description("The Architect updates its draft before drafting a new change or after the project folder changes. Highbay first brings in the exact edits of a saved Design update to the ordinary draft while the version it produced is current or still recorded in the change's active revision history. Updates to proposals reviewed on a selected project commit and updates to separate drawing reviews keep their own source. Highbay preserves independent draft edits and reports conflicts. It then brings in changes from the project. Until a change lands on the project, the project inputs come from the commit the person started. In an established workspace they come from the project folder. Highbay compares each draft file with its project version over a recorded base. The history base is the latest recorded version present in the project's committed history since the draft's start, or the starting folder version when that history supplies none. The comparison base is whichever of that history base and the outside version the draft last took was recorded later; with no previous take, it is the history base. A project version equal to the comparison base brings nothing. If the project's committed history gained a recorded version since the last take, Highbay takes and reports the project version without merging it. Otherwise an outside change is taken when the draft did not change that file, merged with git merge-file when both changed it, and listed to correct when both changed the same lines or one side removed what the other changed. Highbay lists draft files Go cannot parse and committed module settings the draft needs to carry forward. Highbay leaves go.mod edits to the file's owner. Each listed file names its folder. The Architect corrects draft files, and the project owner corrects project files. When a committed toolchain setting prevents the design check from loading, the project owner chooses and commits the correction before the Architect retries. When the relevant proposal, draft or project changes during preparation, call update_draft again. Highbay resumes any file write it recorded before the interruption. Highbay records an interrupted update so a later call can finish it without merging its result again; if the guide changed the file in between, the file is listed to correct. An uncommitted revert to an older version may bring nothing; when a build reports design_changed_outside for an uncommitted design change, the user commits the change in the project folder, then asks the guide to call update_draft, refresh_story and revise_change. Otherwise call refresh_story after this update. Takes no input.")
		Result(DraftUpdateResult)
		Error("unprocessable", ErrorResult, "Highbay could not read what the update needs; the message names the file or folder. The project folder holds no go.mod, so there is no draft (run init_project or create go.mod), or was replaced after startup; the draft is a link or a file rather than a folder, its .gitignore lacks Highbay's draft marker, or its made-from list is missing; the draft or its made-from list changed while Highbay was first making the draft; the go.mod of the draft or of the project folder is missing, or a go.mod, go.sum or design file there is not a regular file, cannot be read or is not valid UTF-8; or a design file in the project's current commit cannot be parsed as Go or is a link. The guide corrects a file of its draft and asks the user to correct one of the project folder or of its commit, then calls update_draft again.")
		Error("conflict", ErrorResult, "The saved proposal, draft, project commit, or project files changed during preparation. Call update_draft again to finish.")
		Error("not_implemented", ErrorResult, "The draft needs its first test module and this server has no exact published Highbay version to pin it to.")
		Error("unavailable", ErrorResult, "The control plane is shutting down.")
		Tool("update_draft", "Bring in saved Design updates for the ordinary draft and outside design changes. The result of an update must still be current or in the change's active revision history. Updates to proposals reviewed on a selected project commit and updates to separate drawing reviews keep their own source. Until a change lands on the project, the project inputs come from the commit the person started. Call before drafting a new change, when returning to the ordinary draft after an assignment, or after a project design file changes. Takes no input. It returns the files it took, the files it merged with your edits, and files to correct, each with the folder that holds it. Correct a file whose folder is draft_folder yourself, in your draft. For a file whose folder is project_folder, tell the user what to correct in the project folder and wait: never edit it. Call update_draft again until no file is listed, then call refresh_story. If it reports a concurrent change, call update_draft again to finish. When it answers that it could not read a file, the message names the file and says who corrects it.")
		HTTP(func() {
			POST("/workspace/draft/update")
			Response(StatusOK)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("conflict", StatusConflict)
			Response("not_implemented", StatusNotImplemented)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
}
