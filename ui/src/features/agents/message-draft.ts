// An agent card keeps unsent words and their original channel reply together.
import { draftKey, storedKeys, type StoredValueRestore } from "../../browser-storage";
import { encodeAttachments } from "../../domain/attachments";
import { teamMessageRefKey } from "../../domain/conversation";
import { isConfigurableAgentRole } from "../../domain/roles";
import { replyUnconfirmed, type Outcome } from "../../transport";
import type { Operations, PersonQuestionRequest, TeamMessage, TeamMessageRef, TeamRoleState, TeamSnapshot } from "../../types";
import type { WorkspaceRequest } from "../../workspace-route";

export interface AgentMessageDraft {
  readonly storageKey: string;
  // The exact string this tab read or saved. Undefined means the read failed.
  readonly savedValue: string | null | undefined;
  readonly words: string;
  readonly parent?: TeamMessageRef;
  readonly files?: File[];
  readonly sending: boolean;
  readonly error?: string;
  readonly storageError?: string;
  readonly unconfirmed?: boolean;
}

const personReplyPrefix = "person-question:";
const newerDraftNotice = "Another tab saved a newer draft. Your draft is still here.";

// readAgentMessage keeps the observed storage value alongside the validated
// words and reply identity. The next write can then check the same value.
function readAgentMessage(storageKey: string, channel: string, parent?: TeamMessageRef): AgentMessageDraft {
  let savedValue: string | null | undefined;
  try {
    savedValue = window.localStorage.getItem(storageKey);
  } catch {
    // A failed read cannot authorize a write.
  }
  const empty = { storageKey, savedValue, words: "", parent, sending: false };
  if (savedValue === undefined || savedValue === null) return empty;
  try {
    const value: unknown = JSON.parse(savedValue);
    if (!Array.isArray(value)) return empty;
    const stored: readonly unknown[] = value;
    const [words, seq, sentAt] = stored;
    if (typeof words !== "string") return empty;
    if (seq === null && sentAt === null) return { ...empty, words, parent: undefined };
    if (typeof seq === "number" && Number.isSafeInteger(seq) && seq > 0 &&
      typeof sentAt === "number" && Number.isSafeInteger(sentAt) && sentAt >= 0) {
      return { ...empty, words, parent: { channel, seq, sent_at_ms: sentAt } };
    }
  } catch {
    // A malformed saved draft cannot supply a reply destination.
  }
  return empty;
}

// writeAgentMessage saves or removes only the value last observed in this tab.
function writeAgentMessage(key: string, expected: AgentMessageDraft["savedValue"], value: string | null) {
  if (expected === undefined) return "blocked";
  try {
    const storage = window.localStorage;
    if (storage.getItem(key) !== expected) return "newer";
    if (value !== expected) {
      if (value === null) storage.removeItem(key);
      else storage.setItem(key, value);
    }
    return "saved";
  } catch {
    return "blocked";
  }
}

// personReplyKey keeps a saved question's reply apart from general messages.
export function personReplyKey(question: Pick<PersonQuestionRequest, "question_id">): string {
  return personReplyPrefix + question.question_id;
}

export function hasSavedQuestionDraft(drafts: ReadonlyMap<string, AgentMessageDraft>, question: PersonQuestionRequest): boolean {
  return draftHasContent(drafts.get(personReplyKey(question)));
}

// draftHasContent covers drafts whose only content is an attachment.
export function draftHasContent(draft: AgentMessageDraft | undefined): boolean {
  return draft !== undefined && (draft.words !== "" || (draft.files?.length ?? 0) > 0);
}

