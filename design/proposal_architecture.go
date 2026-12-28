package design

import . "goa.design/goa/v3/dsl"

// ArchitectureViewCoverage says whether the evaluated drawings cover the relevant part of the design.
var ArchitectureViewCoverage = Type("ArchitectureViewCoverage", String, func() {
	Description("Whether the saved evaluation shows the relevant elements and connections across authored drawings, shows a gap, or is unavailable.")
	Enum("present", "missing", "unavailable")
})

// ArchitectureCoverage describes the System context and Services views for a saved design.
var ArchitectureCoverage = Type("ArchitectureCoverage", func() {
	Description("The two kinds of authored view the owner reviews to understand the architecture.")
	Attribute("system_context", ArchitectureViewCoverage, "Whether authored System context or Landscape drawings together show each owning system and its modeled connections to outside people and systems.")
	Attribute("services", ArchitectureViewCoverage, "Whether authored Services drawings together show the relevant service containers and their modeled connections within each owning system's scope.")
	Required("system_context", "services")
})

// InheritedImportCount describes a completed comparison of committed service sources.
var InheritedImportCount = Type("InheritedImportCount", func() {
	Description("The complete result of comparing service import rules against the same committed files.")
	Attribute("occurrences", Int, "Number of findings the proposed boundaries add, including repeated imports in a file. Zero means the completed comparison found none.", func() {
		Minimum(0)
	})
	Required("occurrences")
})

// ImportComparisonUnavailable states that a proposal could not establish its inherited findings.
var ImportComparisonUnavailable = Type("ImportComparisonUnavailable", func() {
	Description("Highbay could not compare the original and proposed rules on the committed files.")
})

// ProposalArchitecture describes the architecture evidence the owner reviews before Agreement.
var ProposalArchitecture = Type("ProposalArchitecture", func() {
	Description("Evidence for the active proposal's architecture decision, saved with the proposal. Opening the design does not run the project.")
	Extend(ProposalDrawingReview)
	Attribute("original", ArchitectureCoverage, "Authored coverage at the repository commit the proposal was based on.")
	Attribute("proposed", ArchitectureCoverage, "Authored coverage the proposal provides.")
	Attribute("system_context_view_keys", ArrayOf(String), "Relevant authored System context and Landscape views to open in this proposal's Architecture.")
	Attribute("services_view_keys", ArrayOf(String), "Relevant authored Services views to open in this proposal's Architecture.")
	OneOf("inherited_imports", "Outcome of checking which committed source findings the proposal introduces.", func() {
		TypeName("ProposalImportComparison")
		Attribute("checked", InheritedImportCount)
		Attribute("unavailable", ImportComparisonUnavailable)
	})
	Required("original", "proposed", "system_context_view_keys", "services_view_keys", "inherited_imports", "separate_repair")
})

// ProposalDrawingReview shares the drawing decision between a proposal and
// its Work row, without importing the proposal's evidence into Work.
var ProposalDrawingReview = Type("ProposalDrawingReview", func() {
	Description("What the owner can do about a drawing gap in the committed architecture and what the linked drawing review needs.")
	OneOf("separate_repair", "What the owner can do about an existing architecture gap before agreeing to this feature.", func() {
		TypeName("SeparateArchitectureRepair")
		Attribute("unavailable", NoSeparateArchitectureRepair, "There is no separate repair to start from this proposal.")
		Attribute("needs_finished_flow", ArchitectureRepairNeedsFinishedFlow, "The starting design has a drawing gap and needs a finished Flow before it could be repaired separately.")
		Attribute("available", SeparateArchitectureRepairAvailable, "The owner can start a separate repair from this proposal.")
		Attribute("waiting", ArchitectureRepairChange, "The original proposal awaits the linked repair.")
		Attribute("checkout_changed", ArchitectureRepairCheckout, "The owner needs the repair's exact branch and commit before advancing.")
		Attribute("landing_unavailable", ArchitectureRepairChange, "Highbay could not confirm the recorded landing. The original proposal and the repair remain available to read.")
		Attribute("ready_to_continue", ArchitectureRepairLanding, "The owner can continue the original proposal from this verified landing.")
		Attribute("revising_feature", ArchitectureRepairLanding, "The Architect is authorized to refresh the original proposal on the landing.")
	})
})

// NoSeparateArchitectureRepair means the proposal offers no separate repair.
var NoSeparateArchitectureRepair = Type("NoSeparateArchitectureRepair", func() {
	Description("This proposal does not offer separate work on its existing architecture.")
})

