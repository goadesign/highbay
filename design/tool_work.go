// This file defines tool contracts, their work destinations, and the finished
// flows documenting where agents use them.
package design

import . "goa.design/goa/v3/dsl"

// ToolContract reports the evaluated tool schema, server-data injections,
// confirmation gate, and bounded-result contract for one tool.
var ToolContract = Type("ToolContract", func() {
	Description("Evaluated Goa-AI tool contract summary surfaced at Checkpoint 2.")
	Attribute("id", String, "Consumer agent ID followed by the compiler's tool ID (<agent_id>/<tool_id>).")
	Attribute("toolset", String, "Compiler-selected toolset registration route.")
	Attribute("name", String, "Tool name.")
	Attribute("description", String, "Tool description.")
	Attribute("args_schema", String, "Generated provider model input before consumer binding.")
	Attribute("text_only_args_schema", String, "Generated provider text-only input, when supported.")
	Attribute("input_binding", ToolInputBinding, "Compiled consumer input choices, when binding is declared.")
	Attribute("return_schema", String, "Generated model-visible result schema; empty when the tool declares no result.")
	Attribute("injected_fields", ArrayOf(String), "Compiler-listed runtime or provider fields omitted from the provider model input.")
	Attribute("requires_ui", Boolean, "True when the tool requires a UI-capable runtime.")
	Attribute("requires_confirmation", Boolean, "True when the tool declares a design-time Confirmation gate. This is a declaration: it does not show that the application delivers the approval request or continues after the answer.")
	Attribute("bounded_result", Boolean, "True when the tool declares a BoundedResult cursor/truncation contract.")
	OneOf("work", "Where the compiled tool declaration sends its work. This describes the design, without inferring runtime behavior.", func() {
		TypeName("ToolWork")
		Attribute("agent", AgentToolWork, "A selected agent export handles the tool.")
		Attribute("method", MethodToolWork, "The tool binds to a Goa service method.")
		Attribute("mcp", MCPToolWork, "The tool calls an MCP server in this design.")
		Attribute("outside_design", ExternalToolWork, "An external MCP server or registry handles the tool.")
		Attribute("unspecified", UnspecifiedToolWork, "The design does not name who handles the tool.")
	})
	Required(
		"id",
		"toolset",
		"name",
		"description",
		"args_schema",
		"return_schema",
		"injected_fields",
		"requires_confirmation",
		"requires_ui",
		"bounded_result",
		"work",
	)
})

// AgentToolWork names the agent export Goa-AI selected.
var AgentToolWork = Type("AgentToolWork", func() {
	Description("Goa-AI selected this agent's export to handle the action.")
	Attribute("agent_id", String, "Exact compiled identity of the agent that exported the tool.", func() { MinLength(1) })
	Attribute("name", String, "Name of the exporting agent as declared in the design.", func() { MinLength(1) })
	Required("agent_id", "name")
})

// MethodToolWork names a declared service method binding.
var MethodToolWork = Type("MethodToolWork", func() {
	Description("The action binds to a Goa service method in this design.")
	Attribute("service_key", String, "Goa service that declares the bound method.", func() { MinLength(1) })
	Attribute("method", String, "Name of the bound Goa method.", func() { MinLength(1) })
	Required("service_key", "method")
})

// MCPToolWork names the authored service that offers the action over MCP.
var MCPToolWork = Type("MCPToolWork", func() {
	Description("The action calls an MCP server offered by a Goa service in this design.")
	Attribute("service_key", String, "Goa service offering the action over MCP.", func() { MinLength(1) })
	Required("service_key")
})

// ExternalToolWork identifies a provider whose implementation belongs outside
// the design being reviewed.
var ExternalToolWork = Type("ExternalToolWork", func() {
	Description("The design names an external MCP server or registry for this action.")
	Attribute("provider", String, "Name of the external server or registry when declared.", func() { MinLength(1) })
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
