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
			"no_serving_entrypoint", "legacy_goa", "missing_goa_project_design", "missing_goa_service_design",
			"custom_protoc_cmd",
			"unmarked_gen_files", "non_highbay_eval_dir", "missing_golden_path_assets",
			"existing_git_head_on_new", "unreadable_go_mod", "missing_go_mod",
			"unreadable_go_file", "scan_incomplete", "dependency_resolution",
		)
	})
	Attribute("severity", String, "Effect of the finding on adoption.", func() {
		Enum("blocker", "warning", "info")
	})
	Attribute("title", String, "Short name of the condition.")
	Attribute("detail", String, "Observed evidence and what the owner can do.")
	OneOf("files", "The paths this finding names, including paths that have no regular file to open.", func() {
		TypeName("RepositoryFindingFiles")
		Attribute("none", NoRepositoryFindingFiles, "This finding names no path to display.")
		Attribute("listed", RepositoryFindingFileSummary, "A bounded preview and selection for the finding's files.")
	})
	Required("code", "severity", "title", "detail", "files")
})

// ModuleFloorBlock describes the proposed update for an incompatible dependency.
var ModuleFloorBlock = Type("ModuleFloorBlock", func() {
	Description("One dependency version Go selected for the project that Highbay's evaluator cannot use.")
	Attribute("module", String, "Dependency path the project uses.", func() { MinLength(1) })
	Attribute("resolved_version", String, "Effective Go version after applying any versioned replacement.", func() { MinLength(1) })
	Attribute("floor", String, "Exact version the Architect prepares for the dependency update.", func() { MinLength(1) })
	Required("module", "resolved_version", "floor")
})

// DependencyFloorBlock lists the version changes the design requires.
var DependencyFloorBlock = Type("DependencyFloorBlock", func() {
	Description("Go selected dependencies below the minimum versions Highbay needs to evaluate this project's design.")
	Attribute("modules", ArrayOf(ModuleFloorBlock), "Incompatible dependencies and their update targets, in the compiler's check order.", func() { MinLength(1) })
	Required("modules")
})

// OutsideServiceDesignPackages describes service declarations that the
// inspection found outside the service design layout.
var OutsideServiceDesignPackages = Type("OutsideServiceDesignPackages", func() {
	Description("Service design package directories outside the service layout in the inspected Go module.")
	Attribute("count", Int, "Number of package directories the inspection found.", func() { Minimum(1) })
	Attribute("example_dir", String, "First directory in path order, relative to the Go module. A dot denotes the module root.", func() {
		MinLength(1)
	})
	Required("count", "example_dir")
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
	Attribute("outside_service_design_packages", OutsideServiceDesignPackages, "Observed service design packages outside the service layout, when a complete inspection finds any.")
	Attribute("dependency_floor_block", DependencyFloorBlock, "Selected versions that block design evaluation, when a committed Go module has them.")
	Attribute("branch", String, "Checked-out local branch, absent when the repository has no branch at the inspected commit.")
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
	Description("The owner can adopt a module during design, migrate it first with the request queued, or leave the tested commit’s reviewed service imports in place.")
	Enum("adopt_with_request", "migrate_first", "leave_as_is")
})

// RepositoryStartingPoint identifies the work and service the owner selected.
var RepositoryStartingPoint = Type("RepositoryStartingPoint", func() {
	Description("The observed repository commit and the service the owner chose when the module needs a serving entry point.")
	Attribute("commit", RepositoryCommit, "Commit shown in Discover when the owner requests design or a migration.")
	OneOf("service", "Adopt an existing process or add a new service.", func() {
		TypeName("AdoptionService")
		Attribute("existing", ExistingService)
		Attribute("new_service", NewService)
	})
	Required("commit")
})

// RepositoryScope includes the adoption decision for an accepted feature request.
var RepositoryScope = Type("RepositoryScope", func() {
	Description("The observed commit, the owner's adoption or service boundary decision, and the service choice for a module without a serving entry point.")
	Extend(RepositoryStartingPoint)
	Attribute("strategy", RepositoryStrategy, "For review_service_imports choose leave_as_is, or migrate_first when service_imports.migration is available. Omit after review of this commit. Without a review choose adopt_with_request or migrate_first outside Golden Path and omit for Golden Path.")
})

// BaselineFailureReason identifies an incomplete check's recorded cause so a
// project owner can recover without interpreting the command's diagnostic.
var BaselineFailureReason = Type("BaselineFailureReason", String, func() {
	Description("The operation reached its own time limit, the owner stopped it, Highbay could not confirm that its Go commands ended, the owner confirmed with confirm_check_stopped that those commands ended, it could not prepare dependencies, or it could not read required service import evidence.")
	Enum("time_limit", "stopped", "cleanup_failed", "cleanup_confirmed", "dependency_preparation", "service_imports_unreadable")
})

