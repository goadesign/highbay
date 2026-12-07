// Shared team avatars and live channel cards keep agent identity, terminal links,
// @mention formatting, and working heartbeats consistent across every stage.
import React from "react";
import { channelMessageContent, splitProseMentions } from "../domain/conversation";
import { ROLE_TITLES, SENDER_INITIALS, formatRelativeTime, formatSenderName } from "../domain/roles";
import type { TeamMessage, TeamMessageMention, TeamRoleState } from "../types";
import { LinkButton } from "./primitives";

// RoleAvatar renders the circular colored initial badge for one team role or sender.
export function RoleAvatar({ role, initial }: {
  role: TeamMessage["sender_role"];
  initial?: string;
}) {
  return (
    <span className="role-avatar" data-role={role}
      data-initial={initial ?? SENDER_INITIALS[role]} aria-hidden="true" />
  );
}

// renderProseWithMentions highlights server-resolved @Role mentions inside plain channel prose.
export function renderProseWithMentions(
  prose: string,
  mentions: readonly TeamMessageMention[],
  serviceTitles?: ReadonlyMap<string, string>,
  singleServiceKey?: string,
): React.ReactNode {
  const segments = splitProseMentions(prose, mentions, serviceTitles, singleServiceKey);
  if (segments.length === 0) return "";
  if (segments.length === 1 && !segments[0].mention) return segments[0].text;
  return segments.map((segment, index) =>
    segment.mention ? <span key={index} className="mention-tag">{segment.text}</span> : segment.text);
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
  onOpenChannel?: () => void;
  onOpenTerminal?: (role: TeamRoleState) => void;
}

// LiveTeamCard shows the latest non-service team messages and a live working heartbeat footer.
export function LiveTeamCard({
  label, messages, roles, serviceTitles, singleServiceKey, heartbeat, heartbeatActive = false,
  actionLabel, onOpenChannel, onOpenTerminal,
}: LiveTeamCardProps) {
  const visible = messages.filter((item) => item.sender_role !== "service").slice(-4);
  if (visible.length === 0 && heartbeat === undefined) return null;
  const agents = new Map(roles.map((role) => [role.handle, role]));
  return (
    <section className="live-team-card" aria-label={label}>
      {visible.length === 0 ? null : (
        <ul className="live-team-list">
          {visible.map((message, index) => {
            const sender = agents.get(message.sender);
            const name = formatSenderName(message.sender_role, sender?.service_key, serviceTitles, singleServiceKey);
            const content = channelMessageContent(message.text);
            const when = formatRelativeTime(message.sent_at_ms);
            const older = visible.length > 2 && index < visible.length - 2;
            return (
              <li key={message.id} className="live-team-line" data-old={older || undefined}>
                <RoleAvatar role={message.sender_role} />
                <p className="live-team-said">
                  {sender?.has_terminal && onOpenTerminal !== undefined ? (
                    <LinkButton variant="quiet" aria-label={`Open ${name} terminal`}
                      onClick={() => onOpenTerminal(sender)}>{name}</LinkButton>
                  ) : <strong>{name}</strong>}
                  <span aria-hidden="true"> · </span>
                  <span>{content.prose !== ""
                    ? renderProseWithMentions(content.prose, message.mentions, serviceTitles, singleServiceKey)
                    : "Attachment"}</span>
                </p>
                {when === "" ? null : <span className="live-team-when">{when}</span>}
              </li>
            );
          })}
        </ul>
      )}
      {heartbeat === undefined && onOpenChannel === undefined ? null : (
        <div className="live-team-foot" data-foot-only={visible.length === 0 || undefined}>
          {heartbeatActive ? <span className="live-team-pip" aria-hidden="true" /> : null}
          {heartbeat === undefined ? null : <div className="live-team-status">{heartbeat}</div>}
          {onOpenChannel === undefined || actionLabel === undefined ? null : (
            <div className="workspace-channel-note">
              <LinkButton variant="text" onClick={onOpenChannel}>{actionLabel}</LinkButton>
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
