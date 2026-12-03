# Incident Commander Service

@service:commander runs as a single-replica gRPC service hosting the durable `incident-commander` Goa-AI agent (`MaxToolCalls(8)`, `TimeBudget("2m")`) and owning `mitigation_runs` (its generated composition root wires Goa-AI's per-process run store for single-replica execution, so restarting `commander` loses in-flight suspended runs while downstream Deploy Controller requests carry payload-strict `Idempotency-Key` headers):

1. @method:commander.triage_incident starts or converges triage per incident, calling @method:correlator.get_correlation via @client:commander.correlator and @method:intake.read_error_spans via @client:commander.intake.
2. The `execute_canary_rollback` tool injects `responder_id` via `Inject` and pauses at Goa-AI `Confirmation` until an on-call responder calls @method:commander.confirm_mitigation, which converges idempotently on the confirmed rollback or pins the correlated feature flag off via @client:commander.deployctrl on rejection while refusing conflicting second decisions; every terminal outcome publishes @event:incident_events.mitigation.completed.
