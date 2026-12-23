// This file declares the files a repository finding gives its owner access to.
package design

import . "goa.design/goa/v3/dsl"

// RepositoryFindingFileSelection identifies a finding's file set in one bound workspace.
var RepositoryFindingFileSelection = Type("RepositoryFindingFileSelection", String, func() {
	Description("The server-issued selection for one current repository finding's file set.")
	Pattern("^[0-9a-f]{64}$")
})

// RepositoryFindingFilePath is the path a finding gives the project owner.
var RepositoryFindingFilePath = Type("RepositoryFindingFilePath", String, func() {
	Description("Exact path relative to the Git root for a committed finding, or the selected folder before its first commit.")
	MinLength(1)
	MaxLength(4096)
})

// RepositoryFindingPath gives the path and entry kind the scanner recorded for a finding.
var RepositoryFindingPath = Type("RepositoryFindingPath", func() {
	Description("A path the finding names and whether the scanner observed a regular file there.")
	Attribute("path", RepositoryFindingFilePath, "The exact path named by the finding.")
	Attribute("regular", Boolean, "Whether the scanner found a regular file whose text the owner can request.")
	Required("path", "regular")
})

// RepositoryFindingFileSummary identifies and previews the paths one finding names.
var RepositoryFindingFileSummary = Type("RepositoryFindingFileSummary", func() {
	Description("The paths a finding names, with the first paths in ascending order.")
	Attribute("selection", RepositoryFindingFileSelection, "Use this selection to list or open the finding's files.")
	Attribute("total", Int, "Number of distinct paths named by the finding.", func() { Minimum(1) })
	Attribute("preview", ArrayOf(RepositoryFindingPath), "First paths in the same order as the full list.", func() {
		MinLength(1)
		MaxLength(5)
	})
	Required("selection", "total", "preview")
})

// NoRepositoryFindingFiles means the finding names no path to show.
var NoRepositoryFindingFiles = Type("NoRepositoryFindingFiles", func() {
	Description("The finding names no path to show to the project owner.")
})

// RepositoryFindingFilePage lists a bounded page of one finding's files.
var RepositoryFindingFilePage = Type("RepositoryFindingFilePage", func() {
	Description("One page of matching paths the selected finding names, in ascending path order.")
	Attribute("files", ArrayOf(RepositoryFindingPath), "Paths in this page, in the same order as the finding preview.", func() {
		MaxLength(15)
	})
	Attribute("offset", Int, "Number of matching paths before this page.", func() { Minimum(0) })
	Attribute("total", Int, "Number of distinct paths in the finding that match the applied query.", func() { Minimum(0) })
	Attribute("previous_cursor", String, "Cursor for the preceding page of the same finding and search.")
	Attribute("next_cursor", String, "Cursor for the following page of the same finding and search.")
	Required("files", "offset", "total")
})

// CurrentLocalFile identifies content read from the selected folder before the first commit.
var CurrentLocalFile = Type("CurrentLocalFile", func() {
	Description("The server read the current file in the selected folder, which has no committed HEAD.")
})

// RepositoryFindingFile is one file that the current finding names.
var RepositoryFindingFile = Type("RepositoryFindingFile", func() {
	Description("One of the selected finding's files and the content Highbay could read.")
	Attribute("path", RepositoryFindingFilePath, "The exact path the selected finding names.")
	OneOf("version", "The source the server actually read.", func() {
		TypeName("RepositoryFindingFileVersion")
		Attribute("committed", RepositoryCommit, "Immutable commit containing the file.")
		Attribute("local", CurrentLocalFile, "Current file under the selected folder before its first commit.")
	})
	OneOf("content", "The complete text or the reason the file is not shown inline.", func() {
		TypeName("RepositoryFindingFileContent")
		Attribute("text", String, "Complete UTF-8 text. An empty file returns empty text.")
		Attribute("omitted", SourceTextOmission, "Why Highbay did not return the file's text.")
	})
	Required("path", "version", "content")
})

// repositoryFindingFileMethods lets the Discover owner list and open files from a finding.
func repositoryFindingFileMethods() {
	Method("list_repository_finding_files", func() {
		Description("List one page of files the current repository finding names, in path order.")
		Payload(func() {
			Attribute("selection", RepositoryFindingFileSelection, "The selection in the repository finding's file summary.")
			Attribute("query", String, "Case-insensitive substring of a path or its printable label. Omit to list all paths.", func() { MaxLength(512) })
			Attribute("cursor", String, "Cursor returned for an adjacent page of this finding and search. Omit for the first page.", func() {
				MaxLength(512)
			})
			Required("selection")
		})
		Result(RepositoryFindingFilePage)
		Error("conflict", ErrorResult, "The finding changed. Select Check again to read the current files.")
		Error("unprocessable", ErrorResult, "The cursor is invalid, belongs to another finding or search, or is past the end.")
		Error("unavailable", ErrorResult, "Highbay could not check the current files.")
		HTTP(func() {
			GET("/workspace/adoption/repository-findings/files")
			Param("selection")
			Param("query")
			Param("cursor")
			Response(StatusOK)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("get_repository_finding_file", func() {
		Description("Read an exact file named by the current repository finding. Return its text and source, or the reason its text cannot be shown.")
		Payload(func() {
			Attribute("selection", RepositoryFindingFileSelection, "The selection in the repository finding's file summary.")
			Attribute("path", RepositoryFindingFilePath, "The exact path of a regular file in the finding preview or list.")
			Required("selection", "path")
		})
		Result(RepositoryFindingFile)
		Error("conflict", ErrorResult, "The finding changed. Select Check again to read the current files.")
		Error("not_found", ErrorResult, "The finding does not name a regular file at that path.")
		Error("unprocessable", ErrorResult, "The path is invalid.")
		Error("unavailable", ErrorResult, "Highbay could not read the selected file.")
		HTTP(func() {
			GET("/workspace/adoption/repository-findings/file")
			Param("selection")
			Param("path")
			Response(StatusOK)
			Response("conflict", StatusConflict)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
}
