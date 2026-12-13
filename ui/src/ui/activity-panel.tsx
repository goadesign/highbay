// The workspace shell uses one fixed panel for observed work and recovery.
import React, { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import type { ProgressMilestone, ProgressStep } from "../types";
import { Icon } from "./icon";
import { animateLiveLayout, finishLiveLayout } from "./motion";
import { Button, LinkButton } from "./primitives";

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
  count?: string;
  tone: "working" | "queued" | "you" | "stopped" | "done";
  announcement: string;
  action?: ActivityPanelAction;
}

export interface ActivityPanelRole {
  handle: string;
  updateID?: string;
  title: string;
  summary?: string;
  working?: boolean;
  // Settled marks a role carrying only completed rows: it has finished
  // its work, so leaving the panel later is completion, not lost work.
  settled?: boolean;
  error?: string | null;
  steps?: readonly ProgressStep[];
  milestones?: readonly ProgressMilestone[];
  messages?: ActivityPanelAction;
  actions?: readonly (ActivityPanelAction & { id: string })[];
}

export interface ActivityPanelGroup {
  id: string;
  title?: string;
  roles: readonly ActivityPanelRole[];
}

interface ActivityPanelProps {
  row: ActivityPanelRow | undefined;
  groups: readonly ActivityPanelGroup[];
  expanded: boolean;
  focusHandle?: string | null;
  onFocusHandled?: () => void;
  onToggle: () => void;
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
    const top = activityTitleTop(role, title);
    if (top < bottom - 1) continue;
    hidden.push(role);
    if (top >= bottom + footerHeight - 1) overflows = true;
  }
  return overflows ? hidden : [];
}

// activityTitleTop locates a title in the scrolling viewport during a row move.
function activityTitleTop(role: HTMLElement, title: HTMLElement): number {
  return title.offsetTop + (title.offsetParent === role ? role.offsetTop : 0);
}

// keepFocusedActionVisible preserves the reader's position when a new row
// joins an earlier subject and returns that new row for the scroll cue.
function keepFocusedActionVisible(
  viewport: HTMLDivElement,
  before: ReadonlyMap<HTMLElement, number>,
  after: ReadonlyMap<HTMLElement, number>,
  previousScroll: number,
): HTMLElement | undefined {
  const action = document.activeElement;
  const role = action?.closest<HTMLElement>("[data-activity-role]");
  if (action === null || role === null || role === undefined) return;
  const previous = before.get(role);
  const current = after.get(role);
  if (previous === undefined || current === undefined || current <= previous) return;
  const addedAbove = Array.from(after).find(([item, top]) =>
    top < current && item.parentElement !== role.parentElement && !before.has(item));
  if (addedAbove === undefined) return;
  const movement = current - previous;
  const bounds = action.getBoundingClientRect();
  const previousTop = bounds.top - viewport.getBoundingClientRect().top + viewport.scrollTop - movement - previousScroll;
  if (previousTop < 0 || previousTop + bounds.height > viewport.clientHeight) return;
  viewport.scrollTop = previousScroll + movement;
  return addedAbove[0];
}