// BaselineVerdict is the outcome a finished baseline check reached before
// Highbay could confirm that its temporary files were removed.
var BaselineVerdict = Type("BaselineVerdict", String, func() {
	Description("The outcome the check's commands reached: its tests passed, some tests failed, or Highbay could not set the tests up.")
	Enum("passed", "tests_failed", "setup_failed")
})

// BaselineCheck reports what Highbay tested before beginning feature design.
var BaselineCheck = Type("BaselineCheck", func() {
	Description("An owner-requested check of the selected committed Go module. Highbay runs go test ./... with GOWORK=off inside that module.")
	Attribute("op_id", String, "Server-issued operation ID. Use it to open the check's recorded output.")
	Attribute("commit", RepositoryCommit, "Exact commit of the files used by the test runner.")
	Attribute("module_path", String, "Import path of the selected Go module at that commit.")
	Attribute("state", String, "Progress or outcome of the selected module's check. Only a running check can be stopped, with stop_repository_check, and not one the workspace's running_check marks unobserved or unsaved. stopping: the owner stopped it and Highbay is ending its commands. cleanup_pending: the check's commands ended with verdict, but Highbay has not yet confirmed that the check's temporary files were removed, so the verdict is not used; retry_check_cleanup confirms the removal and makes verdict the state. cleanup_unverified: Highbay can no longer confirm the removal, so the verdict is never used and only a fresh check (rerun_baseline_check) replaces it.", func() {
		Enum("running", "stopping", "passed", "tests_failed", "setup_failed", "interrupted", "cleanup_pending", "cleanup_unverified")
	})
	Attribute("verdict", BaselineVerdict, "The outcome a cleanup_pending or cleanup_unverified check reached. Present exactly in those two states.")
	Attribute("failure_reason", BaselineFailureReason, "A confirmed cause of an incomplete check. time_limit, stopped, cleanup_failed and cleanup_confirmed require interrupted; a stopped check starts again only with retry_repository_check, and a cleanup_confirmed check only with run_baseline_check, while a saved request on its checkout waits. The other causes require setup_failed, or a verdict of setup_failed. Absent for outcomes without a confirmed cause.")
	Attribute("message", String, "Original diagnostic or result from the operation, available beside its saved output. For a cleanup_pending or cleanup_unverified check, the verdict's own message.")
	Required("op_id", "commit", "module_path", "state")
})

// WorkspaceNextAction names the one next step Discover offers for the bound workspace.
var WorkspaceNextAction = Type("WorkspaceNextAction", String, func() {
	Description("The next workspace step from the repository inspection, saved checks and active check. restart_check: the owner stopped this commit's dependency check or baseline and only retry_repository_check starts it again. wait_for_repository_check: Highbay must settle a check before the owner can start a repository check or a new repair on the current checkout. retry_check_cleanup: the baseline is cleanup_pending; retry_check_cleanup confirms its files were removed, and rerun_baseline_check replaces it with a fresh check. rerun_baseline: the baseline is cleanup_unverified; only rerun_baseline_check replaces it with a fresh check. A saved request on the checkout waits in both and starts no check. send_request: no step of these checks remains, and the step of the request that owns this reading comes next: in Discover's reading during first use, sending a request; in a migration's recovery, the step the migration's state names.")
	Enum("write_request", "resolve_findings", "run_baseline", "wait_for_baseline", "fix_tests", "prepare_dependency_update",
		"check_design_dependencies", "checking_design_dependencies", "retry_design_dependencies", "restart_check", "confirm_check_stopped", "wait_for_repository_check",
		"retry_check_cleanup", "rerun_baseline", "prepare_service_imports", "checking_service_imports", "retry_service_imports", "review_service_imports", "send_request")
})

// ServiceImportCheckFailure explains why design cannot begin after a passing baseline.
var ServiceImportCheckFailure = Type("ServiceImportCheckFailure", func() {
	Description("Highbay could not check the services in the committed design. The passing test result remains valid.")
	Attribute("message", String, "What prevented the check and what the project owner can do before trying again.", func() { MinLength(1) })
	Required("message")
})

// ServiceImportGroup summarizes one rule and shows a concrete example from the tested commit.
var ServiceImportGroup = Type("ServiceImportGroup", func() {
	Description("Service source findings for one policy, with the first affected file and explanation.")
	Attribute("policy", String, "The service boundary rule these files break.")
	Attribute("count", Int, "Number of findings for this rule, including repeated imports.", func() { Minimum(1) })
	Attribute("file", String, "Module-relative path to the first affected source file.")
	Attribute("detail", String, "Explanation of the first finding, including the import when applicable.")
	Required("policy", "count", "file", "detail")
})

// MigrationAvailable states that a boundary migration can assign every finding.
var MigrationAvailable = Type("MigrationAvailable", func() {
	Description("Every finding is in a file that a service in the system design owns, so a migration can assign each repair to that service.")
})

