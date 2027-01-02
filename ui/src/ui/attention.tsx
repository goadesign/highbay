// Anchored Needs you tray (Radix Popover) and 7 s auto-tucking Arrival Toast.
// Both consume GetWorkspace.Waiting without duplicating eligibility rules
// or pushing down the active screen (CLS = 0, DeltaX = 0).
import React, { useContext, useEffect, useRef, useState } from "react";
import { Popover as Primitive } from "radix-ui";
import { describeActivitySubject, questionActivitySubject } from "../domain/activity";
import {
  teamMessageRefID, teamMessageRefKey, teamMessageRefMatches, type QuestionDismissal,
} from "../domain/conversation";
import { architectRefreshRecovery, drawingReviewStep } from "../domain/drawing-review";
import type { WorkspaceAddress } from "../domain/journey";
import { startupAttention } from "../domain/service-startup";
import { copyReviewTitle, formatRelativeTime, formatSenderName, needsYouLabel, uncommittedCopyFiles, type ChangeTitle } from "../domain/roles";
import { hasOwnPage, unreadableSummary } from "../domain/unreadable-state";
import type {
  PersonQuestionRequest, TeamMessage, TeamRoleState, WorkspaceAgentRequest, WorkspaceAttention, WorkspaceOverview, WorkspaceProposal,
} from "../types";
import { useDialogPortalContainer } from "./dialog";
import { Icon } from "./icon";
import { isNarrowEditableFocused } from "./motion";
import { useOpenListOrder } from "./open-list-order";
import { Badge, Button, LinkButton } from "./primitives";
import { RetryReadButton } from "./unreadable-state";
import { WorkspaceReloadContext, WorkspaceWriteButton } from "./workspace-recovery";
import { renderProseWithMentions, RoleAvatar } from "./team-activity";
import { WorkspaceLink } from "./workspace-bar";

const ARRIVAL_TOAST_DURATION_MS = 7000;

const agentRequestLabels: Readonly<Record<WorkspaceAgentRequest["kind"], string>> = {
  auth: "Sign-in",
  permission: "Permission",
  question: "Question",
  unknown: "Input needed",
  error: "Recovery",
  first_turn_without_tools: "Recovery",
};

export interface NeedsYouTrayProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  waiting: WorkspaceOverview["waiting"];
  changes: readonly ChangeTitle[];
  designing?: WorkspaceOverview["designing"];
  activity?: WorkspaceOverview["activity"];
  build?: WorkspaceOverview["open_build"];
  unreadable: WorkspaceOverview["unreadable"];
  roles: readonly TeamRoleState[];
  messages: readonly TeamMessage[];
  statusUnknown: boolean;
  disconnected: boolean;
  disabled?: boolean;
  showChannelLink?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  questionDismissals?: ReadonlyMap<string, QuestionDismissal>;
  hasQuestionDraft?: (request: PersonQuestionRequest) => boolean;
  onNavigate: (address: WorkspaceAddress, proposal?: WorkspaceProposal) => void;
  onOpenAgent: (role: TeamRoleState) => void;
  onFocusAgent: (role: TeamRoleState, messageID?: string) => void;
  onOpenRecovery: (handle: string) => void;
  onOpenWorkingCopyReview: (handle: string) => void;
  onOpenChannel: (messageID?: string) => void;
  onReplyPersonQuestion: (request: PersonQuestionRequest) => void;
  onDismissQuestion: (questionID: string) => void;
  onRetry: () => Promise<unknown>;
}

