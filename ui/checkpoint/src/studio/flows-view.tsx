// flows-view.tsx renders the Flows view of the Studio: what the system does,
// one flow at a time, as its steps in order. Each step says its kind
// (Trigger, What happens, Reaction), the area it happens in and what
// happens.
//
// The steps are one ordered list. With room for it the list is drawn as a
// canvas: a step sits one column after the last step it follows, in the lane
// of its area and the band of that area's service, with a line from each
// step to those that follow it. Without the room it is a plain list. Either
// way a screen reader and the keyboard meet the same list, in the order the
// steps were declared.
//
// The view has three parts. Its head names the flow (with the picker of the
// design's flows), offers "Step through" and the canvas's controls, and holds
// what the user does on the flow: the walk under way, the change asked on a
// step. Under it the flow itself. Under that, the "Needs your decision"
// panel lists the decisions and review notes that await the user; marks on
// the steps open the matching item in it. Where the canvas is drawn on a
// screen that shows the stage beside the rail (the docked layout), the head
// and the panel stay where they are and the canvas scrolls between them;
// otherwise the three parts follow each other as the stage scrolls.
//
// "Step through" walks the flow with one of its examples: at each moment it
// marks the steps that happened, the ones happening and the ones to come,
// and says what the steps happening see or produce.
//
// Each step offers to change it. The change is an instruction handed to the
// Architect; the step is marked as awaiting the Architect until the design
// of its flow changes.

import React, { useEffect, useMemo, useRef, useState } from "react";
import type {
  SkepticFindingItem,
  StudioDecisionItem,
  StudioDecisionOptionItem,
  StudioFlowItem,
  StudioFlowStepItem,
  StudioSnapshotResult,
} from "../types";
import { Badge, Button, Select } from "../components/shadcn";
import { CARD_WIDTH, type CardBox, type FlowLayout, GUTTER, edgePath, layoutFlow } from "../layout/flows-layout";
import { MARK_TONES, MARK_WORDS, changeCount, firstDiagramChange, flowsUntouched, markOf, removedItems } from "./change-marks";
import { RemovedLine } from "./removed-line";
import type { StudioPlace } from "./doc-refs";
import type { StudioGesture } from "./gestures";
import { type Queue, decisionItemId, needsYou, noteItemId } from "./needs-you-model";
import { type DecisionsRequest, NeedsYou, useNeedsYou } from "./needs-you";
import { StepActions } from "./step-actions";
import { type FlowWalk, type WalkPlace, cuesAt, stepMoments, traceRuns, walkAt } from "./step-through";
import { noteTarget } from "./note-target";
import { stepCues, stepName } from "./steps";
import { useElementWidth } from "./use-element-width";
import { StepThrough } from "./walk-controls";
import { plural } from "./words";
import type { Badge as Mark } from "../vendor/model-viewer/model-viewer.js";

// CANVAS_FROM is the width from which the steps are drawn as a canvas. Under
// it they are a plain list.
const CANVAS_FROM = 600;

// STEP_KIND_LABELS names the three kinds of step in plain words.
const STEP_KIND_LABELS: Readonly<Record<StudioFlowStepItem["kind"], string>> = {
  trigger: "Trigger",
  happens: "What happens",
  reaction: "Reaction",
};

