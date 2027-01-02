// Always-reachable floating quick-message popover (Cmd/Ctrl+J) and compact
// live Chorus delivery tracker pill so the user can message any agent without
// covering diagrams, proposals, or build screens, and see truthful read/work
// status while the agent finishes its current task.
import React, { useContext, useEffect, useId, useLayoutEffect, useRef } from "react";
import {
  channelMessageContent, contextualQuickPrompts, decodeRecipient, encodeRecipient, rewriteTeamMentions,
  teamMessageRefKey, teamMessageToRef,
  type ChannelRecipientTarget, type MessageDeliveryTracker,
} from "../../domain/conversation";
import { matchesStart, type ModelAction, type ModelActionFailure } from "../../domain/launch-choices";
import { canStartRoleSession, describeRoleError, formatSenderName } from "../../domain/roles";
import type { TeamMessage, TeamRoleState } from "../../types";
import type { WorkspaceActionAvailability } from "../../workspace-route";
import {
  Button, Icon, LinkButton, MessageReplyUnconfirmed, Popover, ProjectChannelAudience, RoleAvatar, Select, Textarea, WorkspaceReloadContext,
  WorkspaceWriteButton, isBehindDialog, renderMessageMarkdown, type SelectOption,
} from "../../ui";

// DeliveryStartAction starts the addressed role and keeps feedback with the sent message.
export interface DeliveryStartAction {
  onStart: (role: TeamRoleState, messageKey: string) => void;
  pending: ModelAction | null;
  failure: ModelActionFailure | null;
}

interface DeliveryRecovery {
  composer: React.RefObject<HTMLTextAreaElement | null>;
  openTerminal: (agent: TeamRoleState, opener?: HTMLElement) => void;
}

export interface DeliveryStatusLineProps {
  tracker: MessageDeliveryTracker;
  offline?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onOpenChannel?: () => void;
  startRole?: DeliveryStartAction;
  recovery?: DeliveryRecovery;
  compact?: boolean;
  inChannel?: boolean;
}

// DeliveryStatusLine renders what Highbay knows about a sent message: its
// Chorus read position (channel_read_seq) and the addressed role's state.
export function DeliveryStatusLine({
  tracker,
  offline = false,
  serviceTitles,
  singleServiceKey,
  onOpenChannel,
  startRole,
  recovery,
  compact = false,
  inChannel = false,
}: DeliveryStatusLineProps) {
  const { phase, agent, queuedCount, sent, terminalActivity } = tracker;
  const name = formatSenderName(agent.role, agent.service_key, serviceTitles, singleServiceKey);
  const errorID = useId();
  const messageKey = teamMessageRefKey(teamMessageToRef(sent));
  const start = phase === "offline" && canStartRoleSession(agent) ? startRole : undefined;
  const starting = start !== undefined && matchesStart(start.pending, agent.role, agent.service_key, messageKey);
  const failure = phase === "offline" ? startRole?.failure : undefined;
  const error = failure != null && matchesStart(failure.target, agent.role, agent.service_key, messageKey)
    ? failure.message : undefined;
  const animate = !offline && agent.availability === "running" && phase === "waking";
  const countPrefix = queuedCount > 1 ? `${queuedCount} messages sent` : "Sent";
  const showRecovery = recovery !== undefined && !offline && phase === "unread" &&
    agent.agent_state.type === "idle" && agent.agent_state.value.session === "waiting" && agent.has_terminal;

  let summary: string;
  switch (phase) {
    case "waking":
      summary = `${countPrefix} · Starting the ${name}…`;
      break;
    case "unread":
      summary = `${countPrefix} · Waiting to be read`;
      break;
    case "read_unknown":
      summary = `${countPrefix} · Read status unavailable`;
      break;
    case "working":
      summary = `Read by ${name} · Project work in progress`;
      break;
    case "blocked":
      if (tracker.blockedReason === "error") {
        const status = describeRoleError(agent.availability);
        summary = tracker.readByAgent
          ? `Read by ${name} · ${status}`
          : `${countPrefix} · ${name} ${status.toLowerCase()}`;
      } else if (tracker.blockedReason !== undefined) {
        summary = tracker.readByAgent
          ? `Read by ${name} · Waiting for you in terminal`
          : `${countPrefix} · ${name} is paused on a terminal prompt`;
      } else {
        summary = tracker.readByAgent
          ? `Read by ${name} · Quiet — check Project channel`
          : `${countPrefix} · ${name} is quiet`;
      }
      break;
    case "offline":
      summary = agent.availability === "unknown"
        ? `${countPrefix} · ${name} status unavailable`
        : `${countPrefix} · ${name} isn’t running`;
      break;
    case "read":
      summary = terminalActivity === undefined || offline ? `Read by ${name}` : `Read by ${name} · ${terminalActivity}`;
      break;
  }

  return (
    <div
      className="delivery-status"
      data-compact={compact || undefined}
      data-in-channel={inChannel || undefined}
      data-phase={phase}
      data-animated={animate || undefined}
      data-recovery={showRecovery || undefined}
    >
      <span className="delivery-indicator" aria-hidden="true">
        {phase === "read" ? <Icon name="check" /> : null}
      </span>
      <span className="delivery-copy" role="status">
        {showRecovery ? (
          <UnreadDeliveryHelp key={JSON.stringify([messageKey, agent.handle, agent.terminal_managed, agent.state_since])}
            summary={summary} name={name} agent={agent} recovery={recovery} />
        ) : <strong className="delivery-summary">{summary}</strong>}
      </span>
      <span className="delivery-actions">
        {start !== undefined ? (
          <WorkspaceWriteButton
            variant="secondary"
            disabled={offline || start.pending !== null}
            aria-describedby={error === undefined ? undefined : errorID}
            onClick={() => start.onStart(agent, messageKey)}
          >
            {starting ? `Starting ${name}…` : `Start ${name}`}
          </WorkspaceWriteButton>
        ) : null}
        {compact && onOpenChannel !== undefined ? (
          <LinkButton variant="text" onClick={onOpenChannel}>Channel</LinkButton>
        ) : null}
      </span>
      {error === undefined ? null : (
        <p id={errorID} className="delivery-error" role="alert">Couldn't start {name}. {error}</p>
      )}
    </div>
  );
}

