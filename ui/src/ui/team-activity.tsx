// Shared team avatars, @You callouts, and newest-first expandable live channel
// cards keep agent identity, terminal links, @mention formatting, and working
// heartbeats consistent across every stage.
import React, { useState } from "react";
import {
  channelMessageContent,
  messageAddressesYou,
  replyRecipientForMessage,
  rewriteTeamMentions,
  splitProseMentions,
} from "../domain/conversation";
import {
  ROLE_TITLES, SENDER_INITIALS, formatMessageSender, formatRelativeTime, messageSenderInitial,
} from "../domain/roles";
import type { TeamMessage, TeamMessageMention, TeamRoleState } from "../types";
import { Icon } from "./icon";
import { renderMessageMarkdown } from "./message-markdown";
import { Button, LinkButton } from "./primitives";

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

export interface AgentMessageCalloutProps {
  message: TeamMessage;
  roles: readonly TeamRoleState[];
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onReply: (message: TeamMessage) => void;
  onOpenChannel?: () => void;
  onDismiss: (messageID: string) => void;
  onOpenTerminal?: (role: TeamRoleState) => void;
}

// AgentMessageCallout surfaces an unanswered @You agent message at the top of
// the stage so the user never misses a question or status note from an agent.
export function AgentMessageCallout({
  message,
  roles,
  serviceTitles,
  singleServiceKey,
  onReply,
  onOpenChannel,
  onDismiss,
  onOpenTerminal,
}: AgentMessageCalloutProps) {
  const sender = message.sender_role === "peer"
    ? undefined
    : roles.find((role) => role.handle === message.sender);
  const name = formatMessageSender(message);
  const canReply = replyRecipientForMessage(message, roles) !== undefined;
  const content = channelMessageContent(message.text);
  const prose = rewriteTeamMentions(content.prose, message.mentions, serviceTitles, singleServiceKey);
  const when = formatRelativeTime(message.sent_at_ms);
  const asksQuestion = prose.includes("?");

  return (
    <aside className="agent-you-callout" role="region" aria-label={`Message from ${name}`}>
      <div className="agent-you-head">
        <RoleAvatar role={message.sender_role} initial={messageSenderInitial(message)} />
        <div className="agent-you-title">
          {sender?.has_terminal && onOpenTerminal !== undefined ? (
            <LinkButton variant="quiet" onClick={() => onOpenTerminal(sender)}>
              {name}
            </LinkButton>
          ) : (
            <strong>{name}</strong>
          )}
          <span>{asksQuestion ? "asked you a question" : "messaged you"}</span>
          {when === "" ? null : <time className="agent-you-when">{when}</time>}
        </div>
        <div className="agent-you-actions">
          {canReply ? (
            <Button variant="primary" onClick={() => onReply(message)}>
              Reply
            </Button>
          ) : (
            <Button variant="secondary" onClick={() => onOpenChannel !== undefined ? onOpenChannel() : onReply(message)}>
              Open Project channel
            </Button>
          )}
          <Button variant="ghost" onClick={() => onDismiss(message.id)} aria-label="Dismiss message notice">
            Dismiss
          </Button>
        </div>
      </div>
      <div className="agent-you-body">
        {prose === "" ? <p>Attached a file in Project channel.</p> : renderMessageMarkdown(prose)}
      </div>
    </aside>
  );
}

interface LiveTeamCardProps {
  label: string;
  messages: readonly TeamMessage[];
  roles: readonly TeamRoleState[];
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  heartbeat?: React.ReactNode;
  heartbeatActive?: boolean;
  actionLabel?: string;
  terminalAction?: { label: string; role: TeamRoleState };
  visibleTerminalHandle?: string;
  channelOpen?: boolean;
  onOpenChannel?: React.MouseEventHandler<HTMLButtonElement>;
  onToggleTerminal?: (role: TeamRoleState, trigger: HTMLButtonElement) => void;
  onReplyMessage?: (message: TeamMessage) => void;
}

