// The bottom bar and Team panel render the same ordered workspace requests.
import React, { useLayoutEffect, useRef, useState } from "react";
import { draftKey, saveStoredValue, storedValue } from "../../browser-storage";
import { Badge, Button, DetailPane, Icon, LinkButton, useOpenListOrder } from "../../ui";
import { orderTeamRequests, selectTeamAgents, type TeamAgentState, type TeamRequestLocation } from "./team-selection";

// TeamActionWeight lets the same request take the primary action in the pane
// and use a secondary action beside the stage's own primary control.
type TeamActionWeight = "primary" | "secondary";

// TeamEntry is one rendered request row. The caller supplies the
// wording and the controls for the exact server record it represents.
export interface TeamEntry {
  key: string;
  title: string;
  detail?: React.ReactNode;
  waitingSince?: string;
  shownOn?: TeamRequestLocation;
  status?: { text: string; panelText?: string; variant: React.ComponentProps<typeof Badge>["variant"] };
  action?: (weight: TeamActionWeight) => React.ReactNode;
  menu?: React.ReactNode;
}

// TeamAgentEntry pairs an agent's observed state with its displayed name,
// latest detail, and available actions.
export interface TeamAgentEntry extends Pick<TeamEntry, "key" | "title" | "menu"> {
  detail?: string;
  agentState: TeamAgentState;
}

interface TeamBarProps {
  draftScope: string;
  waiting: readonly TeamEntry[];
  agents: readonly TeamAgentEntry[];
  unreadable?: React.ReactNode;
  newMessages: boolean;
  stageHasPrimaryAction: boolean;
  paneOpen: boolean;
  teamOpen: boolean;
  activityOpen: boolean;
  teamButton?: React.Ref<HTMLButtonElement>;
  onToggleTeam: React.MouseEventHandler<HTMLButtonElement>;
  onOpenMessages: React.MouseEventHandler<HTMLButtonElement>;
}

interface TeamPanelProps {
  waiting: readonly TeamEntry[];
  agents: readonly TeamAgentEntry[];
  unreadable?: React.ReactNode;
  returnTo: string;
  returnFocusTo?: React.RefObject<HTMLElement | null>;
  fallbackFocusTo?: React.RefObject<HTMLElement | null>;
  onClose: () => void;
  onOpenActivity: (opener: HTMLElement) => void;
}

const teamPanelID = "highbay-workspace-team-panel";

// TeamBar keeps the selected request by identity across reordering and reloads.
// Its counts come from the supplied workspace requests and observed agent states.
export function TeamBar({ draftScope, waiting, agents, unreadable, newMessages, stageHasPrimaryAction,
  paneOpen, teamOpen, activityOpen, teamButton, onToggleTeam, onOpenMessages }: TeamBarProps) {
  const bar = useRef<HTMLElement>(null);
  const storageKey = draftKey(draftScope, "team-request");
  const [selection, setSelection] = useState(() => ({ storageKey, key: storedValue(storageKey) }));
  const selected = selection.storageKey === storageKey ? selection.key : storedValue(storageKey);
  const requests = orderTeamRequests(waiting);
  const ordered = unreadable == null ? requests : [{ key: "unreadable", notice: unreadable }, ...requests];
  const count = waiting.length;
  const index = Math.max(0, ordered.findIndex((entry) => entry.key === selected));
  const entry = ordered[index];
  const { workingCount, resting } = selectTeamAgents(agents);
  // Activity keeps its bottom edge and a way back to Team as work finishes.
  const visible = teamOpen || activityOpen || count > 0 || workingCount > 0 ||
    resting !== undefined || unreadable != null || newMessages;
  useLayoutEffect(() => {
    if (bar.current !== null) measureTeamBar(bar.current);
  });
  useLayoutEffect(() => {
    const element = bar.current;
    if (!visible || element === null) return;
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(() => measureTeamBar(element));
    observer?.observe(element, { box: "border-box" });
    return () => {
      observer?.disconnect();
      element.ownerDocument.body.style.removeProperty("--workspace-team-clearance");
    };
  }, [visible]);
  if (!visible) return null;

  const counts = [count > 0 ? `Needs you ${count}` : "", workingCount > 0 ? `${workingCount} working` : ""];
  const toggleLabel = counts.filter(Boolean).join(" · ") || "Team";
  const onlyDesignQuestions = unreadable == null && count > 0 &&
    waiting.every((request) => request.shownOn === "design_question");
  const restingAgent = onlyDesignQuestions ? undefined : resting;
  const restingDetail = onlyDesignQuestions
    ? `${count} Design ${count === 1 ? "question" : "questions"} on this page`
    : resting?.detail;
  const move = (offset: number) => {
    const key = ordered[(index + offset + ordered.length) % ordered.length].key;
    setSelection({ storageKey, key });
    saveStoredValue(storageKey, key);
  };

  return <footer ref={bar} className="workspace-team-bar" data-pane-open={paneOpen || undefined} aria-label="Workspace activity">
    {!paneOpen && !onlyDesignQuestions && ordered.length > 1 ? (
      <div className="workspace-team-bar-pager" role="group" aria-label={unreadable == null ? "Waiting requests" : "Workspace notices"}>
        <Button variant="ghost" aria-label="Previous request" onClick={() => move(-1)}>
          <span className="workspace-team-previous"><Icon name="chevron" /></span>
        </Button>
        <span>{index + 1} of {ordered.length}</span>
        <Button variant="ghost" aria-label="Next request" onClick={() => move(1)}><Icon name="chevron" /></Button>
      </div>
    ) : null}
    <div className="workspace-team-bar-notice">
      {paneOpen ? null : entry !== undefined && "notice" in entry ? entry.notice : entry === undefined || onlyDesignQuestions ? (
        <div className="workspace-team-bar-copy" aria-live="polite">
          <TeamEntryTitle title={restingAgent?.title ?? "No agent is waiting"} agentState={restingAgent?.agentState} />
          {restingDetail === undefined ? null : <span className="workspace-team-bar-detail">{restingDetail}</span>}
        </div>
      ) : <>
        <div className="workspace-team-bar-copy" aria-live="polite">
          <Icon name="warn" />
          <TeamEntryTitle title={entry.title} />
          {entry.status === undefined ? null : <Badge variant={entry.status.variant}>{entry.status.text}</Badge>}
        </div>
        <div className="workspace-team-bar-message">
          {entry.detail === undefined && entry.waitingSince === undefined ? null : (
            <span className="workspace-team-bar-detail"><WaitingDetail entry={entry} /></span>
          )}
          <TeamEntryAction entry={entry} weight={stageHasPrimaryAction ? "secondary" : "primary"} />
        </div>
      </>}
    </div>
    <div className="workspace-team-bar-actions">
      {newMessages ? <Button id="highbay-news-toggle" onClick={onOpenMessages}>
        <span className="workspace-team-indicator" aria-hidden="true" data-unread />New messages
      </Button> : null}
      <div className="workspace-team-toggle" data-attention={count > 0 || undefined}>
        <Button id="highbay-team-toggle" data-has-requests={count > 0 || undefined} ref={teamButton} aria-controls={teamOpen ? teamPanelID : undefined} aria-expanded={teamOpen} onClick={onToggleTeam}>
          {toggleLabel}<span className="workspace-team-caret" data-open={teamOpen || undefined}><Icon name="caret" /></span>
        </Button>
      </div>
    </div>
  </footer>;
}

