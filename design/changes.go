// This file declares how callers find the project's saved Change Cards and
// how the views page learns that they changed.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// VerificationRunSummary identifies a saved verification run and its observed outcome.
var VerificationRunSummary = Type("VerificationRunSummary", func() {
	Description("A Checkpoint 4 verification run with its observed state, without its report.")
	Attribute("run_id", String, "Verification run identifier; get_verification takes it.")
	Attribute("state", String, "running while the run builds or evaluates the candidate; passed or failed when its report's verdict is known; not_completed when it stopped without a report.", func() {
		Enum("running", "passed", "failed", "not_completed")
	})
	Attribute("inputs_current", Boolean, "Whether this run names the agreed request_revision and the tests selected now: the accepted test commit of the usable build in force, or the evaluator suite in the stored verification settings. For a Studio build, the run must also name the saved assembled commit and accepted target. It does not say whether the candidate working tree, deployment or approval is current.")
	Attribute("accepted_at", String, "When the server accepted the verification run.", func() { Format(FormatDateTime) })
	Extend(verificationProgressFields)
	Required("run_id", "state", "inputs_current", "accepted_at")
})

// ChangeSummary summarizes one saved Change Card for finding work.
var ChangeSummary = Type("ChangeSummary", func() {
	Description("One saved Change Card of the project as list_changes reports it.")
	Attribute("change_id", String, "Change Card identifier; get_change takes it.")
	Attribute("summary", String, "Plain-English summary of the current revision.")
	Attribute("status", String, "Checkpoint status of the current revision.", func() {
		Enum("needs_confirmation", "confirmed")
	})
	Attribute("request_revision", String, "Current request_revision of the Change Card.")
	Attribute("latest_verification", VerificationRunSummary, "The Change Card's most recently accepted verification run; absent when none was started, and absent while verification_unreadable is true.")
	Attribute("verification_unreadable", Boolean, "True when Highbay cannot read this Change Card's latest verification or its verification history, so latest_verification is absent. Start verification again for this change to provide fresh evidence. False when the newest run reads normally or no run was started.")
	Attribute("last_merge", MergedChange, "The latest landing Highbay recorded for this change, if one exists. It may name an earlier request_revision. get_build reports the open build's own result.")
	Attribute("proposed_revision", String, "request_revision of the revision the guide proposed beside this confirmed change, while it waits for the user to adopt or decline it; absent otherwise. status and request_revision describe the revision in force.")
	Attribute("saved_at", String, "When the Change Card was last saved. It is not part of request_revision.", func() {
		Format(FormatDateTime)
	})
	Required("change_id", "summary", "status", "request_revision", "verification_unreadable", "saved_at")
})

// ChangeList is the project's change list at one moment.
var ChangeList = Type("ChangeList", func() {
	Description("The project's saved Change Cards, newest original brief submission first, with ties by change_id.")
	Attribute("changes", ArrayOf(ChangeSummary), "Saved Change Cards ordered by original brief submission, newest first.")
	Attribute("designing", ArrayOf(DesigningChange), "Saved briefs without a Change Card, most recently submitted first.")
	Attribute("unreadable_changes", ArrayOf(UnreadableWorkspaceChange), "Saved Change Cards and pending briefs that could not be read and are omitted from changes and designing. Each entry carries the change_id established from its matching brief or, when the card itself read but its original brief did not, from the card; an entry without one still means this list is short. Empty when every saved record read.")
	Attribute("version", String, "Opaque value for change detection. It changes when briefs, Change Cards, build targets, verification, agreement placement, the project branch, the agents' latest observed state, or the served workspace script changes. Compare it only for equality.")
	Attribute("approval_available", Boolean, "Whether approve_merge can record approvals on this server: true when the server runs Checkpoint 4 verification, as every server highbay starts does, and any stored promotion settings could be resolved; false when the server runs no verification or resolving the promotion target fails.")
	Attribute("initializing_phase", String, "What init_project is doing now, as a short sentence for the user, such as \"Resolving the service's Go modules\"; absent when no initialization is running. A first initialization downloads Go modules and can take a few minutes. version changes with it, so wait_for_changes reports each phase.")
	Attribute("draft_state", String, "Progress of preparing the project's first Change Card while changes is empty and initializing_phase is absent: initialized after init_project published the starter in this server run, editing once update_draft prepared the guide's draft, evaluating_story while refresh_story is checking the Story and Goa design, story_ready after refresh_story succeeded and before propose_change saves the card, or story_failed when the latest refresh_story failed. Absent once a Change Card exists, while initializing_phase is set, or before starter initialization and draft preparation begin. version changes with it.", func() {
		Enum("initialized", "editing", "evaluating_story", "story_ready", "story_failed")
	})
	Attribute("target_branch", String, "Local branch checked out in the project folder while open_build is present: the branch approve_and_merge and merge_change merge the open build's approved result into. The page shows it on the final action and sends it back as target_branch; the merge checks the branch again immediately before each Git write. Absent without open_build or while HEAD is detached. version changes with it.")
	Attribute("open_build", OpenBuildSummary, "The project's open build and the last agreement in its newest accepted target. Absent after the build closes. version changes with it.")
	Required("changes", "designing", "unreadable_changes", "version", "approval_available")
})

