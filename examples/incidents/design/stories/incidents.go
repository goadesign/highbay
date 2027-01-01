// Package stories declares the causal domain flows, decisions, and concrete
// examples for Live Incident Response & Autonomous Mitigation.
package stories

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Live Incident Response", func() {
	Description("Ingests paging alerts, correlates deploy diffs and error spans in parallel, and gates autonomous canary rollbacks behind on-call confirmation.")

	Actor("alert_webhook", "Alert Webhook", func() {
		Description("Automated SLO burn-rate alert sender.")
	})
	Actor("oncall_engineer", "On-Call Engineer", func() {
		Description("Human responder who reviews evidence and confirms production rollbacks.")
	})

	Area("alert_ingestion", "Alert Ingestion & Live Timeline", func() {
		InContainer("intake")
		OwnsState("incidents", "error_spans")
	})
	Area("signal_correlation", "Signal Correlation", func() {
		InContainer("correlator")
		OwnsState("correlation_bundles")
	})
	Area("autonomous_mitigation", "Autonomous Mitigation", func() {
		InContainer("commander")
		OwnsState("mitigation_runs")
	})

	Flow("auto_triage_and_rollback", "Correlate alert spike and gate canary rollback", func() {
		Trigger("webhook_arrives", "alert_webhook", "Paging webhook reports 5xx spike on checkout", func() {
			InArea("alert_ingestion")
			Sees("SLO burn-rate alert payload")
			Calls("intake", "ingest_alert")
		})

		Happens("incident_opened", "Incident record opened and broadcast to incident_events", func() {
			After("webhook_arrives")
			InArea("alert_ingestion")
			Publishes("incident_events", "incident.opened")
		})

		Happens("jobs_dispatched", "Correlator fans out deploy-diff and trace-anomaly jobs", func() {
			After("incident_opened")
			InArea("signal_correlation")
			Dispatches("diagnostic_jobs", "diff_recent_deploy")
			Dispatches("diagnostic_jobs", "scan_trace_anomalies")
		})

		Reaction("diff_deploy_worker", "Worker diffs recent checkout canary deployment", func() {
			When("jobs_dispatched")
			InArea("signal_correlation")
			Processes("diagnostic_jobs", "diff_recent_deploy")
		})

		Reaction("scan_traces_worker", "Worker clusters anomalous error spans by release tag", func() {
			When("jobs_dispatched")
			InArea("signal_correlation")
			Processes("diagnostic_jobs", "scan_trace_anomalies")
		})

		Happens("bundle_published", "Correlator publishes correlation bundle for suspect canary", func() {
			After("diff_deploy_worker", "scan_traces_worker")
			InArea("signal_correlation")
			Publishes("incident_events", "incident.correlated")
		})

		Reaction("agent_triages", "Incident Commander reads errors for the suspect release", func() {
			When("bundle_published")
			InArea("autonomous_mitigation")
			ByAgent("incident-commander")
			UsesTool("intake-telemetry.read_error_spans")
			Calls("correlator", "get_correlation")
			Calls("intake", "read_error_spans")
		})

		Reaction("agent_proposes", "Incident Commander proposes rollback and waits for approval", func() {
			When("agent_triages")
			InArea("autonomous_mitigation")
			ByAgent("incident-commander")
			UsesTool("commander-mitigations.execute_canary_rollback")
			RequiresConfirmation()
			Decision("rollback_gate", "Should canary rollback require human responder confirmation during Sev-1?", func() {
				ArchitectView("Require explicit responder confirmation so noisy telemetry spikes cannot trigger cascading rollbacks.")
				AddressesFinding("finding_01")
				Option("Always require on-call confirmation before rollback", func() {
					Commitment("Only the on-call responder can confirm a rollback before it runs.")
					NoStructuralChange()
				})
				Option("Auto-rollback Sev-1 canaries under 5 minutes old", func() {
					Commitment("Roll back a canary automatically during a Sev-1 incident while it is less than five minutes old.")
					ChangesContainer("commander", "Execute Sev-1 canary rollbacks automatically without responder confirmation")
				})
			})
		})

		Reaction("responder_approves", "On-call engineer approves the pending rollback", func() {
			When("agent_proposes")
			InArea("autonomous_mitigation")
			ByActor("oncall_engineer")
			Calls("commander", "confirm_mitigation")
		})

		Happens("execute_rollback", "Deploy controller rolls back the suspect canary", func() {
			After("responder_approves")
			InArea("autonomous_mitigation")
			Publishes("incident_events", "mitigation.completed")
			AsOutcome()
		})

		Branch("responder_rejects_rollback", func() {
			Description("Responder rejects rollback and pins feature flag.")
			Reaction("responder_rejects", "On-call engineer rejects the pending rollback", func() {
				When("agent_proposes")
				InArea("autonomous_mitigation")
				ByActor("oncall_engineer")
				Calls("commander", "confirm_mitigation")
			})
			Happens("rollback_rejected", "The current release stays pinned", func() {
				After("responder_rejects")
				InArea("autonomous_mitigation")
				Publishes("incident_events", "mitigation.completed")
				AsOutcome()
			})
		})

		Example("sev1_checkout_canary", "Sev-1 checkout 5xx spike after canary v2.14.0", func() {
			Input(`POST /webhooks/alerts {"service_slug":"checkout","severity":"sev1","symptom":"5xx rate 14.2%"}`)
			StepValue("bundle_published", `suspect_release="v2.14.0-canary", error_rate_pct=14.2`)
			StepValue("agent_triages", `read_error_spans(cursor="") -> 25 spans on v2.14.0-canary`)
			Expect(`Canary v2.14.0-canary rolled back after on-call confirmation; mitigation.completed published`)
			Kind("deterministic")
		})
	})
})
