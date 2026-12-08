// Docked Agents room controller: Project channel draft/messages, @You attention,
// role terminals, and immediate-save model choices.
import { encodeAttachments } from "./domain/attachments";
import { latestUnansweredMessageForYou } from "./domain/conversation";
import type { AgentChoices } from "./domain/launch-choices";
import type { AgentRole } from "./domain/roles";
import type {
  ListTeamAgentOptionsResponseBody, Operations, RoleAgentChoice,
  TeamConversation, TeamMessage, TeamRoleState, TeamSnapshot,
} from "./types";
import {
  channelDraftKey, channelReplyKey, dismissedYouMessageKey, saveStoredValue, storedValue,
  type AgentsTab, type WorkspaceRequest,
} from "./workspace-route";

export type ChannelRecipientTarget =
  | { to: "guide" }
  | { to: "skeptic" }
  | { to: "builder"; serviceKey?: string }
  | { to: "test_writer" }
  | { to: "team"; broadcast?: boolean };

// ChannelReadingPosition restores the displayed window when the dock unmounts.
export interface ChannelReadingPosition {
  firstVisibleID: string | null;
  seenID?: string;
  scrollTop: number;
  following: boolean;
}

export interface AgentsControllerHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  isSessionActive: () => boolean;
}

export function createAgentsController(host: AgentsControllerHost) {
  const restoredReply = Number(storedValue(channelReplyKey));
  const channelReading: ChannelReadingPosition = { firstVisibleID: null, following: true, scrollTop: 0 };
  const state = {
    open: false,
    tab: "channel" as AgentsTab,
    opener: null as HTMLElement | null,
    optionsChecked: false,
    options: null as ListTeamAgentOptionsResponseBody | null,
    refreshingOptions: false,
    optionsError: null as string | null,
    modelDraft: {} as AgentChoices,
    teamActionPending: false,
    teamActionError: null as string | null,
    conversation: null as TeamConversation | null,
    channelReading,
    readConversationVersion: undefined as string | undefined,
    channelWords: storedValue(channelDraftKey) ?? "",
    channelReply: Number.isSafeInteger(restoredReply) && restoredReply > 0 ? restoredReply : undefined,
    channelFiles: [] as File[],
    channelRecipient: { to: "team" } as ChannelRecipientTarget,
    dismissedYouID: storedValue(dismissedYouMessageKey),
    focusComposerSeq: 0,
    sendingMessage: false,
    channelError: null as string | null,
    channelReadError: null as string | null,
    terminal: null as TeamRoleState | null,
    terminalAutoFocus: false,
    restartRole: false,
    terminalRevision: 0,
    terminalError: null as string | null,
  };

  function resetSession() {
    state.conversation = null;
    state.channelReading = { firstVisibleID: null, following: true, scrollTop: 0 };
    state.readConversationVersion = undefined;
    state.channelReadError = null;
  }

  function rememberChannelReading(position: ChannelReadingPosition) {
    state.channelReading = position;
  }

  function discardDrafts() {
    state.channelWords = "";
    state.channelFiles = [];
    state.channelReply = undefined;
    saveStoredValue(channelDraftKey, null);
    saveStoredValue(channelReplyKey, null);
  }

  function hasUnsavedDraft(): boolean {
    return state.channelWords.length > 0 || state.channelFiles.length > 0;
  }

  function unansweredForYou(team: TeamSnapshot | undefined): TeamMessage | undefined {
    if (team === undefined) return undefined;
    const source = state.conversation?.messages ?? team.recent_messages;
    return latestUnansweredMessageForYou(source, state.dismissedYouID);
  }

  function dismissYouMessage(messageID: string) {
    state.dismissedYouID = messageID;
    saveStoredValue(dismissedYouMessageKey, messageID);
    host.render();
  }

  function recipientForMessage(message: TeamMessage, roles: readonly TeamRoleState[]): ChannelRecipientTarget {
    const sender = roles.find((item) => item.handle === message.sender);
    switch (message.sender_role) {
      case "skeptic":
        return { to: "skeptic" };
      case "builder": {
        const multipleBuilders = roles.filter((item) => item.role === "builder").length > 1;
        if (multipleBuilders && (sender?.service_key === undefined || sender.service_key === "")) {
          return { to: "team" };
        }
        return { to: "builder", serviceKey: sender?.service_key };
      }
      case "test_writer":
        return { to: "test_writer" };
      default:
        return { to: "guide" };
    }
  }

  function reveal(tab: AgentsTab) {
    if (!state.open) {
      state.opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    }
    state.open = true;
    state.tab = tab;
    host.render();
    void host.refresh();
  }

  function openChannel() {
    reveal("channel");
  }

  function replyToMessage(message: TeamMessage, roles: readonly TeamRoleState[]) {
    if (!message.target.startsWith("@")) {
      state.channelRecipient = { to: "team" };
      state.channelReply = message.seq;
      saveStoredValue(channelReplyKey, String(message.seq));
    } else {
      state.channelRecipient = recipientForMessage(message, roles);
    }
    state.focusComposerSeq++;
    reveal("channel");
  }

  function close() {
    state.open = false;
    const opener = state.opener;
    state.opener = null;
    state.terminal = null;
    state.terminalAutoFocus = false;
    host.render();
    window.requestAnimationFrame(() => {
      if (opener?.isConnected) opener.focus();
      else document.getElementById("highbay-agents-toggle")?.focus();
    });
  }

  function toggle() {
    if (state.open) close();
    else openChannel();
  }

  function selectTab(tab: AgentsTab) {
    state.tab = tab;
    if (tab === "models" && !state.optionsChecked) void refreshOptions();
    if (tab === "channel") void host.refresh();
    host.render();
  }

  function askArchitect(prefill?: { changeID: string | null; error: string }) {
    if (prefill !== undefined && state.channelWords.trim() === "") {
      state.channelWords = "Please check why Highbay could not read change " + prefill.changeID + ". " + prefill.error;
      saveStoredValue(channelDraftKey, state.channelWords);
    }
    state.channelRecipient = { to: "guide" };
    state.focusComposerSeq++;
    openChannel();
  }

  async function refreshConversationIfNeeded(team: TeamSnapshot, signal: AbortSignal): Promise<boolean> {
    const observed = team.conversation_version;
    if (!state.open || state.tab !== "channel") return true;
    if (state.conversation?.team === team.team && state.conversation.chorus_status === team.chorus_status &&
      observed !== undefined && observed === state.readConversationVersion) {
      return true;
    }
    const chat = await host.request("get_team_conversation", {}, signal);
    if (signal.aborted || (!chat.ok && chat.kind === "session")) return false;
    if (chat.ok) {
      state.conversation = chat.result;
      state.readConversationVersion = observed;
      state.channelReadError = state.conversation.chorus_status === "unavailable"
        ? "Project channel is offline. Run highbay up in your terminal. Your unsent message is kept."
        : null;
    } else {
      state.channelReadError = chat.message;
    }
    return true;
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

  function setChannelWords(words: string) {
    state.channelWords = words;
    saveStoredValue(channelDraftKey, words === "" ? null : words);
    host.render();
  }

  function setChannelFiles(files: File[]) {
    state.channelFiles = files;
    host.render();
  }

  function setChannelReply(seq: number | undefined) {
    state.channelReply = seq;
    saveStoredValue(channelReplyKey, seq === undefined ? null : String(seq));
    host.render();
  }

  function setChannelRecipient(recipient: ChannelRecipientTarget) {
    state.channelRecipient = recipient;
    host.render();
  }

  function forceChannelRefresh() {
    state.readConversationVersion = undefined;
    void host.refresh();
  }

  async function sendChannelMessage() {
    if (state.sendingMessage || !host.canAct() ||
      (state.channelWords.trim() === "" && state.channelFiles.length === 0)) return;
    state.sendingMessage = true;
    state.channelError = null;
    host.render();
    try {
      const attachments = await encodeAttachments(state.channelFiles);
      const recipient = state.channelRecipient;
      let to: Operations["send_team_message"]["request"]["to"] = "team";
      let serviceKey: string | undefined;
      let text = state.channelWords;
      if (recipient.to === "team") {
        to = "team";
        if (recipient.broadcast && !/(?:^|\s)@all\b/i.test(text)) {
          text = text.trim() === "" ? "@all" : `@all ${text}`;
        }
      } else if (recipient.to === "builder") {
        to = "builder";
        serviceKey = recipient.serviceKey;
      } else {
        to = recipient.to;
      }
      const result = await host.request("send_team_message", {
        to,
        service_key: serviceKey,
        text,
        attachments,
        reply_to: state.channelReply,
      });
      if (result.ok) {
        state.channelRecipient = { to: "team" };
        discardDrafts();
        void host.refresh();
      } else state.channelError = result.message;
    } catch {
      state.channelError = "A selected file could not be read. Remove it and attach it again.";
    } finally {
      state.sendingMessage = false;
      host.render();
    }
  }

  function openTerminal(role: TeamRoleState) {
    state.terminalAutoFocus = role.has_terminal;
    state.terminalError = null;
    state.terminal = role;
    reveal("terminals");
  }

  function closeTerminal() {
    state.terminal = null;
    host.render();
    window.requestAnimationFrame(() => {
      document.querySelector<HTMLElement>('#highbay-agents [role="tab"][aria-selected="true"]')?.focus();
    });
  }

  function consumeTerminalAutoFocus() {
    state.terminalAutoFocus = false;
  }

  async function createTerminalTicket(role: TeamRoleState, signal: AbortSignal) {
    const out = await host.request("create_terminal_ticket", { role: role.role, service_key: role.service_key }, signal);
    return out.ok ? { ok: true as const, ticket: out.result.ticket } : { ok: false as const, message: out.message };
  }

  async function restartTerminal(role: TeamRoleState, choice?: RoleAgentChoice) {
    state.restartRole = true;
    state.terminalError = null;
    host.render();
    const out = await host.request("restart_team_role", { role: role.role, service_key: role.service_key, choice });
    state.restartRole = false;
    if (out.ok) {
      state.terminalRevision++;
      if (state.modelDraft[role.role] === choice) delete state.modelDraft[role.role];
    } else if (state.tab === "models") state.teamActionError = out.message;
    else state.terminalError = out.message;
    host.render();
    void host.refresh();
  }

  async function applyAgentChange<K extends "start_team_role" | "set_team_agent_choice" | "set_parallel_builder_limit">(
    operation: K,
    payload: Operations[K]["request"],
  ) {
    if (state.teamActionPending || !host.canAct()) return false;
    state.teamActionPending = true;
    state.teamActionError = null;
    host.render();
    const result = await host.request(operation, payload);
    state.teamActionPending = false;
    if (result.ok) await host.refresh();
    else state.teamActionError = result.message;
    host.render();
    return result.ok;
  }

  function setModelDraftChoice(role: AgentRole, choice: RoleAgentChoice) {
    state.modelDraft = { ...state.modelDraft, [role]: choice };
    host.render();
  }

  async function saveModelChoice(role: AgentRole, choice: RoleAgentChoice) {
    if (await applyAgentChange("set_team_agent_choice", { role, choice }) && state.modelDraft[role] === choice) {
      delete state.modelDraft[role];
      host.render();
    }
  }

  async function startModelRole(role: AgentRole, serviceKey?: string, choice?: RoleAgentChoice) {
    if (await applyAgentChange("start_team_role", { role, service_key: serviceKey, choice }) && state.modelDraft[role] === choice) {
      delete state.modelDraft[role];
      host.render();
    }
  }

  function setParallelBuilderLimit(limit: number) {
    void applyAgentChange("set_parallel_builder_limit", { limit });
  }

  return {
    state,
    resetSession,
    rememberChannelReading,
    discardDrafts,
    hasUnsavedDraft,
    unansweredForYou,
    dismissYouMessage,
    openChannel,
    replyToMessage,
    close,
    toggle,
    selectTab,
    askArchitect,
    refreshConversationIfNeeded,
    refreshOptions,
    setChannelWords,
    setChannelFiles,
    setChannelReply,
    setChannelRecipient,
    forceChannelRefresh,
    sendChannelMessage,
    openTerminal,
    closeTerminal,
    consumeTerminalAutoFocus,
    createTerminalTicket,
    restartTerminal,
    setModelDraftChoice,
    saveModelChoice,
    startModelRole,
    setParallelBuilderLimit,
  };
}

export type AgentsController = ReturnType<typeof createAgentsController>;
