// This file declares the test writer's statements, distinct from verified outcomes.
package design

import . "goa.design/goa/v3/dsl"

// TestCoverageReference names a scenario, confirmed question or example exactly.
var TestCoverageReference = Type("TestCoverageReference", String, func() {
	MinLength(1)
})

// TestCoverageStatement is the writer's account, never Highbay's assertion judgment.
var TestCoverageStatement = Type("TestCoverageStatement", func() {
	Description("The test writer's statement that one declared scenario exercises particular agreed answers or examples. Highbay validates references, not whether the tests assert the stated behavior.")
	Attribute("scenario", TestCoverageReference, "Exact declared scenario identifier.")
	Attribute("question_ids", ArrayOfRequired(TestCoverageReference), "Candidate question IDs for this scenario from the assignment's required_tests[].question_ids (on a build without a system design, answers[].id); empty when this statement names only examples.")
	Attribute("example_ids", ArrayOfRequired(TestCoverageReference), "Candidate Example IDs for this scenario from the matching required test's example_ids (on a build without a system design, examples[].id); empty when this statement names only answers.")
	Attribute("explanation", String, "Plain-language interaction or outcome the writer says exercises these requirements. The person reads it in Validate and the merged design.", func() { MinLength(1) })
	Required("scenario", "question_ids", "example_ids", "explanation")
})

// RecordedTestCoverage preserves one accepted report's basis for run review.
var RecordedTestCoverage = Type("RecordedTestCoverage", func() {
	Description("The accepted writer report's statements and built answers/examples, copied with the exact tests selection for this run. Later reports and revisions cannot replace this evidence.")
	Attribute("report", Int, "Accepted test-writer report number.", func() { Minimum(1) })
	Attribute("answers", ArrayOfRequired(ConfirmedAnswer), "Answers saved for the built agreement, in question order.")
	Attribute("examples", ArrayOfRequired(AcceptanceExample), "Examples saved for the built agreement, in confirmation order.")
	Attribute("coverage_statements", ArrayOfRequired(TestCoverageStatement), "Writer statements for this report; empty means Not stated.")
	Required("report", "answers", "examples", "coverage_statements")
})

// TestCoverageNotRecorded preserves missing old evidence and operator ownership.
var TestCoverageNotRecorded = Type("TestCoverageNotRecorded", func() {
	Description("No test-writer coverage snapshot was recorded. Never infer it from today's agreement or accepted report.")
})
