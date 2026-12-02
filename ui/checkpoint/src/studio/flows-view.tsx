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
// What awaits the user comes first, above the steps: the decisions of the
// flow, and the review notes that need a decision and point to none.
//
// "Step through" walks the flow with one of its examples: at each moment it
// marks the steps that happened, the ones happening and the ones to come,
// and says what the steps happening see or produce.
//
// Each step offers to change it. The change is an instruction handed to the
// Architect; the step is marked as awaiting the Architect until the design
// of its flow changes.

import React, { useEffect, useId, useMemo, useRef, useState } from "react";
import type {
  SkepticFindingItem,
  StudioDecisionItem,
  StudioDecisionOptionItem,
  StudioFlowItem,
  StudioFlowStepItem,
  StudioSnapshotResult,
} from "../types";
import { Badge, Button } from "../components/shadcn";
import { CARD_WIDTH, type CardBox, type FlowLayout, GUTTER, edgePath, layoutFlow } from "../layout/flows-layout";
import { MARK_TONES, MARK_WORDS, firstDiagramChange, flowsUntouched, markOf, removedItems } from "./change-marks";
import { RemovedLine } from "./removed-line";
import { ChangeList } from "./change-list";
import type { StudioPlace } from "./doc-refs";
import { ReviewNoteDismissal } from "./checks-drawer";
import { DecisionPanel } from "./decision-panel";
import { answerState } from "./decisions";
import type { StudioGesture } from "./gestures";
import { StepActions } from "./step-actions";
import { type FlowWalk, type TraceRun, type Walk, type WalkPlace, cuesAt, stepMoments, traceRuns, walkAt } from "./step-through";
import { noteTarget } from "./note-target";
import { stepCues, stepName } from "./steps";
import { openDecisions, unsettledReviewNotes } from "./studio-model";
import { useElementWidth } from "./use-element-width";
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
  // onDismissFinding receives a review note shown above the flows and the
  // user's reason to dismiss it; see ChecksDrawerProps.onDismissFinding.
  // Without it the notes do not offer to be dismissed.
  onDismissFinding?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
  // asked holds the steps the user asked the Architect to change, and
  // onAsked records one (entry) or forgets it (null, when the page could
  // not send it); see AskedSteps. The frame keeps them so that they outlive
  // a change of flow and so that the bar knows of them.
  asked: AskedSteps;
  onAsked: (key: string, entry: AskedStep | null) => void;
  // onAskArchitect hands the Architect words about the change on screen; a
  // review note above the flows uses it to ask for the decision that
  // settles it. It is undefined when no change is on screen.
  onAskArchitect?: (text: string) => Promise<void> | void;
  // onGo shows a place in another view; the notice of a change that leaves
  // the flows as they were uses it to show what the change changes on the
  // diagram. Without it the notice offers nothing to press.
  onGo?: (place: StudioPlace) => void;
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

