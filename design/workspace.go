// This file declares the saved changes and current requests a project owner
// sees in the browser workspace.
package design

import . "goa.design/goa/v3/dsl"

// WorkspaceChange identifies one change and its current stage of work.
var WorkspaceChange = Type("WorkspaceChange", func() {
	Description("One saved change as seen from the project workspace.")
	Attribute("change_id", String, "Server-issued identifier used to open the brief or evaluated Change Card.")
	Attribute("summary", String, "The brief's first line or the evaluated change's plain-English summary.")
	Attribute("state", String, "Current stage of the saved change.", func() {
		Enum("brief_saved", "reading", "proposal")
	})
	Attribute("request_revision", String, "The proposed revision when state is proposal.")
	Attribute("deferral", ProposalDeferral, "The owner's choice to review this exact proposed revision later, when saved.")
	Attribute("delivery", BriefDelivery, "Notification state for a request saved during repository setup.")
	Attribute("action", BriefAction, "The action the workspace can offer for a saved brief. Absent on a proposal.")
	Required("change_id", "summary", "state")
})

// ProposalDeferral describes a proposal the owner kept for later.
var ProposalDeferral = Type("ProposalDeferral", func() {
	Description("A saved choice to review a proposal later. The proposal stays available in Work and its questions stay answerable.")
	Attribute("question_keys", ArrayOf(String), "Decision keys and ambiguity IDs still available to answer on this proposal. An empty list means there are no open questions.")
	Required("question_keys")
})

// MergedChange identifies a change integrated into a project branch.
var MergedChange = Type("MergedChange", func() {
	Description("A change whose accepted target Highbay found in the project history, with the run that passed and the branch commit when Highbay recorded it.")
	Attribute("change_id", String, "Change Card identifier.", func() { MinLength(1) })
	Attribute("request_revision", String, "Exact agreed revision included in the landed target.", func() { MinLength(1) })
	Attribute("summary", String, "Summary of the agreed change that landed.", func() { MinLength(1) })
	Attribute("target_id", BuildTargetID, "The target that landed.")
	Attribute("run_id", String, "Passed verification run of the landed result.", func() { MinLength(1) })
	Attribute("landing", BranchCommit, "Exact branch and resulting commit when Highbay recorded the integration.")
	Required("change_id", "request_revision", "summary", "target_id", "run_id")
})

// UnreadableWorkspaceChange reports saved state that could not be read.
var UnreadableWorkspaceChange = Type("UnreadableWorkspaceChange", func() {
	Description("A saved Change Card, pending brief, or the project's saved build history could not be read. A change's identity is included when the project owner's readable brief proves it; the build-history row names no change and says what starting the next build will do.")
	Attribute("change_id", String, "Identifier of the owner's matching brief, when it can be established.")
	Attribute("summary", String, "The matching owner's brief's first line, when it can be established; for the build-history row, the sentence describing what could not be read and what starting the next build does with it.")
})

// WorkspaceOpenBuild identifies the open build and its accepted target.
var WorkspaceOpenBuild = Type("WorkspaceOpenBuild", func() {
	Description("The exact open build, its accepted target and progress on its service slices.")
	Extend(OpenBuildSummary)
	Attribute("target_progress", BuildTargetProgress, "Accepted target the owner sees before adding agreements or pausing build work.")
	Attribute("checked_slices", Int, "The number of service slices whose checks passed; omitted when the build has no service slices.", func() { Minimum(0) })
	Attribute("total_slices", Int, "The number of service slices in this build; omitted when the build has no service slices.", func() { Minimum(1) })
})

// WorkspaceProposal identifies the exact proposal available for user review.
var WorkspaceProposal = Type("WorkspaceProposal", func() {
	Description("A saved change proposal awaiting the user's review.")
	Attribute("change_id", String, "Identifier of the change with this proposal.")
	Attribute("summary", String, "Plain-English summary of the proposed revision.")
	Attribute("request_revision", String, "The exact proposed revision being reviewed.")
	Required("change_id", "summary", "request_revision")
})

// WorkspaceQuestion identifies an unanswered question in a proposal.
var WorkspaceQuestion = Type("WorkspaceQuestion", func() {
	Description("A proposed decision or ambiguity ready for the user to answer.")
	Extend(WorkspaceProposal)
	Attribute("decision_key", String, "The decision key or ambiguity ID within this revision.")
	Attribute("prompt", String, "The exact question the user is being asked.")
	Required("decision_key", "prompt")
})

