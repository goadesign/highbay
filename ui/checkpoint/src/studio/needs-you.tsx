// needs-you.tsx renders the "Needs your decision" panel the Flows view
// docks under its flow: one compact row per decision of the design, flow by
// flow, and per review note that awaits the user's decision by itself, then
// the other review notes for the record. A row opens its item in the panel,
// one at a time, with the way back to the list and to the previous and next
// items. The marks on the steps, the bar's count of what is left and the
// Team rail's review line open the items from outside the panel.
//
// Its state (open or closed, the item shown, the items opened so far) lives
// in useNeedsYou, which the Flows view holds, so that the view's own
// controls open items in it. An item once opened stays on the page, hidden
// while another is shown, so that an answer being written survives a visit
// to another item, as it does a visit to another view.
//
// An answer or a dismissal moves the panel on only once the page took it,
// and only while the user is still where they gave it (see afterReply): a
// reply that lands after the user moved to another item, another flow,
// another view or surface, or moved the keyboard out of the panel, or after
// the panel left the page with its subject, changes nothing.

import React, { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import type { SkepticFindingItem, StudioDecisionItem, StudioDecisionOptionItem, StudioSnapshotResult } from "../types";
import { Badge, Button } from "../components/shadcn";
import { DecisionPanel } from "./decision-panel";
import { addresses, answerState, decisionSettled } from "./decisions";
import {
  type DecisionItem,
  type GivenOn,
  type Queue,
  type QueueItem,
  type ReviewTarget,
  afterReply,
  firstOpen,
  pager,
  queueItems,
} from "./needs-you-model";
import { ReviewNoteLine } from "./review-note";
import { stepName } from "./steps";
import { plural } from "./words";

// DecisionsRequest is a request, from outside the Flows view, for what
// awaits the user's decision: each new nonce opens target in the panel
// (see NeedsYouControl.reveal), or the first open item without one.
export interface DecisionsRequest {
  readonly nonce: number;
  readonly target?: ReviewTarget;
}

// Focus says where the keyboard goes once the panel shows what was asked:
// the item shown ("detail"), the row of an item back in the list ("row"),
// the panel's toggle ("toggle"), or nowhere new ("stay"), as after Previous
// and Next, which keep it. n tells one move from the next, and reveal
// whether the panel is first brought into view, as when the item was opened
// from outside it.
interface Focus {
  readonly to: "detail" | "row" | "toggle" | "stay";
  readonly id?: string;
  readonly n: number;
  readonly reveal: boolean;
}

// NeedsYouControl is the state of the panel and what changes it. expanded
// is whether the panel shows more than its title; selected the item it
// shows, undefined while it shows the list; visited the IDs of the items
// opened so far that it keeps on the page; dock the panel's own element,
// which NeedsYou draws: the keyboard inside it is still where the user
// answered.
export interface NeedsYouControl {
  readonly queue: Queue;
  readonly expanded: boolean;
  readonly selected: QueueItem | undefined;
  readonly visited: ReadonlySet<string>;
  readonly focus: Focus | undefined;
  readonly dock: React.RefObject<HTMLElement | null>;
  // toggle opens or closes the panel; the user's choice holds until the
  // subject changes.
  toggle(): void;
  // open shows the item with id, opening the panel and showing the flow of
  // a decision, or of the step a review note is about. from says where the
  // user asked: from outside the panel, which brings it into view; from a
  // row, which gives the item the keyboard; or from Previous and Next,
  // which keep it.
  open(id: string, from: "outside" | "row" | "step"): void;
  // back shows the list again, with the keyboard on the row of the item
  // that was shown.
  back(): void;
  // moveOn shows, once the page took the answer or the dismissal given
  // where givenOn says, the next open item, or the list when none is left;
  // see afterReply. It does nothing once the user moved elsewhere, or once
  // the panel left the page.
  moveOn(givenOn: GivenOn): void;
  // reveal opens, from outside the panel, the item target names. Without a
  // target, or with an item the panel no longer has, it opens the first
  // open item, or the panel on its list when nothing is open.
  reveal(target?: ReviewTarget): void;
}

// useNeedsYou holds the panel's state for the Flows view of one subject.
// shownFlowKey is the flow on screen; onScreen whether the Flows view is on
// screen; onChooseFlow shows another flow.
export function useNeedsYou(
  queue: Queue,
  shownFlowKey: string | undefined,
  onScreen: boolean,
  onChooseFlow: (flowKey: string) => void
): NeedsYouControl {
  const [toggled, setToggled] = useState<boolean | undefined>(undefined);
  const [selectedId, setSelectedId] = useState<string | undefined>(undefined);
  const [visited, setVisited] = useState<ReadonlySet<string>>(() => new Set());
  const [focus, setFocus] = useState<Focus | undefined>(undefined);
  const dock = useRef<HTMLElement>(null);
  const items = queueItems(queue);
  // An item the design no longer has is not shown: the panel shows its list.
  const selected = items.find((item) => item.id === selectedId);
  const expanded = toggled ?? queue.open > 0;
  // latest is where the user stands now, for what an answer or a dismissal
  // decides once the page took it, after renders the request did not see.
  // Its item is the one the user opened, even when the reply took it off the
  // list (a dismissed note leaves it as the page shows the reply): the user
  // is still where they gave it. Where the keyboard is, is read as the reply
  // lands.
  const latest = useRef({ queue, shown: { expanded, id: selectedId, onScreen, flowKey: shownFlowKey } });
  useLayoutEffect(() => {
    latest.current = { queue, shown: { expanded, id: selectedId, onScreen, flowKey: shownFlowKey } };
  });
  // alive is false once the panel left the page. The Flows view is drawn
  // afresh for each subject, so a panel whose subject is no longer on
  // screen has left it: a reply that lands then shows nothing and asks for
  // no flow. The frame shows any flow asked for on the subject on screen,
  // so this is what keeps a late reply from moving another subject's view.
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  const moved = (to: Omit<Focus, "n">) => setFocus((was) => ({ ...to, n: (was?.n ?? 0) + 1 }));

  // show opens an item, showing the flow of a decision, or of the step a
  // review note is about, when another is on screen.
  const show = (item: QueueItem, to: "detail" | "stay", reveal: boolean) => {
    setSelectedId(item.id);
    setToggled(true);
    setVisited((was) => (was.has(item.id) ? was : new Set(was).add(item.id)));
    const flowKey = item.kind === "decision" ? item.decision.flow_key : item.step?.flowKey;
    if (flowKey !== undefined && flowKey !== latest.current.shown.flowKey) {
      onChooseFlow(flowKey);
    }
    moved({ to, reveal });
  };
  const find = (id: string) => queueItems(latest.current.queue).find((item) => item.id === id);
  return {
    queue,
    expanded,
    selected,
    visited,
    focus,
    dock,
    toggle: () => setToggled(!expanded),
    open: (id, from) => {
      const item = find(id);
      if (item !== undefined) {
        show(item, from === "step" ? "stay" : "detail", from === "outside");
      }
    },
    back: () => {
      setSelectedId(undefined);
      moved({ to: "row", id: selectedId, reveal: false });
    },
    moveOn: (givenOn) => {
      if (!alive.current) {
        return;
      }
      // The keyboard is elsewhere once the user put it on something outside
      // the panel; a control that went away with the request, as Answer
      // does while the answer is sent, leaves it on nothing.
      const keyboard = document.activeElement;
      const keyboardElsewhere =
        keyboard !== null && keyboard !== document.body && !(dock.current?.contains(keyboard) ?? false);
      const after = afterReply(givenOn, { ...latest.current.shown, keyboardElsewhere }, latest.current.queue);
      switch (after.kind) {
        case "item":
          show(after.item, "detail", false);
          break;
        case "list":
          setSelectedId(undefined);
          moved({ to: "row", id: givenOn.id, reveal: false });
          break;
        case "stay":
          break;
      }
    },
    reveal: (target) => {
      const item = (target === undefined ? undefined : find(target.id)) ?? firstOpen(latest.current.queue);
      if (item !== undefined) {
        show(item, "detail", true);
      } else {
        setToggled(true);
        setSelectedId(undefined);
        moved({ to: "toggle", reveal: true });
      }
    },
  };
}

// NeedsYouProps gives the panel its state, the snapshot, the flow on screen
// and what to do with what the user does in it.
export interface NeedsYouProps {
  control: NeedsYouControl;
  studio: StudioSnapshotResult;
  shownFlowKey: string | undefined;
  onChooseFlow: (flowKey: string) => void;
  onAnswerDecision?: (decision: StudioDecisionItem, answer: string) => Promise<void> | void;
  onPreviewOption?: (decision: StudioDecisionItem, option: StudioDecisionOptionItem | null, hold: boolean) => void;
  onReleasePreview?: (decision: StudioDecisionItem) => void;
  onDismissFinding?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
  onAskArchitect?: (text: string) => Promise<void> | void;
  // onShowStep shows a step of a flow on the canvas, with the keyboard on it.
  onShowStep: (flowKey: string, stepKey: string) => void;
}

// NeedsYou renders the panel, or nothing when the design has no decision
// and no review note.
export function NeedsYou({
  control,
  studio,
  shownFlowKey,
  onChooseFlow,
  onAnswerDecision,
  onPreviewOption,
  onReleasePreview,
  onDismissFinding,
  onAskArchitect,
  onShowStep,
}: NeedsYouProps) {
  const { queue, expanded, selected, focus, dock } = control;
  const titleId = useId();
  const bodyId = useId();
  const body = useRef<HTMLDivElement>(null);
  const detail = useRef<HTMLDivElement>(null);
  const toggle = useRef<HTMLButtonElement>(null);
  // Each move puts the keyboard where it was asked, an item from its top.
  // In the docked layout the panel scrolls its own items, and is in view; in
  // the inline layout the stage scrolls, and the panel is brought in from
  // its title, so that a question taller than the window shows its start.
  useEffect(() => {
    if (focus === undefined) {
      return;
    }
    const scrolls = body.current !== null && getComputedStyle(body.current).overflowY !== "visible";
    if ((focus.to === "detail" || focus.to === "stay") && body.current !== null) {
      body.current.scrollTop = 0;
    }
    if (focus.reveal) {
      dock.current?.scrollIntoView({ block: scrolls ? "nearest" : "start" });
    }
    if (focus.to === "stay") {
      return;
    }
    const target =
      focus.to === "detail"
        ? detail.current
        : focus.to === "row"
          ? body.current?.querySelector<HTMLElement>('.studio-queue-row[data-item="' + CSS.escape(focus.id ?? "") + '"]')
          : toggle.current;
    // A row the list no longer has leaves the keyboard on the toggle.
    (target ?? toggle.current)?.focus({ preventScroll: focus.reveal });
  }, [focus]);

  const items = queueItems(queue);
  if (items.length === 0 && queue.others.length === 0) {
    return null;
  }
  const paged = selected === undefined ? undefined : pager(queue, selected);
  const decisions = queue.groups.reduce((count, group) => count + group.items.filter((item) => item.open).length, 0);
  // The flow on screen comes first; the others follow in the design's order.
  const groups = [...queue.groups].sort(
    (a, b) => Number(b.flow.key === shownFlowKey) - Number(a.flow.key === shownFlowKey)
  );
  const step = (to: QueueItem | undefined) => {
    if (to !== undefined) {
      control.open(to.id, "step");
    }
  };
  // name says which item the panel shows, and where it stands among the
  // open items when it is one, for the item itself and, as it changes under
  // Previous and Next, for a screen reader.
  const place = paged?.place;
  const name =
    selected === undefined
      ? ""
      : (selected.kind === "decision" ? "Decision" : "Review note") +
        (place === undefined ? "" : " " + place.at + " of " + place.of);
  // givenOn names where the user gives an answer or a dismissal on item:
  // the item, and the flow on screen. An item calls back, once the page took
  // what the user gave, with the callback of the drawing they gave it from,
  // so the flow is the one on screen as they gave it.
  const givenOn = (item: QueueItem): GivenOn => ({ id: item.id, flowKey: shownFlowKey });
  return (
    <section
      ref={dock}
      className="studio-needs-you"
      aria-labelledby={titleId}
      data-expanded={expanded ? "true" : "false"}
      data-view={selected === undefined ? "list" : "detail"}
    >
      <div className="studio-needs-you-head">
        <h3 id={titleId} className="studio-needs-you-title">
          <button
            ref={toggle}
            type="button"
            className="studio-needs-you-toggle"
            aria-expanded={expanded}
            aria-controls={expanded ? bodyId : undefined}
            onClick={control.toggle}
          >
            <span className="studio-needs-you-chevron" aria-hidden="true">
              {expanded ? "▾" : "▸"}
            </span>
            <span>{queue.open > 0 ? "Needs your decision" : "Decisions and review notes"}</span>{" "}
            <span className="studio-needs-you-count">
              {queue.open > 0
                ? [
                    decisions > 0 ? plural(decisions, "decision", "decisions") : "",
                    queue.notes.length > 0 ? plural(queue.notes.length, "review note", "review notes") : "",
                  ]
                    .filter((part) => part !== "")
                    .join(" · ")
                : "all settled"}
            </span>
          </button>
        </h3>
        {expanded && selected !== undefined && (
          <div className="studio-queue-nav" role="group" aria-label="Move between items">
            <Button variant="ghost" className="studio-queue-back" onClick={control.back}>
              ← All
            </Button>
            {place !== undefined && (
              <span className="studio-queue-position" aria-hidden="true">
                {place.at} of {place.of}
              </span>
            )}
            <span className="highbay-visually-hidden" role="status">
              {name + ": " + (selected.kind === "decision" ? selected.decision.prompt : selected.note.title)}
            </span>
            <Button
              className="studio-queue-previous"
              aria-disabled={paged?.previous === undefined}
              onClick={() => step(paged?.previous)}
            >
              Previous
            </Button>
            <Button
              className="studio-queue-next"
              aria-disabled={paged?.next === undefined}
              onClick={() => step(paged?.next)}
            >
              Next
            </Button>
          </div>
        )}
      </div>
      {/* Closed, the panel keeps its items on the page, so that an answer
          being written is still there when it opens again. */}
      <div id={bodyId} ref={body} className="studio-needs-you-body" hidden={!expanded}>
        <div className="studio-queue-list" hidden={selected !== undefined}>
          {groups.map((group) => {
            const open = group.items.filter((item) => item.open).length;
            return (
              <div key={group.flow.key} className="studio-queue-group">
                <h4 className="studio-queue-group-title">
                  <button
                    type="button"
                    className="studio-queue-flow"
                    aria-current={group.flow.key === shownFlowKey ? "true" : undefined}
                    onClick={() => onChooseFlow(group.flow.key)}
                  >
                    {group.flow.title}
                    {open > 0 && <span className="studio-queue-flow-count"> · {open} to decide</span>}
                  </button>
                </h4>
                <ul className="studio-queue-rows">
                  {group.items.map((item) => (
                    <li key={item.id}>
                      <QueueRow item={item} studio={studio} onOpen={() => control.open(item.id, "row")} />
                    </li>
                  ))}
                </ul>
              </div>
            );
          })}
          {queue.notes.length > 0 && (
            <div className="studio-queue-group">
              <h4 className="studio-queue-group-title">Review notes</h4>
              <ul className="studio-queue-rows">
                {queue.notes.map((item) => (
                  <li key={item.id}>
                    <QueueRow item={item} studio={studio} onOpen={() => control.open(item.id, "row")} />
                  </li>
                ))}
              </ul>
            </div>
          )}
          {queue.others.length > 0 && (
            <details className="studio-queue-others">
              <summary>Notes that need nothing from you ({queue.others.length})</summary>
              <ul className="studio-queue-other-list">
                {queue.others.map((other) => (
                  <li key={other.note.id} className="studio-queue-other" data-note={other.note.id}>
                    <strong>{other.note.title}</strong>
                    <span className="studio-queue-other-view">{other.note.skeptic_view}</span>
                    <span className="studio-queue-other-state">{other.state}</span>
                  </li>
                ))}
              </ul>
            </details>
          )}
        </div>
        <div
          ref={detail}
          className="studio-queue-detail"
          tabIndex={-1}
          role="group"
          aria-label={selected === undefined ? undefined : name}
          hidden={selected === undefined}
        >
          {items
            .filter((item) => control.visited.has(item.id))
            .map((item) => (
              <div key={item.id} className="studio-queue-item" data-item={item.id} hidden={item !== selected}>
                {item.kind === "decision" ? (
                  <DecisionPanel
                    decision={item.decision}
                    studio={studio}
                    onAnswer={onAnswerDecision}
                    onAnswered={() => control.moveOn(givenOn(item))}
                    onPreview={onPreviewOption}
                    onRelease={onReleasePreview}
                    onDismissFinding={onDismissFinding}
                    step={decisionStep(item, onShowStep)}
                  />
                ) : (
                  <ReviewNoteLine
                    note={item.note}
                    studio={studio}
                    onDismiss={onDismissFinding}
                    onDismissed={() => control.moveOn(givenOn(item))}
                    onAsk={onAskArchitect}
                  />
                )}
              </div>
            ))}
        </div>
      </div>
    </section>
  );
}

// QueueRow is one item of the list on one line: whether it awaits the user,
// its question or title cut at the panel's edge, the answer of a decided
// decision when there is room, a quiet mark on a decision that carries the
// review note it addresses, and a mark that says it opens. Its name for
// assistive technology says the same in one sentence, such as "Decision
// needed, with a review note: When are quiet hours?".
function QueueRow({ item, studio, onOpen }: { item: QueueItem; studio: StudioSnapshotResult; onOpen: () => void }) {
  const decided = item.kind === "decision" && !item.open && decisionSettled(studio, item.decision.key);
  const title = item.kind === "decision" ? item.decision.prompt : item.note.title;
  const answer = decided && item.kind === "decision" ? answerState(studio, item.decision.key)?.answer : undefined;
  const noted = item.kind === "decision" && studio.skeptic_findings.some((finding) => addresses(item.decision, finding));
  const badge = item.kind === "note" ? "Review note" : decided ? "Decided" : "Decision needed";
  return (
    <button
      type="button"
      className="studio-queue-row"
      data-item={item.id}
      data-open={item.open ? "true" : "false"}
      aria-label={badge + (noted ? ", with a review note" : "") + ": " + title + (answer === undefined ? "" : " — " + answer)}
      onClick={onOpen}
    >
      <Badge variant={item.kind === "note" ? "warning" : decided ? "success" : "warning"}>{badge}</Badge>{" "}
      <span className="studio-queue-row-text">
        <span className="studio-queue-row-title" title={title}>
          {title}
        </span>
        {answer !== undefined && (
          <>
            {" "}
            <span className="studio-queue-row-answer">{answer}</span>
          </>
        )}
      </span>
      {noted && (
        <Badge variant="outline" className="studio-queue-row-note">
          Review note
        </Badge>
      )}
      <span className="studio-queue-row-chevron" aria-hidden="true">
        ›
      </span>
    </button>
  );
}

// decisionStep names the step a decision is about, when its flow has it, and
// shows it on the canvas when the user asks.
function decisionStep(
  item: DecisionItem,
  onShowStep: (flowKey: string, stepKey: string) => void
): { name: string; onShow: () => void } | undefined {
  const step = item.flow.steps.find((each) => each.key === item.decision.step_key);
  return step === undefined ? undefined : { name: stepName(step), onShow: () => onShowStep(item.flow.key, step.key) };
}
