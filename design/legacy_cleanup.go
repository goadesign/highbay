// This file declares review and verification of an isolated legacy cleanup.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// LegacyCleanupID identifies one attempt to remove retired files.
var LegacyCleanupID = Type("LegacyCleanupID", String, func() {
	Description("Server-issued identifier for an isolated legacy cleanup.")
	Pattern("^[0-9a-f]{32}$")
})

// LegacyCleanupState reports progress through checking and applying the cleanup.
var LegacyCleanupState = Type("LegacyCleanupState", String, func() {
	Description("Current progress of the selected legacy cleanup attempt.")
	Enum("preparing", "working", "checking", "verifying_story", "ready_for_approval", "setup_failed",
		"interrupted", "merging", "merged", "discarding", "discarded")
})

// LegacyCleanupCandidate records the module and migration checks on one commit.
var LegacyCleanupCandidate = Type("LegacyCleanupCandidate", func() {
	Description("The exact cleanup commit and the two checks required before approval.")
	Attribute("commit", RepositoryCommit, "Cleanup commit whose results are shown.")
	Attribute("retired_files", ArrayOf(String), "Module-relative paths this commit deletes.")
	Attribute("module_check", RepairCheck, "Result of running the selected Go module's tests with this cleanup.")
	Attribute("story_run_id", String, "Verification run of the original migration Story on this cleanup commit.", func() { Pattern("^[0-9a-f]{32}$") })
	Attribute("story_state", String, "Outcome of executing the accepted migration verification inputs.", func() {
		Enum("not_started", "running", "passed", "failed", "interrupted")
	})
	Required("commit", "retired_files", "module_check", "story_state")
})

// LegacyCleanup is the owner's view of a cleanup attempt and its review gate.
var LegacyCleanup = Type("LegacyCleanup", func() {
	Description("An isolated cleanup the owner can inspect before applying it to the migration branch.")
	Attribute("cleanup_id", LegacyCleanupID, "The attempt the owner inspects, applies, or discards.")
	Attribute("reopened_from", String, "The discard this active cleanup was reopened from, present only for a reopened cleanup.", discardedRepairRetentionID)
	Attribute("state", LegacyCleanupState, "Current progress of the isolated cleanup.")
	Attribute("base_commit", RepositoryCommit, "Verified migration commit from which this cleanup started.")
	Attribute("worker_action", RepairWorkerAction, "Whether repeating Start can resume or retry this worker now.")
	Attribute("message", String, "Actionable detail for the owner: why the current operation cannot continue, where a discard left files, or which working copy or branch Highbay kept after the merge and why.")
	Attribute("candidate", LegacyCleanupCandidate, "Latest frozen candidate when the worker has requested checks.")
	Attribute("diff_available", Boolean, "Whether the module check has saved the complete cleanup diff for the owner to read. The module and Story checks can still be running.")
	OneOf("approval", "Whether the owner can apply the exact checked cleanup.", func() {
		TypeName("LegacyCleanupApproval")
		Attribute("available", RepairApprovalAvailable)
		Attribute("unavailable", RepairApprovalUnavailable)
	})
	Required("cleanup_id", "state", "base_commit", "worker_action", "approval", "diff_available")
})

// LegacyCleanupAssignment is scoped to the one worker preparing a cleanup.
var LegacyCleanupAssignment = Type("LegacyCleanupAssignment", func() {
	Description("The working folder and exact migration commits assigned to this cleanup worker.")
	Attribute("folder", String, "Physical folder of the selected Go module in the isolated checkout.")
	Attribute("branch", String, "Private branch assigned to this worker.")
	Attribute("starting_commit", RepositoryCommit, "Repository commit from before migration; cleanup can retire only files that existed here.")
	Attribute("migration_commit", RepositoryCommit, "Verified migration commit used as the cleanup's single parent.")
	Attribute("state", LegacyCleanupState, "Current progress of the task.")
	Attribute("candidate", LegacyCleanupCandidate, "Worker-facing check results for the latest checked commit.")
	Required("folder", "branch", "starting_commit", "migration_commit", "state")
})

