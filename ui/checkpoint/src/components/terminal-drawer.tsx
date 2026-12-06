// terminal-drawer.tsx renders Surface 3's docked Live Agent Terminal with
// Architect / Builder / Tester tabs scoped to relevant roles, smooth top-edge
// drag + keyboard resizing, optional side-by-side Split view on wide viewports,
// interactive FitAddon + ResizeObserver sizing, live bottom tailing with wheel
// scrollback + "Jump to live output", and Ctrl+Shift+Esc keyboard focus escape—
// without exposing confusing process-management controls in the toolbar.

import React, { useEffect, useRef, useState } from "react";
import { FitAddon } from "@xterm/addon-fit";
import { Terminal } from "@xterm/xterm";
import {
  WorkspaceChange,
  TeamRoleState,
  TerminalClientFrame,
  WEBSOCKET_ROUTES,
} from "../types";
import {
  ROLE_TITLES,
  AgentRole,
  describeRoleChip,
} from "./role-labels";
import { Button } from "./shadcn";

// TerminalTicketOutcome returns a single-use WebSocket ticket or refusal message.
export type TerminalTicketOutcome =
  | { ok: true; ticket: string }
  | { ok: false; message: string };

type ConnectionStatus = "connecting" | "connected" | "closed" | "error";

interface ClosedDetails {
  reason: string;
  exitCode?: number;
}

function clampCols(cols: number): number {
  return Math.max(20, Math.min(500, Math.trunc(cols)));
}

function clampRows(rows: number): number {
  return Math.max(5, Math.min(250, Math.trunc(rows)));
}

function currentTerminalTheme() {
  return {
    background: "#0b1120",
    foreground: "#f1f5f9",
    cursor: "#38bdf8",
    selectionBackground: "rgba(56, 189, 248, 0.28)",
  };
}

// bytesToBase64 encodes raw PTY input bytes for TerminalClientFrame JSON transport.
export function bytesToBase64(bytes: Uint8Array): string {
  let binary = "";
  const chunk = 0x8000;
  for (let offset = 0; offset < bytes.length; offset += chunk) {
    const slice = bytes.subarray(offset, offset + chunk);
    for (let i = 0; i < slice.length; i++) {
      binary += String.fromCharCode(slice[i]);
    }
  }
  return btoa(binary);
}

// base64ToBytes decodes base64 PTY output frames from TerminalServerFrame.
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
  changes: readonly WorkspaceChange[];
  autoFocus: boolean;
  restartSeq: number;
  disabled: boolean;
  restarting: boolean;
  showPaneLabel: boolean;
  labelledByTab: boolean;
  onConsumeAutoFocus: () => void;
  onCreateTicket: (role: AgentRole, signal: AbortSignal) => Promise<TerminalTicketOutcome>;
  onRestart: (role: AgentRole) => void;
  onFocusEscape: () => void;
}

