// This file describes the startup proposal a Tester prepares for a Build
// and the exact version the project owner can approve.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// StartupListener names a loopback port the service opens during verification.
var StartupListener = Type("StartupListener", String, func() {
	Description("One service endpoint the command opens on an allocated IPv4 loopback address.")
	Enum("http", "grpc")
})

// StartupAddressFormat selects the amount of a loopback address a child needs.
var StartupAddressFormat = Type("StartupAddressFormat", String, func() {
	Description("Whether an argument or environment value uses the whole host:port address, the host, or the port.")
	Enum("address", "host", "port")
})

// StartupServiceAddress refers to an allocated project-owned service endpoint.
var StartupServiceAddress = Type("StartupServiceAddress", func() {
	Description("One allocated address available to a service started for the same scenario.")
	Attribute("service_key", String, "Stable key of the service whose address this value needs.")
	Attribute("listener", StartupListener, "Endpoint of that service whose address this value needs.")
	Attribute("format", StartupAddressFormat, "Part of the address to pass to the child.")
	Required("service_key", "listener", "format")
})

// StartupDependencyAddress refers to the published port of one local container.
var StartupDependencyAddress = Type("StartupDependencyAddress", func() {
	Description("One loopback address of a local dependency started before the services.")
	Attribute("dependency_key", String, "Key of the dependency declared in this setup.")
	Attribute("format", StartupAddressFormat, "Part of the published address to pass to the child.")
	Required("dependency_key", "format")
})

// StartupValuePart is one fragment the verifier combines into a child input.
var StartupValuePart = Type("StartupValuePart", func() {
	Description("One fragment in a command argument or an environment value. Highbay joins fragments by order and does not expand them through a shell.")
	OneOf("source", "Where the child input gets this fragment.", func() {
		TypeName("StartupValueSource")
		Meta("oneof:type:field", "kind")
		Attribute("literal", String, "Non-secret text, including an empty argument.")
		Attribute("service_address", StartupServiceAddress, "Address of an endpoint of a project-owned service.")
		Attribute("dependency_address", StartupDependencyAddress, "Address of a local dependency.")
		Attribute("project_file", String, "A cited path relative to the candidate's Go module.")
		Attribute("development_env", String, "Name of a variable from the project server's launch environment. Use it only in environment bindings and cite a committed file for this service or dependency that names the variable. Highbay stores the name.")
	})
	Required("source")
})

// StartupValue is one complete argument or environment value.
var StartupValue = Type("StartupValue", ArrayOfRequired(StartupValuePart), func() {
	Description("The ordered fragments Highbay joins into one argument token or one environment value.")
	MinLength(1)
})

// StartupTCPReadiness needs only the endpoint named by StartupReadiness.
var StartupTCPReadiness = Type("StartupTCPReadiness", func() {
	Description("The declared endpoint accepts a TCP connection.")
})

// StartupReadiness selects the endpoint and response that establish readiness.
var StartupReadiness = Type("StartupReadiness", func() {
	Description("The condition the project-owned service must meet before verification exercises it.")
	Attribute("listener", StartupListener, "Declared endpoint to check.")
	OneOf("check", "A TCP connection or a successful HTTP response on the declared endpoint.", func() {
		TypeName("StartupReadinessCheck")
		Meta("oneof:type:field", "kind")
		Attribute("tcp", StartupTCPReadiness, "The endpoint accepts a TCP connection.")
		Attribute("http", String, "Absolute request path on the HTTP endpoint, such as /ready.")
	})
	Required("listener", "check")
})

// StartupCitation names the committed source of a startup instruction.
var StartupCitation = Type("StartupCitation", func() {
	Description("The committed development configuration the Tester used to prepare an entry in the setup. Highbay records the exact file identity from the accepted source.")
	Attribute("file", String, "Path relative to the project's Go module.", func() { MinLength(1) })
	Attribute("section", String, "Make target, configuration key, or section the owner can find inside the file.", func() { MinLength(1) })
	Required("file", "section")
})

// ServiceLaunch describes the inputs to one project-owned service command.
var ServiceLaunch = Type("ServiceLaunch", func() {
	Description("How to start a compiled project service command for one verification scenario.")
	Attribute("args", ArrayOfRequired(StartupValue), "Arguments in command-line order. Use [] when the command takes none.")
	Attribute("env", MapOf(String, StartupValue), "Environment bindings by variable name. Use an empty object when none are needed.")
	Attribute("listeners", ArrayOfRequired(StartupListener), "Distinct loopback endpoints the service opens.", func() {
		MinLength(1)
		MaxLength(2)
	})
	Attribute("readiness", StartupReadiness, "How Highbay checks that this service is ready.")
	Attribute("sources", ArrayOfRequired(StartupCitation), "Committed instructions for this command.", func() { MinLength(1) })
	Required("args", "env", "listeners", "readiness", "sources")
})

