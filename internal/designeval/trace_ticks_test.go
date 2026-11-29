package designeval

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompileTraceTicksParallelReactionsBranchesAndExamples(t *testing.T) {
	flow := TraceFlowSpec{
		Key: "place-order",
		Steps: []TraceStepSpec{
			{
				Key:     "submit-order",
				Kind:    "trigger",
				AreaKey: "edge",
				Calls:   []TraceCallRef{{ServiceKey: "orders", OperationKey: "create_order"}},
			},
			{
				Key:          "order-recorded",
				Kind:         "happens",
				AreaKey:      "checkout",
				AfterKeys:    []string{"submit-order"},
				Publications: []TraceStreamRef{{StreamKey: "order_events", Topic: "order.placed"}},
			},
			{
				Key:       "reserve-stock",
				Kind:      "reaction",
				AreaKey:   "checkout",
				AfterKeys: []string{"order-recorded"},
				Calls:     []TraceCallRef{{ServiceKey: "orders", OperationKey: "reserve_stock"}},
				IsOutcome: true,
			},
			{
				Key:       "precheck-refund-risk",
				Kind:      "reaction",
				AreaKey:   "settlements",
				AfterKeys: []string{"order-recorded"},
				Calls:     []TraceCallRef{{ServiceKey: "catalog", OperationKey: "lookup_sku"}},
				IsOutcome: true,
			},
		},
		Branches: []TraceBranchSpec{
			{
				Label: "card-declined",
				Steps: []TraceStepSpec{
					{
						Key:       "notify-declined",
						Kind:      "happens",
						AreaKey:   "checkout",
						AfterKeys: []string{"submit-order"},
						IsOutcome: true,
					},
				},
			},
		},
	}

	bindings := CrossLayerBindings{
		AreaContainers: map[string]string{
			"edge":        "gateway",
			"checkout":    "orders",
			"settlements": "refunds",
		},
		Containers: map[string]bool{
			"gateway": true,
			"orders":  true,
			"refunds": true,
			"catalog": true,
		},
		EdgeKeys: map[string]string{
			CallEdgeLookupKey("gateway", "orders", "create_order"):        "edge-gw-orders",
			StreamEdgeLookupKey("orders", "order_events", "order.placed"): "edge-orders-stream",
			CallEdgeLookupKey("refunds", "catalog", "lookup_sku"):         "edge-refunds-catalog",
		},
		Operations: map[string]bool{
			"orders.create_order":       true,
			"order_events.order.placed": true,
			"orders.reserve_stock":      true,
			"catalog.lookup_sku":        true,
		},
	}

	ex := &TraceExampleSpec{
		Key:   "standard-cart",
		Input: `{"sku":"book-1"}`,
		StepValues: map[string]string{
			"order-recorded": `{"order_id":"ord_1"}`,
		},
		Expect: `{"status":"confirmed"}`,
	}

	ticks, err := CompileTraceTicks(flow, bindings, ex)
	require.NoError(t, err)
	// 3 trunk ticks + 2 branch ticks ("submit-order" -> "notify-declined").
	require.Len(t, ticks, 5)

	// Tick 0: Trigger in gateway calling orders.
	assert.Equal(t, 0, ticks[0].TickIndex)
	assert.Empty(t, ticks[0].BranchID)
	require.Len(t, ticks[0].Steps, 1)
	assert.Equal(t, TraceStepCue{
		StepKey:      "submit-order",
		AreaKey:      "edge",
		ContainerKey: "gateway",
		C4EdgeKey:    "edge-gw-orders",
		ContractRef:  "orders.create_order",
		ValueSummary: `{"sku":"book-1"}`,
		Unbound:      false,
	}, ticks[0].Steps[0])

	// Tick 2: Parallel fan-out lights BOTH orders and refunds simultaneously!
	assert.Equal(t, 2, ticks[2].TickIndex)
	require.Len(t, ticks[2].Steps, 2)
	assert.Equal(t, "orders", ticks[2].Steps[0].ContainerKey)
	assert.Equal(t, `{"status":"confirmed"}`, ticks[2].Steps[0].ValueSummary)
	assert.False(t, ticks[2].Steps[0].Unbound)

	assert.Equal(t, "refunds", ticks[2].Steps[1].ContainerKey)
	assert.Equal(t, "edge-refunds-catalog", ticks[2].Steps[1].C4EdgeKey)
	assert.Equal(t, "catalog.lookup_sku", ticks[2].Steps[1].ContractRef)
	assert.Equal(t, `{"status":"confirmed"}`, ticks[2].Steps[1].ValueSummary)
	assert.False(t, ticks[2].Steps[1].Unbound)

	// Alternate branch ticks walk trunk ancestor -> branch step.
	assert.Equal(t, "card-declined", ticks[3].BranchID)
	assert.Equal(t, 0, ticks[3].TickIndex)
	assert.Equal(t, "submit-order", ticks[3].Steps[0].StepKey)
	assert.Equal(t, "card-declined", ticks[4].BranchID)
	assert.Equal(t, 1, ticks[4].TickIndex)
	assert.Equal(t, "notify-declined", ticks[4].Steps[0].StepKey)
}

