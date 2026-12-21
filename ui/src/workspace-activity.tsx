// The shell renders the workspace's selected activity without moving the stage.
import React, { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import {
  agentActivityRestartLabel, agentActivityTone, agentReportHeading, agentReportHistoryLine, agentReportStep,
  questionActivitySubject, selectActivityRows,
} from "./domain/activity";
import {
  channelMessageContent, rewriteTeamMentions, teamMessageRefID, teamMessageRefMatches, type MessageDeliveryTracker,
} from "./domain/conversation";
import { workspaceURL, type WorkspaceAddress } from "./domain/journey";
import { matchesStart } from "./domain/launch-choices";
import {
  canStartRoleSession, describeRoleChip, describeRoleError, firstTurnWithoutTools, formatSenderName,
  isConfigurableAgentRole, needsYouLabel,
} from "./domain/roles";
import type {
  DesignCheckProgress, PersonQuestionRequest, TeamMessage, TeamRoleState,
  WorkspaceActivity as ObservedActivity, WorkspaceAgentActivity, WorkspaceActivityWork, WorkspaceOverview,
} from "./types";
import {
  ActivityDetails, ActivitySummary, Button, Dock, isNarrowEditableFocused, LinkButton, renderMessageMarkdown,
  Textarea, useOpenListOrder, WorkspaceLink,
  type ActivityPanelAction, type ActivityPanelCard, type ActivityPanelRole, type ActivityPanelRow,
} from "./ui";
import { saveStoredValue, storedValue } from "./browser-storage";
import { personReplyKey, type AgentMessageDraft } from "./features/agents/message-draft";
import type { AgentActivitySelection, AgentsController } from "./workspace-agents-controller";
import { activityPreferenceKey, showsOpenBuild, type AgentsTab, type WorkspaceStageName } from "./workspace-route";

const openedResultKey = "highbay.activity-panel.opened-result";
const phoneQuery = "(max-width: 600px)";
// designCheckHandle identifies Highbay's design check among the Activity roles.
const designCheckHandle = "design_check";
// designCheckSteps names the stage Highbay's design check is in.
const designCheckSteps = {
  reading_draft: "Reading the draft",
  compiling: "Compiling the design",
  generating: "Generating code from the design",
  finding_service_code: "Finding each service’s code",
  finishing: "Finishing the check",
} satisfies Record<DesignCheckProgress["step"], string>;

interface WorkspaceActivityProps {
  workspace: WorkspaceOverview;
  observed: readonly ObservedActivity[];
  stageAgents: readonly TeamRoleState[];
  address: WorkspaceAddress;
  stage?: WorkspaceStageName;
  displayedChangeID: string | null;
  delivery?: MessageDeliveryTracker;
  changes: readonly { change_id: string; summary: string }[];
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  agents: AgentsController;
  disabled: boolean;
  disconnected: boolean;
  answerHandoff?: AnswerHandoff;
  channel: React.ReactNode;
  terminals: React.ReactNode;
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

// WorkspaceActivity renders the collapsed row or the shared Agents panel for this stage.
export function WorkspaceActivity(props: WorkspaceActivityProps) {
  const restoreActivity = useRef(storedValue(activityPreferenceKey) === "open");
  const offeredRepair = useRef<string | undefined>(undefined);
  const keyboard = useStageKeyboard();
  const [openedResult, setOpenedResult] = useState(() => storedValue(openedResultKey));
  const handoffDot = useRef<HTMLSpanElement>(null);
  const [questionVisit, setQuestionVisit] = useState<{ address: string; question?: string }>({ address: "" });
  useEffect(() => {
    function onStorage(event: StorageEvent) {
      if (event.key === openedResultKey || event.key === null) setOpenedResult(storedValue(openedResultKey));
    }
    window.addEventListener("storage", onStorage);
    return () => window.removeEventListener("storage", onStorage);
  }, []);

  const { address, displayedChangeID, workspace, observed, delivery, onNavigate, agents } = props;
  const { open: expanded, tab } = agents.state;
  const terminalSelected = agents.state.terminal !== null;
  const url = workspaceURL(address);
  const target = workspace.open_build?.target_progress?.target;
  const onBuild = target !== undefined && showsOpenBuild(address, workspace.open_build);
  const openRunID = address.kind === "verdict" ? address.evidenceRunID ?? address.runID : undefined;
  const visible = openRunID !== undefined ? "verification:" + openRunID
    : onBuild ? "build:" + target.id
      : address.kind === "change" ? "change:" + address.id : "project";
  useEffect(() => {
    const handoff = props.answerHandoff;
    if (handoff === undefined) return;
    const inPanel = observed.some(({ work }) => work.some(({ actor }) =>
      actor.type === "design_update" && actor.value.update_id === handoff.updateID));
    if (inPanel && !agents.state.open && !window.matchMedia(phoneQuery).matches) agents.openActivity();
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

  const latestChat = new Map<string, TeamMessage>();
  if (expanded) {
    for (const message of agents.mergedMessages(workspace.team)) {
      if (message.target === workspace.team.channel && message.sender_role !== "service") {
        latestChat.set(message.sender, message);
      }
    }
  }
  const questions = workspace.waiting.flatMap(({ request }) => request.type === "person_question" ? [request.value] : []);
  const groups = selectActivityRows(observed, workspace.team.roles).flatMap(({ subject, rows }) => {
    const { id, title } = describeSubject(subject, props.changes);
    const onPage = id === visible || (subject.type === "change" && subject.value === displayedChangeID);
    if (subject.type === "verification" && openRunID === subject.value.run_id) return [];
    const presented = rows.flatMap((actor) => {
      if (actor.type === "agent") {
        const agent = describeAgent(props, subject, actor.role, actor.value, latestChat.get(actor.role.handle));
        agent.role.onOpen = (event) => agents.openAgentActivity({ role: actor.role, subject }, event.currentTarget);
        if (title !== undefined && subject.type !== "project" && !onPage) {
          const destination: WorkspaceAddress = subject.type === "change" ? { kind: "change", id: subject.value }
            : subject.type === "build" ? { kind: "build" }
            : { kind: "verdict", id: subject.value.change_id, runID: subject.value.run_id };
          agent.role.subject = <WorkspaceLink address={destination} title={title} variant="quiet" onNavigate={onNavigate}>{title}</WorkspaceLink>;
        }
        return [agent];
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
            if (expanded && window.matchMedia(phoneQuery).matches) agents.collapse();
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
      if (actor.type === "design_check") return [describeDesignCheck(actor.value)];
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
    return presented.length === 0 ? [] : [{ id, title: onPage ? undefined : title, onPage, presented }];
  });
  // A saved question remains available even if the asker has finished or
  // the stage already shows their work elsewhere.
  for (const question of questions) {
    const subject = questionActivitySubject(question);
    const { id, title } = describeSubject(subject, props.changes);
    let group = groups.find((item) => item.id === id);
    if (group?.presented.some((item) => item.role.handle === question.handle)) continue;
    if (group === undefined) {
      const onPage = id === visible || subject.type === "change" && subject.value === displayedChangeID;
      group = { id, title: onPage ? undefined : title, onPage, presented: [] };
      groups.push(group);
    }
    const name = formatSenderName(question.role, question.service_key, props.serviceTitles, props.singleServiceKey);
    const detail = "Question for you";
    group.presented.push({
      row: { title: name, detail, tone: "you", announcement: `${name}. ${detail}` },
      role: { handle: question.handle, title: name, summary: detail, status: "you",
        onOpen: (event) => agents.openAgentActivity({ role: question, subject }, event.currentTarget) },
    });
  }
  const visibleIndex = groups.findIndex((group) => group.id === visible);
  if (visibleIndex > 0) groups.unshift(...groups.splice(visibleIndex, 1));
  const deliveryOnly = !props.disconnected && delivery !== undefined && !delivery.readByAgent &&
    !groups.some((group) => group.presented.some((item) => item.role.handle === delivery.agent.handle))
    ? describeAgent(props, { type: "project", value: {} }, delivery.agent, {
      handle: delivery.agent.handle, state: { type: "current", value: { status: "waiting_to_open", steps: [] } },
    }, latestChat.get(delivery.agent.handle))
    : undefined;
  if (deliveryOnly !== undefined) groups.push({ id: "delivery", title: undefined, onPage: false, presented: [deliveryOnly] });

  const requestedFocus = props.agents.state.activityFocusHandle;
  const focusSubject = observed.find(({ work }) => work.some(({ actor }) =>
    actor.type === "agent" && actor.value.handle === requestedFocus))?.subject;
  const focusHandle = focusSubject === undefined ? null : requestedFocus;
  useEffect(() => {
    if (!expanded || tab !== "activity" || terminalSelected || focusHandle !== null || !window.matchMedia(phoneQuery).matches) return;
    function followBuildDetail(event: FocusEvent) {
      if (event.target instanceof HTMLElement && event.target.closest(".build-detail") !== null) {
        agents.collapse();
      }
    }
    document.addEventListener("focusin", followBuildDetail);
    return () => document.removeEventListener("focusin", followBuildDetail);
  }, [agents, expanded, tab, terminalSelected, focusHandle]);

  // Keep both the subject's place and its existing rows while reading this view.
  // Navigation gives the new view its own starting order.
  const orderedRows = useOpenListOrder(
    expanded,
    expanded ? groups.flatMap(({ id, title, presented }) => presented.map(item => ({ id, title, item }))) : [],
    ({ id, item }) => JSON.stringify([url, id, item.role.handle]),
  );
  // Completed-only roles stay off the collapsed row and remain available
  // when a person opens Activity.
  const groupedRows = new Map<string, (typeof orderedRows)[number][]>();
  for (const row of orderedRows) {
    const group = groupedRows.get(row.id);
    if (group === undefined) groupedRows.set(row.id, [row]);
    else group.push(row);
  }
  const activityRows = Array.from(groupedRows.values()).flat();
  // The collapsed row shows the most urgent unfinished item on this page or in
  // the project, which has no page of its own (see summaryRank). Other
  // subjects follow in their order.
  const unfinished = groups.flatMap(({ id, title, onPage, presented }) =>
    presented.filter(({ role }) => !role.settled).map(item => ({ id, title, here: onPage || id === "project", item })));
  const summaryRows = expanded ? activityRows : [
    ...unfinished.filter(({ here }) => here).sort((a, b) => summaryRank(a.item) - summaryRank(b.item)),
    ...unfinished.filter(({ here }) => !here),
  ];
  const first = summaryRows[0]?.item;
  const workingAgents = summaryRows.filter(({ item }) => item.role.working).length;
  const waitingForPerson = summaryRows.filter(({ item }) => item.role.status === "you").length;
  const row = first === undefined ? undefined : {
    ...first.row,
    detail: [
      address.kind === "project" && workingAgents > 1 && first.role.working
        ? `${workingAgents} agents working` : first.row.detail,
      // The design check always belongs to the project: naming it adds nothing.
      address.kind === "project" || first.role.handle === designCheckHandle ? undefined : summaryRows[0]?.title,
    ].filter(Boolean).join(" · "),
  };
  const selection = agents.state.selectedAgentActivity;
  const showingSelection = selection !== undefined && !terminalSelected;
  const details: ActivityPanelCard[] = activityRows.map(({ id, title, item }) => ({
    subjectID: id, title, role: item.role,
  }));
  // Stage-owned and idle agents can be missing from Activity and still have a terminal.
  const terminalEntry = details.some(({ role }) => role.actions?.some(({ id }) => id === "terminal"))
    ? undefined : props.stageAgents.find((role) => role.has_terminal) ?? workspace.team.roles.find((role) => role.has_terminal);
  const stageNames = props.stageAgents.map((role) =>
    formatSenderName(role.role, role.service_key, props.serviceTitles, props.singleServiceKey));
  const stageWorkMessage = stageNames.length === 0 ? undefined : stageNames.length === 1
    ? `The ${stageNames[0]}’s work is on this page.`
    : `This page shows work from ${new Intl.ListFormat("en").format(stageNames)}.`;
  useLayoutEffect(() => {
    // A refresh can temporarily remove the question without leaving the same address.
    const question = document.querySelector<HTMLElement>("[data-activity-question]")?.dataset.activityQuestion;
    const newVisit = questionVisit.address !== url || question !== undefined && question !== questionVisit.question;
    if (newVisit) setQuestionVisit({ address: url, question });
    // The first background row can arrive with the first question. Fold before
    // restoring a saved open panel so the question is reachable on that frame.
    if (newVisit && question !== undefined && (expanded || restoreActivity.current) &&
        tab === "activity" && !terminalSelected &&
        focusHandle === null && window.matchMedia(phoneQuery).matches) {
      restoreActivity.current = false;
      agents.collapse();
      return;
    }
    // Offer the existing dock when the repair agent first appears on desktop.
    // The in-memory offer also respects a close if browser storage is unavailable.
    const repair = workspace.test_repair;
    const inDiscover = props.stage === "Discover" ||
      (address.kind === "project" && props.stage === undefined);
    const offerRepair = inDiscover && !props.disconnected &&
      (repair?.state === "working" || repair?.state === "checking") &&
      offeredRepair.current !== repair.repair_id && !window.matchMedia(phoneQuery).matches &&
      workspace.team.roles.some((agent) => agent.role === "test_repair" && agent.availability === "running" &&
        groups.some((group) => group.presented.some(({ role }) => role.handle === agent.handle && !role.settled)));
    if (offerRepair) {
      offeredRepair.current = repair.repair_id;
      if (!expanded && storedValue(activityPreferenceKey) !== "closed") {
        restoreActivity.current = false;
        agents.openActivity();
        return;
      }
    }
    if (!restoreActivity.current || row === undefined) return;
    restoreActivity.current = false;
    if (!expanded && storedValue(activityPreferenceKey) === "open") agents.openActivity();
  });
  function acknowledgeResult(runID: string) {
    setOpenedResult(runID);
    saveStoredValue(openedResultKey, runID);
  }
  const summaryRole = first?.role;
  // The row names its subject except on the project page, and a project
  // subject's card has no link to open it: a card that repeats the row adds
  // nothing to open.
  const titleShown = summaryRows[0]?.title === undefined ||
    summaryRows[0].id === "project" && address.kind !== "project";
  const summaryOnly = first !== undefined && summaryRows.length === 1 && titleShown &&
    summaryRole !== undefined &&
    summaryRole.title === first.row.title && (summaryRole.summary ?? "") === first.row.detail &&
    !summaryRole.error && !summaryRole.steps?.length && !summaryRole.message && !summaryRole.actions?.length;

  return <>
    <span className="highbay-visually-hidden" role="status">{row?.announcement}</span>
    <span className="answer-handoff-dot" ref={handoffDot} aria-hidden="true" />
    {expanded || keyboard || row === undefined ? null : (
      <ActivitySummary row={row} details={!summaryOnly} onOpen={agents.openActivity} />
    )}
    <Dock<AgentsTab>
      open={expanded}
      expanded={tab === "activity" && terminalSelected && agents.state.terminalExpanded}
      terminal={tab === "activity" && terminalSelected}
      hidden={keyboard}
      label="Agents"
      value={tab}
      onChange={agents.selectTab}
      onClose={() => {
        if (tab === "activity" && first?.row.tone === "done" && first.runID !== undefined) acknowledgeResult(first.runID);
        agents.close();
      }}
      headerExtra={<LinkButton variant="text" onClick={(event) => agents.openModels(event.currentTarget)}>Models</LinkButton>}
      tabs={[
        {
          id: "activity",
          label: <>
            <span className="activity-panel-dot" data-working={workingAgents > 0 && waitingForPerson === 0 || undefined}
              data-needs-you={waitingForPerson > 0 || undefined} aria-hidden="true" />
            Activity{workingAgents === 0 && waitingForPerson === 0 ? null : <span className="activity-panel-working">
              {waitingForPerson > 0 ? `${waitingForPerson} needs you` : null}
              {workingAgents === 0 ? null : <span data-background-count={waitingForPerson > 0 || undefined}>
                {waitingForPerson > 0 ? " · " : ""}{workingAgents} working
              </span>}
            </span>}
          </>,
          content: <>
            <ActivityDetails hidden={terminalSelected || showingSelection}
              active={expanded && !keyboard && tab === "activity" && !terminalSelected && !showingSelection}
              cards={details} stageWorkMessage={stageWorkMessage} focusHandle={focusHandle}
              focusSubjectID={focusSubject === undefined ? undefined : describeSubject(focusSubject, props.changes).id}
              onFocusHandled={agents.consumeActivityFocus}
              terminalEntry={terminalEntry === undefined ? undefined : <Button variant="secondary" disabled={props.disabled}
                onClick={(event) => agents.openTerminal(terminalEntry, event.currentTarget)}>
                Open {formatSenderName(terminalEntry.role, terminalEntry.service_key, props.serviceTitles, props.singleServiceKey)} terminal
              </Button>} />
            {showingSelection ? <SelectedAgentActivity selection={selection} props={props}
              questions={questions} active={expanded && !keyboard && tab === "activity"} /> : null}
            {terminalSelected ? props.terminals : null}
          </>,
        },
        { id: "channel", label: "Project channel", content: props.channel },
      ]}
    />
  </>;
}

// A phone's virtual keyboard can shrink its visual viewport without changing
// the layout viewport. Keep the shelf out of the way of the stage editor.
function useStageKeyboard(): boolean {
  const [visible, setVisible] = useState(false);
  useEffect(() => {
    const viewport = window.visualViewport;
    if (viewport === null || viewport === undefined) return;
    const update = () => setVisible(window.matchMedia(phoneQuery).matches && isNarrowEditableFocused() &&
      document.activeElement?.closest("main") != null &&
      Math.ceil(viewport.height * viewport.scale) < window.innerHeight);
    viewport.addEventListener("resize", update);
    window.addEventListener("focusin", update);
    window.addEventListener("focusout", update);
    update();
    return () => {
      viewport.removeEventListener("resize", update);
      window.removeEventListener("focusin", update);
      window.removeEventListener("focusout", update);
    };
  }, []);
  return visible;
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

// SelectedAgentActivity shows one role's work and the questions it has kept
// open on this subject. A Build can include questions on its saved requests.
function SelectedAgentActivity({ selection, props, questions, active }: {
  selection: AgentActivitySelection;
  props: WorkspaceActivityProps;
  questions: readonly PersonQuestionRequest[];
  active: boolean;
}) {
  const { workspace, agents, disabled, serviceTitles, singleServiceKey, changes } = props;
  const { subject, role: identity } = selection;
  const { id, title } = describeSubject(subject, changes);
  const panel = useRef<HTMLElement>(null);
  const role = workspace.team.roles.find(({ handle }) => handle === identity.handle);
  const name = formatSenderName(identity.role, identity.service_key, serviceTitles, singleServiceKey);
  const work = workspace.activity.find((entry) => describeSubject(entry.subject, changes).id === id)
    ?.work.find(({ actor }) => actor.type === "agent" && actor.value.handle === identity.handle)?.actor;
  const target = workspace.open_build?.target_progress?.target;
  const includes = subject.type === "build" && subject.value === target?.id ? target.agreements : [];
  const scopedQuestions = questions.filter((question) => {
    if (question.handle !== identity.handle) return false;
    const saved = questionActivitySubject(question);
    return describeSubject(saved, changes).id === id ||
      saved.type === "change" && includes.some(({ change_id }) => change_id === saved.value);
  });
  const observed = role !== undefined && work?.type === "agent"
    ? describeAgent(props, subject, role, work.value, undefined).role : undefined;
  const replying = scopedQuestions.some((question) => personReplyKey(question) === agents.state.agentComposerKey);
  const primaryAction = replying ? undefined : observed?.primaryAction;
  const actions = observed?.actions ?? (role?.has_terminal ? [{
    id: "terminal", label: "Open terminal", disabled,
    onClick: (event: React.MouseEvent<HTMLButtonElement>) => agents.openTerminal(role, event.currentTarget),
  }] : []);
  const card: ActivityPanelCard = {
    subjectID: id, title,
    role: {
      handle: identity.handle, title: name, ...observed, primaryAction,
      actions: [...actions, { id: "channel", label: "Project channel", onClick: () => {
        if (role === undefined) agents.openChannel();
        else agents.focusAgentInChannel(role, undefined, workspace.team.recent_messages);
      } }],
      questions: scopedQuestions.map((question) => (
        <AgentQuestion key={question.question_id} name={name} question={question} props={props}
          primary={!replying && primaryAction === undefined && scopedQuestions.length === 1}
          subjectTitle={subject.type === "build" ? describeSubject(questionActivitySubject(question), changes).title : undefined} />
      )),
    },
  };
  useEffect(() => {
    const exact = panel.current?.querySelector<HTMLElement>("[data-current-question]");
    const card = panel.current?.querySelector<HTMLElement>("[data-activity-role]");
    const viewport = exact?.closest<HTMLElement>(".activity-panel-details");
    if (exact && viewport) {
      const top = exact.getBoundingClientRect().top;
      const frame = viewport.getBoundingClientRect();
      if (top < frame.top || top >= frame.bottom) viewport.scrollTop += top - frame.top;
    }
    (exact ?? card)?.focus({ preventScroll: true });
  }, [selection]);

  return <section className="activity-panel-selected" aria-label={`${name} activity`} ref={panel}>
    <header className="activity-panel-selection-header">
      <LinkButton variant="text" onClick={agents.showAllActivity}>All activity</LinkButton>
    </header>
    <ActivityDetails active={active} hidden={false} cards={[card]} focusHandle={null} onFocusHandled={agents.consumeActivityFocus} />
  </section>;
}

// AgentQuestion renders the complete saved context with the reply to its exact post.
function AgentQuestion({ name, question, subjectTitle, primary, props }: {
  name: string;
  question: PersonQuestionRequest;
  subjectTitle?: string;
  primary: boolean;
  props: WorkspaceActivityProps;
}) {
  const { agents, workspace, disabled } = props;
  const key = personReplyKey(question);
  const titleID = useId();
  const replyOpenedHere = useRef(false);
  const draft = agents.state.agentComposerKey === key ? agents.state.agentMessageDrafts.get(key) : undefined;
  const unavailable = disabled || workspace.team.chorus_status === "unavailable";
  return <section className="activity-panel-question" tabIndex={-1} aria-labelledby={titleID}
    data-current-question={draft !== undefined || undefined}>
    {subjectTitle === undefined ? null : <h3>{subjectTitle}</h3>}
    <div className="channel-body">
      {question.context === "" ? null : renderMessageMarkdown(question.context)}
      <div className="activity-panel-question-text" id={titleID}>{renderMessageMarkdown(question.question)}</div>
    </div>
    {draft === undefined ? <div className="activity-panel-question-actions">
      <Button variant={primary ? "primary" : "secondary"} data-activity-compose="" disabled={unavailable}
        onClick={() => {
          replyOpenedHere.current = true;
          agents.openPersonReply(workspace.team, question);
        }}>Reply</Button>
      <LinkButton variant="text" onClick={() => agents.focusChannelMessage(teamMessageRefID(question.message))}>
        Open in Project channel
      </LinkButton>
    </div> : (
      <ActivityMessageComposer name={name} draft={draft} draftKey={key} agents={agents} maxLength={3500}
        focusOnOpen={replyOpenedHere.current} disabled={unavailable} send={() => agents.sendPersonReply(question)} />
    )}
  </section>;
}

// describeAgent renders the agent's observed work and attaches controls for that role.
function describeAgent(
  props: WorkspaceActivityProps, subject: ObservedActivity["subject"], role: TeamRoleState, work: WorkspaceAgentActivity,
  latest: TeamMessage | undefined,
): ActivityPresentation {
  const { workspace, delivery, agents, disabled, serviceTitles, singleServiceKey } = props;
  const name = formatSenderName(role.role, role.service_key, serviceTitles, singleServiceKey);
  const { state } = work;
  const roleKind = role.role;
  const terminal: ActivityPanelAction & { id: string } | undefined = role.has_terminal ? {
    id: "terminal", label: "Open terminal", disabled,
    onClick: (event) => agents.openTerminal(role, event.currentTarget),
  } : undefined;
  const start = canStartRoleSession(role) && isConfigurableAgentRole(roleKind) ? {
    id: "recovery", label: "Start", disabled: disabled || agents.state.pendingModelAction !== null,
    onClick: () => void agents.startModelRole(roleKind, role.service_key),
  } : undefined;
  const startFailure = agents.state.modelActionFailure;
  const showStart = start !== undefined && agents.state.modelsOpener === null;
  const startError = showStart && startFailure !== null && matchesStart(startFailure.target, roleKind, role.service_key)
    ? `Couldn't start ${name}. ${startFailure.message}` : undefined;
  const restartFailure = agents.state.restartFailure;
  let restartError: string | undefined;
  if (restartFailure?.handle === role.handle) {
    if (restartFailure.source === "workspace") {
      restartError = restartFailure.message;
    } else if (showStart) {
      restartError = `Couldn't restart ${name}. ${restartFailure.message}`;
    }
  }
  const firstTurnRecovery = state.type === "current" && state.value.status === "first_turn_without_tools";
  const restartLabel = agentActivityRestartLabel(role, state, name);
  const restart = restartLabel !== undefined ? {
    id: "recovery", label: agents.state.restartingHandle === role.handle ? "Restarting…" : restartLabel,
    disabled: disabled || agents.state.restartRole, onClick: () => void agents.restartTerminal(role),
  } : undefined;
  const detail = state.type === "stopped"
    ? state.value.reason === "before_open" && role.state === "ended"
      ? "Stopped before opening your request"
      : describeRoleChip(role, roleKind, props.changes).statusLabel
    : state.type === "idle" ? "Finished"
    : state.type === "reported" ? agentReportHeading(state.value.last_report, subject, false, props.changes, serviceTitles)
    : {
    starting: "Starting…",
    waiting_to_open: "Waiting to open your request",
    reading: "Reading your request",
    working: state.value.headline ?? "Working",
    between_steps: "Between steps",
    auth: "Waiting for sign-in",
    permission: "Waiting for your permission",
    question: "Waiting for you in terminal",
    error: describeRoleError(role.availability),
    first_turn_without_tools: firstTurnWithoutTools(name),
    input: needsYouLabel,
  }[state.value.status];
  const tone = agentActivityTone(state);
  const action = tone === "you" ? terminal : undefined;
  const recovery = state.type === "stopped" ? restart ?? start
    : firstTurnRecovery || (state.type === "current" && state.value.status === "error") ? restart : undefined;
  const shelfAction = firstTurnRecovery && recovery !== undefined && agents.state.restartingHandle !== role.handle
    ? { ...recovery, compact: { verb: "Restart", subject: name } }
    : recovery ?? action;

  // Only the collapsed row carries the message receipt. A stopped role or
  // a role that needs the person keeps its own reason and recovery action.
  let receipt: string | undefined;
  if ((tone === "working" || tone === "queued") && delivery?.agent.handle === role.handle && !delivery.readByAgent) {
    switch (delivery.phase) {
      case "waking":
      case "blocked":
        receipt = "Message sent";
        break;
      case "unread":
        receipt = "Message unread";
        break;
      case "read_unknown":
        receipt = "No read receipt";
        break;
      case "offline":
        receipt = delivery.agent.availability === "stopped" ? "Agent not running" : "No read receipt";
        break;
    }
  }
  const step = state.type === "current" ? agentReportStep(state.value) : undefined;
  const pendingStep = tone === "working" || step?.title === undefined ? undefined
    : step.count === undefined ? step.title : `Step ${step.count} · ${step.title}`;
  const steps = state.type === "current" ? state.value.steps : state.type === "reported" ? state.value.last_report.steps : [];
  // A checklist that is not live names why it is shown: between steps, or
  // the dated report it came from.
  const checklistStatus = steps.length === 0 ? undefined
    : state.type === "reported" ? agentReportHeading(state.value.last_report, subject, true, props.changes, serviceTitles)
    : state.type === "current" && state.value.status === "between_steps" ? detail : undefined;
  const message = latest === undefined ? undefined : {
    id: latest.id,
    text: rewriteTeamMentions(channelMessageContent(latest.text).prose, latest.mentions, serviceTitles, singleServiceKey),
    onOpen: () => agents.focusChannelMessage(latest.id),
  };
  const compose: ActivityPanelAction & { id: string } = {
    id: "message", label: message === undefined ? "Message" : "Reply", disabled,
    onClick: () => agents.openAgentMessage(workspace.team, role, latest),
  };
  const draft = agents.state.agentComposerKey === role.handle ? agents.state.agentMessageDrafts.get(role.handle) : undefined;
  const roleView: ActivityPanelRole = {
    handle: role.handle, title: name, status: tone,
    summary: state.type === "idle" && role.milestones?.length ? undefined : detail,
    stateDetail: state.type === "stopped" ? agentReportHistoryLine(state, subject, props.changes, serviceTitles) : pendingStep,
    checklistStatus, steps, milestones: role.milestones, message,
    working: tone === "working",
    error: startError ?? restartError,
    actions: [recovery, tone === "you" ? terminal : undefined, compose, tone !== "you" ? terminal : undefined]
      .filter((item) => item !== undefined),
    primaryAction: recovery?.id ?? (tone === "you" ? terminal?.id : undefined),
    composer: draft === undefined ? undefined : <ActivityMessageComposer name={name} agents={agents} draftKey={role.handle}
      latest={latest} showParentLink draft={draft} disabled={disabled || workspace.team.chorus_status === "unavailable"}
      maxLength={3500 - (isConfigurableAgentRole(role.role) ? 0 : role.handle.length + 2)}
      send={() => agents.sendAgentMessage(role)} />,
  };
  return {
    row: {
      title: name,
      detail: firstTurnRecovery ? needsYouLabel : receipt ?? (tone === "working" ? step?.title ?? detail : detail),
      tone, count: step?.count, action: shelfAction,
      announcement: tone === "working" ? `${name} has work in progress`
        : detail === "" ? `${name}.` : `${name}. ${detail}`,
    },
    // A settled entry is the server's idle state (not working, surviving
    // only on derived completed rows); marking it keeps its later
    // completion path from being mistaken for lost live work.
    role: { ...roleView, settled: state.type === "idle" && roleView.error == null },
  };
}

// ActivityMessageComposer keeps a reply connected to the message it opened on.
function ActivityMessageComposer({ name, draftKey, agents, latest, showParentLink, draft, disabled, maxLength, focusOnOpen = true, send }: {
  name: string;
  draftKey: string;
  agents: AgentsController;
  latest?: TeamMessage;
  showParentLink?: boolean;
  draft: AgentMessageDraft;
  disabled: boolean;
  maxLength: number;
  focusOnOpen?: boolean;
  send: () => Promise<void>;
}) {
  const field = useRef<HTMLTextAreaElement>(null);
  const form = useRef<HTMLFormElement>(null);
  const canSend = !disabled && !draft.sending && draft.words.trim() !== "";
  const parent = draft.parent;
  useEffect(() => { if (focusOnOpen) field.current?.focus(); }, [focusOnOpen]);

  function afterClose() {
    const scope = form.current?.closest(".activity-panel-question, [data-activity-role]");
    const selection = scope?.closest(".activity-panel-selected");
    return () => window.requestAnimationFrame(() => {
      const action = scope?.isConnected ? scope.querySelector<HTMLElement>("[data-activity-compose]")
        : selection?.querySelector<HTMLElement>("[data-activity-role]");
      if (document.activeElement === document.body && action?.isConnected && !action.closest("[hidden]")) {
        action.focus({ preventScroll: true });
      }
    });
  }

  async function submit() {
    if (!canSend) return;
    const restoreFocus = afterClose();
    await send();
    if (!agents.state.agentMessageDrafts.has(draftKey)) restoreFocus();
  }

  return (
    <form className="activity-panel-composer" ref={form} onSubmit={(event) => { event.preventDefault(); void submit(); }}>
      <p>{parent === undefined ? `Message to ${name}` : `Replying to ${name}`}</p>
      {!showParentLink || parent === undefined || latest !== undefined && teamMessageRefMatches(latest, parent) ? null : (
        <LinkButton variant="text" onClick={() => agents.focusChannelMessage(teamMessageRefID(parent))}>
          Earlier message you’re replying to
        </LinkButton>
      )}
      <div className="activity-panel-reply-row">
        <Textarea ref={field} value={draft.words} aria-label={`${parent === undefined ? "Message" : "Reply to"} ${name}`}
          placeholder={parent === undefined ? "Write a message" : "Write a reply"} rows={2}
          maxLength={maxLength}
          readOnly={draft.sending} onChange={(event) => agents.setAgentMessageWords(draftKey, event.currentTarget.value)}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing || event.key !== "Enter" || !(event.metaKey || event.ctrlKey)) return;
            event.preventDefault();
            void submit();
          }} />
        <Button variant="secondary" disabled={draft.sending} onClick={() => {
          const restoreFocus = afterClose();
          agents.closeAgentMessage();
          restoreFocus();
        }}>Cancel</Button>
        <Button type="submit" variant="primary" disabled={!canSend}>{draft.sending ? "Sending…" : "Send"}</Button>
      </div>
      {draft.error === undefined ? null : <p className="workspace-error" role="alert">{draft.error}</p>}
    </form>
  );
}

// summaryRank orders the collapsed row's candidates: what needs the person,
// then Highbay's design check, then agents' live work, then the rest. The check
// comes before agents because the design waits on it and no agent's row
// shows it.
function summaryRank({ row, role }: ActivityPresentation): number {
  if (row.tone === "you") return 0;
  if (role.handle === designCheckHandle) return 1;
  return row.tone === "working" ? 2 : 3;
}

// describeDesignCheck shows Highbay's check of the Architect's draft and only
// the stage it is in: a check skips stages its draft does not need.
function describeDesignCheck({ step }: DesignCheckProgress): ActivityPresentation {
  const detail = designCheckSteps[step];
  return {
    row: { title: "Highbay", detail, tone: "working", announcement: `Highbay is checking the design. ${detail}.` },
    role: {
      handle: designCheckHandle, title: "Highbay", summary: detail, actions: [],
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
