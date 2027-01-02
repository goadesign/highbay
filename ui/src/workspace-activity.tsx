// The shell renders the workspace's selected activity without moving the stage.
import React, { useContext, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import {
  agentActivityRestartLabel, agentActivityTone, agentReportHeading, agentReportHistoryLine, agentReportStep,
  describeActivitySubject, questionActivitySubject, selectActivityRows,
} from "./domain/activity";
import { checkObservation, observedCheckOperationIDs, slotCheckOperation, type CheckContactState } from "./domain/check-progress";
import { teamMessageRefID, teamMessageRefMatches, type MessageDeliveryTracker } from "./domain/conversation";
import { workspaceURL, type WorkspaceAddress } from "./domain/journey";
import { agentStartResolved, matchesStart, unconfirmedLaunchMessage } from "./domain/launch-choices";
import {
  canStartRoleSession, describeRoleAttention, describeRoleChip, describeRoleError, firstTurnWithoutTools, formatSenderName,
  isConfigurableAgentRole, terminalActivityNotice,
} from "./domain/roles";
import { isRunningOriginalTestProof } from "./domain/test-repair";
import type {
  DesignCheckProgress, PersonQuestionRequest, RepositoryCheckActivity, TeamRoleState,
  WorkspaceActivity as ObservedActivity, WorkspaceAgentActivity, WorkspaceActivityWork, WorkspaceOverview,
} from "./types";
import {
  ActivityDetails, AgentsBox, Button, Dock, isNarrowEditableFocused, LinkButton, MessageReplyUnconfirmed, ProjectChannelAudience,
  renderMessageMarkdown, Textarea, useAgentsWaiting, useOpenListOrder, WorkspaceLink, WorkspaceReloadContext,
  type ActivityPanelAction, type ActivityPanelCard, type ActivityPanelRole, type ActivityPanelRow,
} from "./ui";
import { saveStoredValue, storedValue } from "./browser-storage";
import { useCheckContactState } from "./server-contact";
import { UnsentActivityReply } from "./features/agents/activity-reply-recovery";
import { personReplyKey, unavailablePersonReplies, type AgentMessageDraft } from "./features/agents/message-draft";
import type { AgentActivitySelection, AgentsController } from "./workspace-agents-controller";
import { activityPreferenceKey, showsOpenBuild, type AgentsTab, type WorkspaceStageName } from "./workspace-route";

const openedResultKey = "highbay.activity-panel.opened-result";
// phoneQuery covers the layout where Agents can cover the destination.
export const phoneQuery = "(max-width: 600px)";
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
  working: ReadonlySet<string>;
  address: WorkspaceAddress;
  stage?: WorkspaceStageName;
  displayedChangeID: string | null;
  delivery?: MessageDeliveryTracker;
  changes: readonly { change_id: string; summary: string }[];
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  agents: AgentsController;
  // showAgents says whether the project has a change, a design, an agent or a
  // channel post, so the closed panel shows the Agents box. A post in the
  // person's inbox shows the box too.
  showAgents: boolean;
  // agentsAttention says an agent waits on the person; agentsWorking that a
  // Highbay-managed agent does live work. The box's dot shows the first,
  // else pulses for the second while the page is connected.
  agentsAttention: boolean;
  agentsWorking: boolean;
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
  const waitingForSlot = useAgentsWaiting();
  const [openedResult, setOpenedResult] = useState(() => storedValue(openedResultKey));
  const handoffDot = useRef<HTMLSpanElement>(null);
  const [questionVisit, setQuestionVisit] = useState<{ address: string; question?: string }>({ address: "" });
  useEffect(() => {
    function onStorage(event: StorageEvent) {
      if (event.key === openedResultKey || event.key === null) setOpenedResult(storedValue(openedResultKey));
      props.agents.storageChanged(event.key);
    }
    window.addEventListener("storage", onStorage);
    return () => window.removeEventListener("storage", onStorage);
  }, [props.agents]);

  const { address, displayedChangeID, workspace, observed, delivery, onNavigate, agents } = props;
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const { repositoryCheckOpID, repairCheckOpID } = observedCheckOperationIDs(observed, workspace.test_repair?.running_check?.op_id);
  const repoCheckContact = useCheckContactState(repositoryCheckOpID);
  const repairCheckContact = useCheckContactState(repairCheckOpID);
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

  const questions = workspace.waiting.flatMap(({ request }) => request.type === "person_question" ? [request.value] : []);
  const drafts = unavailablePersonReplies(agents.state.agentMessageDrafts, questions);
  const questionsByWork = new Map<string, PersonQuestionRequest[]>();
  for (const question of questions) {
    const subject = questionActivitySubject(question);
    const key = workKey(question.handle, subject);
    const matches = questionsByWork.get(key);
    if (matches === undefined) questionsByWork.set(key, [question]);
    else matches.push(question);
  }
  const groups = selectActivityRows(observed, workspace.team.roles).flatMap(({ subject, rows }) => {
    const { id, title } = describeActivitySubject(subject, props.changes);
    const onPage = id === visible || !onBuild && subject.type === "change" && subject.value === displayedChangeID;
    if (subject.type === "verification" && openRunID === subject.value.run_id) return [];
    const presented = rows.flatMap((actor) => {
      const withSubject = (item: ActivityPresentation): ActivityPresentation => {
        // Highbay's project-level operations always belong to the project.
        const suffix = address.kind === "project" || onPage || (subject.type === "project" && actor.type !== "agent") ? undefined : title;
        return suffix === undefined ? item : { ...item, row: { ...item.row, detail: [item.row.detail, suffix].filter(Boolean).join(" · ") } };
      };
      if (actor.type === "agent") {
        const agent = describeAgent(props, requiresReload, subject, actor.role, actor.value);
        const onOpen: React.MouseEventHandler<HTMLButtonElement> = (event) =>
          agents.openAgentActivity({ role: actor.role, subject }, event.currentTarget);
        agent.role.onOpen = onOpen;
        const count = questionsByWork.get(workKey(actor.role.handle, subject))?.length ?? 0;
        if (count > 0) {
          const label = questionActionLabel(count);
          agent.role.actions = [{ id: "questions", label, onClick: onOpen }, ...(agent.role.actions ?? [])];
          if (agent.role.primaryAction === undefined) {
            agent.row = {
              ...agent.row, detail: questionCountLabel(count), tone: "you",
              announcement: `${agent.role.title}. ${questionCountLabel(count)}`,
              action: { label, onClick: onOpen },
            };
          }
          agent.role.settled = false;
        }
        if (title !== undefined && subject.type !== "project" && !onPage) {
          const destination: WorkspaceAddress = subject.type === "change" ? { kind: "change", id: subject.value }
            : subject.type === "build" ? { kind: "build" }
            : { kind: "verdict", id: subject.value.change_id, runID: subject.value.run_id };
          agent.role.subject = <WorkspaceLink address={destination} title={title} variant="quiet" onNavigate={onNavigate}>{title}</WorkspaceLink>;
        }
        return [withSubject(agent)];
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
          change_request: "Requested change",
          project_refresh: "Request to update proposal",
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
        return [withSubject({
          row: {
            title, updateID: update_id, detail: summary, tone: "queued",
            announcement: `${title}. ${summary}`, action: review,
          },
          role: {
            handle: "design-update:" + update_id, updateID: update_id, title, summary,
            actions: review === undefined ? undefined : [{ ...review, id: "open" }],
          },
        } satisfies ActivityPresentation)];
      }
      if (actor.type === "design_check") return [withSubject(describeDesignCheck(actor.value))];
      if (actor.type === "repository_check") return [withSubject(describeRepositoryCheck(actor.value, repoCheckContact))];
      if (actor.type !== "highbay") return [];
      const run = subject.type === "verification" ? subject.value : undefined;
      const finished = actor.value === "verification_passed";
      if (finished && (run === undefined || openedResult === run.run_id)) return [];
      const open: ActivityPanelAction | undefined = finished && run !== undefined ? {
        label: "Open",
        onClick: () => onNavigate({ kind: "verdict", id: run.change_id, runID: run.run_id }),
      } : undefined;
      return [withSubject(describeOperation(actor.value, open, run?.run_id, workspace, repairCheckContact))];
    });
    return presented.length === 0 ? [] : [{ id, title: onPage ? undefined : title, onPage, presented }];
  });
  // A saved question remains available even if the asker has finished or
  // the stage already shows their work elsewhere.
  for (const question of questions) {
    const subject = questionActivitySubject(question);
    const { id, title } = describeActivitySubject(subject, props.changes);
    let group = groups.find((item) => item.id === id);
    if (group?.presented.some((item) => item.role.handle === question.handle)) continue;
    if (group === undefined) {
      const onPage = id === visible || !onBuild && subject.type === "change" && subject.value === displayedChangeID;
      group = { id, title: onPage ? undefined : title, onPage, presented: [] };
      groups.push(group);
    }
    const name = formatSenderName(question.role, question.service_key, props.serviceTitles, props.singleServiceKey);
    const count = questionsByWork.get(workKey(question.handle, subject))?.length ?? 0;
    const detail = questionCountLabel(count);
    const onOpen: React.MouseEventHandler<HTMLButtonElement> = (event) =>
      agents.openAgentActivity({ role: question, subject }, event.currentTarget);
    const rowDetail = [detail, address.kind === "project" || group.onPage ? undefined : group.title]
      .filter(Boolean).join(" · ");
    group.presented.push({
      row: { title: name, detail: rowDetail, tone: "you", announcement: `${name}. ${detail}`, action: { label: questionActionLabel(count), onClick: onOpen } },
      role: { handle: question.handle, title: name, status: "you", onOpen,
        actions: [{ id: "questions", label: questionActionLabel(count), onClick: onOpen }] },
    });
  }
  const visibleIndex = groups.findIndex((group) => group.id === visible);
  if (visibleIndex > 0) groups.unshift(...groups.splice(visibleIndex, 1));
  const deliveryOnly = !props.disconnected && delivery !== undefined && !delivery.readByAgent &&
    !groups.some((group) => group.presented.some((item) => item.role.handle === delivery.agent.handle))
    ? describeAgent(props, requiresReload, { type: "project", value: {} }, delivery.agent, {
      handle: delivery.agent.handle, state: { type: "current", value: { status: "waiting_to_open", steps: [] } },
    })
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
  const ranked = [
    ...unfinished.filter(({ here }) => here).sort((a, b) => summaryRank(a.item) - summaryRank(b.item)),
    ...unfinished.filter(({ here }) => !here),
  ];
  const summaryRows = expanded ? activityRows : ranked;
  const first = summaryRows[0]?.item;
  const workingAgents = new Set(summaryRows.filter(({ item }) => item.role.working).map(({ item }) => item.role.handle)).size;
  const blockedAgents = new Set<string>();
  let terminalRequests = 0;
  for (const { request } of workspace.waiting) {
    if (request.type !== "agent") continue;
    const { handle, kind } = request.value;
    if (kind === "error" || kind === "first_turn_without_tools") blockedAgents.add(handle);
    else terminalRequests++;
  }
  // The counts share the panel's header row with its tabs and Models. Beside
  // the stage that row is 440 px wide, so the blocked count reads like the
  // working count ("1 blocked") and names the agents for screen readers only.
  const attention: { kind: string; label: React.ReactNode }[] = [
    { kind: "blocked", label: blockedAgents.size === 0 ? "" : <>
      {blockedAgents.size}<span className="highbay-visually-hidden">{blockedAgents.size === 1 ? " agent" : " agents"}</span> blocked
    </> },
    { kind: "questions", label: questions.length === 0 ? "" : questionCountLabel(questions.length) },
    { kind: "terminal", label: terminalRequests === 0 ? "" : `${terminalRequests} in terminal` },
  ].filter(({ label }) => label !== "");
  const hasAttention = attention.length > 0;
  const unsentLabel = drafts.length === 1 ? "Unsent reply" : `${drafts.length} unsent replies`;
  const row: ActivityPanelRow | undefined = first === undefined ? drafts.length === 0 ? undefined : {
    title: unsentLabel, detail: "", tone: "idle", announcement: unsentLabel,
  } : address.kind === "project" && workingAgents > 1 && first.role.working ? {
    ...first.row, detail: `${workingAgents} agents working`,
  } : first.row;
  const selection = agents.state.selectedAgentActivity;
  const showingSelection = selection !== undefined && !terminalSelected;
  const selectedReply = selection?.question === undefined ? undefined : personReplyKey(selection.question);
  const composingIndex = activityRows.findIndex(({ item }) => item.role.composer !== undefined);
  const emphasizedIndex = composingIndex >= 0 ? -1 : activityRows.findIndex(({ item: { role } }) =>
    role.actions?.some((action) => action.id === role.primaryAction && !action.disabled));
  const details: ActivityPanelCard[] = activityRows.map(({ id, title, item }, index) => ({
    subjectID: id, title, emphasize: index === emphasizedIndex,
    role: item.role.composer === undefined || index === composingIndex ? item.role : { ...item.role, composer: undefined },
  }));
  const activityActive = expanded && !keyboard && !waitingForSlot && tab === "activity" && !terminalSelected;
  const messages = drafts.length === 0 ? [] : agents.mergedMessages(workspace.team);
  const replies = drafts.map(({ key, draft, parent }) => ({
    key,
    view: <UnsentActivityReply key={key} words={draft.words}
      original={messages.find((message) => teamMessageRefMatches(message, parent))}
      active={activityActive} focusOnArrival={showingSelection && agents.state.agentComposerKey === key}
      onRead={agents.focusChannelMessage} onDiscard={() => agents.discardAgentMessage(key)} />,
  }));
  // Open an active terminal here when its agent has no Activity row, such
  // as a Builder answering a question outside its build assignment.
  const rowTerminals = new Set(details.flatMap(({ role }) =>
    role.actions?.some(({ id }) => id === "terminal") ? [role.handle] : []));
  const terminalEntries = props.disconnected ? [] : workspace.team.roles.filter((role) =>
    !rowTerminals.has(role.handle) && !props.working.has(role.handle) && terminalActivityNotice(role) !== undefined);
  if (terminalEntries.length === 0 && rowTerminals.size === 0) {
    const entry = props.stageAgents.find((role) => role.has_terminal) ?? workspace.team.roles.find((role) => role.has_terminal);
    if (entry !== undefined) terminalEntries.push(entry);
  }
  const stageNames = props.stageAgents.map((role) =>
    formatSenderName(role.role, role.service_key, props.serviceTitles, props.singleServiceKey));
  const stageWorkMessage = props.disconnected ? (requiresReload ? "Live activity is unavailable." : "Reconnecting to Highbay.")
    : stageNames.length === 0 ? undefined : stageNames.length === 1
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
        agents.offerActivity();
        return;
      }
    }
    if (!restoreActivity.current || row === undefined) return;
    restoreActivity.current = false;
    if (!expanded && storedValue(activityPreferenceKey) === "open") agents.offerActivity();
  });
  function acknowledgeResult(runID: string) {
    setOpenedResult(runID);
    saveStoredValue(openedResultKey, runID);
  }
  // "New messages" follows the box's most urgent item, or "Agents" alone.
  const newMessages = agents.state.newMessages;
  const announcement = [row?.announcement, newMessages ? "New messages in Project channel." : undefined]
    .filter(Boolean).join(" ");

  const activityDotTone: ActivityPanelRow["tone"] = props.disconnected ? "idle"
    : hasAttention ? "you" : ranked[0]?.item.row.tone ?? "idle";
  return <>
    <span className="highbay-visually-hidden" role="status">{announcement}</span>
    <span className="answer-handoff-dot" ref={handoffDot} aria-hidden="true" />
    {(!props.showAgents && !agents.state.inboxHasPost) || (expanded && !waitingForSlot) || keyboard ? null : (
      <AgentsBox row={row} onOpen={agents.openPanel}
        beacon={props.agentsAttention ? "attention" : !props.disconnected && props.agentsWorking ? "working" : "idle"}
        onNewMessages={newMessages ? agents.openNewMessages : undefined} />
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
      status={workingAgents === 0 && !hasAttention ? undefined : <span className="activity-panel-working">
        {attention.map(({ kind, label }, index) => <span key={kind} data-activity-count={index}>
          {index === 0 ? "" : " · "}{label}
        </span>)}
        {workingAgents === 0 ? null : <span data-background-count={hasAttention || undefined}>
          {hasAttention ? " · " : ""}{workingAgents} working
        </span>}
      </span>}
      tabs={[
        {
          id: "activity",
          label: <>
            <span className="activity-panel-dot" data-tone={activityDotTone} aria-hidden="true" />
            Activity
          </>,
          content: <>
            <ActivityDetails hidden={terminalSelected || showingSelection}
              active={activityActive && !showingSelection}
              intro={replies.length === 0 || showingSelection ? undefined : <div>{replies.map(({ view }) => view)}</div>}
              cards={details} stageWorkMessage={stageWorkMessage} focusHandle={focusHandle}
              focusSubjectID={focusSubject === undefined ? undefined : describeActivitySubject(focusSubject, props.changes).id}
              onFocusHandled={agents.consumeActivityFocus}
              terminalEntry={terminalEntries.length === 0 ? undefined : terminalEntries.map((role) => {
                const name = formatSenderName(role.role, role.service_key, props.serviceTitles, props.singleServiceKey);
                const action = terminalAction(props, role, `Open ${name} terminal`);
                return <Button key={role.handle} variant="secondary" disabled={action.disabled} onClick={action.onClick}>
                  {action.label}
                </Button>;
              })} />
            {showingSelection ? <SelectedAgentActivity selection={selection} props={props}
              questions={questions} active={activityActive}
              unsent={selectedReply !== agents.state.agentComposerKey ? undefined :
                replies.find(({ key }) => key === selectedReply)?.view} /> : null}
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

// Work keys keep a role's questions on the request the server recorded.
function workKey(handle: string, subject: ObservedActivity["subject"]) {
  return JSON.stringify([handle, describeActivitySubject(subject, []).id]);
}

function questionCountLabel(count: number): string {
  return count === 1 ? "1 question" : `${count} questions`;
}

function questionActionLabel(count: number): string {
  return count === 1 ? "Open question" : `Open ${questionCountLabel(count)}`;
}

// SelectedAgentActivity shows one role's work and the questions it has kept
// open on this subject. A Build can include questions on its saved requests.
function SelectedAgentActivity({ selection, props, questions, active, unsent }: {
  selection: AgentActivitySelection;
  props: WorkspaceActivityProps;
  questions: readonly PersonQuestionRequest[];
  active: boolean;
  unsent?: React.ReactNode;
}) {
  const { workspace, agents, disabled, serviceTitles, singleServiceKey, changes } = props;
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const { subject, role: identity } = selection;
  const { id, title } = describeActivitySubject(subject, changes);
  const panel = useRef<HTMLElement>(null);
  const channelOpener = useRef<HTMLButtonElement>(null);
  const replyReceipt = useRef<HTMLDivElement>(null);
  // A workspace refresh may unmount the editor before its post returns.
  const replyFocus = useRef<{ questionID: string; watching: AbortController } | null>(null);
  const role = workspace.team.roles.find(({ handle }) => handle === identity.handle);
  const name = formatSenderName(identity.role, identity.service_key, serviceTitles, singleServiceKey);
  const work = workspace.activity.find((entry) => describeActivitySubject(entry.subject, changes).id === id)
    ?.work.find(({ actor }) => actor.type === "agent" && actor.value.handle === identity.handle)?.actor;
  const target = workspace.open_build?.target_progress?.target;
  const includes = subject.type === "build" && subject.value === target?.id ? target.agreements : [];
  const openedQuestion = selection.question;
  const openedQuestionID = openedQuestion?.question_id;
  const postedReplyID = openedQuestion?.postedReplyID;
  const sendingReply = openedQuestion !== undefined &&
    agents.state.agentMessageDrafts.get(personReplyKey(openedQuestion))?.sending === true;
  const scopedQuestions = questions.filter((question) => {
    if (question.handle !== identity.handle || postedReplyID !== undefined && question.question_id === openedQuestion?.question_id) return false;
    const saved = questionActivitySubject(question);
    return describeActivitySubject(saved, changes).id === id ||
      saved.type === "change" && includes.some(({ change_id }) => change_id === saved.value);
  });
  const openedIndex = scopedQuestions.findIndex(({ question_id }) => question_id === openedQuestion?.question_id);
  if (openedIndex > 0) scopedQuestions.unshift(...scopedQuestions.splice(openedIndex, 1));
  const observed = role !== undefined && work?.type === "agent"
    ? describeAgent(props, requiresReload, subject, role, work.value).role : undefined;
  const composing = observed?.composer !== undefined ||
    scopedQuestions.some((question) => personReplyKey(question) === agents.state.agentComposerKey);
  const primaryAction = composing ? undefined : observed?.primaryAction;
  const actions = observed?.actions ?? (role?.has_terminal ? [terminalAction(props, role, "Open terminal")] : []);
  const card: ActivityPanelCard = {
    subjectID: id, title,
    role: {
      handle: identity.handle, title: name, ...observed, primaryAction,
      onBack: agents.showAllActivity,
      actions: scopedQuestions.length > 0 || postedReplyID !== undefined ? actions : [...actions, {
        id: "channel", label: role === undefined ? "Project channel" : `Find ${name} in Project channel`,
        onClick: (event) => {
          channelOpener.current = event.currentTarget;
          if (role === undefined) agents.openChannel();
          else agents.focusAgentInChannel(role, undefined, workspace.team.recent_messages);
        },
      }],
      questions: <>
        {unsent}
        {postedReplyID === undefined ? null : <div ref={replyReceipt} className="activity-panel-question-actions" tabIndex={-1} data-activity-reply-sent="">
          <strong>Reply sent</strong>
          <LinkButton variant="text" onClick={(event) => openQuestionPost(event, postedReplyID)}>
            View reply in Project channel
          </LinkButton>
        </div>}
        {scopedQuestions.map((question) => (
          <AgentQuestion key={question.question_id} name={name} question={question} props={props}
            primary={!composing && primaryAction === undefined && scopedQuestions.length === 1}
            onReplySubmit={(form) => followReplyFocus(question.question_id, form)}
            onRead={openQuestionPost} subjectTitle={subject.type === "build" ? describeActivitySubject(questionActivitySubject(question), changes).title : undefined} />
        ))}
      </>,
    },
  };
  function openQuestionPost(event: React.MouseEvent<HTMLButtonElement>, id: string) {
    channelOpener.current = event.currentTarget;
    agents.focusChannelMessage(id);
  }
  // Follow only a reply submitted from its editor or one of the editor's controls.
  function followReplyFocus(questionID: string, form: HTMLFormElement) {
    replyFocus.current?.watching.abort();
    replyFocus.current = null;
    if (!active || !form.contains(document.activeElement)) return;
    const watching = new window.AbortController();
    replyFocus.current = { questionID, watching };
    document.addEventListener("focusin", (event) => {
      if (event.target instanceof Node && event.target !== document.body && !form.contains(event.target)) watching.abort();
    }, { signal: watching.signal });
  }
  useLayoutEffect(() => {
    const intent = replyFocus.current;
    if (intent === null) return;
    const sameQuestion = active && openedQuestionID === intent.questionID;
    if (sameQuestion && sendingReply) return;
    // Move focus once the accepted reply’s receipt is in the document.
    replyFocus.current = null;
    const receiptOwnsFocus = sameQuestion && postedReplyID !== undefined &&
      !intent.watching.signal.aborted && document.activeElement === document.body;
    intent.watching.abort();
    if (receiptOwnsFocus) replyReceipt.current?.focus({ preventScroll: true });
  }, [active, openedQuestionID, postedReplyID, sendingReply]);
  useLayoutEffect(() => () => replyFocus.current?.watching.abort(), []);
  useEffect(() => {
    if (!active || channelOpener.current === null) return;
    const opener = channelOpener.current;
    channelOpener.current = null;
    const frame = window.requestAnimationFrame(() => {
      const focus = document.activeElement;
      if (opener.isConnected && (focus === document.body || focus?.closest("[hidden], [inert]") != null ||
          focus?.matches('[role="tab"]:not(:focus-visible)'))) {
        opener.focus({ preventScroll: true });
      }
    });
    return () => window.cancelAnimationFrame(frame);
  }, [active]);
  useEffect(() => {
    const exact = panel.current?.querySelector<HTMLElement>("[data-current-question]") ??
      panel.current?.querySelector<HTMLElement>("[data-activity-panel-question]");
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
    <ActivityDetails active={active} hidden={false} cards={[card]} focusHandle={null} onFocusHandled={agents.consumeActivityFocus} />
  </section>;
}

// AgentQuestion renders the complete saved context with the reply to its exact post.
function AgentQuestion({ name, question, subjectTitle, primary, props, onRead, onReplySubmit }: {
  name: string;
  question: PersonQuestionRequest;
  subjectTitle?: string;
  primary: boolean;
  props: WorkspaceActivityProps;
  onRead: (event: React.MouseEvent<HTMLButtonElement>, id: string) => void;
  onReplySubmit: (form: HTMLFormElement) => void;
}) {
  const { agents, workspace, disabled } = props;
  const key = personReplyKey(question);
  const titleID = useId();
  const replyOpenedHere = useRef(false);
  const draft = agents.state.agentComposerKey === key ? agents.state.agentMessageDrafts.get(key) : undefined;
  const unavailable = disabled || workspace.team.chorus_status === "unavailable";
  return <section className="activity-panel-question" tabIndex={-1} aria-labelledby={titleID}
    data-activity-panel-question="" data-current-question={draft !== undefined || undefined}>
    <div className="activity-panel-question-main">
      {subjectTitle === undefined ? null : <h3>{subjectTitle}</h3>}
      <div className="channel-body activity-panel-question-text" id={titleID}>
        {renderMessageMarkdown(question.question)}
      </div>
      {draft === undefined ? null : <ActivityMessageComposer name={name} draft={draft} draftKey={key} agents={agents}
        maxLength={3500} focusOnOpen={replyOpenedHere.current} disabled={unavailable}
        onReplySubmit={onReplySubmit} send={() => agents.sendPersonReply(question)} />}
      <div className="activity-panel-question-actions">
        {draft !== undefined ? null : <Button variant={primary ? "primary" : "secondary"} data-activity-compose="" disabled={unavailable}
          onClick={() => {
            replyOpenedHere.current = true;
            agents.openPersonReply(workspace.team, question);
          }}>Reply</Button>}
        <LinkButton variant="text" onClick={(event) => onRead(event, teamMessageRefID(question.message))}>
          Open in Project channel
        </LinkButton>
      </div>
    </div>
    {question.context === "" ? null : <div className="activity-panel-question-context">
      <h3>Background</h3>
      <div className="channel-body">{renderMessageMarkdown(question.context)}</div>
    </div>}
  </section>;
}

// describeAgent renders the agent's observed work and attaches controls for that role. Start and
// Restart send changes, so they wait for Reload on a page from an earlier build; the openers do not.
function describeAgent(
  props: WorkspaceActivityProps, requiresReload: boolean, subject: ObservedActivity["subject"], role: TeamRoleState,
  work: WorkspaceAgentActivity,
): ActivityPresentation {
  const { workspace, delivery, agents, disabled, serviceTitles, singleServiceKey } = props;
  const name = formatSenderName(role.role, role.service_key, serviceTitles, singleServiceKey);
  const { state } = work;
  const roleKind = role.role;
  const unconfirmed = agents.unconfirmedLaunch(roleKind, role.service_key);
  const launch = unconfirmed?.kind === role.launch_action.type ? unconfirmed : undefined;
  const terminal = role.has_terminal ? terminalAction(props, role, "Open terminal") : undefined;
  const start = canStartRoleSession(role) && isConfigurableAgentRole(roleKind) ? {
    id: "recovery", label: "Start", disabled: disabled || requiresReload || agents.state.pendingModelAction !== null,
    onClick: () => void agents.startModelRole(roleKind, role.service_key),
  } : undefined;
  const startFailure = agents.state.modelActionFailure;
  const showStart = start !== undefined && !agents.state.modelsOpen;
  const startError = !agents.state.modelsOpen && !agentStartResolved(role) &&
    startFailure !== null && matchesStart(startFailure.target, roleKind, role.service_key)
    ? `Couldn't start ${name}. ${startFailure.message}` : undefined;
  const restartFailure = agents.state.restartFailure;
  const restartError = restartFailure?.handle !== role.handle ? undefined
    : restartFailure.source === "workspace" ? restartFailure.message
    : showStart ? `Couldn't restart ${name}. ${restartFailure.message}` : undefined;
  const firstTurnRecovery = role.agent_state.type === "recovery" && role.agent_state.value.reason === "first_turn_without_tools";
  const restartLabel = launch?.kind === "restart"
    ? "Restart" : agentActivityRestartLabel(role, name);
  const restart = restartLabel !== undefined ? {
    id: "recovery", label: agents.state.restartingHandle === role.handle ? "Restarting…" : restartLabel,
    disabled: disabled || requiresReload || agents.state.restartRole, onClick: () => void agents.restartTerminal(role),
  } : undefined;
  const attachedPrompt = role.agent_state.type === "needs_terminal_input" && role.agent_state.value.terminal === "attached";
  const lastObserved = role.agent_state.type === "status_unavailable" ? role.agent_state.value.last_report : undefined;
  const detail = lastObserved !== undefined ? agentReportHeading(lastObserved, subject, false, props.changes, serviceTitles)
    : attachedPrompt ? "Respond in your own terminal" : state.type === "stopped"
    ? state.value.reason === "before_open"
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
    auth: describeRoleAttention("auth"),
    permission: describeRoleAttention("permission"),
    question: describeRoleAttention("question"),
    error: describeRoleError(role.availability),
    first_turn_without_tools: firstTurnWithoutTools(name),
    input: describeRoleAttention("unknown"),
    status_unavailable: "Status unavailable",
    paused: "Paused",
    queued: "Queued",
  }[state.value.status];
  const tone = agentActivityTone(role, state);
  const action = tone === "you" && role.agent_state.type === "needs_terminal_input" ? terminal : undefined;
  const recovery = restart ?? (role.agent_state.type === "recovery" ? start : undefined);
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
  const compose: ActivityPanelAction & { id: string } = {
    id: "message", label: "Message", disabled,
    onClick: () => agents.openAgentMessage(workspace.team, role),
  };
  const draft = agents.state.agentComposerKey === role.handle ? agents.state.agentMessageDrafts.get(role.handle) : undefined;
  const roleView: ActivityPanelRole = {
    handle: role.handle, title: name, status: tone,
    summary: state.type === "idle" && role.milestones?.length ? undefined : detail,
    stateDetail: state.type === "stopped" ? agentReportHistoryLine(state, subject, props.changes, serviceTitles) : pendingStep,
    checklistStatus, steps, milestones: role.milestones,
    working: tone === "working",
    error: startError ?? restartError,
    notice: launch === undefined || agents.state.modelsOpen ? undefined : unconfirmedLaunchMessage(launch, name),
    actions: [recovery, action, compose, action === undefined ? terminal : undefined]
      .filter((item) => item !== undefined),
    primaryAction: recovery?.id ?? action?.id,
    composer: draft === undefined ? undefined : <ActivityMessageComposer name={name} agents={agents} draftKey={role.handle}
      showParentLink draft={draft} disabled={disabled || workspace.team.chorus_status === "unavailable"}
      maxLength={3500 - (isConfigurableAgentRole(role.role) ? 0 : role.handle.length + 2)}
      send={() => agents.sendAgentMessage(role)} />,
  };
  const inNeedsYou = role.agent_state.type === "needs_terminal_input" || role.agent_state.type === "recovery";
  return {
    row: {
      title: name,
      detail: inNeedsYou || shelfAction !== undefined ? "" : receipt ?? (tone === "working" ? step?.title ?? detail : detail),
      tone, action: shelfAction,
      announcement: tone === "working" ? `${name} has work in progress`
        : inNeedsYou || detail === "" ? `${name}.` : `${name}. ${detail}`,
    },
    role: { ...roleView, settled: state.type === "idle" && roleView.error == null && roleView.notice === undefined },
  };
}

// terminalAction opens the observed terminal from its owner's Activity entry.
// The action already names the terminal, so its activity reads "Active".
function terminalAction(props: WorkspaceActivityProps, role: TeamRoleState, label: string): ActivityPanelAction & { id: string } {
  const active = !props.disconnected && !props.working.has(role.handle) && terminalActivityNotice(role) !== undefined;
  return {
    id: "terminal",
    label: active ? `${label} · Active` : label,
    disabled: props.disabled,
    onClick: (event) => props.agents.openTerminal(role, event.currentTarget),
  };
}

// ActivityMessageComposer keeps a reply connected to the message it opened on.
function ActivityMessageComposer({ name, draftKey, agents, showParentLink, draft, disabled, maxLength, focusOnOpen = true, onReplySubmit, send }: {
  name: string;
  draftKey: string;
  agents: AgentsController;
  showParentLink?: boolean;
  draft: AgentMessageDraft;
  disabled: boolean;
  maxLength: number;
  focusOnOpen?: boolean;
  onReplySubmit?: (form: HTMLFormElement) => void;
  send: () => Promise<void>;
}) {
  const audienceID = useId();
  const field = useRef<HTMLTextAreaElement>(null);
  const form = useRef<HTMLFormElement>(null);
  // A page from an earlier build keeps the reply and sends nothing until Reload.
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const canSend = !disabled && !requiresReload && !draft.sending && draft.words.trim() !== "";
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
    const restoreFocus = onReplySubmit === undefined ? afterClose() : undefined;
    if (form.current !== null) onReplySubmit?.(form.current);
    await send();
    if (!agents.state.agentMessageDrafts.has(draftKey)) restoreFocus?.();
  }

  return (
    <form className="activity-panel-composer" ref={form} onSubmit={(event) => { event.preventDefault(); void submit(); }}>
      <ProjectChannelAudience id={audienceID} notify={`${name} and anyone you @mention`} />
      {!showParentLink || parent === undefined ? null : (
        <LinkButton variant="text" onClick={() => agents.focusChannelMessage(teamMessageRefID(parent))}>
          Earlier message you’re replying to
        </LinkButton>
      )}
      <div className="activity-panel-reply-row">
        <Textarea ref={field} value={draft.words} aria-label={`${parent === undefined ? "Message" : "Reply to"} ${name}`}
          aria-describedby={audienceID}
          placeholder={parent === undefined ? "Write a message" : "Write a reply"} rows={2} maxLength={maxLength}
          readOnly={draft.sending} onChange={(event) => agents.setAgentMessageWords(draftKey, event.currentTarget.value)}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing || event.key !== "Enter" || !(event.metaKey || event.ctrlKey)) return;
            event.preventDefault();
            if (!draft.unconfirmed) void submit();
          }} />
        <Button variant="secondary" disabled={draft.sending} onClick={() => {
          const restoreFocus = afterClose();
          agents.closeAgentMessage();
          restoreFocus();
        }}>Cancel</Button>
        <Button type="submit" variant={draft.unconfirmed ? "secondary" : "primary"} disabled={!canSend}>
          {draft.sending ? "Sending…" : draft.unconfirmed ? "Send again" : "Send"}
        </Button>
      </div>
      {draft.unconfirmed && !draft.sending ? <MessageReplyUnconfirmed action="open-channel" onAction={agents.openChannelFrom} /> : null}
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
  return row.tone === "working" || row.tone === "unconfirmed" ? 2 : 3;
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

// describeOperation formats work the server already selected. Every row
// names its operation, and a running Test Repair check's row adds what
// Highbay observed of it (checkObservation).
function describeOperation(
  kind: Extract<WorkspaceActivityWork["actor"], { type: "highbay" }>["value"],
  open: ActivityPanelAction | undefined,
  runID: string | undefined,
  workspace: WorkspaceOverview,
  contact: CheckContactState | undefined,
): ActivityPresentation {
  const operation = {
    initializing: "Preparing the project",
    repair_check: isRunningOriginalTestProof(workspace.test_repair) ? "Checking the original tests"
      : workspace.test_repair?.reason.type === "dependency_floor" ? "Checking the dependency update" : "Checking the fix",
    build_setup: "Preparing the build",
    verification_running: "Checking the build",
    verification_passed: "Verification passed",
  }[kind];
  const running = kind === "repair_check" ? workspace.test_repair?.running_check : undefined;
  const { summary, detail, tone: checkTone } = checkObservation(operation, running, contact);
  const tone = kind === "verification_passed" ? "done" : checkTone;
  return {
    runID,
    row: { title: "Highbay", detail, tone, announcement: summary, action: open },
    role: {
      handle: kind, title: "Highbay", summary,
      actions: open === undefined ? [] : [{ id: "result", ...open }],
    },
  };
}

// describeRepositoryCheck formats the first-use check holding Highbay's
// check slot, in the words Discover uses for that check, from the server's
// reading of the check itself. It never reads the selected checkout's
// readiness, which can describe another commit while this check holds the
// slot. The first-use checks take the slot in turn, so they share one row,
// which an open list keeps in its place as the slot passes on.
function describeRepositoryCheck(
  { state }: RepositoryCheckActivity, contact: CheckContactState | undefined,
): ActivityPresentation {
  const { operation, running } = slotCheckOperation(state);
  const { summary, detail, tone } = checkObservation(operation, running, contact);
  return {
    row: { title: "Highbay", detail, tone, announcement: summary },
    role: { handle: "repository_check", title: "Highbay", summary, actions: [] },
  };
}