// ServiceFilesWithoutOwner counts Go files that no service in the design owns.
var ServiceFilesWithoutOwner = Type("ServiceFilesWithoutOwner", func() {
	Description("Go files in service folders that no service in the system design owns. A boundary migration assigns each repair to a service, so it cannot move or remove these files. Move each file into a service the design declares, or delete it, commit, and run the baseline check again; Leave as is stays available.")
	Attribute("count", Int, "Number of Go files that no service owns.", func() { Minimum(1) })
	Attribute("file", String, "Module-relative path of the first such file in source order. The baseline check output lists every file.")
	Required("count", "file")
})

// ServiceImportReview describes existing dependencies the owner can leave in place or migrate.
var ServiceImportReview = Type("ServiceImportReview", func() {
	Description("Service source findings on the passing baseline commit. Read the baseline check output for every affected file and import.")
	Attribute("total", Int, "Total number of service source findings.", func() { Minimum(1) })
	Attribute("groups", ArrayOf(ServiceImportGroup), "Findings grouped by the rule they break.", func() { MinLength(1) })
	OneOf("migration", "Whether choosing migrate_first can assign every finding to a service. The server derives it from the exact findings.", func() {
		TypeName("BoundaryMigration")
		Attribute("available", MigrationAvailable)
		Attribute("unowned_files", ServiceFilesWithoutOwner)
	})
	Required("total", "groups", "migration")
})

// ServiceImportCategory names a family of service boundary rules the owner reviews together.
var ServiceImportCategory = Type("ServiceImportCategory", String, func() {
	Description("The family of service boundary rules a finding breaks. The server derives it from the rule each saved finding records, and the wording the owner reads comes from the same derivation.")
	Enum("other_service", "shared_package", "direct_pulse", "outside_service", "ignored_source", "client_files")
})

// ServiceImportRule names a reported rule and counts its distinct paths.
var ServiceImportRule = Type("ServiceImportRule", func() {
	Description("One service boundary rule reported by a baseline check, with its total affected files before path filtering.")
	Attribute("category", ServiceImportCategory, "The rule this check reported.")
	Attribute("policy", String, "The rule family in the owner's words.")
	Attribute("total", Int, "Number of distinct files with findings under this rule.", func() { Minimum(1) })
	Required("category", "policy", "total")
})

// ServiceImportPath identifies one checked file and every rule it broke.
var ServiceImportPath = Type("ServiceImportPath", func() {
	Description("A module-relative file named by service source findings, with each rule the check found in it.")
	Attribute("path", String, "The exact module-relative path to pass to get_service_import_file.")
	Attribute("categories", ArrayOf(ServiceImportCategory), "Distinct rule families reported for the file.", func() { MinLength(1) })
	Required("path", "categories")
})

// ServiceImportFilePage is one bounded page of the files a baseline check's findings name.
var ServiceImportFilePage = Type("ServiceImportFilePage", func() {
	Description("One page of distinct matching files named by the baseline check, in the order of their first finding. Open a file with get_service_import_file.")
	Attribute("op_id", String, "The baseline check whose findings name these files.")
	Attribute("commit", RepositoryCommit, "The commit that check tested.")
	Attribute("files", ArrayOf(ServiceImportPath), "Matching files on this page.", func() { MaxLength(15) })
	Attribute("rules", ArrayOf(ServiceImportRule), "Every rule reported by the check, with unfiltered counts.", func() { MinLength(1) })
	Attribute("offset", Int, "Number of matching files before this page.", func() { Minimum(0) })
	Attribute("total", Int, "Number of distinct files matching the applied query and rule across the check.", func() { Minimum(0) })
	Attribute("previous_cursor", String, "Cursor for the preceding page of the same check, search and rule.")
	Attribute("next_cursor", String, "Cursor for the following page of the same check, search and rule.")
	Required("op_id", "commit", "files", "rules", "offset", "total")
})

// RefusedImport names the import a service boundary rule refuses in a file.
var RefusedImport = Type("RefusedImport", func() {
	Description("The rule refuses one import of the file.")
	Attribute("imported", String, "The refused import path.")
	Required("imported")
})

// RefusedFile states that a service boundary rule refuses a whole file.
var RefusedFile = Type("RefusedFile", func() {
	Description("The rule refuses the file's location or layout, so no single line is at fault.")
})

// ServiceImportFinding is one saved finding in the file the owner opened.
var ServiceImportFinding = Type("ServiceImportFinding", func() {
	Description("One service source finding the baseline check recorded for this file.")
	Attribute("category", ServiceImportCategory, "The rule family the finding breaks.")
	Attribute("policy", String, "The rule family in the owner's words.")
	Attribute("message", String, "The explanation the check recorded, naming the package involved.")
	OneOf("refusal", "What in the file the rule refuses.", func() {
		TypeName("ServiceImportRefusal")
		Attribute("import", RefusedImport)
		Attribute("whole_file", RefusedFile)
	})
	Required("category", "policy", "message", "refusal")
})

