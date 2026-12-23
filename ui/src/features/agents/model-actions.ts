// Agent model actions for the Agents room: read the installed agents and
// model options the pickers offer, and save a model choice or permissions,
// start a role or set the parallel Builder limit, one pending action at a
// time. The Agents controller owns the state; these actions update its
// model fields and render through its host.
import type { AgentModels, AgentRestartFailure, ModelAction, ModelActionFailure } from "../../domain/launch-choices";
import type { ConfigurableAgentRole } from "../../domain/roles";
import type {
  ListTeamAgentOptionsResponseBody, ListTeamInstalledAgentsResponseBody, Operations, RoleAgentModel,
} from "../../types";
import type { WorkspaceRequest } from "../../workspace-route";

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
  restartFailure: AgentRestartFailure | null;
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
    if (result.ok || result.status === 409) await host.refresh();
    if (!result.ok) state.modelActionFailure = { target, message: result.message };
    state.pendingModelAction = null;
    host.render();
    return result.ok;
  }

  function setModelDraftChoice(role: ConfigurableAgentRole, choice: RoleAgentModel) {
    state.modelDraft = { ...state.modelDraft, [role]: choice };
    if (state.restartFailure?.source === "models" && state.restartFailure.role === role) state.restartFailure = null;
    host.render();
  }

  // A model edit sends no permission: the server keeps the role's saved one.
  async function saveModelChoice(role: ConfigurableAgentRole, choice: RoleAgentModel) {
    const saved = await applyAgentChange("set_team_agent_choice", { role, choice }, { kind: "model", role });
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
    if (choice !== undefined && !await saveModelChoice(role, choice)) return;
    const started = await applyAgentChange("start_team_role", { role, service_key: serviceKey },
      { kind: "start", role, serviceKey, deliveryMessageKey });
    if (started && choice !== undefined && state.modelDraft[role] === choice) {
      delete state.modelDraft[role];
      host.render();
    }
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
    setParallelBuilderLimit,
  };
}
