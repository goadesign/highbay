// Channel display keeps attachment metadata visible without showing saved paths,
// formats server-resolved role mentions into plain product role labels, and
// identifies unanswered @You messages from agents.

import type { TeamMessage, TeamMessageMention, TeamRoleState } from "../types";
import {
  formatSenderName, roleAttentionKind, type RoleAttentionMap, type ServerRoleAttentionKind,
} from "./roles";

interface ChannelAttachment {
  name: string;
  mediaType: string;
  size: string;
}

export interface ProseSegment {
  text: string;
  mention: boolean;
}

// ChannelRecipientTarget describes the recipient selected in the composer.
export type ChannelRecipientTarget =
  | { to: "guide" }
  | { to: "skeptic" }
  | { to: "builder"; serviceKey?: string }
  | { to: "test_writer" }
  | { to: "team"; broadcast?: boolean };

// encodeRecipient uses the same value for the picker and the saved draft.
export function encodeRecipient(target: ChannelRecipientTarget): string {
  if (target.to === "builder" && target.serviceKey !== undefined) {
    return `builder:${target.serviceKey}`;
  }
  return target.to === "team" && target.broadcast ? "all" : target.to;
}

// decodeRecipient recognizes a picker value before the composer uses it.
export function decodeRecipient(value: string | null): ChannelRecipientTarget | undefined {
  switch (value) {
    case "all": return { to: "team", broadcast: true };
    case "team": return { to: "team" };
    case "guide": return { to: "guide" };
    case "skeptic": return { to: "skeptic" };
    case "test_writer": return { to: "test_writer" };
    case "builder": return { to: "builder" };
  }
  const prefix = "builder:";
  if (value !== null && value.startsWith(prefix) && value.length > prefix.length) {
    return { to: "builder", serviceKey: value.slice(prefix.length) };
  }
  return undefined;
}

// channelMessageContent recognizes the final attachment list Highbay appends
// to an uploaded message. It keeps unrelated text intact.
export function channelMessageContent(text: string): { prose: string; files: ChannelAttachment[] } {
  const manifest = /(?:^|\n\n|^@[a-zA-Z0-9_-]+\s+)\*\*Attached files\*\* \(read from disk if needed\):\n([\s\S]*)$/.exec(text);
  if (manifest === null) return { prose: text, files: [] };
  const files: ChannelAttachment[] = [];
  for (const line of manifest[1].split("\n")) {
    const attachment = /^- `([^`]+)` \(([^,)]+),\s*([^)]+)\)\s*—\s*saved at `[^`]+`$/.exec(line);
    if (attachment === null) return { prose: text, files: [] };
    files.push({ name: attachment[1], mediaType: attachment[2], size: attachment[3] });
  }
  return { prose: text.slice(0, manifest.index).trim(), files };
}

// splitProseMentions splits prose into plain text and server-resolved @handle
// role mentions (plus plain @You / @all tokens) without inferring handle syntax.
export function splitProseMentions(
  prose: string,
  mentions: readonly TeamMessageMention[],
  serviceTitles?: ReadonlyMap<string, string>,
  singleServiceKey?: string,
): ProseSegment[] {
  if (prose === "") return [];
  if (!prose.includes("@")) {
    return [{ text: prose, mention: false }];
  }
  const byHandle = new Map<string, string>();
  for (const item of mentions) {
    byHandle.set(item.handle, "@" + formatSenderName(item.role, item.service_key, serviceTitles, singleServiceKey));
  }
  const segments: ProseSegment[] = [];
  let cursor = 0;
  const pattern = /(^|[^a-zA-Z0-9_-])@([a-zA-Z0-9][a-zA-Z0-9_-]*)/g;
  for (let match = pattern.exec(prose); match !== null; match = pattern.exec(prose)) {
    const prefix = match[1];
    const handle = match[2];
    const lower = handle.toLowerCase();
    const label = byHandle.get(handle) ?? (lower === "you" ? "@You" : lower === "all" ? "@all" : undefined);
    if (label === undefined) continue;
    const mentionStart = match.index + prefix.length;
    if (mentionStart > cursor) {
      segments.push({ text: prose.slice(cursor, mentionStart), mention: false });
    }
    segments.push({ text: label, mention: true });
    cursor = mentionStart + 1 + handle.length;
  }
  if (cursor < prose.length) {
    segments.push({ text: prose.slice(cursor), mention: false });
  }
  return segments;
}

