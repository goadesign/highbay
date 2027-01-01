// This file defines the migration that can precede a saved feature request.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// MigrationAssignment identifies the migration an Architect can frame.
var MigrationAssignment = Type("MigrationAssignment", func() {
	Description("The owner-authorized migration and its checked starting commit. The Architect uses both to frame the migration, so an older notice cannot start a different or restarted migration.")
	Attribute("change_id", String, "Stable identifier of the migration, available before its behavior is framed.", func() { MinLength(1) })
	Attribute("starting_commit", RepositoryCommit, "The checked commit from which the owner authorized this migration.")
	Required("change_id", "starting_commit")
})

// RepositoryMigration shows the owner what must finish before their feature starts.
var RepositoryMigration = Type("RepositoryMigration", func() {
	Description("A saved decision to move existing behavior onto the Golden Path, either on its own or before a saved feature.")
	Attribute("feature_change_id", String, "The original feature whose words and files remain saved, present only when the owner accepted the migration with a feature.")
	Attribute("migration_change_id", String, "Stable identity of the migration, including before the Architect frames its existing behavior.")
	Attribute("starting_commit", RepositoryCommit, "Commit whose existing behavior the migration must preserve.")
	Attribute("target_branch", String, "The original local branch the owner selected for migration.")
	Attribute("module_path", String, "The Go module path the person approved this migration for, saved with the approval. Every check and design step of the migration runs only on a checkout of this module in the original repository on target_branch.")
	Attribute("checkout_commit", RepositoryCommit, "Commit the migration currently expects on the target branch. When the branch or commit changed, return to this commit to continue the saved request.")
	Attribute("migration_commit", RepositoryCommit, "Commit where the migration landed and from which the owner can start cleanup or skip it.")
	Attribute("feature_commit", RepositoryCommit, "Commit recorded after cleanup settles. The owner can start the feature when this commit is checked out on the target branch.")
	Attribute("cleanup", LegacyCleanup, "The isolated cleanup attempt after the owner starts one.")
	Attribute("can_stop", Boolean, "The owner can withdraw this standalone migration before framing or notification begins.")
	Attribute("recovery", WorkspaceAdoption, "The checks of the current checkout that the held feature waits for after the project's first merge: "+
		"the baseline, its service import review and the design dependency check, with their running, stopped and failed states and the operation IDs that open their output. "+
		"Present only once a change has landed, while this migration, held for a saved feature, has not begun and the checkout is its original folder, module and branch. "+
		"next_action is the next step of these checks, review_service_imports included when a rerun needs a fresh choice. "+
		"Once they pass with no step left it is send_request: the passing tests, their output and the service import findings of that check, which the person has not reviewed, stay here "+
		"while state (restart or ready) with checkout_commit or feature_commit names the only step, the person's Start of the feature. "+
		"A restart keeps the migrate-first choice, so the separate migration covers these findings on that commit; it records no import review and accepts no exception. "+
		"Highbay starts no test repair or new request from these checks.")
	Attribute("state", String, "Outstanding migration work before the saved feature can start. ready_to_plan means the checks passed on the starting commit and the Architect has not been asked to plan the migration yet, for example because another commit was checked out when they finished; the owner continues it with continue_repository_design. restart keeps the existing migration choice on the current passing commit. review_service_imports asks the owner to choose against the current passing rerun before continuing. original_folder_required asks the owner to restore the migration's original folder and reopen the project. module_changed means the original folder no longer holds module_path in its original repository, because go.mod names another module, there is no go.mod, or the folder now belongs to another Git repository. No check of that checkout serves this migration, and a feature it holds keeps waiting, until the owner restores that module in the original repository on target_branch; a standalone migration can still be stopped. unowned_files reports files that migration cannot assign to a service. The workspace review names them and still allows leaving the existing imports as is.", func() {
		Enum("waiting_for_baseline", "waiting_for_architect", "retry_architect", "ready_to_plan", "restart", "review_service_imports", "unowned_files", "designing", "cleanup", "checkout_changed", "original_folder_required", "module_changed", "ready", "stopped")
	})
	Required("migration_change_id", "starting_commit", "target_branch", "module_path", "checkout_commit", "state", "can_stop")
})