// FlowsViewProps gives the view the snapshot to read, the flow to show, and
// what to do when the user picks a flow, answers a decision or asks for a
// change.
export interface FlowsViewProps {
  studio: StudioSnapshotResult;
  // flowKey is the key of the flow to show. The first flow of the design is
  // shown when it names none of them.
  flowKey: string | undefined;
  // onChooseFlow receives the key of the flow the user picks.
  onChooseFlow: (flowKey: string) => void;
  // walk is where the walk under way stands, null when none is; onWalk
  // receives where it moves to. A walk of another flow than the one shown
  // is not under way here.
  walk: FlowWalk | null;
  onWalk: (walk: FlowWalk | null) => void;
  // marks holds a badge for each band of the canvas, by the key of its
  // service: where each service's slice of the build stands.
  marks: ReadonlyMap<string, Mark>;
  // onAnswerDecision receives the decision and the answer: the label of one
  // of its options, or the user's own words. See DecisionPanelProps for
  // what the promise it may return means.
  onAnswerDecision?: (decision: StudioDecisionItem, answer: string) => Promise<void> | void;
  // onPreviewOption receives the option of a decision whose changes to
  // preview on the system's diagram; see DecisionPanelProps.onPreview.
  onPreviewOption?: (decision: StudioDecisionItem, option: StudioDecisionOptionItem | null, hold: boolean) => void;
  // onReleasePreview receives a decision whose answer is no longer being
  // given; see DecisionPanelProps.onRelease.
  onReleasePreview?: (decision: StudioDecisionItem) => void;
  // onGesture receives a change the user asks for on a step or its area.
  // When it returns a promise that is rejected, the view says the change
  // was not sent and why, and the step no longer awaits the Architect.
  // Without onGesture the steps do not offer to change them.
  onGesture?: (gesture: StudioGesture) => Promise<void> | void;
  // onDismissFinding receives a review note the user dismisses from the
  // "Needs your decision" panel, and the user's reason. It may return a
  // promise: the note says it is being dismissed until it settles, and says
  // the reason when it is rejected. Without it the notes do not offer to be
  // dismissed.
  onDismissFinding?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
  // asked holds the steps the user asked the Architect to change, and
  // onAsked records one (entry) or forgets it (null, when the page could
  // not send it); see AskedSteps. The frame keeps them so that they outlive
  // a change of flow and so that the bar knows of them.
  asked: AskedSteps;
  onAsked: (key: string, entry: AskedStep | null) => void;
  // onAskArchitect hands the Architect words about the change on screen; a
  // review note uses it to ask for the decision that settles it. It is
  // undefined when no change is on screen.
  onAskArchitect?: (text: string) => Promise<void> | void;
  // onGo shows a place in another view; the line of a change that leaves
  // the flows as they were uses it to show what the change changes on the
  // diagram. Without it the line offers nothing to press there.
  onGo?: (place: StudioPlace) => void;
  // onShowChange opens the list of what the change on screen changes, from
  // the button the user pressed; the same line offers it.
  onShowChange?: (button: HTMLElement) => void;
  // decisionsRequest is the user's latest request, from outside the view,
  // for what awaits their decision: each new nonce opens its target in the
  // panel, or its first open item, with the keyboard there.
  decisionsRequest: DecisionsRequest;
  // onScreen is whether the user sees the view: its pane is shown, and on a
  // screen that shows one surface at a time, the Design surface is. A reply
  // that lands while it is not moves nothing in its panel.
  onScreen: boolean;
}

// AskedStep is a change the user asked for on a step: the flow it is in,
// the step's name, and the flow's version when it was asked. The step awaits
// the Architect until the flow's version changes.
export interface AskedStep {
  readonly flowKey: string;
  readonly name: string;
  readonly version: string;
}

// AskedSteps holds the changes asked for, by step: the flow's key, a slash
// and the step's key, as a gesture names its step.
export type AskedSteps = ReadonlyMap<string, AskedStep>;

// flowVersion returns the version of a flow of the design: it changes
// whenever the flow does, the areas its steps sit in do (giving an area its
// own service changes the areas, not the flow), or the revision on screen
// does.
export function flowVersion(studio: StudioSnapshotResult, flow: StudioFlowItem): string {
  return (studio.request_revision ?? "") + "\n" + JSON.stringify(flow) + "\n" + JSON.stringify(studio.areas);
}

// pendingSteps returns the names of the steps whose change the Architect has
// not made yet: those asked on the flow's version still on screen.
export function pendingSteps(studio: StudioSnapshotResult, asked: AskedSteps): string[] {
  return [...asked.values()]
    .filter((entry) => {
      const flow = studio.flows.find((item) => item.key === entry.flowKey);
      return flow !== undefined && flowVersion(studio, flow) === entry.version;
    })
    .map((entry) => entry.name);
}

