// This file declares the saved changes and current requests a project owner
// sees in the browser workspace.
package design

import . "goa.design/goa/v3/dsl"

// ChangeStage is where one saved change stands, shared by its Work row and
// its request page so both show the same server decision.
var ChangeStage = Type("ChangeStage", String, func() {
	Description("Where a saved change stands. brief_saved: Highbay holds the request; it shows no Architect read, recheck or proposal for it, including when it cannot read the change's card. reading: the Architect has opened the request at its current scope; a read alone does not mean the Architect is working on it. recheck: the request moved to a commit its saved direction was not recorded on, so drafting waits until the Architect records the direction on that commit. proposal: the change has a proposed Change Card.")
	Enum("brief_saved", "reading", "recheck", "proposal")
})

// WorkspaceChange identifies one change and its current stage of work.
var WorkspaceChange = Type("WorkspaceChange", func() {
	Description("One saved change as seen from the project workspace.")
	Extend(ProposalDrawingReview)
	Attribute("change_id", String, "Server-issued identifier used to open the brief or evaluated Change Card.")
	Attribute("summary", String, "The brief's first line or the evaluated change's plain-English summary.")
	Attribute("state", ChangeStage, "Current stage of the saved change.")
	Attribute("request_revision", String, "The proposed revision when state is proposal.")
	Attribute("review_recovery", ReviewRecovery, "How to recover the incomplete review for the exact proposal at request_revision.")
	Attribute("separate_repair", func() {
		Description("The current step of the accepted drawing review linked to this feature proposal. Absent when this proposal has no accepted linked review.")
	})
	Attribute("deferral", ProposalDeferral, "Work status for this exact proposal when the owner keeps it for later.")
	Attribute("delivery", BriefDelivery, "Notification state for a request saved during repository setup.")
	Attribute("actions", BriefActions, "What the owner can do now with this change from Work: for a saved request, what its page offers; for a proposal in first use, only the start its request's page also offers.")
	Required("change_id", "summary", "state", "actions")
})

