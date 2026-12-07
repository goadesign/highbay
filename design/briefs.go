// This file declares the submitted brief a person can reopen before there is a proposal.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// BriefAttachmentInfo describes one saved attachment without exposing its local path.
var BriefAttachmentInfo = Type("BriefAttachmentInfo", func() {
	Description("A file the person attached to a submitted brief.")
	Attribute("name", String, "File name supplied by the person.")
	Attribute("media_type", String, "Media type supplied with the file.")
	Attribute("size_bytes", Int64, "Number of bytes saved for the file.")
	Required("name", "media_type", "size_bytes")
})

// BriefSourceRead records a source the Architect consulted in the project.
var BriefSourceRead = Type("BriefSourceRead", func() {
	Description("A source the Architect consulted before proposing the design. It stays in the project's private brief record.")
	Attribute("label", String, "Short name the person can recognize.", func() { Pattern(nonBlank); MaxLength(200) })
	Attribute("locator", String, "Private path or reference that identifies what the Architect read.", func() { Pattern(nonBlank); MaxLength(2048) })
	Attribute("read_at", String, "When the Architect read it, if the source read recorded a time.", func() { Format(FormatDateTime) })
	Attribute("observed", String, "The information from this source that matters to this change.", func() { Pattern(nonBlank); MaxLength(1000) })
	Required("label", "locator", "observed")
})

// BriefDesignDirection describes what the Architect plans to carry into the first proposal.
var BriefDesignDirection = Type("BriefDesignDirection", func() {
	Description("The Architect's initial scope and outcomes for a submitted brief. The person can correct either while the Architect continues drafting.")
	Attribute("system_scope", String, "One sentence about what the system in this project is responsible for.", func() { Pattern(nonBlank); MaxLength(400) })
	Attribute("outcomes", ArrayOf(String, func() { Pattern(nonBlank); MaxLength(400) }), "What the proposed design should let people or other systems do.", func() { MinLength(1) })
	Attribute("source_reads", ArrayOf(BriefSourceRead), "Private evidence of the sources consulted so far. Leave it out until there is a source read to report.")
	Required("system_scope", "outcomes")
})

// BriefOutcomes is the Architect's saved direction at one brief revision.
var BriefOutcomes = Type("BriefOutcomes", func() {
	Description("The saved design direction shown on the brief before its first proposal.")
	Attribute("revision", Int64, "Version to use when replacing this direction.", func() { Minimum(1) })
	Attribute("direction", BriefDesignDirection, "The system's scope and the outcomes the Architect plans to cover.")
	Required("revision", "direction")
})

// SubmittedBrief is the original request, independent of the proposal that implements it.
var SubmittedBrief = Type("SubmittedBrief", func() {
	Description("The saved words and file metadata the workspace shows when a person reopens a brief.")
	Attribute("change_id", String, "Stable identifier the server assigned when it accepted the brief.")
	Attribute("brief", String, "The person's submitted words.")
	Attribute("attachments", ArrayOf(BriefAttachmentInfo), "The files saved with these words, in attachment order.")
	Attribute("submitted_at", String, "When Highbay first committed the brief.", func() { Format(FormatDateTime) })
	Attribute("architect_read_at", String, "When the Architect first opened the brief. Absent until that read succeeds.", func() { Format(FormatDateTime) })
	Attribute("outcomes", BriefOutcomes, "The Architect's saved direction, once it has reported what the proposed design should deliver.")
	Required("change_id", "brief", "attachments", "submitted_at")
})

// DesigningChange reports a saved brief that has no evaluated proposal yet.
var DesigningChange = Type("DesigningChange", func() {
	Description("A saved brief without a Change Card, as shown in the workspace's Designing list.")
	Attribute("change_id", String, "The change to open, or to name in get_brief before making its first proposal.")
	Attribute("summary", String, "An excerpt of the submitted brief for choosing a change from the list.")
	Attribute("submitted_at", String, "When Highbay first committed the brief.", func() { Format(FormatDateTime) })
	Attribute("architect_read_at", String, "When the Architect first opened the brief. Absent until that read succeeds.", func() { Format(FormatDateTime) })
	Required("change_id", "summary", "submitted_at")
})

