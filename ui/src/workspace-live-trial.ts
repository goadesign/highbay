// Try it live reads and actions shared by the workspace companion controller:
// the running app, the model for its next start, the unsent request and model
// edits, the question before an action discards changed prompt wording, and the
// start whose result the live target does not show yet.
import type { VerdictAddress } from "./domain/journey";
import type {
  LiveTrialDraft, LiveTrialOperation, LiveTrialStart, RunningApp, TrialModelDraft,
} from "./features/verdict/live-trial-panel";
import type { CannotStartResult } from "./features/verdict/verdict-view";
import { replyUnconfirmed, type Outcome } from "./transport";
import type { LiveTargetStatus, LiveTargetTrialRef, ModelConnection, Operations } from "./types";
import type { WorkspaceRequest } from "./workspace-route";

// TrialStartPress is one press of Start locally for commit. observed is the
// live target when the press settled: once a later read differs, the live
// target says what is happening and the refusal or lost reply is over.
export type TrialStartPress = LiveTrialStart & { commit: string; observed: string };

// TrialIntent is a pressed Start locally or Stop in commit's tab.
type TrialIntent = { action: "start"; commit: string; changeID: string } | { action: "stop"; commit: string };

// TrialQuestion asks the person before intent discards prompts, the changed
// wording of the running app when they were asked. A later read never changes
// that list. app is when that app became ready: once it no longer runs, the
// question is over. changed means the server refused an earlier request
// because the app had other wording by then.
export type TrialQuestion = TrialIntent & { app: string; prompts: RunningApp["prompts"]; changed: boolean };

// runningApp returns the app live shows as running.
function runningApp(live: LiveTargetStatus | undefined): RunningApp | undefined {
  return live?.live_target.state === "running" ? live.live_target : undefined;
}

// promptVersions names the wording the person reviewed, as the server compares it.
function promptVersions(reviewed: RunningApp["prompts"]): Operations["stop_result"]["request"]["discard_prompts"] {
  return reviewed.map(({ service_key, prompt_id, version }) => ({ service_key, prompt_id, version }));
}

// wordingChanged reports that the server kept the app because it has wording
// the request did not list.
function wordingChanged(reply: Outcome<unknown>): boolean {
  return !reply.ok && reply.body !== undefined && "name" in reply.body && reply.body.name === "prompt_wording_changed";
}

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
  // trialQuestion waits for the person before an action discards wording.
  trialQuestion: TrialQuestion | undefined;
  // trialWordingUnread is the result whose start or stop was refused because
  // wording changed, while the current list could not be read.
  trialWordingUnread: string | undefined;
  trialDraftCommit: string | undefined;
  trialMessageUnconfirmed: string | undefined;
  trialDraft: LiveTrialDraft;
}

// LiveTrialHost provides the transport, refresh, and render callbacks from the workspace shell.
interface LiveTrialHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
}

// cannotStartResult explains why runID's result, which isn't the commit the
// open build assembled last, can't be started. It links the build's newest
// result, or the build until there is one newer than this.
export function cannotStartResult(runID: string, buildOpen: boolean, current: VerdictAddress | undefined): CannotStartResult {
  if (!buildOpen) {
    return {
      reason: "This build has ended, so this result can’t be started.",
      next: { label: "Open Work", address: { kind: "project" } },
    };
  }
  return {
    reason: "This result is from an earlier version of the build, so it can’t be started.",
    next: current === undefined || current.runID === runID ? { label: "Open build", address: { kind: "build" } }
      : { label: "Open current result", address: { ...current, tab: "try" } },
  };
}

