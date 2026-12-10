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
  stripLeadingYouMention,
} from "../domain/conversation";
import {
  ROLE_TITLES, SENDER_INITIALS, canRestartErroredRole, formatMessageSender, formatRelativeTime, formatSenderName,
  isAttachedRoleSession, messageSenderInitial, roleHasLiveWork, type RoleAttentionMap,
} from "../domain/roles";
import type { TeamMessage, TeamMessageMention, TeamRoleState } from "../types";
import { Icon } from "./icon";
import { renderMessageMarkdown } from "./message-markdown";
import { Button, LinkButton, Textarea } from "./primitives";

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

export interface StageAttentionBannerProps {
  roles: readonly TeamRoleState[];
  // roleAttention indexes GetWorkspace.Waiting's per-handle decisions so the
  // stage banner never re-derives attention rules on the client.
  roleAttention: RoleAttentionMap;
  // suppressedHandles names roles whose recovery or terminal-input banner is
  // already rendered in-place inside the active stage body (for example
  // BuildDetailBlockers), preventing duplicate banners and stage-list jumps.
  suppressedHandles?: ReadonlySet<string>;
  offline?: boolean;
  disabled?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  restartingHandle?: string | null;
  restartErrorHandle?: string | null;
  restartErrorMessage?: string | null;
  onOpenTerminal: (role: TeamRoleState) => void;
  onFocusAgent?: (role: TeamRoleState) => void;
  onRestartRole?: (role: TeamRoleState) => void;
}

// StageAttentionBanner is the single stage recovery owner for roles flagged by
// GetWorkspace.Waiting (terminal prompts, silent owed work, and owed errors).
export function StageAttentionBanner({
  roles,
  roleAttention,
  suppressedHandles,
  offline = false,
  disabled = false,
  serviceTitles,
  singleServiceKey,
  restartingHandle = null,
  restartErrorHandle = null,
  restartErrorMessage = null,
  onOpenTerminal,
  onFocusAgent,
  onRestartRole,
}: StageAttentionBannerProps) {
  if (offline) return null;
  const blocked = roles.filter((role) =>
    !suppressedHandles?.has(role.handle) && roleAttention.has(role.handle));
  if (blocked.length === 0) return null;

  return (
    <aside className="stage-attention-stack" role="region" aria-label="Agents waiting for you">
      {blocked.map((role) => {
        const name = formatSenderName(role.role, role.service_key, serviceTitles, singleServiceKey);
        const kind = roleAttention.get(role.handle);
        const isError = kind === "error";
        const attached = isAttachedRoleSession(role);
        const canRestart = canRestartErroredRole(role) && onRestartRole !== undefined;
        const restarting = restartingHandle === role.handle;
        const restartError = restartErrorHandle === role.handle ? restartErrorMessage : null;
        const activity = role.activity?.trim();
        const detail = isError
          ? (activity !== undefined && activity !== ""
              ? activity
              : attached
                ? "Restart it in your attached session."
                : null)
          : (activity !== undefined && activity !== ""
              ? activity
              : kind === "permission"
                ? "Waiting for permission in its terminal."
                : kind === "auth"
                  ? "Sign-in needed in its terminal."
                  : kind === "question"
                    ? "Waiting for an answer in its terminal."
                    : kind === "silent"
                      ? "Not responding in its terminal."
                      : "Paused waiting for your input in its terminal.");
        return (
          <div key={role.handle} className="stage-attention-banner" role="status">
            <RoleAvatar role={role.role} />
            <div className="stage-attention-copy">
              <strong>
                {isError
                  ? `${name} stopped with an error`
                  : kind === "silent"
                    ? `${name} is not responding`
                    : `${name} needs your input`}
              </strong>
              {detail === null ? null : <p>{detail}</p>}
              {restartError === null || restartError === undefined ? null : (
                <p className="workspace-error" role="alert">{restartError}</p>
              )}
            </div>
            <div className="stage-attention-actions">
              {isError ? (
                canRestart ? (
                  <>
                    <Button
                      variant="primary"
                      disabled={disabled || restartingHandle !== null}
                      onClick={() => onRestartRole(role)}
                    >
                      {restarting ? `Restarting ${name}…` : `Restart ${name}`}
                    </Button>
                    {onFocusAgent === undefined ? null : (
                      <Button variant="secondary" onClick={() => onFocusAgent(role)}>
                        Open channel
                      </Button>
                    )}
                  </>
                ) : onFocusAgent !== undefined ? (
                  <Button variant="primary" onClick={() => onFocusAgent(role)}>
                    Open Project channel
                  </Button>
                ) : role.has_terminal ? (
                  <Button variant="primary" onClick={() => onOpenTerminal(role)}>
                    {`Open ${name} terminal`}
                  </Button>
                ) : null
              ) : role.has_terminal ? (
                <Button variant="primary" onClick={() => onOpenTerminal(role)}>
                  {`Open ${name} terminal`}
                </Button>
              ) : onFocusAgent !== undefined ? (
                <Button variant="primary" onClick={() => onFocusAgent(role)}>
                  View in channel
                </Button>
              ) : null}
            </div>
          </div>
        );
      })}
    </aside>
  );
}