// legacyCleanupMethods declares the owner review and worker check operations.
func legacyCleanupMethods() {
	Method("start_legacy_cleanup", func() {
		Description("Prepare an isolated cleanup of superseded files from before the verified migration. Repeat to resume the same attempt when its worker stops.")
		Payload(func() {
			Attribute("migration_change_id", String, "The migration whose legacy files the owner wants to review.", func() { MinLength(1) })
			Required("migration_change_id")
		})
		Result(LegacyCleanup)
		Error("not_found", ErrorResult, "The owner has no migration with this identity.")
		Error("conflict", ErrorResult, "The migration has not reached its starting branch or its cleanup was settled.")
		Error("unavailable", ErrorResult, "The configured project cannot start the cleanup worker now.")
		HTTP(func() {
			POST("/workspace/adoption/migrations/{migration_change_id}/cleanup")
			Response(StatusAccepted)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("approve_legacy_cleanup", func() {
		Description("Apply the exact cleanup commit to the verified migration's original branch after both required checks pass.")
		Payload(func() {
			Attribute("cleanup_id", LegacyCleanupID, "The cleanup being reviewed.")
			Attribute("candidate_commit", RepositoryCommit, "Exact cleanup commit the owner inspected.")
			Attribute("check_op_id", String, "Exact module check whose deletions the owner reviewed.", func() { Pattern("^[0-9a-f]{32}$") })
			Required("cleanup_id", "candidate_commit", "check_op_id")
		})
		Result(LegacyCleanup)
		Error("not_found", ErrorResult, "That cleanup no longer exists.")
		Error("conflict", ErrorResult, "The checked candidate or original branch changed, or Git settings prevent applying the checked commit.")
		Error("unprocessable", ErrorResult, "The candidate does not have both passing checks or the worktree is busy.")
		Error("unavailable", ErrorResult, "The complete cleanup diff is unavailable or the project server is stopping.")
		HTTP(func() {
			POST("/workspace/adoption/cleanups/{cleanup_id}/approve")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("discard_legacy_cleanup", func() {
		Description("Stop the cleanup worker and keep its folder and branch in Discarded repairs. The migration stays in place and the feature waits for a cleanup decision.")
		Payload(func() {
			Attribute("cleanup_id", LegacyCleanupID, "The attempt the owner wants to discard.")
			Attribute("reopened_from", String, "The value shown on the active cleanup if it was reopened.", discardedRepairRetentionID)
			Required("cleanup_id")
		})
		Result(LegacyCleanup)
		Error("not_found", ErrorResult, "That cleanup no longer exists.")
		Error("conflict", ErrorResult, "The cleanup is being applied or has already been applied.")
		HTTP(func() {
			POST("/workspace/adoption/cleanups/{cleanup_id}/discard")
			Param("reopened_from")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
	Method("get_legacy_cleanup_diff", func() {
		Description("Read one page from the saved diff of the exact checked cleanup candidate.")
		Payload(func() {
			Attribute("cleanup_id", LegacyCleanupID, "The cleanup the owner is reviewing.")
			Attribute("cursor", String, "Continuation from the previous page of the diff saved by the same check.", func() { MaxLength(512) })
			Required("cleanup_id")
		})
		Result(RepairDiffPage)
		Error("not_found", ErrorResult, "The cleanup has no candidate diff.")
		Error("unprocessable", ErrorResult, "The cursor is invalid or belongs to an earlier check. Open the diff again.")
		Error("unavailable", ErrorResult, "The complete cleanup diff is pending, missing, or could not be verified. For a settled check, restore the saved diff from its recorded commits.")
		HTTP(func() {
			GET("/workspace/adoption/cleanups/{cleanup_id}/diff")
			Param("cursor")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("get_legacy_cleanup_file_source", func() {
		Description("Read a listed retired file at the verified migration commit that the cleanup deletes it from.")
		Payload(func() {
			Attribute("cleanup_id", LegacyCleanupID, "The cleanup the owner is reviewing.")
			Attribute("candidate_commit", RepositoryCommit, "The exact checked cleanup candidate displayed in the review.")
			Attribute("path", String, "Path in the candidate's saved list of retired files.", checkedFilePathLimits)
			Required("cleanup_id", "candidate_commit", "path")
		})
		Result(CheckedFileSource)
		Error("not_found", ErrorResult, "The saved cleanup or the retired file is no longer in this review.")
		Error("conflict", ErrorResult, "The checked candidate or file selection changed. Reopen the review.")
		Error("unprocessable", ErrorResult, "The path is not a valid module-relative file path.")
		Error("unavailable", ErrorResult, "Highbay could not read the selected version from the recorded repository.")
		HTTP(func() {
			GET("/workspace/adoption/cleanups/{cleanup_id}/file-source")
			Param("candidate_commit")
			Param("path")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("get_legacy_cleanup_assignment", func() {
		Description("Read the isolated module and current results assigned to the authenticated cleanup worker.")
		Result(LegacyCleanupAssignment)
		Error("not_found", ErrorResult, "This credential has no active cleanup.")
		Tool("get_legacy_cleanup_assignment", "Read your isolated folder, branch, and migration commits. Inspect the changes from the starting commit to the migration commit to identify retired files.")
		HTTP(func() {
			GET("/workspace/adoption/cleanup-assignment")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
		})
	})
	Method("check_legacy_cleanup", func() {
		Description("Check a worker's clean commit of retired-file deletions. Highbay runs the selected module tests and the accepted migration Story on that exact commit.")
		Result(LegacyCleanupAssignment)
		Error("not_found", ErrorResult, "This credential has no active cleanup.")
		Error("conflict", ErrorResult, "The checkout cannot accept a new check now.")
		Error("unprocessable", ErrorResult, "The candidate changes a protected file, has the wrong history, or its checkout is dirty.")
		Tool("check_legacy_cleanup", "Check the single commit in your isolated cleanup branch. Delete only retired files from before migration. Returns progress and check identifiers for the exact commit.")
		HTTP(func() {
			POST("/workspace/adoption/cleanup-assignment/check")
			Response(StatusAccepted)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
}
