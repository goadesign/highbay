// The Agents panel shows the same observed activity in its summary and Activity tab.
import React, { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import type { ProgressMilestone, ProgressStep } from "../types";
import { useFocusOnRemoval } from "./focus-on-removal";
import { Icon } from "./icon";
import { animateLiveLayout, finishLiveLayout } from "./motion";
import { Alert, Button, LinkButton } from "./primitives";

const useIsomorphicLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;

export interface ActivityPanelAction {
  label: string;
  disabled?: boolean;
  onClick: React.MouseEventHandler<HTMLButtonElement>;
}

export interface ActivityPanelRow {
  title: string;
  updateID?: string;
  detail: string;
  tone: "working" | "unconfirmed" | "queued" | "you" | "stopped" | "done" | "idle";
  announcement: string;
  action?: ActivityPanelAction & { compact?: { verb: string; subject: string } };
}

// AgentsBeacon is the Agents box's dot: attention while an agent waits on
// the person, working while a Highbay-managed agent does live work.
export type AgentsBeacon = "attention" | "working" | "idle";

export interface ActivityPanelRole {
  handle: string;
  updateID?: string;
  title: string;
  subject?: React.ReactNode;
  onOpen?: React.MouseEventHandler<HTMLButtonElement>;
  onBack?: () => void;
  questions?: React.ReactNode;
  summary?: string;
  status?: ActivityPanelRow["tone"];
  stateDetail?: string;
  checklistStatus?: string;
  working?: boolean;
  // Settled marks a role carrying only completed rows: it has finished
  // its work, so leaving the panel later is completion, not lost work.
  settled?: boolean;
  error?: string | null;
  notice?: string;
  steps?: readonly ProgressStep[];
  milestones?: readonly ProgressMilestone[];
  composer?: React.ReactNode;
  primaryAction?: string;
  actions?: readonly (ActivityPanelAction & { id: string })[];
}

export interface ActivityPanelCard {
  subjectID: string;
  title?: string;
  role: ActivityPanelRole;
  // Unset for a standalone card. The activity list can emphasize one card's action.
  emphasize?: boolean;
}

// rowOffsets records where each agent's row starts along the direction the
// panel lists them: top to bottom in a narrow panel, side by side in a wide one.
function rowOffsets(viewport: HTMLDivElement, vertical: boolean): Map<HTMLElement, number> {
  const offsets = new Map<HTMLElement, number>();
  for (const row of viewport.querySelectorAll<HTMLElement>("[data-activity-role]")) {
    offsets.set(row, vertical ? row.offsetTop : row.offsetLeft);
  }
  return offsets;
}

// workingRowsBelow returns the working roles whose names are below the
// scroll viewport. The footer disappears if its own height would reveal them.
function workingRowsBelow(viewport: HTMLDivElement, footerHeight: number): HTMLElement[] {
  const bottom = viewport.scrollTop + viewport.clientHeight;
  const hidden: HTMLElement[] = [];
  let overflows = false;
  for (const role of viewport.querySelectorAll<HTMLElement>("[data-activity-working]")) {
    const title = role.querySelector<HTMLElement>(".activity-panel-role-title");
    if (title === null) continue;
    // A translating role becomes its title's offset parent. Keep the title
    // in scroll-area coordinates before comparing it with the visible edge.
    const top = activityTitleTop(viewport, title);
    if (top < bottom - 1) continue;
    hidden.push(role);
    if (top >= bottom + footerHeight - 1) overflows = true;
  }
  return overflows ? hidden : [];
}

// activityTitleTop locates a title in the scrolling viewport during a row move.
function activityTitleTop(viewport: HTMLElement, title: HTMLElement): number {
  let top = 0;
  for (let node: HTMLElement | null = title; node !== null && node !== viewport;) {
    top += node.offsetTop;
    node = node.offsetParent instanceof HTMLElement ? node.offsetParent : null;
  }
  return top;
}

// keepFocusedActionVisible preserves the reader's position when a new row
// joins an earlier subject and returns that new row for the scroll cue.
function keepFocusedActionVisible(
  viewport: HTMLDivElement,
  before: ReadonlyMap<HTMLElement, number>,
  after: ReadonlyMap<HTMLElement, number>,
  previousScroll: number,
  vertical: boolean,
): HTMLElement | undefined {
  const action = document.activeElement;
  const role = action?.closest<HTMLElement>("[data-activity-role]");
  if (action === null || role === null || role === undefined) return;
  const previous = before.get(role);
  const current = after.get(role);
  if (previous === undefined || current === undefined || current <= previous) return;
  const subject = role.dataset.activitySubject;
  const addedAbove = Array.from(after).find(([item, top]) =>
    top < current && item.dataset.activitySubject !== subject && !before.has(item));
  if (addedAbove === undefined) return;
  const movement = current - previous;
  const bounds = action.getBoundingClientRect();
  const view = viewport.getBoundingClientRect();
  const previousStart = vertical ? bounds.top - view.top + viewport.scrollTop - movement - previousScroll
    : bounds.left - view.left + viewport.scrollLeft - movement - previousScroll;
  if (previousStart < 0 || previousStart + (vertical ? bounds.height : bounds.width) > (vertical ? viewport.clientHeight : viewport.clientWidth)) return;
  if (vertical) viewport.scrollTop = previousScroll + movement;
  else viewport.scrollLeft = previousScroll + movement;
  return addedAbove[0];
}

// AgentsBox is the one entry to the Agents panel while it is closed: a
// permanent box at the bottom right, the bottom bar on a phone. Its main part
// opens the panel; it reads "Agents" over the most urgent unfinished item, or
// just "Agents" when nothing is unfinished. The item's action and "New messages"
// (posts the person hasn't read in Project channel) follow it.
// Its dot is the beacon: it pulses while managed agents work and turns to
// attention while one waits on the person.
// The box owns its height: it publishes the measured height as
// --workspace-activity-h on the workspace root (updated on resize, removed
// on unmount), the same way the Agents dock publishes --workspace-dock-h
// (dock.tsx). Panes and the stage's end margin read the published value; the
// stylesheet's rest height on body is their pre-measurement fallback and
// sets body's scroll padding, since body scrolls while the box shows.
export function AgentsBox({
  row, beacon, onOpen, onNewMessages,
}: {
  row: ActivityPanelRow | undefined;
  beacon: AgentsBeacon;
  onOpen: (trigger: HTMLButtonElement) => void;
  onNewMessages?: (trigger: HTMLButtonElement) => void;
}) {
  const panelRef = useRef<HTMLElement | null>(null);
  useIsomorphicLayoutEffect(() => {
    const panel = panelRef.current;
    const host = panel?.parentElement;
    if (panel === null || host === null || host === undefined) return () => {};
    const publish = () => {
      const height = panel.offsetHeight;
      if (height > 0) host.style.setProperty("--workspace-activity-h", `${height}px`);
      else host.style.removeProperty("--workspace-activity-h");
    };
    publish();
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(publish);
    observer?.observe(panel);
    return () => {
      observer?.disconnect();
      host.style.removeProperty("--workspace-activity-h");
    };
  }, []);
  const compact = row?.action?.compact;
  return (
    <section ref={panelRef} className="workspace-activity-panel" aria-label="Agents" data-tone={row?.tone ?? "idle"}
      data-quiet={row === undefined || undefined}>
      <div className="activity-panel-header" data-activity-update={row?.updateID}
        data-row-action={row?.action !== undefined || undefined}
        data-compact-action={compact !== undefined || undefined}>
        <Button id="highbay-agents-toggle" variant="ghost" aria-expanded={false}
          aria-describedby={beacon === "idle" ? undefined : "highbay-agents-status"}
          onClick={(event) => onOpen(event.currentTarget)}>
          <span className="activity-panel-dot" aria-hidden="true" data-beacon={beacon === "idle" ? undefined : beacon}
            data-tone={row?.tone ?? "idle"} />
          {row === undefined ? <span className="activity-panel-name">Agents</span> : (
            <span className="activity-panel-text">
              <span className="activity-panel-name">Agents</span>
              <span className="activity-panel-line">
                <strong id="highbay-agents-subject">{row.title}</strong>
                {row.detail === "" ? null : <>
                  {" "}<span className="activity-panel-separator">·</span>{" "}
                  {compact === undefined ? row.detail : <span>{row.detail}</span>}
                </>}
              </span>
            </span>
          )}
          <Icon name="caret" />
        </Button>
        {row?.action === undefined ? null : (
          <Button variant="secondary" disabled={row.action.disabled} onClick={row.action.onClick}
            aria-label={compact === undefined ? undefined : row.action.label}
            aria-describedby={compact === undefined ? "highbay-agents-subject" : undefined}>
            {compact === undefined ? row.action.label : (
              <span className="activity-panel-compact-action" aria-hidden="true">
                {compact.verb} <span>{compact.subject}</span>
              </span>
            )}
          </Button>
        )}
        {beacon === "idle" ? null : (
          <span id="highbay-agents-status" className="highbay-visually-hidden">
            {beacon === "attention" ? "Needs attention" : "Agents are working"}
          </span>
        )}
        {onNewMessages === undefined ? null : (
          <Button id="highbay-news-toggle" variant="secondary" data-news
            onClick={(event) => onNewMessages(event.currentTarget)}>
            <Icon name="message" />
            <span className="activity-panel-news-label">New messages</span>
          </Button>
        )}
      </div>
    </section>
  );
}

// ActivityDetails remains mounted across tab switches, preserving the reading
// position and the exact role action a person used to open a message.
export function ActivityDetails({
  active, hidden, cards, intro, stageWorkMessage, focusHandle, focusSubjectID, onFocusHandled, terminalEntry,
}: {
  active: boolean;
  hidden: boolean;
  cards: readonly ActivityPanelCard[];
  intro?: React.ReactNode;
  stageWorkMessage?: string;
  focusHandle: string | null;
  focusSubjectID?: string;
  onFocusHandled: () => void;
  terminalEntry?: React.ReactNode;
}) {
  const details = useId();
  const list = useRef<HTMLDivElement>(null);
  const recoverFocus = useFocusOnRemoval(list);
  const overflowFooter = useRef<HTMLDivElement>(null);
  const moreWorkingButton = useRef<HTMLButtonElement>(null);
  const arrivalAboveButton = useRef<HTMLButtonElement>(null);
  const arrivalAbove = useRef<HTMLElement | undefined>(undefined);
  const [aboveLabel, setAboveLabel] = useState<string>();
  const [moreWorking, setMoreWorking] = useState<string | null>(null);
  const rowPositions = useRef(new Map<HTMLElement, number>());
  const scroll = useRef({ top: 0, left: 0 });

  // measureWorkingRows names the working agents below the visible ones and
  // the arrival above them. Only a panel that lists agents top to bottom can
  // hold either (activity-panel.css); side by side every card starts in view,
  // so the cues clear whatever the window's width.
  const measureWorkingRows = useCallback((viewport: HTMLDivElement) => {
    const vertical = window.getComputedStyle(viewport).gridAutoFlow !== "column";
    const rows = vertical ? workingRowsBelow(viewport, overflowFooter.current?.offsetHeight ?? 0) : [];
    const name = rows[0]?.querySelector(".activity-panel-role-title > strong")?.textContent;
    const label = rows.length === 0 ? null
      : rows.length === 1 && name ? `${name} below` : `${rows.length} agents below`;
    if (label === null && document.activeElement === moreWorkingButton.current) {
      viewport.focus({ preventScroll: true });
    }
    setMoreWorking(label);
    const arrival = arrivalAbove.current;
    const title = arrival?.querySelector<HTMLElement>(".activity-panel-role-title");
    const nameAbove = title?.querySelector("strong")?.textContent;
    if (arrival !== undefined && viewport.contains(arrival) && title != null &&
        activityTitleTop(viewport, title) < viewport.scrollTop - 1) {
      setAboveLabel(nameAbove ? `${nameAbove} above` : "New activity above");
    } else {
      arrivalAbove.current = undefined;
      setAboveLabel(undefined);
      if (document.activeElement === arrivalAboveButton.current) viewport.focus({ preventScroll: true });
    }
  }, []);

  useIsomorphicLayoutEffect(() => {
    const viewport = list.current;
    if (!active || viewport === null) return;
    viewport.scrollTop = scroll.current.top;
    viewport.scrollLeft = scroll.current.left;
  }, [active]);

  useIsomorphicLayoutEffect(() => {
    const viewport = list.current;
    const focus = document.activeElement;
    if (!active || aboveLabel === undefined || viewport === null || focus === null || !viewport.contains(focus)) return;
    // The jump control takes room below the reader. Move only far enough
    // to keep the focused action reachable after the new footer appears.
    const clipped = focus.getBoundingClientRect().bottom - viewport.getBoundingClientRect().bottom;
    if (clipped > 0) viewport.scrollTop += Math.ceil(clipped) + 1;
  }, [active, aboveLabel]);

  useIsomorphicLayoutEffect(() => {
    const viewport = list.current;
    if (!active || viewport === null || viewport.getClientRects().length === 0) return;
    const before = rowPositions.current;
    // A narrow panel lists agents top to bottom (activity-panel.css); a wide
    // one lays them side by side, so rows move along that direction.
    const vertical = window.getComputedStyle(viewport).gridAutoFlow !== "column";
    const after = rowOffsets(viewport, vertical);
    rowPositions.current = after;
    const arrival = focusHandle ? undefined
      : keepFocusedActionVisible(viewport, before, after, vertical ? scroll.current.top : scroll.current.left, vertical);
    if (vertical && arrival !== undefined) arrivalAbove.current = arrival;
    if (focusHandle || arrival !== undefined) finishLiveLayout(viewport);
    else animateLiveLayout(before, after, viewport, "--dur-short", "--ease-standard", vertical ? "y" : "x");
    scroll.current = { top: viewport.scrollTop, left: viewport.scrollLeft };
  }, [active, cards, focusHandle]);

  useIsomorphicLayoutEffect(() => {
    const viewport = list.current;
    if (!active || viewport === null) return;
    const measure = () => measureWorkingRows(viewport);
    // Larger text or a resized window moves rows without an update. Record
    // where they are now, so the next update slides only the rows it moved.
    // A hidden panel keeps its last positions.
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(() => {
      if (viewport.getClientRects().length > 0) {
        rowPositions.current = rowOffsets(viewport, window.getComputedStyle(viewport).gridAutoFlow !== "column");
      }
      measure();
    });
    observer?.observe(viewport);
    for (const group of viewport.children) observer?.observe(group);
    measure();
    return () => observer?.disconnect();
  }, [active, cards, measureWorkingRows]);

  useEffect(() => {
    if (!active || !focusHandle) return;
    const frame = window.requestAnimationFrame(() => {
      const viewport = list.current;
      if (viewport === null) return;
      const roles = viewport.querySelectorAll<HTMLElement>("[data-activity-role]");
      const role = Array.from(roles).find((element) => element.dataset.activityRole === focusHandle &&
        (focusSubjectID === undefined || element.dataset.activitySubject === focusSubjectID));
      if (role !== undefined) {
        const destination = role.querySelector<HTMLElement>("[data-activity-recovery]:not(:disabled)") ?? role;
        finishLiveLayout(viewport);
        viewport.scrollTop = role.offsetTop;
        viewport.scrollLeft = role.offsetLeft;
        destination.focus({ preventScroll: true });
      }
      onFocusHandled();
    });
    return () => window.cancelAnimationFrame(frame);
  }, [active, focusHandle, focusSubjectID, onFocusHandled]);

  function focusRow(row: HTMLElement | undefined) {
    const viewport = list.current;
    if (viewport === null || row === undefined) return;
    finishLiveLayout(viewport);
    viewport.scrollTop = row.offsetTop;
    row.focus({ preventScroll: true });
    measureWorkingRows(viewport);
  }

  return (
    <div className="activity-panel-content" hidden={hidden}>
      <div className="activity-panel-details" id={details} ref={list} tabIndex={-1}
        onScroll={(event) => {
          if (!active) return;
          const viewport = event.currentTarget;
          scroll.current = { top: viewport.scrollTop, left: viewport.scrollLeft };
          measureWorkingRows(viewport);
        }}>
        {intro}
        {cards.length === 0 && intro === undefined
          ? <p className="activity-panel-empty">{stageWorkMessage ?? "No activity to show."}</p> : null}
        {cards.map(card => <ActivityCard key={JSON.stringify([card.subjectID, card.role.handle])} cardRef={recoverFocus} {...card} />)}
        {terminalEntry === undefined ? null : <div className="activity-panel-terminal-entry">{terminalEntry}</div>}
      </div>
      {aboveLabel === undefined ? null : (
        <div className="activity-panel-overflow">
          <Button ref={arrivalAboveButton} variant="secondary" aria-controls={details} data-activity-above=""
            onClick={() => focusRow(arrivalAbove.current)}>
            {aboveLabel} <Icon name="arrow" />
          </Button>
        </div>
      )}
      {moreWorking === null ? null : (
        <div ref={overflowFooter} className="activity-panel-overflow ui-scroll-jump">
          <Button ref={moreWorkingButton} variant="secondary" aria-controls={details}
            onClick={() => {
              const viewport = list.current;
              if (viewport !== null) focusRow(workingRowsBelow(viewport, overflowFooter.current?.offsetHeight ?? 0)[0]);
            }}>
            {moreWorking} <Icon name="arrow" />
          </Button>
        </div>
      )}
    </div>
  );
}

// ActivityCard keeps the role and its recovery actions together when its subject changes.
function ActivityCard({ subjectID, title, role, emphasize = true, cardRef }: ActivityPanelCard & {
  cardRef?: React.RefCallback<HTMLElement>;
}) {
  const steps = role.steps ?? [];
  const milestones = role.milestones ?? [];
  const inProgress = steps.findIndex(step => step.status === "in_progress");
  const done = steps.filter(step => step.status === "done").length;
  const current = inProgress >= 0 ? inProgress : Math.min(done, steps.length - 1);
  const first = Math.max(0, Math.min(current - 1, steps.length - 3));
  // A checklist that is live or labeled replaces the summary and its detail.
  const besideChecklist = steps.length > 0 && (role.working || role.checklistStatus !== undefined);
  return (
    <section ref={cardRef} className="activity-panel-role" data-activity-subject={subjectID} data-activity-role={role.handle} data-status={role.status}
      data-activity-update={role.updateID} data-activity-working={role.working || undefined}
      data-settled={role.settled ? "true" : undefined} tabIndex={-1} aria-label={role.title}>
      <p className="activity-panel-role-title">
        <strong>{role.onOpen === undefined ? role.title : <LinkButton variant="text"
          onClick={role.onOpen}>{role.title}</LinkButton>}</strong>
        {role.subject ?? (title === undefined ? null : <span title={title}>{title}</span>)}
        {!besideChecklist ? null : <span className="activity-panel-step-count"
          data-checklist-status={role.checklistStatus !== undefined || undefined}>
          {role.checklistStatus ?? `${inProgress >= 0 ? inProgress + 1 : done} of ${steps.length} steps`}
        </span>}
        {role.onBack === undefined ? null : <LinkButton variant="text" data-activity-back="" onClick={role.onBack}>All activity</LinkButton>}
      </p>
      {role.questions}
      <div className="activity-panel-work" data-composing={role.composer !== undefined || undefined}>
        {role.summary === undefined || besideChecklist ? null : (
          <p className="activity-panel-state" data-agent={role.status !== undefined || undefined}>
            {role.summary}
            {role.stateDetail === undefined || besideChecklist ? null : <span>{role.stateDetail}</span>}
          </p>
        )}
        {role.error ? <p className="workspace-error" role="alert">{role.error}</p> : null}
        {role.notice === undefined ? null : <Alert variant="warning" role="status">{role.notice}</Alert>}
        {steps.length === 0 ? null : (
          <ol className="activity-panel-checklist" data-reported="" data-compact={steps.length > 6 || undefined}>
            {steps.map((step, index) => (
              <li key={index} data-state={step.status} data-current={index === current || undefined}
                data-near-current={index >= first && index < first + 3 || undefined}>
                <span className="activity-panel-step-mark" aria-hidden="true">
                  {step.status === "done" ? <Icon name="check" /> : null}
                </span>
                <span className="highbay-visually-hidden">
                  {step.status === "done" ? "Done. " : step.status === "in_progress" ? "In progress. " : "To do. "}
                </span>
                <span>{step.title}{step.detail === undefined ? null : <small>{step.detail}</small>}</span>
              </li>
            ))}
          </ol>
        )}
        {milestones.length === 0 ? null : (
          <ol className="activity-panel-checklist">
            {milestones.map((milestone, index) => (
              <li key={index} data-state={milestone.status} data-milestone={milestone.kind}>
                <span className="activity-panel-step-mark" aria-hidden="true">
                  {milestone.status === "done" ? <Icon name="check" />
                    : milestone.status === "failed" ? <Icon name="close" /> : null}
                </span>
                <span className="highbay-visually-hidden">
                  {milestone.status === "done" ? "Done. " : milestone.status === "in_progress" ? "In progress. " : "Failed. "}
                </span>
                <span>{milestone.title}{milestone.detail === undefined ? null : <small>{milestone.detail}</small>}</span>
              </li>
            ))}
          </ol>
        )}
      </div>
      {role.actions === undefined || role.actions.length === 0 ? null : (
        <div className="activity-panel-actions" hidden={role.composer !== undefined}>
          {role.actions.map((action) => (
            <Button key={action.id} variant={emphasize && action.id === role.primaryAction
              ? "primary" : action.id === "terminal" ? "ghost" : "secondary"}
              disabled={action.disabled} onClick={action.onClick} data-activity-compose={action.id === "message" ? "" : undefined}
              data-activity-recovery={action.id === role.primaryAction ? "" : undefined}>
              {action.label}
            </Button>
          ))}
        </div>
      )}
      {role.composer}
    </section>
  );
}
