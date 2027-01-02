// The workspace maps the server's waiting requests to Team actions and stage links.
import React, { useLayoutEffect, useRef, useState } from "react";
import { agentReportStep } from "./domain/activity";
import { teamMessageRefID, teamMessageRefMatches } from "./domain/conversation";
import { architectRefreshRecovery, drawingReviewStep } from "./domain/drawing-review";
import type { WorkspaceAddress } from "./domain/journey";
import {
  copyReviewTitle, describeRoleChip, formatRecentClockTime, formatSenderName, isConfigurableAgentRole,
  ROLE_TITLES, uncommittedCopyFiles,
} from "./domain/roles";
import { hasOwnPage, unreadableSummary } from "./domain/unreadable-state";
import { hasSavedQuestionDraft } from "./features/agents/message-draft";
import { TeamBar, TeamPanel, type TeamEntry } from "./features/agents/team-panel";
import type { AgentLaunchBlocked, TeamRoleState, WorkspaceOverview } from "./types";
import {
  Button, DropdownItem, DropdownMenu, Icon, isVisibleTarget, renderProseWithMentions, RetryReadButton, useDetailOpen, WorkspaceLink,
} from "./ui";
import type { createAgentSurfaces } from "./workspace-agent-surfaces";
import type { WorkspaceNavigationOptions } from "./workspace-navigation";
import { proposalReviewArrival, showsOpenBuild, type SelectedChangeContent } from "./workspace-route";

interface WorkspaceTeamProps {
  surfaces: ReturnType<typeof createAgentSurfaces>;
  workspace: WorkspaceOverview;
  address: WorkspaceAddress;
  designRevision?: string;
  changes: { change_id: string; summary: string }[];
  serviceTitles: ReadonlyMap<string, string>;
  disabled: boolean;
  draftScope: string;
  returnTo: string;
  onNavigate: (next: WorkspaceAddress, content?: SelectedChangeContent | null, options?: WorkspaceNavigationOptions) => void;
  onRefresh: () => Promise<unknown>;
}

const launchBlockedText: Record<AgentLaunchBlocked["reason"], string> = {
  attached_session: "Restart it in your own terminal.",
  observation_unavailable: "Highbay couldn’t check the session.",
  launch_in_progress: "The agent is starting.",
  no_assignment: "The agent has no current assignment.",
  operation_owned: "Highbay manages this agent’s session.",
};

