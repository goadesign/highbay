// shell-menu.tsx renders the views page's own controls at the end of the
// Studio bar: the "⋯" menu, and the two dialogs it opens. "Choose agent /
// model" lists the installed coding agents for the Architect, the Builder
// and the Tester, starts or restarts each with the user's choice, and
// starts the idle workers; "Support info" shows the workspace's status and
// recent operations to copy into a report. Internal Chorus and hc
// identifiers stay out of both.

import React, { useEffect, useRef, useState } from "react";
import type { WorkerChoices, WorkerRole } from "../agent-choices";
import type { ChangeList, InstalledAgentOption, RoleAgentChoice, TeamSnapshot, TraceSpan } from "../types";
import { RoleChoiceFields } from "./agent-picker";
import { ModalDialog } from "./modal-dialog";
import { ROLE_ORDER, ROLE_TITLES, type StudioRole, describeRoleChip } from "./role-labels";
import { Alert, Badge, Button } from "./shadcn";

// ShellMenuProps supplies the project's state for the support summary, the
// state of the two dialogs, and the page's handlers of their actions.
export interface ShellMenuProps {
  projectName: string;
  serverVersion: string;
  changeList: ChangeList | null;
  teamSnapshot: TeamSnapshot | null;
  disabled: boolean;
  // Agent & model dialog state.
  agentSettingsOpen: boolean;
  agentOptions: readonly InstalledAgentOption[] | null;
  agentOptionsLoading: boolean;
  agentOptionsAttempted: boolean;
  agentOptionsError: string | null;
  guideChoice: RoleAgentChoice | undefined;
  workerChoices: WorkerChoices;
  restartingRole: StudioRole | null;
  startingWorkers: boolean;
  dismissingNotice: boolean;
  teamActionError: string | null;
  // Support info dialog state.
  supportOpen: boolean;
  traces: readonly TraceSpan[];
  tracesLoading: boolean;
  tracesError: string | null;
  // Actions.
  onOpenAgentSettings: () => void;
  onCloseAgentSettings: () => void;
  onLoadAgentOptions: () => void;
  onRefreshAgentOptions: () => void;
  onDismissSingleFamilyNotice: () => void;
  onGuideChoiceChange: (choice: RoleAgentChoice) => void;
  onWorkerChoiceChange: (role: WorkerRole, choice: RoleAgentChoice) => void;
  onRestartRoleWithChoice: (role: StudioRole, choice: RoleAgentChoice | undefined) => void;
  onStartConfiguredWorkers: () => void;
  onOpenSupportInfo: () => void;
  onCloseSupportInfo: () => void;
  onRefreshTraces: () => void;
}

