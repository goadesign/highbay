// The Agents panel owns message drafts, role terminals, and model choices.
import { questionActivitySubject } from "./domain/activity";
import { encodeAttachments } from "./domain/attachments";
import {
  messageDeliveryStatus, replyRecipientForMessage,
  teamMessageRefKey, teamMessageRefMatches, teamMessageToRef,
  type ChannelRecipientTarget, type MessageDeliveryTracker, type QuestionDismissal,
} from "./domain/conversation";
import type { AgentModels, AgentRestartFailure, ModelAction, ModelActionFailure, UnconfirmedAgentLaunch } from "./domain/launch-choices";
import type { WorkspaceAddress } from "./domain/journey";
import { hasProposalQuestions } from "./domain/proposal-feedback";
import { createChannelDraft, type ChannelSendResult } from "./features/agents/channel-draft";
import { createChannelReading } from "./features/agents/channel-reading";
import { createActivityDraftActions, personReplyKey, postedFromSend, type AgentMessageDraft } from "./features/agents/message-draft";
import { createModelActions, type PendingRestart } from "./features/agents/model-actions";
import type { ResponseOpener, ResponseTarget } from "./features/respond/response";
import {
  formatMessageSender, hasCompetingManagedTerminals, canRestartErroredRole,
  type ConfigurableAgentRole,
} from "./domain/roles";
import type {
  ConversationActivity, ListTeamAgentOptionsResponseBody, ListTeamInstalledAgentsResponseBody, Operations,
  PersonQuestionRequest,
  TeamConversation, TeamMessage, TeamMessageRef, TeamRoleState, TeamSnapshot,
  WorkspaceActivity, WorkspaceAttention,
} from "./types";
import {
  activityPreferenceKey,
  type AgentsTab, type WorkspaceRequest,
} from "./workspace-route";
import { claimAgentsSlot, waitingDetailReturnFocus } from "./ui";
import { saveStoredValue } from "./browser-storage";
import { replyUnconfirmed } from "./transport";

// ChannelReadingPosition restores the displayed window when the dock unmounts.
export interface ChannelReadingPosition {
  firstVisibleID: string | null;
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
  beforeReveal?: (opener?: HTMLElement) => HTMLElement | undefined;
  openResponse?: (target: ResponseTarget, opener?: ResponseOpener) => boolean;
}

