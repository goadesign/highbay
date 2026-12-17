// Brief draft persistence, recovery, submission, and composer rendering for /views.
import React from "react";
import { flushSync } from "react-dom";
import { draftKey } from "./browser-storage";
import { type BriefDraft, briefSubmission, clearBriefDraft, newBriefDraft, restoreBriefDraft, storeBriefDraft } from "./features/brief/brief-model";
import { BriefComposer } from "./features/brief/brief-composer";
import { ServiceBoundaryReview, ServiceChoiceSection, StrategyChoiceSection } from "./features/project/adoption-panel";
import { Button, LaunchChoicesBox } from "./ui";
import {
  adoptionBlocksStart, canStartRepositoryBrief, currentServiceImports, designStartNotice, hasServiceCheck, needsAdoptionStrategy,
  needsServiceChoice, resolveServiceSelection, resolveStrategySelection,
  shortCommit, type AdoptionService, type AdoptionStrategy, type BoundaryChoice,
} from "./domain/adoption";
import { agentIsRunning, displayedAgentChoice, installedClient, modelForSave, type AgentChoices, type AgentModels } from "./domain/launch-choices";
import { ROLE_TITLES } from "./domain/roles";
import type { SubmittedBrief, TeamSnapshot, WorkspaceAdoption } from "./types";
import type { AdoptionController } from "./workspace-adoption-controller";
import type { AgentsController } from "./workspace-agents-controller";
import type { WorkspaceRequest } from "./workspace-route";

export interface BriefControllerHost {
  draftScope: string;
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  announceStatus: (text: string) => void;
  onBriefAccepted: (brief: SubmittedBrief) => void;
  onBriefUpdated: (brief: SubmittedBrief) => void;
  getTeam: () => TeamSnapshot | undefined;
  getAdoption: () => WorkspaceAdoption | undefined;
  adoption: AdoptionController;
  agents: AgentsController;
}