// FlowsView shows one flow of the design, chosen among its flows, under what
// awaits the user.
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
}: FlowsViewProps) {
  const viewRef = useRef<HTMLDivElement>(null);
  const width = useElementWidth(viewRef);
  const notes = unsettledReviewNotes(studio);
  const flow = studio.flows.find((item) => item.key === flowKey) ?? studio.flows[0];
  if (flow === undefined && notes.length === 0) {
    return (
      <p className="studio-empty">
        No flow yet. The first flow appears here once the Architect describes what the system does.
      </p>
    );
  }
  const untouched = flowsUntouched(studio);
  const changedElement = useMemo(() => (untouched ? firstDiagramChange(studio) : undefined), [untouched, studio]);
  return (
    <div className="studio-flows" ref={viewRef}>
      {untouched && (
        <div className="studio-flows-untouched" role="note">
          <p>
            This change leaves the steps of the flows as they were. What it changes
            {changedElement !== undefined && ", also marked on the diagram"}:{" "}
            {changedElement !== undefined && onGo !== undefined && (
              <Button className="studio-flows-show-change" onClick={() => onGo({ view: "system", selectedKey: changedElement })}>
                Show what changed on the diagram
              </Button>
            )}
          </p>
          <ChangeList studio={studio} className="studio-flows-changes" />
        </div>
      )}
      <RemovedLine items={removedItems(studio, ["flow", "area"])} />
      {notes.length > 0 && (
        <section className="studio-review-notes" aria-label="Review notes that need your decision">
          {notes.map((note) => (
            <ReviewNoteLine
              key={note.id}
              note={note}
              about={noteTarget(studio, note.target_key)?.words}
              answered={answeredOn(studio, note.target_key)}
              revision={studio.request_revision}
              onDismiss={onDismissFinding}
              onAsk={onAskArchitect}
            />
          ))}
        </section>
      )}
      {studio.flows.length > 1 && (
        <label className="studio-flow-picker">
          Flow
          <select className="highbay-input" value={flow?.key} onChange={(event) => onChooseFlow(event.target.value)}>
            {studio.flows.map((item) => (
              <option key={item.key} value={item.key}>
                {item.title}
              </option>
            ))}
          </select>
        </label>
      )}
      {flow !== undefined && (
        <Flow
          key={flow.key}
          flow={flow}
          studio={studio}
          drawn={width >= CANVAS_FROM}
          place={walk?.flowKey === flow.key ? walk.place : null}
          onPlace={(place) => onWalk(place === null ? null : { flowKey: flow.key, place })}
          marks={marks}
          onAnswerDecision={onAnswerDecision}
          onPreviewOption={onPreviewOption}
          onReleasePreview={onReleasePreview}
          onGesture={onGesture}
          asked={asked}
          onAsked={onAsked}
          noted={
            new Set(
              notes.flatMap((note) => {
                const step = noteTarget(studio, note.target_key)?.step;
                return step !== undefined && step.flowKey === flow.key ? [step.key] : [];
              })
            )
          }
        />
      )}
    </div>
  );
}

