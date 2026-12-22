// Docked Agents room controller: Project channel draft/messages, anchored Needs you
// tray and arrival toast state, silent server-owned question dismissal, role
// terminals, and immediate-save model choices.
import { questionActivitySubject } from "./domain/activity";
import { encodeAttachments } from "./domain/attachments";
import {
  decodeRecipient, encodeRecipient, messageDeliveryStatus, replyRecipientForMessage,
  teamMessageRefKey, teamMessageRefMatches,
  type ChannelRecipientTarget, type MessageDeliveryTracker,
} from "./domain/conversation";
import { modelForSave, type AgentChoices, type AgentRestartFailure, type ModelAction, type ModelActionFailure } from "./domain/launch-choices";
import type { WorkspaceAddress } from "./domain/journey";
import { hasProposalQuestions } from "./domain/proposal-feedback";
import { createActivityDraftActions, personReplyKey, postedFromSend, type AgentMessageDraft } from "./features/agents/message-draft";
import {
  isConfigurableAgentRole, roleOwesRestart, serverRoleAttentionByHandle,
  type ConfigurableAgentRole, type RoleAttentionMap,
} from "./domain/roles";
import type {
  ListTeamAgentOptionsResponseBody, ListTeamInstalledAgentsResponseBody, Operations, PersonQuestionRequest, RoleAgentChoice,
  TeamConversation, TeamMessage, TeamMessageRef, TeamRoleState, TeamSnapshot,
  WorkspaceActivity, WorkspaceAttention,
} from "./types";
import {
  activityPreferenceKey,
  type AgentsTab, type WorkspaceRequest,
} from "./workspace-route";
import { isNarrowEditableFocused } from "./ui";
import { draftKey, saveStoredValue, storedValue } from "./browser-storage";

// ChannelDraft keeps the text and routing of one unsent channel message together.
interface ChannelDraft {
  // words is the message text the person has not sent.
  readonly words: string;
  // recipient is the selection to restore with that text.
  readonly recipient: ChannelRecipientTarget;
  // replyTo names the parent only when the draft replies within the channel.
  readonly replyTo: number | undefined;
}

// ChannelReadingPosition restores the displayed window when the dock unmounts.
export interface ChannelReadingPosition {
  firstVisibleID: string | null;
  seenID?: string;
  scrollTop: number;
  following: boolean;
  hasOffscreenLatest?: boolean;
  followSeq?: number;
}

// AgentActivitySelection identifies the exact agent and work the person opened.
export interface AgentActivitySelection {
  role: Pick<TeamRoleState, "handle" | "role" | "service_key">;
  subject: WorkspaceActivity["subject"];
  question?: Pick<PersonQuestionRequest, "question_id" | "message"> & { postedReplyID?: string };
}

export interface AgentsControllerHost {
  draftScope: string;
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  isSessionActive: () => boolean;
}

// A new composer lets the server choose the addressee.
const emptyChannelDraft: ChannelDraft = { words: "", recipient: { to: "team" }, replyTo: undefined };

