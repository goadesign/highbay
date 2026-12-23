// The file text types describe one version of a file and one comparison of two
// versions. Every owner file reader returns them, so the browser renders a
// Builder's files and the changes Validate will merge the same way.
package design

import . "goa.design/goa/v3/dsl"

// FileTextOmission names why a version or comparison has no displayable text.
var FileTextOmission = Type("FileTextOmission", String, func() {
	Description("Why Highbay shows no text: the entry is a link, submodule or other non-regular file, its bytes are not UTF-8 text, or it is larger than the inline limit.")
	Enum("non_regular", "non_text", "too_large")
})

// AbsentFile marks a version that has no file at its path.
var AbsentFile = Type("AbsentFile", func() {
	Description("The path has no file in this version, for example after a deletion. A comparison with another version can still show the change.")
})

// UnchangedFile marks a comparison whose two versions are the same.
var UnchangedFile = Type("UnchangedFile", func() {
	Description("The two versions have the same text and Git metadata, so there are no changes to display.")
})

// FileMetadataChange marks a comparison whose versions differ only in metadata.
var FileMetadataChange = Type("FileMetadataChange", func() {
	Description("The two versions have the same text and differ only in Git metadata, such as the executable bit, so there are no hunks to display.")
})

// FileText holds one version of a file or the reason it has no text.
var FileText = Type("FileText", func() {
	Description("One version of a file: its exact text, no file at the path, or the reason the text is not shown.")
	OneOf("content", "Exact text, absence, or the reason no text is shown.", func() {
		TypeName("FileTextContent")
		Attribute("text", String, "Exact text of this version, preserving any final newline.")
		Attribute("absent", AbsentFile)
		Attribute("omitted", FileTextOmission)
	})
	Required("content")
})

// FilePatch holds one comparison of two versions of a file.
var FilePatch = Type("FilePatch", func() {
	Description("The unified hunks between two versions of one file, or the explicit outcome when there are no hunks to show.")
	OneOf("content", "Text hunks, no changes, a metadata-only change, or the reason the comparison has no text.", func() {
		TypeName("FilePatchContent")
		Attribute("patch", String, "The complete unified diff hunks for this file only, with original diff signs and line endings.")
		Attribute("unchanged", UnchangedFile)
		Attribute("metadata_only", FileMetadataChange)
		Attribute("omitted", FileTextOmission)
	})
	Required("content")
})

// GitPathKey preserves Git's exact path even if it is not displayable as text.
var GitPathKey = Type("GitPathKey", String, func() {
	Description("Identity of one path in a file listing: Git's exact path bytes, base64url-encoded without padding. The browser uses it to select the file without copying or normalizing the display name.")
	Pattern("^[A-Za-z0-9_-]+$")
	MaxLength(8192)
})

// FileChangeDetail holds both versions of one changed file and their comparison.
var FileChangeDetail = Type("FileChangeDetail", func() {
	Description("One file changed between two fixed versions: its text before and after the change, and the comparison between them.")
	Attribute("before", FileText, "The file in the earlier version.")
	Attribute("after", FileText, "The file in the later version.")
	Attribute("patch", FilePatch, "The changes from the earlier version to the later one.")
	Required("before", "after", "patch")
})
