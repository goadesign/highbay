// This file declares what Highbay observes of a running repository check.
package design

import . "goa.design/goa/v3/dsl"

// RepositoryCheckStep names the preparation a repository check reports before
// its Go tests start.
var RepositoryCheckStep = Type("RepositoryCheckStep", String, func() {
	Description("source: Highbay copies the committed module and reads its service imports. modules: Go downloads the module's dependencies.")
	Enum("source", "modules")
})

// RepositoryCheckPreparation is a running check that has not started go test.
var RepositoryCheckPreparation = Type("RepositoryCheckPreparation", func() {
	Description("The check is preparing the committed module before go test starts.")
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
	Description("The check started before this server started, so this server can neither follow nor stop it. Highbay shows the check's outcome once its files are released.")
})

// RunningRepositoryCheck is what Highbay observes of the repository check it
// shows as running.
var RunningRepositoryCheck = Type("RunningRepositoryCheck", func() {
	Description("What Highbay observes of a running repository check. The server sends it with the workspace and never saves it, so it describes the moment of the read.")
	Attribute("op_id", String, "Operation ID of the running check this observation describes.")
	OneOf("progress", "What the check reported last, or that Highbay cannot observe it.", func() {
		TypeName("RepositoryCheckProgress")
		Attribute("preparing", RepositoryCheckPreparation, "The check is preparing the module. stop_repository_check can stop it.")
		Attribute("testing", GoTestPackages, "go test is running. stop_repository_check can stop it.")
		Attribute("unobserved", UnobservedRepositoryCheck, "stop_repository_check refuses this check.")
	})
	Required("op_id", "progress")
})
