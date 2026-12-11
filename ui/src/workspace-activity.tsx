// The shell chooses which observed work to show without changing the stage's layout.
import React, { useEffect, useState } from "react";
import type { MessageDeliveryTracker } from "./domain/conversation";
import type { WorkspaceAddress } from "./domain/journey";
import {
  canRestartErroredRole, canStartRoleSession, formatSenderName, isConfigurableAgentRole,
  type RoleAttentionMap,
} from "./domain/roles";
import type { TeamRoleState, WorkspaceOverview } from "./types";
import {
  ActivityPanel, resolveRoleLiveWork,
  type ActivityPanelAction, type ActivityPanelGroup, type ActivityPanelRole, type ActivityPanelRow,
} from "./ui";
import type { AgentsController } from "./workspace-agents-controller";
import { saveStoredValue, showsOpenBuild, storedValue } from "./workspace-route";

const expandedKey = "highbay.activity-panel";
const openedResultKey = "highbay.activity-panel.opened-result";
const phoneQuery = "(max-width: 600px)";

interface WorkspaceActivityProps {
  workspace: WorkspaceOverview;
  address: WorkspaceAddress;
  roleAttention: RoleAttentionMap;
  delivery?: MessageDeliveryTracker;
  changes: readonly { change_id: string; summary: string }[];
  changeWithPendingUpdate?: string;
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  agents: AgentsController;
  disabled: boolean;
  disconnected: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
}

interface ActivityEntry {
  scope: string;
  scopeTitle?: string;
  recency: number;
  row: ActivityPanelRow;
  role: ActivityPanelRole;
  agent?: true;
  firstRequest?: boolean;
}

// WorkspaceActivity stores the person's choice per project. A first request
// opens on desktop while the phone starts at the shelf.
export function WorkspaceActivity(props: WorkspaceActivityProps) {
  const [preference, setPreference] = useState(() => storedValue(expandedKey));
  const [phone, setPhone] = useState(() => typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia(phoneQuery).matches);
  const [openedResult, setOpenedResult] = useState(() => storedValue(openedResultKey));
  useEffect(() => {
    if (typeof window.matchMedia !== "function") return;
    const query = window.matchMedia(phoneQuery);
    function onWidth(event: MediaQueryListEvent) { setPhone(event.matches); }
    function onStorage(event: StorageEvent) {
      if (event.key === expandedKey || event.key === null) setPreference(storedValue(expandedKey));
      if (event.key === openedResultKey || event.key === null) setOpenedResult(storedValue(openedResultKey));
    }
    query.addEventListener("change", onWidth);
    window.addEventListener("storage", onStorage);
    return () => {
      query.removeEventListener("change", onWidth);
      window.removeEventListener("storage", onStorage);
    };
  }, []);

  const { address, workspace, onNavigate } = props;
  const openBuild = workspace.open_build;
  const progress = openBuild?.target_progress;
  const targetID = progress?.target.id;
  const visibleScope = address.kind === "verdict" ? "run:" + (address.evidenceRunID ?? address.runID)
    : showsOpenBuild(address, workspace.open_build) && targetID !== undefined ? "build:" + targetID
      : address.kind === "change" ? "change:" + address.id : "project";
  const resultOnScreen = address.kind === "verdict" ? address.evidenceRunID ?? address.runID : undefined;
  useEffect(() => {
    if (resultOnScreen !== undefined && resultOnScreen === progress?.verification?.latest_attempt.run_id &&
        progress.verification.latest_attempt.state === "passed" && openedResult !== resultOnScreen) {
      acknowledgeResult(resultOnScreen);
    }
  }, [openedResult, progress?.verification?.latest_attempt, resultOnScreen]);
  const entries = (props.disconnected ? [] : props.workspace.team.roles).flatMap((role) => {
    const entry = describeRoleWork(props, role);
    return entry === undefined ? [] : [entry];
  });
  if (!props.disconnected) {
    const baseline = workspace.adoption?.baseline;
    if (baseline?.state === "running") {
      const detail = "Checking the repository";
      entries.push({
        scope: "project", recency: 0,
        row: { title: "Highbay", detail, tone: "working", announcement: detail },
        role: { handle: "repository-check", title: "Highbay", summary: detail },
      });
    }
    if (openBuild !== undefined && progress !== undefined && !progress.paused && progress.setup.progress.state === "preparing") {
      const detail = "Preparing the build";
      entries.push({
        scope: "build:" + progress.target.id, scopeTitle: "Build", recency: Date.parse(openBuild.started_at) || 0,
        row: { title: "Highbay", detail, tone: "working", announcement: detail },
        role: { handle: "build-setup", title: "Highbay", summary: detail },
      });
    }
  }
  const check = progress?.verification?.latest_attempt;
  if (!props.disconnected && check !== undefined && check.target_id === targetID && !progress?.paused) {
    const review = workspace.waiting.some(({ request }) => request.type === "verdict" && request.value.run_id === check.run_id);
    const finished = check.state === "passed" && check.inputs_current && !review && check.run_id !== openedResult &&
      visibleScope !== "run:" + check.run_id;
    if (check.state === "running" || (finished && entries.length === 0)) {
      const detail = finished ? "Verification passed" : "Checking the build";
      const action = finished && openBuild !== undefined ? {
        id: "result", label: "Open", onClick: () => {
          acknowledgeResult(check.run_id);
          onNavigate({ kind: "verdict", id: openBuild.change_id, runID: check.run_id });
        },
      } : undefined;
      entries.push({
        scope: "run:" + check.run_id, scopeTitle: "Verification",
        recency: Date.parse(check.accepted_at) || 0,
        row: { title: "Highbay", detail, tone: finished ? "done" : "working", announcement: detail, action },
        role: { handle: "verification", title: "Highbay", summary: detail, actions: action === undefined ? [] : [action] },
      });
    }
  }
  const [first] = [...entries].sort((left, right) =>
    Number(right.scope === visibleScope) - Number(left.scope === visibleScope) || right.recency - left.recency);
  const workingAgents = entries.filter((entry) => entry.agent && entry.row.tone === "working").length;
  const row = first === undefined ? undefined : {
    ...first.row,
    title: first.scope !== visibleScope && address.kind !== "project" && first.scopeTitle !== undefined
      ? first.scopeTitle + " · " + first.row.title : first.row.title,
    detail: address.kind === "project" && workingAgents > 1 && first.agent && first.row.tone === "working"
      ? `${workingAgents} agents working` : first.row.detail,
  };
  const groups = new Map<string, ActivityPanelGroup>();
  for (const entry of entries) {
    const group = groups.get(entry.scope);
    groups.set(entry.scope, {
      id: entry.scope, title: entry.scope === visibleScope ? undefined : entry.scopeTitle,
      roles: [...(group?.roles ?? []), entry.role],
    });
  }
  const expanded = preference === "open" || (preference === null && !phone && first?.firstRequest === true);
  function acknowledgeResult(runID: string) {
    setOpenedResult(runID);
    saveStoredValue(openedResultKey, runID);
  }
  function toggle() {
    if (expanded && row?.tone === "done" && check !== undefined) acknowledgeResult(check.run_id);
    const next = expanded ? "closed" : "open";
    setPreference(next);
    saveStoredValue(expandedKey, next);
  }
  return <ActivityPanel row={row} groups={Array.from(groups.values())} expanded={expanded} onToggle={toggle} />;
}