// measureTeamBar reserves the rendered bar, including wrapped phone content,
// before another workspace view scrolls its focused content into view.
function measureTeamBar(bar: HTMLElement) {
  bar.ownerDocument.body.style.setProperty("--workspace-team-clearance", `${bar.offsetHeight}px`);
}

// TeamPanel keeps waiting requests and active agents in place while it is
// open. DetailPane restores focus to the opener or the caller's fallback.
export function TeamPanel({ waiting, agents, unreadable, returnTo, returnFocusTo, fallbackFocusTo,
  onClose, onOpenActivity }: TeamPanelProps) {
  const waitingRows = useOpenListOrder(true, orderTeamRequests(waiting), (entry) => entry.key);
  const activeRows = useOpenListOrder(true, selectTeamAgents(agents).active, (agent) => agent.key);
  return <div id={teamPanelID}>
    <DetailPane place="side" title="Team" returnTo={returnTo} returnFocusTo={returnFocusTo}
      fallbackFocusTo={fallbackFocusTo} onClose={onClose}>
      <div className="workspace-team-content">
        {unreadable}
        {waitingRows.length > 0 ? <TeamEntries heading={`Needs you (${waiting.length})`} entries={waitingRows} tone="waiting" /> : null}
        {activeRows.length > 0 ? <TeamEntries heading="Active" entries={activeRows} tone="active" /> : null}
        <LinkButton variant="text" onClick={(event) => onOpenActivity(event.currentTarget)}>All activity</LinkButton>
      </div>
    </DetailPane>
  </div>;
}

function TeamEntries({ heading, entries, tone }: {
  heading: string;
  entries: readonly (TeamEntry & { agentState?: TeamAgentState })[];
  tone: "waiting" | "active";
}) {
  const headingID = React.useId();
  const waiting = tone === "waiting";
  const primary = entries.find((entry) => entry.action !== undefined && entry.shownOn !== "design_question");
  return <section className="workspace-team-section" aria-labelledby={headingID} data-tone={tone}>
    <h3 id={headingID}>{heading}</h3>
    <ul className="workspace-team-entries">
      {entries.map((entry) => <li className="workspace-team-entry" key={entry.key}>
        <div className="workspace-team-entry-heading">
          <TeamEntryTitle title={entry.title} agentState={entry.agentState} />
          {entry.status === undefined ? null : <Badge variant={entry.status.variant}>{entry.status.panelText ?? entry.status.text}</Badge>}
          {waiting ? null : entry.menu}
        </div>
        {entry.detail === undefined && entry.waitingSince === undefined ? null : <p className="workspace-team-entry-detail">
          <WaitingDetail entry={entry} />
        </p>}
        {entry.action === undefined && entry.shownOn !== "design_question" && (!waiting || entry.menu == null) ? null : <div className="workspace-team-entry-actions">
          <TeamEntryAction entry={entry} weight={entry === primary ? "primary" : "secondary"} />
          {waiting && entry.menu != null ? <span className="workspace-team-entry-menu">{entry.menu}</span> : null}
        </div>}
      </li>)}
    </ul>
  </section>;
}

// WaitingDetail adds the observed time to the request's description.
function WaitingDetail({ entry }: { entry: TeamEntry }) {
  return <>
    {entry.detail === undefined ? null : <span data-team-request-detail>{entry.detail}</span>}
    {entry.waitingSince === undefined ? null : `${entry.detail === undefined ? "Waiting" : " · waiting"} since ${entry.waitingSince}`}
  </>;
}

function TeamEntryAction({ entry, weight }: { entry: TeamEntry; weight: TeamActionWeight }) {
  return entry.shownOn === "design_question"
    ? <span className="workspace-team-entry-location">Shown on Design</span>
    : entry.action?.(weight);
}

function TeamEntryTitle({ title, agentState }: { title: string; agentState?: TeamAgentState }) {
  return <span className="workspace-team-entry-title">
    {agentState === undefined ? null : <span className="workspace-team-indicator" aria-hidden="true" data-state={agentState} />}
    {title}
  </span>;
}