// LocalDependencyLaunch describes one local container started per scenario.
var LocalDependencyLaunch = Type("LocalDependencyLaunch", func() {
	Description("A local container the verifier starts before the candidate services and removes after the scenario.")
	Attribute("image", String, "Image pinned by its SHA-256 digest, such as name@sha256: followed by 64 hexadecimal digits.", func() {
		Pattern("^[^@[:space:]]+@sha256:[0-9a-f]{64}$")
	})
	Attribute("port", Int, "The TCP port in the container that Highbay publishes on loopback.", func() {
		Minimum(1)
		Maximum(65535)
	})
	Attribute("data_dir", String, "Absolute directory in the container that receives fresh scenario-owned state.")
	Attribute("args", ArrayOfRequired(StartupValue), "Arguments for the image's existing entrypoint. Use [] when none are needed.")
	Attribute("env", MapOf(String, StartupValue), "Environment bindings by variable name. These may use literal text or development variable names.")
	Attribute("sources", ArrayOfRequired(StartupCitation), "Committed configuration for this dependency.", func() { MinLength(1) })
	Required("image", "port", "data_dir", "args", "env", "sources")
})

// ServiceStartupSetup records the launch instructions the person reviews.
var ServiceStartupSetup = Type("ServiceStartupSetup", func() {
	Description("The command inputs and local dependencies that run the project's own services. A setup stores development variable names and cited committed paths.")
	Attribute("services", MapOf(String, ServiceLaunch), "Complete set of project-owned commands, keyed by service key.", func() {
		MinLength(1)
	})
	Attribute("dependencies", MapOf(String, LocalDependencyLaunch), "Local dependencies keyed by the names services use in their bindings. Use an empty object when none are needed.")
	Required("services", "dependencies")
})

// ServiceStartupVersion identifies the exact setup the person can approve.
var ServiceStartupVersion = Type("ServiceStartupVersion", String, func() {
	Description("Highbay's identifier for one immutable proposed service startup setup.")
	Pattern("^[0-9a-f]{32}$")
})

// ServiceStartupSubmission acknowledges the Tester's saved proposal.
var ServiceStartupSubmission = Type("ServiceStartupSubmission", func() {
	Description("Highbay saved the proposed service startup version or found the same submission already saved.")
	Attribute("version", ServiceStartupVersion, "Saved version's identifier.")
	Attribute("state", String, "Whether the project owner's review is still due.", func() {
		Enum("awaiting_review", "approved")
	})
	Required("version", "state")
})

// ServiceStartupReview carries a saved proposal and the files that informed it.
var ServiceStartupReview = Type("ServiceStartupReview", func() {
	Description("The saved setup the project owner can review. Highbay derived the source commit from the accepted Build target.")
	Attribute("version", ServiceStartupVersion, "Version to supply with approval.")
	Attribute("target_id", BuildTargetID, "Accepted target on which the Tester prepared the setup.")
	Attribute("source_commit", String, "Exact commit the Tester read for this proposal.")
	Attribute("source_revisions", MapOf(String, String), "Pinned Git blob identity for each cited path relative to the Go module. A review can compare cited files without reading their contents.")
	Attribute("development_sources", MapOf(String, ArrayOfRequired(String)), "For each cited file, the development variable names Highbay found there and used in a binding. Only files with matches appear.")
	Attribute("commands", MapOf(String, String), "Reviewed command package locations relative to the Go module by service key.")
	Attribute("setup", ServiceStartupSetup, "Instructions for starting the services and local dependencies.")
	Required("version", "target_id", "source_commit", "source_revisions", "development_sources", "commands", "setup")
})

// ServiceStartupPreparing means the Tester is preparing a valid proposal.
var ServiceStartupPreparing = Type("ServiceStartupPreparing", func() {
	Description("This target needs a service startup proposal from the Tester.")
})

// ServiceStartupFirstReview is the first proposal the project owner can approve.
var ServiceStartupFirstReview = Type("ServiceStartupFirstReview", func() {
	Description("The Tester submitted a setup and the project owner can use it for future builds.")
	Attribute("proposal", ServiceStartupReview, "Exact proposed version shown for approval.")
	Required("proposal")
})

