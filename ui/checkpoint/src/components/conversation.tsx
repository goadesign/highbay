// conversation.tsx renders Surface 3's Architect conversation pane modeled on
// Chorus Studio UI: a resizable or maximized conversation stage with clean
// typographic GFM messages, an inline wave-dots live agent activity indicator,
// an always-visible auto-growing composer card, shell-style ArrowUp/ArrowDown
// input history that saves the live edit, and file/screenshot/context attachments.

import React, { useEffect, useRef, useState } from "react";
import { roleChoiceError } from "../agent-choices";
import type {
  ArchitecturePreviewResult,
  ChangeCardResult,
  ChangeList,
  ChangeListItem,
  InstalledAgentOption,
  RoleAgentChoice,
  SendTeamMessagePayload,
  StoryRefreshResult,
  TeamConversation,
  TeamMessage,
  TeamSnapshot,
} from "../types";
import {
  ROLE_TITLES,
  SENDER_TITLES,
  StudioRole,
  changeShortTitle,
  describeRoleAttention,
  describeRoleChip,
  humanizeSlug,
  isUserVisibleTeamMessage,
} from "./role-labels";
import { Alert, Button } from "./shadcn";
import { bytesToBase64 } from "./terminal-drawer";

// ComposerContext is the optional structured context attached to a message.
export type ComposerContext = NonNullable<SendTeamMessagePayload["context"]>;

// ComposerRecipient names which Studio role or channel receives the message.
export type ComposerRecipient = SendTeamMessagePayload["to"];

// isContextAllowedForRecipient enforces the server's message-target contract:
// Change Card authoring contexts (new_change, refine_change, revise_answers)
// apply only to the Architect ("guide"), whereas architecture_element and
// story_flow contexts can accompany messages to any role.
export function isContextAllowedForRecipient(
  ctx: ComposerContext | null,
  to: ComposerRecipient,
): boolean {
  if (ctx === null || to === "guide") {
    return true;
  }
  return ctx.type === "architecture_element" || ctx.type === "story_flow";
}

// resolveValidComposerRecipient falls back to "guide" whenever no build is
// currently active or the draft names a worker role not registered in the team.
export function resolveValidComposerRecipient(
  requested: ComposerRecipient,
  snapshot: TeamSnapshot | null,
  hasOpenBuild: boolean,
): ComposerRecipient {
  if (requested === "guide" || !hasOpenBuild) {
    return "guide";
  }
  const roles = snapshot?.roles ?? [];
  const hasBuilder = roles.some((r) => r.role === "builder");
  const hasTester = roles.some((r) => r.role === "test_writer");
  if (requested === "builder") {
    return hasBuilder ? "builder" : "guide";
  }
  if (requested === "test_writer") {
    return hasTester ? "test_writer" : "guide";
  }
  return hasBuilder || hasTester ? "team" : "guide";
}

// ComposerAttachment holds one user-selected, dropped, or pasted file ready to send.
export interface ComposerAttachment {
  id: string;
  name: string;
  mediaType: string;
  data: string;
  byteLength: number;
}

// ComposerHistoryBrowse tracks an active ArrowUp/ArrowDown prompt-history session
// for a composer scope while preserving the user's unsent live edit.
export interface ComposerHistoryBrowse {
  cursor: number;
  liveText: string;
  edits: Readonly<Record<number, string>>;
}

// ComposerDraft holds the user's unsent message text, reply target, context, and files.
export interface ComposerDraft {
  to: ComposerRecipient;
  text: string;
  replyTo: number | null;
  context: ComposerContext | null;
  attachments: readonly ComposerAttachment[];
  historyBrowse?: ComposerHistoryBrowse;
  seededText?: string;
}

// SentPromptEntry records one user-sent message ID and trimmed text for in-session
// history recall before or across conversation refreshes without duplicating messages.
export interface SentPromptEntry {
  id: string;
  text: string;
}

// ConversationRailProps supplies the Architect conversation, team state,
// layout sizing, and page-owned send/settings/terminal callbacks.
export interface ConversationRailProps {
  visible: boolean;
  compactWelcomeIdle?: boolean;
  maximized: boolean;
  customWidth: number | null;
  primarySend: boolean;
  staleHold: boolean;
  staleContextBanner: React.ReactNode;
  conversation: TeamConversation | null;
  snapshot: TeamSnapshot | null;
  changeList: ChangeList | null;
  storyRefresh: StoryRefreshResult | null;
  changes: readonly ChangeListItem[];
  activeCard: ChangeCardResult | null;
  activeArchitecture: ArchitecturePreviewResult | null;
  sessionSentPrompts: readonly SentPromptEntry[];
  awaitingSentMessageId: string | null;
  awaitingRecipient?: ComposerRecipient | null;
  teamLoading: boolean;
  loading: boolean;
  sending: boolean;
  error: string | null;
  sendError: string | null;
  disabled: boolean;
  draft: ComposerDraft;
  guideChoice: RoleAgentChoice | undefined;
  agentOptions: readonly InstalledAgentOption[] | null;
  agentOptionsLoading: boolean;
  agentOptionsAttempted: boolean;
  agentOptionsError: string | null;
  onRefresh: () => void;
  onDraftChange: (patch: Partial<ComposerDraft>) => void;
  onToggleMaximize: () => void;
  onCustomWidthChange: (width: number | null) => void;
  onOpenRoleTerminal: (role: StudioRole, invoker: HTMLElement | null) => void;
  onLoadAgentOptions: () => void;
  onRetryAgentOptions: () => void;
  onOpenAgentSettings: () => void;
  onSend: () => void;
}

interface ParsedMessageAttachment {
  name: string;
  mediaType: string;
  sizeLabel: string;
}

interface AttachContextOption {
  key: string;
  group: string;
  label: string;
  context: ComposerContext;
}

interface LiveActivityPresentation {
  tone: "working" | "attention";
  label: string;
  attentionRole: StudioRole | null;
}

const MAX_ATTACHMENTS_PER_MESSAGE = 5;
const MAX_ATTACHMENT_BYTES = 5 * 1024 * 1024;
const MAX_COMPOSER_TEXT_RUNES = 3500;
const CHAR_COUNTER_THRESHOLD = 2600;
const LONG_MESSAGE_LINES = 28;
const LONG_MESSAGE_CHARS = 2200;
const RAIL_MIN_WIDTH_PX = 356;
const RAIL_STAGE_FLOOR_PX = 460;
const RAIL_KEY_STEP_PX = 24;
const RAIL_LARGE_KEY_STEP_PX = 64;

let nextAttachmentSeq = 1;

// messageDomId builds a collision-free DOM identifier for a message item.
export function messageDomId(target: string, seq: number): string {
  return "highbay-msg-" + encodeURIComponent(target) + "-" + String(seq);
}

// guideRoleNeedsStart reports whether sending a message will auto-launch the Architect.
export function guideRoleNeedsStart(snapshot: TeamSnapshot | null): boolean {
  if (snapshot === null) {
    return false;
  }
  const guide = snapshot.roles.find((role) => role.role === "guide");
  return guide === undefined || guide.state === "not_started" || guide.state === "ended";
}

// describeComposerContext summarizes an attached context chip in plain English
// without exposing hex digests or internal wire identifiers.
export function describeComposerContext(
  ctx: ComposerContext,
  changes: readonly ChangeListItem[] = [],
): string {
  const titleFor = (changeId: string | undefined): string => {
    if (!changeId) {
      return "current change";
    }
    const found = changes.find((c) => c.change_id === changeId);
    return found !== undefined
      ? changeShortTitle(found.summary, found.change_id, 36)
      : humanizeSlug(changeId);
  };
  switch (ctx.type) {
    case "new_change":
      return "New change";
    case "refine_change":
      return "Change: " + titleFor(ctx.value.change_id);
    case "revise_answers": {
      const count = Object.keys(ctx.value.answers).length;
      return `Update ${count} ${count === 1 ? "answer" : "answers"} · ${titleFor(
        ctx.value.change_id
      )}`;
    }
    case "architecture_element":
      return "Component: " + ctx.value.element_name;
    case "story_flow":
      return (
        "Journey: " +
        (ctx.value.flow_key !== undefined ? humanizeSlug(ctx.value.flow_key) : ctx.value.story)
      );
    case "studio_key":
      return (
        humanizeSlug(ctx.value.target_kind) +
        ": " +
        humanizeSlug(ctx.value.target_key)
      );
  }
}

// extractUserPromptHistory builds the ordered list of user-authored chat prompts
// from retained conversation messages plus in-session sends, excluding automatic
// question-selection revise_answers syncs and machine-appended context blocks.
export function extractUserPromptHistory(
  conversation: TeamConversation | null,
  snapshot: TeamSnapshot | null,
  sessionSentPrompts: readonly SentPromptEntry[] = [],
): string[] {
  const out: string[] = [];
  const loadedIds = new Set<string>();

  for (const msg of conversation?.messages ?? []) {
    loadedIds.add(msg.id);
    if (msg.sender_role !== "you") {
      continue;
    }
    if (
      msg.text.includes("**Revise the draft to implement my answers**") ||
      msg.text.includes("**My answers are now what the draft already implements**")
    ) {
      continue;
    }
    let body = msg.text;
    let strippedLeadingHandle = false;
    for (const r of snapshot?.roles ?? []) {
      if (r.handle !== "") {
        const handleRe = new RegExp("^@" + escapeRegExp(r.handle) + "\\s+");
        if (handleRe.test(body)) {
          body = body.replace(handleRe, "");
          strippedLeadingHandle = true;
          break;
        }
      }
    }
    if (!strippedLeadingHandle) {
      body = body.replace(/^@(?:guide|builder|test[-_]writer)-[a-z0-9_-]+\s+/i, "");
    }
    const splitIdx = body.search(
      /(?:^|\n\n)\*\*(?:New Change Card requested:|Revise this Change Card|About this architecture element:|About this Story:|Attached files)/
    );
    if (splitIdx >= 0) {
      body = body.slice(0, splitIdx);
    }
    const trimmed = body.trim();
    if (trimmed !== "" && out[out.length - 1] !== trimmed) {
      out.push(trimmed);
    }
  }

  for (const sent of sessionSentPrompts) {
    if (loadedIds.has(sent.id)) {
      continue;
    }
    const trimmed = sent.text.trim();
    if (trimmed !== "" && out[out.length - 1] !== trimmed) {
      out.push(trimmed);
    }
  }

  return out;
}