// trialRequest addresses what the person asks about run's app to the Builder of
// service. It returns undefined when several Builders work on the build and
// service names none of them.
export function trialRequest(
  run: LiveTargetTrialRef, builderServices: readonly string[], text: string, service?: string,
): Operations["send_team_message"]["request"] | undefined {
  if (builderServices.length > 1 && (service === undefined || !builderServices.includes(service))) return undefined;
  return {
    to: "builder",
    text,
    context: {
      type: "live_target",
      value: { candidate_commit: run.candidate_commit, target_id: run.target_id, service_key: service },
    },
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
    trialQuestion: undefined,
    trialWordingUnread: undefined,
    trialDraftCommit: undefined,
    trialMessageUnconfirmed: undefined,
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
      if (live.ok) observeLiveTarget(live.result);
      state.trialModel = model.ok ? model.result : undefined;
      if (!live.ok) state.trialReadError = live.message;
      else if (!model.ok) state.trialReadError = model.message;
      else state.trialReadError = undefined;
    }
    return true;
  }

  // observeLiveTarget ends what a newly read live target answers.
  function observeLiveTarget(live: LiveTargetStatus) {
    state.trialWordingUnread = undefined;
    if (state.trialStart !== undefined && state.trialStart.state !== "sending" &&
      liveTargetFacts(live) !== state.trialStart.observed) state.trialStart = undefined;
    if (runningApp(live)?.started_at !== state.trialQuestion?.app) state.trialQuestion = undefined;
  }

  // askFirst opens the question when intent would discard changed wording of
  // the app last read, and reports whether it did. before is the app an
  // earlier, refused request was made for.
  function askFirst(intent: TrialIntent, before?: RunningApp): boolean {
    const app = runningApp(state.trialLive);
    if (app === undefined || app.prompts.length === 0 ||
      (intent.action === "stop") !== (app.candidate_commit === intent.commit)) return false;
    state.trialQuestion = { ...intent, app: app.started_at, prompts: app.prompts, changed: app.started_at === before?.started_at };
    return true;
  }

  // askAgain follows a refusal because the wording changed. It reads the app
  // again and asks about what runs now. Without that read it asks nothing,
  // because only the outdated list could be shown. It reports false when the
  // app no longer runs, so there is nothing left to ask, and when the person has
  // a question about another result open: that one stays.
  async function askAgain(intent: TrialIntent, before: RunningApp | undefined): Promise<boolean> {
    const live = await host.request("get_live_target", {});
    if (!live.ok) {
      if (live.kind !== "session") state.trialWordingUnread = intent.commit;
      return true;
    }
    state.trialLive = live.result;
    observeLiveTarget(live.result);
    const open = state.trialQuestion;
    if (open !== undefined && open.commit !== intent.commit && open.commit === state.trialCommit) return false;
    return askFirst(intent, before);
  }

  // closeTrialQuestion leaves the app and its wording as they are. Like an
  // answer, it does nothing once question, the one the pressed dialog showed,
  // is no longer the open one.
  function closeTrialQuestion(question: TrialQuestion) {
    if (state.trialQuestion !== question) return;
    state.trialQuestion = undefined;
    host.render();
  }

  // answerTrialQuestion does what the person agreed to in question, for exactly
  // the wording it listed.
  async function answerTrialQuestion(question: TrialQuestion): Promise<void> {
    if (state.trialQuestion !== question || state.trialPending !== undefined || !host.canAct()) return;
    state.trialQuestion = undefined;
    if (question.action === "start") await sendStart(question.commit, question.changeID, question.prompts);
    else await sendStop(question.commit, question.prompts);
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
    const before = runningApp(state.trialLive);
    const updated = await host.request(operation, payload);
    const unconfirmedModel = operation === "configure_model" && !updated.ok && replyUnconfirmed(updated);
    let saved = updated.ok;
    if (unconfirmedModel && state.trialCommit === candidateCommit) {
      const current = await host.request("get_model_connection", {});
      if (current.ok && state.trialCommit === candidateCommit) {
        state.trialModel = current.result;
        const { connection } = current.result;
        if (connection.kind !== "none") {
          const choice: TrialModelDraft = connection.kind === "gateway" ? { kind: "gateway", address: connection.gateway_addr }
            : { kind: "direct", provider: connection.provider, model: connection.model_name };
          saved = modelDraftMatchesPayload(choice, payload);
        }
      }
    }
    if (wordingChanged(updated)) {
      await askAgain({ action: "stop", commit: candidateCommit }, before);
    } else if (state.trialCommit === candidateCommit) {
      if (updated.ok || updated.status === 409) await host.refresh();
      if (state.trialCommit === candidateCommit) {
        const unconfirmedMessage = operation === "send_team_message" && !updated.ok && replyUnconfirmed(updated);
        if (operation === "send_team_message") state.trialMessageUnconfirmed = unconfirmedMessage ? candidateCommit : undefined;
        if (saved) {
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
        } else if (!updated.ok && updated.kind !== "session" && !unconfirmedMessage) {
          state.trialActionError = unconfirmedModel ? "Highbay didn’t get a reply. Your model choice may already be saved." : updated.message;
        }
      }
    }
    state.trialPending = undefined;
    host.render();
    return saved;
  }

  // startLiveTrial starts candidateCommit, asking first when that discards
  // another app's changed wording.
  async function startLiveTrial(candidateCommit: string, changeID: string): Promise<void> {
    if (state.trialStart?.state === "sending" || state.trialPending !== undefined || !host.canAct()) return;
    if (askFirst({ action: "start", commit: candidateCommit, changeID })) host.render();
    else await sendStart(candidateCommit, changeID, []);
  }

  // stopLiveTrial stops candidateCommit's app, asking first when that discards
  // its changed wording.
  async function stopLiveTrial(candidateCommit: string): Promise<void> {
    if (state.trialPending !== undefined || !host.canAct()) return;
    if (askFirst({ action: "stop", commit: candidateCommit })) host.render();
    else await sendStop(candidateCommit, []);
  }

  async function sendStop(candidateCommit: string, reviewed: RunningApp["prompts"]): Promise<void> {
    await updateLiveTrial(candidateCommit, "stop_result", { candidate_commit: candidateCommit, discard_prompts: promptVersions(reviewed) });
  }

  // sendStart asks the server to start candidateCommit. Building can take
  // minutes and continues without this page, so the page shows what
  // get_live_target reports and keeps the reply only when it says something
  // that read cannot: why the server refused, or that the reply was lost.
  async function sendStart(candidateCommit: string, changeID: string, reviewed: RunningApp["prompts"]): Promise<void> {
    if (state.trialStart?.state === "sending" || state.trialPending !== undefined) return;
    const before = state.trialLive;
    state.trialStart = { commit: candidateCommit, observed: liveTargetFacts(before), state: "sending" };
    state.trialActionError = undefined;
    state.trialNotice = undefined;
    host.render();
    const reply = await host.request("start_result", {
      change_id: changeID, candidate_commit: candidateCommit, discard_prompts: promptVersions(reviewed),
    });
    if (!reply.ok && wordingChanged(reply)) {
      const asked = await askAgain({ action: "start", commit: candidateCommit, changeID }, runningApp(before));
      state.trialStart = asked ? undefined : { commit: candidateCommit, observed: liveTargetFacts(state.trialLive),
        state: "refused", message: reply.message, modelRequired: false };
      host.render();
      return;
    }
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

  return {
    trialDraftFor, setTrialDraft, refreshLiveTrial, updateLiveTrial, startLiveTrial, stopLiveTrial,
    answerTrialQuestion, closeTrialQuestion, checkLiveTrial, resetLiveTrial,
  };
}

// modelDraftMatchesPayload reports whether the edited model is still the one
// this action saved, so an edit made meanwhile is kept.
function modelDraftMatchesPayload(
  draft: TrialModelDraft | null,
  payload: Operations[LiveTrialOperation]["request"],
): boolean {
  if (draft === null) return false;
  if (draft.kind === "gateway") {
    return "gateway_addr" in payload && payload.gateway_addr !== undefined && draft.address.trim() === payload.gateway_addr;
  }
  return !("gateway_addr" in payload && payload.gateway_addr !== undefined) &&
    "provider" in payload && draft.provider === payload.provider &&
    "model_name" in payload && draft.model.trim() === (payload.model_name ?? "");
}