func TestCompileTraceTicksFrame1UnboundAndV1SequentialFallback(t *testing.T) {
	v1Flow := TraceFlowSpec{
		Key: "v1-refund",
		Steps: []TraceStepSpec{
			{Key: "request", Kind: "start"},
			{Key: "approve", Kind: "step"},
			{Key: "paid", Kind: "outcome"},
		},
	}
	ticks, err := CompileTraceTicks(v1Flow, CrossLayerBindings{}, nil)
	require.NoError(t, err)
	require.Len(t, ticks, 3)
	for i, wantKey := range []string{"request", "approve", "paid"} {
		assert.Equal(t, i, ticks[i].TickIndex)
		assert.Equal(t, wantKey, ticks[i].Steps[0].StepKey)
		assert.True(t, ticks[i].Steps[0].Unbound, "Story-only step without container marks Unbound=true")
	}
}

func TestVerifyOptionTransitionAndSupersession(t *testing.T) {
	r0 := StructuralSnapshot{
		Containers: map[string]ContainerSnap{
			"orders": {Kind: "service", Fingerprint: "fp-v1"},
		},
		Calls:          map[string]string{},
		Streams:        map[string]bool{},
		Confirmations:  map[string]bool{},
		AreaContainers: map[string]string{"settlements": ""},
	}

	// Decision 1: Add dedicated notifier service and move settlements to notifier.
	opt1 := OptionExpectation{
		OptionLabel: "Add notifier service",
		Deltas: []OptionDeltaSpec{
			{Kind: "adds_container", TargetKey: "notifier", ContainerKind: "service"},
			{Kind: "moves_area", TargetKey: "settlements", SecondaryKey: "notifier"},
			{Kind: "adds_call", TargetKey: "orders", SecondaryKey: "notifier", Transport: "grpc", Operation: "notify"},
		},
	}

	// Case A: Architect implements HTTP instead of promised gRPC -> mismatch caught!
	r1Wrong := StructuralSnapshot{
		Containers: map[string]ContainerSnap{
			"orders":   {Kind: "service", Fingerprint: "fp-v1"},
			"notifier": {Kind: "service", Fingerprint: "fp-n1"},
		},
		Calls: map[string]string{
			CallSnapKey("orders", "notifier", "notify"): "http",
		},
		AreaContainers: map[string]string{"settlements": "notifier"},
	}
	mismatch := VerifyOptionTransition("dec-1", opt1, r0, r1Wrong)
	require.Len(t, mismatch, 1)
	assert.Equal(t, CodeOptionMismatch, mismatch[0].Code)
	assert.Contains(t, mismatch[0].Message, `expected transport "grpc", got "http"`)

	// Case B: Architect implements exact promised gRPC transition -> zero diagnostics!
	r1Right := r1Wrong
	r1Right.Calls = map[string]string{
		CallSnapKey("orders", "notifier", "notify"): "grpc",
	}
	assert.Empty(t, VerifyOptionTransition("dec-1", opt1, r0, r1Right))

	// Case C (S3): Decision 2 later merges notifier back into orders (R1 -> R2).
	// Decision 2 passes on R1 -> R2, and Decision 1 is marked "Superseded by dec-2"
	// instead of blocking Agreement on the final snapshot R2!
	opt2 := OptionExpectation{
		OptionLabel: "Fold notifier back into orders",
		Deltas: []OptionDeltaSpec{
			{Kind: "removes_container", TargetKey: "notifier"},
			{Kind: "removes_call", TargetKey: "orders", SecondaryKey: "notifier", Operation: "notify"},
			{Kind: "moves_area", TargetKey: "settlements", SecondaryKey: "orders"},
			{Kind: "changes_container", TargetKey: "orders"},
		},
	}
	r2 := StructuralSnapshot{
		Containers: map[string]ContainerSnap{
			"orders": {Kind: "service", Fingerprint: "fp-v2"},
		},
		Calls:          map[string]string{},
		AreaContainers: map[string]string{"settlements": "orders"},
	}
	assert.Empty(t, VerifyOptionTransition("dec-2", opt2, r1Right, r2))

	superseded := FindSupersededDecisions([]VerifiedDecisionTransition{
		{DecisionKey: "dec-1", Expectation: opt1, Before: r0, After: r1Right},
		{DecisionKey: "dec-2", Expectation: opt2, Before: r1Right, After: r2},
	}, r2)
	assert.Equal(t, map[string]string{"dec-1": "dec-2"}, superseded)
}
