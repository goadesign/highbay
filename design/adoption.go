// This file declares the observed repository and the owner's choices before
// Highbay designs a change for an existing Go module.
package design

import . "goa.design/goa/v3/dsl"

// RepositoryCommit identifies an immutable Git commit in the selected repository.
var RepositoryCommit = Type("RepositoryCommit", String, func() {
	Description("Full Git commit ID of the inspected or tested snapshot.")
	Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
})

// RepositoryFinding describes a fact the owner needs to address or keep in view.
var RepositoryFinding = Type("RepositoryFinding", func() {
	Description("A finding from inspection of the selected repository.")
	Attribute("code", String, "Stable name of the observed condition.", func() {
		Enum(
			"no_git_head", "uncommitted_changes", "uncommitted_go_mod", "go_work_present", "local_replace",
			"nested_go_modules", "no_serving_entrypoint", "legacy_goa", "custom_protoc_cmd", "third_party_goa_plugin",
			"unmarked_gen_files", "non_highbay_eval_dir", "unadopted_go_services", "missing_golden_path_assets",
			"custom_service_wiring", "existing_git_head_on_new", "unreadable_go_mod", "missing_go_mod",
			"unreadable_go_file", "scan_incomplete",
		)
	})
	Attribute("severity", String, "Effect of the finding on adoption.", func() {
		Enum("blocker", "warning", "info")
	})
	Attribute("title", String, "Short name of the condition.")
	Attribute("detail", String, "Observed evidence and what the owner can do.")
	Required("code", "severity", "title", "detail")
})

// RepositoryInspection describes the first-use target as the server observed it.
var RepositoryInspection = Type("RepositoryInspection", func() {
	Description("Repository facts Highbay read from the workspace before making any adoption decision.")
	Attribute("class", String, "Kind of workspace Highbay observed.", func() {
		Enum("new", "not_go", "scan_incomplete", "go", "goa_off_path", "goa_golden_path")
	})
	Attribute("directory", String, "Physical workspace directory the server inspected.")
	Attribute("source", String, "Tree from which the observed class was determined.", func() {
		Enum("committed_tree", "working_tree")
	})
	Attribute("commit", RepositoryCommit, "Commit inspected when the repository has a committed HEAD.")
	Attribute("dirty", Boolean, "Whether the workspace has uncommitted files or changes.")
	Attribute("module_path", String, "Go module import path when the observed workspace has a readable go.mod.")
	Attribute("main_packages", ArrayOf(String), "Directories of main packages in this module that the owner can select, relative to the module.")
	Attribute("findings", ArrayOf(RepositoryFinding), "Observed findings that affect the next step, in inspection order.")
	Required("class", "directory", "source", "dirty", "main_packages", "findings")
})

// ExistingService names a main package found in the selected committed module.
var ExistingService = Type("ExistingService", func() {
	Description("An existing process the owner wants Highbay to adopt.")
	Attribute("package_dir", String, "Module-relative directory of the main package from the repository inspection.", func() {
		MinLength(1)
		MaxLength(4096)
	})
	Required("package_dir")
})

// NewService records the decision to add a service to the repository.
var NewService = Type("NewService", func() {
	Description("Add a service alongside the existing code, without selecting an existing main package.")
})

// AdoptionChoice selects the service to design against and pins what the owner saw.
var AdoptionChoice = Type("AdoptionChoice", func() {
	Description("The owner's choice of what to adopt from one observed commit.")
	Attribute("commit", RepositoryCommit, "Commit returned by get_workspace when the owner made this choice.")
	OneOf("service", "Adopt an existing process or add a new service.", func() {
		TypeName("AdoptionService")
		Attribute("existing", ExistingService)
		Attribute("new_service", NewService)
	})
	Required("commit", "service")
})

// BaselineCheck reports what Highbay tested before beginning feature design.
var BaselineCheck = Type("BaselineCheck", func() {
	Description("An owner-requested check of the selected committed Go module. Highbay runs go test ./... with GOWORK=off inside that module.")
	Attribute("op_id", String, "Server-issued operation ID. Use it to open the check's recorded output.")
	Attribute("commit", RepositoryCommit, "Exact commit of the files used by the test runner.")
	Attribute("module_path", String, "Import path of the selected Go module at that commit.")
	Attribute("state", String, "Progress or outcome of the selected module's check.", func() {
		Enum("running", "passed", "tests_failed", "setup_failed", "interrupted")
	})
	Attribute("message", String, "Result or recovery instructions after the operation ends.")
	Required("op_id", "commit", "module_path", "state")
})

// WorkspaceAdoption supplies Discover with repository facts and the next available action.
var WorkspaceAdoption = Type("WorkspaceAdoption", func() {
	Description("The repository inspection, owner choice, and baseline evidence before the project's first design.")
	Attribute("repository", RepositoryInspection, "Facts about the currently bound workspace.")
	Attribute("choice", AdoptionChoice, "Last saved adoption choice, which can describe an earlier commit.")
	Attribute("baseline", BaselineCheck, "Latest baseline attempt, which can describe an earlier commit.")
	Attribute("next", String, "What the owner can do from the current workspace and saved evidence.", func() {
		Enum("write_request", "resolve_findings", "choose_service", "run_baseline", "wait_for_baseline", "fix_tests", "send_request")
	})
	Required("repository", "next")
})

// adoptionMethods declares the project owner's Discover operations.
func adoptionMethods() {
	Method("configure_workspace_adoption", func() {
		Description("Save the project owner's choice for the exact observed commit. Highbay checks that a selected main package exists in the bound module at that commit.")
		Payload(AdoptionChoice)
		Result(WorkspaceAdoption)
		Error("conflict", ErrorResult, "The workspace commit changed. Read the workspace again before choosing.")
		Error("unprocessable", ErrorResult, "The selected repository or service cannot be adopted. The message explains how to proceed.")
		HTTP(func() {
			PUT("/workspace/adoption")
			Response(StatusOK)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("run_baseline_check", func() {
		Description("Start or rejoin a baseline check for the selected module and observed commit. The server keeps running the check if the browser disconnects. Read the workspace for progress and the outcome.")
		Payload(func() {
			Attribute("commit", RepositoryCommit, "Current commit returned by get_workspace.")
			Required("commit")
		})
		Result(BaselineCheck)
		Error("conflict", ErrorResult, "The workspace commit changed, or a different baseline check is running.")
		Error("unprocessable", ErrorResult, "The selected module is not ready for a baseline check. The message states what to resolve.")
		Error("not_implemented", ErrorResult, "The project server has no configured check runner.")
		Error("unavailable", ErrorResult, "The project server is shutting down.")
		HTTP(func() {
			POST("/workspace/adoption/baseline")
			Response(StatusAccepted)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("not_implemented", StatusNotImplemented)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
}