// UnreadDeliveryHelp keeps recovery optional while the agent is idle. Its key
// ties the open popover to the exact message, recipient, and observed wait.
function UnreadDeliveryHelp({ summary, name, agent, recovery: { composer, openTerminal } }: {
  summary: string;
  name: string;
  agent: TeamRoleState;
  recovery: DeliveryRecovery;
}) {
  const trigger = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    const button = trigger.current;
    return () => {
      if (button !== null && button.ownerDocument.activeElement === button) focusDeliveryComposer(composer.current);
    };
  }, [composer]);

  return (
    <Popover label={summary} triggerRef={trigger} onCloseAutoFocus={(event) => {
      if (trigger.current?.isConnected) return;
      event.preventDefault();
      const editor = composer.current;
      if (editor !== null && editor.ownerDocument.activeElement === editor.ownerDocument.body) focusDeliveryComposer(editor);
    }}>
      <p>If the {name} stays idle, ask it to read Project channel in {agent.terminal_managed
        ? "its terminal" : "the terminal where you started it"}.</p>
      {agent.terminal_managed ? (
        <Button variant="secondary" onClick={() => openTerminal(agent, trigger.current ?? undefined)}>Open terminal</Button>
      ) : null}
    </Popover>
  );
}

// focusDeliveryComposer keeps focus in the visible channel when the receipt
// changes. A terminal or another tab owns focus once the channel closes.
function focusDeliveryComposer(editor: HTMLTextAreaElement | null) {
  if (editor?.isConnected && editor.closest("[hidden], [inert]") === null) editor.focus({ preventScroll: true });
}

// focusEditorFromSend moves keyboard focus before Send becomes disabled.
// A tap need not open the keyboard, and the response leaves newer focus alone.
export function focusEditorFromSend(form: HTMLFormElement, editor: HTMLTextAreaElement | null) {
  if (form.querySelector('button[type="submit"]:focus-visible') !== null) editor?.focus({ preventScroll: true });
}

export interface QuickMessagePopoverProps {
  open: boolean;
  stage: "project" | "discover" | "design" | "build" | "validate";
  roles: readonly TeamRoleState[];
  working: ReadonlySet<string>;
  words: string;
  recipient: ChannelRecipientTarget;
  reply?: ReplyMessageProps & { cancel: () => void };
  busy: boolean;
  actionAvailability: WorkspaceActionAvailability;
  error: string | null;
  sendUnconfirmed?: boolean;
  tracker?: MessageDeliveryTracker;
  offline?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onClose: () => void;
  onWords: (words: string, recipient?: ChannelRecipientTarget) => void;
  onRecipient: (recipient: ChannelRecipientTarget) => void;
  onSend: () => void;
  onOpenChannel: () => void;
  onRecoverInChannel?: (opener: HTMLButtonElement) => void;
  startRole?: DeliveryStartAction;
}

