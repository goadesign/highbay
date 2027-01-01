// This file declares first-use baseline repair and its isolated worker tools.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// TestRepairID identifies one owner's attempt to fix a failing baseline.
var TestRepairID = Type("TestRepairID", String, func() {
	Description("Server-issued identifier for one baseline test repair.")
	Pattern("^[0-9a-f]{32}$")
})

// TestRepairState reports progress through one isolated repair.
var TestRepairState = Type("TestRepairState", String, func() {
	Description("The repair is preparing its working copy, waiting for worker edits, checking, ready for approval, interrupted, merging, or settled.")
	Enum("preparing", "working", "checking", "ready_for_approval", "interrupted", "merging", "merged", "discarding", "discarded", "setup_failed")
})

// RepairWorkerAction identifies what the owner can do to start the same worker again.
var RepairWorkerAction = Type("RepairWorkerAction", String, func() {
	Description("Resume an interrupted or ended repository worker, retry failed preparation, or wait when neither action is available.")
	Enum("none", "resume", "retry")
})

// RepairFileChange describes the path an owner can inspect in the candidate diff.
var RepairFileChange = Type("RepairFileChange", func() {
	Description("A changed path in the selected module, relative to its root at the starting commit.")
	Attribute("path", String, "Module-relative path of the changed file.", func() { MinLength(1) })
	Attribute("change", String, "How this path differs from the starting commit.", func() {
		Enum("added", "modified", "deleted")
	})
	Attribute("category", String, "Whether the changed path is production, a Go test or fixture, or a dependency manifest.", func() {
		Enum("production", "test", "manifest")
	})
	Required("path", "change", "category")
})

// RepairCheckStatus tells the worker whether the repository check completed.
var RepairCheckStatus = Type("RepairCheckStatus", func() {
	Description("State and output identity for one test run against a fixed repair candidate.")
	Attribute("op_id", String, "Identifier to pass to read_check_output.", func() { Pattern("^[0-9a-f]{32}$") })
	Attribute("state", String, "Result of the check or the reason it could not produce a complete verdict.", func() {
		Enum("running", "passed", "failed", "build_failed", "setup_failed", "interrupted")
	})
	Attribute("message", String, "Brief outcome or recovery instruction, when the check has stopped.", func() { MaxLength(2000) })
	Required("op_id", "state")
})

// TestPackageFailure identifies a package that failed when its test binary ran.
var TestPackageFailure = Type("TestPackageFailure", func() {
	Description("A package whose test binary ran and failed, and the failing tests, examples, or subtests reported by Go.")
	Attribute("package", String, "Import path named in the Go test result.", func() { MinLength(1) })
	Attribute("failed_tests", ArrayOf(String), "Failing test names. Empty when Go reports only a package failure.")
	Required("package", "failed_tests")
})

// RepairCheck exposes the package-level evidence the owner sees before approval.
var RepairCheck = Type("RepairCheck", func() {
	Description("A repair check with the failing tests and packages reported by Go.")
	Extend(RepairCheckStatus)
	Attribute("failed_packages", ArrayOf(TestPackageFailure), "Packages that ran and failed.")
	Attribute("build_failed_packages", ArrayOf(String), "Test packages that could not build against the checked source.")
	Required("failed_packages", "build_failed_packages")
})

// RepairExampleLocation identifies the declaration whose examples Goa rejected.
var RepairExampleLocation = Type("RepairExampleLocation", func() {
	Description("The owning declaration of one or more example validation errors reported by Goa.")
	Attribute("declaration", String, "Name Goa reported for the declaration.", func() { MinLength(1) })
	Attribute("file", String, "Module-relative Go file containing the declaration.", func() { MinLength(1) })
	Attribute("line", Int, "Line of the declaration.", func() { Minimum(1) })
	Attribute("error_count", Int, "Number of reported example validation errors at this declaration.", func() { Minimum(1) })
	Required("declaration", "file", "line", "error_count")
})

// RepairDesignCheck reports whether the committed design evaluates after an update.
var RepairDesignCheck = Type("RepairDesignCheck", func() {
	Description("Result of evaluating the committed design with the updated dependencies.")
	Attribute("state", String, "Whether the committed design passed evaluation.", func() { Enum("passed", "failed") })
	Attribute("message", String, "Design check outcome for the project owner.")
	Attribute("example_locations", ArrayOf(RepairExampleLocation), "Declarations where Goa rejected authored examples.")
	Required("state", "message", "example_locations")
})