// WorkspaceAgentRequest identifies a role that needs the project owner's attention.
var WorkspaceAgentRequest = Type("WorkspaceAgentRequest", func() {
	Description("An agent needs a response or help recovering a failed session.")
	Attribute("role", String, "Registered project role that needs the user's attention.", projectAgentRole)
	Attribute("handle", String, "Chorus handle that identifies the agent.")
	Attribute("service_key", String, "The agent's assigned service when a Builder is bound to a slice.")
	Attribute("kind", String, "Reason the agent is waiting for the user.", func() {
		Enum("auth", "permission", "question", "unknown", "error", "first_turn_without_tools")
	})
	Attribute("summary", String, "A short description of what the agent is waiting for.")
	Required("role", "handle", "kind", "summary")
})

// WorkspaceVerdict identifies the passing result of the build in force.
var WorkspaceVerdict = Type("WorkspaceVerdict", func() {
	Description("A passing verification of the exact open build awaiting the user's review.")
	Extend(WorkspaceProposal)
	Attribute("started_at", String, "When this build was started.", func() { Format(FormatDateTime) })
	Attribute("run_id", String, "Passing verification result; get_verification takes this identifier.")
	Attribute("early_agreement_review", EarlyAgreementReview, "The review that was waived when agreeing to this build, with any findings received after agreement.")
	Attribute("target_id", BuildTargetID, "Exact target checked by this passed run.")
	Attribute("waiting_enhancement", WorkspaceProposal, "A proposal that can wait until after this target merges.")
	Attribute("blocking_defect_proposal", WorkspaceProposal, "A waiting fix for a confirmed defect that holds approval of this result.")
	Required("started_at", "run_id", "target_id")
})

// WorkspaceDesignUpdate identifies a Design update that needs the project owner.
var WorkspaceDesignUpdate = Type("WorkspaceDesignUpdate", func() {
	Description("A saved Design update awaiting the person's input on the current proposal.")
	Extend(WorkspaceProposal)
	Attribute("update_id", String, "Design update to open on the addressed change.")
	Required("update_id")
})

// WorkspaceWorkingCopyReview points to the worker's saved request on Build.
var WorkspaceWorkingCopyReview = Type("WorkspaceWorkingCopyReview", func() {
	Description("A working copy review the owner can open on the current build.")
	Attribute("target_id", BuildTargetID, "The build target displaying the review.")
	Attribute("review_id", WorkingCopyReviewID, "Identity of that review within the displayed target.")
	Required("target_id", "review_id")
})

// WorkspaceAttention carries one actual request for the user's attention.
var WorkspaceAttention = Type("WorkspaceAttention", func() {
	Description("One request for the project owner's attention.")
	OneOf("request", "The proposal, design question, Design update, agent request, person question, working copy review, or passing verdict.", func() {
		TypeName("WorkspaceRequest")
		Attribute("proposal", WorkspaceProposal)
		Attribute("question", WorkspaceQuestion)
		Attribute("design_update", WorkspaceDesignUpdate)
		Attribute("agent", WorkspaceAgentRequest)
		Attribute("working_copy_review", WorkspaceWorkingCopyReview)
		Attribute("person_question", PersonQuestionRequest)
		Attribute("verdict", WorkspaceVerdict)
	})
	Required("request")
})

// CurrentDesignSource identifies the committed design and its saved diagram arrangement.
var CurrentDesignSource = Type("CurrentDesignSource", func() {
	Description("The committed source, local diagram layout and verification state displayed in Current design.")
	Attribute("commit", RepositoryCommit, "Commit that supplies the project's authored design and documents.")
	Attribute("layout_version", String, "Version of the project's working-tree diagram layout and any saved overlay.")
	Attribute("verified", Boolean, "Whether passing verification or a saved approval covers the design commit.")
	Required("commit", "layout_version", "verified")
})

// WaitingAgreementDetails identifies which exact outside agreements affect a build.
var WaitingAgreementDetails = Type("WaitingAgreementDetails", func() {
	Description("The saved agreements outside the build that determine whether the owner can add requests or approve the current build.")
	Attribute("order_blocker", BuildAgreement, "The first agreement whose saved design must be reconciled with the earlier agreements or merged design before it and later requests can enter a build. Omitted when no agreement stops the ready list.")
	Attribute("approval_blockers", ArrayOf(BuildAgreement), "Exact waiting agreements that address confirmed defects in the current build, in build order. Proposed fixes not yet agreed are absent. Empty when no waiting agreement blocks approval.")
	Required("approval_blockers")
})

