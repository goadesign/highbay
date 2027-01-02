// Brief draft persistence, recovery, submission, and composer rendering for /views.
import React from "react";
import { flushSync } from "react-dom";
import { draftKey } from "./browser-storage";
import { type BriefDraft, briefSubmission, clearBriefDraft, newBriefDraft, restoreBriefDraft, storeBriefDraft } from "./features/brief/brief-model";
import { BriefComposer } from "./features/brief/brief-composer";
import { ServiceBoundaryReview, ServiceChoiceSection } from "./features/project/adoption-panel";
import type { RequestSendStatus } from "./features/project/discover-opening";
import { AgentDiscoveryNotice, Checkbox, LaunchChoicesBox, LinkButton } from "./ui";
import {
  adoptionBlocksStart, boundaryReviewKey, canStartRepositoryBrief, checkoutSetupStep, currentServiceImports,
  firstRequestStrategyRepository,
  hasServiceCheck, needsAdoptionStrategy, needsServiceChoice, resolveServiceSelection, resolveStrategySelection,
  serviceCheckStep, shortCommit, continueError, type AdoptionService, type AdoptionStrategy, type BoundaryChoice,
  type BriefProgress, type SavedBriefProgress, type StartState,
} from "./domain/adoption";
import type { WorkspaceAddress } from "./domain/journey";
import { designStartNotice } from "./domain/start-notice";
import { migrationHoldsComposer } from "./domain/migration";
import { checkoutOwnerStep, checkRecoveryOffered } from "./domain/checkout-recovery";
import { agentIsRunning, installedClient, shownAgentModel, type AgentModels } from "./domain/launch-choices";
import { ROLE_TITLES } from "./domain/roles";
import { baselineRepairUnderway } from "./domain/test-repair";
import { replyUnconfirmed, type Failure, type Outcome } from "./transport";
import type { BriefDelivery, SubmittedBrief, TeamSnapshot, WorkspaceAdoption, WorkspaceOverview } from "./types";
import type { AdoptionController } from "./workspace-adoption-controller";
import type { AgentsController } from "./workspace-agents-controller";
import type { WorkspaceRequest } from "./workspace-route";

export interface BriefControllerHost {
  draftScope: string;
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  // rereadAfterAction reads the workspace again after an action's reply, to
  // settle that action. It answers true when the page shows that read,
  // "outdated" when the server answered but its parts changed between them
  // (the page reads them again), and false when the read failed or the
  // session ended.
  rereadAfterAction: () => Promise<boolean | "outdated">;
  render: () => void;
  canAct: () => boolean;
  needsReload: () => boolean;
  // visit names the page the person has open; it changes whenever they open
  // another page. A reply announces its success only on the visit that
  // pressed its action.
  visit: () => number;
  announceStatus: (text: string) => void;
  onBriefAccepted: (brief: SubmittedBrief) => void;
  onBriefUpdated: (brief: SubmittedBrief) => void;
  getTeam: () => TeamSnapshot | undefined;
  getAdoption: () => WorkspaceAdoption | undefined;
  getMigrationRecovery?: () => WorkspaceAdoption | undefined;
  adoption: AdoptionController;
  agents: AgentsController;
}