// NeedsYouTray renders the top-bar Needs you trigger button and its anchored
// Radix Popover tray without leaving the active screen or shifting layout.
export function NeedsYouTray({
  open,
  onOpenChange,
  waiting,
  changes,
  designing = [],
  activity = [],
  build,
  unreadable,
  roles,
  messages,
  statusUnknown,
  disconnected,
  disabled = false,
  showChannelLink = true,
  serviceTitles,
  singleServiceKey,
  questionDismissals,
  hasQuestionDraft,
  onNavigate,
  onOpenAgent,
  onFocusAgent,
  onOpenRecovery,
  onOpenWorkingCopyReview,
  onOpenChannel,
  onReplyPersonQuestion,
  onDismissQuestion,
  onRetry,
}: NeedsYouTrayProps) {
  const portalContainer = useDialogPortalContainer();
  const reload = useContext(WorkspaceReloadContext);
  const [bumping, setBumping] = useState(false);
  const prevCountRef = useRef<number | null>(null);
  const suppressCloseFocusRef = useRef(false);
  const trayContentRef = useRef<HTMLDivElement>(null);
  const buildTarget = build?.target_progress;
  const startup = buildTarget === undefined ? undefined : startupAttention(
    buildTarget.phase, buildTarget.paused, buildTarget.service_startup, buildTarget.verification?.latest_attempt,
  );
  const startupNeedsYou = startup?.kind === "review" || (startup?.kind === "blocked" && startup.canRetry);
  const reviewCount = waiting.length + (startupNeedsYou ? 1 : 0);
  const architectRecovery = architectRefreshRecovery(roles, activity)?.kind;
  const hasGuideRestartRow = waiting.some(({ request }) =>
    request.type === "agent" && request.value.role === "guide" &&
    (request.value.kind === "error" || request.value.kind === "first_turn_without_tools"));
  const proposalArchitectRecovery = hasGuideRestartRow && architectRecovery === "restart"
    ? undefined : architectRecovery;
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
            {reviewCount === 0 && unreadable.length === 0 ? (
              <div className="needs-you-tray-empty">
                <strong>{disconnected && reload !== undefined ? "No pending requests when last checked" : "All caught up"}</strong>
                {disconnected && reload === undefined ? <p>Reconnect to check for new requests.</p> : null}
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
                    const evidence = item?.blocker.kind === "working_copy_review" ? item.blocker : undefined;
                    const ordinary = evidence?.path_count ?? 0;
                    const ignored = evidence?.ignored_path_count ?? 0;
                    const summary = [
                      ...(ordinary > 0 ? [uncommittedCopyFiles(ordinary)] : []),
                      ...(ignored > 0 ? [`${ignored} ignored ${ignored === 1 ? "file" : "files"}`] : []),
                    ].join(", ");
                    return (
                      <li key={itemKey} className="needs-you-tray-row">
                        <WorkspaceLink address={{ kind: "build" }} onNavigate={(next) => {
                          closeForAction();
                          onNavigate(next);
                          if (item !== undefined) onOpenWorkingCopyReview(item.worker.handle);
                        }}>
                          <div className="needs-you-tray-copy">
                            <div className="needs-you-tray-meta">
                              <Badge variant="warning">Build</Badge>
                              <strong>{copyReviewTitle(item?.worker, serviceTitles, singleServiceKey)}</strong>
                            </div>
                            {summary === "" ? null : <span>{summary}</span>}
                          </div>
                        </WorkspaceLink>
                      </li>
                    );
                  }
                  if (request.type === "person_question") {
                    const question = request.value;
                    const name = formatSenderName(question.role, question.service_key, serviceTitles, singleServiceKey);
                    const subject = describeActivitySubject(questionActivitySubject(question), changes).title;
                    const ref = question.message;
                    const loaded = ref === undefined
                      ? undefined
                      : messages.find((item) => teamMessageRefMatches(item, ref));
                    const when = ref !== undefined ? formatRelativeTime(ref.sent_at_ms) : "";
                    const dismissal = questionDismissals?.get(question.question_id);
                    const dismissing = dismissal?.state === "pending";
                    return (
                      <li key={itemKey} className="needs-you-tray-item" data-kind="person_question">
                        <div className="needs-you-tray-meta">
                          <RoleAvatar role={question.role} />
                          <strong>{name}</strong>
                          {subject === undefined ? null : <span>{subject}</span>}
                          {when === "" ? null : <time className="needs-you-tray-when">{when}</time>}
                        </div>
                        <div className="needs-you-tray-summary">
                          <p>{renderProseWithMentions(question.question, loaded?.mentions ?? [], serviceTitles, singleServiceKey)}</p>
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
                              onReplyPersonQuestion(question);
                            }}
                          >
                            {hasQuestionDraft?.(question) ? "Continue" : "Respond"}
                          </Button>
                          <WorkspaceWriteButton
                            variant="ghost"
                            aria-label="Dismiss from Needs you"
                            disabled={disabled || disconnected || dismissing}
                            onClick={() => onDismissQuestion(question.question_id)}
                          >
                            {dismissing ? "Dismissing…" : "Dismiss"}
                          </WorkspaceWriteButton>
                        </div>
                        {dismissal?.state === "failed" ? (
                          <p className="workspace-error needs-you-tray-error" role="alert">{dismissal.message}</p>
                        ) : null}
                      </li>
                    );
                  }

                  if (request.type === "agent") {
                    const req = request.value;
                    const role = roles.find((item) => item.handle === req.handle);
                    const name = formatSenderName(req.role, req.service_key, serviceTitles, singleServiceKey);

                    if (req.kind === "error" || req.kind === "first_turn_without_tools") {
                      return (
                        <li key={itemKey} className="needs-you-tray-item" data-kind="error">
                          <div className="needs-you-tray-meta">
                            <RoleAvatar role={req.role} />
                            <strong>{name}</strong>
                            <Badge variant="warning">{agentRequestLabels[req.kind]}</Badge>
                          </div>
                          <p className="needs-you-tray-detail">{req.summary}</p>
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
                            <span className="needs-you-tray-detail">{req.summary}</span>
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
                          proposal: request.type === "review_recovery" ? {
                            revision: request.value.request_revision, focus: "review-recovery",
                          } : {
                            revision: request.value.request_revision,
                            decision: request.type === "question" ? request.value.decision_key : undefined,
                          },
                        };
                  const pairedChange = request.type === "proposal"
                    ? designing.find((change) => change.change_id === request.value.change_id &&
                        change.request_revision === request.value.request_revision)
                    : undefined;
                  const drawingReview = drawingReviewStep(pairedChange?.separate_repair, proposalArchitectRecovery);
                  const badgeVariant = drawingReview !== undefined
                    ? drawingReview.variant
                    : request.type === "design_update" || request.type === "review_recovery"
                      ? "warning"
                      : request.type === "question"
                        ? "accent"
                        : request.type === "verdict" ? "success" : "default";
                  const badgeLabel = request.type === "design_update"
                    ? "Design update"
                    : request.type === "question"
                      ? "Question"
                      : request.type === "verdict"
                        ? "Validate"
                        : "Design";
                  const detailText = drawingReview !== undefined
                    ? drawingReview.summary
                    : request.type === "design_update"
                      ? "Needs your decision"
                      : request.type === "question"
                        ? request.value.prompt
                        : request.type === "verdict"
                          ? "Verification passed. Review result"
                          : request.type === "review_recovery" ? "Review incomplete" : "Review proposal";
                  return (
                    <li key={itemKey} className="needs-you-tray-row">
                      <WorkspaceLink
                        address={targetAddress}
                        onNavigate={(next) => {
                          closeForAction();
                          onNavigate(next, request.type === "proposal" ? request.value : undefined);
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
                {startupNeedsYou ? (
                  <li className="needs-you-tray-row">
                    <WorkspaceLink address={{ kind: "build", focus: "service-startup" }} onNavigate={(next) => {
                      closeForAction();
                      onNavigate(next);
                    }}>
                      <div className="needs-you-tray-copy">
                        <div className="needs-you-tray-meta">
                          <Badge variant="warning">Build</Badge>
                          <strong>{startup.kind === "review" ? "Review service startup" : "Retry service startup"}</strong>
                        </div>
                      </div>
                      <Icon name="chevron" />
                    </WorkspaceLink>
                  </li>
                ) : null}
              </ul>
            ) : null}
            {unreadable.length === 0 ? null : (
              <div className="needs-you-tray-unreadable">
                <p className="needs-you-tray-note">{unreadableSummary(unreadable)}</p>
                <ul className="needs-you-tray-unreadable-list">
                  {unreadable.map((state, index) => (
                    <li key={state.change_id ?? index}>
                      <WorkspaceLink
                        // State without a page shows its notice on Work.
                        address={hasOwnPage(state) ? { kind: "change", id: state.change_id } : { kind: "project" }}
                        onNavigate={(next) => {
                          closeForAction();
                          onNavigate(next);
                        }}
                      >
                        {state.summary ?? (state.subject === "build_history" ? "Build history" : "A saved request")}
                      </WorkspaceLink>
                    </li>
                  ))}
                </ul>
                {unreadable.some((state) => state.recovery === "retry")
                  ? <RetryReadButton variant="ghost" label="Retry now" disabled={disabled} onRetry={onRetry} /> : null}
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
  request: PersonQuestionRequest | null;
  message?: TeamMessage;
  extraCount: number;
  disabled?: boolean;
  dismissal?: QuestionDismissal;
  autoHideMs?: number;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onReply: (request: PersonQuestionRequest) => void;
  onDismiss: (questionID: string) => void;
  onHide: () => void;
  onOpenTray: () => void;
}

// ArrivalToast rises at the bottom left of the work area (attention.css) when a new
// person question arrives while both Project channel and the Tray are
// closed. It pauses its 7 s auto-tuck timer on pointer hover or keyboard focus,
// never steals focus, and tucks into Needs you without dismissing the request.
export function ArrivalToast({
  request,
  message,
  extraCount,
  disabled = false,
  dismissal,
  autoHideMs = ARRIVAL_TOAST_DURATION_MS,
  serviceTitles,
  singleServiceKey,
  onReply,
  onDismiss,
  onHide,
  onOpenTray,
}: ArrivalToastProps) {
  const open = request !== null;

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

  const paused = hovered || focused || dismissal !== undefined;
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

  if (request === null || request.message === undefined) {
    return null;
  }

  const ref = request.message;
  const name = formatSenderName(request.role, request.service_key, serviceTitles, singleServiceKey);

  return (
    <aside
      id="highbay-arrival-toast"
      className="arrival-toast"
      data-message-id={teamMessageRefID(ref)}
      role="status"
      aria-live="polite"
      aria-label={`New question from ${name}`}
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
          <span>asked you</span>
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
        {renderProseWithMentions(request.question, message?.mentions ?? [], serviceTitles, singleServiceKey)}
      </p>
      {dismissal?.state === "failed" ? <p className="workspace-error arrival-toast-error">{dismissal.message}</p> : null}
      <div className="arrival-toast-foot">
        <div className="arrival-toast-actions">
          <Button variant="primary" disabled={disabled} onClick={() => onReply(request)}>
            Respond
          </Button>
          <WorkspaceWriteButton
            variant="ghost"
            aria-label="Remove from Needs you"
            disabled={disabled || dismissal?.state === "pending"}
            onClick={() => onDismiss(request.question_id)}
          >
            {dismissal?.state === "pending" ? "Removing…" : "Remove from Needs you"}
          </WorkspaceWriteButton>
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
  if (request.type === "person_question") return `person_question:${request.value.question_id}`;
  if (request.type === "agent") {
    const { kind, handle } = request.value;
    return `agent:${kind}:${handle}`;
  }
  const key = `${request.value.change_id}/${request.type}`;
  if (request.type === "design_update") return `${key}/${request.value.update_id}`;
  if (request.type === "question") return `${key}/${request.value.decision_key}`;
  if (request.type === "verdict") return `${key}/${request.value.run_id}`;
  if (request.type === "review_recovery") return `${key}/${request.value.request_revision}`;
  return key;
}
