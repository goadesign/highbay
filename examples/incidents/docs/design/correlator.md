# Signal Correlator Service

@service:correlator owns `correlation_bundles` and bridges asynchronous Pulse event streams with consistent-hash diagnostic workers:

1. Subscribes to @event:incident_events.incident.opened and dispatches `diff_recent_deploy` and `scan_trace_anomalies` onto the `diagnostic_jobs` pool partitioned by `incident_id` (`RecoveryGrace("30s")`).
2. Once both workers report, publishes @event:incident_events.incident.correlated and serves gRPC reads via @method:correlator.get_correlation.