// ActivityPanel keeps the same disclosure and adjacent action on desktop and
// phone. Opening it makes room beside the stage on wide screens and docks in
// flow on phones, so the stage's primary action and edited field stay clear;
// rows arriving while it stays open never move the stage.
export function ActivityPanel({ row, groups, expanded: requestedExpanded, focusHandle, onFocusHandled, onToggle }: ActivityPanelProps) {
  const [subject] = groups;
  const first = subject?.roles[0];
  const summaryOnly = focusHandle == null && row !== undefined && first !== undefined &&
    groups.length === 1 && subject.title === undefined && subject.roles.length === 1 &&
    first.title === row.title && (first.summary ?? "") === row.detail &&
    !first.error && !first.steps?.length && !first.messages && !first.actions?.length;
  const expanded = requestedExpanded && !summaryOnly;
  const details = useId();
  const disclosure = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const overflowFooter = useRef<HTMLDivElement>(null);
  const moreWorkingButton = useRef<HTMLButtonElement>(null);
  const arrivalAboveButton = useRef<HTMLButtonElement>(null);
  const arrivalAbove = useRef<HTMLElement | undefined>(undefined);
  const [aboveLabel, setAboveLabel] = useState<string>();
  const [moreWorking, setMoreWorking] = useState<string | null>(null);
  const rowPositions = useRef(new Map<HTMLElement, number>());
  const scrollPosition = useRef(0);
  const shown = row !== undefined;
  const measureMoreWorking = useCallback((viewport: HTMLDivElement) => {
    const rows = workingRowsBelow(viewport, overflowFooter.current?.offsetHeight ?? 0);
    const name = rows[0]?.querySelector(".activity-panel-role-title > strong")?.textContent;
    const label = rows.length === 0 ? null
      : rows.length === 1 && name ? `${name} below` : `${rows.length} agents below`;
    if (label === null && document.activeElement === moreWorkingButton.current) {
      disclosure.current?.focus({ preventScroll: true });
    }
    setMoreWorking(label);
    const arrival = arrivalAbove.current;
    const title = arrival?.querySelector<HTMLElement>(".activity-panel-role-title");
    const nameAbove = title?.querySelector("strong")?.textContent;
    if (arrival !== undefined && viewport.contains(arrival) && title != null &&
        activityTitleTop(arrival, title) < viewport.scrollTop - 1) {
      setAboveLabel(nameAbove ? `${nameAbove} above` : "New activity above");
    } else {
      arrivalAbove.current = undefined;
      setAboveLabel(undefined);
      if (document.activeElement === arrivalAboveButton.current) {
        disclosure.current?.focus({ preventScroll: true });
      }
    }
  }, []);
  useIsomorphicLayoutEffect(() => {
    const section = panel.current;
    const host = section?.parentElement;
    if (section === null || host === undefined || host === null) return;
    // Later rows scroll within the opening height. When rows leave, the panel
    // shrinks to fit and the stage's end clearance follows its measured height.
    const measure = () => {
      const height = section.offsetHeight;
      if (expanded && height > 0 && section.style.getPropertyValue("--activity-opening-height") === "") {
        section.style.setProperty("--activity-opening-height", `${height}px`);
      }
      host.style.setProperty("--workspace-activity-h", `${height}px`);
    };
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(section);
    measure();
    return () => {
      observer?.disconnect();
      section.style.removeProperty("--activity-opening-height");
      host.style.removeProperty("--workspace-activity-h");
    };
  }, [shown, expanded]);
  // Opening or closing the panel reserves or releases the stage column's room
  // (frame.css); animate exactly that move, and only when the person's own
  // open request flips. The visual expansion also collapses to a summary
  // strip while loads settle; following that flicker would move the stage
  // on agent activity, so the reserve, the phone sheet docking, and this
  // animation all follow the requested open instead. The marker rendered
  // below holds that state across the section's own unmount between load
  // rounds, so load-round flicker never engages or releases the reserve.
  // Before activity has ever appeared this session the marker stays off:
  // the section (and its close control) does not render without a row, so
  // reserving beside empty space would narrow the stage for a panel the
  // person cannot dismiss. Once a row has appeared, the reserve holds for
  // the rest of the session until the person's own close.
  // The phone sheet also changes which element scrolls (in flow vs the
  // document), so toggles and phone-width crossings hand the reading offset
  // between the document and the stage and clear the side they leave: a
  // retained stage scroll offset would otherwise resurface later whenever
  // the stage becomes a scrollport again (for example when the dock opens).
  const [seenRow, setSeenRow] = useState(row !== undefined);
  useEffect(() => {
    if (row !== undefined && !seenRow) setSeenRow(true);
  }, [row, seenRow]);
  const reserveHeld = requestedExpanded && (row !== undefined || seenRow);
  const previousStage = useRef<{ expanded: boolean; left: number } | undefined>(undefined);
  const stageScroll = useRef<{ mainScroll: number; docScroll: number; mainTop: number } | undefined>(undefined);
  const reservedRef = useRef(reserveHeld);
  const readStageScroll = (main: HTMLElement) => ({
    mainScroll: main.scrollTop,
    docScroll: document.scrollingElement?.scrollTop ?? 0,
    mainTop: main.getBoundingClientRect().top,
  });
  const handOffReadingOffset = (main: HTMLElement, toStageScrollport: boolean) => {
    const snapshot = stageScroll.current;
    if (snapshot === undefined) return;
    if (toStageScrollport) {
      if (snapshot.docScroll > 0) main.scrollTop = Math.max(0, -snapshot.mainTop);
      if (document.scrollingElement !== null) document.scrollingElement.scrollTop = 0;
    } else {
      if (snapshot.mainScroll > 0 && document.scrollingElement !== null) {
        document.scrollingElement.scrollTop = Math.max(0, snapshot.mainTop + snapshot.mainScroll);
      }
      main.scrollTop = 0;
    }
    stageScroll.current = readStageScroll(main);
  };
  useEffect(() => {
    if (!shown) return;
    const narrow = window.matchMedia("(max-width: 600px)");
    const track = (event?: Event) => {
      if (!narrow.matches) return;
      const main = panel.current?.parentElement?.querySelector<HTMLElement>(":scope > main");
      if (main === null || main === undefined) return;
      if (event !== undefined && event.target !== document && event.target !== main) return;
      stageScroll.current = readStageScroll(main);
    };
    track();
    document.addEventListener("scroll", track, { capture: true, passive: true });
    const onWidthChange = () => {
      if (!reservedRef.current) return;
      const main = panel.current?.parentElement?.querySelector<HTMLElement>(":scope > main");
      if (main === null || main === undefined) return;
      track();
      handOffReadingOffset(main, narrow.matches);
    };
    narrow.addEventListener("change", onWidthChange);
    return () => {
      document.removeEventListener("scroll", track, { capture: true });
      narrow.removeEventListener("change", onWidthChange);
    };
  }, [shown]);
  useIsomorphicLayoutEffect(() => {
    reservedRef.current = reserveHeld;
    const main = panel.current?.parentElement?.querySelector<HTMLElement>(":scope > main");
    if (main === null || main === undefined) return;
    const previous = previousStage.current;
    if (previous !== undefined && previous.expanded !== reserveHeld &&
        window.matchMedia("(max-width: 600px)").matches) {
      handOffReadingOffset(main, reserveHeld);
    }
    const settled = main.getBoundingClientRect();
    previousStage.current = { expanded: reserveHeld, left: settled.left };
    if (window.matchMedia("(max-width: 600px)").matches) {
      stageScroll.current = readStageScroll(main);
    }
    if (previous === undefined || previous.expanded === reserveHeld || previous.left === settled.left) return;
    animateLiveLayout(new Map([[main, previous.left]]), new Map([[main, settled.left]]), main,
      "--dur-medium", "--ease-decel", "x");
  });
  useIsomorphicLayoutEffect(() => {
    const viewport = list.current;
    const before = rowPositions.current;
    const after = new Map<HTMLElement, number>();
    rowPositions.current = after;
    if (!expanded || viewport === null || viewport.getClientRects().length === 0) return;
    for (const item of viewport.querySelectorAll<HTMLElement>("[data-activity-role]")) {
      after.set(item, item.offsetTop);
    }
    const arrival = focusHandle ? undefined : keepFocusedActionVisible(viewport, before, after, scrollPosition.current);
    if (arrival !== undefined) arrivalAbove.current = arrival;
    if (focusHandle || arrival !== undefined) {
      finishLiveLayout(viewport);
    } else {
      animateLiveLayout(before, after, viewport, "--dur-short", "--ease-standard");
    }
    scrollPosition.current = viewport.scrollTop;
  }, [expanded, groups, focusHandle]);
  useIsomorphicLayoutEffect(() => {
    const viewport = list.current;
    if (!expanded || viewport === null) {
      arrivalAbove.current = undefined;
      setAboveLabel(undefined);
      setMoreWorking(null);
      return;
    }
    const measure = () => measureMoreWorking(viewport);
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(viewport);
    for (const group of viewport.children) observer?.observe(group);
    measure();
    return () => observer?.disconnect();
  }, [expanded, groups, measureMoreWorking]);
  useEffect(() => {
    if (!expanded || !focusHandle) return;
    const frame = window.requestAnimationFrame(() => {
      const roles = panel.current?.querySelectorAll<HTMLElement>("[data-activity-role]");
      const role = Array.from(roles ?? []).find((element) => element.dataset.activityRole === focusHandle);
      const action = role?.querySelector<HTMLElement>("[data-activity-recovery]:not(:disabled)");
      const destination = action ?? role ?? disclosure.current;
      if (destination !== null) {
        // Center the destination inside the panel's own scrolling list
        // only: scrollIntoView would also scroll the stage and the
        // document, which moves the page under the reader (and, with the
        // phone panel docked, scrolls the document the shell forbids).
        const viewport = list.current;
        if (viewport !== null && viewport.contains(destination)) {
          finishLiveLayout(viewport);
          viewport.scrollTop = Math.max(0,
            destination.offsetTop - (viewport.clientHeight - destination.offsetHeight) / 2);
        }
        destination.focus({ preventScroll: true });
      }
      onFocusHandled?.();
    });
    return () => window.cancelAnimationFrame(frame);
  }, [expanded, focusHandle, onFocusHandled]);
  const headline = row === undefined ? null : <>
    <span className="activity-panel-dot" aria-hidden="true" />
    <span className="activity-panel-line">
      <strong>{row.title}</strong>
      {row.detail === "" ? null : <> <span className="activity-panel-separator">·</span> {row.detail}</>}
    </span>
    {row.count === undefined ? null : <span className="activity-panel-count">{row.count}</span>}
  </>;
  return (
    <>
      <span className="highbay-visually-hidden" role="status">{row?.announcement}</span>
      <span data-activity-reserved={reserveHeld || undefined} hidden />
      {row === undefined ? null : (
        <section
          className="workspace-activity-panel"
          ref={panel}
          aria-label="Activity"
          data-expanded={expanded}
          data-reserved={reserveHeld || undefined}
          data-tone={row.tone}
          onKeyDown={(event) => {
            if (event.key !== "Escape" || !expanded) return;
            event.preventDefault();
            event.stopPropagation();
            onToggle();
            disclosure.current?.focus({ preventScroll: true });
          }}
        >
          <div className="activity-panel-header" data-activity-update={row.updateID}>
            {summaryOnly ? <p className="activity-panel-summary">{headline}</p> : (
              <Button variant="ghost" ref={disclosure} aria-expanded={expanded} aria-controls={details} onClick={onToggle}>
                {headline}<Icon name="caret" />
              </Button>
            )}
            {row.action === undefined || expanded ? null : (
              <Button variant="secondary" disabled={row.action.disabled} onClick={row.action.onClick}>
                {row.action.label}
              </Button>
            )}
            {!expanded || aboveLabel === undefined ? null : (
              <Button ref={arrivalAboveButton} variant="secondary" aria-controls={details} data-activity-above=""
                onClick={() => {
                  const viewport = list.current;
                  const arrived = arrivalAbove.current;
                  if (viewport === null || arrived === undefined) return;
                  finishLiveLayout(viewport);
                  viewport.scrollTop = arrived.offsetTop;
                  arrived.focus({ preventScroll: true });
                  measureMoreWorking(viewport);
                }}>
                {aboveLabel} <Icon name="arrow" />
              </Button>
            )}
          </div>
          {summaryOnly ? null : <div className="activity-panel-details" id={details} hidden={!expanded} ref={list}
            onScroll={(event) => {
              scrollPosition.current = event.currentTarget.scrollTop;
              measureMoreWorking(event.currentTarget);
            }}>
            {groups.map((group) => (
              <div className="activity-panel-group" key={group.id} data-activity-subject={group.id}>
                {group.title === undefined ? null : <h2 className="activity-panel-subject">{group.title}</h2>}
                {group.roles.map((role) => (
                  <div className="activity-panel-role" key={role.handle} data-activity-role={role.handle}
                    data-activity-update={role.updateID} data-activity-working={role.working || undefined}
                    data-settled={role.settled ? "true" : undefined} tabIndex={-1}>
                    <p className="activity-panel-role-title"><strong>{role.title}</strong>
                      {role.summary === undefined ? null : <span>{role.summary}</span>}
                    </p>
                    {role.error ? <p className="workspace-error" role="alert">{role.error}</p> : null}
                    {role.steps === undefined || role.steps.length === 0 ? null : (
                      <ol className="activity-panel-checklist">
                        {role.steps.map((step, index) => (
                          <li key={index} data-state={step.status}>
                            <span className="activity-panel-step-mark" aria-hidden="true">
                              {step.status === "done" ? <Icon name="check" /> : null}
                            </span>
                            <span className="highbay-visually-hidden">
                              {step.status === "done" ? "Done. " : step.status === "in_progress" ? "In progress. " : "To do. "}
                            </span>
                            <span>{step.title}
                              {step.detail === undefined ? null : <small>{step.detail}</small>}
                            </span>
                          </li>
                        ))}
                      </ol>
                    )}
                    {role.milestones === undefined || role.milestones.length === 0 ? null : (
                      <ol className="activity-panel-checklist">
                        {role.milestones.map((milestone, index) => (
                          <li key={index} data-state={milestone.status} data-milestone={milestone.kind}>
                            <span className="activity-panel-step-mark" aria-hidden="true">
                              {milestone.status === "done" ? <Icon name="check" />
                                : milestone.status === "failed" ? <Icon name="close" /> : null}
                            </span>
                            <span className="highbay-visually-hidden">
                              {milestone.status === "done" ? "Done. " : milestone.status === "in_progress" ? "In progress. " : "Failed. "}
                            </span>
                            <span>{milestone.title}
                              {milestone.detail === undefined ? null : <small>{milestone.detail}</small>}
                            </span>
                          </li>
                        ))}
                      </ol>
                    )}
                    {role.messages === undefined ? null : (
                      <div className="activity-panel-messages">
                        <LinkButton variant="text" onClick={role.messages.onClick}>
                          {role.messages.label}
                        </LinkButton>
                      </div>
                    )}
                    {role.actions === undefined || role.actions.length === 0 ? null : (
                      <div className="activity-panel-actions">
                        {role.actions.map((action) => (
                          <Button key={action.id} variant="secondary" disabled={action.disabled} onClick={action.onClick}
                            data-activity-recovery={action.id === "recovery" ? "" : undefined}>
                            {action.label}
                          </Button>
                        ))}
                      </div>
                    )}
                  </div>
                ))}
              </div>
            ))}
          </div>}
          {!expanded || moreWorking === null ? null : (
            <div ref={overflowFooter} className="activity-panel-overflow ui-scroll-jump">
                <Button ref={moreWorkingButton} variant="secondary" aria-controls={details}
                  onClick={() => {
                    const viewport = list.current;
                    if (viewport === null) return;
                    const first = workingRowsBelow(viewport, overflowFooter.current?.offsetHeight ?? 0)[0];
                    if (first === undefined) return;
                    finishLiveLayout(viewport);
                    viewport.scrollTop = first.offsetTop;
                    first.focus({ preventScroll: true });
                    measureMoreWorking(viewport);
                  }}>
                  {moreWorking} <Icon name="arrow" />
                </Button>
            </div>
          )}
        </section>
      )}
    </>
  );
}