// ConversationRail displays the Architect conversation, live activity indicator,
// resizable/maximizable desktop split controls, and bottom composer card.
export function ConversationRail(props: ConversationRailProps) {
  const {
    visible,
    compactWelcomeIdle = false,
    maximized,
    customWidth,
    primarySend,
    staleHold,
    staleContextBanner,
    conversation,
    snapshot,
    changeList,
    storyRefresh,
    changes,
    activeCard,
    activeArchitecture,
    sessionSentPrompts,
    awaitingSentMessageId,
    awaitingRecipient = null,
    teamLoading,
    loading,
    sending,
    error,
    sendError,
    disabled,
    draft,
    guideChoice,
    agentOptions,
    agentOptionsLoading,
    agentOptionsAttempted,
    agentOptionsError,
    onDraftChange,
    onToggleMaximize,
    onCustomWidthChange,
    onOpenRoleTerminal,
    onLoadAgentOptions,
    onRetryAgentOptions,
    onOpenAgentSettings,
    onSend,
  } = props;

  const panelRef = useRef<HTMLDivElement | null>(null);
  const messagesContainerRef = useRef<HTMLDivElement | null>(null);
  const messageListRef = useRef<HTMLOListElement | null>(null);
  const composerInputRef = useRef<HTMLTextAreaElement | null>(null);
  const submitButtonRef = useRef<HTMLButtonElement | null>(null);
  const attachButtonRef = useRef<HTMLButtonElement | null>(null);
  const attachMenuRef = useRef<HTMLDivElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const stickToBottomRef = useRef(true);
  const savedScrollTopRef = useRef(0);
  const wasVisibleRef = useRef(visible);
  const wasSendingRef = useRef(sending);
  const hadFocusOnSendRef = useRef(false);
  const hasAnchoredInitialRef = useRef(false);
  const lastMessageIdRef = useRef<string | null>(null);
  const lastCompositionEndAt = useRef<number | null>(null);

  const pendingCaretOffsetRef = useRef<number | null>(null);
  const historyBrowse = draft.historyBrowse;

  const [showJumpLatest, setShowJumpLatest] = useState(false);
  const [attachMenuOpen, setAttachMenuOpen] = useState(false);
  const [localAttachmentError, setLocalAttachmentError] = useState<string | null>(null);
  const [dragDepth, setDragDepth] = useState(0);
  const [expandedLongIds, setExpandedLongIds] = useState<ReadonlySet<string>>(() => new Set());
  const [isDraggingRail, setIsDraggingRail] = useState(false);
  const dragPointerIdRef = useRef<number | null>(null);
  const dragOriginWidthRef = useRef<number | null>(null);

  const needsGuideStart = guideRoleNeedsStart(snapshot);
  const initialTeamPending = snapshot === null && teamLoading;

  useEffect(() => {
    if (
      needsGuideStart &&
      agentOptions === null &&
      !agentOptionsLoading &&
      !agentOptionsAttempted
    ) {
      onLoadAgentOptions();
    }
  }, [
    needsGuideStart,
    agentOptions,
    agentOptionsLoading,
    agentOptionsAttempted,
    onLoadAgentOptions,
  ]);

  const messages = (conversation?.messages ?? []).filter(isUserVisibleTeamMessage);
  const newestMessage = messages.length > 0 ? messages[messages.length - 1] : undefined;
  const newestMessageId = newestMessage?.id ?? null;

  const hasOpenBuild = changeList?.open_build !== undefined;
  const effectiveRecipient = resolveValidComposerRecipient(
    draft.to,
    snapshot,
    hasOpenBuild
  );
  const userHistory = extractUserPromptHistory(conversation, snapshot, sessionSentPrompts);
  const liveActivity = computeLiveActivity(
    sending,
    effectiveRecipient,
    snapshot,
    changeList,
    storyRefresh,
    newestMessage,
    awaitingSentMessageId,
    awaitingRecipient
  );

  // Restore composer focus when a send settles if focus was inside the composer.
  useEffect(() => {
    if (wasSendingRef.current && !sending && hadFocusOnSendRef.current) {
      hadFocusOnSendRef.current = false;
      if (
        document.activeElement === null ||
        document.activeElement === document.body
      ) {
        composerInputRef.current?.focus();
      }
    }
    wasSendingRef.current = sending;
  }, [sending]);

  // Apply queued caret placement after ArrowUp/ArrowDown updates draft.text.
  useEffect(() => {
    const offset = pendingCaretOffsetRef.current;
    const input = composerInputRef.current;
    if (offset === null || input === null) {
      return;
    }
    pendingCaretOffsetRef.current = null;
    const clamped = Math.max(0, Math.min(input.value.length, offset));
    input.setSelectionRange(clamped, clamped);
    syncTextareaHeightFallback(input);
  }, [draft.text]);

  // Keep textarea height synced in engines without CSS field-sizing: content.
  useEffect(() => {
    syncTextareaHeightFallback(composerInputRef.current);
  }, [draft.text, maximized, visible]);

  // Close the + Attach menu on outside pointerdown or focus leaving the menu group.
  useEffect(() => {
    if (!attachMenuOpen) {
      return;
    }
    const handlePointerDown = (event: PointerEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) {
        return;
      }
      if (
        attachMenuRef.current?.contains(target) ||
        attachButtonRef.current?.contains(target)
      ) {
        return;
      }
      setAttachMenuOpen(false);
    };
    const handleFocusIn = (event: FocusEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) {
        return;
      }
      if (
        attachMenuRef.current?.contains(target) ||
        attachButtonRef.current?.contains(target)
      ) {
        return;
      }
      setAttachMenuOpen(false);
    };
    document.addEventListener("pointerdown", handlePointerDown);
    document.addEventListener("focusin", handleFocusIn);
    return () => {
      document.removeEventListener("pointerdown", handlePointerDown);
      document.removeEventListener("focusin", handleFocusIn);
    };
  }, [attachMenuOpen]);

  // Allow Escape to exit Maximized chat mode when no popup/dialog consumed it.
  useEffect(() => {
    if (!maximized || !visible) {
      return;
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) {
        return;
      }
      if (document.querySelector("dialog[open]") !== null) {
        return;
      }
      if (attachMenuOpen) {
        return;
      }
      event.preventDefault();
      onToggleMaximize();
    };
    document.addEventListener("keydown", handleKeyDown);
    return () => {
      document.removeEventListener("keydown", handleKeyDown);
    };
  }, [maximized, visible, attachMenuOpen, onToggleMaximize]);

  const scrollToLatest = () => {
    const container = messagesContainerRef.current;
    if (container !== null) {
      container.scrollTop = container.scrollHeight;
      savedScrollTopRef.current = container.scrollTop;
    }
    stickToBottomRef.current = true;
    setShowJumpLatest(false);
  };

  // Anchor to bottom on initial load, restore or re-anchor when switching
  // mobile view or maximizing, and follow live arrivals and live activity rows.
  useEffect(() => {
    const becameVisible = !wasVisibleRef.current && visible;
    wasVisibleRef.current = visible;
    const container = messagesContainerRef.current;
    if (!visible || container === null || (messages.length === 0 && liveActivity === null)) {
      return;
    }
    if (!hasAnchoredInitialRef.current) {
      container.scrollTop = container.scrollHeight;
      savedScrollTopRef.current = container.scrollTop;
      hasAnchoredInitialRef.current = true;
      lastMessageIdRef.current = newestMessageId;
      stickToBottomRef.current = true;
      setShowJumpLatest(false);
      return;
    }
    if (newestMessageId !== lastMessageIdRef.current) {
      if (stickToBottomRef.current || newestMessage?.sender_role === "you") {
        container.scrollTop = container.scrollHeight;
        savedScrollTopRef.current = container.scrollTop;
        stickToBottomRef.current = true;
        setShowJumpLatest(false);
      } else {
        setShowJumpLatest(true);
      }
      lastMessageIdRef.current = newestMessageId;
      return;
    }
    if (becameVisible) {
      if (stickToBottomRef.current) {
        container.scrollTop = container.scrollHeight;
      } else {
        container.scrollTop = savedScrollTopRef.current;
      }
    } else if (stickToBottomRef.current) {
      container.scrollTop = container.scrollHeight;
    }
  }, [
    visible,
    maximized,
    messages,
    newestMessageId,
    newestMessage?.sender_role,
    liveActivity?.label,
  ]);

  // Keep bottom-anchored across flex/viewport/pane resizes when near bottom.
  useEffect(() => {
    const container = messagesContainerRef.current;
    const list = messageListRef.current;
    if (!visible || container === null || typeof ResizeObserver === "undefined") {
      return;
    }
    const observer = new ResizeObserver(() => {
      if (stickToBottomRef.current && messagesContainerRef.current !== null) {
        messagesContainerRef.current.scrollTop = messagesContainerRef.current.scrollHeight;
      }
    });
    observer.observe(container);
    if (list !== null) {
      observer.observe(list);
    }
    return () => {
      observer.disconnect();
    };
  }, [visible, messages.length, liveActivity !== null]);

  const guideState = snapshot?.roles.find((r) => r.role === "guide");
  const builderState = snapshot?.roles.find((r) => r.role === "builder");
  const testerState = snapshot?.roles.find((r) => r.role === "test_writer");
  const availableRecipients: ComposerRecipient[] = ["guide"];
  if (hasOpenBuild) {
    if (builderState !== undefined) {
      availableRecipients.push("builder");
    }
    if (testerState !== undefined) {
      availableRecipients.push("test_writer");
    }
    if (builderState !== undefined || testerState !== undefined) {
      availableRecipients.push("team");
    }
  }
  const needsGuideStartForSend =
    (effectiveRecipient === "guide" || effectiveRecipient === "team") && needsGuideStart;

  const guideChip = describeRoleChip(guideState, "guide", changes);
  const messagingUnavailable =
    conversation?.chorus_status === "unavailable" || snapshot?.chorus_status === "unavailable";
  const selectedGuideOption = (agentOptions ?? []).find(
    (opt) => opt.client === guideChoice?.client && opt.program === guideChoice.program
  );
  const guideInvalid =
    needsGuideStartForSend &&
    (agentOptions === null ||
      guideChoice === undefined ||
      roleChoiceError(guideChoice, agentOptions) !== null);
  const textRuneCount = Array.from(draft.text).length;
  const hasMessageBody = draft.text.trim() !== "" || draft.attachments.length > 0;
  const canSend =
    !disabled &&
    !sending &&
    !staleHold &&
    !messagingUnavailable &&
    !initialTeamPending &&
    hasMessageBody &&
    textRuneCount <= MAX_COMPOSER_TEXT_RUNES &&
    !guideInvalid;

  const replyTargetMessage =
    draft.replyTo !== null
      ? messages.find((m) => m.seq === draft.replyTo && m.target.startsWith("#")) ?? null
      : null;

  const contextOptions = buildAttachContextOptions(
    changes,
    activeCard,
    activeArchitecture,
    effectiveRecipient
  );
  const railBounds = computeRailWidthBounds();
  const currentRailWidth = Math.min(
    railBounds.maxW,
    Math.max(railBounds.minW, customWidth ?? railBounds.defaultW)
  );

  const attachFiles = async (files: readonly File[]) => {
    if (files.length === 0 || disabled || sending) {
      return;
    }
    setLocalAttachmentError(null);
    const remainingSlots = MAX_ATTACHMENTS_PER_MESSAGE - draft.attachments.length;
    if (remainingSlots <= 0) {
      setLocalAttachmentError(
        `You can attach up to ${MAX_ATTACHMENTS_PER_MESSAGE} files per message.`
      );
      return;
    }
    const acceptedFiles = files.slice(0, remainingSlots);
    const rejectedCount = files.length - acceptedFiles.length;
    const built: ComposerAttachment[] = [];

    for (let idx = 0; idx < acceptedFiles.length; idx++) {
      const file = acceptedFiles[idx];
      if (file.size === 0) {
        setLocalAttachmentError(`“${file.name || "attachment"}” is empty.`);
        return;
      }
      if (file.size > MAX_ATTACHMENT_BYTES) {
        setLocalAttachmentError(
          `“${file.name || "attachment"}” exceeds the 5 MB attachment limit.`
        );
        return;
      }
      try {
        const bytes = await readUploadedFileBytes(file);
        if (bytes.byteLength === 0) {
          setLocalAttachmentError(`“${file.name || "attachment"}” is empty.`);
          return;
        }
        const fallbackExt = guessExtensionFromMime(file.type);
        const rawName = boundAttachmentFileName(
          file.name && file.name.trim() !== ""
            ? file.name.trim()
            : `pasted-${nextAttachmentSeq}${fallbackExt}`,
          120
        );
        const mediaType =
          file.type && file.type.trim() !== ""
            ? file.type.trim()
            : guessMimeFromFilename(rawName);
        built.push({
          id: "att-" + String(nextAttachmentSeq++),
          name: rawName,
          mediaType,
          data: bytesToBase64(bytes),
          byteLength: bytes.byteLength,
        });
      } catch {
        setLocalAttachmentError(`Could not read “${file.name || "attachment"}”.`);
        return;
      }
    }

    if (rejectedCount > 0) {
      setLocalAttachmentError(
        `Attached the first ${acceptedFiles.length} files (limit ${MAX_ATTACHMENTS_PER_MESSAGE} per message).`
      );
    }
    if (built.length > 0) {
      const nextAttachments = [...draft.attachments, ...built];
      onDraftChange({ attachments: nextAttachments });
      composerInputRef.current?.focus();
    }
  };

  const openAttachMenu = (focusFirstItem: boolean) => {
    setAttachMenuOpen(true);
    if (focusFirstItem) {
      window.requestAnimationFrame(() => {
        const first = attachMenuRef.current?.querySelector<HTMLButtonElement>(
          "button:not(:disabled)"
        );
        first?.focus();
      });
    }
  };

  const closeAttachMenu = (restoreFocus: boolean) => {
    setAttachMenuOpen(false);
    if (restoreFocus) {
      attachButtonRef.current?.focus();
    }
  };

  const finishRailDrag = () => {
    dragPointerIdRef.current = null;
    dragOriginWidthRef.current = null;
    setIsDraggingRail(false);
    if (typeof document !== "undefined") {
      delete document.documentElement.dataset.resizingRail;
    }
  };

  const combinedSendError = localAttachmentError ?? sendError;
  const hasContextBar =
    draft.replyTo !== null || draft.context !== null || draft.attachments.length > 0;

  return (
    <div
      ref={panelRef}
      id="highbay-conversation-panel"
      className={
        "highbay-conversation-card" +
        (maximized ? " highbay-conversation-maximized" : "") +
        (dragDepth > 0 ? " highbay-conversation-drop-active" : "") +
        (isDraggingRail ? " highbay-conversation-resizing" : "")
      }
      tabIndex={-1}
      aria-labelledby="highbay-conversation-title"
      onDragEnter={(event) => {
        if (hasDraggedFiles(event.dataTransfer)) {
          event.preventDefault();
          setDragDepth((prev) => prev + 1);
        }
      }}
      onDragOver={(event) => {
        if (hasDraggedFiles(event.dataTransfer)) {
          event.preventDefault();
          event.dataTransfer.dropEffect = "copy";
        }
      }}
      onDragLeave={(event) => {
        if (hasDraggedFiles(event.dataTransfer)) {
          setDragDepth((prev) => Math.max(0, prev - 1));
        }
      }}
      onDrop={(event) => {
        setDragDepth(0);
        if (!hasDraggedFiles(event.dataTransfer)) {
          return;
        }
        event.preventDefault();
        const files = Array.from(event.dataTransfer.files);
        void attachFiles(files);
      }}
    >
      {!maximized ? (
        <div
          id="highbay-conversation-resizer"
          className="highbay-rail-resizer"
          role="separator"
          aria-orientation="vertical"
          aria-controls="highbay-conversation-panel"
          aria-label="Resize conversation pane"
          aria-valuemin={railBounds.minW}
          aria-valuemax={railBounds.maxW}
          aria-valuenow={currentRailWidth}
          aria-valuetext={`${currentRailWidth} pixels`}
          title="Drag to resize · Double-click to reset"
          tabIndex={0}
          onPointerDown={(event) => {
            if (event.button !== 0) {
              return;
            }
            event.preventDefault();
            dragPointerIdRef.current = event.pointerId;
            dragOriginWidthRef.current = customWidth;
            setIsDraggingRail(true);
            document.documentElement.dataset.resizingRail = "true";
            try {
              event.currentTarget.setPointerCapture(event.pointerId);
            } catch {
              // Synthetic pointer events in unit tests may lack active pointer entries.
            }
            event.currentTarget.focus({ preventScroll: true });
          }}
          onPointerMove={(event) => {
            if (dragPointerIdRef.current !== event.pointerId) {
              return;
            }
            // The rail is a column of the Studio's body; its width is measured
            // from that body's edge.
            const gridEl = event.currentTarget.closest(".studio-body");
            const rect = gridEl?.getBoundingClientRect();
            const rightEdge = rect !== undefined ? rect.right : window.innerWidth || 1280;
            const rtl =
              typeof window.getComputedStyle === "function" &&
              window.getComputedStyle(event.currentTarget).direction === "rtl";
            const proposed = rtl
              ? event.clientX - (rect?.left ?? 0)
              : rightEdge - event.clientX;
            const bounds = computeRailWidthBounds();
            const clamped = Math.min(bounds.maxW, Math.max(bounds.minW, Math.round(proposed)));
            onCustomWidthChange(clamped);
          }}
          onPointerUp={(event) => {
            if (dragPointerIdRef.current !== event.pointerId) {
              return;
            }
            try {
              event.currentTarget.releasePointerCapture(event.pointerId);
            } catch {
              // Ignore already-released pointers.
            }
            finishRailDrag();
          }}
          onPointerCancel={() => {
            const prev = dragOriginWidthRef.current;
            finishRailDrag();
            onCustomWidthChange(prev);
          }}
          onDoubleClick={(event) => {
            event.preventDefault();
            onCustomWidthChange(null);
          }}
          onKeyDown={(event) => {
            if (event.key === "Escape" && dragPointerIdRef.current !== null) {
              event.preventDefault();
              event.stopPropagation();
              const prev = dragOriginWidthRef.current;
              finishRailDrag();
              onCustomWidthChange(prev);
              return;
            }
            const bounds = computeRailWidthBounds();
            const cur = Math.min(
              bounds.maxW,
              Math.max(bounds.minW, customWidth ?? bounds.defaultW)
            );
            const step = event.shiftKey ? RAIL_LARGE_KEY_STEP_PX : RAIL_KEY_STEP_PX;
            const rtl =
              typeof window.getComputedStyle === "function" &&
              window.getComputedStyle(event.currentTarget).direction === "rtl";
            if (event.key === "ArrowLeft" || event.key === "ArrowRight") {
              event.preventDefault();
              const widen = rtl ? event.key === "ArrowRight" : event.key === "ArrowLeft";
              const next = Math.min(
                bounds.maxW,
                Math.max(bounds.minW, cur + (widen ? step : -step))
              );
              onCustomWidthChange(next);
            } else if (event.key === "Home") {
              event.preventDefault();
              onCustomWidthChange(bounds.maxW);
            } else if (event.key === "End") {
              event.preventDefault();
              onCustomWidthChange(bounds.minW);
            } else if (event.key === "Enter") {
              event.preventDefault();
              onCustomWidthChange(null);
            }
          }}
        />
      ) : null}

      <header className="highbay-conversation-header">
        <div className="highbay-conversation-title-row">
          <span
            className={"highbay-role-dot highbay-role-dot-" + guideChip.tone}
            aria-hidden="true"
          />
          <h2 id="highbay-conversation-title" className="highbay-rail-title" tabIndex={-1}>
            Architect
          </h2>
          <span className="highbay-muted highbay-rail-status">
            {guideChip.detail ?? guideChip.statusLabel}
          </span>
        </div>

        <div className="highbay-conversation-header-actions">
          <Button
            id="highbay-conversation-maximize"
            variant="ghost"
            className="highbay-rail-maximize-btn"
            aria-pressed={maximized}
            title={
              maximized
                ? "Return to side-by-side split view (Esc)"
                : "Maximize conversation across workspace"
            }
            onClick={onToggleMaximize}
          >
            {maximized ? (
              <svg
                className="highbay-chat-icon"
                viewBox="0 0 24 24"
                aria-hidden="true"
              >
                <path d="M8 3v5H3" />
                <path d="M16 3v5h5" />
                <path d="M3 16h5v5" />
                <path d="M21 16h-5v5" />
              </svg>
            ) : (
              <svg
                className="highbay-chat-icon"
                viewBox="0 0 24 24"
                aria-hidden="true"
              >
                <path d="M15 3h6v6" />
                <path d="M9 21H3v-6" />
                <path d="M21 3l-7 7" />
                <path d="M3 21l7-7" />
              </svg>
            )}
            <span className="highbay-rail-maximize-label">
              {maximized ? "Split view" : "Maximize"}
            </span>
          </Button>
        </div>
      </header>

      {messagingUnavailable ? (
        <Alert id="highbay-conversation-unavailable" variant="warning" role="status">
          Messaging service is offline. Run <code>highbay up</code> in your terminal to reconnect.
        </Alert>
      ) : null}

      {error !== null ? (
        <Alert id="highbay-conversation-error" variant="destructive" role="alert">
          {error}
        </Alert>
      ) : null}

      <div className="highbay-conversation-stage">
        <div
          id="highbay-conversation-messages"
          ref={messagesContainerRef}
          className="highbay-conversation-messages"
          role="log"
          aria-label="Conversation with Architect"
          aria-live="polite"
          onScroll={(event) => {
            const el = event.currentTarget;
            if (el.clientHeight > 0 || el.scrollHeight > 0) {
              savedScrollTopRef.current = el.scrollTop;
            }
            const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight <= 56;
            stickToBottomRef.current = nearBottom;
            if (nearBottom && showJumpLatest) {
              setShowJumpLatest(false);
            }
          }}
        >
          {conversation === null && loading ? (
            <p className="highbay-muted highbay-conversation-placeholder">Loading messages…</p>
          ) : messages.length === 0 ? (
            <div id="highbay-conversation-empty" className="highbay-conversation-empty-state">
              <p className="highbay-conversation-empty-title">
                {compactWelcomeIdle ? "Chat with your Architect" : "Conversation with Architect"}
              </p>
              <p className="highbay-muted highbay-conversation-placeholder">
                {compactWelcomeIdle
                  ? "Describe your goal on the left, or ask questions, drop specs, and paste screenshots right below."
                  : "Ask questions, refine the plan, attach files or screenshots, or use ↑ / ↓ to recall earlier prompts."}
              </p>
            </div>
          ) : (
            <ol ref={messageListRef} className="highbay-message-list" role="list">
              {messages.map((msg, idx) => {
                const prevMsg = idx > 0 ? messages[idx - 1] : null;
                const parentMsg =
                  msg.reply_to !== undefined &&
                  !(
                    prevMsg !== null &&
                    prevMsg.target === msg.target &&
                    prevMsg.seq === msg.reply_to
                  )
                    ? messages.find(
                        (candidate) =>
                          candidate.target === msg.target && candidate.seq === msg.reply_to
                      ) ?? null
                    : null;
                const { prose: rawProse, attachments: msgAttachments } =
                  extractStudioMessageAttachments(msg.text);
                const prose =
                  rawProse === ""
                    ? ""
                    : formatStudioMessageText(
                        { ...msg, text: rawProse },
                        snapshot,
                        conversation,
                        changes
                      ).trim();
                const lineCount = prose === "" ? 0 : prose.split("\n").length;
                const isLong =
                  lineCount > LONG_MESSAGE_LINES || prose.length > LONG_MESSAGE_CHARS;
                const isExpanded = expandedLongIds.has(msg.id);

                return (
                  <li
                    key={msg.id}
                    id={messageDomId(msg.target, msg.seq)}
                    className={
                      "highbay-message-item" +
                      (msg.sender_role === "you" ? " highbay-message-you" : "")
                    }
                    data-sender-role={msg.sender_role}
                    data-seq={String(msg.seq)}
                  >
                    <div className="highbay-message-avatar" data-role={msg.sender_role} aria-hidden="true">
                      {senderInitial(msg.sender_role)}
                    </div>

                    <div className="highbay-message-main">
                      <div className="highbay-message-meta">
                        <div className="highbay-message-meta-left">
                          <span className="highbay-message-sender" data-role={msg.sender_role}>
                            {SENDER_TITLES[msg.sender_role]}
                          </span>
                          {(() => {
                            const addressedTo = extractAddressedWorkerLabel(msg, snapshot);
                            return addressedTo !== null ? (
                              <span className="highbay-message-recipient-tag">
                                → {addressedTo}
                              </span>
                            ) : null;
                          })()}
                          <time
                            className="highbay-muted highbay-message-time"
                            dateTime={new Date(msg.sent_at_ms).toISOString()}
                            title={new Date(msg.sent_at_ms).toLocaleString()}
                          >
                            {formatMessageTime(msg.sent_at_ms)}
                          </time>
                        </div>

                        {msg.target.startsWith("#") ? (
                          <div className="highbay-message-actions">
                            <button
                              type="button"
                              className="highbay-message-reply-btn"
                              disabled={disabled || sending}
                              onClick={() => {
                                onDraftChange({ replyTo: msg.seq });
                                composerInputRef.current?.focus();
                              }}
                            >
                              Reply
                            </button>
                          </div>
                        ) : null}
                      </div>

                      {parentMsg !== null ? (
                        <button
                          type="button"
                          className="highbay-message-parent-quote"
                          onClick={() => {
                            const el = document.getElementById(
                              messageDomId(parentMsg.target, parentMsg.seq)
                            );
                            el?.scrollIntoView({ behavior: "smooth", block: "nearest" });
                          }}
                        >
                          <span aria-hidden="true">↳</span>
                          <span className="highbay-parent-quote-sender">
                            {SENDER_TITLES[parentMsg.sender_role]}
                          </span>
                          <span className="highbay-parent-quote-excerpt">
                            {singleLineExcerpt(
                              formatStudioMessageText(parentMsg, snapshot, conversation, changes)
                            )}
                          </span>
                        </button>
                      ) : null}

                      {prose !== "" ? (
                        <div
                          className={
                            "highbay-message-body" +
                            (isLong && !isExpanded ? " highbay-message-body-clamped" : "")
                          }
                        >
                          {renderMessageMarkdown(prose)}
                        </div>
                      ) : null}

                      {isLong ? (
                        <button
                          type="button"
                          className="highbay-clamp-toggle-btn"
                          onClick={() => {
                            setExpandedLongIds((prev) => {
                              const next = new Set(prev);
                              if (next.has(msg.id)) {
                                next.delete(msg.id);
                              } else {
                                next.add(msg.id);
                              }
                              return next;
                            });
                          }}
                        >
                          {isExpanded
                            ? "Show less"
                            : lineCount > LONG_MESSAGE_LINES
                            ? `Show full message (${lineCount} lines)`
                            : "Show full message"}
                        </button>
                      ) : null}

                      {msgAttachments.length > 0 ? (
                        <div className="highbay-message-attachments">
                          {msgAttachments.map((att, attIdx) => (
                            <div
                              key={`${msg.id}-att-${attIdx}`}
                              className="highbay-message-attachment-item"
                            >
                              <div className="highbay-attachment-pill">
                                <AttachmentIcon mediaType={att.mediaType} />
                                <span className="highbay-attachment-name">{att.name}</span>
                                <span className="highbay-muted highbay-attachment-meta">
                                  {att.sizeLabel}
                                </span>
                              </div>
                            </div>
                          ))}
                        </div>
                      ) : null}
                    </div>
                  </li>
                );
              })}
            </ol>
          )}

          {liveActivity !== null ? (
            <div
              id="highbay-conversation-activity"
              className={
                "highbay-waiting-row" +
                (liveActivity.tone === "attention" ? " highbay-waiting-row-attention" : "")
              }
              data-tone={liveActivity.tone}
              role="status"
              aria-live="polite"
            >
              {liveActivity.tone === "attention" ? (
                <span
                  className="highbay-role-dot highbay-role-dot-attention"
                  aria-hidden="true"
                />
              ) : (
                <span className="highbay-waiting-dots" aria-hidden="true">
                  <span className="highbay-waiting-dot" />
                  <span className="highbay-waiting-dot" />
                  <span className="highbay-waiting-dot" />
                </span>
              )}
              <span className="highbay-waiting-label">{liveActivity.label}</span>
              {liveActivity.attentionRole !== null ? (
                <button
                  id="highbay-conversation-open-terminal"
                  type="button"
                  className="highbay-link-btn"
                  disabled={disabled}
                  onClick={(event) =>
                    onOpenRoleTerminal(liveActivity.attentionRole!, event.currentTarget)
                  }
                >
                  Open terminal
                </button>
              ) : null}
            </div>
          ) : null}
        </div>

        {showJumpLatest ? (
          <button
            id="highbay-conversation-jump-latest"
            type="button"
            className="highbay-jump-latest-pill"
            onClick={scrollToLatest}
          >
            ↓ Latest
          </button>
        ) : null}

        {dragDepth > 0 ? (
          <div className="highbay-drop-overlay" aria-hidden="true">
            <span>Drop files or screenshots to attach</span>
          </div>
        ) : null}
      </div>

      <footer className="highbay-composer-dock">
        {staleContextBanner}

        {needsGuideStartForSend && agentOptionsError !== null ? (
          <Alert variant="warning" role="status" className="highbay-inline-alert">
            <span>Could not detect installed agents: {agentOptionsError} </span>
            <button
              type="button"
              className="highbay-link-btn"
              disabled={disabled || agentOptionsLoading}
              onClick={onRetryAgentOptions}
            >
              Retry
            </button>
          </Alert>
        ) : null}

        <form
          id="highbay-composer-form"
          className="highbay-composer-card"
          method="post"
          action="/team/messages"
          aria-label={"Message " + recipientLabel(effectiveRecipient)}
          noValidate={true}
          onSubmit={(event) => {
            event.preventDefault();
            if (canSend) {
              hadFocusOnSendRef.current =
                document.activeElement === composerInputRef.current ||
                document.activeElement === submitButtonRef.current;
              setLocalAttachmentError(null);
              onSend();
            }
          }}
        >
          {availableRecipients.length > 1 ? (
            <div
              id="highbay-composer-recipients"
              className="highbay-composer-recipients"
              role="radiogroup"
              aria-label="Send message to"
              onKeyDown={(event) => {
                if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") {
                  return;
                }
                event.preventDefault();
                const curIdx = Math.max(0, availableRecipients.indexOf(effectiveRecipient));
                const nextIdx =
                  (curIdx + (event.key === "ArrowLeft" ? -1 : 1) + availableRecipients.length) %
                  availableRecipients.length;
                const nextRecipient = availableRecipients[nextIdx];
                const nextCtx = isContextAllowedForRecipient(draft.context, nextRecipient)
                  ? draft.context
                  : null;
                onDraftChange({
                  to: nextRecipient,
                  context: nextCtx,
                  ...(nextCtx === null ? { seededText: undefined } : {}),
                });
                window.requestAnimationFrame(() => {
                  document.getElementById("highbay-recipient-" + nextRecipient)?.focus();
                });
              }}
            >
              <span className="highbay-muted highbay-recipient-prefix" aria-hidden="true">
                To:
              </span>
              {availableRecipients.map((recipient) => {
                const selected = effectiveRecipient === recipient;
                return (
                  <button
                    key={recipient}
                    id={"highbay-recipient-" + recipient}
                    type="button"
                    role="radio"
                    aria-checked={selected}
                    tabIndex={selected ? 0 : -1}
                    className="highbay-recipient-pill"
                    disabled={disabled || sending}
                    onClick={() => {
                      const nextCtx = isContextAllowedForRecipient(draft.context, recipient)
                        ? draft.context
                        : null;
                      onDraftChange({
                        to: recipient,
                        context: nextCtx,
                        ...(nextCtx === null ? { seededText: undefined } : {}),
                      });
                      composerInputRef.current?.focus();
                    }}
                  >
                    {recipientLabel(recipient)}
                  </button>
                );
              })}
            </div>
          ) : null}

          {hasContextBar ? (
            <div id="highbay-composer-context-bar" className="highbay-composer-context-bar">
              {draft.replyTo !== null ? (
                <div className="highbay-composer-chip" id="highbay-composer-reply-chip">
                  <span className="highbay-composer-chip-text">
                    {replyTargetMessage !== null
                      ? `Replying to ${SENDER_TITLES[replyTargetMessage.sender_role]} · “${singleLineExcerpt(
                          formatStudioMessageText(
                            replyTargetMessage,
                            snapshot,
                            conversation,
                            changes
                          )
                        )}”`
                      : `Replying to message #${draft.replyTo}`}
                  </span>
                  <button
                    type="button"
                    className="highbay-chip-dismiss"
                    aria-label="Cancel reply"
                    disabled={disabled || sending}
                    onClick={() => onDraftChange({ replyTo: null })}
                  >
                    ×
                  </button>
                </div>
              ) : null}

              {draft.context !== null ? (
                <div className="highbay-composer-chip" id="highbay-composer-context-chip">
                  <span className="highbay-composer-chip-text">
                    {describeComposerContext(draft.context, changes)}
                  </span>
                  <button
                    type="button"
                    className="highbay-chip-dismiss"
                    aria-label="Remove attached context"
                    disabled={disabled || sending}
                    onClick={() => onDraftChange({ context: null, seededText: undefined })}
                  >
                    ×
                  </button>
                </div>
              ) : null}

              {draft.attachments.map((att) => (
                <div
                  key={att.id}
                  className="highbay-composer-chip highbay-composer-attachment-chip"
                  data-attachment-name={att.name}
                >
                  <AttachmentIcon mediaType={att.mediaType} />
                  <span className="highbay-composer-chip-text">
                    {att.name}{" "}
                    <span className="highbay-muted">({formatByteSize(att.byteLength)})</span>
                  </span>
                  <button
                    type="button"
                    className="highbay-chip-dismiss"
                    aria-label={"Remove " + att.name}
                    disabled={disabled || sending}
                    onClick={() => {
                      const remaining = draft.attachments.filter((item) => item.id !== att.id);
                      setLocalAttachmentError(null);
                      onDraftChange({ attachments: remaining });
                    }}
                  >
                    ×
                  </button>
                </div>
              ))}
            </div>
          ) : null}

          <div className="highbay-composer-input-row">
            <label htmlFor="highbay-composer-input" className="highbay-visually-hidden">
              {"Message " + recipientLabel(effectiveRecipient)}
            </label>
            <textarea
              ref={composerInputRef}
              id="highbay-composer-input"
              name="text"
              className="highbay-composer-textarea"
              rows={1}
              placeholder={recipientPlaceholder(effectiveRecipient)}
              value={draft.text}
              disabled={sending}
              enterKeyHint="send"
              aria-describedby={
                combinedSendError !== null ? "highbay-composer-error" : undefined
              }
              aria-invalid={combinedSendError !== null ? true : undefined}
              onCompositionEnd={(event) => {
                lastCompositionEndAt.current = event.nativeEvent.timeStamp;
              }}
              onPaste={(event) => {
                const items = Array.from(event.clipboardData?.items ?? []);
                const pastedFiles: File[] = [];
                for (const item of items) {
                  if (item.kind === "file") {
                    const file = item.getAsFile();
                    if (file !== null) {
                      pastedFiles.push(file);
                    }
                  }
                }
                if (pastedFiles.length > 0) {
                  if ((event.clipboardData?.getData("text/plain") ?? "") === "") {
                    event.preventDefault();
                  }
                  void attachFiles(pastedFiles);
                }
              }}
              onKeyDown={(event) => {
                const native = event.nativeEvent;
                const composing =
                  native.isComposing ||
                  native.keyCode === 229 ||
                  (lastCompositionEndAt.current !== null &&
                    Math.abs(native.timeStamp - lastCompositionEndAt.current) < 50);

                if (event.key === "Enter" && !event.shiftKey) {
                  event.preventDefault();
                  if (composing) {
                    return;
                  }
                  if (canSend) {
                    event.currentTarget.form?.requestSubmit(submitButtonRef.current ?? undefined);
                  }
                  return;
                }

                if (
                  event.key === "Escape" &&
                  !composing &&
                  !event.shiftKey &&
                  !event.ctrlKey &&
                  !event.metaKey &&
                  !event.altKey
                ) {
                  if (attachMenuOpen) {
                    event.preventDefault();
                    event.stopPropagation();
                    closeAttachMenu(false);
                    return;
                  }
                  if (historyBrowse !== undefined) {
                    event.preventDefault();
                    event.stopPropagation();
                    pendingCaretOffsetRef.current = historyBrowse.liveText.length;
                    onDraftChange({
                      text: historyBrowse.liveText,
                      historyBrowse: undefined,
                    });
                    return;
                  }
                  if (draft.replyTo !== null) {
                    event.preventDefault();
                    event.stopPropagation();
                    onDraftChange({ replyTo: null });
                    return;
                  }
                }

                // Shell-style ArrowUp / ArrowDown input history preserving the live draft.
                if (
                  !composing &&
                  !attachMenuOpen &&
                  !event.shiftKey &&
                  !event.ctrlKey &&
                  !event.metaKey &&
                  !event.altKey
                ) {
                  const textarea = event.currentTarget;
                  if (
                    event.key === "ArrowUp" &&
                    userHistory.length > 0 &&
                    isCaretOnFirstLine(textarea)
                  ) {
                    if (historyBrowse === undefined) {
                      const nextIdx = userHistory.length - 1;
                      const recalled = userHistory[nextIdx];
                      event.preventDefault();
                      pendingCaretOffsetRef.current = recalled.length;
                      onDraftChange({
                        text: recalled,
                        historyBrowse: {
                          cursor: nextIdx,
                          liveText: draft.text,
                          edits: {},
                        },
                      });
                    } else {
                      const clampedCur = Math.min(historyBrowse.cursor, userHistory.length);
                      if (clampedCur > 0) {
                        const nextIdx = clampedCur - 1;
                        const recalled =
                          historyBrowse.edits[nextIdx] ?? userHistory[nextIdx];
                        event.preventDefault();
                        pendingCaretOffsetRef.current = recalled.length;
                        onDraftChange({
                          text: recalled,
                          historyBrowse: {
                            ...historyBrowse,
                            cursor: nextIdx,
                          },
                        });
                      }
                    }
                    return;
                  }

                  if (
                    event.key === "ArrowDown" &&
                    historyBrowse !== undefined &&
                    isCaretOnLastLine(textarea)
                  ) {
                    event.preventDefault();
                    if (historyBrowse.cursor + 1 < userHistory.length) {
                      const nextIdx = historyBrowse.cursor + 1;
                      const recalled =
                        historyBrowse.edits[nextIdx] ?? userHistory[nextIdx];
                      pendingCaretOffsetRef.current = recalled.length;
                      onDraftChange({
                        text: recalled,
                        historyBrowse: {
                          ...historyBrowse,
                          cursor: nextIdx,
                        },
                      });
                    } else {
                      pendingCaretOffsetRef.current = historyBrowse.liveText.length;
                      onDraftChange({
                        text: historyBrowse.liveText,
                        historyBrowse: undefined,
                      });
                    }
                  }
                }
              }}
              onInput={(event) => {
                const nextVal = event.currentTarget.value;
                syncTextareaHeightFallback(event.currentTarget);
                const mention = parseLeadingRecipientMention(nextVal, availableRecipients);
                if (mention !== null) {
                  setLocalAttachmentError(null);
                  const nextCtx = isContextAllowedForRecipient(draft.context, mention.to)
                    ? draft.context
                    : null;
                  pendingCaretOffsetRef.current = mention.rest.length;
                  onDraftChange({
                    to: mention.to,
                    text: mention.rest,
                    context: nextCtx,
                    historyBrowse: undefined,
                    ...(nextCtx === null ? { seededText: undefined } : {}),
                  });
                  return;
                }
                if (nextVal !== draft.text) {
                  setLocalAttachmentError(null);
                  if (historyBrowse !== undefined) {
                    onDraftChange({
                      text: nextVal,
                      historyBrowse: {
                        ...historyBrowse,
                        edits: {
                          ...historyBrowse.edits,
                          [historyBrowse.cursor]: nextVal,
                        },
                      },
                    });
                  } else {
                    onDraftChange({ text: nextVal });
                  }
                }
              }}
              onChange={(event) => {
                const nextVal = event.currentTarget.value;
                const mention = parseLeadingRecipientMention(nextVal, availableRecipients);
                if (mention !== null) {
                  setLocalAttachmentError(null);
                  const nextCtx = isContextAllowedForRecipient(draft.context, mention.to)
                    ? draft.context
                    : null;
                  pendingCaretOffsetRef.current = mention.rest.length;
                  onDraftChange({
                    to: mention.to,
                    text: mention.rest,
                    context: nextCtx,
                    historyBrowse: undefined,
                    ...(nextCtx === null ? { seededText: undefined } : {}),
                  });
                  return;
                }
                if (nextVal !== draft.text) {
                  setLocalAttachmentError(null);
                  if (historyBrowse !== undefined) {
                    onDraftChange({
                      text: nextVal,
                      historyBrowse: {
                        ...historyBrowse,
                        edits: {
                          ...historyBrowse.edits,
                          [historyBrowse.cursor]: nextVal,
                        },
                      },
                    });
                  } else {
                    onDraftChange({ text: nextVal });
                  }
                }
              }}
            />
          </div>

          <div className="highbay-composer-toolbar">
            <div className="highbay-composer-toolbar-left">
              <div className="highbay-composer-attach-wrap">
                <button
                  ref={attachButtonRef}
                  id="highbay-composer-attach-btn"
                  type="button"
                  className="highbay-composer-icon-btn"
                  aria-label="Attach files or plan context"
                  aria-haspopup="menu"
                  aria-expanded={attachMenuOpen}
                  aria-controls="highbay-composer-attach-menu"
                  title="Attach files, screenshots, or plan context"
                  disabled={disabled || sending}
                  onClick={() => {
                    if (attachMenuOpen) {
                      closeAttachMenu(false);
                    } else {
                      openAttachMenu(false);
                    }
                  }}
                  onKeyDown={(event) => {
                    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
                      event.preventDefault();
                      openAttachMenu(true);
                    }
                  }}
                >
                  <svg className="highbay-chat-icon" viewBox="0 0 24 24" aria-hidden="true">
                    <path d="M12 5v14" />
                    <path d="M5 12h14" />
                  </svg>
                </button>

                <input
                  ref={fileInputRef}
                  id="highbay-composer-file-input"
                  type="file"
                  multiple={true}
                  className="highbay-visually-hidden"
                  tabIndex={-1}
                  disabled={disabled || sending}
                  onChange={(event) => {
                    const chosen = Array.from(event.currentTarget.files ?? []);
                    event.currentTarget.value = "";
                    void attachFiles(chosen);
                  }}
                />

                {attachMenuOpen ? (
                  <div
                    ref={attachMenuRef}
                    id="highbay-composer-attach-menu"
                    className="highbay-attach-menu"
                    role="menu"
                    aria-labelledby="highbay-composer-attach-btn"
                    onKeyDown={(event) => {
                      if (event.key === "Escape") {
                        event.preventDefault();
                        event.stopPropagation();
                        closeAttachMenu(true);
                        return;
                      }
                      if (event.key === "Tab") {
                        setAttachMenuOpen(false);
                        return;
                      }
                      if (
                        event.key === "ArrowDown" ||
                        event.key === "ArrowUp" ||
                        event.key === "Home" ||
                        event.key === "End"
                      ) {
                        const items = Array.from(
                          event.currentTarget.querySelectorAll<HTMLButtonElement>(
                            "button:not(:disabled)"
                          )
                        );
                        if (items.length === 0) {
                          return;
                        }
                        event.preventDefault();
                        const activeEl =
                          document.activeElement instanceof HTMLButtonElement
                            ? document.activeElement
                            : null;
                        const curIdx = activeEl !== null ? items.indexOf(activeEl) : -1;
                        const nextIdx =
                          event.key === "Home"
                            ? 0
                            : event.key === "End"
                            ? items.length - 1
                            : curIdx < 0
                            ? 0
                            : (curIdx +
                                (event.key === "ArrowUp" ? -1 : 1) +
                                items.length) %
                              items.length;
                        items[nextIdx].focus({ preventScroll: true });
                      }
                    }}
                  >
                    <button
                      id="highbay-attach-files-item"
                      type="button"
                      role="menuitem"
                      className="highbay-attach-menu-item"
                      onClick={() => {
                        setAttachMenuOpen(false);
                        fileInputRef.current?.click();
                      }}
                    >
                      <svg className="highbay-chat-icon-sm" viewBox="0 0 24 24" aria-hidden="true">
                        <path d="m21.44 11.05-9.19 9.19a6 6 0 0 1-8.49-8.49l8.57-8.57A4 4 0 1 1 18 8.84l-8.59 8.57a2 2 0 0 1-2.83-2.83l8.49-8.48" />
                      </svg>
                      <span>Attach files or screenshots…</span>
                    </button>

                    {contextOptions.length > 0 ? <hr className="highbay-attach-sep" /> : null}

                    {contextOptions.map((opt) => (
                      <button
                        key={opt.key}
                        type="button"
                        role="menuitem"
                        className="highbay-attach-menu-item"
                        data-context-key={opt.key}
                        onClick={() => {
                          setAttachMenuOpen(false);
                          onDraftChange({ context: opt.context });
                          composerInputRef.current?.focus();
                        }}
                      >
                        <span className="highbay-attach-item-group">{opt.group}</span>
                        <span className="highbay-attach-item-label">{opt.label}</span>
                      </button>
                    ))}
                  </div>
                ) : null}
              </div>

              {needsGuideStartForSend && agentOptionsError === null ? (
                <div className="highbay-guide-start-hint" id="highbay-rail-guide-choice">
                  <span className="highbay-muted">
                    Starts{" "}
                    <strong>
                      {selectedGuideOption !== undefined
                        ? selectedGuideOption.title
                        : agentOptionsLoading
                        ? "detecting…"
                        : "choose agent"}
                    </strong>
                  </span>
                  <button
                    type="button"
                    className="highbay-link-btn"
                    disabled={disabled || sending}
                    onClick={onOpenAgentSettings}
                  >
                    Change
                  </button>
                </div>
              ) : historyBrowse !== undefined && userHistory.length > 0 ? (
                <span className="highbay-muted highbay-history-hint" id="highbay-composer-history-hint">
                  History {Math.min(historyBrowse.cursor + 1, userHistory.length)}/{userHistory.length} · ↓ for current edit
                </span>
              ) : null}
            </div>

            <div className="highbay-composer-toolbar-right">
              {textRuneCount >= CHAR_COUNTER_THRESHOLD ? (
                <span
                  className={
                    "highbay-char-count" +
                    (textRuneCount > MAX_COMPOSER_TEXT_RUNES ? " highbay-char-count-over" : "")
                  }
                >
                  {textRuneCount.toLocaleString()} / {MAX_COMPOSER_TEXT_RUNES.toLocaleString()}
                </span>
              ) : null}

              <Button
                ref={submitButtonRef}
                id="highbay-composer-send"
                type="submit"
                variant={primarySend ? "primary" : "secondary"}
                className="highbay-composer-send-btn"
                disabled={!canSend}
              >
                {sending ? "Sending…" : "Send"}
              </Button>
            </div>
          </div>

          {combinedSendError !== null ? (
            <div id="highbay-composer-error" className="highbay-composer-feedback" role="alert">
              {combinedSendError}
            </div>
          ) : null}
        </form>
      </footer>
    </div>
  );
}

