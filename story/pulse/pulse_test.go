package pulse_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goadsl "goa.design/goa/v3/dsl"
	"goa.design/goa/v3/eval"
	goaexpr "goa.design/goa/v3/expr"

	. "github.com/goadesign/highbay/story/pulse"
)

func TestPulseStreamsAndPoolsCoexistWithGoaDSL(t *testing.T) {
	root := runPulseWithGoa(t, func() {
		orderPlaced := goadsl.Type("OrderPlaced", func() {
			goadsl.Description("Published when checkout succeeds.")
			goadsl.Attribute("order_id", goadsl.String, "Order identifier")
			goadsl.Required("order_id")
		})
		refundJob := goadsl.Type("RefundJobPayload", func() {
			goadsl.Description("Queued refund instruction.")
			goadsl.Attribute("order_id", goadsl.String, "Order identifier")
			goadsl.Attribute("amount_cents", goadsl.Int64, "Amount in cents")
			goadsl.Required("order_id", "amount_cents")
		})

		Stream("order_events", func() {
			goadsl.Description("Domain events emitted by order lifecycle transitions.")
			Event("order.placed", orderPlaced, func() {
				goadsl.Description("Order confirmed by checkout.")
			})
			Event("order.cancelled", "OrderCancelledDraft")
			Unbounded()
		})

		Stream("audit_log", func() {
			Event("audit.recorded", "AuditEntry")
			MaxLen(5000)
		})

		Pool("refund_jobs", func() {
			goadsl.Description("Consistent-hash worker pool for idempotent refunds.")
			Job("issue_refund", refundJob, func() {
				goadsl.Description("Executes payment refund.")
			})
			MaxQueuedJobs(1000)
			AckGracePeriod("30s")
		})
	})

	require.Len(t, root.Streams, 2)
	orders := root.Streams[0]
	assert.Equal(t, "order_events", orders.Key)
	assert.Equal(t, "Domain events emitted by order lifecycle transitions.", orders.Description)
	assert.Equal(t, RetentionUnbounded, orders.Retention)
	require.Len(t, orders.Events, 2)
	assert.Equal(t, "order.placed", orders.Events[0].Topic)
	assert.Equal(t, "OrderPlaced", orders.Events[0].PayloadTypeName)
	assert.NotNil(t, orders.Events[0].PayloadType)
	assert.Equal(t, "Order confirmed by checkout.", orders.Events[0].Description)
	assert.Equal(t, "order.cancelled", orders.Events[1].Topic)
	assert.Equal(t, "OrderCancelledDraft", orders.Events[1].PayloadTypeName)
	assert.Nil(t, orders.Events[1].PayloadType)

	audit := root.Streams[1]
	assert.Equal(t, RetentionMaxLen, audit.Retention)
	assert.Equal(t, 5000, audit.MaxLen)

	require.Len(t, root.Pools, 1)
	pool := root.Pools[0]
	assert.Equal(t, "refund_jobs", pool.Key)
	assert.Equal(t, 1000, pool.MaxQueuedJobs)
	assert.Equal(t, "30s", pool.AckGracePeriod)
	require.Len(t, pool.Jobs, 1)
	assert.Equal(t, "issue_refund", pool.Jobs[0].Key)
	assert.Equal(t, "RefundJobPayload", pool.Jobs[0].PayloadTypeName)
	assert.NotNil(t, pool.Jobs[0].PayloadType)
	assert.Equal(t, "Executes payment refund.", pool.Jobs[0].Description)
}

func TestPulseDefaultRetentionAndValidationErrors(t *testing.T) {
	root := runPulseStandalone(t, func() {
		Stream("default_stream", func() {
			Event("item.created", "ItemCreated")
		})
	})
	require.Len(t, root.Streams, 1)
	assert.Equal(t, RetentionUnbounded, root.Streams[0].Retention)

	tests := []struct {
		name string
		dsl  func()
		want string
	}{
		{
			name: "duplicate stream key",
			dsl: func() {
				Stream("dup", func() { Event("a.b", "T") })
				Stream("dup", func() { Event("c.d", "T") })
			},
			want: `duplicate key "dup"`,
		},
		{
			name: "duplicate event topic",
			dsl: func() {
				Stream("orders", func() {
					Event("order.placed", "T")
					Event("order.placed", "T")
				})
			},
			want: `duplicate key "order.placed"`,
		},
		{
			name: "conflicting retention calls",
			dsl: func() {
				Stream("orders", func() {
					Event("order.placed", "T")
					Unbounded()
					MaxLen(10)
				})
			},
			want: "cannot set retention policy more than once",
		},
		{
			name: "non-positive MaxLen",
			dsl: func() {
				Stream("orders", func() {
					Event("order.placed", "T")
					MaxLen(0)
				})
			},
			want: "must be >= 1",
		},
		{
			name: "invalid AckGracePeriod",
			dsl: func() {
				Pool("jobs", func() {
					Job("work", "Payload")
					AckGracePeriod("not-a-duration")
				})
			},
			want: "invalid AckGracePeriod",
		},
		{
			name: "non-positive AckGracePeriod",
			dsl: func() {
				Pool("jobs", func() {
					Job("work", "Payload")
					AckGracePeriod("0s")
				})
			},
			want: "invalid AckGracePeriod",
		},
		{
			name: "invalid payload type kind",
			dsl: func() {
				Stream("orders", func() {
					Event("order.placed", 12345)
				})
			},
			want: "expected a Goa UserType or non-empty type name string",
		},
		{
			name: "misplaced Event at top level",
			dsl: func() {
				Event("order.placed", "OrderPlaced")
			},
			want: "invalid use of Event",
		},
		{
			name: "misplaced Job in Stream",
			dsl: func() {
				Stream("orders", func() {
					Job("work", "Payload")
				})
			},
			want: "invalid use of Job",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := evalPulseStandalone(t, tc.dsl)
			require.Error(t, err)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

func runPulseWithGoa(t *testing.T, dsl func()) *RootExpr {
	t.Helper()
	goaexpr.ResetDSL(t)
	require.NoError(t, Reset())
	require.True(t, eval.Execute(dsl, nil), eval.Context.Error())
	require.NoError(t, eval.RunDSL())
	return Root
}

func runPulseStandalone(t *testing.T, dsl func()) *RootExpr {
	t.Helper()
	require.NoError(t, evalPulseStandalone(t, dsl))
	return Root
}

func evalPulseStandalone(t *testing.T, dsl func()) error {
	t.Helper()
	eval.Reset()
	require.NoError(t, Reset())
	if !eval.Execute(dsl, nil) {
		return eval.Context.Errors
	}
	return eval.RunDSL()
}
