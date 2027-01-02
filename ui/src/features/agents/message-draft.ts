// An agent card keeps unsent words and their original channel reply together.
import { draftKey, saveStoredValue, storedKeys, storedValue } from "../../browser-storage";
import { encodeAttachments } from "../../domain/attachments";
import { teamMessageRefKey } from "../../domain/conversation";
import { isConfigurableAgentRole } from "../../domain/roles";
import { replyUnconfirmed, type Outcome } from "../../transport";
import type { Operations, PersonQuestionRequest, TeamMessage, TeamMessageRef, TeamRoleState, TeamSnapshot } from "../../types";
import type { WorkspaceRequest } from "../../workspace-route";
import { readResponseFiles, removeResponseFiles, writeResponseFiles } from "./response-files";

export interface AgentMessageDraft {
  readonly storageKey: string;
  readonly words: string;
  readonly parent?: TeamMessageRef;
  readonly files?: File[];
  readonly fileKey?: string;
  readonly readingFiles?: boolean;
  readonly missingFiles?: boolean;
  readonly sending: boolean;
  readonly error?: string;
  readonly unconfirmed?: boolean;
}

const personReplyPrefix = "person-question:";

// restoreAgentMessage validates the stored words and reply identity before reuse.
export function restoreAgentMessage(storageKey: string, channel: string): AgentMessageDraft | undefined {
  const raw = storedValue(storageKey);
  if (raw === null) return undefined;
  try {
    const value: unknown = JSON.parse(raw);
    if (!Array.isArray(value)) return undefined;
    const stored: readonly unknown[] = value;
    const [words, seq, sentAt, fileKey] = stored;
    if (typeof words !== "string") return undefined;
    if (seq === null && sentAt === null) return { storageKey, words, sending: false };
    if (typeof seq === "number" && Number.isSafeInteger(seq) && seq > 0 &&
      typeof sentAt === "number" && Number.isSafeInteger(sentAt) && sentAt >= 0) {
      return { storageKey, words, parent: { channel, seq, sent_at_ms: sentAt }, sending: false,
        fileKey: typeof fileKey === "string" && fileKey.startsWith(storageKey + "/") ? fileKey : undefined };
    }
  } catch {
    // A malformed saved draft cannot supply a reply destination.
  }
  return undefined;
}

// personReplyKey keeps a saved question's reply apart from general messages.
export function personReplyKey(question: Pick<PersonQuestionRequest, "question_id">): string {
  return personReplyPrefix + question.question_id;
}

export function hasSavedQuestionDraft(drafts: ReadonlyMap<string, AgentMessageDraft>, question: PersonQuestionRequest): boolean {
  const draft = drafts.get(personReplyKey(question));
  return draft !== undefined && (draft.words !== "" || draft.fileKey !== undefined);
}

