// This file describes the project owner's comparison of the destination
// branch and the complete result Validate is offering to merge.
package design

import . "goa.design/goa/v3/dsl"

// MergeReviewID identifies the verified inputs and complete proposed Git tree.
var MergeReviewID = Type("MergeReviewID", String, func() {
	Description("Identity returned when the project owner prepares a merge comparison. The same eligible inputs and proposed Git tree have the same identity.")
	Pattern("^[0-9a-f]{64}$")
})

// MergeReviewFileKey preserves the bytes of one changed Git path.
var MergeReviewFileKey = Type("MergeReviewFileKey", String, func() {
	Description("File identity returned by a merge comparison. Use it to open the path without copying or normalizing its display label.")
	Pattern("^[A-Za-z0-9_-]+$")
	MaxLength(8192)
})

// MergeReviewFile describes one file the integration would change.
var MergeReviewFile = Type("MergeReviewFile", func() {
	Description("One changed path in the complete proposed merge tree. A rename appears as the removal of one path and addition of the other.")
	Attribute("file", MergeReviewFileKey, "Identity to send when opening this file.")
	Attribute("name", String, "Printable repository-relative path. Escapes preserve the difference between look-alike paths.",
		func() { MinLength(1) })
	Attribute("change", String, "How this path changes between the destination and proposed result.", func() {
		Enum("added", "modified", "deleted", "type_changed")
	})
	Required("file", "name", "change")
})

// MergeReviewFiles is a window of paths within a single prepared comparison.
var MergeReviewFiles = Type("MergeReviewFiles", func() {
	Description("A bounded page of matching changed paths in repository order. Navigation uses the same prepared comparison and path search.")
	Attribute("files", ArrayOf(MergeReviewFile), "Changed paths in this page.")
	Attribute("total_count", Int, "Exact number of matching paths, present on the first page only so later reads can stop after their page.", func() { Minimum(0) })
	Attribute("previous_offset", Int, "Offset for the preceding page, omitted on the first page.", func() { Minimum(0) })
	Attribute("next_offset", Int, "Offset for the next page, omitted at the end of this search.", func() { Minimum(1) })
	Required("files")
})

// MergeReview names exactly what the owner can read and subsequently merge.
var MergeReview = Type("MergeReview", func() {
	Description("The complete comparison prepared for one eligible verification. The owner can list its changed paths on demand from the same immutable trees.")
	Attribute("id", MergeReviewID, "Use this comparison to read its files or apply the exact reviewed result.")
	Attribute("destination", BranchCommit, "Local checked-out branch and tip the comparison starts from.")
	Required("id", "destination")
})

// mergeReviewMethods exposes the comparison only to the project owner's browser.
func mergeReviewMethods() {
	Method("prepare_merge_review", func() {
		Description("Prepare the exact result of an eligible passing run for the project owner's checked-out branch. Equivalent results reuse the same comparison. If Highbay can confirm an earlier merge of this build, it records that result instead. Preparation runs no hooks and changes no approval, branch, index or working files.")
		Payload(func() {
			Attribute("run_id", String, "Exact verification run selected in Validate.", func() { MinLength(1) })
			Required("run_id")
		})
		Result(MergeReview)
		Error("not_approved", ErrorResult, "The selected run is no longer eligible for approval and merge.")
		Error("merge_already_recorded", ErrorResult, "This build already merged. Read the saved result.")
		Error("merge_conflict", ErrorResult, "Git could not prepare the exact integration. The message explains the blocker.")
		Error("detached_head", ErrorResult, "Check out the local branch that should receive the verified result.")
		mergeReviewErrors()
		HTTP(func() {
			POST("/verifications/{run_id}/merge-review")
			Response(StatusOK)
			Response("not_approved", StatusConflict)
			Response("merge_already_recorded", StatusConflict)
			Response("merge_conflict", StatusConflict)
			Response("detached_head", StatusConflict)
			mergeReviewResponses()
		})
	})
	Method("list_merge_review_files", func() {
		Description("List changed paths in the selected prepared integration, including generated review and layout files. The server refuses a comparison whose run, destination or other inputs changed.")
		Payload(func() {
			Attribute("run_id", String, "Verification run selected in Validate.", func() { MinLength(1) })
			Attribute("review_id", MergeReviewID, "Identity of the comparison already opened.")
			Attribute("offset", Int, "Zero reads the first page and counts matches. Use a returned offset to navigate.", func() { Minimum(0) })
			Attribute("query", String, "Case-insensitive substring of a path or its printable label. Omit it to list every changed path.", func() { MaxLength(512) })
			Required("run_id", "review_id", "offset")
		})
		Result(MergeReviewFiles)
		mergeReviewErrors()
		HTTP(func() {
			GET("/verifications/{run_id}/merge-reviews/{review_id}/files")
			Param("offset")
			Param("query")
			Response(StatusOK)
			mergeReviewResponses()
		})
	})
	Method("get_merge_review_file", func() {
		Description("Read the exact before and proposed after text and patch of one changed path in the selected comparison. The server never reads an unchanged path or a working-tree file.")
		Payload(func() {
			Attribute("run_id", String, "Verification run selected in Validate.", func() { MinLength(1) })
			Attribute("review_id", MergeReviewID, "Identity of the comparison already opened.")
			Attribute("file", MergeReviewFileKey, "File identity from one page of this comparison.")
			Required("run_id", "review_id", "file")
		})
		Result(FileChangeDetail)
		Error("unprocessable", ErrorResult, "The requested file identity is malformed.")
		mergeReviewErrors()
		HTTP(func() {
			GET("/verifications/{run_id}/merge-reviews/{review_id}/file")
			Param("file")
			Response(StatusOK)
			Response("unprocessable", StatusUnprocessableEntity)
			mergeReviewResponses()
		})
	})
}

// mergeReviewErrors declares the refusals shared by preparation and its reads.
func mergeReviewErrors() {
	Error("not_found", ErrorResult, "The saved verification or selected changed file could not be found.")
	Error("forbidden", ErrorResult, "Only the project owner may prepare and read this comparison.")
	Error("stale_merge_review", ErrorResult, "The comparison inputs changed. Reopen Review changes.")
	Error("unavailable", ErrorResult, "Highbay could not read the project or its pending merge comparison.")
}

// mergeReviewResponses maps each shared refusal to its browser status.
func mergeReviewResponses() {
	Response("not_found", StatusNotFound)
	Response("forbidden", StatusForbidden)
	Response("stale_merge_review", StatusConflict)
	Response("unavailable", StatusServiceUnavailable)
}
