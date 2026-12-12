// Anchored Needs you tray (Radix Popover) and 7 s auto-tucking Arrival Toast.
// Both consume GetWorkspace.Waiting without duplicating eligibility rules
// or pushing down the active screen (CLS = 0, DeltaX = 0).
import React, { useEffect, useRef, useState } from "react";
import { Popover as Primitive } from "radix-ui";
import {
  stripLeadingYouMention, teamMessageRefID, teamMessageRefKey, teamMessageRefMatches,
} from "../domain/conversation";
import type { WorkspaceAddress } from "../domain/journey";
import { formatRelativeTime, formatSenderName, needsYouLabel } from "../domain/roles";
import type {
  TeamMessage, TeamMessageRef, TeamRoleState, WorkspaceAgentRequest, WorkspaceAttention, WorkspaceOverview,
} from "../types";
import { useDialogPortalContainer } from "./dialog";
import { Icon } from "./icon";
import { isNarrowEditableFocused } from "./motion";
import { useOpenListOrder } from "./open-list-order";
import { Badge, Button, LinkButton } from "./primitives";
import { renderProseWithMentions, RoleAvatar } from "./team-activity";
import { WorkspaceLink } from "./workspace-bar";

const ARRIVAL_TOAST_DURATION_MS = 7000;

const agentRequestLabels: Readonly<Record<Exclude<WorkspaceAgentRequest["kind"], "message">, string>> = {
  auth: "Sign-in",
  permission: "Permission",
  question: "Question",
  silent: "Not responding",
  unknown: "Input needed",
  error: "Recovery",
};

