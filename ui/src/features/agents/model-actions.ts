// Agent model actions for the Agents room: read the installed agents and
// model options the pickers offer, and save a model choice or permissions,
// start a role or set the parallel Builder limit, one pending action at a
// time. The Agents controller owns the state; these actions update its
// model fields and render through its host.
import {
  agentStartResolved, matchesStart,
  type AgentModels, type AgentRestartFailure, type ModelAction, type ModelActionFailure, type UnconfirmedAgentLaunch,
} from "../../domain/launch-choices";
import {
  canStartRoleSession, isConfigurableAgentRole, type ConfigurableAgentRole,
} from "../../domain/roles";
import type {
  ListTeamAgentOptionsResponseBody, ListTeamInstalledAgentsResponseBody, Operations, RoleAgentModel, TeamRoleState,
} from "../../types";
import type { WorkspaceRequest } from "../../workspace-route";
import { replyUnconfirmed } from "../../transport";

// PendingRestart is a Restart press waiting for the person's answer before
// anything is saved or ended: the role to restart and the model choice the
// press carried, when the Models view offered one.
export interface PendingRestart {
  role: TeamRoleState;
  terminalIDs: readonly string[];
  choice?: RoleAgentModel;
}

// ModelActionState is the part of the Agents controller's state these actions read and update.
interface ModelActionState {
  installedChoices: ListTeamInstalledAgentsResponseBody | null;
  checkingInstalledChoices: boolean;
  installedChoicesError: string | null;
  optionsChecked: boolean;
  options: ListTeamAgentOptionsResponseBody | null;
  refreshingOptions: boolean;
  optionsError: string | null;
  modelDraft: AgentModels;
  pendingModelAction: ModelAction | null;
  modelActionFailure: ModelActionFailure | null;
  modelsOpen: boolean;
  restartRole: boolean;
  restartingHandle: string | null;
  restartFailure: AgentRestartFailure | null;
  restartModelKept: TeamRoleState["handle"] | null;
  pendingRestart: PendingRestart | null;
  terminalRevisions: Map<string, number>;
  unconfirmedLaunches: UnconfirmedAgentLaunch[];
}

// ModelActionHost is the workspace page's part of the Agents controller host.
interface ModelActionHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  isSessionActive: () => boolean;
}