export function WorkspaceTeam({ surfaces, workspace, address, designRevision, changes, serviceTitles, disabled,
  draftScope, returnTo, onNavigate, onRefresh }: WorkspaceTeamProps) {
  const { agents, response } = surfaces;
  const toggle = useRef<HTMLButtonElement>(null);
  const fallback = useRef<HTMLElement>(null);
  const detailOpen = useDetailOpen();
  const [stageHasPrimaryAction, setStageHasPrimaryAction] = useState(false);
  useLayoutEffect(() => {
    const main = document.querySelector("main:not([hidden])");
    fallback.current = main?.querySelector<HTMLElement>("h1:not(.highbay-visually-hidden)") ?? null;
    if (fallback.current !== null && !fallback.current.hasAttribute("tabindex")) fallback.current.tabIndex = -1;
    setStageHasPrimaryAction(Array.from(main?.querySelectorAll<HTMLElement>(
      '[data-primary-action="true"]:not(:disabled, [aria-disabled="true"]), a[data-variant="primary"]',
    ) ?? []).some(isVisibleTarget));
  });

  const { team, open_build: build } = workspace;
  const onBuild = showsOpenBuild(address, build);
  const title = (role: TeamRoleState["role"], service?: string) => role === "test_writer"
    ? "Tester · Acceptance tests" : formatSenderName(role, service, serviceTitles);
  const roleByHandle = new Map(team.roles.map((role) => [role.handle, role]));
  const hasArchitectRecovery = workspace.waiting.some(({ request }) => request.type === "agent" &&
    request.value.role === "guide" && roleByHandle.get(request.value.handle)?.agent_state.type === "recovery");
  const architect = architectRefreshRecovery(team.roles, workspace.activity)?.kind;
  const proposalRecovery = hasArchitectRecovery && architect === "restart" ? undefined : architect;
  const open = (next: WorkspaceAddress, options?: WorkspaceNavigationOptions) => {
    surfaces.closeTeam();
    onNavigate(next, null, options);
  };
  const linkAction = (label: string, next: WorkspaceAddress, after?: () => void,
    options?: WorkspaceNavigationOptions, name?: string): TeamEntry["action"] => (weight) => <WorkspaceLink address={next}
      label={name} variant={weight === "primary" ? "primary" : undefined} onNavigate={() => { open(next, options); after?.(); }}>
      {label}
    </WorkspaceLink>;
  const menu = (label: string, items: { label: string; run: (opener?: HTMLElement) => void }[]) =>
    items.length === 0 ? undefined : <TeamMenu label={label} items={items} />;
  const roleMenu = (role: TeamRoleState, recovery = false) => {
    const items: { label: string; run: (opener?: HTMLElement) => void }[] = [];
    if (role.has_terminal) items.push({
      label: role.terminal_managed ? "Open terminal" : "View terminal",
      run: (opener) => agents.openTerminal(role, opener),
    });
    if (disabled) return menu(title(role.role, role.service_key), items);
    if (!recovery && role.availability !== "stopped") {
      if (role.role === "guide" || role.role === "builder" || role.role === "test_writer" || role.role === "skeptic") {
        const to = role.role;
        items.push({ label: "Message", run: (opener) => agents.composeChannel(to === "builder" ? { to, serviceKey: role.service_key } : { to }, opener) });
      }
    }
    if ((role.agent_state.type === "starting" || role.agent_state.type === "status_unavailable") &&
        role.launch_action.type === "restart") {
      items.push({ label: `Restart ${ROLE_TITLES[role.role]}`, run: () => void agents.restartTerminal(role) });
    }
    if (recovery && isConfigurableAgentRole(role.role)) {
      items.push({ label: "Open Models", run: (opener) => { if (opener !== undefined) agents.openModels(opener); } });
    }
    return menu(title(role.role, role.service_key), items);
  };

  const waiting = workspace.waiting.map(({ request }): TeamEntry => {
    switch (request.type) {
      case "service_startup": {
        const { target_id, action } = request.value;
        const label = action === "retry" ? "Retry" : "Review";
        return {
          key: JSON.stringify([request.type, target_id, action]), title: "Service startup",
          status: { text: "Build", variant: "warning" }, detail: `${label} service startup`,
          shownOn: onBuild && address.kind === "build" && address.focus === "service-startup" ? "current_page" : undefined,
          action: linkAction(label, { kind: "build", focus: "service-startup" }),
        };
      }
      case "person_question": {
        const question = request.value;
        const name = title(question.role, question.service_key);
        const message = agents.mergedMessages(team).find((item) => teamMessageRefMatches(item, question.message));
        return {
          key: `person_question:${question.question_id}`, title: name,
          status: { text: "Needs your answer", variant: "warning", panelText: "Question" },
          detail: renderProseWithMentions(question.question, message?.mentions ?? [], serviceTitles),
          waitingSince: formatRecentClockTime(question.message.sent_at_ms),
          action: (weight) => <Button variant={weight} disabled={disabled} onClick={(event) => {
            const opener = event.currentTarget.closest("#highbay-workspace-team-panel") === null
              ? event.currentTarget : () => toggle.current;
            agents.replyToPersonQuestion(team, question, opener);
          }}>{hasSavedQuestionDraft(agents.state.agentMessageDrafts, question) ? "Continue" : "Respond"}</Button>,
          menu: menu(name, [{ label: "Read in Project channel",
            run: (opener) => agents.focusChannelMessage(teamMessageRefID(question.message), opener) }]),
        };
      }
      case "agent": {
        const req = request.value;
        const role = roleByHandle.get(req.handle);
        const name = title(req.role, req.service_key);
        const chip = describeRoleChip(role, req.role, changes);
        const badge: NonNullable<TeamEntry["status"]> = { text: chip.statusLabel, variant: chip.tone === "error" ? "destructive" : "warning" };
        const base = { key: `agent:${req.handle}`, title: name, status: badge, detail: req.summary };
        if (role === undefined) return base;
        const observed = role.agent_state;
        const onAgentPage = onBuild && (role.role === "builder" || role.role === "test_writer");
        if (observed.type === "needs_terminal_input") {
          const { title, since } = observed.value;
          return {
            ...base, detail: title, shownOn: onAgentPage ? "current_page" : undefined,
            waitingSince: since === undefined ? undefined : formatRecentClockTime(Date.parse(since)),
            action: (weight) => <Button variant={weight} disabled={disabled} onClick={(event) =>
              agents.respondToTerminal(role, event.currentTarget.closest("#highbay-workspace-team-panel") === null
                ? event.currentTarget : toggle.current ?? undefined)}>Respond</Button>,
            menu: roleMenu(role),
          };
        }
        if (observed.type !== "recovery") return base;
        const available = role.launch_action;
        const configurable = isConfigurableAgentRole(role.role) ? role.role : undefined;
        const launch = available.type !== "blocked" && configurable !== undefined
          ? agents.unconfirmedLaunch(configurable, role.service_key) : undefined;
        const failure = agents.state.restartFailure?.handle === role.handle ? agents.state.restartFailure.message
          : agents.state.modelActionFailure?.target.kind === "start" &&
            agents.state.modelActionFailure.target.role === role.role &&
            agents.state.modelActionFailure.target.serviceKey === role.service_key ? agents.state.modelActionFailure.message
          : undefined;
        return {
          ...base, shownOn: onAgentPage ? "current_page" : undefined,
          detail: available.type === "blocked" ? `${req.summary} ${launchBlockedText[available.value.reason]}` : req.summary,
          menu: roleMenu(role, true),
          action: available.type === "blocked" || configurable === undefined ? undefined : (weight) => <>
            <Button variant={weight} disabled={disabled || agents.state.pendingModelAction !== null || agents.state.restartRole}
              onClick={() => void (available.type === "start"
                ? agents.startModelRole(configurable, role.service_key)
                : agents.restartTerminal(role))}>
              {launch !== undefined ? "Check and retry" : `${available.type === "start" ? "Start" : "Restart"} ${ROLE_TITLES[role.role]}`}
            </Button>
            {failure === undefined ? null : <span className="workspace-error" role="alert">{failure}</span>}
          </>,
        };
      }
      case "working_copy_review": {
        const { target_id, review_id } = request.value;
        const progress = build?.target_progress;
        const item = progress?.target.id === target_id ? progress.worker_blockers.find(({ blocker }) =>
          blocker.kind === "working_copy_review" && blocker.id === review_id) : undefined;
        const evidence = item?.blocker.kind === "working_copy_review" ? item.blocker : undefined;
        const ordinary = evidence?.path_count ?? 0;
        const ignored = evidence?.ignored_path_count ?? 0;
        const detail = [
          ordinary > 0 ? uncommittedCopyFiles(ordinary) : "",
          ignored > 0 ? `${ignored} ignored ${ignored === 1 ? "file" : "files"}` : "",
        ].filter(Boolean).join(", ");
        return {
          key: `working_copy_review:${target_id}:${review_id}`, title: copyReviewTitle(item?.worker, serviceTitles),
          detail: detail || undefined, status: { text: "Build", variant: "warning" },
          shownOn: onBuild ? "current_page" : undefined,
          action: linkAction("Review", { kind: "build" },
            item === undefined ? undefined : () => agents.focusWorkingCopyReview(item.worker.handle)),
        };
      }
      case "verdict": {
        const { change_id, run_id, summary } = request.value;
        const outcome = "Verification passed";
        return {
          key: `verdict:${change_id}:${run_id}`, title: summary, detail: outcome,
          status: { text: "Validate", variant: "success" },
          shownOn: address.kind === "verdict" && address.runID === run_id ? "current_page" : undefined,
          action: linkAction("Review result", { kind: "verdict", id: change_id, runID: run_id }, undefined, undefined,
            `Review result for ${summary} · ${outcome}`),
        };
      }
      case "proposal":
      case "question":
      case "design_update":
      case "review_recovery": {
        const { change_id, request_revision, summary } = request.value;
        const design = address.kind === "change" && address.id === change_id && designRevision === request_revision &&
          address.proposal?.design === undefined && address.proposal?.walk === undefined && address.proposal?.saved !== true;
        const id = request.type === "question" ? request.value.decision_key
          : request.type === "design_update" ? request.value.update_id : "";
        const linked = request.type === "proposal" ? workspace.designing.find((change) =>
          change.change_id === change_id && change.request_revision === request_revision)?.separate_repair : undefined;
        const drawing = request.type === "proposal" ? drawingReviewStep(linked, proposalRecovery) : undefined;
        const detail = request.type === "question" ? request.value.prompt
          : request.type === "design_update" ? "Needs your decision"
          : request.type === "review_recovery" ? "Review incomplete" : "Ready to review";
        const next: WorkspaceAddress = { kind: "change", id: change_id, proposal: {
          revision: request_revision,
          ...(request.type === "question" ? { decision: request.value.decision_key }
            : request.type === "design_update" ? { design: { kind: "document", update: request.value.update_id } }
            : request.type === "review_recovery" ? { focus: "review-recovery" } : {}),
        } };
        return {
          key: JSON.stringify([request.type, change_id, request_revision, id]), title: summary, detail: drawing?.summary ?? detail,
          shownOn: design && request.type === "question" ? "design_question" : design ? "current_page" : undefined,
          status: { text: request.type === "question" ? "Question" : request.type === "design_update" ? "Design update" : "Design",
            variant: drawing?.variant ?? (request.type === "question" ? "accent" : "warning") },
          action: linkAction(request.type === "question" ? "Answer" : "Review", next, undefined,
            request.type === "proposal" ? { arrival: proposalReviewArrival(request.value) } : undefined),
        };
      }
    }
  });
  const active = team.roles.map((role) => {
    const state = role.agent_state;
    const chip = describeRoleChip(role, role.role, changes);
    return {
      key: role.handle, title: title(role.role, role.service_key), agentState: state.type,
      detail: state.type === "working" ? workingReport(role.progress)
        : state.type === "queued" ? (state.value.reason === "builder_slot" ? "Waiting for a Builder" : "Waiting for build setup")
        : state.type === "status_unavailable" ? chip.detail ?? (
          state.value.reason === "competing_terminals" ? "Multiple sessions open"
            : state.value.reason === "no_terminal_status" ? "Running" : chip.statusLabel)
        : chip.statusLabel,
      menu: roleMenu(role),
    };
  });
  const teamOpen = surfaces.teamOpen();
  const project: WorkspaceAddress = { kind: "project" };
  const retryUnreadable = workspace.unreadable.some((state) => state.recovery === "retry");
  const unreadable = workspace.unreadable.length === 0 ? undefined : <div className="workspace-team-unreadable">
    <span className="workspace-team-unreadable-summary" role="status">
      <Icon name="warn" />{unreadableSummary(workspace.unreadable)}
    </span>
    {teamOpen ? <ul className="workspace-team-unreadable-list">{workspace.unreadable.map((state, index) => (
      <li key={state.change_id ?? index}>
        <WorkspaceLink variant="accent" address={hasOwnPage(state) ? { kind: "change", id: state.change_id } : project}
          onNavigate={(next) => open(next)}>
          {state.summary ?? (state.subject === "build_history" ? "Build history" : "A saved request")}
        </WorkspaceLink>
      </li>
    ))}</ul> : null}
    {teamOpen && !retryUnreadable ? null : <div className="workspace-team-unreadable-actions">
      {teamOpen ? null : <WorkspaceLink variant="accent" address={project} onNavigate={(next) => open(next)}>Open Project</WorkspaceLink>}
      {retryUnreadable ? (
        <RetryReadButton variant="secondary" label="Retry now" disabled={disabled} onRetry={onRefresh} />
      ) : null}
    </div>}
  </div>;
  const paneOpen = detailOpen || teamOpen || agents.state.open || response.current() !== undefined;
  return <>
    <TeamBar draftScope={draftScope} waiting={waiting} agents={active} unreadable={unreadable}
      newMessages={agents.state.newMessages} stageHasPrimaryAction={stageHasPrimaryAction} paneOpen={paneOpen}
      teamOpen={teamOpen} activityOpen={agents.state.open && agents.state.tab === "activity"}
      teamButton={toggle} onToggleTeam={surfaces.toggleTeam}
      onOpenMessages={(event) => agents.openNewMessages(event.currentTarget)} />
    {teamOpen ? <TeamPanel waiting={waiting} agents={active} unreadable={unreadable} returnTo={returnTo}
      returnFocusTo={toggle} fallbackFocusTo={fallback} onClose={surfaces.closeTeam}
      onOpenActivity={agents.openAllActivity} /> : null}
  </>;
}

// workingReport shows the recorded step and when the agent reported it.
function workingReport(report: TeamRoleState["progress"]): string {
  if (report === undefined) return "Working";
  const title = agentReportStep({ steps: report.steps ?? [] }).title ?? report.headline;
  const time = formatRecentClockTime(Date.parse(report.updated_at));
  return time === undefined ? title : `${title} · reported ${time}`;
}

// TeamMenu waits for the menu to return focus before running an action that opens a pane.
function TeamMenu({ label, items }: {
  label: string;
  items: readonly { label: string; run: (opener?: HTMLElement) => void }[];
}) {
  const action = useRef<((opener?: HTMLElement) => void) | undefined>(undefined);
  return <DropdownMenu label={`Options for ${label}`} trigger={<Icon name="more" />} onClosed={() => {
    const run = action.current;
    action.current = undefined;
    run?.(document.activeElement instanceof HTMLElement ? document.activeElement : undefined);
  }}>
    {items.map((item) => <DropdownItem key={item.label} onSelect={() => { action.current = item.run; }}>{item.label}</DropdownItem>)}
  </DropdownMenu>;
}