// TesterCheckRecovery names the Tester check whose commands need confirmation.
var TesterCheckRecovery = Type("TesterCheckRecovery", func() {
	Description("Highbay could not confirm that the commands of this test report ended. The owner checks the host that ran them, then confirms with confirm_check_stopped before Highbay can use the Tester copy again.")
	Attribute("op_id", String, "The operation ID for confirm_check_stopped and for finding the server trace.", func() {
		Pattern("^[0-9a-f]{32}$")
	})
	Attribute("build_number", Int, "The numbered Build whose Tester report was being checked.", func() { Minimum(1) })
	Attribute("report_number", Int, "The Tester's report that started the check.", func() { Minimum(1) })
	Attribute("started_at", String, "When Highbay admitted the check, before starting its commands.", func() { Format(FormatDateTime) })
	Required("op_id", "build_number", "report_number", "started_at")
})

// BuilderCopyAssignment identifies the service of a held Builder copy.
var BuilderCopyAssignment = Type("BuilderCopyAssignment", func() {
	Description("The service whose Builder working copy is held.")
	Attribute("service_key", String, "The service named by the recorded Builder branch.", func() { MinLength(1) })
	Required("service_key")
})

// TesterCopyAssignment identifies a held acceptance-test copy.
var TesterCopyAssignment = Type("TesterCopyAssignment", func() {
	Description("The held Tester working copy serves the build's acceptance tests.")
})

// WorkingCopyUpdate identifies an assigned branch update the owner can check.
var WorkingCopyUpdate = Type("WorkingCopyUpdate", func() {
	Description("The recorded update of a Builder or Tester working copy. It stays available after the build that started it closes.")
	Attribute("id", WorkingCopyUpdateID, "The saved update to check.")
	OneOf("role", "The assignment whose working copy is held.", func() {
		TypeName("WorkingCopyAssignment")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("builder", BuilderCopyAssignment, "The Builder assigned to a service.")
		Attribute("test_writer", TesterCopyAssignment, "The Tester assigned to the build.")
	})
	Attribute("folder", String, "Repository-relative folder holding the working copy.")
	Attribute("branch", String, "The branch checked out when the update was admitted.")
	Attribute("busy", Boolean, "The working copy is in use. The owner can check when the operation ends.")
	Required("id", "role", "folder", "branch", "busy")
})

// WorkingCopyUpdateID identifies one admitted checkout update.
var WorkingCopyUpdateID = Type("WorkingCopyUpdateID", String, func() {
	Description("Identity of one recorded Builder or Tester branch update.")
	Pattern("^[0-9a-f]{32}$")
})

// WorkingCopyPreparationID identifies a preserved attempt awaiting owner review.
var WorkingCopyPreparationID = Type("WorkingCopyPreparationID", String, func() {
	Description("Identifies the attempt that stopped when Highbay could not verify its files.")
	Pattern("^[0-9a-f]{32}$")
})

// WorkingCopyPreparation identifies the stopped attempt the owner can inspect.
var WorkingCopyPreparation = Type("WorkingCopyPreparation", func() {
	Description("The stopped attempt and the location where the owner can inspect its files. The working copy review's status determines whether another attempt is available.")
	Attribute("id", WorkingCopyPreparationID, "The attempt to name if the working copy review allows a retry.")
	Attribute("folder", String, "The local folder where files from the attempt stay, when Highbay still finds that folder.", func() { MinLength(1) })
	Required("id")
})

// WorkingCopyUpdateReview reports what the owner can safely do with a copy.
var WorkingCopyUpdateReview = Type("WorkingCopyUpdateReview", func() {
	Description("Read-only inspection of one interrupted update and the tracked paths it affects. The status determines the next action. Inspecting the update changes no files or branch.")
	Attribute("status", String, "Whether the update can finish, the previous files can be restored, a deleted copy can be recreated, or the copy can be released. A release may require the Tester to report again. A held copy reports the condition blocking the owner.", func() {
		Enum(
			"ready_to_finish", "ready_to_restore", "ready_to_release", "ready_to_release_report_again",
			"ready_to_recreate", "ready_to_release_deleted",
			"restore_blocked", "mixed", "paused", "copy_replaced", "busy",
			"git_index_locked", "evidence_missing", "registration_unverified", "registration_gone", "registration_changed",
			"registration_locked", "staged_state_unusable", "recreation_unsupported",
		)
	})
	Attribute("previous_preparation", WorkingCopyPreparation, "The attempt that stopped, shown to the project owner while the working copy is held.")
	Attribute("files", ArrayOf(WorkingCopyUpdateFile), "The next page of files changed between the recorded commits.")
	Attribute("comparison_available", Boolean, "Whether the project repository still holds both recorded commits for inspection.")
	Attribute("total_paths", Int, "Number of known affected tracked paths across all pages.", func() { Minimum(0) })
	Attribute("next_offset", Int, "The next offset into this update's immutable list of affected paths.", func() {
		Minimum(1)
	})
	Required("status", "files", "comparison_available", "total_paths")
})

