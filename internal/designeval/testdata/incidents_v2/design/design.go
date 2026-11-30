// Package design is the root Goa design package importing the three service
// designs, Pulse stream/pool contracts, causal Stories, and C4 architecture model.
package design

import (
	_ "example.com/incidents/design/stories"
	_ "example.com/incidents/diagram/model"
	_ "example.com/incidents/services/commander/design"
	_ "example.com/incidents/services/correlator/design"
	_ "example.com/incidents/services/intake/design"
	. "goa.design/goa/v3/dsl"
)

var _ = API("incidents", func() {
	Title("Incident Platform")
	Description("Multi-service live incident response and autonomous mitigation platform.")
})