// LiveTeamCard shows the latest non-service team messages ordered newest-first
// (most recent at top) with click-to-expand full Markdown and a live heartbeat footer.
export function LiveTeamCard({
  label,
  messages,
  roles,
  serviceTitles,
  singleServiceKey,
  heartbeat,
  heartbeatActive = false,
  actionLabel,
  terminalAction,
  visibleTerminalHandle,
  channelOpen,
  onOpenChannel,
  onToggleTerminal,
  onReplyMessage,
}: LiveTeamCardProps) {
  const [expandedIDs, setExpandedIDs] = useState<ReadonlySet<string>>(() => new Set());
  // Newest-first ordering so the latest agent update is always right at the top.
  const visible = messages
    .filter((item) => item.sender_role !== "service")
    .reverse()
    .filter((item, index) => index < 5 || expandedIDs.has(item.id));
  if (visible.length === 0 && heartbeat === undefined) return null;
  const agents = new Map(roles.map((role) => [role.handle, role]));

  function toggleExpanded(id: string) {
    setExpandedIDs((current) => {
      const next = new Set(current);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }

  return (
    <section className="live-team-card" aria-label={label}>
      {visible.length === 0 ? null : (
        <ul className="live-team-list">
          {visible.map((message, index) => {
            const sender = message.sender_role === "peer" ? undefined : agents.get(message.sender);
            const name = formatMessageSender(message);
            const content = channelMessageContent(message.text);
            const fullProse = rewriteTeamMentions(content.prose, message.mentions, serviceTitles, singleServiceKey);
            const when = formatRelativeTime(message.sent_at_ms);
            const older = visible.length > 3 && index >= 3;
            const mentionsYou = messageAddressesYou(message);
            const expandable = content.prose.includes("\n") || content.prose.length > 105 || content.files.length > 0;
            const isExpanded = expandedIDs.has(message.id);

            return (
              <li
                key={message.id}
                className="live-team-line"
                data-old={older && !isExpanded && !mentionsYou || undefined}
                data-mentions-you={mentionsYou || undefined}
                data-expanded={isExpanded || undefined}
              >
                <RoleAvatar role={message.sender_role} initial={messageSenderInitial(message)} />
                <div className="live-team-main">
                  {isExpanded ? (
                    <div className="live-team-expanded">
                      <div className="live-team-expanded-head">
                        {sender?.has_terminal && onToggleTerminal !== undefined ? (
                          <LinkButton variant="quiet" aria-label={`${name} terminal`}
                            aria-expanded={visibleTerminalHandle === sender.handle} aria-controls="highbay-agents"
                            onClick={(event) => onToggleTerminal(sender, event.currentTarget)}>{name}</LinkButton>
                        ) : <strong>{name}</strong>}
                        {onReplyMessage === undefined ? null : replyRecipientForMessage(message, roles) !== undefined ? (
                          <Button variant="ghost" onClick={() => onReplyMessage(message)}>
                            Reply
                          </Button>
                        ) : onOpenChannel === undefined ? null : (
                          <Button variant="ghost" onClick={onOpenChannel}>
                            Open Project channel
                          </Button>
                        )}
                      </div>
                      <div className="live-team-markdown">
                        {fullProse !== "" ? renderMessageMarkdown(fullProse) : <p>Attachment</p>}
                      </div>
                    </div>
                  ) : (
                    <p
                      className="live-team-said"
                      onClick={expandable ? () => toggleExpanded(message.id) : undefined}
                      data-expandable={expandable || undefined}
                    >
                      {sender?.has_terminal && onToggleTerminal !== undefined ? (
                        <LinkButton
                          variant="quiet"
                          aria-label={`${name} terminal`}
                          aria-expanded={visibleTerminalHandle === sender.handle}
                          aria-controls="highbay-agents"
                          onClick={(event) => {
                            event.stopPropagation();
                            onToggleTerminal(sender, event.currentTarget);
                          }}
                        >
                          {name}
                        </LinkButton>
                      ) : <strong>{name}</strong>}
                      <span aria-hidden="true"> · </span>
                      <span>
                        {content.prose !== ""
                          ? renderProseWithMentions(content.prose, message.mentions, serviceTitles, singleServiceKey)
                          : "Attachment"}
                      </span>
                    </p>
                  )}
                </div>
                <div className="live-team-end">
                  {when === "" ? null : <span className="live-team-when">{when}</span>}
                  {expandable ? (
                    <button
                      type="button"
                      className="live-team-toggle"
                      aria-expanded={isExpanded}
                      aria-label={isExpanded ? `Collapse message from ${name}` : `Expand message from ${name}`}
                      onClick={() => toggleExpanded(message.id)}
                    >
                      <Icon name="caret" />
                    </button>
                  ) : null}
                </div>
              </li>
            );
          })}
        </ul>
      )}
      {heartbeat === undefined && onOpenChannel === undefined && terminalAction === undefined ? null : (
        <div className="live-team-foot" data-foot-only={visible.length === 0 || undefined}>
          {heartbeatActive ? <span className="live-team-pip" aria-hidden="true" /> : null}
          {heartbeat === undefined ? null : <div className="live-team-status">{heartbeat}</div>}
          {terminalAction === undefined && (onOpenChannel === undefined || actionLabel === undefined) ? null : (
            <div className="workspace-channel-note">
              {terminalAction === undefined || onToggleTerminal === undefined ? null : (
                <LinkButton variant="text" aria-expanded={visibleTerminalHandle === terminalAction.role.handle}
                  aria-controls="highbay-agents"
                  onClick={(event) => onToggleTerminal(terminalAction.role, event.currentTarget)}>
                  {terminalAction.label}
                </LinkButton>
              )}
              {onOpenChannel === undefined || actionLabel === undefined ? null : (
                <LinkButton variant="text" aria-expanded={channelOpen}
                  aria-controls={channelOpen === undefined ? undefined : "highbay-agents"}
                  onClick={onOpenChannel}>{actionLabel}</LinkButton>
              )}
            </div>
          )}
        </div>
      )}
    </section>
  );
}

// summarizeWorkingRoles formats a concise plain-English summary of currently active roles.
export function summarizeWorkingRoles(
  roles: readonly TeamRoleState[],
  serviceTitles?: ReadonlyMap<string, string>,
  singleServiceKey?: string,
): string | undefined {
  const active = roles.filter((role) => role.state === "working" || role.state === "starting");
  if (active.length === 0) return undefined;
  const builders = active.filter((role) => role.role === "builder");
  const others = active.filter((role) => role.role !== "builder");
  const parts: string[] = [];
  if (builders.length > 0) {
    const names = builders.flatMap((builder) => {
      if (builder.service_key === undefined || builder.service_key === "" || builder.service_key === singleServiceKey) {
        return [];
      }
      return [serviceTitles?.get(builder.service_key) ?? builder.service_key];
    });
    if (builders.length === 1 && names.length === 0) parts.push("Builder");
    else if (names.length > 0) parts.push(`${builders.length === 1 ? "Builder" : "Builders"} (${names.join(", ")})`);
    else parts.push("Builders");
  }
  for (const role of others) {
    const label = ROLE_TITLES[role.role];
    if (!parts.includes(label)) parts.push(label);
  }
  const list = new Intl.ListFormat("en").format(parts);
  const plural = active.length > 1 || parts[0]?.startsWith("Builders") === true;
  return `${list} ${plural ? "are" : "is"} working`;
}
