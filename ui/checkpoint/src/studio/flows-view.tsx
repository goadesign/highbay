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

import React, { useMemo, useRef, useState } from "react";
import type {
  SkepticFindingItem,
  StudioDecisionItem,
  StudioFlowItem,
  StudioFlowStepItem,
  StudioSnapshotResult,
} from "../types";
import { Badge } from "../components/shadcn";
import { type CardBox, type FlowLayout, edgePath, layoutFlow } from "../layout/flows-layout";
import { decisionAnswer, openDecisions, unsettledReviewNotes } from "./studio-model";
import { useElementWidth } from "./use-element-width";

// CANVAS_FROM is the width from which the steps are drawn as a canvas. Under
// it they are a plain list.
const CANVAS_FROM = 600;

// STEP_KIND_LABELS names the three kinds of step in plain words.
const STEP_KIND_LABELS: Readonly<Record<StudioFlowStepItem["kind"], string>> = {
  trigger: "Trigger",
  happens: "What happens",
  reaction: "Reaction",
};

// FlowsViewProps gives the view the snapshot to read.
export interface FlowsViewProps {
  studio: StudioSnapshotResult;
}

// FlowsView shows one flow of the design, chosen among its flows, under what
// awaits the user.
export function FlowsView({ studio }: FlowsViewProps) {
  const [chosen, setChosen] = useState<string | undefined>(undefined);
  const viewRef = useRef<HTMLDivElement>(null);
  const width = useElementWidth(viewRef);
  const notes = unsettledReviewNotes(studio);
  const flow = studio.flows.find((item) => item.key === chosen) ?? studio.flows[0];
  if (flow === undefined && notes.length === 0) {
    return (
      <p className="studio-empty">
        No flow is described yet. Tell the Architect what the system should do; the first flow appears here.
      </p>
    );
  }
  return (
    <div className="studio-flows" ref={viewRef}>
      {notes.length > 0 && (
        <section className="studio-review-notes" aria-label="Review notes that need your decision">
          {notes.map((note) => (
            <ReviewNoteLine key={note.id} note={note} />
          ))}
        </section>
      )}
      {studio.flows.length > 1 && (
        <label className="studio-flow-picker">
          Flow
          <select className="highbay-input" value={flow?.key} onChange={(event) => setChosen(event.target.value)}>
            {studio.flows.map((item) => (
              <option key={item.key} value={item.key}>
                {item.title}
              </option>
            ))}
          </select>
        </label>
      )}
      {flow !== undefined && <Flow key={flow.key} flow={flow} studio={studio} drawn={width >= CANVAS_FROM} />}
    </div>
  );
}