// FlowsView shows one flow of the design, chosen among its flows, over the
// panel of what awaits the user.
export function FlowsView({
  studio,
  flowKey,
  onChooseFlow,
  walk,
  onWalk,
  marks,
  onAnswerDecision,
  onPreviewOption,
  onReleasePreview,
  onGesture,
  onDismissFinding,
  asked,
  onAsked,
  onGo,
  onAskArchitect,
  onShowChange,
  decisionsRequest,
  onScreen,
}: FlowsViewProps) {
  const viewRef = useRef<HTMLDivElement>(null);
  const width = useElementWidth(viewRef);
  const flow = studio.flows.find((item) => item.key === flowKey) ?? studio.flows[0];
  const queue = useMemo(() => needsYou(studio), [studio]);
  const panel = useNeedsYou(queue, flow?.key, onScreen, onChooseFlow);
  // Each new request from outside the view opens what it asks for; the view
  // starts from no request, so that one made before it was first shown
  // opens it too.
  const handled = useRef(0);
  useEffect(() => {
    if (decisionsRequest.nonce !== handled.current) {
      handled.current = decisionsRequest.nonce;
      panel.reveal(decisionsRequest.target);
    }
  }, [decisionsRequest.nonce]);
  // shown is the step a decision asked to show: its flow comes on screen,
  // then the step is brought into the middle of the canvas, once; the flow
  // shown later again is not.
  const [shown, setShown] = useState<{ readonly flowKey: string; readonly stepKey: string; readonly n: number }>();
  const showStep = (key: string, stepKey: string) => {
    if (key !== flow?.key) {
      onChooseFlow(key);
    }
    setShown((was) => ({ flowKey: key, stepKey, n: (was?.n ?? 0) + 1 }));
  };
  // The picker sits in the flow's head, which is drawn afresh for each flow:
  // picking a flow gives the keyboard back to the picker of the flow picked.
  const picking = useRef(false);
  const untouched = flowsUntouched(studio);
  const changedElement = useMemo(() => (untouched ? firstDiagramChange(studio) : undefined), [untouched, studio]);
  const changed = changeCount(studio);
  // The step the item open in the panel is about, while the panel shows it:
  // the flow shows it in view and marked.
  const deciding = panel.expanded ? panel.selected?.step : undefined;
  const needs = (
    <NeedsYou
      control={panel}
      studio={studio}
      shownFlowKey={flow?.key}
      onChooseFlow={onChooseFlow}
      onAnswerDecision={onAnswerDecision}
      onPreviewOption={onPreviewOption}
      onReleasePreview={onReleasePreview}
      onDismissFinding={onDismissFinding}
      onAskArchitect={onAskArchitect}
      onShowStep={showStep}
    />
  );
  if (flow === undefined) {
    return (
      <div className="studio-flows" data-layout="inline" ref={viewRef}>
        <p className="studio-empty">
          No flow yet. The first flow appears here once the Architect describes what the system does.
        </p>
        {needs}
      </div>
    );
  }
  const drawn = width >= CANVAS_FROM;
  // The steps of the flow on screen that review notes awaiting the user are
  // about, each with the first such note.
  const noted = new Map<string, SkepticFindingItem>();
  for (const item of queue.notes) {
    const step = noteTarget(studio, item.note.target_key)?.step;
    if (step !== undefined && step.flowKey === flow.key && !noted.has(step.key)) {
      noted.set(step.key, item.note);
    }
  }
  return (
    <div className="studio-flows" data-layout={drawn ? "docked" : "inline"} ref={viewRef}>
      <Flow
        key={flow.key}
        flow={flow}
        studio={studio}
        drawn={drawn}
        place={walk?.flowKey === flow.key ? walk.place : null}
        onPlace={(place) => onWalk(place === null ? null : { flowKey: flow.key, place })}
        marks={marks}
        onGesture={onGesture}
        asked={asked}
        onAsked={onAsked}
        queue={queue}
        noted={noted}
        onOpenItem={(id) => panel.open(id, "outside")}
        shown={shown?.flowKey === flow.key ? shown : undefined}
        onShown={() => setShown(undefined)}
        deciding={
          deciding?.flowKey === flow.key ? { stepKey: deciding.stepKey, n: panel.focus?.n ?? 0 } : undefined
        }
        picker={
          studio.flows.length > 1 ? (
            <label className="studio-flow-picker">
              <span className="highbay-visually-hidden">Flow</span>
              <Select
                ref={(element) => {
                  if (element !== null && picking.current) {
                    picking.current = false;
                    element.focus();
                  }
                }}
                value={flow.key}
                onChange={(event) => {
                  picking.current = true;
                  onChooseFlow(event.target.value);
                }}
              >
                {studio.flows.map((item) => {
                  const group = queue.groups.find((each) => each.flow.key === item.key);
                  const open = group?.items.filter((each) => each.open).length ?? 0;
                  return (
                    <option key={item.key} value={item.key}>
                      {item.title + (open > 0 ? " (" + open + " to decide)" : "")}
                    </option>
                  );
                })}
              </Select>
            </label>
          ) : undefined
        }
        lines={
          <>
            {/* Where the stage scrolls as one, the panel is under the flow:
                one line leads to its first open item. The bar says how
                many there are. */}
            {queue.open > 0 && (
              <button type="button" className="studio-queue-jump" onClick={() => panel.reveal()}>
                {queue.open > queue.notes.length ? "Answer the next decision" : "Decide the next review note"}{" "}
                <span aria-hidden="true">↓</span>
              </button>
            )}
            {/* A change that leaves the flows as they were says how much it
                changes elsewhere, and leads to the list and to the diagram. */}
            {untouched && (
              <p className="studio-flows-untouched" role="note">
                {"This change does not alter the flows. It makes " + plural(changed, "change", "changes") + " to the design."}
                {onShowChange !== undefined && (
                  <Button className="studio-flows-see-change" onClick={(event) => onShowChange(event.currentTarget)}>
                    {changed === 1 ? "See the change" : "See the " + changed + " changes"}
                  </Button>
                )}
                {changedElement !== undefined && onGo !== undefined && (
                  <Button
                    className="studio-flows-show-change"
                    onClick={() => onGo({ view: "system", selectedKey: changedElement })}
                  >
                    {changed === 1 ? "Show it on the diagram" : "Show them on the diagram"}
                  </Button>
                )}
              </p>
            )}
            <RemovedLine items={removedItems(studio, ["flow", "area"])} />
          </>
        }
      />
      {needs}
    </div>
  );
}

