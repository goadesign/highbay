// An agent card keeps unsent words and their original channel reply together.
import { draftKey, saveStoredValue, storedValue } from "../../browser-storage";
import { teamMessageRefKey, teamMessageToRef } from "../../domain/conversation";
import { isConfigurableAgentRole } from "../../domain/roles";
import type { Outcome } from "../../transport";
import type { Operations, PersonQuestionRequest, TeamMessage, TeamMessageRef, TeamRoleState, TeamSnapshot } from "../../types";
import type { WorkspaceRequest } from "../../workspace-route";

export interface AgentMessageDraft {
  readonly storageKey: string;
  readonly words: string;
  readonly parent?: TeamMessageRef;
  readonly sending: boolean;
  readonly error?: string;
}

// restoreAgentMessage validates the stored words and reply identity before reuse.
export function restoreAgentMessage(storageKey: string, channel: string): AgentMessageDraft | undefined {
  const raw = storedValue(storageKey);
  if (raw === null) return undefined;
  try {
    const value: unknown = JSON.parse(raw);
    if (!Array.isArray(value)) return undefined;
    const stored: readonly unknown[] = value;
    const [words, seq, sentAt] = stored;
    if (typeof words !== "string") return undefined;
    if (seq === null && sentAt === null) return { storageKey, words, sending: false };
    if (typeof seq === "number" && Number.isSafeInteger(seq) && seq > 0 &&
      typeof sentAt === "number" && Number.isSafeInteger(sentAt) && sentAt >= 0) {
      return { storageKey, words, parent: { channel, seq, sent_at_ms: sentAt }, sending: false };
    }
  } catch {
    // A malformed saved draft cannot supply a reply destination.
  }
  return undefined;
}

// personReplyKey keeps a saved question's reply apart from general messages.
export function personReplyKey(question: Pick<PersonQuestionRequest, "question_id">): string {
  return `person-question:${question.question_id}`;
}

// postedFromSend returns the saved reply even if its answer was not recorded.
export function postedFromSend(outcome: Outcome<TeamMessage>): TeamMessage | undefined {
  if (outcome.ok) return outcome.result;
  const body = outcome.body;
  if (body?.name === "answer_not_recorded" && "posted_message" in body) return body.posted_message;
  return undefined;
}

interface ActivityDraftState {
  agentMessageDrafts: Map<string, AgentMessageDraft>;
  agentComposerKey: string | null;
}

interface ActivityDraftHost {
  draftScope: string;
  request: WorkspaceRequest;
  canAct: () => boolean;
  render: () => void;
  acceptPosted: (key: string, message: TeamMessage, error?: string) => void;
}

// createActivityDraftActions owns the inline drafts for a selected role or saved question.
export function createActivityDraftActions(state: ActivityDraftState, host: ActivityDraftHost) {
  function openAgentMessage(team: TeamSnapshot, role: TeamRoleState, message?: TeamMessage) {
    openMessageDraft(team, role.handle, message === undefined ? undefined : teamMessageToRef(message));
  }

  // An answer has its own draft, independent of a message to the same role.
  function openPersonReply(team: TeamSnapshot, question: PersonQuestionRequest) {
    openMessageDraft(team, personReplyKey(question), question.message);
  }

  function openMessageDraft(team: TeamSnapshot, key: string, parent?: TeamMessageRef) {
    const storageKey = draftKey(host.draftScope, `agent-message.${JSON.stringify([team.team, key])}`);
    const saved = state.agentMessageDrafts.get(key) ?? restoreAgentMessage(storageKey, team.channel);
    const draft = saved !== undefined && saved.words !== "" ? saved : { storageKey, words: "", parent, sending: false };
    state.agentMessageDrafts.set(key, draft);
    state.agentComposerKey = key;
    host.render();
  }

  function closeAgentMessage() {
    const key = state.agentComposerKey;
    const draft = key === null ? undefined : state.agentMessageDrafts.get(key);
    if (key !== null && draft !== undefined && !draft.sending) {
      clearAgentMessage(key, draft);
    }
    state.agentComposerKey = null;
    host.render();
  }

  // Store and compare both the words and the exact message being answered.
  function storedAgentReply({ words, parent }: AgentMessageDraft) {
    return words === "" ? null : JSON.stringify([words, parent?.seq, parent?.sent_at_ms]);
  }

  // Closing or sending this message cannot remove another tab's next reply.
  function clearAgentMessage(key: string, draft: AgentMessageDraft) {
    if (storedValue(draft.storageKey) === storedAgentReply(draft)) saveStoredValue(draft.storageKey, null);
    state.agentMessageDrafts.delete(key);
  }

  function setAgentMessageWords(key: string, words: string) {
    const draft = state.agentMessageDrafts.get(key);
    if (draft === undefined || draft.sending) return;
    const next = { ...draft, words, error: undefined };
    state.agentMessageDrafts.set(key, next);
    saveStoredValue(next.storageKey, storedAgentReply(next));
    host.render();
  }

  async function sendAgentMessage(role: TeamRoleState) {
    const { handle } = role;
    const draft = state.agentMessageDrafts.get(handle);
    if (draft === undefined) return;
    const to = isConfigurableAgentRole(role.role) ? role.role : "team";
    await sendMessageDraft(handle, draft, {
      to,
      service_key: to === "builder" ? role.service_key : undefined,
      text: to === "team" ? `@${handle} ${draft.words}` : draft.words,
      reply_to: draft.parent?.seq,
    });
  }

  // The reply addresses the saved service post even outside the current channel window.
  async function sendPersonReply(question: PersonQuestionRequest) {
    const key = personReplyKey(question);
    const draft = state.agentMessageDrafts.get(key);
    if (draft?.parent === undefined || teamMessageRefKey(draft.parent) !== teamMessageRefKey(question.message)) return;
    await sendMessageDraft(key, draft, { to: "team", text: draft.words, reply_to: question.message.seq });
  }

  async function sendMessageDraft(key: string, draft: AgentMessageDraft, payload: Operations["send_team_message"]["request"]) {
    if (draft.sending || draft.words.trim() === "" || !host.canAct()) return;
    const pending = { ...draft, sending: true, error: undefined };
    state.agentMessageDrafts.set(key, pending);
    host.render();
    const result = await host.request("send_team_message", payload);
    if (state.agentMessageDrafts.get(key) !== pending) return;
    const posted = postedFromSend(result);
    if (posted !== undefined) {
      clearAgentMessage(key, draft);
      if (state.agentComposerKey === key) state.agentComposerKey = null;
      host.acceptPosted(key, posted, result.ok ? undefined : result.message);
      return;
    } else if (!result.ok) {
      state.agentMessageDrafts.set(key, { ...draft, error: result.message });
    }
    host.render();
  }

  return { openAgentMessage, openPersonReply, closeAgentMessage, setAgentMessageWords, sendAgentMessage, sendPersonReply };
}
