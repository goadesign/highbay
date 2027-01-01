// Try it live reads and actions shared by the workspace companion controller:
// the running app, the model for its next start, the unsent request and model
// edits, the question before an action discards changed prompt wording, and the
// start whose result the live target does not show yet.
import type { VerdictAddress } from "./domain/journey";
import type {
  LiveTrialDraft, LiveTrialOperation, LiveTrialStart, RunningApp, TrialModelDraft,
} from "./features/verdict/live-trial-panel";
import type { VerdictLiveTrial } from "./features/verdict/verdict-view";
import { replyUnconfirmed, type Outcome } from "./transport";
import type { LiveTargetStatus, LiveTargetTrialRef, ModelConnection, Operations, VerificationReviewResult } from "./types";
import type { WorkspaceRequest } from "./workspace-route";

// TrialResult is the passed result whose tab acts: the run that a start names,
// and the app_id that a starting, running or failed app is recognized by. Two
// results can share a commit and build target and still run different apps.
export type TrialResult = Pick<VerificationReviewResult, "run_id" | "app_id">;

// TrialStartPress is one press of Start locally for result, an app_id.
// observed is the live target when the press settled: once a later read
// differs, the live target says what is happening and the refusal or lost
// reply is over.
export type TrialStartPress = LiveTrialStart & { result: string; observed: string };

// TrialIntent is a pressed Start locally or Stop in result's tab.
type TrialIntent = { action: "start" | "stop"; result: TrialResult };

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
  // trialResult is the app_id of the tab that was read last.
  trialResult: string | undefined;
  trialLive: LiveTargetStatus | undefined;
  trialModel: ModelConnection | undefined;
  trialReadError: string | undefined;
  trialActionError: string | undefined;
  trialNotice: string | undefined;
  // trialPending is the action, other than Start, whose reply is due.
  trialPending: LiveTrialOperation | undefined;
  // trialStart is the latest press of Start locally while the live target
  // does not yet show what it did. It names its own result, so opening
  // another result meanwhile neither shows nor forgets it.
  trialStart: TrialStartPress | undefined;
  // trialQuestion waits for the person before an action discards wording.
  trialQuestion: TrialQuestion | undefined;
  // trialWordingUnread is the app_id whose start or stop was refused because
  // wording changed, while the current list could not be read.
  trialWordingUnread: string | undefined;
  trialDraftResult: string | undefined;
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

// trialVersion says which version of the build run is, when it isn't the one
// the open build assembled last. newest is that one, or undefined when no build
// is open. A newer result of the same commit replaces run once run's tests or
// service startup are no longer the build's. An earlier version links the
// build's current result, or the build until there is one newer than run.
export function trialVersion(
  run: Pick<VerificationReviewResult, "run_id" | "candidate_commit" | "target_id" | "inputs_current">,
  newest: { target?: string; commit?: string } | undefined, current: VerdictAddress | undefined,
): Pick<VerdictLiveTrial, "version" | "newest"> {
  if (newest === undefined) return { version: "ended" };
  const replaced = current !== undefined && current.runID !== run.run_id;
  if (run.target_id === newest.target && run.candidate_commit === newest.commit && (!replaced || run.inputs_current)) return {};
  return {
    version: "earlier",
    newest: !replaced ? { label: "Open build", address: { kind: "build" } }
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
    trialResult: undefined,
    trialLive: undefined,
    trialModel: undefined,
    trialReadError: undefined,
    trialActionError: undefined,
    trialNotice: undefined,
    trialPending: undefined,
    trialStart: undefined,
    trialQuestion: undefined,
    trialWordingUnread: undefined,
    trialDraftResult: undefined,
    trialMessageUnconfirmed: undefined,
    trialDraft: { serviceKey: "", words: "", modelDraft: null },
  };
}

