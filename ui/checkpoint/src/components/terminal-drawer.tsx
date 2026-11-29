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
  ChangeListItem,
  TeamRoleState,
  TeamSnapshot,
  TerminalClientFrame,
  WEBSOCKET_ROUTES,
} from "../types";
import {
  ROLE_ORDER,
  ROLE_TITLES,
  StudioRole,
  describeRoleChip,
  isStudioRoleRelevant,
} from "./role-labels";
import { Alert, Button } from "./shadcn";

// TerminalTicketOutcome returns a single-use WebSocket ticket or refusal message.
export type TerminalTicketOutcome =
  | { ok: true; ticket: string }
  | { ok: false; message: string };

// TerminalDrawerSize controls preset docked height inside the stage column.
export type TerminalDrawerSize = "default" | "expanded";

// TerminalDrawerProps supplies team state, active role selection, and view sizing.
export interface TerminalDrawerProps {
  open: boolean;
  activeRole: StudioRole;
  autoFocus: boolean;
  size: TerminalDrawerSize;
  customHeight: number | null;
  hasOpenBuild: boolean;
  teamSnapshot: TeamSnapshot | null;
  changes: readonly ChangeListItem[];
  disabled: boolean;
  restartingRole: StudioRole | null;
  restartSeqByRole: Readonly<Record<StudioRole, number>>;
  actionError: string | null;
  onSelectRole: (role: StudioRole) => void;
  onConsumeAutoFocus: () => void;
  onCreateTicket: (role: StudioRole, signal: AbortSignal) => Promise<TerminalTicketOutcome>;
  onChangeSize: (next: TerminalDrawerSize) => void;
  onChangeCustomHeight: (next: number | null) => void;
  onRestart: (role: StudioRole) => void;
  onClose: () => void;
}

type ConnectionStatus = "connecting" | "connected" | "closed" | "error";

interface ClosedDetails {
  reason: string;
  exitCode?: number;
}

interface DragOrigin {
  startY: number;
  startHeight: number;
}

const MIN_TERMINAL_HEIGHT_PX = 160;
const RESIZE_KEY_STEP_PX = 32;

function clampCols(cols: number): number {
  return Math.max(20, Math.min(500, Math.trunc(cols)));
}

function clampRows(rows: number): number {
  return Math.max(5, Math.min(250, Math.trunc(rows)));
}

function readViewportHeight(): number {
  if (typeof window === "undefined" || !Number.isFinite(window.innerHeight) || window.innerHeight <= 0) {
    return 820;
  }
  return window.innerHeight;
}

function readBelowSplitWidth(): boolean {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
    return false;
  }
  return window.matchMedia("(max-width: 1279px)").matches;
}

function maxTerminalHeightPx(viewportHeight: number): number {
  return Math.max(260, Math.min(720, Math.round(viewportHeight * 0.72), viewportHeight - 180));
}

function clampTerminalHeightPx(height: number, viewportHeight: number): number {
  return Math.max(
    MIN_TERMINAL_HEIGHT_PX,
    Math.min(maxTerminalHeightPx(viewportHeight), Math.round(height))
  );
}

