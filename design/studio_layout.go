// This file declares the diagram layout persistence schemas and HTTP endpoints
// for System Studio proposals and Current design diagrams.
package design

import . "goa.design/goa/v3/dsl"

// SaveDiagramLayoutPayload names the Change Card and the arrangement of one of its diagrams.
var SaveDiagramLayoutPayload = Type("SaveDiagramLayoutPayload", func() {
	Description("The arrangement of one C4 view to save with a Change Card.")
	Attribute("change_id", String, "Change Card that keeps the arrangement.", func() { MinLength(1) })
	viewLayoutAttributes()
	Required("change_id", "view_key", "view_layout_json")
})

// SaveDiagramLayoutResult returns the layouts of a Change Card's diagrams.
var SaveDiagramLayoutResult = Type("SaveDiagramLayoutResult", func() {
	Description("The project's diagram layout with the Change Card's saved arrangements merged over it.")
	Attribute("layout_json", String, "Serialized layout map keyed by viewKey -> elementKey.")
	Required("layout_json")
})

// SaveCurrentDesignLayoutPayload names the design and layout file the user was
// shown, and the arrangement of one of its diagrams.
var SaveCurrentDesignLayoutPayload = Type("SaveCurrentDesignLayoutPayload", func() {
	Description("The arrangement of one Current design C4 view, with the commit and the layout file the user arranged it on.")
	Attribute("head_commit", RepositoryCommit, "head_commit of the snapshot the user arranged.")
	Attribute("layout_digest", String, "layout_digest of the same snapshot.", layoutDigestPattern)
	viewLayoutAttributes()
	Required("head_commit", "layout_digest", "view_key", "view_layout_json")
})

// SaveCurrentDesignLayoutResult identifies the layout file that holds the arrangement.
var SaveCurrentDesignLayoutResult = Type("SaveCurrentDesignLayoutResult", func() {
	Description("The diagram/layout.json that now holds the arrangement. The user commits it.")
	Attribute("view_layout_digest", String, "Digest of the arrangement the file now has for view_key, as in view_layout_digests of a snapshot that shows it.", layoutDigestPattern)
	Required("view_layout_digest")
})

// viewLayoutAttributes declares the arrangement of one C4 view as the diagram
// viewer reports it.
func viewLayoutAttributes() {
	Attribute("view_key", String, "C4 view key.", func() { MinLength(1) })
	Attribute("view_layout_json", String, "JSON-serialized ViewLayout object for view_key (element coordinates, edge bend points, and deleted flags) as reported by ModelViewer onSaveLayout.", func() {
		MinLength(2)
		MaxLength(1048576)
	})
}

// layoutDigestPattern accepts one lowercase SHA-256 digest.
func layoutDigestPattern() {
	Pattern("^[0-9a-f]{64}$")
}

// studioLayoutMethods declares the diagram layout persistence endpoints on Service("highbay").
func studioLayoutMethods() {
	Method("save_diagram_layout", func() {
		Description("Save the arrangement of one of a Change Card's diagrams on the card. Merging the change writes it to diagram/layout.json.")
		Payload(SaveDiagramLayoutPayload)
		Result(SaveDiagramLayoutResult)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("unprocessable", ErrorResult, "view_key or ViewLayout entries (coordinates, bend points, or deleted flags) are invalid, or the card's layouts alone would be too large for a diagram/layout.json that Highbay can read.")
		HTTP(func() {
			POST("/studio/layout")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})

	Method("save_current_design_layout", func() {
		Description("Replace the whole arrangement of one Current design diagram in diagram/layout.json in the project folder, keeping the arrangements of other diagrams. An element or call that the request leaves out has no saved arrangement afterwards. Nothing is written unless the checked-out commit and the layout file are still the ones the user was shown. Highbay does not commit the file.")
		Payload(SaveCurrentDesignLayoutPayload)
		Result(SaveCurrentDesignLayoutResult)
		Error("conflict", ErrorResult, "The checked-out commit or diagram/layout.json is no longer the one the user was shown. The message names the file with another program's version when that version is not at diagram/layout.json. Reload Current design before saving again.")
		Error("working_copy_busy", ErrorResult, "A Git merge, rebase, cherry-pick or revert is in progress, or Highbay is updating the project folder. Save again when it finishes.")
		Error("unprocessable", ErrorResult, "The arrangement is invalid, diagram/layout.json would become larger than Highbay can read, or the file is deleted but still tracked, ignored by Git, or not a regular file.")
		HTTP(func() {
			POST("/studio/layout/current")
			Response(StatusOK)
			Response("conflict", StatusConflict)
			Response("working_copy_busy", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
}