function escapeRegExp(literal: string): string {
  return literal.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function recipientLabel(to: ComposerRecipient): string {
  switch (to) {
    case "guide":
      return "Architect";
    case "skeptic":
      return "Skeptic";
    case "builder":
      return "Builder";
    case "test_writer":
      return "Tester";
    case "team":
      return "Team";
  }
}

function recipientPlaceholder(to: ComposerRecipient): string {
  switch (to) {
    case "guide":
      return "Ask or steer the Architect… (Enter to send, ↑ for history)";
    case "skeptic":
      return "Message Skeptic… (Enter to send, ↑ for history)";
    case "builder":
      return "Message Builder… (Enter to send, ↑ for history)";
    case "test_writer":
      return "Message Tester… (Enter to send, ↑ for history)";
    case "team":
      return "Message the whole team… (Enter to send, ↑ for history)";
  }
}

function parseLeadingRecipientMention(
  raw: string,
  allowed: readonly ComposerRecipient[],
): { to: ComposerRecipient; rest: string } | null {
  const guideMatch = /^@(?:architect|guide)\s+([\s\S]*)$/i.exec(raw);
  if (guideMatch !== null && allowed.includes("guide")) {
    return { to: "guide", rest: guideMatch[1] };
  }
  const builderMatch = /^@builder\s+([\s\S]*)$/i.exec(raw);
  if (builderMatch !== null && allowed.includes("builder")) {
    return { to: "builder", rest: builderMatch[1] };
  }
  const testerMatch = /^@(?:tester|test[-_]writer)\s+([\s\S]*)$/i.exec(raw);
  if (testerMatch !== null && allowed.includes("test_writer")) {
    return { to: "test_writer", rest: testerMatch[1] };
  }
  const teamMatch = /^@(?:team|everyone)\s+([\s\S]*)$/i.exec(raw);
  if (teamMatch !== null && allowed.includes("team")) {
    return { to: "team", rest: teamMatch[1] };
  }
  return null;
}

function extractAddressedWorkerLabel(
  msg: TeamMessage,
  snapshot: TeamSnapshot | null,
): string | null {
  if (msg.sender_role !== "you") {
    return null;
  }
  const builderHandle = snapshot?.roles.find((r) => r.role === "builder")?.handle ?? "";
  if (
    (builderHandle !== "" &&
      new RegExp("^@" + escapeRegExp(builderHandle) + "\\s+").test(msg.text)) ||
    /^@builder(?:-[a-z0-9_-]+)?\s+/i.test(msg.text)
  ) {
    return "Builder";
  }
  const testerHandle = snapshot?.roles.find((r) => r.role === "test_writer")?.handle ?? "";
  if (
    (testerHandle !== "" &&
      new RegExp("^@" + escapeRegExp(testerHandle) + "\\s+").test(msg.text)) ||
    /^@test[-_]writer(?:-[a-z0-9_-]+)?\s+/i.test(msg.text)
  ) {
    return "Tester";
  }
  return null;
}

function senderInitial(role: TeamMessage["sender_role"]): string {
  switch (role) {
    case "you":
      return "Y";
    case "guide":
      return "A";
    case "skeptic":
      return "S";
    case "builder":
      return "B";
    case "test_writer":
      return "T";
    case "service":
      return "H";
    case "peer":
      return "P";
  }
}

function boundAttachmentFileName(name: string, maxChars: number): string {
  const chars = Array.from(name);
  if (chars.length <= maxChars) {
    return name;
  }
  const dotIdx = name.lastIndexOf(".");
  if (dotIdx > 0) {
    const extChars = Array.from(name.slice(dotIdx));
    if (extChars.length <= 16 && extChars.length < maxChars) {
      return chars.slice(0, maxChars - extChars.length).join("") + extChars.join("");
    }
  }
  return chars.slice(0, maxChars).join("");
}

// measureCaretOnVisualBoundary checks both hard newlines and soft-wrapped visual
// lines inside textarea using a single-Text-node Range measurement so ArrowUp and
// ArrowDown move the caret within wrapped paragraphs before stepping history.
function measureCaretOnVisualBoundary(
  textarea: HTMLTextAreaElement,
  boundary: "first" | "last",
): boolean {
  if (textarea.selectionStart !== textarea.selectionEnd) {
    return false;
  }
  const val = textarea.value;
  const pos = textarea.selectionStart;
  if (boundary === "first") {
    if (pos === 0 || val === "") {
      return true;
    }
    if (val.slice(0, pos).includes("\n")) {
      return false;
    }
  } else {
    if (pos >= val.length || val === "") {
      return true;
    }
    if (val.slice(pos).includes("\n")) {
      return false;
    }
  }
  if (
    textarea.clientWidth <= 0 ||
    typeof document === "undefined" ||
    typeof document.createRange !== "function" ||
    typeof window === "undefined" ||
    typeof window.getComputedStyle !== "function" ||
    document.body === null
  ) {
    return true;
  }
  const cs = window.getComputedStyle(textarea);
  const mirror = document.createElement("div");
  mirror.setAttribute("aria-hidden", "true");
  mirror.style.position = "fixed";
  mirror.style.top = "0";
  mirror.style.left = "-9999px";
  mirror.style.visibility = "hidden";
  mirror.style.pointerEvents = "none";
  mirror.style.boxSizing = "border-box";
  mirror.style.border = "0";
  mirror.style.width = `${textarea.clientWidth}px`;
  mirror.style.paddingTop = cs.paddingTop;
  mirror.style.paddingRight = cs.paddingRight;
  mirror.style.paddingBottom = cs.paddingBottom;
  mirror.style.paddingLeft = cs.paddingLeft;
  mirror.style.fontFamily = cs.fontFamily;
  mirror.style.fontSize = cs.fontSize;
  mirror.style.fontWeight = cs.fontWeight;
  mirror.style.fontStyle = cs.fontStyle;
  mirror.style.fontVariant = cs.fontVariant;
  mirror.style.fontStretch = cs.fontStretch;
  mirror.style.lineHeight = cs.lineHeight;
  mirror.style.letterSpacing = cs.letterSpacing;
  mirror.style.wordSpacing = cs.wordSpacing;
  mirror.style.textIndent = cs.textIndent;
  mirror.style.textTransform = cs.textTransform;
  mirror.style.tabSize = cs.tabSize;
  mirror.style.whiteSpace = "pre-wrap";
  mirror.style.overflowWrap = cs.overflowWrap || "break-word";
  mirror.style.wordBreak = cs.wordBreak;

  const textNode = document.createTextNode(val);
  mirror.appendChild(textNode);
  document.body.appendChild(mirror);
  try {
    const range = document.createRange();
    if (boundary === "first") {
      range.setStart(textNode, 0);
      range.setEnd(textNode, 1);
      const firstRect = range.getBoundingClientRect();
      const probeIdx = pos < val.length ? pos : val.length - 1;
      range.setStart(textNode, probeIdx);
      range.setEnd(textNode, probeIdx + 1);
      const caretRect = range.getBoundingClientRect();
      if (firstRect.height === 0 && caretRect.height === 0) {
        return true;
      }
      return caretRect.top <= firstRect.top + 2;
    }
    range.setStart(textNode, val.length - 1);
    range.setEnd(textNode, val.length);
    const lastRect = range.getBoundingClientRect();
    range.setStart(textNode, pos);
    range.setEnd(textNode, pos + 1);
    const caretRect = range.getBoundingClientRect();
    if (lastRect.height === 0 && caretRect.height === 0) {
      return true;
    }
    return caretRect.top >= lastRect.top - 2;
  } finally {
    mirror.remove();
  }
}

function isCaretOnFirstLine(textarea: HTMLTextAreaElement): boolean {
  return measureCaretOnVisualBoundary(textarea, "first");
}

function isCaretOnLastLine(textarea: HTMLTextAreaElement): boolean {
  return measureCaretOnVisualBoundary(textarea, "last");
}

function syncTextareaHeightFallback(textarea: HTMLTextAreaElement | null) {
  if (textarea === null) {
    return;
  }
  if (
    typeof CSS !== "undefined" &&
    typeof CSS.supports === "function" &&
    CSS.supports("field-sizing", "content")
  ) {
    textarea.style.height = "";
    return;
  }
  textarea.style.height = "auto";
  if (textarea.value !== "") {
    textarea.style.height = `${Math.min(textarea.scrollHeight, 180)}px`;
  }
}

function computeRailWidthBounds(): { minW: number; maxW: number; defaultW: number } {
  const vw =
    typeof window !== "undefined" && Number.isFinite(window.innerWidth) && window.innerWidth > 0
      ? window.innerWidth
      : 1280;
  const maxW = Math.max(RAIL_MIN_WIDTH_PX, Math.round(vw - RAIL_STAGE_FLOOR_PX));
  const minW = Math.min(RAIL_MIN_WIDTH_PX, maxW);
  const defaultW = Math.min(maxW, Math.max(minW, Math.round(Math.min(468, Math.max(368, vw * 0.31)))));
  return { minW, maxW, defaultW };
}

function hasDraggedFiles(dt: DataTransfer | null): boolean {
  if (dt === null) {
    return false;
  }
  return Array.from(dt.types ?? []).includes("Files");
}

function formatByteSize(bytes: number): string {
  if (bytes < 1024) {
    return `${bytes} B`;
  }
  if (bytes < 1024 * 1024) {
    const kb = bytes / 1024;
    return kb < 10 ? `${kb.toFixed(1)} KB` : `${Math.round(kb)} KB`;
  }
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function guessExtensionFromMime(mime: string): string {
  switch (mime.toLowerCase()) {
    case "image/png":
      return ".png";
    case "image/jpeg":
      return ".jpg";
    case "image/webp":
      return ".webp";
    case "image/gif":
      return ".gif";
    case "image/svg+xml":
      return ".svg";
    case "application/pdf":
      return ".pdf";
    case "text/markdown":
      return ".md";
    case "application/json":
      return ".json";
    default:
      return ".txt";
  }
}

function guessMimeFromFilename(name: string): string {
  const dot = name.lastIndexOf(".");
  const ext = dot >= 0 ? name.slice(dot).toLowerCase() : "";
  switch (ext) {
    case ".png":
      return "image/png";
    case ".jpg":
    case ".jpeg":
      return "image/jpeg";
    case ".webp":
      return "image/webp";
    case ".gif":
      return "image/gif";
    case ".svg":
      return "image/svg+xml";
    case ".pdf":
      return "application/pdf";
    case ".md":
      return "text/markdown";
    case ".json":
      return "application/json";
    case ".yaml":
    case ".yml":
      return "application/yaml";
    default:
      return "text/plain";
  }
}

async function readUploadedFileBytes(file: File): Promise<Uint8Array> {
  if (typeof file.arrayBuffer === "function") {
    return new Uint8Array(await file.arrayBuffer());
  }
  return await new Promise<Uint8Array>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      if (reader.result instanceof ArrayBuffer) {
        resolve(new Uint8Array(reader.result));
      } else {
        reject(new Error("Unsupported FileReader result"));
      }
    };
    reader.onerror = () => reject(reader.error ?? new Error("File read failed"));
    reader.readAsArrayBuffer(file);
  });
}