// Flow renders one flow: its title, its decisions, then its steps, drawn as
// a canvas when drawn is true and as a plain list otherwise.
function Flow({ flow, studio, drawn }: { flow: StudioFlowItem; studio: StudioSnapshotResult; drawn: boolean }) {
  const [current, setCurrent] = useState<string | undefined>(flow.steps[0]?.key);
  const items = useRef(new Map<string, HTMLLIElement>());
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
  const areaTitles = new Map(studio.areas.map((area) => [area.key, area.title]));
  const open = new Set(openDecisions(studio).map((decision) => decision.key));
  const pins = new Map<string, StudioDecisionItem[]>();
  for (const decision of flow.decisions) {
    if (decision.step_key !== undefined) {
      pins.set(decision.step_key, [...(pins.get(decision.step_key) ?? []), decision]);
    }
  }

  // moveTo makes the step with the given key the one the keyboard is on.
  const moveTo = (key: string | undefined) => {
    if (key !== undefined) {
      setCurrent(key);
      items.current.get(key)?.focus();
    }
  };
  // The arrows move along the flow: right to a step that follows, left to a
  // step followed, down and up through the steps in the order declared.
  const onKeyDown = (event: React.KeyboardEvent, index: number) => {
    const step = flow.steps[index];
    switch (event.key) {
      case "ArrowRight":
        moveTo(layout.edges.find((edge) => edge.from === step.key)?.to);
        break;
      case "ArrowLeft":
        moveTo(layout.edges.find((edge) => edge.to === step.key)?.from);
        break;
      case "ArrowDown":
        moveTo(flow.steps[index + 1]?.key);
        break;
      case "ArrowUp":
        moveTo(flow.steps[index - 1]?.key);
        break;
      default:
        return;
    }
    event.preventDefault();
  };

  return (
    <section className="studio-flow" aria-labelledby={"studio-flow-" + flow.key}>
      <h3 id={"studio-flow-" + flow.key} className="studio-flow-title">
        {flow.title}
        {!flow.complete && <Badge variant="outline">Incomplete</Badge>}
      </h3>
      {flow.description !== undefined && <p className="studio-flow-description">{flow.description}</p>}
      {flow.decisions.length > 0 && (
        <div className="studio-flow-decisions">
          {flow.decisions.map((decision) => (
            <DecisionLine
              key={decision.key}
              decision={decision}
              open={open.has(decision.key)}
              answer={decisionAnswer(studio, decision.key)}
            />
          ))}
        </div>
      )}
      <div
        className="studio-flow-canvas"
        data-drawn={drawn ? "true" : "false"}
        style={drawn ? { width: layout.width, height: layout.height } : undefined}
      >
        {drawn && <Backdrop layout={layout} studio={studio} />}
        <ol className="studio-steps">
          {flow.steps.map((step, index) => (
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
              style={drawn ? cardStyle(cards.get(step.key)) : undefined}
              tabIndex={step.key === current ? 0 : -1}
              onFocus={() => setCurrent(step.key)}
              onKeyDown={(event) => onKeyDown(event, index)}
            >
              <div className="studio-step-head">
                <span className="studio-step-kind">{STEP_KIND_LABELS[step.kind]}</span>
                {/* The canvas shows the area as the lane the card sits in. */}
                {step.area_key !== undefined && (
                  <span className="studio-step-area">{areaTitles.get(step.area_key) ?? step.area_key}</span>
                )}
                {step.branch_label !== undefined && <Badge variant="outline">Branch: {step.branch_label}</Badge>}
                {step.by_agent !== undefined && <Badge variant="accent">Agent: {step.by_agent}</Badge>}
                {step.requires_confirmation && <Badge variant="outline">Waits for a person's approval</Badge>}
                {step.is_outcome && <Badge variant="success">Outcome</Badge>}
                {(pins.get(step.key) ?? []).map((decision) => (
                  <Badge key={decision.key} variant={open.has(decision.key) ? "warning" : "success"}>
                    {open.has(decision.key) ? "Decision needed" : "Decided"}
                  </Badge>
                ))}
              </div>
              <p className="studio-step-summary">{step.summary}</p>
              {step.sees !== undefined && <p className="studio-step-detail">Sees: {step.sees}</p>}
            </li>
          ))}
        </ol>
      </div>
    </section>
  );
}

// cardStyle places a step at its box on the canvas.
function cardStyle(card: CardBox | undefined): React.CSSProperties | undefined {
  return card === undefined ? undefined : { left: card.x, top: card.y, width: card.width, height: card.height };
}

// Backdrop draws what lies behind the steps on the canvas: the band of each
// service, the lane of each area with its name, and the lines from each step
// to those that follow it. It adds nothing a reader of the list lacks, so it
// is hidden from assistive technology.
function Backdrop({ layout, studio }: { layout: FlowLayout; studio: StudioSnapshotResult }) {
  const serviceTitles = new Map(
    studio.service_contracts.map((contract) => [contract.container_key ?? contract.service_key, contract.title])
  );
  const areaTitles = new Map(studio.areas.map((area) => [area.key, area.title]));
  const cards = new Map(layout.cards.map((card) => [card.key, card]));
  return (
    <div className="studio-flow-backdrop" aria-hidden="true">
      {layout.bands.map((band) => (
        <div key={band.key} className="studio-band" data-band={band.key} style={{ top: band.y, height: band.height }}>
          <span className="studio-band-title">{band.key === "" ? "Unassigned" : serviceTitles.get(band.key) ?? band.key}</span>
        </div>
      ))}
      {layout.lanes.map((lane) => (
        <div
          key={lane.band + "/" + lane.key}
          className="studio-lane"
          data-lane={lane.key}
          style={{ top: lane.y, height: lane.height }}
        >
          {/* A band with one lane named after it needs no second name. */}
          {lane.key !== lane.band && <span className="studio-lane-title">{areaTitles.get(lane.key) ?? lane.key}</span>}
        </div>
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

// DecisionLine shows one decision of a flow: the question, and either that
// it awaits the user or the answer the user confirmed.
function DecisionLine({ decision, open, answer }: { decision: StudioDecisionItem; open: boolean; answer?: string }) {
  return (
    <div className="studio-decision" data-decision-key={decision.key} data-open={open ? "true" : "false"}>
      <Badge variant={open ? "warning" : "success"}>{open ? "Decision needed" : "Decided"}</Badge>
      <span className="studio-decision-prompt">{decision.prompt}</span>
      {answer !== undefined && <span className="studio-decision-answer">{answer}</span>}
    </div>
  );
}

// ReviewNoteLine shows one review note that awaits the user's decision: what
// the reviewer found and why it matters.
function ReviewNoteLine({ note }: { note: SkepticFindingItem }) {
  return (
    <div className="studio-decision" data-review-note={note.id} data-open="true">
      <Badge variant="warning">Review note needs your decision</Badge>
      <span className="studio-decision-prompt">{note.title}</span>
      <span className="studio-decision-detail">{note.skeptic_view}</span>
    </div>
  );
}