// UnsubmittedBrief means the draft key has not produced a saved brief.
var UnsubmittedBrief = Type("UnsubmittedBrief", func() {
	Description("No brief has been accepted for this submission key.")
})

// BriefSubmissionRecord lets a browser recover an already saved submission after losing the reply.
var BriefSubmissionRecord = Type("BriefSubmissionRecord", func() {
	Description("Whether the owner's submission key has already produced a saved brief.")
	OneOf("submission", "The saved brief or confirmation that the key has not been accepted.", func() {
		TypeName("BriefSubmissionState")
		Attribute("saved", SubmittedBrief)
		Attribute("unsubmitted", UnsubmittedBrief)
	})
	Required("submission")
})

// ArchitectBriefFile tells the local Architect where to read one file the person attached.
var ArchitectBriefFile = Type("ArchitectBriefFile", func() {
	Description("A brief attachment the Architect can read on this computer.")
	Attribute("name", String, "Original file name supplied by the person.")
	Attribute("path", String, "Absolute path to the saved file.")
	Required("name", "path")
})

// ArchitectBrief gives the Architect the actual inputs to the first proposal.
var ArchitectBrief = Type("ArchitectBrief", func() {
	Description("The submitted words and files for one change, available only to its Architect.")
	Attribute("change_id", String, "Server-issued identity to name in propose_change.")
	Attribute("brief", String, "The person's submitted words.")
	Attribute("attachments", ArrayOf(ArchitectBriefFile), "The local files submitted with the brief, in attachment order.")
	Attribute("outcomes", BriefOutcomes, "The current saved direction, when the Architect has already reported outcomes for this brief.")
	Required("change_id", "brief", "attachments")
})

// BegunChange identifies the new change the Architect opened from the user's chat request.
var BegunChange = Type("BegunChange", func() {
	Description("The saved change the Architect can now design.")
	Attribute("change_id", String, "Server-issued identity to name in propose_change.")
	Required("change_id")
})

