// This file defines the browser reads for a program a proposal would adopt.
package design

import . "goa.design/goa/v3/dsl"

// ProposalCommandFiles is a page of the regular files a proposed command owns.
var ProposalCommandFiles = Type("ProposalCommandFiles", func() {
	Description("A page of the existing command's committed files the owner can open before agreeing to the proposal.")
	Attribute("commit", RepositoryCommit, "The project commit the proposal inspected.")
	Attribute("paths", ArrayOf(String), "Module-relative paths within the selected command's writable scope, in path order.")
	Attribute("next_cursor", String, "Selects the next page of this proposal's files. Omitted at the end of the list.")
	Required("commit", "paths")
})

// proposalCommandFileMethods lets only the browser read the exact saved scope.
func proposalCommandFileMethods() {
	Method("list_proposal_command_files", func() {
		Description("List the committed files in the command the current proposal adopts. Only the project owner can read the list.")
		Payload(func() {
			Attribute("change_id", String, "The owner's Change Card identifier.", func() { MinLength(1) })
			Attribute("request_revision", String, "Exact saved proposal revision before Agreement.", func() { MinLength(1) })
			Attribute("cursor", String, "The next cursor from this proposal's file list.", func() { MaxLength(512) })
			Required("change_id", "request_revision")
		})
		Result(ProposalCommandFiles)
		Error("not_found", ErrorResult, "The proposal has no existing command or its repository is unavailable.")
		Error("conflict", ErrorResult, "The current proposal or its repository module changed.")
		Error("unprocessable", ErrorResult, "The cursor is invalid or belongs to another proposal.")
		Error("unavailable", ErrorResult, "The committed directory could not be listed.")
		HTTP(func() {
			GET("/changes/{change_id}/revisions/{request_revision}/command-files")
			Param("cursor")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("get_proposal_command_file", func() {
		Description("Read one regular file from the adopted command's directory at the current proposal's inspected commit. Only the project owner can read the file.")
		Payload(func() {
			Attribute("change_id", String, "The owner's Change Card identifier.", func() { MinLength(1) })
			Attribute("request_revision", String, "Exact saved proposal revision before Agreement.", func() { MinLength(1) })
			Attribute("path", String, "A module-relative path in the proposal's command file list.", checkedFilePathLimits)
			Required("change_id", "request_revision", "path")
		})
		Result(CheckedFileSource)
		Error("not_found", ErrorResult, "The proposal has no existing command, or the path is not one of its committed command files.")
		Error("conflict", ErrorResult, "The current proposal or its repository module changed.")
		Error("unprocessable", ErrorResult, "The path is not a valid module-relative file path.")
		Error("unavailable", ErrorResult, "The committed file could not be read.")
		HTTP(func() {
			GET("/changes/{change_id}/revisions/{request_revision}/command-file")
			Param("path")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
}
