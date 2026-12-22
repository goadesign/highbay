// This file defines explicit client choices and installed-client capabilities.
package design

import . "goa.design/goa/v3/dsl"

// RoleAgentModel selects the executable, model, and effort for one role.
var RoleAgentModel = Type("RoleAgentModel", func() {
	Description("Installed coding-agent executable and optional model and reasoning effort. This choice leaves the role's permission preference to Models.")
	Attribute("client", String, "Installed coding-agent client family.", func() {
		Enum("claude", "codex", "antigravity", "cursor", "opencode")
	})
	Attribute("program", String, "Installed executable selected from list_team_agent_options.", func() { MinLength(1) })
	Attribute("model", String, "Optional client-supported model.")
	Attribute("thinking", String, "Optional client-supported reasoning effort.")
	Required("client", "program")
})

// RoleAgentChoice is a complete launch selection for one project role.
var RoleAgentChoice = Type("RoleAgentChoice", func() {
	Description("Selected coding-agent CLI executable, optional model and effort, and resolved unattended permission mode for one project role.")
	Extend(RoleAgentModel)
	Attribute("yolo", Boolean, "Whether this client's advertised unattended permission mode is on. In a suggested choice it is what the next managed start applies; a launch request saves it as the role's permission, unattended for this executable or checks_on.")
	Required("yolo")
})

// SavedAgentChoice is the project's saved model and permission preference for one role.
var SavedAgentChoice = Type("SavedAgentChoice", func() {
	Description("Saved executable, optional model and effort, and the permission preference Highbay applies when it starts this role's agents. project.json stores the same shape.")
	Extend(RoleAgentModel)
	OneOf("permission", "The role's permission preference. A model edit keeps it; a permission edit in Models replaces it.", func() {
		TypeName("RolePermission")
		Attribute("project_default", ProjectDefaultPermission)
		Attribute("checks_on", PermissionPrompts)
		Attribute("unattended", AgentExecutable)
	})
	Required("permission")
})

// ProjectDefaultPermission is the permission of a role the person has not set.
var ProjectDefaultPermission = Type("ProjectDefaultPermission", func() {
	Description("The person has not set this role's permission. Highbay starts its agents unattended when the executable supports it, except after a session of this role that kept permission prompts or that the person attached.")
})

// PermissionPrompts is the person's choice to keep a client's own permission prompts.
var PermissionPrompts = Type("PermissionPrompts", func() {
	Description("The person kept permission prompts on: Highbay starts this role's agents with the client's own permission settings, whatever executable the role uses.")
})

// AgentExecutable names one installed coding-agent executable.
var AgentExecutable = Type("AgentExecutable", func() {
	Description("One coding-agent executable, named by its client family and exact program path. As a permission, only this executable starts unattended; another executable the role switches to starts with permission prompts.")
	Attribute("client", String, "Coding-agent client family.", func() {
		Enum("claude", "codex", "antigravity", "cursor", "opencode")
	})
	Attribute("program", String, "Exact installed executable.", func() { MinLength(1) })
	Required("client", "program")
})

// InstalledAgentModel names one model a client's catalog offers to the picker.
var InstalledAgentModel = Type("InstalledAgentModel", func() {
	Description("A model advertised by an installed coding agent. The catalog is not an account entitlement check.")
	Attribute("id", String, "Exact model ID or alias the client accepts at launch.", func() { MinLength(1) })
	Attribute("display_name", String, "Client's model name, or its model ID when the client lists IDs only.", func() { MinLength(1) })
	Attribute("resolved_model", String, "Underlying model ID the client reports for an alias.", func() { MinLength(1) })
	Attribute("efforts", ArrayOf(String), "Reasoning effort choices reported for this model. Empty when no choices are known.")
	Attribute("default_effort", String, "Default reasoning effort reported by the client for this model.", func() { MinLength(1) })
	Required("id", "display_name", "efforts")
})

// InstalledAgentExecutable identifies a supported client found on the project's PATH.
var InstalledAgentExecutable = Type("InstalledAgentExecutable", func() {
	Description("A coding-agent executable available on the project server's PATH. Presence alone does not establish model access, sign-in, or supported launch switches.")
	installedAgentIdentity()
	Required("client", "program", "title")
})

// InstalledAgentOption describes one discovered local executable and its choices.
var InstalledAgentOption = Type("InstalledAgentOption", func() {
	Description("Installed coding-agent executable, supported launch switches, and separately observed model catalog and sign-in state.")
	installedAgentIdentity()
	Attribute("models", ArrayOf(InstalledAgentModel), "Model suggestions from the client or Claude Code's built-in alias fallback.")
	Attribute("default_efforts", ArrayOf(String), "Reasoning effort choices when the launch request omits its model. Empty when no choices are known.")
	Attribute("catalog_status", String, "Whether the client returned a catalog, Claude Code uses its built-in aliases, or a catalog is unavailable.", func() {
		Enum("reported", "fallback", "unavailable")
	})
	Attribute("sign_in_status", String, "Authentication reported by the client separately from the model list. Unknown when the client does not report it.", func() {
		Enum("signed_in", "signed_out", "unknown")
	})
	Attribute("login_command", String, "The installed client's login command for the user to run in their terminal.", func() { MinLength(1) })
	Attribute("launch_options_status", String, "Whether Highbay could read this executable's launch switches. An executable remains installed when its switches could not be read.", func() {
		Enum("reported", "unavailable")
	})
	Attribute("model_supported", Boolean, "Whether a model can be selected.")
	Attribute("thinking_supported", Boolean, "Whether the client accepts a reasoning effort switch at launch.")
	Attribute("yolo_supported", Boolean, "Whether an unattended permission mode is supported.")
	Attribute("yolo_effect", String, "What this client's unattended permission mode permits.")
	Required("client", "program", "title", "models", "default_efforts", "catalog_status", "sign_in_status", "launch_options_status", "model_supported", "thinking_supported", "yolo_supported")
})

// installedAgentIdentity defines the same executable identity in presence and picker results.
func installedAgentIdentity() {
	Attribute("client", String, "Coding-agent client family.", func() {
		Enum("claude", "codex", "antigravity", "cursor", "opencode")
	})
	Attribute("program", String, "Resolved installed executable.")
	Attribute("title", String, "Human-readable client name.")
}

// roleAgentChoices constrains map keys at the transport boundary.
func roleAgentChoices() {
	Key(func() { Enum("guide", "skeptic", "builder", "test_writer") })
}