function buildAttachContextOptions(
  changes: readonly ChangeListItem[],
  activeCard: ChangeCardResult | null,
  activeArchitecture: ArchitecturePreviewResult | null,
  recipient: ComposerRecipient = "guide",
): AttachContextOption[] {
  const options: AttachContextOption[] = [];

  if (activeCard !== null) {
    if (recipient === "guide") {
      const latestRev =
        activeCard.proposed_revision?.request_revision ?? activeCard.request_revision;
      options.push({
        key: "change:" + activeCard.change_id,
        group: "Change",
        label: changeShortTitle(activeCard.summary, activeCard.change_id, 38),
        context: {
          type: "refine_change",
          value: {
            change_id: activeCard.change_id,
            request_revision: latestRev,
          },
        },
      });
    }

    const stories = activeCard.proposed_revision?.stories ?? activeCard.stories ?? [];
    for (const story of stories) {
      for (const flow of story.flows) {
        if (options.length >= 5) {
          break;
        }
        options.push({
          key: `flow:${story.name}:${flow.key}`,
          group: "Journey",
          label: flow.title || humanizeSlug(flow.key),
          context: {
            type: "story_flow",
            value: {
              change_id: activeCard.change_id,
              story: story.name,
              flow_key: flow.key,
            },
          },
        });
      }
    }

    for (const elem of (activeArchitecture?.containers ?? []).slice(0, 3)) {
      options.push({
        key: "arch:" + elem.id,
        group: "Component",
        label: elem.name,
        context: {
          type: "architecture_element",
          value: {
            change_id: activeCard.change_id,
            element_id: elem.id,
            element_name: elem.name,
          },
        },
      });
    }
  }

  if (recipient === "guide" && changes.length > 0) {
    options.push({
      key: "new_change",
      group: "New",
      label: "Separate Change Card",
      context: {
        type: "new_change",
        value: { scope: "separate_card" },
      },
    });
  }

  return options;
}

