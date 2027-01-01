// This file declares the Design updates a change owner can save and review.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// DesignTextOrigin declares which exact words an edit started from.
var DesignTextOrigin = Type("DesignTextOrigin", func() {
	Description("The saved revision or previously accepted edit that supplied the document's text.")
	OneOf("from", "Select the recorded source of the original text.", func() {
		TypeName("DesignTextSource")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("revision", func() {
			Description("The evaluated revision from which the document was opened.")
			Attribute("request_revision", String, "Exact Change Card revision.", func() { MinLength(1) })
			Required("request_revision")
		})
		Attribute("update", func() {
			Description("The accepted words of an earlier edit to the same document.")
			Attribute("update_id", String, "Identifier of the accepted edit.", func() { MinLength(1) })
			Required("update_id")
		})
	})
	Required("from")
})

// DesignUpdateAttention describes a queued edit which needs the user's input.
var DesignUpdateAttention = Type("DesignUpdateAttention", func() {
	Description("An edit the Architect could not apply without the person's input.")
	OneOf("attention", "The reason the queue is waiting for a specific response.", func() {
		TypeName("DesignUpdateObstacle")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("conflict", DesignOverlapReview)
		Attribute("conflict_unavailable", DesignOverlapUnavailable)
		Attribute("opened_question", func() {
			Description("The Architect opened a question the person must answer before the edit can proceed.")
			Attribute("question_id", String, "Identifier of the question on this change.", func() { MinLength(1) })
			Attribute("prompt", String, "Plain-English question the person needs to answer.", func() { MinLength(1) })
			Required("question_id", "prompt")
		})
		Attribute("cannot_apply", func() {
			Description("A constraint prevents applying the edit as supplied, such as a newer proposal published before a restore could start.")
			Attribute("reason", String, "Plain-English reason and the step that can make progress.")
			Required("reason")
		})
	})
	Required("attention")
})

// DesignUpdatePending indicates that the Architect has yet to take the saved edit.
var DesignUpdatePending = Type("DesignUpdatePending", func() {
	Description("The edit is saved and waiting for its turn.")
})

// DesignUpdateApplying indicates that the Architect is working on the edit.
var DesignUpdateApplying = Type("DesignUpdateApplying", func() {
	Description("The Architect is applying the edit in an isolated draft.")
})

// DesignUpdateNotApplied retains an input that had no effect on the kept design.
var DesignUpdateNotApplied = Type("DesignUpdateNotApplied", func() {
	Description("The input had no effect on the kept design. The person kept the Architect's version of an overlapping edit, or declined a proposal whose decisions are absent from the kept design.")
})

// DesignUpdateCancelled indicates that a saved update ended without a revision.
var DesignUpdateCancelled = Type("DesignUpdateCancelled", func() {
	Description("The update ended before producing a revision because the person cancelled it, withdrew their request, or declined a proposal while the update was based on one newer than the agreed design.")
})

// DesignAnswer holds the exact choice accepted for a Decision.
var DesignAnswer = Type("DesignAnswer", func() {
	Description("The Decision and option label or custom words the person asked the Architect to use.")
	Attribute("decision_key", String, "Decision whose answer will change.", func() { MinLength(1) })
	Attribute("answer", String, "The person's exact answer.", func() { Pattern(nonBlank) })
	Attribute("selection", String, "Whether the person selected an option or entered words.", func() {
		Enum("selected_option", "custom_answer")
	})
	Attribute("seen_revision", String, "Exact proposal that defined the question and choices when the person answered.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Required("decision_key", "answer", "selection", "seen_revision")
})

// AcceptedDecisionAnswer identifies the choice shown by one answer receipt.
var AcceptedDecisionAnswer = Type("AcceptedDecisionAnswer", func() {
	Description("The exact choice the owner reads before replacing an answer in a Design update.")
	Attribute("seen_revision", String, "Proposal the owner read when this choice was accepted.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	OneOf("choice", "The accepted option, words, or response for the addressed Decision.", func() {
		TypeName("AcceptedDecisionChoice")
		Attribute("selected_option", String, "Exact accepted option label.", func() { Pattern(nonBlank) })
		Attribute("custom_answer", String, "Exact accepted words.", func() { Pattern(nonBlank) })
		Attribute("commitment_action", String, "Whether the owner kept or removed the earlier Story commitment.", func() {
			Enum("keep", "remove")
		})
		Attribute("question_action", String, "Whether the owner kept or removed the earlier Change Card answer.", func() {
			Enum("keep", "remove")
		})
		Attribute("question_answer", String, "Exact replacement words accepted for an earlier Change Card question.", func() {
			Pattern(nonBlank)
		})
	})
	Required("seen_revision", "choice")
})

