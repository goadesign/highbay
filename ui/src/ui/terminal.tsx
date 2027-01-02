// terminal.tsx renders the docked interactive xterm.js terminal with
// FitAddon + ResizeObserver sizing, live bottom tailing with wheel scrollback +
// "Jump to live output", focused OSC 52 writes, and keyboard copy and exit.

import React, { useContext, useEffect, useId, useRef, useState } from "react";
import { FitAddon } from "@xterm/addon-fit";
import { Terminal } from "@xterm/xterm";
import {
  TeamRoleState,
  TerminalClientFrame,
  WEBSOCKET_ROUTES,
} from "../types";
import {
  ROLE_TITLES,
  AgentRole,
  type ChangeTitle,
  canRestartErroredRole,
  canStartRoleSession,
  describeRoleChip,
} from "../domain/roles";
import { Button } from "./primitives";
import { WorkspaceReloadContext, WorkspaceWriteButton } from "./workspace-recovery";
import { CopyRecoveryText, writeClipboardText } from "./clipboard-recovery";
import { bytesToBase64 } from "../domain/attachments";

// TerminalTicketOutcome returns a single-use WebSocket ticket or refusal message.
export type TerminalTicketOutcome =
  | { ok: true; ticket: string; terminalID: string }
  | { ok: false; message: string };

// ConnectionStatus is this pane's socket state. "reload" means this page is
// from an earlier Highbay build, so it requested no terminal ticket.
type ConnectionStatus = "connecting" | "connected" | "closed" | "error" | "reload";

interface ClosedDetails {
  reason: string;
  exitCode?: number;
}

const responseKeys = [
  { label: "↑", name: "Up arrow", data: "\x1b[A", application: "\x1bOA" },
  { label: "↓", name: "Down arrow", data: "\x1b[B", application: "\x1bOB" },
  { label: "Esc", name: "Escape", data: "\x1b" },
  { label: "Tab", name: "Tab", data: "\t" },
  { label: "Enter ↵", name: "Enter", data: "\r" },
];

function clampCols(cols: number): number {
  return Math.max(20, Math.min(500, Math.trunc(cols)));
}

function clampRows(rows: number): number {
  return Math.max(5, Math.min(250, Math.trunc(rows)));
}

function currentTerminalTheme(showCursor = true) {
  const style = getComputedStyle(document.documentElement);
  return {
    background: style.getPropertyValue("--term-bg").trim(),
    foreground: style.getPropertyValue("--term-text").trim(),
    cursor: showCursor ? style.getPropertyValue("--term-cursor").trim() : "transparent",
    selectionBackground: style.getPropertyValue("--term-selection").trim(),
  };
}

// base64ToBytes decodes base64 PTY output frames and OSC 52 clipboard payloads.
export function base64ToBytes(encoded: string): Uint8Array {
  const binary = atob(encoded);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) {
    bytes[i] = binary.charCodeAt(i);
  }
  return bytes;
}

function binaryStringToBytes(raw: string): Uint8Array {
  const bytes = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) {
    bytes[i] = raw.charCodeAt(i) & 0xff;
  }
  return bytes;
}

// decodeOsc52Text parses an OSC 52 write payload ("<selection>;<base64>") and
// ignores clipboard read queries ("?") so programs in the PTY can never read
// the user's clipboard.
export function decodeOsc52Text(data: string): string | null {
  const separator = data.indexOf(";");
  if (separator < 0) return null;
  const payload = data.slice(separator + 1).replace(/\s+/g, "");
  if (payload === "" || payload === "?") return null;
  try {
    return new TextDecoder().decode(base64ToBytes(payload));
  } catch {
    return null;
  }
}

// canAcceptTerminalOsc52 reports whether a terminal may write an OSC 52
// clipboard sequence. Only the actively focused terminal in a focused document
// is allowed so unfocused background PTY output cannot replace the user's
// clipboard.
export function canAcceptTerminalOsc52(documentFocused: boolean, terminalContainsActiveElement: boolean): boolean {
  return documentFocused && terminalContainsActiveElement;
}

