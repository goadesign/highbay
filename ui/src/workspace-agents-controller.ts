// Docked Agents room controller: Project channel draft/messages, @You attention,
// role terminals, and immediate-save model choices.
import { encodeAttachments } from "./domain/attachments";
import {
  decodeRecipient, encodeRecipient, latestUnansweredMessageForYou, replyRecipientForMessage,
  type ChannelRecipientTarget,
} from "./domain/conversation";
import type { AgentChoices } from "./domain/launch-choices";
import { isConfigurableAgentRole, type ConfigurableAgentRole } from "./domain/roles";
import type {
  ListTeamAgentOptionsResponseBody, Operations, RoleAgentChoice,
  TeamConversation, TeamMessage, TeamRoleState, TeamSnapshot,
} from "./types";
import {
  channelDraftKey, channelRecipientKey, channelReplyKey, dismissedYouMessageKey, saveStoredValue, storedValue,
  type AgentsTab, type WorkspaceRequest,
} from "./workspace-route";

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
}

export interface AgentsControllerHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  isSessionActive: () => boolean;
}

// A new composer lets the server choose the addressee.
const emptyChannelDraft: ChannelDraft = { words: "", recipient: { to: "team" }, replyTo: undefined };

export function createAgentsController(host: AgentsControllerHost) {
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
    channelDraft: restoreChannelDraft(),
    channelFiles: [] as File[],
    dismissedYouID: storedValue(dismissedYouMessageKey),
    focusComposerSeq: 0,
    sendingMessage: false,
    channelError: null as string | null,
    channelReadError: null as string | null,
    terminal: null as TeamRoleState | null,
    get visibleTerminalHandle(): string | undefined {
      return this.open && this.tab === "terminals" ? this.terminal?.handle : undefined;
    },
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
    updateChannelDraft(emptyChannelDraft);
    state.channelFiles = [];
  }

  function hasUnsavedDraft(): boolean {
    return state.channelDraft.words.length > 0 || state.channelFiles.length > 0;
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

  function reveal(tab: AgentsTab, opener?: HTMLElement) {
    if (!state.open) {
      state.opener = opener ?? (document.activeElement instanceof HTMLElement ? document.activeElement : null);
    }
    state.open = true;
    state.tab = tab;
    host.render();
    void host.refresh();
  }

  function openChannel() {
    reveal("channel");
  }

  // The launch shortcut opens Models with focus in the dock. Closing the dock
  // returns to the launch trigger, which outlives the settings popover.
  function openModels(opener: HTMLButtonElement) {
    reveal("models", opener);
    state.opener = opener;
    if (!state.optionsChecked) void refreshOptions();
    window.requestAnimationFrame(() => {
      document.querySelector<HTMLElement>('#highbay-agents[data-tab="models"] [role="tab"][aria-selected="true"]')?.focus();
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

  function close(opener = state.opener) {
    state.open = false;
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
    let words = state.channelDraft.words;
    if (prefill !== undefined && words.trim() === "") {
      words = "Please check why Highbay could not read change " + prefill.changeID + ". " + prefill.error;
    }
    updateChannelDraft({ ...state.channelDraft, words, recipient: { to: "guide" } });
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

  function setChannelWords(words: string, recipient?: ChannelRecipientTarget) {
    updateChannelDraft({ ...state.channelDraft, words, recipient: recipient ?? state.channelDraft.recipient });
    host.render();
  }

  function setChannelFiles(files: File[]) {
    state.channelFiles = files;
    host.render();
  }

  function setChannelReply(seq: number | undefined) {
    updateChannelDraft({ ...state.channelDraft, replyTo: seq, recipient: emptyChannelDraft.recipient });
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
      if (result.ok) {
        // Sending clears the submitted content even if the person chose a new reply.
        const remainingFiles = state.channelFiles.filter((file) => !files.includes(file));
        if (state.channelDraft === draft) discardDrafts();
        else if (state.channelDraft.words === draft.words) {
          updateChannelDraft({ ...state.channelDraft, words: "" });
        }
        state.channelFiles = remainingFiles;
        void host.refresh();
      } else state.channelError = result.message;
    } catch {
      state.channelError = "A selected file could not be read. Remove it and attach it again.";
    } finally {
      state.sendingMessage = false;
      host.render();
    }
  }

  function openTerminal(role: TeamRoleState, opener?: HTMLElement) {
    state.terminalAutoFocus = role.has_terminal;
    state.terminalError = null;
    state.terminal = role;
    reveal("terminals", opener);
  }

  // A shortcut on the page closes only the terminal it shows and returns focus to that shortcut.
  function toggleTerminal(role: TeamRoleState, trigger: HTMLButtonElement) {
    if (state.visibleTerminalHandle === role.handle) close(trigger);
    else openTerminal(role, trigger);
  }

  function consumeTerminalAutoFocus() {
    state.terminalAutoFocus = false;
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
    if (!isConfigurableAgentRole(role.role)) return;
    const roleKind = role.role;
    state.restartRole = true;
    state.terminalError = null;
    host.render();
    const out = await host.request("restart_team_role", { role: roleKind, service_key: role.service_key, choice });
    state.restartRole = false;
    if (out.ok) {
      state.terminalRevision++;
      if (state.modelDraft[roleKind] === choice) delete state.modelDraft[roleKind];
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

  function setModelDraftChoice(role: ConfigurableAgentRole, choice: RoleAgentChoice) {
    state.modelDraft = { ...state.modelDraft, [role]: choice };
    host.render();
  }

  async function saveModelChoice(role: ConfigurableAgentRole, choice: RoleAgentChoice) {
    if (await applyAgentChange("set_team_agent_choice", { role, choice }) && state.modelDraft[role] === choice) {
      delete state.modelDraft[role];
      host.render();
    }
  }

  async function startModelRole(role: ConfigurableAgentRole, serviceKey?: string, choice?: RoleAgentChoice) {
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
    openModels,
    toggleChannel,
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
    toggleTerminal,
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

// restoreChannelDraft reopens the saved text with its recipient and channel parent.
function restoreChannelDraft(): ChannelDraft {
  const seq = Number(storedValue(channelReplyKey));
  return {
    words: storedValue(channelDraftKey) ?? "",
    recipient: decodeRecipient(storedValue(channelRecipientKey)) ?? emptyChannelDraft.recipient,
    replyTo: Number.isSafeInteger(seq) && seq > 0 ? seq : undefined,
  };
}