// AnswerChangeConflict shows the accepted choice when the owner's edit is stale.
var AnswerChangeConflict = Type("AnswerChangeConflict", func() {
	Description("A saved answer must be reviewed before replacing it. The update keeps its current choice.")
	Attribute("name", String, "Error name.", func() { Meta("struct:error:name") })
	Attribute("message", String, "Why the replacement was refused and what to review before trying again.")
	Attribute("update_id", String, "Design update whose receipt shows the currently accepted answer.", func() { MinLength(1) })
	Attribute("decision_key", String, "Exact Decision to review in the receipt.", func() { MinLength(1) })
	Attribute("current_answer", AcceptedDecisionAnswer, "Accepted choice now saved for the addressed Decision.")
	Required("name", "message", "update_id", "decision_key", "current_answer")
})

// RetainQuestionAnswer asks the Architect to restore the earlier answer.
var RetainQuestionAnswer = Type("RetainQuestionAnswer", func() {
	Description("Restore the earlier answer on its saved question ID.")
})

// DropAnsweredQuestion records the person's approval to drop that question.
var DropAnsweredQuestion = Type("DropAnsweredQuestion", func() {
	Description("Keep the question out of the proposal.")
})

// RetainExample asks the Architect to restore the earlier acceptance example.
var RetainExample = Type("RetainExample", func() {
	Description("Restore the earlier acceptance example exactly as agreed.")
})

// AcceptExampleChange records the person's approval of the proposal's example change.
var AcceptExampleChange = Type("AcceptExampleChange", func() {
	Description("Let the proposal keep its edited example, or keep the agreed example out of the proposal when it drops it.")
})

// RetainPreservedBehavior asks the Architect to restore the earlier preserved behavior.
var RetainPreservedBehavior = Type("RetainPreservedBehavior", func() {
	Description("Restore the earlier preserved behavior exactly as agreed.")
})

// AcceptPreservedChange records the person's approval to drop the earlier preserved behavior.
var AcceptPreservedChange = Type("AcceptPreservedChange", func() {
	Description("Let the proposal leave the earlier preserved behavior out.")
})

// DesignChangeScope identifies the proposal as a whole.
var DesignChangeScope = Type("DesignChangeScope", func() {
	Description("Change the overall scope of the proposal.")
})

// DesignChangeSubject identifies the part of a saved proposal the person wants changed.
var DesignChangeSubject = Type("DesignChangeSubject", func() {
	Description("The proposal or one of its evaluated Flow items that the person wants the Architect to change.")
	OneOf("target", "The subject selected in the proposal.", func() {
		TypeName("DesignChangeTarget")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("scope", DesignChangeScope)
		Attribute("flow", func() {
			Description("Change an evaluated Flow in the proposal.")
			Attribute("flow_key", String, "Stable key of the Flow the person saw.", func() { MinLength(1) })
			Required("flow_key")
		})
		Attribute("step", func() {
			Description("Change one evaluated step in a Flow, including its assumptions.")
			Attribute("flow_key", String, "Stable key of the Flow holding the step.", func() { MinLength(1) })
			Attribute("step_key", String, "Key of the step within the Flow.", func() { MinLength(1) })
			Required("flow_key", "step_key")
		})
		Attribute("example", func() {
			Description("Change one evaluated Example of a Flow.")
			Attribute("flow_key", String, "Stable key of the Flow holding the Example.", func() { MinLength(1) })
			Attribute("example_key", String, "Key of the Example within the Flow.", func() { MinLength(1) })
			Required("flow_key", "example_key")
		})
	})
	Required("target")
})