// CheckedSource is a file's text at a checked commit with the lines its findings refuse.
var CheckedSource = Type("CheckedSource", func() {
	Description("The complete text of the file at the checked commit.")
	Attribute("text", String, "The file's text, byte for byte.")
	Attribute("refused_lines", ArrayOf(Int, func() { Minimum(1) }), "1-based physical lines that hold a refused import, ascending. Line directives in the file do not change them. Empty when every finding refuses the whole file.")
	Required("text", "refused_lines")
})

// SourceTextOmission says why a file's text is not returned.
var SourceTextOmission = Type("SourceTextOmission", String, func() {
	Description("Why Highbay returned the findings without the file's text.")
	Enum("non_text", "too_large")
})

// ServiceImportFile is one file a baseline check's findings name, as that check read it.
var ServiceImportFile = Type("ServiceImportFile", func() {
	Description("A file with service source findings, read from the commit the baseline check tested.")
	Attribute("op_id", String, "The baseline check whose findings name this file.")
	Attribute("commit", RepositoryCommit, "The commit that check tested and the text comes from.")
	Attribute("path", String, "Module-relative path of the file.")
	Attribute("findings", ArrayOf(ServiceImportFinding), "Every finding the check recorded for this file, in the order it found them.", func() { MinLength(1) })
	OneOf("content", "The file's text, or why it is not shown.", func() {
		TypeName("CheckedSourceContent")
		Attribute("source", CheckedSource)
		Attribute("omitted", SourceTextOmission)
	})
	Required("op_id", "commit", "path", "findings", "content")
})

// DependencyCheck reports the check that selects a committed Goa design's
// dependencies.
var DependencyCheck = Type("DependencyCheck", func() {
	Description("Highbay asks Go to select the dependencies of the committed module before design. On first use Go downloads the modules it needs, which can take a long time: the check runs until Go finishes or the owner stops it. Every saved request on this commit waits for it.")
	Attribute("op_id", String, "Server-issued operation ID. Pass it to stop_repository_check while the check is running, or to retry_repository_check once it is stopped. An interrupted check takes neither: a Start runs it again.", func() {
		Pattern("^[0-9a-f]{32}$")
	})
	Attribute("commit", RepositoryCommit, "Exact commit whose dependencies Go selects.")
	Attribute("state", String, "Running means the check has no saved result yet: Go is selecting dependencies and the owner can stop the check, unless the workspace's running_check marks it unobserved or unsaved. Stopping means Highbay is ending the commands after the owner's stop. A stopped check restarts only with retry_repository_check. Failed means the check could not advance design. Passed means Go selected this commit's dependencies, so no Start runs the check again: while the action is checking_design_dependencies, the next check is starting with them. Interrupted means a server stop ended the check a Start began before it saved a result, and none of its commands still runs: it is neither a failure nor the owner's stop, and the next Start runs it again before any check this commit still needs.", func() {
		Enum("running", "stopping", "stopped", "failed", "passed", "interrupted")
	})
	Attribute("message", String, "Why the check could not advance design, any dependency evidence it collected, and what the owner can do before retrying. Present exactly when the state is failed.", func() {
		MinLength(1)
	})
	Required("op_id", "commit", "state")
})

// UnconfirmedCheck identifies a repository check whose commands Highbay could
// not confirm ended, so the owner can check them before confirming.
var UnconfirmedCheck = Type("UnconfirmedCheck", func() {
	Description("A design dependency check, baseline check, or service boundary check whose commands and child programs may still be running. Other repository checks in this project wait for the owner to confirm through confirm_check_stopped.")
	Attribute("op_id", String, "Server-issued operation ID of the check. Pass it to confirm_check_stopped.", func() {
		Pattern("^[0-9a-f]{32}$")
	})
	Attribute("check", String, "Which check it was: dependencies selects Go modules, baseline runs the module's tests, and service_imports runs the committed design to check service boundaries.", func() {
		Enum("dependencies", "baseline", "service_imports")
	})
	Attribute("commit", RepositoryCommit, "Exact commit the check read.")
	Attribute("module_path", String, "Import path of the Go module the check read.")
	Attribute("started_at", String, "When Highbay started the check.", func() {
		Format(FormatDateTime)
	})
	Attribute("accepts_requests", Boolean, "Whether start_repository_brief saves a new request on the checked-out commit now, to take its turn once the owner confirms. False when the checkout's own setup refuses a new request, or asks the owner to review service imports first, which saving a request never answers.")
	Required("op_id", "check", "commit", "module_path", "started_at", "accepts_requests")
})

// EarlierRepositoryCheck names the check that holds the slot another checkout
// needs to start a check or repair.
var EarlierRepositoryCheck = Type("EarlierRepositoryCheck", func() {
	Description("Highbay must settle this repository check before starting a check or repair on the selected checkout. Its commands may still run, or its outcome or follow-up may still be pending. A check whose result Highbay could not save is an unsaved_check instead.")
	Attribute("check", String, "Which check holds the slot: dependencies selects Go modules, baseline runs the module's tests, and service_imports checks the committed design's service boundaries after its tests pass.", func() {
		Enum("dependencies", "baseline", "service_imports")
	})
	Attribute("commit", RepositoryCommit, "Exact commit read by the earlier check.")
	Attribute("module_path", String, "Go module read by the earlier check.")
	Required("check", "commit", "module_path")
})