// RequestAction is the owner's Start or Architect notice for one saved
// request: pending until the server replies and the workspace read after the
// reply returns, then the error a failed reply leaves. A request has at most
// one; a successful reply, or a refusal that leaves no error, removes it.
export interface RequestAction {
  step: "start" | "notify";
  progress?: SavedBriefProgress;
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

// startError is the error the server returned for changeID's last Start,
// or null when that Start has none.
export function startError(actions: RequestActions, changeID: string | undefined): string | null {
  const action = changeID === undefined ? undefined : actions.get(changeID);
  return action?.step === "start" ? action.error : null;
}

// startProgress returns the submitted SavedBriefProgress while changeID's
// start/plan action is pending, so dual-choice views mark only the clicked button busy.
export function startProgress(actions: RequestActions, changeID: string | undefined): SavedBriefProgress | undefined {
  const action = changeID === undefined ? undefined : actions.get(changeID);
  return action?.step === "start" && action.pending ? action.progress : undefined;
}

// ComposerSubmissionDecision is the single UI decision shared by the
// new-request composer's button label, hint, emphasis, and submitted progress
// so what the person sees and what Highbay authorizes never disagree.
interface ComposerSubmissionDecision {
  progress: BriefProgress;
  label: string;
  submittingLabel: string;
  hint?: string;
  planningOnFailed: boolean;
  saveOnly: boolean;
  // canPlanAlongside reports that Plan change is admitted beside Start (or
  // beneath ServiceBoundaryReview) on the current first-use checkout.
  canPlanAlongside: boolean;
}

// ShownReview is the service import review the request form showed when the
// person pressed a choice: its boundaryReviewKey, and whether Start kept the
// review's exceptions, as after Discover's Request a change, rather than the
// review showing its own choices.
interface ShownReview {
  key: string;
  kept: boolean;
}

// ComposerChoices is what the request form showed when the person pressed one
// of its choices: the decision behind its buttons, the first button's
// emphasis, and the import review, if any. The form's own send keeps them
// until its reply, so checks that change meanwhile never move, relabel or
// restyle the pressed choice, and a review that ends or is replaced meanwhile
// takes everything it added with it.
interface ComposerChoices {
  submission: ComposerSubmissionDecision;
  variant: "primary" | "secondary";
  review: ShownReview | undefined;
}

// composerSubmissionDecision resolves how far a new repository request can
// advance from the observed checkout setup and selected adoption strategy.
function composerSubmissionDecision(
  adoption: WorkspaceAdoption | undefined,
  strategy: AdoptionStrategy | undefined,
  migrationHolds: boolean,
): ComposerSubmissionDecision {
  const strategyRepository = migrationHolds ? undefined : firstRequestStrategyRepository(adoption);
  const selectedStrategy = strategyRepository === undefined ? undefined : resolveStrategySelection(strategy);
  const plainGo = strategyRepository?.class === "go";
  const ownerStep = adoption === undefined ? undefined : checkoutOwnerStep(adoption);
  const failedBaseline = checkoutSetupStep(adoption) === "fix_tests";
  if (ownerStep !== undefined || adoption?.next_action === "wait_for_repository_check" ||
    (failedBaseline && (adoption?.next_action !== "fix_tests" || selectedStrategy === "migrate_first"))) {
    const hint = ownerStep !== undefined
      ? `Saves your request only. Start it after you ${ownerStep}.`
      : adoption?.next_action === "wait_for_repository_check"
        ? "Saves your request only. Start it once the earlier check finishes."
        : plainGo
          ? "Saves your request only. Start the Goa design once tests pass."
          : "Saves your request only. Start migration once tests pass.";
    return {
      progress: "save",
      label: "Save request",
      submittingLabel: "Saving…",
      hint,
      planningOnFailed: false,
      saveOnly: true,
      canPlanAlongside: false,
    };
  }
  if (adoption?.next_action === "fix_tests" && !migrationHolds) {
    return {
      progress: "plan",
      label: "Plan change",
      submittingLabel: "Planning…",
      planningOnFailed: true,
      saveOnly: false,
      canPlanAlongside: false,
    };
  }
  const rerunWaiting = adoption?.next_action === "wait_for_baseline" && adoption.previous_baseline !== undefined;
  const canPlanAlongside = !migrationHolds &&
    adoption !== undefined &&
    canStartRepositoryBrief(adoption) &&
    !adoptionBlocksStart(adoption) &&
    !rerunWaiting &&
    selectedStrategy !== "migrate_first";
  return {
    progress: "start",
    label: selectedStrategy === "migrate_first"
      ? plainGo ? "Start Goa design" : "Migrate first, then design"
      : "Start designing",
    submittingLabel: "Starting…",
    planningOnFailed: false,
    saveOnly: false,
    canPlanAlongside,
  };
}

// planDeliveryAnnouncement maps the returned delivery state of a Plan change
// call to one truthful live-region announcement across both the composer and
// saved-request paths. Only a confirmed "sent" delivery reports that the
// Architect was notified; states that Plan never produces return undefined on
// an already-saved request so no false announcement fires.
function planDeliveryAnnouncement(
  delivery: BriefDelivery | undefined,
  created: boolean,
): string | undefined {
  const deliveryState: BriefDelivery["state"] | undefined = delivery?.state;
  switch (deliveryState) {
    case "sent":
      return "The Architect was notified.";
    case "sending":
      return created ? "Request saved. Notifying the Architect." : "Notifying the Architect.";
    case "retry":
      return created
        ? "Request saved. Highbay couldn’t confirm the Architect notice."
        : "Highbay couldn’t confirm the Architect notice.";
    case "saved":
    case "queued":
    case undefined:
      return created ? "Request saved." : undefined;
  }
}

// openRequestForm opens Work with the cursor in the form for a new request.
export function openRequestForm(onNavigate: (address: WorkspaceAddress) => void) {
  onNavigate({ kind: "project" });
  window.requestAnimationFrame(() => {
    const field = document.querySelector("textarea[name=brief]");
    if (field instanceof HTMLTextAreaElement) field.focus();
  });
}

export function createBriefController(host: BriefControllerHost) {
  const storageKey = draftKey(host.draftScope, "request");
  const state = {
    draft: restoreBriefDraft(storageKey),
    files: [] as File[],
    draftMessage: null as { text: string; tone: "warning" | "status" | "error" } | null,
    requestActions: new Map<string, RequestAction>(),
    savedServiceChoices: {} as Record<string, AdoptionService>,
    savedStrategyChoices: {} as Record<string, AdoptionStrategy>,
  };

  function hasUnsavedDraft(): boolean {
    return state.draft.words.length > 0 || state.draft.fileNames.length > 0;
  }

  // planningDraftReady reports whether the composer on a failed baseline is
  // ready to submit early planning (valid text typed, non-migration, not
  // blocked), so Plan change takes primary emphasis and View test results
  // shifts cleanly to secondary without moving controls.
  function planningDraftReady(workspace: WorkspaceOverview): boolean {
    const adoption = workspace.adoption;
    if (adoption === undefined || adoptionBlocksStart(adoption) || host.needsReload()) return false;
    const decision = composerSubmissionDecision(adoption, state.draft.strategy, migrationHoldsComposer(workspace));
    if (!decision.planningOnFailed) return false;
    if (state.draft.attempted || state.draft.words.trim() === "" || state.files.length < state.draft.fileNames.length) return false;
    return launchPlan().unavailableRole === undefined;
  }

  // Reopening must restore this request's exact key and words. A prior
  // uncertain submission also needs its attempted marker for lookup.
  function briefDraftAtRisk() {
    const saved = restoreBriefDraft(storageKey);
    const same = saved.key === state.draft.key && saved.words === state.draft.words;
    return {
      words: same ? "" : state.draft.words,
      checkRequest: state.draft.attempted && (!same || !saved.attempted),
    };
  }

  // clearRequestErrors drops the failed replies when the person opens another
  // page; actions still waiting for a reply stay.
  function clearRequestErrors() {
    for (const [changeID, action] of state.requestActions) {
      if (!action.pending) state.requestActions.delete(changeID);
    }
  }

  // settleAfterReread rereads the workspace after action's reply, then
  // settles the action, so the page never offers it again on what it showed
  // before the reply. settle turns a failed reply into the error it leaves,
  // knowing whether the server answered the reread.
  async function settleAfterReread(
    changeID: string, action: RequestAction, result: Outcome<unknown>,
    settle: (failure: Failure, reread: boolean) => string | null = (failure) => failure.message,
  ) {
    const reread = await host.rereadAfterAction();
    settleRequestAction(changeID, action, result.ok ? null : settle(result, reread !== false));
    host.render();
  }

  // beginRequestAction records step as changeID's pending action, unless
  // that request already waits for a reply.
  function beginRequestAction(
    changeID: string, step: RequestAction["step"], progress?: SavedBriefProgress,
  ): RequestAction | undefined {
    if (state.requestActions.get(changeID)?.pending === true) return undefined;
    const action: RequestAction = { step, progress, pending: true, error: null };
    state.requestActions.set(changeID, action);
    return action;
  }

  // settleRequestAction keeps the error a failed reply leaves on changeID and
  // removes the action when it leaves none.
  function settleRequestAction(changeID: string, action: RequestAction, error: string | null) {
    action.pending = false;
    if (error === null) state.requestActions.delete(changeID);
    else action.error = error;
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

  function acceptBrief(brief: SubmittedBrief, announcement: string | undefined) {
    clearBriefDraft(storageKey, state.draft);
    state.draft = newBriefDraft();
    state.files = [];
    state.draftMessage = null;
    if (announcement !== undefined) host.announceStatus(announcement);
    // The request must be mounted before focus can leave the composer.
    flushSync(() => host.onBriefAccepted(brief));
    const original = document.getElementById("highbay-saved-request");
    const stage = document.getElementById("highbay-workspace-view");
    const heading = original?.dataset.changeId === brief.change_id
      ? original : stage?.querySelector<HTMLElement>("main h1[tabindex]");
    heading?.focus();
  }

  // savedBriefAnnouncement describes the accepted request using its delivery
  // state, including when it has to wait for a step the new page will show.
  function savedBriefAnnouncement(brief: SubmittedBrief, progress: BriefProgress | undefined): string | undefined {
    const adoption = host.getAdoption();
    const step = checkoutSetupStep(adoption);
    // A request saved behind a step of the checkout opens on its own page,
    // which names that step and its next action as they are once it loads:
    // failing tests, a cleanup, a confirmation, a stop, a failed check or an
    // earlier check. The announcement says only what happened, and predicts
    // nothing from the page as it was before the save.
    const held = brief.delivery?.state === "saved" || step === "fix_tests" ||
      (adoption !== undefined && checkoutOwnerStep(adoption) !== undefined) ||
      adoption?.next_action === "wait_for_repository_check";
    return progress === "plan" || brief.delivery?.planning === true
      ? planDeliveryAnnouncement(brief.delivery, true)
      : brief.delivery?.state === "retry"
      ? "Request saved. Highbay couldn’t confirm the Architect notice."
      : held ? "Request saved."
      : brief.delivery?.strategy === "migrate_first"
      ? adoption?.repository?.class === "go"
        ? "Request saved — Highbay will prepare a separate Goa design first."
        : "Request saved — Highbay will migrate existing behavior to the Golden Path first."
      : brief.delivery?.state === "queued" && !hasServiceCheck(adoption)
        ? "Request saved. Design waits for the checks on this commit."
        : "Request saved.";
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
  // action is the form's own request in flight: a check of a send whose reply
  // was lost, or a send with the pressed progress and the choices the form
  // showed. It ends with the request.
  let action: { kind: "check" } | { kind: "submit"; progress: BriefProgress; choices: ComposerChoices } | null = null;
  // Signing in and Check saved request can overlap. Only the newest read of
  // this attempt may open the saved request or make it editable again.
  let recovery = 0;
  async function recoverDraft() {
    const draft = state.draft;
    if (action?.kind === "submit" || !draft.attempted) return;
    const read = ++recovery;
    const result = await host.request("recover_brief_submission", { submission_key: draft.key });
    if (read !== recovery || state.draft !== draft) return;
    if (!result.ok) state.draftMessage = { text: "Still couldn’t check whether this request was saved.", tone: "warning" };
    else if (result.result.submission.type === "saved") {
      acceptBrief(result.result.submission.value, "Request was already saved.");
    }
    else {
      // An empty lookup proves only that nothing is saved yet, not that the
      // send never left: the message says what Highbay knows.
      state.draftMessage = { text: "No saved request found. Your draft is still here.", tone: "status" };
      markAttempted(false);
    }
  }

  async function submitDraft(
    shown: WorkspaceAdoption | undefined,
    choices: ComposerChoices,
    progress: BriefProgress,
    decision?: { strategy: BoundaryChoice; importCheckOpID: string },
  ) {
    if (action !== null || !host.canAct() || (!state.draft.attempted && host.needsReload())) return;
    const adoption = host.getAdoption();
    const reviewStep = adoption?.next_action === "review_service_imports";
    // Only authorize the commit, action, and exact boundary check shown with
    // this button. Plan during import review carries no boundary decision or
    // check ID; Start during import review requires both. Checking a previous
    // submission never starts design or answers a review.
    if (!state.draft.attempted && (
      adoptionBlocksStart(adoption) || shown?.repository.commit !== adoption?.repository.commit ||
      shown?.next_action !== adoption?.next_action ||
      (reviewStep && progress !== "plan" && decision === undefined) ||
      ((!reviewStep || progress === "plan") && decision !== undefined) ||
      (decision !== undefined && decision.importCheckOpID !== adoption?.baseline?.op_id)
    )) return;
    action = state.draft.attempted ? { kind: "check" } : { kind: "submit", progress, choices };
    state.draftMessage = null;
    host.render();
    try {
      if (action.kind === "check") {
        await recoverDraft();
        return;
      }
      if (state.draft.words.trim() === "") return;
      if (state.files.length < state.draft.fileNames.length) {
        state.draftMessage = { text: "Attach the selected files again or remove them before starting.", tone: "error" };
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
      const strategy = progress === "plan"
        ? (useAdoptionStart && needsAdoptionStrategy(adoption) ? "adopt_with_request" : undefined)
        : (decision?.strategy ?? (useAdoptionStart && needsAdoptionStrategy(adoption)
          ? resolveStrategySelection(state.draft.strategy)
          : undefined));
      if (host.needsReload()) return;
      const attempt = markAttempted(true);
      const result = useAdoptionStart
        ? await host.request("start_repository_brief", {
          ...payload, commit: repoCommit, progress, service, strategy, import_check_op_id: decision?.importCheckOpID,
        })
        : await host.request("submit_brief", payload);
      if (state.draft !== attempt) return;
      if (result.ok) {
        acceptBrief(result.result, savedBriefAnnouncement(result.result, useAdoptionStart ? progress : undefined));
      } else if (!replyUnconfirmed(result) && result.kind !== "session" && result.kind !== "reload") {
        state.draftMessage = { text: `Highbay couldn’t accept this request: ${result.message}`, tone: "error" };
        markAttempted(false);
        if (result.status === 409) void host.refresh();
      }
    } catch {
      state.draftMessage = { text: "A selected file could not be read. Remove it and attach it again.", tone: "error" };
    } finally {
      action = null;
      host.render();
    }
  }

  // sendUncertain is true when this draft may already have been sent and this
  // page has no send of it in flight: after a reopen or a lost reply, the form
  // checks the saved request instead of sending it again.
  function sendUncertain(): boolean {
    return state.draft.attempted && action?.kind !== "submit";
  }

  // draftMessage names the unresolved submission even after a page reload,
  // when the saved attempt survives without the original transport response.
  function draftMessage() {
    return state.draftMessage ?? (sendUncertain()
      ? { text: "Highbay didn’t get a reply. Your request may already be saved.", tone: "warning" as const } : null);
  }

  // requestSendStatus tells the page holding the form whether its request is
  // unsettled (a send waits for its reply, or its reply was lost and the
  // person has not checked it yet) and gives the form's message. clearMessage
  // drops that message when the person moves on to another choice.
  function requestSendStatus(): RequestSendStatus {
    return {
      unsettled: action?.kind === "submit" || sendUncertain(),
      message: state.draftMessage?.text ?? null,
      clearMessage: () => {
        state.draftMessage = null;
        host.render();
      },
    };
  }

  async function startSavedBrief(
    changeID: string,
    commit: string,
    service: AdoptionService | undefined,
    strategy: AdoptionStrategy | undefined,
    progress: SavedBriefProgress,
    importCheckOpID?: string,
  ) {
    if (startPending(state.requestActions) || !host.canAct() || host.needsReload()) return;
    const action = beginRequestAction(changeID, "start", progress);
    if (action === undefined) return;
    const adoption = host.getAdoption() ?? host.getMigrationRecovery?.();
    const check = serviceCheckStep(adoption);
    if (progress === "start" && (adoption?.next_action === "run_baseline" ||
        (check !== undefined && check !== "checking_design_dependencies" && check !== "checking_service_imports"))) {
      host.adoption.beginCheckAction();
    }
    const visit = host.visit();
    host.render();
    const result = await host.request("start_saved_repository_brief", {
      change_id: changeID,
      commit,
      progress,
      service,
      strategy,
      import_check_op_id: importCheckOpID,
    });
    if (!result.ok) {
      if (replyUnconfirmed(result)) {
        await settleAfterReread(changeID, action, result, (_failure, reread) => reread ? null
          : "Highbay couldn’t check whether the saved request started. Check the current request before trying again.");
        return;
      }
      // A conflict means the request or the checkout changed: Start stays
      // pending until the page shows that change.
      if (result.status === 409) {
        await settleAfterReread(changeID, action, result);
        return;
      }
      settleRequestAction(changeID, action, result.message);
      host.render();
      return;
    }
    const short = shortCommit(commit) ?? commit;
    const deliveryState = result.result.delivery?.state;
    const plainGo = adoption?.repository?.class === "go";
    const savedAnnouncement = progress === "plan"
      ? planDeliveryAnnouncement(result.result.delivery, false)
      : deliveryState === "saved"
      ? `Request saved for commit ${short}.`
      : deliveryState === "queued"
      ? strategy === "migrate_first"
        ? plainGo
          ? `Goa design waits for the checks on commit ${short}.`
          : `Migration waits for the checks on commit ${short}.`
        : `Design waits for the checks on commit ${short}.`
      : deliveryState === "retry"
      ? "Highbay couldn’t confirm the Architect notice."
      : strategy === "migrate_first"
      ? plainGo
        ? `Started Goa design for commit ${short}. Your request waits until it merges.`
        : `Started migration for commit ${short}. Your request waits until it merges.`
      : importCheckOpID !== undefined && deliveryState === "sent"
      ? "Service boundary exceptions confirmed."
      : `Started design for commit ${short}.`;
    if (host.visit() === visit && savedAnnouncement !== undefined) host.announceStatus(savedAnnouncement);
    host.onBriefUpdated(result.result);
    await settleAfterReread(changeID, action, result);
  }

  async function sendBrief(changeID: string) {
    await notifyArchitect(changeID, () => host.request("send_brief_to_architect", { change_id: changeID }));
  }

  // continueDesign sends the notice a request or migration waits for once its
  // checks passed on commit, the commit the page shows. A refusal of a page
  // that no longer matched leaves no error once the page shows the current
  // step (continueError).
  async function continueDesign(changeID: string, commit: string) {
    await notifyArchitect(changeID, () => host.request("continue_repository_design", { change_id: changeID, commit }),
      continueError);
  }

  // notifyArchitect runs one Architect notice the owner chose for changeID,
  // while no other action on that request waits for a reply, and rereads
  // the workspace after it, which also replaces a stale page. The notice
  // stays pending until that reread returns, so the page never offers the
  // action the reply just used. settle turns a failed reply into the error it
  // leaves.
  async function notifyArchitect(
    changeID: string, send: () => Promise<Outcome<unknown>>,
    settle?: (failure: Failure, reread: boolean) => string | null,
  ) {
    if (!host.canAct() || host.needsReload()) return;
    const action = beginRequestAction(changeID, "notify");
    if (action === undefined) return;
    const visit = host.visit();
    host.render();
    const result = await send();
    if (result.ok && host.visit() === visit) host.announceStatus("The Architect was notified.");
    await settleAfterReread(changeID, action, result, settle);
  }

  // renderComposer builds the request form for the workspace. While a
  // migration runs, the person can still edit a draft but not send it, and
  // the hint beside Save says what ends that hold. The choice to migrate
  // first hides meanwhile, since the running migration takes its place; the
  // draft keeps the choice for when the migration ends.
  // keepImportsAt names the service import check the person already
  // reviewed on Discover's opening.
  function renderComposer(
    workspace: WorkspaceOverview, pageDisabled: boolean, keepImportsAt?: string,
  ): React.ReactElement {
    const migrationHolds = migrationHoldsComposer(workspace);
    const disabled = pageDisabled || migrationHolds;
    const adoption = workspace.adoption;
    const savingForRepair = baselineRepairUnderway(workspace.test_repair, adoption) !== undefined;
    const saving = action !== null;
    // While the page's own send waits for its reply, the form keeps the
    // choices as the person pressed them, with the pressed one busy; notices,
    // evidence and checks stay current.
    const sending = action?.kind === "submit" ? action : undefined;
    const pressed = sending?.choices;
    const uncertainSend = sendUncertain();
    const launch = launchPlan();
    const architect = launch.guide?.availability === "connected" ? "Architect is in your attached session" : undefined;
    const agentsState = host.agents.state;
    const blocked = adoptionBlocksStart(adoption);
    // While its send waits, the form shows only the review it was pressed
    // under, and only while that review is the live one. A review that ended,
    // or another one on a moved commit or from a new check, shows as no
    // review.
    const liveReview = currentServiceImports(adoption);
    const review = uncertainSend || liveReview === undefined ? undefined
      : pressed !== undefined
        ? pressed.review?.key === boundaryReviewKey(liveReview) ? liveReview : undefined
        : adoption?.next_action === "review_service_imports" ? liveReview : undefined;
    const strategyRepository = migrationHolds ? undefined : firstRequestStrategyRepository(adoption);
    const plainGo = strategyRepository?.class === "go";
    const showServiceChoice = !blocked && canStartRepositoryBrief(adoption) && needsServiceChoice(adoption);
    const ownerStep = adoption === undefined ? undefined : checkoutOwnerStep(adoption);
    const selectedStrategy = strategyRepository === undefined ? undefined : resolveStrategySelection(state.draft.strategy);
    const submission = pressed?.submission ?? composerSubmissionDecision(adoption, state.draft.strategy, migrationHolds);
    // Start keeps the review's exceptions once the person chose to on
    // Discover's opening; while a send waits, as the form showed when pressed.
    const keepReviewedImports = review !== undefined && submission.progress === "start" &&
      (pressed !== undefined ? pressed.review?.kept === true : keepImportsAt === review.baseline.op_id);
    // The review's own choices replace the form's plain ones. A Plan change
    // pressed beside them keeps that place until its reply, even after the
    // review leaves, so it keeps its node and focus; a Start pressed among
    // them leaves with them, and the main choice shows its send busy.
    const heldBesideReview = sending?.progress === "plan" && pressed?.review?.kept === false;
    const reviewPlacement = (review !== undefined && !keepReviewedImports) || heldBesideReview;
    const keepCount = review?.findings.total ?? 0;
    const submitLabel = keepReviewedImports
      ? keepCount === 1 ? "Keep exception and start design" : "Keep exceptions and start design"
      : submission.label;
    // keepNotice says what keeping the exceptions lets Highbay run before
    // design: the dependency check while it has no result, else nothing.
    const keepNotice = designStartNotice(adoption);
    const startNotice: React.ReactNode = uncertainSend || submission.saveOnly || submission.planningOnFailed || migrationHolds ||
      (heldBesideReview && review === undefined)
      ? undefined
      : keepReviewedImports && review !== undefined
        ? <>
          Starting design keeps {keepCount === 1 ? "this boundary exception" : `these ${keepCount} boundary exceptions`} on
          commit <code title={review.baseline.commit}>{shortCommit(review.baseline.commit)}</code> and blocks new violations.
          {keepNotice === undefined ? null : <> {keepNotice}</>}
        </>
        : designStartNotice(adoption, { migration: selectedStrategy === "migrate_first" });
    const startNoticeAction = keepReviewedImports && review !== undefined ? (
      <LinkButton variant="text" onClick={(event) => host.adoption.openAffectedFiles({
        kind: "imports", opID: review.baseline.op_id, commit: review.baseline.commit,
        opening: { kind: "list" }, opener: event.currentTarget,
      })}>Review affected files</LinkButton>
    ) : undefined;
    const secondaryPlan = uncertainSend || !submission.canPlanAlongside ? undefined : {
      label: "Plan change",
      submittingLabel: "Planning…",
      note: review !== undefined
        ? review.findings.total === 1
          ? "Planning leaves this exception undecided."
          : "Planning leaves these exceptions undecided."
        : startNotice !== undefined
          ? "Plan change lets the Architect outline the scope now without running checks or starting design."
          : "Plan change lets the Architect outline the scope first without starting design.",
      onSubmit: () => void submitDraft(adoption, choices, "plan"),
    };
    const reviewChoiceLabels: readonly string[] | undefined = review === undefined || keepReviewedImports ? undefined
      : review.findings.migration.type === "available"
        ? ["Keep and start design", "Fix imports first"]
        : ["Keep and start design"];
    const unavailableChoice = !state.draft.attempted && launch.unavailableRole !== undefined && launch.agents.length > 0
      ? `Choose an installed client for the ${ROLE_TITLES[launch.unavailableRole]} in Design agents.`
      : undefined;
    // While a migration runs, the hint beside Save names only what ends it:
    // stopping the migration, where Highbay still allows it, or the end of
    // the migration. A stopped migration no longer holds the form.
    const migrationHint = !migrationHolds || workspace.migration === undefined ? undefined : workspace.migration.can_stop
      ? "You can send this draft once you stop the migration or it finishes."
      : "You can send this draft once the migration finishes.";
    // A submission already on its way is checked, not sent again, so the
    // paused step adds no hint to it.
    const checkBlocked = ownerStep !== undefined || adoption?.next_action === "wait_for_repository_check";
    const submitHint = migrationHint ?? (state.draft.attempted
      ? undefined
      : blocked
      ? checkBlocked ? "You can send this draft once the project checks allow it." : undefined
      : unavailableChoice ?? submission.hint);
    const submitVariant = pressed?.variant ?? (submission.planningOnFailed
      ? planningDraftReady(workspace) ? "primary" : "secondary"
      : checkRecoveryOffered(workspace) ? "secondary" : "primary");
    const choices: ComposerChoices = {
      submission, variant: submitVariant,
      review: review === undefined ? undefined : { key: boundaryReviewKey(review), kept: keepReviewedImports },
    };
    const message = draftMessage();
    return (
      <BriefComposer
        draft={state.draft}
        files={state.files}
        saving={saving}
        submittingProgress={action === null ? null : action.kind === "check" ? "check" : action.progress}
        uncertainSend={uncertainSend}
        disabled={disabled || (!state.draft.attempted && (host.needsReload() || launch.unavailableRole !== undefined || blocked))}
        architect={architect}
        savingForRepair={savingForRepair}
        existingRepository={adoption?.repository.commit !== undefined}
        primaryProgress={submission.progress}
        submitLabel={submitLabel}
        submitVariant={submitVariant}
        submittingLabel={submission.submittingLabel}
        secondaryPlan={secondaryPlan}
        startNotice={startNotice}
        startNoticeAction={startNoticeAction}
        submitHint={host.needsReload() && !state.draft.attempted ? "Reload before sending this request." : submitHint}
        reviewChoiceLabels={reviewChoiceLabels}
        reviewActions={!reviewPlacement ? undefined : (inactive, starting, recoverFocus) => review === undefined ? null : (
          <ServiceBoundaryReview ref={recoverFocus} review={review} continuingRequest={false} disabled={inactive}
            starting={starting}
            outputOpen={host.adoption.isOutputOpen(review.baseline.op_id)}
            onOpenOutput={host.adoption.openOutput} onOpenFiles={host.adoption.openAffectedFiles}
            onChoose={(strategy) => void submitDraft(adoption, choices, "start", { strategy, importCheckOpID: review.baseline.op_id })} />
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
        message={message?.text ?? null}
        messageTone={message?.tone}
        onWords={(words) => editDraft({ ...state.draft, words })}
        onFiles={(next, missingNames) => {
          state.files = next;
          editDraft({ ...state.draft, fileNames: [...next.map((file) => file.name), ...missingNames] });
        }}
        onSubmit={() => void submitDraft(
          adoption,
          choices,
          submission.progress,
          keepReviewedImports && review !== undefined
            ? { strategy: "leave_as_is", importCheckOpID: review.baseline.op_id } : undefined,
        )}
      />
    );
  }

  return {
    state,
    hasUnsavedDraft,
    planningDraftReady,
    briefDraftAtRisk,
    clearRequestErrors,
    setSavedServiceChoice,
    setSavedStrategyChoice,
    recoverDraft,
    requestSendStatus,
    startSavedBrief,
    sendBrief,
    continueDesign,
    renderComposer,
  };
}

export type BriefController = ReturnType<typeof createBriefController>;