// rewriteTeamMentions replaces server-resolved @handle tokens in displayed prose with plain role names.
export function rewriteTeamMentions(
  prose: string,
  mentions: readonly TeamMessageMention[],
  serviceTitles?: ReadonlyMap<string, string>,
  singleServiceKey?: string,
): string {
  if (!prose.includes("@")) return prose;
  return splitProseMentions(prose, mentions, serviceTitles, singleServiceKey)
    .map((segment) => segment.text)
    .join("");
}

// stripLeadingYouMention removes a redundant leading "@You" addressing prefix
// from rendered prose when the surrounding header already states that the
// message is addressed to the owner (stage callouts and quoted reply links).
// Mid-sentence mentions and standalone "@You" messages remain intact.
export function stripLeadingYouMention(prose: string): string {
  const stripped = prose.replace(/^\s*@you(?:[:,]\s*|\s+)(?=\S)/i, "");
  return stripped === "" ? prose : stripped;
}

// messageAddressesYou reports whether a project agent message directly mentions or messages the user.
export function messageAddressesYou(message: TeamMessage): boolean {
  if (message.sender_role === "you" || message.sender_role === "service" || message.sender_role === "peer") {
    return false;
  }
  if (message.target.startsWith("@")) return true;
  if (message.mentions.some((mention) => mention.role === "you")) return true;
  return /(?:^|[^a-zA-Z0-9_-])@you\b/i.test(message.text);
}

// UnansweredMessageContext pairs an agent reply or @You message with the user
// message it directly replied to, when present in the loaded transcript.
export interface UnansweredMessageContext {
  readonly message: TeamMessage;
  readonly quotedParent?: TeamMessage;
  readonly needsAcknowledgement?: boolean;
}

// latestUnansweredMessageForYouWithContext returns the most recent agent
// message that mentions @You, DMs the user, or directly replies (reply_to) to
// a user message, provided no newer user message or dismissal has cleared it.
export function latestUnansweredMessageForYouWithContext(
  messages: readonly TeamMessage[],
  dismissedID: string | null,
): UnansweredMessageContext | undefined {
  const byTargetSeq = new Map<string, TeamMessage>();
  for (const item of messages) {
    byTargetSeq.set(`${item.target}:${item.seq}`, item);
  }
  for (let index = messages.length - 1; index >= 0; index--) {
    const item = messages[index];
    if (item.sender_role === "you") return undefined;
    if (item.sender_role === "service" || item.sender_role === "peer") continue;
    const parent = item.reply_to === undefined ? undefined : byTargetSeq.get(`${item.target}:${item.reply_to}`);
    const repliesToUser = parent?.sender_role === "you";
    if (messageAddressesYou(item) || repliesToUser) {
      if (item.id === dismissedID) return undefined;
      return { message: item, quotedParent: repliesToUser ? parent : undefined };
    }
  }
  return undefined;
}

// latestUnansweredMessageForYou returns the most recent agent message to @You
// or replying to a user message that has not yet been followed by a user reply
// or dismissed.
export function latestUnansweredMessageForYou(
  messages: readonly TeamMessage[],
  dismissedID: string | null,
): TeamMessage | undefined {
  return latestUnansweredMessageForYouWithContext(messages, dismissedID)?.message;
}

// MessageDeliveryPhase describes the truthful Chorus delivery and processing
// state of the user's latest unanswered message in Project channel.
export type MessageDeliveryPhase =
  | "queued"
  | "waking"
  | "delivering"
  | "working"
  | "blocked"
  | "offline"
  | "read";