// UnsavedEarlierRepositoryCheck names the check that holds the slot another
// checkout needs while Highbay retries saving that check's result.
var UnsavedEarlierRepositoryCheck = Type("UnsavedEarlierRepositoryCheck", func() {
	Description("Highbay could not save the result of the repository check that holds the slot, and keeps trying until a save succeeds; the check does not run again. Read with the saved checks this wait reports, so a later save changes the workspace version. It says nothing about what the selected checkout can do once the result is saved.")
	Attribute("check", String, "Which check's result is unsaved: dependencies selects Go modules, and baseline runs the module's tests.", func() {
		Enum("dependencies", "baseline")
	})
	Attribute("commit", RepositoryCommit, "Exact commit read by the earlier check.")
	Attribute("module_path", String, "Go module read by the earlier check.")
	Attribute("reason", RepositoryCheckSaveFailure, "Why the latest save failed.")
	Required("check", "commit", "module_path", "reason")
})

// ReadingSavedRepositoryCheck reports that Highbay is still reconciling its
// saved check on startup and has not established the blocking check's identity.
var ReadingSavedRepositoryCheck = Type("ReadingSavedRepositoryCheck", func() {
	Description("Highbay reads and reconciles its saved repository check before it starts a check or repair.")
})

// RepositoryCheckWait explains which checkout step must wait and whether the
// owner can save a request while Highbay settles the active check.
var RepositoryCheckWait = Type("RepositoryCheckWait", func() {
	Description("The selected checkout offers a check or a new repair once Highbay settles the active repository check. Saved outcomes remain readable.")
	OneOf("reason", "What Highbay must settle before the current checkout can start another check or a new repair.", func() {
		TypeName("RepositoryCheckWaitReason")
		Attribute("earlier_check", EarlierRepositoryCheck)
		Attribute("unsaved_check", UnsavedEarlierRepositoryCheck)
		Attribute("reading_saved_check", ReadingSavedRepositoryCheck)
	})
	Attribute("blocked_step", String, "The selected checkout's step whose operation must wait. Rerun_baseline waits for the slot, while the owner can still retry cleanup of a recoverable baseline. Existing check evidence stays readable.", func() {
		Enum("run_baseline", "restart_check", "fix_tests", "prepare_dependency_update", "rerun_baseline")
	})
	Attribute("accepts_requests", Boolean, "Whether start_repository_brief saves a new request on the checked-out commit now, while the step waits. False when blocked_step itself refuses a new request, as prepare_dependency_update does, or while an earlier baseline's tests run.")
	Required("reason", "blocked_step", "accepts_requests")
})

