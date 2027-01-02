// This file declares how callers find the project's saved Change Cards and
// how the views page learns that they changed.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// OpenedDesign pairs the Change Card with the overview of the saved proposal.
var OpenedDesign = Type("OpenedDesign", func() {
	Description("The Change Card and the design Highbay just saved. When a proposal waits beside an agreed revision, the overview describes the waiting proposal.")
	Attribute("card", ChangeCard, "The Change Card, including any waiting proposal.")
	Attribute("overview", DesignOverview, "The saved proposal's overview as returned by get_studio_snapshot.")
	Required("card", "overview")
})

// UnopenedDesign identifies the saved design even if its overview could not be read.
var UnopenedDesign = Type("UnopenedDesign", func() {
	Description("Highbay saved the design but could not open its overview. Use get_studio_snapshot to open it without saving again.")
	Attribute("card", ChangeCard, "The Change Card, including any waiting proposal.")
	Attribute("get_studio_snapshot", ChangeRevision, "Arguments to call get_studio_snapshot for the saved proposal's overview.")
	Required("card", "get_studio_snapshot")
})

// UnopenedCard identifies the saved revision when Highbay cannot return the card.
var UnopenedCard = Type("UnopenedCard", func() {
	Description("Highbay saved the revision but could not open the Change Card. Use get_change to read the current card without saving again.")
	Attribute("request_revision", String, "The request_revision Highbay saved.")
	Attribute("get_change", GetChangePayload, "Arguments to call get_change without saving again.")
	Required("request_revision", "get_change")
})

// SavedDesign distinguishes a successful save from each possible read afterward.
var SavedDesign = Type("SavedDesign", func() {
	Description("The saved proposal and the evidence Highbay could open for the Architect.")
	OneOf("design", "What Highbay could open after saving the proposal.", func() {
		TypeName("DesignOpening")
		Attribute("opened", OpenedDesign, "The Change Card and the saved design's overview.")
		Attribute("card_only", UnopenedDesign, "The card and the call to open the saved design.")
		Attribute("saved_only", UnopenedCard, "The saved revision and the call to open the card.")
	})
	Required("design")
})

// VerificationRunSummary identifies a saved verification run and its observed outcome.
var VerificationRunSummary = Type("VerificationRunSummary", func() {
	Description("A Checkpoint 4 verification run with its observed state, without its report.")
	Attribute("run_id", String, "Verification run identifier; get_verification takes it.")
	Attribute("state", String, "running while the run builds or evaluates the candidate; passed or failed when its report's verdict is known; not_completed when it stopped without a report.", func() {
		Enum("running", "passed", "failed", "not_completed")
	})
	Attribute("inputs_current", Boolean, "Whether this run names the agreed request_revision and the tests selected now: the accepted test commit of the usable build in force, or the evaluator suite in the stored verification settings. For a Studio build, the run must also name the saved assembled commit and accepted target. It does not say whether the candidate working tree, deployment or approval is current.")
	Attribute("accepted_at", String, "When the server accepted the verification run.", func() { Format(FormatDateTime) })
	Attribute("get_verification", GetVerificationPayload, "Arguments to call get_verification for this run. Present only if the run failed or did not finish and the agent can inspect it.")
	Extend(verificationProgressFields)
	Required("run_id", "state", "inputs_current", "accepted_at")
})

// ChangeVerification reports the newest run or a failure to read its history.
var ChangeVerification = Type("ChangeVerification", func() {
	Description("The most recently accepted verification for one change.")
	Attribute("latest_verification", VerificationRunSummary, "The latest run, absent if none was started or the latest run could not be read.")
	Attribute("verification_unreadable", Boolean, "True when Highbay cannot read the verification history or the build records needed to check the latest run's inputs. An older run cannot replace it.")
	Required("verification_unreadable")
})

// ChangeDetail gives agents the same verification evidence as the change list.
var ChangeDetail = Type("ChangeDetail", func() {
	Description("The current Change Card and, for coding agents, its verification history summary.")
	Attribute("card", ChangeCard, "The Change Card, including any waiting proposal.")
	Attribute("verification", ChangeVerification, "For coding agents, the most recently accepted run and whether its inputs are still current.")
	Required("card")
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
	Extend(ChangeVerification)
	Attribute("last_merge", MergedChange, "The latest landing Highbay recorded for this change, if one exists. It may name an earlier request_revision. get_build reports the open build's own result.")
	Attribute("proposed_revision", String, "request_revision of the revision the guide proposed beside this confirmed change, while it waits for the user to adopt or decline it; absent otherwise. status and request_revision describe the revision in force.")
	Attribute("drawing_refresh", PendingDrawingRefresh, "For the Architect, the work to refresh this proposal after the owner continued from its drawing review. Absent when the refresh cannot proceed on the checked-out commit or its revised proposal has been saved.")
	Attribute("saved_at", String, "When the Change Card was last saved. It is not part of request_revision.", func() {
		Format(FormatDateTime)
	})
	Required("change_id", "summary", "status", "request_revision", "saved_at")
})

