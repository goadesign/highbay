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
			"no_serving_entrypoint", "legacy_goa", "custom_protoc_cmd", "third_party_goa_plugin",
			"unmarked_gen_files", "non_highbay_eval_dir", "unadopted_go_services", "missing_golden_path_assets",
			"existing_git_head_on_new", "unreadable_go_mod", "missing_go_mod",
			"unreadable_go_file", "scan_incomplete", "dependency_resolution",
		)
	})
	Attribute("severity", String, "Effect of the finding on adoption.", func() {
		Enum("blocker", "warning", "info")
	})
	Attribute("title", String, "Short name of the condition.")
	Attribute("detail", String, "Observed evidence and what the owner can do.")
	Required("code", "severity", "title", "detail")
})

// ModuleFloorBlock compares one resolved dependency against Highbay's compiler.
var ModuleFloorBlock = Type("ModuleFloorBlock", func() {
	Description("One dependency version Go selected for the project that Highbay's evaluator cannot use.")
	Attribute("module", String, "Dependency path the project uses.", func() { MinLength(1) })
	Attribute("resolved_version", String, "Effective Go version after applying any versioned replacement.", func() { MinLength(1) })
	Attribute("floor", String, "Minimum version required by the running Highbay evaluator.", func() { MinLength(1) })
	Required("module", "resolved_version", "floor")
})

// DependencyFloorBlock lists the version changes the design requires.
var DependencyFloorBlock = Type("DependencyFloorBlock", func() {
	Description("Go selected dependencies below the minimum versions Highbay needs to evaluate this project's design.")
	Attribute("modules", ArrayOf(ModuleFloorBlock), "Dependencies below the floor, in the compiler's check order.", func() { MinLength(1) })
	Required("modules")
})

// GenerationUpdateCause identifies the committed record the update replaces.
var GenerationUpdateCause = Type("GenerationUpdateCause", String, func() {
	Description("An older published generation record that Highbay can update in a separate checkout.")
	Enum("manifest", "inventory")
})

