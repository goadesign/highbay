// This file declares build-admission refusals and their HTTP responses.
package design

import . "goa.design/goa/v3/dsl"

// buildStartRefusals declares the conditions that refuse a start before it saves.
func buildStartRefusals() {
	Error("not_repository", ErrorResult, "The project folder is not in a Git repository, which every build's working copies need; nothing was saved. The message ends with the step to create or select a repository.")
	Error("no_commit", ErrorResult, "The project repository has no commit for the build's working copies to start from; nothing was saved. The message ends with the step to make its first commit.")
	Error("no_test_layout", ErrorResult, "This project has neither stored verification settings nor Highbay's test layout; nothing was saved. Store verification settings, then build again.")
	Error("git_identity_missing", ErrorResult, "Git has no configured name and address, which Highbay uses to commit what a working copy left when it joins a new build and to record accepted tests; nothing was saved. Configure Git's name and address, then build again.")
	Error("copy_folder_in_use", ErrorResult, "A working copy's folder in the project folder, .highbay-build or .highbay-tests, is a file or a folder that is not a linked working copy of the project's repository; nothing was saved. The message names the folder and ends with the step to move it out of the project.")
	Error("tests_branch_in_use", ErrorResult, "The branch Highbay reserves for a missing working copy is held by another working copy outside its slot; nothing was saved. The message names the branch, quotes the other folder when printable, describes what is at that path without following links, and states the owner's next step.")
	Error("working_copy_busy", ErrorResult, "Another build is starting, a worker is reading its assignment into its working copy, or a test check holds the test writer's working copy; nothing was saved. Start the build again when that has ended.")
	Error("design_changed_outside", ErrorResult, "A design file at the build's base commit is not a version the agreed revision was made from: it was changed outside Highbay; nothing was saved. The message names the file and the commit. When the change is uncommitted, commit the design change in the project folder first; then the guide calls update_draft, refresh_story and revise_change, and the user adopts the revision and builds.")
}

// buildStartRefusalResponses maps each project-state refusal to a conflict.
func buildStartRefusalResponses() {
	Response("not_repository", StatusConflict)
	Response("no_commit", StatusConflict)
	Response("no_test_layout", StatusConflict)
	Response("git_identity_missing", StatusConflict)
	Response("copy_folder_in_use", StatusConflict)
	Response("tests_branch_in_use", StatusConflict)
	Response("working_copy_busy", StatusConflict)
	Response("design_changed_outside", StatusConflict)
}
