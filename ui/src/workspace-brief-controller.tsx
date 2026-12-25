// Brief draft persistence, recovery, submission, and composer rendering for /views.
import React from "react";
import { flushSync } from "react-dom";
import { draftKey } from "./browser-storage";
import { type BriefDraft, briefSubmission, clearBriefDraft, newBriefDraft, restoreBriefDraft, storeBriefDraft } from "./features/brief/brief-model";
import { BriefComposer } from "./features/brief/brief-composer";
import { ServiceBoundaryReview, ServiceChoiceSection } from "./features/project/adoption-panel";
import { AgentDiscoveryNotice, Checkbox, LaunchChoicesBox } from "./ui";
import {
  adoptionBlocksStart, baselineAwaitsCleanup, canStartRepositoryBrief, checkoutSetupStep, checkoutStoppedCheck, currentServiceImports, designStartNotice, firstRequestStrategyRepository,
  checkSubject, hasServiceCheck, needsAdoptionStrategy, needsServiceChoice, resolveServiceSelection, resolveStrategySelection,
  serviceCheckStep, shortCommit, type AdoptionService, type AdoptionStrategy, type BoundaryChoice, type StartState,
} from "./domain/adoption";
import { agentIsRunning, installedClient, shownAgentModel, type AgentModels } from "./domain/launch-choices";
import { ROLE_TITLES } from "./domain/roles";
import { baselineRepairUnderway } from "./domain/test-repair";
import type { Outcome } from "./transport";
import type { SubmittedBrief, TeamSnapshot, WorkspaceAdoption, WorkspaceOverview } from "./types";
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

// RequestAction is the owner's Start or Architect notice for one saved
// request: pending until the server replies, then the error of a failed
// reply. A request has at most one; a successful reply removes it.
export interface RequestAction {
  step: "start" | "notify";
  pending: boolean;
  error: string | null;
}

// RequestActions holds each saved request's action by change ID.
export type RequestActions = ReadonlyMap<string, RequestAction>;

// startPending reports whether any request's Start waits for its reply.
// Every Start acts on the checkout's checks, so the page sends one at a time.
export function startPending(actions: RequestActions): boolean {
  return [...actions.values()].some((action) => action.step === "start" && action.pending);
}

// startState is the Start state for changeID's button.
export function startState(actions: RequestActions, changeID: string | undefined): StartState {
  const action = changeID === undefined ? undefined : actions.get(changeID);
  if (action?.step === "start" && action.pending) return "starting";
  return startPending(actions) ? "held" : "ready";
}

// requestActionError is the error the server returned for changeID's last
// step, or null when that step has none.
export function requestActionError(
  actions: RequestActions, changeID: string | undefined, step: RequestAction["step"],
): string | null {
  const action = changeID === undefined ? undefined : actions.get(changeID);
  return action?.step === step ? action.error : null;
}

// stoppedCheckName names the check the owner stopped on the checked-out
// commit, whose restart a request saved there waits for.
function stoppedCheckName(adoption: WorkspaceAdoption | undefined): string | undefined {
  const check = checkoutStoppedCheck(adoption)?.check;
  return check === undefined ? undefined : checkSubject(check);
}