// ShellMenu renders the "⋯" menu and its two dialogs. The menu closes when
// the user clicks outside it or presses Escape; the agent dialog reads the
// installed agents the first time it opens.
export function ShellMenu(props: ShellMenuProps) {
  const {
    projectName,
    serverVersion,
    changeList,
    teamSnapshot,
    disabled,
    agentSettingsOpen,
    agentOptions,
    agentOptionsLoading,
    agentOptionsAttempted,
    agentOptionsError,
    guideChoice,
    workerChoices,
    restartingRole,
    startingWorkers,
    dismissingNotice,
    teamActionError,
    supportOpen,
    traces,
    tracesLoading,
    tracesError,
    onOpenAgentSettings,
    onCloseAgentSettings,
    onLoadAgentOptions,
    onRefreshAgentOptions,
    onDismissSingleFamilyNotice,
    onGuideChoiceChange,
    onWorkerChoiceChange,
    onRestartRoleWithChoice,
    onStartConfiguredWorkers,
    onOpenSupportInfo,
    onCloseSupportInfo,
    onRefreshTraces,
  } = props;

  const moreMenuRef = useRef<HTMLDetailsElement | null>(null);
  const [copiedSupport, setCopiedSupport] = useState(false);

  useEffect(() => {
    if (
      agentSettingsOpen &&
      agentOptions === null &&
      !agentOptionsLoading &&
      !agentOptionsAttempted
    ) {
      onLoadAgentOptions();
    }
  }, [
    agentSettingsOpen,
    agentOptions,
    agentOptionsLoading,
    agentOptionsAttempted,
    onLoadAgentOptions,
  ]);

  useEffect(() => {
    const handleOutsideClick = (event: MouseEvent) => {
      const details = moreMenuRef.current;
      if (details !== null && details.open && event.target instanceof Node && !details.contains(event.target)) {
        details.open = false;
      }
    };
    const handleKeyDown = (event: KeyboardEvent) => {
      const details = moreMenuRef.current;
      if (event.key === "Escape" && details !== null && details.open) {
        details.open = false;
      }
    };
    document.addEventListener("mousedown", handleOutsideClick);
    document.addEventListener("keydown", handleKeyDown);
    return () => {
      document.removeEventListener("mousedown", handleOutsideClick);
      document.removeEventListener("keydown", handleKeyDown);
    };
  }, []);

  const changes = changeList?.changes ?? [];
  const rolesByKey = new Map((teamSnapshot?.roles ?? []).map((r) => [r.role, r]));
  const roleChips = ROLE_ORDER.map((role) => describeRoleChip(rolesByKey.get(role), role, changes));
  const buildPaused = changeList?.build_paused ?? false;
  const showSingleFamilyNotice =
    agentOptions !== null &&
    new Set(agentOptions.map((o) => o.client)).size === 1 &&
    teamSnapshot !== null &&
    !teamSnapshot.dismissed_notices.includes("single_agent_family");

  const buildSupportSummary = (): string => {
    const lines = [
      `Highbay Studio (${projectName || "project"})`,
      `Version: ${serverVersion || "unknown"}`,
      `Changes: ${changes.length}`,
      `Build queue: ${changeList?.build_queue.length ?? 0}${buildPaused ? " (paused)" : ""}`,
      `Target branch: ${changeList?.target_branch ?? "none"}`,
    ];
    for (const chip of roleChips) {
      lines.push(`${chip.title}: ${chip.detail ?? chip.statusLabel}`);
    }
    if (traces.length > 0) {
      lines.push("Recent operations:");
      for (const span of traces.slice(0, 10)) {
        lines.push(`- [${span.status}] ${span.name} (${span.duration_ms}ms) ${span.summary}`);
      }
    }
    return lines.join("\n");
  };

  const handleCopySupport = async () => {
    const summary = buildSupportSummary();
    try {
      if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
        await navigator.clipboard.writeText(summary);
        setCopiedSupport(true);
        window.setTimeout(() => setCopiedSupport(false), 2500);
      }
    } catch {
      // Support dialog still displays the full text for manual copy.
    }
  };

  return (
    <>
      <details ref={moreMenuRef} className="highbay-more-menu" id="highbay-more-menu">
        <summary
          id="highbay-more-menu-button"
          className="shadcn-btn highbay-btn shadcn-btn-ghost highbay-more-trigger"
          aria-label="More workspace options"
        >
          ⋯
        </summary>
        <div className="highbay-more-popover" role="group" aria-label="Workspace options">
          <button
            id="highbay-open-agent-settings"
            type="button"
            className="highbay-menu-item"
            onClick={() => {
              if (moreMenuRef.current !== null) {
                moreMenuRef.current.open = false;
              }
              document.getElementById("highbay-more-menu-button")?.focus();
              onOpenAgentSettings();
            }}
          >
            Choose agent / model…
          </button>
          <button
            id="highbay-open-support-info"
            type="button"
            className="highbay-menu-item"
            onClick={() => {
              if (moreMenuRef.current !== null) {
                moreMenuRef.current.open = false;
              }
              document.getElementById("highbay-more-menu-button")?.focus();
              onOpenSupportInfo();
            }}
          >
            Support info…
          </button>
        </div>
      </details>

      <ModalDialog
        id="highbay-agent-settings-dialog"
        open={agentSettingsOpen}
        title="Choose agent & model"
        description="Select which installed coding agent and model power your Architect, Builder, and Tester."
        onClose={onCloseAgentSettings}
        footer={
          <div className="highbay-toolbar-actions">
            <Button
              id="highbay-agent-settings-refresh"
              variant="ghost"
              disabled={disabled || agentOptionsLoading}
              onClick={onRefreshAgentOptions}
            >
              {agentOptionsLoading ? "Refreshing…" : "Refresh installed"}
            </Button>
            <Button
              id="highbay-agent-settings-start-workers"
              variant="secondary"
              disabled={disabled || startingWorkers || agentOptions === null || agentOptions.length === 0}
              onClick={onStartConfiguredWorkers}
            >
              {startingWorkers ? "Applying…" : "Save & start idle workers"}
            </Button>
            <Button variant="secondary" onClick={onCloseAgentSettings}>
              Done
            </Button>
          </div>
        }
      >
        {teamActionError !== null ? (
          <Alert variant="destructive" role="alert">
            {teamActionError}
          </Alert>
        ) : null}
        {agentOptionsError !== null ? (
          <Alert variant="destructive" role="alert">
            Could not read installed agents: {agentOptionsError}
          </Alert>
        ) : null}
        {showSingleFamilyNotice ? (
          <Alert id="highbay-single-family-notice" variant="default" role="status">
            <div className="highbay-banner-row">
              <span>
                Only one coding agent family is installed. Installing a second family (for example
                Codex alongside Claude Code) lets your Tester verify your Builder independently.
              </span>
              <Button
                id="highbay-dismiss-single-family"
                variant="ghost"
                disabled={disabled || dismissingNotice}
                onClick={onDismissSingleFamilyNotice}
              >
                {dismissingNotice ? "Dismissing…" : "Dismiss"}
              </Button>
            </div>
          </Alert>
        ) : null}
        {agentOptions === null && agentOptionsLoading ? (
          <p className="highbay-muted">Finding installed coding agents…</p>
        ) : agentOptions !== null && agentOptions.length === 0 ? (
          <p className="highbay-muted">
            No supported coding agent was found on PATH. Install Claude Code, Codex, Gemini CLI, Cursor,
            or Antigravity, then refresh.
          </p>
        ) : agentOptions !== null ? (
          <div className="highbay-stack">
            {ROLE_ORDER.map((role) => {
              const roleState = rolesByKey.get(role);
              const choice =
                role === "guide"
                  ? guideChoice ?? roleState?.choice
                  : workerChoices[role] ?? roleState?.choice;
              const isUnknown = roleState?.state === "unknown";
              const isError = roleState?.state === "error";
              const isRunning =
                roleState !== undefined &&
                roleState.state !== "not_started" &&
                roleState.state !== "ended" &&
                roleState.state !== "error" &&
                roleState.state !== "unknown";
              const statusBadge = isUnknown ? (
                <Badge variant="outline">Status unavailable</Badge>
              ) : isError ? (
                <Badge variant="destructive">Stopped with error</Badge>
              ) : isRunning ? (
                <Badge variant="success">Running</Badge>
              ) : (
                <Badge variant="outline">Not running</Badge>
              );
              return (
                <div key={role} className="highbay-agent-setting-card">
                  <div className="highbay-field-row">
                    <strong>{ROLE_TITLES[role]}</strong>
                    {statusBadge}
                    <Button
                      id={"highbay-settings-restart-" + role}
                      variant="ghost"
                      disabled={disabled || restartingRole !== null}
                      onClick={() => onRestartRoleWithChoice(role, choice)}
                    >
                      {restartingRole === role
                        ? "Restarting…"
                        : isRunning
                        ? "Restart with selection"
                        : "Start " + ROLE_TITLES[role]}
                    </Button>
                  </div>
                  <RoleChoiceFields
                    idPrefix={"highbay-modal-" + role}
                    role={role}
                    legend={ROLE_TITLES[role]}
                    options={agentOptions}
                    choice={choice}
                    disabled={disabled || restartingRole !== null}
                    compact={true}
                    onChange={(next) => {
                      if (role === "guide") {
                        onGuideChoiceChange(next);
                      } else {
                        onWorkerChoiceChange(role, next);
                      }
                    }}
                  />
                </div>
              );
            })}
          </div>
        ) : null}
      </ModalDialog>

      <ModalDialog
        id="highbay-support-dialog"
        open={supportOpen}
        title="Support info"
        description="Copy workspace status and recent operations when reporting an issue."
        onClose={onCloseSupportInfo}
        footer={
          <div className="highbay-toolbar-actions">
            <Button
              id="highbay-support-refresh"
              variant="ghost"
              disabled={tracesLoading}
              onClick={onRefreshTraces}
            >
              {tracesLoading ? "Refreshing…" : "Refresh operations"}
            </Button>
            <Button
              id="highbay-copy-support-info"
              variant="secondary"
              onClick={() => void handleCopySupport()}
            >
              {copiedSupport ? "Copied!" : "Copy support info"}
            </Button>
            <Button variant="ghost" onClick={onCloseSupportInfo}>
              Close
            </Button>
          </div>
        }
      >
        {tracesError !== null ? (
          <Alert variant="destructive" role="alert">
            {tracesError}
          </Alert>
        ) : null}
        <pre className="highbay-support-pre" tabIndex={0}>
          {buildSupportSummary()}
        </pre>
      </ModalDialog>
    </>
  );
}
