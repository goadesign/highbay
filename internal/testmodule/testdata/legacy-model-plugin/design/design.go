package design

import (
	_ "example.com/store/services/orders/design"
	. "goa.design/goa/v3/dsl"
	plugin "goa.design/plugins/v3/model/dsl"
)

var _ = API("store", func() {
	plugin.Model("example.com/store/diagram/architecture", "Store")
})

var _ = Service("orders", func() {
	plugin.ModelContainer("Order API")
})
