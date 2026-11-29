// workspace-frame.tsx renders Highbay Studio's single-row 48px navigation bar,
// narrow-viewport surface switcher, and modal dialogs for Agent & Model
// selection and Support info—keeping internal Chorus/hc identifiers out of the
// workspace chrome.

import React, { useEffect, useRef, useState } from "react";
import type { WorkerChoices, WorkerRole } from "../agent-choices";
import type {
  ChangeBuild,
  ChangeList,
  ChangeListItem,
  InstalledAgentOption,
  RoleAgentChoice,
  TeamSnapshot,
  TraceSpan,
} from "../types";
import { RoleChoiceFields } from "./agent-picker";
import { ModalDialog } from "./modal-dialog";
import {
  KANBAN_COLUMN_TITLES,
  ROLE_ORDER,
  ROLE_TITLES,
  StudioRole,
  changeShortTitle,
  classifyKanbanColumn,
  describeRoleChip,
  isStudioRoleRelevant,
} from "./role-labels";
import { Alert, Badge, Button } from "./shadcn";

// ActiveStudioView names which primary workspace view is open in the left column.
export type ActiveStudioView = "board" | "change" | "new";

// MobileSurface names which single surface is visible below 1080px width.
export type MobileSurface = "workspace" | "architect" | "agents";