// unavailablePersonReplies returns drafts whose exact question is absent from
// the saved workspace list. An unavailable transcript does not close a question.
export function unavailablePersonReplies(
  drafts: ReadonlyMap<string, AgentMessageDraft>, questions: readonly PersonQuestionRequest[],
) {
  const open = new Map(questions.map((question) => [personReplyKey(question), teamMessageRefKey(question.message)]));
  return Array.from(drafts).flatMap(([key, draft]) => {
    if (!key.startsWith(personReplyPrefix) || draft.words === "" || draft.sending || draft.parent === undefined ||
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
        const draft = restoreAgentMessage(storageKey, team.channel);
        if (draft?.parent !== undefined && (draft.words !== "" || draft.fileKey !== undefined)) {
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
    const saved = state.agentMessageDrafts.get(key) ?? restoreAgentMessage(storageKey, team.channel);
    const draft = saved !== undefined && (saved.words !== "" || saved.files?.length || saved.fileKey !== undefined)
      ? saved : { storageKey, words: "", parent, sending: false };
    state.agentMessageDrafts.set(key, draft);
    host.render();
    if (draft.fileKey !== undefined && draft.files === undefined && !draft.readingFiles) {
      void restoreFiles(key, draft.fileKey);
    }
  }

  function closeAgentMessage() {
    if (state.agentComposerKey !== null) discardAgentMessage(state.agentComposerKey);
  }

  // Discard only the chosen draft, including a reply whose question closed.
  function discardAgentMessage(key: string) {
    const draft = state.agentMessageDrafts.get(key);
    if (draft === undefined || draft.sending) return;
    clearAgentMessage(key, draft);
    if (state.agentComposerKey === key) state.agentComposerKey = null;
    host.render();
  }

  // Store and compare both the words and the exact message being answered.
  function storedAgentReply({ words, parent, fileKey }: AgentMessageDraft) {
    if (fileKey !== undefined) return JSON.stringify([words, parent?.seq, parent?.sent_at_ms, fileKey]);
    return words === "" ? null : JSON.stringify([words, parent?.seq, parent?.sent_at_ms]);
  }

  // Only copy the visible reply when its own storage slot cannot restore it.
  function activityTextAtRisk(): string[] {
    return [...state.agentMessageDrafts.values()].flatMap((draft) => {
      if (draft.words === "") return [];
      const saved = restoreAgentMessage(draft.storageKey, draft.parent?.channel ?? "");
      return saved !== undefined && storedAgentReply(saved) === storedAgentReply(draft) ? [] : [draft.words];
    });
  }

  // Closing or sending this message cannot remove another tab's next reply.
  function clearAgentMessage(key: string, draft: AgentMessageDraft) {
    if (storedValue(draft.storageKey) === storedAgentReply(draft)) {
      saveStoredValue(draft.storageKey, null);
      if (draft.fileKey !== undefined) removeDraftFiles(draft.fileKey);
    }
    state.agentMessageDrafts.delete(key);
  }

  function setAgentMessageWords(key: string, words: string) {
    const draft = state.agentMessageDrafts.get(key);
    if (draft === undefined || draft.sending) return;
    const next = { ...draft, words, error: undefined, unconfirmed: words.trim() === "" ? undefined : draft.unconfirmed };
    state.agentMessageDrafts.set(key, next);
    saveStoredValue(next.storageKey, storedAgentReply(next));
    host.render();
  }

  function removeDraftFiles(fileKey: string) {
    void removeResponseFiles(fileKey).catch(() => {
      // The exact version is already out of the browser's reply draft.
    });
  }

  async function restoreFiles(key: string, fileKey: string) {
    const draft = state.agentMessageDrafts.get(key);
    if (draft === undefined) return;
    state.agentMessageDrafts.set(key, { ...draft, readingFiles: true });
    host.render();
    let files: File[] | undefined;
    try { files = await readResponseFiles(fileKey); } catch { /* the composer offers recovery */ }
    const current = state.agentMessageDrafts.get(key);
    if (current?.fileKey !== fileKey) return;
    state.agentMessageDrafts.set(key, { ...current, files, readingFiles: false, missingFiles: files === undefined });
    host.render();
  }

  async function setAgentMessageFiles(key: string, files: File[]) {
    const draft = state.agentMessageDrafts.get(key);
    if (draft === undefined || draft.sending || draft.readingFiles) return;
    const fileKey = files.length > 0 ? `${draft.storageKey}/${crypto.randomUUID()}` : undefined;
    const ownsOldFiles = storedValue(draft.storageKey) === storedAgentReply(draft);
    const next = { ...draft, files, fileKey, missingFiles: false, error: undefined };
    state.agentMessageDrafts.set(key, next);
    saveStoredValue(next.storageKey, storedAgentReply(next));
    host.render();
    if (ownsOldFiles && draft.fileKey !== undefined) removeDraftFiles(draft.fileKey);
    if (fileKey === undefined) return;
    try {
      await writeResponseFiles(fileKey, files);
      if (state.agentMessageDrafts.get(key)?.fileKey !== fileKey) removeDraftFiles(fileKey);
    } catch {
      const current = state.agentMessageDrafts.get(key);
      if (current?.fileKey !== fileKey) return;
      state.agentMessageDrafts.set(key, { ...current, error: "The browser could not save the selected files. Keep this page open until you send." });
      host.render();
    }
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
    if (draft?.parent === undefined || teamMessageRefKey(draft.parent) !== teamMessageRefKey(question.message)) return false;
    return sendMessageDraft(key, draft, { to: "team", text: draft.words, reply_to: question.message.seq });
  }

  async function sendMessageDraft(key: string, draft: AgentMessageDraft, payload: Operations["send_team_message"]["request"]) {
    if (draft.sending || draft.readingFiles || draft.missingFiles || draft.words.trim() === "" || !host.canAct()) return false;
    const pending = { ...draft, sending: true, error: undefined };
    state.agentMessageDrafts.set(key, pending);
    host.render();
    let attachments: Operations["send_team_message"]["request"]["attachments"];
    try {
      attachments = draft.files?.length ? await encodeAttachments(draft.files) : undefined;
    } catch {
      state.agentMessageDrafts.set(key, { ...draft, error: "A selected file could not be read. Remove it and attach it again." });
      host.render();
      return false;
    }
    const result = await host.request("send_team_message", attachments === undefined ? payload : { ...payload, attachments });
    if (state.agentMessageDrafts.get(key) !== pending) return false;
    const posted = postedFromSend(result);
    if (posted !== undefined) {
      clearAgentMessage(key, draft);
      if (state.agentComposerKey === key) state.agentComposerKey = null;
      host.acceptPosted(key, posted, result.ok ? undefined : result.message);
      return result.ok;
    } else if (!result.ok) {
      const unconfirmed = replyUnconfirmed(result);
      state.agentMessageDrafts.set(key, { ...draft, unconfirmed, error: unconfirmed ? undefined : result.message });
    }
    host.render();
    return false;
  }

  return {
    restorePersonReplies, openAgentMessage, openPersonReply, preparePersonReply, closeAgentMessage, discardAgentMessage,
    setAgentMessageWords, setAgentMessageFiles, sendAgentMessage, sendPersonReply, activityTextAtRisk,
  };
}