// MessageDeliveryTracker pairs the user's latest unanswered message with the
// addressed role's observed Chorus read watermark and terminal state.
export interface MessageDeliveryTracker {
  readonly phase: MessageDeliveryPhase;
  readonly sent: TeamMessage;
  readonly agent: TeamRoleState;
  readonly queuedCount: number;
  readonly currentWork?: string;
  readonly readByAgent: boolean;
  readonly blockedReason?: ServerRoleAttentionKind;
}

// resolveAddressedRole selects the primary project role addressed by a user's
// channel message from its server-resolved mentions, defaulting to the
// Architect only when the message has no explicit role mention.
function resolveAddressedRole(
  message: TeamMessage,
  roles: readonly TeamRoleState[],
): TeamRoleState | undefined {
  const roleMentions = message.mentions.filter((mention) => mention.role !== "you" && mention.role !== "service");
  if (roleMentions.length > 0) {
    for (const mention of roleMentions) {
      const byHandle = roles.find((role) => role.handle === mention.handle);
      if (byHandle !== undefined) return byHandle;
      const byRole = roles.find((role) =>
        role.role === mention.role &&
        (mention.service_key === undefined || role.service_key === mention.service_key));
      if (byRole !== undefined) return byRole;
    }
    return undefined;
  }
  return roles.find((role) => role.role === "guide");
}

// messageDeliveryStatus computes the truthful delivery state of the user's
// newest unanswered message in channel using Chorus Channel.Positions
// (channel_read_seq) and observed role state. Once the addressed agent posts a
// reply after sent.seq, tracking clears cleanly; if the agent reads the message
// and returns to waiting without posting, it settles to "read" rather than
// spinning indefinitely.
export function messageDeliveryStatus(
  messages: readonly TeamMessage[],
  roles: readonly TeamRoleState[],
  channel?: string,
  roleAttention: RoleAttentionMap = new Map(),
): MessageDeliveryTracker | undefined {
  if (roles.length === 0 || messages.length === 0) return undefined;
  const channelMessages = channel === undefined
    ? messages.filter((item) => !item.target.startsWith("@"))
    : messages.filter((item) => item.target === channel);
  if (channelMessages.length === 0) return undefined;

  let latestUserIndex = -1;
  for (let i = channelMessages.length - 1; i >= 0; i--) {
    if (channelMessages[i].sender_role === "you") {
      latestUserIndex = i;
      break;
    }
  }
  if (latestUserIndex < 0) return undefined;
  const sent = channelMessages[latestUserIndex];
  const agent = resolveAddressedRole(sent, roles);
  if (agent === undefined) return undefined;

  const readSeq = agent.channel_read_seq;
  const readByAgent = readSeq !== undefined && readSeq >= sent.seq;

  // Count consecutive unanswered user messages addressed to this same agent
  // (and still unread when sent is unread) directly preceding sent.
  let queuedCount = 1;
  for (let i = latestUserIndex - 1; i >= 0; i--) {
    const prev = channelMessages[i];
    if (prev.sender_role === "service") continue;
    if (prev.sender_role === "you") {
      const sameTarget = resolveAddressedRole(prev, roles)?.handle === agent.handle;
      const stillUnread = readByAgent || readSeq === undefined || prev.seq > readSeq;
      if (sameTarget && stillUnread) {
        queuedCount++;
      }
      continue;
    }
    break;
  }

  // If the addressed agent already replied after sent.seq, tracking is complete.
  for (let i = latestUserIndex + 1; i < channelMessages.length; i++) {
    const follow = channelMessages[i];
    if (follow.sender_role === "service" || follow.sender_role === "you") continue;
    const sameAgent = follow.sender === agent.handle ||
      (follow.sender_role === agent.role && agent.service_key === undefined);
    if (sameAgent && (follow.reply_to === sent.seq || messageAddressesYou(follow))) {
      return undefined;
    }
  }
  const currentWork = agent.progress?.headline ?? agent.activity;
  const blockedReason = roleAttentionKind(agent, roleAttention);

  if (!readByAgent) {
    if (blockedReason !== undefined) {
      return { phase: "blocked", sent, agent, queuedCount, readByAgent: false, blockedReason };
    }
    switch (agent.state) {
      case "working":
        return { phase: "queued", sent, agent, queuedCount, currentWork, readByAgent: false };
      case "starting":
        return { phase: "waking", sent, agent, queuedCount, readByAgent: false };
      case "ended":
      case "not_started":
        return { phase: "offline", sent, agent, queuedCount, readByAgent: false };
      default:
        return { phase: "delivering", sent, agent, queuedCount, readByAgent: false };
    }
  }

  if (blockedReason !== undefined) {
    return { phase: "blocked", sent, agent, queuedCount, readByAgent: true, blockedReason };
  }
  switch (agent.state) {
    case "working":
      return { phase: "working", sent, agent, queuedCount, currentWork, readByAgent: true };
    default:
      return { phase: "read", sent, agent, queuedCount, readByAgent: true };
  }
}