// createModelActions returns the picker reads and agent changes the Agents controller exposes.
export function createModelActions(state: ModelActionState, host: ModelActionHost) {
  // Read the executable choices used to enable Work and Agreement actions.
  async function refreshInstalledChoices() {
    if (state.checkingInstalledChoices || !host.isSessionActive()) return;
    state.checkingInstalledChoices = true;
    state.installedChoicesError = null;
    host.render();
    const result = await host.request("list_team_installed_agents", {});
    state.checkingInstalledChoices = false;
    if (result.ok) state.installedChoices = result.result;
    else if (result.kind !== "session") state.installedChoicesError = result.message;
    host.render();
  }

  // Opening either picker asks for models and sign-in once per workspace.
  function loadPickerOptions() {
    if (!state.optionsChecked) void refreshOptions();
  }

  // An explicit installed-agent refresh updates both views independently.
  async function refreshPickerOptions() {
    await Promise.all([refreshInstalledChoices(), refreshOptions()]);
  }

  async function refreshOptions() {
    if (state.refreshingOptions || !host.isSessionActive()) return;
    state.optionsChecked = true;
    state.refreshingOptions = true;
    state.optionsError = null;
    host.render();
    const result = await host.request("list_team_agent_options", {});
    state.refreshingOptions = false;
    if (result.ok) state.options = result.result;
    else state.optionsError = result.message;
    host.render();
  }

  const startObservers = new Set<(roles: readonly TeamRoleState[]) => void>();

  // A lost Start reply or an already-running conflict reads the exact role
  // again. The two Start surfaces interpret that observation the same way.
  async function rereadStart(role: ConfigurableAgentRole, serviceKey?: string) {
    let live = false;
    const observe = (roles: readonly TeamRoleState[]) => { live = matchesResolvedRole(roles, role, serviceKey); };
    startObservers.add(observe);
    try {
      await host.refresh();
      return live;
    } finally {
      startObservers.delete(observe);
    }
  }

  // Keep recovery with the same role and service when Models closes.
  function unconfirmedLaunch(role: TeamRoleState["role"], serviceKey?: string) {
    return state.unconfirmedLaunches.find((launch) => launch.role === role && launch.serviceKey === serviceKey);
  }

  function rememberUnconfirmedLaunch(launch: UnconfirmedAgentLaunch) {
    clearUnconfirmedLaunch(launch.role, launch.serviceKey);
    state.unconfirmedLaunches = [...state.unconfirmedLaunches, launch];
  }

  // A confirmed reply settles only the launch for the role that was pressed.
  function clearUnconfirmedLaunch(role: TeamRoleState["role"], serviceKey?: string) {
    const launch = unconfirmedLaunch(role, serviceKey);
    if (launch !== undefined) state.unconfirmedLaunches = state.unconfirmedLaunches.filter((item) => item !== launch);
  }

  async function applyAgentChange<K extends "start_team_role" | "set_team_agent_choice" | "set_parallel_builder_limit">(
    operation: K,
    payload: Operations[K]["request"],
    target: ModelAction,
  ) {
    if (state.pendingModelAction !== null || !host.canAct()) return false;
    state.pendingModelAction = target;
    state.modelActionFailure = null;
    if (target.kind === "start" && state.restartFailure?.role === target.role &&
      state.restartFailure.serviceKey === target.serviceKey) {
      state.restartFailure = null;
    }
    host.render();
    const result = await host.request(operation, payload);
    const unconfirmedStart = target.kind === "start" && !result.ok && replyUnconfirmed(result);
    if (unconfirmedStart) rememberUnconfirmedLaunch({ kind: "start", role: target.role, serviceKey: target.serviceKey });
    else if (target.kind === "start") clearUnconfirmedLaunch(target.role, target.serviceKey);
    const readStart = target.kind === "start" && !result.ok && (result.status === 409 || unconfirmedStart);
    let reconciledLive = false;
    if (readStart) reconciledLive = await rereadStart(target.role, target.serviceKey);
    else if (result.ok || result.status === 409) await host.refresh();
    state.pendingModelAction = null;
    if (!result.ok && !reconciledLive && !unconfirmedStart) state.modelActionFailure = { target, message: result.message };
    host.render();
    // An older read can still show the refused launch as starting, which would
    // clear this failure. Reading the workspace again cancels that read.
    if (target.kind === "start" && !result.ok && !readStart) void host.refresh();
    return result.ok;
  }

  // Clear a start refusal once GetWorkspace confirms that exact role and service are live.
  function reconcileStartFailure(roles: readonly TeamRoleState[]) {
    for (const observe of startObservers) observe(roles);
    state.unconfirmedLaunches = state.unconfirmedLaunches.filter((launch) => {
      if (launch.kind === "start") return !matchesResolvedRole(roles, launch.role, launch.serviceKey);
      const role = roles.find((item) => item.role === launch.role && item.service_key === launch.serviceKey);
      return role !== undefined && role.availability !== "connected" &&
        !role.managed_terminal_ids.some((terminalID) => !launch.previousTerminalIDs.includes(terminalID));
    });
    const failure = state.modelActionFailure;
    if (failure !== null && failure.target.kind === "start" &&
      matchesResolvedRole(roles, failure.target.role, failure.target.serviceKey)) {
      state.modelActionFailure = null;
    }
  }

  function setModelDraftChoice(role: ConfigurableAgentRole, choice: RoleAgentModel) {
    state.modelDraft = { ...state.modelDraft, [role]: choice };
    state.restartModelKept = null;
    if (state.restartFailure?.source === "models" && state.restartFailure.role === role) state.restartFailure = null;
    host.render();
  }

  // A model edit sends no permission: the server keeps the role's saved one.
  // source distinguishes connected picker auto-save ("auto") from an explicit
  // Save/Start/Restart press ("explicit") so ModelsView avoids mounting a
  // transient Saving button during connected auto-save.
  async function saveModelChoice(
    role: ConfigurableAgentRole,
    choice: RoleAgentModel,
    source: "auto" | "explicit",
  ) {
    const saved = await applyAgentChange("set_team_agent_choice", { role, choice }, { kind: "model", role, source });
    if (saved && state.options?.suggested_choices[role]?.program !== choice.program) {
      void refreshInstalledChoices();
      await refreshOptions();
    }
    if (saved && state.modelDraft[role] === choice) {
      delete state.modelDraft[role];
      host.render();
    }
    return saved;
  }

  // A permission edit names the shown executable and keeps the saved model.
  // It reads the team again, never the agents' options: the saved setting,
  // not a suggestion, decides that executable's toggle.
  function saveModelPermissions(role: ConfigurableAgentRole, choice: RoleAgentModel, unattended: boolean) {
    const { client, program } = choice;
    return applyAgentChange("set_team_agent_choice", { role, choice: { client, program }, unattended }, { kind: "permissions", role });
  }

  async function startModelRole(
    role: ConfigurableAgentRole, serviceKey?: string, choice?: RoleAgentModel, deliveryMessageKey?: string,
  ) {
    if (choice !== undefined && !await saveModelChoice(role, choice, "explicit")) return;
    const started = await applyAgentChange("start_team_role", { role, service_key: serviceKey },
      { kind: "start", role, serviceKey, deliveryMessageKey });
    if (started && choice !== undefined && state.modelDraft[role] === choice) {
      delete state.modelDraft[role];
      host.render();
    }
  }

  // restartTerminal routes by what the page can see, under one rule: every
  // restart_team_role call comes after a yes. A stopped, startable role
  // starts directly; start_team_role refuses if
  // a session is live. Anything else asks first; the confirmation's answer
  // runs performRestart unchanged, and declining saves and ends nothing. A
  // user-attached (connected) session is the person's own to restart, so
  // the press explains that locally and sends nothing — the server's fresh
  // read could find it running by the time a restart call landed.
  async function restartTerminal(role: TeamRoleState, choice?: RoleAgentModel) {
    if (!isConfigurableAgentRole(role.role) || state.restartRole || state.pendingRestart !== null ||
      !host.canAct()) return;
    if (role.launch_action.type === "blocked") {
      state.restartFailure = {
        handle: role.handle, role: role.role, serviceKey: role.service_key,
        source: state.modelsOpen ? "models" : "workspace",
        message: role.launch_action.value.reason === "attached_session"
          ? "This agent runs in a session Highbay didn’t start. Restart it there."
          : "Highbay can’t restart this agent right now. Check its current status.",
      };
      host.render();
      return;
    }
    const prior = unconfirmedLaunch(role.role, role.service_key);
    const terminalIDs = prior?.kind === "restart" ? prior.previousTerminalIDs : role.managed_terminal_ids;
    if (terminalIDs.length > 0 || prior?.kind === "restart" || choice !== undefined || !canStartRoleSession(role)) {
      state.pendingRestart = { role, terminalIDs, choice };
      host.render();
      return;
    }
    await performRestart(role, "start");
  }

  // confirmRestart runs the restart a live-terminal confirmation accepted,
  // with the model choice its press carried.
  function confirmRestart() {
    const pending = state.pendingRestart;
    if (pending === null) return;
    state.pendingRestart = null;
    void performRestart(pending.role, pending);
  }

  // cancelRestart drops a pending live-terminal restart without saving its
  // model choice or ending the terminal.
  function cancelRestart() {
    if (state.pendingRestart === null) return;
    state.pendingRestart = null;
    host.render();
  }

  async function performRestart(role: TeamRoleState, intent: "start" | PendingRestart) {
    if (!isConfigurableAgentRole(role.role)) return;
    const roleKind = role.role;
    const source = state.modelsOpen ? "models" : "workspace";
    state.restartRole = true;
    state.restartingHandle = role.handle;
    if (state.restartModelKept === role.handle) state.restartModelKept = null;
    if (state.restartFailure?.handle === role.handle) state.restartFailure = null;
    if (state.modelActionFailure !== null && matchesStart(state.modelActionFailure.target, roleKind, role.service_key)) {
      state.modelActionFailure = null;
    }
    host.render();
    // A stopped, startable role starts through start_team_role, which
    // refuses if a session is live. Every restart_team_role call reaches
    // here only after confirmation (running, unknown, or stopped outside
    // the startable set); connected roles never reach this function.
    const payload = { role: roleKind, service_key: role.service_key };
    const restarted = intent === "start" ? undefined : await host.request("restart_team_role", {
      ...payload, agent_handle: intent.role.handle, managed_terminal_ids: [...intent.terminalIDs], choice: intent.choice,
    });
    const out = restarted ?? await host.request("start_team_role", payload);
    const unconfirmed = !out.ok && replyUnconfirmed(out);
    if (!unconfirmed) clearUnconfirmedLaunch(roleKind, role.service_key);
    else if (intent === "start") rememberUnconfirmedLaunch({ kind: "start", role: roleKind, serviceKey: role.service_key });
    else rememberUnconfirmedLaunch({
      kind: "restart", role: roleKind, serviceKey: role.service_key, previousTerminalIDs: intent.terminalIDs,
    });
    const readStart = intent === "start" && !out.ok && (out.status === 409 || unconfirmed);
    const observedLive = readStart && await rereadStart(roleKind, role.service_key);
    state.restartRole = false;
    state.restartingHandle = null;
    if (restarted?.ok && restarted.result.outcome === "kept_running") {
      if (intent !== "start" && intent.choice !== undefined) state.restartModelKept = role.handle;
    } else if (out.ok) {
      state.terminalRevisions.set(role.handle, (state.terminalRevisions.get(role.handle) ?? 0) + 1);
      if (intent !== "start" && state.modelDraft[roleKind] === intent.choice) delete state.modelDraft[roleKind];
    } else if (!unconfirmed && !observedLive) {
      state.restartFailure = { handle: role.handle, role: roleKind, serviceKey: role.service_key, source, message: out.message };
    }
    host.render();
    if (!readStart) void host.refresh();
  }

  function setParallelBuilderLimit(limit: number) {
    void applyAgentChange("set_parallel_builder_limit", { limit }, { kind: "builder-limit" });
  }

  return {
    refreshInstalledChoices,
    loadPickerOptions,
    refreshPickerOptions,
    setModelDraftChoice,
    saveModelChoice,
    saveModelPermissions,
    startModelRole,
    restartTerminal,
    confirmRestart,
    cancelRestart,
    setParallelBuilderLimit,
    reconcileStartFailure,
    unconfirmedLaunch,
  };
}

// matchesResolvedRole requires an exact role and service_key match so a sibling
// Builder running for another service never clears this service's Start refusal.
function matchesResolvedRole(
  roles: readonly TeamRoleState[], role: ConfigurableAgentRole, serviceKey: string | undefined,
): boolean {
  return roles.some((item) => item.role === role && item.service_key === serviceKey && agentStartResolved(item));
}
