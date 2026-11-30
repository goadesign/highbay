// Package design declares the Signal Correlator internal gRPC service.
package design

import . "goa.design/goa/v3/dsl"

// CorrelationBundle summarizes deploy-diff and trace-anomaly evidence for one incident.
var CorrelationBundle = Type("CorrelationBundle", func() {
	Description("Synthesized deploy-diff and trace-anomaly evidence for an incident.")
	Field(1, "incident_id", String, "Incident identifier.", func() { MinLength(1) })
	Field(2, "suspect_release", String, "Suspect canary release tag when identified.")
	Field(3, "changed_flag", String, "Recently toggled feature flag key when identified.")
	Field(4, "error_rate_pct", Float64, "Observed 5xx error rate percentage.")
	Field(5, "ready", Boolean, "True once both deploy-diff and trace-anomaly jobs have reported.")
	Required("incident_id", "error_rate_pct", "ready")
})

// CorrelatorService is the internal gRPC correlation service backed by Pulse streams and worker pools.
var CorrelatorService = Service("correlator", func() {
	Description("Subscribes to incident_events, fans out parallel deploy-diff and trace-anomaly pool jobs, and serves correlation bundles over gRPC.")

	Error("not_found", ErrorResult, "No correlation bundle exists for this incident.")

	GRPC(func() {
		Response("not_found", CodeNotFound)
	})

	Method("get_correlation", func() {
		Description("Return the current deploy-diff and trace-anomaly correlation bundle for an incident.")
		Payload(func() {
			Field(1, "incident_id", String, "Incident identifier.", func() { MinLength(1) })
			Required("incident_id")
		})
		Result(CorrelationBundle)
		GRPC(func() {
			Response(CodeOK)
		})
	})
})
