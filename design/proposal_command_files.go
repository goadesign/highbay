// This file defines the browser reads for a program a proposal would adopt.
package design

import . "goa.design/goa/v3/dsl"

// ProposalCommandFiles is a page of the regular files a proposed command owns.
var ProposalCommandFiles = Type("ProposalCommandFiles", func() {
	Description("A page of the selected service's committed command files the owner can open before agreeing to the proposal.")
	Attribute("commit", RepositoryCommit, "The project commit the proposal inspected.")
	Attribute("paths", ArrayOf(String), "Module-relative paths within the selected command's writable scope, in path order.")
	Attribute("next_cursor", String, "Selects the next page for this service at this proposal revision. Omitted at the end of the list.")
	Required("commit", "paths")
})

// proposalCommandFileMethods lets only the browser read the exact saved scope.
func proposalCommandFileMethods() {
	Method("list_proposal_command_files", func() {
		Description("List the committed files in the existing command the selected service adopts in the current proposal. Only the project owner can read the list.")
		Payload(func() {
			Attribute("change_id", String, "The owner's Change Card identifier.", func() { MinLength(1) })
			Attribute("request_revision", String, "Exact saved proposal revision before Agreement.", func() { MinLength(1) })
			Attribute("service_key", String, "The selected service from the proposal's service placements.", func() { MinLength(1) })
			Attribute("cursor", String, "The next cursor from this service's command file list at the same proposal revision.", func() { MaxLength(512) })
			Required("change_id", "request_revision", "service_key")
		})
		Result(ProposalCommandFiles)
		Error("not_found", ErrorResult, "The service has no existing command in the proposal or its repository is unavailable.")
		Error("conflict", ErrorResult, "The current proposal, its saved program selection, or its repository module changed.")
		Error("unprocessable", ErrorResult, "The cursor is invalid or belongs to another service or proposal revision.")
		Error("unavailable", ErrorResult, "The committed directory could not be listed.")
		HTTP(func() {
			GET("/changes/{change_id}/revisions/{request_revision}/command-files")
			Param("service_key")
			Param("cursor")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("get_proposal_command_file", func() {
		Description("Read one regular file from the selected service's adopted command at the current proposal's inspected commit. Only the project owner can read the file.")
		Payload(func() {
			Attribute("change_id", String, "The owner's Change Card identifier.", func() { MinLength(1) })
			Attribute("request_revision", String, "Exact saved proposal revision before Agreement.", func() { MinLength(1) })
			Attribute("service_key", String, "The selected service from the proposal's service placements.", func() { MinLength(1) })
			Attribute("path", String, "A module-relative path in this service's command file list.", checkedFilePathLimits)
			Required("change_id", "request_revision", "service_key", "path")
		})
		Result(CheckedFileSource)
		Error("not_found", ErrorResult, "The service has no existing command in the proposal, or the path is outside its committed command files.")
		Error("conflict", ErrorResult, "The current proposal, its saved program selection, or its repository module changed.")
		Error("unprocessable", ErrorResult, "The path is not a valid module-relative file path.")
		Error("unavailable", ErrorResult, "The committed file could not be read.")
		HTTP(func() {
			GET("/changes/{change_id}/revisions/{request_revision}/command-file")
			Param("service_key")
			Param("path")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
}