function defaultPresetHeightPx(size: TerminalDrawerSize, viewportHeight: number): number {
  return size === "expanded"
    ? Math.max(360, Math.min(520, Math.round(viewportHeight * 0.56)))
    : Math.max(220, Math.min(310, Math.round(viewportHeight * 0.34)));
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

function describeChoiceBadge(roleState: TeamRoleState | undefined): string | null {
  const choice = roleState?.choice;
  if (choice === undefined) {
    return null;
  }
  if (choice.model !== undefined && choice.model.trim() !== "") {
    return choice.model.trim();
  }
  if (choice.client.trim() !== "") {
    return choice.client.trim();
  }
  return null;
}

interface TerminalPaneProps {
  role: StudioRole;
  roleState: TeamRoleState | undefined;
  changes: readonly ChangeListItem[];
  autoFocus: boolean;
  restartSeq: number;
  disabled: boolean;
  restarting: boolean;
  showPaneLabel: boolean;
  labelledByTab: boolean;
  onConsumeAutoFocus: () => void;
  onCreateTicket: (role: StudioRole, signal: AbortSignal) => Promise<TerminalTicketOutcome>;
  onRestart: (role: StudioRole) => void;
  onFocusEscape: () => void;
}

// TerminalPane attaches one interactive xterm.js session with FitAddon, bottom
// tailing, scrollback detection, and a "Jump to live output" overlay pill.
function TerminalPane({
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
          activeEl.closest("#highbay-terminal-drawer") === null &&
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

// TerminalDrawer renders the docked multi-agent terminal bar, drag sash, and panes.
export function TerminalDrawer(props: TerminalDrawerProps) {
  const {
    open,
    activeRole,
    autoFocus,
    size,
    customHeight,
    hasOpenBuild,
    teamSnapshot,
    changes,
    disabled,
    restartingRole,
    restartSeqByRole,
    actionError,
    onSelectRole,
    onConsumeAutoFocus,
    onCreateTicket,
    onChangeSize,
    onChangeCustomHeight,
    onRestart,
    onClose,
  } = props;

  const drawerRef = useRef<HTMLDivElement | null>(null);
  const closeBtnRef = useRef<HTMLButtonElement | null>(null);
  const onChangeCustomHeightRef = useRef(onChangeCustomHeight);
  onChangeCustomHeightRef.current = onChangeCustomHeight;

  const [splitView, setSplitView] = useState(false);
  const [dragOrigin, setDragOrigin] = useState<DragOrigin | null>(null);
  const [viewportHeight, setViewportHeight] = useState<number>(() => readViewportHeight());
  const [belowSplitWidth, setBelowSplitWidth] = useState<boolean>(() => readBelowSplitWidth());

  useEffect(() => {
    if (typeof window === "undefined") {
      return;
    }
    const handleWindowResize = () => {
      setViewportHeight(readViewportHeight());
      setBelowSplitWidth(readBelowSplitWidth());
    };
    window.addEventListener("resize", handleWindowResize);
    let mql: MediaQueryList | null = null;
    const handleMediaChange = (event: MediaQueryListEvent) => {
      setBelowSplitWidth(event.matches);
    };
    if (typeof window.matchMedia === "function") {
      mql = window.matchMedia("(max-width: 1279px)");
      mql.addEventListener("change", handleMediaChange);
    }
    return () => {
      window.removeEventListener("resize", handleWindowResize);
      mql?.removeEventListener("change", handleMediaChange);
    };
  }, []);

  useEffect(() => {
    if (dragOrigin === null) {
      return;
    }
    const handleMove = (event: PointerEvent) => {
      const nextHeight = clampTerminalHeightPx(
        dragOrigin.startHeight + (dragOrigin.startY - event.clientY),
        readViewportHeight()
      );
      onChangeCustomHeightRef.current(nextHeight);
    };
    const handleEnd = () => {
      setDragOrigin(null);
    };
    window.addEventListener("pointermove", handleMove);
    window.addEventListener("pointerup", handleEnd);
    window.addEventListener("pointercancel", handleEnd);
    return () => {
      window.removeEventListener("pointermove", handleMove);
      window.removeEventListener("pointerup", handleEnd);
      window.removeEventListener("pointercancel", handleEnd);
    };
  }, [dragOrigin]);

  if (!open) {
    return null;
  }

  const rolesByKey = new Map((teamSnapshot?.roles ?? []).map((r) => [r.role, r]));
  const visibleRoles = ROLE_ORDER.filter((role) =>
    isStudioRoleRelevant(describeRoleChip(rolesByKey.get(role), role, changes), hasOpenBuild)
  );
  const terminalRoles = visibleRoles.filter((r) => rolesByKey.get(r)?.has_terminal);
  const canSplit = !belowSplitWidth && terminalRoles.length >= 2;
  const secondaryRole: StudioRole | null =
    splitView && canSplit
      ? terminalRoles.find((r) => {
          if (r === activeRole) {
            return false;
          }
          const st = rolesByKey.get(r)?.state;
          return st === "working" || st === "starting" || st === "needs_you";
        }) ??
        terminalRoles.find((r) => r !== activeRole) ??
        null
      : null;

  const activeState = rolesByKey.get(activeRole);
  const maxHeight = maxTerminalHeightPx(viewportHeight);
  const expandedPreset = Math.min(maxHeight, defaultPresetHeightPx("expanded", viewportHeight));
  const defaultPreset = Math.min(maxHeight, defaultPresetHeightPx("default", viewportHeight));
  const effectiveHeight =
    customHeight !== null
      ? clampTerminalHeightPx(customHeight, viewportHeight)
      : size === "expanded"
      ? expandedPreset
      : defaultPreset;
  const isExpanded = effectiveHeight >= expandedPreset;

  const togglePresetSize = () => {
    onChangeCustomHeight(null);
    onChangeSize(isExpanded ? "default" : "expanded");
  };

  return (
    <div
      ref={drawerRef}
      id="highbay-terminal-drawer"
      className={
        "highbay-terminal-drawer" + (dragOrigin !== null ? " highbay-terminal-drawer-dragging" : "")
      }
      role="region"
      tabIndex={-1}
      aria-label="Live agent terminal"
      aria-describedby="highbay-terminal-escape-hint"
      data-role={activeRole}
      data-size={customHeight !== null ? "custom" : size}
      style={customHeight !== null ? { blockSize: `${effectiveHeight}px` } : undefined}
      onKeyDown={(event) => {
        if (
          event.key === "Escape" &&
          !event.defaultPrevented &&
          !(event.target instanceof HTMLElement && event.target.closest(".highbay-terminal-host") !== null)
        ) {
          event.preventDefault();
          onClose();
        }
      }}
    >
      <div
        id="highbay-terminal-resize"
        className="highbay-terminal-resize highbay-hide-narrow"
        role="separator"
        aria-controls="highbay-terminal-drawer"
        aria-orientation="horizontal"
        aria-label="Resize terminal height"
        aria-valuemin={MIN_TERMINAL_HEIGHT_PX}
        aria-valuemax={maxHeight}
        aria-valuenow={effectiveHeight}
        tabIndex={0}
        onPointerDown={(event) => {
          if (event.button !== 0) {
            return;
          }
          event.preventDefault();
          const measured = drawerRef.current?.getBoundingClientRect().height ?? effectiveHeight;
          setDragOrigin({
            startY: event.clientY,
            startHeight: measured > 0 ? measured : effectiveHeight,
          });
        }}
        onDoubleClick={() => {
          togglePresetSize();
        }}
        onKeyDown={(event) => {
          if (event.key === "ArrowUp") {
            event.preventDefault();
            onChangeCustomHeight(clampTerminalHeightPx(effectiveHeight + RESIZE_KEY_STEP_PX, viewportHeight));
          } else if (event.key === "ArrowDown") {
            event.preventDefault();
            onChangeCustomHeight(clampTerminalHeightPx(effectiveHeight - RESIZE_KEY_STEP_PX, viewportHeight));
          } else if (event.key === "Home") {
            event.preventDefault();
            onChangeCustomHeight(maxHeight);
          } else if (event.key === "End") {
            event.preventDefault();
            onChangeCustomHeight(MIN_TERMINAL_HEIGHT_PX);
          }
        }}
      />

      <div className="highbay-terminal-toolbar">
        <div
          className="highbay-terminal-tabs"
          role="tablist"
          aria-label="Agent terminals"
          onKeyDown={(event) => {
            const idx = visibleRoles.indexOf(activeRole);
            if (idx < 0 || visibleRoles.length <= 1) {
              return;
            }
            let nextIdx = -1;
            if (event.key === "ArrowRight") {
              nextIdx = (idx + 1) % visibleRoles.length;
            } else if (event.key === "ArrowLeft") {
              nextIdx = (idx - 1 + visibleRoles.length) % visibleRoles.length;
            } else if (event.key === "Home") {
              nextIdx = 0;
            } else if (event.key === "End") {
              nextIdx = visibleRoles.length - 1;
            }
            if (nextIdx < 0) {
              return;
            }
            event.preventDefault();
            const next = visibleRoles[nextIdx];
            onSelectRole(next);
            document.getElementById("highbay-terminal-tab-" + next)?.focus();
          }}
        >
          {visibleRoles.map((role) => {
            const roleState = rolesByKey.get(role);
            const chip = describeRoleChip(roleState, role, changes);
            const selected = activeRole === role;
            const splitPaired = secondaryRole === role;
            const choiceBadge = selected ? describeChoiceBadge(roleState) : null;
            return (
              <button
                key={role}
                id={"highbay-terminal-tab-" + role}
                type="button"
                role="tab"
                className="highbay-terminal-tab"
                aria-selected={selected}
                aria-controls={selected ? "highbay-terminal-panel-" + role : undefined}
                data-split-visible={splitPaired ? "true" : undefined}
                tabIndex={selected ? 0 : -1}
                onClick={() => onSelectRole(role)}
              >
                <span className={"highbay-role-dot highbay-role-dot-" + chip.tone} aria-hidden="true" />
                <span>{chip.title}</span>
                {chip.isActive || chip.needsAttention ? (
                  <span
                    className={
                      "highbay-terminal-tab-step" +
                      (chip.needsAttention ? " highbay-terminal-tab-step-attention" : "")
                    }
                  >
                    {chip.statusLabel}
                  </span>
                ) : choiceBadge !== null ? (
                  <span className="highbay-terminal-tab-meta">{choiceBadge}</span>
                ) : null}
              </button>
            );
          })}
        </div>

        <div className="highbay-terminal-actions">
          {canSplit ? (
            <Button
              id="highbay-terminal-split"
              variant="ghost"
              className="highbay-hide-below-split"
              aria-pressed={splitView}
              onClick={() => setSplitView((prev) => !prev)}
            >
              {splitView ? "Single" : "Split"}
            </Button>
          ) : null}

          <Button
            id="highbay-terminal-expand"
            variant="ghost"
            className="highbay-hide-narrow"
            aria-pressed={isExpanded}
            onClick={togglePresetSize}
          >
            {isExpanded ? "Compact" : "Expand"}
          </Button>

          <Button
            ref={closeBtnRef}
            id="highbay-terminal-close"
            variant="ghost"
            onClick={onClose}
          >
            Close
          </Button>
        </div>
      </div>

      <span id="highbay-terminal-escape-hint" className="highbay-visually-hidden">
        Type directly in the terminal. Press Ctrl+Shift+Escape to leave terminal keyboard capture.
      </span>

      {actionError !== null ? (
        <Alert id="highbay-terminal-action-error" variant="destructive" role="alert">
          {actionError}
        </Alert>
      ) : null}

      <div
        className={
          "highbay-terminal-panes" + (secondaryRole !== null ? " highbay-terminal-panes-split" : "")
        }
      >
        <TerminalPane
          key={activeRole}
          role={activeRole}
          roleState={activeState}
          changes={changes}
          autoFocus={autoFocus}
          restartSeq={restartSeqByRole[activeRole]}
          disabled={disabled}
          restarting={restartingRole === activeRole}
          showPaneLabel={secondaryRole !== null}
          labelledByTab={true}
          onConsumeAutoFocus={onConsumeAutoFocus}
          onCreateTicket={onCreateTicket}
          onRestart={onRestart}
          onFocusEscape={() => closeBtnRef.current?.focus()}
        />
        {secondaryRole !== null ? (
          <TerminalPane
            key={secondaryRole}
            role={secondaryRole}
            roleState={rolesByKey.get(secondaryRole)}
            changes={changes}
            autoFocus={false}
            restartSeq={restartSeqByRole[secondaryRole]}
            disabled={disabled}
            restarting={restartingRole === secondaryRole}
            showPaneLabel={true}
            labelledByTab={false}
            onConsumeAutoFocus={onConsumeAutoFocus}
            onCreateTicket={onCreateTicket}
            onRestart={onRestart}
            onFocusEscape={() => closeBtnRef.current?.focus()}
          />
        ) : null}
      </div>
    </div>
  );
}