// Flow renders one flow: its title, its decisions, then its steps, drawn as
// a canvas when drawn is true and as a plain list otherwise. It stays on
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
  onAnswerDecision,
  onPreviewOption,
  onReleasePreview,
  onGesture,
  asked,
  onAsked,
  noted,
}: {
  flow: StudioFlowItem;
  studio: StudioSnapshotResult;
  drawn: boolean;
  place: WalkPlace | null;
  onPlace: (place: WalkPlace | null) => void;
  marks: ReadonlyMap<string, Mark>;
  onAnswerDecision?: (decision: StudioDecisionItem, answer: string) => Promise<void> | void;
  onPreviewOption?: (decision: StudioDecisionItem, option: StudioDecisionOptionItem | null, hold: boolean) => void;
  onReleasePreview?: (decision: StudioDecisionItem) => void;
  onGesture?: (gesture: StudioGesture) => Promise<void> | void;
  asked: AskedSteps;
  onAsked: (key: string, entry: AskedStep | null) => void;
  // noted holds the keys of the steps of the flow the review notes above
  // the flows are about; each carries a Review note mark.
  noted: ReadonlySet<string>;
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
  // The controls of the walk stay at the top of the view while the steps
  // scroll under them (all of them above the canvas, their row of Back and
  // Next above a list): the step brought into view stops below them.
  const controls = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const step = happening === undefined ? undefined : items.current.get(happening);
    if (step !== undefined) {
      const pinned = step.closest('.studio-flow-canvas[data-drawn="true"]')
        ? controls.current
        : controls.current?.querySelector<HTMLElement>(".studio-walk-controls");
      step.style.scrollMarginTop = (pinned?.offsetHeight ?? 0) + "px";
      step.scrollIntoView({ block: "nearest", inline: "center" });
    }
  }, [happening, walkId, walkPosition]);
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
  // whole shows the flow whole: the canvas is zoomed out to the width of its
  // pane (never in), so that every step shows at once; zoom is that factor.
  const [whole, setWhole] = useState(false);
  const [zoom, setZoom] = useState(1);
  useEffect(() => {
    const pane = scroller.current;
    if (!drawn || !whole || pane === null) {
      setZoom(1);
      return;
    }
    const fit = () => setZoom(Math.min(1, pane.clientWidth / layout.width));
    fit();
    const resized = new ResizeObserver(fit);
    resized.observe(pane);
    return () => resized.disconnect();
  }, [drawn, whole, layout.width]);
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
  const open = new Set(openDecisions(studio).map((decision) => decision.key));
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

  // decisionStep names the step a decision is about, when the flow draws it,
  // and shows it: the view scrolls the step into its middle, across the
  // canvas too, and the keyboard moves to it.
  const decisionStep = (decision: StudioDecisionItem) => {
    const step = decision.step_key === undefined ? undefined : flow.steps.find((item) => item.key === decision.step_key);
    if (step === undefined) {
      return undefined;
    }
    return {
      name: stepName(step),
      onShow: () => {
        const item = items.current.get(step.key);
        item?.scrollIntoView({ block: "center", inline: "center" });
        item?.focus({ preventScroll: true });
      },
    };
  };

  return (
    <section className="studio-flow" aria-labelledby={"studio-flow-" + flow.key}>
      <h3 id={"studio-flow-" + flow.key} className="studio-flow-title">
        {flow.title}
        {!flow.complete && <Badge variant="outline">Incomplete</Badge>}
        {flowMark !== undefined && (
          <Badge variant={MARK_TONES[flowMark]} data-mark="change" title="What this change does to the flow.">
            {MARK_WORDS[flowMark]}
          </Badge>
        )}
      </h3>
      {flow.description !== undefined && <p className="studio-flow-description">{flow.description}</p>}
      <RemovedLine items={removedItems(studio, ["step", "branch", "decision", "example"], flow.key)} />
      {flow.decisions.length > 0 && (
        <div className="studio-flow-decisions">
          {flow.decisions.map((decision) => (
            <DecisionPanel
              key={decision.key}
              decision={decision}
              studio={studio}
              onAnswer={onAnswerDecision}
              onPreview={onPreviewOption}
              onRelease={onReleasePreview}
              step={decisionStep(decision)}
            />
          ))}
        </div>
      )}
      {/* Step through, and the controls that bring the canvas's hidden
          steps into view, or show the flow whole: they stay while the
          canvas is wider than its pane or shown whole, so the keyboard
          keeps its place when one side has nothing left to show. They sit
          beside the canvas, never on its cards. */}
      <div className="studio-flow-controls" ref={controls} data-walking={walk !== undefined} data-drawn={drawn}>
        <StepThrough flow={flow} runs={runs} walk={walk} onChange={onPlace} />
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
                  scroller.current?.scrollTo({ left: 0 });
                }
                setWhole(!whole);
              }}
            >
              {whole ? "Actual size" : "Whole flow"}
            </button>
          </div>
        )}
      </div>
      {refused !== undefined && (
        <p className="studio-flow-refused" role="alert">
          The change to <q>{refused.step}</q> was not sent: {refused.why}
        </p>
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
      {/* The canvas scrolls sideways on its own, so that the title, the
          decisions and the walk's controls stay where they are. The strip
          of names at its left edge is kept out of where a step is brought
          into view. */}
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
                const awaiting = decisions.filter((decision) => open.has(decision.key)).length;
                const pending = asked.get(flow.key + "/" + step.key)?.version === version;
                const stepMark = markOf(studio, "step", step.key, flow.key);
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
                      noted.has(step.key)) && (
                      <div className="studio-step-marks">
                        {noted.has(step.key) && (
                          <Badge
                            className="studio-step-note"
                            variant="warning"
                            data-mark="review-note"
                            title="A review note above the flows is about this step."
                          >
                            Review note
                          </Badge>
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
                        {/* On the canvas these two, like the review note's mark, hang on
                            the edges of the card. */}
                        {decisions.length > 0 && (
                          <Badge className="studio-step-pin" variant={awaiting > 0 ? "warning" : "success"} data-mark="decision">
                            {awaiting === 0 ? "Decided" : awaiting === 1 ? "Decision needed" : awaiting + " decisions needed"}
                          </Badge>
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

// StepThrough offers to walk the flow with one of its examples and, once
// started, the controls of the walk: which example, one moment back or
// forward, any moment by the slider, and stop. Under them it says what each
// step happening does through the contracts and what it sees or produces,
// and says it again to a screen reader at each moment.
function StepThrough({
  flow,
  runs,
  walk,
  onChange,
}: {
  flow: StudioFlowItem;
  runs: readonly TraceRun[];
  walk: Walk | undefined;
  onChange: (place: WalkPlace | null) => void;
}) {
  const sliderId = useId();
  if (runs.length === 0) {
    return <p className="studio-walk-none">This flow has no example to step through yet.</p>;
  }
  if (walk === undefined) {
    return (
      <div className="studio-walk">
        <Button className="studio-walk-start" onClick={() => onChange({ run: runs[0].id, position: 0 })}>
          <span aria-hidden="true">▶</span> Step through
        </Button>
      </div>
    );
  }
  const { run, position } = walk;
  const last = run.ticks.length - 1;
  const names = new Map(flow.steps.map((step) => [step.key, stepName(step)]));
  return (
    <div className="studio-walk" role="group" aria-label="Step through">
      <div className="studio-walk-controls">
        {runs.length > 1 && (
          <label className="studio-walk-run">
            Example
            <select
              className="highbay-input"
              value={runs.indexOf(run)}
              onChange={(event) => onChange({ run: runs[Number(event.target.value)].id, position: 0 })}
            >
              {runs.map((item, index) => (
                <option key={item.id} value={index}>
                  {runTitle(flow, item)}
                </option>
              ))}
            </select>
          </label>
        )}
        <Button
          className="studio-walk-back"
          disabled={position <= 0}
          onClick={() => onChange({ run: run.id, position: position - 1 })}
        >
          Back
        </Button>
        <label className="studio-walk-position" htmlFor={sliderId}>
          Moment {position + 1} of {run.ticks.length}
        </label>
        <input
          id={sliderId}
          className="studio-walk-slider"
          type="range"
          min={0}
          max={last}
          step={1}
          value={position}
          aria-valuetext={"Moment " + (position + 1) + " of " + run.ticks.length}
          onChange={(event) => onChange({ run: run.id, position: Number(event.target.value) })}
        />
        <Button
          className="studio-walk-next"
          disabled={position >= last}
          onClick={() => onChange({ run: run.id, position: position + 1 })}
        >
          Next
        </Button>
        <Button className="studio-walk-stop" variant="ghost" onClick={() => onChange(null)}>
          Stop
        </Button>
      </div>
      {runs.length === 1 && <p className="studio-walk-example">{runTitle(flow, run)}</p>}
      <ul className="studio-walk-says" aria-live="polite">
        {cuesAt(run, position).map((cue) => (
          <li key={cue.step_key}>
            <strong>{names.get(cue.step_key) ?? cue.step_key}</strong>
            {cue.contract_ref !== undefined && cue.contract_ref !== "" && (
              <code className="studio-walk-contract">{cue.contract_ref}</code>
            )}
            {cue.unbound && <span className="studio-walk-unbound">Not connected to a service yet</span>}
            {cue.value_summary !== undefined && <span className="studio-walk-value">{cue.value_summary}</span>}
          </li>
        ))}
      </ul>
    </div>
  );
}

// runTitle names a walk by its example, and by its branch when it takes one.
function runTitle(flow: StudioFlowItem, run: TraceRun): string {
  const example = flow.examples.find((item) => item.key === run.exampleKey)?.title ?? run.exampleKey ?? "Without an example";
  return run.branchLabel === undefined ? example : example + " — branch " + run.branchLabel;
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

// ReviewNoteLine shows one review note that awaits the user's decision: what
// the reviewer found and why it matters, and the two ways to settle it:
// dismiss it here with a reason, or have the Architect answer it with a
// decision of the design.
// answeredOn returns the answered Decision on what a review note is about:
// the Decision its target key names, or one on the step it names in that
// step's flow, whose own answer the server holds as confirmed. That answer
// may already settle the note.
function answeredOn(studio: StudioSnapshotResult, key: string): { prompt: string; answer: string } | undefined {
  const target = noteTarget(studio, key);
  const on = (decision: StudioDecisionItem) =>
    (target?.decision !== undefined && decision.key === target.decision.key && decision.flow_key === target.decision.flowKey) ||
    (target?.step !== undefined && decision.step_key === target.step.key && decision.flow_key === target.step.flowKey);
  for (const decision of studio.decisions.filter(on)) {
    const state = answerState(studio, decision.key);
    if (state?.status === "confirmed") {
      return { prompt: decision.prompt, answer: state.answer };
    }
  }
  return undefined;
}

function ReviewNoteLine({
  note,
  about,
  answered,
  onDismiss,
  revision,
  onAsk,
}: {
  note: SkepticFindingItem;
  // about names what the note is about, when the design on screen has it.
  about: string | undefined;
  // answered is the answered Decision on what the note is about, if any.
  answered: { prompt: string; answer: string } | undefined;
  // revision is the revision on screen; the note was asked about on it.
  revision: string | undefined;
  onDismiss?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
  // onAsk hands the Architect words about the change on screen; without it
  // the note does not offer to ask.
  onAsk?: (text: string) => Promise<void> | void;
}) {
  // asked is where handing the note to the Architect stands, on the
  // revision it was handed on: a new revision with the note still open
  // offers to ask again.
  const [handed, setAsked] = useState<
    (({ state: "sending" | "sent" } | { state: "failed"; why: string }) & { revision: string | undefined }) | undefined
  >(undefined);
  const asked = handed?.revision === revision ? handed : undefined;
  const ask = () => {
    if (onAsk === undefined || asked?.state === "sending" || asked?.state === "sent") {
      return;
    }
    setAsked({ state: "sending", revision });
    void (async () => {
      try {
        await onAsk("Please settle this review note with a decision of the design: " + note.title + ". " + note.skeptic_view);
        setAsked({ state: "sent", revision });
      } catch (problem) {
        setAsked({ state: "failed", why: problem instanceof Error ? problem.message : String(problem), revision });
      }
    })();
  };
  return (
    <div className="studio-decision" data-review-note={note.id} data-open="true">
      <Badge variant="warning">Review note to settle</Badge>
      <span className="studio-decision-prompt">{note.title}</span>
      {about !== undefined && <span className="studio-decision-detail studio-review-note-about">About {about}.</span>}
      <span className="studio-decision-detail">{note.skeptic_view}</span>
      {answered === undefined ? (
        <span className="studio-decision-detail studio-review-note-settle">
          Dismiss it if it does not apply, or ask the Architect to settle it with a decision of the design.
        </span>
      ) : (
        <span className="studio-decision-detail studio-review-note-settle">
          You answered the Decision “{answered.prompt}” on it: {answered.answer}. If that answer settles the note,
          dismiss it with that reason; otherwise ask the Architect to settle it with a decision of the design.
        </span>
      )}
      <span className="studio-change-actions">
        <ReviewNoteDismissal
          finding={note}
          onDismiss={onDismiss}
          suggested={answered === undefined ? undefined : "Settled by the answer to “" + answered.prompt + "”: " + answered.answer}
        />
        {onAsk !== undefined && (
          <Button
            className="studio-review-note-ask"
            aria-disabled={asked?.state === "sending" || asked?.state === "sent"}
            onClick={ask}
          >
            {asked?.state === "sent" ? "Sent to the Architect" : "Ask the Architect"}
          </Button>
        )}
      </span>
      <span className="highbay-visually-hidden" role="status">
        {asked?.state === "sent" ? "Sent to the Architect." : ""}
      </span>
      {asked?.state === "failed" && (
        <span className="studio-change-error" role="alert">
          That did not go through: {asked.why}
        </span>
      )}
    </div>
  );
}
