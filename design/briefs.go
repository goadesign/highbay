// This file declares the submitted brief a person can reopen before there is a proposal.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// BriefAttachmentInfo describes one saved attachment without exposing its local path.
var BriefAttachmentInfo = Type("BriefAttachmentInfo", func() {
	Description("A file the person attached to a submitted brief.")
	Attribute("name", String, "File name supplied by the person.")
	Attribute("media_type", String, "Media type supplied with the file.")
	Attribute("size_bytes", Int64, "Number of bytes saved for the file.")
	Required("name", "media_type", "size_bytes")
})

// BriefSourceRead records a source the Architect consulted in the project.
var BriefSourceRead = Type("BriefSourceRead", func() {
	Description("A source the Architect consulted before proposing the design. It stays in the project's private brief record.")
	Attribute("label", String, "Short name the person can recognize.", func() { Pattern(nonBlank); MaxLength(200) })
	Attribute("locator", String, "Private path or reference that identifies what the Architect read.", func() { Pattern(nonBlank); MaxLength(2048) })
	Attribute("read_at", String, "When the Architect read it, if the source read recorded a time.", func() { Format(FormatDateTime) })
	Attribute("observed", String, "The information from this source that matters to this change.", func() { Pattern(nonBlank); MaxLength(1000) })
	Required("label", "locator", "observed")
})

// BriefDesignDirection describes what the Architect plans to carry into the first proposal.
var BriefDesignDirection = Type("BriefDesignDirection", func() {
	Description("The Architect's initial scope and outcomes for a submitted brief. The person can correct either while the Architect continues drafting.")
	Attribute("system_scope", String, "One sentence about what the system in this project is responsible for.", func() { Pattern(nonBlank); MaxLength(400) })
	Attribute("outcomes", ArrayOf(String, func() { Pattern(nonBlank); MaxLength(400) }), "What the proposed design should let people or other systems do.", func() { MinLength(1) })
	Attribute("source_reads", ArrayOf(BriefSourceRead), "Private evidence of sources the Architect consulted. A report may add newly consulted sources. A saved direction includes the earlier reads too.")
	Required("system_scope", "outcomes")
})

// BriefOutcomes is the Architect's saved direction at one brief revision.
var BriefOutcomes = Type("BriefOutcomes", func() {
	Description("The saved design direction shown on the brief before its first proposal.")
	Attribute("revision", Int64, "Version to use when replacing this direction.", func() { Minimum(1) })
	Attribute("direction", BriefDesignDirection, "The system's scope and the outcomes the Architect plans to cover.")
	Attribute("planned_commit", RepositoryCommit, "The request's commit when the Architect recorded this direction. Absent when Highbay holds no commit for it. On a request with a commit, design waits until the direction is recorded on that commit.")
	Required("revision", "direction")
})

// BriefDirectionStatus returns the saved direction and the Architect's next step.
var BriefDirectionStatus = Type("BriefDirectionStatus", func() {
	Description("The saved direction and the exact next action after Highbay accepts the Architect's outcomes report or correction response.")
	Extend(BriefOutcomes)
	Attribute("next_action", BriefNextActionOutcome, "Who acts next after this report and the one available step.")
	Required("next_action")
})

// SubmittedBrief is the original request, independent of the proposal that implements it.
var SubmittedBrief = Type("SubmittedBrief", func() {
	Description("The saved words and file metadata the workspace shows when a person reopens a brief.")
	Attribute("change_id", String, "Stable identifier the server assigned when it accepted the brief.")
	Attribute("brief", String, "The person's submitted words.")
	Attribute("attachments", ArrayOf(BriefAttachmentInfo), "The files saved with these words, in attachment order.")
	Attribute("submitted_at", String, "When Highbay first committed the brief.", func() { Format(FormatDateTime) })
	Attribute("architect_read_at", String, "When the Architect first opened the request at its current scope with no step waiting on the person.", func() { Format(FormatDateTime) })
	Attribute("state", ChangeStage, "Where the change stands, the same value its Work row shows.")
	Attribute("outcomes", BriefOutcomes, "The Architect's saved direction, once it has reported what the proposed design should deliver.")
	Attribute("feedback", BriefFeedback, "Saved corrections and their results when the browser requests correction_details.")
	Attribute("delivery", BriefDelivery, "Notification state when the owner asked Highbay to start design after a repository baseline.")
	Attribute("actions", BriefActions, "What the owner can do now with this request.")
	Attribute("scope_recheck", SavedScopeRecheck, "Present only for a request the person saved, or let the Architect only plan, before the project's first merge, read after that merge: the commit and service its start sends now. delivery keeps the earlier choices.")
	Required("change_id", "brief", "attachments", "submitted_at", "state", "actions")
})

