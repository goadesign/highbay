// Package design is the root Goa design package importing the three service
// designs, Pulse stream/pool contracts, causal Stories, and C4 architecture model.
package design

import (
	_ "github.com/goadesign/highbay/examples/incidents/design/stories"
	_ "github.com/goadesign/highbay/examples/incidents/diagram/model"
	_ "github.com/goadesign/highbay/examples/incidents/services/commander/design"
	_ "github.com/goadesign/highbay/examples/incidents/services/correlator/design"
	_ "github.com/goadesign/highbay/examples/incidents/services/intake/design"
	. "goa.design/goa/v3/dsl"
)

var _ = API("incidents", func() {
	Title("Incident Platform")
	Description("Multi-service live incident response and autonomous mitigation platform.")
})
