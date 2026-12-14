// The shell renders the workspace's selected activity without moving the stage.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { agentActivityRestartLabel, agentActivityTone, agentReportStep, lastAgentReportLine, selectActivityRows } from "./domain/activity";
import type { MessageDeliveryTracker } from "./domain/conversation";
import { workspaceURL, type WorkspaceAddress } from "./domain/journey";
import {
  canStartRoleSession, firstTurnWithoutTools, formatSenderName, isConfigurableAgentRole, needsYouLabel,
} from "./domain/roles";
import type {
  TeamRoleState, WorkspaceActivity as ObservedActivity, WorkspaceAgentActivity, WorkspaceActivityWork, WorkspaceOverview,
} from "./types";
import {
  ActivityPanel, useOpenListOrder, type ActivityPanelAction, type ActivityPanelGroup, type ActivityPanelRole, type ActivityPanelRow,
} from "./ui";
import { saveStoredValue, storedValue } from "./browser-storage";
import type { AgentsController } from "./workspace-agents-controller";
import { showsOpenBuild } from "./workspace-route";

const expandedKey = "highbay.activity-panel";
const openedResultKey = "highbay.activity-panel.opened-result";
const phoneQuery = "(max-width: 600px)";

interface WorkspaceActivityProps {
  workspace: WorkspaceOverview;
  observed: readonly ObservedActivity[];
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

