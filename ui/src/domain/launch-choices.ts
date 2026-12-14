// Launch choices stay separate from each managed terminal's observed options.
import type { InstalledAgentOption, RoleAgentChoice, TeamRoleState } from "../types";
import type { ConfigurableAgentRole } from "./roles";

// AgentChoices holds an optional launch preference for each eligible role.
export type AgentChoices = Partial<Record<ConfigurableAgentRole, RoleAgentChoice>>;

// CLIENT_NAMES maps every supported coding-agent client key to its product name.
export const CLIENT_NAMES: Readonly<Record<RoleAgentChoice["client"], string>> = {
  claude: "Claude Code",
  codex: "Codex",
  antigravity: "Antigravity",
  cursor: "Cursor",
  opencode: "OpenCode",
};

const KNOWN_CLIENTS: readonly RoleAgentChoice["client"][] = [
  "claude", "codex", "antigravity", "cursor", "opencode",
];

// ROLE_DUTIES describes each role's responsibility in the Models view.
export const ROLE_DUTIES: Readonly<Record<ConfigurableAgentRole, string>> = {
  guide: "Designs flows and architecture",
  skeptic: "Reviews proposals for gaps",
  builder: "Implement services",
  test_writer: "Writes verification tests from flows",
};

// installedClient matches the executable that the server returned for this choice.
export function installedClient(
  agents: readonly InstalledAgentOption[], choice: RoleAgentChoice | undefined,
) {
  return agents.find((agent) => agent.client === choice?.client && agent.program === choice.program);
}

// describeClientAndModel formats "Client · Model" without effort for compact pickers and summaries.
export function describeClientAndModel(
  choice: Pick<RoleAgentChoice, "client" | "model">,
  agents: readonly InstalledAgentOption[],
): string {
  const client = agents.find((agent) => agent.client === choice.client);
  const model = client?.models.find((entry) => entry.id === choice.model);
  return `${client?.title ?? CLIENT_NAMES[choice.client]} · ${model?.display_name ?? choice.model ?? "Default model"}`;
}

// describeChoice shows the known client, model label, and effort for a launch.
export function describeChoice(
  choice: Pick<RoleAgentChoice, "client" | "model" | "thinking">,
  agents: readonly InstalledAgentOption[],
): string {
  return [
    describeClientAndModel(choice, agents),
    choice.thinking === undefined ? null : effortLabel(choice.thinking),
  ].filter(Boolean).join(" · ");
}

// effortLabel displays the labels reported by clients using common wording.
export function effortLabel(effort: string): string {
  return effort === "xhigh" ? "Extra high" : effort.charAt(0).toUpperCase() + effort.slice(1);
}

// choicesEqual checks whether a running terminal's launch configuration matches a saved choice.
export function choicesEqual(
  left: (Pick<RoleAgentChoice, "client" | "model" | "thinking"> & { program?: string }) | undefined,
  right: (Pick<RoleAgentChoice, "client" | "model" | "thinking"> & { program?: string }) | undefined,
): boolean {
  if (left === undefined || right === undefined) return left === right;
  return left.client === right.client &&
    (left.program === undefined || right.program === undefined || left.program === right.program) &&
    (left.model ?? undefined) === (right.model ?? undefined) &&
    (left.thinking ?? undefined) === (right.thinking ?? undefined);
}

// uninstalledClientTitles lists supported coding agents missing from the current host.
export function uninstalledClientTitles(agents: readonly InstalledAgentOption[]): string[] {
  const installed = new Set(agents.map((agent) => agent.client));
  return KNOWN_CLIENTS.filter((client) => !installed.has(client)).map((client) => CLIENT_NAMES[client]);
}

// choicesForLaunch applies the user's permission decision to the eligible clients.
export function choicesForLaunch(
  roles: readonly ConfigurableAgentRole[], choices: AgentChoices, agents: readonly InstalledAgentOption[], skip: boolean,
): AgentChoices {
  const launch: AgentChoices = {};
  for (const role of roles) {
    const choice = choices[role];
    const agent = installedClient(agents, choice);
    if (choice !== undefined && agent !== undefined) {
      // An unknown capability needs a server check when the user already
      // chose it. Turning permission prompts back on clears that choice.
      const canSkip = agent.launch_options_status === "unavailable" ? choice.yolo : agent.yolo_supported;
      launch[role] = { ...choice, yolo: skip && canSkip };
    }
  }
  return launch;
}

// agentIsRunning treats a live managed or attached session as already started.
export function agentIsRunning(role: TeamRoleState | undefined): boolean {
  return role?.availability === "running" || role?.availability === "connected";
}
