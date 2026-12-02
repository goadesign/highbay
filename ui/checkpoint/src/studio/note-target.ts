// note-target.ts reads what a review note is about from the target key the
// Skeptic gave it. The server accepts a key in several forms and keeps it as
// given: a bare key (a step, a Decision, a flow, an area, a service, an
// element of the diagram, an event stream, a job pool or a relationship), a
// key led by its kind ("area:", "flow:", "service:", "person:", "system:",
// "container:", "component:", "stream:", "pool:", "edge:" or
// "relationship:"), a relationship by the ID the model gives it, or a step
// or a Decision
// named within its flow ("<flow>/<key>" or "<flow>.<key>"). Nothing here
// draws.

import type { StudioDecisionItem, StudioFlowItem, StudioFlowStepItem, StudioSnapshotResult } from "../types";
import { stepName } from "./steps";
import { indexModel } from "./system-model";

// NoteTarget is what a review note is about: its name in words, such as
// "the step “Paging webhook arrives”", and the step or the Decision, by its
// flow, when it is one.
export interface NoteTarget {
  readonly words: string;
  readonly step?: { readonly flowKey: string; readonly key: string };
  readonly decision?: { readonly flowKey: string; readonly key: string };
}

// TargetKind is a kind that may lead a target key.
type TargetKind =
  | "area"
  | "flow"
  | "service"
  | "person"
  | "system"
  | "container"
  | "component"
  | "stream"
  | "pool"
  | "edge"
  | "relationship";

// KINDS are the kinds that may lead a target key.
const KINDS: readonly TargetKind[] = [
  "area",
  "flow",
  "service",
  "person",
  "system",
  "container",
  "component",
  "stream",
  "pool",
  "edge",
  "relationship",
];

// BARE are the kinds a bare key may name after the steps and Decisions of
// the flows, in the order they are looked up.
const BARE: readonly TargetKind[] = ["flow", "area", "service", "container", "stream", "pool", "relationship"];

// noteTarget returns what the target key of a review note names in the
// design on screen, or undefined when the design has nothing of that key.
export function noteTarget(studio: StudioSnapshotResult, key: string): NoteTarget | undefined {
  const colon = key.indexOf(":");
  const kind = KINDS.find((item) => item === key.slice(0, colon));
  if (colon > 0 && kind !== undefined) {
    return ofKind(studio, kind, key.slice(colon + 1));
  }
  // A step or a Decision named within its flow.
  for (const separator of ["/", "."]) {
    const at = key.indexOf(separator);
    const flow = at > 0 ? studio.flows.find((item) => item.key === key.slice(0, at)) : undefined;
    const within = flow === undefined ? undefined : inFlow(studio, flow, key.slice(at + 1));
    if (within !== undefined) {
      return within;
    }
  }
  for (const flow of studio.flows) {
    const within = inFlow(studio, flow, key);
    if (within !== undefined) {
      return within;
    }
  }
  const decision = studio.decisions.find((item) => item.key === key);
  if (decision !== undefined) {
    return decisionTarget(decision);
  }
  for (const each of BARE) {
    const target = ofKind(studio, each, key);
    if (target !== undefined) {
      return target;
    }
  }
  return undefined;
}

// inFlow returns the step or Decision of flow that key names.
function inFlow(studio: StudioSnapshotResult, flow: StudioFlowItem, key: string): NoteTarget | undefined {
  const step = flow.steps.find((item) => item.key === key);
  if (step !== undefined) {
    return stepTarget(flow, step);
  }
  const decision = [...flow.decisions, ...studio.decisions.filter((item) => item.flow_key === flow.key)].find(
    (item) => item.key === key
  );
  return decision === undefined ? undefined : decisionTarget(decision);
}

// ofKind returns what key names among the items of one kind.
function ofKind(studio: StudioSnapshotResult, kind: TargetKind, key: string): NoteTarget | undefined {
  switch (kind) {
    case "area": {
      const area = studio.areas.find((item) => item.key === key);
      return area === undefined ? undefined : { words: "the area “" + area.title + "”" };
    }
    case "flow": {
      const flow = studio.flows.find((item) => item.key === key);
      return flow === undefined ? undefined : { words: "the flow “" + flow.title + "”" };
    }
    case "service": {
      const service = studio.service_contracts.find((item) => item.service_key === key);
      return service === undefined ? undefined : { words: "the service “" + service.title + "”" };
    }
    case "person":
    case "system":
    case "container":
    case "component": {
      const element = indexModel(studio.model_json).element(key);
      return element === undefined ? undefined : { words: "“" + element.name + "” on the diagram" };
    }
    case "stream":
      return studio.pulse_streams.some((item) => item.key === key) ? { words: "the event stream “" + key + "”" } : undefined;
    case "pool":
      return studio.pulse_pools.some((item) => item.key === key) ? { words: "the job pool “" + key + "”" } : undefined;
    case "edge":
    case "relationship": {
      // By its key, or by the ID the model gives it.
      const index = indexModel(studio.model_json);
      const relationship = index.relationship(key) ?? index.relationship(index.keyOf(key) ?? "");
      return relationship === undefined
        ? undefined
        : { words: "“" + relationship.source.name + "” to “" + relationship.destination.name + "” on the diagram" };
    }
  }
}

// stepTarget names a step of flow.
function stepTarget(flow: StudioFlowItem, step: StudioFlowStepItem): NoteTarget {
  return { words: "the step “" + stepName(step) + "”", step: { flowKey: flow.key, key: step.key } };
}

// decisionTarget names a Decision.
function decisionTarget(decision: StudioDecisionItem): NoteTarget {
  return { words: "the Decision “" + decision.prompt + "”", decision: { flowKey: decision.flow_key, key: decision.key } };
}