// ProposalSource identifies the committed project and earlier designs the
// owner chose for a new proposal.
var ProposalSource = Type("ProposalSource", func() {
	Description("Project commit and earlier designs the owner chose to add or replace before evaluation.")
	Attribute("project_commit", RepositoryCommit, "Exact project commit the Architect will use.")
	Attribute("earlier_revisions", ArrayOfRequired(ChangeRevision), "Exact additions and replacements in the proposal's design order. An empty list keeps the earlier designs the proposal already used.")
	Required("project_commit", "earlier_revisions")
})

// designUpdateEdits defines the accepted inputs and the kinds shown in activity.
var designUpdateEdits = []struct {
	// name is the input kind recorded when a person saves an update.
	name string
	// define describes that input's exact saved fields.
	define func()
}{
	{"change_request", func() {
		Description("The change the person requested in the proposal they were reviewing.")
		Attribute("subject", DesignChangeSubject, "The part of the proposal the person wants changed.")
		Attribute("subject_title", String, "Name of the subject in the version the person reviewed.", func() { MinLength(1) })
		Attribute("flow_title", String, "Name of the Flow containing a requested step or Example in the original version.", func() { MinLength(1) })
		Attribute("text", String, "The person's exact words for the Architect.", func() { Pattern(nonBlank); MaxLength(3500) })
		Required("subject", "subject_title", "text")
	}},
	{"document_edit", func() {
		Description("The text the person saved to a document.")
		Attribute("path", String, "Repository-relative path of the authored Markdown document.")
		Attribute("markdown", String, "Full accepted Markdown, including an outside edit to a generated block.")
		Required("path", "markdown")
	}},
	{"answer", func() {
		Description("The ordered choices the person asked the Architect to implement together.")
		Attribute("choices", ArrayOf(DesignAnswer), "Accepted choices in order, each for a distinct Decision.", func() {
			MinLength(1)
		})
		Required("choices")
	}},
	{"resolve_removal", func() {
		Description("The person's response to a draft that changes or drops an accepted Story commitment.")
		Attribute("decision_key", String, "Decision the person wants to keep or remove.", func() { MinLength(1) })
		Attribute("action", String, "Whether the person allows removal or wants the earlier commitment restored.", func() {
			Enum("remove", "keep")
		})
		Attribute("previous", RecordedCommitment, "Exact earlier choice the person wants to remove or restore.")
		Required("decision_key", "action", "previous")
	}},
	{"resolve_question_answer", func() {
		Description("The response to a proposal that changes or drops an earlier Change Card answer.")
		Attribute("previous", RecordedQuestionAnswer, "The exact earlier answer the person reviewed.")
		OneOf("response", "The answer the revised plan must implement, or the person's approval to remove the question.", func() {
			TypeName("QuestionAnswerResponse")
			Meta("oneof:json:flatten")
			Meta("oneof:type:field", "kind")
			Attribute("keep", RetainQuestionAnswer)
			Attribute("remove", DropAnsweredQuestion)
			Attribute("choose", func() {
				Description("Implement the person's new answer on the same question.")
				Attribute("answer", String, "The exact words of the new answer.", func() { Pattern(nonBlank) })
				Required("answer")
			})
		})
		Required("previous", "response")
	}},
	{"resolve_example_review", func() {
		Description("The response to a proposal that drops or edits an agreed acceptance example.")
		Attribute("previous", RecordedExample, "The exact agreed example the person reviewed.")
		Attribute("current", AcceptanceExample, "The proposal's edited example the person accepts; absent when the proposal drops the example.")
		OneOf("response", "Restore the agreed example, or accept the proposal's edited or dropped example.", func() {
			TypeName("ExampleReviewResponse")
			Meta("oneof:json:flatten")
			Meta("oneof:type:field", "kind")
			Attribute("keep", RetainExample)
			Attribute("accept", AcceptExampleChange)
		})
		Required("previous", "response")
	}},
	{"resolve_preserved_review", func() {
		Description("The response to a proposal that no longer lists an agreed preserved behavior.")
		Attribute("previous", RecordedPreservedBehavior, "The exact agreed preserved behavior the person reviewed.")
		OneOf("response", "Restore the agreed preserved behavior, or accept its removal.", func() {
			TypeName("PreservedReviewResponse")
			Meta("oneof:json:flatten")
			Meta("oneof:type:field", "kind")
			Attribute("keep", RetainPreservedBehavior)
			Attribute("accept", AcceptPreservedChange)
		})
		Required("previous", "response")
	}},
	{"restore", func() {
		Description("An earlier design the person wants to restore as a new proposal.")
		Attribute("target_revision", String, "Revision with the design to restore.")
		Required("target_revision")
	}},
	{"project_refresh", func() {
		Description("The owner asked the Architect to update the proposal using specific project and earlier design versions.")
		Attribute("source", ProposalSource, "Exact source the owner selected for evaluation.")
		Attribute("instructions", String, "The owner's exact additional instructions for the Architect. Empty when the selected source describes the entire request.", func() { MaxLength(3500) })
		Required("source", "instructions")
	}},
	{"undo", func() {
		Description("An applied update the person wants to reverse while preserving later changes.")
		Attribute("target_update_id", String, "Applied update to reverse.")
		Required("target_update_id")
	}},
}