// Flow renders one flow: its head (title, Step through, the canvas's
// controls, what the user does on the flow), then its steps, drawn as a
// canvas when drawn is true and as a plain list otherwise. It stays on
// screen while the design changes under it, so everything it remembers or
// is given (the step the keyboard is on, the walk under way, the step being
// changed) is checked against the flow as it now is.
function Flow({
  flow,
  studio,
  drawn,
  place,
  onPlace,
  marks,
  onGesture,
  asked,
  onAsked,
  queue,
  noted,
  onOpenItem,
  shown,
  onShown,
  deciding,
  picker,
  lines,
}: {
  flow: StudioFlowItem;
  studio: StudioSnapshotResult;
  drawn: boolean;
  place: WalkPlace | null;
  onPlace: (place: WalkPlace | null) => void;
  marks: ReadonlyMap<string, Mark>;
  onGesture?: (gesture: StudioGesture) => Promise<void> | void;
  asked: AskedSteps;
  onAsked: (key: string, entry: AskedStep | null) => void;
  // queue says which decisions are open; noted holds, by step, the first
  // review note awaiting the user that is about it. A step's mark of either
  // opens it in the panel with onOpenItem.
  queue: Queue;
  noted: ReadonlyMap<string, SkepticFindingItem>;
  onOpenItem: (id: string) => void;
  // shown is the step to bring into view with the keyboard on it, each time
  // its count n changes; onShown says it was.
  shown: { readonly stepKey: string; readonly n: number } | undefined;
  onShown: () => void;
  // deciding is the step the item open in the panel is about, marked while
  // the item is open; each time its count n changes, as each item opens,
  // the canvas brings it into view, leaving the keyboard where it is.
  deciding: { readonly stepKey: string; readonly n: number } | undefined;
  // picker picks among the flows of the design, when it has more than one;
  // lines are what the head says of the view after the flow's description.
  picker: React.ReactNode | undefined;
  lines: React.ReactNode;
}) {
  // focused is the step the keyboard was last on. The Tab key enters the
  // list on it, or on the first step when it is gone or there was none.
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const current = flow.steps.some((step) => step.key === focused) ? focused : flow.steps[0]?.key;
  // changing is the key of the step whose change panel is open.
  const [changing, setChanging] = useState<string | undefined>(undefined);
  // version changes whenever the design of this flow does. A step asked to
  // change awaits the Architect until the flow moves past the version it
  // was asked on.
  const version = useMemo(() => flowVersion(studio, flow), [studio, flow]);
  // flowMark is what the change on screen does to this flow, if anything.
  const flowMark = markOf(studio, "flow", flow.key);
  // refused is the change the page could not send, and why.
  const [refused, setRefused] = useState<{ step: string; why: string } | undefined>(undefined);
  const items = useRef(new Map<string, HTMLLIElement>());
  const runs = useMemo(() => traceRuns(studio, flow.key), [studio, flow.key]);
  const walk = walkAt(runs, place);
  const moments = walk === undefined ? undefined : stepMoments(walk.run, walk.position);
  // Each moment of a walk brings the first step happening into view: the
  // canvas is often wider than its pane.
  const happening = walk === undefined ? undefined : cuesAt(walk.run, walk.position)[0]?.step_key;
  const walkId = walk?.run.id;
  const walkPosition = walk?.position;
  // Where the stage scrolls as one, the controls of the walk stay at its top
  // while the steps scroll under them (all of them above the canvas, their
  // row of Back and Next above a list): the step brought into view stops
  // below them. In the docked layout they stay above the canvas.
  const controls = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const step = happening === undefined ? undefined : items.current.get(happening);
    if (step !== undefined) {
      const pinned = step.closest('.studio-flow-canvas[data-drawn="true"]')
        ? controls.current
        : controls.current?.querySelector<HTMLElement>(".studio-walk-controls");
      const over = pinned !== null && pinned !== undefined && getComputedStyle(pinned).position === "sticky";
      step.style.scrollMarginTop = (over ? pinned.offsetHeight : 0) + "px";
      step.scrollIntoView({ block: "nearest", inline: "center" });
    }
  }, [happening, walkId, walkPosition]);
  // A decision asks to show its step: the view scrolls it into the middle of
  // the canvas and the keyboard moves to it.
  useEffect(() => {
    if (shown === undefined) {
      return;
    }
    const step = items.current.get(shown.stepKey);
    step?.scrollIntoView({ block: "center", inline: "center" });
    step?.focus({ preventScroll: true });
    onShown();
  }, [shown?.n]);
  // An item opened in the panel brings its step into view on the canvas,
  // leaving the keyboard in the panel. A list has no canvas: it scrolls
  // with the stage, and the panel under it keeps the user's place.
  useEffect(() => {
    if (deciding !== undefined && drawn) {
      items.current.get(deciding.stepKey)?.scrollIntoView({ block: "nearest", inline: "center" });
    }
  }, [deciding?.stepKey, deciding?.n, drawn]);
  const layout = useMemo(
    () =>
      layoutFlow(
        flow.steps,
        studio.areas,
        studio.service_contracts.map((contract) => contract.container_key ?? contract.service_key)
      ),
    [flow.steps, studio.areas, studio.service_contracts]
  );
  const cards = useMemo(() => new Map(layout.cards.map((card) => [card.key, card])), [layout]);
  // whole shows the flow whole: the canvas is zoomed out to its pane (never
  // in), so that every step shows at once; zoom is that factor. A pane of a
  // fixed height, as in the docked layout, fits the canvas's height too.
  const [whole, setWhole] = useState(false);
  const [zoom, setZoom] = useState(1);
  useEffect(() => {
    const pane = scroller.current;
    if (!drawn || !whole || pane === null) {
      setZoom(1);
      return;
    }
    const fit = () => setZoom(Math.min(1, pane.clientWidth / layout.width, pane.clientHeight / layout.height));
    fit();
    const resized = new ResizeObserver(fit);
    resized.observe(pane);
    return () => resized.disconnect();
  }, [drawn, whole, layout.width, layout.height]);
  // The canvas is often wider than its pane, which hides steps on either
  // side; a scrollbar at the bottom of a tall canvas is out of sight. The
  // edges offer to bring the hidden steps into view: wide says whether the
  // canvas is wider than its pane, earlier and later whether steps are
  // hidden on the left and on the right.
  const scroller = useRef<HTMLDivElement>(null);
  const [hidden, setHidden] = useState({ wide: false, earlier: false, later: false });
  useEffect(() => {
    const pane = scroller.current;
    if (!drawn || pane === null) {
      return;
    }
    const measure = () => {
      const wide = pane.scrollWidth > pane.clientWidth + 1;
      const earlier = wide && pane.scrollLeft > 1;
      const later = wide && pane.scrollLeft + pane.clientWidth < pane.scrollWidth - 1;
      setHidden((was) =>
        was.wide === wide && was.earlier === earlier && was.later === later ? was : { wide, earlier, later }
      );
    };
    measure();
    pane.addEventListener("scroll", measure, { passive: true });
    const resized = new ResizeObserver(measure);
    resized.observe(pane);
    return () => {
      pane.removeEventListener("scroll", measure);
      resized.disconnect();
    };
  }, [drawn, layout.width, zoom]);
  // reveal scrolls the canvas by most of what its pane shows beside the
  // names at the left edge, keeping a column in view from where it was.
  const reveal = (direction: -1 | 1) => {
    const pane = scroller.current;
    if (pane === null) {
      return;
    }
    const still = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    pane.scrollBy({
      left: direction * Math.max(CARD_WIDTH, pane.clientWidth - GUTTER - CARD_WIDTH / 2),
      behavior: still ? "auto" : "smooth",
    });
  };
  const areaTitles = new Map(studio.areas.map((area) => [area.key, area.title]));
  const open = new Set(
    queue.groups.flatMap((group) => group.items.filter((item) => item.open).map((item) => item.decision.key))
  );
  const pins = new Map<string, StudioDecisionItem[]>();
  for (const decision of flow.decisions) {
    if (decision.step_key !== undefined) {
      pins.set(decision.step_key, [...(pins.get(decision.step_key) ?? []), decision]);
    }
  }

  // The arrows move along the flow: right to a step that follows, left to a
  // step followed, down and up through the steps in the order declared. A
  // key pressed on a control inside a step belongs to that control, and an
  // arrow with nowhere to go is left to the browser.
  const onKeyDown = (event: React.KeyboardEvent, index: number) => {
    if (event.target !== event.currentTarget) {
      return;
    }
    const step = flow.steps[index];
    let target: string | undefined;
    switch (event.key) {
      case "ArrowRight":
        target = layout.edges.find((edge) => edge.from === step.key)?.to;
        break;
      case "ArrowLeft":
        target = layout.edges.find((edge) => edge.to === step.key)?.from;
        break;
      case "ArrowDown":
        target = flow.steps[index + 1]?.key;
        break;
      case "ArrowUp":
        target = flow.steps[index - 1]?.key;
        break;
    }
    const item = target === undefined ? undefined : items.current.get(target);
    if (item !== undefined) {
      event.preventDefault();
      setFocused(target);
      item.focus();
    }
  };

  // send hands a change to the page, closes the panel and gives the keyboard
  // back to the step. A change to the design makes the step await the
  // Architect from then on, unless the page says it could not be sent; a
  // question does not, since the Architect may answer it in the conversation
  // without changing the design.
  const send = async (step: StudioFlowStepItem, gesture: StudioGesture) => {
    if (onGesture === undefined) {
      return;
    }
    const key = flow.key + "/" + step.key;
    const changes = gesture.gesture !== "ask_architect";
    if (changes) {
      onAsked(key, { flowKey: flow.key, name: stepName(step), version });
    }
    setRefused(undefined);
    setChanging(undefined);
    items.current.get(step.key)?.focus();
    try {
      await onGesture(gesture);
    } catch (problem) {
      if (changes) {
        onAsked(key, null);
      }
      setRefused({ step: stepName(step), why: problem instanceof Error ? problem.message : String(problem) });
    }
  };

  return (
    <section className="studio-flow" aria-labelledby={"studio-flow-" + flow.key}>
      <div className="studio-flow-head">
        {/* The flow's name, with the picker when the design has more than
            one flow (the title, which names the section, is then read and
            not shown); then Step through and the canvas's controls. */}
        <div className="studio-flow-row">
          {picker}
          <h3 id={"studio-flow-" + flow.key} className="studio-flow-title">
            <span className={picker === undefined ? undefined : "highbay-visually-hidden"}>{flow.title}</span>
            {!flow.complete && <Badge variant="outline">Incomplete</Badge>}
            {flowMark !== undefined && (
              <Badge variant={MARK_TONES[flowMark]} data-mark="change" title="What this change does to the flow.">
                {MARK_WORDS[flowMark]}
              </Badge>
            )}
          </h3>
          <div className="studio-flow-tools">
            {walk === undefined && <StepThrough flow={flow} runs={runs} walk={walk} onChange={onPlace} />}
            {/* The controls that bring the canvas's hidden steps into view,
                or show the flow whole, stay while the canvas is wider than
                its pane or shown whole, so the keyboard keeps its place when
                one side has nothing left to show. */}
            {drawn && (hidden.wide || whole) && (
              <div className="studio-flow-pager">
                {!whole && (
                  <>
                    <button
                      type="button"
                      className="studio-flow-more"
                      data-side="earlier"
                      aria-disabled={!hidden.earlier}
                      onClick={() => hidden.earlier && reveal(-1)}
                    >
                      ← Earlier steps
                    </button>
                    <button
                      type="button"
                      className="studio-flow-more"
                      data-side="later"
                      aria-disabled={!hidden.later}
                      onClick={() => hidden.later && reveal(1)}
                    >
                      Later steps →
                    </button>
                  </>
                )}
                <button
                  type="button"
                  className="studio-flow-more studio-flow-whole"
                  onClick={() => {
                    if (!whole) {
                      scroller.current?.scrollTo({ left: 0, top: 0 });
                    }
                    setWhole(!whole);
                  }}
                >
                  {whole ? "Actual size" : "Whole flow"}
                </button>
              </div>
            )}
          </div>
        </div>
        {flow.description !== undefined && (
          <p className="studio-flow-description" title={flow.description}>
            {flow.description}
          </p>
        )}
        {lines}
        <RemovedLine items={removedItems(studio, ["step", "branch", "decision", "example"], flow.key)} />
        {refused !== undefined && (
          <p className="studio-flow-refused" role="alert">
            The change to <q>{refused.step}</q> was not sent: {refused.why}
          </p>
        )}
        {walk !== undefined && (
          <div className="studio-flow-controls" ref={controls} data-walking="true" data-drawn={drawn}>
            <StepThrough flow={flow} runs={runs} walk={walk} onChange={onPlace} />
          </div>
        )}
        {flow.steps
          .filter((step) => step.key === changing)
          .map((step) => (
            <StepActions
              key={step.key}
              studio={studio}
              flow={flow}
              step={step}
              onSend={onGesture === undefined ? undefined : (gesture) => void send(step, gesture)}
              onClose={() => {
                setChanging(undefined);
                items.current.get(step.key)?.focus();
              }}
            />
          ))}
      </div>
      {/* The canvas scrolls on its own, so that the head and the panel stay
          where they are. The strip of names at its left edge is kept out of
          where a step is brought into view. */}
      <div className="studio-flow-frame" data-later={hidden.later}>
        <div className="studio-flow-scroll" ref={scroller} style={drawn ? { scrollPaddingLeft: GUTTER } : undefined}>
          <div
            className="studio-flow-canvas"
            data-drawn={drawn ? "true" : "false"}
            style={drawn ? { width: layout.width, height: layout.height, zoom } : undefined}
          >
            {drawn && <Backdrop layout={layout} />}
            <ol className="studio-steps">
              {flow.steps.map((step, index) => {
                const cues = stepCues(step).join(" · ");
                const decisions = pins.get(step.key) ?? [];
                const awaiting = decisions.filter((decision) => open.has(decision.key));
                const pending = asked.get(flow.key + "/" + step.key)?.version === version;
                const stepMark = markOf(studio, "step", step.key, flow.key);
                const note = noted.get(step.key);
                return (
                  <li
                    key={step.key}
                    ref={(element) => {
                      if (element) {
                        items.current.set(step.key, element);
                      } else {
                        items.current.delete(step.key);
                      }
                    }}
                    className="studio-step"
                    data-kind={step.kind}
                    data-step-key={step.key}
                    data-walk={moments === undefined ? undefined : moments.get(step.key) ?? "outside"}
                    data-deciding={deciding?.stepKey === step.key ? "true" : undefined}
                    aria-current={moments?.get(step.key) === "now" ? "step" : undefined}
                    style={drawn ? cardStyle(cards.get(step.key)) : undefined}
                    tabIndex={step.key === current ? 0 : -1}
                    onFocus={(event) => {
                      setFocused(step.key);
                      // The browser brings a focused step into its pane, but
                      // not out from under the names at the left edge.
                      if (drawn) {
                        event.currentTarget.scrollIntoView({ block: "nearest", inline: "nearest" });
                      }
                    }}
                    onKeyDown={(event) => onKeyDown(event, index)}
                  >
                    <div className="studio-step-head">
                      <span className="studio-step-kind">{STEP_KIND_LABELS[step.kind]}</span>
                      {/* The canvas shows the area as the lane the card sits in. */}
                      {step.area_key !== undefined && (
                        <span className="studio-step-area">{areaTitles.get(step.area_key) ?? step.area_key}</span>
                      )}
                      {step.branch_label !== undefined && (
                        <span className="studio-step-branch" title={drawn ? "Branch: " + step.branch_label : undefined}>
                          Branch: {step.branch_label}
                        </span>
                      )}
                    </div>
                    {onGesture !== undefined && (
                      <button
                        type="button"
                        className="studio-step-change"
                        aria-label={"Change the step: " + stepName(step)}
                        aria-expanded={changing === step.key}
                        onClick={() => setChanging(changing === step.key ? undefined : step.key)}
                      >
                        <span aria-hidden="true">⋯</span>
                      </button>
                    )}
                    {/* A card holds three lines of what happens and three of who
                        does it and what it does; the whole text shows on hover. */}
                    <p className="studio-step-summary" title={drawn ? stepName(step) : undefined}>
                      {stepName(step)}
                    </p>
                    {cues !== "" && (
                      <p className="studio-step-cues" title={drawn ? cues : undefined}>
                        {cues}
                      </p>
                    )}
                    {step.sees !== undefined && <p className="studio-step-detail">Sees: {step.sees}</p>}
                    {(step.requires_confirmation ||
                      step.is_outcome ||
                      decisions.length > 0 ||
                      pending ||
                      stepMark !== undefined ||
                      note !== undefined) && (
                      <div className="studio-step-marks">
                        {/* On the canvas the marks of what awaits the user hang
                            on the edges of the card; each opens its item in the
                            panel under the flow. */}
                        {note !== undefined && (
                          <button
                            type="button"
                            className="studio-step-note"
                            data-mark="review-note"
                            aria-label={"Review note: " + note.title}
                            title={"Review note: " + note.title}
                            onClick={() => onOpenItem(noteItemId(note))}
                          >
                            <Badge variant="warning">Review note</Badge>
                          </button>
                        )}
                        {stepMark !== undefined && (
                          <Badge variant={MARK_TONES[stepMark]} data-mark="change" title="What this change does to the step.">
                            {MARK_WORDS[stepMark]}
                          </Badge>
                        )}
                        {step.requires_confirmation && (
                          <Badge variant="outline" data-mark="approval" title="This step waits for a person's approval.">
                            Needs approval
                          </Badge>
                        )}
                        {step.is_outcome && (
                          <Badge variant="success" data-mark="outcome">
                            Outcome
                          </Badge>
                        )}
                        {decisions.length > 0 && (
                          <button
                            type="button"
                            className="studio-step-pin"
                            data-mark="decision"
                            aria-label={pinName(decisions, awaiting)}
                            title={pinName(decisions, awaiting)}
                            onClick={() => onOpenItem(decisionItemId(awaiting[0] ?? decisions[0]))}
                          >
                            <Badge variant={awaiting.length > 0 ? "warning" : "success"}>
                              {awaiting.length === 0
                                ? "Decided"
                                : awaiting.length === 1
                                  ? "Decision needed"
                                  : awaiting.length + " decisions needed"}
                            </Badge>
                          </button>
                        )}
                        {pending && (
                          <Badge className="studio-step-pending" variant="outline" data-mark="pending">
                            Pending Architect update…
                          </Badge>
                        )}
                      </div>
                    )}
                  </li>
                );
              })}
            </ol>
            {drawn && <Gutter layout={layout} studio={studio} marks={marks} />}
          </div>
        </div>
      </div>
    </section>
  );
}