// writeTerminalClipboard writes copied terminal text using the browser's
// Clipboard API without bypassing focus or user-gesture checks.
export function writeTerminalClipboard(text: string): void {
  if (text === "") return;
  if (typeof navigator !== "undefined" && navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
    void navigator.clipboard.writeText(text).catch(() => {
      // Respect browser clipboard permission and focus boundaries.
    });
  }
}

function describeClosedReason(reason: string): string {
  switch (reason) {
    case "detached":
      return "Terminal stream disconnected";
    case "exited":
      return "Agent session finished";
    case "killed":
      return "Agent session stopped";
    default:
      return reason;
  }
}

interface TerminalPaneProps {
  role: AgentRole;
  roleState: TeamRoleState | undefined;
  working: boolean;
  changes: readonly ChangeTitle[];
  autoFocus: boolean;
  restartSeq: number;
  disabled: boolean;
  restarting: boolean;
  starting?: boolean;
  startPending?: boolean;
  showPaneLabel: boolean;
  labelledByTab: boolean;
  toolbarError?: string | null;
  showEscapeHint?: boolean;
  responseInput?: { armed: boolean; readOnly: boolean; onKeyDown: () => void; allow: () => boolean };
  dockControls?: { navigation: React.ReactNode; resize: React.ReactNode };
  onConsumeAutoFocus: () => void;
  onCreateTicket: (role: AgentRole, signal: AbortSignal) => Promise<TerminalTicketOutcome>;
  onStart?: () => void;
  onRestart?: (role: AgentRole) => void;
  onFocusEscape: () => void;
}

