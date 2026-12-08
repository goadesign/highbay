// Brief draft persistence, recovery, submission, and composer rendering for /views.
import React from "react";
import { type BriefDraft, briefSubmission, clearBriefDraft, restoreBriefDraft, storeBriefDraft } from "./features/brief/brief-model";
import { BriefComposer } from "./features/brief/brief-composer";
import { Button, LaunchChoicesBox } from "./ui";
import { agentIsRunning, choicesForLaunch, installedClient, type AgentChoices } from "./domain/launch-choices";
import type { AgentRole } from "./domain/roles";
import type { SubmittedBrief, TeamSnapshot } from "./types";
import type { AgentsController } from "./workspace-agents-controller";
import type { WorkspaceRequest } from "./workspace-route";

export interface BriefControllerHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  announceStatus: (text: string) => void;
  onBriefAccepted: (brief: SubmittedBrief) => void;
  getTeam: () => TeamSnapshot | undefined;
  agents: AgentsController;
}

export function createBriefController(host: BriefControllerHost) {
  const state = {
    draft: restoreBriefDraft(),
    files: [] as File[],
    saving: false,
    draftMessage: null as string | null,
    waking: false,
    wakeMessage: null as string | null,
  };

  function hasUnsavedDraft(): boolean {
    return state.draft.words.length > 0 || state.draft.fileNames.length > 0;
  }

  function discardDraft() {
    clearBriefDraft(state.draft);
    state.draft = restoreBriefDraft();
    state.files = [];
  }

  function clearWakeMessage() {
    state.wakeMessage = null;
  }

  function saveDraft(next: BriefDraft) {
    state.draft = next;
    storeBriefDraft(state.draft);
    host.render();
  }

  function acceptBrief(brief: SubmittedBrief) {
    clearBriefDraft(state.draft);
    state.draft = restoreBriefDraft();
    state.files = [];
    state.draftMessage = null;
    host.announceStatus("Sent to the Architect — now in Designing.");
    host.onBriefAccepted(brief);
  }

  function launchPlan() {
    const guide = host.getTeam()?.roles.find((role) => role.role === "guide");
    const roles: AgentRole[] = agentIsRunning(guide) ? ["skeptic"] : ["guide", "skeptic"];
    const choices: AgentChoices = {
      guide: state.draft.architectChoice ?? host.agents.state.options?.suggested_choices.guide,
      skeptic: state.draft.skepticChoice ?? host.agents.state.options?.suggested_choices.skeptic,
    };
    return { roles, choices, agents: host.agents.state.options?.agents ?? [] };
  }

  async function recoverDraft(openAccepted: boolean): Promise<boolean> {
    if (!state.draft.attempted) return true;
    const result = await host.request("recover_brief_submission", { submission_key: state.draft.key });
    if (!result.ok) {
      state.draftMessage = result.message;
      return false;
    }
    if (result.result.submission.type === "saved") {
      if (openAccepted) acceptBrief(result.result.submission.value);
      return false;
    }
    saveDraft({ ...state.draft, attempted: false });
    state.draftMessage = null;
    return true;
  }

  async function submitDraft() {
    if (state.saving || !host.canAct()) return;
    state.saving = true;
    state.draftMessage = null;
    host.render();
    try {
      if (state.draft.attempted) {
        await recoverDraft(true);
        return;
      }
      if (state.draft.words.trim() === "") return;
      if (state.files.length < state.draft.fileNames.length) {
        state.draftMessage = "Attach the selected files again or remove them before starting.";
        return;
      }
      const launch = launchPlan();
      if (launch.roles.includes("guide") && installedClient(launch.agents, launch.choices.guide) === undefined) return;
      const choices = choicesForLaunch(launch.roles, launch.choices, launch.agents, state.draft.skipPermissions);
      const payload = {
        ...await briefSubmission(state.draft, state.files),
        architect_choice: choices.guide,
        skeptic_choice: choices.skeptic,
      };
      saveDraft({ ...state.draft, attempted: true });
      const result = await host.request("submit_brief", payload);
      if (result.ok) acceptBrief(result.result);
      else {
        state.draftMessage = result.message;
        if (result.status === 400 || result.status === 422) saveDraft({ ...state.draft, attempted: false });
      }
    } catch {
      state.draftMessage = "A selected file could not be read. Remove it and attach it again.";
    } finally {
      state.saving = false;
      host.render();
    }
  }

  async function sendBrief(changeID: string) {
    if (state.waking || !host.canAct()) return;
    state.waking = true;
    state.wakeMessage = null;
    host.render();
    const result = await host.request("send_brief_to_architect", { change_id: changeID });
    state.waking = false;
    if (!result.ok) state.wakeMessage = result.message;
    else host.announceStatus("The Architect was notified.");
    host.render();
    void host.refresh();
  }

  function renderComposer(first: boolean, disabled: boolean): React.ReactElement {
    const team = host.getTeam();
    const guide = team?.roles.find((role) => role.role === "guide");
    const architect = agentIsRunning(guide) && !guide?.terminal_managed
      ? "Architect is attached in your terminal" : undefined;
    const launch = launchPlan();
    const missingArchitect = launch.roles.includes("guide") &&
      installedClient(launch.agents, launch.choices.guide) === undefined;
    const agentsState = host.agents.state;
    return (
      <BriefComposer
        first={first}
        draft={state.draft}
        files={state.files}
        saving={state.saving}
        disabled={disabled || (!state.draft.attempted && missingArchitect)}
        architect={architect}
        launchOptions={agentsState.options !== null && launch.agents.length > 0 ? (
          <LaunchChoicesBox
            roles={launch.roles}
            runningArchitect={agentIsRunning(guide)}
            choices={launch.choices}
            agents={launch.agents}
            skipPermissions={state.draft.skipPermissions}
            onChoice={(role, choice) => saveDraft(role === "guide"
              ? { ...state.draft, architectChoice: choice } : { ...state.draft, skepticChoice: choice })}
            onPermissions={(skipPermissions) => saveDraft({ ...state.draft, skipPermissions })}
            onRefresh={() => void host.agents.refreshOptions()}
            refreshing={agentsState.refreshingOptions}
            refreshError={agentsState.optionsError}
          />
        ) : missingArchitect ? (
          <div className="model-install" role="status">
            <p>{agentsState.refreshingOptions || !agentsState.optionsChecked ? "Looking for installed coding agents…" : agentsState.optionsError ??
              "No supported coding agent was found on this computer. Install Claude Code, Codex, Antigravity, Cursor, or OpenCode, then click Refresh installed."}</p>
            {!agentsState.refreshingOptions && agentsState.optionsChecked ? (
              <Button variant="ghost" onClick={() => void host.agents.refreshOptions()}>
                {agentsState.optionsError === null ? "Refresh installed" : "Retry"}
              </Button>
            ) : null}
          </div>
        ) : null}
        message={state.draftMessage}
        onWords={(words) => saveDraft({ ...state.draft, words })}
        onFiles={(next, missingNames) => {
          state.files = next;
          saveDraft({ ...state.draft, fileNames: [...next.map((file) => file.name), ...missingNames] });
        }}
        onSubmit={() => void submitDraft()}
      />
    );
  }

  return {
    state,
    hasUnsavedDraft,
    discardDraft,
    clearWakeMessage,
    recoverDraft,
    sendBrief,
    renderComposer,
  };
}

export type BriefController = ReturnType<typeof createBriefController>;
