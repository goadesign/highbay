// Always-reachable floating quick-message popover (Cmd/Ctrl+J) and compact
// live Chorus delivery tracker pill so the user can message any agent without
// covering diagrams, proposals, or build screens, and see truthful read/work
// status while the agent finishes its current task.
import React, { useEffect, useId, useRef } from "react";
import {
  contextualQuickPrompts, decodeRecipient, encodeRecipient,
  type ChannelRecipientTarget, type MessageDeliveryTracker,
} from "../../domain/conversation";
import { canStartRoleSession, formatSenderName } from "../../domain/roles";
import type { TeamRoleState } from "../../types";
import {
  Button, DockTabActive, Icon, LinkButton, RoleAvatar, Select, Textarea,
  usePresence, type SelectOption,
} from "../../ui";

export interface DeliveryStatusLineProps {
  tracker: MessageDeliveryTracker;
  offline?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onOpenChannel?: () => void;
  onStartRole?: (role: TeamRoleState) => void;
  compact?: boolean;
  inChannel?: boolean;
}

// FloatingDeliveryDock shows delivery status while the channel and composer are closed.
export function FloatingDeliveryDock({
  open, ...status
}: Omit<DeliveryStatusLineProps, "compact" | "inChannel"> & { open: boolean }) {
  const panel = useRef<HTMLDivElement>(null);
  const { mounted, state } = usePresence(open, panel);
  return mounted ? (
    <div className="floating-delivery-dock" ref={panel} data-state={state} inert={!open}>
      <DeliveryStatusLine {...status} compact />
    </div>
  ) : null;
}