// DesignUpdate records the words a person saved and the result they reached.
var DesignUpdate = Type("DesignUpdate", func() {
	Description("One saved input in a change's ordered Design updates history.")
	Attribute("update_id", String, "Identifier issued when Highbay saved the input.")
	Attribute("accepted_at", String, "Time Highbay saved the input.", func() { Format(FormatDateTime) })
	Attribute("source", String, "Where the accepted input came from.", func() {
		Enum("document", "outside_file", "answer", "restore", "undo", "request")
	})
	Attribute("base", DesignTextOrigin, "Saved text or revision which the input started from.")
	Attribute("reply", DesignAnswer, "Reply to an Architect question on this update, when the person has answered one.")
	OneOf("input", "The exact request Highbay accepted from the person.", func() {
		TypeName("DesignUpdateEdit")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		for _, edit := range designUpdateEdits {
			Attribute(edit.name, edit.define)
		}
	})
	OneOf("status", "The current outcome of the input.", func() {
		TypeName("DesignUpdateState")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("pending", DesignUpdatePending)
		Attribute("applying", DesignUpdateApplying)
		Attribute("needs_attention", DesignUpdateAttention)
		Attribute("applied", func() {
			Description("The update produced an evaluated revision the person can reopen.")
			Attribute("request_revision", String, "New proposal produced by this update.")
			Attribute("changes", ArrayOf(StudioChange), "Changed design targets beyond the person's edited words. Empty for wording-only changes.")
			Attribute("reworded", Boolean, "Whether the resulting authored document differs from the prepared merge of the person's edit.")
			Attribute("proposal_outcome", String, "What the person decided about the proposal this update changed. waiting means neither agreed nor declined. agreed means the result counts toward the agreed design. declined means its answers and removals no longer count, though the version stays readable.", func() {
				Enum("waiting", "agreed", "declined")
			})
			Required("request_revision", "changes", "reworded", "proposal_outcome")
		})
		Attribute("not_applied", DesignUpdateNotApplied)
		Attribute("cancelled", DesignUpdateCancelled)
	})
	Required("update_id", "accepted_at", "source", "base", "input", "status")
})

// DesignUpdates contains the saved items visible on the change's current read.
var DesignUpdates = Type("DesignUpdates", func() {
	Description("The Design updates saved for one change, ordered by acceptance.")
	Attribute("items", ArrayOf(DesignUpdate), "Saved edits and their current outcomes.")
	Attribute("pending_count", Int, "Number of pending and applying updates.", func() { Minimum(0) })
	Attribute("attention_count", Int, "Number of updates waiting for input from the person.", func() { Minimum(0) })
	Required("items", "pending_count", "attention_count")
})

// EditableDesignDocument describes the local file the person can edit.
var EditableDesignDocument = Type("EditableDesignDocument", func() {
	Description("The change's editable document copy on the computer running Highbay.")
	Attribute("editable_path", String, "Local path to copy into the person's editor.")
	Attribute("base", DesignTextOrigin, "Source of the accepted text the editable copy was made from.")
	Required("editable_path", "base")
})

