// The shell renders the workspace's selected activity without moving the stage.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import type { MessageDeliveryTracker } from "./domain/conversation";
import { workspaceURL, type WorkspaceAddress } from "./domain/journey";
import {
  agentActivityIsWorking, canRestartErroredRole, canStartRoleSession, formatSenderName, isConfigurableAgentRole,
} from "./domain/roles";
import type {
  TeamRoleState, WorkspaceActivity as ObservedActivity, WorkspaceAgentActivity, WorkspaceActivityWork, WorkspaceOverview,
} from "./types";
import {
  ActivityPanel, type ActivityPanelAction, type ActivityPanelGroup, type ActivityPanelRole, type ActivityPanelRow,
} from "./ui";
import type { AgentsController } from "./workspace-agents-controller";
import { saveStoredValue, showsOpenBuild, storedValue } from "./workspace-route";

const expandedKey = "highbay.activity-panel";
const openedResultKey = "highbay.activity-panel.opened-result";
const phoneQuery = "(max-width: 600px)";

interface WorkspaceActivityProps {
  workspace: WorkspaceOverview;
  address: WorkspaceAddress;
  delivery?: MessageDeliveryTracker;
  changes: readonly { change_id: string; summary: string }[];
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  agents: AgentsController;
  disabled: boolean;
  disconnected: boolean;
  answerHandoff?: AnswerHandoff;
  onNavigate: (address: WorkspaceAddress) => void;
}

// AnswerHandoff ties one successful browser send to an accepted update.
export interface AnswerHandoff {
  changeID: string;
  updateID?: string;
}

interface ActivityPresentation {
  row: ActivityPanelRow;
  role: ActivityPanelRole;
  runID?: string;
  agent?: true;
}