// TerminalPane attaches one interactive xterm.js session with FitAddon, bottom
// tailing, scrollback detection, and a "Jump to live output" overlay pill.
export function TerminalPane({
  role,
  roleState,
  changes,
  autoFocus,
  restartSeq,
  disabled,
  restarting,
  showPaneLabel,
  labelledByTab,
  onConsumeAutoFocus,
  onCreateTicket,
  onRestart,
  onFocusEscape,
}: TerminalPaneProps) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<Terminal | null>(null);
  const followLiveRef = useRef(true);
  const autoFocusRef = useRef(autoFocus);
  const onConsumeAutoFocusRef = useRef(onConsumeAutoFocus);
  const onCreateTicketRef = useRef(onCreateTicket);
  const onFocusEscapeRef = useRef(onFocusEscape);
  autoFocusRef.current = autoFocus;
  onConsumeAutoFocusRef.current = onConsumeAutoFocus;
  onCreateTicketRef.current = onCreateTicket;
  onFocusEscapeRef.current = onFocusEscape;

  const [status, setStatus] = useState<ConnectionStatus>("connecting");
  const [connectError, setConnectError] = useState<string | null>(null);
  const [closedDetails, setClosedDetails] = useState<ClosedDetails | null>(null);
  const [scrolledUp, setScrolledUp] = useState(false);
  const [reconnectNonce, setReconnectNonce] = useState(0);

  const hasTerminal = roleState?.has_terminal ?? false;
  const isManaged = roleState?.terminal_managed ?? false;
  const isReadOnly = hasTerminal && !isManaged;
  const needsInput = hasTerminal && isManaged && roleState?.state === "needs_you";
  const chip = describeRoleChip(roleState, role, changes);

  useEffect(() => {
    if (!hasTerminal) {
      if (autoFocusRef.current) {
        onConsumeAutoFocusRef.current();
      }
      return;
    }
    const host = hostRef.current;
    if (host === null) {
      return;
    }

    setStatus("connecting");
    setConnectError(null);
    setClosedDetails(null);
    setScrolledUp(false);
    followLiveRef.current = true;

    const abortController = new AbortController();
    let disposed = false;
    let applyingServerResize = false;
    let socket: WebSocket | null = null;
    let term: Terminal | null = null;
    let fitAddon: FitAddon | null = null;
    let resizeObserver: ResizeObserver | null = null;
    const encoder = new TextEncoder();

    const sendFrame = (frame: TerminalClientFrame) => {
      if (socket !== null && socket.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify(frame));
      }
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
        scrollback: 5000,
        fontSize: 13,
        lineHeight: 1.24,
        fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace",
        theme: currentTerminalTheme(),
      });
      termRef.current = term;
      fitAddon = new FitAddon();
      term.loadAddon(fitAddon);
      term.open(host);

      try {
        fitAddon.fit();
      } catch {
        // Headless test shims keep default cols/rows.
      }

      term.onScroll(() => {
        syncScrollPosition();
      });

      term.attachCustomKeyEventHandler((event) => {
        if (event.type === "keydown" && event.ctrlKey && event.shiftKey && event.key === "Escape") {
          event.preventDefault();
          event.stopPropagation();
          onFocusEscapeRef.current();
          return false;
        }
        return true;
      });

      if (!isReadOnly) {
        term.onData((data) => {
          const bytes = encoder.encode(data);
          if (bytes.byteLength > 0) {
            sendFrame({ client_frame: { kind: "input", data: bytesToBase64(bytes) } });
          }
        });

        term.onBinary((raw) => {
          const bytes = binaryStringToBytes(raw);
          if (bytes.byteLength > 0) {
            sendFrame({ client_frame: { kind: "input", data: bytesToBase64(bytes) } });
          }
        });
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
          if (!disposed && fitAddon !== null) {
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

      if (autoFocusRef.current) {
        onConsumeAutoFocusRef.current();
        const activeEl = document.activeElement;
        const userTypingOutside =
          activeEl instanceof HTMLElement &&
          activeEl.closest(".workspace-terminal") === null &&
          (activeEl instanceof HTMLInputElement ||
            activeEl instanceof HTMLTextAreaElement ||
            activeEl instanceof HTMLSelectElement ||
            activeEl.isContentEditable);
        if (!isReadOnly && !userTypingOutside) {
          term.focus();
        }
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
        if (fitAddon !== null) {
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
      if (
        socket !== null &&
        (socket.readyState === WebSocket.OPEN || socket.readyState === WebSocket.CONNECTING)
      ) {
        socket.close();
      }
      term?.dispose();
    };
  }, [role, hasTerminal, isReadOnly, reconnectNonce, restartSeq]);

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

  if (!hasTerminal) {
    const isUnknown = roleState?.state === "unknown";
    const canStart =
      roleState === undefined ||
      roleState.state === "not_started" ||
      roleState.state === "ended" ||
      roleState.state === "error";
    const shouldOfferManualStart =
      canStart &&
      (role === "guide" ||
        roleState?.state === "error" ||
        roleState?.assignment === "unread" ||
        roleState?.assignment === "nothing_owed");
    return (
      <div
        {...panelSemantics}
        className="highbay-terminal-empty"
        data-role={role}
        data-status="unavailable"
      >
        {showPaneLabel ? (
          <div className="highbay-terminal-pane-title">
            <span className={"highbay-role-dot highbay-role-dot-" + chip.tone} aria-hidden="true" />
            <strong>{ROLE_TITLES[role]}</strong>
          </div>
        ) : null}
        <p className="highbay-muted">
          {isUnknown
            ? `Status is currently unavailable for ${ROLE_TITLES[role]}.`
            : !canStart
            ? `${ROLE_TITLES[role]} is connected from your editor session.`
            : role === "guide"
            ? "Send a message in the Architect chat to start planning, or open an interactive session below."
            : shouldOfferManualStart
            ? `${ROLE_TITLES[role]} stopped before finishing its current assignment.`
            : `${ROLE_TITLES[role]} starts automatically when a build needs it.`}
        </p>
        {shouldOfferManualStart ? (
          <Button
            variant="secondary"
            disabled={disabled || restarting}
            onClick={() => onRestart(role)}
          >
            {restarting ? "Starting…" : "Start " + ROLE_TITLES[role]}
          </Button>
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
        : "Terminal stream disconnected."
      : null;

  return (
    <div
      {...panelSemantics}
      className="highbay-terminal-pane"
      data-role={role}
      data-status={status}
    >
      {showPaneLabel ? (
        <div className="highbay-terminal-pane-label">
          <span className="highbay-terminal-pane-title">
            <span className={"highbay-role-dot highbay-role-dot-" + chip.tone} aria-hidden="true" />
            <strong>{ROLE_TITLES[role]}</strong>
            {chip.isActive || chip.needsAttention ? (
              <span className="highbay-terminal-pane-status">{chip.statusLabel}</span>
            ) : null}
          </span>
          {status === "connecting" ? (
            <span className="highbay-muted">Connecting…</span>
          ) : null}
        </div>
      ) : null}

      {needsInput ? (
        <div
          id={"highbay-terminal-needs-input-" + role}
          className="highbay-terminal-notice highbay-terminal-notice-attention"
          role="status"
        >
          <span className="highbay-role-dot highbay-role-dot-attention" aria-hidden="true" />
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
            <strong>View only</strong> — running in your editor terminal; reply in that window.
          </span>
        </div>
      ) : null}

      {disconnectedMessage !== null ? (
        <div
          className={
            "highbay-terminal-notice " +
            (connectError !== null
              ? "highbay-terminal-notice-error"
              : "highbay-terminal-notice-warning")
          }
          role={connectError !== null ? "alert" : "status"}
        >
          <span>{disconnectedMessage}</span>
          <Button
            id={"highbay-terminal-reconnect-" + role}
            variant="secondary"
            disabled={disabled || restarting}
            onClick={() => setReconnectNonce((n) => n + 1)}
          >
            Reconnect
          </Button>
        </div>
      ) : null}

      <div className="highbay-terminal-viewport-wrap">
        <div
          ref={hostRef}
          id={"highbay-terminal-host-" + role}
          className="highbay-terminal-host"
        />
        {scrolledUp ? (
          <Button
            variant="secondary"
            className="highbay-terminal-jump-btn"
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
    </div>
  );
}
