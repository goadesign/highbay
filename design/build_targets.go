// This file declares the agreements the project owner adds to a build and
// the target they can read back before making another change to the build.
package design

import . "goa.design/goa/v3/dsl"

// BuildTargetID identifies one fixed set of build inputs.
var BuildTargetID = Type("BuildTargetID", String, func() {
	Description("Identity Highbay assigns when it accepts a target. The identity stays fixed while work starts, carries forward, or finishes for that target.")
	Pattern("^[0-9a-f]{32}$")
})

// OpenBuildSummary identifies the build's current evaluated design.
var OpenBuildSummary = Type("OpenBuildSummary", func() {
	Description("The open build and the revision that supplies its currently published design.")
	Attribute("change_id", String, "Change whose evaluated design provides the build's source.")
	Attribute("request_revision", String, "Exact agreed revision that provides the evaluated design.")
	Attribute("started_at", String, "When this numbered build first started.", func() { Format(FormatDateTime) })
	Required("change_id", "request_revision", "started_at")
})

// ChangeRevision names a saved revision of a Change Card.
var ChangeRevision = Type("ChangeRevision", func() {
	Description("The Change Card and the exact saved revision to read.")
	Attribute("change_id", String, "Identifier of the Change Card.", func() {
		MinLength(1)
		MaxLength(128)
	})
	Attribute("request_revision", String, "Identifier of the exact saved revision.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Required("change_id", "request_revision")
})

// BuildAgreement names the exact agreement included in a build target.
var BuildAgreement = Type("BuildAgreement", func() {
	Description("A change and the exact revision the project owner agreed to. Each target records these agreements in design order.")
	Extend(ChangeRevision)
})

// AgreedChangeSummary names the title saved with an exact agreement.
var AgreedChangeSummary = Type("AgreedChangeSummary", func() {
	Description("The summary of an agreement shown in the workspace, taken from the revision named by the reference.")
	Extend(BuildAgreement)
	Attribute("summary", String, "Summary the owner saw at Agreement.", func() { MinLength(1) })
	Required("summary")
})

// BuildSetupPreparing describes an accepted target still being prepared.
var BuildSetupPreparing = Type("BuildSetupPreparing", func() {
	Description("Highbay is generating the target base, carrying work, preparing working copies, or starting workers.")
	Attribute("step", String, "Preparation stage currently running.", func() {
		Enum("prepare_base", "carry_work", "prepare_workers", "start_workers")
	})
	Required("step")
})

// BuildSetupReady describes an accepted target whose work can start.
var BuildSetupReady = Type("BuildSetupReady", func() {
	Description("The generated base and the roles' working copies are ready.")
})

// BuildTarget identifies what a numbered build is carrying out.
var BuildTarget = Type("BuildTarget", func() {
	Description("The exact ordered agreements of one accepted build target. A later target can include other agreements under the same build number.")
	Attribute("id", BuildTargetID, "The target identity returned to a caller that needs to compare it with the current target.")
	Attribute("agreements", ArrayOf(BuildAgreement), "All agreements this target includes, in design order.", func() { MinLength(1) })
	Attribute("project_commit", String, "Project checkout commit Highbay selected before accepting this target.", func() {
		Pattern("^[0-9a-f]{40}$")
	})
	Attribute("project_branch", String, "Project branch that supplied the commit, absent for a detached checkout.", func() { MinLength(1) })
	Required("id", "agreements", "project_commit")
})

// BuildTargetSetup reports how far a saved target reached before work started.
var BuildTargetSetup = Type("BuildTargetSetup", func() {
	Description("Preparation of a saved target, as read after an action or reload.")
	OneOf("progress", "The target's current setup outcome.", func() {
		TypeName("BuildSetupState")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("preparing", BuildSetupPreparing)
		Attribute("ready", BuildSetupReady)
		Attribute("stopped", func() {
			Description("Setup stopped after the target was saved. Finish setup resumes work on the same target.")
			Attribute("step", String, "The stage where setup stopped.", func() {
				Enum("prepare_base", "carry_work", "prepare_workers")
			})
			Attribute("reason", String, "What stopped setup and what the owner can do to retry.", func() {
				MinLength(1)
				MaxLength(1024)
			})
			Required("step", "reason")
		})
	})
	Required("progress")
})

// BuildWorker names an observed Builder or Tester assigned to the build.
var BuildWorker = Type("BuildWorker", func() {
	Description("An assigned worker identified by its project role, handle and service when it is a Builder.")
	Attribute("role", String, "The worker's build role.", func() { Enum("builder", "test_writer") })
	Attribute("handle", String, "The worker's registered project handle.", func() {
		MinLength(1)
		MaxLength(128)
	})
	Attribute("service_key", String, "The service a Builder is assigned to.", func() {
		MinLength(1)
		MaxLength(128)
	})
	Required("role", "handle")
})

// BuildWaitingAgreement marks an agreement whose work is outside the build.
var BuildWaitingAgreement = Type("BuildWaitingAgreement", func() {
	Description("An agreement the owner sees waiting to enter a build.")
})

// AutoVerifyFailure records why automatic verification could not start on the
// current assembled candidate so the owner can retry from the Build screen.
var AutoVerifyFailure = Type("AutoVerifyFailure", func() {
	Description("Saved reason and timestamp from the last automatic verification start that failed on the current assembled candidate. Cleared when verification starts or the candidate changes.")
	Attribute("reason", String, "Plain-English reason automatic verification could not start.", func() {
		MinLength(1)
		MaxLength(1024)
	})
	Attribute("failed_at", String, "UTC time when automatic verification failed to start.", func() { Format(FormatDateTime) })
	Required("reason", "failed_at")
})

// EndedManagedWorker identifies a session the owner can restart.
var EndedManagedWorker = Type("EndedManagedWorker", func() {
	Description("The session Highbay started for this worker ended. The owner can start the worker again.")
})

// UnavailableBuildWorker identifies a worker whose session cannot be recovered automatically.
var UnavailableBuildWorker = Type("UnavailableBuildWorker", func() {
	Description("An assigned worker has no session available to open or restart.")
})

// WorkingCopyBranch names the branch checked out in the working copy.
var WorkingCopyBranch = Type("WorkingCopyBranch", func() {
	Description("The worker's copy is checked out on a branch.")
	Attribute("name", String, "Name of the branch checked out in the copy.", func() { MinLength(1) })
	Required("name")
})

// DetachedWorkingCopy identifies a copy checked out directly at its commit.
var DetachedWorkingCopy = Type("DetachedWorkingCopy", func() {
	Description("The worker's copy is checked out directly at the observed commit.")
})

// IgnoredCollisionPage lists current ignored obstructions without granting file reads.
var IgnoredCollisionPage = Type("IgnoredCollisionPage", func() {
	Description("A page of current ignored paths the assigned branch switch or update would replace. Reading it leaves the saved review in place.")
	Attribute("paths", ArrayOf(String), "Escaped paths relative to the working copy folder, displayed as given.", func() { MaxLength(50) })
	Attribute("total", Int, "Number of ignored paths blocking the branch switch or update in this listing.", func() { Minimum(0) })
	Attribute("next_cursor", String, "Continuation for this exact listing, when more paths remain.", func() { MaxLength(256) })
	Required("paths", "total")
})

// WorkingCopyRecovery identifies the local Git action the owner needs to take.
var WorkingCopyRecovery = Type("WorkingCopyRecovery", String, func() {
	Description("Whether the listed paths need preservation of a separate staged version or recovery of an incomplete checkout.")
	Enum("staged_versions", "incomplete_checkout")
})

// WorkingCopyReview describes Git evidence that the owner needs to review.
var WorkingCopyReview = Type("WorkingCopyReview", func() {
	Description("A Builder or Tester stopped at a Git check because the copy holds work the owner needs to preserve. The evidence records the last completed observation. Check the copy again after preserving the work.")
	Attribute("id", WorkingCopyReviewID, "Identity of this request to review a working copy.")
	Attribute("folder", String, "Path of the worker's working copy relative to the project.", func() { MinLength(1) })
	OneOf("checkout", "Whether the observed commit is checked out on a branch or directly.", func() {
		TypeName("WorkingCopyCheckout")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("on_branch", WorkingCopyBranch)
		Attribute("detached", DetachedWorkingCopy)
	})
	Attribute("commit", RepositoryCommit, "Commit checked out when Highbay observed the block.")
	Attribute("expected_branch", String, "The branch the worker is assigned to.", func() { MinLength(1) })
	Attribute("expected_base", RepositoryCommit, "The assigned branch's expected base commit.")
	Attribute("paths", ArrayOf(String), "Up to five ordinary uncommitted paths requiring the owner's review.", func() { MaxLength(5) })
	Attribute("path_count", Int, "Total ordinary uncommitted paths requiring the owner's review.", func() { Minimum(0) })
	Attribute("ignored_path_count", Int, "Number of ignored files the last completed check found in the way of the branch switch or update. The project owner can open the live list to locate those files.", func() { Minimum(1) })
	Attribute("recovery", WorkingCopyRecovery, "The specific recovery needed for the listed ordinary paths, when the review found one.")
	Attribute("observed_at", String, "Time the check captured this evidence.", func() { Format(FormatDateTime) })
	Required("id", "folder", "checkout", "commit", "expected_branch", "expected_base", "paths", "path_count", "observed_at")
})

// WorkingCopyReviewID identifies one request even when its evidence changes.
var WorkingCopyReviewID = Type("WorkingCopyReviewID", String, func() {
	Description("Identity of the same working copy review while Highbay rechecks it.")
	Pattern("^[0-9a-f]{32}$")
})

// BuildWorkerBlocker reports a worker that cannot carry out its current assignment.
var BuildWorkerBlocker = Type("BuildWorkerBlocker", func() {
	Description("An assigned worker that needs an owner action before its work can continue.")
	Attribute("worker", BuildWorker, "The worker and its assigned service, when it has one.")
	OneOf("blocker", "The observed condition that prevents this worker from continuing.", func() {
		TypeName("BuildWorkerBlock")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("ended_managed", EndedManagedWorker)
		Attribute("needs_attention", func() {
			Description("A managed or attached session needs the owner. The worker's handle identifies the session that needs input or recovery.")
			Attribute("reason", String, "The request or condition observed in the session.", func() {
				Enum("auth", "permission", "question", "unknown", "error", "first_turn_without_tools")
			})
			Required("reason")
		})
		Attribute("unavailable", UnavailableBuildWorker)
		Attribute("working_copy_review", WorkingCopyReview)
	})
	Required("worker", "blocker")
})

// VerificationCheckLocation locates a public check within one saved report.
var VerificationCheckLocation = Type("VerificationCheckLocation", func() {
	Description("Identifies one check in a saved report by its public scenario and position in that scenario's original check order.")
	Attribute("scenario_id", String, "Identifier of the public scenario that ran the check.", func() { MinLength(1) })
	Attribute("check_index", Int, "Zero-based position in the saved scenario's complete, unfiltered check list.", func() { Minimum(0) })
	Required("scenario_id", "check_index")
})

// VerificationRepairBuilder identifies the current assignment for a failed check.
var VerificationRepairBuilder = Type("VerificationRepairBuilder", func() {
	Description("A Builder's current repair assignment. The workspace repeats this identity when sending from the check so Highbay can refuse a send after reassignment.")
	Attribute("handle", String, "Registered Builder handle that owns the repair.", func() {
		Pattern(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,31}$`)
	})
	Attribute("service_key", String, "Service the Builder is repairing.", func() { MinLength(1) })
	Attribute("generation", String, "Identity derived from the saved repair assignment.", func() {
		Pattern(`^[0-9a-f]{64}$`)
	})
	Required("handle", "service_key", "generation")
})

// VerificationFailure summarizes a check failure in the build's repair view.
var VerificationFailure = Type("VerificationFailure", func() {
	Description("A concise explanation safe to share with the team. Hidden test names and diagnostics never appear.")
	Attribute("reason", String, "The reason this attempt could not pass or finish.", func() {
		MinLength(1)
		MaxLength(240)
	})
	Attribute("flow_key", String, "Agreed flow checked by the failed scenario, when the run records an exact match.")
	Attribute("service_key", String, "Agreed service checked by the failure, when the run records an exact match.")
	Attribute("check", VerificationCheckLocation, "Check represented by this row, when the reason comes from one public assertion.")
	Attribute("builder", VerificationRepairBuilder, "Builder who can receive a reply about this check. Omitted when there is no single current repair assignment.")
	Required("reason")
})

// VerificationAttempt identifies a saved attempt within its numbered build.
var VerificationAttempt = Type("VerificationAttempt", func() {
	Description("The outcome of one attempt, with an ordinal that stays the same after later attempts.")
	Extend(VerificationRunSummary)
	Attribute("number", Int, "The attempt's one-based acceptance order within this numbered build, including earlier targets.", func() { Minimum(1) })
	Attribute("target_id", BuildTargetID, "The accepted target checked by this attempt.")
	Attribute("failure_reasons", ArrayOf(VerificationFailure), "A bounded summary for a failed or unfinished attempt. Open the result for the full report.", func() { MaxLength(3) })
	Attribute("missing_required_test_count", Int,
		"Number of required public Story scenarios the suite did not declare. Returned only when the completed report omitted one or more known requirements.",
		func() { Minimum(1) })
	Attribute("startup_failure", VerificationStartupFailure, "The approved service or local dependency the person needs to address before retrying startup.")
	Required("number", "target_id", "failure_reasons")
})

// BuildVerificationProgress keeps the result that caused a repair available while work continues.
var BuildVerificationProgress = Type("BuildVerificationProgress", func() {
	Description("The newest attempt for this target and, during repair or a rerun, any earlier attempt that caused the repair.")
	Attribute("latest_attempt", VerificationAttempt, "The most recently accepted attempt for this target, including its observed state.")
	Attribute("repair_attempt", VerificationAttempt, "The earlier failed attempt whose repair is being checked. Omitted when that attempt is still the newest or when the repaired inputs pass.")
	Required("latest_attempt")
})

// BuildTargetProgress reports an open build's membership and saved controls.
var BuildTargetProgress = Type("BuildTargetProgress", func() {
	Description("The newest accepted target and the current state of its build. A worker still on an earlier target keeps its copy until its own next step.")
	Attribute("target", BuildTarget, "Newest accepted target, including one whose setup is still underway.")
	Attribute("previous_target", BuildTarget, "Earlier published target when workers are still on it while the newest target is prepared.")
	Attribute("setup", BuildTargetSetup, "The saved setup outcome for the newest target.")
	Attribute("phase", String, "Work the build is doing or the next outcome the owner can act on. In verification_unreadable, the latest result could not be read and the owner can verify the current target again. Pause is recorded independently.", func() {
		Enum("preparing", "setup_blocked", "implementing", "verifying", "verification_blocked", "verification_unreadable", "verification_failed", "repairing", "review_ready")
	})
	Attribute("paused", Boolean, "Whether Highbay has paused build assignment and checks for the target.")
	Attribute("running_attached_workers", ArrayOf(BuildWorker), "User-owned worker sessions still observed running after a pause.")
	Attribute("queued_services", ArrayOf(QueuedServiceWork), "Saved service work waiting for setup or an available Builder. Unassigned work carries the service key without an agent handle.")
	Attribute("assigned_workers", ArrayOf(BuildWorker), "Exact workers with unfinished work on this target, including a Builder asked to repair a previously checked service.")
	Attribute("worker_blockers", ArrayOf(BuildWorkerBlocker), "Assigned workers observed unable to continue after setup. An open working copy review remains visible when the build is paused.")
	Attribute("assembled_commit", String, "Exact candidate available for verification or trial when the target has assembled.", func() { Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$") })
	Attribute("auto_verify_failure", AutoVerifyFailure, "Saved failure when automatic verification could not start on the current assembled candidate; omitted once verification starts or before automatic verification runs.")
	Attribute("verification", BuildVerificationProgress, "Saved verification attempts when this target has been checked.")
	Attribute("service_startup", ServiceStartupStatus, "Startup for project-owned commands after Highbay publishes their locations. A target with only Highbay-generated commands has no review.")
	Required("target", "setup", "phase", "paused", "running_attached_workers", "queued_services", "assigned_workers", "worker_blockers")
})

// VerifiedBuildTarget links a saved target to its eligible passing proof.
var VerifiedBuildTarget = Type("VerifiedBuildTarget", func() {
	Description("A saved build target with the exact passed verification run eligible for approval.")
	Attribute("target", BuildTarget, "Target checked by the passed run.")
	Attribute("run_id", String, "Passed verification run identifier.", func() { MinLength(1) })
	Attribute("candidate_commit", String, "Full commit ID of the candidate that passed.", func() { Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$") })
	Attribute("report_digest", String, "SHA-256 digest of the report saved by the run.", func() { Pattern("^[0-9a-f]{64}$") })
	Required("target", "run_id", "candidate_commit", "report_digest")
})

// UnreadableRun names one saved verification run whose record could not be
// read, beside the readable runs it is missing from.
var UnreadableRun = Type("UnreadableRun", func() {
	Description("One saved verification run whose record could not be read and is therefore missing from the readable runs beside it. Its acceptance time is present when the damaged record's identity still names it.")
	Attribute("run_id", String, "Run ID of the unreadable saved run.")
	Attribute("accepted_at", String, "When the unreadable run was accepted, when its damaged record still names the time. Absent for a record that is not valid JSON.", func() {
		Format(FormatDateTime)
	})
	Required("run_id")
})

// BuildVerificationList shows the run history of one numbered build.
var BuildVerificationList = Type("BuildVerificationList", func() {
	Description("Saved runs for the build containing the requested target, newest first, including runs for earlier targets in the same build.")
	Attribute("current_target_id", BuildTargetID, "The newest accepted target of this build while it remains open.")
	Attribute("runs", ArrayOf(VerificationRun), "Saved verification runs for this numbered build, in descending acceptance order.")
	Attribute("mergeable_previous_target", VerifiedBuildTarget, "An earlier passed target the owner can explicitly approve and land while this build is open.")
	Attribute("merged_branch", MergedBranch, "Branch, commit, and passed run of the selected target when Highbay can observe its exact merge.")
	Attribute("unreadable_runs", ArrayOf(UnreadableRun), "Saved runs of this build whose records could not be read and are therefore missing from runs, in run ID order. Empty when every started run of this build was read: a non-empty list means this history is partial.")
	Attribute("unreadable_holds_approval", Boolean, "True when a damaged run for the requested target can be its latest accepted verification. Approve merge waits for the owner to verify that target again. Earlier damage and damage without a target do not hold approval.")
	Required("runs", "unreadable_runs", "unreadable_holds_approval")
})

// BuildTargetChanged gives the owner the accepted membership to review.
var BuildTargetChanged = Type("BuildTargetChanged", func() {
	Description("The target the owner saw differs from the newest accepted target. The refusal includes that target and its exact agreements when a build is still open.")
	Attribute("name", String, "Error name.", func() { Meta("struct:error:name") })
	Attribute("message", String, "What the owner can review before trying the action again.")
	Attribute("target", BuildTarget, "Newest target already accepted into the open build, including a target whose setup is still underway.")
	Required("name", "message")
})

// SetAsideChangeResult is what one Set aside did to the build, decided with
// the save itself, so a later change by someone else cannot alter it.
var SetAsideChangeResult = Type("SetAsideChangeResult", func() {
	Description("What setting the agreement aside did to the open build, decided when Highbay saved it. The page reads the workspace separately for the requests and builds shown now.")
	Attribute("build", String, "ended: no earlier agreement stayed in the build, so the build ended and kept its working copies and commits. stays_open: the build stays open with its earlier agreements; this does not say whether its agents are working. unchanged: the agreement was waiting or already set aside, so this request changed no build.", func() {
		Enum("ended", "stays_open", "unchanged")
	})
	Required("build")
})

// buildTargetMethods declares the owner's entry point into a continuous build.
func buildTargetMethods() {
	Method("defer_proposal", func() {
		Description("Take the exact proposal and its open questions out of Needs you so the owner can review it later. The proposal stays available to read, answer, and agree to. Success confirms that the requested deferral was saved.")
		Payload(ChangeRevision)
		Error("not_found", ErrorResult, "The named Change Card does not exist.")
		Error("conflict", ErrorResult, "The proposed revision changed or has already been confirmed.")
		HTTP(func() {
			POST("/changes/{change_id}/defer")
			Response(StatusNoContent)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})

	Method("add_to_build", func() {
		Description("Add an ordered prefix of the waiting agreements to the build. Highbay checks the exact agreements and the newest accepted target, then saves the new target before carrying work to it. Starting without an open build takes the same action. A repeat of an accepted addition returns that target. A stale request returns the target to review.")
		Payload(func() {
			Attribute("agreements", ArrayOf(BuildAgreement), "Exact prefix of agreements the owner chose to add, in the design order shown.", func() { MinLength(1) })
			OneOf("base", "The state the owner saw before adding these agreements.", func() {
				TypeName("ActiveBuildState")
				Meta("oneof:json:flatten")
				Meta("oneof:type:field", "kind")
				Attribute("no_open_build", func() {
					Description("The owner saw a project without an open build and chose to start one.")
					Attribute("choices", MapOf(String, RoleAgentModel, func() {
						Key(func() { Enum("builder", "test_writer") })
					}), "Worker executable, model, and effort for the new build. Omit to use saved preferences.")
				})
				Attribute("current_target", func() {
					Description("The owner saw an open build and chose to add work to it.")
					Attribute("target_id", BuildTargetID, "Newest accepted target the owner saw.")
					Required("target_id")
				})
			})
			Required("agreements", "base")
		})
		Result(BuildTargetProgress)
		buildStartRefusals()
		Error("team_unavailable", ErrorResult, "Highbay could not check a selected worker client's launch options or save its preference before accepting the build.")
		Error("not_found", ErrorResult, "An agreement named in the request could not be found.")
		Error("target_changed", BuildTargetChanged, "Another action changed the newest accepted target. Review its agreements before adding to the build.")
		Error("conflict", ErrorResult, "The requested agreements no longer match the current ready prefix, the build cannot start from the current project, or the project's build history is damaged and the message names the reset.")
		Error("unprocessable", ErrorResult, "The agreements require design reconciliation before Highbay can prepare their combined target.")
		Error("unavailable", ErrorResult, "The server could not accept the target, or could not open the project's build history this time. Review the saved agreements before retrying.")
		HTTP(func() {
			POST("/build/target")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("target_changed", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
			Response("team_unavailable", StatusServiceUnavailable)
			buildStartRefusalResponses()
		})
	})

	Method("pause_build", func() {
		Description("Pause the named build target before stopping its managed Builders and Tester. Existing working copies, commits, checks and agreements stay available. Highbay reports user-owned workers still observed running so the person can stop them in their own terminals.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "Target identity the owner saw when choosing Pause.")
			Required("target_id")
		})
		Result(BuildTargetProgress)
		Error("target_changed", BuildTargetChanged, "The target changed after the owner opened the pause confirmation.")
		Error("unavailable", ErrorResult, "Highbay could not record the pause for this build.")
		HTTP(func() {
			POST("/build/target/{target_id}/pause")
			Response(StatusOK)
			Response("target_changed", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("resume_build", func() {
		Description("Resume build work from its saved folders. When the project commit moved while paused, Highbay checks the current agreement against it and prepares a target for that commit before reassigning work.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "Target identity the owner saw when choosing Resume.")
			Required("target_id")
		})
		Result(BuildTargetProgress)
		Error("target_changed", BuildTargetChanged, "The target changed after the owner opened the paused build.")
		Error("conflict", ErrorResult, "The project needs design reconciliation before work can resume.")
		Error("unavailable", ErrorResult, "Highbay could not record resumption for this build.")
		HTTP(func() {
			POST("/build/target/{target_id}/resume")
			Response(StatusOK)
			Response("target_changed", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("finish_build_setup", func() {
		Description("Continue the saved setup of the named target from the step that stopped. The target keeps the same agreement membership and working copies.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "Target identity whose stopped setup the owner saw.")
			Required("target_id")
		})
		Result(BuildTargetProgress)
		Error("target_changed", BuildTargetChanged, "The target changed after the owner saw the stopped setup.")
		Error("conflict", ErrorResult, "The named target has no stopped setup to finish.")
		Error("unavailable", ErrorResult, "Highbay could not resume setup for this build.")
		HTTP(func() {
			POST("/build/target/{target_id}/finish-setup")
			Response(StatusOK)
			Response("target_changed", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("start_build_workers", func() {
		Description("Start missing assigned Builders and Tester for the exact ready target the owner saw. Running and attached workers keep their terminals.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "Target whose missing agents the owner chose to start.")
			Required("target_id")
		})
		Result(BuildTargetProgress)
		Error("target_changed", BuildTargetChanged, "The target changed before the owner started its workers.")
		Error("conflict", ErrorResult, "The build is paused or its setup is incomplete.")
		Error("unprocessable", ErrorResult, "An agent preference or client policy prevents the worker from starting.")
		Error("unavailable", ErrorResult, "Highbay could not start the missing workers. The target and copies are still available.")
		HTTP(func() {
			POST("/build/target/{target_id}/start-workers")
			Response(StatusOK)
			Response("target_changed", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("check_build_working_copy", func() {
		Description("Recheck the working copy the project owner reviewed without modifying its files, index or refs. If the obstruction is gone, Highbay retires the request and resumes the assignment or the Tester's submitted report. An in-use conflict leaves the previous evidence in place. When the branch update has changed, Highbay retries it with a fresh check before writing.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "The build target displayed when the owner opened the review.")
			Attribute("review_id", WorkingCopyReviewID, "The working copy review the owner chose to recheck.")
			Required("target_id", "review_id")
		})
		Result(BuildTargetProgress)
		Error("target_changed", BuildTargetChanged, "The build changed before Highbay could finish the check.")
		Error("conflict", ErrorResult, "A Git operation, index lock, or other active operation prevents the check, or the target cannot accept work.")
		Error("unavailable", ErrorResult, "Highbay could not read the working copy or record the check.")
		HTTP(func() {
			POST("/build/target/{target_id}/working-copy-reviews/{review_id}/check")
			Response(StatusOK)
			Response("target_changed", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("list_build_ignored_collision_paths", func() {
		Description("List ignored files that currently block a branch switch or update for an open working copy review, even while the build is paused. Only the project owner can read their path labels. The saved review and assignment stay in place.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "The current build target whose review the owner opened.")
			Attribute("review_id", WorkingCopyReviewID, "The open working copy review whose ignored paths the owner wants to locate.")
			Attribute("cursor", String, "Continuation for an earlier page of the same listing.", func() { MaxLength(256) })
			Required("target_id", "review_id")
		})
		Result(IgnoredCollisionPage)
		Error("not_found", ErrorResult, "The working copy review is no longer open.")
		Error("target_changed", BuildTargetChanged, "The build target changed before Highbay could list the paths.")
		Error("conflict", ErrorResult, "The copy is busy, build setup is unfinished, or the listing changed. The owner can reopen the list.")
		Error("unprocessable", ErrorResult, "The continuation does not identify a page in this listing.")
		Error("unavailable", ErrorResult, "Highbay could not read the working copy or the assigned branch.")
		HTTP(func() {
			GET("/build/target/{target_id}/working-copy-reviews/{review_id}/ignored-paths")
			Param("cursor")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("target_changed", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("list_build_working_copy_files", func() {
		Description("List the files the Builder working on one service in the current target changed: its commits since the assignment's base and what it has not committed yet, read from its working copy now. Only the project owner can read them. More files can be read from the same listing and search.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "The current build target, as Build shows it.")
			Attribute("service_key", String, "The service whose Builder's copy the owner opens.", func() {
				MinLength(1)
				MaxLength(128)
			})
			Attribute("query", String, "Case-insensitive text to find in the displayed label or the exact path.", func() { MaxLength(512) })
			Attribute("cursor", String, "Continuation if the owner is reading more matches from this listing.", func() { MaxLength(256) })
			Required("target_id", "service_key")
		})
		Result(WorkingCopyFiles)
		Error("not_found", ErrorResult, "The target has no such service, or the Builder's registered working copy is missing.")
		Error("service_not_in_progress", ErrorResult, "No Builder is working on the service in this target: its work is queued or finished.")
		Error("target_changed", BuildTargetChanged, "The target is no longer the newest one accepted into the build.")
		Error("working_copy_busy", ErrorResult, "The Builder’s files are busy. Try again in a moment.")
		Error("conflict", ErrorResult, "The service's Builder or its copy changed while Highbay read it, or the continuation belongs to an earlier listing. The owner can reopen the current list.")
		Error("unprocessable", ErrorResult, "The continuation does not apply to this search or service.")
		Error("unavailable", ErrorResult, "Highbay could not read the working copy or its commits.")
		HTTP(func() {
			GET("/build/target/{target_id}/services/{service_key}/working-copy/files")
			Param("query")
			Param("cursor")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("service_not_in_progress", StatusConflict)
			Response("target_changed", StatusConflict)
			Response("working_copy_busy", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("get_build_working_copy_file", func() {
		Description("Open one file from a listing of the Builder's changes on one service. Return its current text and its committed, staged and unstaged comparisons. Only the project owner can read it.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "The build target of the listing.")
			Attribute("service_key", String, "The service of the listing.", func() {
				MinLength(1)
				MaxLength(128)
			})
			Attribute("revision", WorkingCopyListingRevision, "The listing from which the owner selected the file.")
			Attribute("file", GitPathKey, "File identity from that listing.")
			Required("target_id", "service_key", "revision", "file")
		})
		Result(WorkingCopyFileDetail)
		Error("not_found", ErrorResult, "The target has no such service, or the Builder's registered working copy is missing.")
		Error("service_not_in_progress", ErrorResult, "No Builder is working on the service in this target: its work is queued or finished.")
		Error("working_copy_file_missing", ErrorResult, "The selected path is absent from the current listing.")
		Error("target_changed", BuildTargetChanged, "The target is no longer the newest one accepted into the build.")
		Error("working_copy_busy", ErrorResult, "The Builder’s files are busy. Try again in a moment.")
		Error("conflict", ErrorResult, "The listing, the selected file, or the service's Builder or its copy changed. The owner can reopen the current list.")
		Error("unprocessable", ErrorResult, "The supplied file identity does not address a file.")
		Error("unavailable", ErrorResult, "Highbay could not read the current file, its Git entries or its commits.")
		HTTP(func() {
			GET("/build/target/{target_id}/services/{service_key}/working-copy/file")
			Param("revision")
			Param("file")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("service_not_in_progress", StatusConflict)
			Response("working_copy_file_missing", StatusNotFound)
			Response("target_changed", StatusConflict)
			Response("working_copy_busy", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("list_service_commit_files", func() {
		Description("List the paths the commits of one finished service changed in the current target, from the commit the service started from to the commit Highbay checked. Highbay reads the project's commits, never a Builder's working copy, so the listing stays the same after the Builder's slot takes other work. Only the project owner can read it. More files can be read from the same listing and search.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "The current build target, as Build shows it.")
			Attribute("service_key", String, "The finished service whose commits the owner opens.", func() {
				MinLength(1)
				MaxLength(128)
			})
			Attribute("query", String, "Case-insensitive text to find in the displayed label or the exact path.", func() { MaxLength(512) })
			Attribute("cursor", String, "Continuation if the owner is reading more matches from this listing.", func() { MaxLength(256) })
			Required("target_id", "service_key")
		})
		Result(ServiceCommitFiles)
		Error("not_found", ErrorResult, "The target has no such service.")
		Error("service_not_checked", ErrorResult, "The service has no checked commit in this target: its work is queued or a Builder is still working on it.")
		Error("commit_unavailable", ErrorResult, "The service's checked commit or the commit it started from is no longer in the repository. The message names which.")
		Error("target_changed", BuildTargetChanged, "The target is no longer the newest one accepted into the build.")
		Error("conflict", ErrorResult, "The continuation belongs to an earlier listing or search. The owner can reopen the list.")
		Error("unprocessable", ErrorResult, "The continuation does not apply to this search or service.")
		Error("unavailable", ErrorResult, "Highbay could not read the service's commits.")
		HTTP(func() {
			GET("/build/target/{target_id}/services/{service_key}/commit/files")
			Param("query")
			Param("cursor")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("service_not_checked", StatusConflict)
			Response("commit_unavailable", StatusConflict)
			Response("target_changed", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("get_service_commit_file", func() {
		Description("Open one file from a listing of a finished service's commits. Return its text at the commit the service started from and at its checked commit, with the comparison between them. Only the project owner can read it.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "The build target of the listing.")
			Attribute("service_key", String, "The service of the listing.", func() {
				MinLength(1)
				MaxLength(128)
			})
			Attribute("commit", RepositoryCommit, "The checked commit of the listing from which the owner selected the file.")
			Attribute("file", GitPathKey, "File identity from that listing.")
			Required("target_id", "service_key", "commit", "file")
		})
		Result(FileChangeDetail)
		Error("not_found", ErrorResult, "The target has no such service.")
		Error("service_not_checked", ErrorResult, "The service has no checked commit in this target: its work is queued or a Builder is still working on it.")
		Error("commit_unavailable", ErrorResult, "The service's checked commit or the commit it started from is no longer in the repository. The message names which.")
		Error("service_commit_file_missing", ErrorResult, "The service's commits do not change the selected path.")
		Error("target_changed", BuildTargetChanged, "The target is no longer the newest one accepted into the build.")
		Error("conflict", ErrorResult, "Highbay checked a different commit for the service since the listing. The owner can reopen the list.")
		Error("unprocessable", ErrorResult, "The supplied file identity does not address a file.")
		Error("unavailable", ErrorResult, "Highbay could not read the file at either commit.")
		HTTP(func() {
			GET("/build/target/{target_id}/services/{service_key}/commit/file")
			Param("commit")
			Param("file")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("service_not_checked", StatusConflict)
			Response("commit_unavailable", StatusConflict)
			Response("service_commit_file_missing", StatusNotFound)
			Response("target_changed", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("set_aside_change", func() {
		Description("Take the agreement out of build work. Highbay keeps a request's current agreement set aside so it can be restored. An older agreement only leaves the build, and the newer one stays where the person left it. Highbay checks that it still waits or belongs to the target the person saw. Dependent designs return to the Architect for reconciliation. Setting aside the last agreement ends the build and keeps its working copies and commits.")
		Payload(func() {
			Attribute("agreement", BuildAgreement, "Exact agreement the owner decided to set aside.")
			OneOf("from", "Where the owner saw the agreement before setting it aside.", func() {
				TypeName("AgreementPlacement")
				Meta("oneof:json:flatten")
				Meta("oneof:type:field", "kind")
				Attribute("waiting", BuildWaitingAgreement)
				Attribute("current_target", func() {
					Description("The owner saw this agreement in the current build.")
					Attribute("target_id", BuildTargetID, "Newest accepted target whose membership the owner saw.")
					Required("target_id")
				})
			})
			Required("agreement", "from")
		})
		Result(SetAsideChangeResult)
		Error("not_found", ErrorResult, "The agreement could not be found.")
		Error("target_changed", BuildTargetChanged, "The agreement entered another target after the owner opened the confirmation.")
		Error("conflict", ErrorResult, "The agreement changed after the owner opened the confirmation.")
		Error("unavailable", ErrorResult, "Highbay could not read the current target in the project checkout.")
		HTTP(func() {
			POST("/build/set-aside")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("target_changed", StatusConflict)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("restore_set_aside_change", func() {
		Description("Return an agreement that was set aside to the waiting designs. Success confirms that the exact agreement was restored. The Architect checks it with earlier changes before it becomes eligible to enter a build.")
		Payload(BuildAgreement)
		Error("not_found", ErrorResult, "The agreement could not be found.")
		Error("conflict", ErrorResult, "The named agreement is no longer set aside, or a newer agreement replaced it.")
		HTTP(func() {
			POST("/build/set-aside/restore")
			Response(StatusNoContent)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})

	Method("verify_build_target", func() {
		Description("Start a new verification of the exact current assembled target selected by the owner. Highbay chooses the candidate and accepted tests, records the run, and continues it if the browser disconnects.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "Current assembled target the owner chose to verify again.")
			Required("target_id")
		})
		Result(VerificationRun)
		Error("not_found", ErrorResult, "The requested target does not exist.")
		Error("conflict", ErrorResult, "The target is no longer current, or its candidate or tests are not ready.")
		Error("target_changed", BuildTargetChanged, "The target was replaced or its build ended before verification was accepted.")
		Error("not_implemented", ErrorResult, "Verification is not configured on this server.")
		Error("unavailable", ErrorResult, "Highbay could not read or accept verification for this target.")
		HTTP(func() {
			POST("/build/target/{target_id}/verify")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("target_changed", StatusConflict)
			Response("not_implemented", StatusNotImplemented)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("list_target_verifications", func() {
		Description("List the selected numbered build's verification runs by exact target, including historical runs after a target changes or a build ends.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "A current or historical target belonging to the numbered build to review.")
			Required("target_id")
		})
		Result(BuildVerificationList)
		Error("not_found", ErrorResult, "The requested target does not exist.")
		Error("unavailable", ErrorResult, "Highbay could not read the saved verification history for this build.")
		HTTP(func() {
			GET("/build/target/{target_id}/verifications")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("run_checks_again", func() {
		Description("Start a checks-only build for the exact merged target whose agreements changed no service. Highbay reads the current checked-out project commit and keeps the earlier merge in the project record.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "Earlier merged target the owner chose to check again.")
			Required("target_id")
		})
		Result(BuildTargetProgress)
		Error("not_found", ErrorResult, "The earlier target could not be found.")
		Error("conflict", ErrorResult, "The target is ineligible for a checks-only build, or another build has opened.")
		Error("unavailable", ErrorResult, "Highbay could not accept the checks-only build.")
		HTTP(func() {
			POST("/build/target/{target_id}/check-again")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("prepare_tests_again", func() {
		Description("Prepare the required tests again on the same build after Highbay could not prepare them. The owner sends the target_id and attempt that get_build shows in tests.preparation.next when its action is prepare_again. Highbay gives the test writer its assignment again as the next attempt, unread, and the test writer's next get_test_writer_assignment prepares the tests. The build, its branches and the Builder's work stay as they are.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "The build target whose test preparation failed, from prepare_again.")
			Attribute("attempt", Int, "The failed preparation's attempt, from prepare_again.", func() { Minimum(0) })
			Required("target_id", "attempt")
		})
		Error("conflict", ErrorResult, "Nothing changed. Either the failure is no longer the build's current one, because its target or attempt changed or the tests are already being prepared again, or it cannot be prepared again now, because the build is paused, an earlier preparation's commands wait for the owner's confirmation, or an earlier Highbay version saved it. In the second case the message gives the build's current step.")
		Error("unavailable", ErrorResult, "The project server is shutting down.")
		HTTP(func() {
			POST("/build/target/{target_id}/tests/prepare-again")
			Response(StatusNoContent)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
}