// RepairCandidate binds the reviewed diff and both test results to one commit.
var RepairCandidate = Type("RepairCandidate", func() {
	Description("One exact candidate commit, its changes, and the test evidence Highbay has collected for it.")
	Attribute("commit", RepositoryCommit, "Candidate commit the owner approves after reading the diff.")
	Attribute("changed_files", ArrayOf(RepairFileChange), "All changed paths, including added or removed tests, fixtures, and manifests.")
	Attribute("candidate_check", RepairCheck, "Go test results using the candidate's own tests.")
	Attribute("original_test_proof", RepairCheck, "Results using the starting commit's original tests and fixtures. Absent until candidate tests pass. Shares candidate_check.op_id when one execution supplied both results.")
	Attribute("design_check", RepairDesignCheck, "Evaluation of the committed design for a dependency update, once checked.")
	Required("commit", "changed_files", "candidate_check")
})

// RepairApprovalAvailable means the exact checked commit is ready to approve.
var RepairApprovalAvailable = Type("RepairApprovalAvailable", func() {
	Description("Highbay can apply this candidate to the original local branch if the owner approves it now.")
})

// RepairApprovalUnavailable explains why a stored repair cannot be approved now.
var RepairApprovalUnavailable = Type("RepairApprovalUnavailable", func() {
	Description("The current checkout or repair evidence prevents approval.")
	Attribute("reason", String, "What the owner can do before approving or starting a different repair.")
	Required("reason")
})

// RepairStartingPoint carries the starting evidence owned by an isolated repair.
var RepairStartingPoint = Type("RepairStartingPoint", func() {
	Description("The observed problem the server binds to an isolated repair of the current commit.")
	OneOf("reason", "The starting evidence the server observed for the repair.", func() {
		TypeName("RepairReason")
		Attribute("failed_baseline", BaselineCheck, "Failed baseline whose original tests the repair must check.")
		Attribute("dependency_floor", DependencyFloorBlock, "Resolved dependencies that the repair must raise before Highbay can evaluate the design.")
	})
	Required("reason")
})

// TestRepair is the owner's saved repair and its current ability to land.
var TestRepair = Type("TestRepair", func() {
	Description("One isolated attempt to fix failed baseline tests or dependencies that block the selected module's design.")
	Extend(RepairStartingPoint)
	Attribute("repair_id", TestRepairID, "Identifier for reading the diff, approving, or discarding this repair.")
	Attribute("reopened_from", String, "The discard this active repair was reopened from, present only for a reopened repair.", discardedRepairRetentionID)
	Attribute("base_commit", RepositoryCommit, "Starting commit on which Highbay observed the repair reason.")
	Attribute("target_branch", String, "Local branch checked out when the owner started the repair.")
	Attribute("state", TestRepairState, "Progress of the isolated repair.")
	Attribute("worker_action", RepairWorkerAction, "Action available now for this repair using Start test repair with its starting commit.")
	Attribute("message", String, "Detail for the owner: why Highbay cannot continue, where a discard left files, or which working copy or branch Highbay kept after the merge and why.")
	Attribute("candidate", RepairCandidate, "The latest candidate and its test evidence, once checked.")
	Attribute("running_check", RepositoryCheckObservation, "Live progress of the candidate check or a separate original test execution, identified by its operation ID. Present while this server runs that check.")
	Attribute("diff_available", Boolean, "Whether the candidate check has saved the complete diff for the owner to read. The check can still be running.")
	OneOf("approval", "Whether the owner can approve the checked candidate now.", func() {
		TypeName("RepairApproval")
		Attribute("available", RepairApprovalAvailable)
		Attribute("unavailable", RepairApprovalUnavailable)
	})
	Required("repair_id", "base_commit", "target_branch", "state", "worker_action", "approval", "diff_available")
})