// QuickPromptSuggestion is a contextual starter chip shown in the quick-message
// popover based on the current stage and live team state.
export interface QuickPromptSuggestion {
  readonly label: string;
  readonly text: string;
}

// contextualQuickPrompts derives 2-3 helpful starting prompts from the active
// stage without fabricating facts or sample-domain names.
export function contextualQuickPrompts(
  stage: "project" | "discover" | "design" | "build" | "validate",
  hasWorkingAgent: boolean,
): readonly QuickPromptSuggestion[] {
  switch (stage) {
    case "discover":
      return [
        { label: "Clarify scope", text: "Here is an extra constraint to keep in mind: " },
        { label: "What are you checking?", text: "Quick status check — what are you investigating right now?" },
      ];
    case "design":
      return [
        { label: "Adjust a flow", text: "Can we adjust how this flow handles edge cases: " },
        { label: "Explain a tradeoff", text: "Why did you choose this architecture boundary over the alternative?" },
        ...(hasWorkingAgent ? [{ label: "Add a requirement", text: "Before you finish this draft, please also include: " }] : []),
      ];
    case "build":
      return [
        { label: "Status check", text: "Where are you in the implementation right now, and is anything blocking checks?" },
        { label: "Implementation note", text: "Quick note for this slice: " },
      ];
    case "validate":
      return [
        { label: "Explain test result", text: "Can you walk me through what caused this verification result?" },
        { label: "Add a test case", text: "Please make sure we also cover this scenario: " },
      ];
    default:
      return [
        { label: "Ask Architect", text: "Quick question about the project: " },
        { label: "Plan next change", text: "Before I submit a request, how would this fit the current design? " },
      ];
  }
}

// replyRecipientForMessage returns the composer recipient that routes a reply
// back to message's sender, or undefined when no live target can receive it.
// Project channel posts thread via { to: "team" } + reply_to; inbox DMs require
// an exact addressable sender.
export function replyRecipientForMessage(
  message: Pick<TeamMessage, "target" | "sender_role" | "sender">,
  roles: readonly TeamRoleState[],
): ChannelRecipientTarget | undefined {
  if (!message.target.startsWith("@")) return { to: "team" };
  switch (message.sender_role) {
    case "guide":
      return { to: "guide" };
    case "skeptic":
      return { to: "skeptic" };
    case "test_writer":
      return roles.some((item) => item.role === "test_writer" && item.handle === message.sender)
        ? { to: "test_writer" }
        : undefined;
    case "builder": {
      const builders = roles.filter((item) => item.role === "builder");
      const sender = builders.find((item) => item.handle === message.sender);
      if (sender === undefined) return undefined;
      if (builders.length > 1 && (sender.service_key === undefined || sender.service_key === "")) {
        return undefined;
      }
      return { to: "builder", serviceKey: sender.service_key };
    }
    default:
      return undefined;
  }
}