// computeLiveActivity derives a single calm, truthful inline status row when an
// agent is about to reply, actively working, or paused waiting on terminal input.
function computeLiveActivity(
  sending: boolean,
  sendingTo: ComposerRecipient,
  snapshot: TeamSnapshot | null,
  changeList: ChangeList | null,
  storyRefresh: StoryRefreshResult | null,
  newestMessage: TeamMessage | undefined,
  awaitingSentMessageId: string | null,
  awaitingRecipient: ComposerRecipient | null,
): LiveActivityPresentation | null {
  const roles = snapshot?.roles ?? [];
  const guide = roles.find((r) => r.role === "guide");
  const builder = roles.find((r) => r.role === "builder");
  const tester = roles.find((r) => r.role === "test_writer");

  // 1. Attention needed in terminal takes highest priority so the user sees why work paused.
  for (const roleState of [guide, builder, tester]) {
    if (roleState !== undefined && roleState.state === "needs_you") {
      const roleTitle = ROLE_TITLES[roleState.role];
      const reason = describeRoleAttention(roleState.attention);
      return {
        tone: "attention",
        label: `${roleTitle} · ${reason}`,
        attentionRole: roleState.has_terminal ? roleState.role : null,
      };
    }
  }

  if (sending) {
    return {
      tone: "working",
      label: `Sending to ${recipientLabel(sendingTo)}…`,
      attentionRole: null,
    };
  }

  if (guide?.state === "starting") {
    return {
      tone: "working",
      label: "Architect · Starting…",
      attentionRole: null,
    };
  }

  if (guide?.state === "working") {
    const step = describeArchitectLiveStep(guide.activity, changeList, storyRefresh);
    return {
      tone: "working",
      label: `Architect · ${step}`,
      attentionRole: null,
    };
  }

  if (
    awaitingSentMessageId !== null &&
    newestMessage !== undefined &&
    newestMessage.id === awaitingSentMessageId &&
    newestMessage.sender_role === "you"
  ) {
    const targetTo = awaitingRecipient ?? "guide";
    const targetRoleState =
      targetTo === "builder"
        ? builder
        : targetTo === "test_writer"
        ? tester
        : guide;
    if (targetRoleState?.state !== "error" && targetRoleState?.state !== "ended") {
      return {
        tone: "working",
        label: `${recipientLabel(targetTo)} · Preparing reply…`,
        attentionRole: null,
      };
    }
  }

  for (const worker of [builder, tester]) {
    if (worker !== undefined && (worker.state === "starting" || worker.state === "working")) {
      const title = ROLE_TITLES[worker.role];
      const step =
        worker.state === "starting"
          ? "Starting…"
          : worker.activity !== undefined && worker.activity !== ""
          ? worker.activity + "…"
          : "Working…";
      return {
        tone: "working",
        label: `${title} · ${step}`,
        attentionRole: null,
      };
    }
  }

  return null;
}

