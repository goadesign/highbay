// Browser session authentication, session expiry, and Highbay self-update restart controller.
import type { SignedOutReason } from "./features/project/session-view";
import type { UpdateProgress } from "./features/project/update-view";
import { send } from "./transport";
import type { BrowserSession, OperationName, Operations, UpdateStatusResult } from "./types";
import { saveStoredValue, storedValue } from "./browser-storage";
import { browserPause, sessionKey, type SessionStatus } from "./workspace-route";

const updateDeadlineMS = 30000;

export interface SessionControllerHost {
  render: () => void;
  refresh: () => Promise<boolean>;
  follow: () => void;
  abortFollow: () => void;
  hasExistingWorkspace: () => boolean;
  setReconnecting: (value: boolean) => void;
  onSessionChanged: () => void;
  onInitialRefreshSucceeded: () => Promise<void>;
}

export function createSessionController(host: SessionControllerHost) {
  let linkRead = 0;
  const state = {
    session: null as BrowserSession | null,
    status: "starting" as SessionStatus,
    signedOut: { reason: "no-link" as SignedOutReason, message: "" },
    pendingLink: null as string | null,
    openingPendingLink: false,
    replacementLinkRejected: false,
    updateStatus: null as UpdateStatusResult | null,
    updateProgress: null as UpdateProgress | null,
    buildChanged: false,
    confirmedReload: false,
  };

  function isActive(): boolean {
    return state.status === "active";
  }

  function isUpdating(): boolean {
    return state.updateProgress?.kind === "installing" || state.updateProgress?.kind === "restarting";
  }

  function isRestarting(): boolean {
    return state.updateProgress?.kind === "restarting";
  }

  async function request<K extends OperationName>(
    op: K,
    payload: Operations[K]["request"],
    signal?: AbortSignal,
  ) {
    const sentSession = state.session;
    const outcome = await send(sentSession?.session ?? null, op, payload, signal);
    if (!outcome.ok && outcome.kind === "session" && state.session === sentSession) {
      if (storedValue(sessionKey) === sentSession?.session) saveStoredValue(sessionKey, null);
      host.abortFollow();
      state.status = "ended";
      host.render();
    }
    return outcome;
  }

  async function probe() {
    if (state.session === null || state.status !== "active") return;
    const observed = await request("get_browser_session", {});
    if (!observed.ok) return;
    state.buildChanged = observed.result.ui_build !== state.session.ui_build;
    if (observed.result.version.replace(/^v/, "") === state.updateStatus?.latest_version.replace(/^v/, "")) {
      state.updateStatus = null;
    }
    host.render();
  }

  // signIn keeps the current session and drafts until a replacement link is accepted.
  async function signIn(link: string | null, discardAfterExchange?: () => void) {
    const confirmed = discardAfterExchange !== undefined;
    if (confirmed && (state.openingPendingLink || state.pendingLink !== link)) return;
    const read = ++linkRead;
    state.openingPendingLink = confirmed;
    state.replacementLinkRejected = false;
    if (confirmed) host.render();
    const stored = storedValue(sessionKey);
    if (link === null && stored === null) {
      state.status = "signed-out";
      host.render();
      return;
    }
    const result = link === null
      ? await send(stored, "get_browser_session", {})
      : await send(null, "exchange_browser_link", { link });
    if (read !== linkRead) return;
    state.openingPendingLink = false;
    if (confirmed) {
      if (state.pendingLink !== link) {
        host.render();
        return;
      }
      state.pendingLink = null;
    }
    if (!result.ok) {
      if (link !== null && state.session !== null) {
        state.replacementLinkRejected = true;
        host.render();
        return;
      }
      if (result.kind === "session" && stored === storedValue(sessionKey)) saveStoredValue(sessionKey, null);
      state.status = "signed-out";
      state.signedOut = {
        reason: result.kind === "session" ? "no-link" : result.status === 422 ? "link-used" : "link-failed",
        message: result.message,
      };
      host.render();
      return;
    }
    discardAfterExchange?.();
    if (state.session?.session !== result.result.session) {
      host.onSessionChanged();
    }
    state.session = result.result;
    saveStoredValue(sessionKey, state.session.session);
    state.status = "active";
    host.setReconnecting(host.hasExistingWorkspace());
    if (/^v?\d+\.\d+\.\d+$/.test(state.session.version)) {
      void request("get_update_status", {}).then((out) => {
        if (out.ok && out.result.update_available) state.updateStatus = out.result;
        host.render();
      });
    }
    if (await host.refresh()) await host.onInitialRefreshSucceeded();
    host.render();
    host.follow();
  }

  async function checkUpdate(target: string) {
    state.updateProgress = { kind: "restarting", targetVersion: target };
    host.abortFollow();
    host.render();
    const controller = new AbortController();
    const timer = window.setTimeout(() => controller.abort(), updateDeadlineMS);
    try {
      while (!controller.signal.aborted && state.status === "active") {
        const result = await request("get_browser_session", {}, controller.signal);
        if (result.ok && result.result.version.replace(/^v/, "") === target.replace(/^v/, "")) {
          state.buildChanged = result.result.ui_build !== state.session?.ui_build;
          state.session = result.result;
          state.updateStatus = null;
          state.updateProgress = { kind: "ready", version: result.result.version };
          await host.refresh();
          break;
        }
        await browserPause(300, controller.signal);
      }
      if (controller.signal.aborted) {
        state.updateProgress = {
          kind: "restart_failed",
          targetVersion: target,
          message: `Highbay ${target.startsWith("v") ? target : `v${target}`} was installed. The server did not answer before the restart check timed out.`,
        };
      }
    } finally {
      window.clearTimeout(timer);
      host.render();
      host.follow();
    }
  }

  async function installUpdate() {
    if (state.updateStatus === null) return;
    const target = state.updateStatus.latest_version;
    state.updateProgress = { kind: "installing", targetVersion: target };
    host.render();
    const result = await request("apply_update", { version: target });
    if (result.ok) await checkUpdate(result.result.version);
    else {
      state.updateProgress = result.status === 409
        ? { kind: "conflict", message: result.message }
        : { kind: "error", targetVersion: target, message: result.message };
      host.render();
    }
  }

  function reloadPage() {
    state.confirmedReload = true;
    window.location.reload();
  }

  return {
    state,
    isActive,
    isUpdating,
    isRestarting,
    request,
    probe,
    signIn,
    checkUpdate,
    installUpdate,
    reloadPage,
  };
}

export type SessionController = ReturnType<typeof createSessionController>;
