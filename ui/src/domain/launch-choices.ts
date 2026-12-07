// Launch choices stay separate from each managed terminal's observed options.
import type { InstalledAgentOption, RoleAgentChoice, TeamRoleState } from "../types";
import type { AgentRole } from "./roles";

// AgentChoices holds an optional launch preference for each eligible role.
export type AgentChoices = Partial<Record<AgentRole, RoleAgentChoice>>;

// installedClient matches the executable that the server returned for this choice.
export function installedClient(
  agents: readonly InstalledAgentOption[], choice: RoleAgentChoice | undefined,
) {
  return agents.find((agent) => agent.client === choice?.client && agent.program === choice.program);
}

// describeChoice shows the known client, model label, and effort for a launch.
export function describeChoice(
  choice: Pick<RoleAgentChoice, "client" | "model" | "thinking">,
  agents: readonly InstalledAgentOption[],
): string {
  const client = agents.find((agent) => agent.client === choice.client);
  const clientNames: Record<RoleAgentChoice["client"], string> = {
    claude: "Claude Code",
    codex: "Codex",
    antigravity: "Antigravity",
    cursor: "Cursor",
    opencode: "OpenCode",
  };
  const model = client?.models.find((entry) => entry.id === choice.model);
  return [client?.title ?? clientNames[choice.client],
    model?.display_name ?? choice.model ?? "Default model",
    choice.thinking === undefined ? null : effortLabel(choice.thinking)].filter(Boolean).join(" · ");
}

// effortLabel displays the labels reported by clients using common wording.
export function effortLabel(effort: string) {
  return effort === "xhigh" ? "Extra high" : effort.charAt(0).toUpperCase() + effort.slice(1);
}

// choicesForLaunch applies the user's permission decision to the eligible clients.
export function choicesForLaunch(
  roles: readonly AgentRole[], choices: AgentChoices, agents: readonly InstalledAgentOption[], skip: boolean,
): AgentChoices {
  const launch: AgentChoices = {};
  for (const role of roles) {
    const choice = choices[role];
    const agent = installedClient(agents, choice);
    if (choice !== undefined && agent !== undefined) {
      launch[role] = { ...choice, yolo: skip && agent.yolo_supported };
    }
  }
  return launch;
}

// agentIsRunning treats a live managed or attached session as already started.
export function agentIsRunning(role: TeamRoleState | undefined): boolean {
  return role?.state === "starting" || role?.state === "working" ||
    role?.state === "waiting" || role?.state === "needs_you";
}