  const { address, workspace, observed, delivery, onNavigate } = props;
  const url = workspaceURL(address);
  const target = workspace.open_build?.target_progress?.target;
  const onBuild = target !== undefined && showsOpenBuild(address, workspace.open_build);
  const visibleRequest = address.kind === "change" ? address.id
    : onBuild && target.agreements.length === 1 ? target.agreements[0].change_id : undefined;
  const openRunID = address.kind === "verdict" ? address.evidenceRunID ?? address.runID : undefined;
  const visible = openRunID !== undefined ? "verification:" + openRunID
    : onBuild ? "build:" + target.id
      : address.kind === "change" ? "change:" + address.id : "project";
  useEffect(() => {
    const handoff = props.answerHandoff;
    if (handoff === undefined) return;
    const inPanel = observed.some(({ work }) => work.some(({ actor }) =>
      actor.type === "design_update" && actor.value.update_id === handoff.updateID));
    if (inPanel && !window.matchMedia(phoneQuery).matches) setPreference("open");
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

  const groups = selectActivityRows(observed, workspace.team.roles).flatMap(({ subject, rows }) => {
    const { id, title } = describeSubject(subject, props.changes);
    const onPage = id === visible || (subject.type === "change" && subject.value === visibleRequest);
    if (subject.type === "verification" && openRunID === subject.value.run_id) return [];
    const presented = rows.flatMap((actor) => {
      if (actor.type === "agent") {
        return [describeAgent(props, subject, actor.role, actor.value)];
      }
      if (actor.type === "design_update" && subject.type === "change") {
        const { update_id, request_revision, kind, phase, has_answers } = actor.value;
        const receipt = address.kind === "change" && address.id === subject.value ? address.proposal?.receipt : undefined;
        const title = {
          answer: receipt?.kind === "update" && receipt.updateID !== update_id ? "More saved answers" : "Saved answers",
          resolve_removal: "Earlier choice",
          resolve_question_answer: "Earlier choice",
          resolve_example_review: "Earlier example",
          resolve_preserved_review: "Earlier preserved behavior",
          document_edit: "Document edit",
          undo: "Undo",
          restore: "Restore",
        }[kind];
        const summary = phase === "pending" ? "Waiting for the Architect" : "Applying";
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
    return presented.length === 0 ? [] : [{ id, title: onPage ? undefined : title, presented }];
  });
  const visibleIndex = groups.findIndex((group) => group.id === visible);
  if (visibleIndex > 0) groups.unshift(...groups.splice(visibleIndex, 1));
  const deliveryOnly = !props.disconnected && delivery !== undefined && !delivery.readByAgent &&
    !groups.some((group) => group.presented.some((item) => item.role.handle === delivery.agent.handle))
    ? describeAgent(props, { type: "project", value: {} }, delivery.agent, {
      handle: delivery.agent.handle, state: { type: "current", value: { status: "waiting_to_open", steps: [] } },
    })
    : undefined;
  if (deliveryOnly !== undefined) groups.push({ id: "delivery", title: undefined, presented: [deliveryOnly] });

  const requestedFocus = props.agents.state.activityFocusHandle;
  const focusHandle = observed.some(({ work }) => work.some(({ actor }) =>
    actor.type === "agent" && actor.value.handle === requestedFocus)) ? requestedFocus : null;
  const expanded = focusHandle != null || preference === "open";
  useEffect(() => {
    if (!phone || !expanded || focusHandle !== null) return;
    function followBuildDetail(event: FocusEvent) {
      if (event.target instanceof HTMLElement && event.target.closest(".build-detail") !== null) {
        // Moving into the phone detail does not change another reader's panel.
        setPreference("closed");
      }
    }
    document.addEventListener("focusin", followBuildDetail);
    return () => document.removeEventListener("focusin", followBuildDetail);
  }, [expanded, phone, focusHandle]);

  // Keep both the subject's place and its existing rows while reading this view.
  // Navigation gives the new view its own starting order.
  const orderedRows = useOpenListOrder(
    expanded,
    expanded ? groups.flatMap(({ id, title, presented }) => presented.map(item => ({ id, title, item }))) : [],
    ({ id, item }) => JSON.stringify([url, id, item.role.handle]),
  );
  const bySubject = new Map<string, (typeof groups)[number]>();
  for (const { id, title, item } of orderedRows) {
    const subject = bySubject.get(id);
    if (subject === undefined) bySubject.set(id, { id, title, presented: [item] });
    else subject.presented.push(item);
  }
  const shownGroups = expanded ? [...bySubject.values()] : groups;
  // A settled entry (the server's idle state: only derived completed
  // rows, such as a submitted Skeptic review) never decides the panel's
  // resting form. At rest the presented set is live entries only, at
  // every live count, so groups, the status line, and size match the
  // panel with no settled entry present. Settled entries join the
  // presented set only when the person opens the panel: beside several
  // live entries, or focused on that entry. Beside exactly one live
  // entry an opened-by-preference panel still rests as the one-line
  // pill (the panel's summary form overrides the preference, as on
  // main), so there the settled entry waits for the focused open.
  const liveCount = shownGroups.reduce((count, group) =>
    count + group.presented.filter(({ role }) => !role.settled).length, 0);
  const includeSettled = focusHandle !== null || (expanded && liveCount !== 1);
  const panelGroups = shownGroups
    .map((group) => ({
      ...group,
      presented: group.presented.filter(({ role }) => includeSettled || !role.settled),
    }))
    .filter((group) => group.presented.length > 0);
  const selectedGroup = panelGroups[0];
  const first = selectedGroup?.presented[0];
  const workingAgents = panelGroups.reduce((count, group) =>
    count + group.presented.filter(({ role }) => role.working).length, 0);
  const row = first === undefined ? undefined : {
    ...first.row,
    detail: [
      address.kind === "project" && workingAgents > 1 && first.role.working
        ? `${workingAgents} agents working` : first.row.detail,
      address.kind === "project" ? undefined : selectedGroup?.title,
    ].filter(Boolean).join(" · "),
  };
  const details: ActivityPanelGroup[] = panelGroups.map((group) => ({
    id: group.id, title: group.title,
    roles: group.presented.map(({ role }) => role),
  }));
  useLayoutEffect(() => {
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
function describeAgent(
  props: WorkspaceActivityProps, subject: ObservedActivity["subject"], role: TeamRoleState, work: WorkspaceAgentActivity,
): ActivityPresentation {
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
  const { state } = work;
  const firstTurnRecovery = state.type === "current" && state.value.status === "first_turn_without_tools";
  const restartLabel = agentActivityRestartLabel(role, state, name);
  const restart = restartLabel !== undefined ? {
    id: "recovery", label: agents.state.restartingHandle === role.handle ? "Restarting…" : restartLabel,
    disabled: disabled || agents.state.restartRole, onClick: () => void agents.restartTerminal(role),
  } : undefined;
  const stopped = state.type === "stopped";
  const detail = state.type === "stopped"
    ? state.value.reason === "before_open" ? "Stopped before opening your request" : "Stopped"
    : state.type === "idle" ? ""
    : {
    starting: "Starting…",
    waiting_to_open: "Waiting to open your request",
    reading: "Reading your request",
    working: state.value.headline ?? "Working",
    between_steps: "Between steps",
    auth: "Waiting for sign-in",
    permission: "Waiting for your permission",
    question: "Waiting for you in terminal",
    silent: "Not responding",
    error: "Stopped with an error",
    first_turn_without_tools: firstTurnWithoutTools(name),
    input: needsYouLabel,
  }[state.value.status];
  const tone = agentActivityTone(state);
  const action = tone === "you" ? terminal : undefined;
  const recovery = state.type === "stopped" ? restart ?? start
    : firstTurnRecovery || (state.type === "current" && state.value.status === "error") ? restart : undefined;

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
  const step = state.type === "current" ? agentReportStep(state.value) : undefined;
  const lastReport = state.type === "stopped"
    ? lastAgentReportLine(state.value.last_report, subject, props.changes, serviceTitles) : undefined;
  const recent = workspace.team.recent_messages.filter((message) =>
    message.target === workspace.team.channel && message.sender === role.handle);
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
  const roleView: ActivityPanelRole = {
    handle: role.handle, title: name, summary: lastReport ?? sent ?? detail,
    steps: state.type === "current" ? state.value.steps : undefined, milestones: role.milestones, messages,
    working: tone === "working",
    error: agents.state.restartErrorHandle === role.handle ? agents.state.restartErrorMessage : undefined,
    actions: [recovery, terminal, message].filter((item) => item !== undefined),
  };
  return {
    row: {
      title: name,
      detail: firstTurnRecovery ? "First turn used no Highbay tools" : sent ?? (tone === "working" ? step?.title ?? detail : detail),
      tone, count: step?.count, action: recovery ?? action,
      announcement: tone === "working" ? `${name} has work in progress`
        : detail === "" ? `${name}.` : `${name}. ${detail}`,
    },
    // A settled entry is the server's idle state (not working, surviving
    // only on derived completed rows); marking it keeps its later
    // completion path from being mistaken for lost live work.
    role: { ...roleView, settled: state.type === "idle" && roleView.error == null },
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
