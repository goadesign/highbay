// The channel keeps the reader’s place, offers Chorus-style @mention autocomplete
// and Cmd/Ctrl+Enter sending, and exposes terminal access beside its agents.
import React, { useContext, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import {
  Button, DetailPaneActive, DropdownItem, DropdownMenu, EditorSuggestions, FileInput, Icon, LinkButton, MessageReplyUnconfirmed,
  ProjectChannelAudience, RoleAvatar, Select, Textarea, WorkspaceLink, WorkspaceReloadContext, WorkspaceWriteButton,
  renderMessageMarkdown,
} from "../../ui";
import { attachmentError } from "../../domain/attachments";
import { verificationReplyAddress, type VerdictAddress } from "../../domain/journey";
import {
  channelMessageContent, channelReplyParent, decodeRecipient, encodeRecipient, replyRecipientForMessage,
  rewriteTeamMentions, showsChannelMessage, teamMessageRefKey, teamMessageRefMatches, teamMessageToRef,
  type ChannelRecipientTarget, type MessageDeliveryTracker, type QuestionDismissal,
} from "../../domain/conversation";
import {
  ROLE_TITLES, formatMessageSender, formatRelativeTime, formatSenderName, messageSenderInitial,
} from "../../domain/roles";
import type { TeamConversation, TeamMessage, TeamMessageRef, TeamRoleState, TeamSnapshot } from "../../types";
import type { ChannelReadingPosition } from "../../workspace-agents-controller";
import type { ChannelDraftNotice, ChannelReplyChoice } from "./channel-draft";
import {
  ChannelReplyDraft, ChannelReplyMessage, DeliveryStatusLine, channelNotificationOptions, focusEditorFromSend,
  type DeliveryStartAction,
} from "./channel-delivery";

interface MentionCandidate {
  key: string;
  role: TeamMessage["sender_role"];
  recipient: ChannelRecipientTarget;
  label: string;
  insert: string;
  detail: string;
}

interface ProjectChannelProps {
  conversation: TeamConversation | null;
  team: TeamSnapshot | null;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  words: string;
  files: File[];
  recipient: ChannelRecipientTarget;
  focusSeq: number;
  focusedSeq?: number;
  focusedMessageSeq?: number;
  onFocusComposer?: (seq: number) => void;
  onFocusMessage?: (seq: number) => void;
  focusMessageID?: string | null;
  focusMessageSeq?: number;
  waitingMessageKeys?: ReadonlySet<string>;
  personQuestionMessageKeys?: ReadonlySet<string>;
  personQuestionByRefKey?: ReadonlyMap<string, { questionID: string; askerName: string }>;
  questionDismissals?: ReadonlyMap<string, QuestionDismissal>;
  announceDismissalFailures?: boolean;
  onDismissQuestion?: (questionID: string) => void;
  deliveryTracker?: MessageDeliveryTracker;
  offline?: boolean;
  readingPosition: ChannelReadingPosition;
  onRememberReading: (position: ChannelReadingPosition) => void;
  // unreadCount counts the loaded posts the person hasn't read (domain/unread.ts).
  unreadCount: number;
  // onRead reports the posts the channel displays while the reader is at the
  // bottom. The controller records them read only while the page is visible.
  onRead: (shown: readonly TeamMessage[]) => void;
  busy: boolean;
  disabled: boolean;
  message: string | null;
  sendUnconfirmed?: boolean;
  readError: string | null;
  replyTo: number | undefined;
  draftNotice: ChannelDraftNotice | null;
  replyChoice: ChannelReplyChoice | null;
  onCancelReply: () => void;
  onReplyMessage: (message: TeamMessage, name: string) => void;
  onConsumeMoveDraftFocus: (choice: ChannelReplyChoice) => boolean;
  onMoveDraft: () => void;
  onDismissReplyChoice: () => void;
  onOpenVerificationLine?: (address: VerdictAddress) => void;
  onRecipient: (recipient: ChannelRecipientTarget) => void;
  onRefresh: () => void;
  onTerminal: (role: TeamRoleState, opener?: HTMLElement) => void;
  startRole?: DeliveryStartAction;
  onWords: (words: string, recipient?: ChannelRecipientTarget) => void;
  onFiles: (files: File[]) => void;
  onSend: () => void;
}

// Shortcut feedback leaves the current draft and its delivery controls visible.
const draftNotices: Record<ChannelDraftNotice, string> = {
  existing_draft: "Your draft is already open. Finish it here, or change who to notify or which message to reply to.",
  other_tab: "A draft is saved in another tab. You can finish it there.",
  sending: "Your message is still sending. Wait for it to finish before starting a new draft here.",
};

// isPaneScrolledUp reports whether posts lie below the reader's view: 24 px
// or more, or, while Jump to latest shows under the messages, at least its
// height. The bar steps aside when what is left below fits the space it frees,
// so leaving it moves the messages by at most the last scroll step.
function isPaneScrolledUp(pane: HTMLElement, jumpBar: HTMLElement | null): boolean {
  return pane.scrollHeight - pane.clientHeight - pane.scrollTop >= Math.max(24, jumpBar?.offsetHeight ?? 0);
}

function hasLayoutMetrics(pane: HTMLElement): boolean {
  return pane.scrollHeight > 0 || pane.clientHeight > 0;
}

// ProjectChannel keeps channel context attached to messages, supports @mention
// autocomplete and Cmd/Ctrl+Enter sending, and opens terminals from their agents.
export function ProjectChannel({
  conversation, team, serviceTitles, singleServiceKey, words, files, recipient, focusSeq,
  focusMessageID, focusMessageSeq = 0, focusedSeq, focusedMessageSeq, onFocusComposer, onFocusMessage,
  waitingMessageKeys, personQuestionMessageKeys, personQuestionByRefKey,
  questionDismissals, announceDismissalFailures = false, onDismissQuestion,
  deliveryTracker, offline = false,
  readingPosition, onRememberReading, unreadCount, onRead, busy, disabled,
  message, sendUnconfirmed = false, readError, replyTo, draftNotice, replyChoice, onCancelReply, onReplyMessage, onConsumeMoveDraftFocus,
  onMoveDraft, onDismissReplyChoice, onOpenVerificationLine, onRecipient, onRefresh, onTerminal, startRole,
  onWords, onFiles, onSend,
}: ProjectChannelProps) {
  const active = useContext(DetailPaneActive);
  const audienceID = useId();
  const mentionListID = useId();
  const roles = team?.roles ?? [];
  // Service posts stay out of the channel except person questions, whose
  // posts are the question thread the person reads and replies in.
  const allMessages = conversation?.messages.filter((item) => showsChannelMessage(item, personQuestionMessageKeys)) ?? [];
  const [firstVisibleID, setFirstVisibleID] = useState(readingPosition.firstVisibleID);
  const [following, setFollowing] = useState(readingPosition.following);
  const [hasOffscreenLatest, setHasOffscreenLatest] = useState(
    readingPosition.hasOffscreenLatest ?? !readingPosition.following,
  );
  const [fileError, setFileError] = useState<string | null>(null);
  const [caret, setCaret] = useState(words.length);
  const [activeMentionKey, setActiveMentionKey] = useState<string | null>(null);
  const [dismissedMentionAt, setDismissedMentionAt] = useState<number>();
  const [highlightedID, setHighlightedID] = useState<string | null>(null);
  const picker = useRef<HTMLInputElement>(null);
  const composer = useRef<HTMLTextAreaElement>(null);
  const moveDraftButton = useRef<HTMLButtonElement>(null);
  const mentionList = useRef<HTMLUListElement>(null);
  const focusSeen = useRef(focusedSeq ?? 0);
  const focusedMsgSeq = useRef(focusedMessageSeq ?? 0);
  const sendSeq = useRef(0);
  const followSeqRef = useRef(readingPosition.followSeq ?? 0);
  const scroller = useRef<HTMLDivElement>(null);
  const jumpBar = useRef<HTMLDivElement>(null);
  const remembered = useRef(readingPosition);
  const earlierHeight = useRef<number | null>(null);
  const start = firstVisibleID === null ? Math.max(0, allMessages.length - 20) :
    Math.max(0, allMessages.findIndex((item) => item.id === firstVisibleID));
  const latest = allMessages.at(-1)?.id;
  const shown = allMessages.slice(start);
  // shownRef holds the last committed window for the page's return to view.
  const shownRef = useRef(shown);
  const parentMessage = channelReplyParent(allMessages, conversation?.channel, replyTo);
  const nextMessage = replyChoice === null ? undefined
    : allMessages.find((message) => teamMessageRefMatches(message, replyChoice.reply.source));
  const messagesByID = new Map(allMessages.map((item) => [item.id, item]));
  const roleBySender = new Map(roles.map((role) => [role.handle, role]));
  const builders = roles.filter((role) => role.role === "builder");
  const addressableBuilders = builders.filter((builder) => builders.length === 1 || builder.service_key !== undefined);
  const tester = roles.find((role) => role.role === "test_writer");
  // A page from an earlier build keeps the draft and sends nothing until Reload.
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const canSend = !busy && !disabled && !requiresReload && (words.trim() !== "" || files.length > 0);
  const isApple = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

  useEffect(() => {
    if (active && focusSeq > focusSeen.current) {
      composer.current?.focus({ preventScroll: true });
      focusSeen.current = focusSeq;
      onFocusComposer?.(focusSeq);
    }
  }, [focusSeq, active, onFocusComposer]);

  useEffect(() => {
    const button = moveDraftButton.current;
    if (active && button !== null && replyChoice?.kind === "move" && onConsumeMoveDraftFocus(replyChoice)) {
      button.focus({ preventScroll: true });
    }
  }, [active, replyChoice, nextMessage, onConsumeMoveDraftFocus]);

  useLayoutEffect(() => {
    if (!active || conversation === null || focusMessageSeq <= focusedMsgSeq.current) return;
    if (focusMessageID === undefined || focusMessageID === null) {
      focusedMsgSeq.current = focusMessageSeq;
      onFocusMessage?.(focusMessageSeq);
      return;
    }
    const index = allMessages.findIndex((item) => item.id === focusMessageID);
    if (index < 0) return;
    setFollowing(false);
    remembered.current.following = false;
    const currentStart = firstVisibleID === null
      ? Math.max(0, allMessages.length - 20)
      : Math.max(0, allMessages.findIndex((item) => item.id === firstVisibleID));
    if (index < currentStart) {
      setFirstVisibleID(focusMessageID);
      return;
    }
    const targetEl = document.getElementById("channel-message-" + focusMessageID);
    const pane = scroller.current;
    if (targetEl === null || pane === null) return;
    focusedMsgSeq.current = focusMessageSeq;
    onFocusMessage?.(focusMessageSeq);
    setHighlightedID(focusMessageID);
    const startedSendSeq = sendSeq.current;
    const scrollToTarget = () => {
      if (sendSeq.current !== startedSendSeq) return;
      const el = document.getElementById("channel-message-" + focusMessageID);
      const container = scroller.current;
      if (el !== null && container !== null) {
        const paneRect = container.getBoundingClientRect();
        const itemRect = el.getBoundingClientRect();
        const delta = itemRect.top - paneRect.top - Math.max(0, (container.clientHeight - itemRect.height) / 2);
        container.scrollTop = Math.max(0, container.scrollTop + delta);
        const offscreen = hasLayoutMetrics(container) ? isPaneScrolledUp(container, jumpBar.current) : false;
        setFollowing(!offscreen);
        setHasOffscreenLatest(offscreen);
        remembered.current.following = !offscreen;
        remembered.current.hasOffscreenLatest = offscreen;
        remembered.current.scrollTop = container.scrollTop;
        el.focus({ preventScroll: true });
      }
    };
    scrollToTarget();
    // Let the dock settle without pulling the reader back after they move.
    const focusAfterOpening = document.activeElement;
    const frame = window.requestAnimationFrame(() => {
      if (document.activeElement === focusAfterOpening) scrollToTarget();
    });
    return () => window.cancelAnimationFrame(frame);
  }, [active, conversation, firstVisibleID, focusMessageID, focusMessageSeq, onFocusMessage]);

  useEffect(() => {
    if (highlightedID === null) return;
    const targetID = highlightedID;
    const timer = window.setTimeout(() => setHighlightedID((cur) => cur === targetID ? null : cur), 2600);
    return () => window.clearTimeout(timer);
  }, [highlightedID]);

  useLayoutEffect(() => {
    return () => onRememberReading(remembered.current);
  }, [onRememberReading]);

  useLayoutEffect(() => {
    const nextFollowSeq = readingPosition.followSeq ?? 0;
    if (nextFollowSeq <= followSeqRef.current) return;
    followSeqRef.current = nextFollowSeq;
    sendSeq.current++;
    setHighlightedID(null);
    setFollowing(true);
    setHasOffscreenLatest(false);
    setFirstVisibleID(null);
    const pane = scroller.current;
    if (active && pane !== null) pane.scrollTop = pane.scrollHeight;
    remembered.current = {
      firstVisibleID: null,
      scrollTop: pane?.scrollTop ?? readingPosition.scrollTop,
      following: true,
      hasOffscreenLatest: false,
      followSeq: nextFollowSeq,
    };
  }, [active, readingPosition]);

  useLayoutEffect(() => {
    const pane = scroller.current;
    if (active && pane !== null && !remembered.current.following) pane.scrollTop = remembered.current.scrollTop;
  }, [active]);

  const deliveryPhase = deliveryTracker?.phase;
  const messageCount = allMessages.length;

  // Each new transcript runs this again, even with the same posts: a
  // reconnect can restore the generations an outage withheld, and a reader
  // following those posts reads them where they are.
  useLayoutEffect(() => {
    const pane = scroller.current;
    if (!active || pane === null) return;
    let nextOffscreen = hasOffscreenLatest;
    if (earlierHeight.current !== null) {
      pane.scrollTop += pane.scrollHeight - earlierHeight.current;
      earlierHeight.current = null;
      if (hasLayoutMetrics(pane)) {
        nextOffscreen = isPaneScrolledUp(pane, jumpBar.current);
        setHasOffscreenLatest(nextOffscreen);
      }
    } else if (following && remembered.current.following) {
      pane.scrollTop = pane.scrollHeight;
      onRead(shown);
      if (hasOffscreenLatest) {
        nextOffscreen = false;
        setHasOffscreenLatest(false);
      }
    } else if (hasLayoutMetrics(pane)) {
      nextOffscreen = isPaneScrolledUp(pane, jumpBar.current);
      if (nextOffscreen !== hasOffscreenLatest) {
        setHasOffscreenLatest(nextOffscreen);
      }
    }
    shownRef.current = shown;
    remembered.current = {
      firstVisibleID,
      scrollTop: pane.scrollTop,
      following,
      hasOffscreenLatest: following ? false : nextOffscreen,
      followSeq: followSeqRef.current,
    };
  }, [active, conversation, deliveryPhase, firstVisibleID, following, hasOffscreenLatest, latest, messageCount, start]);

  // A reader who returns to the page while following the latest posts reads
  // the ones that arrived while it was hidden.
  useEffect(() => {
    if (!active) return;
    const onVisible = () => {
      if (document.visibilityState === "visible" && remembered.current.following) onRead(shownRef.current);
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, [active, onRead]);

  useEffect(() => {
    const pane = scroller.current;
    if (!active || pane === null || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      if (remembered.current.following) {
        pane.scrollTop = pane.scrollHeight;
        remembered.current.scrollTop = pane.scrollTop;
        remembered.current.hasOffscreenLatest = false;
      } else if (hasLayoutMetrics(pane)) {
        const offscreen = isPaneScrolledUp(pane, jumpBar.current);
        remembered.current.hasOffscreenLatest = offscreen;
        setHasOffscreenLatest(offscreen);
      }
    });
    observer.observe(pane);
    return () => observer.disconnect();
  }, [active]);

  // Build @mention autocomplete candidates from live team state.
  const allCandidates: MentionCandidate[] = [
    { key: "guide", role: "guide", recipient: { to: "guide" }, label: "@Architect", insert: "@Architect", detail: "Designs flows and architecture" },
    { key: "skeptic", role: "skeptic", recipient: { to: "skeptic" }, label: "@Skeptic", insert: "@Skeptic", detail: "Independent design review" },
    ...addressableBuilders.map((builder) => {
      const display = formatSenderName("builder", builder.service_key, serviceTitles, singleServiceKey);
      const insert = builder.service_key === undefined ? "@Builder" : `@Builder · ${builder.service_key}`;
      return {
        key: builder.handle,
        role: "builder" as const,
        recipient: { to: "builder" as const, serviceKey: builder.service_key },
        label: `@${display}`,
        insert,
        detail: builder.service_key !== undefined && builders.length > 1 ? builder.service_key : "Implements service",
      };
    }),
    ...(tester === undefined ? [] : [{
      key: tester.handle,
      role: "test_writer" as const,
      recipient: { to: "test_writer" } as const,
      label: "@Tester",
      insert: "@Tester",
      detail: "Writes verification tests",
    }]),
    ...(["test_repair", "legacy_cleanup"] as const).flatMap((kind) => {
      const workers = roles.filter((role) => role.role === kind);
      if (workers.length !== 1) return [];
      const mention = `@${ROLE_TITLES[kind]}`;
      return [{
        key: workers[0].handle,
        role: kind,
        recipient: { to: "team" as const },
        label: mention,
        insert: mention,
        detail: kind === "test_repair" ? "Repairs failing tests" : "Removes legacy code",
      }];
    }),
    { key: "all", role: "service", recipient: { to: "team", broadcast: true }, label: "@all", insert: "@all", detail: "Notify every active agent" },
  ];

  const textBeforeCaret = words.slice(0, Math.min(caret, words.length));
  const mentionMatch = /(?:^|[\s([{"'])@([a-zA-Z0-9_·.-]*)$/.exec(textBeforeCaret);
  const mentionAt = mentionMatch === null ? undefined : textBeforeCaret.length - mentionMatch[1].length - 1;
  const mentionQuery = mentionMatch?.[1].toLowerCase().trim();
  const matchingMentions = busy || disabled || mentionQuery === undefined || dismissedMentionAt === mentionAt
    ? []
    : allCandidates.filter((candidate) =>
        candidate.label.toLowerCase().includes(mentionQuery) ||
        candidate.insert.toLowerCase().includes(mentionQuery) ||
        candidate.detail.toLowerCase().includes(mentionQuery));
  const mentionsOpen = active && matchingMentions.length > 0;
  const firstMentionKey = matchingMentions[0]?.key;
  const selectedMentionIndex = matchingMentions.findIndex((candidate) => candidate.key === activeMentionKey);
  const selectedMention = matchingMentions[selectedMentionIndex];

  // Keep the first highlight by recipient too. An open menu may receive a new
  // roster without any change to the words or the caret.
  useLayoutEffect(() => {
    if (active && activeMentionKey === null && firstMentionKey !== undefined) {
      setActiveMentionKey(firstMentionKey);
    }
  }, [active, activeMentionKey, firstMentionKey]);

  // Reveal the keyboard choice within the list without moving the composer or stage.
  function selectMention(index: number) {
    const key = matchingMentions[index].key;
    setActiveMentionKey(key);
    const list = mentionList.current;
    const option = list?.children.item(index);
    if (!list || !option) return;
    const bounds = list.getBoundingClientRect();
    const row = option.getBoundingClientRect();
    list.scrollTop += Math.min(0, row.top - bounds.top) + Math.max(0, row.bottom - bounds.bottom);
  }

  function insertMention(candidate: MentionCandidate, start = mentionAt, end = caret) {
    if (start === undefined) return;
    const before = words.slice(0, start);
    const after = words.slice(end);
    const separator = start === words.length && before !== "" && !/\s$/.test(before) ? " " : "";
    const spacer = /^\s/.test(after) ? "" : " ";
    const inserted = `${before}${separator}${candidate.insert}${spacer}`;
    const nextCaret = inserted.length;
    const chooseRecipient = start === 0 && replyTo === undefined && recipient.to === "team" && !recipient.broadcast;
    onWords(inserted + after, chooseRecipient ? candidate.recipient : undefined);
    setCaret(nextCaret);
    setActiveMentionKey(null);
    setDismissedMentionAt(start);
    window.requestAnimationFrame(() => {
      composer.current?.focus({ preventScroll: true });
      composer.current?.setSelectionRange(nextCaret, nextCaret);
    });
  }

  function jumpToLatest(focusLatest: boolean) {
    const pane = scroller.current;
    if (pane !== null) pane.scrollTop = pane.scrollHeight;
    setFollowing(true);
    setHasOffscreenLatest(false);
    setFirstVisibleID(null);
    remembered.current = {
      firstVisibleID: null,
      scrollTop: pane?.scrollTop ?? 0,
      following: true,
      hasOffscreenLatest: false,
      followSeq: followSeqRef.current,
    };
    if (focusLatest && latest !== undefined) {
      window.requestAnimationFrame(() => {
        document.getElementById("channel-message-" + latest)?.focus({ preventScroll: true });
      });
    }
  }

  function submitMessage(form?: HTMLFormElement) {
    if (!canSend) return;
    if (form !== undefined) focusEditorFromSend(form, composer.current);
    sendSeq.current++;
    setHighlightedID(null);
    jumpToLatest(false);
    onSend();
  }

  function showEarlier() {
    setFollowing(false);
    setHasOffscreenLatest(true);
    remembered.current.following = false;
    remembered.current.hasOffscreenLatest = true;
    earlierHeight.current = scroller.current?.scrollHeight ?? null;
    const nextStart = Math.max(0, start - 20);
    const target = allMessages[nextStart];
    setFirstVisibleID(target.id);
    if (nextStart === 0) {
      window.requestAnimationFrame(() => {
        document.getElementById("channel-message-" + target.id)?.focus({ preventScroll: true });
      });
    }
  }

  const pendingMenuAction = useRef<(() => void) | undefined>(undefined);
  function showReplyTarget(target: TeamMessage) {
    const index = allMessages.findIndex((item) => item.id === target.id);
    setFollowing(false);
    remembered.current.following = false;
    if (index < start) setFirstVisibleID(target.id);
    setHighlightedID(target.id);
    const startedSendSeq = sendSeq.current;
    const previousFocus = document.activeElement;
    window.requestAnimationFrame(() => {
      if (sendSeq.current !== startedSendSeq || document.activeElement !== previousFocus) return;
      const el = document.getElementById("channel-message-" + target.id);
      const container = scroller.current;
      if (el !== null) {
        el.scrollIntoView({ block: "center" });
        el.focus({ preventScroll: true });
      }
      if (container !== null && hasLayoutMetrics(container)) {
        const offscreen = isPaneScrolledUp(container, jumpBar.current);
        setFollowing(!offscreen);
        setHasOffscreenLatest(offscreen);
        remembered.current.following = !offscreen;
        remembered.current.hasOffscreenLatest = offscreen;
        remembered.current.scrollTop = container.scrollTop;
      }
    });
  }

  const showJumpToLatest = active && !following && (hasOffscreenLatest || unreadCount > 0);

  return (
    <div className="workspace-channel">
      {readError === null ? null : (
        <div className="channel-offline" role="status">
          {readError} <Button variant="ghost" onClick={onRefresh}>Retry</Button>
        </div>
      )}
      <div className="workspace-transcript-stage">
        <div className="workspace-transcript" ref={scroller} tabIndex={0} aria-label="Channel messages"
          onScroll={(event) => {
            if (!active) return;
            const pane = event.currentTarget;
            const offscreen = isPaneScrolledUp(pane, jumpBar.current);
            const atLatest = !offscreen;
            remembered.current.scrollTop = pane.scrollTop;
            remembered.current.following = atLatest;
            remembered.current.hasOffscreenLatest = offscreen;
            setFollowing(atLatest);
            setHasOffscreenLatest(offscreen);
            if (atLatest) onRead(shown);
            else if (firstVisibleID === null) setFirstVisibleID(allMessages[start]?.id ?? null);
          }}>
          {start > 0 ? <div className="channel-earlier"><Button variant="ghost" onClick={showEarlier}>Load earlier messages</Button></div> : null}
          <ol className="workspace-messages">
            {shown.map((entry) => {
              const agent = entry.sender_role === "peer" ? undefined : roleBySender.get(entry.sender);
              const mention = agent === undefined ? undefined : allCandidates.find((candidate) =>
                candidate.role === agent.role && (candidate.key === agent.handle || candidate.key === agent.role));
              const sender = formatMessageSender(entry);
              const parent = messagesByID.get(entry.target + ":" + entry.reply_to);
              const content = channelMessageContent(entry.text);
              const prose = rewriteTeamMentions(content.prose, entry.mentions, serviceTitles, singleServiceKey);
              const canChannelReply = entry.target === conversation?.channel;
              const directToYou = entry.target.startsWith("@");
              const directRecipient = directToYou ? replyRecipientForMessage(entry, roles) : undefined;
              const entryRef = teamMessageToRef(entry);
              const entryRefKey = teamMessageRefKey(entryRef);
              const entryQuestionID = personQuestionByRefKey?.get(entryRefKey)?.questionID;
              const needsYouDismiss = onDismissQuestion !== undefined && entryQuestionID !== undefined &&
                waitingMessageKeys?.has(entryRefKey) === true;
              const dismissal = needsYouDismiss ? questionDismissals?.get(entryQuestionID) : undefined;
              const dismissingEntry = dismissal?.state === "pending";
              const parentPreview = parent === undefined
                ? ""
                : rewriteTeamMentions(
                    channelMessageContent(parent.text).prose,
                    parent.mentions,
                    serviceTitles,
                    singleServiceKey,
                  ).replace(/\s*\n+\s*/g, " ").trim() || "Attachment";
              return (
                <li
                  key={entry.id}
                  id={"channel-message-" + entry.id}
                  className="channel-line"
                  tabIndex={-1}
                  data-highlighted={highlightedID === entry.id || undefined}
                  data-jump-highlight={highlightedID === entry.id || undefined}
                  data-needs-you={needsYouDismiss || undefined}
                >
                  <RoleAvatar role={entry.sender_role} initial={messageSenderInitial(entry)} />
                  <div className="channel-message">
                    <div className="channel-message-head">
                      <div className="channel-message-byline">
                        <div className="channel-from">
                          {agent !== undefined && (mention !== undefined || agent.has_terminal) ? (
                            <DropdownMenu
                              label={`${sender} actions`}
                              trigger={<span className="channel-sender-trigger">{sender}</span>}
                              onClosed={() => {
                                const selected = pendingMenuAction.current;
                                pendingMenuAction.current = undefined;
                                selected?.();
                              }}
                            >
                              {mention === undefined ? null : (
                                <DropdownItem onSelect={() => {
                                  pendingMenuAction.current = () => insertMention(mention, words.trim() === "" ? 0 : words.length, words.length);
                                }}>
                                  Mention {sender} in channel
                                </DropdownItem>
                              )}
                              {agent.has_terminal ? (
                                <DropdownItem onSelect={() => { pendingMenuAction.current = () => onTerminal(agent); }}>
                                  Open {sender} terminal
                                </DropdownItem>
                              ) : null}
                            </DropdownMenu>
                          ) : <strong>{sender}</strong>}
                        </div>
                        {entry.sent_at_ms > 0 ? <time dateTime={new Date(entry.sent_at_ms).toISOString()}>
                          {formatRelativeTime(entry.sent_at_ms)}
                        </time> : null}
                        {directToYou ? <span className="channel-direct-label">Direct to you</span> : null}
                      </div>
                      {canChannelReply || directRecipient !== undefined || needsYouDismiss ? (
                        <span className="channel-reply-action" data-direct-reply={directRecipient !== undefined || undefined}>
                          {needsYouDismiss ? (
                            <WorkspaceWriteButton
                              variant="ghost"
                              aria-label="Remove from Needs you"
                              disabled={disabled || dismissingEntry}
                              onClick={() => entryQuestionID !== undefined && onDismissQuestion(entryQuestionID)}
                            >
                              {dismissingEntry ? "Removing…" : "Remove from Needs you"}
                            </WorkspaceWriteButton>
                          ) : null}
                          {canChannelReply || directRecipient !== undefined ? (
                            <Button variant="ghost" onClick={() => onReplyMessage(entry,
                              directRecipient?.to === "builder"
                                ? formatSenderName("builder", directRecipient.serviceKey, serviceTitles, singleServiceKey)
                                : personQuestionByRefKey?.get(entryRefKey)?.askerName ?? sender,
                            )} aria-label={canChannelReply ? `Reply to ${sender}` : `Reply in Project channel to ${sender}`}>
                              {canChannelReply ? "Reply" : "Reply in Project channel"}
                            </Button>
                          ) : null}
                        </span>
                      ) : null}
                    </div>
                    <div className="channel-body">
                      {entry.reply_to === undefined ? null : parent === undefined ? (
                        <p className="channel-quote">Reply to an earlier message</p>
                      ) : (
                        <div className="channel-quote"><LinkButton variant="text" onClick={() => showReplyTarget(parent)}>
                          <span className="channel-quote-sender">{formatMessageSender(parent)}</span>
                          {" · "}
                          {parentPreview}
                        </LinkButton></div>
                      )}
                      {prose === "" ? null : renderMessageMarkdown(prose, {
                        link: (label, destination, key) => {
                          if (label !== "Show line" || onOpenVerificationLine === undefined || typeof window === "undefined") return;
                          const address = verificationReplyAddress(destination, window.location.origin);
                          return address === undefined ? undefined : (
                            <WorkspaceLink key={key} address={address} onNavigate={() => onOpenVerificationLine(address)}>{label}</WorkspaceLink>
                          );
                        },
                      })}
                      {content.files.length === 0 ? null : (
                        <ul className="channel-attachments" aria-label="Attached files">
                          {content.files.map((file, index) => (
                            <li key={index} title={file.mediaType}>{file.name} · {file.size}</li>
                          ))}
                        </ul>
                      )}
                      {dismissal?.state === "failed" ? (
                        <p className="workspace-error" role={announceDismissalFailures ? "alert" : undefined}>{dismissal.message}</p>
                      ) : null}
                    </div>
                  </div>
                </li>
              );
            })}
          </ol>
        </div>
        {/* Jump to latest takes its own row under the messages, so it never
            covers a sender, a line or a Reply. It leaves at once, so the
            messages take its place before a jump scrolls them. */}
        {showJumpToLatest ? (
          <div ref={jumpBar} className="channel-jump ui-scroll-jump">
            <Button variant="secondary" onClick={() => jumpToLatest(true)}>
              Jump to latest{unreadCount === 0 ? "" : ` · ${unreadCount} new`}
            </Button>
          </div>
        ) : null}
      </div>
      {deliveryTracker === undefined ? null : (
        <DeliveryStatusLine
          tracker={deliveryTracker}
          offline={offline}
          serviceTitles={serviceTitles}
          singleServiceKey={singleServiceKey}
          startRole={startRole}
          recovery={active && team?.chorus_status === "connected" ? { composer, openTerminal: onTerminal } : undefined}
          inChannel
        />
      )}
      <form className="workspace-channel-compose" onSubmit={(event) => {
        event.preventDefault();
        submitMessage(event.currentTarget);
      }}>
        {draftNotice ? <p className="channel-draft-feedback" role="status">{draftNotices[draftNotice]}</p> : null}
        {replyTo === undefined ? null : (
          <ChannelReplyDraft message={parentMessage} onRead={showReplyTarget} serviceTitles={serviceTitles}
            singleServiceKey={singleServiceKey} disabled={busy} onCancel={() => {
              onCancelReply();
              composer.current?.focus({ preventScroll: true });
            }} />
        )}
        {replyChoice ? (
          <div className="channel-draft-feedback">
            {nextMessage === undefined ? <p role="status">The selected message is no longer available.</p> : (
              replyChoice.reply.replyTo === undefined ? (
                <p role="status">
                  {replyChoice.kind === "next" ? `Notify ${replyChoice.reply.name} when you send the next draft.`
                    : `Notify ${replyChoice.reply.name} instead?`}{" "}
                  <LinkButton variant="text" onClick={() => showReplyTarget(nextMessage)}>Read original message</LinkButton>
                </p>
              ) : (
                <p role="status">
                  {replyChoice.kind === "next" ? "Next reply to " : "Switch reply to "}
                  <ChannelReplyMessage message={nextMessage} onRead={showReplyTarget} serviceTitles={serviceTitles}
                    singleServiceKey={singleServiceKey} />
                  {replyChoice.kind === "next" ? "." : "?"}
                </p>
              )
            )}
            <div className="workspace-actions">
              {replyChoice.kind === "move" && nextMessage !== undefined ? (
                <Button ref={moveDraftButton} type="button" variant="secondary" onClick={onMoveDraft}>
                  {replyChoice.reply.replyTo === undefined ? "Switch" : "Switch reply"}
                </Button>
              ) : null}
              <Button type="button" variant="ghost" onClick={() => {
                onDismissReplyChoice();
                if (replyChoice.kind === "move") composer.current?.focus({ preventScroll: true });
              }}>
                {replyChoice.kind === "move" ? "Keep draft" : "Cancel next reply"}
              </Button>
            </div>
          </div>
        ) : null}
        <ProjectChannelAudience id={audienceID} />
        <EditorSuggestions open={mentionsOpen} editor={composer} onDismiss={() => setDismissedMentionAt(mentionAt)}
          list={(
            <ul
              ref={mentionList}
              id={mentionListID}
              className="channel-mention-menu"
              role="listbox"
              aria-label="Mention an agent"
            >
              {matchingMentions.map((candidate) => (
                <li
                  key={candidate.key}
                  id={`${mentionListID}-${candidate.key}`}
                  role="option"
                  aria-selected={candidate.key === activeMentionKey}
                  className="channel-mention-option"
                  onMouseDown={(event) => event.preventDefault()}
                  onMouseEnter={() => setActiveMentionKey(candidate.key)}
                  onClick={() => insertMention(candidate)}
                >
                  <RoleAvatar role={candidate.role} initial={candidate.key === "all" ? "@" : undefined} />
                  <span className="channel-mention-name">{candidate.label}</span>
                  <span className="channel-mention-detail">{candidate.detail}</span>
                </li>
              ))}
            </ul>
          )}>
          <div className="channel-compose-bar">
            <Textarea
              ref={composer}
              value={words}
              aria-label="Message the agents"
              aria-describedby={audienceID}
              aria-controls={mentionsOpen ? mentionListID : undefined}
              aria-activedescendant={!mentionsOpen || selectedMention === undefined
                ? undefined : `${mentionListID}-${selectedMention.key}`}
              placeholder="Write a message"
              maxLength={3500}
              rows={1}
              readOnly={busy}
              onChange={(event) => {
                setCaret(event.currentTarget.selectionStart);
                setActiveMentionKey(null);
                setDismissedMentionAt(undefined);
                onWords(event.currentTarget.value);
              }}
              onSelect={(event) => {
                const nextCaret = event.currentTarget.selectionStart;
                if (nextCaret === caret) return;
                setCaret(nextCaret);
                setActiveMentionKey(null);
              }}
              onKeyDown={(event) => {
                if (event.nativeEvent.isComposing) return;
                if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
                  event.preventDefault();
                  if (!sendUnconfirmed) submitMessage();
                  return;
                }
                if (!mentionsOpen) return;
                if (event.key === "ArrowDown" || event.key === "ArrowUp") {
                  event.preventDefault();
                  const down = event.key === "ArrowDown";
                  const nextIndex = selectedMentionIndex === -1
                    ? (down ? 0 : matchingMentions.length - 1)
                    : (selectedMentionIndex + (down ? 1 : matchingMentions.length - 1)) % matchingMentions.length;
                  selectMention(nextIndex);
                } else if (selectedMention !== undefined && (event.key === "Enter" || event.key === "Tab")) {
                  event.preventDefault();
                  insertMention(selectedMention);
                } else if (event.key === "Escape") {
                  event.preventDefault();
                  event.stopPropagation();
                  setDismissedMentionAt(mentionAt);
                }
              }}
            />
            <div className="channel-compose-tools">
              <div className="channel-recipient-select">
                <Select
                  size="sm"
                  aria-label="Notify agent"
                  value={encodeRecipient(recipient)}
                  options={channelNotificationOptions(builders, tester, serviceTitles, singleServiceKey)}
                  disabled={busy || disabled}
                  onValueChange={(next) => {
                    const target = decodeRecipient(next);
                    if (target !== undefined) onRecipient(target);
                  }}
                />
              </div>
              <div className="workspace-channel-compose-actions">
                <FileInput ref={picker} hidden multiple onChange={(event) => {
                  const added = Array.from(event.currentTarget.files ?? []);
                  const problem = attachmentError(files, added);
                  setFileError(problem);
                  if (problem === null) onFiles([...files, ...added]);
                  event.currentTarget.value = "";
                }} />
                <Button type="button" variant="secondary" disabled={busy} onClick={() => picker.current?.click()}>
                  <Icon name="paperclip" /> Attach files
                </Button>
                <Button type="submit" variant={sendUnconfirmed ? "secondary" : "primary"} disabled={!canSend}>
                  {busy ? "Sending…" : sendUnconfirmed ? "Send again" : replyChoice?.kind === "move" ? "Send current draft" : "Send"}
                  {sendUnconfirmed ? null : <span className="channel-send-hint" aria-hidden="true">
                    <kbd>{isApple ? "⌘" : "Ctrl"}</kbd><kbd>↵</kbd>
                  </span>}
                </Button>
              </div>
            </div>
          </div>
        </EditorSuggestions>
        {files.length > 0 ? (
          <ul className="brief-files" aria-label="Attached files">
            {files.map((file, index) => (
              <li key={`${index}-${file.name}`}>
                <span>{file.name}</span>
                <Button type="button" variant="ghost" disabled={busy} aria-label={`Remove ${file.name}`}
                  onClick={() => onFiles(files.filter((_, current) => current !== index))}>Remove</Button>
              </li>
            ))}
          </ul>
        ) : null}
        {fileError !== null || message !== null ? <p role="alert" className="workspace-error">{fileError ?? message}</p> : null}
        {sendUnconfirmed && !busy ? <MessageReplyUnconfirmed action="refresh" onAction={onRefresh} /> : null}
      </form>
    </div>
  );
}