interface ReplyMessageProps {
  message: TeamMessage | undefined;
  onRead: (message: TeamMessage) => void;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
}

// ChannelReplyMessage identifies the target with text the channel already
// shows and opens the full message where the person can read it.
export function ChannelReplyMessage({ message, onRead, serviceTitles, singleServiceKey }: ReplyMessageProps) {
  if (message === undefined) return <span>an earlier message</span>;
  const { prose, files } = channelMessageContent(message.text);
  const text = rewriteTeamMentions(prose, message.mentions, serviceTitles, singleServiceKey);
  const blocks = renderMessageMarkdown(text, { softBreak: "space", stripHtmlComments: true });
  const summary = React.Children.toArray(blocks).map(readableText).join(" ").replace(/\s+/g, " ").trim();
  const preview = summary || (files.length > 0 ? files[0].name : "Message");
  const boundary = preview.lastIndexOf(" ", 64);
  const excerpt = preview.length <= 64 ? preview : boundary > 0 ? preview.slice(0, boundary) + "…" : undefined;
  return <span className="channel-reply-message">
    <LinkButton variant="text" title="Read full message" onClick={() => onRead(message)}>
      {excerpt === undefined ? "Read message" : `“${excerpt}”`}
    </LinkButton>
  </span>;
}

// readableText keeps the rendered text of links and emphasis out of their markup.
function readableText(node: React.ReactNode): string {
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(readableText).join("");
  return React.isValidElement<{ children?: React.ReactNode }>(node) ? readableText(node.props.children) : "";
}

// ChannelReplyDraft shows the draft's parent wherever the person edits it.
export function ChannelReplyDraft({ disabled, onCancel, ...parent }: ReplyMessageProps & {
  disabled: boolean;
  onCancel: () => void;
}) {
  return (
    <div className="channel-reply-draft">
      <span>Replying to <ChannelReplyMessage {...parent} /></span>
      <Button variant="ghost" onClick={onCancel} disabled={disabled}>Cancel reply</Button>
    </div>
  );
}

// channelNotificationOptions gives the two editors the same notification choices.
export function channelNotificationOptions(
  builders: readonly TeamRoleState[], tester: TeamRoleState | undefined,
  serviceTitles?: ReadonlyMap<string, string>, singleServiceKey?: string,
): SelectOption[] {
  const also = "Agents you @mention or reply to may also be notified.";
  return [
    { value: "team", label: "Notify automatically", detail: "Use the reply and @mentions. If neither addresses an agent, notify the Architect." },
    { value: "guide", label: "Notify Architect", detail: also },
    { value: "skeptic", label: "Notify Skeptic", detail: also },
    ...builders.filter((builder) => builders.length === 1 || builder.service_key !== undefined).map((builder) => ({
      value: builder.service_key === undefined ? "builder" : `builder:${builder.service_key}`,
      label: `Notify ${formatSenderName("builder", builder.service_key, serviceTitles, singleServiceKey)}`,
      detail: also,
    })),
    ...(tester === undefined ? [] : [{ value: "test_writer", label: "Notify Tester", detail: also }]),
    { value: "all", label: "Notify everyone", detail: "Notify every active agent." },
  ];
}