function describeArchitectLiveStep(
  activity: string | undefined,
  changeList: ChangeList | null,
  storyRefresh: StoryRefreshResult | null,
): string {
  if (changeList?.initializing_phase !== undefined && changeList.initializing_phase !== "") {
    return changeList.initializing_phase;
  }
  if (activity !== undefined && activity !== "") {
    return activity.endsWith("…") ? activity : activity + "…";
  }
  switch (changeList?.draft_state) {
    case "editing":
      return "Drafting plan…";
    case "evaluating_story":
      return "Checking design…";
    case "story_ready":
      return "Saving plan…";
    case "story_failed":
      return storyRefresh?.message ?? "Adjusting design…";
  }
  return "Thinking…";
}

function singleLineExcerpt(raw: string, maxChars = 68): string {
  const stripped = raw
    .replace(/\*\*Attached files\*\*[\s\S]*$/m, "")
    .replace(/[`*_>#]+/g, "")
    .replace(/\s+/g, " ")
    .trim();
  if (stripped.length <= maxChars) {
    return stripped;
  }
  return stripped.slice(0, maxChars - 1).trimEnd() + "…";
}

// extractStudioMessageAttachments separates any server-formatted "**Attached files**"
// block from prose so the browser renders crisp attachment pills without exposing
// local cache file paths.
function extractStudioMessageAttachments(text: string): {
  prose: string;
  attachments: ParsedMessageAttachment[];
} {
  const markerRe =
    /(?:^|\n\n|^@[a-zA-Z0-9_-]+\s+)\*\*Attached files\*\* \(read from disk if needed\):\n([\s\S]*)$/;
  const match = markerRe.exec(text);
  if (match === null) {
    return { prose: text, attachments: [] };
  }
  const prose = text.slice(0, match.index).trim();
  const block = match[1];
  const lines = block.split("\n");
  const attachments: ParsedMessageAttachment[] = [];
  for (const line of lines) {
    const bulletMatch = /^- `([^`]+)` \(([^,)]+),\s*([^)]+)\)(?:\s*—\s*saved at `[^`]+`)?$/.exec(
      line
    );
    if (bulletMatch !== null) {
      attachments.push({
        name: bulletMatch[1],
        mediaType: bulletMatch[2].trim(),
        sizeLabel: bulletMatch[3].trim(),
      });
    }
  }

  return attachments.length > 0 ? { prose, attachments } : { prose: text, attachments: [] };
}

function AttachmentIcon({ mediaType }: { mediaType: string }) {
  const isImage = mediaType.toLowerCase().startsWith("image/");
  return isImage ? (
    <svg className="highbay-chat-icon-sm" viewBox="0 0 24 24" aria-hidden="true">
      <rect x="3" y="3" width="18" height="18" rx="2" />
      <circle cx="8.5" cy="8.5" r="1.5" />
      <path d="m21 15-5-5L5 21" />
    </svg>
  ) : (
    <svg className="highbay-chat-icon-sm" viewBox="0 0 24 24" aria-hidden="true">
      <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
      <path d="M14 2v6h6" />
    </svg>
  );
}

// formatStudioMessageText translates Chorus wire mentions (@guide-..., @you-...,
// #proj-...) and machine-appended tool instructions into plain-English Highbay
// Studio roles and context summaries so internal plumbing never leaks to users.
export function formatStudioMessageText(
  msg: TeamMessage,
  snapshot: TeamSnapshot | null,
  conversation: TeamConversation | null,
  changes: readonly ChangeListItem[],
): string {
  const titleForChange = (changeId: string): string => {
    const found = changes.find((c) => c.change_id === changeId);
    return found !== undefined
      ? changeShortTitle(found.summary, found.change_id, 42)
      : humanizeSlug(changeId);
  };

  let out = msg.text;

  // 1. Rewrite machine-appended agent prompt footers from SendMessage(context).
  out = out.replace(
    /(?:^|\n\n)\*\*New Change Card requested:\*\*[^\n]*/g,
    (m) => (m.startsWith("\n\n") ? "\n\n**Context:** New change" : "**Context:** New change")
  );
  out = out.replace(
    /(?:^|\n\n)\*\*Revise this Change Card\*\* \(change `([^`]+)`, latest request revision `[0-9a-f]+`\):[^\n]*/g,
    (m, changeId: string) =>
      `${m.startsWith("\n\n") ? "\n\n" : ""}**Context:** Change “${titleForChange(changeId)}”`
  );
  out = out.replace(
    /(?:^|\n\n)\*\*Revise the draft to implement my answers\*\* \(change `([^`]+)`, request revision `[0-9a-f]+`\):([\s\S]*?)\nRepeat each of these questions' text exactly[^\n]*(?:\n\nThe draft already implements these answers; keep accepting them:(?:\n- [^\n]*)*)?/g,
    (m, changeId: string, bullets: string) => {
      const cleanBullets = bullets.replace(/\n- `[^`]+`: /g, "\n- ");
      return `${m.startsWith("\n\n") ? "\n\n" : ""}**Selected answers for “${titleForChange(
        changeId
      )}”:**${cleanBullets}`;
    }
  );
  out = out.replace(
    /(?:^|\n\n)\*\*Revise the draft to implement my answers\*\* \(change `([^`]+)`, request revision `[0-9a-f]+`\):((?:\n- [^\n]*)*)/g,
    (m, changeId: string, bullets: string) => {
      const cleanBullets = bullets.replace(/\n- `[^`]+`: /g, "\n- ");
      return `${m.startsWith("\n\n") ? "\n\n" : ""}**Selected answers for “${titleForChange(
        changeId
      )}”:**${cleanBullets}`;
    }
  );
  out = out.replace(
    /(?:^|\n\n)\*\*My answers are now what the draft already implements\*\* \(change `([^`]+)`, request revision `[0-9a-f]+`\): no revision is needed for them, an earlier request to change them no longer applies, and a revision that stops accepting them is refused\.((?:\n- [^\n]*)*)/g,
    (m, changeId: string, bullets: string) =>
      `${m.startsWith("\n\n") ? "\n\n" : ""}**Selected answers for “${titleForChange(
        changeId
      )}”:**${bullets}`
  );
  out = out.replace(
    /(?:^|\n\n)\*\*About this architecture element:\*\* ([^\n]+?)\s*\(`[^`]+`\)(?:, change `[^`]+`)?/g,
    (m, elemName: string) =>
      `${m.startsWith("\n\n") ? "\n\n" : ""}**Context:** Component ${elemName.trim()}`
  );
  out = out.replace(
    /(?:^|\n\n)\*\*About this Story:\*\* ([^\n]+?)(?:, flow `([^`]+)`)?(?:, change `[^`]+`)?$/gm,
    (m, storyName: string, flowKey?: string) =>
      `${m.startsWith("\n\n") ? "\n\n" : ""}**Context:** Journey ${
        flowKey ? humanizeSlug(flowKey) : storyName.trim()
      }`
  );

  // 2. Strip leading wake mention added by Chorus routing (@guide-... / @builder-... /
  //    @test-writer-... on user messages, @you-... on agent replies).
  if (msg.sender_role === "you") {
    let strippedLeadingHandle = false;
    for (const r of snapshot?.roles ?? []) {
      if (r.handle !== "") {
        const handleRe = new RegExp("^@" + escapeRegExp(r.handle) + "\\s+");
        if (handleRe.test(out)) {
          out = out.replace(handleRe, "");
          strippedLeadingHandle = true;
          break;
        }
      }
    }
    if (!strippedLeadingHandle) {
      out = out.replace(/^@(?:guide|builder|test[-_]writer)-[a-z0-9_-]+\s+/i, "");
    }
  } else {
    out = out.replace(/^@you(?:-[a-z0-9_-]+)?[,:]?\s+/i, "");
  }

  // 3. Replace remaining Chorus role handles and project channel identifiers.
  if (snapshot !== null) {
    for (const r of snapshot.roles) {
      if (r.handle !== "") {
        const label = ROLE_TITLES[r.role];
        out = out.replace(new RegExp("@" + escapeRegExp(r.handle) + "\\b", "g"), label);
        out = out.replace(new RegExp("\\b" + escapeRegExp(r.handle) + "\\b", "g"), label);
      }
    }
  }
  out = out
    .replace(/@guide-[a-z0-9_-]+\b/gi, "Architect")
    .replace(/\bguide-[0-9a-f]{6,32}\b/gi, "Architect")
    .replace(/@builder-[a-z0-9_-]+\b/gi, "Builder")
    .replace(/\bbuilder-[0-9a-f]{6,32}\b/gi, "Builder")
    .replace(/@test[-_]writer-[a-z0-9_-]+\b/gi, "Tester")
    .replace(/\btest[-_]writer-[0-9a-f]{6,32}\b/gi, "Tester")
    .replace(/@highbay-[a-z0-9_-]+\b/gi, "Highbay")
    .replace(/\bhighbay-[0-9a-f]{6,32}\b/gi, "Highbay")
    .replace(/@you-[a-z0-9_-]+\b/gi, "you")
    .replace(/\byou-[0-9a-f]{6,32}\b/gi, "you");

  if (conversation?.channel) {
    out = out.replace(
      new RegExp(escapeRegExp(conversation.channel) + "\\b", "g"),
      "this project"
    );
  }
  out = out.replace(/#[a-z0-9][a-z0-9_-]*-[0-9a-f]{8,32}\b/gi, "this project");

  return out;
}

// formatMessageTime shows concise local hours and minutes for today's messages
// and includes month/day for older messages.
function formatMessageTime(sentAtMs: number): string {
  const date = new Date(sentAtMs);
  return date.toLocaleString(undefined, {
    ...(date.toDateString() === new Date().toDateString()
      ? {}
      : { month: "short", day: "numeric" }),
    hour: "numeric",
    minute: "2-digit",
  });
}

function isGfmTableDelimiter(line: string): boolean {
  const trimmed = line.trim();
  if (!trimmed.includes("|") && !trimmed.includes("-")) {
    return false;
  }
  const cells = splitGfmTableRow(trimmed);
  return cells.length >= 2 && cells.every((cell) => /^:?-{3,}:?$/.test(cell.trim()));
}

function splitGfmTableRow(line: string): string[] {
  let trimmed = line.trim();
  if (trimmed.startsWith("|")) {
    trimmed = trimmed.slice(1);
  }
  if (trimmed.endsWith("|") && !trimmed.endsWith("\\|")) {
    trimmed = trimmed.slice(0, -1);
  }
  const cells: string[] = [];
  let start = 0;
  let inCode = false;
  for (let i = 0; i < trimmed.length; i++) {
    const ch = trimmed[i];
    if (ch === "`" && trimmed[i - 1] !== "\\") {
      inCode = !inCode;
    } else if (ch === "|" && !inCode && trimmed[i - 1] !== "\\") {
      cells.push(trimmed.slice(start, i).replace(/\\\|/g, "|").trim());
      start = i + 1;
    }
  }
  cells.push(trimmed.slice(start).replace(/\\\|/g, "|").trim());
  return cells;
}