// pinName names a step's mark of its decisions for assistive technology:
// what awaits the user and the question it opens on.
function pinName(decisions: readonly StudioDecisionItem[], awaiting: readonly StudioDecisionItem[]): string {
  if (awaiting.length === 0) {
    return "Decided: " + decisions[0].prompt;
  }
  return (awaiting.length === 1 ? "Decision needed" : awaiting.length + " decisions needed") + ": " + awaiting[0].prompt;
}

// cardStyle places a step at its box on the canvas.
function cardStyle(card: CardBox | undefined): React.CSSProperties | undefined {
  return card === undefined ? undefined : { left: card.x, top: card.y, width: card.width, height: card.height };
}

// Backdrop draws what lies behind the steps on the canvas: the band of each
// service, the lane of each area, and the lines from each step to those
// that follow it. It adds nothing a reader of the list lacks, so it is
// hidden from assistive technology.
function Backdrop({ layout }: { layout: FlowLayout }) {
  const cards = new Map(layout.cards.map((card) => [card.key, card]));
  return (
    <div className="studio-flow-backdrop" aria-hidden="true">
      {layout.bands.map((band) => (
        <div key={band.key} className="studio-band" data-band={band.key} style={{ top: band.y, height: band.height }} />
      ))}
      {layout.lanes.map((lane) => (
        <div
          key={lane.band + "/" + lane.key}
          className="studio-lane"
          data-lane={lane.key}
          data-first={lane.first ? "true" : "false"}
          style={{ top: lane.y, height: lane.height }}
        />
      ))}
      <svg className="studio-flow-edges" width={layout.width} height={layout.height}>
        {layout.edges.map((edge) => {
          const from = cards.get(edge.from);
          const to = cards.get(edge.to);
          return from === undefined || to === undefined ? null : (
            <path key={edge.from + ">" + edge.to} d={edgePath(from, to)} />
          );
        })}
      </svg>
    </div>
  );
}

