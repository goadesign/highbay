// This file declares the project's build queue: the agreed changes waiting to
// build in the user's priority order, and the user's pause of automatic starts.
package design

import (
	. "goa.design/goa/v3/dsl"
)

// QueuedBuildItem is one agreed change waiting to build.
var QueuedBuildItem = Type("QueuedBuildItem", func() {
	Description("One agreed change waiting in the build queue, pinned to the revision the user agreed to. Confirming the change again updates the pinned revision in place.")
	Attribute("change_id", String, "Queued change identifier.")
	Attribute("request_revision", String, "The agreed revision the queue will build. A revision the user has not agreed to is never built from the queue.")
	Attribute("last_error", String, "Why the queue's last automatic start of this change was refused, in the user's terms with the step that resolves it, for example a build dropped after this revision was drafted. Absent until a start is refused. The queue skips a change while it has last_error; reordering the queue or confirming the change again clears it.")
	Required("change_id", "request_revision")
})

// OpenBuildSummary names the build that holds the queue.
var OpenBuildSummary = Type("OpenBuildSummary", func() {
	Description("The project's open build while it holds the queue: started and neither merged nor dropped. get_build(change_id) returns its progress.")
	Attribute("change_id", String, "Change being built.")
	Attribute("request_revision", String, "Agreed revision being built.")
	Attribute("started_at", String, "When the build started, as get_build reports it.", func() { Format(FormatDateTime) })
	Required("change_id", "request_revision", "started_at")
})

// SetBuildQueuePayload is the user's complete build queue order.
var SetBuildQueuePayload = Type("SetBuildQueuePayload", func() {
	Description("The complete build queue in the user's priority order, first to build first.")
	Attribute("change_ids", ArrayOf(String, func() { MinLength(1) }), "Every change that should wait to build, in priority order. Each must be the user's confirmed change. A queued change left out leaves the queue and stays agreed; an empty list empties the queue.")
	Required("change_ids")
})

// SetBuildPausedPayload is the user's pause or resume of automatic starts.
var SetBuildPausedPayload = Type("SetBuildPausedPayload", func() {
	Description("Whether the build queue may start the next change automatically.")
	Attribute("paused", Boolean, "true holds the queue: the open build runs to completion and the next change waits. false resumes automatic starts.")
	Required("paused")
})

// buildQueueMethods let the user order the build queue and pause it. Both are
// HTTP-only: only the views page calls them.
func buildQueueMethods() {
	Method("set_build_queue", func() {
		Description("The user replaces the build queue's order on the views page. Highbay builds one change at a time: when no open build holds the queue and the queue is not paused, it starts the first queued change without a last_error at its pinned agreed revision, as start_build does. Confirming a change adds it to the end of the queue, or updates its pinned revision in place, and starting it removes it. Each listed change keeps its pinned revision, or pins its agreed revision when it was not queued; every listed change's last_error is cleared so the queue tries it again. Returns the change list, whose build_queue shows the result.")
		Payload(SetBuildQueuePayload)
		Result(ChangeList)
		Error("forbidden", ErrorResult, "The caller is not the project owner whose team builds the queue.")
		Error("not_found", ErrorResult, "No Change Card exists with one of the change_ids.")
		Error("conflict", ErrorResult, "One of the changes is not confirmed, so there is no agreed revision to build; the user agrees to it first.")
		Error("unprocessable", ErrorResult, "A change_id appears more than once.")
		HTTP(func() {
			PUT("/builds/queue")
			Response(StatusOK)
			Response("forbidden", StatusForbidden)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})

	Method("set_build_paused", func() {
		Description("The user pauses or resumes the build queue on the views page. While paused, Highbay starts no queued change automatically; the open build and its agents keep working unless the user drops the build. Resuming lets the queue start its next change at once when no open build holds it. Returns the change list, whose build_paused shows the result.")
		Payload(SetBuildPausedPayload)
		Result(ChangeList)
		Error("forbidden", ErrorResult, "The caller is not the project owner whose team builds the queue.")
		HTTP(func() {
			PUT("/builds/paused")
			Response(StatusOK)
			Response("forbidden", StatusForbidden)
		})
	})
}
