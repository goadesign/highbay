// Anchored Needs you tray (Radix Popover) and 7 s auto-tucking Arrival Toast.
// Both consume GetWorkspace.Waiting directly without duplicating server rules
// or pushing down the active screen (CLS = 0, DeltaX = 0).
import React, { useEffect, useRef, useState } from "react";
import { Popover as Primitive } from "radix-ui";
import {
  channelMessageContent, rewriteTeamMentions, stripLeadingYouMention,
  teamMessageRefID, teamMessageRefKey, teamMessageRefMatches,
} from "../domain/conversation";
import type { WorkspaceAddress } from "../domain/journey";
import { canRestartErroredRole, formatRelativeTime, formatSenderName } from "../domain/roles";
import type {
  TeamMessage, TeamMessageRef, TeamRoleState, WorkspaceAgentRequest, WorkspaceAttention, WorkspaceOverview,
} from "../types";
import { useDialogPortalContainer } from "./dialog";
import { Icon } from "./icon";
import { renderMessageMarkdown } from "./message-markdown";
import { usePresence } from "./motion";
import { Badge, Button, LinkButton } from "./primitives";
import { renderProseWithMentions, RoleAvatar } from "./team-activity";
import { WorkspaceLink } from "./workspace-bar";

const ARRIVAL_TOAST_DURATION_MS = 7000;

const agentRequestLabels: Readonly<Record<WorkspaceAgentRequest["kind"], string>> = {
  auth: "Sign-in",
  permission: "Permission",
  question: "Question",
  silent: "Not responding",
  unknown: "Input needed",
  error: "Recovery",
  message: "Message",
};

export interface NeedsYouTrayProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  waiting: WorkspaceOverview["waiting"];
  unreadable: WorkspaceOverview["unreadable"];
  roles: readonly TeamRoleState[];
  messages: readonly TeamMessage[];
  channelHistoryIncomplete?: boolean;
  statusUnknown: boolean;
  disconnected: boolean;
  disabled?: boolean;
  showChannelLink?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  dismissingMessageKeys?: ReadonlySet<string>;
  dismissMessageError?: string | null;
  restartingHandle?: string | null;
  restartErrorHandle?: string | null;
  restartErrorMessage?: string | null;
  onNavigate: (address: WorkspaceAddress) => void;
  onOpenAgent: (role: TeamRoleState) => void;
  onFocusAgent: (role: TeamRoleState, messageID?: string) => void;
  onRestartAgent?: (role: TeamRoleState) => void;
  onOpenChannel: (messageID?: string) => void;
  onReplyMessageRequest: (request: WorkspaceAgentRequest) => void;
  onDismissMessage: (ref: TeamMessageRef) => void;
  onRetry: () => void;
}

