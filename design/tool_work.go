// This file describes where a design sends a tool's work and which finished
// flows document the actions offered to agents.
package design

import . "goa.design/goa/v3/dsl"

// AgentToolWork names the agent export Goa-AI selected.
var AgentToolWork = Type("AgentToolWork", func() {
	Description("Goa-AI selected this agent's export to handle the action.")
	Attribute("agent_id", String, "Exact compiled identity of the agent that exported the tool.")
	Attribute("name", String, "Name of the exporting agent as declared in the design.")
	Required("agent_id", "name")
})

// MethodToolWork names a declared service method binding.
var MethodToolWork = Type("MethodToolWork", func() {
	Description("The action binds to a Goa service method in this design.")
	Attribute("service_key", String, "Goa service that declares the bound method.")
	Attribute("method", String, "Name of the bound Goa method.")
	Required("service_key", "method")
})

// MCPToolWork names the authored service that offers the action over MCP.
var MCPToolWork = Type("MCPToolWork", func() {
	Description("The action calls an MCP server offered by a Goa service in this design.")
	Attribute("service_key", String, "Goa service offering the action over MCP.")
	Required("service_key")
})

// ExternalToolWork identifies a provider whose implementation belongs outside
// the design being reviewed.
var ExternalToolWork = Type("ExternalToolWork", func() {
	Description("The design names an external MCP server or registry for this action.")
	Attribute("provider", String, "Name of the external server or registry when declared.")
})

// UnspecifiedToolWork records that the declaration gives no work destination.
var UnspecifiedToolWork = Type("UnspecifiedToolWork", func() {
	Description("The design does not say what handles the action.")
})

// StudioToolUsage reports where a finished flow documents the use of one
// action available to an agent. The tool's contract owns its description.
var StudioToolUsage = Type("StudioToolUsage", func() {
	Description("Flows that document an action offered to an inside or outside agent.")
	Attribute("service_key", String, "Service containing the action's contract.", func() { MinLength(1) })
	OneOf("tool", "Exact action referenced by the finished flows.", func() {
		TypeName("StudioToolReference")
		Attribute("agent", String, "Consumer-scoped ID of a tool an inside agent can run.", func() { MinLength(1) })
		Attribute("mcp", String, "Exposure key of an MCP tool offered by this service to outside agents.", func() { MinLength(1) })
	})
	Attribute("flow_keys", ArrayOf(String), "Distinct finished flows that use this action, in flow order. Empty when none uses it.")
	Required("service_key", "tool", "flow_keys")
})