export interface AgentMessageCalloutProps {
  message: TeamMessage;
  quotedParent?: TeamMessage;
  roles: readonly TeamRoleState[];
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  sendingReply?: boolean;
  replyError?: string | null;
  onQuickReply?: (message: TeamMessage, text: string) => Promise<boolean>;
  onClearReplyError?: () => void;
  onReply: (message: TeamMessage) => void;
  onOpenChannel?: () => void;
  onDismiss: (messageID: string) => void;
  onFocusAgent?: (role: TeamRoleState, messageID?: string) => void;
  onOpenTerminal?: (role: TeamRoleState) => void;
}

// AgentMessageCallout surfaces an unanswered @You or direct-reply agent
// message at the top of the stage with the quoted user message and an inline
// quick-reply field so the person can answer without leaving their screen.
export function AgentMessageCallout({
  message,
  quotedParent,
  roles,
  serviceTitles,
  singleServiceKey,
  sendingReply = false,
  replyError = null,
  onQuickReply,
  onClearReplyError,
  onReply,
  onOpenChannel,
  onDismiss,
  onFocusAgent,
  onOpenTerminal,
}: AgentMessageCalloutProps) {
  const [replyDraft, setReplyDraft] = useState("");
  const sender = message.sender_role === "peer"
    ? undefined
    : roles.find((role) => role.handle === message.sender);
  const name = formatMessageSender(message);
  const canReply = replyRecipientForMessage(message, roles) !== undefined;
  const content = channelMessageContent(message.text);
  const prose = stripLeadingYouMention(
    rewriteTeamMentions(content.prose, message.mentions, serviceTitles, singleServiceKey),
  );
  const parentProse = quotedParent === undefined
    ? ""
    : rewriteTeamMentions(
        channelMessageContent(quotedParent.text).prose,
        quotedParent.mentions,
        serviceTitles,
        singleServiceKey,
      ).replace(/\s*\n+\s*/g, " ").trim();
  const when = formatRelativeTime(message.sent_at_ms);
  const asksQuestion = prose.includes("?");
  const isDirectReply = quotedParent !== undefined;
  const hasInlineReply = canReply && onQuickReply !== undefined;
  const showHeaderReply = canReply && !hasInlineReply;
  const showOpenChannel = !canReply;
  const showAcknowledge = !asksQuestion || !canReply;
  const showHeaderActions = showOpenChannel || showHeaderReply || showAcknowledge;
  const canSendInline = hasInlineReply && !sendingReply && replyDraft.trim() !== "";

  async function submitInlineReply() {
    if (!canSendInline || onQuickReply === undefined) return;
    const ok = await onQuickReply(message, replyDraft.trim());
    if (ok) setReplyDraft("");
  }

  return (
    <aside className="agent-you-callout" role="region" aria-label={`Message from ${name}`}>
      <div className="agent-you-head">
        <RoleAvatar role={message.sender_role} initial={messageSenderInitial(message)} />
        <div className="agent-you-title">
          {sender !== undefined && onFocusAgent !== undefined ? (
            <LinkButton variant="quiet" onClick={() => onFocusAgent(sender, message.id)}>
              {name}
            </LinkButton>
          ) : sender?.has_terminal && onOpenTerminal !== undefined ? (
            <LinkButton variant="quiet" onClick={() => onOpenTerminal(sender)}>
              {name}
            </LinkButton>
          ) : (
            <strong>{name}</strong>
          )}
          <span>{isDirectReply ? "replied to your message" : asksQuestion ? "asked you a question" : "messaged you"}</span>
          {when === "" ? null : <time className="agent-you-when">{when}</time>}
        </div>
        {showHeaderActions ? (
          <div className="agent-you-actions">
            {showOpenChannel ? (
              <Button
                variant="secondary"
                onClick={() => {
                  if (sender !== undefined && onFocusAgent !== undefined) onFocusAgent(sender, message.id);
                  else if (onOpenChannel !== undefined) onOpenChannel();
                  else onReply(message);
                }}
              >
                Open Project channel
              </Button>
            ) : showHeaderReply ? (
              <Button variant="primary" onClick={() => onReply(message)}>
                Reply
              </Button>
            ) : null}
            {showAcknowledge ? (
              <Button variant="ghost" disabled={sendingReply || replyDraft.trim() !== ""} onClick={() => onDismiss(message.id)} aria-label="Acknowledge message">
                Got it
              </Button>
            ) : null}
          </div>
        ) : null}
      </div>
      {parentProse === "" ? null : (
        <p className="agent-you-quote">
          <span>Your message:</span> {parentProse}
        </p>
      )}
      <div className="agent-you-body">
        {prose === "" ? <p>Attached a file in Project channel.</p> : renderMessageMarkdown(prose)}
      </div>
      {canReply && onQuickReply !== undefined ? (
        <form
          className="agent-you-reply"
          onSubmit={(event) => {
            event.preventDefault();
            void submitInlineReply();
          }}
        >
          <Textarea
            aria-label={`Reply to ${name}`}
            rows={1}
            value={replyDraft}
            readOnly={sendingReply}
            placeholder={`Reply to ${name}…`}
            onChange={(event) => {
              setReplyDraft(event.currentTarget.value);
              if (replyError !== null && replyError !== undefined) onClearReplyError?.();
            }}
            onKeyDown={(event) => {
              if (event.nativeEvent.isComposing) return;
              if (event.key === "Enter" && !event.shiftKey && canSendInline) {
                event.preventDefault();
                void submitInlineReply();
              }
            }}
          />
          <Button variant="secondary" type="submit" disabled={!canSendInline}>
            {sendingReply ? "Sending…" : "Send"}
          </Button>
        </form>
      ) : null}
      {replyError === null || replyError === undefined ? null : (
        <p className="workspace-error" role="alert">{replyError}</p>
      )}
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
  heartbeatPulse?: boolean;
  actionLabel?: string;
  visibleTerminalHandle?: string;
  channelOpen?: boolean;
  onOpenChannel?: React.MouseEventHandler<HTMLButtonElement>;
  onFocusAgent?: (role: TeamRoleState, messageID?: string) => void;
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
  heartbeatPulse = false,
  actionLabel,
  visibleTerminalHandle,
  channelOpen,
  onOpenChannel,
  onFocusAgent,
  onToggleTerminal,
  onReplyMessage,
}: LiveTeamCardProps) {
  const [expandedIDs, setExpandedIDs] = useState<ReadonlySet<string>>(() => new Set());
  // Newest-first ordering so the latest agent update is always right at the top.
  const visible = messages
    .filter((item) => item.sender_role !== "service")
    .reverse()
    .filter((item, index) => index < 5 || expandedIDs.has(item.id));
  const hasToggleAction = channelOpen !== undefined && onOpenChannel !== undefined && actionLabel !== undefined;
  if (visible.length === 0 && heartbeat === undefined && !hasToggleAction) return null;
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
                        {sender !== undefined && onFocusAgent !== undefined ? (
                          <LinkButton variant="quiet" aria-label={`View ${name} in Project channel`}
                            onClick={() => onFocusAgent(sender, message.id)}>{name}</LinkButton>
                        ) : sender?.has_terminal && onToggleTerminal !== undefined ? (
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
                      {sender !== undefined && onFocusAgent !== undefined ? (
                        <LinkButton
                          variant="quiet"
                          aria-label={`View ${name} in Project channel`}
                          onClick={(event) => {
                            event.stopPropagation();
                            onFocusAgent(sender, message.id);
                          }}
                        >
                          {name}
                        </LinkButton>
                      ) : sender?.has_terminal && onToggleTerminal !== undefined ? (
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
      {heartbeat === undefined && (onOpenChannel === undefined || actionLabel === undefined) ? null : (
        <div className="live-team-foot" data-foot-only={visible.length === 0 || undefined}>
          {heartbeat === undefined && !heartbeatActive ? null : (
            <div className="live-team-status">
              {heartbeatActive ? (
                <span className="live-team-pip" data-pulse={heartbeatPulse || undefined} aria-hidden="true" />
              ) : null}
              {heartbeat}
            </div>
          )}
          {onOpenChannel === undefined || actionLabel === undefined ? null : (
            <div className="workspace-channel-note">
              <LinkButton variant="text" aria-expanded={channelOpen}
                aria-controls={channelOpen === undefined ? undefined : "highbay-agents"}
                onClick={onOpenChannel}>{actionLabel}</LinkButton>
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
  const active = roles.filter(roleHasLiveWork);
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