// ProposalDeferral describes a proposal the owner kept for later.
var ProposalDeferral = Type("ProposalDeferral", func() {
	Description("A proposal kept for later, with the questions the owner can answer in Work and its current Agreement readiness.")
	Attribute("question_keys", ArrayOf(String), "Decision keys and ambiguity IDs still available to answer on this proposal. An empty list means there are no open questions.")
	Attribute("agreement_ready", Boolean, "Whether ordinary Agreement can proceed on the kept proposal without a review waiver.")
	Required("question_keys", "agreement_ready")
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

// UnreadableSubject names the kind of saved state Highbay could not read.
var UnreadableSubject = Type("UnreadableSubject", String, func() {
	Description("The saved state Highbay could not read. request: one saved request, with its text and its design. build_history: the project's one record of open, merged and set aside builds.")
	Enum("request", "build_history")
})

// UnreadableRecovery names the one way to go on without the unreadable state.
var UnreadableRecovery = Type("UnreadableRecovery", String, func() {
	Description("What the project owner can do about saved state Highbay could not read. retry: a file could not be opened this time and may open later, so read it again; nothing was removed. reset_project: a saved design, the text of a request that has a design, or the build history is damaged, missing or saved by another Highbay version, and it can stop later design checks and builds until the owner runs highbay reset in the project folder. new_request: the submitted text of a request without a design is damaged or missing, and only that request is lost, so send it again as a new request.")
	Enum("retry", "reset_project", "new_request")
})

// UnreadableWorkspaceChange reports saved state that could not be read.
var UnreadableWorkspaceChange = Type("UnreadableWorkspaceChange", func() {
	Description("A saved request or the project's build history that Highbay could not read, with the way to go on. A request is named when the project owner's readable brief or its Change Card proves which one it is; the build history names no request.")
	Attribute("subject", UnreadableSubject, "What could not be read.")
	Attribute("recovery", UnreadableRecovery, "What the project owner can do about it.")
	Attribute("change_id", String, "Identifier of the unreadable request, when its brief or Change Card establishes it.")
	Attribute("summary", String, "First line of the request's submitted text, when that text can be read.")
	Required("subject", "recovery")
})

// UnreadableSavedState is the error of a read that one unreadable saved file
// keeps closed. It names the file and its step as the workspace does.
var UnreadableSavedState = Type("UnreadableSavedState", func() {
	Description("Highbay could not read a saved file that this read needs. Nothing was changed.")
	Attribute("name", String, "Error name.", func() { Meta("struct:error:name") })
	Attribute("message", String, "What could not be read and what to do about it.")
	Attribute("state", UnreadableWorkspaceChange, "The saved request or build history that could not be read, with the way to go on.")
	Required("name", "message", "state")
})

// WorkspaceOpenBuild identifies the open build and its accepted target.
var WorkspaceOpenBuild = Type("WorkspaceOpenBuild", func() {
	Description("The exact open build, its accepted target and progress on its service slices.")
	Extend(OpenBuildSummary)
	Attribute("target_progress", BuildTargetProgress, "Accepted target the owner sees before adding agreements or pausing build work.")
	Attribute("checked_slices", Int, "The number of service slices whose checks passed; omitted when the build has no service slices.", func() { Minimum(0) })
	Attribute("total_slices", Int, "The number of service slices in this build; omitted when the build has no service slices.", func() { Minimum(1) })
})

// ReviewRecovery identifies the next available action for an incomplete review.
var ReviewRecovery = Type("ReviewRecovery", func() {
	Description("The project owner can retry the exact review when the Skeptic stopped, or check the current reviewer's connection when Highbay observes it is not connected to Project channel.")
	OneOf("action", "The currently available recovery for this review.", func() {
		TypeName("ReviewRecoveryAction")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("retry", OwedProposalReview)
		Attribute("reconnect", ReviewerConnection)
	})
	Required("action")
})

// OwedProposalReview names the review to leave pending while a Skeptic starts.
var OwedProposalReview = Type("OwedProposalReview", func() {
	Description("The exact proposal review the owner can retry starting without changing the proposal or its Agreement.")
	Attribute("review_id", ReviewID, "Review waiting for the Skeptic's report.")
	Required("review_id")
})

// ReviewerConnection asks the owner to check the current reviewer's session.
var ReviewerConnection = Type("ReviewerConnection", func() {
	Description("Highbay observed that the current Skeptic session is not connected to Project channel. Check the Skeptic's terminal in Agents or the current Skeptic session, and connect it to Project channel.")
})

// WorkspaceProposal identifies a saved proposal by change and revision.
var WorkspaceProposal = Type("WorkspaceProposal", func() {
	Description("A saved change proposal identified by its exact revision.")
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

// WorkspaceServiceStartup identifies the startup review or retry the owner can open in Build.
var WorkspaceServiceStartup = Type("WorkspaceServiceStartup", func() {
	Description("Service startup on the current build needs the project owner to review its setup or address a failure before retrying.")
	Attribute("target_id", BuildTargetID, "The exact open build target whose Verify detail shows the startup request.")
	Attribute("action", String, "Review means the owner can approve a proposed setup. Retry means startup failed on the current verification inputs and the owner can address the failure and run verification again.", func() {
		Enum("review", "retry")
	})
	Required("target_id", "action")
})

// WorkspaceAttention carries one actual request for the user's attention.
var WorkspaceAttention = Type("WorkspaceAttention", func() {
	Description("One request for the project owner's attention.")
	OneOf("request", "The proposal waiting for Agreement or an architecture choice, incomplete review to retry, design question, Design update, agent request, person question, working copy review, service startup review or retry, or passing verdict.", func() {
		TypeName("WorkspaceRequest")
		Attribute("proposal", WorkspaceProposal)
		Attribute("question", WorkspaceQuestion)
		Attribute("design_update", WorkspaceDesignUpdate)
		Attribute("agent", WorkspaceAgentRequest)
		Attribute("working_copy_review", WorkspaceWorkingCopyReview)
		Attribute("service_startup", WorkspaceServiceStartup)
		Attribute("person_question", PersonQuestionRequest)
		Attribute("verdict", WorkspaceVerdict)
		Attribute("review_recovery", WorkspaceProposal, "Open this exact proposal's Overview to recover its incomplete review.")
	})
	Required("request")
})

// CurrentDesignSource identifies the committed design and its saved diagram arrangement.
var CurrentDesignSource = Type("CurrentDesignSource", func() {
	Description("The committed source, local diagram layout and verification state displayed in Current design.")
	Attribute("commit", RepositoryCommit, "Commit that supplies the project's authored design and documents.")
	Attribute("layout_version", String, "Changes when the project's diagram/layout.json may have changed. It tells the page to read Current design again and does not identify the file's content.")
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
	Description("Highbay could not confirm that the commands of this test report's check, or of the preparation of the required tests, ended. The owner checks the host that ran them, then confirms with confirm_check_stopped before Highbay can use the Tester copy again.")
	Attribute("op_id", String, "The operation ID for confirm_check_stopped and for finding the server trace.", func() {
		Pattern("^[0-9a-f]{32}$")
	})
	Attribute("build_number", Int, "The numbered Build whose Tester report was being checked or whose tests were being prepared.", func() { Minimum(1) })
	Attribute("report_number", Int, "The Tester's report that started the check, or 0 when the operation was preparing the required tests before the first report.", func() { Minimum(0) })
	Attribute("started_at", String, "When Highbay admitted the operation, before starting its commands. A program that started earlier is not one of its commands.", func() { Format(FormatDateTime) })
	Attribute("confirmation", String, "What confirming does now, derived on every read. fresh_report: the Tester can submit a fresh report. prepare_tests: Highbay gives the Tester its assignment again and prepares the required tests on this build. resume_first: the build is paused, and confirm_check_stopped refuses until the owner resumes it. release_copy: the operation belongs to an earlier target, attempt or build; confirming only releases the Tester copy.", func() {
		Enum("fresh_report", "prepare_tests", "resume_first", "release_copy")
	})
	Required("op_id", "build_number", "report_number", "started_at", "confirmation")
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

// WorkingCopyUpdate identifies a Builder or Tester working copy review.
var WorkingCopyUpdate = Type("WorkingCopyUpdate", func() {
	Description("The open review of a Builder or Tester working copy. An accepted hold stays available after the build that started it closes.")
	Attribute("id", WorkingCopyUpdateID, "The saved working copy review to open.")
	OneOf("role", "The assignment whose working copy is held.", func() {
		TypeName("WorkingCopyAssignment")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("builder", BuilderCopyAssignment, "The Builder assigned to a service.")
		Attribute("test_writer", TesterCopyAssignment, "The Tester assigned to the build.")
	})
	Attribute("folder", String, "Repository-relative folder holding the working copy.")
	OneOf("subject", "The saved reason the person can review this working copy.", func() {
		TypeName("WorkingCopyReviewSubject")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("branch_update", WorkingCopyBranchUpdate, "The working copy stopped while being updated on its branch.")
		Attribute("missing_setup_copy", MissingSetupWorkingCopy, "Build setup found the working copy missing while Git still registered it.")
	})
	Attribute("busy", Boolean, "The working copy is in use. The owner can check when the operation ends.")
	Required("id", "role", "folder", "subject", "busy")
})

// WorkingCopyBranchUpdate identifies the branch of an interrupted update.
var WorkingCopyBranchUpdate = Type("WorkingCopyBranchUpdate", func() {
	Description("The branch the Builder or Tester was on when Highbay accepted the interrupted update.")
	Attribute("branch", String, "Name of the branch Highbay was updating.", func() { MinLength(1) })
	Required("branch")
})

// MissingSetupWorkingCopy identifies the build setup that found a copy missing.
var MissingSetupWorkingCopy = Type("MissingSetupWorkingCopy", func() {
	Description("The working copy was missing when the owner’s build was being prepared. The setup stop is reviewable before the owner accepts a hold.")
	Attribute("target_id", BuildTargetID, "The target setup that found the working copy missing.")
	Attribute("state", String, "Offered when the open setup awaits a recovery decision, held_for_setup when an accepted hold blocks the open setup, or held when the review remains open independently of setup.", func() {
		Enum("offered", "held_for_setup", "held")
	})
	Required("target_id", "state")
})

// WorkingCopyUpdateID identifies one saved working copy review.
var WorkingCopyUpdateID = Type("WorkingCopyUpdateID", String, func() {
	Description("Identity of one recorded Builder or Tester working copy review.")
	Pattern("^[0-9a-f]{32}$")
})

// WorkingCopyPreparationID identifies a stopped attempt awaiting owner review.
var WorkingCopyPreparationID = Type("WorkingCopyPreparationID", String, func() {
	Description("Identifies an earlier restoration attempt that stopped before completion.")
	Pattern("^[0-9a-f]{32}$")
})

// WorkingCopyPreparation identifies an earlier stopped attempt the owner can inspect.
var WorkingCopyPreparation = Type("WorkingCopyPreparation", func() {
	Description("An earlier stopped restoration attempt and its located folder path when Highbay finds one. Highbay never moves or deletes this folder.")
	Attribute("id", WorkingCopyPreparationID, "The stopped attempt covered by this review.")
	Attribute("folder", String, "A local folder matching the stopped attempt’s recorded name, when Highbay locates one.", func() { MinLength(1) })
	Required("id")
})

// WorkingCopyUpdateReview reports what the owner can safely do with a copy.
var WorkingCopyUpdateReview = Type("WorkingCopyUpdateReview", func() {
	Description("Read-only inspection of an open working copy review. For a branch update, files lists the earlier recorded committed comparison. When a missing copy has a verified Git staging source, setup_source carries its staged comparison separately. review_version binds every displayed fact for resolve_working_copy_update and restore_missing_working_copy. Inspecting changes no files or branch.")
	Attribute("status", String, "The action the owner can take now or the condition keeping the working copy held.", func() {
		Enum(
			"ready_to_finish", "ready_to_restore", "ready_to_release", "ready_to_release_report_again",
			"ready_to_recreate", "ready_to_release_deleted", "ready_to_release_moved",
			"restore_blocked", "mixed", "paused", "copy_replaced", "busy",
			"git_index_locked", "evidence_missing", "registration_gone", "registration_changed",
			"branch_in_use", "registration_locked", "staged_state_unusable", "recreation_unsupported",
			"needs_reconciliation", "inspection_incomplete", "waiting_for_tester_check",
		)
	})
	Attribute("review_version", WorkingCopyReviewVersion, "Opaque version binding this review’s hold, active build placement, report state, Git state, and stopped-attempt evidence. Send this exact value when resolving or restoring.")
	Attribute("previous_preparation", WorkingCopyPreparation, "An earlier stopped attempt shown to the project owner while the working copy is held.")
	Attribute("setup_source", WorkingCopySetupSource, "The verified Git commit and staged files currently read from Git’s index (for missing-copy restoration or staged-change inspection on a present copy), paged independently of any earlier committed comparison.")
	Attribute("reconciliation", WorkingCopyReconciliation, "The changes, commits, branch, report, or entries the owner must review or reconcile before releasing a copy.")
	Attribute("branch_in_use_reason", String, "The observed external working copy holding this slot’s reserved branch and the owner’s next step, set when status is branch_in_use.", func() { MinLength(1) })
	Attribute("files", ArrayOf(WorkingCopyUpdateFile), "The requested page of paths changed between the recorded commits of a branch update. Empty for a missing setup copy.")
	Attribute("comparison_available", Boolean, "Whether the earlier committed comparison of a branch update is available for inspection.")
	Attribute("offset", Int, "Number of paths preceding this page in the earlier committed comparison.", func() { Minimum(0) })
	Attribute("total_paths", Int, "Number of known affected tracked paths across all pages of the earlier committed comparison.", func() { Minimum(0) })
	Attribute("previous_page", WorkingCopyReviewPage, "Use this value to return to the preceding page of the earlier committed comparison.")
	Attribute("next_page", WorkingCopyReviewPage, "Use this value to read the next page of the earlier committed comparison.")
	Required("status", "review_version", "files", "comparison_available", "offset", "total_paths")
})

// WorkingCopySetupSource identifies the live staged Git source available to restore.
var WorkingCopySetupSource = Type("WorkingCopySetupSource", func() {
	Description("The working copy’s checked-out commit and verified staging area read from Git now. Its paged file listing stays independent of any earlier committed branch-update comparison.")
	Attribute("commit", String, "The commit this working copy has checked out.", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
	})
	Attribute("branch", String, "The checked-out local branch. Absent when the working copy is detached.", func() { MinLength(1) })
	Attribute("staged_edits", Boolean, "Whether Git’s staged files differ from the checked-out commit. Restored staged edits keep the copy held.")
	Attribute("files", ArrayOf(WorkingCopyUpdateFile), "The requested page of staged file differences between commit and the verified Git index.")
	Attribute("offset", Int, "Number of staged paths preceding this page.", func() { Minimum(0) })
	Attribute("total_paths", Int, "Total number of staged differences in this verified comparison.", func() { Minimum(0) })
	Attribute("previous_page", WorkingCopyReviewPage, "Use this value in staged_page to return to the preceding page of the same staged comparison.")
	Attribute("next_page", WorkingCopyReviewPage, "Use this value in staged_page to read the next page of the same staged comparison.")
	Required("commit", "staged_edits", "files", "offset", "total_paths")
})

// WorkingCopyReconciliation describes what keeps a present working copy held.
var WorkingCopyReconciliation = Type("WorkingCopyReconciliation", func() {
	Description("Work, ignored files, branch mismatch, newer or unrelated commits, another pending report, or unchecked entries that prevent release.")
	Attribute("reason", String, "What Highbay found in the working copy or open build.", func() {
		Enum(
			"changed_files", "ignored_files", "unchecked_files", "unkept_commit",
			"other_branch", "later_commits", "unrelated_commits", "different_report", "additional_entries",
		)
	})
	Attribute("branch", String, "The local branch currently checked out when reason is other_branch, later_commits, or unrelated_commits.", func() { MinLength(1) })
	Attribute("paths", ArrayOf(String), "Examples of affected paths, escaped for display. An empty list means no example path is available.")
	Required("reason", "paths")
})

// WorkingCopyReviewVersion identifies the exact Git and saved build evidence.
var WorkingCopyReviewVersion = Type("WorkingCopyReviewVersion", String, func() {
	Description("Opaque version of a working copy review, used to refuse an action if the reviewed Git or build facts changed.")
	Pattern("^[0-9a-f]{64}$")
})

// WorkingCopyReviewPage identifies one page of a reviewed comparison.
var WorkingCopyReviewPage = Type("WorkingCopyReviewPage", String, func() {
	Description("Opaque position in one working copy review. Pass the value returned by the adjacent page.")
	Pattern("^[A-Za-z0-9_-]+$")
	MaxLength(128)
})

// WorkingCopyReviewFileKey identifies one path in a reviewed comparison.
var WorkingCopyReviewFileKey = Type("WorkingCopyReviewFileKey", String, func() {
	Description("Opaque key from a working copy review’s file listing. It selects the file and, for staged files, the exact reviewed versions.")
	Pattern("^[A-Za-z0-9_-]+$")
	MaxLength(8192)
})

// WorkingCopyUpdateFile addresses a changed path in a working copy review.
var WorkingCopyUpdateFile = Type("WorkingCopyUpdateFile", func() {
	Description("A path that differs in the reviewed Git versions. The key opens the versions from the same review.")
	Attribute("key", WorkingCopyReviewFileKey, "The key selecting this file in the reviewed comparison.")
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
	Attribute("ready_proposals", ArrayOf(WorkspaceProposal), "Proposals available for agreement, including explicit review waivers and deferred proposals, newest original brief submission first, with ties by change ID.")
	Attribute("ready_agreements", ArrayOf(BuildAgreement), "Exact ordered agreements currently eligible to add. A caller can submit a prefix of this list.")
	Attribute("waiting_agreements", ArrayOf(BuildAgreement), "Saved agreements outside the current build that are waiting to enter a build.")
	Attribute("preparing_agreements", ArrayOf(BuildAgreement), "Saved waiting agreements the Architect is checking against the project after a merge.")
	Attribute("waiting_agreement_details", WaitingAgreementDetails, "The exact waiting agreements that affect build order or approval.")
	Attribute("set_aside_agreements", ArrayOf(BuildAgreement), "Current agreements set aside by the owner, at most one per request, including the revisions to name to restore them.")
	Attribute("checkable_merges", ArrayOf(BuildTarget), "Merged targets whose agreements changed no service and whose checks can run again. Empty while a build is open.")
	Attribute("agreement_summaries", ArrayOf(AgreedChangeSummary), "Saved titles for the exact agreements shown by this read.")
	Attribute("merged", ArrayOf(MergedChange), "Agreed changes whose passing result is present in the project branch, newest landing first, with ties by change ID.")
	Attribute("has_current_design", Boolean, "Offers Current design after the first merge or when a committed Golden Path design already declares services.")
	Attribute("current_design_source", CurrentDesignSource, "Source read by Current design when the checked-out workspace has a commit.")
	Attribute("waiting", ArrayOf(WorkspaceAttention), "Actual requests requiring the project owner's attention, drawn from readable project state. Open person questions appear in the order they were asked.")
	Attribute("unreadable", ArrayOf(UnreadableWorkspaceChange), "Saved requests, and the project's build history, that could not be read. While the build history is listed here, ready_agreements is empty: Highbay can't tell which agreements are already built.")
	Attribute("open_build", WorkspaceOpenBuild, "The build that currently accepts work, including its newest target.")
	Attribute("target_branch", String, "The checked-out local branch for the open build, absent when unavailable.")
	Attribute("target_branch_commit", String, "Commit at the tip of the checked-out branch in this workspace read. Send it when approving or retrying a merge.", func() { Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$") })
	Attribute("initializing_phase", String, "What project initialization is doing now, absent when it is idle.")
	Attribute("adoption", WorkspaceAdoption, "Repository setup during first use, until a change lands on the project. Absent once the project is initialized or a change has landed, and while initialization is active. A migration the first merge left pending shows its own checks in migration.recovery.")
	Attribute("test_repair", TestRepair, "Saved baseline test repair when the owner has started one.")
	Attribute("discarded_repairs", ArrayOf(DiscardedRepair), "Discarded repairs and legacy cleanups retained for this owner. Empty when there are no retained attempts.")
	Attribute("tester_check_recovery", TesterCheckRecovery, "The acceptance-test check awaiting the owner's confirmation. It can outlive the Build that started it.")
	Attribute("working_copy_updates", ArrayOf(WorkingCopyUpdate), "Updates holding their Builder or Tester copy. An empty list means no update holds a copy.")
	Attribute("migration", RepositoryMigration, "The migration holding a saved feature, including its cleanup decision when the migration lands.")
	Required("version", "team", "activity", "designing", "ready_proposals", "ready_agreements", "waiting_agreements", "preparing_agreements",
		"waiting_agreement_details", "set_aside_agreements", "checkable_merges", "agreement_summaries", "merged", "has_current_design", "waiting", "unreadable",
		"working_copy_updates", "discarded_repairs")
})
