// Launch choices stay separate from each managed terminal's observed options.
import type {
  AgentExecutable, InstalledAgentExecutable, InstalledAgentOption, RoleAgentChoice, RoleAgentModel, SavedAgentChoice,
  TeamRoleState,
} from "../types";
import type { ConfigurableAgentRole } from "./roles";

// AgentModels holds an optional executable, model and effort for each
// eligible role. A model choice carries no permission: the server keeps the
// role's saved permission and resolves it for the next launch.
export type AgentModels = Partial<Record<ConfigurableAgentRole, RoleAgentModel>>;

// ModelAction identifies the control that submitted a launch or preference change.
export type ModelAction =
  | { kind: "start"; role: ConfigurableAgentRole; serviceKey: string | undefined; deliveryMessageKey?: string }
  | { kind: "model"; role: ConfigurableAgentRole; source: "auto" | "explicit" }
  | { kind: "permissions"; role: ConfigurableAgentRole }
  | { kind: "builder-limit" };

// ModelActionFailure keeps the server's refusal with the control that can retry it.
export interface ModelActionFailure {
  target: ModelAction;
  message: string;
}

// AgentRestartFailure ties a refused restart to the terminal and its initiating view.
export interface AgentRestartFailure {
  handle: string;
  role: ConfigurableAgentRole;
  serviceKey: string | undefined;
  source: "models" | "workspace";
  message: string;
}

// UnconfirmedAgentLaunch identifies the role and service whose reply was lost.
// For a restart, only the terminals the person confirmed may be replaced.
export type UnconfirmedAgentLaunch = {
  role: ConfigurableAgentRole;
  serviceKey: string | undefined;
} & ({ kind: "start" } | { kind: "restart"; previousTerminalIDs: readonly string[] });

// unconfirmedLaunchMessage explains the outcome the browser could not read.
export function unconfirmedLaunchMessage(launch: UnconfirmedAgentLaunch, name: string): string {
  return launch.kind === "restart"
    ? `Highbay didn’t get a reply. ${name} may already have restarted. Pressing Restart again won’t stop a new session.`
    : `Highbay didn’t get a reply. ${name} may already have started.`;
}

// matchesStart keeps launch feedback with the same role, service, and message
// when the person used Start beside a sent message.
export function matchesStart(
  action: ModelAction | null, role: TeamRoleState["role"], serviceKey: string | undefined,
  deliveryMessageKey?: string,
): boolean {
  return action?.kind === "start" && action.role === role && action.serviceKey === serviceKey &&
    action.deliveryMessageKey === deliveryMessageKey;
}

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
export function installedClient<Agent extends InstalledAgentExecutable>(
  agents: readonly Agent[], choice: RoleAgentModel | undefined,
) {
  return agents.find((agent) => agent.client === choice?.client && agent.program === choice.program);
}

// shownAgentModel is the executable, model and effort a role row shows: the
// saved choice, even when its executable is no longer installed, or else the
// server's suggestion for the role.
export function shownAgentModel(
  saved: SavedAgentChoice | undefined, suggested: RoleAgentChoice | undefined,
): RoleAgentModel | undefined {
  const choice = saved ?? suggested;
  if (choice === undefined) return undefined;
  const { client, program, model, thinking } = choice;
  return { client, program, model, thinking };
}

// skipsPermissionPrompts says whether the shown executable's next managed
// start skips permission prompts. A saved explicit setting decides: checks_on
// keeps prompts whatever the executable, and unattended skips them only for
// the executable it names, even when a suggestion for another one says
// otherwise. Without one, the server's suggestion for that executable decides.
export function skipsPermissionPrompts(
  saved: SavedAgentChoice | undefined, suggested: RoleAgentChoice | undefined, shown: RoleAgentModel,
): boolean {
  const permission = saved?.permission;
  if (permission?.type === "checks_on") return false;
  if (permission?.type === "unattended") return sameExecutable(permission.value, shown);
  return suggested !== undefined && sameExecutable(suggested, shown) && suggested.yolo;
}

// keepsPromptsAnyway says that a client Highbay checked reports no mode
// that skips permission prompts, so its next start keeps them whatever the
// saved setting says. A client whose options are unknown is not refused here.
export function keepsPromptsAnyway(agent: InstalledAgentOption | undefined): boolean {
  return agent?.launch_options_status === "reported" && !agent.yolo_supported;
}

// sameExecutable compares the exact executable two choices name.
export function sameExecutable(left: AgentExecutable, right: AgentExecutable): boolean {
  return left.client === right.client && left.program === right.program;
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

// agentIsRunning treats a live managed or attached session as already started.
export function agentIsRunning(role: TeamRoleState | undefined): boolean {
  return role?.availability === "running" || role?.availability === "connected";
}

// agentStartResolved reports that a role is already live or starting, so an
// earlier Start refusal for that exact role and service no longer applies.
export function agentStartResolved(role: TeamRoleState | undefined): boolean {
  return agentIsRunning(role) || role?.agent_state.type === "starting";
}
