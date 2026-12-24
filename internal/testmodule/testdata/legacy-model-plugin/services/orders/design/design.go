package design

import (
	ai "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

var _ = Service("orders", func() {
	ai.Agent("order_summary", "Summarizes orders", func() {})

	Method("get_order", func() {
		Result(String)
		HTTP(func() {
			GET("/orders")
			Response(StatusOK)
		})
	})
})
