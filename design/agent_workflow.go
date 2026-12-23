// This file declares guide-to-browser handoff and the user's approved merge.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// OpenViewsResult returns the browser handoff outcome and the project's Chorus coordinates.
var OpenViewsResult = Type("OpenViewsResult", func() {
	Description("Result of opening Highbay's browser workspace, including the project's Chorus team, channel, and guide handle so an attached guide session can join Chorus in one step.")
	Attribute("opened", Boolean, "Whether the browser opener completed successfully.")
	Attribute("message", String, "Safe handoff result without a URL or credential.")
	Attribute("team", String, "Stable Chorus swarm name for this project.")
	Attribute("channel", String, "Primary Chorus #channel for this project (for example #ops-8f3a1c902b4e).")
	Attribute("handle", String, "Registered Chorus handle for this project's guide (empty when no guide is registered yet).")
	Required("opened", "message", "team", "channel", "handle")
})

// agentWorkflowMethods keeps browser credentials inside their project owner.
func agentWorkflowMethods() {
	Method("open_views", func() {
		Description("Open Highbay's browser workspace at the user's request and return the project's Chorus team, #channel, and guide handle. The project owner mints and opens the private browser link locally; no browser credential is returned to the caller.")
		Result(OpenViewsResult)
		Tool("open_views", "Open Highbay's browser workspace for the user and return team, channel, and handle so you can join the project's Chorus channel immediately. No browser URL or credential is returned.")
		HTTP(func() { POST("/views/open"); Response(StatusOK) })
	})
	Method("merge_change", func() {
		Description("Merge the user's current live-approved candidate and accepted tests into the clean checked-out local project branch the page showed. The page calls it to retry after approve_and_merge saved the approval but the merge was refused. Rechecks approval, report and build identity, and that the destination and complete tree still match the comparison, before mutation. On failure restores the original branch and tracked state while preserving untracked files. After success stops only the merged build's workers and prepares waiting agreements against the new project commit. Repeating the exact already-taken approval is safe.")
		Payload(MergeChangePayload)
		Result(MergedBranch)
		Error("not_found", ErrorResult, "The owned Change Card does not exist.")
		Error("not_approved", ErrorResult, "The current live approval, verification report or open build does not match this request.")
		Error("branch_changed", ErrorResult, "The checked-out branch or its tip changed before integration; the message names the expected and observed values. Review the destination again before merging.")
		Error("detached_head", ErrorResult, "Check out a local branch before merging.")
		Error("dirty_worktree", ErrorResult, "Commit or remove tracked changes before merging; untracked files may remain.")
		Error("merge_conflict", ErrorResult, "Git could not merge the approved commits; the original tracked state was restored, or the error reports that restoration failed. When another Git operation switched or moved the branch during the merge, nothing is undone, so that operation's work is kept, and the error says what was merged.")
		Error("working_copy_busy", ErrorResult, "A project operation currently owns a working-copy turn; try again when it finishes.")
		Error("stale_merge_review", ErrorResult, "The selected comparison changed. Reopen Review changes before merging.")
		Error("unavailable", ErrorResult, "Highbay could not read the pending merge comparison.")
		HTTP(func() {
			POST("/changes/{change_id}/merge")
			Response(StatusOK)
			Response("stale_merge_review", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
			Response("not_found", StatusNotFound)
			Response("not_approved", StatusConflict)
			Response("branch_changed", StatusConflict)
			Response("detached_head", StatusConflict)
			Response("dirty_worktree", StatusConflict)
			Response("merge_conflict", StatusConflict)
			Response("working_copy_busy", StatusConflict)
		})
	})
	Method("approve_and_merge", func() {
		Description("The user's one final action on a passed result of the open build: record the Checkpoint 5 approval exactly as approve_merge does, then merge the approved candidate and accepted tests into the destination of the selected comparison exactly as merge_change does. Approval refusals return before anything is saved. Once the approval is saved, the merge runs to completion on the server even if the browser disconnects; when the merge is refused, the approval stays saved and the merge's refusal is returned, so the page shows the result as approved with the merge blocked and retries with merge_change. After a merge, only the merged build's workers stop, and Highbay prepares waiting agreements against the new project commit.")
		Payload(ApproveAndMergePayload)
		Result(MergedBranch)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Error("conflict", ErrorResult, "The Change Card is not confirmed, its request_revision does not match, or the accepted tests changed while approving; read the current revision with get_change.")
		Error("no_build", ErrorResult, "Without stored verification settings: the change's revision in force was not built with a test writer, so no tests are accepted for it.")
		Error("tests_not_accepted", ErrorResult, "Without stored verification settings: Highbay has not accepted the tests of the change's build. The message names the test writer's state and who acts.")
		Error("unprocessable", ErrorResult, "The verification report did not pass or does not match the Change Card, the chosen tests' commit, or (when promotion settings are configured) the promotion target's staged binary digests.")
		Error("not_implemented", ErrorResult, "This control plane has no verification configuration bound to it.")
		Error("build_branch_mismatch", ErrorResult, "The run's candidate is no longer on the build's branch, or that branch now holds another build's work: the builder verifies again, then the user approves that run.")
		Error("not_approved", ErrorResult, "The approval was saved, but the open build or approval changed before the merge; review the current result.")
		Error("branch_changed", ErrorResult, "The approval was saved, but the checked-out branch or its tip changed before integration; the message names the expected and observed values.")
		Error("detached_head", ErrorResult, "The approval was saved, but the project has a detached HEAD; check out a local branch and merge again.")
		Error("dirty_worktree", ErrorResult, "The approval was saved, but tracked changes block the merge; commit or remove them and merge again.")
		Error("merge_conflict", ErrorResult, "The approval was saved, but Git could not merge the approved commits; the original tracked state was restored, or the error reports that restoration failed. When another Git operation switched or moved the branch during the merge, nothing is undone, so that operation's work is kept, and the error says what was merged.")
		Error("working_copy_busy", ErrorResult, "The approval was saved, but a project operation owns a working-copy turn; merge again when it finishes.")
		Error("stale_merge_review", ErrorResult, "The selected comparison changed. Reopen Review changes before merging.")
		Error("unavailable", ErrorResult, "Highbay could not read the pending merge comparison.")
		HTTP(func() {
			POST("/changes/{change_id}/approve-and-merge")
			Response(StatusOK)
			Response("stale_merge_review", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("no_build", StatusConflict)
			Response("tests_not_accepted", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("not_implemented", StatusNotImplemented)
			Response("build_branch_mismatch", StatusConflict)
			Response("not_approved", StatusConflict)
			Response("branch_changed", StatusConflict)
			Response("detached_head", StatusConflict)
			Response("dirty_worktree", StatusConflict)
			Response("merge_conflict", StatusConflict)
			Response("working_copy_busy", StatusConflict)
		})
	})
}

// MergeChangePayload selects the owner's exact approved merge comparison.
var MergeChangePayload = Type("MergeChangePayload", func() {
	Description("The approved verification run and exact comparison the owner is ready to merge.")
	mergeDecisionAttributes()
})

// ApproveAndMergePayload selects the exact comparison to approve and merge.
var ApproveAndMergePayload = Type("ApproveAndMergePayload", func() {
	Description("The passed verification run and exact comparison the owner wants to approve and merge.")
	mergeDecisionAttributes()
})

// mergeDecisionAttributes derives the Git and report inputs on the server.
func mergeDecisionAttributes() {
	Attribute("change_id", String, "Change that owns the selected run.", func() { MinLength(1) })
	Attribute("run_id", String, "Verified run opened in Validate.", func() { MinLength(1) })
	Attribute("review_id", MergeReviewID, "Exact prepared comparison the person can inspect before merging.")
	Required("change_id", "run_id", "review_id")
}

// BranchCommit names an exact observation of a local branch commit.
var BranchCommit = Type("BranchCommit", func() {
	Description("A local project branch and the exact commit Highbay observed on it.")
	Attribute("branch", String, "Local Git branch name.", func() { MinLength(1) })
	Attribute("head_commit", String, "Full commit ID on that branch.", func() { Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$") })
	Required("branch", "head_commit")
})

// MergedBranch reports where the approved work landed.
var MergedBranch = Type("MergedBranch", func() {
	Description("The exact result landed by an approved build target and the commit that integrated it.")
	Extend(BranchCommit)
	Attribute("target_id", BuildTargetID, "Exact target landed by the merge.")
	Attribute("run_id", String, "Verification run whose approved result landed.", func() { MinLength(1) })
	Attribute("merged_agreements", ArrayOf(AgreedChangeSummary), "Agreements landed together, in build order.", func() { MinLength(1) })
	Attribute("design_doc_path", String, "Repository-relative path of the system design document updated by the merge. Highbay uses docs/design/index.md when it is a regular file, or the only regular Markdown file at the top of docs/design/. The result omits the path when neither identifies a document.", func() { MinLength(1) })
	Required("target_id", "run_id", "merged_agreements")
})
