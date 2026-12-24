package architecture

import . "goa.design/model/dsl"

var _ = Design("Architecture", func() {
	SoftwareSystem("Store", func() {
		Container("Order API", func() { Key("orders_http") })
		Container("Order Worker", func() { Key("orders_worker") })
	})
	SoftwareSystem("Regional Store", func() {
		Container("Order API", func() { Key("regional_orders") })
	})
})