// migrationMethods declares the Architect's entry to the owner-selected migration.
func migrationMethods() {
	Method("start_repository_migration", func() {
		Description("Accept the owner's decision to plan a standalone Golden Path migration on the observed commit. Highbay saves the authorization and schedules its repository checks. Repeating the same submission returns the saved migration, including if the owner stopped it.")
		Payload(func() {
			Extend(RepositoryStartingPoint)
			Attribute("submission_key", String, "The browser's UUID for this standalone migration submission.", func() { Format(FormatUUID) })
			Attribute("branch", String, "The checked-out local branch the owner selected in Discover.", func() { Pattern(nonBlank) })
			Attribute("import_check_op_id", String, "Passing rerun shown with the service import findings, when the owner needs to review one.", func() { Pattern("^[0-9a-f]{32}$") })
			Required("submission_key", "branch")
		})
		Result(RepositoryMigration)
		Error("conflict", ErrorResult, "The checkout moved, a migration is already active, or the submission key saved different input.")
		Error("unprocessable", ErrorResult, "The current repository, service choice, or review does not allow a migration.")
		Error("unavailable", ErrorResult, "The project server is shutting down.")
		HTTP(func() {
			POST("/workspace/adoption/migrations")
			Response(StatusAccepted)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("stop_repository_migration", func() {
		Description("Withdraw a standalone migration before the Architect frames it. Highbay keeps any existing repository check evidence and stops advancing this migration. Repeating the stop returns its saved stopped state.")
		Payload(func() {
			Attribute("change_id", String, "Identity of the standalone migration to stop.", func() { MinLength(1) })
			Required("change_id")
		})
		Result(RepositoryMigration)
		Error("not_found", ErrorResult, "The owner has no standalone migration with this identity.")
		Error("conflict", ErrorResult, "The Architect is being notified now or already framed the migration.")
		HTTP(func() {
			DELETE("/workspace/adoption/migrations/{change_id}")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
	Method("resume_repository_migration", func() {
		Description("Continue an accepted migration on its original checkout. Highbay retries a failed design check for a standalone migration or retries an unconfirmed Architect notification.")
		Payload(func() {
			Attribute("change_id", String, "Identity of the migration to resume.", func() { MinLength(1) })
			Required("change_id")
		})
		Error("not_found", ErrorResult, "The owner has no migration with this identity.")
		Error("conflict", ErrorResult, "The migration stopped or the checkout moved.")
		Error("unprocessable", ErrorResult, "The migration's checks or the Architect's launch options prevent retrying now.")
		Error("team_unavailable", ErrorResult, "Highbay could not deliver the notice to the Architect.")
		HTTP(func() {
			POST("/workspace/adoption/migrations/{change_id}/resume")
			Response(StatusNoContent)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("begin_migration_change", func() {
		Description("Frame the exact migration the owner authorized. Highbay checks its identity and starting commit, then saves the Architect's description of existing behavior. The first call and each repeat open the same migration request.")
		Payload(func() {
			Extend(MigrationAssignment)
			Attribute("brief", String, "Describe the existing behavior this migration must preserve.", func() { Pattern(nonBlank) })
			Required("brief")
		})
		Result(BegunChange)
		Error("not_found", ErrorResult, "The project has no migration with this identity.")
		Error("conflict", ErrorResult, "The migration's authorized commit or checkout changed.")
		Error("unprocessable", ErrorResult, "The migration's starting baseline has not passed.")
		Tool("begin_migration_change", "Save and open the migration named in your notice or in list_changes.migration_to_frame. Supply its change_id, starting_commit and a brief describing the existing behavior to preserve. Repeating the call opens the same request. Follow request.value.next_action when present. If request.type is saved_only, call get_brief with request.value.get_brief instead of saving again.")
		HTTP(func() {
			POST("/changes/migration")
			Response(StatusCreated)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("skip_legacy_cleanup", func() {
		Description("Keep the remaining legacy files after the migration reaches its original branch. Highbay records the cleanup decision. A feature accepted with the migration can then start on that commit.")
		Payload(func() {
			Attribute("migration_change_id", String, "The migration whose cleanup the owner is settling.", func() { MinLength(1) })
			Required("migration_change_id")
		})
		Result(RepositoryMigration)
		Error("not_found", ErrorResult, "The owner has no migration with this identity.")
		Error("conflict", ErrorResult, "The migration or an active cleanup must finish before the owner can skip cleanup, or the branch moved.")
		HTTP(func() {
			POST("/workspace/adoption/migrations/{migration_change_id}/skip-cleanup")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
	legacyCleanupMethods()
}
