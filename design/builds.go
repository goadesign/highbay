// This file declares builds: the user's decision to build a confirmed change
// at one revision, and the builder's and the test writer's assignments for
// that build.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// testsNotJudged is the sentence every accepted result of the test writer's
// tests carries: what Highbay's check established and what it left to the
// user. The control plane writes it from its own constant of the same name,
// and a test there compares the two through the generated contract.
const testsNotJudged = "Highbay checked that these tests build into the generated test program and declare every required scenario; it did not judge what they assert."

const (
	// workerWaitOwnerDescription names who makes a paused build available.
	workerWaitOwnerDescription = "owner means the person paused the build and must resume it."
	// workerWaitTargetSetupDescription names when a new target can serve workers.
	workerWaitTargetSetupDescription = "target_setup means Highbay can serve the assignment when target setup makes the working copy ready."
)

// TestsNotUsed is how a build reads when no test writer is used.
var TestsNotUsed = Type("TestsNotUsed", func() {
	Description("No test writer is used: the project verifies with the evaluator stored with highbay verification set. Every read of a build in such a project shows this, whatever the build recorded.")
})

// TestsAssigned is the test writer's state before it reports its tests finished.
var TestsAssigned = Type("TestsAssigned", func() {
	Description("Highbay assigned the tests for this build; the test writer has not reported them finished.")
})

// TestsReported is the test writer's state after it reported its tests finished.
var TestsReported = Type("TestsReported", func() {
	Description("The test writer reported its tests finished at this build's revision. Highbay checks them right after each report; its verdict replaces this state.")
})

// TestsNeedChanges is the test writer's state after Highbay found problems.
var TestsNeedChanges = Type("TestsNeedChanges", func() {
	Description("Highbay checked the reported tests and found problems the test writer must fix before reporting again, including a working copy that is off its build's branch or holds another build's work. Their text is in get_test_writer_assignment and, for the user, in get_test_findings.")
	Attribute("finding_count", Int, "Number of problems Highbay found.", func() { Minimum(1) })
	Attribute("checked_at", String, "When Highbay's check reached this verdict.", func() { Format(FormatDateTime) })
	Required("finding_count", "checked_at")
})

// TestsAccepted is the test writer's state after Highbay accepted its tests.
var TestsAccepted = Type("TestsAccepted", func() {
	Description("Highbay checked the reported tests and recorded them as a commit.")
	Attribute("commit", String, "Full commit ID Highbay recorded the accepted tests at (40 or 64 lowercase hex characters).", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
	})
	Attribute("checked_at", String, "When Highbay's check reached this verdict.", func() { Format(FormatDateTime) })
	Attribute("not_judged", String, "What Highbay's check did not judge, always the same sentence.", func() { Enum(testsNotJudged) })
	Required("commit", "checked_at", "not_judged")
})

// TestsCouldNotRun is the test writer's state when Highbay could not prepare
// the required tests or could not check a report.
var TestsCouldNotRun = Type("TestsCouldNotRun", func() {
	Description("Highbay could not prepare the required tests before the test writer's first report, or could not check a reported set of tests, for a cause the test writer cannot fix. step says what happens next. preparation is present for a preparation failure and carries the repair and action that step describes.")
	Attribute("reason", String, "Why Highbay could not prepare or check the tests.", func() {
		MinLength(1)
		MaxLength(1024)
	})
	Attribute("step", String, "The next step so the tests can be prepared or checked. It names who takes it, or addresses the user directly.", func() {
		MinLength(1)
		MaxLength(512)
	})
	Attribute("next_actor", String, "Who takes step, derived from the current state on every read. user: the user acts, for example fixing the project, preparing the tests again, resuming the build or confirming in the paused check notice. highbay: Highbay still holds the earlier check's files and finishes it. test_writer: Highbay gave the test writer its assignment again, and its next report is checked.", func() {
		Enum("user", "highbay", "test_writer")
	})
	Attribute("checked_at", String, "When Highbay stopped preparing or checking the tests.", func() { Format(FormatDateTime) })
	Attribute("preparation", TestPreparationRecovery, "Present exactly when Highbay could not prepare the required tests before the test writer's first report; absent when Highbay could not check a report. Highbay derives it together with step and next_actor.")
	Required("reason", "step", "next_actor", "checked_at")
})

// TestPreparationRecovery is how the owner gets the required tests prepared
// again on the same build.
var TestPreparationRecovery = Type("TestPreparationRecovery", func() {
	Description("How the owner gets the required tests prepared again on this build, derived on every read from the saved failure, the build's pause, and an earlier preparation whose commands may still run. The build, its branches and the Builder's work stay as they are.")
	OneOf("repair", "What the project needs before the tests are prepared again: none; dependency_download when Go could not download the test module's dependencies where Highbay runs; or working_copy when the test module in the Tester's working copy could not be written. step says the same in words.", func() {
		TypeName("TestPreparationRepair")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("none", NoRepairNeeded)
		Attribute("dependency_download", DependencyDownloadCheck)
		Attribute("working_copy", WritableTestModuleRepair)
	})
	OneOf("next", "The owner's next action: prepare_again with prepare_tests_again; resume_first when the build is paused, before the tests can be prepared again or an earlier preparation's stop can be confirmed; confirm_stopped with confirm_check_stopped when the commands of an earlier preparation may still run; or earlier_version when an earlier Highbay version saved this failure, so the tests cannot be prepared again on this build.", func() {
		TypeName("TestPreparationNext")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "action")
		Attribute("prepare_again", TestPreparationRetry)
		Attribute("resume_first", PausedBuildResume)
		Attribute("confirm_stopped", StoppedCommandsConfirmation)
		Attribute("earlier_version", EarlierVersionFailure)
	})
	Required("repair", "next")
})

// NoRepairNeeded is a preparation failure the project need not fix first.
var NoRepairNeeded = Type("NoRepairNeeded", func() {
	Description("Nothing in the project needs fixing before the tests are prepared again.")
})

// DependencyDownloadCheck is a failed download of the test module's
// dependencies, with an optional local diagnostic.
var DependencyDownloadCheck = Type("DependencyDownloadCheck", func() {
	Description("Go could not download the test module's dependencies on the machine running Highbay. step says which settings to check there. command, run in folder, is an optional local diagnostic that shows Go's error: it runs with the caller's own environment, so a download that works there does not prove Highbay's works, and Go can rewrite that folder's go.mod to fix inconsistencies.")
	Attribute("folder", String, "The test module's folder, relative to the project folder, for example eval.", func() { MinLength(1) })
	Attribute("command", String, "The optional local diagnostic to run in folder. It holds no setting values.", func() { MinLength(1) })
	Required("folder", "command")
})