function isMarkdownBlockStart(lines: readonly string[], index: number): boolean {
  const line = lines[index];
  if (
    /^(`{3,}|~{3,})/.test(line) ||
    /^(#{1,4})\s+\S/.test(line) ||
    /^[-*]\s+/.test(line) ||
    /^\d+\.\s+/.test(line) ||
    /^>\s?/.test(line) ||
    /^(?:---+|\*\*\*+)\s*$/.test(line.trim())
  ) {
    return true;
  }
  return (
    line.includes("|") &&
    index + 1 < lines.length &&
    isGfmTableDelimiter(lines[index + 1]) &&
    splitGfmTableRow(line).length === splitGfmTableRow(lines[index + 1]).length
  );
}

// MarkdownCodeBlock renders a fenced code block with language label and accessible Copy button.
function MarkdownCodeBlock({ language, code }: { language: string; code: string }) {
  const [copyStatus, setCopyStatus] = useState<"" | "copied" | "failed">("");
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
      }
    };
  }, []);

  const handleCopy = async () => {
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current);
      timerRef.current = null;
    }
    let ok = false;
    try {
      if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
        await navigator.clipboard.writeText(code);
        ok = true;
      }
    } catch {
      ok = false;
    }
    setCopyStatus(ok ? "copied" : "failed");
    timerRef.current = window.setTimeout(() => {
      setCopyStatus("");
      timerRef.current = null;
    }, 2000);
  };

  return (
    <div className="highbay-md-code-block">
      <div className="highbay-md-code-header">
        <span className="highbay-md-code-lang">{language || "code"}</span>
        <span className="highbay-md-copy-wrap">
          <button
            type="button"
            className="highbay-md-code-copy"
            data-copied={copyStatus === "copied" ? "" : undefined}
            data-failed={copyStatus === "failed" ? "" : undefined}
            aria-label={language ? `Copy ${language} code` : "Copy code"}
            onClick={() => void handleCopy()}
          >
            {copyStatus === "copied" ? "Copied" : copyStatus === "failed" ? "Failed" : "Copy"}
          </button>
          <span className="highbay-visually-hidden" role="status">
            {copyStatus === "copied" ? "Copied" : copyStatus === "failed" ? "Copy failed" : ""}
          </span>
        </span>
      </div>
      <pre className="highbay-md-pre" tabIndex={0}>
        <code>{code}</code>
      </pre>
    </div>
  );
}

// MarkdownOptions adapts renderMessageMarkdown to a document.
export interface MarkdownOptions {
  // text renders a run of text in place of the text itself: a document view
  // uses it to turn the references it knows into links. It receives the
  // plain text between inline marks, the text of bold marks and link
  // labels, and the text of inline code with inCode true. key is unique
  // among the runs of one line.
  text?: (text: string, key: string, inCode: boolean) => React.ReactNode;
  // headingLevel makes "#" headings real headings, "#" being this level (3
  // for <h3>) and each further "#" one level down, as far as <h6>. Without
  // it a heading is a bold paragraph, as in a message.
  headingLevel?: number;
}

// renderMessageMarkdown renders safe React elements for CommonMark / GFM blocks
// (headings, lists, blockquotes, tables, horizontal rules, and fenced code blocks)
// without injecting raw HTML.
export function renderMessageMarkdown(text: string, options: MarkdownOptions = {}): React.ReactNode {
  const renderInlineMarkdown = (line: string) => renderInline(line, options.text);
  const normalized = text.replace(/\r\n/g, "\n");
  const blocks: React.ReactNode[] = [];
  const lines = normalized.split("\n");
  let index = 0;

  while (index < lines.length) {
    const line = lines[index];
    if (line.trim() === "") {
      index++;
      continue;
    }

    const fenceMatch = /^(`{3,}|~{3,})([^\n`]*)$/.exec(line);
    if (fenceMatch !== null) {
      const fence = fenceMatch[1];
      const lang = fenceMatch[2].trim();
      const codeLines: string[] = [];
      index++;
      while (
        index < lines.length &&
        !(
          lines[index].startsWith(fence[0].repeat(fence.length)) &&
          lines[index].replace(new RegExp(`^${escapeRegExp(fence[0])}+`), "").trim() === ""
        )
      ) {
        codeLines.push(lines[index]);
        index++;
      }
      if (index < lines.length) {
        index++;
      }
      blocks.push(
        <MarkdownCodeBlock
          key={"code-" + index}
          language={lang}
          code={codeLines.join("\n")}
        />
      );
      continue;
    }

    if (/^(?:---+|\*\*\*+)\s*$/.test(line.trim())) {
      blocks.push(<hr key={"hr-" + index} className="highbay-md-hr" />);
      index++;
      continue;
    }

    const headingMatch = /^(#{1,4})\s+(\S.*)$/.exec(line);
    if (headingMatch !== null) {
      const level = headingMatch[1].length;
      const headingClass = `highbay-md-heading highbay-md-h${level}`;
      blocks.push(
        options.headingLevel === undefined ? (
          <p key={"h-" + index} className={headingClass}>
            <strong>{renderInlineMarkdown(headingMatch[2])}</strong>
          </p>
        ) : (
          <MarkdownHeading key={"h-" + index} level={options.headingLevel + level - 1} className={headingClass}>
            {renderInlineMarkdown(headingMatch[2])}
          </MarkdownHeading>
        )
      );
      index++;
      continue;
    }

    if (
      line.includes("|") &&
      index + 1 < lines.length &&
      isGfmTableDelimiter(lines[index + 1])
    ) {
      const headers = splitGfmTableRow(line);
      const delimCells = splitGfmTableRow(lines[index + 1]);
      if (headers.length === delimCells.length && headers.length >= 2) {
        index += 2;
        const rows: string[][] = [];
        while (
          index < lines.length &&
          lines[index].trim() !== "" &&
          lines[index].includes("|") &&
          !/^(`{3,}|~{3,})/.test(lines[index])
        ) {
          const parsedRow = splitGfmTableRow(lines[index]);
          while (parsedRow.length < headers.length) {
            parsedRow.push("");
          }
          rows.push(parsedRow.slice(0, headers.length));
          index++;
        }
        blocks.push(
          <div
            key={"tbl-" + index}
            className="highbay-md-table-wrap"
            role="region"
            aria-label="Message table"
            tabIndex={0}
          >
            <table className="highbay-md-table">
              <thead>
                <tr>
                  {headers.map((hdr, hIdx) => (
                    <th key={String(hIdx)} scope="col">
                      {renderInlineMarkdown(hdr)}
                    </th>
                  ))}
                </tr>
              </thead>
              {rows.length > 0 ? (
                <tbody>
                  {rows.map((row, rIdx) => (
                    <tr key={String(rIdx)}>
                      {row.map((cell, cIdx) => (
                        <td key={String(cIdx)}>{renderInlineMarkdown(cell)}</td>
                      ))}
                    </tr>
                  ))}
                </tbody>
              ) : null}
            </table>
          </div>
        );
        continue;
      }
    }

    if (/^>\s?/.test(line)) {
      const quoteLines: string[] = [];
      while (index < lines.length && /^>\s?/.test(lines[index])) {
        quoteLines.push(lines[index].replace(/^>\s?/, ""));
        index++;
      }
      blocks.push(
        <blockquote key={"q-" + index} className="highbay-md-quote">
          {quoteLines.map((qLine, qIdx) => (
            <React.Fragment key={String(qIdx)}>
              {qIdx > 0 ? <br /> : null}
              {renderInlineMarkdown(qLine)}
            </React.Fragment>
          ))}
        </blockquote>
      );
      continue;
    }

    if (/^[-*]\s+/.test(line)) {
      const items: string[] = [];
      while (index < lines.length && /^[-*]\s+/.test(lines[index])) {
        items.push(lines[index].replace(/^[-*]\s+/, ""));
        index++;
      }
      blocks.push(
        <ul key={"ul-" + index} className="highbay-md-list">
          {items.map((item, itemIdx) => (
            <li key={String(itemIdx)}>{renderInlineMarkdown(item)}</li>
          ))}
        </ul>
      );
      continue;
    }

    if (/^\d+\.\s+/.test(line)) {
      const items: string[] = [];
      while (index < lines.length && /^\d+\.\s+/.test(lines[index])) {
        items.push(lines[index].replace(/^\d+\.\s+/, ""));
        index++;
      }
      blocks.push(
        <ol key={"ol-" + index} className="highbay-md-list">
          {items.map((item, itemIdx) => (
            <li key={String(itemIdx)}>{renderInlineMarkdown(item)}</li>
          ))}
        </ol>
      );
      continue;
    }

    const paragraphLines: string[] = [lines[index++]];
    while (
      index < lines.length &&
      lines[index].trim() !== "" &&
      !isMarkdownBlockStart(lines, index)
    ) {
      paragraphLines.push(lines[index++]);
    }
    blocks.push(
      <p key={"p-" + index} className="highbay-md-p">
        {paragraphLines.map((pLine, pIdx) => (
          <React.Fragment key={String(pIdx)}>
            {pIdx > 0 ? <br /> : null}
            {renderInlineMarkdown(pLine)}
          </React.Fragment>
        ))}
      </p>
    );
  }

  return blocks.length > 0 ? blocks : <p className="highbay-md-p">{text}</p>;
}

