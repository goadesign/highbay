// This file defines the project owner's retained repository work.
package design

import . "goa.design/goa/v3/dsl"

// DiscardedRepair describes one retained test repair or legacy cleanup.
var DiscardedRepair = Type("DiscardedRepair", func() {
	Description("A repair or legacy cleanup the project owner discarded. Work shows its saved branch and folder and whether the owner can reopen it or remove its entry.")
	Attribute("id", String, "The original repair or cleanup attempt ID.", discardedRepairRetentionID)
	Attribute("retention_id", String, "The discard the owner is reviewing. A new discard of a reopened repair has a different ID.", discardedRepairRetentionID)
	Attribute("kind", String, "The kind of work the attempt performed.", func() { Enum("test_repair", "legacy_cleanup") })
	Attribute("folder", String, "The recorded path of the working copy.")
	Attribute("branch", String, "The original private Git branch name.")
	Attribute("copy_available", Boolean, "Whether the saved folder and its original Git registration are still verifiable.")
	Attribute("reopen_blocker", String, "Why the copy cannot be reopened. Omitted when the owner can reopen it.")
	Attribute("removal", String, "The action the owner can confirm for this discard. Trash requires a verified folder. List removal leaves the checkout alone. An unsettled discard offers neither action.", func() {
		Enum("trash", "remove_missing", "remove_present", "unavailable")
	})
	Attribute("removal_blocker", String, "What must finish before the owner can remove this entry, when removal is unavailable.")
	Required("id", "retention_id", "kind", "folder", "branch", "copy_available", "removal")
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
	Method("trash_discarded_repair", func() {
		Description("Move the verified working copy of the discard the project owner confirmed to the server user's Trash, then remove its entry from Work. Keep the branch and Git registration.")
		Payload(discardedRepairRemovalPayload)
		Error("forbidden")
		Error("not_found", ErrorResult, "There is no retained repair with this ID.")
		Error("conflict", ErrorResult, "The discard is changing or the confirmed Trash action no longer applies.")
		Error("unavailable", ErrorResult, "The folder was not moved. The message explains why the move was refused.")
		Error("trash_entry_not_removed", ErrorResult, "The folder moved to Trash, but Highbay could not save the removal of its entry from Work.")
		HTTP(func() {
			POST("/workspace/discarded-repairs/{id}/trash")
			Response(StatusNoContent)
			Response("forbidden", StatusForbidden)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
			Response("trash_entry_not_removed", StatusUnprocessableEntity)
		})
	})
	Method("remove_discarded_repair_from_list", func() {
		Description("Remove the exact discard the project owner confirmed from Work when Highbay cannot verify its original checkout. Leave the folder, branch and Git registration alone.")
		Payload(discardedRepairRemovalPayload)
		Error("forbidden")
		Error("not_found", ErrorResult, "There is no retained repair with this ID.")
		Error("conflict", ErrorResult, "The discard is changing or the confirmed list removal no longer applies.")
		HTTP(func() {
			POST("/workspace/discarded-repairs/{id}/remove-from-list")
			Response(StatusNoContent)
			Response("forbidden", StatusForbidden)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
}

// discardedRepairRemovalPayload identifies the exact row the owner confirmed.
func discardedRepairRemovalPayload() {
	Attribute("id", String, "The repair or cleanup in Discarded repairs.", discardedRepairRetentionID)
	Attribute("retention_id", String, "The discard shown when the owner confirmed this action.", discardedRepairRetentionID)
	Required("id", "retention_id")
}

// discardedRepairRetentionID validates an attempt or the discard being read.
func discardedRepairRetentionID() { Pattern("^[0-9a-f]{32}$") }
