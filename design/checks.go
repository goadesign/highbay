// This file defines the Goa contracts for native Go project checks,
// dependency updates, and paged check output.
package design

import . "goa.design/goa/v3/dsl"

// ProjectCheckCompleted is the finished verdict of a project check run.
var ProjectCheckCompleted = Type("ProjectCheckCompleted", func() {
	Description("Finished verdict once every checked Go module compiled and ran its tests.")
	Attribute("passed", Boolean, "True when go test ./... exited 0 in every checked module.")
	Attribute("message", String, "At most 16 KiB: the modules tested, the first failure and the end of its output, and how to read the rest.")
	Attribute("next_actions", ArrayOfRequired(BuilderNextAction), "Operations that can advance this check's result. Empty when Highbay owns what happens next.")
	Required("passed", "message", "next_actions")
})

// ProjectCheckRunning reports an in-flight project check continuing on the server.
var ProjectCheckRunning = Type("ProjectCheckRunning", func() {
	Description("Progress notice returned when a server-owned check_project run outlasts one bounded wait.")
	Attribute("message", String, "Guidance explaining that the check is still running on the server and that calling check_project again waits on the same operation.")
	Attribute("next_actions", ArrayOfRequired(BuilderNextAction), "The operation that waits for this same check to finish.")
	Required("message", "next_actions")
})

// CheckProjectResult reports one check_project operation.
var CheckProjectResult = Type("CheckProjectResult", func() {
	Description("Outcome of testing the assigned Go modules with the developer's Go toolchain in private operation files.")
	Attribute("op_id", String, "Operation identifier; pass it to read_check_output to read the full output.")
	OneOf("outcome", "Either completed with the final pass/fail verdict, or running while the server-owned check continues in the background.", func() {
		TypeName("ProjectCheckOutcome")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("completed", ProjectCheckCompleted, "Finished check verdict once all checked modules ran.")
		Attribute("running", ProjectCheckRunning, "In-progress notice when the check outlasts one bounded wait.")
	})
	Required("op_id", "outcome")
})

// ReadCheckOutputPayload selects one page of a check operation's output.
var ReadCheckOutputPayload = Type("ReadCheckOutputPayload", func() {
	Description("Selects a page of captured check output. Pass exactly one of op_id or cursor.")
	Attribute("op_id", String, "Operation identifier from the check result, for the first page.")
	Attribute("cursor", String, "The previous page's next_cursor, for any later page.")
})

// CheckOutputPage is one bounded page of captured output.
var CheckOutputPage = Type("CheckOutputPage", func() {
	Description("One page of a check operation's captured output. Direct HTTP reads by the browser owner return up to 1 MiB. Other reads return up to 16 KiB.")
	Attribute("text", String, "The page text.")
	Attribute("next_cursor", String, "Cursor for the following page; absent when this page reaches the end.")
	Attribute("captured_bytes", Int64, "Total bytes captured for the operation.")
	Attribute("dropped_bytes", Int64, "Bytes the operation produced beyond its capture limit and did not keep; nonzero means the output has a stated gap.")
	Required("text", "captured_bytes", "dropped_bytes")
})

// UpdateDependenciesResult reports the manifests written by update_dependencies.
var UpdateDependenciesResult = Type("UpdateDependenciesResult", func() {
	Description("Go module manifests written to the working folder after dependency resolution in a protected copy. For a Studio slice, the shared root manifests appear here once the working copy has moved to the new base.")
	Attribute("op_id", String, "Operation identifier; pass it to read_check_output to read the full output.")
	Attribute("files_written", ArrayOf(String), "Working-folder-relative go.mod and go.sum files whose bytes changed and were written.")
	Attribute("message", String, "At most 16 KiB: what was updated, and Go's message for any module that could not be.")
	Required("op_id", "files_written", "message")
})