// WritableTestModuleRepair is a test module Highbay could not write.
var WritableTestModuleRepair = Type("WritableTestModuleRepair", func() {
	Description("Highbay could not write the test module in the Tester's working copy, in folder. The folder must be writable and the disk must have free space.")
	Attribute("folder", String, "The Tester's working copy, relative to the project folder, for example .highbay-tests.", func() { MinLength(1) })
	Required("folder")
})

// TestPreparationRetry identifies the failed preparation prepare_tests_again
// retries.
var TestPreparationRetry = Type("TestPreparationRetry", func() {
	Description("The owner can prepare the tests again on this build with prepare_tests_again, sending target_id and attempt.")
	Attribute("target_id", BuildTargetID, "The build target whose test preparation failed.")
	Attribute("attempt", Int, "The failed preparation's attempt on this target: 0 for the first preparation, one more each time the owner prepares the tests again.", func() { Minimum(0) })
	Required("target_id", "attempt")
})

// PausedBuildResume is a paused build the owner resumes first.
var PausedBuildResume = Type("PausedBuildResume", func() {
	Description("The build is paused. After Resume build, the owner can prepare the tests again, or confirm that an earlier preparation's commands ended.")
})

// StoppedCommandsConfirmation names the earlier preparation the owner
// confirms stopped.
var StoppedCommandsConfirmation = Type("StoppedCommandsConfirmation", func() {
	Description("Highbay could not confirm that the commands of an earlier preparation ended. The owner checks them and confirms with confirm_check_stopped; Highbay then gives the test writer its assignment again, and its next read prepares the tests. WorkspaceOverview.tester_check_recovery shows the same operation.")
	Attribute("op_id", String, "The operation ID for confirm_check_stopped.", func() { Pattern("^[0-9a-f]{32}$") })
	Required("op_id")
})

// EarlierVersionFailure is a preparation failure an earlier Highbay version
// saved.
var EarlierVersionFailure = Type("EarlierVersionFailure", func() {
	Description("A Highbay version before v0.5.0 saved this failure. It stays readable with its reason, but this version cannot prepare the tests again on this build.")
})

// TestsNotYetAccepted is the builder's view of a build with no accepted tests.
var TestsNotYetAccepted = Type("TestsNotYetAccepted", func() {
	Description("The build records no accepted tests.")
})

// TestWriterProgress is the test writer's state and whether it read its assignment.
var TestWriterProgress = Type("TestWriterProgress", func() {
	Description("Where the test writer's assignment for one build stands.")
	OneOf("tests", "The tests' state: not_used when the project has stored verification settings; otherwise assigned, reported, needs_changes with the number of Highbay's findings, accepted with the commit Highbay recorded, or could_not_run with the reason and the user's step. Each verdict carries the time Highbay reached it.", func() {
		TypeName("WrittenTestProgress")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("not_used", TestsNotUsed)
		Attribute("assigned", TestsAssigned)
		Attribute("reported", TestsReported)
		Attribute("needs_changes", TestsNeedChanges)
		Attribute("accepted", TestsAccepted)
		Attribute("could_not_run", TestsCouldNotRun)
	})
	Attribute("read", Boolean, "True once the test writer read this assignment in full with get_test_writer_assignment. Completing the owner's confirmation of stopped commands makes the assignment unread again.")
	Attribute("report", Int, "Number of the test writer's latest report of this build: 0 until its first report, and one more with each report_tests_finished.", func() {
		Minimum(0)
	})
	Required("tests", "read", "report")
})

// BuilderProgress says whether the builder read its assignment and what it
// has recorded since: its branch's commit and its latest check.
var BuilderProgress = Type("BuilderProgress", func() {
	Description("The builder's assignment for one build. It exists from the moment the user starts the build; verification of the build's revision, not the assignment, judges the builder's work. branch, head_commit and the last check are three independent recorded facts: none says that a check or a verification ran on head_commit.")
	Attribute("read", Boolean, "True once the builder read this assignment in full with get_builder_assignment.")
	Attribute("branch", String, "The build's builder branch, highbay/build-<n>.")
	Attribute("head_commit", String, "The commit the builder's branch points at, returned by get_build and reflected in list_changes.version: present while the build is still building, once the branch exists and points at another commit than the one the build started from. Omitted in other states. A passed build records its verified candidate_commit in taking.", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
	})
	Attribute("last_check_passed", Boolean, "Whether the builder's latest completed check_project in this build passed; absent until one completed. The check covered the builder's working folder as it was then, committed or not.")
	Attribute("last_check_at", String, "When that check_project completed; absent with last_check_passed.", func() { Format(FormatDateTime) })
	Required("read")
})

// BuildBuilding says no verification of the open build has passed yet.
var BuildBuilding = Type("BuildBuilding", func() {
	Description("No verification of this build has passed yet, so there is nothing to merge: the builder finishes it, or the user drops it.")
})

// BuildVerificationUnreadable identifies an open build whose latest result is unknown.
var BuildVerificationUnreadable = Type("BuildVerificationUnreadable", func() {
	Description("Highbay could not read the latest verification for this build's current target. The open build remains available so the owner can verify the same target again. Decisions that require a passing result wait for readable evidence.")
})