// unavailablePersonReplies returns drafts whose exact question is absent from
// the saved workspace list. An unavailable transcript does not close a question.
export function unavailablePersonReplies(
  drafts: ReadonlyMap<string, AgentMessageDraft>, questions: readonly PersonQuestionRequest[],
) {
  const open = new Map(questions.map((question) => [personReplyKey(question), teamMessageRefKey(question.message)]));
  return Array.from(drafts).flatMap(([key, draft]) => {
    if (!key.startsWith(personReplyPrefix) || !draftHasContent(draft) || draft.sending || draft.parent === undefined ||
        open.get(key) === teamMessageRefKey(draft.parent)) return [];
    return [{ key, draft, parent: draft.parent }];
  });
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
  const prefix = draftKey(host.draftScope, "agent-message.");
  let restoredTeam: string | undefined;

  // Restore question replies on the first team read, before a role is opened.
  // Keep the existing format so a reply written by an earlier page reappears.
  function restorePersonReplies(team: TeamSnapshot) {
    if (team.team === restoredTeam) return;
    restoredTeam = team.team;
    for (const storageKey of storedKeys(prefix)) {
      try {
        const identity: unknown = JSON.parse(storageKey.slice(prefix.length));
        if (!Array.isArray(identity)) continue;
        const [teamName, key]: readonly unknown[] = identity;
        if (teamName !== team.team || typeof key !== "string" ||
            !key.startsWith(personReplyPrefix) || state.agentMessageDrafts.has(key)) continue;
        const draft = readAgentMessage(storageKey, team.channel);
        if (draft.parent !== undefined && draft.words !== "") {
          state.agentMessageDrafts.set(key, draft);
        }
      } catch {
        // A malformed key cannot describe a reply in this project.
      }
    }
  }

  function openAgentMessage(team: TeamSnapshot, role: TeamRoleState) {
    state.agentComposerKey = role.handle;
    openMessageDraft(team, role.handle);
  }

  function openPersonReply(team: TeamSnapshot, question: PersonQuestionRequest) {
    state.agentComposerKey = personReplyKey(question);
    preparePersonReply(team, question);
  }

  // Respond opens the exact saved reply without also opening an inline composer.
  function preparePersonReply(team: TeamSnapshot, question: PersonQuestionRequest) {
    openMessageDraft(team, personReplyKey(question), question.message);
  }

  function openMessageDraft(team: TeamSnapshot, key: string, parent?: TeamMessageRef) {
    const storageKey = prefix + JSON.stringify([team.team, key]);
    const current = state.agentMessageDrafts.get(key);
    const draft = current?.storageKey === storageKey && (current.sending || draftHasContent(current))
      ? current : readAgentMessage(storageKey, team.channel, parent);
    state.agentMessageDrafts.set(key, draft);
    host.render();
  }

  function closeAgentMessage() {
    const key = state.agentComposerKey;
    if (key === null || state.agentMessageDrafts.get(key)?.sending) return;
    state.agentComposerKey = null;
    host.render();
  }

  // Discard the chosen draft and return a way to restore it without replacing
  // words saved under the same key in this tab or another one.
  function discardAgentMessage(key: string): (() => StoredValueRestore) | undefined {
    const draft = state.agentMessageDrafts.get(key);
    if (draft === undefined || draft.sending || !draftHasContent(draft)) return;
    const saved = storedAgentReply(draft);
    const discarded = writeAgentMessage(draft.storageKey, draft.savedValue, null);
    if (discarded !== "saved") {
      const storageError = discarded === "newer" ? newerDraftNotice : "This browser couldn’t discard your draft. Your draft is still here.";
      state.agentMessageDrafts.set(key, { ...draft, storageError });
      host.render();
      return;
    }
    if (state.agentComposerKey === key) {
      state.agentMessageDrafts.set(key, {
        storageKey: draft.storageKey, savedValue: null, parent: draft.parent, words: "", sending: false,
      });
    } else state.agentMessageDrafts.delete(key);
    host.render();
    return () => {
      const current = state.agentMessageDrafts.get(key);
      if (current !== undefined && (current.storageKey !== draft.storageKey || current.sending || draftHasContent(current) ||
          (current.parent && teamMessageRefKey(current.parent)) !== (draft.parent && teamMessageRefKey(draft.parent)))) return "newer";
      const restored = writeAgentMessage(draft.storageKey, null, saved);
      if (restored !== "saved") return restored;
      state.agentMessageDrafts.set(key, { ...draft, savedValue: saved, error: undefined, storageError: undefined });
      host.render();
      return "restored";
    };
  }

  // Store and compare both the words and the exact message being answered.
  function storedAgentReply({ words, parent }: AgentMessageDraft) {
    return words === "" ? null : JSON.stringify([words, parent?.seq, parent?.sent_at_ms]);
  }

  // Only copy the visible reply when its own storage slot cannot restore it.
  function activityTextAtRisk(): string[] {
    return [...state.agentMessageDrafts.values()].flatMap((draft) => {
      if (draft.words === "") return [];
      const saved = readAgentMessage(draft.storageKey, draft.parent?.channel ?? "");
      return storedAgentReply(saved) === storedAgentReply(draft) ? [] : [draft.words];
    });
  }

  // Sending this message cannot remove another tab's next reply.
  function clearAgentMessage(key: string, draft: AgentMessageDraft) {
    writeAgentMessage(draft.storageKey, draft.savedValue, null);
    state.agentMessageDrafts.delete(key);
  }

  function setAgentMessageWords(key: string, words: string) {
    const draft = state.agentMessageDrafts.get(key);
    if (draft === undefined || draft.sending) return;
    const next = { ...draft, words, error: undefined, unconfirmed: words.trim() === "" ? undefined : draft.unconfirmed };
    const saved = storedAgentReply(next);
    const result = writeAgentMessage(draft.storageKey, draft.savedValue, saved);
    if (result === "saved") state.agentMessageDrafts.set(key, { ...next, savedValue: saved, storageError: undefined });
    else {
      const storageError = result === "newer" ? newerDraftNotice : "This browser couldn’t save your draft. Your draft is still here.";
      state.agentMessageDrafts.set(key, { ...next, storageError });
    }
    host.render();
  }

  function setAgentMessageFiles(key: string, files: File[]) {
    const draft = state.agentMessageDrafts.get(key);
    if (draft === undefined || draft.sending) return;
    state.agentMessageDrafts.set(key, { ...draft, files, error: undefined });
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

  // Return the posted message ID once Highbay records the answer to the saved question.
  async function sendPersonReply(question: PersonQuestionRequest) {
    const key = personReplyKey(question);
    const draft = state.agentMessageDrafts.get(key);
    if (draft?.parent === undefined || teamMessageRefKey(draft.parent) !== teamMessageRefKey(question.message)) return;
    return sendMessageDraft(key, draft, { to: "team", text: draft.words, reply_to: question.message.seq });
  }

  async function sendMessageDraft(key: string, draft: AgentMessageDraft, payload: Operations["send_team_message"]["request"]) {
    if (draft.sending || draft.words.trim() === "" || !host.canAct()) return;
    const pending = { ...draft, sending: true, error: undefined };
    state.agentMessageDrafts.set(key, pending);
    host.render();
    let attachments: Operations["send_team_message"]["request"]["attachments"];
    try {
      attachments = draft.files?.length ? await encodeAttachments(draft.files) : undefined;
    } catch {
      state.agentMessageDrafts.set(key, { ...draft, error: "A selected file could not be read. Remove it and attach it again." });
      host.render();
      return;
    }
    const result = await host.request("send_team_message", attachments === undefined ? payload : { ...payload, attachments });
    if (state.agentMessageDrafts.get(key) !== pending) return;
    const posted = postedFromSend(result);
    if (posted !== undefined) {
      clearAgentMessage(key, draft);
      if (state.agentComposerKey === key) state.agentComposerKey = null;
      host.acceptPosted(key, posted, result.ok ? undefined : result.message);
      return result.ok ? posted.id : undefined;
    } else if (!result.ok) {
      const unconfirmed = replyUnconfirmed(result);
      state.agentMessageDrafts.set(key, { ...draft, unconfirmed, error: unconfirmed ? undefined : result.message });
    }
    host.render();
  }

  function agentDraftWords(): string[] {
    return Array.from(state.agentMessageDrafts.values()).map(({ words }) => words).filter(Boolean);
  }

  function activityAttachmentNames(): string[] {
    return Array.from(state.agentMessageDrafts.values()).flatMap(({ files }) => files?.map(({ name }) => name) ?? []);
  }

  return {
    restorePersonReplies, openAgentMessage, openPersonReply, preparePersonReply, closeAgentMessage, discardAgentMessage,
    setAgentMessageWords, setAgentMessageFiles, sendAgentMessage, sendPersonReply, activityTextAtRisk, agentDraftWords, activityAttachmentNames,
  };
}