// WorkspaceAdoption supplies Discover with repository facts and the next available action.
var WorkspaceAdoption = Type("WorkspaceAdoption", func() {
	Description("The repository inspection and check evidence of the current checkout: the project's setup during first use, until a change lands, " +
		"and afterwards the checks of a migration the first merge left pending (RepositoryMigration.recovery).")
	Attribute("repository", RepositoryInspection, "Facts about the currently bound workspace.")
	Attribute("baseline", BaselineCheck, "Latest baseline attempt, which can describe an earlier commit.")
	Attribute("running_check", RunningRepositoryCheck, "What Highbay observes of the running baseline or design dependency check, named by its operation ID. Present when that check is shown as running, including while an earlier helper still holds it or while Highbay retries saving its result, and when the owner stopped it while Highbay retries saving its result.")
	Attribute("previous_baseline", BaselineCheck, "Earlier failed baseline on the same commit when the owner starts a fresh check. Its operation ID still opens the original logs and test source.")
	Attribute("dependency_check", DependencyCheck, "The design dependency check of the inspected commit. Present when its action is checking_design_dependencies or retry_design_dependencies, when a stopped dependency check needs restart_check, including while its restart must wait, whenever the check is interrupted, and while the owner reviews service imports once it passed.")
	Attribute("import_check_failure", ServiceImportCheckFailure, "Why the service check stopped. Present when the next action is retry_service_imports.")
	Attribute("service_imports", ServiceImportReview, "Existing service source findings on this commit. When the next action is review_service_imports, choose whether to migrate or leave them in place before design.")
	Attribute("unconfirmed_check", UnconfirmedCheck, "The check whose commands Highbay could not confirm ended, which can name an earlier commit. Present exactly when the next action is confirm_check_stopped, whatever commit is checked out.")
	Attribute("repository_check_wait", RepositoryCheckWait, "Why Highbay is waiting before it can start a check or repair for this checkout. Present exactly when the next action is wait_for_repository_check.")
	Attribute("next_action", WorkspaceNextAction, "The one next step for this workspace, derived by the server from the inspection and repository checks.")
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

// StartRequest names the wait for the person's Start on a saved request no
// Start covers yet: one the Architect began from a coding session, one the
// person only saved, or one whose plan the Architect already recorded.
var StartRequest = Type("StartRequest", func() {
	Description("Draft nothing for this saved request yet: design waits for the person's Start designing in " +
		"Highbay, and Highbay then tells the Architect on the same change_id. A Plan change only asks for the " +
		"request's scope and outcomes (plan_request); it does not end this wait.")
})

// RequestPlan is the person's plan for a saved request: the Architect records
// the request's scope and outcomes on the planned commit, and design waits
// for the person's Start.
var RequestPlan = Type("RequestPlan", func() {
	Description("The person let the Architect plan this request without starting design. Read the submitted words " +
		"and files, then record the scope and outcomes for this commit with record_brief_outcomes. Design waits for " +
		"the person's Start.")
	Attribute("commit", RepositoryCommit, "The commit the person planned the request on. record_brief_outcomes "+
		"records the scope and outcomes for it.")
	Required("commit")
})

// BriefWorkspaceAction carries a workspace step into a brief result unchanged.
var BriefWorkspaceAction = Type("BriefWorkspaceAction", func() {
	Description("The workspace next step, reported on a brief whose own commit and service checks pass but whose workspace step is not finished. The value is a WorkspaceNextAction, never a brief-only step.")
	Attribute("action", WorkspaceNextAction, "The workspace next step from the brief's adoption.")
	Required("action")
})

// BriefCommitChecks reports the first-use checks of a request's own commit,
// which drafting waits for while the Architect records and clarifies the
// scope and outcomes.
var BriefCommitChecks = Type("BriefCommitChecks", func() {
	Description("Highbay's first-use checks of the submitted request's own commit. Drafting waits until they pass; meanwhile the Architect records the scope and outcomes and answers corrections.")
	Attribute("commit", RepositoryCommit, "The request's commit these checks test.")
	OneOf("state", "Where the checks of this commit stand.", func() {
		TypeName("BriefCommitCheckState")
		Attribute("running", RunningChecks, "Highbay is running a check of this commit.")
		Attribute("tests_failed", FailedBaseline, "The existing tests failed on this commit. The person chooses how to fix them in Discover; drafting waits until a baseline passes.")
	})
	Required("commit", "state")
})

// RunningChecks is the state of a request's commit while Highbay checks it.
var RunningChecks = Type("RunningChecks", func() {
	Description("Highbay is running a first-use check of the request's commit. It notifies the Architect when drafting can start.")
})

// FailedBaseline is the failed baseline check a request's drafting waits on.
var FailedBaseline = Type("FailedBaseline", func() {
	Description("The baseline check whose tests failed on the request's commit. The person decides how to fix the tests; the Architect can read the check's output meanwhile.")
	Attribute("op_id", String, "Operation ID of the failed baseline. Pass it to read_check_output to read the test output.", func() {
		Pattern("^[0-9a-f]{32}$")
	})
	Attribute("failures", ArrayOf(BaselineTestFailure), "The first named failures, in the order Go reported them. Empty when Go named no failed test, for example when a package did not build.", func() {
		MaxLength(10)
	})
	Attribute("failure_count", Int, "How many named failures the check recorded, including any not listed in failures.", func() {
		Minimum(0)
	})
	Attribute("capture", String, "Whether the check recorded every named failure, only some, or none. A partial or unavailable record never means fewer tests failed.", func() {
		Enum("complete", "partial", "unavailable")
	})
	Required("op_id", "failures", "failure_count", "capture")
})

// OutcomesRecheck asks the Architect to record a request's scope and outcomes
// again on the request's current commit.
var OutcomesRecheck = Type("OutcomesRecheck", func() {
	Description("The saved scope and outcomes were recorded on another commit, or without one. Read the request at this commit and record the scope and outcomes again with record_brief_outcomes; the same words confirm them. Design waits until then.")
	Attribute("commit", RepositoryCommit, "The request's current commit, which the outcomes must be recorded on.")
	Required("commit")
})

// ReadyToDraft is the ordinary next action for a brief in an established project.
var ReadyToDraft = Type("ReadyToDraft", func() {
	Description("The project is already ready for design work. The Architect can draft the first proposal for this brief.")
})

// BriefNextActionOutcome states who acts next for one brief and the exact step they take.
var BriefNextActionOutcome = Type("BriefNextActionOutcome", func() {
	Description("Who acts next on a saved brief and the exact step. The server derives both fields together. The Architect uses this result when starting a change, reading a brief or saving outcomes.")
	Attribute("actor", String, "The person, the Architect, or Highbay when the server is still finishing a check.", func() {
		Enum("person", "architect", "highbay")
	})
	OneOf("action", "The one available step, derived from the brief's saved inputs, scope and current repository checks.", func() {
		TypeName("BriefNextAction")
		Attribute("restart_for_current_commit", RestartForCurrentCommit)
		Attribute("choose_service", ChooseService)
		Attribute("continue_design", ContinueDesign)
		Attribute("ready_to_draft", ReadyToDraft)
		Attribute("initialize_project", InitializeProject)
		Attribute("start_request", StartRequest)
		Attribute("plan_request", RequestPlan, "Record the scope and outcomes for the commit the person planned this request on. Design waits for the person's Start.")
		Attribute("workspace", BriefWorkspaceAction)
		Attribute("record_outcomes", BriefCommitChecks, "Read the submitted words and files and record the scope and outcomes on this commit while drafting waits for its checks.")
		Attribute("wait_for_checks", BriefCommitChecks, "The scope and outcomes are saved. Drafting waits for this commit's checks; Highbay notifies the Architect when drafting can start.")
		Attribute("recheck_outcomes", OutcomesRecheck, "Record the scope and outcomes again on the request's current commit before design continues.")
		Attribute("address_correction", BriefCorrection, "Address the saved correction before continuing with the proposal.")
		Attribute("clarify_correction", BriefCorrection, "The person needs to clarify or withdraw the saved correction before the first proposal.")
	})
	Required("actor", "action")
})

// adoptionMethods declares the project owner's Discover operations.
func adoptionMethods() {
	Method("run_baseline_check", func() {
		Description("Start or rejoin a baseline check for the selected module and observed commit. The server runs the committed module’s Go tests and reads any committed service inventory without evaluating the design. Read the workspace for progress and the outcome, even after disconnecting.")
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
	Method("rerun_baseline_check", func() {
		Description("Rerun the project owner's displayed baseline against the same committed Go module: a test failure, or a cleanup_pending or cleanup_unverified check whose verdict Highbay cannot use yet. An accepted action starts a new server-owned operation. A rerun of a test failure keeps the previous check's output and source; a rerun of a cleanup_pending or cleanup_unverified check replaces it and keeps the earlier previous baseline. Read get_workspace for progress and the new result.")
		Payload(func() {
			Attribute("op_id", String, "Operation ID of the current failed, cleanup_pending or cleanup_unverified baseline displayed in Discover.", func() {
				Pattern("^[0-9a-f]{32}$")
			})
			Required("op_id")
		})
		Result(BaselineCheck)
		Error("conflict", ErrorResult, "The displayed baseline no longer matches the selected commit or another repository operation is running.")
		Error("unprocessable", ErrorResult, "The displayed baseline does not report a test failure or a verdict waiting for cleanup that can be rerun.")
		Error("not_implemented", ErrorResult, "The project server has no configured check runner.")
		Error("unavailable", ErrorResult, "The project server is shutting down.")
		HTTP(func() {
			POST("/workspace/adoption/baseline/rerun")
			Response(StatusAccepted)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("not_implemented", StatusNotImplemented)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("retry_check_cleanup", func() {
		Description("Retry removing the temporary files of the project owner's displayed cleanup_pending baseline, whose commands already ended. When Highbay confirms the removal, the check's verdict becomes its state and requests waiting for it continue. Read get_workspace for the next action.")
		Payload(func() {
			Attribute("op_id", String, "Operation ID of the cleanup_pending baseline displayed in Discover.", func() {
				Pattern("^[0-9a-f]{32}$")
			})
			Required("op_id")
		})
		Result(BaselineCheck)
		Error("conflict", ErrorResult, "No cleanup_pending baseline of the selected commit has this operation ID, or another process holds the check's files. Read get_workspace for the current step.")
		Error("unprocessable", ErrorResult, "Highbay still cannot remove the check's temporary files. The message states why; the verdict stays saved and the retry can be repeated.")
		Error("unavailable", ErrorResult, "The project server is shutting down.")
		HTTP(func() {
			POST("/workspace/adoption/checks/{op_id}/retry-cleanup")
			Response(StatusOK)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("confirm_check_stopped", func() {
		Description("Record the project owner's confirmation that the commands of an earlier repository or Tester check ended. Discover names the repository check, and Project or Build names the Tester check. Highbay removes that operation's temporary files and keeps saved requests. A service boundary check retains its passing baseline and offers a separate retry. After a Tester report check, the Tester can submit a fresh report once Highbay releases its working copy. After a preparation of the required tests on the current target and attempt, Highbay gives the Tester its assignment again, and its next read prepares the tests; while that build is paused the confirmation is refused. A preparation for an earlier target, attempt or build only releases the copy. tester_check_recovery.confirmation says which applies. Read get_workspace for the next action.")
		Payload(func() {
			Attribute("op_id", String, "Operation ID of the unconfirmed repository check or Tester check in get_workspace.", func() {
				Pattern("^[0-9a-f]{32}$")
			})
			Required("op_id")
		})
		Error("conflict", ErrorResult, "No check with this operation ID waits for confirmation, a check helper still holds its files, the restarted server has not read the saved check yet, or the build whose tests were being prepared is paused. Nothing changed. Read get_workspace for the current step.")
		Error("unprocessable", ErrorResult, "The project folder no longer matches the folder this server opened.")
		Error("unavailable", ErrorResult, "The project server is shutting down.")
		HTTP(func() {
			POST("/workspace/adoption/checks/{op_id}/confirm-stopped")
			Response(StatusNoContent)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("stop_repository_check", func() {
		Description("Stop the repository check Discover shows as running: the design dependency check or the baseline check, named by its operation ID. Highbay saves that the owner stopped the check on its commit, then ends its commands; every saved request stays saved. Neither a restart nor a saved request starts that check again: only retry_repository_check does. Read get_workspace for the stopping and stopped states.")
		Payload(func() {
			Attribute("op_id", String, "Operation ID of the dependency_check or baseline whose state is running.", func() {
				Pattern("^[0-9a-f]{32}$")
			})
			Required("op_id")
		})
		Error("conflict", ErrorResult, "No running check has this operation ID: it finished, is already stopping, or a different check runs now. Also returned for a running check this server cannot stop: one that started before this server started, or one whose result Highbay is retrying to save.")
		Error("unavailable", ErrorResult, "The project server is shutting down.")
		HTTP(func() {
			POST("/workspace/adoption/checks/{op_id}/stop")
			Response(StatusNoContent)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("retry_repository_check", func() {
		Description("Start again the check the owner stopped on the checked-out commit, named by the stopped check's operation ID: the design dependency check or the baseline check. Highbay starts a new check with a new operation ID under the same conditions as the first one; requests saved on the commit then take their turn. Read get_workspace for progress.")
		Payload(func() {
			Attribute("op_id", String, "Operation ID of the stopped dependency_check, or of the baseline whose failure_reason is stopped.", func() {
				Pattern("^[0-9a-f]{32}$")
			})
			Required("op_id")
		})
		Error("conflict", ErrorResult, "The checked-out commit has no stopped check with this operation ID, or another repository check holds the project's check slot.")
		Error("unprocessable", ErrorResult, "The repository no longer meets the conditions for this check. The message states what to resolve.")
		Error("not_implemented", ErrorResult, "The project server has no configured check runner.")
		Error("unavailable", ErrorResult, "The project server is shutting down.")
		HTTP(func() {
			POST("/workspace/adoption/checks/{op_id}/retry")
			Response(StatusNoContent)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("not_implemented", StatusNotImplemented)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	baselineTestFailureMethods()
	repositoryFindingFileMethods()
	Method("list_service_import_files", func() {
		Description("List one page of distinct matching files named by the current passing baseline check, with all the check's rule counts. The project owner opens a file with get_service_import_file.")
		Payload(func() {
			Attribute("op_id", String, "The baseline check the owner is reviewing, from the workspace's adoption baseline.")
			Attribute("commit", RepositoryCommit, "The commit that check tested.")
			Attribute("query", String, "Case-insensitive substring of a path or its printable label. Omit to list all paths in the selected rule or check.", func() { MaxLength(512) })
			Attribute("category", ServiceImportCategory, "The rule to search. Omit to search all rules.")
			Attribute("cursor", String, "Cursor for an adjacent page of the same check, search and rule. Omit for the first page.", func() { MaxLength(512) })
			Required("op_id", "commit")
		})
		Result(ServiceImportFilePage)
		Error("not_found", ErrorResult, "The workspace has no passing baseline check with service source findings.")
		Error("conflict", ErrorResult, "A different baseline check replaced the one under review. Open the current review again.")
		Error("unprocessable", ErrorResult, "The cursor is invalid, belongs to another check, search or rule, or is past the end.")
		Error("unavailable", ErrorResult, "The check's saved findings could not be read.")
		HTTP(func() {
			GET("/workspace/adoption/service-imports/files")
			Param("op_id")
			Param("commit")
			Param("query")
			Param("category")
			Param("cursor")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("get_service_import_file", func() {
		Description("Open one file named by the current baseline check's service source findings. Highbay reads it from the commit that check tested and returns its findings with the text when it fits the inline limit.")
		Payload(func() {
			Attribute("op_id", String, "The baseline check the owner is reviewing, from the workspace's adoption baseline.")
			Attribute("commit", RepositoryCommit, "The commit that check tested.")
			Attribute("path", String, "Exact module-relative path from list_service_import_files.", func() {
				MinLength(1)
				MaxLength(4096)
			})
			Required("op_id", "commit", "path")
		})
		Result(ServiceImportFile)
		Error("not_found", ErrorResult, "The workspace has no passing baseline check with service source findings, or none of its findings names this path.")
		Error("conflict", ErrorResult, "A different baseline check replaced the one under review. Open the current review again.")
		Error("unprocessable", ErrorResult, "The path is not a valid module-relative file path.")
		Error("unavailable", ErrorResult, "The file could not be read from the checked commit.")
		HTTP(func() {
			GET("/workspace/adoption/service-imports/file")
			Param("op_id")
			Param("commit")
			Param("path")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
}
