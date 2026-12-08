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
	Attribute("migration_commit", RepositoryCommit, "Commit where the migration landed and from which the owner can start cleanup or skip it.")
	Attribute("feature_commit", RepositoryCommit, "Commit recorded after cleanup settles. The owner can start the feature when this commit is checked out on the target branch.")
	Attribute("cleanup", LegacyCleanup, "The isolated cleanup attempt after the owner starts one.")
	Attribute("state", String, "Outstanding migration work before the saved feature can start.", func() {
		Enum("waiting_for_baseline", "waiting_for_architect", "retry_architect", "designing", "cleanup", "checkout_changed", "ready")
	})
	Required("feature_change_id", "starting_commit", "target_branch", "state")
})

// migrationMethods declares the Architect's entry to the owner-selected migration.
func migrationMethods() {
	Method("begin_migration_change", func() {
		Description("Open the separate change for the owner's saved migrate-first decision. Highbay binds it to the selected repository and existing behavior. Repeating the request returns the same migration change.")
		Payload(func() {
			Attribute("queued_change_id", String, "The feature identified in the migration notice.", func() { MinLength(1) })
			Attribute("brief", String, "Describe the existing behavior this migration must preserve.", func() { Pattern(nonBlank) })
			Required("queued_change_id", "brief")
		})
		Result(BegunChange)
		Error("not_found", ErrorResult, "The named queued feature does not exist for this project.")
		Error("conflict", ErrorResult, "This repository already has a different migration or the selected branch moved.")
		Error("unprocessable", ErrorResult, "The owner did not choose migrate first for that feature or its baseline has not passed.")
		Tool("begin_migration_change", "Open the migration the owner requested before the saved feature. Pass the queued change ID from the notice and describe the existing behavior to preserve. Returns the migration change_id.")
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