// DesignUpdateAssignment tells the Architect what to apply and where its input is.
var DesignUpdateAssignment = Type("DesignUpdateAssignment", func() {
	Description("The oldest available Design update or a reason the change has no work to take.")
	OneOf("work", "Whether the Architect can apply an update now.", func() {
		TypeName("DesignUpdateWork")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("idle", DesignUpdateAssignmentIdle)
		Attribute("waiting", DesignUpdateAcknowledged)
		Attribute("applying", func() {
			Description("The update assigned to the Architect against an exact revision.")
			Attribute("update_id", String, "Identifier of the accepted update to apply.")
			Attribute("request_revision", String, "Current revision on which to prepare the result.")
			Attribute("apply_with", String, "How the Architect publishes this update. Design change requests, proposal refreshes and evaluated updates to a separate drawing review use refresh_design_update on the assigned source. Other updates use refresh_story first when they affect the evaluated design. With either refresh, pass its succeeded op_id to revise_change.", func() {
				Enum("revise_change", "refresh_story_then_revise_change", "refresh_design_update_then_revise_change")
			})
			Attribute("input_directory", String, "Local, private source folder. When apply_with is refresh_design_update_then_revise_change, make the requested edits in this folder and evaluate it with refresh_design_update. When apply_with is refresh_story_then_revise_change, apply the prepared input to the ordinary draft and evaluate that draft with refresh_story.")
			Attribute("accepted_input_path", String, "Local JSON file with the person's exact accepted input and the resolved_conflicts list of reviewed files and their source version selectors.")
			Attribute("target_commit", RepositoryCommit, "For a proposal refresh, the exact project commit Highbay prepared for evaluation in the assigned source.")
			Required("update_id", "request_revision", "apply_with", "input_directory", "accepted_input_path")
		})
	})
	Attribute("answers", ArrayOfRequired(PersonQuestionAnswer), "The person's answers to this Architect's earlier ask_person questions that no earlier result delivered, oldest first; empty when none await delivery. Each answer is delivered exactly once, in whichever of this read, ask_person, or withdraw_question returns first.")
	Required("work", "answers")
})

// DesignUpdateAssignmentIdle reports that the change has no unfinished edits.
var DesignUpdateAssignmentIdle = Type("DesignUpdateAssignmentIdle", func() {
	Description("There is no Design update waiting for the Architect.")
})

// DesignUpdateAcknowledged identifies the saved update waiting for the person's response.
var DesignUpdateAcknowledged = Type("DesignUpdateAcknowledged", func() {
	Description("The update whose next step requires the person's input.")
	Attribute("update_id", String, "Identifier of the saved Design update.")
	Required("update_id")
})

