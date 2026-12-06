# Story and Pulse Design Languages

Describe domain roles, causal flows, architectural decisions, and typed Pulse
event streams/worker pools as ordinary Go source before writing service code.
Goa evaluates Story declarations into `story/expr.Root` and Pulse declarations
into `story/pulse.Root`. This nested module depends only on `goa.design/goa/v3`
and the Go standard library—it loads none of Highbay's server and nothing of
Goa-AI or `goa.design/model`.

## Causal Story Discovery (`story/dsl`)

```go
package stories

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Incident Response", func() {
	Actor("pager", "Alert Webhook")
	Actor("oncall", "On-Call Engineer")

	Area("ingestion", "Alert Ingestion", func() {
		InContainer("intake")
		OwnsState("incidents_table")
	})
	Area("command", "Autonomous Mitigation", func() {
		InContainer("commander")
		OwnsState("mitigation_runs")
	})

	Flow("mitigate-error-spike", "Triage 5xx spike and propose canary rollback", func() {
		Trigger("alert-fired", "pager", "Delivers elevated 5xx alert webhook", func() {
			Sees("Service SLO breach payload with deployment SHA")
			InArea("ingestion")
			Calls("intake", "ingest_alert")
		})
		Happens("incident-opened", "Records active incident and publishes timeline event", func() {
			After("alert-fired")
			InArea("ingestion")
			Chapter("Triage")
			Publishes("incident_events", "incident.opened")
			// 1. Record a default on the step that owns the behavior.
			Assumption("The incident stays visible until a responder acknowledges it.")
		})
		Reaction("propose-rollback", "Commander agent inspects error spans and proposes canary rollback", func() {
			When("incident-opened")
			InArea("command")
			ByAgent("incident_commander")
			Calls("intake", "read_error_spans")
			RequiresConfirmation()
			AsOutcome()
		})

		// 2. State what choosing each option would authorize.
		Decision("rollback-approver", "Who may approve a rollback?", func() {
			Option("Assigned responder", func() {
				Commitment("Only the assigned responder may approve the rollback.")
				NoStructuralChange()
			})
			Option("Any on-call responder", func() {
				Commitment("Any on-call responder may approve the rollback.")
				NoStructuralChange()
			})
		})

		Example("canary-regression", "Canary deploy causes 18% 5xx rate", func() {
			Input(`{"service":"api-edge","canary_sha":"9f1c2a","error_rate":0.18}`)
			Expect(`{"proposed_action":"rollback_canary","requires_confirmation":true}`)
			Kind("deterministic")
		})
	})
})
```

### Progressive Refinement & Structural Completion

- **Start from what happens:** `Area(...)` on a `Story`, `InArea(...)` on a
  step, and `InContainer(...)` on an `Area` are optional while exploring a
  domain. Cross-layer references (`Calls`, `Publishes`, `Dispatches`,
  `Processes`, `ByAgent`, `InContainer`) use stable string keys so a Story-only
  draft compiles and evaluates standalone before Goa services or C4 containers
  exist.
- **Structural completion vs. Decision answers:** `flow.Complete()` reports
  whether a flow has one trunk `Trigger`, at least one reachable trunk outcome,
  at least one reachable outcome in every declared `Branch`, and every step
  connected to the trunk `Trigger` via `After`/`When`. Disconnected draft steps
  remain valid evaluable drafts (`Complete() == false`). `Decision(key, prompt,
  func() { ... })` declarations stay on finished flows (`flow.DeclaredDecisions()`)
  with their `Option` deltas and `AddressesFinding(id)` links intact while
  Highbay's Change Card Agreement gate checks that every declared `Decision` has
  a verified answer. *(Legacy `StartsWith`/`Step`/`Outcome`/`Question` helpers
  are retained temporarily while in-repo fixtures migrate and will be removed at
  cutover.)*

### Assumptions and commitments

Use `Assumption` on the step where a behavior default applies, including a step
inside a branch. Story records the text in declaration order and rejects blank
text or an exact duplicate on that step. Flow completeness depends on the
causal structure and open questions.

Use `Commitment` inside a finalized decision option to state what a person would
authorize. Each option can declare one nonblank commitment, and commitments in
the same decision must use distinct text. Story preserves the text byte for byte,
so even a typo fix changes it. Declare implementation details with the option's
structural deltas.

## Typed Pulse Streams & Worker Pools (`story/pulse`)

```go
package design

import (
	. "github.com/goadesign/highbay/story/pulse"
	. "goa.design/goa/v3/dsl"
)

var IncidentOpened = Type("IncidentOpened", func() {
	Description("Published when alert ingestion opens or escalates an incident.")
	Attribute("incident_id", String, "Incident identifier")
	Required("incident_id")
})

var _ = Stream("incident_events", func() {
	Description("Live incident timeline events.")
	Event("incident.opened", IncidentOpened)
	Unbounded()
})

var _ = Pool("diagnostic_jobs", func() {
	Description("Distributed worker pool for parallel deploy-diff and span correlation.")
	Job("correlate_spans", "SpanCorrelationJob")
	MaxQueuedJobs(1000)
	RecoveryGrace("30s")
})
```

Run all checks from `story/`:

```sh
CI=true go test -race -vet=all ./... </dev/null
```