export function createAgentsController(host: AgentsControllerHost) {
  const channel = createChannelDraft(host.draftScope);
  const reading = createChannelReading(host.draftScope, () => host.render());
  // landingFocus is where keyboard focus was when "New messages" asked to
  // land, or the panel's tab once focus moved there. The landing applies
  // only while focus stays there: a person who moved to the composer has
  // moved on.
  let landingFocus: Element | null = null;
  const channelReading: ChannelReadingPosition = {
    firstVisibleID: null, following: true, scrollTop: 0, hasOffscreenLatest: false,
  };
  let agentActivityOpener: HTMLButtonElement | undefined;
  let terminalOpener: HTMLElement | undefined;
  const initialAgentActions: {
    pendingModelAction: ModelAction | null;
    modelActionFailure: ModelActionFailure | null;
    restartFailure: AgentRestartFailure | null;
    pendingRestart: PendingRestart | null;
  } = {
    pendingModelAction: null,
    modelActionFailure: null,
    restartFailure: null,
    pendingRestart: null,
  };
  const state = {
    ...initialAgentActions,
    open: false,
    tab: "activity" as AgentsTab,
    opener: null as HTMLElement | null,
    modelsOpen: false,
    activityFocusHandle: null as string | null,
    selectedAgentActivity: undefined as AgentActivitySelection | undefined,
    questionDismissals: new Map<string, QuestionDismissal>(),
    // Message keys of every saved question Highbay has shown this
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
    modelDraft: {} as AgentModels,
    conversation: null as TeamConversation | null,
    acceptedMessages: [] as TeamMessage[],
    channelReading,
    readConversationVersion: undefined as string | undefined,
    get channelDraft() { return channel.state.channelDraft; },
    get channelFiles() { return channel.state.channelFiles; },
    get channelDraftNotice() { return channel.state.channelDraftNotice; },
    get channelReplyChoice() { return channel.state.channelReplyChoice; },
    get sendingMessage() { return channel.state.sendingMessage; },
    agentMessageDrafts: new Map<string, AgentMessageDraft>(),
    agentComposerKey: null as string | null,
    focusComposerSeq: 0,
    focusedComposerSeq: 0,
    focusedMessageSeq: 0,
    focusMessageID: null as string | null,
    focusMessageSeq: 0,
    get newMessages(): boolean { return reading.newMessages; },
    channelError: null as string | null,
    channelReadError: null as string | null,
    terminal: null as TeamRoleState | null,
    terminalExpanded: false,
    get visibleTerminalHandle(): string | undefined {
      return this.open && this.tab === "activity" ? this.terminal?.handle : undefined;
    },
    focusTerminalHandle: null as string | null,
    restartRole: false,
    restartModelKept: null as string | null,
    restartingHandle: null as string | null,
    terminalRevisions: new Map<string, number>(),
    unconfirmedLaunches: [] as UnconfirmedAgentLaunch[],
  };

  function reconcileRoles(
    roles: readonly TeamRoleState[],
    waiting: readonly WorkspaceAttention[] = [],
  ) {
    if (state.terminal !== null && !roles.some((item) => item.handle === state.terminal?.handle)) {
      const previousFocus = typeof document === "undefined" ? null : document.activeElement;
      const trigger = terminalOpener;
      state.terminal = null;
      state.terminalExpanded = false;
      state.focusTerminalHandle = null;
      terminalOpener = undefined;
      if (previousFocus?.closest(".workspace-terminal") != null && state.open && state.tab === "activity") {
        focusActivityReturn(previousFocus, trigger);
      }
    }
    modelActions.reconcileStartFailure(roles);
    const failure = state.restartFailure;
    if (failure !== null) {
      const matching = roles.find((item) => item.handle === failure.handle);
      // Models can restart a healthy terminal to apply a preference. Recovery
      // from a stopped terminal follows the server's attention state instead.
      if (matching === undefined || matching.availability === "connected" || matching.agent_state.type === "starting" ||
        (failure.source === "workspace" && !hasCompetingManagedTerminals(matching) &&
          !canRestartErroredRole(matching))) {
        state.restartFailure = null;
      }
    }

    // A settled question has no action to retry. Forget its failure or pending
    // request before any response to the old action can come back.
    const settledDismissals = new Set(state.questionDismissals.keys());
    for (const { request } of waiting) {
      if (request.type === "person_question") {
        const message = request.value.message;
        const key = teamMessageRefKey(message);
        state.personQuestionMessageKeys.add(key);
        settledDismissals.delete(request.value.question_id);
      }
    }
    for (const id of settledDismissals) state.questionDismissals.delete(id);
  }

  function resetSession() {
    reading.reset();
    state.conversation = null;
    state.acceptedMessages = [];
    state.channelReading = { firstVisibleID: null, following: true, scrollTop: 0, hasOffscreenLatest: false };
    state.readConversationVersion = undefined;
    state.channelReadError = null;
    state.restartingHandle = null;
    state.modelsOpen = false;
    state.activityFocusHandle = null;
    state.selectedAgentActivity = undefined;
    state.terminal = null;
    state.terminalExpanded = false;
    state.focusTerminalHandle = null;
    state.terminalRevisions.clear();
    state.questionDismissals.clear();
    state.personQuestionMessageKeys = new Set<string>();
    state.restartFailure = null;
    state.restartModelKept = null;
    state.modelActionFailure = null;
    state.unconfirmedLaunches = [];
  }

  function rememberChannelReading(position: ChannelReadingPosition) {
    state.channelReading = position;
  }

  function hasUnsavedDraft(): boolean {
    return state.channelDraft.words.length > 0 || state.channelFiles.length > 0 ||
      activityDrafts.agentDraftWords().length > 0 || activityDrafts.activityAttachmentNames().length > 0;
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

  function resetChannelReadingToLatest() {
    state.channelReading = {
      firstVisibleID: null,
      scrollTop: state.channelReading.scrollTop,
      following: true,
      hasOffscreenLatest: false,
      followSeq: (state.channelReading.followSeq ?? 0) + 1,
    };
  }

  function deliveryTracker(
    team: TeamSnapshot | undefined,
  ): MessageDeliveryTracker | undefined {
    if (team === undefined) return undefined;
    const source = mergedMessages(team);
    return messageDeliveryStatus(source, team.roles, team.channel || state.conversation?.channel);
  }

  async function dismissQuestion(questionID: string): Promise<boolean> {
    if (state.questionDismissals.get(questionID)?.state === "pending" || !host.canAct()) return false;
    const attempt: QuestionDismissal = { state: "pending" };
    state.questionDismissals.set(questionID, attempt);
    host.render();
    try {
      const result = await host.request("dismiss_person_question", { question_id: questionID });
      // A withdrawn question may disappear before this browser learns about it.
      const settled = result.ok || result.status === 409 ||
        (result.status === 404 && result.body?.name === "not_found");
      if (state.questionDismissals.get(questionID) !== attempt) return settled;
      if (settled) {
        state.readConversationVersion = undefined;
        await host.refresh();
        return true;
      }
      state.questionDismissals.set(questionID, { state: "failed", message: result.message });
      return false;
    } finally {
      if (state.questionDismissals.get(questionID) === attempt) state.questionDismissals.delete(questionID);
      host.render();
    }
  }

  // composeChannel preserves any occupied draft and opens the same channel
  // composer for new messages and messages addressed to a particular agent.
  function composeChannel(recipient?: ChannelRecipientTarget, opener?: HTMLElement) {
    if (channel.prepareMessage(recipient, undefined) && !state.sendingMessage) state.focusComposerSeq++;
    reveal("channel", opener);
  }

  function toggleProjectChannel() {
    if (state.open && state.tab === "channel") close();
    else composeChannel();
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
    reveal("channel", opener);
  }

  // openNewMessages opens Project channel on the first post the person hasn't
  // read. It lands once the refresh that opening the channel starts confirms
  // the transcript is current: a transcript loaded earlier can predate a
  // replaced stream. Until then Project channel marks nothing read, and
  // keyboard focus waits on Project channel's heading.
  function openNewMessages(trigger: HTMLElement) {
    landingFocus = document.activeElement;
    reading.hold();
    reveal("channel", trigger);
  }

  // landOnFirstUnread focuses the first unread post in the current
  // transcript, through the same request an explicit message link uses. It
  // lands only if the person has not moved focus since opening it; closing
  // the panel or leaving Project channel already ended the landing. Without
  // an unread post in it, as when another tab read them, Project channel
  // stays where the reader left it.
  function landOnFirstUnread() {
    if (!reading.holding) return;
    const first = reading.release(stillOwnsFocus(landingFocus) || document.activeElement?.hasAttribute("data-project-channel-heading")
      ? state.conversation?.messages : undefined);
    if (first === undefined) return;
    state.focusMessageID = first.id;
    state.focusMessageSeq++;
  }

  // storageChanged re-renders the page when another tab saved this project's
  // read marks, so posts the person read there stop counting here. The
  // workspace updates the New messages action for as long as it is open.
  function storageChanged(key: string | null) {
    if (reading.changedBy(key)) host.render();
  }

  function replyToPersonQuestion(team: TeamSnapshot, question: PersonQuestionRequest, opener?: ResponseOpener) {
    if (host.openResponse?.({ kind: "question", questionID: question.question_id }, opener)) return;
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

  // reveal shows the tab the person asked for, giving Agents the shared
  // place when a reader and the panel overlap.
  function reveal(tab: AgentsTab, opener?: HTMLElement) {
    claimAgentsSlot();
    const trigger = opener ?? (typeof document !== "undefined" && document.activeElement instanceof HTMLElement
      ? document.activeElement : undefined);
    show(tab, host.beforeReveal?.(trigger) ?? trigger);
  }

  // show opens a tab without taking the right slot: a detail pane the person
  // is reading stays in view and the panel waits behind it.
  function show(tab: AgentsTab, opener?: HTMLElement) {
    if (!state.open || state.tab !== tab) {
      if (tab === "channel") state.terminal = null;
      state.opener = opener ?? (typeof document !== "undefined" && document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null);
    }
    // Leaving Project channel ends a "New messages" landing still waiting
    // for its transcript, so coming back cannot revive it.
    if (tab !== "channel") reading.release();
    state.open = true;
    state.tab = tab;
    host.render();
    void host.refresh();
  }

  function openChannel() {
    reveal("channel");
  }

  // A draft’s recovery action opens the channel reader from its trigger.
  function openChannelFrom(trigger: HTMLElement) {
    reveal("channel", trigger);
  }

  // openActivity focuses the list when Team or Project options opens Activity.
  function openActivity(trigger?: HTMLElement) {
    const previousFocus = document.activeElement;
    state.terminal = null;
    state.terminalExpanded = false;
    reveal("activity", trigger);
    if (trigger === undefined) return;
    saveStoredValue(activityPreferenceKey, "open");
    focusPanel(trigger, previousFocus);
  }

  // The Team link starts at the list and keeps any saved reply draft.
  function openAllActivity(trigger: HTMLElement) {
    clearActivitySelection();
    openActivity(trigger);
  }

  // Focus follows the opener only while the person has not moved on.
  function focusPanel(trigger: HTMLElement, previousFocus: Element | null) {
    if (previousFocus !== trigger && previousFocus !== document.body) return;
    const terminalHandle = state.visibleTerminalHandle;
    window.requestAnimationFrame(() => {
      if (!state.open || state.tab !== "activity" || state.visibleTerminalHandle !== terminalHandle ||
          !stillOwnsFocus(previousFocus)) return;
      const selected = document.querySelector<HTMLElement>('#highbay-agents [role="tab"][aria-selected="true"]');
      selected?.focus({ preventScroll: true });
    });
  }

  // offerActivity opens Activity on Highbay's own initiative, such as a
  // repair agent starting or a saved open panel on reload.
  function offerActivity() {
    state.terminal = null;
    state.terminalExpanded = false;
    show("activity");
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
    const previousFocus = document.activeElement;
    const opener = agentActivityOpener;
    clearActivitySelection();
    host.render();
    window.requestAnimationFrame(() => {
      if (state.selectedAgentActivity !== undefined || !state.open ||
          state.tab !== "activity" || !stillOwnsFocus(previousFocus)) return;
      const tab = document.querySelector<HTMLElement>('#highbay-agents [role="tab"][aria-selected="true"]');
      const back = opener?.isConnected && opener.closest('#highbay-agents') !== null ? opener : tab;
      back?.focus({ preventScroll: true });
    });
  }

  function clearActivitySelection() {
    state.agentComposerKey = null;
    state.selectedAgentActivity = undefined;
    agentActivityOpener = undefined;
  }

  // Settings preserve the selected tab and the current terminal or channel.
  function openModels(opener: HTMLElement) {
    opener.focus({ preventScroll: true });
    state.modelsOpen = true;
    host.render();
    loadPickerOptions();
  }

  function closeModels() {
    state.modelsOpen = false;
    host.render();
  }

  function replyToMessage(message: TeamMessage, roles: readonly TeamRoleState[], name = formatMessageSender(message)) {
    const recipient = replyRecipientForMessage(message, roles);
    if (recipient !== undefined && channel.selectReply({
      name,
      source: teamMessageToRef(message),
      recipient,
      replyTo: message.target.startsWith("@") ? undefined : message.seq,
    })) state.focusComposerSeq++;
    reveal("channel");
  }

  function moveChannelDraftToReply() {
    if (channel.moveToReply()) state.focusComposerSeq++;
    host.render();
  }

  function dismissChannelReplyChoice() {
    channel.clearChoice();
    host.render();
  }

  // Collapse can also follow a phone navigation while the destination owns focus.
  function collapse() {
    reading.release();
    state.open = false;
    state.opener = null;
    state.focusTerminalHandle = null;
    terminalOpener = undefined;
    saveStoredValue(activityPreferenceKey, "closed");
    host.render();
  }

  function close(opener = state.opener) {
    const previousFocus = document.activeElement;
    const returnToDetail = previousFocus?.closest("#highbay-agents") != null
      ? waitingDetailReturnFocus()
      : undefined;
    collapse();
    window.requestAnimationFrame(() => {
      if (state.open || !stillOwnsFocus(previousFocus)) return;
      if (returnToDetail?.()) return;
      const renderedOpener = opener?.isConnected ? opener
        : opener?.id === "highbay-news-toggle" ? document.getElementById(opener.id) : null;
      (renderedOpener ?? document.getElementById("highbay-team-toggle") ??
        document.querySelector<HTMLElement>('button[aria-label="Project options"]'))?.focus({ preventScroll: true });
    });
  }

  function askArchitect(suggestedWords?: string) {
    if (channel.prepareMessage({ to: "guide" }, suggestedWords) && !state.sendingMessage) {
      state.focusComposerSeq++;
    }
    openChannel();
  }

  async function refreshConversationIfNeeded(
    team: TeamSnapshot, waiting: readonly WorkspaceAttention[], signal: AbortSignal,
    observed: ConversationActivity | undefined, current?: WorkspaceAddress,
  ): Promise<boolean> {
    // Restore replies from the authenticated workspace even when the panel is closed.
    activityDrafts.restorePersonReplies(team);
    // A refresh without Chorus's view claims nothing and records nothing.
    reading.observe(observed);
    const version = team.conversation_version;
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
      version !== undefined && version === state.readConversationVersion) {
      landOnFirstUnread();
      return true;
    }
    const chat = await host.request("get_team_conversation", {}, signal);
    if (signal.aborted || (!chat.ok && chat.kind === "session")) return false;
    if (chat.ok) {
      state.conversation = chat.result;
      state.readConversationVersion = version;
      landOnFirstUnread();
      const loadedIDs = new Set(chat.result.messages.map((item) => item.id));
      state.acceptedMessages = state.acceptedMessages.filter(
        (item) => (item.target === chat.result.channel || item.target.startsWith("@")) && !loadedIDs.has(item.id),
      );
      state.channelReadError = state.conversation.chorus_status === "unavailable"
        ? "Project channel is offline. Run highbay up in your terminal. Your unsent message is kept."
        : null;
    } else {
      state.channelReadError = chat.message;
      // A failed read lands nowhere, since the loaded transcript may be
      // stale; the posts it showed were still seen.
      reading.release();
    }
    return true;
  }

  function setChannelWords(words: string, recipient?: ChannelRecipientTarget) {
    channel.edit({ ...state.channelDraft, words, recipient: recipient ?? state.channelDraft.recipient });
    host.render();
  }

  function setChannelFiles(files: File[]) {
    channel.setFiles(files);
    host.render();
  }

  function cancelChannelReply() {
    channel.edit({ ...state.channelDraft, replyTo: undefined });
    host.render();
  }

  function setChannelRecipient(recipient: ChannelRecipientTarget) {
    channel.edit({ ...state.channelDraft, recipient });
    host.render();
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
    channel.startSend();
    state.channelError = null;
    host.render();
    let delivery: ChannelSendResult | undefined;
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
        delivery = "posted";
        rememberAcceptedMessage(posted);
        resetChannelReadingToLatest();
      } else delivery = !result.ok && replyUnconfirmed(result) ? "unconfirmed" : "refused";
      if (!result.ok && delivery !== "unconfirmed") state.channelError = result.message;
    } catch {
      state.channelError = "A selected file could not be read. Remove it and attach it again.";
    } finally {
      channel.finishSend(delivery);
      host.render();
      if (delivery === "posted") void host.refresh();
      else if (delivery === "unconfirmed") forceChannelRefresh();
    }
  }

  function openTerminal(role: TeamRoleState, opener?: HTMLElement) {
    const previousFocus = typeof document === "undefined" ? null : document.activeElement;
    const trigger = opener ?? (previousFocus !== null && previousFocus instanceof HTMLElement
      ? previousFocus : undefined);
    const switching = trigger?.closest(".workspace-terminal") != null;
    if (!switching) {
      terminalOpener = trigger;
      if (state.open && trigger !== undefined && trigger.closest("#highbay-agents") === null) {
        state.opener = trigger;
      }
    }
    if (!state.open || state.terminal === null) state.terminalExpanded = false;
    state.terminal = role;
    state.focusTerminalHandle = !switching && role.has_terminal && role.terminal_managed ? role.handle : null;
    reveal("activity", trigger);
    if (!switching && state.focusTerminalHandle === null && typeof window !== "undefined") {
      window.requestAnimationFrame(() => {
        if (state.visibleTerminalHandle === role.handle && stillOwnsFocus(previousFocus)) {
          document.getElementById("highbay-terminal-back")?.focus({ preventScroll: true });
        }
      });
    }
  }

  function toggleTerminalSize() {
    state.terminalExpanded = !state.terminalExpanded;
    host.render();
  }

  function focusActivityReturn(previousFocus: Element | null, trigger?: HTMLElement) {
    if (typeof window === "undefined") return;
    window.requestAnimationFrame(() => {
      if (!state.open || state.tab !== "activity" || state.terminal !== null || !stillOwnsFocus(previousFocus)) return;
      const dock = document.getElementById("highbay-agents");
      const back = trigger !== undefined && dock?.contains(trigger) && trigger.closest("[hidden], [inert]") === null
        ? trigger : dock?.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]');
      back?.focus({ preventScroll: true });
    });
  }

  function returnToAgents() {
    const previousFocus = document.activeElement;
    const trigger = terminalOpener;
    terminalOpener = undefined;
    openActivity();
    focusActivityReturn(previousFocus, trigger);
  }

  function respondToTerminal(role: TeamRoleState, trigger?: HTMLElement) {
    if (role.agent_state.type === "needs_terminal_input" && host.openResponse?.({ kind: "terminal", handle: role.handle }, trigger)) return;
    openTerminal(role, trigger);
  }

  // A shortcut on the page closes only the terminal it shows and returns focus to that shortcut.
  function toggleTerminal(role: TeamRoleState, trigger?: HTMLElement) {
    if (state.visibleTerminalHandle === role.handle) close(trigger);
    else respondToTerminal(role, trigger);
  }

  // focusActivityRole opens the exact agent’s work in Activity.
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
    if (out.ok) return { ok: true as const, ticket: out.result.ticket, terminalID: out.result.terminal_id };
    const message = replyUnconfirmed(out) ? "Highbay didn’t get a reply while connecting to the terminal." : out.message;
    return { ok: false as const, message };
  }

  const modelActions = createModelActions(state, host);
  const { loadPickerOptions } = modelActions;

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
    channelTextAtRisk: channel.channelTextAtRisk,
    mergedMessages,
    rememberAcceptedMessage,
    deliveryTracker,
    dismissQuestion,
    composeChannel,
    toggleProjectChannel,
    focusAgentInChannel,
    focusChannelMessage,
    openNewMessages,
    markRead: reading.read,
    unreadIn: reading.unreadIn,
    storageChanged,
    replyToPersonQuestion,
    openActivity,
    openAllActivity,
    offerActivity,
    openAgentActivity,
    showAllActivity,
    openChannel,
    openChannelFrom,
    openModels,
    closeModels,
    replyToMessage,
    consumeMoveDraftFocus: channel.consumeMoveDraftFocus,
    moveChannelDraftToReply,
    dismissChannelReplyChoice,
    collapse,
    close,
    askArchitect,
    refreshConversationIfNeeded,
    setChannelWords,
    setChannelFiles,
    cancelChannelReply,
    setChannelRecipient,
    forceChannelRefresh,
    sendChannelMessage,
    openTerminal,
    respondToTerminal,
    toggleTerminalSize,
    returnToAgents,
    toggleTerminal,
    focusActivityRole,
    focusWorkingCopyReview,
    consumeActivityFocus,
    consumeTerminalAutoFocus,
    createTerminalTicket,
    ...modelActions,
  };
}

export type AgentsController = ReturnType<typeof createAgentsController>;

// stillOwnsFocus lets a pending move proceed when the old control kept or released focus.
function stillOwnsFocus(previous: Element | null): boolean {
  const current = document.activeElement;
  return current === previous || (current === document.body && previous !== null &&
    (!previous.isConnected || previous.closest("[hidden], [inert]") !== null));
}