// Gutter names the bands and lanes of the canvas at its left edge, and stays
// there while the canvas scrolls sideways, so that a step far along the flow
// still shows whose it is. The list names the area of each step itself, so
// the gutter is hidden from assistive technology.
function Gutter({
  layout,
  studio,
  marks,
}: {
  layout: FlowLayout;
  studio: StudioSnapshotResult;
  marks: ReadonlyMap<string, Mark>;
}) {
  const serviceTitles = new Map(
    studio.service_contracts.map((contract) => [contract.container_key ?? contract.service_key, contract.title])
  );
  const areaTitles = new Map(studio.areas.map((area) => [area.key, area.title]));
  return (
    <div className="studio-flow-gutter" aria-hidden="true">
      {layout.lanes.map((lane, index) => (
        <div key={lane.band + "/" + lane.key} className="studio-gutter-row" style={{ top: lane.y, height: lane.height }}>
          {/* The cell stops short of the first column of cards, and takes
              the rounded corners of its band where it is the band's first
              or last lane. */}
          <div
            className="studio-gutter-cell"
            data-first={lane.first ? "true" : "false"}
            data-last={layout.lanes[index + 1]?.first === false ? "false" : "true"}
            style={{ width: GUTTER - 12 }}
          >
            {/* A band is named once, on its first lane. */}
            {lane.first && (
              <span className="studio-band-title">
                {lane.band === "" ? "No service yet" : serviceTitles.get(lane.band) ?? lane.band}
              </span>
            )}
            {/* Where the band's service stands in the build. */}
            {lane.first && marks.has(lane.band) && <BandMark mark={marks.get(lane.band)} />}
            {/* A lane that holds an area is named after it. */}
            {lane.key !== "" && <span className="studio-lane-title">{areaTitles.get(lane.key) ?? lane.key}</span>}
          </div>
        </div>
      ))}
    </div>
  );
}

// CHIP_VARIANTS gives the page's chip for each weight of a badge.
const CHIP_VARIANTS: Readonly<Record<Mark["tone"], "outline" | "accent" | "success" | "warning" | "destructive">> = {
  neutral: "outline",
  accent: "accent",
  success: "success",
  warning: "warning",
  danger: "destructive",
};

// BandMark shows a service's badge beside its band's name.
function BandMark({ mark }: { mark: Mark | undefined }) {
  return mark === undefined ? null : (
    <Badge className="studio-band-mark" variant={CHIP_VARIANTS[mark.tone]} title={mark.detail}>
      {mark.label}
    </Badge>
  );
}