// WorkspaceHeaderProps supplies project state, navigation callbacks, team state,
// and modal state for Agent Settings and Support Info.
export interface WorkspaceHeaderProps {
  projectName: string;
  serverVersion: string;
  activeView: ActiveStudioView;
  activeChangeId: string | null;
  mobileSurface: MobileSurface;
  unreadChatCount: number;
  changeList: ChangeList | null;
  buildsByChangeId: ReadonlyMap<string, ChangeBuild>;
  teamSnapshot: TeamSnapshot | null;
  openTerminalRole: StudioRole | null;
  terminalOpen: boolean;
  pauseBusy: boolean;
  disabled: boolean;
  // Agent & model modal props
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
  // Support info modal props
  supportOpen: boolean;
  traces: readonly TraceSpan[];
  tracesLoading: boolean;
  tracesError: string | null;
  // Actions
  onOpenBoard: () => void;
  onOpenChange: (changeId: string) => void;
  onOpenNewChange: () => void;
  onSelectMobileSurface: (surface: MobileSurface) => void;
  onToggleRoleTerminal: (role: StudioRole, invoker: HTMLElement | null) => void;
  onToggleBuildPaused: () => void;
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

// selectVisibleTabChanges chooses up to 4 changes for quick top-bar switching,
// keeping any currently open change and active build visible first.
function selectVisibleTabChanges(
  changeList: ChangeList | null,
  activeChangeId: string | null,
): ChangeListItem[] {
  if (changeList === null || changeList.changes.length === 0) {
    return [];
  }
  const byId = new Map(changeList.changes.map((item) => [item.change_id, item]));
  const chosen: ChangeListItem[] = [];
  const pushId = (id: string | null | undefined) => {
    if (!id) {
      return;
    }
    const found = byId.get(id);
    if (found !== undefined && !chosen.some((c) => c.change_id === found.change_id)) {
      chosen.push(found);
    }
  };
  pushId(activeChangeId);
  pushId(changeList.open_build?.change_id);
  for (const queued of changeList.build_queue) {
    if (chosen.length >= 4) {
      break;
    }
    pushId(queued.change_id);
  }
  for (const item of changeList.changes) {
    if (chosen.length >= 4) {
      break;
    }
    pushId(item.change_id);
  }
  return chosen;
}

// WorkspaceHeader renders the streamlined single-row 48px Studio bar, mobile
// surface switcher, and secondary modals.
export function WorkspaceHeader(props: WorkspaceHeaderProps) {
  const {
    projectName,
    serverVersion,
    activeView,
    activeChangeId,
    mobileSurface,
    unreadChatCount,
    changeList,
    buildsByChangeId,
    teamSnapshot,
    openTerminalRole,
    terminalOpen,
    pauseBusy,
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
    onOpenBoard,
    onOpenChange,
    onOpenNewChange,
    onSelectMobileSurface,
    onToggleRoleTerminal,
    onToggleBuildPaused,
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
  const tabChanges = selectVisibleTabChanges(changeList, activeChangeId);
  const rolesByKey = new Map((teamSnapshot?.roles ?? []).map((r) => [r.role, r]));
  const roleChips = ROLE_ORDER.map((role) =>
    describeRoleChip(rolesByKey.get(role), role, changes)
  );
  const hasOpenBuild = changeList?.open_build !== undefined;
  const visibleRoleChips = roleChips.filter((chip) => isStudioRoleRelevant(chip, hasOpenBuild));
  const activeAgentsCount = roleChips.filter((c) => c.isActive || c.needsAttention).length;
  const anyAttention = roleChips.some((c) => c.needsAttention);
  const buildPaused = changeList?.build_paused ?? false;
  const showPauseControl =
    changeList !== null &&
    (changeList.build_queue.length > 0 || buildPaused || changeList.open_build !== undefined);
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
      <div className="highbay-studio-bar" id="highbay-studio-bar">
        <div className="highbay-studio-left">
          <h1 id="highbay-workspace-title" className="highbay-brand-title">
            <span className="highbay-brand-mark">Highbay</span>
            {projectName !== "" ? (
              <>
                <span className="highbay-brand-sep" aria-hidden="true">/</span>
                <span className="highbay-project-name">{projectName}</span>
              </>
            ) : null}
          </h1>

          <nav className="highbay-primary-nav" aria-label="Changes">
            {changes.length > 0 ? (
              <Button
                id="highbay-nav-changes"
                variant="ghost"
                className={
                  "highbay-nav-tab" + (activeView === "board" ? " highbay-nav-tab-active" : "")
                }
                aria-current={activeView === "board" ? "page" : undefined}
                disabled={disabled}
                onClick={onOpenBoard}
              >
                <span>Board</span>
                <span className="highbay-tab-count">{changes.length}</span>
              </Button>
            ) : null}

            {tabChanges.map((item) => {
              const col =
                changeList !== null
                  ? classifyKanbanColumn(item, changeList, buildsByChangeId)
                  : "planning";
              const isSelected = activeView === "change" && activeChangeId === item.change_id;
              const label = changeShortTitle(item.summary, item.change_id, 28);
              return (
                <Button
                  key={item.change_id}
                  id={"highbay-tab-change-" + item.change_id}
                  variant="ghost"
                  className={
                    "highbay-nav-tab highbay-change-tab" +
                    (isSelected ? " highbay-nav-tab-active" : "")
                  }
                  aria-current={isSelected ? "page" : undefined}
                  title={item.summary + " (" + KANBAN_COLUMN_TITLES[col] + ")"}
                  disabled={disabled}
                  onClick={() => onOpenChange(item.change_id)}
                >
                  <span
                    className={"highbay-status-dot highbay-dot-" + col}
                    aria-hidden="true"
                  />
                  <span className="highbay-tab-label">{label}</span>
                </Button>
              );
            })}

            <Button
              id="highbay-new-change"
              variant="ghost"
              className={
                "highbay-nav-tab highbay-new-tab" +
                (activeView === "new" ? " highbay-nav-tab-active" : "")
              }
              aria-current={activeView === "new" ? "page" : undefined}
              disabled={disabled}
              onClick={onOpenNewChange}
            >
              + New
            </Button>
          </nav>
        </div>

        <div className="highbay-studio-right">
          <div className="highbay-agent-strip" role="group" aria-label="Agents">
            {visibleRoleChips.map((chip) => {
              const selected = terminalOpen && openTerminalRole === chip.role;
              return (
                <Button
                  key={chip.role}
                  id={"highbay-header-role-" + chip.role}
                  variant="pill"
                  className={
                    "highbay-agent-chip highbay-agent-tone-" +
                    chip.tone +
                    (selected ? " highbay-agent-chip-open" : "")
                  }
                  aria-pressed={selected}
                  title={chip.title + ": " + (chip.detail ?? chip.statusLabel)}
                  disabled={disabled}
                  onClick={(event) => onToggleRoleTerminal(chip.role, event.currentTarget)}
                >
                  <span className={"highbay-role-dot highbay-role-dot-" + chip.tone} aria-hidden="true" />
                  <span className="highbay-agent-chip-name">{chip.title}</span>
                  {chip.isActive || chip.needsAttention ? (
                    <span className="highbay-agent-chip-step">{chip.statusLabel}</span>
                  ) : null}
                </Button>
              );
            })}
          </div>

          {showPauseControl ? (
            <Button
              id="highbay-toggle-pause"
              variant={buildPaused ? "secondary" : "ghost"}
              className={buildPaused ? "highbay-pause-btn-paused" : "highbay-pause-btn"}
              aria-pressed={buildPaused}
              disabled={disabled || pauseBusy}
              onClick={onToggleBuildPaused}
            >
              {pauseBusy ? "Saving…" : buildPaused ? "Resume builds" : "Pause"}
            </Button>
          ) : null}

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
        </div>
      </div>

      <div
        id="highbay-mobile-surface-tabs"
        className="highbay-mobile-surface-tabs"
        role="tablist"
        aria-label="Workspace surfaces"
        onKeyDown={(event) => {
          const order: MobileSurface[] = ["workspace", "architect", "agents"];
          const currentIdx = order.indexOf(mobileSurface);
          const delta =
            event.key === "ArrowRight" ? 1 : event.key === "ArrowLeft" ? -1 : 0;
          if (delta === 0 || currentIdx < 0) {
            return;
          }
          event.preventDefault();
          const next = order[(currentIdx + delta + order.length) % order.length];
          onSelectMobileSurface(next);
          const nextBtn = document.getElementById("highbay-mobile-tab-" + next);
          nextBtn?.focus();
        }}
      >
        <button
          id="highbay-mobile-tab-workspace"
          type="button"
          role="tab"
          className="highbay-surface-tab"
          aria-selected={mobileSurface === "workspace"}
          tabIndex={mobileSurface === "workspace" ? 0 : -1}
          onClick={() => onSelectMobileSurface("workspace")}
        >
          {activeView === "board" ? "Board" : activeView === "new" ? "New change" : "Change"}
        </button>
        <button
          id="highbay-mobile-tab-architect"
          type="button"
          role="tab"
          className="highbay-surface-tab"
          aria-selected={mobileSurface === "architect"}
          tabIndex={mobileSurface === "architect" ? 0 : -1}
          onClick={() => onSelectMobileSurface("architect")}
        >
          <span>Architect</span>
          {unreadChatCount > 0 ? (
            <span className="highbay-tab-count">{unreadChatCount}</span>
          ) : null}
        </button>
        <button
          id="highbay-mobile-tab-agents"
          type="button"
          role="tab"
          className="highbay-surface-tab"
          aria-selected={mobileSurface === "agents"}
          tabIndex={mobileSurface === "agents" ? 0 : -1}
          onClick={() => onSelectMobileSurface("agents")}
        >
          {anyAttention ? (
            <span className="highbay-role-dot highbay-role-dot-attention" aria-hidden="true" />
          ) : null}
          <span>Agents</span>
          {activeAgentsCount > 0 ? (
            <span className="highbay-tab-count">{activeAgentsCount}</span>
          ) : null}
        </button>
      </div>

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