export function createBriefController(host: BriefControllerHost) {
  const storageKey = draftKey(host.draftScope, "request");
  const state = {
    draft: restoreBriefDraft(storageKey),
    files: [] as File[],
    draftMessage: null as string | null,
    waking: false,
    wakeMessage: null as string | null,
    startingSaved: false,
    startSavedMessage: null as string | null,
    savedServiceChoices: {} as Record<string, AdoptionService>,
    savedStrategyChoices: {} as Record<string, AdoptionStrategy>,
  };

  function hasUnsavedDraft(): boolean {
    return state.draft.words.length > 0 || state.draft.fileNames.length > 0;
  }

  function clearWakeMessage() {
    state.wakeMessage = null;
    state.startSavedMessage = null;
  }

  function setSavedServiceChoice(changeID: string, service: AdoptionService) {
    state.savedServiceChoices = { ...state.savedServiceChoices, [changeID]: service };
    host.render();
  }

  function setSavedStrategyChoice(changeID: string, strategy: AdoptionStrategy) {
    state.savedStrategyChoices = { ...state.savedStrategyChoices, [changeID]: strategy };
    host.render();
  }

  // Tabs can reopen the same draft. An edit, including a file replacement
  // with the same name, starts a distinct submission. An exact retry does not.
  function editDraft(next: BriefDraft) {
    state.draft = { ...next, key: crypto.randomUUID() };
    storeBriefDraft(storageKey, state.draft);
    host.render();
  }

  // A send or recovery can outlive a sibling tab's next edit.
  function markAttempted(attempted: boolean): BriefDraft {
    state.draft = { ...state.draft, attempted };
    if (restoreBriefDraft(storageKey).key === state.draft.key) storeBriefDraft(storageKey, state.draft);
    host.render();
    return state.draft;
  }

  function acceptBrief(brief: SubmittedBrief) {
    clearBriefDraft(storageKey, state.draft);
    state.draft = newBriefDraft();
    state.files = [];
    state.draftMessage = null;
    const adoption = host.getAdoption();
    host.announceStatus(
      brief.delivery?.strategy === "migrate_first"
        ? "Request saved — Highbay will migrate existing behavior to the Golden Path first."
        : brief.delivery?.state === "queued" && !hasServiceCheck(adoption)
          ? adoption?.next_action === "fix_tests"
            ? "Request saved — fix the failing baseline tests and commit before starting design."
            : "Request saved. Highbay checks this commit before notifying the Architect."
          : "Request saved.",
    );
    if (adoption?.next_action !== "fix_tests") {
      host.onBriefAccepted(brief);
      return;
    }
    // The saved request must be mounted before moving focus out of its composer.
    flushSync(() => host.onBriefAccepted(brief));
    const heading = document.getElementById("highbay-saved-repair-request");
    if (heading?.dataset.changeId === brief.change_id) heading.focus();
  }

  function launchPlan() {
    const team = host.getTeam();
    const guide = team?.roles.find((role) => role.role === "guide");
    const roles: ("guide" | "skeptic")[] = agentIsRunning(guide) ? ["skeptic"] : ["guide", "skeptic"];
    const options = host.agents.state.options;
    const agents = options?.agents ?? [];
    const draft = { guide: state.draft.architectChoice, skeptic: state.draft.skepticChoice };
    const overrides: AgentModels = {};
    const choices: AgentChoices = {};
    for (const role of roles) {
      const saved = team?.saved_choices[role];
      const installedSaved = installedClient(agents, saved) === undefined ? undefined : saved;
      const current = displayedAgentChoice(installedSaved, options?.suggested_choices[role]);
      const override = draft[role];
      if (override !== undefined) overrides[role] = modelForSave(override);
      choices[role] = override ?? current;
    }
    const unavailableRole = roles.find((role) => (role === "guide" || choices[role] !== undefined) &&
      installedClient(agents, choices[role]) === undefined);
    return { guide, roles, choices, overrides, agents, unavailableRole };
  }

  // A sign-in can check an interrupted request, but only the live upload
  // can say whether it succeeded. A lookup can arrive before the upload.
  let action: "submit" | "check" | null = null;
  // Signing in and Check saved request can overlap. Only the newest read of
  // this attempt may open the saved request or make it editable again.
  let recovery = 0;
  async function recoverDraft() {
    const draft = state.draft;
    if (action === "submit" || !draft.attempted) return;
    const read = ++recovery;
    const result = await host.request("recover_brief_submission", { submission_key: draft.key });
    if (read !== recovery || state.draft !== draft) return;
    if (!result.ok) state.draftMessage = result.message;
    else if (result.result.submission.type === "saved") acceptBrief(result.result.submission.value);
    else {
      state.draftMessage = null;
      markAttempted(false);
    }
  }

  async function submitDraft(shown: WorkspaceAdoption | undefined, decision?: BoundaryChoice) {
    if (action !== null || !host.canAct()) return;
    if (!state.draft.attempted && state.draft.skipPermissions === false) return;
    const adoption = host.getAdoption();
    // Only authorize the commit and action shown with this button. Checking
    // a previous submission never starts design or answers a review.
    if (!state.draft.attempted && (
      adoptionBlocksStart(adoption) || shown?.repository.commit !== adoption?.repository.commit ||
      shown?.next_action !== adoption?.next_action ||
      (adoption?.next_action === "review_service_imports") !== (decision !== undefined)
    )) return;
    action = state.draft.attempted ? "check" : "submit";
    state.draftMessage = null;
    host.render();
    try {
      if (action === "check") {
        await recoverDraft();
        return;
      }
      if (state.draft.words.trim() === "") return;
      if (state.files.length < state.draft.fileNames.length) {
        state.draftMessage = "Attach the selected files again or remove them before starting.";
        return;
      }
      const draft = state.draft;
      const submission = await briefSubmission(draft, state.files);
      if (state.draft !== draft) return;
      const launch = launchPlan();
      if (launch.unavailableRole !== undefined) return;
      const payload = {
        ...submission,
        architect_choice: launch.overrides.guide,
        skeptic_choice: launch.overrides.skeptic,
      };
      const repoCommit = adoption?.repository.commit;
      const useAdoptionStart = canStartRepositoryBrief(adoption) && repoCommit !== undefined;
      const service = useAdoptionStart && adoption !== undefined && needsServiceChoice(adoption)
        ? resolveServiceSelection(adoption.repository.main_packages, state.draft.service)
        : undefined;
      const strategy = decision ?? (useAdoptionStart && needsAdoptionStrategy(adoption)
        ? resolveStrategySelection(state.draft.strategy)
        : undefined);
      const attempt = markAttempted(true);
      const result = useAdoptionStart
        ? await host.request("start_repository_brief", { ...payload, commit: repoCommit, service, strategy })
        : await host.request("submit_brief", payload);
      if (state.draft !== attempt) return;
      if (result.ok) acceptBrief(result.result);
      else {
        state.draftMessage = result.message;
        if (result.status === 400 || result.status === 409 || result.status === 422) {
          markAttempted(false);
        }
        if (result.status === 409) void host.refresh();
      }
    } catch {
      state.draftMessage = "A selected file could not be read. Remove it and attach it again.";
    } finally {
      action = null;
      host.render();
    }
  }

  async function startSavedBrief(
    changeID: string,
    commit: string,
    service: AdoptionService | undefined,
    strategy: AdoptionStrategy | undefined,
  ) {
    if (state.startingSaved || !host.canAct()) return;
    state.startingSaved = true;
    state.startSavedMessage = null;
    host.render();
    const result = await host.request("start_saved_repository_brief", {
      change_id: changeID,
      commit,
      service,
      strategy,
    });
    state.startingSaved = false;
    if (!result.ok) {
      state.startSavedMessage = result.message;
      host.render();
      if (result.status === 409) void host.refresh();
      return;
    }
    const short = shortCommit(commit) ?? commit;
    host.announceStatus(result.result.delivery?.state === "queued"
      ? `Request saved for commit ${short}.`
      : strategy === "migrate_first"
      ? `Started migration for commit ${short}. Your request stays queued.`
      : `Started design for commit ${short}.`);
    host.onBriefUpdated(result.result);
    void host.refresh();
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

  function renderComposer(disabled: boolean, savingForRepair = false): React.ReactElement {
    const saving = action !== null;
    const launch = launchPlan();
    const architect = launch.guide?.availability === "connected" ? "Architect is in your attached session" : undefined;
    const agentsState = host.agents.state;
    const adoption = host.getAdoption();
    const blocked = adoptionBlocksStart(adoption);
    const reviewPermissions = !state.draft.attempted && state.draft.skipPermissions === false;
    const review = !state.draft.attempted && adoption?.next_action === "review_service_imports"
      ? currentServiceImports(adoption) : undefined;
    const showStrategyChoice = !blocked && canStartRepositoryBrief(adoption) && needsAdoptionStrategy(adoption);
    const showServiceChoice = !blocked && canStartRepositoryBrief(adoption) && needsServiceChoice(adoption);
    const selectedStrategy = showStrategyChoice ? resolveStrategySelection(state.draft.strategy) : undefined;
    const repoCommitShort = shortCommit(adoption?.repository.commit);
    const startNotice = state.draft.attempted
      ? undefined
      : designStartNotice(adoption, { migration: selectedStrategy === "migrate_first" });
    const unavailableChoice = !state.draft.attempted && launch.unavailableRole !== undefined && launch.agents.length > 0
      ? `Choose an installed client for the ${ROLE_TITLES[launch.unavailableRole]} in Design agents.`
      : undefined;
    const submitHint = blocked
      ? adoption?.next_action === "resolve_findings"
        ? "Resolve the repository blocker above, then select Check again to start."
        : undefined
      : unavailableChoice ?? (savingForRepair
        ? `If this commit passes its tests, Highbay continues preparing ${selectedStrategy === "migrate_first" ? "the migration" : "the design"} automatically.`
        : canStartRepositoryBrief(adoption) && repoCommitShort !== undefined
        ? selectedStrategy === "migrate_first"
          ? adoption?.next_action === "fix_tests"
            ? "Saves your request now. Fix the failing baseline tests first, then Highbay migrates the existing behavior before starting it."
            : startNotice === undefined
              ? `Saves your request, checks commit ${repoCommitShort}, and migrates existing behavior to the Golden Path first.`
              : undefined
          : adoption?.next_action === "run_baseline" && startNotice === undefined
            ? "Highbay runs your existing tests first."
            : adoption?.next_action === "fix_tests"
              ? "Saves your request now. Commit a fix for the failing tests, then start design on the new commit."
              : undefined
        : undefined);
    return (
      <BriefComposer
        draft={state.draft}
        files={state.files}
        saving={saving}
        disabled={disabled || (!state.draft.attempted && (launch.unavailableRole !== undefined || blocked || reviewPermissions))}
        architect={architect}
        savingForRepair={savingForRepair}
        submitLabel={savingForRepair ? "Queue request" : selectedStrategy === "migrate_first" ? "Start migration" : "Start designing"}
        startNotice={startNotice}
        submitHint={submitHint}
        reviewActions={review === undefined ? undefined : (inactive) => (
          <ServiceBoundaryReview review={review} disabled={inactive} outputOpen={host.adoption.isOutputOpen(review.baseline.op_id)}
            request={host.request} onOpenOutput={host.adoption.openOutput}
            openFile={host.adoption.openImportPath(review.baseline.op_id)}
            onOpenFile={host.adoption.openImportFile} onCloseFile={host.adoption.closeEvidence}
            onChoose={(strategy) => void submitDraft(adoption, strategy)} />
        )}
        strategySelector={showStrategyChoice ? (
          <StrategyChoiceSection
            outsideServiceDesignPackages={adoption?.repository.outside_service_design_packages}
            value={state.draft.strategy}
            disabled={disabled || saving || state.draft.attempted}
            onChange={(strategy) => editDraft({ ...state.draft, strategy })}
          />
        ) : undefined}
        serviceSelector={showServiceChoice && adoption !== undefined ? (
          <ServiceChoiceSection
            mainPackages={adoption.repository.main_packages}
            value={state.draft.service}
            disabled={disabled || saving || state.draft.attempted}
            onChange={(service) => editDraft({ ...state.draft, service })}
          />
        ) : undefined}
        launchOptions={<>
          {reviewPermissions ? (
            <div className="model-install">
              <p>This draft was saved with permission prompts on. Review the role settings in Models before starting.</p>
              <Button variant="ghost" onClick={(event) => host.agents.openModels(event.currentTarget)}>Open Models</Button>
              <Button variant="secondary" onClick={() => editDraft({ ...state.draft, skipPermissions: undefined })}>Use saved permissions</Button>
            </div>
          ) : null}
          {agentsState.options !== null && launch.agents.length > 0 ? (
            <LaunchChoicesBox
              roles={launch.roles}
              runningArchitect={agentIsRunning(launch.guide)}
              choices={launch.choices}
              agents={launch.agents}
              onChoice={(role, choice) => editDraft(role === "guide"
                ? { ...state.draft, architectChoice: choice } : { ...state.draft, skepticChoice: choice })}
              onRefresh={() => void host.agents.refreshOptions()}
              onModels={host.agents.openModels}
              refreshing={agentsState.refreshingOptions}
              refreshError={agentsState.optionsError}
            />
          ) : launch.unavailableRole !== undefined ? (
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
        </>}
        message={state.draftMessage}
        onWords={(words) => editDraft({ ...state.draft, words })}
        onFiles={(next, missingNames) => {
          state.files = next;
          editDraft({ ...state.draft, fileNames: [...next.map((file) => file.name), ...missingNames] });
        }}
        onSubmit={() => void submitDraft(adoption)}
      />
    );
  }

  return {
    state,
    hasUnsavedDraft,
    clearWakeMessage,
    setSavedServiceChoice,
    setSavedStrategyChoice,
    recoverDraft,
    startSavedBrief,
    sendBrief,
    renderComposer,
  };
}

export type BriefController = ReturnType<typeof createBriefController>;
