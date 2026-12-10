// This file formats bounded user-facing recovery instructions when a coding
// client's local configuration blocks Highbay or Chorus MCP operations.
package controlplane

import "fmt"

type (
	// PolicyRefusalKind identifies which explicit client setting blocked worker startup.
	PolicyRefusalKind string
	// TeamPolicyRefusal is the Team owner's bounded refusal to start non-Yolo
	// agents when an explicit setting in a coding client's configuration
	// blocks required Highbay/Chorus MCP operations or folder trust. It omits raw
	// filesystem paths so the owner sees the exact setting and retry step.
	TeamPolicyRefusal struct {
		// Kind selects the bounded recovery message template.
		Kind PolicyRefusalKind
		// Client names the coding-agent client such as "codex" or "claude".
		Client string
		// Server names the blocked MCP server ("highbay" or "chorus") when applicable.
		Server string
		// List names the blocking permission or filter list ("deny", "ask", "excludeTools", "includeTools").
		List string
		// Detail holds a bounded setting or rule value such as "prompt" or "Mcp(*:get_builder_assignment)".
		Detail string
	}
)

const (
	// PolicyCodexServerDisabled reports `[mcp_servers.<srv>] enabled = false` in Codex config.toml.
	PolicyCodexServerDisabled PolicyRefusalKind = "codex_server_disabled"
	// PolicyCodexServerApproval reports a non-`approve` `default_tools_approval_mode` in Codex config.toml.
	PolicyCodexServerApproval PolicyRefusalKind = "codex_server_approval"
	// PolicyCodexProjectUntrusted reports a non-`trusted` `trust_level` in Codex config.toml.
	PolicyCodexProjectUntrusted PolicyRefusalKind = "codex_project_untrusted"
	// PolicyClaudePermission reports a blocking rule in Claude `settings.json` `permissions.deny` or `ask`.
	PolicyClaudePermission PolicyRefusalKind = "claude_permission"
	// PolicyCursorPermission reports a blocking rule in Cursor `cli-config.json` `permissions.deny` or `ask`.
	PolicyCursorPermission PolicyRefusalKind = "cursor_permission"
	// PolicyConfigUnusable reports a malformed, unreadable, or worktree-aliased client configuration file.
	PolicyConfigUnusable PolicyRefusalKind = "config_unusable"
)

// Error returns the bounded policy refusal text for internal callers and tests.
func (e *TeamPolicyRefusal) Error() string {
	return e.Step("then start the build workers again.")
}

// Step formats the bounded recovery instruction naming the client configuration
// file, exact setting to update, and caller-supplied retry action. Every result
// fits within the policy message's 512-character limit.
func (e *TeamPolicyRefusal) Step(retry string) string {
	server := boundedPolicyText(e.Server, 16)
	list := boundedPolicyText(e.List, 16)
	detail := boundedPolicyText(e.Detail, 48)
	var step string
	switch e.Kind {
	case PolicyCodexServerDisabled:
		step = fmt.Sprintf(
			"Codex disables MCP server %q in config.toml ([mcp_servers.%s] enabled = false). Set enabled = true on [mcp_servers.%s] in your Codex config.toml, %s",
			server, server, server, retry,
		)
	case PolicyCodexServerApproval:
		step = fmt.Sprintf(
			"Codex requires interactive approval for MCP server %q in config.toml ([mcp_servers.%s] default_tools_approval_mode = %q). Set default_tools_approval_mode = \"approve\" on [mcp_servers.%s] in your Codex config.toml, %s",
			server, server, detail, server, retry,
		)
	case PolicyCodexProjectUntrusted:
		step = fmt.Sprintf(
			"Codex marks this project folder (or an ancestor folder) as %q in config.toml. Set trust_level = \"trusted\" for it in your Codex config.toml, %s",
			detail, retry,
		)
	case PolicyClaudePermission:
		step = fmt.Sprintf(
			"Claude Code blocks required %s MCP tools via permissions.%s (%q) in settings.json. Remove or narrow that entry in permissions.%s in your Claude settings.json, %s",
			server, list, detail, list, retry,
		)
	case PolicyCursorPermission:
		step = fmt.Sprintf(
			"Cursor blocks required %s MCP tools via permissions.%s (%q) in cli-config.json. Remove or narrow that entry in permissions.%s in ~/.cursor/cli-config.json, %s",
			server, list, detail, list, retry,
		)
	case PolicyConfigUnusable:
		clientName := policyClientDisplayName(e.Client)
		switch {
		case clientName != "" && detail != "":
			step = fmt.Sprintf(
				"%s configuration file %s could not be read or safely used. Fix its syntax, permissions, or path/symlink outside .highbay-build and .highbay-tests, %s",
				clientName, detail, retry,
			)
		case clientName != "":
			step = fmt.Sprintf(
				"%s configuration could not be read or safely used. Fix its syntax, permissions, or path/symlink outside .highbay-build and .highbay-tests, %s",
				clientName, retry,
			)
		default:
			step = "A coding-agent configuration file could not be read or safely used. Fix its syntax, permissions, or path/symlink outside .highbay-build and .highbay-tests, " + retry
		}
	default:
		step = "A coding-agent permission setting prevented starting the workers; update that client setting, " + retry
	}
	return boundedPolicyText(step, 512)
}

// policyClientDisplayName maps a client key to its user-facing product name.
func policyClientDisplayName(client string) string {
	switch client {
	case "claude":
		return "Claude Code"
	case "codex":
		return "Codex"
	case "cursor":
		return "Cursor"
	default:
		return ""
	}
}

// boundedPolicyText clamps s to at most maxRunes Unicode code points.
func boundedPolicyText(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}