// BuildPassedTests names the tests' commit a passed run used and its branch.
var BuildPassedTests = Type("BuildPassedTests", func() {
	Description("The accepted tests' commit a passed run used, which the user merges after the builder's commit, and the build's test-writer branch, where this commit was verified.")
	Attribute("commit", String, "Commit Highbay recorded the accepted tests at.", func() { Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$") })
	Attribute("branch", String, "The build's test-writer branch, highbay/tests-<n>, where this commit was verified.")
	Required("commit", "branch")
})

// BuildPassed names what the user merges to take the open build.
var BuildPassed = Type("BuildPassed", func() {
	Description("A verification of this build passed and the user has not merged it: the commits of its newest passed run, which the user merges into the branch checked out in the project folder, the builder's first, then the tests'.")
	Attribute("run_id", String, "The newest passed run; get_verification takes it.")
	Attribute("candidate_commit", String, "The builder's commit the run passed.", func() { Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$") })
	Attribute("candidate_branch", String, "The build's builder branch, highbay/build-<n>, where this commit was verified.")
	OneOf("tests", "written_tests with the accepted tests' commit to merge after the builder's; evaluator when the project verifies with its stored evaluator, whose tests are not merged.", func() {
		TypeName("MergeableTestSuite")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "source")
		Attribute("evaluator", OperatorEvaluatorTests)
		Attribute("written_tests", BuildPassedTests)
	})
	Attribute("base_in_branch", Boolean, "False when the branch checked out in the project folder no longer holds the commit this build started from, because its history was rewritten: merging these commits brings that history back, and dropping the build and building again starts from the branch as it is.")
	Required("run_id", "candidate_commit", "candidate_branch", "tests", "base_in_branch")
})

// BuildMerged says the user took the open build.
var BuildMerged = Type("BuildMerged", func() {
	Attribute("target_id", BuildTargetID, "Exact accepted target whose candidate and tests reached the project branch.")
	Attribute("run_id", String, "Passed verification run matching the integrated result.", func() { MinLength(1) })
	Required("target_id", "run_id")
	Description("The branch checked out in the project folder holds the commits of one passed run of this build: the builder's and, for written tests, the tests'. Each is held by merge or by a squash commit that holds every file it changed as that commit has it. This build no longer blocks starting another build; Adding new agreements still checks the current project and design.")
})

// BuildDropped says the user dropped the open build.
var BuildDropped = Type("BuildDropped", func() {
	Description("The user dropped this build with drop_build: Highbay builds nothing on it, no role has work for it, and it no longer blocks starting another build. An agreement drafted before the drop still cannot be built: get_build's drafted_before_drop reports it for each change, and add_to_build refuses it with drafted_before_drop until the guide refreshes the draft and revises the change and the user adopts the revision.")
	Attribute("kept_branches", ArrayOf(String), "The build's own branches that exist and hold a commit made after the build's base, where its work stays (git log <branch> shows it); empty when nothing was committed for it.")
	Required("kept_branches")
})

// BuilderSliceProgress reports one per-service implementation slice in an adaptive multi-service build.
var BuilderSliceProgress = Type("BuilderSliceProgress", func() {
	Description("Observed assignment, immutable base_generation, check verdict, and branch state of one service slice in a build.")
	Attribute("service_key", String, "Service key under services/<service_key>/ owned by this slice.", func() { MinLength(1) })
	Attribute("state", String, "Slice lifecycle state: queued, active, checked, or needs_changes.", func() {
		Enum("queued", "active", "checked", "needs_changes")
	})
	Attribute("worker_handle", String, "Chorus handle of the Builder worker currently owning or having completed this slice.")
	Attribute("branch", String, "Git branch where this slice commits its work.")
	Attribute("base_generation", Int, "Immutable numbered base commit generation (highbay/base-<n>-g<k>) this slice is bound to.", func() {
		Minimum(0)
	})
	Attribute("adopted_target_id", BuildTargetID, "Build target the service's working copy or carried commits have joined.")
	Attribute("update_state", String, "Work to join the newest build target. Omitted when the slice has no update in progress.", func() {
		Enum("rechecking", "updating", "waiting", "notified")
	})
	Attribute("conflict_paths", ArrayOf(String), "Repository paths the service's Builder must reconcile after carrying work. Empty when no paths conflicted.")
	Attribute("slice_commit", String, "Verified commit ID of this slice when state is checked.", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
	})
	Attribute("last_check_passed", Boolean, "Whether the latest completed check_project on this slice passed.")
	Attribute("last_check_at", String, "Timestamp when the latest check_project on this slice completed.", func() { Format(FormatDateTime) })
	Attribute("finding_count", Int, "Number of repair or check findings currently open on this slice.", func() { Minimum(0) })
	Required("service_key", "state", "base_generation", "finding_count", "conflict_paths")
})

// EarlyAgreementReview reports the review the person waived and evidence received after they agreed.
var EarlyAgreementReview = Type("EarlyAgreementReview", func() {
	Description("Review evidence for an agreement made before the Skeptic finished. The findings describe design risks and checks observed after agreement. The verification result still describes the built candidate.")
	Attribute("proposal_revision", String, "Exact proposal revision the person accepted before its review finished.", func() {
		Pattern("^[0-9a-f]{64}$")
	})
	Attribute("reported", Boolean, "True after the Skeptic submitted the waived review, including a review with no findings.")
	Attribute("late_findings", ArrayOf(SkepticFinding), "Observations on that proposal received after agreement. An empty array with reported=true means the Skeptic submitted no findings.")
	Required("proposal_revision", "reported", "late_findings")
})

// StartedBuild is a change's build as the user started it.
var StartedBuild = Type("StartedBuild", func() {
	Description("The usable build the user started for a change, with the builder's assignment and the test writer's progress when one is used. A build started with only the builder remains usable while stored verification settings supply its tests.")
	Attribute("target_progress", BuildTargetProgress, "Accepted target membership, saved setup state, and whether its build work is paused.")
	Attribute("request_revision", String, "Change Card revision the user built.")
	Attribute("started_at", String, "When the user started this build.", func() { Format(FormatDateTime) })
	Attribute("in_force", Boolean, "True when request_revision is the change's agreed revision, the one in force, as get_build reports it. It stays true while a proposed revision waits and when a refreshed draft is adopted without changing request_revision. If adoption or confirmation changes the agreed request_revision, it becomes false; the assignments stay on the earlier revision until the user builds again.")
	Attribute("base_generation", Int, "Current immutable numbered base generation (highbay/base-<n>-g<k>) of this build.", func() {
		Minimum(0)
	})
	Attribute("slices", ArrayOf(BuilderSliceProgress), "Per-service Builder slice states for multi-service builds; empty for Tester-only flow/example builds.")
	Attribute("builder", BuilderProgress, "The builder's assignment.")
	Attribute("test_writer", TestWriterProgress, "The test writer's assignment.")
	Attribute("required_test_count", Int, "Number of finished flows in the agreed Story. Zero means no test of this change's Story was required.", func() { Minimum(0) })
	Attribute("required_tests", ArrayOf(RequiredTest), "Tests required by this build's saved Story, in declaration order; unfinished flows require none. Empty when no finished flow requires a test.")
	Attribute("answers", ArrayOfRequired(ConfirmedAnswer), "Confirmed answers saved when this build started; later revisions do not replace them.")
	Attribute("examples", ArrayOfRequired(AcceptanceExample), "Examples saved when this build started; later revisions do not replace them.")
	Attribute("coverage_statements", ArrayOfRequired(TestCoverageStatement), "The accepted report's writer statements; empty before acceptance or when none were stated. Highbay did not judge them.")
	Attribute("early_agreement_review", EarlyAgreementReview, "The waiver and later review evidence for the Agreement this build used, even if a newer Agreement is now in force.")
	Attribute("approval", String, "The current target's recorded approval: none before approval, verified when the approved verification still supplies its recorded evidence, or evidence_unreadable when the approval stands but its verification evidence cannot be read or matched.", func() {
		Enum("none", "verified", "evidence_unreadable")
	})
	OneOf("taking", "Whether the user has taken this build: building until a verification passes, verification_unreadable when the latest result cannot be read, passed with the commits to merge, merged once the project's checked-out branch holds the commits of one passed run, or dropped after the user drops it. The project can start a new build after the open build is merged or dropped.", func() {
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		TypeName("BuildDisposition")
		Attribute("building", BuildBuilding)
		Attribute("verification_unreadable", BuildVerificationUnreadable)
		Attribute("passed", BuildPassed)
		Attribute("merged", BuildMerged)
		Attribute("dropped", BuildDropped)
	})
	Required("request_revision", "started_at", "in_force", "builder", "test_writer", "required_test_count", "required_tests", "answers", "examples", "coverage_statements", "approval", "taking")
})

// BuildNotStarted says the current agreement has neither an open nor a landed build.
var BuildNotStarted = Type("BuildNotStarted", func() {
	Description("No usable open build serves this change and no landed build contains its current agreed revision. An earlier revision may already have landed. The owner can start a build for the current agreement on the views page.")
})

// ChangeBuild is a change's build, or the fact that it has none.
var ChangeBuild = Type("ChangeBuild", func() {
	Description("A change's build as get_build reports it.")
	Attribute("change_id", String, "Change Card identifier.")
	Attribute("drafted_before_drop", Boolean, "True only when the current agreed revision’s saved record of how its design was drafted predates the current actual drop: add_to_build would refuse it with drafted_before_drop. It becomes true after that drop and false once the user adopts a revision drafted after the drop, even if its request_revision is unchanged. A waiting proposal does not change this fact; ask the guide to refresh_story and revise_change from that refresh, then adopt the revision before building. False says only that this refusal does not apply, not that every other build check will pass; it is also false without an agreed revision or saved record of its draft. add_to_build rechecks concurrent changes.")
	OneOf("build", "started carries the usable open build, including a merge already observed in Git. merged names the recorded landing for the current agreed revision. not_started means neither applies.", func() {
		TypeName("ChangeBuildState")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("not_started", BuildNotStarted)
		Attribute("started", StartedBuild)
		Attribute("merged", MergedChange)
	})
	Required("change_id", "drafted_before_drop", "build")
})

// CopyOffBranch states where a worker's working copy is when Highbay will not use or move it.
var CopyOffBranch = Type("CopyOffBranch", func() {
	Description("Highbay cannot use the worker's copy because of its branch, uncommitted work, or an ongoing Git operation. The message gives the observed facts and says who can act. For a Builder's saved owner review, only the person can clear the request and make the assignment available again.")
	Attribute("name", String, "Error name.", func() { Meta("struct:error:name") })
	Attribute("message", String, "The observed Git facts and the next action. A name the agent chose is shown shell-quoted when it is printable, and as \"a name that is not shown\" otherwise.")
	Attribute("branch", String, "The branch checked out in the copy, as message shows it; absent when the copy is detached.")
	Attribute("build_branch", String, "The worker's branch, highbay/build-<n>-<service_key> or highbay/tests-<n>. Absent until the copy joins the build.")
	Attribute("operation", String, "The Git operation in progress in the copy, read from the folder the project's repository keeps for it. A bisect is none.", func() {
		Enum("none", "merge", "rebase", "am", "cherry_pick", "revert")
	})
	Attribute("uncommitted", ArrayOf(String), "The first five uncommitted paths of the copy (changes and untracked files, not ignored ones), as message shows them.", func() { MaxLength(5) })
	Attribute("uncommitted_count", Int, "How many paths of the copy are uncommitted in all.", func() { Minimum(0) })
	Required("name", "message", "operation", "uncommitted", "uncommitted_count")
})

// BuilderAssignment is the builder's assignment for one build.
var BuilderAssignment = Type("BuilderAssignment", func() {
	Description("The Builder's actionable work on the open build. Work on this agreed revision in the assigned folder and branch, where generate_code, check_project and update_dependencies operate.")
	Attribute("change_id", String, "Change Card to build; get_change takes it.")
	Attribute("request_revision", String, "Change Card revision to build; verify_change takes it.")
	Attribute("in_force", Boolean, "True when request_revision is the change's agreed revision, the one in force, as get_build reports it. It stays true while a proposed revision waits and when a refreshed draft is adopted without changing request_revision. If adoption or confirmation changes the agreed request_revision, it becomes false; verify_change refuses this earlier revision, and the assignment stays as it is until the user builds again.")
	Attribute("read", Boolean, "True once you read this assignment in full with get_builder_assignment.")
	OneOf("written_tests", "Where the test writer's tests for this build stand: not_used when no test writer is used because the project has stored verification settings; otherwise accepted, with the commit and time, when the build records accepted tests, and not_yet_accepted when it records none.", func() {
		TypeName("AcceptedTestSnapshot")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("not_used", TestsNotUsed)
		Attribute("not_yet_accepted", TestsNotYetAccepted)
		Attribute("accepted", TestsAccepted)
	})
	Attribute("working_folder", String, "Absolute path of the folder to build in: the project's folder inside your working copy, on the build's branch. Run git and go there, never in the project folder.")
	Attribute("branch", String, "The Git branch checked out for the assignment.")
	Attribute("base_commit", String, "Commit on which Highbay based the assigned branch.", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
	})
	Attribute("agreements", ArrayOfRequired(BuilderAgreement), "Exact agreements in the active build target, including commitments involving the assigned Studio service.")
	Attribute("answers", ArrayOfRequired(ConfirmedAnswer), "Confirmed answers saved with this build.")
	Attribute("examples", ArrayOfRequired(AcceptanceExample), "Acceptance examples saved with this build.")
	Attribute("preserved_behaviors", ArrayOfRequired(String), "Behaviors the agreed build must preserve.")
	Attribute("service_key", String, "Goa service assigned to this Builder in a system build.", func() {
		MinLength(1)
	})
	Attribute("implementation_dir", String, "Directory relative to working_folder where the Builder edits the assigned service's implementation files.", func() {
		MinLength(1)
	})
	Attribute("writable_command_dir", String, "Package directory relative to working_folder whose project-owned service command files the Builder can edit. "+
		"When it is \".\", the command sits at the module root beside repository files, and the Builder can edit only the files Go builds into that package: "+
		"Go sources and tests for any platform, cgo and assembly sources, and .syso objects, for example main.go or main_test.go. "+
		"Other root files such as README.md, AGENTS.md or a Dockerfile stay read-only.", func() {
		MinLength(1)
	})
	Attribute("highbay_generated_files", ArrayOfRequired(String, func() { MinLength(1) }), "Read-only Highbay-generated files in the assigned implementation or command package, sorted by path relative to working_folder. Highbay derives the list from base_commit. An empty list means no files in the assignment have this protection. The separate gen/ directory is always read-only.")
	Attribute("base_generation", Int, "Current immutable numbered base commit generation (highbay/base-<n>-g<k>) this assignment is bound to.", func() {
		Minimum(0)
	})
	Attribute("findings", ArrayOf(String), "Open check, ownership, rebase, or verification repair findings on this slice assignment.")
	Attribute("read_only_packages", ArrayOfRequired(String, func() { MinLength(1) }), "Directories of packages in the assigned service that the agreed design imports, relative to the working folder. Report a needed change to the Architect as a Design update. An empty list means the design does not import any of the assigned service's implementation packages.")
	Required("change_id", "request_revision", "in_force", "read", "working_folder", "written_tests",
		"branch", "base_commit", "agreements", "answers", "examples", "preserved_behaviors",
		"highbay_generated_files", "read_only_packages")
})

// RequiredTest names one test a build's Story requires.
var RequiredTest = Type("RequiredTest", func() {
	Description("One test the agreed Story requires: the evaluation scenario Highbay generates for one finished flow, the hook method the test writer implements for it, and any concrete Example IDs declared on that flow.")
	Attribute("story", String, "Name of the Story the flow belongs to.")
	Attribute("flow_key", String, "Key of the finished flow.")
	Attribute("scenario", String, "Scenario name the evaluation suite declares for the flow.")
	Attribute("hook", String, "Hook method the test writer implements for the scenario.")
	Attribute("example_ids", ArrayOfRequired(String, func() { MinLength(1) }), "Candidate coverage Example IDs for this scenario: the concrete Example IDs declared on this finished flow in the agreed Story; omitted when the flow declares no flow-level examples.")
	Attribute("question_ids", ArrayOfRequired(String, func() { MinLength(1) }), "Candidate coverage question IDs for this scenario: confirmed answers whose Decision is anchored to this flow. A coverage statement may claim only these IDs for this scenario; omitted when the scenario has no anchored answers.")
	Attribute("touching_agreements", ArrayOf(BuildAgreement), "Agreements that added or changed this flow, in build order.")
	Required("story", "flow_key", "scenario", "hook", "touching_agreements")
})

// ConfirmedAnswer is one question of the agreed revision with the answer the
// user confirmed for it.
var ConfirmedAnswer = Type("ConfirmedAnswer", func() {
	Description("One question of the change as agreed at the built revision, with the option the user confirmed for it.")
	Attribute("id", String, "Question identifier on the Change Card.")
	Attribute("question", String, "The question as the user answered it.")
	Attribute("answer", String, "The option the user confirmed, exactly as confirmed.")
	Required("id", "question", "answer")
})

// TestWriterAssignment is the test writer's assignment for one build in full.
var TestWriterAssignment = Type("TestWriterAssignment", func() {
	Description("The test writer's assignment for one build: write the required tests for the Story as agreed at the built revision, in the test module (eval/) of the working folder, and make them hold the service to the user's confirmed answers, confirmation examples and preserved behaviors of that revision, which the assignment carries exactly as confirmed. Highbay writes eval/design/story_tests.go, which declares the required tests, from the agreed Story and generates the module at each read that marks the assignment read and again at each report; the test writer leaves that file as it is. After changing the module's design, the test writer reports to have it generated again or runs highbay gen -dir eval in the working folder first; regenerating keeps the required tests. go build ./... in eval/ checks the work before a report, and Highbay's check of each report is the judge.")
	Attribute("change_id", String, "Change Card the tests are for.")
	Attribute("request_revision", String, "Change Card revision the tests are for; report_tests_finished takes it.")
	Attribute("in_force", Boolean, "True when request_revision is the change's agreed revision, the one in force, as get_build reports it. It stays true while a proposed revision waits and when a refreshed draft is adopted without changing request_revision. If adoption or confirmation changes the agreed request_revision, it becomes false; the assignment stays on the earlier revision until the user builds again.")
	Attribute("progress", TestWriterProgress, "Where this assignment stands.")
	Attribute("findings", ArrayOf(String), "Highbay's findings, one problem per item, with no absolute path: as many as progress gives in finding_count when its state is needs_changes, and none in any other state. Fix them in working_folder, then report again.")
	Attribute("working_folder", String, "Folder to write the tests in: your own working copy of the project, .highbay-tests, on the build's branch highbay/tests-<n>. Do not commit there: Highbay commits what it accepts.")
	Attribute("design_source", String, "The canonical design source as agreed at request_revision, copied when this build started; later revisions do not change it.")
	Attribute("stories", ArrayOf(StorySummary), "The Story as agreed at request_revision, in declaration order. It does not change when the change is revised later.")
	Attribute("required_tests", ArrayOf(RequiredTest), "One test per finished flow of stories, in declaration order; unfinished flows require none.")
	Attribute("answers", ArrayOf(ConfirmedAnswer), "Each question of the change as agreed at request_revision with the answer the user confirmed, in question order, copied when this build started; empty when the agreed revision asked none. The tests must hold the service to every answer.")
	Attribute("examples", ArrayOf(AcceptanceExample), "The confirmation examples as agreed at request_revision, exactly as the user confirmed them, copied when this build started; may be empty on Studio builds whose concrete examples live on Story flows (see required_tests[].example_ids). The tests must hold the service to each expected outcome.")
	Attribute("preserved_behaviors", ArrayOf(String), "The existing behaviors the change as agreed at request_revision keeps, copied when this build started; empty when it names none. The tests must hold the service to each.")
	Attribute("coverage_statements", ArrayOfRequired(TestCoverageStatement), "Statements submitted with the latest report, retained for correction after findings or a check that could not run; empty before any report or when none were stated.")
	Required("change_id", "request_revision", "in_force", "progress", "findings", "working_folder", "design_source", "stories", "required_tests", "answers", "examples", "preserved_behaviors", "coverage_statements")
})

// TestWriterNextAction names one call the test writer may validly make from its current work outcome.
var TestWriterNextAction = Type("TestWriterNextAction", String, func() {
	Description("One valid next call for the Tester to read work, propose startup, submit tests, or update test progress.")
	Enum("get_test_writer_assignment", "propose_service_startup", "report_tests_finished", "report_progress")
})

// TestWriterAssigned is work the test writer must do, with its assignment in full.
var TestWriterAssigned = Type("TestWriterAssigned", func() {
	Description("The test writer can write and submit tests for the build. Highbay also returns this assignment when the project owner confirms that a stopped check's commands ended and cleanup frees the working copy. The assignment carries the agreed test material and any coverage from the last report.")
	Attribute("assignment", TestWriterAssignment, "The test writer's assignment for this build in full.")
	Required("assignment")
})

// TestWriterReported is work waiting on Highbay's check of the latest report.
var TestWriterReported = Type("TestWriterReported", func() {
	Description("The test writer reported its tests finished and Highbay's check has not reached a verdict. The verdict replaces this outcome and wakes the test writer.")
	Attribute("change_id", String, "Change Card the tests are for.")
	Attribute("request_revision", String, "Change Card revision the tests are for.")
	Attribute("report", Int, "Number of the test writer's latest report of this build.", func() { Minimum(0) })
	Required("change_id", "request_revision", "report")
})

// TestWriterFindings is work to fix, with the assignment in full.
var TestWriterFindings = Type("TestWriterFindings", func() {
	Description("Highbay checked the reported tests and found problems the test writer must fix before reporting again. The assignment carries the findings text, the working folder, and the agreed material to fix against.")
	Attribute("assignment", TestWriterAssignment, "The test writer's assignment for this build in full, including its findings.")
	Required("assignment")
})

// TestWriterAccepted is the terminal outcome of an accepted report.
var TestWriterAccepted = Type("TestWriterAccepted", func() {
	Description("Highbay checked the reported tests and accepted them, recording them as a commit. This test writer cycle is finished; the next build's assignment, when one starts, replaces it.")
	Attribute("change_id", String, "Change Card the tests are for.")
	Attribute("request_revision", String, "Change Card revision the tests are for.")
	Attribute("report", Int, "Number of the report Highbay accepted.", func() { Minimum(1) })
	Attribute("commit", String, "Full commit ID Highbay recorded the accepted tests at (40 or 64 lowercase hex characters).", func() {
		Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$")
	})
	Attribute("checked_at", String, "When Highbay's check reached this verdict.", func() { Format(FormatDateTime) })
	Required("change_id", "request_revision", "report", "commit", "checked_at")
})

// TestWriterCouldNotRun is a verdict the test writer cannot act on.
var TestWriterCouldNotRun = Type("TestWriterCouldNotRun", func() {
	Description("Highbay could not prepare the required tests before your first report, or could not check a reported set of tests, for a cause the test writer cannot fix. step says what happens next. Once this verdict has been read, further reads wait server-side for the next news (a new build) and repeat this outcome, and next_actions is empty.")
	Attribute("change_id", String, "Change Card the tests are for.")
	Attribute("request_revision", String, "Change Card revision the tests are for.")
	Attribute("report", Int, "Number of the report whose check could not run, or 0 when Highbay could not prepare the required tests before your first report.", func() { Minimum(0) })
	Attribute("reason", String, "Why the check could not run.", func() {
		MinLength(1)
		MaxLength(1024)
	})
	Attribute("step", String, "The next step so the check can run. It names who takes it, or addresses the user directly.", func() {
		MinLength(1)
		MaxLength(512)
	})
	Attribute("checked_at", String, "When Highbay's check stopped.", func() { Format(FormatDateTime) })
	Required("change_id", "request_revision", "report", "reason", "step", "checked_at")
})

// TestWriterDropped is the terminal outcome of a build the user dropped.
var TestWriterDropped = Type("TestWriterDropped", func() {
	Description("The user dropped this build: Highbay builds nothing on it, the test writer makes no more edits or commits for it, and the user starts builds on the views page. The build's branches keep whatever was committed. Once this outcome has been read, further reads wait server-side for the next news (a new build) and repeat it, and next_actions is empty.")
	Attribute("change_id", String, "Change Card the dropped build was for.")
	Attribute("request_revision", String, "Change Card revision the dropped build was for.")
	Attribute("report", Int, "Number of the test writer's latest report of the dropped build: 0 when it never reported.", func() { Minimum(0) })
	Required("change_id", "request_revision", "report")
})

// TestWriterReplaced is the terminal outcome of an attempt a newer build superseded.
var TestWriterReplaced = Type("TestWriterReplaced", func() {
	Description("An in-flight test writing attempt was replaced when the user built again: its evidence stays with the replaced build, and the replacement build's assignment is the work now. Read it with get_test_writer_assignment.")
	Attribute("change_id", String, "Change Card the replaced attempt was for.")
	Attribute("request_revision", String, "Change Card revision the replaced attempt was for.")
	Attribute("report", Int, "Number of the test writer's latest report of the replaced attempt: 0 when it never reported.", func() { Minimum(0) })
	Attribute("replacement_change_id", String, "Change Card of the build that replaced this attempt.")
	Attribute("replacement_request_revision", String, "Change Card revision of the build that replaced this attempt.")
	Required("change_id", "request_revision", "report", "replacement_change_id", "replacement_request_revision")
})

// TestWriterWaiting keeps the assignment while the build cannot serve it.
var TestWriterWaiting = Type("TestWriterWaiting", func() {
	Description("The test writer has an assignment or findings, but must wait before Highbay can serve the working copy and assignment material.")
	Attribute("reason", String, workerWaitOwnerDescription+" "+workerWaitTargetSetupDescription, func() {
		Enum("owner", "target_setup")
	})
	Required("reason")
})

// TestWriterNoWork is the waiting outcome when no test writer cycle is open.
var TestWriterNoWork = Type("TestWriterNoWork", func() {
	Description("No test writer work is open: no build needs the test writer, and any finished cycle has been read. This is a waiting outcome, not an error.")
	Attribute("reason", String, "Why there is no work.", func() { Enum("none_yet") })
	Required("reason")
})

// TestWriterAssignmentOutcome is the test writer's current work: one outcome and the valid next calls.
var TestWriterAssignmentOutcome = Type("TestWriterAssignmentOutcome", func() {
	Description("The test writer's current work for the project's open build, derived by Highbay from the caller's authenticated test writer session. Exactly one outcome applies, and next_actions names the calls valid from it, so the next step follows from this result alone. The startup outcome supplies the committed project commands that need a proposed startup setup. The assigned and findings outcomes carry the test-writing assignment. Highbay writes eval/design/story_tests.go, which declares the required tests, from the agreed Story; the test writer leaves that file as it is. After changing the module's design, the test writer reports to have it generated again or runs highbay gen -dir eval in the working folder first; regenerating keeps the required tests. Undelivered answers to this test writer's ask_person questions ride in answers.")
	OneOf("work", "Where the test writer's work stands: startup with the commands to prepare, assigned with its test-writing assignment in full, reported while Highbay's check runs, findings with its assignment in full, accepted, could_not_run, dropped, replaced by a newer build, waiting while the build cannot serve material, or no_work while waiting for a build.", func() {
		TypeName("TestWriterWork")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("startup", ServiceStartupAssignment)
		Attribute("assigned", TestWriterAssigned)
		Attribute("reported", TestWriterReported)
		Attribute("findings", TestWriterFindings)
		Attribute("accepted", TestWriterAccepted)
		Attribute("could_not_run", TestWriterCouldNotRun)
		Attribute("dropped", TestWriterDropped)
		Attribute("replaced", TestWriterReplaced)
		Attribute("waiting", TestWriterWaiting)
		Attribute("no_work", TestWriterNoWork)
	})
	Attribute("next_actions", ArrayOfRequired(TestWriterNextAction), "The calls valid from this outcome, computed by the same transition code that validates calls.")
	Attribute("answers", ArrayOfRequired(PersonQuestionAnswer), "The person's answers to this test writer's earlier ask_person questions that no earlier result delivered, oldest first; empty when none await delivery. Each answer is delivered exactly once, in whichever of this read, ask_person, or withdraw_question returns first.")
	Required("work", "next_actions", "answers")
})

// TestFindings is the text of Highbay's findings on one build's tests.
var TestFindings = Type("TestFindings", func() {
	Description("The text of Highbay's findings on a build's tests, with the build and the report they belong to, for the user's page.")
	Attribute("change_id", String, "Change Card identifier.")
	Attribute("request_revision", String, "Change Card revision the build is for.")
	Attribute("started_at", String, "When the user started the build, as get_build reports it.", func() { Format(FormatDateTime) })
	Attribute("report", Int, "Number of the test writer's report that Highbay checked, as get_build reports it; 0 when Highbay found the problems while writing the required tests as the build started, before any report.", func() { Minimum(0) })
	Attribute("checked_at", String, "When Highbay's check reached this verdict.", func() { Format(FormatDateTime) })
	Attribute("findings", ArrayOf(String), "What Highbay found, one problem per item, with no absolute path.", func() { MinLength(1) })
	Required("change_id", "request_revision", "started_at", "report", "checked_at", "findings")
})

// buildMethods exposes starting and reading builds and the role-limited
// assignment operations of the builder and the test writer.
func buildMethods() {
	Method("drop_build", func() {
		Description("The user drops the project's open build on the views page because the change will not be taken: Highbay builds nothing on it, and it no longer blocks starting another build. A change whose agreed revision was drafted before the drop is still refused with drafted_before_drop, which get_build's drafted_before_drop reports, until the guide refreshes the draft and revises the change and the user adopts the revision. The request names the build the page showed; a different open build (a second tab built or dropped meanwhile) is refused with its facts, and a build already dropped is refused. Drop writes one record, the start of the guide's made-from list naming the dropped build, by one rename: its only write. It changes no working copy, branch, draft or file of the user's: the build's commits stay on its branches, and the guide's next refresh_story makes the draft again from the project folder. From then on no role has work for the build, and the builder's and the test writer's tools tell them it was dropped. A merged build may be dropped too. The result is the dropped build as get_build reports it.")
		Payload(func() {
			Attribute("change_id", String, "change_id of the open build the page showed.", func() { MinLength(1) })
			Attribute("started_at", String, "started_at of the open build the page showed, exactly as get_build reported it.", func() { Format(FormatDateTime) })
			Required("change_id", "started_at")
		})
		Result(ChangeBuild)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id, or the project has no open build.")
		Error("build_changed", OpenBuildRefusal, "The open build is not the one the page showed: a second tab built or dropped meanwhile. Nothing changed; the body names the open build.")
		Error("conflict", ErrorResult, "The build was already dropped; nothing changed.")
		HTTP(func() {
			POST("/changes/{change_id}/build/drop")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("build_changed", StatusConflict)
			Response("conflict", StatusConflict)
		})
	})

	Method("get_build", func() {
		Description("Return the usable open build of the owner's change, with its exact revision, assignments and whether its result is building, passed, merged or dropped. This can report a merge observed in Git before Highbay records it. When no usable open build serves the change, return merged if Highbay recorded a landing for the current agreed revision, with its revision, target, passed run, and branch and commit when available. Otherwise return not_started. Reading changes nothing. Live build status may read the project repository.")
		Payload(func() {
			Attribute("change_id", String, "Change Card identifier.", func() { MinLength(1) })
			Required("change_id")
		})
		Result(ChangeBuild)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id.")
		Tool("get_build", "Read a change's build. started reports the open build, its revision, worker assignments, and result, including a merge observed in Git. merged identifies a recorded landing for the current agreed revision and its passed run. not_started means neither applies.")
		HTTP(func() {
			GET("/changes/{change_id}/build")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
		})
	})

	Method("get_test_findings", func() {
		Description("Return the text of Highbay's findings on the tests of a change's build, which get_build only counts, with the build's revision and start time, the number of the report Highbay checked and when it reached the verdict. A build whose tests do not need changes is refused. Reading changes nothing.")
		Payload(func() {
			Attribute("change_id", String, "Change Card identifier.", func() { MinLength(1) })
			Required("change_id")
		})
		Result(TestFindings)
		Error("not_found", ErrorResult, "No Change Card exists with this change_id, or the change has no build.")
		Error("conflict", ErrorResult, "The build's tests do not need changes; get_build says what state they are in.")
		HTTP(func() {
			GET("/changes/{change_id}/build/findings")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})

	Method("get_builder_assignment", func() {
		Description("Read the current work for the authenticated Builder. A read joins a safe working copy to the assigned branch before returning its exact material. An obstructed copy is preserved. When there is no new work, the read waits up to about 30 seconds for a change.")
		Result(BuilderAssignmentOutcome)
		Error("copy_off_branch", CopyOffBranch, "Git state prevents using the Builder's copy. The message gives the condition and who can act.")
		Error("working_copy_busy", ErrorResult, "The Builder's copy is in use, changed during preparation, or awaits review by the project owner. This also covers Git stopping or timing out before checkout preparation finishes. The message gives the next action.")
		Error("working_folder_missing", ErrorResult, "Your working folder is missing; ask the user to build this change again on the views page.")
		Tool("get_builder_assignment", "Read your current Builder work. It takes no arguments. Actionable work includes the assigned checkout, exact agreements and any repair findings. A waiting read returns after at most about 30 seconds or when work changes.")
		HTTP(func() {
			GET("/assignments/builder")
			Response(StatusOK)
			Response("copy_off_branch", StatusConflict)
			Response("working_copy_busy", StatusConflict)
			Response("working_folder_missing", StatusConflict)
		})
	})

	Method("get_test_writer_assignment", func() {
		Description("Return the test writer's current work outcome and the calls valid from it, derived by Highbay from the caller's authenticated test writer session; it takes no payload. The call returns at once when the outcome needs action or carries unread news, and otherwise waits up to about 30 seconds before returning the current outcome. If the build is paused or still preparing its working copies after that wait, the read returns waiting with the reason and no next calls. Assigned and findings outcomes carry the assignment in full (the working folder, the design and Story as agreed at the built revision, the user's confirmed answers, confirmation examples and preserved behaviors of that revision, the required tests with their candidate coverage IDs, and the findings text) and record that the test writer read it. Later revisions do not change what the build saved. A new build replaces the assignment, which then counts as unread, and so does each verdict of Highbay's check. When the owner confirms a stopped check and its cleanup finishes, the same assignment becomes unread again with its stopped verdict and saved coverage. The Tester can read that assignment again until submitting a report. The first material read of a new build joins the working copy to the build's branch, highbay/tests-<n> at the build's base, and writes the required tests' generated folder into the copy. A copy with uncommitted work on an earlier tests build branch first gets that work committed there; a clean copy joins from any branch. Other uncommitted work or a Git operation is refused with copy_off_branch; nothing is marked read then. Serving assignment material, a verdict, a drop, or a replacement records the read for that cycle.")
		Result(TestWriterAssignmentOutcome)
		Error("copy_off_branch", CopyOffBranch, "Your working copy cannot join or serve this build: the message states its branch, the build's branch, any Git operation and what is uncommitted, and the goal. Put your test files on the build's branch, uncommitted, because Highbay commits what it accepts; then call again.")
		Error("working_folder_missing", ErrorResult, "Your working folder is missing; ask the user to build this change again on the views page.")
		Error("working_copy_busy", ErrorResult, "Highbay is checking or preparing the tests in your working folder, the project owner still has to confirm that an earlier test check or preparation stopped, or a new build started while your copy moved. The message names the step; call get_test_writer_assignment again.")
		Tool("get_test_writer_assignment", "Read your current work outcome; it takes no arguments and Highbay derives the work from your session. The result's work says exactly one of: assigned (your assignment in full: working folder on the build's branch, design and Story as agreed, confirmed answers, examples, preserved behaviors, required tests with candidate coverage IDs), reported (Highbay is checking your latest report), findings (your assignment in full with the problems to fix), accepted, could_not_run, dropped, replaced (read again for the replacement build's assignment), waiting (the build is paused or its target is still in setup), or no_work. next_actions names the calls due from the result. It is empty for reported, could_not_run, dropped, waiting, and no_work. A recovery read waits briefly while there is no new outcome. Your tests must hold the service to every answer, example and preserved behavior in the assignment, not only to the Story's flows. Write tests only inside eval/ in working_folder. Highbay writes eval/design/story_tests.go, which declares the required tests, from the agreed Story; leave that file as it is, and after changing the module's design report again or run highbay gen -dir eval in the working folder first; regenerating keeps the required tests. Check with GOWORK=off go build ./... in eval/, then call report_tests_finished with the assignment's change_id, request_revision and coverage_statements choosing candidate IDs from required_tests[].question_ids and example_ids. Never build or start the application's service commands in this copy; stay on its branch and do not commit: Highbay commits what it accepts.")
		HTTP(func() {
			GET("/assignments/test-writer")
			Response(StatusOK)
			Response("copy_off_branch", StatusConflict)
			Response("working_copy_busy", StatusConflict)
			Response("working_folder_missing", StatusConflict)
		})
	})

	Method("report_tests_finished", func() {
		Description("The test writer reports that its tests for a change at the build's revision are finished. An accepted report raises the report number by one, clears the earlier verdict, and returns reported with its valid next calls and no assignment material. Highbay checks the tests against the saved Story and returns the verdict through get_test_writer_assignment. If the owner still needs to confirm or finish cleanup of an earlier test check, the call refuses the report and saves nothing. Once cleanup finishes, the Tester must read the reissued assignment before reporting again.")
		Payload(func() {
			Attribute("change_id", String, "Change Card identifier from your test assignment.", func() { MinLength(1) })
			Attribute("request_revision", String, "request_revision of your test assignment.", func() { MinLength(1) })
			Attribute("coverage_statements", ArrayOfRequired(TestCoverageStatement), "Your stated scenario coverage of this assignment's answers and examples; use [] when none is stated. Highbay validates references but does not judge assertion meaning.")
			Required("change_id", "request_revision", "coverage_statements")
		})
		Result(TestWriterAssignmentOutcome)
		Error("not_found", ErrorResult, "You have no test assignment for this change_id.")
		Error("conflict", ErrorResult, "The assignment is for another revision, the project uses stored verification settings, or the owner's confirmation or cleanup of an earlier test check is still pending. The message names the step. Nothing changed.")
		Error("no_build", ErrorResult, "The user dropped this change's build: stop work on it and make no more edits or commits for it. The user starts builds on the views page.")
		Error("copy_off_branch", CopyOffBranch, "Your working copy cannot join or serve this build: the message states its branch, the build's branch, any Git operation and what is uncommitted, and the goal. Put your test files on the build's branch, uncommitted, because Highbay commits what it accepts; then call again.")
		Error("working_folder_missing", ErrorResult, "Your working folder is missing; ask the user to build this change again on the views page.")
		Error("assignment_unread", ErrorResult, "The current assignment needs a read, this report began before the assignment was reissued or before the build moved to a new target, or your tests branch does not include the build's current base. Call get_test_writer_assignment, and report again only on an assignment it returns.")
		Error("invalid_coverage", ErrorResult, "A supplied coverage statement repeats a scenario or reference, names no requirement, or names a question/example outside that scenario's candidate IDs in the assignment. Nothing changed.")
		Tool("report_tests_finished", "Report that your tests for the assignment's change_id and request_revision are finished. It returns at once with the reported outcome and its report number; Highbay then checks your tests and the verdict arrives as the outcome of get_test_writer_assignment. Include coverage_statements: for each scenario whose coverage you state, give its exact scenario ID, choose question_ids and example_ids only from that scenario's candidate IDs in your assignment (required_tests[].question_ids and example_ids), and an explanation of the interaction or assertion that exercises them. Use [] when you state none; Highbay will show Not stated. These are your statements, not Highbay's judgment of what your tests assert, and Highbay refuses IDs outside the scenario's candidates. After a stopped check, read the reissued assignment before reporting again. Do not commit: Highbay records the tests it accepts.")
		HTTP(func() {
			POST("/assignments/test-writer/{change_id}/finished")
			Response(StatusOK)
			Response("invalid_coverage", StatusBadRequest)
			Response("no_build", StatusConflict)
			Response("copy_off_branch", StatusConflict)
			Response("working_folder_missing", StatusConflict)
			Response("assignment_unread", StatusConflict)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
		})
	})
}