export function createAgentsController(host: AgentsControllerHost) {
  const channelDraftKey = draftKey(host.draftScope, "channel-draft");
  const channelRecipientKey = draftKey(host.draftScope, "channel-recipient");
  const channelReplyKey = draftKey(host.draftScope, "channel-reply");
  const channelReading: ChannelReadingPosition = {
    firstVisibleID: null, following: true, scrollTop: 0, hasOffscreenLatest: false,
  };
  let quickMessageRestoreFrame: number | null = null;
  let quickMessageRestoreOpener: HTMLElement | null = null;
  let agentActivityOpener: HTMLButtonElement | undefined;
  let terminalOpener: HTMLElement | undefined;
  let hasInitializedWaiting = false;
  const knownMessageKeys = new Set<string>();
  const initialAgentActions: {
    pendingModelAction: ModelAction | null;
    modelActionFailure: ModelActionFailure | null;
    restartFailure: AgentRestartFailure | null;
  } = {
    pendingModelAction: null,
    modelActionFailure: null,
    restartFailure: null,
  };
  const state = {
    ...initialAgentActions,
    open: false,
    tab: "activity" as AgentsTab,
    opener: null as HTMLElement | null,
    modelsOpener: null as HTMLButtonElement | null,
    needsYouOpen: false,
    activityFocusHandle: null as string | null,
    selectedAgentActivity: undefined as AgentActivitySelection | undefined,
    arrivalToastKey: null as string | null,
    dismissingQuestionIDs: new Set<string>(),
    dismissQuestionError: null as string | null,
    // Message keys of every person question Needs you has shown this
    // session, so Project channel keeps their service posts visible after
    // the question settles.
    personQuestionMessageKeys: new Set<string>(),
    installedChoices: null as ListTeamInstalledAgentsResponseBody | null,
    checkingInstalledChoices: false,
    installedChoicesError: null as string | null,
    get waitingForInstalledChoices(): boolean {
      return this.checkingInstalledChoices || (this.installedChoices === null && this.installedChoicesError === null);
    },
    optionsChecked: false,
    options: null as ListTeamAgentOptionsResponseBody | null,
    refreshingOptions: false,
    optionsError: null as string | null,
    modelDraft: {} as AgentChoices,
    conversation: null as TeamConversation | null,
    acceptedMessages: [] as TeamMessage[],
    channelReading,
    readConversationVersion: undefined as string | undefined,
    channelDraft: restoreChannelDraft(),
    agentMessageDrafts: new Map<string, AgentMessageDraft>(),
    agentComposerKey: null as string | null,
    channelFiles: [] as File[],
    focusComposerSeq: 0,
    focusMessageID: null as string | null,
    focusMessageSeq: 0,
    quickMessageOpen: false,
    quickMessageOpener: null as HTMLElement | null,
    sendingMessage: false,
    channelError: null as string | null,
    channelReadError: null as string | null,
    terminal: null as TeamRoleState | null,
    terminalExpanded: false,
    get visibleTerminalHandle(): string | undefined {
      return this.open && this.tab === "activity" ? this.terminal?.handle : undefined;
    },
    focusTerminalHandle: null as string | null,
    restartRole: false,
    restartingHandle: null as string | null,
    terminalRevisions: new Map<string, number>(),
  };

  // restoreChannelDraft reopens the saved text with its recipient and channel parent.
  function restoreChannelDraft(): ChannelDraft {
    const seq = Number(storedValue(channelReplyKey));
    return {
      words: storedValue(channelDraftKey) ?? "",
      recipient: decodeRecipient(storedValue(channelRecipientKey)) ?? emptyChannelDraft.recipient,
      replyTo: Number.isSafeInteger(seq) && seq > 0 ? seq : undefined,
    };
  }

  function cancelQuickMessageRestore() {
    if (quickMessageRestoreFrame !== null && typeof window !== "undefined") {
      window.cancelAnimationFrame(quickMessageRestoreFrame);
    }
    quickMessageRestoreFrame = null;
    quickMessageRestoreOpener = null;
  }

  function reconcileRoles(
    roles: readonly TeamRoleState[],
    waiting: readonly WorkspaceAttention[] = [],
  ) {
    const failure = state.restartFailure;
    if (failure !== null) {
      const matching = roles.find((item) => item.handle === failure.handle);
      // Models can restart a healthy terminal to apply a preference. Recovery
      // from a stopped terminal follows the server's attention state instead.
      if (matching === undefined || matching.availability === "connected" || matching.state === "starting" ||
        (failure.source === "workspace" && !roleOwesRestart(matching, serverRoleAttentionByHandle(waiting)))) {
        state.restartFailure = null;
      }
    }

    const activeMessages = new Map<string, number>();
    for (const { request } of waiting) {
      if (request.type === "person_question") {
        const message = request.value.message;
        const key = teamMessageRefKey(message);
        activeMessages.set(key, message.sent_at_ms);
        state.personQuestionMessageKeys.add(key);
      }
    }
    if (!hasInitializedWaiting) {
      for (const key of activeMessages.keys()) knownMessageKeys.add(key);
      hasInitializedWaiting = true;
      return;
    }

    let latestArrival: { key: string; sentAtMs: number } | null = null;
    for (const [key, sentAtMs] of activeMessages) {
      if (knownMessageKeys.has(key)) continue;
      knownMessageKeys.add(key);
      if (latestArrival === null || sentAtMs > latestArrival.sentAtMs ||
          (sentAtMs === latestArrival.sentAtMs && key > latestArrival.key)) {
        latestArrival = { key, sentAtMs };
      }
    }
    if (state.arrivalToastKey !== null && !activeMessages.has(state.arrivalToastKey)) {
      state.arrivalToastKey = null;
    }
    const channelVisible = state.open && state.tab === "channel";
    if (latestArrival !== null && !channelVisible && !state.needsYouOpen && !isNarrowEditableFocused()) {
      state.arrivalToastKey = latestArrival.key;
      state.dismissQuestionError = null;
    }
  }

  function resetSession() {
    state.conversation = null;
    state.acceptedMessages = [];
    state.channelReading = { firstVisibleID: null, following: true, scrollTop: 0, hasOffscreenLatest: false };
    state.readConversationVersion = undefined;
    state.channelReadError = null;
    state.restartingHandle = null;
    state.needsYouOpen = false;
    state.modelsOpener = null;
    state.activityFocusHandle = null;
    state.selectedAgentActivity = undefined;
    state.terminal = null;
    state.terminalExpanded = false;
    state.focusTerminalHandle = null;
    state.terminalRevisions.clear();
    state.arrivalToastKey = null;
    state.dismissingQuestionIDs = new Set<string>();
    state.dismissQuestionError = null;
    state.personQuestionMessageKeys = new Set<string>();
    hasInitializedWaiting = false;
    knownMessageKeys.clear();
    state.restartFailure = null;
    state.modelActionFailure = null;
  }

  function rememberChannelReading(position: ChannelReadingPosition) {
    state.channelReading = position;
  }

  function hasUnsavedDraft(): boolean {
    return state.channelDraft.words.length > 0 || state.channelFiles.length > 0 || agentDraftWords().length > 0;
  }

  function agentDraftWords(): string[] {
    return Array.from(state.agentMessageDrafts.values()).map(({ words }) => words).filter(Boolean);
  }

  function rememberAcceptedMessage(message: TeamMessage) {
    state.acceptedMessages = [
      ...state.acceptedMessages.filter((item) => item.id !== message.id),
      message,
    ];
  }

  // mergedMessages combines the last loaded transcript, any accepted user sends
  // not yet observed in that transcript, and the live recent_messages window so
  // bursts while Channel is closed never drop a pending receipt or reply parent.
  function mergedMessages(team: TeamSnapshot): readonly TeamMessage[] {
    const byID = new Map<string, TeamMessage>();
    if (state.conversation !== null && state.conversation.team === team.team) {
      for (const item of state.conversation.messages) byID.set(item.id, item);
    }
    for (const item of state.acceptedMessages) {
      if (item.target === team.channel || item.target.startsWith("@")) {
        byID.set(item.id, item);
      }
    }
    for (const item of team.recent_messages) {
      byID.set(item.id, item);
    }
    return Array.from(byID.values()).sort((left, right) => {
      if (left.target === right.target && left.seq !== right.seq) return left.seq - right.seq;
      if (left.sent_at_ms !== right.sent_at_ms) return left.sent_at_ms - right.sent_at_ms;
      return left.seq - right.seq;
    });
  }

  function resetChannelReadingToLatest(seenID: string) {
    state.channelReading = {
      firstVisibleID: null,
      seenID,
      scrollTop: state.channelReading.scrollTop,
      following: true,
      hasOffscreenLatest: false,
      followSeq: (state.channelReading.followSeq ?? 0) + 1,
    };
  }

  function deliveryTracker(
    team: TeamSnapshot | undefined,
    roleAttention: RoleAttentionMap = new Map(),
  ): MessageDeliveryTracker | undefined {
    if (team === undefined) return undefined;
    const source = mergedMessages(team);
    return messageDeliveryStatus(source, team.roles, team.channel || state.conversation?.channel, roleAttention);
  }

  function setNeedsYouOpen(open: boolean) {
    if (state.needsYouOpen === open) return;
    state.needsYouOpen = open;
    if (open) {
      state.arrivalToastKey = null;
      state.dismissQuestionError = null;
      void host.refresh();
    }
    host.render();
  }

  function hideArrivalToast() {
    if (state.arrivalToastKey === null) return;
    state.arrivalToastKey = null;
    host.render();
  }

  async function dismissQuestion(questionID: string, messageKey?: string): Promise<boolean> {
    if (state.dismissingQuestionIDs.has(questionID) || !host.canAct()) return false;
    const next = new Set(state.dismissingQuestionIDs);
    next.add(questionID);
    state.dismissingQuestionIDs = next;
    state.dismissQuestionError = null;
    host.render();
    try {
      const result = await host.request("dismiss_person_question", { question_id: questionID });
      if (result.ok || result.status === 409) {
        if (messageKey !== undefined && state.arrivalToastKey === messageKey) state.arrivalToastKey = null;
        state.readConversationVersion = undefined;
        await host.refresh();
        return true;
      }
      state.dismissQuestionError = result.message;
      return false;
    } finally {
      if (state.dismissingQuestionIDs.has(questionID)) {
        const remaining = new Set(state.dismissingQuestionIDs);
        remaining.delete(questionID);
        state.dismissingQuestionIDs = remaining;
      }
      host.render();
    }
  }

  function openQuickMessage(recipient?: ChannelRecipientTarget) {
    if (recipient !== undefined) {
      updateChannelDraft({ ...state.channelDraft, recipient });
    }
    if (state.open && state.tab === "channel") {
      state.quickMessageOpen = false;
      state.quickMessageOpener = null;
      cancelQuickMessageRestore();
      state.focusComposerSeq++;
      host.render();
      return;
    }
    if (!state.quickMessageOpen) {
      const pendingOpener = quickMessageRestoreOpener;
      cancelQuickMessageRestore();
      state.quickMessageOpener = pendingOpener !== null && pendingOpener.isConnected
        ? pendingOpener
        : typeof document !== "undefined" && document.activeElement instanceof HTMLElement
          ? document.activeElement
          : null;
    }
    state.quickMessageOpen = true;
    host.render();
  }

  function closeQuickMessage() {
    if (!state.quickMessageOpen) return;
    const opener = state.quickMessageOpener;
    state.quickMessageOpen = false;
    state.quickMessageOpener = null;
    cancelQuickMessageRestore();
    host.render();
    if (typeof window !== "undefined" && opener !== null) {
      quickMessageRestoreOpener = opener;
      quickMessageRestoreFrame = window.requestAnimationFrame(() => {
        quickMessageRestoreFrame = null;
        quickMessageRestoreOpener = null;
        if (!state.quickMessageOpen && !(state.open && state.tab === "channel") && opener.isConnected) {
          opener.focus();
        }
      });
    }
  }

  function toggleQuickMessage() {
    if (state.open && state.tab === "channel") {
      state.quickMessageOpen = false;
      state.quickMessageOpener = null;
      cancelQuickMessageRestore();
      state.focusComposerSeq++;
      host.render();
      return;
    }
    if (state.quickMessageOpen) closeQuickMessage();
    else openQuickMessage();
  }

  function focusAgentInChannel(role: TeamRoleState, messageID?: string, recent?: readonly TeamMessage[]) {
    const byID = new Map<string, TeamMessage>();
    for (const item of state.conversation?.messages ?? []) byID.set(item.id, item);
    for (const item of recent ?? []) byID.set(item.id, item);
    const messages = Array.from(byID.values()).sort((left, right) => {
      if (left.target === right.target && left.seq !== right.seq) return left.seq - right.seq;
      return left.sent_at_ms - right.sent_at_ms;
    });
    let targetID = messageID ?? null;
    if (targetID === null) {
      for (let i = messages.length - 1; i >= 0; i--) {
        if (messages[i].sender === role.handle && messages[i].sender_role !== "service") {
          targetID = messages[i].id;
          break;
        }
      }
    }
    focusChannelMessage(targetID);
  }

  function focusChannelMessage(messageID: string | null, opener?: HTMLElement) {
    state.focusMessageID = messageID;
    state.focusMessageSeq++;
    state.quickMessageOpen = false;
    state.quickMessageOpener = null;
    cancelQuickMessageRestore();
    if (state.open && opener !== undefined) state.opener = opener;
    reveal("channel", opener);
  }

  function replyToPersonQuestion(team: TeamSnapshot, question: PersonQuestionRequest) {
    state.needsYouOpen = false;
    state.arrivalToastKey = null;
    state.dismissQuestionError = null;
    openAgentActivity({ role: question, subject: questionActivitySubject(question) });
    openPersonReply(team, question);
  }

  function openPersonReply(team: TeamSnapshot, question: PersonQuestionRequest) {
    const selected = state.selectedAgentActivity;
    if (selected?.role.handle === question.handle) {
      selected.question = { question_id: question.question_id, message: question.message };
    }
    activityDrafts.openPersonReply(team, question);
  }

  function reveal(tab: AgentsTab, opener?: HTMLElement) {
    if (!state.open) {
      if (tab === "channel") state.terminal = null;
      state.opener = opener ?? (typeof document !== "undefined" && document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null);
    }
    if (tab === "channel") {
      state.quickMessageOpen = false;
      state.quickMessageOpener = null;
      state.arrivalToastKey = null;
      cancelQuickMessageRestore();
    }
    state.open = true;
    state.tab = tab;
    host.render();
    void host.refresh();
  }

  function openChannel() {
    reveal("channel");
  }

  // The floating summary opens the same Activity tab as the Agents control.
  function openActivity(trigger?: HTMLElement) {
    const previousFocus = trigger?.ownerDocument.activeElement ?? null;
    state.terminal = null;
    state.terminalExpanded = false;
    reveal("activity", trigger);
    if (trigger === undefined) return;
    saveStoredValue(activityPreferenceKey, "open");
    window.requestAnimationFrame(() => {
      if (state.open && state.tab === "activity" && stillOwnsFocus(previousFocus)) {
        document.querySelector<HTMLElement>('#highbay-agents [role="tab"][aria-selected="true"]')?.focus({ preventScroll: true });
      }
    });
  }

  // Open the agent's work in Activity while leaving the stage in place.
  function openAgentActivity({ role: { handle, role, service_key }, subject }: AgentActivitySelection,
    opener?: HTMLButtonElement,
  ) {
    // Keep unsent words in their draft when the person opens another card.
    state.agentComposerKey = null;
    state.selectedAgentActivity = { role: { handle, role, service_key }, subject };
    agentActivityOpener = opener;
    state.terminal = null;
    state.terminalExpanded = false;
    reveal("activity", opener);
  }

  function showAllActivity() {
    const opener = agentActivityOpener;
    state.agentComposerKey = null;
    state.selectedAgentActivity = undefined;
    agentActivityOpener = undefined;
    host.render();
    window.requestAnimationFrame(() => {
      if (state.selectedAgentActivity !== undefined || !state.open || state.tab !== "activity") return;
      const tab = document.querySelector<HTMLElement>('#highbay-agents [role="tab"][aria-selected="true"]');
      const back = opener?.isConnected && opener.closest('#highbay-agents') !== null ? opener : tab;
      back?.focus({ preventScroll: true });
    });
  }

  // Settings preserve the selected tab and the current terminal or channel.
  function openModels(opener: HTMLButtonElement) {
    state.modelsOpener = opener;
    host.render();
    loadPickerOptions();
  }

  function closeModels() {
    const opener = state.modelsOpener;
    state.modelsOpener = null;
    host.render();
    window.requestAnimationFrame(() => {
      if (state.modelsOpener !== null || opener === null) return;
      opener.focus({ preventScroll: true });
      if (document.activeElement === opener) return;
      const selectedTab = document.querySelector<HTMLElement>('#highbay-agents[data-state="open"] [role="tab"][aria-selected="true"]');
      (selectedTab ?? document.getElementById("highbay-agents-toggle"))?.focus({ preventScroll: true });
    });
  }

  // The Project channel shortcut closes the dock only when the channel is visible.
  function toggleChannel(trigger: HTMLButtonElement) {
    if (state.open && state.tab === "channel") close(trigger);
    else reveal("channel", trigger);
  }

  function replyToMessage(message: TeamMessage, roles: readonly TeamRoleState[]) {
    const recipient = replyRecipientForMessage(message, roles);
    const channelMessage = !message.target.startsWith("@");
    updateChannelDraft({
      ...state.channelDraft,
      recipient: recipient ?? emptyChannelDraft.recipient,
      replyTo: recipient !== undefined && channelMessage ? message.seq : undefined,
    });
    state.focusComposerSeq++;
    reveal("channel");
  }

  // Collapse can also follow a phone navigation while the destination owns focus.
  function collapse() {
    state.open = false;
    state.opener = null;
    state.focusTerminalHandle = null;
    terminalOpener = undefined;
    saveStoredValue(activityPreferenceKey, "closed");
    host.render();
  }

  function close(opener = state.opener) {
    const previousFocus = document.activeElement;
    collapse();
    window.requestAnimationFrame(() => {
      if (state.open || !stillOwnsFocus(previousFocus)) return;
      const renderedOpener = opener?.isConnected ? opener
        : opener?.id === "highbay-activity-toggle" ? document.getElementById(opener.id) : null;
      (renderedOpener ?? document.getElementById("highbay-agents-toggle"))?.focus({ preventScroll: true });
    });
  }

  function toggle() {
    if (state.open) close();
    else {
      saveStoredValue(activityPreferenceKey, "open");
      openActivity();
    }
  }

  function selectTab(tab: AgentsTab) {
    reveal(tab);
  }

  function askArchitect(prefill?: { changeID: string | null; error: string }) {
    let words = state.channelDraft.words;
    if (prefill !== undefined && words.trim() === "") {
      words = "Please check why Highbay could not read this request. " + prefill.error;
    }
    updateChannelDraft({ ...state.channelDraft, words, recipient: { to: "guide" } });
    state.focusComposerSeq++;
    openChannel();
  }

  async function refreshConversationIfNeeded(
    team: TeamSnapshot, waiting: readonly WorkspaceAttention[], signal: AbortSignal, current?: WorkspaceAddress,
  ): Promise<boolean> {
    // Restore replies from the authenticated workspace even when the panel is closed.
    activityDrafts.restorePersonReplies(team);
    const observed = team.conversation_version;
    const needsMessage = waiting.some(({ request }) => {
      if (request.type !== "person_question" || request.value.message === undefined) {
        return false;
      }
      const ref = request.value.message;
      return !team.recent_messages.some((item) => teamMessageRefMatches(item, ref)) &&
        !state.conversation?.messages.some((item) => teamMessageRefMatches(item, ref));
    });
    const readingProposalQuestions = current?.kind === "change" && !current.discover && hasProposalQuestions(host.draftScope, team, current.id);
    if ((!state.open || state.tab === "activity" && state.terminal !== null) && !needsMessage && !readingProposalQuestions) return true;
    if (state.conversation?.team === team.team && state.conversation.chorus_status === team.chorus_status &&
      observed !== undefined && observed === state.readConversationVersion) {
      return true;
    }
    const chat = await host.request("get_team_conversation", {}, signal);
    if (signal.aborted || (!chat.ok && chat.kind === "session")) return false;
    if (chat.ok) {
      state.conversation = chat.result;
      state.readConversationVersion = observed;
      const loadedIDs = new Set(chat.result.messages.map((item) => item.id));
      state.acceptedMessages = state.acceptedMessages.filter(
        (item) => (item.target === chat.result.channel || item.target.startsWith("@")) && !loadedIDs.has(item.id),
      );
      state.channelReadError = state.conversation.chorus_status === "unavailable"
        ? "Project channel is offline. Run highbay up in your terminal. Your unsent message is kept."
        : null;
    } else {
      state.channelReadError = chat.message;
    }
    return true;
  }

  // Read the executable choices used to enable Work and Agreement actions.
  async function refreshInstalledChoices() {
    if (state.checkingInstalledChoices || !host.isSessionActive()) return;
    state.checkingInstalledChoices = true;
    state.installedChoicesError = null;
    host.render();
    const result = await host.request("list_team_installed_agents", {});
    state.checkingInstalledChoices = false;
    if (result.ok) state.installedChoices = result.result;
    else if (result.kind !== "session") state.installedChoicesError = result.message;
    host.render();
  }

  // Opening either picker asks for models and sign-in once per workspace.
  function loadPickerOptions() {
    if (!state.optionsChecked) void refreshOptions();
  }

  // An explicit installed-agent refresh updates both views independently.
  async function refreshPickerOptions() {
    await Promise.all([refreshInstalledChoices(), refreshOptions()]);
  }

  async function refreshOptions() {
    if (state.refreshingOptions || !host.isSessionActive()) return;
    state.optionsChecked = true;
    state.refreshingOptions = true;
    state.optionsError = null;
    host.render();
    const result = await host.request("list_team_agent_options", {});
    state.refreshingOptions = false;
    if (result.ok) state.options = result.result;
    else state.optionsError = result.message;
    host.render();
  }

  function setChannelWords(words: string, recipient?: ChannelRecipientTarget) {
    updateChannelDraft({ ...state.channelDraft, words, recipient: recipient ?? state.channelDraft.recipient });
    host.render();
  }

  function setChannelFiles(files: File[]) {
    state.channelFiles = files;
    host.render();
  }

  function setChannelReply(seq: number | undefined) {
    const draft = state.channelDraft;
    updateChannelDraft({
      ...draft, replyTo: seq, recipient: seq === undefined ? draft.recipient : emptyChannelDraft.recipient,
    });
    host.render();
  }

  function setChannelRecipient(recipient: ChannelRecipientTarget) {
    updateChannelDraft({ ...state.channelDraft, recipient });
    host.render();
  }

  // Save the same selection and text that the composer will send after reopening.
  function updateChannelDraft(draft: ChannelDraft) {
    state.channelDraft = draft;
    saveStoredValue(channelDraftKey, draft.words === "" ? null : draft.words);
    saveStoredValue(channelReplyKey, draft.replyTo === undefined ? null : String(draft.replyTo));
    const recipient = encodeRecipient(draft.recipient);
    saveStoredValue(channelRecipientKey, recipient === "team" ? null : recipient);
  }

  function forceChannelRefresh() {
    state.readConversationVersion = undefined;
    void host.refresh();
  }

  async function sendChannelMessage() {
    const draft = state.channelDraft;
    const files = state.channelFiles;
    if (state.sendingMessage || !host.canAct() ||
      (draft.words.trim() === "" && files.length === 0)) return;
    state.sendingMessage = true;
    state.channelError = null;
    host.render();
    try {
      const attachments = await encodeAttachments(files);
      const recipient = draft.recipient;
      let text = draft.words;
      if (recipient.to === "team" && recipient.broadcast && !/(?:^|\s)@all\b/i.test(text)) {
        text = text.trim() === "" ? "@all" : `@all ${text}`;
      }
      const result = await host.request("send_team_message", {
        to: recipient.to,
        service_key: recipient.to === "builder" ? recipient.serviceKey : undefined,
        text,
        attachments,
        reply_to: draft.replyTo,
      });
      const posted = postedFromSend(result);
      if (posted !== undefined) {
        rememberAcceptedMessage(posted);
        resetChannelReadingToLatest(posted.id);
        // Sending clears the submitted content even if the person chose a new reply.
        const remainingFiles = state.channelFiles.filter((file) => !files.includes(file));
        const current = state.channelDraft;
        if (current.words === draft.words) {
          const next = current === draft ? emptyChannelDraft : { ...current, words: "" };
          const saved = restoreChannelDraft();
          if (saved.words === current.words && saved.replyTo === current.replyTo &&
            encodeRecipient(saved.recipient) === encodeRecipient(current.recipient)) {
            updateChannelDraft(next);
          } else state.channelDraft = next;
        }
        state.channelFiles = remainingFiles;
        void host.refresh();
      }
      if (!result.ok) state.channelError = result.message;
    } catch {
      state.channelError = "A selected file could not be read. Remove it and attach it again.";
    } finally {
      state.sendingMessage = false;
      host.render();
    }
  }

  function openTerminal(role: TeamRoleState, opener?: HTMLElement) {
    const trigger = opener ?? (typeof document !== "undefined" && document.activeElement instanceof HTMLElement
      ? document.activeElement : undefined);
    const switching = trigger?.closest(".workspace-terminal") != null;
    if (!switching) {
      terminalOpener = trigger;
    }
    if (!state.open || state.terminal === null) state.terminalExpanded = false;
    state.terminal = role;
    state.focusTerminalHandle = !switching && role.has_terminal && role.terminal_managed ? role.handle : null;
    reveal("activity", trigger);
    if (!switching && state.focusTerminalHandle === null && typeof window !== "undefined") {
      window.requestAnimationFrame(() => {
        if (state.visibleTerminalHandle === role.handle) {
          document.getElementById("highbay-terminal-back")?.focus({ preventScroll: true });
        }
      });
    }
  }

  function toggleTerminalSize() {
    state.terminalExpanded = !state.terminalExpanded;
    host.render();
  }

  function returnToAgents() {
    openActivity();
    const trigger = terminalOpener;
    terminalOpener = undefined;
    window.requestAnimationFrame(() => {
      if (!state.open || state.tab !== "activity" || state.terminal !== null) return;
      const back = trigger?.isConnected && trigger.closest("[hidden], [inert]") === null ? trigger : null;
      (back ?? document.querySelector<HTMLElement>('#highbay-agents [role="tab"][aria-selected="true"]'))
        ?.focus({ preventScroll: true });
    });
  }

  // A shortcut on the page closes only the terminal it shows and returns focus to that shortcut.
  function toggleTerminal(role: TeamRoleState, trigger: HTMLButtonElement) {
    if (state.visibleTerminalHandle === role.handle) close(trigger);
    else openTerminal(role, trigger);
  }

  // focusActivityRole reveals the activity panel and transfers focus from Needs you.
  function focusActivityRole(handle: string) {
    state.focusTerminalHandle = null;
    state.activityFocusHandle = handle;
    state.selectedAgentActivity = undefined;
    openActivity();
  }

  // Build owns the working copy check and its focus target.
  function focusWorkingCopyReview(handle: string) {
    state.activityFocusHandle = handle;
    collapse();
  }

  function consumeActivityFocus() {
    if (state.activityFocusHandle === null) return;
    state.activityFocusHandle = null;
    host.render();
  }

  function consumeTerminalAutoFocus(handle: string) {
    if (state.focusTerminalHandle === handle) state.focusTerminalHandle = null;
  }

  async function createTerminalTicket(role: TeamRoleState, signal: AbortSignal) {
    const out = await host.request(
      "create_terminal_ticket",
      { role: role.role, agent_handle: role.handle, service_key: role.service_key },
      signal,
    );
    return out.ok ? { ok: true as const, ticket: out.result.ticket } : { ok: false as const, message: out.message };
  }

  async function restartTerminal(role: TeamRoleState, choice?: RoleAgentChoice) {
    if (!isConfigurableAgentRole(role.role) || state.restartRole || !host.canAct()) return;
    const roleKind = role.role;
    const source = state.modelsOpener === null ? "workspace" : "models";
    if (choice !== undefined && !await saveModelChoice(roleKind, choice)) return;
    state.restartRole = true;
    state.restartingHandle = role.handle;
    if (state.restartFailure?.handle === role.handle) state.restartFailure = null;
    host.render();
    const out = await host.request("restart_team_role", { role: roleKind, service_key: role.service_key });
    state.restartRole = false;
    state.restartingHandle = null;
    if (out.ok) {
      state.terminalRevisions.set(role.handle, (state.terminalRevisions.get(role.handle) ?? 0) + 1);
      if (state.modelDraft[roleKind] === choice) delete state.modelDraft[roleKind];
    } else {
      state.restartFailure = { handle: role.handle, role: roleKind, serviceKey: role.service_key, source, message: out.message };
    }
    host.render();
    void host.refresh();
  }

  async function applyAgentChange<K extends "start_team_role" | "set_team_agent_choice" | "set_parallel_builder_limit">(
    operation: K,
    payload: Operations[K]["request"],
    target: ModelAction,
  ) {
    if (state.pendingModelAction !== null || !host.canAct()) return false;
    state.pendingModelAction = target;
    state.modelActionFailure = null;
    if (target.kind === "start" && state.restartFailure?.role === target.role &&
      state.restartFailure.serviceKey === target.serviceKey) {
      state.restartFailure = null;
    }
    host.render();
    const result = await host.request(operation, payload);
    if (result.ok || result.status === 409) await host.refresh();
    if (!result.ok) state.modelActionFailure = { target, message: result.message };
    state.pendingModelAction = null;
    host.render();
    return result.ok;
  }

  function setModelDraftChoice(role: ConfigurableAgentRole, choice: RoleAgentChoice) {
    state.modelDraft = { ...state.modelDraft, [role]: choice };
    if (state.restartFailure?.source === "models" && state.restartFailure.role === role) state.restartFailure = null;
    host.render();
  }

  async function saveModelChoice(role: ConfigurableAgentRole, choice: RoleAgentChoice) {
    const saved = await applyAgentChange("set_team_agent_choice", { role, choice: modelForSave(choice) }, { kind: "model", role });
    if (saved && state.options?.suggested_choices[role]?.program !== choice.program) {
      void refreshInstalledChoices();
      await refreshOptions();
    }
    if (saved && state.modelDraft[role] === choice) {
      delete state.modelDraft[role];
      host.render();
    }
    return saved;
  }

  function saveModelPermissions(role: ConfigurableAgentRole, choice: RoleAgentChoice, unattended: boolean) {
    const { client, program } = choice;
    return applyAgentChange("set_team_agent_choice", { role, choice: { client, program }, unattended }, { kind: "permissions", role });
  }

  async function startModelRole(
    role: ConfigurableAgentRole, serviceKey?: string, choice?: RoleAgentChoice, deliveryMessageKey?: string,
  ) {
    if (choice !== undefined && !await saveModelChoice(role, choice)) return;
    const started = await applyAgentChange("start_team_role", { role, service_key: serviceKey },
      { kind: "start", role, serviceKey, deliveryMessageKey });
    if (started && choice !== undefined && state.modelDraft[role] === choice) {
      delete state.modelDraft[role];
      host.render();
    }
  }

  function setParallelBuilderLimit(limit: number) {
    void applyAgentChange("set_parallel_builder_limit", { limit }, { kind: "builder-limit" });
  }

  const activityDrafts = createActivityDraftActions(state, {
    ...host,
    acceptPosted(key, message, error) {
      rememberAcceptedMessage(message);
      const question = state.selectedAgentActivity?.question;
      if (error === undefined && question !== undefined && key === personReplyKey(question) &&
          message.target === question.message.channel && message.reply_to === question.message.seq) {
        question.postedReplyID = message.id;
      }
      if (error !== undefined) {
        state.channelError = error;
        focusChannelMessage(message.id);
        return;
      }
      void host.refresh();
      host.render();
    },
  });
  return {
    state,
    ...activityDrafts,
    openPersonReply,
    resetSession,
    reconcileRoles,
    rememberChannelReading,
    hasUnsavedDraft,
    agentDraftWords,
    mergedMessages,
    rememberAcceptedMessage,
    deliveryTracker,
    setNeedsYouOpen,
    hideArrivalToast,
    dismissQuestion,
    openQuickMessage,
    closeQuickMessage,
    toggleQuickMessage,
    focusAgentInChannel,
    focusChannelMessage,
    replyToPersonQuestion,
    openActivity,
    openAgentActivity,
    showAllActivity,
    openChannel,
    openModels,
    closeModels,
    toggleChannel,
    replyToMessage,
    collapse,
    close,
    toggle,
    selectTab,
    askArchitect,
    refreshConversationIfNeeded,
    refreshInstalledChoices,
    loadPickerOptions,
    refreshPickerOptions,
    setChannelWords,
    setChannelFiles,
    setChannelReply,
    setChannelRecipient,
    forceChannelRefresh,
    sendChannelMessage,
    openTerminal,
    toggleTerminalSize,
    returnToAgents,
    toggleTerminal,
    focusActivityRole,
    focusWorkingCopyReview,
    consumeActivityFocus,
    consumeTerminalAutoFocus,
    createTerminalTicket,
    restartTerminal,
    setModelDraftChoice,
    saveModelChoice,
    saveModelPermissions,
    startModelRole,
    setParallelBuilderLimit,
  };
}

export type AgentsController = ReturnType<typeof createAgentsController>;

// stillOwnsFocus lets a pending move proceed when the old control kept or released focus.
function stillOwnsFocus(previous: Element | null): boolean {
  const current = document.activeElement;
  return current === previous || (current === document.body && previous !== null &&
    (!previous.isConnected || previous.closest("[hidden], [inert]") !== null));
}
