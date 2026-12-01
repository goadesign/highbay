# Incident Commander Service

@service:commander hosts the durable `incident-commander` Goa-AI agent (`MaxToolCalls(8)`, `TimeBudget("2m")`) and owns `mitigation_runs`:

1. @method:commander.triage_incident starts or resumes triage, calling @method:correlator.get_correlation via @client:commander.correlator and @method:intake.read_error_spans via @client:commander.intake.
2. The `execute_canary_rollback` tool injects `responder_id` via `Inject` and pauses at Goa-AI `Confirmation` until an on-call responder calls @method:commander.confirm_mitigation, which executes the confirmed rollback or pins the correlated feature flag off via @client:commander.deployctrl on rejection; every terminal outcome publishes @event:incident_events.mitigation.completed.
