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

var _ = Story("Orders", func() {
	Actor("buyer", "Buyer")

	Area("checkout", "Order Checkout", func() {
		InContainer("orders")
		OwnsState("orders_table")
	})

	Flow("place-order", "Customer places an order", func() {
		Trigger("submit-order", "buyer", "Submits cart at checkout", func() {
			Sees("Checkout summary with item totals")
			InArea("checkout")
			Calls("gateway", "place_order")
		})
		Happens("order-recorded", "Records pending order and emits event", func() {
			After("submit-order")
			InArea("checkout")
			Chapter("Intake")
			Publishes("order_events", "order.placed")
		})
		Reaction("capture-payment", "Captures card payment and confirms order", func() {
			When("order-recorded")
			InArea("checkout")
			Calls("orders", "capture_payment")
			AsOutcome()
		})

		Example("standard-cart", "Single-item checkout", func() {
			Input(`{"sku":"book-1","qty":1}`)
			Expect(`{"status":"confirmed"}`)
			Kind("deterministic")
		})
	})
})
```

### Progressive Refinement & Legacy Compatibility

- **Start from what happens:** `Area(...)` on a `Story`, `InArea(...)` on a
  step, and `InContainer(...)` on an `Area` are optional while exploring a
  domain. Cross-layer references (`Calls`, `Publishes`, `Dispatches`,
  `Processes`, `ByAgent`, `InContainer`) use stable string keys so a Story-only
  draft compiles and evaluates standalone before Goa services or C4 containers
  exist.
- **Structured Decisions:** `Decision(key, prompt, func() { ... })` attaches an
  open trade-off to a `Flow` or step with `ArchitectView(...)`, optional
  `AddressesFinding(id)`, exploratory `DraftOption(label)`, and finalized
  `Option(label, func() { ... })` choices declaring machine-checked structural
  deltas (`AddsContainer`, `ChangesContainer`, `RemovesContainer`, `AddsCall`,
  `ChangesCall`, `RemovesCall`, `AddsStream`, `AddsConfirmation`, `MovesArea`,
  or `NoStructuralChange`).
- **Permanent v1 compatibility:** Legacy `StartsWith`, `Step`, `Outcome`,
  `Question`, and `Option(label)` declarations continue to evaluate identically.
  `flow.Complete()` reports whether the trunk has a start/trigger, at least one
  outcome, every declared `Branch` has an outcome, and zero open `Questions` or
  `Decisions` remain.

## Typed Pulse Streams & Worker Pools (`story/pulse`)

```go
package design

import (
	. "github.com/goadesign/highbay/story/pulse"
	. "goa.design/goa/v3/dsl"
)

var OrderPlaced = Type("OrderPlaced", func() {
	Description("Published when checkout records an order.")
	Attribute("order_id", String, "Order identifier")
	Required("order_id")
})

var _ = Stream("order_events", func() {
	Description("Order lifecycle events.")
	Event("order.placed", OrderPlaced)
	Unbounded()
})

var _ = Pool("refund_jobs", func() {
	Description("Distributed worker pool for idempotent refunds.")
	Job("issue_refund", "RefundJobPayload")
	MaxQueuedJobs(1000)
	AckGracePeriod("30s")
})
```

Run all checks from `story/`:

```sh
CI=true go test -race -vet=all ./... </dev/null
```
