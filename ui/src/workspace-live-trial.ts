// Try it live reads and actions shared by the workspace companion controller:
// the running app, the model for its next start, the unsent request and model
// edits, and the start whose result the live target does not show yet.
import type { VerdictAddress } from "./domain/journey";
import type { LiveTrialDraft, LiveTrialOperation, LiveTrialStart, TrialModelDraft } from "./features/verdict/live-trial-panel";
import type { CannotStartResult } from "./features/verdict/verdict-view";
import { replyUnconfirmed } from "./transport";
import type { LiveTargetStatus, ModelConnection, Operations } from "./types";
import type { WorkspaceRequest } from "./workspace-route";

// TrialStartPress is one press of Start locally for commit. observed is the
// live target when the press settled: once a later read differs, the live
// target says what is happening and the refusal or lost reply is over.
export type TrialStartPress = LiveTrialStart & { commit: string; observed: string };

// liveTargetFacts writes what one read says about the running app, so two
// reads can be compared. Drafted prompt wording is not part of its state.
function liveTargetFacts(live: LiveTargetStatus | undefined): string {
  return JSON.stringify(live?.live_target ?? null, (key, value: unknown) => key === "prompts" ? undefined : value);
}

// LiveTrialState holds the Try it live fields on companion.state.
export interface LiveTrialState {
  trialCommit: string | undefined;
  trialLive: LiveTargetStatus | undefined;
  trialModel: ModelConnection | undefined;
  trialReadError: string | undefined;
  trialActionError: string | undefined;
  trialNotice: string | undefined;
  // trialPending is the action, other than Start, whose reply is due.
  trialPending: LiveTrialOperation | undefined;
  // trialStart is the latest press of Start locally while the live target
  // does not yet show what it did. It names its own commit, so opening
  // another result meanwhile neither shows nor forgets it.
  trialStart: TrialStartPress | undefined;
  trialDraftCommit: string | undefined;
  trialDraft: LiveTrialDraft;
}

// LiveTrialHost provides the transport, refresh, and render callbacks from the workspace shell.
interface LiveTrialHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
}

// cannotStartResult explains a result that isn't of the open build's current
// version, and links the one that is: its result, or the build until it has one.
export function cannotStartResult(buildOpen: boolean, current: VerdictAddress | undefined): CannotStartResult {
  if (!buildOpen) {
    return {
      reason: "This build has ended, so this result can’t be started.",
      next: { label: "Open Work", address: { kind: "project" } },
    };
  }
  return {
    reason: "This result is from an earlier version of the build, so it can’t be started.",
    next: current === undefined ? { label: "Open build", address: { kind: "build" } }
      : { label: "Open current result", address: { ...current, tab: "try" } },
  };
}

// emptyLiveTrial is the state before any result's tab was opened.
export function emptyLiveTrial(): LiveTrialState {
  return {
    trialCommit: undefined,
    trialLive: undefined,
    trialModel: undefined,
    trialReadError: undefined,
    trialActionError: undefined,
    trialNotice: undefined,
    trialPending: undefined,
    trialStart: undefined,
    trialDraftCommit: undefined,
    trialDraft: { serviceKey: "", words: "", modelDraft: null },
  };
}

