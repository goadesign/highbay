// This file declares the live progress reported by verification attempts.
package design

import . "goa.design/goa/v3/dsl"

// SuiteRuntimeUpdate describes a generated suite that needs a newer runtime.
var SuiteRuntimeUpdate = Type("SuiteRuntimeUpdate", func() {
	Description("The generated test program needs an updated Highbay module before it can start the candidate. Keep the suite's scenarios and report the revised tests.")
	Attribute("current", String, "The version the suite uses, when it reported an exact module version.", func() { MinLength(1) })
	Attribute("required", String, "The running Highbay module version, when it is a published build.", func() { MinLength(1) })
	Attribute("recovery", String, "Whether the Tester updates the assignment or the owner rebuilds a target with no Tester.", func() {
		Enum("update_suite", "rebuild")
	})
	Required("recovery")
})

// VerificationStage names the work a verification performs, or where it stops.
var VerificationStage = Type("VerificationStage", String, func() {
	Description("checkout checks the request and fetches the candidate commit. build prepares the Go toolchain and builds the candidate services. compile prepares and compiles the accepted tests. describe reads the suite's declarations. startup starts the approved services and dependencies and waits for readiness. suite runs the declared scenarios against the candidate. report assembles and saves the result. supervise means the run's processes stopped before it finished.")
	Enum("checkout", "build", "compile", "describe", "startup", "suite", "report", "supervise")
})

// VerificationPreparation is work before the suite has declared its scenarios.
var VerificationPreparation = Type("VerificationPreparation", func() {
	Description("The verifier is preparing the candidate or tests, or reading the scenario declaration.")
	Attribute("stage", VerificationStage, "Current work before the scenario total is known.", func() {
		Enum("checkout", "build", "compile", "describe")
	})
	Required("stage")
})

// VerificationScenarios is work once the suite has declared its scenarios.
var VerificationScenarios = Type("VerificationScenarios", func() {
	Description("The scenario total is known while the verifier starts services, runs the declared scenarios, and saves their report.")
	Attribute("stage", VerificationStage, "Current work after reading the scenario declaration.", func() {
		Enum("startup", "suite", "report")
	})
	Attribute("scenario_total", Int, "Number of declared scenarios, including hidden scenarios. This count does not identify any scenario.", func() {
		Minimum(0)
	})
	Required("stage", "scenario_total")
})

// verificationProgressFields declares the same progress in run details and summaries.
var verificationProgressFields = Type("VerificationProgressFields", func() {
	Description("Live verification progress shared by the run details and summaries.")
	OneOf("progress", "The recorded stage of a running verification. The scenario total becomes known after the suite declares it. In a run summary or attempt, this field is present exactly when state is running.", func() {
		TypeName("VerificationProgress")
		Attribute("preparing", VerificationPreparation)
		Attribute("running_scenarios", VerificationScenarios)
	})
})

// VerificationRunning is the state of a run still in progress.
var VerificationRunning = Type("VerificationRunning", func() {
	Description("The current work of an accepted verification run.")
	Attribute("started_at", String, "When the run was accepted.", func() { Format(FormatDateTime) })
	Extend(verificationProgressFields)
	Required("started_at", "progress")
})
