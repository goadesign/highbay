// Package design declares the Incident Intake HTTP/SSE edge gateway and MCP
// responder server (BoundedResult read_error_spans + Inject responder_id).
package design

import (
	"github.com/goadesign/highbay/examples/incidents/design/shared"
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// TimelineEvent is streamed over Server-Sent Events to connected responders.
var TimelineEvent = Type("TimelineEvent", func() {
	Description("Live incident timeline update delivered over Server-Sent Events.")
	Attribute("incident_id", String, "Incident identifier.", func() { MinLength(1) })
	Attribute("stage", String, "Lifecycle stage.", func() {
		Enum("opened", "correlated", "awaiting_confirmation", "mitigated")
	})
	Attribute("summary", String, "Human-readable status line.", func() { MinLength(1) })
	Required("incident_id", "stage", "summary")
})

// IntakeMCPTools exposes bounded telemetry queries over MCP to commander.
var IntakeMCPTools = Toolset("intake-telemetry", func() {
	Description("Bounded error-span inspection tools exposed by intake's MCP server.")

	Tool("read_error_spans", "Read a bounded page of recent error spans for an incident.", func() {
		Args(func() {
			Attribute("responder_id", String, "Authenticated responder or agent run identity.", func() { MinLength(1) })
			Attribute("incident_id", String, "Incident whose error spans are requested.", func() { MinLength(1) })
			Attribute("cursor", String, "Opaque pagination cursor.")
			Required("responder_id", "incident_id")
		})
		Return(func() {
			Attribute("spans", ArrayOf(shared.ErrorSpanItem), "Error spans in this bounded window.")
			Required("spans")
		})
		BindTo("intake", "read_error_spans")
		Inject("responder_id")
		BoundedResult(func() {
			Cursor("cursor")
			NextCursor("next_cursor")
		})
	})
})

// IntakeService is the public HTTP/SSE webhook gateway and MCP server.
var IntakeService = Service("intake", func() {
	Description("Receives alert webhooks, streams live SSE incident timelines, and serves bounded error-span MCP tools.")
	MCP("intake-mcp", "1.0.0")

	Error("not_found", ErrorResult, "No incident exists with the requested identifier.")
	Error("invalid_alert", ErrorResult, "The webhook payload failed validation.")

	HTTP(func() {
		Response("not_found", StatusNotFound)
		Response("invalid_alert", StatusUnprocessableEntity)
	})

	JSONRPC(func() {
		POST("/mcp")
	})

	Method("ingest_alert", func() {
		Description("Accept an alert webhook, open or deduplicate the incident, and publish incident.opened.")
		Payload(func() {
			Attribute("service_slug", String, "Affected production service.", func() { MinLength(1) })
			Attribute("severity", String, "Alert severity.", func() { Enum("sev1", "sev2", "sev3") })
			Attribute("symptom", String, "Short alert headline.", func() { MinLength(1) })
			Required("service_slug", "severity", "symptom")
		})
		Result(func() {
			Attribute("incident_id", String, "Assigned or deduplicated incident ID.", func() { MinLength(1) })
			Attribute("status", String, "Initial incident status.", func() { Enum("opened", "deduplicated") })
			Required("incident_id", "status")
		})
		HTTP(func() {
			POST("/webhooks/alerts")
			Response(StatusAccepted)
		})
	})

	Method("stream_timeline", func() {
		Description("Stream live incident correlation and mitigation updates over Server-Sent Events.")
		Payload(func() {
			Attribute("incident_id", String, "Incident to watch.", func() { MinLength(1) })
			Required("incident_id")
		})
		StreamingResult(TimelineEvent)
		HTTP(func() {
			GET("/incidents/{incident_id}/events")
			ServerSentEvents()
			Response(StatusOK)
		})
	})

	Method("read_error_spans", func() {
		Description("Return a bounded page of recent error spans for an incident.")
		Payload(func() {
			Attribute("responder_id", String, "Authenticated responder identity.", func() { MinLength(1) })
			Attribute("incident_id", String, "Incident identifier.", func() { MinLength(1) })
			Attribute("cursor", String, "Pagination cursor.")
			Required("responder_id", "incident_id")
		})
		Result(func() {
			Attribute("spans", ArrayOf(shared.ErrorSpanItem), "Error spans on this page.")
			Attribute("returned", Int, "Count of spans on this page.")
			Attribute("total", Int, "Total matching error spans.")
			Attribute("truncated", Boolean, "True when additional spans remain.")
			Attribute("next_cursor", String, "Cursor for the next page.")
			Required("spans", "returned", "total", "truncated")
		})
		Tool("read_error_spans", "Read a bounded page of error spans from intake's telemetry store.")
		JSONRPC(func() {})
	})

	Export(IntakeMCPTools)
})