// PendingDrawingRefresh names the authorized project commit for a feature refresh.
var PendingDrawingRefresh = Type("PendingDrawingRefresh", func() {
	Description("A feature proposal the owner asked the Architect to revise after drawing review. Call get_brief with this change's ID to resume it, even if a previous Architect opened the brief.")
	Attribute("commit", RepositoryCommit, "The project commit the owner authorized for the refreshed proposal.")
	Required("commit")
})

// ChangeList is the project's change list at one moment.
var ChangeList = Type("ChangeList", func() {
	Description("The project's saved Change Cards, newest original brief submission first, with ties by change_id.")
	Attribute("changes", ArrayOf(ChangeSummary), "Saved Change Cards ordered by original brief submission, newest first.")
	Attribute("designing", ArrayOf(DesigningChange), "Saved briefs without a Change Card, most recently submitted first.")
	Attribute("migration_to_frame", MigrationAssignment, "For the Architect, the accepted migration ready to frame on its checked starting commit. Absent before its checks pass or after the Architect frames it.")
	Attribute("unreadable_changes", ArrayOf(UnreadableWorkspaceChange), "Saved requests that could not be read and are omitted from changes and designing, and the project's build history when it could not be read. Each entry names the way to go on. A request entry carries the change_id established from its matching brief or, when the card itself read but its original brief did not, from the card; a request entry without one still means this list is short. Empty when every saved record read.")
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
	discardedRepairMethods()
	Method("get_workspace", func() {
		Description("Read the project owner's saved changes, requests for the user, repository setup, open build, and team. Report unreadable Change Cards and pending briefs alongside the readable records.")
		Result(WorkspaceOverview)
		Error("forbidden")
		Error("workspace_replaced", ErrorResult, "The project folder no longer matches the folder opened by this running Highbay server. The owner must restore the original folder or reopen the project from the terminal.")
		HTTP(func() {
			GET("/workspace/overview")
			Response(StatusOK)
			Response("forbidden", StatusForbidden)
			Response("workspace_replaced", StatusUnprocessableEntity)
		})
	})

	Method("get_working_copy_update", func() {
		Description("Read the working copy review the owner opened in Work or Build. The result names the available action, any earlier committed comparison for a branch update, and any verified staged comparison available for restoring a missing copy. Page keys select the same reviewed comparison in either direction. Reading never changes the working copy.")
		Payload(func() {
			Attribute("update_id", WorkingCopyUpdateID, "The working copy review shown in Work or Build.")
			Attribute("page", WorkingCopyReviewPage, "Page key for the earlier committed comparison of a branch update. Omit it to read the first page.")
			Attribute("staged_page", WorkingCopyReviewPage, "Page key for the verified staged comparison shown in setup_source. Omit it to read the first page.")
			Required("update_id")
		})
		Result(WorkingCopyUpdateReview)
		Error("forbidden")
		Error("not_found", ErrorResult, "The working copy review is no longer open.")
		Error("conflict", ErrorResult, "The file comparison changed or the page key does not select this review. Open the current first page.")
		Error("unavailable", ErrorResult, "Highbay could not read the working copy review.")
		HTTP(func() {
			GET("/workspace/working-copy-updates/{update_id}")
			Param("page")
			Param("staged_page")
			Response(StatusOK)
			Response("forbidden", StatusForbidden)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("get_working_copy_update_file", func() {
		Description("Show the owner a listed file's two Git versions and diff. A branch update key compares the two recorded commits. A staged comparison key compares the checked-out commit with the verified staged version and binds the selected path to the reviewed state.")
		Payload(func() {
			Attribute("update_id", WorkingCopyUpdateID, "The working copy review that listed the file.")
			Attribute("file", WorkingCopyReviewFileKey, "The exact file key from that review's listing.")
			Required("update_id", "file")
		})
		Result(FileChangeDetail)
		Error("forbidden")
		Error("not_found", ErrorResult, "The review has closed or does not change the selected path.")
		Error("unprocessable", ErrorResult, "The supplied key does not address a safe file path.")
		Error("commit_unavailable", ErrorResult, "The repository no longer holds one of the two commits in the recorded update.")
		Error("conflict", ErrorResult, "The staged file comparison changed. Open the current first page.")
		Error("unavailable", ErrorResult, "Highbay could not read the reviewed file versions.")
		HTTP(func() {
			GET("/workspace/working-copy-updates/{update_id}/files/{file}")
			Response(StatusOK)
			Response("forbidden", StatusForbidden)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("commit_unavailable", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("restore_missing_working_copy", func() {
		Description("The project owner confirms the original working copy was deleted after reviewing the exact Git files available for restoration and any earlier stopped attempt. Highbay restores those files at their registered path only if the path remains empty and the reviewed state still applies. A verified clean restoration on the expected local branch with no waiting report or check releases a setup hold while leaving setup stopped. Recovered staged edits, another active branch, a detached commit, or any open branch update keep the copy held for review.")
		Payload(func() {
			Attribute("update_id", WorkingCopyUpdateID, "The missing working copy review the owner inspected.")
			Attribute("review_version", WorkingCopyReviewVersion, "The exact review_version from get_working_copy_update, binding the hold, active build placement, report state, Git staging state, and any earlier stopped attempt.")
			Required("update_id", "review_version")
		})
		Result(func() {
			Attribute("outcome", String, "Whether a verified clean setup working copy was released or the copy stays held for review.", func() {
				Enum("released", "held")
			})
			Required("outcome")
		})
		Error("forbidden")
		Error("conflict", ErrorResult, "The reviewed state changed or restoring files is no longer available. Read the current working copy review.")
		Error("unavailable", ErrorResult, "Highbay could not verify the working copy or save its restoration.")
		HTTP(func() {
			POST("/workspace/working-copy-updates/{update_id}/restore-missing")
			Response(StatusOK)
			Response("forbidden", StatusForbidden)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("resolve_working_copy_update", func() {
		Description("Use the action the owner selected after reading the working copy review. Finish moves the branch of a current assignment when its exact files and staged entries are already installed. Restore puts the affected files and staged entries of an obsolete update back to the checked-out commit when the installed versions still match and nothing blocks the write. Release clears the hold after the copy is verified clean and safe for its branch and active build scope, leaving any legacy hold's Git files untouched. Release deleted clears the hold after the owner confirms proceeding without a missing copy whose folder and Git registration are both gone. Every resolution names the exact review_version the owner reviewed so changed build state, report state, or stopped-attempt presence is refused with conflict.")
		Payload(func() {
			Attribute("update_id", WorkingCopyUpdateID, "The working copy review the owner inspected.")
			Attribute("resolution", String, "Finish moves the current branch. Restore puts the previous files back and clears the hold. Release clears the hold on a verified clean copy or a moved setup registration. Release deleted confirms proceeding without a folder and Git registration that are both gone.", func() {
				Enum("finish", "restore", "release", "release_deleted")
			})
			Attribute("review_version", WorkingCopyReviewVersion, "The exact review_version from get_working_copy_update that the owner reviewed before confirming.")
			Required("update_id", "resolution", "review_version")
		})
		Error("forbidden")
		Error("conflict", ErrorResult, "The review changed, the copy is in use, or the selected action no longer applies.")
		Error("unavailable", ErrorResult, "Highbay could not read the copy or save the result.")
		HTTP(func() {
			POST("/workspace/working-copy-updates/{update_id}/resolve")
			Response(StatusNoContent)
			Response("forbidden", StatusForbidden)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("list_changes", func() {
		Description("List the owner's saved Change Cards for this project, newest original brief submission first, with ties by change_id. Each card describes the revision in force, any waiting proposal, the latest verification run, the latest landing Highbay recorded, and when the card was last saved. For the Architect, a proposal with drawing_refresh is ready to revise on the returned commit. An open build's result is available from get_build. The list also includes submitted briefs without a first proposal, whether the Architect has opened them, and whether this server can record approvals. A card or pending brief that cannot be read is omitted from changes and designing and named in unreadable_changes instead of failing the list. Agents use it to find a change_id.")
		Result(ChangeList)
		Tool("list_changes", "List this project's Change Cards, newest original brief submission first, with their summary, request_revision in force, proposed_revision (the request_revision of a revision proposed beside a confirmed card while it waits for the user to adopt or decline it), latest verification, last_merge, and save time. last_merge gives the latest landing Highbay recorded and may name an earlier revision. Use get_build for an open build's result. Briefs awaiting a first proposal are listed in designing. Open one with get_brief(change_id). When a change has drawing_refresh, call get_brief(change_id) to resume revising that proposal on its authorized commit. Use migration_to_frame with begin_migration_change when the owner authorized a migration that is ready to frame. Read an evaluated card and its proposed revision with get_change(change_id). Cards or briefs that could not be read are omitted from changes and designing and named in unreadable_changes, so a change missing from changes is not necessarily absent: check unreadable_changes before concluding it does not exist.")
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