// WorkingCopyUpdateFile addresses a changed path in a recorded update.
var WorkingCopyUpdateFile = Type("WorkingCopyUpdateFile", func() {
	Description("A path that changed between the two recorded commits. The key opens its committed file versions.")
	Attribute("key", GitPathKey, "The exact Git path in the recorded comparison.")
	Attribute("name", String, "The repository-relative path escaped for display.")
	Required("key", "name")
})

// WorkspaceOverview is the project state the browser reads together.
var WorkspaceOverview = Type("WorkspaceOverview", func() {
	Description("The project owner's readable changes, team, open build, and requests for attention at one read.")
	Attribute("version", String, "Opaque current workspace version to pass to wait_for_changes.")
	Attribute("team", TeamSnapshot, "The agents' last observed states and Chorus connectivity.")
	Attribute("conversation_activity", ConversationActivity, "The latest readable incoming positions, present when Highbay has a connected Chorus observation. Absent activity gives no evidence that either target is empty.")
	Attribute("activity", ArrayOf(WorkspaceActivity), "Current observed work and queued Design updates in project, change, build target, and verification order. Subjects of the same kind are ordered by ID. Empty when there is no current work.")
	Attribute("designing", ArrayOf(WorkspaceChange), "Accepted briefs and changes being designed or reviewed, newest original brief submission first, with ties by change ID.")
	Attribute("ready_proposals", ArrayOf(WorkspaceProposal), "Proposals available for agreement, including deferred proposals, newest original brief submission first, with ties by change ID.")
	Attribute("ready_agreements", ArrayOf(BuildAgreement), "Exact ordered agreements currently eligible to add. A caller can submit a prefix of this list.")
	Attribute("waiting_agreements", ArrayOf(BuildAgreement), "Saved agreements outside the current build that are waiting to enter a build.")
	Attribute("preparing_agreements", ArrayOf(BuildAgreement), "Saved waiting agreements the Architect is checking against the project after a merge.")
	Attribute("waiting_agreement_details", WaitingAgreementDetails, "The exact waiting agreements that affect build order or approval.")
	Attribute("set_aside_agreements", ArrayOf(BuildAgreement), "Agreements set aside by the owner, including the revisions to name to restore them.")
	Attribute("checkable_merges", ArrayOf(BuildTarget), "Merged targets whose agreements changed no service and whose checks can run again. Empty while a build is open.")
	Attribute("agreement_summaries", ArrayOf(AgreedChangeSummary), "Saved titles for the exact agreements shown by this read.")
	Attribute("merged", ArrayOf(MergedChange), "Agreed changes whose passing result is present in the project branch, newest landing first, with ties by change ID.")
	Attribute("has_current_design", Boolean, "True when the project has a merged change or a committed Goa Golden Path repository design readable under Current design.")
	Attribute("current_design_source", CurrentDesignSource, "Source read by Current design when the checked-out workspace has a commit.")
	Attribute("waiting", ArrayOf(WorkspaceAttention), "Actual requests requiring the project owner's attention, drawn from readable project state. Open person questions appear in the order they were asked.")
	Attribute("unreadable", ArrayOf(UnreadableWorkspaceChange), "Saved Change Cards and pending briefs that could not be read.")
	Attribute("open_build", WorkspaceOpenBuild, "The build that currently accepts work, including its newest target.")
	Attribute("target_branch", String, "The checked-out local branch for the open build, absent when unavailable.")
	Attribute("target_branch_commit", String, "Commit at the tip of the checked-out branch in this workspace read. Send it when approving or retrying a merge.", func() { Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$") })
	Attribute("initializing_phase", String, "What project initialization is doing now, absent when it is idle.")
	Attribute("adoption", WorkspaceAdoption, "Repository setup before the first design. Absent once the project is initialized or has established design work, and while initialization is active.")
	Attribute("test_repair", TestRepair, "Saved baseline test repair when the owner has started one.")
	Attribute("tester_check_recovery", TesterCheckRecovery, "The acceptance-test check awaiting the owner's confirmation. It can outlive the Build that started it.")
	Attribute("working_copy_updates", ArrayOf(WorkingCopyUpdate), "Updates holding their Builder or Tester copy. An empty list means no update holds a copy.")
	Attribute("migration", RepositoryMigration, "The migration holding a saved feature, including its cleanup decision when the migration lands.")
	Required("version", "team", "activity", "designing", "ready_proposals", "ready_agreements", "waiting_agreements", "preparing_agreements",
		"waiting_agreement_details", "set_aside_agreements", "checkable_merges", "agreement_summaries", "merged", "has_current_design", "waiting", "unreadable",
		"working_copy_updates")
})