// ArchitectureRepairNeedsFinishedFlow explains why this request can only include the repair.
var ArchitectureRepairNeedsFinishedFlow = Type("ArchitectureRepairNeedsFinishedFlow", func() {
	Description("The starting design has a proven drawing gap but no finished Flow to verify in a drawing-only Build. The owner can review the architecture with a feature that supplies a finished Flow.")
})

// SeparateArchitectureRepairAvailable lets the owner keep the feature waiting for repair.
var SeparateArchitectureRepairAvailable = Type("SeparateArchitectureRepairAvailable", func() {
	Description("The owner can repair a proven gap in the starting architecture before continuing the feature.")
	Attribute("repair_change_id", String, "The prospective repair this exact proposal offers to start.", func() { MinLength(1) })
	Required("repair_change_id")
})

// ArchitectureRepairChange identifies the separate change opened for review.
var ArchitectureRepairChange = Type("ArchitectureRepairChange", func() {
	Description("The separate architecture change the owner chose for this feature.")
	Attribute("change_id", String, "The linked repair change the owner can open in the workspace.", func() { MinLength(1) })
	Required("change_id")
})

// ArchitectureRepairLanding identifies the exact repair and commit that can resume the feature.
var ArchitectureRepairLanding = Type("ArchitectureRepairLanding", func() {
	Description("The separate repair passed verification and reached the branch the owner chose.")
	Extend(ArchitectureRepairChange)
	Attribute("landed_commit", RepositoryCommit, "The commit from which the owner can continue the original feature.")
	Required("landed_commit")
})

// ArchitectureRepairCheckout names the checkout a pending repair needs.
var ArchitectureRepairCheckout = Type("ArchitectureRepairCheckout", func() {
	Description("The repair's expected branch and commit, and the work that can advance there.")
	Extend(ArchitectureRepairChange)
	Attribute("branch", String, "The local branch selected when the owner started the repair.", func() { MinLength(1) })
	Attribute("commit", RepositoryCommit, "The exact starting or landed commit required by this step.")
	Attribute("step", String, "Whether the repair must land, the owner can continue, or the Architect may refresh the feature.", func() {
		Enum("merge_repair", "continue_feature", "refresh_feature")
	})
	Required("branch", "commit", "step")
})

// ArchitectureRepairReference addresses one feature and its linked repair.
var ArchitectureRepairReference = Type("ArchitectureRepairReference", func() {
	Description("The exact feature proposal and separate repair the owner is reviewing.")
	Extend(ChangeRevision)
	Attribute("repair_change_id", String, "The linked repair change.", func() { MinLength(1) })
	Required("repair_change_id")
})

// KeepProposalArchitecture is the owner choosing to keep the reviewed architecture with the feature.
var KeepProposalArchitecture = Type("KeepProposalArchitecture", func() {
	Description("Explicit consent to the architecture and exact inherited findings offered on the reviewed proposal revision. Highbay accepts this choice only when that revision offers it.")
})

// ProposalRepositoryScope identifies the exact pending proposal and its committed source.
var ProposalRepositoryScope = Type("ProposalRepositoryScope", func() {
	Description("Selects an active proposal and the authorized repository commit its evidence names.")
	Attribute("change_id", String, "The Change Card whose proposal the owner is reviewing.", func() { MinLength(1) })
	Attribute("request_revision", String, "The exact saved proposal revision visible to the owner.", func() { MinLength(1) })
	Attribute("expected_commit", RepositoryCommit, "The repository commit shown with the proposal's evidence.")
	Required("change_id", "request_revision", "expected_commit")
})

// ProposalImportFiles contains the requested page of committed files named by the proposal's findings.
var ProposalImportFiles = Type("ProposalImportFiles", func() {
	Description("One page of the distinct committed files whose findings the proposal adds.")
	Attribute("files", ArrayOf(ServiceImportPath), "Affected files on this page.", func() { MaxLength(15) })
	Attribute("offset", Int, "Number of affected files before this page.", func() { Minimum(0) })
	Attribute("total", Int, "Number of distinct affected files in this proposal.", func() { Minimum(0) })
	Required("files", "offset", "total")
})

// ProposalImportFile describes the exact source a proposal cannot keep without review.
var ProposalImportFile = Type("ProposalImportFile", func() {
	Description("The inherited findings for one file and the source at the authorized repository commit.")
	Attribute("path", String, "The module-relative committed file the owner opened.")
	Attribute("findings", ArrayOf(ServiceImportFinding), "The exact occurrences the proposal's ownership rules newly refuse in this file.", func() { MinLength(1) })
	OneOf("content", "The committed file's text and highlighted lines, or why Highbay cannot show it inline.", func() {
		TypeName("ProposalImportSource")
		Attribute("source", CheckedSource)
		Attribute("omitted", SourceTextOmission)
	})
	Required("path", "findings", "content")
})

