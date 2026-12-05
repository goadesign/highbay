// app.tsx starts the Highbay views page (/views). It signs the page in with
// the link the CLI printed, or the session the browser kept; reads the
// project's list of changes, its team and its conversation; follows the
// server's changes with a long poll; and shows the Studio for the design in
// the repository or one Change Card. The page's own parts live inside the
// Studio: the conversation with the Architect at the top of its rail, the
// page's controls in its bar's menu, and each agent's terminal in a drawer
// under it. Global notices (an available update, an ended session, a link
// held while words are not sent) sit above the Studio.

// zod-jitless must remain the first import so Zod v4 runs under strict CSP.
import "./zod-jitless";
import React from "react";
import { flushSync } from "react-dom";
import { type Root, createRoot } from "react-dom/client";
import {
  type WorkerChoices,
  type WorkerRole,
  choicesForRoles,
  proposeGuideChoice,
  proposeWorkerChoices,
} from "./agent-choices";
import {
  type ComposerAttachment,
  type ComposerContext,
  type ComposerDraft,
  type ComposerRecipient,
  ConversationRail,
  type SentPromptEntry,
  guideRoleNeedsStart,
  isContextAllowedForRecipient,
  resolveValidComposerRecipient,
} from "./components/conversation";
import {
  ROLE_ORDER,
  type StudioRole,
  describeRoleChip,
  isStudioRoleRelevant,
  isUserVisibleTeamMessage,
} from "./components/role-labels";
import { SessionEndedNotice, type SignedOutReason, SignedOutView } from "./components/session";
import { Alert, Button } from "./components/shadcn";
import { ShellMenu } from "./components/shell-menu";
import { TerminalDrawer, type TerminalDrawerSize, type TerminalTicketOutcome } from "./components/terminal-drawer";
import { UpdateBanner, type UpdateProgress } from "./components/update-banner";
import type { StudioSelection } from "./studio-page/requests";
import { StudioPage } from "./studio-page/studio-page";
import type { Outcome } from "./studio-page/transport";
import { forgetUnsentDrafts, onUnsentChange, unsentDrafts } from "./studio/unsent";
import {
  type ChangeCardResult,
  type ChangeList,
  type InstalledAgentOption,
  type OperationName,
  type Operations,
  ROUTES,
  type RoleAgentChoice,
  type StoryRefreshResult,
  type TeamConversation,
  type TeamSnapshot,
  type TraceSpan,
  type UpdateStatusResult,
  isPlainObject,
} from "./types";

// WAIT_RETRY_MS and WAIT_RETRY_MAX_MS bound how long the page waits before
// asking again for changes after the server did not answer.
const WAIT_RETRY_MS = 5000;
const WAIT_RETRY_MAX_MS = 30000;
// SESSION_STORAGE_KEY names where the browser keeps the page's session.
const SESSION_STORAGE_KEY = "highbay.session";

// SessionState is where the page's session stands.
type SessionState = "starting" | "active" | "signed-out" | "ended";

// HistoryStateShape is what the page keeps in the browser's history: the
// Change Card the Studio shows, and the proposal under review, if any.
interface HistoryStateShape {
  changeId?: string;
  revision?: string;
}

// readLinkFromFragment returns the sign-in link carried by the address's
// fragment (#link=...), or null.
function readLinkFromFragment(hash: string): string | null {
  const params = new URLSearchParams(hash.startsWith("#") ? hash.slice(1) : hash);
  const link = params.get("link");
  return link !== null && link !== "" ? link : null;
}

// isHistoryStateShape reports whether a history entry is one the page wrote.
function isHistoryStateShape(value: unknown): value is HistoryStateShape {
  if (!isPlainObject(value)) {
    return false;
  }
  const keys = Object.keys(value);
  if (keys.some((key) => key !== "changeId" && key !== "revision")) {
    return false;
  }
  if (value.changeId !== undefined && typeof value.changeId !== "string") {
    return false;
  }
  if (value.revision !== undefined && (typeof value.revision !== "string" || value.changeId === undefined)) {
    return false;
  }
  return true;
}

// selectionOf returns the Studio selection a history entry names.
function selectionOf(state: HistoryStateShape): StudioSelection {
  if (state.changeId === undefined) {
    return { changeId: null };
  }
  return state.revision === undefined ? { changeId: state.changeId } : { changeId: state.changeId, revision: state.revision };
}

