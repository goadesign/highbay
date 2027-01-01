// The overlap review methods let a person inspect the starting files of one
// saved update and let the assigned Architect read its original proposal files.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// DesignOverlapFile identifies an affected file and the proposed starting state.
var DesignOverlapFile = Type("DesignOverlapFile", func() {
	Description("One path whose overlapping changes the person needs to review before the update can proceed.")
	Attribute("path", String, "Exact repository-relative path of the file.", func() { MinLength(1) })
	Attribute("starting_result", String, "The visible effect of starting from the reviewed file: updated text, an empty file, whole-file replacement, restoration with text, restoration empty, or deletion.", func() {
		Enum("file", "empty_file", "replaced_file", "restored_file", "restored_empty_file", "deleted")
	})
	Attribute("sources", ArrayOf(DesignOverlapSource), "The changes to this file in the order they were applied to prepare it.", func() { MinLength(1) })
	Required("path", "starting_result", "sources")
})

// DesignOverlapSource names one contribution and the exact versions the caller can read.
var DesignOverlapSource = Type("DesignOverlapSource", func() {
	Description("One source that changed a reviewed file. Read either version using its selector and the review or assignment identity.")
	Attribute("name", String, "The project commit, earlier request, or saved update that supplied this change.", func() { MinLength(1) })
	Attribute("before", String, "The selector for the file before this source changed it.", func() { Pattern("^source_[0-9]+_before$") })
	Attribute("after", String, "The selector for the file after this source changed it.", func() { Pattern("^source_[0-9]+_after$") })
	Required("name", "before", "after")
})

// DesignOverlapReview lists the complete choice for one saved proposal revision.
var DesignOverlapReview = Type("DesignOverlapReview", func() {
	Description("The complete set of overlapping files for one update against an exact proposal revision. Open any file to read its versions and proposed starting content.")
	Attribute("request_revision", String, "The proposal against which the complete set was prepared.", func() { Pattern("^[0-9a-f]{64}$") })
	Attribute("files", ArrayOf(DesignOverlapFile), "All overlapping files, in repository path order.", func() { MinLength(1) })
	Required("request_revision", "files")
})

// DesignOverlapUnavailable explains why a review cannot be approved.
var DesignOverlapUnavailable = Type("DesignOverlapUnavailable", func() {
	Description("Highbay cannot show the complete starting files for this update. The person can stop the update and keep the current proposal.")
	Attribute("request_revision", String, "The current proposal that would remain if the person stops.", func() { Pattern("^[0-9a-f]{64}$") })
	Attribute("path", String, "The affected path when Highbay can identify it.")
	Attribute("reason", String, "What prevents review and how to restart without losing the current proposal.", func() { MinLength(1) })
	Required("request_revision", "reason")
})

// DesignOverlapDetail provides the current-to-starting comparison for one file.
var DesignOverlapDetail = Type("DesignOverlapDetail", func() {
	Description("The current proposal file, its exact proposed starting file, and the patch between them.")
	Attribute("path", String, "The reviewed file's exact repository-relative path.")
	Attribute("current", FileText, "The file in the current saved proposal.")
	Attribute("starting_result", FileText, "The exact starting version Highbay prepares if the person proceeds.")
	Attribute("patch", FilePatch, "The difference from the current proposal to the starting file.")
	Required("path", "current", "starting_result", "patch")
})

// DesignOverlapTextPage provides one bounded range of one exact file version.
var DesignOverlapTextPage = Type("DesignOverlapTextPage", func() {
	Description("One page of an exact overlap file version, or an absent file. Read subsequent pages in order to obtain the full text.")
	Attribute("content", FileText, "The next UTF-8 range of the file, empty text for an empty file, or absence when the file does not exist.")
	Attribute("total_bytes", Int, "The length of the complete file's text in UTF-8 bytes.", func() { Minimum(0) })
	Attribute("next_cursor", String, "Continuation within this exact file version, when more bytes remain.")
	Required("content", "total_bytes")
})

// designOverlapMethods bounds the owner's review reads and the Architect's
// access to the original version of each affected assigned path.
func designOverlapMethods() {
	Method("get_design_update_conflict_file", func() {
		Description("Open one listed path in the owner's complete overlap review and inspect the starting change.")
		Payload(func() {
			designOverlapIdentity()
			designOverlapPath()
		})
		Result(DesignOverlapDetail)
		designOverlapReadErrors()
		HTTP(func() {
			GET("/changes/{change_id}/design-updates/{update_id}/conflict-file")
			Param("request_revision")
			Param("path")
			Response(StatusOK)
			designOverlapReadResponses()
		})
	})
	Method("get_design_update_conflict_text", func() {
		Description("Read bounded pages of a version listed in the owner's exact overlap review, including large files whose text does not fit the inline comparison.")
		Payload(func() {
			designOverlapIdentity()
			designOverlapPath()
			Attribute("version", String, "The current proposal, starting result, or a before or after selector listed for this file.", func() {
				Pattern("^(current|starting_result|source_[0-9]+_(before|after))$")
			})
			designOverlapCursor()
			Required("version")
		})
		Result(DesignOverlapTextPage)
		designOverlapReadErrors()
		HTTP(func() {
			GET("/changes/{change_id}/design-updates/{update_id}/conflict-text")
			Param("request_revision")
			Param("path")
			Param("version")
			Param("cursor")
			Response(StatusOK)
			designOverlapReadResponses()
		})
	})
	Method("read_assigned_overlap_input", func() {
		Description("Read the original proposal file or a source version listed for that file in the Architect's active Design update assignment.")
		Payload(func() {
			designOverlapIdentity()
			designOverlapPath()
			Attribute("version", String, "Use current for the original proposal, or pass a before or after selector listed for this assigned file.", func() {
				Pattern("^(current|source_[0-9]+_(before|after))$")
			})
			designOverlapCursor()
			Required("version")
		})
		Result(DesignOverlapTextPage)
		designOverlapReadErrors()
		Tool("read_assigned_overlap_input", "Read one file listed in resolved_conflicts at the active assignment's accepted_input_path. Use current for the original proposal, or pass a listed before or after selector. Continue with next_cursor for the same file and version.")
	})
}

// designOverlapIdentity selects an update and the exact proposal the caller reviewed.
func designOverlapIdentity() {
	designUpdateIdentity()
	Attribute("request_revision", String, "Exact proposal revision named by the overlap review or active assignment.", func() { Pattern("^[0-9a-f]{64}$") })
	Required("change_id", "update_id", "request_revision")
}

// designOverlapPath selects a member of the complete overlap set.
func designOverlapPath() {
	Attribute("path", String, "Exact path listed by this review or assignment.", func() { MinLength(1) })
	Required("path")
}

// designOverlapCursor continues an earlier page of the same file version.
func designOverlapCursor() {
	Attribute("cursor", String, "Continuation returned for the previous page of this file version.")
}

// designOverlapReadErrors describe authorization, stale identity and source failures.
func designOverlapReadErrors() {
	Error("not_found", ErrorResult, "The update or the requested overlap file does not exist.")
	Error("forbidden", ErrorResult, "The caller does not own the review or have its active Architect assignment.")
	Error("conflict", ErrorResult, "The review, assignment or continuation no longer matches the requested source.")
	Error("unavailable", ErrorResult, "Highbay could not read a required version of the file.")
}

// designOverlapReadResponses maps the owner's review read errors to HTTP.
func designOverlapReadResponses() {
	Response("not_found", StatusNotFound)
	Response("forbidden", StatusForbidden)
	Response("conflict", StatusConflict)
	Response("unavailable", StatusServiceUnavailable)
}