// WorkspaceActivity keeps the user's disclosure preference across routes and reloads.
export function WorkspaceActivity(props: WorkspaceActivityProps) {
  const [preference, setPreference] = useState(() => storedValue(expandedKey));
  const [phone, setPhone] = useState(() => typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia(phoneQuery).matches);
  const [openedResult, setOpenedResult] = useState(() => storedValue(openedResultKey));
  const handoffDot = useRef<HTMLSpanElement>(null);
  const questionVisit = useRef<{ address: string; question?: string }>({ address: "" });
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

  const { address, workspace, delivery, onNavigate } = props;
  const targetID = workspace.open_build?.target_progress?.target.id;
  const openRunID = address.kind === "verdict" ? address.evidenceRunID ?? address.runID : undefined;
  const visible = openRunID !== undefined ? "verification:" + openRunID
    : showsOpenBuild(address, workspace.open_build) && targetID !== undefined ? "build:" + targetID
      : address.kind === "change" ? "change:" + address.id : "project";
  const observed = props.disconnected ? [] : workspace.activity;
  useEffect(() => {
    const handoff = props.answerHandoff;
    if (handoff === undefined) return;
    if (handoff.updateID !== undefined && !window.matchMedia(phoneQuery).matches) setPreference("open");
    let motion: Animation | undefined;
    const frame = window.requestAnimationFrame(() => {
      const source = document.querySelector<HTMLElement>(".answer-receipt");
      const targets = Array.from(document.querySelectorAll<HTMLElement>("[data-activity-update]"))
        .filter((element) => element.dataset.activityUpdate === handoff.updateID);
      const target = targets.find((element) => element.classList.contains("activity-panel-role") &&
        element.getClientRects().length > 0) ?? targets[0];
      const focus = document.querySelector<HTMLElement>(".decision-stepper h2") ??
        source?.querySelector<HTMLElement>(".answer-receipt-heading h2");
      focus?.focus({ preventScroll: true });
      if (source === null || target === undefined || typeof handoffDot.current?.animate !== "function" ||
        window.matchMedia("(prefers-reduced-motion: reduce)").matches) return;
      const from = source.getBoundingClientRect();
      const to = target.getBoundingClientRect();
      const easing = getComputedStyle(document.documentElement).getPropertyValue("--ease-accel").trim();
      motion = handoffDot.current.animate([
        { transform: `translate(${from.right - 18}px, ${from.top + 16}px)`, opacity: 1 },
        { transform: `translate(${to.left + 14}px, ${to.top + 14}px)`, opacity: 0 },
      ], { duration: 260, easing });
    });
    return () => {
      window.cancelAnimationFrame(frame);
      motion?.cancel();
    };
  }, [props.answerHandoff]);

  useEffect(() => {
    if (openRunID === undefined || openedResult === openRunID) return;
    if (observed.some(({ subject, work }) => subject.type === "verification" && subject.value.run_id === openRunID &&
        work.some(({ actor }) => actor.type === "highbay" && actor.value === "verification_passed"))) {
      acknowledgeResult(openRunID);
    }
  }, [observed, openedResult, openRunID]);

  const roles = new Map(workspace.team.roles.map((role) => [role.handle, role]));
  const groups = observed.flatMap(({ subject, work }) => {
    const { id, title } = describeSubject(subject, props.changes);
    if (subject.type === "verification" && openRunID === subject.value.run_id) return [];
    const presented = work.flatMap(({ actor }) => {
      if (actor.type === "agent") {
        const role = roles.get(actor.value.handle);
        return role === undefined ? [] : [describeAgent(props, role, actor.value)];
      }
      if (actor.type === "design_update" && subject.type === "change") {
        const { update_id, request_revision, kind, phase, has_answers } = actor.value;
        const title = {
          answer: "Saved answers",
          document_edit: "Document edit",
          undo: "Undo",
          restore: "Restore",
        }[kind];
        const summary = phase === "pending" ? "Waiting for the Architect" : "Applying";
        const receipt = address.kind === "change" && address.id === subject.value ? address.proposal?.receipt : undefined;
        const review = has_answers && !(receipt?.kind === "update" && receipt.updateID === update_id) ? {
          label: "Review answers",
          onClick: () => {
            if (phone && expanded) rememberExpansion(false);
            onNavigate({ kind: "change", id: subject.value, proposal: {
              revision: request_revision, receipt: { kind: "update", updateID: update_id },
            } });
          },
        } satisfies ActivityPanelAction : undefined;
        return [{
          row: {
            title, updateID: update_id, detail: summary, tone: "queued",
            announcement: `${title}. ${summary}`, action: review,
          },
          role: {
            handle: "design-update:" + update_id, updateID: update_id, title, summary,
            actions: review === undefined ? undefined : [{ ...review, id: "open" }],
          },
        } satisfies ActivityPresentation];
      }
      if (actor.type !== "highbay") return [];
      const run = subject.type === "verification" ? subject.value : undefined;
      const finished = actor.value === "verification_passed";
      if (finished && (run === undefined || openedResult === run.run_id)) return [];
      const open: ActivityPanelAction | undefined = finished && run !== undefined ? {
        label: "Open",
        onClick: () => onNavigate({ kind: "verdict", id: run.change_id, runID: run.run_id }),
      } : undefined;
      return [describeOperation(actor.value, open, run?.run_id)];
    });
    return presented.length === 0 ? [] : [{ id, title, presented }];
  });
  const visibleGroup = groups.find((group) => group.id === visible);
  const selectedGroup = visibleGroup ?? groups[0];
  const deliveryOnly = !props.disconnected && delivery !== undefined && !delivery.readByAgent &&
    !groups.some((group) => group.presented.some((item) => item.role.handle === delivery.agent.handle))
    ? describeAgent(props, delivery.agent, { handle: delivery.agent.handle, state: "waiting_to_open", steps: [] })
    : undefined;
  const first = selectedGroup?.presented[0] ?? deliveryOnly;
  const workingAgents = groups.reduce((count, group) =>
    count + group.presented.filter((entry) => entry.agent && entry.row.tone === "working").length, 0);
  const row = first === undefined ? undefined : {
    ...first.row,
    title: selectedGroup !== undefined && selectedGroup.id !== visible && address.kind !== "project" && selectedGroup.title !== undefined
      ? selectedGroup.title + " · " + first.row.title : first.row.title,
    detail: address.kind === "project" && workingAgents > 1 && first.agent && first.row.tone === "working"
      ? `${workingAgents} agents working` : first.row.detail,
  };
  // Recent work supplies the summary. Saved operations and the team's order
  // keep the expanded checklists from changing places as progress arrives.
  const rosterOrder = new Map(workspace.team.roles.map((role, index) => [role.handle, index]));
  const details: ActivityPanelGroup[] = groups.map((group) => ({
    id: group.id, title: group.id === visible ? undefined : group.title,
    roles: group.presented.map(({ role }) => role).sort((a, b) =>
      (rosterOrder.get(a.handle) ?? -1) - (rosterOrder.get(b.handle) ?? -1)),
  }));
  if (visibleGroup !== undefined) {
    const index = details.findIndex((group) => group.id === visibleGroup.id);
    details.unshift(...details.splice(index, 1));
  }
  if (deliveryOnly !== undefined) details.push({ id: "delivery", roles: [deliveryOnly.role] });

  const isFirstRequest = visibleGroup?.id.startsWith("change:") === true &&
    workspace.designing.length === 1 && workspace.designing[0].state !== "proposal" &&
    visibleGroup.id === "change:" + workspace.designing[0].change_id && !workspace.has_current_design && workspace.merged.length === 0;
  const focusHandle = props.agents.state.activityFocusHandle;
  const expanded = focusHandle != null || preference === "open" || (preference === null && !phone && isFirstRequest);
  useLayoutEffect(() => {
    const url = workspaceURL(address);
    if (questionVisit.current.address !== url) questionVisit.current = { address: url };
    // A refresh can temporarily remove the question without leaving the same address.
    const question = document.querySelector<HTMLElement>("[data-activity-question]")?.dataset.activityQuestion;
    if (question === undefined || question === questionVisit.current.question) return;
    questionVisit.current.question = question;
    if (phone && expanded && focusHandle === null) rememberExpansion(false);
  });
  function acknowledgeResult(runID: string) {
    setOpenedResult(runID);
    saveStoredValue(openedResultKey, runID);
  }
  function rememberExpansion(open: boolean) {
    const next = open ? "open" : "closed";
    setPreference(next);
    saveStoredValue(expandedKey, next);
  }
  function toggle() {
    if (expanded && first?.row.tone === "done" && first.runID !== undefined) acknowledgeResult(first.runID);
    rememberExpansion(!expanded);
  }
  return <>
    <span className="answer-handoff-dot" ref={handoffDot} aria-hidden="true" />
    <ActivityPanel row={row} groups={details} expanded={expanded} focusHandle={focusHandle} onToggle={toggle}
      onFocusHandled={() => {
        props.agents.consumeActivityFocus();
        rememberExpansion(true);
      }}
    />
  </>;
}