// ChangeListVersion names the change list current when a wait ends.
var ChangeListVersion = Type("ChangeListVersion", func() {
	Description("The version of the change list when the wait ended.")
	Attribute("version", String, "Version of the current change list; it equals since when nothing changed during the wait.")
	Required("version")
})

// changeListMethods exposes the card store owner's project list and its
// waiting read. The waiting read is HTTP-only: only the views page uses it.
func changeListMethods() {
	adoptionMethods()
	Method("get_workspace", func() {
		Description("Read the project owner's saved changes, requests for the user, repository setup, open build, and team. Report unreadable Change Cards and pending briefs alongside the readable records.")
		Payload(func() {
			Attribute("baseline_details", Boolean, "Request typed details about the baseline operation Highbay selects. Omit to receive the original baseline response shape.")
			Attribute("conversation_activity", Boolean, "Request the latest readable incoming position for the Project channel and the person's inbox. Omit or pass false to receive the original workspace response shape.")
		})
		Result(WorkspaceOverview)
		Error("forbidden")
		Error("workspace_replaced", ErrorResult, "The project folder no longer matches the folder opened by this running Highbay server. The owner must restore the original folder or reopen the project from the terminal.")
		HTTP(func() {
			GET("/workspace/overview")
			Param("baseline_details")
			Param("conversation_activity")
			Response(StatusOK)
			Response("forbidden", StatusForbidden)
			Response("workspace_replaced", StatusUnprocessableEntity)
		})
	})

	Method("list_changes", func() {
		Description("List the owner's saved Change Cards for this project, newest original brief submission first, with ties by change_id. Each card describes the revision in force, any waiting proposal, the latest verification run, the latest landing Highbay recorded, and when the card was last saved. An open build's result is available from get_build. The list also includes submitted briefs without a first proposal, whether the Architect has opened them, and whether this server can record approvals. A card or pending brief that cannot be read is omitted from changes and designing and named in unreadable_changes instead of failing the list. Agents use it to find a change_id.")
		Result(ChangeList)
		Tool("list_changes", "List this project's Change Cards, newest original brief submission first, with their summary, request_revision in force, proposed_revision (the request_revision of a revision proposed beside a confirmed card while it waits for the user to adopt or decline it), latest verification, last_merge, and save time. last_merge gives the latest landing Highbay recorded and may name an earlier revision. Use get_build for an open build's result. Briefs awaiting a first proposal are listed in designing. Open one with get_brief(change_id). Read an evaluated card and its proposed revision with get_change(change_id). Cards or briefs that could not be read are omitted from changes and designing and named in unreadable_changes, so a change missing from changes is not necessarily absent: check unreadable_changes before concluding it does not exist.")
		HTTP(func() {
			GET("/changes")
			Response(StatusOK)
		})
	})

	Method("wait_for_changes", func() {
		Description("Return the current workspace version when it differs from since, or after a bounded wait when it is unchanged. The version covers saved briefs and cards, repository setup and baseline results, whether a card can be read, each card's get_build view, the owner's Story evaluation, the team and its conversation, the live target, and the served workspace script. The browser reads get_workspace again after a version change. These waits are traced without displacing other operations in the diagnostics history.")
		Payload(func() {
			Attribute("since", String, "version of the change list the caller last read.", func() {
				MinLength(1)
				MaxLength(128)
			})
			Required("since")
		})
		Result(ChangeListVersion)
		HTTP(func() {
			GET("/change-updates")
			Param("since")
			Response(StatusOK)
		})
	})
}
