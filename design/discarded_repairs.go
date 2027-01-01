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
	Attribute("deletion_interrupted", Boolean, "Whether the owner needs to review what remains after an interrupted deletion.")
	Required("id", "retention_id", "kind", "folder", "branch", "copy_available", "deletion_interrupted")
})

// DiscardedRepairDeletion gives the owner the exact scope of a deletion.
var DiscardedRepairDeletion = Type("DiscardedRepairDeletion", func() {
	Description("The retained working copy and Git reference that the project owner can permanently delete after reviewing them.")
	Attribute("version", String, "The exact files, Git state and prior operation the owner reviewed.", func() {
		Pattern("^[a-f0-9]{64}$")
	})
	Attribute("folder", String, "The original or moved working copy folder.")
	Attribute("original_folder", String, "The folder where the working copy was kept before any move.")
	Attribute("folder_present", Boolean, "Whether the working copy folder remains.")
	Attribute("branch", String, "The original private branch name.")
	Attribute("branch_present", Boolean, "Whether the original private branch remains.")
	Attribute("branch_tip", String, "The commit the remaining branch points to. Omitted if the branch is absent.")
	Attribute("registration", String, "The Git registration that remains for this copy. Omitted if it is absent.")
	Attribute("interrupted", Boolean, "Whether the owner is reviewing the remainder of an interrupted deletion.")
	Attribute("staged", ArrayOf(String), "Paths with changes in the Git index.")
	Attribute("unstaged", ArrayOf(String), "Tracked paths with changes outside the Git index.")
	Attribute("untracked", ArrayOf(String), "Paths Git does not track.")
	Attribute("ignored", ArrayOf(String), "Paths ignored by Git.")
	Attribute("nested", ArrayOf(String), "Nested Git repositories kept inside this folder.")
	Attribute("links", ArrayOf(DiscardedRepairLink), "Symbolic links in the copy and their target text. Highbay does not follow the targets.")
	Required("version", "folder", "original_folder", "folder_present", "branch", "branch_present", "interrupted",
		"staged", "unstaged", "untracked", "ignored", "nested", "links")
})

// DiscardedRepairLink shows the link and the target text stored in the copy.
var DiscardedRepairLink = Type("DiscardedRepairLink", func() {
	Description("One symbolic link the owner will delete from the discarded working copy.")
	Attribute("path", String, "The symbolic link's path relative to the working copy.")
	Attribute("target", String, "The path the symbolic link points to.")
	Required("path", "target")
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
	Method("preview_discarded_repair_deletion", func() {
		Description("Show what remains of one discarded repair, including saved and unsaved work and the exact private branch. Return a version for the owner's deletion confirmation.")
		Payload(func() {
			Attribute("id", String, "The repair or cleanup in Discarded repairs.", discardedRepairRetentionID)
			Attribute("retention_id", String, "The exact discard shown in Work.", discardedRepairRetentionID)
			Required("id", "retention_id")
		})
		Result(DiscardedRepairDeletion)
		Error("forbidden")
		Error("not_found", ErrorResult, "There is no retained repair with this ID.")
		Error("conflict", ErrorResult, "Highbay could not verify or review the retained work safely.")
		HTTP(func() {
			GET("/workspace/discarded-repairs/{id}/deletion")
			Param("retention_id")
			Response(StatusOK)
			Response("forbidden", StatusForbidden)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
	Method("delete_discarded_repair", func() {
		Description("Permanently delete one retained working copy and its private branch after the owner confirms the unchanged deletion preview.")
		Payload(func() {
			Attribute("id", String, "The repair or cleanup whose deletion was reviewed.", discardedRepairRetentionID)
			Attribute("retention_id", String, "The exact discard whose deletion was reviewed.", discardedRepairRetentionID)
			Attribute("version", String, "The version from the owner's deletion preview.", func() {
				Pattern("^[a-f0-9]{64}$")
			})
			Required("id", "retention_id", "version")
		})
		Error("forbidden")
		Error("conflict", ErrorResult, "The retained copy changed or another actor changed its Git registration. Review what remains before confirming again.")
		Error("preview_changed", ErrorResult, "The files or Git state changed. Highbay removed nothing and the owner must review a new preview.")
		HTTP(func() {
			DELETE("/workspace/discarded-repairs/{id}")
			Response(StatusNoContent)
			Response("forbidden", StatusForbidden)
			Response("conflict", StatusConflict)
			Response("preview_changed", StatusConflict)
		})
	})
}

// discardedRepairRetentionID validates an attempt or the discard being read.
func discardedRepairRetentionID() { Pattern("^[0-9a-f]{32}$") }
