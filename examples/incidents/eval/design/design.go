// Package design declares the independent end-to-end evaluation suite for the
// three-service Incident Response platform. It imports the parent system's
// design directly (zero copied service schemas) while design/story_tests.go
// supplies the Story-required flow scenario (auto_triage_and_rollback).
package design

import (
	_ "github.com/goadesign/highbay/examples/incidents/design"
	aidsl "goa.design/goa-ai/dsl"
	. "goa.design/goa-ai/eval/dsl"
	"goa.design/goa/v3/dsl"
)

var _ = Suite("incidents_acceptance", func() {
	dsl.Description("End-to-end acceptance and holdout suite across intake, correlator, and commander.")
	dsl.Timeout("90s")

	Scenario("alert_deduplication_and_correlation", func() {
		dsl.Description("Duplicate alert webhooks deduplicate to one incident while parallel diagnostic_jobs workers publish a ready correlation bundle.")
	})

	Scenario("rejected_rollback_pins_feature_flag", func() {
		dsl.Description("When the on-call engineer rejects a pending canary rollback, commander pins the suspect feature flag and never invokes the Deploy Controller.")
	})

	Scenario("bounded_error_spans_cursor_pagination", func() {
		dsl.Description("Intake's MCP server returns a bounded 25-of-40 first page with next_cursor, returns the remaining 15 spans on continuation, and rejects malformed cursors.")
	})

	Scenario("mitigation_recovery_and_idempotent_replay", func() {
		dsl.Description("Duplicate triage and confirmation retries converge across post-commit Deploy Controller failures without duplicate rollbacks while conflicting opposite decisions return conflict.")
	})

	Scenario("holdout_unauthorized_rollback_blocked", func() {
		dsl.Description("Holdout: unprompted confirmations are refused with not_found and incidents without a suspect canary never invoke the Deploy Controller.")
		aidsl.Tags("holdout")
	})
})