// briefMethods declares the browser and Architect inputs to the same change-start operation.
func briefMethods() {
	Method("submit_brief", func() {
		Description("Accept a new change from the browser. On a new submission Highbay saves any supplied design role preferences, then saves the person's brief and files before attempting to wake the Architect. Replaying the same submission key with the same words and files returns the original brief without writing role preferences again. A wake failure does not undo the save.")
		Payload(func() {
			Attribute("submission_key", String, "Browser-generated UUID kept with this draft until the save is confirmed.", func() { Format(FormatUUID) })
			Attribute("brief", String, "The person's words describing the change.", func() { Pattern(nonBlank) })
			Attribute("attachments", ArrayOf(TeamMessageAttachment), "Files supplied with the brief, or an empty list when there are none.", func() { MaxLength(5) })
			Attribute("architect_choice", RoleAgentChoice, "Launch settings for a missing managed Architect. Omit to use the project's current choice. An already running Architect keeps its settings.")
			Attribute("skeptic_choice", RoleAgentChoice, "Settings for Highbay to use on the Skeptic's next launch when there is a proposal to review. Omit to keep the project's current choice.")
			Required("submission_key", "brief", "attachments")
		})
		Result(SubmittedBrief)
		Error("conflict", ErrorResult, "This submission key already saved different words or files.")
		Error("unprocessable", ErrorResult, "A supplied design agent choice does not match a supported installed client and its options.")
		Error("team_unavailable", ErrorResult, "Highbay could not save the supplied design agent preferences before accepting the brief.")
		HTTP(func() {
			POST("/changes/briefs")
			Response(StatusCreated)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("recover_brief_submission", func() {
		Description("Find the brief the browser saved with this draft key. After a lost reply the browser can reopen the accepted change without uploading its files again.")
		Payload(func() {
			Attribute("submission_key", String, "The UUID kept with the submitted browser draft.", func() { Format(FormatUUID) })
			Required("submission_key")
		})
		Result(BriefSubmissionRecord)
		HTTP(func() {
			GET("/changes/brief-submissions/{submission_key}")
			Response(StatusOK)
		})
	})
	Method("read_submitted_brief", func() {
		Description("Reopen the original brief for a change in the user's workspace. Reading this way does not mark it as opened by the Architect.")
		Payload(func() {
			Attribute("change_id", String, "Server-issued change identifier.", func() { MinLength(1) })
			Required("change_id")
		})
		Result(SubmittedBrief)
		Error("not_found", ErrorResult, "The caller has no saved brief with this change identifier.")
		HTTP(func() {
			GET("/changes/briefs/{change_id}")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
		})
	})
	Method("send_brief_to_architect", func() {
		Description("Wake the Architect for a change the user already saved. Highbay starts a missing managed Architect with the current project preference or notifies the existing Architect. Repeating this action can send another notice for the same change without changing its brief or its project preferences.")
		Payload(func() {
			Attribute("change_id", String, "Server-issued change identifier.", func() { MinLength(1) })
			Required("change_id")
		})
		Error("not_found", ErrorResult, "The caller has no saved brief with this change identifier.")
		Error("team_unavailable", ErrorResult, "The project channel or the Architect could not be reached.")
		Error("unprocessable", ErrorResult, "The Architect's selected client or permissions prevent starting it. The message explains how to recover.")
		HTTP(func() {
			POST("/changes/briefs/{change_id}/send")
			Response(StatusNoContent)
			Response("not_found", StatusNotFound)
			Response("team_unavailable", StatusServiceUnavailable)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("begin_change", func() {
		Description("Save the user's request for a new change when they give it to the Architect directly in their coding session. Reusing the same words in the same session while that brief still has no proposal returns its identity.")
		Payload(func() {
			Attribute("brief", String, "The person's exact words asking for a new change in this session.", func() { Pattern(nonBlank) })
			Required("brief")
		})
		Result(BegunChange)
		Tool("begin_change", "Save the user's request for a new change made in this coding session. Pass the user's own words. Use the returned change_id in propose_change. For a change already saved in the browser, use get_brief instead.")
		HTTP(func() {
			POST("/changes/begin")
			Response(StatusCreated)
		})
	})
	Method("get_brief", func() {
		Description("Open the saved brief and its local attachment paths for the Architect. The first read records when the Architect opened the brief so the workspace can report it.")
		Payload(func() {
			Attribute("change_id", String, "Server-issued change identifier from begin_change, list_changes, or a notice in the project channel.", func() { MinLength(1) })
			Required("change_id")
		})
		Result(ArchitectBrief)
		Error("not_found", ErrorResult, "The caller has no saved brief with this change identifier.")
		Tool("get_brief", "Open the person's saved words and attachments for a change. Read the attachments through their returned paths when they are relevant. Save the first proposal with the returned change_id.")
		HTTP(func() {
			POST("/changes/briefs/{change_id}/open")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
		})
	})
	Method("record_brief_outcomes", func() {
		Description("Save the Architect's proposed system scope and outcomes for a brief before its first proposal. Updating the report leaves the original brief and attachments intact. An identical retry returns the saved revision.")
		Payload(func() {
			Attribute("change_id", String, "The brief from get_brief.", func() { MinLength(1) })
			Attribute("previous_revision", Int64, "The outcomes revision returned by get_brief, or zero if the brief has no outcomes yet.", func() { Minimum(0) })
			Attribute("direction", BriefDesignDirection, "The complete replacement scope and outcomes.")
			Required("change_id", "previous_revision", "direction")
		})
		Result(BriefOutcomes)
		Error("not_found", ErrorResult, "The Architect has no saved brief with this change ID.")
		Error("conflict", ErrorResult, "Another outcome report replaced the one named by the request, or the brief already has a proposal.")
		Tool("record_brief_outcomes", "Save the scope and outcomes to show on the brief. Pass the current outcomes revision from get_brief, or zero for the first report. Read the brief again after a conflict if a first proposal has not been saved.")
		HTTP(func() {
			PUT("/changes/briefs/{change_id}/outcomes")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
}
