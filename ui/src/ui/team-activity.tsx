// Shared role badges and formatted excerpts for Project channel and Needs you.
import React from "react";
import { splitProseMentions } from "../domain/conversation";
import { SENDER_INITIALS } from "../domain/roles";
import type { TeamMessage, TeamMessageMention } from "../types";

// RoleAvatar renders the circular colored initial badge for one team role or sender.
export function RoleAvatar({ role, initial }: {
  role: TeamMessage["sender_role"];
  initial?: string;
}) {
  const badge = initial ?? (role === "peer" ? "@" : SENDER_INITIALS[role]);
  return (
    <span className="role-avatar" data-role={role}
      data-initial={badge} aria-hidden="true" />
  );
}

// renderInlineFormattedText renders inline **bold**, `code`, and [link](url)
// tokens without raw Markdown asterisks inside compact two-line activity summaries.
function renderInlineFormattedText(text: string, keyPrefix: string): React.ReactNode {
  const nodes: React.ReactNode[] = [];
  const pattern = /(`[^`\n]+`|\*\*[^*\n]+\*\*|\[([^\]]+)\]\((https?:\/\/[^\s)]+)\))/g;
  let cursor = 0;
  let match: RegExpExecArray | null;
  while ((match = pattern.exec(text)) !== null) {
    if (match.index > cursor) {
      nodes.push(text.slice(cursor, match.index));
    }
    const token = match[0];
    if (token.startsWith("`") && token.endsWith("`")) {
      nodes.push(<code key={`${keyPrefix}-c-${match.index}`}>{token.slice(1, -1)}</code>);
    } else if (token.startsWith("**") && token.endsWith("**")) {
      nodes.push(<strong key={`${keyPrefix}-b-${match.index}`}>{token.slice(2, -2)}</strong>);
    } else if (match[2] !== undefined) {
      nodes.push(match[2]);
    } else {
      nodes.push(token);
    }
    cursor = match.index + token.length;
  }
  if (cursor < text.length) {
    nodes.push(text.slice(cursor));
  }
  return nodes.length === 1 ? nodes[0] : nodes;
}

// renderProseWithMentions highlights server-resolved @Role mentions and formats
// inline Markdown tokens inside compact channel activity rows.
export function renderProseWithMentions(
  prose: string,
  mentions: readonly TeamMessageMention[],
  serviceTitles?: ReadonlyMap<string, string>,
  singleServiceKey?: string,
): React.ReactNode {
  const collapsed = prose.replace(/\s*\n+\s*/g, " ").trim();
  const segments = splitProseMentions(collapsed, mentions, serviceTitles, singleServiceKey);
  if (segments.length === 0) return "";
  return segments.map((segment, index) =>
    segment.mention
      ? <span key={index} className="mention-tag">{segment.text}</span>
      : <React.Fragment key={index}>{renderInlineFormattedText(segment.text, String(index))}</React.Fragment>);
}
