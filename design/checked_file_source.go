// This file describes complete source from an exact repository review.
package design

import . "goa.design/goa/v3/dsl"

// CheckedFileSource shows one file as its recorded commit holds it.
var CheckedFileSource = Type("CheckedFileSource", func() {
	Description("Complete text from the selected checked version, or the reason it cannot be displayed.")
	Attribute("commit", RepositoryCommit, "Commit containing the selected version of the file.")
	Attribute("path", String, "Module-relative path the owner selected in the review.", checkedFilePathLimits)
	OneOf("content", "Complete source text or a reason Highbay cannot show it.", func() {
		TypeName("CheckedFileText")
		Attribute("text", String, "The regular file's exact UTF-8 text, including its final newline if present.")
		Attribute("omitted", SourceTextOmission, "The checked file is not regular text or exceeds the inline read limit.")
	})
	Required("commit", "path", "content")
})

// checkedFilePathLimits bounds an exact path from a checked repository review.
func checkedFilePathLimits() {
	MinLength(1)
	MaxLength(4096)
}