// RepairDiffPage contains one page of the exact candidate diff being reviewed.
var RepairDiffPage = Type("RepairDiffPage", func() {
	Description("One bounded page of the changes a repair or cleanup check saved between its starting and candidate commits.")
	Attribute("candidate_commit", RepositoryCommit, "Candidate these diff bytes describe.")
	Attribute("check_op_id", String, "Operation that saved these diff bytes. A new check of the same commit has a different operation ID.", func() { Pattern("^[0-9a-f]{32}$") })
	Attribute("module_directory", String, "Folder of the checked Go module relative to the repository root, named exactly as Git names it. A dot names the root. The diff names files relative to the repository root; the review's file lists and file reads name them relative to this folder.", func() { MinLength(1) })
	Attribute("text", String, "Page of the saved diff as UTF-8 text. Each file starts with its own diff --git heading with repository-relative paths, quoted outside printable ASCII. Invalid UTF-8 reads as U+FFFD.")
	Attribute("next_cursor", String, "Cursor for the next page of this exact saved rendering of the checked diff.")
	Required("candidate_commit", "check_op_id", "module_directory", "text")
})

// RepairFileKind identifies the leaf at a changed path on one side of a repair.
var RepairFileKind = Type("RepairFileKind", String, func() {
	Description("Kind of leaf at this path in one committed version, including absence.")
	Enum("absent", "regular", "executable", "symlink", "submodule")
})

// RepairDiffOmission says why a comparison contains metadata only.
var RepairDiffOmission = Type("RepairDiffOmission", String, func() {
	Description("Why there are no inline text hunks for the selected file.")
	Enum("metadata_only", "non_text", "too_large", "timed_out")
})

// RepairFileComparison describes one listed file in two immutable revisions.
var RepairFileComparison = Type("RepairFileComparison", func() {
	Description("The change to one checked repair file between its starting and candidate commits.")
	Extend(RepairFileChange)
	Attribute("repair_id", TestRepairID, "The repair whose file was requested.")
	Attribute("base_commit", RepositoryCommit, "The starting revision of this repair.")
	Attribute("candidate_commit", RepositoryCommit, "The reviewed revision of this repair.")
	Attribute("before_kind", RepairFileKind, "The leaf at this path in the starting revision.")
	Attribute("after_kind", RepairFileKind, "The leaf at this path in the reviewed revision.")
	OneOf("content", "Inline text hunks or the reason the comparison contains only metadata.", func() {
		TypeName("RepairFileContent")
		Attribute("patch", String, "Complete unified text hunks for this file within the inline byte limit.")
		Attribute("omitted", RepairDiffOmission, "Reason Highbay returned the file metadata without text hunks.")
	})
	Required("repair_id", "base_commit", "candidate_commit", "before_kind", "after_kind", "content")
})

// TestRepairProgress gives the repair worker bounded check status and output IDs.
var TestRepairProgress = Type("TestRepairProgress", func() {
	Description("The durable state of this worker's repair and the latest checks it can read.")
	Attribute("state", TestRepairState, "Progress of this worker's repair.")
	Attribute("candidate_commit", RepositoryCommit, "Commit the latest check tested, if any.")
	Attribute("candidate_check", RepairCheckStatus, "Status of the candidate's test run.")
	Attribute("original_test_proof", RepairCheckStatus, "Status of the original tests against the candidate. Shares the candidate check output ID when one execution supplied both results.")
	Required("state")
})

// TestRepairAssignment tells this worker which copy and starting evidence it owns.
var TestRepairAssignment = Type("TestRepairAssignment", func() {
	Description("The isolated working copy, starting evidence, and check progress of the repair assigned to this worker.")
	Extend(RepairStartingPoint)
	Attribute("folder", String, "Absolute module folder of this repair's isolated worktree.")
	Attribute("branch", String, "Local repair branch where the worker commits its changes.")
	Attribute("progress", TestRepairProgress, "The latest check status for this worker.")
	Attribute("design_output", String, "The compiler's output for the latest candidate when the design check failed.")
	Required("folder", "branch", "progress")
})

