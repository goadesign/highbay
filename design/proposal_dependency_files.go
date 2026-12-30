// This file defines the dependency evidence the project owner can review before Agreement.
package design

import . "goa.design/goa/v3/dsl"

// DependencyFile identifies one of the proposal's reviewed root module manifests.
var DependencyFile = Type("DependencyFile", String, func() {
	Description("A root Go module manifest whose proposed change the owner can open before Agreement.")
	Enum("go.mod", "go.sum")
})

// ComparedDependencies lists the files with a proposed change.
var ComparedDependencies = Type("ComparedDependencies", func() {
	Description("The manifest comparison for this exact proposal revision. Open any listed file to see the project version and the proposed change.")
	Attribute("files", ArrayOf(DependencyFile), "Changed files in go.mod then go.sum order. An empty list means the comparison found no change.", func() { MaxLength(2) })
	Required("files")
})

// UnavailableDependencyComparison explains how to recover missing proposal evidence.
var UnavailableDependencyComparison = Type("UnavailableDependencyComparison", func() {
	Description("The project owner cannot agree to the dependency change because Highbay could not establish the comparison for this proposal.")
	Attribute("reason", String, "What the owner needs to do to obtain a fresh comparison.", func() { MinLength(1) })
	Attribute("can_retry", Boolean, "Whether rereading this exact proposal can recover the comparison. The reason names any project source the owner must restore first.")
	Required("reason", "can_retry")
})

// proposalDependencyFileMethod reads one file named by the current proposal.
func proposalDependencyFileMethod() {
	Method("get_proposal_dependency_file", func() {
		Description("Read the exact project and proposed versions and patch for one changed root Go module manifest in the owner's current proposal.")
		Payload(func() {
			Attribute("change_id", String, "The owner's Change Card identifier.", func() { MinLength(1) })
			Attribute("request_revision", String, "Exact saved proposal revision showing the changed file.", func() { MinLength(1) })
			Attribute("file", DependencyFile, "One of the dependency files listed on the proposal.")
			Required("change_id", "request_revision", "file")
		})
		Result(FileChangeDetail)
		Error("not_found", ErrorResult, "The change does not exist or the manifest has no proposed change.")
		Error("forbidden", ErrorResult, "Only the project owner can read this comparison.")
		Error("conflict", ErrorResult, "The current proposal changed. Reopen it before reading this file.")
		Error("unavailable", ErrorResult, "The saved dependency comparison could not be read.")
		HTTP(func() {
			GET("/changes/{change_id}/revisions/{request_revision}/dependency-file")
			Param("file")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("forbidden", StatusForbidden)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
}