// SavedScopeRecheck tells the owner how a request saved before the project's first merge starts now.
var SavedScopeRecheck = Type("SavedScopeRecheck", func() {
	Description("How a request the person saved, or let the Architect only plan, before the project's first merge starts on the current checkout. The project is established, so the start runs no repository check or baseline and sends no strategy: the earlier strategy no longer applies. The start sends commit and the service the service field names.")
	Attribute("commit", RepositoryCommit, "The checkout's current commit, which the start sends.")
	OneOf("service", "Whether the service saved with the request still applies on this commit.", func() {
		TypeName("SavedServiceRecheck")
		Attribute("keep", SavedServiceApplies)
		Attribute("omit", ServingEntrypointFound)
		Attribute("choose", ServiceChoiceRequired)
	})
	Required("commit", "service")
})

// SavedServiceApplies means the saved service choice still fits the current commit.
var SavedServiceApplies = Type("SavedServiceApplies", func() {
	Description("The service saved with the request still applies on this commit; the start sends it unchanged.")
})

// ServingEntrypointFound means the current commit needs no service choice.
var ServingEntrypointFound = Type("ServingEntrypointFound", func() {
	Description("The repository now has a serving entry point, so the start sends no service. A service saved with the request no longer applies.")
})

// ServiceChoiceRequired lists the choices for a commit that still needs a service.
var ServiceChoiceRequired = Type("ServiceChoiceRequired", func() {
	Description("The repository still has no serving entry point, and the request saved no service or an existing package this commit no longer has. The start sends one of main_packages as an existing service, or a new service.")
	Attribute("main_packages", ArrayOf(String), "Directories of main packages in this module that the owner can select, relative to the module. Empty when only a new service applies.")
	Required("main_packages")
})

// BriefActions is what the owner can do now with a saved request.
var BriefActions = Type("BriefActions", func() {
	Description("What the owner can do now with a saved request, as its page and its Work row offer it. A request with nothing to offer has start and plan false and notice none.")
	Attribute("start", Boolean, "True when the owner can start the request: on first use it runs the request's checks and design on the current commit with the chosen scope; after the project's first merge it sends a request saved or planned before then, with the choices scope_recheck names.")
	Attribute("plan", Boolean, "True when the owner can let the Architect record the scope and outcomes on the current commit before design starts, whether its tests are still to run, running, failed or passed. False while the owner must retry a failed dependency or service import check, settle a stopped check, run a fresh check or wait for another check, for a request that migrates first, and while a migration holds the project unless the commit's tests failed. Planning runs nothing, and a request already started keeps that start.")
	Attribute("notice", BriefNoticeAction, "The notice the owner can have Highbay send the Architect now.")
	Required("start", "plan", "notice")
})

// BriefNoticeAction is the notice the owner can have Highbay send now.
var BriefNoticeAction = Type("BriefNoticeAction", String, func() {
	Description("The notice the owner can have Highbay send the Architect about a saved request. retry sends an unconfirmed notice. continue sends an owed notice after checks pass or a feature is ready to resume after its drawing review. none means no notice is available to send.")
	Enum("none", "retry", "continue")
})

// BriefProgress is how far the person lets Highbay take a request now.
var BriefProgress = Type("BriefProgress", String, func() {
	Description("How far the person lets Highbay take the request now. save: keep the words, files and choices; nothing runs and no agent is told until the person plans or starts the request from its page. plan: the Architect records the scope and outcomes on this commit now, before design starts and whether its tests are still to run, running, failed or passed; Highbay runs no check or design for the request, records no choice about service imports under review, and design waits for the person's start. start: run the request's checks and design on this commit.")
	Enum("save", "plan", "start")
})

