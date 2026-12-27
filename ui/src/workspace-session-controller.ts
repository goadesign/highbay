// Browser session authentication, session expiry, and Highbay self-update restart controller.
import type { SignedOutReason } from "./features/project/session-view";
import type { UpdateProgress } from "./features/project/update-view";
import { changedPageBuild, send, type Outcome, type PageBuild } from "./transport";
import type { BrowserSession, OperationName, Operations, UpdateStatusResult } from "./types";
import { saveStoredValue, storedValue } from "./browser-storage";
import { browserPause, sessionKey, type SessionStatus, type WorkspaceActionAvailability } from "./workspace-route";

const updateDeadlineMS = 30000;

export interface SessionControllerHost {
  render: () => void;
  refresh: () => Promise<boolean>;
  follow: () => void;
  abortFollow: () => void;
  pauseDocumentSaves: () => void;
  onSessionChanged: () => void;
  onInitialRefreshSucceeded: () => Promise<void>;
}

// A page owns one project for its whole lifetime. Only a successful session
// read can create its draft readers, and a second project opens in a new tab.
export function createSessionController(
  page: PageBuild,
  renderSignedOut: () => void,
  openWorkspace: (draftScope: string) => SessionControllerHost,
) {
  let host: SessionControllerHost | undefined;
  let workspaceVersion: string | undefined;
  let serverLost = false;
  let linkRead = 0;
  let exchanging = false;
  const state = {
    session: null as BrowserSession | null,
    status: "starting" as SessionStatus,
    signedOut: { reason: "no-link" as SignedOutReason, message: "" },
    otherProject: null as { session: BrowserSession; previous: string | null } | null,
    openFailed: false,
    replacementLinkRejected: false,
    updateStatus: null as UpdateStatusResult | null,
    updateProgress: null as UpdateProgress | null,
    buildChanged: false,
    confirmedReload: false,
  };

  function isActive(): boolean {
    return state.status === "active";
  }

  // Report whether an unavailable action can stay focusable during a
  // reconnect. Session end, updates and a replaced workspace disable it.
  function actionAvailability(reconnecting: boolean, workspaceReplaced: boolean): WorkspaceActionAvailability {
    if (!isActive() || state.updateProgress?.kind === "installing" || isRestarting()) return "unavailable";
    if (!reconnecting) return "available";
    return workspaceReplaced ? "unavailable" : "reconnecting";
  }

  function isRestarting(): boolean {
    return state.updateProgress?.kind === "restarting";
  }

  async function request<K extends OperationName>(
    op: K,
    payload: Operations[K]["request"],
    signal?: AbortSignal,
  ): Promise<Outcome<Operations[K]["result"]>> {
    if (state.buildChanged) {
      const refusal = changedPageBuild(page, op);
      if (refusal !== undefined) return { ok: false, ...refusal };
    }
    const sentSession = state.session;
    const outcome = await send(page, sentSession?.session ?? null, op, payload, signal);
    if (!outcome.ok && outcome.kind === "reload" && state.session === sentSession) {
      setBuildChanged(true);
      host?.render();
    }
    if (!outcome.ok && outcome.kind === "network" && state.session === sentSession) serverLost = true;
    if (!outcome.ok && outcome.kind === "session" && state.session === sentSession) {
      if (storedValue(sessionKey) === sentSession?.session) saveStoredValue(sessionKey, null);
      host?.abortFollow();
      state.status = "ended";
      host?.pauseDocumentSaves();
      host?.render();
      void resumeFromStorage();
    }
    return outcome;
  }

  // An ordinary read can see a new workspace before the waiting read does.
  // Check the page build once when either path next reads that version.
  function observeWorkspace(version: string) {
    const changed = workspaceVersion !== undefined && workspaceVersion !== version;
    workspaceVersion = version;
    if (changed || serverLost) {
      serverLost = false;
      void probe();
    }
  }

  // Only reloading replaces the script running in this tab. A new credential
  // can already refer to a different build on the server.
  function observePageBuild(session: BrowserSession) {
    setBuildChanged(session.ui_build !== page.digest);
  }

  // Pause existing document edits when the current page can no longer save.
  function setBuildChanged(changed: boolean) {
    if (changed && !state.buildChanged) host?.pauseDocumentSaves();
    state.buildChanged = changed;
  }

  async function probe() {
    if (state.status === "ended") return resumeFromStorage();
    if (state.session === null || state.status !== "active") return;
    const session = state.session;
    const observed = await request("get_browser_session", {});
    if (!observed.ok || state.session !== session) return;
    observePageBuild(observed.result);
    if (observed.result.version.replace(/^v/, "") === state.updateStatus?.latest_version.replace(/^v/, "")) {
      state.updateStatus = null;
    }
    host?.render();
  }

  // Only the latest link may replace this tab's credential. Keep the old
  // workspace live until the server tells us which project owns the new one.
  async function signIn(link: string | null) {
    const read = ++linkRead;
    host?.pauseDocumentSaves();
    dismissLink();
    exchanging = link !== null;
    const stored = storedValue(sessionKey);
    if (link === null && stored === null) {
      state.status = "signed-out";
      renderSignedOut();
      return;
    }
    const result = link === null
      ? await send(page, stored, "get_browser_session", {})
      : await send(page, null, "exchange_browser_link", { link });
    if (read !== linkRead) return;
    exchanging = false;
    if (!result.ok) {
      if (host !== undefined) {
        state.replacementLinkRejected = true;
        host.render();
        return;
      }
      if (link === null && result.kind === "session" && stored === storedValue(sessionKey)) saveStoredValue(sessionKey, null);
      state.status = "signed-out";
      state.signedOut = {
        reason: result.kind === "session" ? "no-link" : result.status === 422 ? "link-used" : "link-failed",
        message: result.message,
      };
      renderSignedOut();
      return;
    }

    const session = result.result;
    if (state.session !== null && session.draft_scope !== state.session.draft_scope) {
      state.otherProject = { session, previous: stored };
      host?.render();
      return;
    }
    const remembered = storedValue(sessionKey);
    if (link !== null && (remembered === stored || remembered === null)) saveStoredValue(sessionKey, session.session);
    await activate(session, link !== null);
  }

  // A fresh link may open in another tab while this one still holds Files.
  // Revalidate its credential before letting this project resume editing.
  async function resumeFromStorage() {
    if (state.status !== "ended" || exchanging || state.otherProject !== null) return;
    const stored = storedValue(sessionKey);
    if (stored === null || stored === state.session?.session) return;
    const read = ++linkRead;
    const result = await send(page, stored, "get_browser_session", {});
    if (read !== linkRead || stored !== storedValue(sessionKey) || !result.ok ||
      result.result.draft_scope !== state.session?.draft_scope) return;
    state.replacementLinkRejected = false;
    await activate(result.result, true);
  }

  async function activate(session: BrowserSession, freshLink: boolean) {
    observePageBuild(session);
    workspaceVersion = undefined;
    serverLost = false;
    state.session = session;
    state.status = "active";
    state.updateProgress = null;
    state.updateStatus = null;
    if (host === undefined) {
      host = openWorkspace(session.draft_scope);
      if (freshLink || state.buildChanged) host.pauseDocumentSaves();
    } else host.onSessionChanged();
    if (/^v?\d+\.\d+\.\d+$/.test(session.version)) {
      void request("get_update_status", {}).then((out) => {
        if (state.session !== session) return;
        if (out.ok && out.result.update_available) state.updateStatus = out.result;
        host?.render();
      });
    }
    if (await host.refresh() && state.session === session) await host.onInitialRefreshSucceeded();
    if (state.session !== session) return;
    host.render();
    host.follow();
  }

  function dismissLink() {
    state.otherProject = null;
    state.openFailed = false;
    state.replacementLinkRejected = false;
    host?.render();
  }

  // Open a blank tab first so a blocked popup cannot replace the remembered
  // session. Sever its opener before visiting the data-free workspace page.
  function openOtherProject() {
    const other = state.otherProject;
    if (other === null) return;
    const stored = storedValue(sessionKey);
    let tab: Window | null = null;
    try {
      if (stored === other.previous || stored === null) tab = window.open("about:blank", "_blank");
      if (tab !== null) {
        tab.opener = null;
        saveStoredValue(sessionKey, other.session.session);
        if (storedValue(sessionKey) === other.session.session) {
          tab.location.replace("/views");
          dismissLink();
          return;
        }
      }
    } catch {
      if (storedValue(sessionKey) === other.session.session) saveStoredValue(sessionKey, stored);
    }
    tab?.close();
    state.openFailed = true;
    host?.render();
  }

  async function checkUpdate(target: string) {
    if (host === undefined) return;
    state.updateProgress = { kind: "restarting", targetVersion: target };
    host.abortFollow();
    host.render();
    const session = state.session;
    const controller = new AbortController();
    const timer = window.setTimeout(() => controller.abort(), updateDeadlineMS);
    try {
      while (!controller.signal.aborted && state.status === "active") {
        const result = await request("get_browser_session", {}, controller.signal);
        if (state.session !== session) return;
        if (result.ok && result.result.draft_scope === session?.draft_scope && result.result.version.replace(/^v/, "") === target.replace(/^v/, "")) {
          observePageBuild(result.result);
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
          message: `Highbay ${target.startsWith("v") ? target : `v${target}`} was installed, but the project server is not running it yet. Your saved work is kept. Check again, or run highbay in the project folder to open the project.`,
        };
      }
    } finally {
      window.clearTimeout(timer);
      host.render();
      host.follow();
    }
  }

  async function installUpdate() {
    if (state.buildChanged || state.updateStatus === null || host === undefined) return;
    const target = state.updateStatus.latest_version;
    state.updateProgress = { kind: "installing", targetVersion: target };
    host.render();
    const session = state.session;
    const result = await request("apply_update", { version: target });
    if (state.session !== session) return;
    if (result.ok) await checkUpdate(result.result.version);
    else if (result.kind === "reload") {
      state.updateProgress = null;
      host.render();
    } else {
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
    actionAvailability,
    isRestarting,
    request,
    probe,
    observeWorkspace,
    signIn,
    resumeFromStorage,
    dismissLink,
    openOtherProject,
    checkUpdate,
    installUpdate,
    reloadPage,
  };
}

export type SessionController = ReturnType<typeof createSessionController>;
