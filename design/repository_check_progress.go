// This file declares what Highbay observes of a running repository check.
package design

import . "goa.design/goa/v3/dsl"

// RepositoryCheckStep names work a running repository check reports outside Go tests.
var RepositoryCheckStep = Type("RepositoryCheckStep", String, func() {
	Description("source: Highbay copies the committed module. modules: Go prepares dependencies and selects test packages. dependency_source: Highbay prepares the checked repository for dependency resolution. dependencies: Highbay checks the selected commit's Go dependency graph. repair_design: Highbay evaluates a dependency update's committed design.")
	Enum("source", "modules", "dependency_source", "dependencies", "repair_design")
})

// RepositoryCheckPreparation reports a dependency check or preparation for tests.
var RepositoryCheckPreparation = Type("RepositoryCheckPreparation", func() {
	Description("Highbay is checking the selected commit's dependencies or preparing its module for tests.")
	Attribute("step", RepositoryCheckStep, "The preparation the check reported last.")
	Required("step")
})

// GoTestPackages counts the packages go test reported while it runs.
var GoTestPackages = Type("GoTestPackages", func() {
	Description("Packages go test has reported so far. go test builds and runs packages at the same time and announces no total, so these counts name no package and imply no remaining work.")
	Attribute("finished", Int, "Packages go test reported as passed, failed or skipped, including packages without tests.", func() {
		Minimum(0)
	})
	Attribute("failed", Int, "Finished packages whose tests or build failed.", func() { Minimum(0) })
	Required("finished", "failed")
})

// UnobservedRepositoryCheck is a running check whose files a process this
// server did not start still holds.
var UnobservedRepositoryCheck = Type("UnobservedRepositoryCheck", func() {
	Description("The check started before this server started, so this server can neither follow nor stop it. Discover updates once the earlier check's files are released.")
})

// RepositoryCheckSaveFailure names why Highbay could not save a check's result.
var RepositoryCheckSaveFailure = Type("RepositoryCheckSaveFailure", String, func() {
	Description("no_space: the disk or quota that holds the project's state folder, where Highbay saves the check's result, is full, so freeing space lets a later try succeed. storage: any other failure to read or write the project's saved state.")
	Enum("no_space", "storage")
})

// UnsavedRepositoryCheck is a check whose result Highbay could not save and
// keeps trying to save.
var UnsavedRepositoryCheck = Type("UnsavedRepositoryCheck", func() {
	Description("Highbay could not save this check's result and keeps trying until a save succeeds. The check cannot be stopped meanwhile. This says nothing about whether the check's Go commands ended: the saved result says that once a save succeeds and replaces this.")
	Attribute("reason", RepositoryCheckSaveFailure, "Why the latest save failed.")
	Required("reason")
})

// RunningRepositoryCheck is what Highbay observes of the repository check it
// shows as running.
var RunningRepositoryCheck = Type("RunningRepositoryCheck", func() {
	Description("What Highbay observes of a running repository check. The server sends it with the workspace and never saves it, so it describes the moment of the read.")
	Attribute("op_id", String, "Operation ID of the running check this observation describes.")
	OneOf("progress", "What the check reported last, that Highbay cannot observe it, or that Highbay is still saving its result. Only a check reporting preparing or testing can be stopped.", func() {
		TypeName("RepositoryCheckProgress")
		Attribute("preparing", RepositoryCheckPreparation, "The current server is checking design dependencies or preparing the module for tests.")
		Attribute("testing", GoTestPackages, "go test is running.")
		Attribute("unobserved", UnobservedRepositoryCheck, "The current server cannot follow the earlier first-use check.")
		Attribute("unsaved", UnsavedRepositoryCheck, "Highbay could not save the check's result and is trying again.")
	})
	Required("op_id", "progress")
})

// GoTestPackageResult is the latest package completion Go reported to a check.
var GoTestPackageResult = Type("GoTestPackageResult", func() {
	Description("A package completion the project owner sees with its check's package counts.")
	Attribute("package", String, "The Go import name from the package-level test event.", func() { MinLength(1) })
	Attribute("result", String, "The package passed, failed its build or tests, or was skipped by Go.", func() {
		Enum("passed", "failed", "skipped")
	})
	Required("package", "result")
})

// RepositoryCheckObservation is a live check report for the project owner.
var RepositoryCheckObservation = Type("RepositoryCheckObservation", func() {
	Description("The project owner's observation of an operation, with a package result and its counts taken from one live report.")
	Extend(RunningRepositoryCheck)
	Attribute("last_completed", GoTestPackageResult, "The most recent package that Go reported finishing for this operation. Present after the first package completion while this server observes its tests.")
})
