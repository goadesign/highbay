// Channel display keeps attachment metadata visible without showing saved paths,
// formats server-resolved role mentions into plain product role labels, and
// identifies unanswered @You messages from agents.

import type { TeamMessage, TeamMessageMention, TeamRoleState } from "../types";
import { formatSenderName } from "./roles";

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

// messageAddressesYou reports whether an agent message directly mentions or messages the user.
export function messageAddressesYou(message: TeamMessage): boolean {
  if (message.sender_role === "you" || message.sender_role === "service") return false;
  if (message.target.startsWith("@")) return true;
  if (message.mentions.some((mention) => mention.role === "you")) return true;
  return /(?:^|[^a-zA-Z0-9_-])@you\b/i.test(message.text);
}

// latestUnansweredMessageForYou returns the most recent agent message to @You
// that has not yet been followed by a user reply or dismissed.
export function latestUnansweredMessageForYou(
  messages: readonly TeamMessage[],
  dismissedID: string | null,
): TeamMessage | undefined {
  for (let index = messages.length - 1; index >= 0; index--) {
    const item = messages[index];
    if (item.sender_role === "you") return undefined;
    if (messageAddressesYou(item)) {
      return item.id === dismissedID ? undefined : item;
    }
  }
  return undefined;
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
