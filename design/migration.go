// This file defines the migration that can precede a saved feature request.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// RepositoryMigration shows the owner what must finish before their feature starts.
var RepositoryMigration = Type("RepositoryMigration", func() {
	Description("A saved decision to migrate existing behavior before designing a specific feature.")
	Attribute("feature_change_id", String, "The original feature whose words and files remain saved.")
	Attribute("migration_change_id", String, "The separate change that adopts the existing behavior once the Architect frames it.")
	Attribute("starting_commit", RepositoryCommit, "Commit whose existing behavior the migration must preserve.")
	Attribute("target_branch", String, "The original local branch the owner selected for migration.")
	Attribute("checkout_commit", RepositoryCommit, "Commit the migration currently expects on the target branch. When the branch or commit changed, return to this commit to continue the saved request.")
	Attribute("migration_commit", RepositoryCommit, "Commit where the migration landed and from which the owner can start cleanup or skip it.")
	Attribute("feature_commit", RepositoryCommit, "Commit recorded after cleanup settles. The owner can start the feature when this commit is checked out on the target branch.")
	Attribute("cleanup", LegacyCleanup, "The isolated cleanup attempt after the owner starts one.")
	Attribute("state", String, "Outstanding migration work before the saved feature can start. original_folder_required means the project folder no longer matches the folder recorded for the migration. Restore that folder and reopen the project before continuing. unowned_files: the passing baseline of the current checkout found Go files in service folders that no service in the design owns, so a migration cannot start until each file belongs to a service; the workspace's service_imports review names them and still allows leaving existing exceptions as is.", func() {
		Enum("waiting_for_baseline", "waiting_for_architect", "retry_architect", "restart", "unowned_files", "designing", "cleanup", "checkout_changed", "original_folder_required", "ready")
	})
	Required("feature_change_id", "starting_commit", "target_branch", "checkout_commit", "state")
})

// migrationMethods declares the Architect's entry to the owner-selected migration.
func migrationMethods() {
	Method("begin_migration_change", func() {
		Description("Open the separate change for the owner's saved migrate-first decision. Highbay binds it to the selected repository and existing behavior. Repeating the request returns the same migration change.")
		Payload(func() {
			Attribute("brief", String, "Describe the existing behavior this migration must preserve.", func() { Pattern(nonBlank) })
			Required("brief")
		})
		Result(BegunChange)
		Error("not_found", ErrorResult, "The project has no saved migrate-first decision.")
		Error("conflict", ErrorResult, "The project records more than one migration or the selected branch moved.")
		Error("unprocessable", ErrorResult, "The migration's starting baseline has not passed.")
		Tool("begin_migration_change", "Open the migration the owner requested before the saved feature. Describe the existing behavior to preserve. Returns the same migration change_id on replay.")
		HTTP(func() {
			POST("/changes/migration")
			Response(StatusCreated)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("skip_legacy_cleanup", func() {
		Description("Keep the remaining legacy files after the migration reaches its original branch. Highbay records the owner's decision so the same saved feature can start on that commit.")
		Payload(func() {
			Attribute("feature_change_id", String, "The saved feature waiting for the migration.", func() { MinLength(1) })
			Required("feature_change_id")
		})
		Result(RepositoryMigration)
		Error("not_found", ErrorResult, "The saved feature has no migration.")
		Error("conflict", ErrorResult, "The migration or an active cleanup must finish before the owner can skip cleanup, or the branch moved.")
		HTTP(func() {
			POST("/workspace/adoption/migrations/{feature_change_id}/skip-cleanup")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
	legacyCleanupMethods()
}