export function createBriefController(host: BriefControllerHost) {
  const storageKey = draftKey(host.draftScope, "request");
  const state = {
    draft: restoreBriefDraft(storageKey),
    files: [] as File[],
    draftMessage: null as string | null,
    requestActions: new Map<string, RequestAction>(),
    savedServiceChoices: {} as Record<string, AdoptionService>,
    savedStrategyChoices: {} as Record<string, AdoptionStrategy>,
  };

  function hasUnsavedDraft(): boolean {
    return state.draft.words.length > 0 || state.draft.fileNames.length > 0;
  }

  // clearRequestErrors drops the failed replies when the person opens another
  // page; actions still waiting for a reply stay.
  function clearRequestErrors() {
    for (const [changeID, action] of state.requestActions) {
      if (!action.pending) state.requestActions.delete(changeID);
    }
  }

  // beginRequestAction records step as changeID's pending action, unless
  // that request already waits for a reply.
  function beginRequestAction(changeID: string, step: RequestAction["step"]): RequestAction | undefined {
    if (state.requestActions.get(changeID)?.pending === true) return undefined;
    const action: RequestAction = { step, pending: true, error: null };
    state.requestActions.set(changeID, action);
    return action;
  }

  // settleRequestAction keeps a failed reply's error on changeID and removes
  // the action after a successful one.
  function settleRequestAction(changeID: string, action: RequestAction, result: Outcome<unknown>) {
    action.pending = false;
    if (result.ok) state.requestActions.delete(changeID);
    else action.error = result.message;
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
    const step = checkoutSetupStep(adoption);
    host.announceStatus(
      step === "fix_tests" ? "Request saved."
        : baselineAwaitsCleanup(adoption) ? "Request saved. Design waits for the baseline check."
        : adoption?.next_action === "confirm_check_stopped" ? "Request saved. It will wait for confirmation."
        : stoppedCheckName(adoption) !== undefined
          ? `Request saved. It will wait until you restart ${stoppedCheckName(adoption)}.`
        : adoption?.next_action === "wait_for_repository_check"
          ? "Request saved. It will wait for the earlier repository check."
        : brief.delivery?.strategy === "migrate_first"
        ? "Request saved — Highbay will migrate existing behavior to the Golden Path first."
        : brief.delivery?.state === "queued" && !hasServiceCheck(adoption)
          ? "Request saved. Design waits for the checks on this commit."
          : "Request saved.",
    );
    if (step !== "fix_tests") {
      host.onBriefAccepted(brief);
      return;
    }
    // The saved request must be mounted before moving focus out of its composer.
    flushSync(() => host.onBriefAccepted(brief));
    const heading = document.getElementById("highbay-saved-request");
    if (heading?.dataset.changeId === brief.change_id) heading.focus();
  }

  function launchPlan() {
    const team = host.getTeam();
    const guide = team?.roles.find((role) => role.role === "guide");
    const roles: ("guide" | "skeptic")[] = agentIsRunning(guide) ? ["skeptic"] : ["guide", "skeptic"];
    const options = host.agents.state.installedChoices;
    const agents = options?.agents ?? [];
    const draft = { guide: state.draft.architectChoice, skeptic: state.draft.skepticChoice };
    const overrides: AgentModels = {};
    const choices: AgentModels = {};
    for (const role of roles) {
      const saved = team?.saved_choices[role];
      const installedSaved = installedClient(agents, saved) === undefined ? undefined : saved;
      const override = draft[role];
      if (override !== undefined) overrides[role] = override;
      choices[role] = override ?? shownAgentModel(installedSaved, options?.suggested_choices[role]);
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

  async function submitDraft(
    shown: WorkspaceAdoption | undefined,
    decision?: { strategy: BoundaryChoice; importCheckOpID: string },
  ) {
    if (action !== null || !host.canAct()) return;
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
      const strategy = decision?.strategy ?? (useAdoptionStart && needsAdoptionStrategy(adoption)
        ? resolveStrategySelection(state.draft.strategy)
        : undefined);
      const attempt = markAttempted(true);
      const result = useAdoptionStart
        ? await host.request("start_repository_brief", {
          ...payload, commit: repoCommit, service, strategy, import_check_op_id: decision?.importCheckOpID,
        })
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
    importCheckOpID?: string,
  ) {
    if (startPending(state.requestActions) || !host.canAct()) return;
    const action = beginRequestAction(changeID, "start");
    if (action === undefined) return;
    const adoption = host.getAdoption();
    const check = serviceCheckStep(adoption);
    if (adoption?.next_action === "run_baseline" ||
        (check !== undefined && check !== "checking_design_dependencies" && check !== "checking_service_imports")) {
      host.adoption.beginCheckAction();
    }
    host.render();
    const result = await host.request("start_saved_repository_brief", {
      change_id: changeID,
      commit,
      service,
      strategy,
      import_check_op_id: importCheckOpID,
    });
    settleRequestAction(changeID, action, result);
    if (!result.ok) {
      host.render();
      if (result.status === 409) void host.refresh();
      return;
    }
    const short = shortCommit(commit) ?? commit;
    host.announceStatus(result.result.delivery?.state === "queued"
      ? `Request saved for commit ${short}.`
      : strategy === "migrate_first"
      ? `Started migration for commit ${short}. Your request stays queued.`
      : importCheckOpID !== undefined && result.result.delivery?.state === "sent"
      ? "Service boundary exceptions confirmed."
      : `Started design for commit ${short}.`);
    host.onBriefUpdated(result.result);
    void host.refresh();
  }

  async function sendBrief(changeID: string) {
    await notifyArchitect(changeID, () => host.request("send_brief_to_architect", { change_id: changeID }));
  }

  // continueDesign sends the notice a request or migration waits for once its
  // checks passed on commit, the commit the page shows.
  async function continueDesign(changeID: string, commit: string) {
    await notifyArchitect(changeID, () => host.request("continue_repository_design", { change_id: changeID, commit }));
  }

  // notifyArchitect runs one Architect notice the owner chose for changeID,
  // while no other action on that request waits for a reply, and rereads
  // the workspace after it, which also replaces a stale page.
  async function notifyArchitect(changeID: string, send: () => Promise<Outcome<unknown>>) {
    if (!host.canAct()) return;
    const action = beginRequestAction(changeID, "notify");
    if (action === undefined) return;
    host.render();
    const result = await send();
    settleRequestAction(changeID, action, result);
    if (result.ok) host.announceStatus("The Architect was notified.");
    host.render();
    void host.refresh();
  }

  function renderComposer(disabled: boolean, savingForRepair = false, keepImportsAt?: string): React.ReactElement {
    const saving = action !== null;
    const launch = launchPlan();
    const architect = launch.guide?.availability === "connected" ? "Architect is in your attached session" : undefined;
    const agentsState = host.agents.state;
    const adoption = host.getAdoption();
    const blocked = adoptionBlocksStart(adoption);
    const review = !state.draft.attempted && adoption?.next_action === "review_service_imports"
      ? currentServiceImports(adoption) : undefined;
    const keepReviewedImports = keepImportsAt !== undefined && keepImportsAt === review?.baseline.op_id;
    const strategyRepository = firstRequestStrategyRepository(adoption);
    const plainGo = strategyRepository?.class === "go";
    const showServiceChoice = !blocked && canStartRepositoryBrief(adoption) && needsServiceChoice(adoption);
    // While an earlier check waits for the owner's confirmation, a request
    // is saved with this commit and waits, where the server accepts one. A
    // request saved on a commit whose check the owner stopped waits for that
    // check's restart. The hint beside Save is then the form's only note.
    const stopped = stoppedCheckName(adoption);
    const waitsFor = adoption?.next_action === "confirm_check_stopped" ? "Your request will wait for confirmation."
      : baselineAwaitsCleanup(adoption) ? "Your request will wait for the baseline check."
      : stopped !== undefined ? `Your request will wait until you restart ${stopped}.`
      : adoption?.next_action === "wait_for_repository_check" && checkoutSetupStep(adoption) === "run_baseline"
        ? "Your request will wait while Highbay finishes the earlier repository check." : undefined;
    const saveOnly = checkoutSetupStep(adoption) === "fix_tests" || waitsFor !== undefined;
    const selectedStrategy = strategyRepository === undefined ? undefined : resolveStrategySelection(state.draft.strategy);
    const startNotice = state.draft.attempted || waitsFor !== undefined
      ? undefined
      : designStartNotice(adoption, { migration: selectedStrategy === "migrate_first" });
    const unavailableChoice = !state.draft.attempted && launch.unavailableRole !== undefined && launch.agents.length > 0
      ? `Choose an installed client for the ${ROLE_TITLES[launch.unavailableRole]} in Design agents.`
      : undefined;
    // A submission already on its way is checked, not sent again, so the
    // paused step adds no hint to it.
    const submitHint = waitsFor !== undefined
      ? state.draft.attempted ? undefined
        : blocked ? "You can send this draft once the project checks allow it."
        : unavailableChoice ?? waitsFor
      : blocked
      ? undefined
      : unavailableChoice ?? (saveOnly
        ? savingForRepair
          ? "After you merge the fix, start your request here."
          : "After you commit a fix for the failing tests, start your saved request."
        : undefined);
    return (
      <BriefComposer
        draft={state.draft}
        files={state.files}
        saving={saving}
        disabled={disabled || (!state.draft.attempted && (launch.unavailableRole !== undefined || blocked))}
        architect={architect}
        savingForRepair={savingForRepair}
        existingRepository={adoption?.repository.commit !== undefined}
        submitLabel={saveOnly ? "Save request" : selectedStrategy === "migrate_first" ? plainGo
          ? "Plan Goa design, then design" : "Migrate first, then design" : "Start designing"}
        submittingLabel={saveOnly ? "Saving…" : "Starting…"}
        startNotice={startNotice}
        submitHint={submitHint}
        reviewActions={review === undefined || keepReviewedImports ? undefined : (inactive) => (
          <ServiceBoundaryReview review={review} continuingRequest={false} disabled={inactive}
            outputOpen={host.adoption.isOutputOpen(review.baseline.op_id)}
            onOpenOutput={host.adoption.openOutput} onOpenFiles={host.adoption.openAffectedFiles}
            onChoose={(strategy) => void submitDraft(adoption, { strategy, importCheckOpID: review.baseline.op_id })} />
        )}
        strategySelector={strategyRepository === undefined ? undefined : (
          <div className="discover-migration-timing">
            <label><Checkbox checked={selectedStrategy === "migrate_first"}
              disabled={disabled || saving || state.draft.attempted}
              onChange={(event) => editDraft({ ...state.draft,
                strategy: event.currentTarget.checked ? "migrate_first" : "adopt_with_request" })} />
              {plainGo ? "Review a Goa design first" : "Review migration first"}</label>
            {selectedStrategy !== "migrate_first" ? null : <p>{plainGo
              ? "Highbay saves your request and prepares a separate Goa design. Feature design waits until that work is merged and you decide what to do with any legacy files."
              : "Highbay saves your request, then prepares a separate migration for you to review. Feature design waits until the migration is merged and you decide what to do with the legacy files."}</p>}
          </div>
        )}
        serviceSelector={showServiceChoice && adoption !== undefined ? (
          <ServiceChoiceSection
            mainPackages={adoption.repository.main_packages}
            value={state.draft.service}
            disabled={disabled || saving || state.draft.attempted}
            onChange={(service) => editDraft({ ...state.draft, service })}
          />
        ) : undefined}
        launchOptions={launch.agents.length > 0 ? (
          <LaunchChoicesBox
            roles={launch.roles}
            runningArchitect={agentIsRunning(launch.guide)}
            choices={launch.choices}
            agents={agentsState.options?.agents ?? null}
            onChoice={(role, choice) => editDraft(role === "guide"
              ? { ...state.draft, architectChoice: choice } : { ...state.draft, skepticChoice: choice })}
            onOpen={host.agents.loadPickerOptions}
            onRefresh={host.agents.refreshPickerOptions}
            onModels={host.agents.openModels}
            refreshing={agentsState.refreshingOptions}
            refreshError={agentsState.optionsError}
          />
        ) : launch.unavailableRole !== undefined ? (
          <AgentDiscoveryNotice
            checking={agentsState.waitingForInstalledChoices}
            error={agentsState.installedChoicesError}
            onRefresh={() => void host.agents.refreshInstalledChoices()}
          />
        ) : null}
        message={state.draftMessage}
        onWords={(words) => editDraft({ ...state.draft, words })}
        onFiles={(next, missingNames) => {
          state.files = next;
          editDraft({ ...state.draft, fileNames: [...next.map((file) => file.name), ...missingNames] });
        }}
        onSubmit={() => void submitDraft(adoption, keepReviewedImports ? { strategy: "leave_as_is", importCheckOpID: keepImportsAt } : undefined)}
      />
    );
  }

  // projectComposer preserves editing when migration temporarily holds a draft.
  function projectComposer(workspace: WorkspaceOverview, disabled: boolean) {
    const canEditOnly = workspace.migration !== undefined;
    const repairInProgress = baselineRepairUnderway(workspace.test_repair, workspace.adoption) !== undefined;
    return (keepImportsAt?: string) => renderComposer(disabled || canEditOnly, repairInProgress, keepImportsAt);
  }

  return {
    state,
    hasUnsavedDraft,
    clearRequestErrors,
    setSavedServiceChoice,
    setSavedStrategyChoice,
    recoverDraft,
    startSavedBrief,
    sendBrief,
    continueDesign,
    renderComposer,
    projectComposer,
  };
}

export type BriefController = ReturnType<typeof createBriefController>;
