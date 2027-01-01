// Live target design: the candidate commit a live start names, the prompt
// wording a Builder sends to the running application or the user agrees to
// lose, and the one application the server runs, in each state get_live_target
// reports.
package design

import (
	. "goa.design/goa/v3/dsl"
)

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

// PromptVersion identifies one wording of one prompt of a live target.
var PromptVersion = Type("PromptVersion", func() {
	Description("One prompt of a live target and the version of its wording, never the text.")
	Attribute("service_key", String, "Service key owning this prompt in a multi-service live target.", func() {
		MinLength(1)
	})
	Attribute("prompt_id", String, "Registered prompt identifier.")
	Attribute("version", String, "Version of the wording, as get_live_target reports it.")
	Required("prompt_id", "version")
})

// StartResultPayload names the result the user starts and the prompt wording
// the user agreed to lose.
var StartResultPayload = Type("StartResultPayload", func() {
	Description("The result to run on this computer, and the changed prompt wording of the running app that the user saw and agreed to lose.")
	Attribute("change_id", String, "Owned, confirmed change of the open build, from the workspace overview.", func() { MinLength(1) })
	Attribute("candidate_commit", String, "Full candidate commit of the result, in the candidate repository's object format.", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
		Example("4f0b3c1d2e5a6978877665544332211009988776")
	})
	discardPrompts()
	Required("change_id", "candidate_commit", "discard_prompts")
})

// StopResultPayload names the running result the user stops and the prompt
// wording the user agreed to lose.
var StopResultPayload = Type("StopResultPayload", func() {
	Description("The running result to stop, and its changed prompt wording that the user saw and agreed to lose.")
	Attribute("candidate_commit", String, "Full candidate commit of the running result, from get_live_target.", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
	})
	discardPrompts()
	Required("candidate_commit", "discard_prompts")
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

// LivePrompt is one prompt whose wording a draft changed on a running live
// target.
var LivePrompt = Type("LivePrompt", func() {
	Description("A prompt with a draft, and the newest version sent to the live target. There is one entry per (service_key, prompt_id): a later draft of the same prompt replaces it, and a draft the target refuses changes nothing. The text itself is never returned.")
	Extend(PromptVersion)
	Attribute("sent_at", String, "When this version was sent. Sending the same text again keeps this time.", func() { Format(FormatDateTime) })
	Attribute("confirmed", Boolean, "Whether the live target accepted this version. It is false while the update is under way and after its answer was lost: the target may use this version, or still the wording before it.")
	Required("sent_at", "confirmed")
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
	Attribute("prompts", ArrayOf(LivePrompt), "One entry per prompt with a draft, sorted by service_key and prompt_id; empty when none.")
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

// LiveTargetStartFailure is the last accepted start that did not produce a
// running target, after the server confirmed that its processes stopped.
var LiveTargetStartFailure = Type("LiveTargetStartFailure", func() {
	Description("The last accepted start failed and its processes are confirmed stopped. This in-memory observation lasts until the next accepted start or a server restart. A start refused before it was accepted is never recorded here. It contains no address, credential, provider detail or program output.")
	Attribute("candidate_commit", String, "The commit that did not start.")
	Attribute("failed_at", String, "When the server observed the failure.", func() { Format(FormatDateTime) })
	Attribute("failed_step", String, "Which step failed: prepare obtains the candidate, the accepted tests and their dependencies; build compiles them; start covers launching the program and waiting until it is ready.", func() {
		Enum("prepare", "build", "start")
	})
	Attribute("message", String, "What failed and what to do next. After a failed prepare or build it names the builder's own tool, so a page words those two steps itself.")
	Required("candidate_commit", "failed_at", "failed_step", "message")
})

// LiveTargetStatus is this server's live target in exactly one state.
var LiveTargetStatus = Type("LiveTargetStatus", func() {
	Description("This server's live target, as get_live_target reports it.")
	OneOf("live_target", "none when no live target runs; starting while one is built and started; running with its commit, address, start time and the prompts whose drafts are in force; not_confirmed_stopped when its processes could not be confirmed stopped; ended when a ready target ended unexpectedly and cleanup is confirmed; start_failed when the last accepted start did not produce a running target and cleanup is confirmed.", func() {
		TypeName("LiveTargetLifecycle")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("none", LiveTargetNone)
		Attribute("starting", LiveTargetStarting)
		Attribute("running", RunningLiveTarget)
		Attribute("not_confirmed_stopped", LiveTargetNotConfirmedStopped)
		Attribute("ended", LiveTargetEnded)
		Attribute("start_failed", LiveTargetStartFailure)
	})
	Required("live_target")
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

// DraftOverrideResult confirms the prompt wording the app accepted and tells
// the Builder how to read or wait for the current assignment.
var DraftOverrideResult = Type("DraftOverrideResult", func() {
	Description("The prompt version the running app accepted and what the Builder can do next. The draft applies only to that app.")
	Attribute("prompt_version", String, "Version of the accepted prompt text, as the live target returned it.")
	Attribute("message", String, "Names the accepted draft, the commit the app runs, and the Builder's next step.")
	Attribute("next_actions", ArrayOfRequired(BuilderNextAction), "Contains get_builder_assignment so the Builder can read its current work. Empty when its working copy is held for review and the Builder must wait for an assignment notice.", func() {
		Example([]string{"get_builder_assignment"})
	})
	Required("prompt_version", "message", "next_actions")
})

// discardPrompts is the wording a user's start or stop may discard.
func discardPrompts() {
	Attribute("discard_prompts", ArrayOf(PromptVersion), "Every changed prompt the user saw in the running app and agreed to lose, at the version shown; empty when none was shown.")
}

// liveStartErrors declares why a start of a live target is refused or fails.
// The user's start and the Builder's share them.
func liveStartErrors() {
	Error("not_found", ErrorResult, "No owned Change Card exists with this change_id.")
	Error("conflict", ErrorResult, "The change is not confirmed, a required commit is unavailable, the project folder was replaced, or the candidate changes hand-written test-module files or shares no history with the accepted tests.")
	Error("no_build", ErrorResult, "The current change revision has no usable build.")
	Error("tests_not_accepted", ErrorResult, "The current build has no accepted tests; the message names who acts next.")
	Error("no_test_layout", ErrorResult, "The candidate or accepted tests lacks the required test layout.")
	Error("live_model_required", ErrorResult, "The accepted test program needs a model and none is chosen. Nothing changed. Choose one with configure_model, then start the target again.")
	Error("live_target_unavailable", ErrorResult, "The server cannot build or start the target. The message identifies unavailable verification or a test program whose declared requirements could not be verified.")
	Error("live_target_failed", ErrorResult, "The live target could not be built or started; the message says which step failed.")
}

// liveStartResponses maps liveStartErrors to HTTP statuses.
func liveStartResponses() {
	Response("not_found", StatusNotFound)
	Response("conflict", StatusConflict)
	Response("no_build", StatusConflict)
	Response("tests_not_accepted", StatusConflict)
	Response("no_test_layout", StatusConflict)
	Response("live_model_required", StatusConflict)
	Response("live_target_unavailable", StatusNotImplemented)
	Response("live_target_failed", StatusUnprocessableEntity)
}
