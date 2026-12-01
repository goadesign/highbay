// Package design declares typed loopback test servers for external systems
// referenced as External() in diagram/model/model.go.
package design

import . "goa.design/goa/v3/dsl"

// DeployControllerService types the scenario-local HTTP fake for the external
// production Deploy Controller ("deploy_controller" in diagram/model/model.go).
var DeployControllerService = Service("deploy_controller", func() {
	Description("Scenario-local loopback HTTP server recording confirmed canary rollbacks.")

	Method("execute_rollback", func() {
		Description("Record and execute a confirmed canary rollback.")
		Payload(func() {
			Attribute("incident_id", String, "Incident identifier.", func() { MinLength(1) })
			Attribute("responder_id", String, "Responder identity who confirmed the rollback.", func() { MinLength(1) })
			Attribute("suspect_release", String, "Canary release tag to roll back.", func() { MinLength(1) })
			Required("incident_id", "responder_id", "suspect_release")
		})
		Result(func() {
			Attribute("incident_id", String, "Rolled-back incident identifier.", func() { MinLength(1) })
			Attribute("status", String, "Resulting deployment status.", func() { Enum("rolled_back") })
			Attribute("release", String, "Release rolled back.", func() { MinLength(1) })
			Required("incident_id", "status", "release")
		})
		HTTP(func() {
			POST("/rollbacks")
			Response(StatusOK)
		})
	})
})
