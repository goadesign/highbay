// The Project channel draft keeps its words, attachments, recipient, and reply
// together when a shortcut opens the composer or a request is still sending.
import { draftKey, saveStoredValue, storedValue } from "../../browser-storage";
import { decodeRecipient, encodeRecipient, type ChannelRecipientTarget } from "../../domain/conversation";
import type { TeamMessageRef } from "../../types";

// ChannelDraft keeps the current message and whether its send lost a reply.
interface ChannelDraft {
  words: string;
  recipient: ChannelRecipientTarget;
  replyTo: number | undefined;
  unconfirmed?: boolean;
}

// ChannelReply identifies the destination of a person's Reply action.
export interface ChannelReply {
  name: string;
  source: TeamMessageRef;
  recipient: ChannelRecipientTarget;
  replyTo: number | undefined;
}

// ChannelReplyChoice describes either a move awaiting consent or an empty reply
// that can open when the submitted message is confirmed.
export type ChannelReplyChoice =
  | { kind: "move"; reply: ChannelReply; focusPending: boolean }
  | { kind: "next"; reply: ChannelReply };

// ChannelDraftNotice tells the composer why a shortcut left the draft intact.
export type ChannelDraftNotice = "existing_draft" | "other_tab" | "sending";

// ChannelSendResult records what the browser learned from the send.
export type ChannelSendResult = "posted" | "unconfirmed" | "refused";

const emptyDraft: ChannelDraft = { words: "", recipient: { to: "team" }, replyTo: undefined };