// describeSubject labels the server's subject while keeping its identity as the display key.
function describeSubject(subject: ObservedActivity["subject"], changes: WorkspaceActivityProps["changes"]) {
  switch (subject.type) {
    case "project": return { id: "project", title: "Project" };
    case "change": return { id: "change:" + subject.value, title: changes.find((change) => change.change_id === subject.value)?.summary };
    case "build": return { id: "build:" + subject.value, title: "Build" };
    case "verification": return { id: "verification:" + subject.value.run_id, title: "Verification" };
  }
}

// describeAgent renders the selected role activity and attaches controls for that role.
function describeAgent(props: WorkspaceActivityProps, role: TeamRoleState, work: WorkspaceAgentActivity): ActivityPresentation {
  const { workspace, delivery, agents, disabled, serviceTitles, singleServiceKey } = props;
  const name = formatSenderName(role.role, role.service_key, serviceTitles, singleServiceKey);
  const canOpen = role.has_terminal && role.availability !== "stopped";
  const terminal: ActivityPanelAction & { id: string } | undefined = canOpen ? {
    id: "terminal",
    label: agents.state.visibleTerminalHandle === role.handle ? "Close terminal" : "Open terminal",
    disabled, onClick: (event) => agents.toggleTerminal(role, event.currentTarget),
  } : undefined;
  const roleKind = role.role;
  const start = canStartRoleSession(role) && isConfigurableAgentRole(roleKind) ? {
    id: "recovery", label: "Start", disabled: disabled || agents.state.teamActionPending,
    onClick: () => void agents.startModelRole(roleKind, role.service_key),
  } : undefined;
  const restart = canRestartErroredRole(role) ? {
    id: "recovery", label: agents.state.restartingHandle === role.handle ? "Restarting…" : "Restart",
    disabled: disabled || agents.state.restartRole, onClick: () => void agents.restartTerminal(role),
  } : undefined;
  const detail = {
    starting: "Starting…",
    waiting_to_open: "Waiting to open your request",
    reading: "Reading your request",
    working: work.headline ?? "Working",
    between_steps: "Between steps",
    stopped: "Isn’t running",
    stopped_before_open: "Stopped before opening your request",
    auth: "Waiting for sign-in",
    permission: "Waiting for your permission",
    question: "Waiting for you in terminal",
    silent: "Not responding",
    error: "Stopped with an error",
    input: "Needs your attention",
  }[work.state];
  let tone: ActivityPanelRow["tone"] = agentActivityIsWorking(work.state) ? "working" : "queued";
  let action: ActivityPanelAction | undefined;
  let recovery: (ActivityPanelAction & { id: string }) | undefined;
  switch (work.state) {
    case "starting": case "waiting_to_open": case "reading": case "working": case "between_steps": break;
    case "stopped": case "stopped_before_open":
      tone = "stopped";
      recovery = restart ?? start;
      break;
    default:
      tone = "you";
      recovery = work.state === "error" ? restart : undefined;
      action = terminal;
  }

  // A browser send can report immediate delivery before the next workspace read.
  const sent = (tone === "working" || tone === "queued") && delivery?.agent.handle === role.handle && !delivery.readByAgent ? {
    waking: "Sent · Starting…",
    queued: "Sent · Waiting for its turn",
    offline: "Sent · Project channel is offline",
    delivering: "Sent · Waiting to be read",
    blocked: "Sent · Waiting to be read",
    working: "Sent · Waiting to be read",
    read: undefined,
  }[delivery.phase] : undefined;
  const doing = work.steps.findIndex((step) => step.status === "in_progress");
  const stepNumber = doing >= 0 ? doing + 1 : work.steps.filter((step) => step.status === "done").length;
  const count = stepNumber === 0 ? undefined : `${stepNumber} of ${work.steps.length}`;
  const recent = workspace.team.recent_messages.filter((message) =>
    message.target === workspace.team.channel && message.sender === role.handle && !message.addresses_owner);
  const messages = recent.length === 0 ? undefined : {
    label: `${recent.length} recent ${recent.length === 1 ? "message" : "messages"} · Open in Project channel`,
    onClick: () => agents.focusAgentInChannel(role, recent.at(-1)?.id, workspace.team.recent_messages),
  };
  const message: ActivityPanelAction & { id: string } = {
    id: "message", label: "Message", disabled,
    onClick: () => {
      if (roleKind === "builder") agents.openQuickMessage({ to: roleKind, serviceKey: role.service_key });
      else if (isConfigurableAgentRole(roleKind)) agents.openQuickMessage({ to: roleKind });
      else agents.openQuickMessage({ to: "team" });
    },
  };
  return {
    agent: true,
    row: {
      title: name,
      detail: sent ?? (tone === "working" && doing >= 0 ? work.steps[doing].title : detail),
      tone, count, action: recovery ?? action,
      announcement: tone === "working" ? `${name} has work in progress` : `${name}. ${detail}`,
    },
    role: {
      handle: role.handle, title: name, summary: sent ?? detail, steps: work.steps, messages,
      error: agents.state.restartErrorHandle === role.handle ? agents.state.restartErrorMessage : undefined,
      actions: [recovery, terminal, message].filter((item) => item !== undefined),
    },
  };
}

// describeOperation formats work the server already selected.
function describeOperation(
  kind: Extract<WorkspaceActivityWork["actor"], { type: "highbay" }>["value"],
  open: ActivityPanelAction | undefined,
  runID: string | undefined,
): ActivityPresentation {
  const detail = {
    initializing: "Preparing the project",
    baseline: "Checking the repository",
    evaluating_design: "Evaluating the draft",
    build_setup: "Preparing the build",
    verification_running: "Checking the build",
    verification_passed: "Verification passed",
  }[kind];
  const tone = kind === "verification_passed" ? "done" : "working";
  return {
    runID,
    row: { title: "Highbay", detail, tone, announcement: detail, action: open },
    role: {
      handle: kind, title: "Highbay", summary: detail,
      actions: open === undefined ? [] : [{ id: "result", ...open }],
    },
  };
}