// NeedsYouTray renders the top-bar Needs you trigger button and its anchored
// Radix Popover tray without leaving the active screen or shifting layout.
export function NeedsYouTray({
  open,
  onOpenChange,
  waiting,
  unreadable,
  roles,
  messages,
  channelHistoryIncomplete = false,
  statusUnknown,
  disconnected,
  disabled = false,
  showChannelLink = true,
  serviceTitles,
  singleServiceKey,
  dismissingMessageKeys,
  dismissMessageError = null,
  restartingHandle = null,
  restartErrorHandle = null,
  restartErrorMessage = null,
  onNavigate,
  onOpenAgent,
  onFocusAgent,
  onRestartAgent,
  onOpenChannel,
  onReplyMessageRequest,
  onDismissMessage,
  onRetry,
}: NeedsYouTrayProps) {
  const portalContainer = useDialogPortalContainer();
  const [expandedKeys, setExpandedKeys] = useState<ReadonlySet<string>>(() => new Set());
  const [bumping, setBumping] = useState(false);
  const prevCountRef = useRef<number | null>(null);
  const suppressCloseFocusRef = useRef(false);
  const trayContentRef = useRef<HTMLDivElement>(null);
  const reviewCount = waiting.length;

  function closeForAction() {
    suppressCloseFocusRef.current = true;
    onOpenChange(false);
  }

  useEffect(() => {
    const previous = prevCountRef.current;
    prevCountRef.current = reviewCount;
    if (previous === null || reviewCount <= previous) return;
    setBumping(true);
    const timer = window.setTimeout(() => setBumping(false), 260);
    return () => window.clearTimeout(timer);
  }, [reviewCount]);

  if (reviewCount === 0 && !statusUnknown && !open) {
    return null;
  }

  function toggleExpanded(key: string) {
    setExpandedKeys((current) => {
      const next = new Set(current);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  }

  const triggerLabel = disconnected && reviewCount > 0
    ? `Needs you, last known count ${reviewCount}`
    : statusUnknown
      ? "Needs you, count unavailable"
      : undefined;

  return (
    <Primitive.Root open={open} onOpenChange={onOpenChange}>
      <Primitive.Trigger asChild>
        <button
          id="highbay-needs-you-toggle"
          className="needs-you-trigger"
          type="button"
          data-open={open || undefined}
          data-attention={reviewCount > 0 && !open || undefined}
          data-bump={bumping || undefined}
          aria-label={triggerLabel}
          aria-expanded={open}
        >
          Needs you
          <span className="workspace-count" data-dimmed={disconnected || statusUnknown || undefined}>
            {statusUnknown && (!disconnected || reviewCount === 0) ? "?" : reviewCount}
          </span>
        </button>
      </Primitive.Trigger>
      <Primitive.Portal container={portalContainer}>
        <Primitive.Content
          ref={trayContentRef}
          id="highbay-needs-you-tray"
          className="needs-you-tray"
          aria-label="Needs you"
          tabIndex={-1}
          align="end"
          sideOffset={8}
          collisionPadding={12}
          onOpenAutoFocus={(event) => {
            suppressCloseFocusRef.current = false;
            event.preventDefault();
            trayContentRef.current?.focus();
          }}
          onCloseAutoFocus={(event) => {
            if (suppressCloseFocusRef.current) {
              suppressCloseFocusRef.current = false;
              event.preventDefault();
            }
          }}
        >
          <div className="needs-you-tray-head">
            <h2>Needs you</h2>
            <button
              type="button"
              className="needs-you-tray-close"
              aria-label="Close Needs you"
              onClick={() => onOpenChange(false)}
            >
              <Icon name="close" />
            </button>
          </div>
          <div className="needs-you-tray-body">
            {dismissMessageError === null ? null : (
              <p className="workspace-error needs-you-tray-error" role="alert">{dismissMessageError}</p>
            )}
            {channelHistoryIncomplete ? (
              <p className="needs-you-tray-note">
                Older Project channel messages are unavailable.{" "}
                <LinkButton variant="text" onClick={() => { closeForAction(); onOpenChannel(); }}>
                  Open Project channel
                </LinkButton>
              </p>
            ) : null}
            {reviewCount === 0 && unreadable.length === 0 ? (
              <div className="needs-you-tray-empty">
                <strong>All caught up</strong>
                <p>
                  {disconnected
                    ? "Reconnect to check for new requests."
                    : "Everything that needed you is handled."}
                </p>
              </div>
            ) : null}
            {reviewCount > 0 ? (
              <ul className="needs-you-tray-list">
                {waiting.map(({ request }) => {
                  if (request.type === "agent") {
                    const req = request.value;
                    const role = roles.find((item) => item.handle === req.handle);
                    const name = formatSenderName(req.role, req.service_key, serviceTitles, singleServiceKey);
                    const ref = req.message;
                    const itemKey = ref !== undefined
                      ? `agent:message:${teamMessageRefKey(ref)}`
                      : `agent:${req.kind}:${req.handle}`;

                    if (req.kind === "message") {
                      const loaded = ref === undefined
                        ? undefined
                        : messages.find((item) => teamMessageRefMatches(item, ref));
                      const rawProse = loaded !== undefined
                        ? stripLeadingYouMention(channelMessageContent(loaded.text).prose)
                        : stripLeadingYouMention(req.summary);
                      const displayProse = rawProse === "" ? "Attached a file in Project channel." : rawProse;
                      const markdownProse = loaded !== undefined
                        ? rewriteTeamMentions(displayProse, loaded.mentions, serviceTitles, singleServiceKey)
                        : displayProse;
                      const expandable = markdownProse.length > 140 || markdownProse.includes("\n");
                      const expanded = expandedKeys.has(itemKey);
                      const when = ref !== undefined ? formatRelativeTime(ref.sent_at_ms) : "";
                      const refKey = ref !== undefined ? teamMessageRefKey(ref) : null;
                      const dismissing = refKey !== null && dismissingMessageKeys?.has(refKey) === true;
                      return (
                        <li key={itemKey} className="needs-you-tray-item" data-kind="message">
                          <div className="needs-you-tray-meta">
                            <RoleAvatar role={req.role} />
                            <strong>{name}</strong>
                            <Badge variant="accent">{agentRequestLabels.message}</Badge>
                            {when === "" ? null : <time className="needs-you-tray-when">{when}</time>}
                          </div>
                          <div className="needs-you-tray-summary" data-expanded={expanded || undefined}>
                            {expanded
                              ? renderMessageMarkdown(markdownProse)
                              : <p>{renderProseWithMentions(displayProse, loaded?.mentions ?? [], serviceTitles, singleServiceKey)}</p>}
                          </div>
                          {expandable ? (
                            <div className="needs-you-tray-expand">
                              <LinkButton variant="quiet" onClick={() => toggleExpanded(itemKey)}>
                                {expanded ? "Show less" : "Show full message"}
                              </LinkButton>
                            </div>
                          ) : null}
                          <div className="needs-you-tray-actions">
                            <Button
                              variant="primary"
                              disabled={disabled || disconnected}
                              onClick={() => {
                                closeForAction();
                                onReplyMessageRequest(req);
                              }}
                            >
                              Reply
                            </Button>
                            {ref === undefined ? null : (
                              <Button
                                variant="ghost"
                                aria-label="Dismiss from Needs you"
                                disabled={disabled || disconnected || dismissing}
                                onClick={() => onDismissMessage(ref)}
                              >
                                {dismissing ? "Dismissing…" : "Dismiss"}
                              </Button>
                            )}
                          </div>
                        </li>
                      );
                    }

                    if (req.kind === "error") {
                      const canRestart = role !== undefined && canRestartErroredRole(role) && onRestartAgent !== undefined;
                      const restarting = role !== undefined && restartingHandle === role.handle;
                      const restartError = role !== undefined && restartErrorHandle === role.handle ? restartErrorMessage : null;
                      const detail = role?.activity !== undefined && role.activity !== ""
                        ? role.activity
                        : stripLeadingYouMention(req.summary);
                      return (
                        <li key={itemKey} className="needs-you-tray-item" data-kind="error">
                          <div className="needs-you-tray-meta">
                            <RoleAvatar role={req.role} />
                            <strong>{name}</strong>
                            <Badge variant="warning">{agentRequestLabels.error}</Badge>
                          </div>
                          <p className="needs-you-tray-detail">{detail}</p>
                          {restartError === null || restartError === undefined ? null : (
                            <p className="workspace-error needs-you-tray-error" role="alert">{restartError}</p>
                          )}
                          <div className="needs-you-tray-actions">
                            {canRestart && role !== undefined ? (
                              <Button
                                variant="primary"
                                disabled={disabled || disconnected || restartingHandle !== null}
                                onClick={() => onRestartAgent(role)}
                              >
                                {restarting ? `Restarting ${name}…` : `Restart ${name}`}
                              </Button>
                            ) : null}
                            <Button
                              variant={canRestart ? "ghost" : "secondary"}
                              onClick={() => {
                                closeForAction();
                                if (role !== undefined) onFocusAgent(role);
                                else onOpenChannel();
                              }}
                            >
                              Open channel
                            </Button>
                          </div>
                        </li>
                      );
                    }

                    return (
                      <li key={itemKey} className="needs-you-tray-row">
                        <LinkButton onClick={() => {
                          closeForAction();
                          if (role !== undefined && role.has_terminal) onOpenAgent(role);
                          else if (role !== undefined) onFocusAgent(role);
                          else onOpenChannel();
                        }}>
                          <div className="needs-you-tray-copy">
                            <div className="needs-you-tray-meta">
                              <RoleAvatar role={req.role} />
                              <strong>{name}</strong>
                              <Badge variant="warning">{agentRequestLabels[req.kind]}</Badge>
                            </div>
                            <span className="needs-you-tray-detail">{stripLeadingYouMention(req.summary)}</span>
                          </div>
                          <Icon name="chevron" />
                        </LinkButton>
                      </li>
                    );
                  }

                  const targetAddress: WorkspaceAddress = request.type === "verdict"
                    ? { kind: "verdict", id: request.value.change_id, runID: request.value.run_id }
                    : request.type === "design_update"
                      ? {
                          kind: "change",
                          id: request.value.change_id,
                          proposal: {
                            revision: request.value.request_revision,
                            design: { kind: "document", update: request.value.update_id },
                          },
                        }
                      : {
                          kind: "change",
                          id: request.value.change_id,
                          proposal: {
                            revision: request.value.request_revision,
                            decision: request.type === "question" ? request.value.decision_key : undefined,
                          },
                        };
                  const badgeVariant = request.type === "design_update"
                    ? "warning"
                    : request.type === "question"
                      ? "accent"
                      : "success";
                  const badgeLabel = request.type === "design_update"
                    ? "Design update"
                    : request.type === "question"
                      ? "Question"
                      : request.type === "verdict"
                        ? "Validate"
                        : "Design";
                  const detailText = request.type === "design_update"
                    ? "Needs your decision"
                    : request.type === "question"
                      ? request.value.prompt
                      : request.type === "verdict"
                        ? "Verification passed"
                        : "Ready to agree.";
                  return (
                    <li key={waitingRequestKey(request)} className="needs-you-tray-row">
                      <WorkspaceLink
                        address={targetAddress}
                        onNavigate={(next) => {
                          closeForAction();
                          onNavigate(next);
                        }}
                      >
                        <div className="needs-you-tray-copy">
                          <div className="needs-you-tray-meta">
                            <Badge variant={badgeVariant}>{badgeLabel}</Badge>
                            <strong>{request.value.summary}</strong>
                          </div>
                          <span className="needs-you-tray-detail">{detailText}</span>
                        </div>
                        <Icon name="chevron" />
                      </WorkspaceLink>
                    </li>
                  );
                })}
              </ul>
            ) : null}
            {unreadable.length === 0 ? null : (
              <div className="needs-you-tray-unreadable">
                <p className="needs-you-tray-note">
                  {unreadable.length === 1
                    ? "One change could not be read right now."
                    : `${unreadable.length} changes could not be read right now.`}
                </p>
                <ul className="needs-you-tray-unreadable-list">
                  {unreadable.map((change, index) => (
                    <li key={change.change_id ?? index}>
                      {change.change_id === undefined || change.summary === undefined ? (
                        <span>Could not read this change right now.</span>
                      ) : (
                        <WorkspaceLink
                          address={{ kind: "change", id: change.change_id }}
                          onNavigate={(next) => {
                            closeForAction();
                            onNavigate(next);
                          }}
                        >
                          {change.summary}
                        </WorkspaceLink>
                      )}
                    </li>
                  ))}
                </ul>
                <Button variant="ghost" disabled={disabled} onClick={onRetry}>Retry now</Button>
              </div>
            )}
          </div>
          {showChannelLink ? (
            <div className="needs-you-tray-footer">
              <LinkButton variant="text" onClick={() => { closeForAction(); onOpenChannel(); }}>
                Open Project channel
              </LinkButton>
            </div>
          ) : null}
        </Primitive.Content>
      </Primitive.Portal>
    </Primitive.Root>
  );
}

export interface ArrivalToastProps {
  request: WorkspaceAgentRequest | null;
  message?: TeamMessage;
  extraCount: number;
  disabled?: boolean;
  dismissing?: boolean;
  dismissError?: string | null;
  autoHideMs?: number;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onReply: (request: WorkspaceAgentRequest) => void;
  onDismiss: (ref: TeamMessageRef) => void;
  onHide: () => void;
  onOpenTray: () => void;
}

// ArrivalToast floats cleanly beneath the top-bar Needs you trigger when a new
// unanswered @You message arrives while both Project channel and the Tray are
// closed. It pauses its 7 s auto-tuck timer on pointer hover or keyboard focus,
// never steals focus, and tucks into Needs you without dismissing the request.
export function ArrivalToast({
  request,
  message,
  extraCount,
  disabled = false,
  dismissing = false,
  dismissError = null,
  autoHideMs = ARRIVAL_TOAST_DURATION_MS,
  serviceTitles,
  singleServiceKey,
  onReply,
  onDismiss,
  onHide,
  onOpenTray,
}: ArrivalToastProps) {
  const toastRef = useRef<HTMLElement>(null);
  const open = request !== null && request.kind === "message" && request.message !== undefined;
  const presence = usePresence(open, toastRef);
  const retainedRef = useRef<{ request: WorkspaceAgentRequest; message?: TeamMessage; extraCount: number } | null>(null);
  if (open && request !== null) {
    retainedRef.current = { request, message, extraCount };
  }
  const active = open && request !== null
    ? { request, message, extraCount }
    : retainedRef.current;

  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  const onHideRef = useRef(onHide);
  onHideRef.current = onHide;
  const requestKey = open && request?.message !== undefined ? teamMessageRefKey(request.message) : null;

  useEffect(() => {
    if (!open) {
      setHovered(false);
      setFocused(false);
    }
  }, [open]);

  const paused = hovered || focused || dismissing || dismissError !== null;
  useEffect(() => {
    if (!open || requestKey === null || paused || autoHideMs <= 0) return;
    const timer = window.setTimeout(() => {
      onHideRef.current();
    }, autoHideMs);
    return () => window.clearTimeout(timer);
  }, [open, requestKey, paused, autoHideMs]);

  if (!presence.mounted || active === null || active.request.message === undefined) {
    return null;
  }

  const req = active.request;
  const ref = active.request.message;
  const name = formatSenderName(req.role, req.service_key, serviceTitles, singleServiceKey);
  const rawProse = active.message !== undefined
    ? stripLeadingYouMention(channelMessageContent(active.message.text).prose)
    : stripLeadingYouMention(req.summary);
  const prose = rawProse === "" ? "Attached a file in Project channel." : rawProse;
  const asksQuestion = prose.includes("?");

  return (
    <aside
      ref={toastRef}
      id="highbay-arrival-toast"
      className="arrival-toast"
      data-state={presence.state}
      data-message-id={teamMessageRefID(ref)}
      role="status"
      aria-live="polite"
      aria-label={`New message from ${name}`}
      onPointerEnter={() => setHovered(true)}
      onPointerLeave={() => setHovered(false)}
      onFocus={() => setFocused(true)}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget)) {
          setFocused(false);
        }
      }}
    >
      <div className="arrival-toast-head">
        <div className="arrival-toast-who">
          <RoleAvatar role={req.role} />
          <strong>{name}</strong>
          <span>{asksQuestion ? "asked you" : "messaged you"}</span>
        </div>
        <button
          type="button"
          className="arrival-toast-close"
          aria-label="Hide notification"
          onClick={onHide}
        >
          <Icon name="close" />
        </button>
      </div>
      <p className="arrival-toast-body">
        {renderProseWithMentions(prose, active.message?.mentions ?? [], serviceTitles, singleServiceKey)}
      </p>
      {dismissError === null ? null : (
        <p className="workspace-error arrival-toast-error" role="alert">{dismissError}</p>
      )}
      <div className="arrival-toast-foot">
        <div className="arrival-toast-actions">
          <Button variant="primary" disabled={disabled} onClick={() => onReply(req)}>
            Reply
          </Button>
          <Button
            variant="ghost"
            aria-label="Dismiss from Needs you"
            disabled={disabled || dismissing}
            onClick={() => onDismiss(ref)}
          >
            {dismissing ? "Dismissing…" : "Dismiss"}
          </Button>
        </div>
        {active.extraCount > 0 ? (
          <LinkButton variant="quiet" onClick={onOpenTray}>
            +{active.extraCount} more in Needs you
          </LinkButton>
        ) : null}
      </div>
    </aside>
  );
}

// waitingRequestKey distinguishes separate non-agent requests for the same change.
function waitingRequestKey(request: Exclude<WorkspaceAttention["request"], { type: "agent" }>): string {
  if (request.type === "design_update") return `${request.value.change_id}/design_update/${request.value.update_id}`;
  return `${request.value.change_id}/${request.type}${request.type === "question" ? "/" + request.value.decision_key : ""}`;
}