// RepositoryInspection describes the first-use target as the server observed it.
var RepositoryInspection = Type("RepositoryInspection", func() {
	Description("Repository facts Highbay read from the workspace before making any adoption decision.")
	Attribute("class", String, "Kind of workspace Highbay observed.", func() {
		Enum("new", "not_go", "scan_incomplete", "go", "goa_off_path", "goa_golden_path")
	})
	Attribute("source", String, "Tree from which the observed class was determined.", func() {
		Enum("committed_tree", "working_tree")
	})
	Attribute("commit", RepositoryCommit, "Commit inspected when the repository has a committed HEAD.")
	Attribute("dirty", Boolean, "Whether the workspace has uncommitted files or changes.")
	Attribute("module_path", String, "Go module import path when the observed workspace has a readable go.mod.")
	Attribute("main_packages", ArrayOf(String), "Directories of main packages in this module that the owner can select, relative to the module.")
	Attribute("findings", ArrayOf(RepositoryFinding), "Observed findings that affect the next step, in inspection order.")
	Attribute("dependency_floor_block", DependencyFloorBlock, "Selected versions that block design evaluation, when a committed Go module has them.")
	Attribute("generation_update", GenerationUpdateCause, "Older generation record that blocks design evaluation after dependency requirements are met.")
	Required("class", "source", "dirty", "main_packages", "findings")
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

// RepositoryStrategy records when the owner wants an existing module migrated.
var RepositoryStrategy = Type("RepositoryStrategy", String, func() {
	Description("The owner can design the request during adoption or migrate the existing behavior first and keep the request queued.")
	Enum("adopt_with_request", "migrate_first")
})

// RepositoryScope identifies the commit, service, and adoption decision for one accepted request.
var RepositoryScope = Type("RepositoryScope", func() {
	Description("The observed commit, the owner's adoption decision for a Go module outside Golden Path, and the service choice for a module without a serving entry point.")
	Attribute("commit", RepositoryCommit, "Commit shown in Discover when the owner requests design.")
	Attribute("strategy", RepositoryStrategy, "Required for an existing Go module outside Golden Path. Omit for a Golden Path repository.")
	OneOf("service", "Adopt an existing process or add a new service.", func() {
		TypeName("AdoptionService")
		Attribute("existing", ExistingService)
		Attribute("new_service", NewService)
	})
	Required("commit")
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

// WorkspaceNextAction names the one next step Discover offers for the bound workspace.
var WorkspaceNextAction = Type("WorkspaceNextAction", String, func() {
	Description("The single step the owner can take from the current workspace and saved evidence. The server derives it from the repository inspection and baseline; each value is a workspace step, never a per-request one.")
	Enum("write_request", "resolve_findings", "run_baseline", "wait_for_baseline", "fix_tests", "prepare_dependency_update", "prepare_generation_update", "send_request")
})

// WorkspaceAdoption supplies Discover with repository facts and the next available action.
var WorkspaceAdoption = Type("WorkspaceAdoption", func() {
	Description("The repository inspection and baseline evidence before the project's first design.")
	Attribute("repository", RepositoryInspection, "Facts about the currently bound workspace.")
	Attribute("baseline", BaselineCheck, "Latest baseline attempt, which can describe an earlier commit.")
	Attribute("next_action", WorkspaceNextAction, "The one next step for this workspace, derived by the server from the inspection and baseline.")
	Required("repository", "next_action")
})

// RestartForCurrentCommit names a brief saved for an earlier commit than the one inspected now.
var RestartForCurrentCommit = Type("RestartForCurrentCommit", func() {
	Description("The saved request was started for saved_commit, but the workspace now inspects commit. The owner restarts the same request in Discover for commit; its words and saved choices stay unchanged.")
	Attribute("saved_commit", RepositoryCommit, "Commit stored with the saved request.")
	Attribute("commit", RepositoryCommit, "Commit currently inspected in the bound workspace.")
	Required("saved_commit", "commit")
})

// ChooseService names a request whose repository has no serving entry point and no saved service choice.
var ChooseService = Type("ChooseService", func() {
	Description("The owner must choose which existing main package this request adopts, in Discover, before design can start. Candidate packages are repository.main_packages in the brief's adoption.")
	Attribute("commit", RepositoryCommit, "Commit currently inspected in the bound workspace.")
	Required("commit")
})

// ContinueDesign names a brief whose saved commit and service still match the inspected repository.
var ContinueDesign = Type("ContinueDesign", func() {
	Description("Repository setup matches the saved request, so the Architect proceeds with ordinary design work on this commit.")
	Attribute("commit", RepositoryCommit, "Commit the saved request and the inspected workspace agree on.")
	Required("commit")
})

// InitializeProject names a clean new workspace with no commits and no findings.
var InitializeProject = Type("InitializeProject", func() {
	Description("The bound folder is a clean new workspace. The Architect initializes the project in place; the owner has no setup step to finish first.")
})

// BriefWorkspaceAction carries a workspace step into a brief result unchanged.
var BriefWorkspaceAction = Type("BriefWorkspaceAction", func() {
	Description("The workspace next step, reported on a brief whose own commit and service checks pass but whose workspace step is not finished. The value is a WorkspaceNextAction, never a brief-only step.")
	Attribute("action", WorkspaceNextAction, "The workspace next step from the brief's adoption.")
	Required("action")
})

// BriefNextActionOutcome states who acts next for one brief and the exact step they take.
var BriefNextActionOutcome = Type("BriefNextActionOutcome", func() {
	Description("Who must act next for a brief's repository setup and the one step they take. The server derives actor from the action variant in the same derivation; callers never supply either field. Returned by begin_change and get_brief so the Architect acts from the result it just read.")
	Attribute("actor", String, "Who must act next: the person, or the Architect.", func() {
		Enum("person", "architect")
	})
	OneOf("action", "The single setup step that applies to this brief, derived by the server from the workspace adoption and the brief's saved scope. Exactly one variant is active.", func() {
		TypeName("BriefNextAction")
		Attribute("restart_for_current_commit", RestartForCurrentCommit)
		Attribute("choose_service", ChooseService)
		Attribute("continue_design", ContinueDesign)
		Attribute("initialize_project", InitializeProject)
		Attribute("workspace", BriefWorkspaceAction)
	})
	Required("actor", "action")
})

// adoptionMethods declares the project owner's Discover operations.
func adoptionMethods() {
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
