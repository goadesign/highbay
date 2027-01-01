// Package model declares the C4 architecture topology of the Incident Platform.
package model

import (
	commanderdesign "github.com/goadesign/highbay/examples/incidents/services/commander/design"
	correlatordesign "github.com/goadesign/highbay/examples/incidents/services/correlator/design"
	intakedesign "github.com/goadesign/highbay/examples/incidents/services/intake/design"
	. "goa.design/model/dsl"
)

var _ = Design("Incident Platform", "AI-native live incident response and autonomous mitigation platform.", func() {
	Enterprise("Operations")
	AddImpliedRelationships()

	DeployController := SoftwareSystem("Deploy Controller", "External deployment orchestrator that executes canary rollbacks.", func() {
		Key("deploy_controller")
		External()
	})

	var Intake, Correlator any
	Platform := SoftwareSystem("Incident Platform", "Correlates alerts and coordinates confirmed mitigations.", func() {
		Key("incident_platform")

		Correlator = Container(correlatordesign.CorrelatorService, "Signal Correlator", func() {
			Key("correlator")
			Uses("Incident Platform/Incident Intake", "Consumes new incident events", "Pulse Stream", func() {
				Key("sub_incident_opened")
				Subscribes("incident_events", "incident.opened")
			})
			Uses("Incident Platform/Incident Commander", "Publishes correlated incident bundles", "Pulse Stream", func() {
				Key("pub_incident_correlated")
				Publishes("incident_events", "incident.correlated")
				Dispatches("diagnostic_jobs", "diff_recent_deploy", "scan_trace_anomalies")
				Processes("diagnostic_jobs", "diff_recent_deploy", "scan_trace_anomalies")
			})
		})

		Intake = Container(intakedesign.IntakeService, "Incident Intake", func() {
			Key("intake")
			Uses(Correlator, "Publishes incident.opened events and streams correlation updates", "Pulse Stream", func() {
				Key("pub_incident_opened")
				Publishes("incident_events", "incident.opened")
				Subscribes("incident_events", "incident.correlated", "mitigation.completed")
			})
		})

		_ = Container(commanderdesign.CommanderService, "Incident Commander", func() {
			Key("commander")
			Uses(Correlator, "Reads correlation bundles", "gRPC", func() {
				Key("read_correlation")
				Transport("grpc")
				Calls("get_correlation")
			})
			Uses(Intake, "Reads bounded error spans", "MCP", func() {
				Key("read_spans_mcp")
				Transport("mcp")
				Calls("read_error_spans")
			})
			Uses(Intake, "Publishes completed mitigation for the incident timeline", "Pulse Stream", func() {
				Key("pub_mitigation_completed")
				Publishes("incident_events", "mitigation.completed")
			})
			Uses(DeployController, "Executes confirmed canary rollbacks and feature-flag kill switches", "HTTPS", func() {
				Key("exec_rollback")
				Prop("clientPackage", "deployctrl")
				Transport("http")
				Calls("execute_canary_rollback", "pin_feature_flag")
			})
		})
	})
	SoftwareSystem("Paging Service", "Sends service-level objective alerts to Incident Intake.", func() {
		Key("alert_webhook")
		External()
		Uses(Intake, "Posts an alert webhook", "HTTPS", func() {
			Key("post_alert_webhook")
			Transport("http")
			Calls("ingest_alert")
		})
	})

	Person("On-Call Engineer", "Reviews correlated telemetry and confirms production mitigations.", func() {
		Key("oncall_engineer")
		Uses("Incident Platform/Incident Commander", "Approves or rejects a pending rollback", "gRPC", func() {
			Key("confirm_pending_rollback")
			Transport("grpc")
			Calls("confirm_mitigation")
		})
		Uses("Incident Platform/Incident Intake", "Streams live timeline and receives alerts", "HTTPS / SSE", func() {
			Key("watch_timeline")
			Transport("http")
			Calls("ingest_alert", "stream_timeline")
		})
	})

	Views(func() {
		SystemLandscapeView("landscape", "Incident Platform system context.", func() {
			AddAll()
		})
		ContainerView(Platform, "containers", "Collaborating services inside the Incident Platform.", func() {
			AddAll()
		})
	})
})