// createLiveTrialActions creates the tab's read, its draft edits, and its
// actions, backed by the shared companion state object.
export function createLiveTrialActions(state: LiveTrialState, host: LiveTrialHost) {
  // Emptying a message or moving to another app starts a different draft.
  let messageDraftVersion = 0;
  // resetLiveTrial forgets the tab when the session ends. An action whose
  // reply is still due keeps the other buttons closed until it settles.
  function resetLiveTrial() {
    messageDraftVersion++;
    Object.assign(state, { ...emptyLiveTrial(), trialPending: state.trialPending });
  }

  function trialDraftFor(result: TrialResult): LiveTrialDraft {
    if (state.trialDraftResult !== result.app_id) {
      return { serviceKey: "", words: "", modelDraft: null };
    }
    return state.trialDraft;
  }

  function setTrialDraft(result: TrialResult, patch: Partial<LiveTrialDraft>) {
    const base = trialDraftFor(result);
    if (state.trialDraftResult !== result.app_id || patch.words?.trim() === "") {
      messageDraftVersion++;
      state.trialMessageUnconfirmed = undefined;
    }
    state.trialDraftResult = result.app_id;
    state.trialDraft = { ...base, ...patch };
    if ("modelDraft" in patch) state.trialDraft.modelWarning = undefined;
    host.render();
  }

  // refreshLiveTrial reads the observed live target and saved model config only
  // when the Validate "Try it live" tab is active; it never starts a server and
  // keeps prior action errors separate from read errors.
  async function refreshLiveTrial(result: TrialResult | undefined, signal: AbortSignal): Promise<boolean> {
    if (result === undefined) {
      return true;
    }
    const key = result.app_id;
    if (state.trialResult !== key) {
      state.trialResult = key;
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
    if (state.trialResult === key) {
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
      (intent.action === "stop") !== (app.app_id === intent.result.app_id)) return false;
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
      if (live.kind !== "session") state.trialWordingUnread = intent.result.app_id;
      return true;
    }
    state.trialLive = live.result;
    observeLiveTarget(live.result);
    const open = state.trialQuestion?.result.app_id;
    if (open !== undefined && open !== intent.result.app_id && open === state.trialResult) return false;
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
    await (question.action === "start" ? sendStart : sendStop)(question.result, question.prompts);
  }

  async function updateLiveTrial<K extends LiveTrialOperation>(
    result: TrialResult,
    operation: K,
    payload: Operations[K]["request"],
    notice?: string,
  ): Promise<boolean> {
    if (state.trialPending !== undefined || !host.canAct()) return false;
    const key = result.app_id;
    const draftVersion = messageDraftVersion;
    state.trialResult = key;
    state.trialPending = operation;
    state.trialActionError = undefined;
    state.trialNotice = undefined;
    const previousModel = state.trialModel;
    if (operation === "configure_model" && state.trialDraftResult === key) state.trialDraft.modelWarning = undefined;
    host.render();
    const before = runningApp(state.trialLive);
    const updated = await host.request(operation, payload);
    const unconfirmedModel = operation === "configure_model" && !updated.ok && replyUnconfirmed(updated);
    let modelWarning = "Highbay didn’t get a reply. Your model choice may already be saved.";
    let saved = updated.ok;
    if (unconfirmedModel && state.trialResult === key) {
      const current = await host.request("get_model_connection", {});
      if (current.ok && state.trialResult === key) {
        state.trialModel = current.result;
        const choice = trialModelChoice(current.result);
        saved = modelDraftMatchesPayload(choice, payload);
        modelWarning = previousModel !== undefined && JSON.stringify(trialModelChoice(previousModel)) === JSON.stringify(choice)
          ? "Highbay didn’t get a reply, and the saved model hasn’t changed yet. Your draft is still here."
          : "The saved model differs from your choice. Your draft is still here.";
      }
    }
    if (wordingChanged(updated)) {
      await askAgain({ action: "stop", result }, before);
    } else if (state.trialResult === key) {
      if (updated.ok || updated.status === 409) await host.refresh();
      if (state.trialResult === key) {
        const unconfirmedMessage = operation === "send_team_message" && !updated.ok && replyUnconfirmed(updated);
        const sameMessageDraft = state.trialDraftResult === key && messageDraftVersion === draftVersion;
        if (operation === "send_team_message" && sameMessageDraft) {
          state.trialMessageUnconfirmed = unconfirmedMessage ? key : undefined;
        }
        if (saved) {
          state.trialNotice = notice;
          // A saved model answers a start refused for having none.
          if (operation === "configure_model" && state.trialStart?.state === "refused" &&
            state.trialStart.modelRequired) state.trialStart = undefined;
          if (operation === "configure_model" && state.trialDraftResult === key &&
            modelDraftMatchesPayload(state.trialDraft.modelDraft, payload)) {
            state.trialDraft = { ...state.trialDraft, modelDraft: null };
          } else if (operation === "send_team_message" && sameMessageDraft &&
            "text" in payload && state.trialDraft.words === payload.text) {
            state.trialDraft = { ...state.trialDraft, words: "" };
          }
        } else if (unconfirmedModel) {
          if (state.trialDraftResult === key && modelDraftMatchesPayload(state.trialDraft.modelDraft, payload)) {
            state.trialDraft.modelWarning = modelWarning;
          }
        } else if (!updated.ok && updated.kind !== "session" && !unconfirmedMessage) {
          state.trialActionError = updated.message;
        }
      }
    }
    state.trialPending = undefined;
    host.render();
    return saved;
  }

  // startLiveTrial starts result, asking first when that discards another
  // app's changed wording.
  async function startLiveTrial(result: TrialResult): Promise<void> {
    if (state.trialStart?.state === "sending" || state.trialPending !== undefined || !host.canAct()) return;
    if (askFirst({ action: "start", result })) host.render();
    else await sendStart(result, []);
  }

  // stopLiveTrial stops result's app, asking first when that discards its
  // changed wording.
  async function stopLiveTrial(result: TrialResult): Promise<void> {
    if (state.trialPending !== undefined || !host.canAct()) return;
    if (askFirst({ action: "stop", result })) host.render();
    else await sendStop(result, []);
  }

  async function sendStop(result: TrialResult, reviewed: RunningApp["prompts"]): Promise<void> {
    await updateLiveTrial(result, "stop_result", {
      app_id: result.app_id, discard_prompts: promptVersions(reviewed),
    });
  }

  // sendStart asks the server to start result. Building can take
  // minutes and continues without this page, so the page shows what
  // get_live_target reports and keeps the reply only when it says something
  // that read cannot: why the server refused, or that the reply was lost.
  async function sendStart(result: TrialResult, reviewed: RunningApp["prompts"]): Promise<void> {
    if (state.trialStart?.state === "sending" || state.trialPending !== undefined) return;
    const key = result.app_id;
    const before = state.trialLive;
    state.trialStart = { result: key, observed: liveTargetFacts(before), state: "sending" };
    state.trialActionError = undefined;
    state.trialNotice = undefined;
    host.render();
    const reply = await host.request("start_result", { run_id: result.run_id, discard_prompts: promptVersions(reviewed) });
    if (!reply.ok && wordingChanged(reply)) {
      const asked = await askAgain({ action: "start", result }, runningApp(before));
      state.trialStart = asked ? undefined : { result: key, observed: liveTargetFacts(state.trialLive),
        state: "refused", message: reply.message, modelRequired: false };
      host.render();
      return;
    }
    await host.refresh();
    const settled = { result: key, observed: liveTargetFacts(state.trialLive ?? before) };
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

// trialModelChoice reads the exact provider and model or gateway chosen for the next start.
function trialModelChoice({ connection }: ModelConnection): TrialModelDraft | null {
  if (connection.kind === "none") return null;
  return connection.kind === "gateway" ? { kind: "gateway", address: connection.gateway_addr }
    : { kind: "direct", provider: connection.provider, model: connection.model_name };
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