// describeRoleWork uses the terminal and reported task, with saved request
// state for the first read. A terminal that stopped cannot report live steps.
function describeRoleWork(props: WorkspaceActivityProps, role: TeamRoleState): ActivityEntry | undefined {
  const { workspace, address, roleAttention, delivery, agents, disabled, serviceTitles, singleServiceKey } = props;
  const name = formatSenderName(role.role, role.service_key, serviceTitles, singleServiceKey);
  const workChange = role.progress === undefined ? role.active_change_id : role.progress.change_id;
  const briefID = workChange ?? (role.progress === undefined ? role.launch_brief_id : undefined);
  const launchBrief = role.role === "guide" ? workspace.designing.find((brief) =>
    brief.change_id === briefID && brief.state !== "proposal") : undefined;
  const unopenedRequestOnScreen = role.role === "guide" && role.availability === "stopped" &&
    address.kind === "change" && address.proposal === undefined
    ? workspace.designing.find((brief) =>
      brief.change_id === address.id && brief.state === "brief_saved" && brief.action === "retry")
    : undefined;
  const stoppedDesignChange = role.role === "guide" && role.availability === "stopped"
    ? props.changeWithPendingUpdate : undefined;
  const activeChange = unopenedRequestOnScreen?.change_id ?? stoppedDesignChange ?? workChange ?? launchBrief?.change_id;
  const openBuild = workspace.open_build?.target_progress;
  const isWorker = role.role === "builder" || role.role === "test_writer";
  const assigned = isWorker && openBuild !== undefined && !openBuild.paused &&
    role.active_target_id === openBuild.target.id;
  const blocked = roleAttention.get(role.handle);
  const unreadDelivery = delivery?.agent.handle === role.handle && !delivery.readByAgent ? delivery : undefined;
  if (isWorker && !assigned && blocked === undefined && unreadDelivery === undefined) return undefined;

  const scope = assigned ? "build:" + openBuild.target.id : isWorker || activeChange === undefined ? "project" : "change:" + activeChange;
  const scopeTitle = assigned ? "Build"
    : props.changes.find((change) => change.change_id === activeChange)?.summary ??
      workspace.designing.find((change) => change.change_id === activeChange)?.summary;
  const work = resolveRoleLiveWork(role);
  const waitingToOpen = launchBrief?.state === "brief_saved" || unopenedRequestOnScreen !== undefined;
  const reading = launchBrief?.state === "reading" && role.progress === undefined;
  const canOpen = role.has_terminal && role.availability !== "stopped";
  const openTerminal: ActivityPanelAction & { id: string } | undefined = canOpen ? {
    id: "terminal",
    label: agents.state.visibleTerminalHandle === role.handle ? "Close terminal" : "Open terminal",
    disabled, onClick: (event) => agents.toggleTerminal(role, event.currentTarget),
  } : undefined;
  const roleKind = role.role;
  const start: ActivityPanelAction | undefined = canStartRoleSession(role) && isConfigurableAgentRole(roleKind) ? {
    label: "Start", disabled: disabled || agents.state.teamActionPending,
    onClick: () => void agents.startModelRole(roleKind, role.service_key),
  } : undefined;

  let detail = work?.headline;
  let tone: ActivityPanelRow["tone"] = "working";
  let action: ActivityPanelAction | undefined;
  if (role.availability === "stopped") {
    if (!waitingToOpen && stoppedDesignChange === undefined && !assigned &&
        blocked === undefined && unreadDelivery === undefined) return undefined;
    detail = waitingToOpen ? "Stopped before opening your request" : "Isn’t running";
    tone = "stopped";
    action = start;
  } else if (blocked !== undefined) {
    tone = "you";
    switch (blocked) {
      case "auth": detail = "Waiting for sign-in"; break;
      case "permission": detail = "Waiting for your permission"; break;
      case "question": detail = "Waiting for you in terminal"; break;
      case "silent": detail = "Not responding"; break;
      case "error": detail = "Stopped with an error"; break;
      default: detail = "Needs your attention"; break;
    }
    action = openTerminal;
    if (blocked === "error" && canRestartErroredRole(role)) {
      action = { label: "Restart", disabled, onClick: () => void agents.restartTerminal(role) };
    }
  } else if (reading && (role.state === "working" || role.state === "starting")) {
    detail = "Reading your request";
  } else if (role.state === "starting") {
    detail = "Starting…";
  } else if (waitingToOpen && (role.availability === "running" || role.availability === "connected")) {
    detail = "Waiting to open your request";
  }

  if (unreadDelivery !== undefined && tone === "working") {
    switch (unreadDelivery.phase) {
      case "waking": detail = "Sent · Starting…"; break;
      case "queued": detail = "Sent · Waiting for its turn"; break;
      case "offline": detail = "Sent · Project channel is offline"; break;
      default: detail = "Sent · Waiting to be read"; break;
    }
  }
  if (detail === undefined) return undefined;

  const steps = tone === "stopped" || blocked === "error" ? undefined : work?.steps;
  const done = steps?.filter((step) => step.status === "done").length ?? 0;
  const doing = steps?.findIndex((step) => step.status === "in_progress") ?? -1;
  const stepNumber = doing >= 0 ? doing + 1 : done;
  const count = steps === undefined || steps.length === 0 || stepNumber === 0
    ? undefined : `${stepNumber} of ${steps.length}`;
  const recent = workspace.team.recent_messages.filter((message) =>
    message.target === workspace.team.channel && message.sender === role.handle && !message.addresses_owner);
  const messages = recent.length === 0 ? undefined : {
    label: `${recent.length} recent ${recent.length === 1 ? "message" : "messages"} · Open in Project channel`,
    onClick: () => agents.focusAgentInChannel(role, recent.at(-1)?.id, workspace.team.recent_messages),
  };
  const message: ActivityPanelAction & { id: string } = {
    id: "message",
    label: "Message", disabled,
    onClick: () => {
      if (roleKind === "builder") agents.openQuickMessage({ to: roleKind, serviceKey: role.service_key });
      else if (isConfigurableAgentRole(roleKind)) agents.openQuickMessage({ to: roleKind });
      else agents.openQuickMessage({ to: "team" });
    },
  };
  return {
    scope, scopeTitle,
    agent: true,
    recency: Date.parse(role.progress?.updated_at ?? role.activity_since ?? role.state_since ?? "") || 0,
    firstRequest: launchBrief !== undefined && workspace.designing.length === 1 && !workspace.has_current_design && workspace.merged.length === 0,
    row: {
      title: name, detail: tone === "working" && doing >= 0 && steps !== undefined && unreadDelivery === undefined ? steps[doing].title : detail,
      tone, count, action,
      announcement: tone === "working" ? `${name} has work in progress` : `${name}. ${detail}`,
    },
    role: { handle: role.handle, title: name, summary: detail, steps, messages, actions: openTerminal === undefined ? [message] : [openTerminal, message] },
  };
}
