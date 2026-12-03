// Package shared defines domain value types shared across the Incident Platform
// services (intake, correlator, commander) and Pulse event/job payloads.
package shared

import . "goa.design/goa/v3/dsl"

// IncidentOpenedEvent is published to the incident_events Pulse stream when
// intake accepts an alert webhook.
var IncidentOpenedEvent = Type("IncidentOpenedEvent", func() {
	Description("Alert event published when an incoming paging webhook opens or updates an incident.")
	Field(1, "incident_id", String, "Stable incident identifier.", func() { MinLength(1) })
	Field(2, "service_slug", String, "Affected production service.", func() { MinLength(1) })
	Field(3, "severity", String, "Alert severity.", func() { Enum("sev1", "sev2", "sev3") })
	Field(4, "symptom", String, "Short alert headline.", func() { MinLength(1) })
	Required("incident_id", "service_slug", "severity", "symptom")
})

// IncidentCorrelatedEvent is published when correlator merges deploy diffs and
// error-trace anomalies into a correlation bundle.
var IncidentCorrelatedEvent = Type("IncidentCorrelatedEvent", func() {
	Description("Correlation summary published once deploy-diff and trace-anomaly workers finish.")
	Field(1, "incident_id", String, "Incident identifier.", func() { MinLength(1) })
	Field(2, "suspect_release", String, "Suspect canary release version when identified.")
	Field(3, "error_rate_pct", Float64, "Observed 5xx error rate percentage.")
	Field(4, "summary", String, "Synthesized diagnostic summary.", func() { MinLength(1) })
	Required("incident_id", "error_rate_pct", "summary")
})

// MitigationCompletedEvent is published when commander completes or concludes a
// triage and mitigation workflow.
var MitigationCompletedEvent = Type("MitigationCompletedEvent", func() {
	Description("Terminal mitigation outcome published to live timeline subscribers.")
	Field(1, "incident_id", String, "Incident identifier.", func() { MinLength(1) })
	Field(2, "action", String, "Executed mitigation or terminal no-mitigation action.", func() {
		Enum("canary_rollback", "flag_kill_switch", "no_mitigation")
	})
	Field(3, "status", String, "Execution outcome.", func() {
		Enum("rolled_back", "flag_pinned", "no_action_needed")
	})
	Required("incident_id", "action", "status")
})

// DiagnosticJobPayload is dispatched onto the diagnostic_jobs Pulse worker pool.
var DiagnosticJobPayload = Type("DiagnosticJobPayload", func() {
	Description("Consistent-hash diagnostic worker job payload for deploy-diff or trace-anomaly inspection.")
	Field(1, "incident_id", String, "Incident identifier used as partition key.", func() { MinLength(1) })
	Field(2, "service_slug", String, "Target service to inspect.", func() { MinLength(1) })
	Field(3, "window_minutes", Int, "Lookback window in minutes.", func() { Minimum(1); Maximum(120) })
	Required("incident_id", "service_slug", "window_minutes")
})

// ErrorSpanItem summarizes one anomalous OpenTelemetry error span returned by intake's MCP server.
var ErrorSpanItem = Type("ErrorSpanItem", func() {
	Description("Single error span summary inspected by the Incident Commander agent.")
	Field(1, "trace_id", String, "Hex OpenTelemetry trace ID.", func() { MinLength(1) })
	Field(2, "operation", String, "Failing RPC or HTTP operation.", func() { MinLength(1) })
	Field(3, "release", String, "Service release tag on the span.", func() { MinLength(1) })
	Field(4, "error_message", String, "Recorded span exception summary.", func() { MinLength(1) })
	Required("trace_id", "operation", "release", "error_message")
})