// createLiveTrialActions creates the tab's read, its draft edits, and its
// actions, backed by the shared companion state object.
export function createLiveTrialActions(state: LiveTrialState, host: LiveTrialHost) {
  // resetLiveTrial forgets the tab when the session ends. An action whose
  // reply is still due keeps the other buttons closed until it settles.
  function resetLiveTrial() {
    Object.assign(state, { ...emptyLiveTrial(), trialPending: state.trialPending });
  }

  function trialDraftFor(candidateCommit: string): LiveTrialDraft {
    if (state.trialDraftCommit !== candidateCommit) {
      return { serviceKey: "", words: "", modelDraft: null };
    }
    return state.trialDraft;
  }

  function setTrialDraft(candidateCommit: string, patch: Partial<LiveTrialDraft>) {
    const base = trialDraftFor(candidateCommit);
    state.trialDraftCommit = candidateCommit;
    state.trialDraft = { ...base, ...patch };
    host.render();
  }

  // refreshLiveTrial reads the observed live target and saved model config only
  // when the Validate "Try it live" tab is active; it never starts a server and
  // keeps prior action errors separate from read errors.
  async function refreshLiveTrial(candidateCommit: string | undefined, signal: AbortSignal): Promise<boolean> {
    if (candidateCommit === undefined) {
      return true;
    }
    if (state.trialCommit !== candidateCommit) {
      state.trialCommit = candidateCommit;
      state.trialLive = undefined;
      state.trialModel = undefined;
      state.trialReadError = undefined;
      state.trialActionError = undefined;
      state.trialNotice = undefined;
    }
    const [live, model] = await Promise.all([
      host.request("get_live_target", {}, signal),
      host.request("get_model_connection", {}, signal),
    ]);
    if (signal.aborted || (!live.ok && live.kind === "session") || (!model.ok && model.kind === "session")) {
      return false;
    }
    if (state.trialCommit === candidateCommit) {
      state.trialLive = live.ok ? live.result : undefined;
      if (live.ok && state.trialStart !== undefined && state.trialStart.state !== "sending" &&
        liveTargetFacts(live.result) !== state.trialStart.observed) state.trialStart = undefined;
      state.trialModel = model.ok ? model.result : undefined;
      if (!live.ok) state.trialReadError = live.message;
      else if (!model.ok) state.trialReadError = model.message;
      else state.trialReadError = undefined;
    }
    return true;
  }

  async function updateLiveTrial<K extends LiveTrialOperation>(
    candidateCommit: string,
    operation: K,
    payload: Operations[K]["request"],
    notice?: string,
  ): Promise<boolean> {
    if (state.trialPending !== undefined || !host.canAct()) return false;
    state.trialCommit = candidateCommit;
    state.trialPending = operation;
    state.trialActionError = undefined;
    state.trialNotice = undefined;
    host.render();
    const updated = await host.request(operation, payload);
    if (state.trialCommit === candidateCommit) {
      if (updated.ok || updated.status === 409) await host.refresh();
      if (state.trialCommit === candidateCommit) {
        if (updated.ok) {
          state.trialNotice = notice;
          // A saved model answers a start refused for having none.
          if (operation === "configure_model" && state.trialStart?.state === "refused" &&
            state.trialStart.modelRequired) state.trialStart = undefined;
          if (operation === "configure_model" && state.trialDraftCommit === candidateCommit &&
            modelDraftMatchesPayload(state.trialDraft.modelDraft, payload)) {
            state.trialDraft = { ...state.trialDraft, modelDraft: null };
          } else if (operation === "send_team_message" && state.trialDraftCommit === candidateCommit &&
            "text" in payload && state.trialDraft.words === payload.text) {
            state.trialDraft = { ...state.trialDraft, words: "" };
          }
        } else if (updated.kind !== "session") {
          state.trialActionError = updated.message;
        }
      }
    }
    state.trialPending = undefined;
    host.render();
    return updated.ok;
  }

  // startLiveTrial asks the server to start candidateCommit. Building can take
  // minutes and continues without this page, so the page shows what
  // get_live_target reports and keeps the reply only when it says something
  // that read cannot: why the server refused, or that the reply was lost.
  async function startLiveTrial(candidateCommit: string, changeID: string): Promise<void> {
    if (state.trialStart?.state === "sending" || state.trialPending !== undefined || !host.canAct()) return;
    const before = state.trialLive;
    state.trialStart = { commit: candidateCommit, observed: liveTargetFacts(before), state: "sending" };
    state.trialActionError = undefined;
    state.trialNotice = undefined;
    host.render();
    const reply = await host.request("start_live_target", { change_id: changeID, candidate_commit: candidateCommit });
    await host.refresh();
    const settled = { commit: candidateCommit, observed: liveTargetFacts(state.trialLive ?? before) };
    const name = !reply.ok && reply.body !== undefined && "name" in reply.body ? reply.body.name : undefined;
    if (reply.ok || reply.kind === "session" || name === "live_target_failed") {
      // The live target keeps a running app and a failed start.
      state.trialStart = undefined;
    } else if (name === "live_target_unavailable" || !replyUnconfirmed(reply)) {
      state.trialStart = { ...settled, state: "refused", message: reply.message, modelRequired: name === "live_model_required" };
    } else {
      state.trialStart = settled.observed === liveTargetFacts(before) ? { ...settled, state: "unconfirmed" } : undefined;
    }
    host.render();
  }

  // checkLiveTrial reads the live target again after a start whose reply was
  // lost. A successful read settles it: what the tab then shows is current.
  async function checkLiveTrial(): Promise<void> {
    if (await host.refresh() && state.trialLive !== undefined && state.trialStart?.state === "unconfirmed") {
      state.trialStart = undefined;
    }
    host.render();
  }

  return { trialDraftFor, setTrialDraft, refreshLiveTrial, updateLiveTrial, startLiveTrial, checkLiveTrial, resetLiveTrial };
}

// modelDraftMatchesPayload reports whether the edited model is still the one
// this action saved, so an edit made meanwhile is kept.
function modelDraftMatchesPayload(
  draft: TrialModelDraft | null,
  payload: Operations["send_team_message" | "stop_live_target" | "configure_model"]["request"],
): boolean {
  if (draft === null) return false;
  if (draft.kind === "gateway") {
    return "gateway_addr" in payload && payload.gateway_addr !== undefined && draft.address.trim() === payload.gateway_addr;
  }
  return !("gateway_addr" in payload && payload.gateway_addr !== undefined) &&
    "provider" in payload && draft.provider === payload.provider &&
    "model_name" in payload && draft.model.trim() === (payload.model_name ?? "");
}