// bootstrapViewsPage starts the page on the shell the server sent.
export function bootstrapViewsPage() {
  const rawRootEl = document.getElementById("highbay-checkpoint-root");
  const rawSkipEl = document.getElementById("highbay-skip-link");
  const rawStatusEl = document.getElementById("highbay-checkpoint-status");
  const rawNoticesEl = document.getElementById("highbay-checkpoint-notices");
  const rawViewEl = document.getElementById("highbay-checkpoint-view");
  const rawTerminalEl = document.getElementById("highbay-terminal-region");
  if (!rawRootEl || !rawStatusEl || !rawNoticesEl || !rawViewEl || !rawTerminalEl) {
    return;
  }
  const rootEl: HTMLElement = rawRootEl;
  const skipEl: HTMLAnchorElement | null = rawSkipEl instanceof HTMLAnchorElement ? rawSkipEl : null;
  const statusEl: HTMLElement = rawStatusEl;
  const viewEl: HTMLElement = rawViewEl;
  const terminalRegionEl: HTMLElement = rawTerminalEl;
  const noticeRoot: Root = createRoot(rawNoticesEl);
  const viewRoot: Root = createRoot(viewEl);
  const terminalRoot: Root = createRoot(terminalRegionEl);

  // Session & server identity
  let session: string | null = null;
  let sessionState: SessionState = "starting";
  let signedOutReason: SignedOutReason = "no-link";
  let signedOutMessage = "";
  let projectName = "";
  let serverVersion = "";
  let initialUiBuild: string | null = null;
  let uiBuildChanged = false;
  let updateStatus: UpdateStatusResult | null = null;
  let updateProgress: UpdateProgress | null = null;
  let pendingLinkFragment: string | null = null;

  // What the Studio shows. studioReads counts the page's reads of the list
  // and its recoveries from an outage: the Studio reads its subject again
  // each time it changes. awaitingNewChange is true after the Studio asked
  // the Architect for a change, until the change is drafted and opened.
  let selection: StudioSelection = { changeId: null };
  let userChoseSelection = false;
  let awaitingNewChange = false;
  let shownChange: ChangeCardResult | null = null;
  let studioReads = 0;
  let handlingPopState = false;

  // Domain state
  let changeList: ChangeList | null = null;
  let listError: string | null = null;
  // waitOutage keeps the Studio read-only until it refreshes after a lost
  // connection or an accepted server restart.
  let waitOutage = false;
  let storyRefresh: StoryRefreshResult | null = null;

  // Team, conversation & agent choices
  let teamSnapshot: TeamSnapshot | null = null;
  let teamError: string | null = null;
  // teamAgain and conversationAgain are true when the team or the
  // conversation was asked for while a read of it ran; listReads counts the
  // reads of the list of changes started, so that only the latest applies.
  let teamAgain = false;
  let conversationAgain = false;
  let listReads = 0;
  // recoverWithList is true while the page refreshes its list after a
  // restart or after a wait outage with a new version.
  let recoverWithList = false;
  let teamConversation: TeamConversation | null = null;
  let conversationError: string | null = null;
  let agentOptions: InstalledAgentOption[] | null = null;
  let agentOptionsAttempted = false;
  let agentOptionsError: string | null = null;
  let guideChoice: RoleAgentChoice | undefined = undefined;
  let guideChoiceEdited = false;
  let workerChoices: WorkerChoices = {};
  const editedWorkerRoles = new Set<WorkerRole>();

  // Composer & rail layout state
  const composerDraftsByScope = new Map<string, ComposerDraft>();
  const composerSendErrorsByScope = new Map<string, string>();
  let railMaximized = false;
  let railCustomWidth: number | null = null;
  const sessionSentPrompts: SentPromptEntry[] = [];
  let awaitingSentMessageId: string | null = null;
  let awaitingSentRecipient: ComposerRecipient | null = null;
  let awaitingSawRoleWorking = false;

  // Terminal drawer state
  let terminalOpen = false;
  let terminalRole: StudioRole = "guide";
  let terminalAutoFocused = false;
  let terminalReturnFocusEl: HTMLElement | null = null;
  let terminalSize: TerminalDrawerSize = "default";
  let terminalCustomHeight: number | null = null;
  const terminalRestartSeq: Record<StudioRole, number> = {
    guide: 0,
    skeptic: 0,
    builder: 0,
    test_writer: 0,
  };
  let terminalActionError: string | null = null;
  let dismissedBurstSignature: string | null = null;
  let previouslyNeedsYouRoles = new Set<StudioRole>();

  // Dialogs & action errors
  let agentSettingsOpen = false;
  let teamActionError: string | null = null;
  let supportOpen = false;
  let traces: TraceSpan[] = [];
  let tracesError: string | null = null;

  // In-flight requests and rendering
  const inFlight = new Set<string>();
  let waitController: AbortController | null = null;
  let syncingRegions = false;
  let syncAgain = false;

  // isBusy reports whether a tracked request under the key is in flight.
  function isBusy(key: string): boolean {
    return inFlight.has(key);
  }

  // currentComposerScope names the composer draft of what the Studio shows:
  // each change keeps its own draft, and the project one more.
  function currentComposerScope(): string {
    return selection.changeId !== null ? "change:" + selection.changeId : "project";
  }

  // readComposerDraft returns the composer draft of what the Studio shows.
  function readComposerDraft(): ComposerDraft {
    return (
      composerDraftsByScope.get(currentComposerScope()) ?? {
        to: "guide",
        text: "",
        replyTo: null,
        context: null,
        attachments: [],
      }
    );
  }

  // updateComposerDraft changes the composer draft of what the Studio shows,
  // keeping its recipient valid and its context allowed for that recipient.
  function updateComposerDraft(patch: Partial<ComposerDraft>) {
    const scope = currentComposerScope();
    const prev = readComposerDraft();
    const merged = { ...prev, ...patch };
    const nextTo = resolveValidComposerRecipient(merged.to, teamSnapshot, changeList?.open_build !== undefined);
    const nextCtx = isContextAllowedForRecipient(merged.context, nextTo) ? merged.context : null;
    composerDraftsByScope.set(scope, {
      ...merged,
      to: nextTo,
      context: nextCtx,
      ...(nextCtx === null && merged.context !== null ? { seededText: undefined } : {}),
    });
    composerSendErrorsByScope.delete(scope);
    syncAllRegions();
  }

  // composerContextTarget returns the change and revision a composer
  // context names, or null for a context that names none.
  function composerContextTarget(ctx: ComposerContext | null): { changeId: string; requestRevision: string } | null {
    if (ctx === null) {
      return null;
    }
    if (ctx.type === "refine_change" || ctx.type === "revise_answers") {
      return { changeId: ctx.value.change_id, requestRevision: ctx.value.request_revision };
    }
    return null;
  }

  // latestKnownCardRevision returns the newest revision the page knows of a
  // change: the proposal waiting, or the revision in force.
  function latestKnownCardRevision(changeId: string): string | null {
    if (shownChange !== null && shownChange.change_id === changeId) {
      return shownChange.proposed_revision?.request_revision ?? shownChange.request_revision;
    }
    const listed = changeList?.changes.find((c) => c.change_id === changeId);
    return listed === undefined ? null : listed.proposed_revision ?? listed.request_revision;
  }

  // unsentComposerLines lists the composer's words and attachments not sent.
  function unsentComposerLines(): string[] {
    const out: string[] = [];
    for (const draft of composerDraftsByScope.values()) {
      const liveText = draft.historyBrowse !== undefined ? draft.historyBrowse.liveText : draft.text;
      if (liveText.trim() !== "") {
        out.push("Unsent Architect message: " + liveText.trim());
      }
      if (draft.attachments.length > 0) {
        out.push("Unsent attachments: " + draft.attachments.map((att) => att.name).join(", "));
      }
    }
    return out;
  }

  // hasUnsavedPageInput reports whether the user wrote anything not sent:
  // in the composer, or anywhere in the Studio.
  function hasUnsavedPageInput(): boolean {
    return unsentComposerLines().length > 0 || unsentDrafts().length > 0;
  }

  // discardAllUnsavedInput drops the composer's drafts and stops holding the
  // Studio's unsent words, so that a new link can open the page again.
  function discardAllUnsavedInput() {
    awaitingSentMessageId = null;
    awaitingSentRecipient = null;
    awaitingSawRoleWorking = false;
    composerDraftsByScope.clear();
    composerSendErrorsByScope.clear();
    forgetUnsentDrafts();
    syncAllRegions();
  }

  // allUnsavedSummaryLines lists every unsent word, for the user to copy
  // once the session ended.
  function allUnsavedSummaryLines(): string[] {
    return [...unsentDrafts().map((draft) => draft.label + ": " + draft.words), ...unsentComposerLines()];
  }

  function saveStoredSession(token: string) {
    try {
      window.localStorage.setItem(SESSION_STORAGE_KEY, token);
    } catch {
      // In-memory session remains active.
    }
  }

  function readStoredSession(): string | null {
    try {
      const val = window.localStorage.getItem(SESSION_STORAGE_KEY);
      return val !== null && val !== "" ? val : null;
    } catch {
      return null;
    }
  }

  function clearStoredSession(rejectedToken: string | null) {
    if (rejectedToken === null) {
      return;
    }
    try {
      if (window.localStorage.getItem(SESSION_STORAGE_KEY) === rejectedToken) {
        window.localStorage.removeItem(SESSION_STORAGE_KEY);
      }
    } catch {
      // Ignore storage errors.
    }
  }

  async function send<K extends OperationName>(
    op: K,
    request: Operations[K]["request"],
    signal?: AbortSignal,
  ): Promise<Outcome<Operations[K]["result"]>> {
    const route = ROUTES[op];
    const encoded = route.encode(request);
    const headers: Record<string, string> = { Accept: "application/json" };
    if (encoded.body !== undefined) {
      headers["Content-Type"] = "application/json";
    }
    const sentSession = session;
    if (sentSession !== null) {
      headers.Authorization = "Bearer " + sentSession;
    }
    let status = 0;
    let text = "";
    try {
      const response = await fetch(encoded.path, {
        method: route.method,
        headers,
        body: encoded.body,
        signal,
        cache: "no-store",
        credentials: "omit",
        redirect: "error",
      });
      status = response.status;
      text = await response.text();
    } catch {
      if (signal?.aborted) {
        return { ok: false, kind: "aborted", status: 0, message: "The request was stopped." };
      }
      return {
        ok: false,
        kind: "network",
        status: 0,
        message: "The Highbay server did not answer. Check that highbay is still running.",
      };
    }
    let parsed: unknown = undefined;
    try {
      parsed = text === "" ? undefined : JSON.parse(text);
    } catch {
      parsed = undefined;
    }
    if (status === route.success) {
      if ((text === "" || parsed !== undefined) && route.decode(parsed)) {
        return { ok: true, result: parsed };
      }
      return {
        ok: false,
        kind: "server",
        status,
        message: `The server's answer to ${op} did not match its declared result.`,
      };
    }
    const body = route.decodeFailure(status, parsed) ? parsed : undefined;
    if (status === 401) {
      clearStoredSession(sentSession);
    }
    return {
      ok: false,
      kind: status === 401 ? "session" : "server",
      status,
      message: body !== undefined ? body.message : `Request refused (HTTP ${status}).`,
      body,
    };
  }

  // sendInSession sends what the Studio and the terminals ask, and ends the
  // page's session when the server refuses it, as runTracked does for the
  // page's own reads: the user then sees that the session ended, with the
  // words they had not sent.
  async function sendInSession<K extends OperationName>(
    op: K,
    request: Operations[K]["request"],
    signal?: AbortSignal,
  ): Promise<Outcome<Operations[K]["result"]>> {
    if (session === null) {
      endSession();
      return { ok: false, kind: "session", status: 401, message: "Session ended." };
    }
    const outcome = await send(op, request, signal);
    if (!outcome.ok && outcome.kind === "session") {
      endSession();
    }
    return outcome;
  }

  async function runTracked<K extends OperationName>(
    busyKey: string,
    op: K,
    request: Operations[K]["request"],
  ): Promise<Outcome<Operations[K]["result"]>> {
    if (session === null) {
      endSession();
      return {
        ok: false,
        kind: "session",
        status: 401,
        message: "Session ended.",
      };
    }
    inFlight.add(busyKey);
    syncAllRegions();
    const outcome = await send(op, request);
    inFlight.delete(busyKey);
    if (!outcome.ok && outcome.kind === "session") {
      endSession();
    }
    syncAllRegions();
    return outcome;
  }

  // syncHistoryState writes what the Studio shows into the browser's
  // history, pushing a new entry or replacing the current one.
  function syncHistoryState(mode: "push" | "replace") {
    if (handlingPopState || sessionState !== "active" || readLinkFromFragment(window.location.hash) !== null) {
      return;
    }
    const next: HistoryStateShape =
      selection.changeId === null
        ? {}
        : selection.revision === undefined
          ? { changeId: selection.changeId }
          : { changeId: selection.changeId, revision: selection.revision };
    const prev = window.history.state;
    if (isHistoryStateShape(prev) && JSON.stringify(prev) === JSON.stringify(next)) {
      return;
    }
    const url = window.location.pathname + window.location.search;
    if (mode === "push") {
      window.history.pushState(next, "", url);
    } else {
      window.history.replaceState(next, "", url);
    }
  }

  // select shows another subject in the Studio.
  function select(next: StudioSelection, mode: "push" | "replace") {
    selection = next;
    railMaximized = false;
    syncHistoryState(mode);
    syncAllRegions();
  }

  function signOut(reason: SignedOutReason, message: string) {
    session = null;
    sessionState = "signed-out";
    signedOutReason = reason;
    signedOutMessage = message;
    rootEl.dataset.session = "none";
    statusEl.textContent =
      reason === "link-used"
        ? "This link was already used. Run highbay in your project folder."
        : "Open Highbay from your project folder.";
    syncAllRegions();
  }

  // endSession ends the page's session after the server refused it: the
  // page keeps what is on screen and stops following the server.
  function endSession() {
    if (sessionState !== "active") {
      return;
    }
    const expiredSession = session;
    session = null;
    clearStoredSession(expiredSession);
    sessionState = "ended";
    rootEl.dataset.session = "ended";
    if (waitController !== null) {
      waitController.abort();
    }
    if (pendingLinkFragment === null) {
      statusEl.textContent = "This page's Highbay session has ended.";
    }
    syncAllRegions();
  }

  // Data loaders
  async function loadAgentOptions(force = false) {
    if ((agentOptions !== null && !force) || isBusy("agent_options")) {
      return;
    }
    agentOptionsAttempted = true;
    const outcome = await runTracked("agent_options", "list_team_agent_options", {});
    if (!outcome.ok) {
      agentOptionsError = outcome.message;
      syncAllRegions();
      return;
    }
    agentOptionsError = null;
    agentOptions = outcome.result.agents;
    const saved = teamSnapshot?.saved_choices ?? {};
    if (!guideChoiceEdited) {
      guideChoice = proposeGuideChoice(agentOptions, saved);
    }
    const defaults = proposeWorkerChoices(["builder", "test_writer"], agentOptions, saved);
    for (const role of ["builder", "test_writer"] satisfies WorkerRole[]) {
      if (!editedWorkerRoles.has(role) && defaults[role] !== undefined) {
        workerChoices = { ...workerChoices, [role]: defaults[role] };
      }
    }
    syncAllRegions();
  }

  const handleLoadAgentOptions = () => {
    void loadAgentOptions(false);
  };

  const handleRefreshAgentOptions = () => {
    void loadAgentOptions(true);
  };

  // loadTeam reads the team. Asked while a read of it runs, it reads once
  // more when that read ends: the running read may have started before what
  // the page was woken for.
  async function loadTeam() {
    if (isBusy("get_team")) {
      teamAgain = true;
      return;
    }
    do {
      teamAgain = false;
      await readTeam();
    } while (teamAgain);
  }

  // readTeam reads the team once. A refusal is shown with Retry while the
  // page has no team yet (the session's own end is said elsewhere).
  async function readTeam() {
    const outcome = await runTracked("get_team", "get_team", {});
    if (!outcome.ok) {
      if (outcome.kind !== "session") {
        teamError = outcome.message;
        syncAllRegions();
      }
      return;
    }
    teamError = null;
    teamSnapshot = outcome.result;
    if (awaitingSentMessageId !== null) {
      const targetTo = awaitingSentRecipient ?? "guide";
      const targetRoles =
        targetTo === "team"
          ? teamSnapshot.roles
          : teamSnapshot.roles.filter((r) => r.role === targetTo);
      if (
        targetRoles.some(
          (r) =>
            r.state === "starting" ||
            r.state === "working" ||
            r.state === "needs_you"
        )
      ) {
        awaitingSawRoleWorking = true;
      } else if (
        awaitingSawRoleWorking &&
        targetRoles.length > 0 &&
        targetRoles.every((r) => r.state === "waiting")
      ) {
        awaitingSentMessageId = null;
        awaitingSentRecipient = null;
        awaitingSawRoleWorking = false;
      }
    }
    if (agentOptions !== null) {
      if (!guideChoiceEdited) {
        guideChoice = proposeGuideChoice(agentOptions, teamSnapshot.saved_choices);
      }
      const defaults = proposeWorkerChoices(
        ["builder", "test_writer"],
        agentOptions,
        teamSnapshot.saved_choices
      );
      for (const role of ["builder", "test_writer"] satisfies WorkerRole[]) {
        if (!editedWorkerRoles.has(role) && defaults[role] !== undefined) {
          workerChoices = { ...workerChoices, [role]: defaults[role] };
        }
      }
    }

    // Auto-open docked terminal when managed agents actively run or newly enter
    // needs_you, without stealing keyboard focus or overriding user dismissal.
    const activeTerminalRoles = teamSnapshot.roles.filter(
      (r) =>
        r.has_terminal &&
        r.terminal_managed &&
        (r.state === "needs_you" || r.state === "working" || r.state === "starting")
    );
    const signature = activeTerminalRoles
      .map((r) => `${r.role}:${r.state}:${r.attention}`)
      .join("|");
    const currentNeedsYou = new Set<StudioRole>(
      activeTerminalRoles.filter((r) => r.state === "needs_you").map((r) => r.role)
    );
    const newlyNeedsYou = activeTerminalRoles.find(
      (r) => r.state === "needs_you" && !previouslyNeedsYouRoles.has(r.role)
    );
    previouslyNeedsYouRoles = currentNeedsYou;

    if (newlyNeedsYou !== undefined) {
      terminalOpen = true;
      terminalRole = newlyNeedsYou.role;
      terminalAutoFocused = false;
    } else if (activeTerminalRoles.length > 0 && signature !== dismissedBurstSignature) {
      if (!terminalOpen) {
        const preferred =
          activeTerminalRoles.find((r) => r.role === "builder") ??
          activeTerminalRoles.find((r) => r.role === "test_writer") ??
          activeTerminalRoles[0];
        terminalOpen = true;
        terminalRole = preferred.role;
        terminalAutoFocused = false;
      }
    } else if (activeTerminalRoles.length === 0) {
      dismissedBurstSignature = null;
    }
    syncAllRegions();
  }

  // loadConversation reads the team's conversation, and stops waiting for
  // a reply once an agent answered the message the user sent. Asked while a
  // read of it runs, it reads once more when that read ends.
  async function loadConversation() {
    if (isBusy("get_team_conversation")) {
      conversationAgain = true;
      return;
    }
    do {
      conversationAgain = false;
      await readConversation();
    } while (conversationAgain);
  }

  // readConversation reads the team's conversation once.
  async function readConversation() {
    const outcome = await runTracked("get_team_conversation", "get_team_conversation", {});
    if (!outcome.ok) {
      conversationError = outcome.message;
      syncAllRegions();
      return;
    }
    conversationError = null;
    teamConversation = outcome.result;
    const visibleMessages = teamConversation.messages.filter(isUserVisibleTeamMessage);
    if (awaitingSentMessageId !== null) {
      const sentIdx = visibleMessages.findIndex((m) => m.id === awaitingSentMessageId);
      if (sentIdx >= 0 && visibleMessages.slice(sentIdx + 1).some((m) => m.sender_role !== "you")) {
        awaitingSentMessageId = null;
        awaitingSentRecipient = null;
        awaitingSawRoleWorking = false;
      }
    }
    syncAllRegions();
  }

  async function loadStoryRefresh() {
    const outcome = await runTracked("story_refresh", "get_story_refresh", {});
    if (outcome.ok) {
      storyRefresh = outcome.result;
      syncAllRegions();
    }
  }

  // loadChanges reads the project's list of changes. A change, or a
  // revision of one, that the Architect saved ends the wait for its reply to
  // the user's message: the Architect may answer by drafting or revising a
  // Change Card without a message. It opens a change the Architect just
  // drafted when the user asked for one (and is not writing another
  // request), and opens the only change of a project when the user has
  // chosen nothing yet. Every read makes the Studio read its subject again.
  async function loadChanges(): Promise<boolean> {
    // Only the latest read started applies its answer: an earlier read that
    // ends later would put back what a newer one replaced.
    listReads += 1;
    const started = listReads;
    const hadEmptyLoadedList = changeList !== null && changeList.changes.length === 0;
    const previous = new Map((changeList?.changes ?? []).map((c) => [c.change_id, c]));
    const hadListError = listError !== null;
    const outcome = await runTracked("list_changes", "list_changes", {});
    if (started !== listReads) {
      return true;
    }
    if (!outcome.ok) {
      recoverWithList = false;
      listError = outcome.message;
      if (outcome.kind !== "session") {
        statusEl.textContent = "Could not read this project's changes; trying again.";
      }
      startWaiting();
      syncAllRegions();
      return false;
    }
    listError = null;
    if (hadListError) {
      statusEl.textContent = "This page is up to date with the Highbay server again.";
    }
    changeList = outcome.result;
    studioReads += 1;
    if (recoverWithList) {
      // Restore following with the fresh list so the Studio can ask for
      // the current version of its subject before it offers actions again.
      recoverWithList = false;
      waitOutage = false;
      delete statusEl.dataset.connectionWarning;
      statusEl.textContent = "This page is up to date with the Highbay server again.";
    }

    const newlyCreated = changeList.changes.find((c) => !previous.has(c.change_id));
    // The Architect saves a revision in place while the change still needs
    // the user's agreement, and as a proposal beside an agreed change. The
    // user's own Agree (of the change, or of a proposal) and Decline change
    // revisions too, but leave the change agreed with no proposal.
    const revisedByArchitect = changeList.changes.some((c) => {
      const before = previous.get(c.change_id);
      if (before === undefined) {
        return false;
      }
      return c.proposed_revision !== undefined
        ? c.proposed_revision !== before.proposed_revision
        : c.status === "needs_confirmation" && c.request_revision !== before.request_revision;
    });
    if (
      (newlyCreated !== undefined || revisedByArchitect) &&
      awaitingSentMessageId !== null &&
      (awaitingSentRecipient === "guide" || awaitingSentRecipient === "team" || awaitingSentRecipient === null)
    ) {
      awaitingSentMessageId = null;
      awaitingSentRecipient = null;
      awaitingSawRoleWorking = false;
    }
    const writing = unsentDrafts().some((draft) => draft.label === "First goal" || draft.label === "New change request");
    if (newlyCreated !== undefined && !writing && (awaitingNewChange || (!userChoseSelection && hadEmptyLoadedList))) {
      awaitingNewChange = false;
      userChoseSelection = true;
      select({ changeId: newlyCreated.change_id }, "push");
    } else if (!userChoseSelection && changeList.changes.length === 1 && !writing) {
      userChoseSelection = true;
      select({ changeId: changeList.changes[0].change_id }, "replace");
    }
    if (changeList.changes.length === 0) {
      void loadStoryRefresh();
    }
    startWaiting();
    syncAllRegions();
    return true;
  }

  async function probeSessionBuild() {
    if (session === null || sessionState !== "active") {
      return;
    }
    const out = await send("get_browser_session", {});
    if (!out.ok) {
      if (out.kind === "session") {
        endSession();
      }
      return;
    }
    let changed = false;
    if (initialUiBuild !== null && out.result.ui_build !== initialUiBuild && !uiBuildChanged) {
      uiBuildChanged = true;
      changed = true;
    }
    const norm = (v: string) => (v.startsWith("v") ? v : "v" + v);
    if (updateStatus !== null && norm(out.result.version) === norm(updateStatus.latest_version)) {
      updateStatus = null;
      changed = true;
    }
    serverVersion = out.result.version;
    if (changed) {
      syncAllRegions();
    }
  }

  // startWaiting follows the server's changes with a long poll: each new
  // version reads the list, the team and the conversation again; a server
  // that does not answer is asked again after a growing pause, and once it
  // answers the Studio reads its subject again.
  function startWaiting() {
    if (
      waitController !== null ||
      sessionState !== "active" ||
      document.hidden ||
      changeList === null ||
      recoverWithList ||
      updateProgress?.kind === "restarting"
    ) {
      return;
    }
    let observedSince = changeList.version;
    void (async () => {
      let retryMs = WAIT_RETRY_MS;
      try {
        while (sessionState === "active" && !document.hidden && changeList !== null) {
          const since = observedSince;
          const controller = new AbortController();
          waitController = controller;
          const outcome = await send("wait_for_changes", { since }, controller.signal);
          if (controller.signal.aborted) {
            break;
          }
          if (!outcome.ok) {
            if (outcome.kind === "session") {
              endSession();
              break;
            }
            waitOutage = true;
            statusEl.dataset.connectionWarning = "true";
            statusEl.textContent = "Reconnecting to Highbay server…";
            syncAllRegions();
          } else if (outcome.result.version !== since || listError !== null) {
            recoverWithList = waitOutage;
            void probeSessionBuild();
            const [changesOk] = await Promise.all([loadChanges(), loadTeam(), loadConversation()]);
            if (controller.signal.aborted) {
              break;
            }
            if (changesOk) {
              observedSince = changeList?.version ?? outcome.result.version;
              retryMs = WAIT_RETRY_MS;
              continue;
            }
          } else {
            if (waitOutage) {
              // The list did not change, but the Studio still needs a
              // fresh read of its subject before it can offer actions.
              waitOutage = false;
              delete statusEl.dataset.connectionWarning;
              statusEl.textContent = "This page is up to date with the Highbay server again.";
              studioReads += 1;
              syncAllRegions();
            }
            retryMs = WAIT_RETRY_MS;
            continue;
          }
          if (sessionState !== "active" || document.hidden) {
            break;
          }
          // A hidden tab, ended session, or accepted restart can interrupt
          // the pause just as it can interrupt the request.
          await new Promise<void>((resolve) => {
            const timer = window.setTimeout(resolve, retryMs);
            controller.signal.addEventListener("abort", () => {
              window.clearTimeout(timer);
              resolve();
            }, { once: true });
          });
          if (controller.signal.aborted) {
            break;
          }
          retryMs = Math.min(WAIT_RETRY_MAX_MS, retryMs * 2);
        }
      } finally {
        const interrupted = waitController?.signal.aborted;
        waitController = null;
        if (interrupted) {
          startWaiting();
        }
      }
    })();
  }

  // closeTerminalDrawer closes the terminal drawer; agents that are at work
  // when it closes do not open it again until their work changes.
  function closeTerminalDrawer(restoreFocus = false) {
    const activeTerminalRoles = (teamSnapshot?.roles ?? []).filter(
      (r) =>
        r.has_terminal &&
        r.terminal_managed &&
        (r.state === "needs_you" || r.state === "working" || r.state === "starting")
    );
    dismissedBurstSignature = activeTerminalRoles.map((r) => `${r.role}:${r.state}:${r.attention}`).join("|");
    terminalOpen = false;
    const returnEl = terminalReturnFocusEl;
    terminalReturnFocusEl = null;
    syncAllRegions();
    if (restoreFocus && returnEl !== null && returnEl.isConnected) {
      returnEl.focus();
    }
  }

  // openRoleTerminal opens an agent's terminal, giving the keyboard back to
  // the button that asked when the drawer closes.
  function openRoleTerminal(role: StudioRole, invoker: HTMLElement | null = null) {
    if (invoker !== null) {
      terminalReturnFocusEl = invoker;
    }
    railMaximized = false;
    terminalOpen = true;
    terminalRole = role;
    terminalAutoFocused = true;
    terminalActionError = null;
    syncAllRegions();
  }

  // toggleRoleTerminal closes the agent's terminal when it is the one open,
  // and opens it otherwise.
  function toggleRoleTerminal(role: StudioRole, invoker: HTMLElement | null = null) {
    if (terminalOpen && terminalRole === role) {
      closeTerminalDrawer(false);
      return;
    }
    openRoleTerminal(role, invoker);
  }

  // handleSendToArchitect sends the composer's message, starting the
  // Architect with the user's choice when it is not running yet, and keeps
  // what the user wrote after the message was sent.
  async function handleSendToArchitect(
    text: string,
    context: ComposerContext | null,
    replyTo: number | null = null,
    attachments: readonly ComposerAttachment[] = [],
    to: ComposerRecipient = "guide",
  ) {
    const trimmed = text.trim();
    if (trimmed === "" && attachments.length === 0) {
      return;
    }
    const sentScope = currentComposerScope();
    const sentText = text;
    const sentAttachmentIds = new Set(attachments.map((att) => att.id));
    const effectiveTo = resolveValidComposerRecipient(to, teamSnapshot, changeList?.open_build !== undefined);
    const effectiveContext = isContextAllowedForRecipient(context, effectiveTo) ? context : null;
    const needsStart = (effectiveTo === "guide" || effectiveTo === "team") && guideRoleNeedsStart(teamSnapshot);
    const payload: Operations["send_team_message"]["request"] = {
      to: effectiveTo,
      text: trimmed,
      ...(replyTo !== null ? { reply_to: replyTo } : {}),
      ...(effectiveContext !== null ? { context: effectiveContext } : {}),
      ...(attachments.length > 0
        ? {
            attachments: attachments.map((att) => ({
              name: att.name,
              media_type: att.mediaType,
              data: att.data,
            })),
          }
        : {}),
      ...(needsStart && guideChoice !== undefined ? { guide_choice: guideChoice } : {}),
    };
    const outcome = await runTracked("send:rail:" + sentScope, "send_team_message", payload);
    if (!outcome.ok) {
      composerSendErrorsByScope.set(sentScope, outcome.message);
      syncAllRegions();
      return;
    }
    rememberSent(outcome.result.id, trimmed, effectiveTo);
    const currentInSentScope = composerDraftsByScope.get(sentScope);
    if (currentInSentScope !== undefined) {
      const remainingText =
        currentInSentScope.historyBrowse !== undefined
          ? currentInSentScope.historyBrowse.liveText
          : currentInSentScope.text === sentText || currentInSentScope.text.trim() === trimmed
            ? ""
            : currentInSentScope.text.startsWith(sentText)
              ? currentInSentScope.text.slice(sentText.length).trimStart()
              : currentInSentScope.text;
      const remainingAttachments = currentInSentScope.attachments.filter((att) => !sentAttachmentIds.has(att.id));
      const keptTo = resolveValidComposerRecipient(currentInSentScope.to, teamSnapshot, changeList?.open_build !== undefined);
      const keptContext =
        remainingText === "" && remainingAttachments.length === 0
          ? null
          : isContextAllowedForRecipient(currentInSentScope.context, keptTo)
            ? currentInSentScope.context
            : null;
      composerDraftsByScope.set(sentScope, {
        to: keptTo,
        text: remainingText,
        replyTo: null,
        context: keptContext,
        attachments: remainingAttachments,
        historyBrowse: undefined,
      });
    }
    composerSendErrorsByScope.delete(sentScope);
    await Promise.all([loadConversation(), loadTeam(), loadChanges()]);
  }

  // rememberSent records a message the user sent (from the composer or the
  // Studio): it joins the composer's history and the page waits for the
  // agent's reply.
  function rememberSent(id: string, text: string, to: ComposerRecipient) {
    if (text !== "" && !sessionSentPrompts.some((entry) => entry.id === id)) {
      sessionSentPrompts.push({ id, text });
    }
    awaitingSentMessageId = id;
    awaitingSentRecipient = to;
    awaitingSawRoleWorking = false;
  }

  // syncAllRegions draws the page again, once more if a draw asked for it.
  function syncAllRegions() {
    if (syncingRegions) {
      syncAgain = true;
      return;
    }
    syncingRegions = true;
    try {
      do {
        syncAgain = false;
        renderRegionsOnce();
      } while (syncAgain);
    } finally {
      syncingRegions = false;
    }
  }

  // keepTerminalRoleRelevant shows the Architect's terminal in the drawer
  // once the agent it showed no longer matters: it has no terminal, is
  // neither at work nor waiting on the user, and no build is open. The
  // drawer then lists no tab for that agent, and the Architect's Terminal
  // button in the Team rail closes the drawer it shows.
  function keepTerminalRoleRelevant() {
    if (terminalRole === "guide") {
      return;
    }
    const roleState = teamSnapshot?.roles.find((r) => r.role === terminalRole);
    const chip = describeRoleChip(roleState, terminalRole, changeList?.changes ?? []);
    if (!isStudioRoleRelevant(chip, changeList?.open_build !== undefined)) {
      terminalRole = "guide";
    }
  }

  // renderRegionsOnce draws the notices, the Studio (or why it is not
  // shown) and the terminal drawer.
  function renderRegionsOnce() {
    const isActive = sessionState === "active" || sessionState === "ended";
    const sessionDisabled = sessionState !== "active";
    keepTerminalRoleRelevant();
    const showTerminal = isActive && terminalOpen;
    terminalRegionEl.hidden = !showTerminal;

    flushSync(() => {
      // 1. Global notices: an ended session, a list that could not be read,
      // a link held while words are not sent, an available update.
      noticeRoot.render(
        <>
          {sessionState === "ended" ? <SessionEndedNotice unsavedLines={allUnsavedSummaryLines()} /> : null}
          {listError !== null && sessionState === "active" ? (
            <Alert id="highbay-change-list-error" variant="destructive" role="alert">
              <div className="highbay-banner-row">
                <span>{listError}</span>
                <Button variant="secondary" onClick={() => void loadChanges()}>
                  Retry
                </Button>
              </div>
            </Alert>
          ) : null}
          {pendingLinkFragment !== null ? (
            <Alert id="highbay-pending-link" variant="warning" role="status">
              <div className="highbay-banner-row">
                <span>
                  You opened a new Highbay link while words you wrote on this page are not sent (each link expires
                  two minutes after it was printed). Send or discard them first.
                </span>
                <div className="highbay-toolbar-actions">
                  {hasUnsavedPageInput() ? (
                    <Button id="highbay-discard-draft" variant="ghost" onClick={discardAllUnsavedInput}>
                      Discard edits
                    </Button>
                  ) : null}
                  <Button
                    id="highbay-open-pending-link"
                    variant="secondary"
                    disabled={hasUnsavedPageInput()}
                    onClick={() => {
                      if (pendingLinkFragment !== null) {
                        window.location.hash = pendingLinkFragment;
                        window.location.reload();
                      }
                    }}
                  >
                    Open link
                  </Button>
                </div>
              </div>
            </Alert>
          ) : null}
          <UpdateBanner
            available={updateStatus}
            progress={updateProgress}
            uiBuildChanged={uiBuildChanged}
            hasUnsavedInput={hasUnsavedPageInput()}
            disabled={sessionDisabled}
            onInstall={() => {
              if (updateStatus === null) {
                return;
              }
              const target = updateStatus.latest_version;
              updateProgress = { kind: "installing", targetVersion: target };
              syncAllRegions();
              void (async () => {
                const out = await sendInSession("apply_update", { version: target });
                if (!out.ok) {
                  updateProgress = {
                    kind: out.status === 409 ? "conflict" : "error",
                    targetVersion: target,
                    message: out.message,
                  };
                  syncAllRegions();
                  return;
                }
                await waitForUpdatedServer(out.result.version);
              })();
            }}
            onCheckRestart={(targetVersion) => {
              void waitForUpdatedServer(targetVersion);
            }}
            onReload={() => window.location.reload()}
          />
        </>
      );

      // 2. The Studio, or why it is not shown.
      if (sessionState === "starting") {
        viewEl.dataset.stage = "starting";
        viewRoot.render(<p className="highbay-muted">Opening Highbay…</p>);
      } else if (sessionState === "signed-out") {
        viewEl.dataset.stage = "signed-out";
        viewRoot.render(<SignedOutView reason={signedOutReason} message={signedOutMessage} />);
      } else if (changeList === null || teamSnapshot === null) {
        viewEl.dataset.stage = "loading";
        viewRoot.render(
          <div className="studio-page-status" role="status">
            <p>Loading project…</p>
            {teamError !== null ? (
              <Alert variant="destructive" role="alert">
                <div className="highbay-banner-row">
                  <span>The team could not be read: {teamError}</span>
                  <Button
                    variant="secondary"
                    disabled={isBusy("get_team") || sessionDisabled}
                    onClick={() => void loadTeam()}
                  >
                    Retry
                  </Button>
                </div>
              </Alert>
            ) : null}
          </div>
        );
      } else {
        viewEl.dataset.stage = "studio";
        viewEl.dataset.subject = selection.changeId ?? "repository_head";
        viewRoot.render(
          <StudioPage
            send={sendInSession}
            projectName={projectName}
            selection={selection}
            onSelect={(next) => {
              userChoseSelection = true;
              awaitingNewChange = false;
              select(next, "push");
            }}
            changes={changeList}
            team={teamSnapshot}
            version={changeList.version + "#" + studioReads}
            guideChoice={guideRoleNeedsStart(teamSnapshot) ? guideChoice : undefined}
            workerChoices={choicesForRoles(["builder", "test_writer"], workerChoices)}
            onChanged={() => {
              void loadChanges();
              void loadTeam();
            }}
            following={!waitOutage && listError === null && sessionState === "active"}
            onMessageSent={(message, request, asksForChange) => {
              if (request.to !== "skeptic") {
                rememberSent(message.id, request.text, request.to);
              }
              if (asksForChange) {
                awaitingNewChange = true;
              }
              void loadConversation();
            }}
            onShown={(change) => {
              if (shownChange !== change) {
                shownChange = change;
                window.setTimeout(syncAllRegions, 0);
              }
            }}
            rail={renderRail(sessionDisabled)}
            menu={renderMenu(sessionDisabled)}
            onOpenTerminal={(role, invoker) => toggleRoleTerminal(role.role, invoker)}
            terminalOpen={showTerminal ? terminalRole : undefined}
            railWidth={railCustomWidth}
            railMaximized={railMaximized}
          />
        );
      }

      // 3. The docked agent terminal.
      if (showTerminal) {
        terminalRoot.render(
          <TerminalDrawer
            open={true}
            activeRole={terminalRole}
            autoFocus={terminalAutoFocused}
            size={terminalSize}
            customHeight={terminalCustomHeight}
            hasOpenBuild={changeList?.open_build !== undefined}
            teamSnapshot={teamSnapshot}
            changes={changeList?.changes ?? []}
            disabled={sessionDisabled}
            restartingRole={ROLE_ORDER.find((r) => isBusy("restart:" + r)) ?? null}
            restartSeqByRole={terminalRestartSeq}
            actionError={terminalActionError}
            onSelectRole={(role) => {
              terminalRole = role;
              terminalAutoFocused = true;
              terminalActionError = null;
              syncAllRegions();
            }}
            onConsumeAutoFocus={() => {
              terminalAutoFocused = false;
            }}
            onCreateTicket={async (
              role: StudioRole,
              signal: AbortSignal,
            ): Promise<TerminalTicketOutcome> => {
              const out = await sendInSession("create_terminal_ticket", { role }, signal);
              if (!out.ok) {
                return { ok: false, message: out.message };
              }
              return { ok: true, ticket: out.result.ticket };
            }}
            onChangeSize={(next) => {
              terminalSize = next;
              syncAllRegions();
            }}
            onChangeCustomHeight={(next) => {
              terminalCustomHeight = next;
              syncAllRegions();
            }}
            onRestart={(role) => {
              void (async () => {
                terminalActionError = null;
                const choice = role === "guide" ? guideChoice : workerChoices[role];
                const out = await runTracked("restart:" + role, "restart_team_role", {
                  role,
                  ...(choice !== undefined ? { choice } : {}),
                });
                if (!out.ok) {
                  terminalActionError = out.message;
                  syncAllRegions();
                  return;
                }
                terminalRestartSeq[role]++;
                await loadTeam();
              })();
            }}
            onClose={() => {
              closeTerminalDrawer(true);
            }}
          />
        );
      } else {
        terminalRoot.render(null);
      }
    });
  }

  // renderRail draws the conversation with the Architect for the Studio's
  // rail, with the composer's draft for what the Studio shows.
  function renderRail(sessionDisabled: boolean): React.ReactNode {
    const scope = currentComposerScope();
    const draft = readComposerDraft();
    const ctxTarget = composerContextTarget(draft.context);
    const latestRev = ctxTarget !== null ? latestKnownCardRevision(ctxTarget.changeId) : null;
    const staleHold = ctxTarget !== null && latestRev !== null && ctxTarget.requestRevision !== latestRev;
    const staleContextBanner =
      staleHold && latestRev !== null ? (
        <Alert id="highbay-composer-stale-context" variant="warning" role="status">
          <div className="highbay-banner-row">
            <span>The Architect updated this plan after you attached this context.</span>
            <div className="highbay-toolbar-actions">
              <Button
                id="highbay-composer-update-context"
                variant="secondary"
                disabled={sessionDisabled}
                onClick={() => {
                  const cur = readComposerDraft().context;
                  if (cur?.type === "refine_change") {
                    updateComposerDraft({
                      context: { type: "refine_change", value: { ...cur.value, request_revision: latestRev } },
                    });
                  } else if (cur?.type === "revise_answers") {
                    updateComposerDraft({
                      context: { type: "revise_answers", value: { ...cur.value, request_revision: latestRev } },
                    });
                  }
                }}
              >
                Use latest plan
              </Button>
              <Button
                variant="ghost"
                disabled={sessionDisabled}
                onClick={() => updateComposerDraft({ context: null, seededText: undefined })}
              >
                Remove context
              </Button>
            </div>
          </div>
        </Alert>
      ) : null;
    const visibleMessages = (teamConversation?.messages ?? []).filter(isUserVisibleTeamMessage);
    const guideState = teamSnapshot?.roles.find((r) => r.role === "guide");
    const architectWorking = guideState?.state === "starting" || guideState?.state === "working";
    const compactWelcomeIdle =
      selection.changeId === null &&
      changeList !== null &&
      changeList.changes.length === 0 &&
      visibleMessages.length === 0 &&
      !architectWorking &&
      draft.text.trim() === "" &&
      draft.context === null &&
      draft.attachments.length === 0;
    return (
      <ConversationRail
        visible={true}
        compactWelcomeIdle={compactWelcomeIdle}
        maximized={railMaximized}
        customWidth={railCustomWidth}
        primarySend={false}
        staleHold={staleHold}
        staleContextBanner={staleContextBanner}
        conversation={teamConversation}
        snapshot={teamSnapshot}
        changeList={changeList}
        storyRefresh={storyRefresh}
        changes={changeList?.changes ?? []}
        activeCard={selection.changeId !== null && shownChange?.change_id === selection.changeId ? shownChange : null}
        sessionSentPrompts={sessionSentPrompts}
        awaitingSentMessageId={awaitingSentMessageId}
        awaitingRecipient={awaitingSentRecipient}
        teamLoading={isBusy("get_team")}
        loading={isBusy("get_team_conversation")}
        sending={isBusy("send:rail:" + scope)}
        error={conversationError}
        sendError={composerSendErrorsByScope.get(scope) ?? null}
        disabled={sessionDisabled}
        draft={draft}
        guideChoice={guideChoice}
        agentOptions={agentOptions}
        agentOptionsLoading={isBusy("agent_options")}
        agentOptionsAttempted={agentOptionsAttempted}
        agentOptionsError={agentOptionsError}
        onRefresh={() => void loadConversation()}
        onDraftChange={(patch) => updateComposerDraft(patch)}
        onToggleMaximize={() => {
          railMaximized = !railMaximized;
          syncAllRegions();
        }}
        onCustomWidthChange={(width) => {
          railCustomWidth = width;
          syncAllRegions();
        }}
        onOpenRoleTerminal={(role, invoker) => openRoleTerminal(role, invoker)}
        onLoadAgentOptions={handleLoadAgentOptions}
        onRetryAgentOptions={handleRefreshAgentOptions}
        onOpenAgentSettings={() => {
          agentSettingsOpen = true;
          syncAllRegions();
        }}
        onSend={() =>
          void handleSendToArchitect(draft.text, draft.context, draft.replyTo, draft.attachments, draft.to)
        }
      />
    );
  }

  // renderMenu draws the page's own controls for the end of the Studio's
  // bar: the agent and model dialog and Support info.
  function renderMenu(sessionDisabled: boolean): React.ReactNode {
    return (
      <ShellMenu
        projectName={projectName}
        serverVersion={serverVersion}
        changeList={changeList}
        teamSnapshot={teamSnapshot}
        disabled={sessionDisabled}
        agentSettingsOpen={agentSettingsOpen}
        agentOptions={agentOptions}
        agentOptionsLoading={isBusy("agent_options")}
        agentOptionsAttempted={agentOptionsAttempted}
        agentOptionsError={agentOptionsError}
        guideChoice={guideChoice}
        workerChoices={workerChoices}
        restartingRole={ROLE_ORDER.find((r) => isBusy("restart:" + r)) ?? null}
        startingWorkers={isBusy("start_workers")}
        dismissingNotice={isBusy("dismiss_notice")}
        teamActionError={teamActionError}
        supportOpen={supportOpen}
        traces={traces}
        tracesLoading={isBusy("traces")}
        tracesError={tracesError}
        onOpenAgentSettings={() => {
          agentSettingsOpen = true;
          teamActionError = null;
          syncAllRegions();
        }}
        onCloseAgentSettings={() => {
          agentSettingsOpen = false;
          syncAllRegions();
        }}
        onLoadAgentOptions={handleLoadAgentOptions}
        onRefreshAgentOptions={handleRefreshAgentOptions}
        onDismissSingleFamilyNotice={() => {
          void (async () => {
            teamActionError = null;
            const out = await runTracked("dismiss_notice", "dismiss_team_notice", { notice: "single_agent_family" });
            if (!out.ok) {
              teamActionError = out.message;
              syncAllRegions();
              return;
            }
            await loadTeam();
          })();
        }}
        onGuideChoiceChange={(choice) => {
          guideChoiceEdited = true;
          guideChoice = choice;
          syncAllRegions();
        }}
        onWorkerChoiceChange={(role, choice) => {
          editedWorkerRoles.add(role);
          workerChoices = { ...workerChoices, [role]: choice };
          syncAllRegions();
        }}
        onRestartRoleWithChoice={(role, choice) => {
          void (async () => {
            teamActionError = null;
            const outcome = await runTracked("restart:" + role, "restart_team_role", {
              role,
              ...(choice !== undefined ? { choice } : {}),
            });
            if (!outcome.ok) {
              teamActionError = outcome.message;
              syncAllRegions();
              return;
            }
            terminalRestartSeq[role]++;
            await loadTeam();
          })();
        }}
        onStartConfiguredWorkers={() => {
          void (async () => {
            teamActionError = null;
            const choices = choicesForRoles(["builder", "test_writer"], workerChoices);
            const outcome = await runTracked("start_workers", "start_team_agents", { choices });
            if (!outcome.ok) {
              teamActionError = outcome.message;
              syncAllRegions();
              return;
            }
            agentSettingsOpen = false;
            await loadTeam();
          })();
        }}
        onOpenSupportInfo={() => {
          supportOpen = true;
          tracesError = null;
          void loadTraces();
          syncAllRegions();
        }}
        onCloseSupportInfo={() => {
          supportOpen = false;
          syncAllRegions();
        }}
        onRefreshTraces={() => void loadTraces()}
      />
    );
  }

  // loadTraces reads the recent operations Support info shows.
  async function loadTraces() {
    const out = await runTracked("traces", "list_traces", { status: "all", limit: 20 });
    if (out.ok) {
      traces = out.result.spans;
    } else {
      tracesError = out.message;
    }
    syncAllRegions();
  }

  // waitForUpdatedServer takes over from the ordinary change wait until the
  // page's session sees the requested release or the restart check expires.
  async function waitForUpdatedServer(targetVersion: string) {
    const normalizedTarget = targetVersion.startsWith("v") ? targetVersion : "v" + targetVersion;
    updateProgress = { kind: "restarting", targetVersion: normalizedTarget };
    waitController?.abort();
    waitOutage = true;
    recoverWithList = false;
    if (statusEl.dataset.connectionWarning !== undefined) {
      delete statusEl.dataset.connectionWarning;
      statusEl.textContent = "";
    }
    syncAllRegions();
    const controller = new AbortController();
    const timer = window.setTimeout(() => controller.abort(), 30000);
    try {
      while (!controller.signal.aborted && session !== null) {
        const out = await send("get_browser_session", {}, controller.signal);
        if (out.ok) {
          const observed = out.result.version.startsWith("v")
            ? out.result.version
            : "v" + out.result.version;
          if (observed === normalizedTarget) {
            if (initialUiBuild !== null && out.result.ui_build !== initialUiBuild) {
              uiBuildChanged = true;
            }
            serverVersion = out.result.version;
            updateStatus = null;
            updateProgress = { kind: "ready", version: normalizedTarget };
            recoverWithList = true;
            syncAllRegions();
            void loadTeam();
            void loadConversation();
            await loadChanges();
            return;
          }
        } else if (out.kind === "session") {
          endSession();
          return;
        }
        await new Promise<void>((resolve) => window.setTimeout(resolve, 300));
      }
      if (session !== null) {
        updateProgress = {
          kind: "restart_failed",
          targetVersion: normalizedTarget,
          message: `Highbay ${normalizedTarget} is still restarting. Check again in a moment.`,
        };
        syncAllRegions();
      }
    } finally {
      window.clearTimeout(timer);
      startWaiting();
    }
  }

  // start signs the page in (with the link in the address, or the session
  // the browser kept), then reads the list of changes, the team and the
  // conversation, showing what the history entry names.
  async function start() {
    const initialHistory = isHistoryStateShape(window.history.state) ? window.history.state : null;
    const link = readLinkFromFragment(window.location.hash);
    if (window.location.hash !== "") {
      window.history.replaceState(link !== null ? null : initialHistory, "", window.location.pathname + window.location.search);
    }

    if (link !== null) {
      statusEl.textContent = "Opening Highbay…";
      const out = await send("exchange_browser_link", { link });
      if (!out.ok) {
        signOut(out.status === 422 ? "link-used" : "link-failed", out.message);
        return;
      }
      session = out.result.session;
      projectName = out.result.project_name;
      serverVersion = out.result.version;
      initialUiBuild = out.result.ui_build;
      saveStoredSession(session);
    } else {
      const stored = readStoredSession();
      if (stored === null) {
        signOut("no-link", "");
        return;
      }
      session = stored;
      const out = await send("get_browser_session", {});
      if (!out.ok) {
        session = null;
        if (out.kind === "session") {
          clearStoredSession(stored);
          signOut("no-link", "");
        } else {
          signOut("link-failed", out.message);
        }
        return;
      }
      session = out.result.session;
      projectName = out.result.project_name;
      serverVersion = out.result.version;
      initialUiBuild = out.result.ui_build;
    }

    sessionState = "active";
    rootEl.dataset.session = "active";
    statusEl.textContent = "Highbay ready.";

    if (/^v?\d+\.\d+\.\d+$/.test(serverVersion)) {
      void sendInSession("get_update_status", {}).then((out) => {
        if (out.ok && out.result.update_available) {
          updateStatus = out.result;
          syncAllRegions();
        }
      });
    }

    if (initialHistory !== null) {
      userChoseSelection = true;
      selection = selectionOf(initialHistory);
    }

    await Promise.all([loadChanges(), loadTeam(), loadConversation()]);
    syncHistoryState("replace");
  }

  if (skipEl !== null) {
    skipEl.addEventListener("click", (event) => {
      event.preventDefault();
      viewEl.focus();
    });
  }

  // The page offers what waits for the Studio's unsent words (a new link,
  // an update) again once the Studio holds none.
  onUnsentChange(syncAllRegions);

  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      if (waitController !== null) {
        waitController.abort();
      }
      return;
    }
    if (sessionState === "active") {
      void probeSessionBuild();
      startWaiting();
    }
  });

  // The Studio warns about its own unsent words; the page warns about the
  // composer's.
  window.addEventListener("beforeunload", (event) => {
    if (unsentComposerLines().length > 0) {
      event.preventDefault();
    }
  });

  window.addEventListener("popstate", (event) => {
    if (readLinkFromFragment(window.location.hash) !== null || sessionState !== "active") {
      return;
    }
    if (isHistoryStateShape(event.state)) {
      handlingPopState = true;
      try {
        userChoseSelection = true;
        selection = selectionOf(event.state);
        syncAllRegions();
      } finally {
        handlingPopState = false;
      }
    }
  });

  window.addEventListener("hashchange", () => {
    const fragment = window.location.hash;
    if (readLinkFromFragment(fragment) === null) {
      return;
    }
    if (!hasUnsavedPageInput()) {
      window.location.reload();
      return;
    }
    const kept: HistoryStateShape =
      selection.changeId === null
        ? {}
        : selection.revision === undefined
          ? { changeId: selection.changeId }
          : { changeId: selection.changeId, revision: selection.revision };
    window.history.replaceState(kept, "", window.location.pathname + window.location.search);
    pendingLinkFragment = fragment;
    statusEl.textContent = "You opened a new Highbay link. Send or discard what you wrote, then choose Open link.";
    syncAllRegions();
  });

  syncAllRegions();
  void start();
}

bootstrapViewsPage();