// ServiceStartupUpdateReview compares a proposed setup with the earlier approval.
var ServiceStartupUpdateReview = Type("ServiceStartupUpdateReview", func() {
	Description("The Tester's proposed change is ready for the owner to review next to the previous approval.")
	Attribute("proposal", ServiceStartupReview, "Exact proposed version shown for approval.")
	Attribute("previous", ServiceStartupReview, "Setup the project owner approved previously.")
	Attribute("previous_approved_at", String, "When the project owner approved the previous setup.", func() {
		Format(FormatDateTime)
	})
	Required("proposal", "previous", "previous_approved_at")
})

// ServiceStartupApproved records the applicable project setup for the Build.
var ServiceStartupApproved = Type("ServiceStartupApproved", func() {
	Description("The approved setup matches this target and verification can use it when the candidate and tests are ready.")
	Attribute("review", ServiceStartupReview, "Version Highbay uses for this Build.")
	Attribute("approved_at", String, "When the project owner approved the applicable setup.", func() {
		Format(FormatDateTime)
	})
	Required("review", "approved_at")
})

// ServiceStartupStatus gives the Build's state for its project-owned commands.
var ServiceStartupStatus = Type("ServiceStartupStatus", func() {
	Description("What the Build's project-owned commands need before verification. Native Highbay commands need no service startup review.")
	OneOf("progress", "The steps waiting for the Tester or the owner, or the currently applicable setup.", func() {
		TypeName("ServiceStartupProgress")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "state")
		Attribute("preparing", ServiceStartupPreparing)
		Attribute("first_review", ServiceStartupFirstReview)
		Attribute("update_review", ServiceStartupUpdateReview)
		Attribute("approved", ServiceStartupApproved)
	})
	Required("progress")
})

// ServiceStartupAssignment names the committed source and commands the Tester
// must use to prepare a startup proposal.
var ServiceStartupAssignment = Type("ServiceStartupAssignment", func() {
	Description("The Tester's task to prepare startup for all project-owned commands at an accepted Build target. It can be assigned even when the Build uses an existing suite.")
	Attribute("target_id", BuildTargetID, "Accepted Build target this work belongs to.")
	Attribute("repository", String, "The project's Git repository, from which the Tester can read the source commit.")
	Attribute("source_commit", String, "Exact commit to read for project launch inputs. Read committed files at this commit.")
	Attribute("module_directory", String, "Go module path relative to the repository root. A dot names the root.")
	Attribute("commands", MapOf(String, String), "Command package locations relative to the Go module, keyed by service key. A reserved package can be part of the task before the Builder creates it.", func() {
		MinLength(1)
	})
	Attribute("runtime_update", SuiteRuntimeUpdate, "The version change the Tester must make to eval/go.mod after submitting the startup proposal.")
	Required("target_id", "repository", "source_commit", "module_directory", "commands")
})

// serviceStartupMethods declares the Tester's submission and the owner's approval.
func serviceStartupMethods() {
	Method("propose_service_startup", func() {
		Description("The assigned Tester submits how to start the Build's project-owned services. Highbay checks the exact service keys and resolves the cited files from the target's committed source. A successful submission waits for the project owner's approval.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "Target in the startup assignment this proposal answers.")
			Attribute("setup", ServiceStartupSetup, "Launch inputs and local dependencies for all assigned service keys.")
			Required("target_id", "setup")
		})
		Result(ServiceStartupSubmission)
		Error("conflict", ErrorResult, "The target changed or has no project-owned service commands.")
		Error("unprocessable", ErrorResult, "The setup does not match the assigned services, a binding is invalid, a cited file is missing from the target commit, or none of an entry's cited files names its development variable.")
		Error("unavailable", ErrorResult, "Highbay could not read the committed source or save the proposal.")
		Tool("propose_service_startup", "Submit the launch setup for the assigned target. Name all assigned services by their keys. For each service or dependency, cite the committed module-relative files you used. Every development variable in an environment binding must be named in a file cited for that entry. Highbay returns the saved version for owner review.")
		HTTP(func() {
			POST("/build/target/{target_id}/service-startup/propose")
			Response(StatusOK)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
		})
	})

	Method("approve_service_startup", func() {
		Description("The project owner approves the proposal open in Build. Highbay records that version as the project's current setup when both the target and proposal still match.")
		Payload(func() {
			Attribute("target_id", BuildTargetID, "Current target whose proposed setup the owner reviewed.")
			Attribute("version", ServiceStartupVersion, "Exact version shown in the startup review.")
			Required("target_id", "version")
		})
		Result(ServiceStartupReview)
		Error("conflict", ErrorResult, "The target or proposal has changed. Open the current review before approving.")
		Error("unavailable", ErrorResult, "Highbay could not read or save the approved setup.")
		HTTP(func() {
			POST("/build/target/{target_id}/service-startup/approve")
			Response(StatusOK)
			Response("conflict", StatusConflict)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
}
