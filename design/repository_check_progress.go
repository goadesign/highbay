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

// RunningRepositoryCheck is what Highbay observes of the repository check it
// shows as running.
var RunningRepositoryCheck = Type("RunningRepositoryCheck", func() {
	Description("What Highbay observes of a running repository check. The server sends it with the workspace and never saves it, so it describes the moment of the read.")
	Attribute("op_id", String, "Operation ID of the running check this observation describes.")
	OneOf("progress", "What the check reported last, or that Highbay cannot observe it.", func() {
		TypeName("RepositoryCheckProgress")
		Attribute("preparing", RepositoryCheckPreparation, "The current server is checking design dependencies or preparing the module for tests.")
		Attribute("testing", GoTestPackages, "go test is running.")
		Attribute("unobserved", UnobservedRepositoryCheck, "The current server cannot follow the earlier first-use check.")
	})
	Required("op_id", "progress")
})
