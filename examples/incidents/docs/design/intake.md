# Incident Intake Service

@service:intake owns the `incidents` and `error_spans` stores at the public HTTP/SSE and MCP edge:

1. **Webhook Ingestion:** @method:intake.ingest_alert deduplicates incoming alert webhooks by `(service_slug, symptom)` and publishes @event:incident_events.incident.opened.
2. **Live Responder Stream:** @method:intake.stream_timeline streams Server-Sent Events as @flow:auto_triage_and_rollback advances through correlation and confirmation.
3. **Bounded Telemetry MCP Tool:** @method:intake.read_error_spans paginates error spans with `BoundedResult` (`cursor` / `next_cursor`) and rejects malformed cursors with `invalid_cursor` so the commander agent never loads unbounded span windows into model context.