// BriefDelivery reports whether the Architect was notified about a queued request.
var BriefDelivery = Type("BriefDelivery", func() {
	Description("Highbay's notification of the Architect for a saved request made against an existing repository.")
	Extend(RepositoryScope)
	Attribute("kept_service_imports", Int, "Number of existing service boundary exceptions the owner chose to keep at the passing baseline they reviewed. This count describes that review when the request continues on a newer commit. Present only for leave_as_is.", func() {
		Minimum(1)
	})
	Attribute("state", String, "Notification progress. Saved means the person saved the request with these choices without planning or starting it: nothing runs and the Architect is not told. Queued waits for the request's checks. Retry means the server could not confirm delivery.", func() {
		Enum("saved", "queued", "sending", "sent", "retry")
	})
	Attribute("planning", Boolean, "True when the person allowed only the Architect's planning on this commit: Highbay runs no check or design for the request, and design waits for the person's start. False for a saved or started request, including a started request whose Architect was told to plan while its tests fail.")
	Required("state", "planning")
})

// DesigningChange reports a saved brief that has no evaluated proposal yet.
var DesigningChange = Type("DesigningChange", func() {
	Description("A saved brief without a Change Card, as shown in the workspace's Designing list.")
	Attribute("change_id", String, "The change to open, or to name in get_brief before making its first proposal.")
	Attribute("summary", String, "An excerpt of the submitted brief for choosing a change from the list.")
	Attribute("submitted_at", String, "When Highbay first committed the brief.", func() { Format(FormatDateTime) })
	Attribute("architect_read_at", String, "When the Architect first opened the request at its current scope with no step waiting on the person.", func() { Format(FormatDateTime) })
	Attribute("delivery", BriefDelivery, "Notification state when design was requested after a repository baseline.")
	Required("change_id", "summary", "submitted_at")
})

// UnsubmittedBrief means the draft key has not produced a saved brief.
var UnsubmittedBrief = Type("UnsubmittedBrief", func() {
	Description("No brief has been accepted for this submission key.")
})

// BriefSubmissionRecord lets a browser recover an already saved submission after losing the reply.
var BriefSubmissionRecord = Type("BriefSubmissionRecord", func() {
	Description("Whether the owner's submission key has already produced a saved brief.")
	OneOf("submission", "The saved brief or confirmation that the key has not been accepted.", func() {
		TypeName("BriefSubmissionState")
		Attribute("saved", SubmittedBrief)
		Attribute("unsubmitted", UnsubmittedBrief)
	})
	Required("submission")
})

// ArchitectBriefFile gives the local review team the path to one attachment.
var ArchitectBriefFile = Type("ArchitectBriefFile", func() {
	Description("A brief attachment the project's Architect and Skeptic can read on this computer.")
	Attribute("name", String, "Original file name supplied by the person.")
	Attribute("path", String, "Absolute path to the saved file.")
	Required("name", "path")
})

// ArchitectBrief gives the design and review roles the original inputs for a change.
var ArchitectBrief = Type("ArchitectBrief", func() {
	Description("The submitted words and files for one change, available to its project's Architect and Skeptic.")
	Attribute("change_id", String, "Server-issued identity of the change the person described.")
	Attribute("brief", String, "The person's submitted words.")
	Attribute("attachments", ArrayOf(ArchitectBriefFile), "The local files submitted with the brief, in attachment order.")
	Attribute("adoption", WorkspaceAdoption, "Current repository facts and the permitted next step during first-use repository setup.")
	Attribute("next_action", BriefNextActionOutcome, "Who acts next on this brief and the exact step, derived from its pending corrections and repository setup. Available to the Architect when the brief has a next step. The Skeptic's read does not return it.")
	Attribute("repository_scope", RepositoryScope, "The repository commit and any service the owner selected for this request. For a selected plain Go program, name its package_dir as commandPackage in the service's Model container and name a free implementationPackage for the new service.")
	Attribute("repository_documents", RepositoryDocumentWindow, "Committed Markdown references for the Architect, using the authorized repository scope when present.")
	Attribute("repair_drawings", RepairDrawingEvidence, "For an active separate drawing review, the exact starting gaps, the proposal to use when continuing the catalog, and the private draft folder for the Architect.")
	Attribute("outcomes", BriefOutcomes, "The saved design direction, returned to the Architect after they report it.")
	Attribute("revision", Int64, "Pass as previous_revision to record_brief_outcomes and as outcomes_revision to propose_change. It changes whenever the direction or its corrections change, and whenever the request's repository scope changes, such as a start on another commit.", func() {
		Minimum(0)
	})
	Required("change_id", "brief", "attachments", "revision")
})