export interface NeedsYouTrayProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  waiting: WorkspaceOverview["waiting"];
  build?: WorkspaceOverview["open_build"];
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
  onNavigate: (address: WorkspaceAddress) => void;
  onOpenAgent: (role: TeamRoleState) => void;
  onFocusAgent: (role: TeamRoleState, messageID?: string) => void;
  onOpenRecovery: (handle: string) => void;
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
  build,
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
  onNavigate,
  onOpenAgent,
  onFocusAgent,
  onOpenRecovery,
  onOpenChannel,
  onReplyMessageRequest,
  onDismissMessage,
  onRetry,
}: NeedsYouTrayProps) {
  const portalContainer = useDialogPortalContainer();
  const [bumping, setBumping] = useState(false);
  const prevCountRef = useRef<number | null>(null);
  const suppressCloseFocusRef = useRef(false);
  const trayContentRef = useRef<HTMLDivElement>(null);
  const reviewCount = waiting.length;
  const orderedWaiting = useOpenListOrder(open, waiting, waitingRequestKey);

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

  const triggerLabel = disconnected && reviewCount > 0
    ? `${needsYouLabel}, last known count ${reviewCount}`
    : statusUnknown
      ? `${needsYouLabel}, count unavailable`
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
          {needsYouLabel}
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
          aria-label={needsYouLabel}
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
            <h2>{needsYouLabel}</h2>
            <button
              type="button"
              className="needs-you-tray-close"
              aria-label={`Close ${needsYouLabel}`}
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
                {disconnected ? <p>Reconnect to check for new requests.</p> : null}
              </div>
            ) : null}
            {reviewCount > 0 ? (
              <ul className="needs-you-tray-list">
                {orderedWaiting.map(item => {
                  const { request } = item;
                  const itemKey = waitingRequestKey(item);
                  if (request.type === "working_copy_review") {
                    const active = build?.target_progress;
                    const item = active?.target.id === request.value.target_id
                      ? active.worker_blockers.find(({ blocker }) =>
                        blocker.kind === "working_copy_review" && blocker.id === request.value.review_id)
                      : undefined;
                    const count = item?.blocker.kind === "working_copy_review" ? item.blocker.path_count : undefined;
                    const name = item === undefined ? "Builder" : formatSenderName(item.worker.role, item.worker.service_key, serviceTitles, singleServiceKey);
                    return (
                      <li key={itemKey} className="needs-you-tray-row">
                        <WorkspaceLink address={{ kind: "build" }} onNavigate={(next) => {
                          closeForAction();
                          onNavigate(next);
                        }}>
                          <div className="needs-you-tray-copy">
                            <div className="needs-you-tray-meta">
                              <Badge variant="warning">Build</Badge>
                              <strong>Review changes in {name}’s copy</strong>
                            </div>
                            {count === undefined ? null : <span>{count} affected {count === 1 ? "path" : "paths"}</span>}
                          </div>
                        </WorkspaceLink>
                      </li>
                    );
                  }
                  if (request.type === "agent") {
                    const req = request.value;
                    const role = roles.find((item) => item.handle === req.handle);
                    const name = formatSenderName(req.role, req.service_key, serviceTitles, singleServiceKey);
                    const ref = req.message;
                    if (req.kind === "message") {
                      const loaded = ref === undefined
                        ? undefined
                        : messages.find((item) => teamMessageRefMatches(item, ref));
                      const when = ref !== undefined ? formatRelativeTime(ref.sent_at_ms) : "";
                      const refKey = ref !== undefined ? teamMessageRefKey(ref) : null;
                      const dismissing = refKey !== null && dismissingMessageKeys?.has(refKey) === true;
                      return (
                        <li key={itemKey} className="needs-you-tray-item" data-kind="message">
                          <div className="needs-you-tray-meta">
                            <RoleAvatar role={req.role} />
                            <strong>{name}</strong>
                            {when === "" ? null : <time className="needs-you-tray-when">{when}</time>}
                          </div>
                          <div className="needs-you-tray-summary">
                            <p>{renderProseWithMentions(req.summary, loaded?.mentions ?? [], serviceTitles, singleServiceKey)}</p>
                          </div>
                          {ref === undefined ? null : (
                            <div className="needs-you-tray-open">
                              <LinkButton
                                variant="quiet"
                                onClick={() => {
                                  closeForAction();
                                  onOpenChannel(teamMessageRefID(ref));
                                }}
                              >
                                Read message
                              </LinkButton>
                            </div>
                          )}
                          <div className="needs-you-tray-actions">
                            <Button
                              variant="secondary"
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
                          <div className="needs-you-tray-actions">
                            <Button
                              variant="secondary"
                              disabled={disconnected}
                              onClick={() => {
                                closeForAction();
                                onOpenRecovery(req.handle);
                              }}
                            >
                              Open activity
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
                    <li key={itemKey} className="needs-you-tray-row">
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
                    ? "Could not read one request."
                    : `Could not read ${unreadable.length} requests.`}
                </p>
                <ul className="needs-you-tray-unreadable-list">
                  {unreadable.map((change, index) => (
                    <li key={change.change_id ?? index}>
                      {change.change_id === undefined || change.summary === undefined ? (
                        <span>Could not read this request.</span>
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
  const open = request !== null && request.kind === "message" && request.message !== undefined;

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

  useEffect(() => {
    if (!open || typeof document === "undefined") return;
    const handleFocusIn = () => {
      if (isNarrowEditableFocused()) {
        onHideRef.current();
      }
    };
    document.addEventListener("focusin", handleFocusIn);
    return () => document.removeEventListener("focusin", handleFocusIn);
  }, [open]);

  if (request === null || request.kind !== "message" || request.message === undefined) {
    return null;
  }

  const ref = request.message;
  const name = formatSenderName(request.role, request.service_key, serviceTitles, singleServiceKey);
  const preview = request.summary;
  const asksQuestion = preview.includes("?");

  return (
    <aside
      id="highbay-arrival-toast"
      className="arrival-toast"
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
          <RoleAvatar role={request.role} />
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
        {renderProseWithMentions(preview, message?.mentions ?? [], serviceTitles, singleServiceKey)}
      </p>
      {dismissError === null ? null : (
        <p className="workspace-error arrival-toast-error" role="alert">{dismissError}</p>
      )}
      <div className="arrival-toast-foot">
        <div className="arrival-toast-actions">
          <Button variant="primary" disabled={disabled} onClick={() => onReply(request)}>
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
        {extraCount > 0 ? (
          <LinkButton variant="quiet" onClick={onOpenTray}>
            +{extraCount} more in Needs you
          </LinkButton>
        ) : null}
      </div>
    </aside>
  );
}

// waitingRequestKey identifies the action so updates use the same row in Needs you.
function waitingRequestKey({ request }: WorkspaceAttention): string {
  if (request.type === "working_copy_review") return `${request.value.target_id}/${request.value.review_id}`;
  if (request.type === "agent") {
    const { message, kind, handle } = request.value;
    return message !== undefined ? `agent:message:${teamMessageRefKey(message)}` : `agent:${kind}:${handle}`;
  }
  const key = `${request.value.change_id}/${request.type}`;
  if (request.type === "design_update") return `${key}/${request.value.update_id}`;
  if (request.type === "question") return `${key}/${request.value.decision_key}`;
  if (request.type === "verdict") return `${key}/${request.value.run_id}`;
  return key;
}