// TerminalPane attaches one interactive xterm.js session. A refused explicit
// copy shortcut keeps only the requested selection available for manual copy.
export function TerminalPane({
  role,
  roleState,
  working,
  changes,
  autoFocus,
  restartSeq,
  disabled,
  restarting,
  starting = false,
  startPending = false,
  showPaneLabel,
  labelledByTab,
  toolbarError,
  showEscapeHint = false,
  responseInput,
  dockControls,
  onConsumeAutoFocus,
  onCreateTicket,
  onStart,
  onRestart,
  onFocusEscape,
}: TerminalPaneProps) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<Terminal | null>(null);
  const copyField = useRef<HTMLTextAreaElement>(null);
  const copyHelpId = useId();
  const escapeHelpId = useId();
  const followLiveRef = useRef(true);
  const autoFocusRef = useRef(autoFocus);
  const onConsumeAutoFocusRef = useRef(onConsumeAutoFocus);
  const onCreateTicketRef = useRef(onCreateTicket);
  const onFocusEscapeRef = useRef(onFocusEscape);
  const responseInputRef = useRef(responseInput);
  autoFocusRef.current = autoFocus;
  onConsumeAutoFocusRef.current = onConsumeAutoFocus;
  onCreateTicketRef.current = onCreateTicket;
  onFocusEscapeRef.current = onFocusEscape;
  responseInputRef.current = responseInput;
  // A connection reads the reload need when it starts, so a build change never
  // closes a socket that is already open.
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const requiresReloadRef = useRef(requiresReload);
  requiresReloadRef.current = requiresReload;

  const [status, setStatus] = useState<ConnectionStatus>("connecting");
  const [connectError, setConnectError] = useState<string | null>(null);
  const [closedDetails, setClosedDetails] = useState<ClosedDetails | null>(null);
  const [scrolledUp, setScrolledUp] = useState(false);
  const [reconnectNonce, setReconnectNonce] = useState(0);
  const [copyRecovery, setCopyRecovery] = useState<{ text: string }>();

  const hasTerminal = roleState?.has_terminal ?? false;
  const hadTerminalRef = useRef(hasTerminal);
  const isManaged = roleState?.terminal_managed ?? false;
  const isReadOnly = hasTerminal && !isManaged;
  const needsInput = roleState?.agent_state.type === "needs_terminal_input" && roleState.agent_state.value.terminal === "managed";
  const chip = describeRoleChip(roleState, role, changes);
  const pulseWorking = !disabled && isManaged && working;

  useEffect(() => {
    if (copyRecovery !== undefined) copyField.current?.focus({ preventScroll: true });
  }, [copyRecovery]);

  function closeCopyRecovery() {
    setCopyRecovery(undefined);
    termRef.current?.focus();
  }

  useEffect(() => {
    if (!hasTerminal) {
      const lostTerminal = hadTerminalRef.current;
      hadTerminalRef.current = false;
      if (autoFocusRef.current) {
        onConsumeAutoFocusRef.current();
        onFocusEscapeRef.current();
      } else if (lostTerminal && document.activeElement === document.body) {
        onFocusEscapeRef.current();
      }
      return;
    }
    hadTerminalRef.current = true;
    const host = hostRef.current;
    if (host === null) {
      return;
    }

    setStatus("connecting");
    setConnectError(null);
    setClosedDetails(null);
    setScrolledUp(false);
    setCopyRecovery(undefined);
    followLiveRef.current = true;
    if (requiresReloadRef.current) {
      // Each new connection requests a ticket, which this page can no longer send.
      setStatus("reload");
      return;
    }

    const abortController = new AbortController();
    let disposed = false;
    let applyingServerResize = false;
    let socket: WebSocket | null = null;
    let term: Terminal | null = null;
    let fitAddon: FitAddon | null = null;
    let resizeObserver: ResizeObserver | null = null;
    const responsePhone = responseInputRef.current === undefined ? undefined : window.matchMedia("(max-width: 640px)");
    // This connection accepts repeats only for presses it saw start after
    // it was armed. A held key from a prior pane or connection stays blocked.
    const responseKeysDown = responsePhone === undefined ? undefined : new Set<string>();
    const onResponseViewportChange = () => {
      if (term !== null) term.options.fontSize = responsePhone?.matches ? 11.5 : 13;
    };
    let latestCopy = 0;
    const encoder = new TextEncoder();

    const sendFrame = (frame: TerminalClientFrame) => {
      if (socket !== null && socket.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify(frame));
      }
    };
    const sendInput = (bytes: Uint8Array) => {
      if (bytes.byteLength === 0 || responseInputRef.current?.allow() === false) return;
      sendFrame({ client_frame: { kind: "input", data: bytesToBase64(bytes) } });
    };

    const syncScrollPosition = () => {
      if (term === null) {
        return;
      }
      const buf = term.buffer.active;
      const atBottom = buf.viewportY >= buf.baseY - 1;
      followLiveRef.current = atBottom;
      setScrolledUp(!atBottom);
    };

    try {
      term = new Terminal({
        disableStdin: isReadOnly,
        cursorBlink: !isReadOnly,
        macOptionClickForcesSelection: true,
        scrollback: 5000,
        fontSize: responsePhone?.matches ? 11.5 : 13,
        lineHeight: 1.24,
        fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace",
        theme: currentTerminalTheme(responseInputRef.current?.armed !== false),
      });
      termRef.current = term;
      responsePhone?.addEventListener("change", onResponseViewportChange);
      fitAddon = new FitAddon();
      term.loadAddon(fitAddon);

      // Register write-only OSC 52 handler gated on terminal focus so mouse-tracking
      // TUIs (Claude Code, Codex, OpenCode) copy selected text only while the user
      // is actively focused in this terminal.
      term.parser.registerOscHandler(52, (data) => {
        if (!canAcceptTerminalOsc52(document.hasFocus(), host.contains(document.activeElement))) {
          return true;
        }
        const decoded = decodeOsc52Text(data);
        if (decoded !== null) {
          writeTerminalClipboard(decoded);
        }
        return true;
      });

      term.open(host);
      term.textarea?.setAttribute("aria-describedby", escapeHelpId);

      try {
        fitAddon.fit();
      } catch {
        // Headless test shims keep default cols/rows.
      }

      term.onScroll(() => {
        syncScrollPosition();
      });

      term.attachCustomKeyEventHandler((event) => {
        if (responseKeysDown !== undefined) {
          const key = event.code || event.key;
          if (event.type === "keyup") responseKeysDown.delete(key);
          if (event.type === "keydown") {
            if (event.repeat && !responseKeysDown.has(key)) {
              event.preventDefault();
              return false;
            }
            if (!event.repeat) {
              const response = responseInputRef.current;
              response?.onKeyDown();
              if (response?.armed && socket?.readyState === WebSocket.OPEN) responseKeysDown.add(key);
            }
          }
        }
        if (event.type === "keydown" && event.ctrlKey && event.shiftKey && event.key === "Escape") {
          event.preventDefault();
          event.stopPropagation();
          onFocusEscapeRef.current();
          return false;
        }
        if (event.type === "keydown" && event.key.toLowerCase() === "c" && !event.altKey && term !== null &&
            ((event.metaKey && !event.ctrlKey) || (event.ctrlKey && event.shiftKey && !event.metaKey))) {
          const text = term.getSelection();
          if (text !== "") {
            event.preventDefault();
            const attempt = ++latestCopy;
            void writeClipboardText(text).then((copied) => {
              if (disposed || attempt !== latestCopy || !document.hasFocus() || !host.contains(document.activeElement)) return;
              setCopyRecovery(copied ? undefined : { text });
            });
            return false;
          }
        }
        return true;
      });

      if (!isReadOnly) {
        term.onData((data) => sendInput(encoder.encode(data)));
        term.onBinary((raw) => sendInput(binaryStringToBytes(raw)));
      }

      term.onResize(({ cols, rows }) => {
        if (!isReadOnly && !applyingServerResize) {
          sendFrame({
            client_frame: {
              kind: "resize",
              cols: clampCols(cols),
              rows: clampRows(rows),
            },
          });
        }
        if (followLiveRef.current && term !== null) {
          term.scrollToBottom();
        }
      });

      if (typeof ResizeObserver !== "undefined") {
        resizeObserver = new ResizeObserver(() => {
          if (!disposed && fitAddon !== null && host.clientWidth > 0 && host.clientHeight > 0) {
            try {
              fitAddon.fit();
              if (followLiveRef.current && term !== null) {
                term.scrollToBottom();
              }
            } catch {
              // Ignore transient zero-size layout passes.
            }
          }
        });
        resizeObserver.observe(host);
      }
    } catch {
      if (autoFocusRef.current) {
        onConsumeAutoFocusRef.current();
        onFocusEscapeRef.current();
      }
    }

    const handleFocusIn = () => {
      if (!isReadOnly) {
        sendFrame({ client_frame: { kind: "focus", focused: true } });
      }
    };
    const handleFocusOut = () => {
      responseKeysDown?.clear();
      if (!isReadOnly) {
        sendFrame({ client_frame: { kind: "focus", focused: false } });
      }
    };
    host.addEventListener("focusin", handleFocusIn);
    host.addEventListener("focusout", handleFocusOut);

    void (async () => {
      const ticketOutcome = await onCreateTicketRef.current(role, abortController.signal);
      if (disposed || abortController.signal.aborted) {
        return;
      }
      if (!ticketOutcome.ok) {
        setStatus("error");
        setConnectError(ticketOutcome.message);
        return;
      }
      if (typeof WebSocket === "undefined") {
        setStatus("error");
        setConnectError("WebSocket is not supported in this browser environment.");
        return;
      }

      const cols = clampCols(term?.cols ?? 100);
      const rows = clampRows(term?.rows ?? 32);
      const encoded = WEBSOCKET_ROUTES.attach_role_terminal.encode({
        role,
        service_key: roleState?.service_key,
        ticket: ticketOutcome.ticket,
        cols,
        rows,
        observe: isReadOnly,
      });
      const wsProtocol = window.location.protocol === "https:" ? "wss://" : "ws://";
      const ws = new WebSocket(wsProtocol + window.location.host + encoded.path);
      socket = ws;

      ws.addEventListener("open", () => {
        if (disposed) {
          return;
        }
        setStatus("connected");
        // Re-fit once connected so the PTY matches the live rendered box.
        if (fitAddon !== null && host.clientWidth > 0 && host.clientHeight > 0) {
          try {
            fitAddon.fit();
          } catch {
            // Keep initial dimensions.
          }
        }
        if (!isReadOnly && host.contains(document.activeElement)) {
          sendFrame({ client_frame: { kind: "focus", focused: true } });
        }
      });

      ws.addEventListener("message", (event) => {
        if (disposed || typeof event.data !== "string") {
          return;
        }
        let parsed: unknown;
        try {
          parsed = JSON.parse(event.data);
        } catch {
          return;
        }
        if (!WEBSOCKET_ROUTES.attach_role_terminal.decodeFrame(parsed)) {
          return;
        }
        const frame = parsed.server_frame;
        if (frame.kind === "output") {
          const bytes = base64ToBytes(frame.data);
          const shouldTail = followLiveRef.current;
          if (term !== null) {
            term.write(bytes, () => {
              if (!disposed) {
                if (shouldTail && term !== null) {
                  term.scrollToBottom();
                  followLiveRef.current = true;
                  setScrolledUp(false);
                } else {
                  syncScrollPosition();
                }
                if (bytes.byteLength > 0) {
                  sendFrame({ client_frame: { kind: "credit", bytes: bytes.byteLength } });
                }
              }
            });
          } else if (bytes.byteLength > 0) {
            sendFrame({ client_frame: { kind: "credit", bytes: bytes.byteLength } });
          }
        } else if (frame.kind === "resize") {
          const nextCols = clampCols(frame.cols);
          const nextRows = clampRows(frame.rows);
          if (term !== null && (term.cols !== nextCols || term.rows !== nextRows)) {
            applyingServerResize = true;
            try {
              term.resize(nextCols, nextRows);
            } finally {
              applyingServerResize = false;
            }
          }
        } else if (frame.kind === "closed") {
          setStatus("closed");
          setClosedDetails({
            reason: frame.reason,
            exitCode: frame.exit_code,
          });
        }
      });

      ws.addEventListener("error", () => {
        if (disposed) {
          return;
        }
        setStatus((prev) => (prev === "closed" ? prev : "error"));
        setConnectError((prev) => prev ?? "Terminal stream disconnected.");
      });

      ws.addEventListener("close", () => {
        if (disposed) {
          return;
        }
        setStatus((prev) => (prev === "error" ? prev : "closed"));
      });
    })();

    return () => {
      disposed = true;
      termRef.current = null;
      abortController.abort();
      host.removeEventListener("focusin", handleFocusIn);
      host.removeEventListener("focusout", handleFocusOut);
      resizeObserver?.disconnect();
      responsePhone?.removeEventListener("change", onResponseViewportChange);
      if (
        socket !== null &&
        (socket.readyState === WebSocket.OPEN || socket.readyState === WebSocket.CONNECTING)
      ) {
        socket.close();
      }
      term?.dispose();
    };
  }, [role, hasTerminal, isReadOnly, reconnectNonce, restartSeq, escapeHelpId]);

  useEffect(() => {
    if (termRef.current !== null && responseInput?.armed !== undefined) {
      termRef.current.options.theme = currentTerminalTheme(responseInput.armed);
    }
  }, [responseInput?.armed]);

  useEffect(() => {
    if (!autoFocus || !hasTerminal) return;
    onConsumeAutoFocusRef.current();
    const activeEl = document.activeElement;
    const userTypingOutside =
      activeEl instanceof HTMLElement &&
      activeEl.closest(".workspace-terminal") === null &&
      (activeEl instanceof HTMLInputElement ||
        activeEl instanceof HTMLTextAreaElement ||
        activeEl instanceof HTMLSelectElement ||
        activeEl.isContentEditable);
    if (isReadOnly) {
      if (!userTypingOutside) onFocusEscapeRef.current();
      return;
    }
    if (termRef.current !== null && !userTypingOutside) {
      termRef.current.focus();
    }
  }, [autoFocus, hasTerminal, isReadOnly, reconnectNonce]);

  const panelSemantics = labelledByTab
    ? {
        id: "highbay-terminal-panel-" + role,
        role: "tabpanel" as const,
        "aria-labelledby": "highbay-terminal-tab-" + role,
      }
    : {
        id: "highbay-terminal-split-panel-" + role,
        role: "region" as const,
        "aria-label": ROLE_TITLES[role] + " terminal",
      };

  const header = !showPaneLabel ? null : (
    <div className="highbay-terminal-pane-label workspace-terminal-toolbar" data-dock-controls={dockControls !== undefined || undefined}>
      {dockControls?.navigation}
      <div className="highbay-terminal-pane-title">
        <span className="highbay-role-dot" data-tone={chip.tone} data-pulse={pulseWorking || undefined} aria-hidden="true" />
        {dockControls === undefined ? <strong>{ROLE_TITLES[role]}</strong> : null}
        {hasTerminal && (chip.isActive || chip.needsAttention) ? (
          <span className="highbay-terminal-pane-status">{chip.statusLabel}</span>
        ) : null}
        {hasTerminal && status === "connecting" ? (
          <span className="highbay-terminal-pane-status">Connecting…</span>
        ) : null}
      </div>
      <div className="highbay-terminal-pane-end">
        {hasTerminal && toolbarError !== undefined && toolbarError !== null ? <span role="alert">{toolbarError}</span> : null}
        {hasTerminal && showEscapeHint ? (
          <span className="terminal-escape-hint" aria-hidden="true">
            <kbd>Ctrl</kbd><kbd>Shift</kbd><kbd>Esc</kbd> page focus
          </span>
        ) : null}
      </div>
      {dockControls?.resize}
    </div>
  );

  if (!hasTerminal) {
    const isStarting = roleState?.agent_state.type === "starting";
    const isUnknown = roleState?.agent_state.type === "status_unavailable";
    const isConnected = !isStarting && roleState?.availability === "connected";
    const canRestartError = roleState !== undefined && canRestartErroredRole(roleState) && onRestart !== undefined;
    const canStartStopped = !canRestartError && roleState !== undefined && canStartRoleSession(roleState) && onStart !== undefined;
    const hasEmptyError = toolbarError !== undefined && toolbarError !== null;
    const stopped = roleState?.agent_state.type === "idle" && roleState.agent_state.value.session === "stopped";
    const emptyMessage = isStarting
      ? `${ROLE_TITLES[role]} is starting…`
      : isUnknown
      ? hasEmptyError ? null : `Status is currently unavailable for ${ROLE_TITLES[role]}.`
      : isConnected
      ? `${ROLE_TITLES[role]} is connected from your editor session.`
      : role === "test_repair"
      ? "Test repair starts from Discover when baseline tests fail."
      : role === "legacy_cleanup"
      ? "Legacy cleanup starts from Discover after a migration lands."
      : canRestartError
      ? `${ROLE_TITLES[role]} ${chip.statusLabel.toLowerCase()}.`
      : stopped && role !== "skeptic"
      ? `${ROLE_TITLES[role]}’s terminal stopped.`
      : role === "guide"
      ? "Architect has no terminal yet."
      : canStartStopped && roleState.agent_state.type === "idle" && roleState.agent_state.value.session === "not_started"
      ? `${ROLE_TITLES[role]} is assigned and ready to start.`
      : canStartStopped
      ? `${ROLE_TITLES[role]} stopped before finishing its current assignment.`
      : role === "skeptic"
      ? "Skeptic starts automatically when a proposal is ready for review."
      : `${ROLE_TITLES[role]} starts automatically when a build needs it.`;
    return (
      <div
        {...panelSemantics}
        className="highbay-terminal-empty"
        data-role={role}
        data-status="unavailable"
      >
        {header}
        {emptyMessage === null ? null : <p className="highbay-muted">{emptyMessage}</p>}
        {hasEmptyError ? <p role="alert">{toolbarError}</p> : null}
        {canRestartError ? (
          <WorkspaceWriteButton
            variant="secondary"
            disabled={disabled || restarting}
            onClick={() => onRestart(role)}
          >
            {restarting ? "Restarting…" : "Restart " + ROLE_TITLES[role]}
          </WorkspaceWriteButton>
        ) : canStartStopped ? (
          <WorkspaceWriteButton
            variant="secondary"
            disabled={disabled || startPending}
            onClick={onStart}
          >
            {starting ? "Starting…" : "Start " + ROLE_TITLES[role]}
          </WorkspaceWriteButton>
        ) : null}
      </div>
    );
  }

  const disconnectedMessage =
    connectError !== null
      ? connectError
      : status === "closed"
      ? closedDetails !== null
        ? `${describeClosedReason(closedDetails.reason)}${
            closedDetails.exitCode !== undefined ? ` (exit ${closedDetails.exitCode})` : ""
          }.`
        : "Terminal connection lost."
      : status === "reload"
      ? "This terminal is not connected."
      : null;

  return (
    <div
      {...panelSemantics}
      className="highbay-terminal-pane"
      data-role={role}
      data-status={status}
      data-input-armed={responseInput?.armed}
    >
      {header}

      {needsInput && responseInput === undefined ? (
        <div
          id={"highbay-terminal-needs-input-" + role}
          className="highbay-terminal-notice"
          data-tone="attention"
          role="status"
        >
          <span className="highbay-role-dot" data-tone="attention" aria-hidden="true" />
          <span>
            <strong>Waiting for your input</strong> — click inside the terminal below to respond.
          </span>
        </div>
      ) : isReadOnly ? (
        <div
          id={"highbay-terminal-readonly-" + role}
          className="highbay-terminal-notice"
          role="status"
        >
          <span>
            <strong>View only.</strong> The agent is running in your own terminal.
          </span>
        </div>
      ) : null}

      {requiresReload && status !== "connected" && status !== "connecting" ? (
        // The page's own Reload stays reachable beside this pane, so the pane
        // only says what to do after it. A reloaded page opens no terminal by
        // itself, so the person opens this one again.
        <div className="highbay-terminal-notice" data-tone="warning" role="status">
          <span>{status === "reload" ? "After reloading, open the terminal again."
            : `${disconnectedMessage ?? "Terminal connection lost."} After reloading, open the terminal again.`}</span>
        </div>
      ) : disconnectedMessage !== null ? (
        <div
          className="highbay-terminal-notice"
          data-tone={connectError !== null ? "error" : "warning"}
          role={connectError !== null ? "alert" : "status"}
        >
          <span>{disconnectedMessage}</span>
          <WorkspaceWriteButton
            id={"highbay-terminal-reconnect-" + role}
            variant="secondary"
            disabled={disabled || restarting}
            onClick={() => setReconnectNonce((n) => n + 1)}
          >
            Reconnect
          </WorkspaceWriteButton>
        </div>
      ) : null}

      <div className="highbay-terminal-viewport-wrap">
        <span id={escapeHelpId} className="highbay-visually-hidden">Press Control Shift Escape to leave terminal focus.</span>
        <div
          ref={hostRef}
          id={"highbay-terminal-host-" + role}
          className="highbay-terminal-host"
          data-terminal-input=""
        />
        {copyRecovery === undefined ? null : (
          <section className="terminal-copy-recovery" aria-label="Copy terminal selection" onKeyDown={(event) => {
            if (event.key !== "Escape") return;
            event.preventDefault();
            event.stopPropagation();
            if (event.ctrlKey && event.shiftKey) {
              setCopyRecovery(undefined);
              onFocusEscape();
            } else {
              closeCopyRecovery();
            }
          }}>
            <div className="terminal-copy-recovery-actions">
              <p id={copyHelpId}>Clipboard access is unavailable. Copy the selected text.</p>
              <Button variant="secondary" onClick={closeCopyRecovery}>Close</Button>
            </div>
            <CopyRecoveryText label="Selected terminal text" describedBy={copyHelpId}
              text={copyRecovery.text} fieldRef={copyField} />
          </section>
        )}
        {scrolledUp ? (
          <Button
            variant="secondary"
            data-jump-to-live=""
            onClick={() => {
              termRef.current?.scrollToBottom();
              followLiveRef.current = true;
              setScrolledUp(false);
            }}
          >
            ↓ Jump to live output
          </Button>
        ) : null}
      </div>
      {responseInput === undefined || isReadOnly ? null : (
        <div className="terminal-response-keys" role="group" aria-label="Terminal keys">
          {responseKeys.map((key) => (
            <Button key={key.name} variant={key.name === "Enter" ? "primary" : "secondary"} aria-label={key.name}
              disabled={responseInput.readOnly || !responseInput.armed || status !== "connected"}
              onClick={() => {
                const term = termRef.current;
                if (term === null) return;
                term.input(term.modes.applicationCursorKeysMode ? key.application ?? key.data : key.data, true);
              }}>{key.label}</Button>
          ))}
        </div>
      )}
    </div>
  );
}