// createChannelDraft owns draft persistence and changes to the selected reply.
export function createChannelDraft(scope: string) {
  const wordsKey = draftKey(scope, "channel-draft");
  const recipientKey = draftKey(scope, "channel-recipient");
  const replyKey = draftKey(scope, "channel-reply");
  const state = {
    channelDraft: restore(),
    channelFiles: [] as File[],
    sendingMessage: false,
    channelReplyChoice: null as ChannelReplyChoice | null,
    channelDraftNotice: null as ChannelDraftNotice | null,
  };

  // prepareMessage allows a shortcut to reuse or start a draft. A routing
  // conflict leaves the existing draft and an explanation for Project channel.
  function prepareMessage(recipient: ChannelRecipientTarget | undefined, words: string | undefined) {
    if (state.channelReplyChoice?.kind === "move") state.channelReplyChoice = null;
    state.channelDraftNotice = null;
    if (recipient === undefined) return true;
    const current = state.channelDraft;
    const changesRoute = !sameRoute(current, { recipient, replyTo: undefined });
    const addsWords = words !== undefined && words !== current.words;
    if (!changesRoute && !addsWords) return true;
    if (state.sendingMessage) state.channelDraftNotice = "sending";
    else if (occupied()) state.channelDraftNotice = "existing_draft";
    else if (anotherTabHasDraft()) state.channelDraftNotice = "other_tab";
    else {
      write({ words: words ?? "", recipient, replyTo: undefined });
      return true;
    }
    return false;
  }

  // selectReply handles a person choosing Reply. An empty reply can change
  // directly. Words and files need consent to move, and a send queues the
  // next destination. Return true when the composer should take focus.
  function selectReply(reply: ChannelReply) {
    state.channelReplyChoice = null;
    state.channelDraftNotice = null;
    if (state.sendingMessage) {
      state.channelReplyChoice = { kind: "next", reply };
      return true;
    }
    if (sameRoute(state.channelDraft, reply)) return true;
    if (hasDraftContent()) state.channelReplyChoice = { kind: "move", reply, focusPending: true };
    else if (anotherTabHasDraft()) state.channelDraftNotice = "other_tab";
    else {
      write({ ...emptyDraft, recipient: reply.recipient, replyTo: reply.replyTo });
      return true;
    }
    return false;
  }

  // consumeMoveDraftFocus lets the visible composer focus an explicit reply
  // choice once, even when Agents closes and its controls mount again.
  function consumeMoveDraftFocus(choice: ChannelReplyChoice): boolean {
    if (state.channelReplyChoice !== choice || choice.kind !== "move" || !choice.focusPending) return false;
    choice.focusPending = false;
    return true;
  }

  function moveToReply() {
    const choice = state.channelReplyChoice;
    if (choice?.kind !== "move") return false;
    const { recipient, replyTo } = choice.reply;
    edit({ ...state.channelDraft, recipient, replyTo });
    return true;
  }

  // Editing the current draft supersedes a proposed move.
  function edit(draft: ChannelDraft) {
    if (state.sendingMessage) return;
    clearChoice();
    write(draft);
  }

  function setFiles(files: File[]) {
    if (state.sendingMessage) return;
    clearChoice();
    state.channelFiles = files;
    clearUnconfirmedIfEmpty();
  }

  function clearUnconfirmedIfEmpty() {
    const draft = state.channelDraft;
    if (draft.unconfirmed && draft.words.trim() === "" && state.channelFiles.length === 0) {
      state.channelDraft = { ...draft, unconfirmed: undefined };
    }
  }

  function clearChoice() {
    state.channelReplyChoice = null;
    state.channelDraftNotice = null;
  }

  function startSend() {
    clearChoice();
    state.sendingMessage = true;
  }

  // finishSend leaves a failed send open for correction. A confirmed send
  // clears only what was submitted and opens any selected next reply empty.
  function finishSend(delivery?: ChannelSendResult) {
    const choice = state.channelReplyChoice;
    state.sendingMessage = false;
    clearChoice();
    if (delivery === undefined) return;
    if (delivery !== "posted") {
      state.channelDraft = { ...state.channelDraft, unconfirmed: delivery === "unconfirmed" };
      return;
    }
    state.channelFiles = [];
    if (choice?.kind === "next") {
      const { recipient, replyTo } = choice.reply;
      write({ ...emptyDraft, recipient, replyTo });
    } else {
      write(emptyDraft);
    }
  }

  function occupied() {
    return hasDraftContent() || state.channelDraft.replyTo !== undefined;
  }

  // hasDraftContent identifies what needs consent before a person moves a reply.
  function hasDraftContent() {
    return state.channelDraft.words !== "" || state.channelFiles.length > 0;
  }

  function anotherTabHasDraft() {
    const saved = restore();
    return !sameDraft(saved, emptyDraft) && !sameDraft(saved, state.channelDraft);
  }

  function restore(): ChannelDraft {
    const seq = Number(storedValue(replyKey));
    return {
      words: storedValue(wordsKey) ?? "",
      recipient: decodeRecipient(storedValue(recipientKey)) ?? emptyDraft.recipient,
      replyTo: Number.isSafeInteger(seq) && seq > 0 ? seq : undefined,
    };
  }

  // Copy only the words that would not reopen with their current reply.
  function channelTextAtRisk(): string {
    return sameDraft(restore(), state.channelDraft) ? "" : state.channelDraft.words;
  }

  // An edit remains available in this view when another tab owns the saved draft.
  function write(draft: ChannelDraft) {
    const canSave = !anotherTabHasDraft();
    state.channelDraft = draft;
    clearUnconfirmedIfEmpty();
    if (!canSave) return;
    saveStoredValue(wordsKey, draft.words === "" ? null : draft.words);
    saveStoredValue(replyKey, draft.replyTo === undefined ? null : String(draft.replyTo));
    const recipient = encodeRecipient(draft.recipient);
    saveStoredValue(recipientKey, recipient === "team" ? null : recipient);
  }

  return { state, prepareMessage, selectReply, consumeMoveDraftFocus, moveToReply, edit, setFiles, occupied,
    clearChoice, startSend, finishSend, channelTextAtRisk };
}

function sameDraft(left: ChannelDraft, right: ChannelDraft) {
  return left.words === right.words && sameRoute(left, right);
}

function sameRoute(left: Pick<ChannelDraft, "recipient" | "replyTo">, right: Pick<ChannelDraft, "recipient" | "replyTo">) {
  return left.replyTo === right.replyTo && encodeRecipient(left.recipient) === encodeRecipient(right.recipient);
}