// RepairDrawingEvidence gives a separate repair its exact saved drawing scope.
var RepairDrawingEvidence = Type("RepairDrawingEvidence", func() {
	Description("The drawing gaps Highbay found in the committed design behind the owner's proposal. Continue architecture_repair_gaps in read_design_detail with this proposal and the cursor from gaps.")
	Attribute("proposal", StudioSourceRevision, "The feature proposal whose exact starting design established the repair.")
	Attribute("gaps", DesignEvidencePage, "First references for the missing drawings, service containers, and connections. Open an item for its full keys or continue the catalog if a cursor is present.")
	Attribute("draft_folder", String, "The writable design source for this drawing review, prepared from its starting commit. Only the Architect receives this path.", func() { MinLength(1) })
	Required("proposal", "gaps")
})

// GetBriefPayload identifies the saved request the Architect or Skeptic wants to open.
var GetBriefPayload = Type("GetBriefPayload", func() {
	Description("The saved request to open in this project.")
	Attribute("change_id", String, "Server-issued change identifier from begin_change, list_changes, or a notice in the project channel.", func() { MinLength(1) })
	Required("change_id")
})

// UnopenedBrief lets the Architect recover a successful save without starting over.
var UnopenedBrief = Type("UnopenedBrief", func() {
	Description("Highbay saved the request but could not open it. Use get_brief to open it without saving again.")
	Attribute("revision", Int64, "Revision of the saved request.", func() { Minimum(0) })
	Attribute("get_brief", GetBriefPayload, "Arguments to call get_brief with the saved change_id.")
	Required("revision", "get_brief")
})

// BegunChange gives the Architect the saved request or the call that opens it.
var BegunChange = Type("BegunChange", func() {
	Description("Highbay saved the request. Follow the opened request's next action when present.")
	OneOf("request", "The saved request or the call to open it if the read failed.", func() {
		TypeName("RequestOpening")
		Attribute("opened", ArchitectBrief, "The request as returned by get_brief.")
		Attribute("saved_only", UnopenedBrief, "The request was saved but could not be opened.")
	})
	Required("request")
})