// proposalArchitectureMethods declares the owner's evidence reads and separate repair choices.
func proposalArchitectureMethods() {
	Method("start_architecture_repair", func() {
		Description("Start the separate repair offered for the starting architecture the owner reviewed. The original proposal waits for the repair and retains its saved request and review. Repeating the chosen offer returns the same repair while the proposal still holds it.")
		Payload(func() {
			Extend(ProposalRepositoryScope)
			Attribute("repair_change_id", String, "The prospective repair ID from the proposal's available choice.", func() { MinLength(1) })
			Required("repair_change_id")
		})
		Result(ArchitectureRepairChange)
		architectureRepairErrors()
		HTTP(func() {
			POST("/changes/{change_id}/architecture-repair")
			Response(StatusAccepted)
			architectureRepairErrorResponses()
		})
	})
	Method("abandon_architecture_repair", func() {
		Description("Stop an unlanded architecture repair and return the original proposal to its architecture choice. Any accepted build must first take the repair out of its work.")
		Payload(ArchitectureRepairReference)
		architectureRepairErrors()
		HTTP(func() {
			POST("/changes/{change_id}/architecture-repair/abandon")
			Response(StatusNoContent)
			architectureRepairErrorResponses()
		})
	})
	Method("continue_after_architecture_repair", func() {
		Description("Continue the same feature on the exact commit where its repair landed. The Architect must refresh the proposal there before the owner can agree.")
		Payload(func() {
			Extend(ArchitectureRepairReference)
			Attribute("landed_commit", RepositoryCommit, "The repair landing the owner reviewed.")
			Required("landed_commit")
		})
		architectureRepairErrors()
		HTTP(func() {
			POST("/changes/{change_id}/architecture-repair/continue")
			Response(StatusNoContent)
			architectureRepairErrorResponses()
		})
	})
	Method("list_proposal_import_files", func() {
		Description("List one page of the distinct committed files whose inherited findings the active proposal adds. The owner can open each file with get_proposal_import_file.")
		Payload(func() {
			Extend(ProposalRepositoryScope)
			Attribute("offset", Int, "Number of affected paths to skip before this page.", func() { Minimum(0); Default(0) })
		})
		Result(ProposalImportFiles)
		Error("not_found", ErrorResult, "The proposal has no saved inherited import comparison.")
		Error("conflict", ErrorResult, "The current proposal or its repository commit changed.")
		Error("unprocessable", ErrorResult, "The offset is beyond the end of the affected files.")
		Error("unavailable", ErrorResult, "The proposal's saved import evidence could not be read.")
		HTTP(func() {
			GET("/changes/{change_id}/studio/proposal-imports/files")
			Param("request_revision")
			Param("expected_commit")
			Param("offset")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("get_proposal_import_file", func() {
		Description("Open one committed file from the active proposal's inherited import evidence. Highbay returns the exact findings and highlights the refused import lines when it can show the text.")
		Payload(func() {
			Extend(ProposalRepositoryScope)
			Attribute("path", String, "Exact module-relative file selected from list_proposal_import_files.", func() {
				MinLength(1)
				MaxLength(4096)
			})
			Required("path")
		})
		Result(ProposalImportFile)
		Error("not_found", ErrorResult, "No inherited finding in the active proposal names that file.")
		Error("conflict", ErrorResult, "The current proposal or its repository commit changed.")
		Error("unprocessable", ErrorResult, "The selected file path must be relative to the module.")
		Error("unavailable", ErrorResult, "The file or its saved findings could not be read.")
		HTTP(func() {
			GET("/changes/{change_id}/studio/proposal-imports/file")
			Param("request_revision")
			Param("expected_commit")
			Param("path")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
}

// architectureRepairErrors defines the refusals shared by the owner's choices.
func architectureRepairErrors() {
	Error("not_found", ErrorResult, "The owner has no feature or separate repair at this address.")
	Error("conflict", ErrorResult, "The proposal, repair, or checked-out branch changed.")
	Error("unprocessable", ErrorResult, "The feature or repair is not ready for this choice.")
	Error("unavailable", ErrorResult, "Highbay could not read or save the repair's state.")
}

// architectureRepairErrorResponses exposes the same refusals to the browser.
func architectureRepairErrorResponses() {
	Response("not_found", StatusNotFound)
	Response("conflict", StatusConflict)
	Response("unprocessable", StatusUnprocessableEntity)
	Response("unavailable", StatusServiceUnavailable)
}