// QuickMessagePopover floats cleanly at the bottom-right corner without blocking
// the active stage. Enter sends the shared Project channel draft with its
// chosen notifications. Shift+Enter inserts a newline.
export function QuickMessagePopover({
  open,
  stage,
  roles,
  working,
  words,
  recipient,
  reply,
  busy,
  actionAvailability,
  error,
  sendUnconfirmed = false,
  tracker,
  offline = false,
  serviceTitles,
  singleServiceKey,
  onClose,
  onWords,
  onRecipient,
  onSend,
  onOpenChannel,
  onRecoverInChannel,
  startRole,
}: QuickMessagePopoverProps) {
  const audienceID = useId();
  const shortcutID = useId();
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const builders = roles.filter((role) => role.role === "builder");
  const tester = roles.find((role) => role.role === "test_writer");
  const suggestions = contextualQuickPrompts(stage, working.size > 0);
  const disabled = actionAvailability !== "available";
  const draftDisabled = busy || actionAvailability === "unavailable";
  // A page from an earlier build keeps the draft and sends nothing until Reload.
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const canSend = !busy && !disabled && !requiresReload && words.trim() !== "";

  useEffect(() => {
    if (!open) return;
    inputRef.current?.focus({ preventScroll: true });
    const onEscape = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.key !== "Escape" || isBehindDialog(inputRef.current)) return;
      if (document.querySelector("[data-radix-popper-content-wrapper]") !== null) return;
      event.preventDefault();
      onCloseRef.current();
    };
    document.addEventListener("keydown", onEscape);
    return () => {
      document.removeEventListener("keydown", onEscape);
    };
  }, [open]);

  if (!open) return null;

  const targetRole = recipient.to === "team" ? undefined : roles.find((role) =>
    role.role === recipient.to &&
    (recipient.to !== "builder" || recipient.serviceKey === undefined || role.service_key === recipient.serviceKey));

  return (
    <aside
      className="quick-message-popover"
      role="dialog"
      aria-label="Quick Message"
    >
      <div className="quick-message-head">
        <div className="quick-message-title">
          {recipient.to === "team"
            ? <RoleAvatar role="service" initial={recipient.broadcast ? "@" : "#"} />
            : <RoleAvatar role={recipient.to} />}
          <Select
            size="sm"
            aria-label="Notify agent"
            value={encodeRecipient(recipient)}
            options={channelNotificationOptions(builders, tester, serviceTitles, singleServiceKey)}
            disabled={busy || disabled}
            onValueChange={(next) => {
              const parsed = decodeRecipient(next);
              if (parsed !== undefined) onRecipient(parsed);
            }}
          />
        </div>
        <div className="quick-message-head-actions">
          <LinkButton variant="text" onClick={onOpenChannel}>
            Open channel
          </LinkButton>
          <Button variant="ghost" aria-label="Close quick message" onClick={onClose}>
            <Icon name="close" />
          </Button>
        </div>
      </div>
      {targetRole !== undefined && working.has(targetRole.handle) ? (
        <p className="quick-message-busy">
          Busy right now · you can still leave a message
        </p>
      ) : null}

      {reply === undefined && words.trim() === "" && suggestions.length > 0 ? (
        <div className="quick-message-chips" aria-label="Suggested prompts">
          {suggestions.map((chip) => (
            <Button
              key={chip.label}
              variant="ghost"
              disabled={draftDisabled}
              onClick={() => {
                onWords(chip.text);
                window.requestAnimationFrame(() => {
                  const el = inputRef.current;
                  if (el !== null) {
                    el.focus();
                    el.setSelectionRange(chip.text.length, chip.text.length);
                  }
                });
              }}
            >
              {chip.label}
            </Button>
          ))}
        </div>
      ) : null}

      <form
        className="quick-message-form"
        onSubmit={(event) => {
          event.preventDefault();
          if (!canSend) return;
          focusEditorFromSend(event.currentTarget, inputRef.current);
          onSend();
        }}
      >
        {reply === undefined ? null : (
          <ChannelReplyDraft message={reply.message} onRead={reply.onRead} serviceTitles={serviceTitles}
            singleServiceKey={singleServiceKey} disabled={draftDisabled} onCancel={() => {
              reply.cancel();
              inputRef.current?.focus({ preventScroll: true });
            }} />
        )}
        <ProjectChannelAudience id={audienceID} />
        <Textarea
          ref={inputRef}
          aria-label="Quick message"
          aria-describedby={`${audienceID} ${shortcutID}`}
          rows={3}
          value={words}
          readOnly={busy}
          disabled={actionAvailability === "unavailable"}
          placeholder="Write a message"
          onChange={(event) => onWords(event.currentTarget.value)}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing || event.key !== "Enter" || event.shiftKey) return;
            event.preventDefault();
            if (canSend && !sendUnconfirmed) onSend();
          }}
        />
        {error === null ? null : <p className="workspace-error" role="alert">{error}</p>}
        {sendUnconfirmed && !busy ? <MessageReplyUnconfirmed action="open-channel" onAction={onRecoverInChannel ?? onOpenChannel} /> : null}
        <div className="quick-message-foot">
          <span id={shortcutID} className="quick-message-hint">{sendUnconfirmed ? "Esc to close" : "Enter to send · Shift+Enter for a new line · Esc to close"}</span>
          <Button variant={sendUnconfirmed ? "secondary" : "primary"} type="submit" disabled={!canSend}>
            {busy ? "Sending…" : sendUnconfirmed ? "Send again" : "Send"}
          </Button>
        </div>
      </form>

      {tracker === undefined ? null : (
        <DeliveryStatusLine
          tracker={tracker}
          offline={offline}
          serviceTitles={serviceTitles}
          singleServiceKey={singleServiceKey}
          startRole={startRole}
        />
      )}
    </aside>
  );
}