// MarkdownHeading renders a heading of a document at the given level, from
// 2 to 6; a level outside that range is drawn at the nearest one.
function MarkdownHeading({ level, className, children }: { level: number; className: string; children: React.ReactNode }) {
  switch (Math.max(2, Math.min(6, level))) {
    case 2:
      return <h2 className={className}>{children}</h2>;
    case 3:
      return <h3 className={className}>{children}</h3>;
    case 4:
      return <h4 className={className}>{children}</h4>;
    case 5:
      return <h5 className={className}>{children}</h5>;
    default:
      return <h6 className={className}>{children}</h6>;
  }
}

// renderInline renders the inline marks of one line: code, bold and links.
// With plain, every run of text, inside the marks or between them, is
// rendered by plain.
function renderInline(
  line: string,
  plain?: (text: string, key: string, inCode: boolean) => React.ReactNode
): React.ReactNode[] {
  const nodes: React.ReactNode[] = [];
  const text = (run: string, at: number, inCode = false): React.ReactNode =>
    plain === undefined ? run : plain(run, "t-" + at, inCode);
  const tokenPattern =
    /(`[^`]+`|\*\*[^*]+\*\*|\[([^\]]+)\]\((https?:\/\/[^\s)]+)\))/g;
  let lastIndex = 0;
  let match: RegExpExecArray | null;

  while ((match = tokenPattern.exec(line)) !== null) {
    if (match.index > lastIndex) {
      nodes.push(text(line.slice(lastIndex, match.index), lastIndex));
    }
    const token = match[0];
    if (token.startsWith("`") && token.endsWith("`")) {
      nodes.push(
        <code key={"c-" + match.index} className="highbay-md-inline-code">
          {text(token.slice(1, -1), match.index, true)}
        </code>
      );
    } else if (token.startsWith("**") && token.endsWith("**")) {
      nodes.push(<strong key={"b-" + match.index}>{text(token.slice(2, -2), match.index)}</strong>);
    } else if (match[2] !== undefined && match[3] !== undefined) {
      nodes.push(
        <a
          key={"a-" + match.index}
          href={match[3]}
          target="_blank"
          rel="noopener noreferrer"
          className="highbay-md-link"
        >
          {text(match[2], match.index)}
        </a>
      );
    } else {
      nodes.push(token);
    }
    lastIndex = match.index + token.length;
  }
  if (lastIndex < line.length) {
    nodes.push(text(line.slice(lastIndex), lastIndex));
  }
  return nodes;
}