// designUpdateMethods declares the review and mutation methods for saved updates.
func designUpdateMethods() {
	designOverlapMethods()
	Method("submit_design_change_request", func() {
		Description("Save the owner's requested change on the current proposal. Highbay verifies the selected subject, queues the request for the Architect, and holds Agreement until the request produces a revised proposal or the owner withdraws it. An exact retry returns the same saved Design update.")
		Payload(func() {
			Attribute("change_id", String, "Change Card owning the proposal.", func() { MinLength(1) })
			Attribute("request_revision", String, "Exact proposal revision the owner was reading.", func() { Pattern("^[0-9a-f]{64}$") })
			Attribute("subject", DesignChangeSubject, "Part of the saved proposal the owner wants changed.")
			Attribute("text", String, "The owner's exact words for the Architect.", func() { Pattern(nonBlank); MaxLength(3500) })
			Attribute("idempotency_key", String, "Retry key for these exact words and subject on this revision.", func() { MinLength(1); MaxLength(128) })
			Required("change_id", "request_revision", "subject", "text", "idempotency_key")
		})
		Result(DesignUpdate)
		designUpdateWriteErrors()
		HTTP(func() {
			POST("/changes/{change_id}/design-change-requests")
			Response(StatusAccepted)
			designUpdateErrorResponses()
		})
	})
	Method("request_proposal_refresh", func() {
		Description("Queue a new proposal on the exact project commit and earlier revisions the owner saw. Highbay checks the proposal and selected source before saving work for the Architect. An exact retry returns the same Design update.")
		Payload(func() {
			Attribute("change_id", String, "Change Card owning the proposal.", func() { MinLength(1) })
			Attribute("request_revision", String, "Exact proposal revision the owner was reading.", func() { Pattern("^[0-9a-f]{64}$") })
			Attribute("source", ProposalSource, "Project commit and exact replacement earlier revisions shown to the owner.")
			Attribute("instructions", String, "The owner's exact additional instructions for the Architect. Empty when the selected source describes the entire request.", func() { MaxLength(3500) })
			Attribute("idempotency_key", String, "Retry key for this proposal, source and instructions.", func() { MinLength(1); MaxLength(128) })
			Required("change_id", "request_revision", "source", "instructions", "idempotency_key")
		})
		Result(DesignUpdate)
		designUpdateWriteErrors()
		HTTP(func() {
			POST("/changes/{change_id}/proposal-refreshes")
			Response(StatusAccepted)
			designUpdateErrorResponses()
		})
	})
	Method("submit_design_update", func() {
		Description("Save the edited Markdown as the next Design update for the change. A later save can name an earlier accepted update as its base while the Architect is applying it.")
		Payload(func() {
			Attribute("change_id", String, "Change Card receiving the edit.", func() { MinLength(1) })
			Attribute("base", DesignTextOrigin, "Saved text that the person edited.")
			Attribute("path", String, "Repository-relative path of the authored design document.", func() { MinLength(1) })
			Attribute("markdown", String, "Full replacement Markdown with generated blocks kept intact.")
			Attribute("idempotency_key", String, "Retry key for these exact accepted words.", func() { MinLength(1); MaxLength(128) })
			Required("change_id", "base", "path", "markdown", "idempotency_key")
		})
		Result(DesignUpdate)
		designUpdateWriteErrors()
		HTTP(func() {
			POST("/changes/{change_id}/design-updates")
			Response(StatusAccepted)
			designUpdateErrorResponses()
		})
	})
	Method("open_design_document", func() {
		Description("Open the change owner's local editable copy of the latest accepted words. An earlier copy remains open for its editor and any later saves retain that copy's base.")
		Payload(func() {
			Attribute("change_id", String, "Change Card holding this document.", func() { MinLength(1) })
			Attribute("request_revision", String, "Current proposal containing the document.", func() { MinLength(1) })
			Attribute("path", String, "Repository-relative path of the authored design document.", func() { MinLength(1) })
			Required("change_id", "request_revision", "path")
		})
		Result(EditableDesignDocument)
		designUpdateWriteErrors()
		HTTP(func() {
			POST("/changes/{change_id}/design-document/open")
			Response(StatusOK)
			designUpdateErrorResponses()
		})
	})
	Method("cancel_design_update", func() {
		Description("Cancel the named update while it is pending or waiting for the person to answer a question or resolve a constraint. The person can also withdraw a change request or proposal refresh while the Architect applies it. Return the saved outcome.")
		Payload(func() {
			designUpdateIdentity()
			Required("change_id", "update_id")
		})
		Result(DesignUpdate)
		designUpdateWriteErrors()
		HTTP(func() {
			POST("/changes/{change_id}/design-updates/{update_id}/cancel")
			Response(StatusOK)
			designUpdateErrorResponses()
		})
	})
	Method("resolve_design_update", func() {
		Description("Proceed from the complete overlap review for an exact proposal, or stop the update and keep the current proposal.")
		Payload(func() {
			designOverlapIdentity()
			Attribute("resolution", String, "Proceed with the reviewed starting files or stop the update.", func() {
				Enum("proceed", "stop")
			})
			Required("resolution")
		})
		Result(DesignUpdate)
		designUpdateWriteErrors()
		HTTP(func() {
			POST("/changes/{change_id}/design-updates/{update_id}/resolve")
			Response(StatusOK)
			designUpdateErrorResponses()
		})
	})
	Method("undo_design_update", func() {
		Description("Queue a reversal of one applied update while preserving edits accepted after it.")
		Payload(func() {
			designUpdateIdentity()
			Attribute("idempotency_key", String, "Retry key for this reversal.", func() { MinLength(1); MaxLength(128) })
			Required("change_id", "update_id", "idempotency_key")
		})
		Result(DesignUpdate)
		designUpdateWriteErrors()
		HTTP(func() {
			POST("/changes/{change_id}/design-updates/{update_id}/undo")
			Response(StatusAccepted)
			designUpdateErrorResponses()
		})
	})
	Method("restore_design_revision", func() {
		Description("Queue an earlier evaluated design as a further proposal on this change. If the proposal changes before the restore starts, the update waits for the person to review the newer design and request the restore again. An existing agreement and build remain readable at their original revisions.")
		Payload(func() {
			Attribute("change_id", String, "Change Card holding the design to restore.", func() { MinLength(1) })
			Attribute("base_revision", String, "Current proposal the person saw before asking to restore.", func() { MinLength(1) })
			Attribute("target_revision", String, "Earlier design revision the person chose.", func() { MinLength(1) })
			Attribute("idempotency_key", String, "Retry key for this restore.", func() { MinLength(1); MaxLength(128) })
			Required("change_id", "base_revision", "target_revision", "idempotency_key")
		})
		Result(DesignUpdate)
		designUpdateWriteErrors()
		HTTP(func() {
			POST("/changes/{change_id}/design-updates/restore")
			Response(StatusAccepted)
			designUpdateErrorResponses()
		})
	})
	Method("take_design_update", func() {
		Description("Take the oldest available Design update and prepare its source against the change's current revision. An update waiting for the person keeps later updates in order.")
		Payload(func() {
			Attribute("change_id", String, "Change Card with an accepted Design update.", func() { MinLength(1) })
			Required("change_id")
		})
		Result(DesignUpdateAssignment)
		designUpdateWriteErrors()
		Tool("take_design_update", "Take the next saved Design update for the addressed change. An assignment returns the prepared source directory, accepted_input_path, request_revision and update_id. For a proposal refresh, target_commit names the selected project commit. The accepted input file lists the chosen earlier revisions and the owner's instructions. For files listed under resolved_conflicts in that file, read_assigned_overlap_input opens the original proposal or a listed source version. The apply_with field names the next call. For refresh_design_update_then_revise_change, edit input_directory and evaluate it with refresh_design_update. For either refresh, pass its succeeded op_id to revise_change as story_refresh_op_id. A waiting result identifies the update that needs the person's input.")
		HTTP(func() {
			POST("/changes/{change_id}/design-updates/take")
			Response(StatusOK)
			designUpdateErrorResponses()
		})
	})
	Method("report_design_update_attention", func() {
		Description("Record the question or constraint that keeps the Architect from applying the named update.")
		Payload(func() {
			designUpdateIdentity()
			Attribute("request_revision", String, "Revision named by the assignment.", func() { MinLength(1) })
			OneOf("attention", "Why the assigned update is waiting for the person.", func() {
				TypeName("ReportedDesignUpdateObstacle")
				Meta("oneof:json:flatten")
				Meta("oneof:type:field", "kind")
				Attribute("opened_question", func() {
					Description("An existing Decision the person needs to answer.")
					Attribute("question_id", String, "Decision key on the current proposal.", func() { MinLength(1) })
					Required("question_id")
				})
				Attribute("cannot_apply", func() {
					Description("A concrete constraint preventing the edit from being applied as asked.")
					Attribute("reason", String, "Reason and what the person can do next.", func() { MinLength(1) })
					Required("reason")
				})
			})
			Required("change_id", "update_id", "request_revision", "attention")
		})
		Result(DesignUpdateAcknowledged)
		designUpdateWriteErrors()
		Tool("report_design_update_attention", "Report why the Design update assigned by take_design_update cannot be applied. Name the existing question or the concrete reason the person needs to resolve.")
		HTTP(func() {
			POST("/changes/{change_id}/design-updates/{update_id}/attention")
			Response(StatusOK)
			designUpdateErrorResponses()
		})
	})
}

// designUpdateIdentity supplies the address for a state transition on a saved row.
func designUpdateIdentity() {
	Attribute("change_id", String, "Change Card owning the update.", func() { MinLength(1) })
	Attribute("update_id", String, "Saved Design update to act on.", func() { MinLength(1) })
}

// designUpdateWriteErrors describes outcomes common to user writes on an update.
func designUpdateWriteErrors() {
	Error("not_found", ErrorResult, "The named change, document, or Design update does not exist.")
	Error("conflict", ErrorResult, "The saved revision, update state, or retry key does not permit the requested write.")
	Error("unprocessable", ErrorResult, "The supplied input cannot be accepted as a Design update.")
}

// designUpdateErrorResponses maps the write refusals to browser responses.
func designUpdateErrorResponses() {
	Response("not_found", StatusNotFound)
	Response("conflict", StatusConflict)
	Response("unprocessable", StatusUnprocessableEntity)
}
