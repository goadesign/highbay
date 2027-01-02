# Live Incident Response & Autonomous Mitigation (`examples/incidents`)

This reference system is a three-service Golden Path application designed and
generated with Highbay Studio:

- **`intake`** (`services/intake`): public HTTP/SSE edge gateway and MCP
  telemetry server. Deduplicates paging alert webhooks, streams live incident
  timelines over Server-Sent Events as Pulse events arrive, and serves bounded
  pages of OpenTelemetry error spans over MCP (`BoundedResult`).
- **`correlator`** (`services/correlator`): internal gRPC service subscribing
  to `incident_events`, fanning out parallel `diff_recent_deploy` and
  `scan_trace_anomalies` jobs onto the `diagnostic_jobs` consistent-hash Pulse
  worker pool, stopping completed pool jobs cleanly, and publishing
  `incident.correlated` once both jobs report.
- **`commander`** (`services/commander`): internal gRPC service hosting the
  durable `incident-commander` Goa-AI agent. Reads correlation bundles from
  `correlator` over gRPC, inspects bounded error spans from `intake` over MCP,
  injects `responder_id` via `Inject`, and pauses at Goa-AI `Confirmation`
  before invoking the external Deploy Controller (`services/commander/clients/deployctrl`).

In the rollback flow, the Incident Commander reads error spans and asks the
on-call engineer before executing the rollback. The engineer's own step calls
`confirm_mitigation` to approve or reject the pending action. Open either of
the Commander's actions in **Contracts** from its step in **Flows**.

## Repository Layout

- `diagram/model/model.go`: C4 architecture model declaring containers,
  transports, Pulse streams/pools, views, and `Uses` relationships.
- `design/`: Root Goa API declaration, shared types, Pulse topology, and causal
  story flows (`design/stories/incidents.go`).
- `docs/design/`: Modular `@symbol`-verified system design document and
  decision records.
- `services/<svc>/design/design.go`: Per-service Goa / Goa-AI / MCP contracts.
- `services/<svc>/clients/<dep>/`: Isolated generated internal/Pulse/MCP clients
  and authored external client (`commander/clients/deployctrl`).
- `services/<svc>/cmd/<svc>/main.go`: Generated composition roots.
- `eval/`: Independent Go module (`replace github.com/goadesign/highbay/examples/incidents => ..`)
  importing the parent `design/` package directly (`eval/design/design.go`),
  declaring the external Deploy Controller loopback fake (`eval/design/externals.go`),
  receiving the Story-generated flow scenario table (`eval/design/story_tests.go`),
  and compiling the generated multi-binary launcher (`eval/gen/topology/cluster_gen.go`)
  and evaluator binary (`eval/gen/cmd/incidents-evals/main.go`).

## Regenerating & Testing

```bash
highbay gen -dir examples/incidents
highbay gen -dir examples/incidents/eval
(cd examples/incidents && GOWORK=off go test -race -vet=all ./...)
(cd examples/incidents/eval && GOWORK=off go test -race -tags e2e ./acceptance)
```

`examples/incidents/eval` builds and pins all three service binaries, runs the
six acceptance scenarios (the Story-derived `auto_triage_and_rollback` flow,
four targeted contract and post-commit recovery scenarios, and one `holdout`
scenario) against isolated native Redis and Temporal namespaces, and verifies
`--live` prompt discovery and overrides on `commander.incident-commander.system`.
