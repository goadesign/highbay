// This file declares the committed repository Markdown read by the user and Architect.
package design

import . "goa.design/goa/v3/dsl"

// RepositoryDocumentCatalog tells a reader which Markdown paths the commit contains.
var RepositoryDocumentCatalog = Type("RepositoryDocumentCatalog", func() {
	Description("Read-only Markdown references in the project folder and its docs/, outside the managed docs/design/ specification.")
	Attribute("commit", RepositoryCommit, "Commit whose paths are listed. Omitted when Git could not identify a commit.")
	Attribute("state", String, "Whether Git completed the listing.", func() {
		Enum("listed", "unavailable")
	})
	Attribute("paths", ArrayOf(String), "Paths relative to the project folder, ordered by directory depth, then path. Empty if there are none or the listing is unavailable.")
	Required("state", "paths")
})

// RepositoryDocumentFolder counts unlisted Markdown in one repository folder.
var RepositoryDocumentFolder = Type("RepositoryDocumentFolder", func() {
	Description("Additional committed Markdown references in a directory, excluding files already shown.")
	Attribute("folder", String, "Folder relative to the project folder, or . for the project folder itself.")
	Attribute("count", Int, "Additional paths directly in this folder.", func() { Minimum(1) })
	Required("folder", "count")
})

// RepositoryDocumentWindow gives the Architect a bounded view of the same paths the user reads.
var RepositoryDocumentWindow = Type("RepositoryDocumentWindow", func() {
	Description("Committed Markdown paths to read for context, relative to the project folder, with the commit the Architect reads.")
	Attribute("catalog", RepositoryDocumentCatalog, "The first paths, up to 40 paths and 4 KiB in the serialized path array.")
	Attribute("remaining", Int, "Exact number of paths after the shown paths.", func() { Minimum(0) })
	Attribute("folders", ArrayOf(RepositoryDocumentFolder), "Folders containing additional paths, up to 20 folders and 2 KiB in the serialized array.")
	Attribute("remaining_folders", Int, "Number of additional folders omitted from the folder counts.", func() { Minimum(0) })
	Required("catalog", "remaining", "folders", "remaining_folders")
})

// repositoryDocumentMethod lets the browser read one path selected from Current design.
func repositoryDocumentMethod() {
	Method("get_repository_document", func() {
		Description("Read one repository Markdown reference shown in Current design. The browser supplies the displayed commit and the selected path relative to the project folder. Highbay reads only that regular file from the commit, within the 1 MiB document read limit.")
		Payload(func() {
			Attribute("commit", RepositoryCommit, "Commit shown by Current design.")
			Attribute("path", String, "Path relative to the project folder selected from Repository docs.", func() { MinLength(1) })
			Required("commit", "path")
		})
		Result(func() {
			Attribute("markdown", String, "Committed UTF-8 Markdown for the selected file.")
			Required("markdown")
		})
		Error("not_found", ErrorResult, "The path is not an eligible committed Markdown file.")
		Error("conflict", ErrorResult, "The repository has moved to a different commit. Refresh Current design and reopen the document.")
		Error("unprocessable", ErrorResult, "The committed file exceeds the document read limit or is not UTF-8 text.")
		HTTP(func() {
			GET("/studio/repository-document")
			Param("commit")
			Param("path")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
}

// revisionRepositoryDocumentMethod reads a reference from a saved design's repository baseline.
func revisionRepositoryDocumentMethod() {
	Method("get_revision_repository_document", func() {
		Description("Read one regular Markdown reference from an owned design revision's saved repository baseline. The browser sends the baseline commit it saw so Highbay can refuse a read if the saved baseline changed.")
		Payload(func() {
			Attribute("change_id", String, "Change Card whose saved design links to the reference.", func() { MinLength(1) })
			Attribute("request_revision", String, "Exact design version whose repository baseline supplies the file.", func() {
				Pattern("^[0-9a-f]{64}$")
			})
			Attribute("expected_commit", RepositoryCommit, "Document baseline commit shown by the saved design. Highbay compares it with the revision's own commit before reading.")
			Attribute("path", String, "Markdown path relative to the project folder.", func() { MinLength(1) })
			Required("change_id", "request_revision", "expected_commit", "path")
		})
		Result(func() {
			Attribute("markdown", String, "Committed UTF-8 Markdown for the selected file.")
			Required("markdown")
		})
		Error("not_found", ErrorResult, "The request, its committed repository baseline, or the regular Markdown file is unavailable.")
		Error("conflict", ErrorResult, "The saved revision is unavailable or its document baseline changed. Reopen the saved design to read its references.")
		Error("unprocessable", ErrorResult, "The committed file exceeds the document read limit or is not UTF-8 text.")
		HTTP(func() {
			GET("/changes/{change_id}/studio/repository-document")
			Param("request_revision")
			Param("expected_commit")
			Param("path")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
}