// DeliveryStatusLine renders the truthful 4-stage Chorus delivery and processing
// state derived from channel_read_seq and observed role state.
export function DeliveryStatusLine({
  tracker,
  offline = false,
  serviceTitles,
  singleServiceKey,
  onOpenChannel,
  onStartRole,
  compact = false,
  inChannel = false,
}: DeliveryStatusLineProps) {
  const { phase, agent, queuedCount, currentWork } = tracker;
  const name = formatSenderName(agent.role, agent.service_key, serviceTitles, singleServiceKey);
  const animate = !offline && agent.availability === "running" && (phase === "working" || phase === "waking");
  const countPrefix = queuedCount > 1 ? `${queuedCount} messages sent` : "Sent";

  let summary: string;
  let detail: string | undefined;
  switch (phase) {
    case "queued":
      summary = `${countPrefix} · Waiting for ${name}`;
      detail = currentWork !== undefined
        ? `Busy: ${currentWork} · your message is waiting`
        : `${name} is busy · your message is waiting`;
      break;
    case "waking":
      summary = `${countPrefix} · Starting the ${name}…`;
      break;
    case "delivering":
      summary = `${countPrefix} · Delivering to ${name}…`;
      break;
    case "working":
      summary = `Read by ${name} · Working…`;
      detail = currentWork;
      break;
    case "blocked":
      if (tracker.blockedReason === "error") {
        summary = tracker.readByAgent
          ? `Read by ${name} · Stopped with an error`
          : `${countPrefix} · ${name} stopped with an error`;
      } else if (tracker.blockedReason === "silent") {
        summary = tracker.readByAgent
          ? `Read by ${name} · Not responding`
          : `${countPrefix} · ${name} is not responding`;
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
      summary = `Read by ${name}`;
      break;
  }

  return (
    <div
      className="delivery-status"
      data-compact={compact || undefined}
      data-in-channel={inChannel || undefined}
      data-phase={phase}
      data-animated={animate || undefined}
      role="status"
      aria-live="polite"
    >
      <span className="delivery-indicator" aria-hidden="true">
        {phase === "read" ? <Icon name="check" /> : null}
      </span>
      <span className="delivery-copy">
        <strong className="delivery-summary">{summary}</strong>
        {detail === undefined ? null : <span className="delivery-detail">{detail}</span>}
      </span>
      <span className="delivery-actions">
        {phase === "offline" && canStartRoleSession(agent) && onStartRole !== undefined ? (
          <Button variant="secondary" onClick={() => onStartRole(agent)}>{`Start ${name}`}</Button>
        ) : null}
        {compact && onOpenChannel !== undefined ? (
          <LinkButton variant="text" onClick={onOpenChannel}>Channel</LinkButton>
        ) : null}
      </span>
    </div>
  );
}

export interface QuickMessagePopoverProps {
  open: boolean;
  stage: "project" | "discover" | "design" | "build" | "validate";
  roles: readonly TeamRoleState[];
  words: string;
  recipient: ChannelRecipientTarget;
  busy: boolean;
  disabled: boolean;
  error: string | null;
  tracker?: MessageDeliveryTracker;
  offline?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onClose: () => void;
  onWords: (words: string, recipient?: ChannelRecipientTarget) => void;
  onRecipient: (recipient: ChannelRecipientTarget) => void;
  onSend: () => void;
  onOpenChannel: () => void;
  onStartRole?: (role: TeamRoleState) => void;
}

// QuickMessagePopover floats cleanly at the bottom-right corner without blocking
// the active stage, sharing the Project channel draft and sending directly to
// the selected agent on Enter (Shift+Enter for newline).
export function QuickMessagePopover({
  open,
  stage,
  roles,
  words,
  recipient,
  busy,
  disabled,
  error,
  tracker,
  offline = false,
  serviceTitles,
  singleServiceKey,
  onClose,
  onWords,
  onRecipient,
  onSend,
  onOpenChannel,
  onStartRole,
}: QuickMessagePopoverProps) {
  const titleID = useId();
  const panel = useRef<HTMLElement>(null);
  const { mounted, state } = usePresence(open, panel);
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const wasBusyRef = useRef(busy);
  const builders = roles.filter((role) => role.role === "builder");
  const tester = roles.find((role) => role.role === "test_writer");
  const hasWorking = roles.some((role) => role.state === "working");
  const suggestions = contextualQuickPrompts(stage, hasWorking);
  const canSend = !busy && !disabled && words.trim() !== "";

  useEffect(() => {
    if (!open) return;
    inputRef.current?.focus({ preventScroll: true });
    const onEscape = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.key !== "Escape") return;
      if (document.querySelector("[data-radix-popper-content-wrapper]") !== null) return;
      event.preventDefault();
      onCloseRef.current();
    };
    document.addEventListener("keydown", onEscape);
    return () => {
      document.removeEventListener("keydown", onEscape);
    };
  }, [open]);

  useEffect(() => {
    const finishedSend = wasBusyRef.current && !busy;
    wasBusyRef.current = busy;
    if (open && finishedSend) {
      window.requestAnimationFrame(() => inputRef.current?.focus());
    }
  }, [busy, open]);

  if (!mounted) return null;

  const recipientOptions: SelectOption[] = [
    { value: "guide", label: "Architect", detail: "Always notify the Architect" },
    { value: "skeptic", label: "Skeptic", detail: "Independent design review" },
    ...builders.map((builder) => {
      const display = formatSenderName("builder", builder.service_key, serviceTitles, singleServiceKey);
      const value = builders.length === 1 && builder.service_key === undefined
        ? "builder"
        : builder.service_key === undefined ? "builder" : `builder:${builder.service_key}`;
      return { value, label: display, detail: "Implements the service" };
    }),
    ...(tester === undefined ? [] : [{ value: "test_writer", label: "Tester", detail: "Writes verification tests" }]),
    { value: "all", label: "Everyone", detail: "Notify every active agent" },
  ];

  const activeRecipientValue = encodeRecipient(recipient.to === "team" && !recipient.broadcast ? { to: "guide" } : recipient);
  const targetRole = roles.find((role) =>
    recipient.to === "guide" ? role.role === "guide"
      : recipient.to === "skeptic" ? role.role === "skeptic"
        : recipient.to === "test_writer" ? role.role === "test_writer"
          : recipient.to === "builder" ? role.role === "builder" && (recipient.serviceKey === undefined || role.service_key === recipient.serviceKey)
            : role.role === "guide");

  return (
    <aside
      className="quick-message-popover"
      ref={panel}
      data-state={state}
      inert={!open}
      role="dialog"
      aria-labelledby={titleID}
    >
      <div className="quick-message-head">
        <div className="quick-message-title" id={titleID}>
          <RoleAvatar role={targetRole?.role ?? "guide"} />
          <DockTabActive.Provider value={open}>
            <Select
              size="sm"
              aria-label="Message recipient"
              value={activeRecipientValue}
              options={recipientOptions}
              disabled={busy || disabled}
              onValueChange={(next) => {
                const parsed = decodeRecipient(next);
                if (parsed !== undefined) onRecipient(parsed);
              }}
            />
          </DockTabActive.Provider>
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
      {targetRole?.state === "working" ? (
        <p className="quick-message-busy">
          {tracker?.phase === "queued"
            ? "Busy · your message is waiting"
            : "Busy right now · you can still leave a message"}
        </p>
      ) : null}

      {words.trim() === "" && suggestions.length > 0 ? (
        <div className="quick-message-chips" aria-label="Suggested prompts">
          {suggestions.map((chip) => (
            <Button
              key={chip.label}
              variant="ghost"
              disabled={busy || disabled}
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
          if (canSend) onSend();
        }}
      >
        <Textarea
          ref={inputRef}
          aria-label="Quick message to agent"
          rows={3}
          value={words}
          readOnly={busy}
          disabled={disabled}
          placeholder="Message the team… (Enter to send, Shift+Enter for new line)"
          onChange={(event) => onWords(event.currentTarget.value)}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing) return;
            if (event.key === "Enter" && !event.shiftKey && canSend) {
              event.preventDefault();
              onSend();
            }
          }}
        />
        {error === null ? null : <p className="workspace-error" role="alert">{error}</p>}
        <div className="quick-message-foot">
          <span className="quick-message-hint">Enter to send · Esc to close</span>
          <Button variant="primary" type="submit" disabled={!canSend}>
            {busy ? "Sending…" : "Send"}
          </Button>
        </div>
      </form>

      {tracker === undefined ? null : (
        <DeliveryStatusLine
          tracker={tracker}
          offline={offline}
          serviceTitles={serviceTitles}
          singleServiceKey={singleServiceKey}
          onStartRole={onStartRole}
        />
      )}
    </aside>
  );
}