// testRepairMethods declares the owner's explicit transitions and the worker's
// access to its own attempt.
func testRepairMethods() {
	Method("start_test_repair", func() {
		Description("Start an isolated repair for failed baseline tests or incompatible dependencies. Highbay observes the reason at the selected commit and prepares a separate copy.")
		Payload(func() {
			Attribute("commit", RepositoryCommit, "Current commit shown with the failed baseline or design update offer.")
			Required("commit")
		})
		Result(TestRepair)
		Error("conflict", ErrorResult, "The repository changed or an attempt is already active.")
		Error("unprocessable", ErrorResult, "The selected commit has no failed baseline or supported design update to repair.")
		Error("unavailable", ErrorResult, "The server cannot start a repair while shutting down.")
		Error("not_implemented", ErrorResult, "The server lacks a check runner.")
		HTTP(func() {
			POST("/workspace/adoption/repairs")
			Response(StatusAccepted)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
			Response("not_implemented", StatusNotImplemented)
		})
	})
	Method("approve_test_repair", func() {
		Description("Apply the exact inspected candidate to the original clean local branch. Highbay fast-forwards only from the saved starting commit, then records the candidate's passing baseline.")
		Payload(func() {
			Attribute("repair_id", TestRepairID, "The repair whose candidate the owner reviewed.")
			Attribute("candidate_commit", RepositoryCommit, "Exact checked commit reviewed with its diff and test evidence.")
			Attribute("check_op_id", String, "Exact candidate check the owner reviewed.", func() { Pattern("^[0-9a-f]{32}$") })
			Required("repair_id", "candidate_commit", "check_op_id")
		})
		Result(TestRepair)
		Error("not_found", ErrorResult, "The requested repair does not exist.")
		Error("conflict", ErrorResult, "The checked candidate or starting branch changed, or Git settings prevent applying the checked commit.")
		Error("unprocessable", ErrorResult, "The repair does not have complete passing candidate evidence or the project's worktree is dirty.")
		Error("unavailable", ErrorResult, "The complete diff is unavailable or the project server is stopping.")
		HTTP(func() {
			POST("/workspace/adoption/repairs/{repair_id}/approve")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("recover_repository_diff", func() {
		Description("Recreate the complete patch for the exact settled repair or cleanup review from its recorded Git commits when its saved patch is unavailable. The owner reopens the diff to read it. An available patch is kept. The check, test results and Story verification are unchanged.")
		Payload(func() {
			OneOf("review", "The owner's repair or cleanup whose checked changes need a readable patch.", func() {
				TypeName("RepositoryReview")
				Attribute("repair", TestRepairID, "The repair attempt whose checked commit the owner selected.")
				Attribute("cleanup", LegacyCleanupID, "The cleanup attempt whose checked deletions the owner selected.")
			})
			Attribute("candidate_commit", RepositoryCommit, "Exact commit displayed in the selected review.")
			Attribute("check_op_id", String, "Exact repository check displayed in the selected review.", func() { Pattern("^[0-9a-f]{32}$") })
			Required("review", "candidate_commit", "check_op_id")
		})
		Error("not_found", ErrorResult, "The selected repair or cleanup no longer has a candidate to review.")
		Error("conflict", ErrorResult, "The candidate or check changed or its evidence is still in use. Open the current review.")
		Error("unprocessable", ErrorResult, "The checked changes are inconsistent or their complete patch exceeds the evidence budget.")
		Error("unavailable", ErrorResult, "The server is stopping or cannot read the recorded commits or save the patch.")
		HTTP(func() {
			POST("/workspace/adoption/review-diff/recover")
			Response(StatusNoContent)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("discard_test_repair", func() {
		Description("Stop the repair worker and keep its folder and branch in Discarded repairs. The project branch and saved feature requests are preserved.")
		Payload(func() {
			Attribute("repair_id", TestRepairID, "The owner's attempt to discard.")
			Attribute("reopened_from", String, "The value shown on the active repair if it was reopened.", discardedRepairRetentionID)
			Required("repair_id")
		})
		Result(TestRepair)
		Error("not_found", ErrorResult, "The requested repair does not exist.")
		Error("conflict", ErrorResult, "The repair is being applied to the project branch or has already merged.")
		HTTP(func() {
			POST("/workspace/adoption/repairs/{repair_id}/discard")
			Param("reopened_from")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
	Method("get_test_repair_diff", func() {
		Description("Read one bounded page of the latest checked candidate's saved diff. The cursor binds the repair, commit and check that captured the diff.")
		Payload(func() {
			Attribute("repair_id", TestRepairID, "The repair to inspect.")
			Attribute("cursor", String, "Next cursor from an earlier page. Omit for the first page.", func() { MaxLength(512) })
			Required("repair_id")
		})
		Result(RepairDiffPage)
		Error("not_found", ErrorResult, "The repair has no candidate diff.")
		Error("unprocessable", ErrorResult, "The cursor is invalid or belongs to an earlier check. Open the diff again.")
		Error("unavailable", ErrorResult, "The candidate's complete diff is pending, missing, or could not be verified. For a settled check, restore the saved diff from its recorded commits.")
		HTTP(func() {
			GET("/workspace/adoption/repairs/{repair_id}/diff")
			Param("cursor")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("get_test_repair_file", func() {
		Description("Open one changed file from the exact repair the project owner is reviewing. Highbay compares the recorded commits and returns text hunks when the file fits the inline limit.")
		Payload(func() {
			Attribute("repair_id", TestRepairID, "The repair whose file the owner selected.")
			Attribute("candidate_commit", RepositoryCommit, "Full reviewed commit displayed when the owner selected the file.")
			Attribute("path", String, "Exact module-relative path from the repair's changed files.", checkedFilePathLimits)
			Required("repair_id", "candidate_commit", "path")
		})
		Result(RepairFileComparison)
		Error("not_found", ErrorResult, "The project owner has no active review of this repair or the path is outside its changed files.")
		Error("conflict", ErrorResult, "The reviewed candidate or file changed. Open the current repair review again.")
		Error("unprocessable", ErrorResult, "The path is not a valid module-relative file path.")
		Error("unavailable", ErrorResult, "The recorded repository or file versions could not be read. Open the saved diff when available.")
		HTTP(func() {
			GET("/workspace/adoption/repairs/{repair_id}/file")
			Param("candidate_commit")
			Param("path")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("get_test_repair_file_source", func() {
		Description("Read the complete text of a file named by the reviewed repair candidate. Deleted files use the repair's starting commit; all other files use the checked candidate.")
		Payload(func() {
			Attribute("repair_id", TestRepairID, "The repair whose file the owner selected.")
			Attribute("candidate_commit", RepositoryCommit, "The exact checked candidate displayed in the review.")
			Attribute("path", String, "Path in the candidate's saved list of changed files.", checkedFilePathLimits)
			Required("repair_id", "candidate_commit", "path")
		})
		Result(CheckedFileSource)
		Error("not_found", ErrorResult, "The saved repair or the listed file is no longer in this review.")
		Error("conflict", ErrorResult, "The checked candidate or file selection changed. Reopen the review.")
		Error("unprocessable", ErrorResult, "The path is not a valid module-relative file path.")
		Error("unavailable", ErrorResult, "Highbay could not read the selected version from the recorded repository.")
		HTTP(func() {
			GET("/workspace/adoption/repairs/{repair_id}/file-source")
			Param("candidate_commit")
			Param("path")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("get_test_repair_assignment", func() {
		Description("Read the working copy, starting evidence, and check progress assigned to the authenticated repair worker. Highbay waits up to 30 seconds for active preparation or checking, then returns the latest saved progress.")
		Result(TestRepairAssignment)
		Error("not_found", ErrorResult, "This credential has no active test repair.")
		Tool("get_test_repair_assignment", "Read your repair folder, branch, starting evidence, and check progress. During preparation or a check, Highbay waits up to 30 seconds before returning the current progress.")
		HTTP(func() {
			GET("/workspace/adoption/repair-assignment")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
		})
	})
	Method("check_test_repair", func() {
		Description("Check the clean commit in the authenticated repair worker's copy. Highbay tests that candidate and, when it passes, tests it again with the starting commit's unmodified tests and fixtures.")
		Result(TestRepairProgress)
		Error("not_found", ErrorResult, "This credential has no active test repair.")
		Error("conflict", ErrorResult, "The repair cannot accept a new check now.")
		Error("unprocessable", ErrorResult, "The worker copy is dirty, the candidate has the wrong history, or files outside the selected module changed.")
		Tool("check_test_repair", "Check your clean repair commit. Make one commit directly on the starting commit and change only the assigned module. Read check progress using get_test_repair_assignment.")
		HTTP(func() {
			POST("/workspace/adoption/repair-assignment/check")
			Response(StatusAccepted)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
}
