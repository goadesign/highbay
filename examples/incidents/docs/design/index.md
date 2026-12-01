# Incident Platform System Design

The Incident Platform coordinates automated alert intake, parallel signal correlation, and human-confirmed canary rollbacks across three collaborating services:

- @service:intake receives SLO burn-rate webhooks via @method:intake.ingest_alert, streams live updates via @method:intake.stream_timeline, and serves bounded OpenTelemetry error spans over MCP via @method:intake.read_error_spans.
- @service:correlator consumes @event:incident_events.incident.opened, fans out `diff_recent_deploy` and `scan_trace_anomalies` jobs on the `diagnostic_jobs` worker pool, and serves synthesized correlation bundles via @method:correlator.get_correlation.
- @service:commander runs the durable `incident-commander` Goa-AI agent across @flow:auto_triage_and_rollback, reading correlation bundles through @client:commander.correlator and bounded error spans through @client:commander.intake before gating canary rollbacks behind @method:commander.confirm_mitigation.