// briefMethods declares the browser and Architect inputs to the same change-start operation.
func briefMethods() {
	Method("submit_brief", func() {
		Description("Accept a new change from the browser. Highbay saves any supplied role preferences, then the brief and files. It attempts to wake the Architect when repository setup allows design work. Replaying the same submission key with the same words and files returns the original brief without writing role preferences again.")
		Payload(func() {
			briefSubmissionFields()
		})
		Result(SubmittedBrief)
		Error("conflict", ErrorResult, "This submission key already saved different words or files.")
		Error("unprocessable", ErrorResult, "A supplied design agent choice does not match a supported installed client and its options.")
		Error("team_unavailable", ErrorResult, "Highbay could not check a selected design client's launch options or save its preference before accepting the brief.")
		HTTP(func() {
			POST("/changes/briefs")
			Response(StatusCreated)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("start_repository_brief", func() {
		Description("Save the owner's request for the observed commit, and plan or start it as progress says. Starting design schedules the repository checks and authorizes Highbay to run the committed design with the owner's file and network access to check services without a committed inventory; the Architect waits for the tests, checks and any required review. Repeating the submission key with the same words, files, commit, choices and progress returns the saved brief as it stands and starts no work.")
		Payload(func() {
			briefSubmissionFields()
			Extend(RepositoryScope)
			Attribute("import_check_op_id", String, "Passing baseline shown in the service import review. Required for a choice after rerunning a failed baseline.", func() {
				Pattern("^[0-9a-f]{32}$")
			})
			Attribute("progress", BriefProgress, "The button the person chose. There is no default.")
			Required("progress")
		})
		Result(SubmittedBrief)
		Error("conflict", ErrorResult, "The observed commit has changed, the submission key already saved different input, or plan was chosen where this checkout no longer allows it.")
		Error("unprocessable", ErrorResult, "The repository or a supplied agent choice is not ready to begin design, migrate_first was chosen while Go files that no service owns prevent a migration, or plan was chosen with migrate_first or, during the review of service imports, with a strategy or import_check_op_id.")
		Error("team_unavailable", ErrorResult, "Highbay could not check a selected design client's launch options or save its preference before accepting the brief.")
		Error("unavailable", ErrorResult, "The project server is shutting down.")
		HTTP(func() {
			POST("/workspace/adoption/briefs")
			Response(StatusAccepted)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("team_unavailable", StatusServiceUnavailable)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("start_saved_repository_brief", func() {
		Description("Start or plan a saved request as progress says, retry a failed dependency or service check, or choose a different commit until the project's first merge, including for a request whose proposal was drafted on an earlier commit: that Start authorizes the request's next draft on this commit and keeps its proposal. Plan tells the Architect to record the scope and outcomes on the current commit where the request's actions offer plan, and runs nothing; a request already started keeps that start. Starting design authorizes Highbay to run the committed design with the owner's file and network access to check services without a committed inventory. Highbay retains the words and files. To restart a saved migration before the Architect opens its separate request, pass the current commit with a passing baseline and omit strategy. Highbay keeps the original migrate-first choice and notifies the Architect only about the migration. After the project's first merge, a request saved or planned before it starts with the commit and service its scope_recheck names and no strategy; Highbay runs no repository check and notifies the Architect.")
		Payload(func() {
			Attribute("change_id", String, "The saved brief to start.", func() { MinLength(1) })
			Extend(RepositoryScope)
			Attribute("import_check_op_id", String, "Passing baseline shown in the service import review. Required for a choice after rerunning a failed baseline.", func() {
				Pattern("^[0-9a-f]{32}$")
			})
			Attribute("progress", BriefProgress, "The button the person chose. There is no default.", func() {
				Enum("plan", "start")
			})
			Required("change_id", "progress")
		})
		Result(SubmittedBrief)
		Error("not_found", ErrorResult, "The owner has no saved brief with this identifier.")
		Error("conflict", ErrorResult, "The commit changed, a different scope is already in use on this commit, a notification is underway, the request's proposal was drafted on this commit or the project's first change has merged, or plan was chosen where the request's actions no longer offer it.")
		Error("unprocessable", ErrorResult, "The repository or its service selection cannot be used for this request, a strategy was chosen after the project's first merge, migrate_first was chosen while Go files that no service owns prevent a migration, or plan was chosen with migrate_first or, during the review of service imports, with a strategy or import_check_op_id.")
		Error("unavailable", ErrorResult, "The project server is shutting down.")
		HTTP(func() {
			POST("/workspace/adoption/briefs/{change_id}/start")
			Response(StatusAccepted)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("continue_repository_design", func() {
		Description("Send the Architect the notification a saved request or migration waits for once its checks pass on the observed commit. Highbay sends it itself when the last check finishes while the checkout is on that commit; when the checks finished while the checkout was on another commit, the owner continues here after returning to it. Highbay sends only the notification that waits, keeps the saved scope and answers, and starts no check. It never resends a notification it could not confirm: Retry does that.")
		Payload(func() {
			Attribute("change_id", String, "The saved request, or a migration the owner started without a feature.", func() { MinLength(1) })
			Attribute("commit", RepositoryCommit, "The commit Discover showed as ready for this request or migration.")
			Required("change_id", "commit")
		})
		Error("not_found", ErrorResult, "The owner has no saved request or migration with this identifier.")
		Error("conflict", ErrorResult, "The request, the migration, the checkout or its check readiness changed after the page loaded, or the inspected folder differs from the migration's saved folder. Highbay sent nothing. Discover shows the next step.")
		Error("unprocessable", ErrorResult, "Highbay could not inspect the project folder it opened at startup after that folder was removed or replaced, or the Architect's selected client or permissions prevent starting it. The message explains how to recover.")
		Error("team_unavailable", ErrorResult, "Highbay could not check the Architect client's launch options, reach the project channel, or wake the Architect.")
		HTTP(func() {
			POST("/workspace/adoption/changes/{change_id}/continue")
			Response(StatusNoContent)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("recover_brief_submission", func() {
		Description("Find the brief the browser saved with this draft key. After a lost reply the browser can reopen the accepted change without uploading its files again.")
		Payload(func() {
			Attribute("submission_key", String, "The UUID kept with the submitted browser draft.", func() { Format(FormatUUID) })
			Required("submission_key")
		})
		Result(BriefSubmissionRecord)
		HTTP(func() {
			GET("/changes/brief-submissions/{submission_key}")
			Response(StatusOK)
		})
	})
	Method("read_submitted_brief", func() {
		Description("Reopen the original brief for a change in the user's workspace. Reading this way does not mark it as opened by the Architect.")
		Payload(func() {
			Attribute("change_id", String, "Server-issued change identifier.", func() { MinLength(1) })
			// Remove this opt-in at the next release cutover after the correction-capable page ships.
			Attribute("correction_details", Boolean, "Include saved corrections. Omit when using an earlier page that reads the original brief shape.")
			Required("change_id")
		})
		Result(SubmittedBrief)
		Error("not_found", ErrorResult, "The caller has no saved brief with this change identifier.")
		Error("saved_state_unreadable", UnreadableSavedState, "The request's text, or its Change Card when the text is lost, could not be read.")
		HTTP(func() {
			GET("/changes/briefs/{change_id}")
			Param("correction_details")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("saved_state_unreadable", StatusInternalServerError)
		})
	})
	Method("send_brief_to_architect", func() {
		Description("Wake the Architect for a change the user already saved, or retry an unconfirmed wake. During repository setup Highbay retries a notice only where the request's actions offer it (actions.notice is retry), always on the request's own commit: a first notice while that commit's checks run or its tests fail, and a plan's notice beside the request's Start, before or after the commit's checks, which sends only the plan's notice and starts nothing. Otherwise the request must match the current passing commit, and a confirmed or active notification for the same scope is reused. An unconfirmed notice the request no longer offers to retry, for example after HEAD moved, is refused and wakes no one; the owner reopens the request and plans or starts it on the current commit.")
		Payload(func() {
			Attribute("change_id", String, "Server-issued change identifier.", func() { MinLength(1) })
			Required("change_id")
		})
		Error("not_found", ErrorResult, "The caller has no saved brief with this change identifier.")
		Error("team_unavailable", ErrorResult, "Highbay could not check the Architect client's launch options, reach the project channel, or wake the Architect.")
		Error("unprocessable", ErrorResult, "Highbay sent nothing: the repository commit changed, the request no longer offers Retry, the service to design must be chosen, repository setup must finish in Discover first, the bound folder was replaced or removed, the request waits for its migration, or the Architect's selected client or permissions prevent starting it. The message explains how to recover.")
		HTTP(func() {
			POST("/changes/briefs/{change_id}/send")
			Response(StatusNoContent)
			Response("not_found", StatusNotFound)
			Response("team_unavailable", StatusServiceUnavailable)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("begin_change", func() {
		Description("Save and open the user's request from an Architect coding session. Reusing the same words in this session opens the same request until it has a proposal.")
		Payload(func() {
			Attribute("brief", String, "The person's exact words asking for a new change in this session.", func() { Pattern(nonBlank) })
			Required("brief")
		})
		Result(BegunChange)
		Tool("begin_change", "Save and open a new request in this coding session. Pass the user's own words. Follow request.value.next_action when present. If request.type is saved_only, call get_brief with request.value.get_brief instead of saving again.")
		HTTP(func() {
			POST("/changes/begin")
			Response(StatusCreated)
		})
	})
	Method("get_brief", func() {
		Description("Open the original request and its local attachment paths. An Architect read settles the first notice. Highbay records the read time only when the person has no step to take first. A Skeptic read leaves delivery unchanged.")
		Payload(GetBriefPayload)
		Result(ArchitectBrief)
		Error("not_found", ErrorResult, "The caller has no saved brief with this change identifier.")
		Error("conflict", ErrorResult, "The linked drawing review or checkout changed before Highbay could open its draft.")
		Error("unprocessable", ErrorResult, "The owner must start the next design step, or the linked drawing review has closed.")
		Error("unavailable", ErrorResult, "Highbay could not read or prepare the linked drawing review's saved design.")
		Tool("get_brief", "Read the saved request, attachments, and current direction. A separate drawing review includes the starting gaps and, for the Architect, draft_folder to edit for refresh_drawing_review. Follow next_action when present, including any saved correction to address before drafting. Use the returned outcomes revision when reporting direction or proposing against a corrected brief.")
		HTTP(func() {
			POST("/changes/briefs/{change_id}/open")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
	Method("record_brief_outcomes", func() {
		Description("Save the Architect's proposed system scope and outcomes before the first proposal. Highbay keeps earlier private source reads. An open correction, an applied correction, or an answer that cites existing wording protects the direction from a full replacement.")
		Payload(func() {
			Attribute("change_id", String, "The brief from get_brief.", func() { MinLength(1) })
			Attribute("previous_revision", Int64, "The revision from get_brief, or from the last direction write result.", func() { Minimum(0) })
			Attribute("direction", BriefDesignDirection, "The complete replacement scope and outcomes.")
			Required("change_id", "previous_revision", "direction")
		})
		Result(BriefDirectionStatus)
		Error("not_found", ErrorResult, "The Architect has no saved brief with this change ID.")
		Error("conflict", ErrorResult, "The direction changed, a correction still needs a response or protects the saved direction, or the brief already has a proposal.")
		Error("unprocessable", ErrorResult, "The feature is waiting for a separate migration.")
		Tool("record_brief_outcomes", "Save the scope and outcomes shown on the brief. Pass the revision from get_brief, or zero for the first report. Include only newly consulted sources. Returns the saved revision, direction, and next action.")
		HTTP(func() {
			PUT("/changes/briefs/{change_id}/outcomes")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("record_brief_source_reads", func() {
		Description("Add newly consulted private sources to a brief with saved direction, before its first proposal. A correction can be open or settled. Highbay keeps the wording and direction revision and records each exact observation once.")
		Payload(func() {
			Attribute("change_id", String, "The saved brief whose direction the Architect is working from.", func() { MinLength(1) })
			Attribute("source_reads", ArrayOf(BriefSourceRead), "The newly consulted private sources, including the facts they establish.", func() { MinLength(1) })
			Required("change_id", "source_reads")
		})
		Result(func() {
			Attribute("added", Int, "Number of new observations saved before the first proposal. Zero means these observations were already saved.", func() { Minimum(0) })
			Required("added")
		})
		Error("not_found", ErrorResult, "The Architect has no saved brief with this change ID.")
		Error("conflict", ErrorResult, "The brief has no saved direction yet or its first proposal is already saved.")
		Tool("record_brief_source_reads", "Report newly consulted private sources as soon as you read them after the first scope and outcomes report and before proposing. You can report reads while a correction awaits clarification. Returns the number of new observations saved.")
		HTTP(func() {
			POST("/changes/briefs/{change_id}/source-reads")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
	briefFeedbackMethods()
}

// briefSubmissionFields defines the original words, files, and role choices
// accepted when the browser submits a brief in either workspace workflow.
func briefSubmissionFields() {
	Attribute("submission_key", String, "Browser-generated UUID kept with the draft until the save is confirmed.", func() {
		Format(FormatUUID)
	})
	Attribute("brief", String, "The person's words describing the change.", func() { Pattern(nonBlank) })
	Attribute("attachments", ArrayOf(TeamMessageAttachment), "Files supplied with the brief, or an empty list.", func() {
		MaxLength(5)
	})
	Attribute("architect_choice", RoleAgentModel, "Executable, model, and effort for a missing managed Architect. Omit to use the project's current choice.")
	Attribute("skeptic_choice", RoleAgentModel, "Executable, model, and effort for the Skeptic's next launch. Omit to keep the project's current choice.")
	Required("submission_key", "brief", "attachments")
}
