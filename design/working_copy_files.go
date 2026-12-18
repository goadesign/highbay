// The working-copy file types describe current changes the project owner can read
// while deciding how to clear an unresolved Builder working-copy review.
package design

import . "goa.design/goa/v3/dsl"

// WorkingCopyFileKey preserves Git's exact path even if it is not displayable as text.
var WorkingCopyFileKey = Type("WorkingCopyFileKey", String, func() {
	Description("File identity returned by a current working-copy listing. The browser uses it to select the file without copying or normalizing the display name.")
	Pattern("^[A-Za-z0-9_-]+$")
	MaxLength(8192)
})

// WorkingCopyListingRevision identifies the exact working-copy listing used for selection.
var WorkingCopyListingRevision = Type("WorkingCopyListingRevision", String, func() {
	Description("Identity of a registered working copy and its current Git status. A changed listing requires the owner to reopen it before selecting another file.")
	Pattern("^[0-9a-f]{64}$")
})

// WorkingCopyFile describes one path and both of its current Git status columns.
var WorkingCopyFile = Type("WorkingCopyFile", func() {
	Description("A path currently affected in the reviewed Builder working copy.")
	Attribute("key", WorkingCopyFileKey, "Identity to send when the owner opens this file.")
	Attribute("name", String, "Repository-relative label to show as is. Each part between slashes doubles backslashes and escapes control, format, default-ignorable and non-space whitespace characters, spaces at its edges or in runs, and bytes that are not UTF-8, so two paths never share a label.", func() { MinLength(1) })
	Attribute("index_status", String, "Git's first status column, describing the index or a merge conflict.", workingCopyStatusColumn)
	Attribute("worktree_status", String, "Git's second status column, describing the file in the working copy or a merge conflict.", workingCopyStatusColumn)
	Required("key", "name", "index_status", "worktree_status")
})

// WorkingCopyPathMatch links one saved last-check path to an exact current file.
var WorkingCopyPathMatch = Type("WorkingCopyPathMatch", func() {
	Description("A path named in the last check that still appears in the current changes with the same exact path bytes.")
	Attribute("name", String, "The full, printable path saved by the last check.", func() { MinLength(1) })
	Attribute("key", WorkingCopyFileKey, "The same identity the current list uses to open this file.")
	Required("name", "key")
})

// WorkingCopyFiles contains a bounded part of one current status listing.
var WorkingCopyFiles = Type("WorkingCopyFiles", func() {
	Description("A page of affected files for an unresolved working-copy review, in repository path order.")
	Attribute("revision", WorkingCopyListingRevision, "Listing identity to send when the owner opens a selected file.")
	Attribute("files", ArrayOf(WorkingCopyFile), "Matching paths in this page.")
	Attribute("total", Int, "Number of paths in the current listing that match the search.", func() { Minimum(0) })
	Attribute("next_cursor", String, "Continuation for the same listing and search when more paths match.", func() { MaxLength(256) })
	Attribute("last_check_matches", ArrayOf(WorkingCopyPathMatch), "Exact matches for paths named by the last check. This is an empty array on search results and continuation pages. Ambiguous display names have no match.", func() {
		MaxLength(5)
	})
	Required("revision", "files", "total", "last_check_matches")
})

// WorkingCopyTextOmission names why a version or patch has no displayable text.
var WorkingCopyTextOmission = Type("WorkingCopyTextOmission", String, func() {
	Description("A file or patch whose text was omitted due to kind, size, content or unresolved index entries.")
	Enum("non_regular", "non_text", "too_large", "conflict", "metadata_only")
})

// AbsentWorkingCopyFile marks a deletion or missing file in the working tree.
var AbsentWorkingCopyFile = Type("AbsentWorkingCopyFile", func() {
	Description("The currently listed path has no file in the working tree. An authorized deletion can still have a comparison.")
})

// UnchangedWorkingCopyFile marks one comparison with no changes to display.
var UnchangedWorkingCopyFile = Type("UnchangedWorkingCopyFile", func() {
	Description("There are no changes to display for this pair of versions. An untracked file is read as current text and has no index comparison.")
})

// WorkingCopyFileDetail holds the current text and separate staged and unstaged comparisons.
var WorkingCopyFileDetail = Type("WorkingCopyFileDetail", func() {
	Description("One affected path read from the current Builder working copy and its exact Git entries. These versions describe a live read, not a historical snapshot.")
	Attribute("file", WorkingCopyFile, "The selected path and the current status used to read it.")
	Attribute("head", RepositoryCommit, "The current checked-out commit used for the staged comparison.")
	OneOf("current", "Text of the current working file, or the reason no text is available.", func() {
		TypeName("WorkingCopyFileText")
		Attribute("text", String, "Exact text from the current regular file, preserving any final newline.")
		Attribute("absent", AbsentWorkingCopyFile)
		Attribute("omitted", WorkingCopyTextOmission)
	})
	Attribute("staged", WorkingCopyPatch, "Changes from the current HEAD entry to the current stage-zero index entry.")
	Attribute("unstaged", WorkingCopyPatch, "Changes from the current stage-zero index entry to the working file.")
	Required("file", "head", "current", "staged", "unstaged")
})

// WorkingCopyPatch contains one comparison or explains its absence.
var WorkingCopyPatch = Type("WorkingCopyPatch", func() {
	Description("The unified hunks for one comparison of current working-copy versions, or its explicit outcome without hunks.")
	OneOf("content", "Text hunks, no changes, or a reason the comparison has no displayable text.", func() {
		TypeName("WorkingCopyPatchContent")
		Attribute("patch", String, "The complete unified diff hunks for this file only, with original diff signs and line endings.")
		Attribute("unchanged", UnchangedWorkingCopyFile)
		Attribute("omitted", WorkingCopyTextOmission)
	})
	Required("content")
})

// workingCopyStatusColumn describes one character of NUL-delimited Git porcelain status.
func workingCopyStatusColumn() {
	Enum(" ", "M", "T", "A", "D", "U", "?")
}
