// This file defines the project owner's retained repository work.
package design

import . "goa.design/goa/v3/dsl"

// DiscardedRepair describes one retained test repair or legacy cleanup.
var DiscardedRepair = Type("DiscardedRepair", func() {
	Description("A repair or legacy cleanup the project owner discarded. Its saved branch and folder can be inspected from Work.")
	Attribute("id", String, "The original repair or cleanup attempt ID.", discardedRepairRetentionID)
	Attribute("retention_id", String, "The discard the owner is reviewing. A new discard of a reopened repair has a different ID.", discardedRepairRetentionID)
	Attribute("kind", String, "The kind of work the attempt performed.", func() { Enum("test_repair", "legacy_cleanup") })
	Attribute("folder", String, "The recorded path of the working copy.")
	Attribute("branch", String, "The original private Git branch name.")
	Attribute("copy_available", Boolean, "Whether the saved folder and its original Git registration are still verifiable.")
	Attribute("reopen_blocker", String, "Why the copy cannot be reopened. Omitted when the owner can reopen it.")
	Required("id", "retention_id", "kind", "folder", "branch", "copy_available")
})

// discardedRepairMethods lets the owner restore a retained attempt from Work.
func discardedRepairMethods() {
	Method("reopen_discarded_repair", func() {
		Description("Restore the exact discarded attempt the project owner reviewed. It can only use the original working copy. Work shows whether a later decision or active attempt prevents reopening.")
		Payload(func() {
			Attribute("id", String, "The repair or cleanup in Discarded repairs.", discardedRepairRetentionID)
			Attribute("retention_id", String, "The exact discard shown when the owner opened the retained attempt.", discardedRepairRetentionID)
			Required("id", "retention_id")
		})
		Error("forbidden")
		Error("not_found", ErrorResult, "There is no retained repair with this ID.")
		Error("conflict", ErrorResult, "The copy changed, a later decision settled the work, or another operation holds its slot.")
		HTTP(func() {
			POST("/workspace/discarded-repairs/{id}/reopen")
			Response(StatusNoContent)
			Response("forbidden", StatusForbidden)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
}

// discardedRepairRetentionID validates an attempt or the discard being read.
func discardedRepairRetentionID() { Pattern("^[0-9a-f]{32}$") }
