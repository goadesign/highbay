// This file describes changed files referenced by a Go design.
package design

import . "goa.design/goa/v3/dsl"

// EmbeddedDesignChange identifies a changed input that a design package embeds.
var EmbeddedDesignChange = Type("EmbeddedDesignChange", func() {
	Description("An asset added, edited or removed between two saved designs. The review shows its path, byte size, and short text when it fits.")
	Attribute("path", String, "Path relative to the project's Go module.", func() { MinLength(1) })
	Attribute("change", String, "How the file changed relative to the design baseline.", func() {
		Enum("added", "modified", "removed")
	})
	Attribute("size_bytes", Int64, "Size of the current file, or of the baseline file if it was removed.", func() { Minimum(0) })
	Attribute("before", String, "Complete UTF-8 text from the baseline when it fits within the preview budget.")
	Attribute("after", String, "Complete UTF-8 text from the current design when it fits within the preview budget.")
	Required("path", "change", "size_bytes")
})

// EmbeddedDesignChanges reports the first portion of a proposal's changed assets.
var EmbeddedDesignChanges = Type("EmbeddedDesignChanges", func() {
	Description("Changed embedded files in path order. The response fits its metadata and any short text previews within the result's byte budget.")
	Attribute("files", ArrayOf(EmbeddedDesignChange), "Files included in path order.")
	Attribute("remaining", Int, "Number of changed embedded files left out to keep this result within its byte budget.", func() { Minimum(0) })
	Required("files", "remaining")
})
